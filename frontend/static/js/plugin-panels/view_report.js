    // 观影报告面板
    // ==========================================
    let viewReportCurrentType = 'daily';
    let viewReportConfigCache = {};

    function openViewReportPanel() {
        const modal = document.getElementById('view-report-panel-modal');
        const content = document.getElementById('view-report-panel-content');
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
        viewReportLoadConfig('daily');
    }

    function closeViewReportPanel() {
        const modal = document.getElementById('view-report-panel-modal');
        const content = document.getElementById('view-report-panel-content');
        modal.classList.add('opacity-0'); content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    function viewReportNormalizeTheme(theme) {
        return theme === 'magazine' ? 'waterfall' : (theme || 'cinema');
    }

    function viewReportRenderThemeSelection(theme) {
        const selectedTheme = viewReportNormalizeTheme(theme);
        document.querySelectorAll('[data-view-report-theme]').forEach(option => {
            const selected = option.dataset.viewReportTheme === selectedTheme;
            option.classList.toggle('border-brand-500', selected);
            option.classList.toggle('ring-2', selected);
            option.classList.toggle('ring-brand-500/20', selected);
            option.setAttribute('aria-pressed', selected ? 'true' : 'false');
        });
    }

    async function viewReportSelectTheme(theme) {
        const themeInput = document.getElementById('view-report-theme');
        const selectedTheme = viewReportNormalizeTheme(theme);
        if (!themeInput || themeInput.value === selectedTheme) return;
        themeInput.value = selectedTheme;
        viewReportRenderThemeSelection(selectedTheme);
        await viewReportSaveConfig();
        viewReportRefreshPreview();
    }

    function viewReportSwitchTab(type) {
        viewReportCurrentType = type;
        // 更新 tab 样式
        ['daily', 'weekly', 'monthly'].forEach(t => {
            const tab = document.getElementById(`view-report-tab-${t}`);
            if (t === type) {
                tab.className = 'px-5 py-2.5 text-[13px] font-bold rounded-t-lg transition-colors bg-brand-500 text-white';
            } else {
                tab.className = 'px-5 py-2.5 text-[13px] font-bold rounded-t-lg transition-colors text-gray-500 hover:text-gray-700 dark:hover:text-gray-300';
            }
        });
        // 🔥 强制从服务器重新加载配置，不使用本地缓存
        viewReportLoadConfig(type);
    }

    async function viewReportLoadConfig(type) {
        try {
            const res = await fetch(`/api/plugins/view_report/report_config/${type}?t=${Date.now()}`);
            const data = await res.json();

            if (!res.ok || !(data.status === 'success' || data.success)) {
                console.error('加载配置失败:', data.message || data.error);
                showToast('error', '加载失败', data.message || data.error || '无法读取观影报告配置');
                return;
            }

            const values = data.data.values || {};
            viewReportConfigCache[type] = values;

            // 更新统计范围选项
            const periodSelect = document.getElementById('view-report-period');
            const periodOptions = {
                'daily': [{value: 'yesterday', label: '昨天'}, {value: 'today', label: '今天'}],
                'weekly': [{value: 'last_week', label: '上周'}, {value: 'this_week', label: '本周'}],
                'monthly': [{value: 'last_month', label: '上月'}, {value: 'this_month', label: '本月'}]
            };
            periodSelect.innerHTML = periodOptions[type].map(o =>
                `<option value="${o.value}" ${values[`${type}_period`] === o.value ? 'selected' : ''}>${o.label}</option>`
            ).join('');

            // 更新时间选择器
            const hourSelect = document.getElementById('view-report-hour');
            const minuteSelect = document.getElementById('view-report-minute');

            const cron = values[`${type}_cron`] || (type === 'daily' ? '0 9 * * *' : type === 'weekly' ? '0 9 * * 1' : '0 9 1 * *');
            const cronParts = cron.split(' ');
            const minute = cronParts[0] || '0';
            const hour = cronParts[1] || '9';

            // 🔥 先移除 onchange 事件，防止设置时触发保存
            hourSelect.onchange = null;
            minuteSelect.onchange = null;

            // 生成小时和分钟选项（用 selected 属性，和其他插件保持一致）
            const hourInt = parseInt(hour);
            const minuteInt = Math.floor(parseInt(minute) / 5) * 5;

            let hourHtml = '';
            for (let h = 0; h < 24; h++) {
                const selected = h === hourInt ? ' selected' : '';
                hourHtml += `<option value="${h}"${selected}>${h.toString().padStart(2, '0')}</option>`;
            }
            hourSelect.innerHTML = hourHtml;

            let minuteHtml = '';
            for (let m = 0; m < 60; m += 5) {
                const selected = m === minuteInt ? ' selected' : '';
                minuteHtml += `<option value="${m}"${selected}>${m.toString().padStart(2, '0')}</option>`;
            }
            minuteSelect.innerHTML = minuteHtml;

            // 🔥 恢复 onchange 事件
            hourSelect.onchange = viewReportSaveConfig;
            minuteSelect.onchange = viewReportSaveConfig;

            // 更新渠道选择
            let channels;
            const channelsVal = values[`${type}_channels`] || 'telegram,wecom';
            if (Array.isArray(channelsVal)) {
                channels = channelsVal.map(s => String(s).trim()).filter(Boolean);
            } else if (typeof channelsVal === 'string') {
                channels = channelsVal.split(',');
            } else {
                channels = ['telegram', 'wecom'];
            }
            document.getElementById('view-report-channel-tg').checked = channels.includes('telegram');
            document.getElementById('view-report-channel-wecom').checked = channels.includes('wecom');

            // 更新开关
            document.getElementById('view-report-enabled').checked = values[`${type}_enabled`] === true || values[`${type}_enabled`] === 'true';
            document.getElementById('view-report-poster').checked = values[`${type}_poster`] !== false;
            document.getElementById('view-report-push-channels').checked = values[`${type}_push_channels`] === true;
            document.getElementById('view-report-push-groups').checked = values[`${type}_push_groups`] === true;
            document.getElementById('view-report-show-stats').checked = values[`${type}_show_stats`] !== false;
            document.getElementById('view-report-show-users').checked = values[`${type}_show_top_users`] !== false;
            document.getElementById('view-report-show-tv').checked = values[`${type}_show_top_tv`] !== false;
            document.getElementById('view-report-show-movies').checked = values[`${type}_show_top_movies`] !== false;

            // 更新主题选择
            const selectedTheme = viewReportNormalizeTheme(values[`${type}_theme`]);
            document.getElementById('view-report-theme').value = selectedTheme;
            viewReportRenderThemeSelection(selectedTheme);

            // 日均播放（仅周报/月报）
            const avgRow = document.getElementById('view-report-avg-daily-row');
            if (type === 'weekly' || type === 'monthly') {
                avgRow.classList.remove('hidden');
                document.getElementById('view-report-show-avg').checked = values[`${type}_show_avg_daily`] !== false;
            } else {
                avgRow.classList.add('hidden');
            }

            // 自动刷新预览
            viewReportRefreshPreview();

        } catch (e) {
            console.error('加载配置失败:', e);
        }
    }

    async function viewReportSaveConfig() {
        const type = viewReportCurrentType;
        const hour = document.getElementById('view-report-hour').value;
        const minute = document.getElementById('view-report-minute').value;

        // 构建 cron 表达式
        let cron = `${minute} ${hour} * * *`;
        if (type === 'weekly') {
            cron = `${minute} ${hour} * * 1`; // 每周一
        } else if (type === 'monthly') {
            cron = `${minute} ${hour} 1 * *`; // 每月1日
        }

        // 构建渠道
        const channels = [];
        if (document.getElementById('view-report-channel-tg').checked) channels.push('telegram');
        if (document.getElementById('view-report-channel-wecom').checked) channels.push('wecom');

        const config = {
            [`${type}_enabled`]: document.getElementById('view-report-enabled').checked,
            [`${type}_period`]: document.getElementById('view-report-period').value,
            [`${type}_cron`]: cron,
            [`${type}_poster`]: document.getElementById('view-report-poster').checked,
            [`${type}_theme`]: document.getElementById('view-report-theme').value,
            [`${type}_channels`]: channels.join(','),
            [`${type}_push_channels`]: document.getElementById('view-report-push-channels').checked,
            [`${type}_push_groups`]: document.getElementById('view-report-push-groups').checked,
            [`${type}_show_stats`]: document.getElementById('view-report-show-stats').checked,
            [`${type}_show_top_users`]: document.getElementById('view-report-show-users').checked,
            [`${type}_show_top_tv`]: document.getElementById('view-report-show-tv').checked,
            [`${type}_show_top_movies`]: document.getElementById('view-report-show-movies').checked,
        };

        if (type === 'weekly' || type === 'monthly') {
            config[`${type}_show_avg_daily`] = document.getElementById('view-report-show-avg').checked;
        }

        const res = await fetch(`/api/plugins/view_report/report_config/${encodeURIComponent(type)}`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(config)
        });
        const data = await res.json();
        if (!res.ok || !(data.status === 'success' || data.success)) {
            const errMsg = data.message || data.msg || data.error || '保存失败';
            showToast('error', '保存失败', errMsg);
            throw new Error(errMsg);
        }
        viewReportConfigCache[type] = { ...viewReportConfigCache[type], ...config };
    }

    async function viewReportRefreshPreview() {
        const type = viewReportCurrentType;
        const theme = document.getElementById('view-report-theme').value;
        const textEl = document.getElementById('view-report-text-preview');
        const posterEl = document.getElementById('view-report-poster-preview');

        textEl.innerHTML = '<div class="text-center py-8"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载中...</div>';
        posterEl.innerHTML = '<div class="text-center py-8"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载中...</div>';

        try {
            // 并行加载文字和海报预览
            const [textRes] = await Promise.all([
                fetch(`/api/plugins/view_report/preview/${type}`)
            ]);

            const textData = await textRes.json();
            if (textRes.ok && (textData.success || textData.status === 'success') && textData.data) {
                textEl.innerHTML = `<div class="whitespace-pre-wrap">${escapeHtml(textData.data.text) || '暂无数据'}</div>`;
            } else {
                textEl.innerHTML = `<div class="text-center text-gray-400 py-8">${escapeHtml(textData.message || textData.error) || '暂无数据'}</div>`;
            }

            // 海报预览（添加主题参数）
            posterEl.innerHTML = `<img loading="lazy" decoding="async" src="/api/plugins/view_report/preview/${encodeURIComponent(type)}/poster?theme=${encodeURIComponent(theme)}&t=${Date.now()}" class="max-w-full max-h-[300px] rounded-xl shadow-lg" onerror="this.parentElement.innerHTML='<div class=\\'text-center text-gray-400 py-8\\'>海报生成失败</div>'">`;

        } catch (e) {
            textEl.innerHTML = `<div class="text-center text-red-500 py-8">加载失败: ${escapeHtml(e.message)}</div>`;
            posterEl.innerHTML = '<div class="text-center text-gray-400 py-8">加载失败</div>';
        }
    }

    async function viewReportSaveConfigWithFeedback() {
        const btn = document.getElementById('view-report-save-btn');
        const originalHtml = btn.innerHTML;

        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 保存中...';
        btn.disabled = true;

        try {
            await viewReportSaveConfig();
            btn.innerHTML = '<i class="fa-solid fa-check"></i> 已保存';
            btn.classList.remove('from-emerald-500', 'to-teal-500');
            btn.classList.add('from-green-500', 'to-emerald-500');
            setTimeout(() => {
                btn.innerHTML = originalHtml;
                btn.classList.remove('from-green-500', 'to-emerald-500');
                btn.classList.add('from-emerald-500', 'to-teal-500');
                btn.disabled = false;
            }, 2000);
        } catch (e) {
            btn.innerHTML = '<i class="fa-solid fa-xmark"></i> 保存失败';
            btn.classList.remove('from-emerald-500', 'to-teal-500');
            btn.classList.add('from-red-500', 'to-rose-500');
            setTimeout(() => {
                btn.innerHTML = originalHtml;
                btn.classList.remove('from-red-500', 'to-rose-500');
                btn.classList.add('from-emerald-500', 'to-teal-500');
                btn.disabled = false;
            }, 2000);
        }
    }

    async function viewReportSendNow() {
        const type = viewReportCurrentType;
        const btn = document.getElementById('view-report-send-btn');
        const originalHtml = btn.innerHTML;

        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 发送中...';
        btn.disabled = true;

        try {
            const res = await fetch(`/api/plugins/view_report/send/${encodeURIComponent(type)}`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ dry_run: false })
            });
            const data = await res.json();

            if (res.ok && (data.success || data.status === 'success')) {
                btn.innerHTML = data.dry_run
                    ? '<i class="fa-solid fa-eye"></i> 演练完成'
                    : '<i class="fa-solid fa-check"></i> 发送成功';
                btn.classList.remove('from-brand-500', 'to-purple-500');
                btn.classList.add('from-emerald-500', 'to-green-500');
                if (data.dry_run) {
                    showToast('info', 'Dry-Run 演练预览', '当前为演练模式，已生成报告但未实际推送');
                }
                setTimeout(() => {
                    btn.innerHTML = originalHtml;
                    btn.classList.remove('from-emerald-500', 'to-green-500');
                    btn.classList.add('from-brand-500', 'to-purple-500');
                    btn.disabled = false;
                }, 2000);
            } else {
                showToast('error', '发送失败', data.message || data.msg || data.error || '请稍后重试');
                btn.innerHTML = originalHtml;
                btn.disabled = false;
            }
        } catch (e) {
            showToast('error', '发送失败', e.message || '请稍后重试');
            btn.innerHTML = originalHtml;
            btn.disabled = false;
        }
    }

    document.addEventListener('keydown', e => {
        if (e.key === 'Escape') {
            const modal = document.getElementById('view-report-panel-modal');
            if (modal && !modal.classList.contains('hidden')) closeViewReportPanel();
        }
    });

window.PluginPanelLoader.register('view_report', { open: window.openViewReportPanel });
