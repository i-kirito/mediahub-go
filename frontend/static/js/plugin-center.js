    let currentPluginId = null;
    let _cachedPlugins = null;
    let _currentConfigSchema = [];
    let _currentConfigValues = {};
    const _pendingSecretClears = new Set();

    const PLUGIN_ASSET_VERSION = String(window.EMBYPULSE_PLUGIN_CONFIG?.version || 'dev') + '-cover-studio-v6-fbz0270-hdhive3-checkinsync1';

    // Explicit allowlist keeps server metadata from becoming arbitrary CSS classes and
    // also makes every dynamic hover class visible to Tailwind's build-time scanner.
    const PANEL_BUTTON_HOVER = Object.freeze({
        'text-amber-500': 'hover:text-amber-500',
        'text-blue-500': 'hover:text-blue-500',
        'text-cyan-500': 'hover:text-cyan-500',
        'text-emerald-500': 'hover:text-emerald-500',
        'text-orange-500': 'hover:text-orange-500',
        'text-pink-500': 'hover:text-pink-500',
        'text-purple-500': 'hover:text-purple-500',
        'text-rose-500': 'hover:text-rose-500',
        'text-teal-500': 'hover:text-teal-500',
        'text-violet-500': 'hover:text-violet-500'
    });

    function isApiSuccess(response, body) {
        if (response && !response.ok) return false;
        if (!body || typeof body !== 'object') return false;
        return body.status === 'success' || body.success === true;
    }

    function apiErrorMessage(body, fallback = '请稍后重试') {
        if (!body || typeof body !== 'object') return fallback;
        return body.message || body.msg || body.detail || body.error || fallback;
    }

    const PluginPanelLoader = (() => {
        const idPattern = /^[a-z][a-z0-9_]*$/;
        const registrations = new Map();
        const loadingPanels = new Map();
        const loadedScripts = new Map();
        const loadedStyles = new Map();

        function assertPluginId(pluginId) {
            if (!idPattern.test(pluginId)) throw new Error('插件标识不合法');
        }

        function trustedAssetUrl(pluginId, assetPath, type) {
            if (!assetPath) return null;
            assertPluginId(pluginId);
            const extension = type === 'script' ? 'js' : 'css';
            const directory = type === 'script' ? 'js' : 'css';
            const expectedPath = `/static/${directory}/plugin-panels/${pluginId}.${extension}`;
            const standalonePath = pluginId === 'cover_studio'
                ? `/static/${directory}/cover-studio.${extension}`
                : null;
            const url = new URL(assetPath, window.location.origin);
            if (url.origin !== window.location.origin || (url.pathname !== expectedPath && url.pathname !== standalonePath)) {
                throw new Error('插件资源路径未通过安全校验');
            }
            url.searchParams.set('v', PLUGIN_ASSET_VERSION);
            return url.href;
        }

        function loadStyle(pluginId, assetPath) {
            if (!assetPath) return Promise.resolve();
            const url = trustedAssetUrl(pluginId, assetPath, 'style');
            if (loadedStyles.has(url)) return loadedStyles.get(url);
            const promise = new Promise((resolve, reject) => {
                const link = document.createElement('link');
                link.rel = 'stylesheet';
                link.href = url;
                link.dataset.pluginPanelAsset = pluginId;
                link.onload = resolve;
                link.onerror = () => reject(new Error('插件样式加载失败'));
                document.head.appendChild(link);
            });
            loadedStyles.set(url, promise);
            promise.catch(() => loadedStyles.delete(url));
            return promise;
        }

        function loadScript(pluginId, assetPath) {
            const url = trustedAssetUrl(pluginId, assetPath, 'script');
            if (loadedScripts.has(url)) return loadedScripts.get(url);
            const promise = new Promise((resolve, reject) => {
                const script = document.createElement('script');
                script.src = url;
                script.async = true;
                script.dataset.pluginPanelAsset = pluginId;
                script.onload = resolve;
                script.onerror = () => reject(new Error('插件脚本加载失败'));
                document.head.appendChild(script);
            });
            loadedScripts.set(url, promise);
            promise.catch(() => loadedScripts.delete(url));
            return promise;
        }

        async function responseMessage(response) {
            try {
                const data = await response.clone().json();
                return apiErrorMessage(data, '插件面板加载失败');
            } catch (_) {
                return `插件面板加载失败 (${response.status})`;
            }
        }

        async function ensureLoaded(plugin) {
            const pluginId = plugin.id;
            const host = document.getElementById('plugin-panel-host');
            if (!host) throw new Error('插件面板容器不存在');
            if (registrations.has(pluginId) && host.querySelector(`[data-plugin-panel-root="${pluginId}"]`)) return;
            if (loadingPanels.has(pluginId)) return loadingPanels.get(pluginId);

            const promise = (async () => {
                const response = await fetch(`/api/plugin-center/panels/${encodeURIComponent(pluginId)}`, {
                    credentials: 'same-origin',
                    headers: { 'Accept': 'text/html' }
                });
                if (!response.ok) throw new Error(await responseMessage(response));

                const html = await response.text();
                const root = document.createElement('div');
                root.dataset.pluginPanelRoot = pluginId;
                root.innerHTML = html;
                host.appendChild(root);

                try {
                    await loadStyle(pluginId, plugin.panel.style);
                    await loadScript(pluginId, plugin.panel.script);
                    if (!registrations.has(pluginId)) {
                        throw new Error('插件面板没有注册启动入口');
                    }
                } catch (error) {
                    root.remove();
                    throw error;
                }
            })().finally(() => loadingPanels.delete(pluginId));

            loadingPanels.set(pluginId, promise);
            return promise;
        }

        async function open(pluginId, triggerButton = null) {
            const originalButtonHtml = triggerButton?.innerHTML;
            if (triggerButton) {
                triggerButton.disabled = true;
                triggerButton.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1.5"></i>加载中';
            }
            try {
                assertPluginId(pluginId);
                const plugin = (_cachedPlugins || []).find(item => item.id === pluginId);
                if (!plugin || !plugin.panel || plugin.retired) throw new Error('插件面板不存在或已下线');
                if (!plugin.enabled && pluginId !== 'aiying') throw new Error('请先启用插件');
                await ensureLoaded(plugin);
                const lifecycle = registrations.get(pluginId);
                await lifecycle.open();
            } catch (error) {
                console.error('[插件面板] 加载失败:', error);
                showToast('error', '面板加载失败', error.message || '请稍后重试');
            } finally {
                if (triggerButton && originalButtonHtml !== undefined) {
                    triggerButton.disabled = false;
                    triggerButton.innerHTML = originalButtonHtml;
                }
            }
        }

        function register(pluginId, lifecycle) {
            assertPluginId(pluginId);
            if (!lifecycle || typeof lifecycle.open !== 'function') {
                throw new Error('插件面板入口无效');
            }
            if (registrations.has(pluginId)) return;
            registrations.set(pluginId, Object.freeze({ open: lifecycle.open }));
        }

        return Object.freeze({ open, register });
    })();

    window.PluginPanelLoader = PluginPanelLoader;

    const _pluginCenterState = {
        statusFilter: 'all',
        searchQuery: '',
        controlsBound: false,
        gridBound: false
    };

    function normalizeIconGrad(raw) {
        return String(raw || 'from-violet-500 to-purple-600')
            .replace(/\bfrom-sky-500\b/g, 'from-cyan-500')
            .replace(/\bto-sky-600\b/g, 'to-blue-600')
            .replace(/\bfrom-gray-500\b/g, 'from-slate-400');
    }

    function getActivePlugins(list) {
        return (Array.isArray(list) ? list : []).filter(item => item && !item.retired);
    }

    function filterPluginsList(plugins, statusFilter = 'all', searchQuery = '') {
        const active = getActivePlugins(plugins);
        const query = String(searchQuery || '').trim().toLowerCase();
        return active.filter(p => {
            if (statusFilter === 'enabled' && !p.enabled) return false;
            if (statusFilter === 'disabled' && p.enabled) return false;
            if (!query) return true;
            const hay = `${p.name || ''} ${p.description || ''} ${p.id || ''}`.toLowerCase();
            return hay.includes(query);
        });
    }

    function updatePluginFilterCounts(activeList) {
        const all = activeList.length;
        const enabled = activeList.filter(item => Boolean(item.enabled)).length;
        const disabled = all - enabled;
        const countMap = { all, enabled, disabled };
        Object.keys(countMap).forEach(key => {
            const el = document.getElementById(`pc-count-${key}`);
            if (el) el.textContent = String(countMap[key]);
        });
        document.querySelectorAll('[data-pc-filter]').forEach(btn => {
            const isActive = btn.dataset.pcFilter === _pluginCenterState.statusFilter;
            btn.classList.toggle('pc-filter-active', isActive);
            btn.setAttribute('aria-pressed', isActive ? 'true' : 'false');
        });
        const clearBtn = document.getElementById('plugin-search-clear');
        if (clearBtn) {
            clearBtn.classList.toggle('hidden', !_pluginCenterState.searchQuery);
        }
    }

    function escapeAttr(text) {
        return escapeHtml(text).replace(/"/g, '&quot;').replace(/'/g, '&#39;');
    }

    function renderActivePluginCard(p) {
        const iconGrad = normalizeIconGrad(p.icon_color);
        const safeIdAttr = escapeAttr(p.id);
        const safeName = escapeHtml(p.name || p.id || '');
        const safeNameAttr = escapeAttr(p.name || p.id || '');
        const safeDesc = escapeHtml(p.description || '');
        const safeDescAttr = escapeAttr(p.description || '');
        const safeVersion = escapeHtml(p.version || '1.0.0');
        const safeIcon = /^fa-[a-z0-9-]+$/.test(p.icon || '') ? p.icon : 'fa-puzzle-piece';
        const errorCount = Math.max(0, Number(p.runtime?.errors_24h || 0) || 0);
        const errorBadge = errorCount > 0
            ? `<span class="pc-error-badge" data-plugin-error-badge="${safeIdAttr}">${errorCount} 异常</span>`
            : '';
        const panelIcon = /^fa-[a-z0-9-]+$/.test(p.panel?.button_icon || '') ? p.panel.button_icon : 'fa-window-maximize';
        const panelButton = (p.enabled || p.id === 'aiying') && p.panel ? `
            <button type="button" data-plugin-panel="${safeIdAttr}" class="pc-btn pc-btn-primary">
                <i class="fa-solid ${panelIcon}"></i><span>${escapeHtml(p.panel.button_text || '面板')}</span>
            </button>` : '';
        const configButton = p.panel?.hide_config ? '' : `
            <button type="button" data-plugin-config="${safeIdAttr}" class="pc-btn pc-btn-secondary">
                <i class="fa-solid fa-gear"></i><span>配置</span>
            </button>`;
        const enabled = Boolean(p.enabled);
        return `
        <article class="plugin-lazy-card pc-card${enabled ? '' : ' pc-card-disabled'} h-full flex flex-col" data-plugin-card="${safeIdAttr}" data-plugin-enabled="${enabled ? 'true' : 'false'}">
            <div class="pc-card-head">
                <div class="pc-card-icon rounded-[14px] bg-gradient-to-br ${escapeAttr(iconGrad)} flex items-center justify-center shrink-0">
                    <i class="fa-solid ${safeIcon} text-white text-[17px]"></i>
                </div>
                <div class="pc-card-meta">
                    <h3 class="pc-card-title truncate" title="${safeNameAttr}">${safeName}</h3>
                    <div class="pc-card-badges">
                        <span class="pc-status-dot ${enabled ? 'pc-status-dot-on' : 'pc-status-dot-off'}" title="${enabled ? '已启用' : '未启用'}"></span>
                        <span class="pc-version-badge">v${safeVersion}</span>
                    </div>
                </div>
                <label class="pc-toggle shrink-0" title="${enabled ? '点击禁用插件' : '点击启用插件'}">
                    <input type="checkbox" data-plugin-toggle="${safeIdAttr}" class="sr-only pc-toggle-input" aria-label="切换 ${safeNameAttr}" ${enabled ? 'checked' : ''}>
                    <span class="pc-toggle-track"></span>
                </label>
            </div>
            <p class="pc-card-desc line-clamp-2" title="${safeDescAttr}">${safeDesc || '暂无插件简介'}</p>
            <div class="pc-card-footer mt-auto pt-3 border-t border-gray-100 dark:border-white/5">
                ${panelButton}
                ${configButton}
                <button type="button" data-plugin-logs="${safeIdAttr}" class="pc-btn pc-btn-secondary" aria-expanded="false">
                    <i class="fa-solid fa-file-lines"></i><span>日志</span>${errorBadge}
                </button>
            </div>
            <div id="plugin-logs-${safeIdAttr}" class="pc-log-drawer hidden">
                <div class="pc-log-toolbar">
                    <span class="pc-log-title">运行日志</span>
                    <div class="pc-log-actions">
                        <button type="button" data-plugin-logs-refresh="${safeIdAttr}" class="pc-log-action"><i class="fa-solid fa-rotate"></i><span>刷新</span></button>
                        <button type="button" data-plugin-logs-clear="${safeIdAttr}" class="pc-log-action pc-log-action-danger"><i class="fa-solid fa-trash"></i><span>清空</span></button>
                    </div>
                </div>
                <div id="plugin-logs-content-${safeIdAttr}" class="pc-log-body mac-scrollbar space-y-1.5 text-[11px] font-mono">
                    <div class="text-gray-400 text-center py-2">点击刷新加载日志</div>
                </div>
            </div>
        </article>`;
    }

    function resetPluginFilters() {
        _pluginCenterState.statusFilter = 'all';
        _pluginCenterState.searchQuery = '';
        const searchInput = document.getElementById('plugin-search-input');
        if (searchInput) searchInput.value = '';
        renderPluginGrid();
    }

    function renderPluginGrid() {
        const grid = document.getElementById('plugins-grid');
        if (!grid) return;
        const activeList = getActivePlugins(_cachedPlugins);
        updatePluginFilterCounts(activeList);

        if (activeList.length === 0) {
            grid.innerHTML = `
            <div class="pc-empty-state col-span-full">
                <div class="pc-empty-icon"><i class="fa-solid fa-puzzle-piece"></i></div>
                <p class="text-[14px] font-bold text-gray-700 dark:text-gray-200">暂无可用插件</p>
                <p class="text-[12px] text-gray-400">插件会在后端注册表中自动发现</p>
            </div>`;
            return;
        }

        const filtered = filterPluginsList(activeList, _pluginCenterState.statusFilter, _pluginCenterState.searchQuery);
        if (filtered.length === 0) {
            grid.innerHTML = `
            <div class="pc-empty-state col-span-full" data-pc-empty-filtered>
                <div class="pc-empty-icon"><i class="fa-solid fa-filter-circle-xmark"></i></div>
                <p class="text-[14px] font-bold text-gray-700 dark:text-gray-200">没有找到匹配的插件</p>
                <p class="text-[12px] text-gray-400">尝试切换状态筛选或清空搜索关键词</p>
                <button type="button" data-pc-reset-filters class="pc-btn pc-btn-secondary mt-2">
                    <i class="fa-solid fa-rotate-left"></i><span>重置筛选</span>
                </button>
            </div>`;
            return;
        }

        grid.innerHTML = filtered.map(renderActivePluginCard).join('');
    }

    function bindPluginCenterEvents() {
        if (!_pluginCenterState.controlsBound) {
            document.querySelectorAll('[data-pc-filter]').forEach(btn => {
                btn.addEventListener('click', () => {
                    _pluginCenterState.statusFilter = btn.dataset.pcFilter || 'all';
                    renderPluginGrid();
                });
            });
            const searchInput = document.getElementById('plugin-search-input');
            if (searchInput) {
                searchInput.addEventListener('input', () => {
                    _pluginCenterState.searchQuery = searchInput.value || '';
                    renderPluginGrid();
                });
                searchInput.addEventListener('keydown', event => {
                    if (event.key === 'Escape' && searchInput.value) {
                        searchInput.value = '';
                        _pluginCenterState.searchQuery = '';
                        renderPluginGrid();
                    }
                });
            }
            const clearBtn = document.getElementById('plugin-search-clear');
            if (clearBtn) {
                clearBtn.addEventListener('click', () => {
                    if (searchInput) {
                        searchInput.value = '';
                        searchInput.focus();
                    }
                    _pluginCenterState.searchQuery = '';
                    renderPluginGrid();
                });
            }
            _pluginCenterState.controlsBound = true;
        }

        const grid = document.getElementById('plugins-grid');
        if (grid && !_pluginCenterState.gridBound) {
            grid.addEventListener('click', event => {
                const target = event.target;
                if (!target || typeof target.closest !== 'function') return;

                const resetBtn = target.closest('[data-pc-reset-filters]');
                if (resetBtn) {
                    resetPluginFilters();
                    return;
                }
                const panelBtn = target.closest('[data-plugin-panel]');
                if (panelBtn) {
                    PluginPanelLoader.open(panelBtn.dataset.pluginPanel, panelBtn);
                    return;
                }
                const configBtn = target.closest('[data-plugin-config]');
                if (configBtn) {
                    openPluginConfig(configBtn.dataset.pluginConfig);
                    return;
                }
                const logsBtn = target.closest('[data-plugin-logs]');
                if (logsBtn) {
                    const pid = logsBtn.dataset.pluginLogs;
                    togglePluginLogs(pid);
                    const drawer = document.getElementById(`plugin-logs-${pid}`);
                    const isOpen = Boolean(drawer && !drawer.classList.contains('hidden'));
                    logsBtn.classList.toggle('pc-btn-active', isOpen);
                    logsBtn.setAttribute('aria-expanded', isOpen ? 'true' : 'false');
                    return;
                }
                const refreshBtn = target.closest('[data-plugin-logs-refresh]');
                if (refreshBtn) {
                    refreshPluginLogs(refreshBtn.dataset.pluginLogsRefresh);
                    return;
                }
                const clearLogsBtn = target.closest('[data-plugin-logs-clear]');
                if (clearLogsBtn) {
                    clearPluginLogs(clearLogsBtn.dataset.pluginLogsClear);
                }
            });

            grid.addEventListener('change', event => {
                const target = event.target;
                if (!target || typeof target.closest !== 'function') return;
                const toggleInput = target.closest('[data-plugin-toggle]');
                if (toggleInput) {
                    togglePlugin(toggleInput.dataset.pluginToggle, toggleInput.checked, toggleInput);
                }
            });
            _pluginCenterState.gridBound = true;
        }
    }

    async function loadPlugins() {
        bindPluginCenterEvents();
        const grid = document.getElementById('plugins-grid');
        try {
            const response = await fetch('/api/plugins', { cache: 'no-store' });
            const res = await response.json();
            if (!isApiSuccess(response, res) || !Array.isArray(res.data) || res.data.length === 0) {
                _cachedPlugins = [];
                renderPluginGrid();
                return;
            }
            _cachedPlugins = res.data;
            renderPluginGrid();
        } catch (e) {
            if (grid) {
                grid.innerHTML = '<div class="col-span-full text-center py-16 text-gray-400">加载失败，请刷新重试</div>';
            }
        }
    }

    async function togglePlugin(id, enabled, el) {
        try {
            const response = await fetch(`/api/plugins/${encodeURIComponent(id)}/toggle`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ enabled })
            });
            const data = await response.json();
            if (isApiSuccess(response, data)) {
                _cachedPlugins = null;
                await loadPlugins();
            } else {
                el.checked = !enabled;
                showToast('error', '操作失败', apiErrorMessage(data, '请稍后重试'));
            }
        } catch (err) {
            el.checked = !enabled;
            showToast('error', '操作失败', err.message || '网络异常');
        }
    }

    // ==========================================
    // 115 网盘转存（含备用 VIP 小号离线中转兜底）状态与连通检测卡片
    // ==========================================
    function renderCloud115StatusBanner(status) {
        const s = status || {};
        const primaryReady = Boolean(s.configured || s.has_cookie);
        const relayActive = Boolean(s.relay_offline_active);
        const relayConfigured = Boolean(s.relay_offline_configured);
        const relayEnabled = s.relay_offline_enabled !== false;
        const dryRun = Boolean(s.dry_run);
        const pill = (ok, text, tone = '') => {
            const cls = tone === 'amber'
                ? 'bg-amber-50 text-amber-700 border-amber-200 dark:bg-amber-500/10 dark:text-amber-300 dark:border-amber-500/20'
                : ok
                    ? 'bg-emerald-50 text-emerald-700 border-emerald-200 dark:bg-emerald-500/10 dark:text-emerald-300 dark:border-emerald-500/20'
                    : 'bg-gray-100 text-gray-500 border-gray-200 dark:bg-white/5 dark:text-gray-400 dark:border-white/10';
            return `<span class="inline-flex items-center gap-1 rounded-full border px-2.5 py-0.5 text-[10px] font-bold ${cls}"><i class="fa-solid ${ok ? 'fa-circle-check' : 'fa-circle-info'}"></i>${escapeHtml(text)}</span>`;
        };
        const relayText = relayActive
            ? '备用 VIP 小号兜底已激活'
            : (relayConfigured ? (relayEnabled ? '备用小号待启用' : '备用小号已保存（开关已关闭）') : '备用小号未配置');

        return `
        <div id="cloud115-status-card" class="plugin-bento-card space-y-3 mb-2">
            <div class="flex flex-wrap items-center justify-between gap-2">
                <div class="flex items-center gap-2">
                    <div class="w-8 h-8 rounded-xl bg-gradient-to-br from-blue-500 to-cyan-500 text-white flex items-center justify-center shrink-0">
                        <i class="fa-solid fa-cloud-arrow-down text-[13px]"></i>
                    </div>
                    <div>
                        <div class="text-[13px] font-black text-gray-800 dark:text-gray-100">115 主账号与备用 VIP 中转状态</div>
                        <div class="text-[10px] text-gray-400">支持直接测试当前输入框中未保存的 Cookie（测试不会明文落盘）</div>
                    </div>
                </div>
                <div class="flex flex-wrap items-center gap-1.5">
                    <button type="button" onclick="testCloud115Connectivity('primary', this)" class="px-2.5 py-1.5 rounded-lg bg-blue-50 dark:bg-blue-500/10 text-blue-600 dark:text-blue-300 hover:bg-blue-100 dark:hover:bg-blue-500/20 text-[11px] font-bold transition-colors">
                        <i class="fa-solid fa-plug mr-1"></i>测主号
                    </button>
                    <button type="button" onclick="testCloud115Connectivity('relay', this)" class="px-2.5 py-1.5 rounded-lg bg-indigo-50 dark:bg-indigo-500/10 text-indigo-600 dark:text-indigo-300 hover:bg-indigo-100 dark:hover:bg-indigo-500/20 text-[11px] font-bold transition-colors">
                        <i class="fa-solid fa-shield-halved mr-1"></i>测备用小号
                    </button>
                    <button type="button" onclick="testCloud115Connectivity('all', this)" class="px-2.5 py-1.5 rounded-lg bg-brand-500 hover:bg-brand-600 text-white text-[11px] font-bold transition-colors">
                        <i class="fa-solid fa-stethoscope mr-1"></i>全部检测
                    </button>
                </div>
            </div>
            <div class="flex flex-wrap gap-1.5">
                ${pill(primaryReady, primaryReady ? '主账号 Cookie 已配置' : '主账号 Cookie 未配置')}
                ${pill(relayActive, relayText, relayConfigured && !relayActive ? 'amber' : '')}
                ${dryRun ? pill(false, 'Dry-Run 演练模式', 'amber') : pill(true, '实时转存已就绪')}
            </div>
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 text-[11px] text-gray-500 dark:text-gray-400">
                <div class="rounded-xl bg-white dark:bg-black/20 border border-gray-100 dark:border-white/5 px-3 py-2">
                    <span class="text-[10px] text-gray-400 block">备用中转临时目录</span>
                    <span class="font-mono font-bold text-gray-700 dark:text-gray-200">${escapeHtml(s.relay_offline_temp_dir || '/临时离线中转')}</span>
                </div>
                <div class="rounded-xl bg-white dark:bg-black/20 border border-gray-100 dark:border-white/5 px-3 py-2">
                    <span class="text-[10px] text-gray-400 block">离线完成轮询上限</span>
                    <span class="font-mono font-bold text-gray-700 dark:text-gray-200">${Number(s.relay_offline_poll_timeout_sec || 90)} 秒</span>
                </div>
            </div>
            <div id="cloud115-probe-result" class="hidden rounded-xl border border-gray-200/80 dark:border-white/10 bg-white dark:bg-black/20 p-3 text-[11px] space-y-2" role="status" aria-live="polite"></div>
        </div>`;
    }

    async function testCloud115Connectivity(target, btn) {
        const resultBox = document.getElementById('cloud115-probe-result');
        const originalHtml = btn ? btn.innerHTML : '';
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i>检测中…';
        }
        if (resultBox) {
            resultBox.classList.remove('hidden');
            resultBox.innerHTML = '<div class="text-gray-400"><i class="fa-solid fa-spinner fa-spin mr-1.5"></i>正在校验 115 连通性与目录配置…</div>';
        }
        try {
            const cookieInput = document.querySelector('#plugin-config-body input[data-key="cookie"]');
            const relayInput = document.querySelector('#plugin-config-body input[data-key="relay_offline_cookie"]');
            const payload = { target: target || 'all' };
            if (cookieInput && cookieInput.value.trim()) payload.cookie = cookieInput.value.trim();
            if (relayInput && relayInput.value.trim()) payload.relay_offline_cookie = relayInput.value.trim();

            const response = await fetch('/api/plugins/cloud115/test', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(payload)
            });
            const data = await response.json();
            if (!isApiSuccess(response, data)) {
                throw new Error(apiErrorMessage(data, '连通检测失败'));
            }
            const lines = [];
            if (data.primary) {
                const p = data.primary;
                lines.push(`<div class="flex items-start gap-2 ${p.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400'}">
                    <i class="fa-solid ${p.ok ? 'fa-circle-check' : 'fa-triangle-exclamation'} mt-0.5 shrink-0"></i>
                    <div class="min-w-0 flex-1">
                        <div class="font-bold">${escapeHtml(p.message || '')}</div>
                        ${p.folders_warning ? `<div class="text-[10px] text-rose-500 mt-0.5">转存目录格式提醒：${escapeHtml(p.folders_warning)}</div>` : ''}
                        ${p.offline_folders_warning ? `<div class="text-[10px] text-rose-500 mt-0.5">离线目录格式提醒：${escapeHtml(p.offline_folders_warning)}</div>` : ''}
                    </div>
                </div>`);
            }
            if (data.relay) {
                const r = data.relay;
                lines.push(`<div class="flex items-start gap-2 ${r.ok ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400'}">
                    <i class="fa-solid ${r.ok ? 'fa-circle-check' : 'fa-triangle-exclamation'} mt-0.5 shrink-0"></i>
                    <div class="min-w-0 flex-1">
                        <div class="font-bold">${escapeHtml(r.message || '')}</div>
                    </div>
                </div>`);
            }
            if (resultBox) {
                resultBox.innerHTML = lines.join('') || '<div class="text-gray-400">未返回检测项</div>';
            }
        } catch (err) {
            if (resultBox) {
                resultBox.innerHTML = `<div class="text-rose-500 font-bold"><i class="fa-solid fa-circle-xmark mr-1"></i>${escapeHtml(err.message || '检测失败')}</div>`;
            }
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = originalHtml;
            }
        }
    }

    // ==========================================
    // 敏感字段清除切换（留空保留原值 + 显式清除密文）
    // ==========================================
    function toggleSecretClear(fieldKey, btn) {
        const key = String(fieldKey || '');
        if (!key) return;
        const input = document.querySelector(`#plugin-config-body input[data-key="${key}"]`);
        if (_pendingSecretClears.has(key)) {
            _pendingSecretClears.delete(key);
            if (btn) {
                btn.innerHTML = '<i class="fa-solid fa-eraser mr-1"></i>清除已保存密文';
                btn.classList.remove('text-rose-600', 'bg-rose-50', 'dark:bg-rose-500/15');
                btn.classList.add('text-gray-500', 'bg-gray-100', 'dark:bg-white/5');
            }
            if (input) input.disabled = false;
        } else {
            _pendingSecretClears.add(key);
            if (btn) {
                btn.innerHTML = '<i class="fa-solid fa-rotate-left mr-1"></i>已标记清除（点击撤销）';
                btn.classList.remove('text-gray-500', 'bg-gray-100', 'dark:bg-white/5');
                btn.classList.add('text-rose-600', 'bg-rose-50', 'dark:bg-rose-500/15');
            }
            if (input) {
                input.value = '';
                input.disabled = true;
            }
        }
    }

    // ==========================================
    // 通用插件配置弹窗
    // ==========================================
    async function openPluginConfig(id) {
        if (!_cachedPlugins) {
            try {
                const pluginRes = await fetch('/api/plugins', { cache: 'no-store' });
                const pluginData = await pluginRes.json();
                _cachedPlugins = pluginData.data || [];
            } catch (_) {
                _cachedPlugins = [];
            }
        }
        const plugin = (_cachedPlugins || []).find(p => p.id === id);
        if (plugin && plugin.retired) {
            showToast('info', '插件已归档', '该插件已永久下线，不支持修改配置');
            return;
        }

        currentPluginId = id;
        _pendingSecretClears.clear();
        const modal = document.getElementById('plugin-config-modal');
        const content = document.getElementById('plugin-config-content');
        const body = document.getElementById('plugin-config-body');
        const titleEl = document.getElementById('plugin-config-title');
        if (titleEl) titleEl.textContent = plugin ? `${plugin.name} · 配置` : '插件配置';

        content.classList.remove('max-w-md', 'plugin-modal-wide', 'plugin-modal-xl');
        if (id === 'notify_template') {
            content.classList.add('plugin-modal-xl');
            body.style.maxHeight = '74vh';
        } else if (id === 'cloud115') {
            content.classList.add('plugin-modal-wide');
            body.style.maxHeight = '70vh';
        } else {
            content.classList.add('max-w-md');
            body.style.maxHeight = '62vh';
        }

        body.innerHTML = '<div class="py-10 text-center text-gray-400"><i class="fa-solid fa-spinner fa-spin text-brand-500 text-xl"></i><p class="mt-2 text-[12px]">正在读取配置…</p></div>';
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);

        try {
            const requests = [fetch(`/api/plugins/${encodeURIComponent(id)}/config`, { cache: 'no-store' })];
            if (id === 'cloud115') requests.push(fetch('/api/plugins/cloud115/status', { cache: 'no-store' }));

            const responses = await Promise.all(requests);
            const res = await responses[0].json();
            const extraStatus = responses[1] ? await responses[1].json().catch(() => null) : null;

            if (!isApiSuccess(responses[0], res)) {
                body.innerHTML = `<p class="text-gray-400 text-center py-6">${escapeHtml(apiErrorMessage(res, '无配置项'))}</p>`;
                return;
            }
            const schema = res.data?.schema || [];
            const values = res.data?.values || {};
            _currentConfigSchema = schema;
            _currentConfigValues = values;

            if (schema.length === 0) {
                body.innerHTML = '<p class="text-[13px] text-gray-400 text-center py-4">该插件暂无独立配置项，请通过管理面板操作</p>';
                return;
            }

            const groups = {};
            schema.forEach(field => {
                const groupName = field.group || '基础设置';
                if (!groups[groupName]) groups[groupName] = [];
                groups[groupName].push(field);
            });

            let html = '';
            if (id === 'cloud115') html += renderCloud115StatusBanner(extraStatus);

            const groupOrder = ['基础设置', '备用离线中转', '日报', '周报', '月报'];
            const sortedGroups = Object.keys(groups).sort((a, b) => {
                const idxA = groupOrder.indexOf(a);
                const idxB = groupOrder.indexOf(b);
                if (idxA === -1 && idxB === -1) return a.localeCompare(b);
                if (idxA === -1) return 1;
                if (idxB === -1) return -1;
                return idxA - idxB;
            });

            const reportTypeMap = { '日报': 'daily', '周报': 'weekly', '月报': 'monthly' };

            sortedGroups.forEach((groupName, groupIdx) => {
                html += `<div class="${groupIdx > 0 ? 'mt-6 pt-5 border-t border-gray-200 dark:border-white/10' : ''}">
                    <div class="flex items-center justify-between mb-4">
                        <h4 class="text-[14px] font-bold text-gray-800 dark:text-gray-200 flex items-center gap-2">
                            <span class="w-1.5 h-5 bg-brand-500 rounded-full"></span>
                            ${escapeHtml(groupName)}
                        </h4>`;

                const reportType = reportTypeMap[groupName];
                if (reportType) {
                    html += `<button type="button" onclick="sendReportNow('${escapeHtml(id)}', '${reportType}', this)" class="text-[11px] font-bold text-white px-3 py-1.5 rounded-lg bg-gradient-to-r from-brand-500 to-purple-500 hover:from-brand-600 hover:to-purple-600 transition-all active:scale-95 flex items-center gap-1.5 shadow-sm">
                        <i class="fa-solid fa-paper-plane text-[10px]"></i>立即发送
                    </button>`;
                }

                html += `</div><div class="space-y-4">`;

                groups[groupName].forEach(field => {
                    if (field.type === 'action') return;
                    const safeKey = escapeHtml(field.key || '');
                    const rawVal = values[field.key];
                    const val = rawVal !== undefined && rawVal !== null && rawVal !== ''
                        ? rawVal
                        : (field.default !== undefined ? field.default : '');

                    html += `<div><div class="flex items-center justify-between gap-2 mb-1.5"><label class="text-[13px] font-bold text-gray-700 dark:text-gray-300 block">${escapeHtml(field.label)}</label>`;
                    if (id === 'notify_template' && field.type === 'textarea' && field.default_template) {
                        html += `<button type="button" onclick="restoreDefaultNotifyTemplate('${safeKey}')" class="text-[10px] font-bold text-gray-500 hover:text-brand-500 px-2 py-0.5 rounded-lg bg-gray-100 dark:bg-white/5 transition-colors"><i class="fa-solid fa-rotate-left mr-1"></i>恢复默认</button>`;
                    }
                    html += `</div>`;

                    const richNotifyHelper = id === 'notify_template'
                        && field.type === 'textarea'
                        && Array.isArray(field.variable_groups)
                        && field.variable_groups.length > 0;
                    if (richNotifyHelper) {
                        html += renderNotifyTemplateVariableHelper(field);
                    } else if (field.hint) {
                        html += `<p class="text-[10px] text-gray-400 dark:text-gray-500 mb-2"><i class="fa-solid fa-circle-info mr-1"></i>${escapeHtml(field.hint)}</p>`;
                    }

                    if (field.type === 'multiselect' && field.options) {
                        let selected;
                        if (Array.isArray(val)) {
                            selected = val.map(s => String(s).trim()).filter(Boolean);
                        } else if (typeof val === 'string') {
                            selected = val.split(',').map(s => s.trim()).filter(Boolean);
                        } else {
                            selected = [];
                        }
                        html += `<div class="space-y-1.5" data-key="${safeKey}" data-type="multiselect">`;
                        if (field.options.length === 0) {
                            html += `<div class="rounded-xl border border-dashed border-gray-200 dark:border-white/10 px-3 py-3 text-[11px] text-gray-400 text-center">暂无可选项（请先在系统设置中连接媒体服务器）</div>`;
                        } else {
                            field.options.forEach(opt => {
                                const checked = selected.includes(String(opt.value)) ? 'checked' : '';
                                html += `<label class="flex items-center gap-2.5 p-2.5 rounded-xl border border-gray-100 dark:border-white/5 hover:bg-gray-50 dark:hover:bg-white/5 cursor-pointer transition-colors"><input type="checkbox" value="${escapeHtml(opt.value)}" ${checked} class="w-4 h-4 rounded text-brand-500 focus:ring-brand-500 border-gray-300 dark:border-gray-600"><span class="text-[13px] font-medium text-gray-700 dark:text-gray-300">${escapeHtml(opt.label)}</span></label>`;
                            });
                        }
                        html += '</div>';
                    } else if (field.type === 'toggle') {
                        const checked = (val === true || val === 'true' || val === '1' || val === 1) ? 'checked' : '';
                        html += `<label class="relative inline-flex items-center cursor-pointer mt-1"><input type="checkbox" data-key="${safeKey}" data-type="toggle" class="sr-only peer" ${checked}><div class="w-10 h-5 bg-gray-200 peer-focus:outline-none rounded-full peer dark:bg-gray-700 peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:bg-brand-500 shadow-inner"></div></label>`;
                    } else if (field.type === 'select' && field.options) {
                        html += `<select data-key="${safeKey}" data-type="select" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">`;
                        field.options.forEach(opt => {
                            const selected = (val === opt.value) ? 'selected' : '';
                            html += `<option value="${escapeHtml(opt.value)}" ${selected}>${escapeHtml(opt.label)}</option>`;
                        });
                        html += '</select>';
                    } else if (field.type === 'textarea') {
                        html += `<textarea data-key="${safeKey}" rows="5" placeholder="${escapeHtml(field.placeholder || '')}" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[12px] font-mono text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 resize-y">${escapeHtml(val)}</textarea>`;
                    } else if (field.type === 'password') {
                        const hasSecret = Boolean(values['has_' + field.key]);
                        const mask = values[field.key + '_mask'] || (hasSecret && typeof values[field.key] === 'string' ? values[field.key] : '');
                        const ph = hasSecret
                            ? `已加密保存${mask ? ' (' + mask + ')' : ''}，留空保留原值`
                            : (field.placeholder || '');
                        html += `<input type="password" autocomplete="new-password" data-key="${safeKey}" data-secret="true" value="" placeholder="${escapeHtml(ph)}" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[13px] text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500">`;
                        if (hasSecret) {
                            html += `<div class="flex flex-wrap items-center justify-between gap-2 mt-1.5">
                                <span class="text-[10px] font-bold text-emerald-600 dark:text-emerald-400"><i class="fa-solid fa-lock mr-1"></i>已加密保存${mask ? ' · ' + escapeHtml(mask) : ''}</span>
                                <button type="button" onclick="toggleSecretClear('${safeKey}', this)" class="text-[10px] font-bold text-gray-500 bg-gray-100 dark:bg-white/5 px-2 py-0.5 rounded-lg hover:text-rose-500 transition-colors"><i class="fa-solid fa-eraser mr-1"></i>清除已保存密文</button>
                            </div>`;
                        }
                    } else if (field.key && field.key.endsWith('_cron')) {
                        html += renderCronSelector(safeKey, String(val || ''));
                    } else {
                        html += `<input type="${escapeHtml(field.type || 'text')}" data-key="${safeKey}" value="${escapeHtml(val)}" placeholder="${escapeHtml(field.placeholder || '')}" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[13px] text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500">`;
                    }
                    html += '</div>';
                });

                html += '</div></div>';
            });

            body.innerHTML = html;
            if (id === 'notify_template') {
                setupNotifyTemplateLivePreview(schema);
            }
        } catch (e) {
            console.error('插件配置加载异常:', e);
            body.innerHTML = `<p class="text-red-500 text-center py-6">加载失败: ${escapeHtml(e.message) || '未知错误'}</p>`;
        }
    }

    // ==========================================
    // notify_template 变量速查、恢复默认、实时预览与测试发送
    // ==========================================
    function renderNotifyTemplateVariableHelper(field) {
        const fieldKey = notifyTemplatePreviewKey(field?.key || '');
        const groups = Array.isArray(field?.variable_groups) ? field.variable_groups : [];
        if (!fieldKey || !groups.length) return '';

        const chipHtml = item => {
            const key = String(item?.key || '').replace(/[^a-zA-Z0-9_-]/g, '');
            if (!key) return '';
            const label = escapeHtml(item?.label || key);
            return `<button type="button" data-notify-variable="${key}" onclick="insertNotifyTemplateVariable('${fieldKey}','${key}')" class="plugin-chip-btn" title="点击插入 {${key}}">
                <span>${label}</span><code class="font-mono text-brand-500">{${key}}</code>
            </button>`;
        };

        const commonItems = Array.isArray(groups[0]?.items) ? groups[0].items.slice(0, 7) : [];
        const commonHtml = commonItems.map(chipHtml).join('');
        const allGroups = groups.map((group, groupIndex) => {
            const items = Array.isArray(group?.items) ? group.items : [];
            if (!items.length) return '';
            return `
                <div class="${groupIndex ? 'pt-2 mt-2 border-t border-gray-200/80 dark:border-white/10' : ''}">
                    <div class="mb-1.5">
                        <span class="text-[10px] font-black text-gray-700 dark:text-gray-200">${escapeHtml(group?.label || '变量')}</span>
                        ${group?.description ? `<span class="ml-1.5 text-[9px] text-gray-400">${escapeHtml(group.description)}</span>` : ''}
                    </div>
                    <div class="flex flex-wrap gap-1.5">${items.map(chipHtml).join('')}</div>
                </div>`;
        }).join('');
        const variableCount = groups.reduce((sum, group) => sum + (Array.isArray(group?.items) ? group.items.length : 0), 0);

        return `
            <div class="mb-3 plugin-helper-box" data-notify-variable-helper="${fieldKey}">
                <div class="flex items-start gap-2.5">
                    <div class="shrink-0 w-7 h-7 rounded-lg bg-brand-500/10 text-brand-500 flex items-center justify-center">
                        <i class="fa-solid fa-wand-magic-sparkles text-[11px]"></i>
                    </div>
                    <div class="min-w-0 flex-1">
                        <div class="text-[11px] font-black text-gray-800 dark:text-gray-100">点击下方变量芯片快速插入</div>
                        <div class="mt-1 text-[10px] leading-4 text-gray-500 dark:text-gray-400">
                            Emoji 和文案均可自由编辑；变量仅负责填充实时数据，空值字段会自动折叠。
                        </div>
                    </div>
                </div>
                <div class="mt-2 flex flex-wrap gap-1.5" data-notify-common-variables>
                    ${commonHtml}
                </div>
                <details class="mt-2 rounded-lg border border-gray-200/80 dark:border-white/10 bg-white/60 dark:bg-black/10 px-2.5 py-2" data-notify-variable-library>
                    <summary class="cursor-pointer select-none flex items-center justify-between gap-2 text-[10px] font-bold text-gray-600 dark:text-gray-300">
                        <span><i class="fa-solid fa-code mr-1.5 text-brand-500"></i>全部变量速查</span>
                        <span class="text-[9px] font-normal text-gray-400">${variableCount} 个 · 点击即可插入</span>
                    </summary>
                    <div class="pt-2">${allGroups}</div>
                </details>
            </div>`;
    }

    function restoreDefaultNotifyTemplate(fieldKey) {
        const key = notifyTemplatePreviewKey(fieldKey);
        const field = (_currentConfigSchema || []).find(f => f && f.key === key);
        const textarea = document.querySelector(`#plugin-config-body textarea[data-key="${key}"]`);
        if (!field || !field.default_template || !textarea) return;
        textarea.value = field.default_template;
        textarea.dispatchEvent(new Event('input', { bubbles: true }));
        showToast('info', '已恢复默认模板', '点击右下角「保存」后生效');
    }

    function insertNotifyTemplateVariable(fieldKey, variableKey) {
        const field = String(fieldKey || '').replace(/[^a-zA-Z0-9_-]/g, '');
        const key = String(variableKey || '').replace(/[^a-zA-Z0-9_-]/g, '');
        if (!field || !key) return;

        const root = document.getElementById('plugin-config-body');
        const textarea = root?.querySelector(`textarea[data-key="${field}"]`);
        if (!textarea) return;

        const token = `{${key}}`;
        const start = Number.isInteger(textarea.selectionStart) ? textarea.selectionStart : textarea.value.length;
        const end = Number.isInteger(textarea.selectionEnd) ? textarea.selectionEnd : start;
        textarea.setRangeText(token, start, end, 'end');
        textarea.focus();
        textarea.dispatchEvent(new Event('input', { bubbles: true }));
    }

    function notifyTemplatePreviewHtml(text) {
        let safe = escapeHtml(String(text || ''));
        // Strict allowlist: bare formatting tags only, plus exact `<blockquote expandable>`.
        safe = safe.replace(/&lt;blockquote\s+expandable&gt;/gi, '<blockquote expandable>');
        const bareTags = ['b', 'strong', 'i', 'em', 'u', 's', 'code', 'pre', 'blockquote'];
        bareTags.forEach(tag => {
            safe = safe.replace(new RegExp('&lt;(/?)(' + tag + ')&gt;', 'gi'), '<$1$2>');
        });
        return safe.replace(/\n/g, '<br>');
    }

    const notifyTemplatePreviewTimers = new Map();
    const notifyTemplatePreviewSeq = new Map();

    function notifyTemplatePreviewKey(value) {
        return String(value || '').replace(/[^a-zA-Z0-9_-]/g, '');
    }

    function setupNotifyTemplateLivePreview(schema) {
        const body = document.getElementById('plugin-config-body');
        if (!body || document.getElementById('notify-template-live-layout')) return;

        const previewFields = (schema || []).filter(field => field?.type === 'textarea' && field?.key);
        if (!previewFields.length) return;

        const styleControl = body.querySelector('[data-key="style"]')?.closest('div');
        const notifyControl = body.querySelector('[data-key="notify_enabled"]')?.closest('div');
        const editorItems = previewFields.map(field => {
            const key = notifyTemplatePreviewKey(field.key);
            const textarea = body.querySelector(`textarea[data-key="${field.key}"]`);
            return { field, key, textarea, wrapper: textarea?.closest('div') || null };
        }).filter(item => item.textarea && item.wrapper);

        if (!editorItems.length) return;

        const liveLayout = document.createElement('div');
        liveLayout.id = 'notify-template-live-layout';
        liveLayout.className = 'space-y-4';

        const topRow = document.createElement('div');
        topRow.className = 'grid grid-cols-1 lg:grid-cols-2 gap-5 items-stretch';

        const settingsCard = document.createElement('section');
        settingsCard.id = 'notify-template-settings-card';
        settingsCard.className = 'min-w-0 h-full rounded-xl border border-gray-200 dark:border-white/10 bg-white/80 dark:bg-black/20 p-3.5 space-y-4';
        if (styleControl) settingsCard.appendChild(styleControl);
        if (notifyControl) settingsCard.appendChild(notifyControl);

        const previewIntro = document.createElement('section');
        previewIntro.id = 'notify-template-preview-intro';
        previewIntro.className = 'min-w-0 h-full plugin-preview-intro px-3.5 py-3 flex items-center';
        previewIntro.innerHTML = `
            <div class="w-full flex items-center justify-between gap-3">
                <div>
                    <div class="text-[12px] font-black text-gray-800 dark:text-gray-100"><i class="fa-regular fa-eye text-brand-500 mr-1.5"></i>实时预览与测试发送</div>
                    <div class="mt-1 text-[10px] text-gray-400">5 类通知逐项左右对齐 · 编辑自动预览 · 支持一键恢复默认与测试发送</div>
                </div>
                <button type="button" onclick="refreshAllNotifyTemplatePreviews()" class="shrink-0 inline-flex items-center gap-1 rounded-lg border border-brand-200 dark:border-brand-500/30 bg-white/80 dark:bg-white/5 px-2.5 py-1.5 text-[10px] font-bold text-brand-600 dark:text-brand-300 hover:bg-brand-100 dark:hover:bg-brand-500/10 transition-colors">
                    <i class="fa-solid fa-rotate"></i><span>全部刷新</span>
                </button>
            </div>
        `;
        topRow.appendChild(settingsCard);
        topRow.appendChild(previewIntro);
        liveLayout.appendChild(topRow);

        editorItems.forEach(item => {
            const { field, key, textarea, wrapper } = item;
            const label = escapeHtml(String(field.label || field.key || '').replace(/^✏️\s*/, ''));

            const row = document.createElement('div');
            row.className = 'notify-template-pair grid grid-cols-1 lg:grid-cols-2 gap-5 items-stretch';
            row.setAttribute('data-notify-template-pair', key);

            wrapper.classList.add(
                'min-w-0', 'h-full', 'rounded-xl', 'border', 'border-gray-200',
                'dark:border-white/10', 'bg-white/80', 'dark:bg-black/20',
                'p-3.5', 'flex', 'flex-col'
            );
            textarea.classList.add('flex-1');
            textarea.style.minHeight = '112px';
            textarea.setAttribute('data-notify-live-preview', key);
            textarea.addEventListener('input', () => scheduleNotifyTemplatePreview(key));

            const previewCard = document.createElement('section');
            previewCard.id = `notify-template-preview-${key}`;
            previewCard.setAttribute('data-notify-preview-card', key);
            previewCard.className = 'min-w-0 h-full rounded-xl border border-gray-200 dark:border-white/10 bg-white/80 dark:bg-black/20 overflow-hidden flex flex-col';
            previewCard.innerHTML = `
                <div class="flex items-center justify-between gap-2 px-3.5 py-2.5 border-b border-gray-100 dark:border-white/5 bg-gray-50/80 dark:bg-white/[0.03] shrink-0">
                    <div class="text-[11px] font-black text-gray-700 dark:text-gray-200">${label}</div>
                    <div class="flex items-center gap-2">
                        <div data-preview-state class="text-[9px] font-bold text-gray-400">自动预览</div>
                        <button type="button" onclick="sendTestNotifyTemplate('${key}', this)" class="text-[10px] font-bold text-brand-600 dark:text-brand-300 bg-brand-50 dark:bg-brand-500/10 hover:bg-brand-100 dark:hover:bg-brand-500/20 px-2 py-0.5 rounded-md transition-colors">
                            <i class="fa-solid fa-paper-plane mr-1"></i>测试发送
                        </button>
                    </div>
                </div>
                <div data-preview-content class="px-3.5 py-3 text-[12px] leading-5 text-gray-700 dark:text-gray-200 break-words flex-1">
                    <span class="text-gray-400"><i class="fa-solid fa-spinner fa-spin mr-1"></i>正在生成预览…</span>
                </div>
            `;

            row.appendChild(wrapper);
            row.appendChild(previewCard);
            liveLayout.appendChild(row);
        });

        body.innerHTML = '';
        body.appendChild(liveLayout);
        setTimeout(() => refreshAllNotifyTemplatePreviews(), 0);
    }

    function scheduleNotifyTemplatePreview(templateKey) {
        const key = notifyTemplatePreviewKey(templateKey);
        if (!key) return;
        const timer = notifyTemplatePreviewTimers.get(key);
        if (timer) clearTimeout(timer);
        notifyTemplatePreviewTimers.set(key, setTimeout(() => {
            notifyTemplatePreviewTimers.delete(key);
            previewNotifyTemplate(key);
        }, 280));
    }

    async function refreshAllNotifyTemplatePreviews() {
        if (currentPluginId !== 'notify_template') return;
        const root = document.getElementById('plugin-config-body');
        const keys = [...(root?.querySelectorAll('textarea[data-notify-live-preview]') || [])]
            .map(el => el.dataset.notifyLivePreview)
            .filter(Boolean);
        await Promise.allSettled(keys.map(key => previewNotifyTemplate(key)));
    }

    async function previewNotifyTemplate(templateKey, btn = null) {
        if (currentPluginId !== 'notify_template') return;
        const key = notifyTemplatePreviewKey(templateKey);
        const root = document.getElementById('plugin-config-body');
        const textarea = root?.querySelector(`textarea[data-key="${key}"]`);
        const box = document.getElementById(`notify-template-preview-${key}`);
        const content = box?.querySelector('[data-preview-content]');
        const state = box?.querySelector('[data-preview-state]');
        if (!textarea || !box || !content) return;

        const seq = (notifyTemplatePreviewSeq.get(key) || 0) + 1;
        notifyTemplatePreviewSeq.set(key, seq);
        const original = btn?.innerHTML || '';
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i><span>生成中</span>';
        }
        if (state) {
            state.textContent = '生成中…';
            state.className = 'text-[9px] font-bold text-brand-500';
        }

        try {
            const response = await fetch('/api/plugins/notify_template/preview', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    template_key: key,
                    template_text: textarea.value || ''
                })
            });
            const result = await response.json();
            if (!isApiSuccess(response, result)) {
                throw new Error(apiErrorMessage(result, '预览生成失败'));
            }
            if (notifyTemplatePreviewSeq.get(key) !== seq) return;
            content.innerHTML = notifyTemplatePreviewHtml(result.preview || result.rendered || '');
            if (state) {
                state.textContent = '已更新';
                state.className = 'text-[9px] font-bold text-emerald-500';
            }
        } catch (error) {
            if (notifyTemplatePreviewSeq.get(key) !== seq) return;
            content.textContent = '预览失败：' + (error.message || '未知错误');
            if (state) {
                state.textContent = '失败';
                state.className = 'text-[9px] font-bold text-red-500';
            }
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = original;
            }
        }
    }

    async function sendTestNotifyTemplate(templateKey, btn) {
        const key = notifyTemplatePreviewKey(templateKey);
        const textarea = document.querySelector(`#plugin-config-body textarea[data-key="${key}"]`);
        if (!textarea) return;
        const orig = btn ? btn.innerHTML : '';
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i>发送中';
        }
        try {
            const response = await fetch('/api/plugins/notify_template/test', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    template_key: key,
                    template_text: textarea.value || '',
                    dry_run: false
                })
            });
            const result = await response.json();
            if (!isApiSuccess(response, result)) {
                throw new Error(apiErrorMessage(result, '测试发送失败'));
            }
            showToast(result.sent ? 'success' : 'info', result.sent ? '测试已发送' : '测试预览完成', result.message || '已完成测试');
        } catch (error) {
            showToast('error', '测试失败', error.message || '请稍后重试');
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = orig;
            }
        }
    }

    // 渲染 Cron 时间选择器
    function renderCronSelector(key, currentValue) {
        const parts = (currentValue || '0 9 * * *').split(' ');
        const hour = parts[1] || '9';
        const dayOfMonth = parts[2] || '*';
        const dayOfWeek = parts[4] || '*';

        let html = `<div class="space-y-3" data-cron-group="${key}">`;
        html += `<div class="flex items-center gap-3">
            <label class="text-[12px] text-gray-500 w-12">时间</label>
            <select data-cron-part="hour" onchange="updateCronValue('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">`;
        for (let h = 0; h < 24; h++) {
            const selected = parseInt(hour, 10) === h ? 'selected' : '';
            html += `<option value="${h}" ${selected}>${h.toString().padStart(2, '0')}:00</option>`;
        }
        html += `</select><span class="text-[12px] text-gray-400">推送时间</span></div>`;

        html += `<div class="flex items-center gap-3">
            <label class="text-[12px] text-gray-500 w-12">频率</label>
            <select data-cron-freq="${key}" onchange="updateCronFrequency('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">
                <option value="daily" ${dayOfMonth === '*' && dayOfWeek === '*' ? 'selected' : ''}>每天</option>
                <option value="weekly" ${dayOfMonth === '*' && dayOfWeek !== '*' ? 'selected' : ''}>每周</option>
                <option value="monthly" ${dayOfMonth !== '*' && dayOfWeek === '*' ? 'selected' : ''}>每月</option>
            </select>
        </div>`;

        const showWeekly = dayOfMonth === '*' && dayOfWeek !== '*';
        html += `<div class="flex items-center gap-3 ${showWeekly ? '' : 'hidden'}" data-weekly-row="${key}">
            <label class="text-[12px] text-gray-500 w-12">周几</label>
            <select data-cron-part="dayOfWeek" onchange="updateCronValue('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">
                <option value="1" ${dayOfWeek === '1' ? 'selected' : ''}>周一</option>
                <option value="2" ${dayOfWeek === '2' ? 'selected' : ''}>周二</option>
                <option value="3" ${dayOfWeek === '3' ? 'selected' : ''}>周三</option>
                <option value="4" ${dayOfWeek === '4' ? 'selected' : ''}>周四</option>
                <option value="5" ${dayOfWeek === '5' ? 'selected' : ''}>周五</option>
                <option value="6" ${dayOfWeek === '6' ? 'selected' : ''}>周六</option>
                <option value="0" ${dayOfWeek === '0' ? 'selected' : ''}>周日</option>
            </select>
        </div>`;

        const showMonthly = dayOfMonth !== '*' && dayOfWeek === '*';
        html += `<div class="flex items-center gap-3 ${showMonthly ? '' : 'hidden'}" data-monthly-row="${key}">
            <label class="text-[12px] text-gray-500 w-12">日期</label>
            <select data-cron-part="dayOfMonth" onchange="updateCronValue('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">`;
        for (let d = 1; d <= 28; d++) {
            const selected = parseInt(dayOfMonth, 10) === d ? 'selected' : '';
            html += `<option value="${d}" ${selected}>${d}日</option>`;
        }
        html += `</select></div>`;
        html += `<input type="hidden" data-key="${key}" value="${escapeHtml(currentValue)}"></div>`;
        return html;
    }

    function updateCronFrequency(key) {
        const container = document.querySelector(`[data-cron-group="${key}"]`);
        const freqSelect = container.querySelector(`[data-cron-freq="${key}"]`);
        const weeklyRow = container.querySelector(`[data-weekly-row="${key}"]`);
        const monthlyRow = container.querySelector(`[data-monthly-row="${key}"]`);
        weeklyRow.classList.add('hidden');
        monthlyRow.classList.add('hidden');
        if (freqSelect.value === 'weekly') weeklyRow.classList.remove('hidden');
        else if (freqSelect.value === 'monthly') monthlyRow.classList.remove('hidden');
        updateCronValue(key);
    }

    function updateCronValue(key) {
        const container = document.querySelector(`[data-cron-group="${key}"]`);
        const freqSelect = container.querySelector(`[data-cron-freq="${key}"]`);
        const hourSelect = container.querySelector('[data-cron-part="hour"]');
        const hiddenInput = container.querySelector(`input[data-key="${key}"]`);
        const hour = hourSelect.value;
        let dayOfMonth = '*';
        let dayOfWeek = '*';
        if (freqSelect.value === 'weekly') dayOfWeek = container.querySelector('[data-cron-part="dayOfWeek"]').value;
        else if (freqSelect.value === 'monthly') dayOfMonth = container.querySelector('[data-cron-part="dayOfMonth"]').value;
        hiddenInput.value = `0 ${hour} ${dayOfMonth} * ${dayOfWeek}`;
    }

    async function sendReportNow(pluginId, reportType, btn) {
        const originalHtml = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 发送中...';
        btn.disabled = true;
        try {
            const response = await fetch(`/api/plugins/${encodeURIComponent(pluginId)}/send/${encodeURIComponent(reportType)}`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ dry_run: false })
            });
            let res;
            try {
                res = await response.json();
            } catch (_) {
                showToast('error', '发送失败', '服务器返回非 JSON 响应');
                btn.innerHTML = originalHtml;
                btn.disabled = false;
                return;
            }
            if (isApiSuccess(response, res)) {
                btn.innerHTML = res.dry_run ? '<i class="fa-solid fa-eye"></i> 已演练' : '<i class="fa-solid fa-check"></i> 已发送';
                setTimeout(() => {
                    btn.innerHTML = originalHtml;
                    btn.disabled = false;
                }, 2000);
            } else {
                showToast('error', '发送失败', apiErrorMessage(res, '未知错误'));
                btn.innerHTML = originalHtml;
                btn.disabled = false;
            }
        } catch (e) {
            showToast('error', '请求失败', e.message || '请稍后重试');
            btn.innerHTML = originalHtml;
            btn.disabled = false;
        }
    }

    function closePluginConfig() {
        const modal = document.getElementById('plugin-config-modal');
        const content = document.getElementById('plugin-config-content');
        _pendingSecretClears.clear();
        modal.classList.add('opacity-0');
        content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    document.addEventListener('keydown', event => {
        if (event.key === 'Escape') {
            const modal = document.getElementById('plugin-config-modal');
            if (modal && !modal.classList.contains('hidden')) closePluginConfig();
        }
    });

    async function savePluginConfig() {
        if (!currentPluginId) return;
        const config = {};
        document.querySelectorAll('#plugin-config-body input[data-key]:not([data-type])').forEach(input => {
            const key = input.dataset.key;
            if (input.dataset.secret === 'true') {
                if (_pendingSecretClears.has(key)) {
                    config['clear_' + key] = true;
                } else if (input.value.trim() !== '') {
                    config[key] = input.value.trim();
                }
                return;
            }
            config[key] = input.value;
        });
        document.querySelectorAll('#plugin-config-body textarea[data-key]').forEach(ta => {
            config[ta.dataset.key] = ta.value;
        });
        document.querySelectorAll('#plugin-config-body input[data-type="toggle"]').forEach(cb => {
            config[cb.dataset.key] = cb.checked;
        });
        document.querySelectorAll('#plugin-config-body select[data-type="select"]').forEach(sel => {
            config[sel.dataset.key] = sel.value;
        });
        document.querySelectorAll('#plugin-config-body [data-type="multiselect"]').forEach(container => {
            const key = container.dataset.key;
            const checked = Array.from(container.querySelectorAll('input[type="checkbox"]:checked')).map(cb => cb.value);
            config[key] = checked.join(',');
        });
        document.querySelectorAll('#plugin-config-body input[type="hidden"][data-key]').forEach(input => {
            config[input.dataset.key] = input.value;
        });

        try {
            const response = await fetch(`/api/plugins/${encodeURIComponent(currentPluginId)}/config`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(config)
            });
            const res = await response.json();
            if (isApiSuccess(response, res)) {
                const btn = document.querySelector('#plugin-config-content button[onclick="savePluginConfig()"]');
                if (btn) {
                    const originalHtml = btn.innerHTML;
                    btn.innerHTML = '<i class="fa-solid fa-check mr-1"></i>已保存';
                    btn.classList.add('bg-emerald-500');
                    setTimeout(() => {
                        btn.innerHTML = originalHtml;
                        btn.classList.remove('bg-emerald-500');
                    }, 1500);
                }
                showToast('success', '保存成功', '插件配置已更新');
                if (currentPluginId === 'cloud115') {
                    await openPluginConfig(currentPluginId);
                }
            } else {
                showToast('error', '保存失败', apiErrorMessage(res, '请稍后重试'));
            }
        } catch (err) {
            showToast('error', '保存失败', err.message || '网络异常');
        }
    }

    // ==========================================
    // 插件日志功能
    // ==========================================
    function togglePluginLogs(pluginId) {
        const logsPanel = document.getElementById(`plugin-logs-${pluginId}`);
        if (!logsPanel) return;
        if (logsPanel.classList.contains('hidden')) {
            logsPanel.classList.remove('hidden');
            refreshPluginLogs(pluginId);
        } else {
            logsPanel.classList.add('hidden');
        }
    }

    let pluginLogTimeFormatter = null;

    function formatPluginLogTime(raw) {
        if (raw == null) return '';
        const trimmed = String(raw).trim();
        if (!trimmed) return '';

        let normalized = trimmed;
        const match = trimmed.match(/^(\d{4}-\d{2}-\d{2})[T ](\d{2}:\d{2}:\d{2})(?:\.(\d+))?(?:\s*(Z|z|[+-]\d{2}:?\d{2}))?$/);
        if (match) {
            const frac = match[3] ? `.${match[3].slice(0, 3).padEnd(3, '0')}` : '';
            let tz = match[4] ? match[4].toUpperCase() : 'Z';
            if (/^[+-]\d{4}$/.test(tz)) {
                tz = `${tz.slice(0, 3)}:${tz.slice(3)}`;
            }
            normalized = `${match[1]}T${match[2]}${frac}${tz}`;
        } else if (!/^\d{4}-\d{2}-\d{2}T/.test(trimmed)) {
            return trimmed;
        }

        const date = new Date(normalized);
        if (Number.isNaN(date.getTime())) {
            return trimmed;
        }

        try {
            if (!pluginLogTimeFormatter) {
                pluginLogTimeFormatter = new Intl.DateTimeFormat('zh-CN', {
                    timeZone: 'Asia/Shanghai',
                    year: 'numeric',
                    month: '2-digit',
                    day: '2-digit',
                    hour: '2-digit',
                    minute: '2-digit',
                    second: '2-digit',
                    hour12: false
                });
            }
            const parts = Object.create(null);
            for (const part of pluginLogTimeFormatter.formatToParts(date)) {
                if (part.type !== 'literal') {
                    parts[part.type] = part.value;
                }
            }
            const hour = parts.hour === '24' ? '00' : parts.hour;
            if (parts.year && parts.month && parts.day && hour && parts.minute && parts.second) {
                return `${parts.year}-${parts.month}-${parts.day} ${hour}:${parts.minute}:${parts.second}`;
            }
            return pluginLogTimeFormatter.format(date).replace(/\//g, '-').replace(/ 24:/, ' 00:');
        } catch (_) {
            return trimmed;
        }
    }

    async function refreshPluginLogs(pluginId) {
        const contentEl = document.getElementById(`plugin-logs-content-${pluginId}`);
        if (!contentEl) return;
        contentEl.innerHTML = '<div class="text-gray-400 text-center py-2"><i class="fa-solid fa-spinner fa-spin mr-1"></i>加载中...</div>';

        try {
            const response = await fetch(`/api/plugins/${encodeURIComponent(pluginId)}/logs`, { cache: 'no-store' });
            const res = await response.json();
            if (isApiSuccess(response, res) && Array.isArray(res.data) && res.data.length > 0) {
                contentEl.innerHTML = res.data.map(log => {
                    const levelColor = {
                        error: 'text-red-500',
                        warning: 'text-amber-500',
                        warn: 'text-amber-500',
                        info: 'text-gray-600 dark:text-gray-400'
                    }[log.level] || 'text-gray-600 dark:text-gray-400';

                    const levelIcon = {
                        error: '❌',
                        warning: '⚠️',
                        warn: '⚠️',
                        info: 'ℹ️'
                    }[log.level] || 'ℹ️';

                    return `<div class="flex items-start gap-2 py-1 border-b border-gray-100 dark:border-white/5 last:border-0">
                        <span class="text-gray-400 shrink-0">${escapeHtml(formatPluginLogTime(log.created_at || ''))}</span>
                        <span class="${levelColor}">${levelIcon} ${escapeHtml(log.message || '')}</span>
                    </div>`;
                }).join('');
            } else {
                contentEl.innerHTML = '<div class="text-gray-400 text-center py-4">暂无日志记录</div>';
            }
        } catch (e) {
            contentEl.innerHTML = '<div class="text-red-500 text-center py-2">加载失败</div>';
        }
    }

    async function clearPluginLogs(pluginId) {
        const confirmed = await showConfirm({ type: 'warning', title: '清空日志', message: '确定要清空该插件的日志吗？', confirmText: '清空' });
        if (!confirmed) return;

        try {
            const response = await fetch(`/api/plugins/${encodeURIComponent(pluginId)}/logs/clear`, { method: 'POST' });
            const res = await response.json();
            if (isApiSuccess(response, res)) {
                refreshPluginLogs(pluginId);
            } else {
                showToast('error', '清空失败', apiErrorMessage(res, '请稍后重试'));
            }
        } catch (e) {
            showToast('error', '网络异常', '请稍后重试');
        }
    }

    function escapeHtml(text) {
        const div = document.createElement('div');
        div.textContent = text == null ? '' : String(text);
        return div.innerHTML;
    }

    // 先完成首屏绘制，再请求插件列表，避免阻塞页面骨架显示。
    if (typeof requestAnimationFrame === 'function') {
        requestAnimationFrame(() => requestAnimationFrame(loadPlugins));
    } else {
        setTimeout(loadPlugins, 0);
    }
