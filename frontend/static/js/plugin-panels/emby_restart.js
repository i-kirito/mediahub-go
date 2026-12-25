    // ==========================================
    // 媒体服务器自动重启面板（支持 Emby / Jellyfin / FBZ 提示适配）
    // ==========================================
    let embyrestartCurrentMode = 'daily';
    let embyrestartSelectedWeekdays = [];
    let embyrestartServers = [];
    let embyrestartEditingIndex = -1;
    let embyrestartDefaultHost = '';
    let embyrestartDefaultKey = '';
    let embyrestartServerType = 'emby';

    function embyrestartServerLabel(type) {
        if (type === 'jellyfin') return 'Jellyfin';
        if (type === 'fbz') return '飞牛影视 (FBZ)';
        return 'Emby';
    }

    function applyEmbyRestartServerTypeUI(serverType) {
        embyrestartServerType = (serverType || 'emby').toLowerCase();
        const label = embyrestartServerLabel(embyrestartServerType);
        const isFbz = embyrestartServerType === 'fbz';

        const titleEl = document.getElementById('embyrestart-panel-title');
        if (titleEl) titleEl.textContent = isFbz ? '媒体服务器自动重启' : `${label} 自动重启`;

        const serversTitle = document.getElementById('embyrestart-servers-title');
        if (serversTitle) serversTitle.textContent = isFbz ? '自定义 Emby / Jellyfin 服务器' : `${label} 服务器`;

        const hostLabel = document.getElementById('embyrestart-host-label');
        if (hostLabel) hostLabel.textContent = isFbz ? 'Emby / Jellyfin 地址' : `${label} 地址`;

        const useDefaultLabel = document.getElementById('embyrestart-use-default-label');
        if (useDefaultLabel) {
            useDefaultLabel.textContent = isFbz
                ? '使用系统设置的默认地址（注意：FBZ 本身不支持重启 API）'
                : `使用系统设置的 ${label} 地址和 API Key`;
        }

        const fbzBanner = document.getElementById('embyrestart-fbz-banner');
        if (fbzBanner) fbzBanner.classList.toggle('hidden', !isFbz);
    }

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
            const res = await fetch('/api/settings', { cache: 'no-store' });
            if (!res.ok) return;
            const data = await res.json();
            if (data.status === 'success' || data.success) {
                embyrestartDefaultHost = data.data?.emby_host || '';
                embyrestartDefaultKey = data.data?.emby_api_key || '';
                if (data.data?.server_type) {
                    applyEmbyRestartServerTypeUI(data.data.server_type);
                }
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
            const res = await fetch('/api/plugins/emby_restart/config', { cache: 'no-store' });
            const data = await res.json();
            if (res.ok && (data.status === 'success' || data.success)) {
                const v = data.data?.values || {};
                const enabled = Boolean(v.restart_mode && v.restart_mode !== 'disabled');
                document.getElementById('embyrestart-schedule-enabled').checked = enabled;

                embyrestartCurrentMode = v.restart_mode && v.restart_mode !== 'disabled' ? v.restart_mode : 'daily';
                selectEmbyRestartMode(embyrestartCurrentMode);

                document.getElementById('embyrestart-time').value = v.restart_time || '04:00';
                document.getElementById('embyrestart-interval').value = v.interval_days || '3';
                document.getElementById('embyrestart-cron').value = v.restart_cron || '0 4 * * *';

                embyrestartSelectedWeekdays = (v.restart_weekdays || '').split(',').filter(w => w);
                document.querySelectorAll('.embyrestart-weekday-btn').forEach(btn => {
                    const day = btn.dataset.day;
                    const active = embyrestartSelectedWeekdays.includes(day);
                    btn.classList.toggle('bg-purple-500', active);
                    btn.classList.toggle('text-white', active);
                    btn.classList.toggle('bg-gray-100', !active);
                    btn.classList.toggle('dark:bg-[#2C2C2E]', !active);
                    btn.classList.toggle('text-gray-600', !active);
                    btn.classList.toggle('dark:text-gray-400', !active);
                });

                embyrestartServers = Array.isArray(v.servers) ? v.servers : [];
                renderEmbyRestartServers();
                toggleEmbyRestartSchedule();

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
            const res = await fetch('/api/plugins/emby_restart/status', { cache: 'no-store' });
            const data = await res.json();
            if (res.ok && (data.success || data.status === 'success')) {
                const info = data.data || data;
                document.getElementById('embyrestart-last-time').textContent = info.last_restart || '从未重启';
                if (info.server_type || data.server_type) {
                    applyEmbyRestartServerTypeUI(info.server_type || data.server_type);
                }
            }
        } catch (e) { console.warn('加载重启状态失败:', e); }
    }

    async function loadEmbyRestartHistory() {
        try {
            const res = await fetch('/api/plugins/emby_restart/history', { cache: 'no-store' });
            const data = await res.json();
            const list = Array.isArray(data.data) ? data.data : (Array.isArray(data.history) ? data.history : []);
            document.getElementById('embyrestart-history-count').textContent = `${list.length} 条记录`;
            if (res.ok && (data.success || data.status === 'success') && list.length > 0) {
                document.getElementById('embyrestart-history').innerHTML = list.map(item => `
                    <div class="flex items-center justify-between gap-2 py-2 px-3 rounded-lg ${item.success ? 'bg-green-50 dark:bg-green-900/10' : 'bg-red-50 dark:bg-red-900/10'}">
                        <span class="text-[11px] font-medium text-gray-700 dark:text-gray-300 shrink-0">${escapeHtml(item.time || item.created_at || '')}</span>
                        <span class="text-[10px] truncate ${item.success ? 'text-green-600' : 'text-red-600'}">${escapeHtml(item.detail || (item.success ? '成功' : '失败'))}</span>
                    </div>
                `).join('');
            } else {
                document.getElementById('embyrestart-history').innerHTML = '<div class="text-center py-4 text-gray-400 text-[11px]">暂无记录</div>';
            }
        } catch (e) { console.warn('加载重启历史失败:', e); }
    }

    function renderEmbyRestartServers() {
        const container = document.getElementById('embyrestart-servers-list');
        if (!embyrestartServers.length) {
            container.innerHTML = '<div class="text-center py-4 text-gray-400 text-[11px]">暂无服务器，点击添加</div>';
            return;
        }

        container.innerHTML = embyrestartServers.map((s, i) => `
            <div class="flex items-center gap-2 p-3 rounded-lg bg-white dark:bg-gray-800 border border-gray-200 dark:border-gray-700">
                <div class="flex-1 min-w-0">
                    <div class="flex items-center gap-1.5">
                        <span class="text-[12px] font-bold text-gray-800 dark:text-gray-200 truncate">${escapeHtml(s.name || '未命名')}</span>
                        ${s.has_api_key || s.api_key ? '<span class="text-[9px] font-bold text-emerald-600 dark:text-emerald-400 bg-emerald-50 dark:bg-emerald-500/10 px-1.5 py-0.5 rounded">已配密钥</span>' : ''}
                    </div>
                    <div class="text-[10px] text-gray-500 truncate">${escapeHtml(s.host || '')}</div>
                </div>
                <button type="button" data-idx="${i}" onclick="restartSingleEmbyServer(+this.dataset.idx)" class="text-[11px] text-orange-500 hover:text-orange-600 px-2 py-1 rounded hover:bg-orange-50 dark:hover:bg-orange-900/20 transition-colors" title="重启此服务器">
                    <i class="fa-solid fa-rotate"></i>
                </button>
                <button type="button" data-idx="${i}" onclick="editEmbyRestartServer(+this.dataset.idx)" class="text-[11px] text-blue-500 hover:text-blue-600 px-2 py-1">
                    <i class="fa-solid fa-pen"></i>
                </button>
                <button type="button" data-idx="${i}" onclick="removeEmbyRestartServer(+this.dataset.idx)" class="text-[11px] text-red-500 hover:text-red-600 px-2 py-1">
                    <i class="fa-solid fa-trash"></i>
                </button>
            </div>
        `).join('');
    }

    async function restartSingleEmbyServer(index) {
        const s = embyrestartServers[index];
        if (!s) return;
        const confirmed = await showConfirm({
            type: 'warning',
            title: '重启服务器',
            message: `确定要重启服务器 [${s.name || '未命名'}] 吗？`,
            confirmText: '重启'
        });
        if (!confirmed) return;

        try {
            const res = await fetch('/api/plugins/emby_restart/restart_single', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ index, dry_run: false })
            });
            const data = await res.json();
            if (res.ok && (data.success || data.status === 'success')) {
                const title = data.dry_run ? '已演练（Dry-Run）' : '重启成功';
                showToast('success', title, data.message || `服务器 [${s.name || '未命名'}] 已发送重启命令`);
                setTimeout(() => { loadEmbyRestartStatus(); loadEmbyRestartHistory(); }, 1200);
            } else {
                showToast('error', '重启失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '重启失败', e.message || '网络异常');
        }
    }

    function addEmbyRestartServer() {
        embyrestartEditingIndex = -1;
        const label = embyrestartServerType === 'fbz' ? 'Emby / Jellyfin' : embyrestartServerLabel(embyrestartServerType);
        document.getElementById('embyrestart-add-title').textContent = `添加 ${label} 服务器`;
        document.getElementById('embyrestart-add-name').value = '';
        document.getElementById('embyrestart-add-host').value = '';
        const keyInput = document.getElementById('embyrestart-add-key');
        keyInput.value = '';
        keyInput.placeholder = `输入 ${label} API Key`;
        document.getElementById('embyrestart-add-key-hint')?.classList.add('hidden');
        document.getElementById('embyrestart-add-use-default').checked = false;

        document.getElementById('embyrestart-add-modal').classList.remove('hidden');
        document.getElementById('embyrestart-add-modal').classList.add('flex');
    }

    function editEmbyRestartServer(index) {
        embyrestartEditingIndex = index;
        const s = embyrestartServers[index];
        if (!s) return;
        const label = embyrestartServerType === 'fbz' ? 'Emby / Jellyfin' : embyrestartServerLabel(embyrestartServerType);
        document.getElementById('embyrestart-add-title').textContent = `编辑 ${label} 服务器`;
        document.getElementById('embyrestart-add-name').value = s.name || '';
        document.getElementById('embyrestart-add-host').value = s.host || '';
        const keyInput = document.getElementById('embyrestart-add-key');
        const hasSavedKey = Boolean(s.has_api_key || s.api_key);
        keyInput.value = '';
        keyInput.placeholder = hasSavedKey ? '已加密保存（留空保留原值）' : `输入 ${label} API Key`;
        document.getElementById('embyrestart-add-key-hint')?.classList.toggle('hidden', !hasSavedKey);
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

        if (document.getElementById('embyrestart-add-use-default').checked) {
            if (!host) host = embyrestartDefaultHost;
            if (!api_key) api_key = embyrestartDefaultKey;
        }

        const existing = embyrestartEditingIndex >= 0 ? embyrestartServers[embyrestartEditingIndex] : null;
        const existingHasKey = Boolean(existing && (existing.has_api_key || existing.api_key));

        if (!name) {
            showToast('warning', '提示', '请输入服务器名称');
            return;
        }
        if (!host) {
            showToast('warning', '提示', '请输入服务器地址');
            return;
        }
        if (!api_key && !existingHasKey) {
            showToast('warning', '提示', '请输入 API Key');
            return;
        }

        const server = existing ? { ...existing, name, host } : { name, host };
        if (api_key) {
            server.api_key = api_key;
            server.has_api_key = true;
        } else {
            delete server.api_key;
        }

        if (embyrestartEditingIndex >= 0) {
            embyrestartServers[embyrestartEditingIndex] = server;
        } else {
            embyrestartServers.push(server);
        }

        renderEmbyRestartServers();
        closeEmbyRestartAddModal();
    }

    async function removeEmbyRestartServer(index) {
        const confirmed = await showConfirm({ type: 'warning', title: '删除服务器', message: '确定删除该服务器？', confirmText: '删除' });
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
            if (res.ok && (data.success || data.status === 'success')) {
                const nextRun = Array.isArray(data.next_runs) && data.next_runs[0] ? data.next_runs[0] : '—';
                explainEl.innerHTML = `<i class="fa-solid fa-check-circle mr-1"></i>${escapeHtml(data.description || expr)}<br><span class="text-gray-400">下次运行: ${escapeHtml(nextRun)}</span>`;
            } else {
                explainEl.innerHTML = `<span class="text-red-500"><i class="fa-solid fa-exclamation-circle mr-1"></i>${escapeHtml(data.message || data.error || 'Cron 表达式无效')}</span>`;
            }
        } catch (_) {
            explainEl.textContent = '';
        }
    }

    function selectEmbyRestartMode(mode) {
        embyrestartCurrentMode = mode;
        document.querySelectorAll('.embyrestart-mode-btn').forEach(btn => {
            const active = btn.dataset.mode === mode;
            btn.classList.toggle('bg-purple-500', active);
            btn.classList.toggle('text-white', active);
            btn.classList.toggle('bg-gray-100', !active);
            btn.classList.toggle('dark:bg-[#2C2C2E]', !active);
            btn.classList.toggle('text-gray-600', !active);
            btn.classList.toggle('dark:text-gray-400', !active);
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
            if (embyrestartServerType === 'fbz') {
                showToast('warning', 'FBZ 环境提示', '飞牛影视不支持 Emby 重启接口，请先添加独立的 Emby / Jellyfin 服务器');
            } else {
                showToast('warning', '提示', `请先添加 ${embyrestartServerLabel(embyrestartServerType)} 服务器`);
            }
            return;
        }
        const confirmed = await showConfirm({
            type: 'warning',
            title: '批量重启',
            message: `确定要重启全部 ${embyrestartServers.length} 台服务器吗？`,
            confirmText: '重启'
        });
        if (!confirmed) return;

        const btn = document.getElementById('embyrestart-btn');
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 重启中...';
        btn.disabled = true;

        try {
            const res = await fetch('/api/plugins/emby_restart/restart', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ confirm: true, dry_run: false })
            });
            const data = await res.json();
            if (res.ok && (data.success || data.status === 'success')) {
                const title = data.dry_run ? '已演练（Dry-Run）' : '重启成功';
                showToast('success', title, data.message || '重启命令已发送');
                setTimeout(() => { loadEmbyRestartStatus(); loadEmbyRestartHistory(); }, 1200);
            } else {
                showToast('error', '重启失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '重启失败', e.message || '网络异常');
        } finally {
            btn.innerHTML = '<i class="fa-solid fa-rotate"></i> 立即重启全部服务器';
            btn.disabled = false;
        }
    }

    async function saveEmbyRestartConfig() {
        if (embyrestartServers.length === 0) {
            showToast('warning', '提示', '请至少添加一台服务器');
            return;
        }

        const enabled = document.getElementById('embyrestart-schedule-enabled').checked;
        const sanitizedServers = embyrestartServers.map(s => {
            const item = { name: s.name || '', host: s.host || '' };
            if (s.api_key && !s.api_key.includes('••')) {
                item.api_key = s.api_key;
            }
            return item;
        });
        const config = {
            restart_mode: enabled ? embyrestartCurrentMode : 'disabled',
            restart_time: document.getElementById('embyrestart-time').value,
            interval_days: document.getElementById('embyrestart-interval').value,
            restart_weekdays: embyrestartSelectedWeekdays.join(','),
            restart_cron: document.getElementById('embyrestart-cron').value,
            servers: sanitizedServers
        };

        try {
            const res = await fetch('/api/plugins/emby_restart/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(config)
            });
            const data = await res.json();
            if (res.ok && (data.status === 'success' || data.success)) {
                showToast('success', '保存成功', '配置已更新');
                if (Array.isArray(data.data?.values?.servers)) {
                    embyrestartServers = data.data.values.servers;
                    renderEmbyRestartServers();
                }
            } else {
                showToast('error', '保存失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '保存失败', e.message || '网络异常');
        }
    }

    document.addEventListener('keydown', e => {
        if (e.key !== 'Escape') return;
        const addModal = document.getElementById('embyrestart-add-modal');
        if (addModal && !addModal.classList.contains('hidden')) {
            closeEmbyRestartAddModal();
            return;
        }
        const panelModal = document.getElementById('embyrestart-panel-modal');
        if (panelModal && !panelModal.classList.contains('hidden')) {
            closeEmbyRestartPanel();
        }
    });

window.PluginPanelLoader.register('emby_restart', { open: window.openEmbyRestartPanel });
