    // HTML转义，防止XSS
    function escapeHtml(text) {
        if (!text) return '';
        const div = document.createElement('div');
        div.textContent = text;
        return div.innerHTML;
    }

    let globalToken = 'embypulse';

    async function init() {
        try {
            const res = await fetch('/api/bot/settings');
            const json = await res.json();
            if(json.status === 'success') {
                const d = json.data;

                // 🔒 敏感字段处理（环境变量 + 配置文件）
                function setSensitiveInput(id, value, envKey, isReadonly, placeholder = '••••••••（已设置）') {
                    const el = document.getElementById(id);
                    if (!el) return;

                    // 🔒 如果是环境变量控制，禁用输入框
                    if (isReadonly) {
                        el.value = '';
                        el.placeholder = `🔒 由环境变量 ${envKey} 设置`;
                        el.disabled = true;
                        el.classList.add('cursor-not-allowed', 'opacity-60');
                        el.classList.remove('bg-gray-100', 'hover:bg-gray-200', 'dark:bg-[#2C2C2E]', 'dark:hover:bg-[#3A3A3C]');
                        el.classList.add('bg-gray-200', 'dark:bg-[#3A3A3C]');
                        const eyeBtn = el.parentElement.querySelector('button');
                        if (eyeBtn) eyeBtn.style.display = 'none';
                        // 清除可能残留的旧 tip
                        const oldTip = el.closest('div')?.querySelector('.env-readonly-tip');
                        if (oldTip) oldTip.remove();
                    } else {
                        // 配置文件来源，允许修改
                        if (value && value.includes('****')) {
                            // 脱敏值，显示占位符
                            el.value = '';
                            el.placeholder = placeholder;
                        } else {
                            el.value = value || '';
                        }
                        el.disabled = false;
                        el.classList.remove('cursor-not-allowed', 'opacity-60', 'bg-gray-200', 'dark:bg-[#3A3A3C]');
                        el.classList.add('bg-gray-100', 'hover:bg-gray-200', 'dark:bg-[#2C2C2E]', 'dark:hover:bg-[#3A3A3C]');
                        // 清除可能残留的旧 tip
                        const oldTip = el.closest('div')?.querySelector('.env-readonly-tip');
                        if (oldTip) oldTip.remove();
                    }
                }

                // TG
                setSensitiveInput('tg_bot_token', d.tg_bot_token, 'TG_BOT_TOKEN', d.tg_bot_token_readonly, '••••••••（由环境变量设置）');
                document.getElementById('tg_chat_id').value = d.tg_chat_id || '';

                // WeCom
                document.getElementById('wecom_corpid').value = d.wecom_corpid || '';
                setSensitiveInput('wecom_corpsecret', d.wecom_corpsecret, 'WECOM_CORPSECRET', d.wecom_corpsecret_readonly, '••••••••（由环境变量设置）');
                document.getElementById('wecom_agentid').value = d.wecom_agentid || '';
                document.getElementById('wecom_touser').value = d.wecom_touser || '@all';
                document.getElementById('wecom_proxy_url').value = d.wecom_proxy_url || 'https://qyapi.weixin.qq.com';
                setSensitiveInput('wecom_token', d.wecom_token, 'WECOM_TOKEN', d.wecom_token_readonly, '••••••••（由环境变量设置）');
                setSensitiveInput('wecom_aeskey', d.wecom_aeskey, 'WECOM_AESKEY', d.wecom_aeskey_readonly, '••••••••（由环境变量设置）');

                // Switches
                document.getElementById('enable_bot').checked = d.enable_bot || false;
                document.getElementById('enable_notify').checked = d.enable_notify || false;
                const libNotify = document.getElementById('enable_library_notify');
                libNotify.checked = d.enable_library_notify || false;

                // 入库通知渠道选择
                try {
                    const libChannels = d.library_notify_channels ? JSON.parse(d.library_notify_channels) : [];
                    document.getElementById('notify_channel_tg_bot').checked = libChannels.includes('tg_bot');
                    document.getElementById('notify_channel_tg_channel').checked = libChannels.includes('tg_channel');
                    document.getElementById('notify_channel_wecom').checked = libChannels.includes('wecom');
                    document.getElementById('notify_channel_tg_group').checked = libChannels.includes('tg_group');
                } catch(e) {}

                // ========== Card A: 基础设置 ==========
                setSensitiveInput('tg_user_bot_token', d.tg_user_bot_token, 'TG_USER_BOT_TOKEN', d.tg_user_bot_token_readonly, '••••••••（由环境变量设置）');
                document.getElementById('user_bot_portal_url').value = d.user_bot_portal_url || '';
                const routeModeAllow = d.user_bot_route_mode === 'allow';
                document.getElementById('user_bot_route_mode_allow').checked = routeModeAllow;
                document.getElementById('user_bot_allow_routes').value = d.user_bot_allow_routes || '';
                document.getElementById('user_bot_block_routes').value = d.user_bot_block_routes || '';
                updateRouteModeDesc();
                await loadUserBotRoutes();
                try {
                    const usersRes = await fetch('/api/users');
                    const usersJson = await usersRes.json();
                    const sel = document.getElementById('user_bot_template_user');
                    if (usersJson.status === 'success' && usersJson.data) {
                        usersJson.data.forEach(u => {
                            const opt = document.createElement('option');
                            opt.value = u.UserId;
                            opt.textContent = u.UserName;
                            sel.appendChild(opt);
                        });
                    }
                    sel.value = d.user_bot_template_user || '';
                } catch(e) {}

                // ========== Card B: 开放注册 ==========
                document.getElementById('user_bot_reg_days').value = d.user_bot_reg_days || 30;
                document.getElementById('user_bot_open_reg').checked = d.user_bot_open_reg || false;
                document.getElementById('user_bot_open_reg_notify_user').checked = d.user_bot_open_reg_notify_user || false;
                document.getElementById('user_bot_open_reg_notify_group').checked = d.user_bot_open_reg_notify_group || false;
                document.getElementById('user_bot_reg_quota').value = d.user_bot_reg_quota || 0;
                const quotaMode = d.user_bot_reg_quota_mode || 'total';
                document.querySelectorAll('input[name="reg_quota_mode"]').forEach(radio => {
                    radio.checked = radio.value === quotaMode;
                });
                updateQuotaHint();
                setTimeout(loadQuotaStatus, 100);

                // ========== Card C: 群聊设置 ==========
                document.getElementById('user_bot_group_enabled').checked = d.user_bot_group_enabled || false;
                document.getElementById('user_bot_allowed_groups').value = d.user_bot_allowed_groups || '';
                document.getElementById('user_bot_welcome_msg').value = d.user_bot_welcome_msg || '';
                document.getElementById('user_bot_group_delete_delay').value = d.user_bot_group_delete_delay || 30;
                const groupCommands = (d.user_bot_group_commands || 'checkin,help').split(',');
                document.querySelectorAll('input[name="group_cmd"]').forEach(cb => {
                    cb.checked = groupCommands.includes(cb.value);
                });

                // ========== Card D: 通知设置 ==========
                loadNotifyChannels(d.notify_channels || '');
                loadNotifyGroups(d.notify_groups || '');

                // ========== Card E: 风控与黑名单 ==========
                document.getElementById('user_bot_restriction_enabled').checked = d.user_bot_restriction_enabled || false;
                document.getElementById('user_bot_required_channels').value = d.user_bot_required_channels || '';
                document.getElementById('user_bot_restriction_cache_ttl').value = d.user_bot_restriction_cache_ttl || 120;
                loadRequiredGroups(d.user_bot_required_groups || '');

                globalToken = d.webhook_token || 'embypulse';

                // Webhook URLs
                const host = window.location.protocol + "//" + window.location.host;
                document.getElementById('wecom-webhook-url').value = `${host}/api/bot/wecom_webhook`;

                toggleWebhookInfo(libNotify);
            }
        } catch(e) { console.error(e); }
    }

    function toggleWebhookInfo(el) {
        const infoBox = document.getElementById('webhook-info');
        const urlInput = document.getElementById('webhook-url');
        if (el.checked) {
            infoBox.classList.remove('hidden');
            const host = window.location.protocol + "//" + window.location.host;
            urlInput.value = `${host}/api/v1/webhook?token=${globalToken}`;
        } else {
            infoBox.classList.add('hidden');
        }
    }

    // 同步 TG 用户名
    async function syncTgUsernames(btn) {
        // 自定义确认弹窗
        const confirmed = await showConfirmDialog('同步 TG 用户名', '确定要同步所有已绑定用户的 TG 用户名吗?这将调用 Telegram API 获取用户信息。');
        if (!confirmed) return;

        // 显示加载状态
        if (!btn) return;
        const originalText = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i> 同步中...';
        btn.disabled = true;

        try {
            const res = await fetch('/api/bot/sync_tg_usernames', { method: 'POST' });
            const json = await res.json();

            if (json.status === 'success') {
                showNotifyDialog('同步成功', `更新了 ${json.data.updated} 个用户\n跳过了 ${json.data.skipped} 个用户(已有用户名或无法获取)`, 'success');
            } else {
                showNotifyDialog('同步失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('同步失败', e.message || '网络错误', 'error');
        } finally {
            btn.innerHTML = originalText;
            btn.disabled = false;
        }
    }

    // 查看 TG 绑定用户
    async function showTgBindings() {
        // 防止叠加弹窗
        const existing = document.getElementById('tg-bindings-modal');
        if (existing) { existing.remove(); }
        try {
            const res = await fetch('/api/bot/tg_bindings');
            const json = await res.json();

            if (json.status === 'success') {
                const bindings = json.data || [];
                let html = `
                    <div class="max-h-[60vh] overflow-y-auto">
                        <div class="mb-3 text-[12px] text-gray-500">共 ${bindings.length} 个已绑定用户</div>
                        <table class="w-full text-[11px]">
                            <thead class="bg-gray-50 dark:bg-black/20 sticky top-0">
                                <tr>
                                    <th class="px-2 py-2 text-left">Emby 用户</th>
                                    <th class="px-2 py-2 text-left">TG 用户名</th>
                                    <th class="px-2 py-2 text-left">TG 显示名</th>
                                    <th class="px-2 py-2 text-left">绑定时间</th>
                                </tr>
                            </thead>
                            <tbody class="divide-y divide-gray-100 dark:divide-white/5">
                `;

                if (bindings.length === 0) {
                    html += `<tr><td colspan="4" class="px-2 py-4 text-center text-gray-400">暂无绑定用户</td></tr>`;
                } else {
                    for (const b of bindings) {
                        const tgUsername = b.tg_username ? `@${escapeHtml(b.tg_username)}` : '<span class="text-gray-300">未设置</span>';
                        const tgName = escapeHtml(b.tg_display_name) || '<span class="text-gray-300">未设置</span>';
                        html += `
                            <tr class="hover:bg-gray-50 dark:hover:bg-white/5">
                                <td class="px-2 py-2">${escapeHtml(b.emby_username) || escapeHtml(b.emby_user_id)}</td>
                                <td class="px-2 py-2">${tgUsername}</td>
                                <td class="px-2 py-2">${tgName}</td>
                                <td class="px-2 py-2 text-gray-400">${escapeHtml(b.bound_at) || '-'}</td>
                            </tr>
                        `;
                    }
                }

                html += `</tbody></table></div>`;

                // 使用弹窗显示
                const modal = document.createElement('div');
                modal.id = 'tg-bindings-modal';
                modal.className = 'fixed inset-0 bg-black/50 flex items-center justify-center z-50';
                modal.innerHTML = `
                    <div class="bg-white dark:bg-gray-800 rounded-xl shadow-xl max-w-2xl w-full mx-4 max-h-[80vh] overflow-hidden">
                        <div class="flex items-center justify-between p-4 border-b border-gray-100 dark:border-white/5">
                            <h3 class="text-[14px] font-bold text-gray-700 dark:text-gray-300">已绑定用户列表</h3>
                            <button onclick="document.getElementById('tg-bindings-modal').remove()" class="text-gray-400 hover:text-gray-600 dark:hover:text-gray-200">
                                <i class="fa-solid fa-times"></i>
                            </button>
                        </div>
                        <div class="p-4">${html}</div>
                    </div>
                `;
                document.body.appendChild(modal);
                modal.onclick = (e) => { if (e.target === modal) modal.remove(); };
            } else {
                showNotifyDialog('获取失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('获取失败', e.message || '网络错误', 'error');
        }
    }

    // 手动开奖彩票
    async function doLotteryDraw() {
        const confirmed = await showConfirmDialog('手动开奖', '确定要立即开奖吗?开奖后今天的自动开奖将失效。');
        if (!confirmed) return;

        try {
            const res = await fetch('/api/bot/lottery_draw', { method: 'POST' });
            const json = await res.json();

            if (json.status === 'success') {
                showNotifyDialog('开奖成功', `中奖号码: ${json.data.winning_numbers}\n奖池: ${json.data.total_pool} 积分`, 'success');
            } else {
                showNotifyDialog('开奖失败', json.message || '未知错误', 'error');
            }
        } catch (e) {
            showNotifyDialog('开奖失败', e.message, 'error');
        }
    }

    // 自定义确认弹窗
    function showConfirmDialog(title, message) {
        return new Promise((resolve) => {
            const overlay = document.createElement('div');
            overlay.className = 'fixed inset-0 z-[200] flex items-center justify-center bg-black/40 backdrop-blur-sm opacity-0 transition-opacity duration-300';
            overlay.innerHTML = `
                <div class="bg-white dark:bg-[#1C1C1E] w-full max-w-sm mx-4 rounded-[20px] shadow-2xl transform scale-95 transition-transform overflow-hidden">
                    <div class="p-5 border-b border-gray-100 dark:border-white/5">
                        <h3 class="text-base font-bold text-gray-900 dark:text-white flex items-center gap-2">
                            <i class="fa-solid fa-question-circle text-blue-500"></i> ${escapeHtml(title)}
                        </h3>
                    </div>
                    <div class="p-5">
                        <p class="text-sm text-gray-600 dark:text-gray-300 whitespace-pre-line">${escapeHtml(message)}</p>
                    </div>
                    <div class="p-4 flex gap-3 border-t border-gray-100 dark:border-white/5 bg-gray-50 dark:bg-black/20">
                        <button onclick="this.closest('.fixed')._resolve(false)" class="flex-1 py-2.5 bg-gray-200 dark:bg-white/10 text-gray-700 dark:text-gray-300 rounded-xl font-bold text-sm hover:bg-gray-300 dark:hover:bg-white/20 transition-colors">取消</button>
                        <button onclick="this.closest('.fixed')._resolve(true)" class="flex-1 py-2.5 bg-blue-500 text-white rounded-xl font-bold text-sm hover:bg-blue-600 transition-colors">确定</button>
                    </div>
                </div>
            `;
            overlay._resolve = (value) => {
                overlay.classList.add('opacity-0');
                setTimeout(() => overlay.remove(), 300);
                resolve(value);
            };
            document.body.appendChild(overlay);
            requestAnimationFrame(() => overlay.classList.remove('opacity-0'));
        });
    }

    // 自定义通知弹窗
    function showNotifyDialog(title, message, type = 'info') {
        const iconMap = {
            success: 'fa-check-circle text-emerald-500',
            error: 'fa-times-circle text-rose-500',
            info: 'fa-info-circle text-blue-500'
        };
        const overlay = document.createElement('div');
        overlay.className = 'fixed inset-0 z-[200] flex items-center justify-center bg-black/40 backdrop-blur-sm opacity-0 transition-opacity duration-300';
        overlay.innerHTML = `
            <div class="bg-white dark:bg-[#1C1C1E] w-full max-w-sm mx-4 rounded-[20px] shadow-2xl transform scale-95 transition-transform overflow-hidden">
                <div class="p-5 border-b border-gray-100 dark:border-white/5">
                    <h3 class="text-base font-bold text-gray-900 dark:text-white flex items-center gap-2">
                        <i class="fa-solid ${iconMap[type]}"></i> ${escapeHtml(title)}
                    </h3>
                </div>
                <div class="p-5">
                    <p class="text-sm text-gray-600 dark:text-gray-300 whitespace-pre-line">${escapeHtml(message)}</p>
                </div>
                <div class="p-4 flex justify-center border-t border-gray-100 dark:border-white/5 bg-gray-50 dark:bg-black/20">
                    <button onclick="this.closest('.fixed').remove()" class="px-8 py-2.5 bg-blue-500 text-white rounded-xl font-bold text-sm hover:bg-blue-600 transition-colors">确定</button>
                </div>
            </div>
        `;
        document.body.appendChild(overlay);
        requestAnimationFrame(() => {
            overlay.classList.remove('opacity-0');
            overlay.querySelector('button').focus();
        });
    }

    async function saveConfig() {
        const btnBtn = document.getElementById('top-save-btn');
        const textSpan = document.getElementById('save-btn-text');
        const icon = btnBtn.querySelector('i');

        icon.className = "fa-solid fa-spinner fa-spin";
        textSpan.textContent = "保存中...";
        btnBtn.disabled = true;

        // 🔒 安全：构建 payload 时检查敏感字段是否禁用
        function getSensitiveValue(id) {
            const el = document.getElementById(id);
            if (!el) return '';
            // 如果输入框被禁用（环境变量控制），不发送值
            if (el.disabled) return '****';  // 发送脱敏标记，告诉后端不要更新
            return el.value;
        }

        const payload = {
            // --- 推送场景总控 ---
            tg_bot_token: getSensitiveValue('tg_bot_token'),
            tg_chat_id: document.getElementById('tg_chat_id').value,
            wecom_corpid: document.getElementById('wecom_corpid').value,
            wecom_corpsecret: getSensitiveValue('wecom_corpsecret'),
            wecom_agentid: document.getElementById('wecom_agentid').value,
            wecom_touser: document.getElementById('wecom_touser').value || '@all',
            wecom_proxy_url: document.getElementById('wecom_proxy_url').value || 'https://qyapi.weixin.qq.com',
            wecom_token: getSensitiveValue('wecom_token'),
            wecom_aeskey: getSensitiveValue('wecom_aeskey'),
            enable_bot: document.getElementById('enable_bot').checked,
            enable_notify: document.getElementById('enable_notify').checked,
            enable_library_notify: document.getElementById('enable_library_notify').checked,
            library_notify_channels: JSON.stringify([
                ...(document.getElementById('notify_channel_tg_bot').checked ? ['tg_bot'] : []),
                ...(document.getElementById('notify_channel_tg_channel').checked ? ['tg_channel'] : []),
                ...(document.getElementById('notify_channel_tg_group')?.checked ? ['tg_group'] : []),
                ...(document.getElementById('notify_channel_wecom').checked ? ['wecom'] : [])
            ]),
            // --- Card A: 基础设置 ---
            tg_user_bot_token: getSensitiveValue('tg_user_bot_token'),
            user_bot_template_user: document.getElementById('user_bot_template_user').value,
            user_bot_portal_url: document.getElementById('user_bot_portal_url').value,
            user_bot_route_mode: document.getElementById('user_bot_route_mode_allow').checked ? 'allow' : 'block',
            user_bot_allow_routes: document.getElementById('user_bot_allow_routes').value,
            user_bot_block_routes: document.getElementById('user_bot_block_routes').value,
            // --- Card B: 开放注册 ---
            user_bot_reg_days: parseInt(document.getElementById('user_bot_reg_days').value) || 30,
            user_bot_open_reg: document.getElementById('user_bot_open_reg').checked,
            user_bot_open_reg_notify_user: document.getElementById('user_bot_open_reg_notify_user').checked,
            user_bot_open_reg_notify_group: document.getElementById('user_bot_open_reg_notify_group').checked,
            user_bot_reg_quota_mode: document.querySelector('input[name="reg_quota_mode"]:checked')?.value || 'total',
            user_bot_reg_quota: parseInt(document.getElementById('user_bot_reg_quota').value) || 0,
            user_bot_max_reg: 0,
            user_bot_reg_batch_used: 0,
            // --- Card C: 群聊设置 ---
            user_bot_group_enabled: document.getElementById('user_bot_group_enabled').checked,
            user_bot_allowed_groups: document.getElementById('user_bot_allowed_groups').value,
            user_bot_group_commands: Array.from(document.querySelectorAll('input[name="group_cmd"]:checked')).map(cb => cb.value).join(','),
            user_bot_welcome_msg: document.getElementById('user_bot_welcome_msg').value,
            user_bot_group_delete_delay: parseInt(document.getElementById('user_bot_group_delete_delay').value) || 30,
            // --- Card D: 通知设置 ---
            notify_channels: getNotifyChannelsJson(),
            notify_groups: getNotifyGroupsJson(),
            // --- Card E: 风控与黑名单 ---
            user_bot_restriction_enabled: document.getElementById('user_bot_restriction_enabled').checked,
            user_bot_required_channels: document.getElementById('user_bot_required_channels').value,
            user_bot_required_groups: document.getElementById('user_bot_required_groups').value,
            user_bot_restriction_cache_ttl: parseInt(document.getElementById('user_bot_restriction_cache_ttl').value) || 120,
        };

        try {
            const res = await fetch('/api/bot/settings', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify(payload)
            });
            const json = await res.json();
            if (json.status === 'success') {
                icon.className = "fa-solid fa-check";
                textSpan.textContent = "保存成功并重载";
                btnBtn.classList.replace('bg-brand-500', 'bg-emerald-500');
                btnBtn.classList.replace('hover:bg-brand-600', 'hover:bg-emerald-600');
                // 浮动按钮反馈
                const fb = document.getElementById('floating-save-btn');
                if (fb) { fb.querySelector('i').className = 'fa-solid fa-check text-[15px]'; fb.classList.replace('bg-brand-500', 'bg-emerald-500'); fb.classList.replace('hover:bg-brand-600', 'hover:bg-emerald-600'); }

                setTimeout(() => {
                    icon.className = "fa-solid fa-floppy-disk";
                    textSpan.textContent = "保存配置";
                    btnBtn.classList.replace('bg-emerald-500', 'bg-brand-500');
                    btnBtn.classList.replace('hover:bg-emerald-600', 'hover:bg-brand-600');
                    btnBtn.disabled = false;
                    if (fb) { fb.querySelector('i').className = 'fa-solid fa-floppy-disk text-[15px]'; fb.classList.replace('bg-emerald-500', 'bg-brand-500'); fb.classList.replace('hover:bg-emerald-600', 'hover:bg-brand-600'); }
                }, 2000);
                init();
                // 刷新名额状态
                setTimeout(loadQuotaStatus, 500);
            } else {
                showToast('error', '保存失败', '请检查配置');
                resetBtn();
            }
        } catch(e) {
            showToast('error', '网络错误', '请稍后重试');
            resetBtn();
        }

        function resetBtn() {
            icon.className = "fa-solid fa-floppy-disk";
            textSpan.textContent = "保存配置";
            btnBtn.disabled = false;
            const fb = document.getElementById('floating-save-btn');
            if (fb) { fb.querySelector('i').className = 'fa-solid fa-floppy-disk text-[15px]'; fb.classList.remove('bg-emerald-500', 'hover:bg-emerald-600'); fb.classList.add('bg-brand-500', 'hover:bg-brand-600'); }
        }

        // 返回 Promise 以便其他函数可以 await
        return Promise.resolve();
    }

    async function testConnection() {
        const btn = document.getElementById('test-btn');
        const ogText = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>';
        btn.disabled = true;
        await saveConfig();
        try {
            const res = await fetch('/api/bot/test', { method: 'POST' });
            const json = await res.json();
            if (json.status === 'success') {
                showToast('success', '测试成功', '消息已发送至 Telegram');
            } else {
                showToast('error', '发送失败', json.message);
            }
        } catch(e) { showToast('error', '网络错误', '请稍后重试'); }
        finally { btn.innerHTML = ogText; btn.disabled = false; }
    }

    async function testWeComConnection() {
        const btn = document.getElementById('test-wecom-btn');
        const ogText = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>';
        btn.disabled = true;
        await saveConfig();
        try {
            const res = await fetch('/api/bot/test_wecom', { method: 'POST' });
            const json = await res.json();
            if (json.status === 'success') {
                showToast('success', '测试成功', '消息已发送至企业微信');
            } else {
                showToast('error', '发送失败', json.message);
            }
        } catch(e) { showToast('error', '网络错误', '请稍后重试'); }
        finally { btn.innerHTML = ogText; btn.disabled = false; }
    }

    function toggleShow(id) {
        const input = document.getElementById(id);
        const icon = document.getElementById('icon-' + id);
        if(input.type === 'password') {
            input.type = 'text';
            icon.classList.remove('fa-eye');
            icon.classList.add('fa-eye-slash');
        } else {
            input.type = 'password';
            icon.classList.remove('fa-eye-slash');
            icon.classList.add('fa-eye');
        }
    }

    // ========== 黑名单管理 ==========
    async function loadBlacklist() {
        try {
            const res = await fetch('/api/bot/user_blacklist');
            const json = await res.json();
            const tbody = document.getElementById('blacklist-tbody');
            if (json.status === 'success') {
                const list = json.data || [];
                if (list.length === 0) {
                    tbody.innerHTML = `
                        <tr>
                            <td colspan="4" class="px-4 py-8 text-center text-gray-400 text-[13px]">
                                <i class="fa-solid fa-check-circle mr-2 text-emerald-500"></i>暂无黑名单用户
                            </td>
                        </tr>
                    `;
                } else {
                    tbody.innerHTML = list.map(item => `
                        <tr class="hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
                            <td class="px-4 py-3 text-[13px] font-mono text-gray-700 dark:text-gray-300">${escapeHtml(item.tg_user_id)}</td>
                            <td class="px-4 py-3 text-[13px] text-gray-600 dark:text-gray-400">${escapeHtml(item.reason) || '-'}</td>
                            <td class="px-4 py-3 text-[12px] text-gray-500 dark:text-gray-500">${escapeHtml(item.created_at) || '-'}</td>
                            <td class="px-4 py-3 text-right">
                                <button data-tg-id="${escapeHtml(item.tg_user_id)}" onclick="removeFromBlacklist(this.dataset.tgId)" class="px-3 py-1.5 bg-emerald-50 hover:bg-emerald-100 dark:bg-emerald-500/10 dark:hover:bg-emerald-500/20 text-emerald-600 dark:text-emerald-400 rounded-lg text-[11px] font-bold transition-all active:scale-95">
                                    <i class="fa-solid fa-check mr-1"></i>移除
                                </button>
                            </td>
                        </tr>
                    `).join('');
                }
            } else {
                tbody.innerHTML = `
                    <tr>
                        <td colspan="4" class="px-4 py-8 text-center text-red-400 text-[13px]">
                            <i class="fa-solid fa-exclamation-circle mr-2"></i>加载失败
                        </td>
                    </tr>
                `;
            }
        } catch(e) {
            console.error(e);
            document.getElementById('blacklist-tbody').innerHTML = `
                <tr>
                    <td colspan="4" class="px-4 py-8 text-center text-red-400 text-[13px]">
                        <i class="fa-solid fa-exclamation-circle mr-2"></i>网络错误
                    </td>
                </tr>
            `;
        }
    }

    async function addToBlacklist() {
        const tgId = document.getElementById('blacklist-tg-id').value.trim();
        const reason = document.getElementById('blacklist-reason').value.trim();
        if (!tgId) {
            showToast('warning', '提示', '请输入 TG 用户 ID');
            return;
        }
        try {
            const res = await fetch('/api/bot/user_blacklist/add', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({tg_id: tgId, reason: reason || '管理员手动拉黑'})
            });
            const json = await res.json();
            if (json.status === 'success') {
                document.getElementById('blacklist-tg-id').value = '';
                document.getElementById('blacklist-reason').value = '';
                loadBlacklist();
            } else {
                showToast('error', '添加失败', json.message || '请稍后重试');
            }
        } catch(e) {
            showToast('error', '网络错误', '请稍后重试');
        }
    }

    async function removeFromBlacklist(tgId) {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '确认移除',
            message: `确定要将用户 ${tgId} 从黑名单移除吗?`,
            confirmText: '确定'
        });
        if (!confirmed) return;
        try {
            const res = await fetch('/api/bot/user_blacklist/remove', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({tg_user_id: tgId})
            });
            const json = await res.json();
            if (json.status === 'success') {
                loadBlacklist();
            } else {
                showToast('error', '移除失败', json.message || '请稍后重试');
            }
        } catch(e) {
            showToast('error', '网络错误', '请稍后重试');
        }
    }

    // ========== 开放注册线路设置 ==========
    let userBotAllRoutes = [];

    function updateRouteModeDesc() {
        const isAllowMode = document.getElementById('user_bot_route_mode_allow').checked;
        const desc = document.getElementById('user-bot-route-mode-desc');
        if (isAllowMode) {
            desc.textContent = '专属允许模式:用户只能看到被勾选的线路,可跨越全局屏蔽设置';
        } else {
            desc.textContent = '屏蔽模式:用户看到所有未屏蔽的线路,可额外屏蔽指定线路';
        }
        renderUserBotRoutesList();
    }

    async function loadUserBotRoutes() {
        try {
            const res = await fetch('/api/routes');
            const json = await res.json();
            if (json.status === 'success' && json.data) {
                userBotAllRoutes = json.data.filter(r => r.show_to_users !== false);
            }
        } catch(e) {
            console.error('加载线路列表失败', e);
        }
        renderUserBotRoutesList();
    }

    function renderUserBotRoutesList() {
        const container = document.getElementById('user-bot-routes-list');
        const isAllowMode = document.getElementById('user_bot_route_mode_allow').checked;
        const savedRoutes = isAllowMode
            ? (document.getElementById('user_bot_allow_routes').value || '').split(',').filter(r => r)
            : (document.getElementById('user_bot_block_routes').value || '').split(',').filter(r => r);

        if (userBotAllRoutes.length === 0) {
            container.innerHTML = '<span class="text-[11px] text-gray-400">暂无可用线路</span>';
            return;
        }

        container.innerHTML = userBotAllRoutes.map(r => {
            const checked = savedRoutes.includes(r.name) ? 'checked' : '';
            const safeName = escapeHtml(r.name);
            return `
                <label class="flex items-center gap-1.5 px-2 py-1 rounded-lg border border-gray-200 dark:border-white/10 cursor-pointer hover:bg-gray-50 dark:hover:bg-white/5 text-[11px] transition-all">
                    <input type="checkbox" value="${safeName}" class="user-bot-route-cb w-3 h-3 rounded text-amber-500 focus:ring-amber-500" ${checked} onchange="updateUserBotRoutes()">
                    <span class="text-gray-600 dark:text-gray-300">${safeName}</span>
                </label>
            `;
        }).join('');
    }

    function updateUserBotRoutes() {
        const isAllowMode = document.getElementById('user_bot_route_mode_allow').checked;
        const checked = document.querySelectorAll('#user-bot-routes-list .user-bot-route-cb:checked');
        const routeNames = Array.from(checked).map(cb => cb.value);

        if (isAllowMode) {
            document.getElementById('user_bot_allow_routes').value = routeNames.join(',');
            document.getElementById('user_bot_block_routes').value = '';
        } else {
            document.getElementById('user_bot_allow_routes').value = '';
            document.getElementById('user_bot_block_routes').value = routeNames.join(',');
        }
    }

    // ========== 名额模式提示 ==========
    function updateQuotaHint() {
        const mode = document.querySelector('input[name="reg_quota_mode"]:checked')?.value || 'total';
        const hint = document.getElementById('quota-hint');
        if (mode === 'batch') {
            hint.innerHTML = '<i class="fa-solid fa-info-circle mr-1"></i>批次模式:设置本次开放注册的名额,用完后自动关闭注册。';
        } else {
            hint.innerHTML = '<i class="fa-solid fa-info-circle mr-1"></i>总人数模式:当 Emby 用户总数达到上限时自动关闭注册。';
        }
        // 加载状态
        loadQuotaStatus();
    }

    // 加载名额状态
    async function loadQuotaStatus() {
        const quota = parseInt(document.getElementById('user_bot_reg_quota').value) || 0;
        const statusDiv = document.getElementById('quota-status');
        const statusText = document.getElementById('quota-status-text');

        if (quota <= 0) {
            statusDiv.classList.add('hidden');
            return;
        }

        try {
            const res = await fetch('/api/bot/reg_quota_status');
            const json = await res.json();
            if (json.status === 'success') {
                const data = json.data;
                statusDiv.classList.remove('hidden');

                if (data.quota_mode === 'batch') {
                    const remaining = quota - data.batch_used;
                    statusText.innerHTML = `<span class="text-amber-500">批次模式</span>:已注册 <b>${data.batch_used}</b> 人,剩余 <b class="${remaining <= 0 ? 'text-red-500' : 'text-green-500'}">${remaining}</b> 名额`;
                } else {
                    const remaining = quota - data.total_users;
                    statusText.innerHTML = `<span class="text-blue-500">总人数模式</span>:当前 <b>${data.total_users}</b> 人,剩余 <b class="${remaining <= 0 ? 'text-red-500' : 'text-green-500'}">${remaining}</b> 名额`;
                }
            }
        } catch(e) {
            console.error('加载名额状态失败', e);
        }
    }

    // 名额模式切换监听
    document.querySelectorAll('input[name="reg_quota_mode"]').forEach(radio => {
        radio.addEventListener('change', updateQuotaHint);
    });

    // 名额上限变化监听
    document.getElementById('user_bot_reg_quota').addEventListener('change', loadQuotaStatus);

    // ========== 重置批次计数 ==========
    async function resetBatchCount() {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '确认重置',
            message: '确定要重置批次计数吗?这将把"已注册人数"归零,重新开始计数。',
            confirmText: '确定'
        });
        if (!confirmed) return;
        try {
            const res = await fetch('/api/bot/reg_batch_reset', { method: 'POST' });
            const json = await res.json();
            if (json.status === 'success') {
                showToast('success', '重置成功', '批次计数已归零');
            } else {
                showToast('error', '重置失败', json.message || '请稍后重试');
            }
        } catch(e) {
            showToast('error', '网络错误', '请稍后重试');
        }
    }

    // ========== 注册日志浮窗 ==========
    async function showRegLogs() {
        // 创建浮窗
        let modal = document.getElementById('reg-logs-modal');
        if (!modal) {
            modal = document.createElement('div');
            modal.id = 'reg-logs-modal';
            modal.className = 'fixed inset-0 z-50 flex items-center justify-center p-4 hidden';
            modal.innerHTML = `
                <div class="absolute inset-0 bg-black/50 backdrop-blur-sm" onclick="closeRegLogs()"></div>
                <div class="relative bg-white dark:bg-[#1C1C1E] rounded-2xl shadow-2xl w-full max-w-2xl max-h-[80vh] overflow-hidden">
                    <div class="flex items-center justify-between p-4 border-b border-gray-100 dark:border-white/10">
                        <h3 class="text-lg font-bold text-gray-800 dark:text-white flex items-center gap-2">
                            <i class="fa-solid fa-chart-line text-amber-500"></i>
                            开放注册日志
                        </h3>
                        <div class="flex items-center gap-2">
                            <select id="reg-logs-days" onchange="loadRegLogs()" class="px-3 py-1.5 rounded-lg bg-gray-100 dark:bg-[#2C2C2E] text-sm text-gray-700 dark:text-gray-300 border-0 outline-none">
                                <option value="7">最近 7 天</option>
                                <option value="30">最近 30 天</option>
                                <option value="90">最近 90 天</option>
                                <option value="365">全部</option>
                            </select>
                            <button onclick="clearRegLogs()" class="px-3 py-1.5 bg-red-50 hover:bg-red-100 dark:bg-red-500/10 dark:hover:bg-red-500/20 text-red-600 dark:text-red-400 rounded-lg text-sm font-medium transition-all">
                                <i class="fa-solid fa-trash mr-1"></i>清空
                            </button>
                            <button onclick="closeRegLogs()" class="w-8 h-8 flex items-center justify-center rounded-lg bg-gray-100 hover:bg-gray-200 dark:bg-[#2C2C2E] dark:hover:bg-[#3A3A3C] text-gray-500 dark:text-gray-400 transition-all">
                                <i class="fa-solid fa-times"></i>
                            </button>
                        </div>
                    </div>
                    <div id="reg-logs-stats" class="p-4 bg-gray-50 dark:bg-black/20 border-b border-gray-100 dark:border-white/5">
                        <div class="flex items-center gap-6">
                            <div class="text-center">
                                <div class="text-2xl font-bold text-amber-500" id="reg-stats-today">-</div>
                                <div class="text-xs text-gray-500 dark:text-gray-400">今日注册</div>
                            </div>
                            <div class="text-center">
                                <div class="text-2xl font-bold text-blue-500" id="reg-stats-week">-</div>
                                <div class="text-xs text-gray-500 dark:text-gray-400">本周注册</div>
                            </div>
                            <div class="text-center">
                                <div class="text-2xl font-bold text-green-500" id="reg-stats-total">-</div>
                                <div class="text-xs text-gray-500 dark:text-gray-400">累计注册</div>
                            </div>
                        </div>
                    </div>
                    <div id="reg-logs-content" class="p-4 overflow-y-auto" style="max-height: calc(80vh - 200px);">
                        <div class="text-center py-8 text-gray-400">
                            <i class="fa-solid fa-spinner fa-spin text-2xl"></i>
                            <div class="mt-2">加载中...</div>
                        </div>
                    </div>
                </div>
            `;
            document.body.appendChild(modal);
        }
        modal.classList.remove('hidden');
        loadRegLogs();
        loadRegStats();
    }

    function closeRegLogs() {
        const modal = document.getElementById('reg-logs-modal');
        if (modal) modal.classList.add('hidden');
    }

    async function loadRegLogs() {
        const days = document.getElementById('reg-logs-days')?.value || 7;
        const content = document.getElementById('reg-logs-content');
        content.innerHTML = '<div class="text-center py-8 text-gray-400"><i class="fa-solid fa-spinner fa-spin text-2xl"></i><div class="mt-2">加载中...</div></div>';

        try {
            const res = await fetch(`/api/bot/reg_logs?days=${days}`);
            const json = await res.json();
            if (json.status === 'success' && json.data && json.data.length > 0) {
                // 按日期分组
                const grouped = {};
                json.data.forEach(log => {
                    const date = log.created_at?.split(' ')[0] || log.created_at?.split('T')[0] || '未知日期';
                    if (!grouped[date]) grouped[date] = [];
                    grouped[date].push(log);
                });

                let html = '';
                Object.keys(grouped).sort((a, b) => b.localeCompare(a)).forEach(date => {
                    const logs = grouped[date];
                    html += `
                        <div class="mb-4">
                            <div class="flex items-center gap-2 mb-2">
                                <span class="text-sm font-bold text-gray-700 dark:text-gray-300">${date}</span>
                                <span class="text-xs text-gray-400">共 ${logs.length} 人</span>
                            </div>
                            <div class="space-y-2">
                                ${logs.map(log => `
                                    <div class="flex items-center justify-between p-3 bg-gray-50 dark:bg-[#2C2C2E] rounded-xl">
                                        <div class="flex items-center gap-3">
                                            <div class="w-8 h-8 rounded-full bg-gradient-to-br from-amber-400 to-orange-500 flex items-center justify-center text-white text-sm font-bold">
                                                ${escapeHtml((log.emby_username || '?')[0].toUpperCase())}
                                            </div>
                                            <div>
                                                <div class="text-sm font-medium text-gray-800 dark:text-white">${escapeHtml(log.emby_username) || '未知'}</div>
                                                <div class="text-xs text-gray-400">TG: ${escapeHtml(log.tg_user_id) || '-'}</div>
                                            </div>
                                        </div>
                                        <div class="text-xs text-gray-400">${log.created_at?.split(' ')[1]?.slice(0, 8) || log.created_at?.split('T')[1]?.slice(0, 8) || '-'}</div>
                                    </div>
                                `).join('')}
                            </div>
                        </div>
                    `;
                });
                content.innerHTML = html;
            } else {
                content.innerHTML = `
                    <div class="text-center py-12 text-gray-400">
                        <i class="fa-solid fa-inbox text-4xl mb-3 opacity-50"></i>
                        <div>暂无注册记录</div>
                    </div>
                `;
            }
        } catch(e) {
            content.innerHTML = `<div class="text-center py-8 text-red-400"><i class="fa-solid fa-exclamation-circle mr-2"></i>加载失败</div>`;
        }
    }

    async function loadRegStats() {
        try {
            const res = await fetch('/api/bot/reg_stats');
            const json = await res.json();
            if (json.status === 'success') {
                document.getElementById('reg-stats-today').textContent = json.data.today || 0;
                document.getElementById('reg-stats-week').textContent = json.data.week || 0;
                document.getElementById('reg-stats-total').textContent = json.data.total || 0;
            }
        } catch(e) {
            console.error('加载统计失败', e);
        }
    }

    async function clearRegLogs() {
        const confirmed = await showConfirm({
            type: 'danger',
            title: '确认清空',
            message: '确定要清空所有注册日志吗?此操作不可恢复。',
            confirmText: '确定清空'
        });
        if (!confirmed) return;
        try {
            const res = await fetch('/api/bot/reg_logs/clear', { method: 'POST' });
            const json = await res.json();
            if (json.status === 'success') {
                showToast('success', '清空成功', '日志已清空');
                loadRegLogs();
                loadRegStats();
            } else {
                showToast('error', '清空失败', json.message || '请稍后重试');
            }
        } catch(e) {
            showToast('error', '网络错误', '请稍后重试');
        }
    }

    // ==================== 使用限制 - 群聊管理 ====================
    let requiredGroups = [];

    function loadRequiredGroups(jsonStr) {
        try {
            // 支持新旧格式
            if (jsonStr && jsonStr.trim().startsWith('[')) {
                requiredGroups = JSON.parse(jsonStr);
            } else if (jsonStr && jsonStr.trim()) {
                // 旧格式:一行一个 ID,转换为新格式
                const ids = jsonStr.split('\n').filter(g => g.trim());
                requiredGroups = ids.map(id => ({id: id.trim(), name: id.trim(), link: ''}));
            } else {
                requiredGroups = [];
            }
        } catch(e) {
            requiredGroups = [];
        }
        renderRequiredGroups();
    }

    function getRequiredGroupsJson() {
        return JSON.stringify(requiredGroups);
    }

    function renderRequiredGroups() {
        const container = document.getElementById('required-groups-list');
        if (!requiredGroups || requiredGroups.length === 0) {
            container.innerHTML = `
                <div class="text-center py-4 text-gray-400 text-[12px]">
                    <i class="fa-solid fa-users text-xl mb-2 opacity-50"></i>
                    <div>暂无群聊限制,点击上方按钮添加</div>
                </div>
            `;
            document.getElementById('user_bot_required_groups').value = ''; return;
        }

        container.innerHTML = requiredGroups.map((grp, idx) => `
            <div class="p-3 bg-emerald-50/50 dark:bg-emerald-500/5 rounded-lg border border-emerald-100 dark:border-emerald-500/20">
                <div class="flex flex-wrap items-end gap-2">
                    <div class="flex flex-col gap-0.5">
                        <span class="text-[10px] text-emerald-600 dark:text-emerald-400 font-bold">群 ID</span>
                        <input type="text" value="${escapeHtml(grp.id || '')}"
                            onchange="updateRequiredGroup(${idx}, 'id', this.value)"
                            placeholder="-1001234567890"
                            class="w-36 px-2.5 py-1.5 rounded-lg bg-white dark:bg-[#1C1C1E] border border-emerald-200 dark:border-emerald-500/30 text-[11px] font-mono text-gray-700 dark:text-gray-300 focus:ring-2 focus:ring-emerald-500/30 outline-none">
                    </div>
                    <div class="flex flex-col gap-0.5">
                        <span class="text-[10px] text-emerald-600 dark:text-emerald-400 font-bold">群名称</span>
                        <input type="text" value="${escapeHtml(grp.name || '')}"
                            onchange="updateRequiredGroup(${idx}, 'name', this.value)"
                            placeholder="用户群"
                            class="w-28 px-2.5 py-1.5 rounded-lg bg-white dark:bg-[#1C1C1E] border border-emerald-200 dark:border-emerald-500/30 text-[11px] text-gray-700 dark:text-gray-300 focus:ring-2 focus:ring-emerald-500/30 outline-none">
                    </div>
                    <div class="flex flex-col gap-0.5 flex-1 min-w-[180px]">
                        <span class="text-[10px] text-emerald-600 dark:text-emerald-400 font-bold">邀请链接</span>
                        <input type="text" value="${escapeHtml(grp.link || '')}"
                            onchange="updateRequiredGroup(${idx}, 'link', this.value)"
                            placeholder="https://t.me/+xxxxx"
                            class="px-2.5 py-1.5 rounded-lg bg-white dark:bg-[#1C1C1E] border border-emerald-200 dark:border-emerald-500/30 text-[11px] text-gray-700 dark:text-gray-300 focus:ring-2 focus:ring-emerald-500/30 outline-none">
                    </div>
                    <button onclick="removeRequiredGroup(${idx})" class="px-2.5 py-1.5 bg-rose-50 dark:bg-rose-500/10 text-rose-600 dark:text-rose-400 rounded-lg text-[11px] font-medium hover:bg-rose-100 dark:hover:bg-rose-500/20 transition-all">
                        <i class="fa-solid fa-times"></i>
                    </button>
                </div>
            </div>
        `).join('');

        document.getElementById('user_bot_required_groups').value = JSON.stringify(requiredGroups);
    }

    function addRequiredGroup() {
        requiredGroups.push({id: '', name: '', link: ''});
        renderRequiredGroups();
    }

    function updateRequiredGroup(idx, field, value) {
        requiredGroups[idx][field] = value;
        document.getElementById('user_bot_required_groups').value = JSON.stringify(requiredGroups);
    }

    function removeRequiredGroup(idx) {
        requiredGroups.splice(idx, 1);
        renderRequiredGroups();
    }

    // ==================== 频道通知管理 ====================
    let notifyChannels = [];

    function loadNotifyChannels(jsonStr) {
        try {
            notifyChannels = jsonStr ? JSON.parse(jsonStr) : [];
        } catch(e) {
            notifyChannels = [];
        }
        renderNotifyChannels();
    }

    function getNotifyChannelsJson() {
        return JSON.stringify(notifyChannels);
    }

    function renderNotifyChannels() {
        const container = document.getElementById('notify-channels-list');
        if (!notifyChannels || notifyChannels.length === 0) {
            container.innerHTML = `
                <div class="text-center py-6 text-gray-400 text-[12px]">
                    <i class="fa-solid fa-bullhorn text-2xl mb-2 opacity-50"></i>
                    <div>暂无频道配置,点击上方按钮添加</div>
                </div>
            `;
            return;
        }

        container.innerHTML = notifyChannels.map((ch, idx) => `
            <div class="p-4 bg-gray-50 dark:bg-black/20 rounded-xl border border-gray-100 dark:border-white/5">
                <div class="flex flex-wrap items-center gap-3 mb-3">
                    <input type="text" value="${escapeHtml(ch.chat_id || '')}"
                        onchange="updateChannel(${idx}, 'chat_id', this.value)"
                        placeholder="频道 ID 或 @用户名"
                        class="flex-1 min-w-[200px] px-3 py-2 rounded-lg bg-white dark:bg-[#1C1C1E] border border-gray-200 dark:border-white/5 text-[12px] font-mono">
                    <input type="text" value="${escapeHtml(ch.name || '')}"
                        onchange="updateChannel(${idx}, 'name', this.value)"
                        placeholder="频道名称"
                        class="w-32 px-3 py-2 rounded-lg bg-white dark:bg-[#1C1C1E] border border-gray-200 dark:border-white/5 text-[12px]">
                    <label class="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" ${ch.enabled !== false ? 'checked' : ''}
                            onchange="updateChannel(${idx}, 'enabled', this.checked)"
                            class="w-4 h-4 rounded text-green-500 focus:ring-green-500">
                        <span class="text-[11px] text-gray-600 dark:text-gray-400">启用</span>
                    </label>
                    <button onclick="testChannel(${idx})" class="px-3 py-1.5 bg-blue-50 dark:bg-blue-500/10 text-blue-600 dark:text-blue-400 rounded-lg text-[11px] font-medium hover:bg-blue-100 dark:hover:bg-blue-500/20 transition-all">
                        <i class="fa-solid fa-paper-plane mr-1"></i>测试
                    </button>
                    <button onclick="removeChannel(${idx})" class="px-3 py-1.5 bg-rose-50 dark:bg-rose-500/10 text-rose-600 dark:text-rose-400 rounded-lg text-[11px] font-medium hover:bg-rose-100 dark:hover:bg-rose-500/20 transition-all">
                        <i class="fa-solid fa-trash mr-1"></i>删除
                    </button>
                </div>
                <div class="flex flex-wrap items-center gap-3">
                    <span class="text-[11px] text-gray-500 dark:text-gray-400">通知类型:</span>
                    <label class="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" ${(ch.notify_types || []).includes('movie') ? 'checked' : ''}
                            onchange="toggleChannelType(${idx}, 'movie', this.checked)"
                            class="w-4 h-4 rounded text-amber-500 focus:ring-amber-500">
                        <span class="text-[11px] text-gray-600 dark:text-gray-400">🎬 电影</span>
                    </label>
                    <label class="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" ${(ch.notify_types || []).includes('series') ? 'checked' : ''}
                            onchange="toggleChannelType(${idx}, 'series', this.checked)"
                            class="w-4 h-4 rounded text-amber-500 focus:ring-amber-500">
                        <span class="text-[11px] text-gray-600 dark:text-gray-400">📺 剧集</span>
                    </label>
                    <label class="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" ${(ch.notify_types || []).includes('episode') ? 'checked' : ''}
                            onchange="toggleChannelType(${idx}, 'episode', this.checked)"
                            class="w-4 h-4 rounded text-amber-500 focus:ring-amber-500">
                        <span class="text-[11px] text-gray-600 dark:text-gray-400">🎞️ 单集</span>
                    </label>
                </div>
            </div>
        `).join('');
    }

    function addNotifyChannel() {
        notifyChannels.push({
            chat_id: '',
            name: '',
            enabled: true,
            notify_types: ['movie', 'series', 'episode']
        });
        renderNotifyChannels();
    }

    function updateChannel(idx, key, value) {
        if (notifyChannels[idx]) {
            notifyChannels[idx][key] = value;
        }
    }

    function toggleChannelType(idx, type, checked) {
        if (!notifyChannels[idx]) return;
        if (!notifyChannels[idx].notify_types) {
            notifyChannels[idx].notify_types = [];
        }
        if (checked && !notifyChannels[idx].notify_types.includes(type)) {
            notifyChannels[idx].notify_types.push(type);
        } else if (!checked) {
            notifyChannels[idx].notify_types = notifyChannels[idx].notify_types.filter(t => t !== type);
        }
    }

    async function removeChannel(idx) {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '确认删除',
            message: '确定删除此频道配置?',
            confirmText: '确定'
        });
        if (confirmed) {
            notifyChannels.splice(idx, 1);
            renderNotifyChannels();
        }
    }

    async function testChannel(idx) {
        const ch = notifyChannels[idx];
        if (!ch || !ch.chat_id) {
            showToast('warning', '提示', '请先填写频道 ID');
            return;
        }

        try {
            const res = await fetch('/api/bot/test_channel', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({ chat_id: ch.chat_id, name: ch.name })
            });
            const json = await res.json();
            if (json.status === 'success') {
                showToast('success', '测试成功', json.message);
            } else {
                showToast('error', '测试失败', json.message);
            }
        } catch(e) {
            showToast('error', '网络错误', '请稍后重试');
        }
    }

    // ==================== 群聊通知管理 ====================
    let notifyGroups = [];

    function loadNotifyGroups(jsonStr) {
        try {
            notifyGroups = jsonStr ? JSON.parse(jsonStr) : [];
        } catch(e) {
            notifyGroups = [];
        }
        renderNotifyGroups();
    }

    function getNotifyGroupsJson() {
        return JSON.stringify(notifyGroups);
    }

    function renderNotifyGroups() {
        const container = document.getElementById('notify-groups-list');
        if (!notifyGroups || notifyGroups.length === 0) {
            container.innerHTML = `
                <div class="text-center py-6 text-gray-400 text-[12px]">
                    <i class="fa-solid fa-users text-2xl mb-2 opacity-50"></i>
                    <div>暂无群聊配置,点击上方按钮添加</div>
                </div>
            `;
            return;
        }

        container.innerHTML = notifyGroups.map((g, idx) => `
            <div class="p-4 bg-gray-50 dark:bg-black/20 rounded-xl border border-gray-100 dark:border-white/5">
                <div class="flex flex-wrap items-center gap-3">
                    <input type="text" value="${escapeHtml(g.chat_id || '')}"
                        onchange="updateNotifyGroup(${idx}, 'chat_id', this.value)"
                        placeholder="群 ID (如 -100123456)"
                        class="flex-1 min-w-[200px] px-3 py-2 rounded-lg bg-white dark:bg-[#1C1C1E] border border-gray-200 dark:border-white/5 text-[12px] font-mono">
                    <input type="text" value="${escapeHtml(g.name || '')}"
                        onchange="updateNotifyGroup(${idx}, 'name', this.value)"
                        placeholder="群名称"
                        class="w-32 px-3 py-2 rounded-lg bg-white dark:bg-[#1C1C1E] border border-gray-200 dark:border-white/5 text-[12px]">
                    <label class="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" ${g.enabled !== false ? 'checked' : ''}
                            onchange="updateNotifyGroup(${idx}, 'enabled', this.checked)"
                            class="w-4 h-4 rounded text-green-500 focus:ring-green-500">
                        <span class="text-[11px] text-gray-600 dark:text-gray-400">启用</span>
                    </label>
                    <button onclick="removeNotifyGroup(${idx})" class="px-3 py-1.5 bg-rose-50 dark:bg-rose-500/10 text-rose-600 dark:text-rose-400 rounded-lg text-[11px] font-medium hover:bg-rose-100 dark:hover:bg-rose-500/20 transition-all">
                        <i class="fa-solid fa-trash mr-1"></i>删除
                    </button>
                </div>
            </div>
        `).join('');
    }

    function addNotifyGroup() {
        notifyGroups.push({
            chat_id: '',
            name: '',
            enabled: true
        });
        renderNotifyGroups();
    }

    function updateNotifyGroup(idx, key, value) {
        if (notifyGroups[idx]) {
            notifyGroups[idx][key] = value;
        }
    }

    async function removeNotifyGroup(idx) {
        const confirmed = await showConfirm({
            type: 'warning',
            title: '确认删除',
            message: '确定删除此群聊配置?',
            confirmText: '确定'
        });
        if (confirmed) {
            notifyGroups.splice(idx, 1);
            renderNotifyGroups();
        }
    }

    Promise.all([init(), loadBlacklist()]);

    // ========== 开放注册开关变化 ==========
    async function onOpenRegChange() {
        const isOpen = document.getElementById('user_bot_open_reg').checked;
        const notifyUser = document.getElementById('user_bot_open_reg_notify_user').checked;
        const notifyGroup = document.getElementById('user_bot_open_reg_notify_group').checked;

        // 如果关闭了开放注册,或者没有开启任何通知,则不发送
        if (!notifyUser && !notifyGroup) return;

        // 先保存配置
        await saveConfig();

        // 发送通知
        try {
            const res = await fetch('/api/bot/open_reg_notify', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({ is_open: isOpen })
            });
            const json = await res.json();
            if (json.status === 'success') {
                console.log('开放注册通知已发送');
            }
        } catch(e) {
            console.error('发送开放注册通知失败', e);
        }
    }

    // ========== 浮动保存按钮 ==========
    const floatingBtn = document.getElementById('floating-save-btn');
    const topBtn = document.getElementById('top-save-btn');
    if (floatingBtn && topBtn) {
        const observer = new IntersectionObserver((entries) => {
            entries.forEach(entry => {
                if (entry.isIntersecting) {
                    floatingBtn.classList.remove('opacity-100', 'translate-y-0', 'pointer-events-auto');
                    floatingBtn.classList.add('opacity-0', 'translate-y-4', 'pointer-events-none');
                } else {
                    floatingBtn.classList.remove('opacity-0', 'translate-y-4', 'pointer-events-none');
                    floatingBtn.classList.add('opacity-100', 'translate-y-0', 'pointer-events-auto');
                }
            });
        }, { threshold: 0 });
        observer.observe(topBtn);
    }
