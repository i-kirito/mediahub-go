(() => {
    const modal = document.getElementById('aiying-panel-modal');
    const content = document.getElementById('aiying-panel-content');
    if (!modal || !content) return;

    const configForm = modal.querySelector('[data-aiying-form="config"]');
    const loginForm = modal.querySelector('[data-aiying-form="verify_code"]');
    const importForm = modal.querySelector('[data-aiying-form="import_telethon"]');
    const resultsEl = modal.querySelector('[data-aiying-results]');
    const noticeBox = document.getElementById('aiying-panel-notice');
    const noticeTitle = noticeBox?.querySelector('[data-notice-title]');
    const noticeMessage = noticeBox?.querySelector('[data-notice-message]');
    const noticeIcon = noticeBox?.querySelector('[data-notice-icon]');

    const AUTH_LABELS = {
        signed_out: '尚未登录',
        session_saved: '已保存待验证',
        authorized: '已授权',
        unauthorized: '会话已失效'
    };

    let currentTab = 'overview';
    let sourceLoadSeq = 0;
    let sourceLoadInFlight = 0;
    let sourceSaving = false;

    function setSourceControlsDisabled(disabled) {
        const flag = Boolean(disabled);
        if (configForm?.elements?.priority) configForm.elements.priority.disabled = flag;
        if (configForm?.elements?.enabled) configForm.elements.enabled.disabled = flag;
        const saveBtn = configForm?.querySelector('button[type="submit"]');
        if (saveBtn) saveBtn.disabled = flag;
    }

    function showNotice(type, title, message) {
        if (!noticeBox) return;
        noticeBox.dataset.type = type || 'info';
        if (noticeTitle) noticeTitle.textContent = title || '提示';
        if (noticeMessage) noticeMessage.textContent = message || '';
        if (noticeIcon) {
            noticeIcon.className = type === 'error'
                ? 'fa-solid fa-circle-xmark text-xs'
                : type === 'warning'
                    ? 'fa-solid fa-triangle-exclamation text-xs'
                    : type === 'info'
                        ? 'fa-solid fa-spinner fa-spin text-xs'
                        : 'fa-solid fa-circle-check text-xs';
        }
        noticeBox.classList.remove('hidden');
    }

    function hideNotice() {
        if (noticeBox) noticeBox.classList.add('hidden');
    }

    function switchTab(tabName) {
        currentTab = tabName || 'overview';
        modal.querySelectorAll('[data-aiying-tab]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.aiyingTab === currentTab);
        });
        modal.querySelectorAll('[data-aiying-section]').forEach(sec => {
            sec.classList.toggle('hidden', sec.dataset.aiyingSection !== currentTab);
        });
        const scroller = document.getElementById('aiying-panel-scroll');
        if (scroller) scroller.scrollTop = 0;
    }

    async function request(action, payload) {
        const options = { credentials: 'same-origin' };
        if (payload !== undefined) {
            options.method = 'POST';
            options.headers = { 'Content-Type': 'application/json' };
            options.body = JSON.stringify(payload);
        }
        const response = await fetch('/api/plugins/aiying/' + action, options);
        const body = await response.json();
        if (!response.ok || !(body.status === 'success' || body.success === true)) {
            const reasons = {
                disabled: '爱影插件未启用',
                unauthorized: '请先登录爱影 Telegram 会话',
                quota_exhausted: '爱影搜索额度暂不可用',
                monthly_quota_exhausted: '爱影本月额度已耗尽，下月 1 日 00:05（北京时间）恢复',
                rate_limited: '爱影搜索限流退避中',
                timeout: '搜索请求超时',
                candidate_expired: '搜索结果已过期，请重新搜索后再转存',
                transfer_unavailable: '115 网盘未启用或未配置默认转存目录'
            };
            throw new Error(reasons[body.code] || body.message || body.msg || body.detail || body.error || '操作失败');
        }
        return body;
    }

    function escHtml(value) {
        return String(value ?? '').replace(/[&<>'"]/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[ch]));
    }

    function syncConfigChips() {
        const enabledChip = document.getElementById('aiying-cfg-enabled-chip');
        const botChip = document.getElementById('aiying-cfg-bot-chip');
        const intervalChip = document.getElementById('aiying-cfg-interval-chip');
        if (enabledChip) {
            const on = Boolean(configForm?.elements?.enabled?.checked);
            enabledChip.innerHTML = `<i class="fa-solid fa-power-off"></i>${on ? '已启用' : '已停用'}`;
        }
        if (botChip) {
            const botName = (configForm?.elements?.bot_username?.value || 'ayclub_bot').replace(/^@/, '');
            botChip.innerHTML = `<i class="fa-solid fa-robot"></i>@${escHtml(botName)}`;
        }
        if (intervalChip) {
            const sec = configForm?.elements?.min_interval_seconds?.value || 5;
            intervalChip.innerHTML = `<i class="fa-solid fa-clock"></i>间隔 ${escHtml(sec)}s`;
        }
    }

    async function refreshStatus() {
        const { data } = await request('status');
        const quota = data.quota || {};
        const authLabel = AUTH_LABELS[data.authorization] || '状态未知';
        const queriesText = (quota.queries_today || 0) + ' 次';

        const parts = [
            data.enabled ? '已启用' : '已停用',
            authLabel,
            data.connected ? '在线连接中' : '',
            '今日已搜索 ' + queriesText
        ];
        if (quota.bot_remaining != null) parts.push('机器人剩余 ' + quota.bot_remaining + ' 次');
        if (quota.backoff_until) parts.push('退避至 ' + new Date(quota.backoff_until).toLocaleString('zh-CN'));

        const statusEl = modal.querySelector('[data-aiying-status]');
        if (statusEl) statusEl.textContent = parts.filter(Boolean).join(' · ');

        const headerBadge = document.getElementById('aiying-header-badge');
        if (headerBadge) headerBadge.textContent = data.enabled ? (data.authorization === 'authorized' ? '运行就绪' : authLabel) : '已停用';

        const authChip = document.getElementById('aiying-auth-chip');
        if (authChip) authChip.innerHTML = `<i class="fa-solid fa-shield-halved"></i>${authLabel}`;

        const kpiEnabled = document.getElementById('aiying-kpi-enabled');
        if (kpiEnabled) {
            kpiEnabled.textContent = data.enabled ? '已启用' : '已停用';
            kpiEnabled.className = 'text-lg font-black mt-1.5 ' + (data.enabled ? 'text-emerald-600 dark:text-emerald-400' : 'text-gray-400');
        }
        const kpiAuth = document.getElementById('aiying-kpi-auth');
        if (kpiAuth) {
            kpiAuth.textContent = authLabel;
            kpiAuth.className = 'text-lg font-black mt-1.5 ' + (data.authorization === 'authorized' ? 'text-sky-600 dark:text-sky-400' : 'text-amber-600 dark:text-amber-400');
        }
        const kpiQueries = document.getElementById('aiying-kpi-queries');
        if (kpiQueries) kpiQueries.textContent = queriesText;
        const kpiRem = document.getElementById('aiying-kpi-remaining');
        if (kpiRem) kpiRem.textContent = quota.bot_remaining != null ? String(quota.bot_remaining) : '—';

        const overviewSession = document.getElementById('aiying-overview-session');
        if (overviewSession) {
            const lines = [
                `当前授权：<strong>${escHtml(authLabel)}</strong>${data.connected ? '（长连接活跃）' : ''}`,
                quota.backoff_until ? `风控退避：至 ${escHtml(new Date(quota.backoff_until).toLocaleString('zh-CN'))}` : '风控状态：正常，无退避限制'
            ];
            overviewSession.innerHTML = lines.join('<br>');
        }

        const overviewParams = document.getElementById('aiying-overview-params');
        if (overviewParams) {
            const botName = (configForm?.elements?.bot_username?.value || 'ayclub_bot').replace(/^@/, '');
            const timeout = configForm?.elements?.timeout_seconds?.value || 45;
            const maxPages = configForm?.elements?.max_pages?.value || 3;
            const interval = configForm?.elements?.min_interval_seconds?.value || 5;
            overviewParams.innerHTML = `目标机器人：<strong>@${escHtml(botName)}</strong> · 超时 ${escHtml(timeout)}s · 最多 ${escHtml(maxPages)} 页 · 间隔 ${escHtml(interval)}s`;
        }
        syncConfigChips();
    }

    async function loadConfig() {
        const seq = ++sourceLoadSeq;
        sourceLoadInFlight += 1;
        setSourceControlsDisabled(true);
        try {
            const [cfgBody, srcBody] = await Promise.all([
                request('config'),
                fetch('/api/subscription-center/sources', { credentials: 'same-origin', cache: 'no-store' })
                    .then(r => (r && r.ok ? r.json() : null))
                    .catch(() => null),
            ]);
            if (seq !== sourceLoadSeq) return;
            const values = (cfgBody && cfgBody.config) || {};
            for (const field of configForm.elements) {
                if (!field.name || field.name === 'priority') continue;
                if (field.type === 'checkbox') field.checked = Boolean(values[field.name]);
                else field.value = field.name === 'api_hash' ? '' : (values[field.name] ?? '');
            }
            if (configForm.elements.api_hash) {
                configForm.elements.api_hash.placeholder = values.has_api_hash
                    ? '已加密保存（留空保留原值）'
                    : '输入 Telegram API Hash';
            }
            const items = Array.isArray(srcBody?.items) ? srcBody.items : (Array.isArray(srcBody?.data) ? srcBody.data : []);
            const rec = items.find(item => item && item.key === 'aiying');
            if (rec) {
                if (configForm.elements.priority) {
                    const p = Number(rec.priority);
                    configForm.elements.priority.value = String(Number.isFinite(p) ? p : 10);
                }
                if (configForm.elements.enabled && typeof rec.enabled === 'boolean') {
                    configForm.elements.enabled.checked = rec.enabled;
                }
            } else if (configForm.elements.priority && !configForm.elements.priority.value) {
                configForm.elements.priority.value = '10';
            }
            syncConfigChips();
        } finally {
            sourceLoadInFlight = Math.max(0, sourceLoadInFlight - 1);
            if (sourceLoadInFlight === 0 && !sourceSaving) {
                setSourceControlsDisabled(false);
            }
        }
    }

    async function run(action, successTitle) {
        const buttons = [...modal.querySelectorAll('button:not([data-aiying-close]):not([data-aiying-tab]):not([data-aiying-jump]):not([data-aiying-notice-close])')];
        if (buttons.some(button => button.disabled)) return;
        buttons.forEach(button => { button.disabled = true; });
        showNotice('info', '处理中', '正在与后端通信，请稍候…');
        try {
            const msg = await action();
            await refreshStatus();
            showNotice('success', successTitle || '操作完成', msg || '执行成功');
        } catch (error) {
            showNotice('error', '操作失败', error.message || '请求出错');
            try { await refreshStatus(); } catch (_) {}
        } finally {
            buttons.forEach(button => { button.disabled = false; });
        }
    }

    function openModal() {
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        document.body.classList.add('aiying-panel-open');
        requestAnimationFrame(() => {
            modal.classList.remove('opacity-0');
            content.classList.remove('scale-95');
        });
    }

    function closeModal() {
        modal.classList.add('opacity-0');
        content.classList.add('scale-95');
        document.body.classList.remove('aiying-panel-open');
        setTimeout(() => {
            modal.classList.add('hidden');
            modal.classList.remove('flex');
            if (configForm?.elements?.api_hash) configForm.elements.api_hash.value = '';
            loginForm?.reset();
            importForm?.reset();
        }, 180);
        if (window.SubscriptionCenter && typeof window.SubscriptionCenter.loadRHProviders === 'function') {
            Promise.resolve(window.SubscriptionCenter.loadRHProviders({ preserveSelection: true })).catch(() => {});
        }
    }

    modal.addEventListener('click', e => {
        if (e.target === modal) closeModal();
    });
    document.addEventListener('keydown', e => {
        if (e.key === 'Escape' && !modal.classList.contains('hidden')) closeModal();
    });

    modal.querySelectorAll('[data-aiying-tab]').forEach(btn => {
        btn.addEventListener('click', () => switchTab(btn.dataset.aiyingTab));
    });
    modal.querySelectorAll('[data-aiying-jump]').forEach(btn => {
        btn.addEventListener('click', () => switchTab(btn.dataset.aiyingJump));
    });
    modal.querySelector('[data-aiying-close]')?.addEventListener('click', closeModal);
    modal.querySelector('[data-aiying-notice-close]')?.addEventListener('click', hideNotice);
    modal.querySelector('[data-aiying-refresh]')?.addEventListener('click', () => run(async () => {
        await loadConfig();
        return '已同步最新状态与配置';
    }, '刷新完成'));

    configForm.addEventListener('submit', event => {
        event.preventDefault();
        if (sourceSaving || sourceLoadInFlight > 0) return;
        run(async () => {
            sourceSaving = true;
            setSourceControlsDisabled(true);
            try {
                const values = Object.fromEntries(new FormData(configForm));
                const rawPriority = parseInt(String(configForm.elements.priority?.value ?? values.priority ?? '10'), 10);
                const priority = Number.isFinite(rawPriority) ? Math.max(0, Math.min(9999, rawPriority)) : 10;
                delete values.priority;
                for (const key of ['api_id', 'timeout_seconds', 'max_pages', 'min_interval_seconds']) {
                    values[key] = Number(values[key]);
                }
                values.enabled = configForm.elements.enabled.checked;
                values.allow_whole_season_for_partial = configForm.elements.allow_whole_season_for_partial.checked;
                await request('config', values);
                const srcResp = await fetch('/api/subscription-center/sources', {
                    method: 'PUT',
                    credentials: 'same-origin',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ key: 'aiying', enabled: values.enabled, priority }),
                });
                const srcBody = srcResp ? await srcResp.json().catch(() => ({})) : {};
                if (!srcResp || !srcResp.ok || (srcBody.status && srcBody.status !== 'success')) {
                    throw new Error(srcBody.message || srcBody.error || '同步订阅中心资源源优先级失败');
                }
                configForm.elements.api_hash.value = '';
                if (window.SubscriptionCenter) {
                    const draftKeys = window.SubscriptionCenter.state?.rhDraftSelectedKeys;
                    if (draftKeys && typeof draftKeys.add === 'function' && typeof draftKeys.delete === 'function') {
                        if (values.enabled) draftKeys.add('aiying');
                        else draftKeys.delete('aiying');
                    }
                    if (typeof window.SubscriptionCenter.loadRHProviders === 'function') {
                        Promise.resolve(window.SubscriptionCenter.loadRHProviders({ preserveSelection: true })).catch(() => {});
                    }
                }
                if (typeof window.loadPlugins === 'function') await window.loadPlugins();
                return `搜索配置与凭据已保存（${values.enabled ? '已启用' : '已停用'} · 优先级 P${priority}）`;
            } finally {
                sourceSaving = false;
                if (sourceLoadInFlight === 0) {
                    setSourceControlsDisabled(false);
                }
            }
        }, '配置已保存');
    });

    for (const action of ['import_telethon', 'verify_code', 'search']) {
        const form = modal.querySelector('[data-aiying-form="' + action + '"]');
        if (!form) continue;
        form.addEventListener('submit', event => {
            event.preventDefault();
            run(async () => {
                const values = Object.fromEntries(new FormData(form));
                if (action === 'search') {
                    resultsEl.replaceChildren();
                    values.limit = 20;
                }
                const response = await request(action, values);
                for (const key of ['session_string', 'path', 'code', 'password']) {
                    if (form.elements[key]) form.elements[key].value = '';
                }
                if (action !== 'search') return 'Telegram 会话已导入保存';
                const list = response.data || [];
                for (const item of list) {
                    const li = document.createElement('li');
                    li.className = 'aiying-result-card';
                    const isEd2k = item.resource_kind === 'ed2k';
                    const top = document.createElement('div');
                    top.className = 'flex items-center justify-between gap-2';
                    const title = document.createElement('span');
                    title.className = 'text-[13px] font-bold text-gray-900 dark:text-white break-all flex-1 min-w-0';
                    title.textContent = item.title || '未命名资源';
                    const actionsWrap = document.createElement('div');
                    actionsWrap.className = 'flex items-center gap-1.5 shrink-0';
                    const badge = document.createElement('span');
                    badge.className = isEd2k
                        ? 'px-2 py-0.5 rounded-md text-[10px] font-bold shrink-0 bg-amber-50 dark:bg-amber-500/10 text-amber-600 dark:text-amber-400'
                        : 'px-2 py-0.5 rounded-md text-[10px] font-bold shrink-0 bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400';
                    badge.textContent = isEd2k ? 'ED2K' : '115 分享';
                    actionsWrap.append(badge);
                    if (item.slug && String(item.slug).startsWith('aiying:')) {
                        const trBtn = document.createElement('button');
                        trBtn.type = 'button';
                        trBtn.className = 'aiying-secondary-btn aiying-transfer-btn';
                        trBtn.innerHTML = isEd2k
                            ? '<i class="fa-solid fa-cloud-arrow-down"></i><span>115 离线</span>'
                            : '<i class="fa-solid fa-share-from-square"></i><span>转存 115</span>';
                        trBtn.addEventListener('click', () => {
                            run(async () => {
                                const trRes = await request('transfer', { slug: item.slug });
                                trBtn.innerHTML = '<i class="fa-solid fa-check"></i><span>已提交</span>';
                                return trRes.message || (isEd2k ? '已提交 115 离线下载' : '已提交 115 转存');
                            }, isEd2k ? '离线任务已提交' : '转存任务已提交');
                        });
                        actionsWrap.append(trBtn);
                    }
                    top.append(title, actionsWrap);
                    li.append(top);
                    const metaText = [item.share_size, item.remark].filter(Boolean).join(' · ');
                    if (metaText) {
                        const meta = document.createElement('p');
                        meta.className = 'text-[11px] text-gray-500 dark:text-gray-400 break-words';
                        meta.textContent = metaText;
                        li.append(meta);
                    }
                    resultsEl.append(li);
                }
                return list.length ? `找到 ${list.length} 条可用资源` : '暂无匹配资源';
            }, action === 'search' ? '搜索完成' : '授权成功');
        });
    }

    modal.querySelector('[data-aiying-send-code]')?.addEventListener('click', () => run(async () => {
        const phone = loginForm.elements.phone.value.trim();
        if (!phone) throw new Error('请先输入含国际区号的手机号');
        await request('send_code', { phone });
        loginForm.elements.code.focus();
        return '登录验证码已发送至你的 Telegram';
    }, '验证码已发送'));

    modal.querySelector('[data-aiying-logout]')?.addEventListener('click', () => run(async () => {
        await request('logout', {});
        loginForm.reset();
        resultsEl.replaceChildren();
        return '本机 Telegram 会话已清除';
    }, '已退出登录'));

    async function openAiyingPanel() {
        hideNotice();
        resultsEl.replaceChildren();
        switchTab('overview');
        openModal();
        try {
            await loadConfig();
            await refreshStatus();
        } catch (err) {
            showNotice('error', '初始化失败', err.message || '读取爱影配置失败');
        }
    }

    window.openAiyingPanel = openAiyingPanel;
    window.PluginPanelLoader.register('aiying', {
        open: openAiyingPanel
    });
})();
