    // ==========================================
    // Emby 自动重启面板
    // ==========================================
    let embyrestartCurrentMode = 'daily';
    let embyrestartSelectedWeekdays = [];
    let embyrestartServers = [];
    let embyrestartEditingIndex = -1;
    let embyrestartDefaultHost = '';
    let embyrestartDefaultKey = '';

    function openEmbyRestartPanel() {
        const modal = document.getElementById('embyrestart-panel-modal');
        const content = document.getElementById('embyrestart-panel-content');
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
        loadEmbyRestartConfig();
        loadEmbyDefaultSettings();
    }

    async function loadEmbyDefaultSettings() {
        try {
            const res = await fetch('/api/settings');
            const data = await res.json();
            if (data.status === 'success') {
                embyrestartDefaultHost = data.data?.emby_host || '';
                embyrestartDefaultKey = data.data?.emby_api_key || '';
            }
        } catch (e) { console.warn('加载默认设置失败:', e); }
    }

    function closeEmbyRestartPanel() {
        const modal = document.getElementById('embyrestart-panel-modal');
        const content = document.getElementById('embyrestart-panel-content');
        modal.classList.add('opacity-0'); content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    async function loadEmbyRestartConfig() {
        try {
            const res = await fetch('/api/plugins/emby_restart/config');
            const data = await res.json();
            if (data.status === 'success') {
                const v = data.data.values || {};
                const enabled = v.restart_mode && v.restart_mode !== 'disabled';
                document.getElementById('embyrestart-schedule-enabled').checked = enabled;

                embyrestartCurrentMode = v.restart_mode || 'daily';
                selectEmbyRestartMode(embyrestartCurrentMode);

                document.getElementById('embyrestart-time').value = v.restart_time || '04:00';
                document.getElementById('embyrestart-interval').value = v.interval_days || '3';
                document.getElementById('embyrestart-cron').value = v.restart_cron || '0 4 * * *';

                embyrestartSelectedWeekdays = (v.restart_weekdays || '').split(',').filter(w => w);
                document.querySelectorAll('.embyrestart-weekday-btn').forEach(btn => {
                    const day = btn.dataset.day;
                    if (embyrestartSelectedWeekdays.includes(day)) {
                        btn.classList.add('bg-purple-500', 'text-white');
                        btn.classList.remove('bg-gray-100', 'dark:bg-[#2C2C2E]', 'text-gray-600', 'dark:text-gray-400');
                    }
                });

                embyrestartServers = v.servers || [];
                renderEmbyRestartServers();

                toggleEmbyRestartSchedule();

                // 如果是 cron 模式，触发解释
                if (embyrestartCurrentMode === 'cron') {
                    explainCron();
                }
            }
            loadEmbyRestartStatus();
            loadEmbyRestartHistory();
        } catch (e) {
            console.error('加载配置失败:', e);
        }
    }

    async function loadEmbyRestartStatus() {
        try {
            const res = await fetch('/api/plugins/emby_restart/status');
            const data = await res.json();
            if (data.success) {
                document.getElementById('embyrestart-last-time').textContent = data.data.last_restart || '从未重启';
            }
        } catch (e) { console.warn('加载重启状态失败:', e); }
    }

    async function loadEmbyRestartHistory() {
        try {
            const res = await fetch('/api/plugins/emby_restart/history');
            const data = await res.json();
            if (data.success && data.data.length > 0) {
                document.getElementById('embyrestart-history-count').textContent = `${data.data.length} 条记录`;
                document.getElementById('embyrestart-history').innerHTML = data.data.map(item => `
                    <div class="flex items-center justify-between py-2 px-3 rounded-lg ${item.success ? 'bg-green-50 dark:bg-green-900/10' : 'bg-red-50 dark:bg-red-900/10'}">
                        <span class="text-[11px] font-medium text-gray-700 dark:text-gray-300">${item.time}</span>
                        <span class="text-[10px] ${item.success ? 'text-green-600' : 'text-red-600'}">${escapeHtml(item.detail || (item.success ? '成功' : '失败'))}</span>
                    </div>
                `).join('');
            }
        } catch (e) { console.warn('加载重启历史失败:', e); }
    }

    function renderEmbyRestartServers() {
        const container = document.getElementById('embyrestart-servers-list');
        if (embyrestartServers.length === 0) {
            container.innerHTML = '<div class="text-center py-4 text-gray-400 text-[11px]">暂无服务器，点击添加</div>';
            return;
        }

        container.innerHTML = embyrestartServers.map((s, i) => `
            <div class="flex items-center gap-2 p-3 rounded-lg bg-white dark:bg-gray-800 border border-gray-200 dark:border-gray-700">
                <div class="flex-1 min-w-0">
                    <div class="text-[12px] font-bold text-gray-800 dark:text-gray-200">${escapeHtml(s.name || '未命名')}</div>
                    <div class="text-[10px] text-gray-500 truncate">${escapeHtml(s.host)}</div>
                </div>
                <button data-idx="${i}" onclick="restartSingleEmbyServer(this.dataset.idx)" class="text-[11px] text-orange-500 hover:text-orange-600 px-2 py-1 rounded hover:bg-orange-50 dark:hover:bg-orange-900/20 transition-colors" title="重启此服务器">
                    <i class="fa-solid fa-rotate"></i>
                </button>
                <button data-idx="${i}" onclick="editEmbyRestartServer(+this.dataset.idx)" class="text-[11px] text-blue-500 hover:text-blue-600 px-2 py-1">
                    <i class="fa-solid fa-pen"></i>
                </button>
                <button data-idx="${i}" onclick="removeEmbyRestartServer(+this.dataset.idx)" class="text-[11px] text-red-500 hover:text-red-600 px-2 py-1">
                    <i class="fa-solid fa-trash"></i>
                </button>
            </div>
        `).join('');
    }

    async function restartSingleEmbyServer(index) {
        const s = embyrestartServers[index];
        const confirmed = await showConfirm({type: 'warning', title: '重启服务器', message: `确定要重启服务器 [${escapeHtml(s.name)}] 吗？`, confirmText: '重启'});
        if (!confirmed) return;

        try {
            const res = await fetch('/api/plugins/emby_restart/restart_single', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ index })
            });
            const data = await res.json();
            if (data.success) {
                showToast('success', '重启成功', `服务器 [${escapeHtml(s.name)}] 已发送重启命令`);
                setTimeout(() => { loadEmbyRestartStatus(); loadEmbyRestartHistory(); }, 2000);
            } else {
                showToast('error', '重启失败', data.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '重启失败', e.message);
        }
    }

    function addEmbyRestartServer() {
        embyrestartEditingIndex = -1;
        document.getElementById('embyrestart-add-title').textContent = '添加 Emby 服务器';
        document.getElementById('embyrestart-add-name').value = '';
        document.getElementById('embyrestart-add-host').value = '';
        document.getElementById('embyrestart-add-key').value = '';
        document.getElementById('embyrestart-add-use-default').checked = false;

        document.getElementById('embyrestart-add-modal').classList.remove('hidden');
        document.getElementById('embyrestart-add-modal').classList.add('flex');
    }

    function editEmbyRestartServer(index) {
        embyrestartEditingIndex = index;
        const s = embyrestartServers[index];
        document.getElementById('embyrestart-add-title').textContent = '编辑 Emby 服务器';
        document.getElementById('embyrestart-add-name').value = s.name || '';
        document.getElementById('embyrestart-add-host').value = s.host || '';
        document.getElementById('embyrestart-add-key').value = s.api_key || '';
        document.getElementById('embyrestart-add-use-default').checked = false;

        document.getElementById('embyrestart-add-modal').classList.remove('hidden');
        document.getElementById('embyrestart-add-modal').classList.add('flex');
    }

    function closeEmbyRestartAddModal() {
        document.getElementById('embyrestart-add-modal').classList.add('hidden');
        document.getElementById('embyrestart-add-modal').classList.remove('flex');
    }

    function confirmEmbyRestartAdd() {
        const name = document.getElementById('embyrestart-add-name').value.trim();
        let host = document.getElementById('embyrestart-add-host').value.trim();
        let api_key = document.getElementById('embyrestart-add-key').value.trim();

        // 如果勾选使用默认值，填充系统设置
        if (document.getElementById('embyrestart-add-use-default').checked) {
            if (!host) host = embyrestartDefaultHost;
            if (!api_key) api_key = embyrestartDefaultKey;
        }

        if (!name) {
            showToast('warning', '提示', '请输入服务器名称');
            return;
        }
        if (!host) {
            showToast('warning', '提示', '请输入 Emby 地址');
            return;
        }
        if (!api_key) {
            showToast('warning', '提示', '请输入 API Key');
            return;
        }

        const server = { name, host, api_key };

        if (embyrestartEditingIndex >= 0) {
            embyrestartServers[embyrestartEditingIndex] = server;
        } else {
            embyrestartServers.push(server);
        }

        renderEmbyRestartServers();
        closeEmbyRestartAddModal();
    }

    async function removeEmbyRestartServer(index) {
        const confirmed = await showConfirm({type: 'warning', title: '删除服务器', message: '确定删除该服务器？', confirmText: '删除'});
        if (confirmed) {
            embyrestartServers.splice(index, 1);
            renderEmbyRestartServers();
        }
    }

    function toggleEmbyRestartSchedule() {
        const enabled = document.getElementById('embyrestart-schedule-enabled').checked;
        document.getElementById('embyrestart-schedule-settings').classList.toggle('hidden', !enabled);
    }

    async function explainCron() {
        const expr = document.getElementById('embyrestart-cron').value.trim();
        const explainEl = document.getElementById('embyrestart-cron-explain');

        if (!expr) {
            explainEl.textContent = '';
            return;
        }

        try {
            const res = await fetch(`/api/plugins/emby_restart/cron_explain?expr=${encodeURIComponent(expr)}`);
            const data = await res.json();
            if (data.success) {
                explainEl.innerHTML = `<i class="fa-solid fa-check-circle mr-1"></i>${escapeHtml(data.description)}<br><span class="text-gray-400">下次运行: ${escapeHtml(data.next_runs[0])}</span>`;
            } else {
                explainEl.innerHTML = `<span class="text-red-500"><i class="fa-solid fa-exclamation-circle mr-1"></i>${escapeHtml(data.message)}</span>`;
            }
        } catch (e) {
            explainEl.textContent = '';
        }
    }

    function selectEmbyRestartMode(mode) {
        embyrestartCurrentMode = mode;
        document.querySelectorAll('.embyrestart-mode-btn').forEach(btn => {
            if (btn.dataset.mode === mode) {
                btn.classList.add('bg-purple-500', 'text-white');
                btn.classList.remove('bg-gray-100', 'dark:bg-[#2C2C2E]', 'text-gray-600', 'dark:text-gray-400');
            } else {
                btn.classList.remove('bg-purple-500', 'text-white');
                btn.classList.add('bg-gray-100', 'dark:bg-[#2C2C2E]', 'text-gray-600', 'dark:text-gray-400');
            }
        });

        document.getElementById('embyrestart-interval-row').classList.toggle('hidden', mode !== 'interval');
        document.getElementById('embyrestart-weekdays-row').classList.toggle('hidden', mode !== 'weekly');
        document.getElementById('embyrestart-cron-row').classList.toggle('hidden', mode !== 'cron');
        document.getElementById('embyrestart-time-row').classList.toggle('hidden', mode === 'cron');
    }

    function toggleEmbyRestartWeekday(btn, day) {
        const idx = embyrestartSelectedWeekdays.indexOf(day);
        if (idx > -1) {
            embyrestartSelectedWeekdays.splice(idx, 1);
            btn.classList.remove('bg-purple-500', 'text-white');
            btn.classList.add('bg-gray-100', 'dark:bg-[#2C2C2E]', 'text-gray-600', 'dark:text-gray-400');
        } else {
            embyrestartSelectedWeekdays.push(day);
            btn.classList.add('bg-purple-500', 'text-white');
            btn.classList.remove('bg-gray-100', 'dark:bg-[#2C2C2E]', 'text-gray-600', 'dark:text-gray-400');
        }
    }

    async function doEmbyRestart() {
        if (embyrestartServers.length === 0) {
            showToast('warning', '提示', '请先添加 Emby 服务器');
            return;
        }
        const confirmed = await showConfirm({type: 'warning', title: '批量重启', message: `确定要重启全部 ${embyrestartServers.length} 台 Emby 服务器吗？`, confirmText: '重启'});
        if (!confirmed) return;

        const btn = document.getElementById('embyrestart-btn');
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 重启中...';
        btn.disabled = true;

        try {
            const res = await fetch('/api/plugins/emby_restart/restart', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ confirm: true })
            });
            const data = await res.json();
            if (data.success) {
                showToast('success', '重启成功', data.message || '重启命令已发送');
                setTimeout(() => { loadEmbyRestartStatus(); loadEmbyRestartHistory(); }, 2000);
            } else {
                showToast('error', '重启失败', data.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '重启失败', e.message);
        } finally {
            btn.innerHTML = '<i class="fa-solid fa-rotate"></i> 立即重启全部服务器';
            btn.disabled = false;
        }
    }

    async function saveEmbyRestartConfig() {
        if (embyrestartServers.length === 0) {
            showToast('warning', '提示', '请至少添加一台 Emby 服务器');
            return;
        }

        const enabled = document.getElementById('embyrestart-schedule-enabled').checked;
        const config = {
            restart_mode: enabled ? embyrestartCurrentMode : 'disabled',
            restart_time: document.getElementById('embyrestart-time').value,
            interval_days: document.getElementById('embyrestart-interval').value,
            restart_weekdays: embyrestartSelectedWeekdays.join(','),
            restart_cron: document.getElementById('embyrestart-cron').value,
            servers: embyrestartServers
        };

        try {
            const res = await fetch('/api/plugins/emby_restart/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(config)
            });
            const data = await res.json();
            if (data.status === 'success') {
                showToast('success', '保存成功', '配置已更新');
            } else {
                showToast('error', '保存失败', data.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '保存失败', e.message);
        }
    }

    function toggleEmbyRestartDeploySettings() {
        // 不再需要
    }


window.PluginPanelLoader.register('emby_restart', { open: window.openEmbyRestartPanel });
