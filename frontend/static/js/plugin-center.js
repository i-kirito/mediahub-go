    let currentPluginId = null;
    let _cachedPlugins = null;
    const PLUGIN_ASSET_VERSION = String(window.EMBYPULSE_PLUGIN_CONFIG?.version || 'dev') + '-tg-v3-re0-relay';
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
            const url = new URL(assetPath, window.location.origin);
            if (url.origin !== window.location.origin || url.pathname !== expectedPath) {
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
                return data.detail || data.message || '插件面板加载失败';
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
                if (!plugin || !plugin.panel) throw new Error('插件面板不存在');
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

    async function loadPlugins() {
        const grid = document.getElementById('plugins-grid');
        try {
            const res = await (await fetch('/api/plugins')).json();
            if (res.status !== 'success' || !res.data || res.data.length === 0) {
                grid.innerHTML = `
                <div class="col-span-full flex flex-col items-center justify-center py-20 text-center">
                    <div class="w-20 h-20 rounded-full bg-gray-100 dark:bg-gray-800 flex items-center justify-center mb-4"><i class="fa-solid fa-puzzle-piece text-3xl text-gray-300 dark:text-gray-600"></i></div>
                    <p class="text-[15px] font-semibold text-gray-500 dark:text-gray-400">暂无可用插件</p>
                    <p class="text-[12px] text-gray-400 mt-1">插件将在 app/plugins/ 目录下自动发现</p>
                </div>`;
                return;
            }
            // 已下线/移除插件不在此处展示；保留历史配置和数据不删库。
            const pluginList = res.data.filter(item => !['fcloudpan', 're0_to_fcloudpan', 'smart_collections'].includes(item.id));
            let html = '';
            // 兼容历史后端返回未编入 tailwind.min.css 的 sky 渐变类，避免白字撞白底隐身。
            const normalizeIconGrad = (raw) => String(raw || 'from-violet-500 to-purple-600')
                .replace(/\bfrom-sky-500\b/g, 'from-cyan-500')
                .replace(/\bto-sky-600\b/g, 'to-blue-600');
            pluginList.forEach(p => {
                const iconGrad = normalizeIconGrad(p.icon_color);
                const panelHover = PANEL_BUTTON_HOVER[p.panel?.button_color] || 'hover:text-brand-500';
                const panelIcon = /^fa-[a-z0-9-]+$/.test(p.panel?.button_icon || '') ? p.panel.button_icon : 'fa-window-maximize';
                const panelButton = (p.enabled || p.id === 'aiying') && p.panel ? `
                    <button type="button" data-plugin-panel="${escapeHtml(p.id)}" class="text-[12px] font-bold text-gray-500 ${panelHover} transition-colors px-3 py-1.5 rounded-lg hover:bg-gray-50 dark:hover:bg-white/5">
                        <i class="fa-solid ${panelIcon} mr-1.5"></i>${escapeHtml(p.panel.button_text)}
                    </button>` : '';
                const configButton = p.panel?.hide_config ? '' : (p.merged_ids ? `
                    <button onclick="openMergedCloudConfig()" class="text-[12px] font-bold text-gray-500 hover:text-brand-500 transition-colors px-3 py-1.5 rounded-lg hover:bg-gray-50 dark:hover:bg-white/5"><i class="fa-solid fa-sliders mr-1.5"></i>配置</button>` : `
                    <button onclick="openPluginConfig('${p.id}')" class="text-[12px] font-bold text-gray-500 hover:text-brand-500 transition-colors px-3 py-1.5 rounded-lg hover:bg-gray-50 dark:hover:bg-white/5"><i class="fa-solid fa-gear mr-1.5"></i>配置</button>`);
                const toggleCall = p.merged_ids
                    ? `togglePluginGroup('${p.merged_ids.join(',')}', this.checked, this)`
                    : `togglePlugin('${p.id}', this.checked, this)`;
                html += `
                <div class="plugin-lazy-card bg-white dark:bg-[#1C1C1E] rounded-2xl border border-gray-100 dark:border-white/5 shadow-sm hover:shadow-md transition-all p-5 flex flex-col gap-4 relative overflow-hidden">
                    <div class="flex items-start gap-3.5">
                        <div class="w-12 h-12 rounded-2xl bg-gradient-to-br ${escapeHtml(iconGrad)} flex items-center justify-center shrink-0 shadow-lg">
                            <i class="fa-solid ${escapeHtml(p.icon)} text-white text-[18px]"></i>
                        </div>
                        <div class="flex-1 min-w-0">
                            <div class="flex items-center gap-2">
                                <h3 class="text-[15px] font-bold text-gray-900 dark:text-white truncate">${escapeHtml(p.name)}</h3>
                                <span class="text-[9px] font-mono text-gray-400 bg-gray-100 dark:bg-gray-800 px-1.5 py-0.5 rounded shrink-0">v${escapeHtml(p.version)}</span>
                            </div>
                            <p class="text-[12px] text-gray-500 mt-1 line-clamp-2 leading-relaxed">${escapeHtml(p.description)}</p>
                            ${p.author ? `<p class="text-[10px] text-gray-400 mt-1.5"><i class="fa-solid fa-code-branch text-[8px] mr-1"></i>${escapeHtml(p.author)}</p>` : ''}
                        </div>
                    </div>
                    <div class="grid grid-cols-2 gap-2 text-[10px]">
                        <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2.5"><div class="text-gray-400 mb-1">权限</div><div class="font-bold text-gray-700 dark:text-gray-200 truncate" title="${escapeHtml((p.permissions || []).join('、'))}">${escapeHtml((p.permissions || []).join('、'))}</div></div>
                        <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2.5"><div class="text-gray-400 mb-1">兼容版本</div><div class="font-bold text-emerald-600">MediaHub ${escapeHtml(p.compatibility || '当前版本')}</div></div>
                        <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2.5"><div class="text-gray-400 mb-1">最后运行</div><div class="font-bold text-gray-700 dark:text-gray-200 truncate">${escapeHtml(p.runtime?.last_run || '暂无记录')}</div></div>
                        <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2.5"><div class="text-gray-400 mb-1">下次运行</div><div class="font-bold text-indigo-600">${escapeHtml(p.runtime?.next_run || '未配置')}</div></div>
                    </div>
                    <div class="flex items-center justify-between text-[10px] text-gray-400 px-1" title="插件与主程序同进程运行，无法准确拆分单插件内存和 CPU">
                        <span><i class="fa-solid fa-gauge-high mr-1"></i>24h 日志 ${Number(p.runtime?.logs_24h || 0)} · 错误 ${Number(p.runtime?.errors_24h || 0)}</span>
                        <span>${Number(p.runtime?.route_count || 0)} 个接口 · 共享进程资源</span>
                    </div>
                    <div class="flex items-center justify-between pt-3 border-t border-gray-100 dark:border-white/5">
                        <div class="flex gap-1">
                            ${configButton}
                            <button onclick="togglePluginLogs('${p.id}')" class="text-[12px] font-bold text-gray-500 hover:text-blue-500 transition-colors px-3 py-1.5 rounded-lg hover:bg-gray-50 dark:hover:bg-white/5"><i class="fa-solid fa-file-lines mr-1.5"></i>日志</button>
                            ${panelButton}
                        </div>
                        <label class="relative inline-flex items-center cursor-pointer">
                            <input type="checkbox" class="sr-only peer" ${p.enabled ? 'checked' : ''} onchange="${toggleCall}">
                            <div class="w-10 h-5 bg-gray-200 peer-focus:outline-none rounded-full peer dark:bg-gray-700 peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all dark:border-gray-600 peer-checked:bg-brand-500 shadow-inner"></div>
                        </label>
                    </div>
                    <!-- 插件日志区域 -->
                    <div id="plugin-logs-${p.id}" class="hidden mt-3 pt-3 border-t border-gray-100 dark:border-white/5">
                        <div class="bg-gray-50 dark:bg-black/20 rounded-xl p-3 max-h-[200px] overflow-y-auto mac-scrollbar">
                            <div class="flex items-center justify-between mb-2">
                                <span class="text-[11px] font-bold text-gray-500 dark:text-gray-400">运行日志</span>
                                <div class="flex gap-2">
                                    <button onclick="refreshPluginLogs('${p.id}')" class="text-[10px] text-gray-400 hover:text-brand-500 transition-colors"><i class="fa-solid fa-rotate mr-1"></i>刷新</button>
                                    <button onclick="clearPluginLogs('${p.id}')" class="text-[10px] text-gray-400 hover:text-red-500 transition-colors"><i class="fa-solid fa-trash mr-1"></i>清空</button>
                                </div>
                            </div>
                            <div id="plugin-logs-content-${p.id}" class="space-y-1.5 text-[11px] font-mono">
                                <div class="text-gray-400 text-center py-2">点击刷新加载日志</div>
                            </div>
                        </div>
                    </div>
                </div>`;
            });
            grid.innerHTML = html;
            _cachedPlugins = res.data;
            grid.querySelectorAll('[data-plugin-panel]').forEach(button => {
                button.addEventListener('click', () => PluginPanelLoader.open(button.dataset.pluginPanel, button));
            });
        } catch(e) { grid.innerHTML = '<div class="col-span-full text-center py-16 text-gray-400">加载失败</div>'; }
    }

    async function togglePluginGroup(ids, enabled, el) {
        if (!Array.isArray(ids)) ids = String(ids || '').split(',').map(id => id.trim()).filter(Boolean);
        try {
            for (const id of ids) {
                const res = await fetch(`/api/plugins/${id}/toggle`, {
                    method: 'POST', headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({enabled})
                });
                const data = await res.json();
                if (!res.ok || data.status !== 'success') throw new Error(data.message || '操作失败');
            }
            _cachedPlugins = null;
            await loadPlugins();
        } catch (error) {
            el.checked = !enabled;
            showToast('error', '操作失败', error.message || '请稍后重试');
        }
    }

    async function togglePlugin(id, enabled, el) {
        const res = await fetch(`/api/plugins/${id}/toggle`, { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify({enabled}) });
        const data = await res.json();
        if (data.status === 'success') {
            _cachedPlugins = null;
            await loadPlugins();
        } else {
            el.checked = !enabled;
            showToast('error', '操作失败', data.message || '请稍后重试');
        }
    }

    function mergedFieldHtml(target, field, value) {
        const key = escapeHtml(field.key || '');
        const label = escapeHtml(field.label || field.key || '');
        const hint = escapeHtml(field.hint || field.help || '');
        const val = value === undefined || value === null ? (field.default ?? '') : value;
        const inputType = field.type === 'password' ? 'password' : field.type === 'number' ? 'number' : field.type === 'url' ? 'url' : field.key === 'rss_schedule_time' ? 'time' : 'text';
        const checked = ['boolean','toggle'].includes(field.type) && (val === true || val === 1 || val === '1' || val === 'true');
        const control = ['boolean','toggle'].includes(field.type)
            ? '<label class="relative inline-flex items-center cursor-pointer mt-1"><input type="checkbox" data-merged-target="' + target + '" data-key="' + key + '" data-type="toggle" class="sr-only peer" ' + (checked ? 'checked' : '') + '><div class="w-10 h-5 bg-gray-200 peer-focus:outline-none rounded-full peer dark:bg-gray-700 peer-checked:bg-emerald-500 shadow-inner after:content-[\'\'] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:after:translate-x-full peer-checked:after:border-white"></div></label>'
            : field.type === 'textarea'
            ? '<textarea rows="5" data-merged-target="' + target + '" data-key="' + key + '" placeholder="' + escapeHtml(field.placeholder || '') + '" class="w-full mt-1 bg-gray-50 dark:bg-black/20 border border-gray-200 dark:border-white/10 rounded-xl px-3 py-2.5 text-[12px] text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-emerald-500">' + escapeHtml(val) + '</textarea>'
            : '<input type="' + inputType + '" data-merged-target="' + target + '" data-key="' + key + '" value="' + escapeHtml(val) + '" placeholder="' + escapeHtml(field.placeholder || '') + '" class="w-full bg-gray-50 dark:bg-black/20 border border-gray-200 dark:border-white/10 rounded-xl px-3 py-2.5 text-[12px] text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-emerald-500">';
        return '<label class="block ' + (field.type === 'textarea' ? 'md:col-span-2' : '') + '"><span class="text-[11px] font-bold text-gray-600 dark:text-gray-300">' + label + '</span>' + (hint ? '<span class="block text-[10px] text-gray-400 mt-1">' + hint + '</span>' : '') + control + '</label>';
    }

    let fcloudCheckinBusy = false;
    let fcloudCheckinToday = null;
    let fcloudAccountRequest = 0;

    function fcloudAccountCard() {
        const tab = (id, icon, label, active) => '<button type="button" data-fcloud-tab="' + id + '" onclick="switchFCloudTab(\'' + id + '\')" class="fcloud-tab px-3 py-2 text-[11px] font-bold ' + (active ? 'text-emerald-600 dark:text-emerald-400 border-b-2 border-emerald-500' : 'text-gray-500 dark:text-zinc-400 hover:text-emerald-600 dark:hover:text-emerald-300') + '"><i class="fa-solid ' + icon + ' mr-1"></i>' + label + '</button>';
        return '<div id="fcloudpan-account-card" class="rounded-2xl border border-slate-200 dark:border-white/10 bg-slate-50/80 dark:bg-white/[0.03] overflow-hidden"><style>#fcloudpan-account-card .fcloud-tab{font-size:12px!important;line-height:1.5!important;font-weight:700!important;letter-spacing:.02em!important;color:#475569!important}html.dark #fcloudpan-account-card .fcloud-tab{color:#cbd5e1!important}#fcloudpan-account-card .fcloud-tab.text-emerald-600,html.dark #fcloudpan-account-card .fcloud-tab.dark\\:text-emerald-400{color:#34d399!important}html.dark #fcloudpan-account-card>div:nth-child(3){background:#18181b!important;border-color:#27272a!important}</style>' +
            '<div class="flex items-center justify-between px-4 py-3 border-b border-slate-200 dark:border-white/10"><div class="flex items-center gap-3"><div class="w-8 h-8 rounded-xl bg-emerald-500 text-white flex items-center justify-center"><i class="fa-solid fa-box-open"></i></div><div><div class="text-[13px] font-black text-gray-800 dark:text-gray-100">Studio 资源中心 </div><div class="text-[10px] text-gray-400">多账号 · 随机签到 · 安全解锁队列</div></div></div><div class="flex items-center gap-1"><button type="button" onclick="loadFCloudPanAccount(true)" class="w-8 h-8 rounded-lg text-gray-400 hover:text-emerald-600 hover:bg-white dark:hover:bg-white/10"><i class="fa-solid fa-rotate"></i></button></div></div>' +
            '<div class="flex items-center gap-1 px-3 border-b border-slate-200 dark:border-white/10 bg-white/50 dark:bg-[#18181b]">' + tab('overview', 'fa-chart-pie', '概览', true) + tab('account', 'fa-users', '账号', false) + tab('unlock', 'fa-sliders', '解锁设置', false) + tab('checkin', 'fa-calendar-check', '签到记录', false) + tab('queue', 'fa-list-check', '解锁与转发', false) + '</div>' +
            '<div id="fcloudpan-account-content" class="p-4 text-[11px] text-gray-400">正在读取账户信息…</div>' +
            '<div id="fcloudpan-tab-account" class="hidden p-4"></div><div id="fcloudpan-tab-unlock" class="hidden p-4"></div>' +
            '<div id="fcloudpan-tab-checkin" class="hidden p-4"><div id="fcloudpan-checkin-status" class="rounded-xl bg-emerald-50 dark:bg-emerald-500/10 px-3 py-3 text-[11px] text-emerald-700 dark:text-emerald-300" role="status">正在读取签到状态…</div><div class="flex flex-wrap items-center gap-2 mt-3"><button type="button" data-checkin-action onclick="runFCloudPanCheckin(\'STANDARD\')" class="px-3 py-1.5 rounded-lg bg-emerald-500 hover:bg-emerald-600 text-white text-[11px] font-bold">立即标准签到</button><button type="button" data-checkin-action onclick="runFCloudPanCheckin(\'LAS_VEGAS\')" class="px-3 py-1.5 rounded-lg bg-indigo-500 hover:bg-indigo-600 text-white text-[11px] font-bold">立即幸运签到</button></div><div id="fcloudpan-checkin-feedback" class="mt-3 text-[12px] text-slate-600 dark:text-gray-300" role="status" aria-live="polite"></div><div id="fcloudpan-checkin-history" class="mt-4">正在读取签到记录…</div><div class="mt-4 rounded-2xl border border-slate-200 dark:border-white/10 bg-white/70 dark:bg-white/[0.03] p-4"><div class="text-[12px] font-black text-slate-700 dark:text-gray-100 mb-3"><i class="fa-solid fa-clock text-emerald-500 mr-1"></i>定时签到</div><label class="flex items-center gap-2 text-[11px] text-gray-600 dark:text-gray-300"><input type="checkbox" data-merged-target="fcloudpan" data-key="auto_checkin" data-type="toggle" id="fcloud-auto-checkin" class="w-4 h-4 accent-emerald-500">启用每日定时签到</label><div class="grid grid-cols-1 md:grid-cols-2 gap-3 mt-3"><label class="block"><span class="text-[10px] text-gray-400">签到模式</span><select data-merged-target="fcloudpan" data-key="checkin_mode" id="fcloud-checkin-mode" class="w-full mt-1 rounded-xl border border-slate-200 dark:border-white/10 bg-gray-50 dark:bg-black/20 px-3 py-2 text-[11px]"><option value="STANDARD">标准签到</option><option value="LAS_VEGAS">幸运签到</option></select></label><label class="block"><span class="text-[10px] text-gray-400">执行时间</span><input type="time" data-merged-target="fcloudpan" data-key="checkin_time" id="fcloud-checkin-time" value="09:00" class="w-full mt-1 rounded-xl border border-slate-200 dark:border-white/10 bg-gray-50 dark:bg-black/20 px-3 py-2 text-[11px]"></label></div><div class="text-[10px] text-gray-400 mt-2">按北京时间每天执行；服务重启会补执行当天遗漏的任务。</div></div></div>' +
            '<div id="fcloudpan-tab-queue" class="hidden p-4"><div class="flex items-center justify-between mb-3"><h5 class="text-[12px] font-bold text-gray-800 dark:text-gray-200">解锁与转发记录</h5><button type="button" onclick="loadFCloudPanForwardHistory()" class="text-[11px] text-sky-600 dark:text-sky-400">刷新</button></div><div id="fcloudpan-forward-history" class="text-[12px] text-gray-400">正在读取转发记录…</div></div></div>';
    }

    function switchFCloudTab(id) {
        const root = document.getElementById('fcloudpan-account-card');
        if (!root) return;
        ['overview', 'account', 'unlock', 'checkin', 'queue'].forEach(name => {
            const panel = name === 'overview' ? document.getElementById('fcloudpan-account-content') : document.getElementById('fcloudpan-tab-' + name);
            if (panel) panel.classList.toggle('hidden', name !== id);
            const button = root.querySelector('[data-fcloud-tab="' + name + '"]');
            if (button) button.className = 'fcloud-tab px-3 py-2 text-[11px] font-bold ' + (name === id ? 'text-emerald-600 dark:text-emerald-400 border-b-2 border-emerald-500' : 'text-gray-500 dark:text-zinc-400 hover:text-emerald-600 dark:hover:text-emerald-300');
            if (name === 'queue' && id === 'queue') loadFCloudPanForwardHistory();
            if (name === id && ['checkin','unlock'].includes(id)) loadStudioSchedules();
        });
    }

    async function loadFCloudPanForwardHistory() {
        const el = document.getElementById('fcloudpan-forward-history');
        if (!el) return;
        try {
            const response = await fetch('/api/plugins/fcloudpan/unlock-history', {cache:'no-store'});
            const result = await response.json();
            if (!response.ok || result.status !== 'success') throw new Error(result.detail || result.message || '读取失败');
            const rows = Array.isArray(result.data) ? result.data : [];
            if (!rows.length) { el.innerHTML = '<p class="py-3">暂无转发记录。</p>'; return; }
            const stateLabel = {success:'成功',published:'已发布',waiting:'排队',queued:'排队',running:'执行中',transferring:'转存中',ready:'待发布',publishing:'发布中',failed:'失败',duplicate:'同链接重复',review:'需人工复核',unknown:'待核验',unpublished:'未发布'};
            const reviewLabel = message => { const text=String(message||''); if (text.includes('没有 115') || text.includes('没有115')) return '未发布 · 无可用 115 资源'; if (text.includes('失效')) return '未发布 · 分享已失效'; if (text.includes('超时')) return '未发布 · 读取超时'; return '未发布 · 需人工复核'; };
            el.innerHTML = '<div class="space-y-2">' + rows.map(row => {
                const states = (row.unlock_job_id ? '解锁' + (stateLabel[row.unlock_status] || row.unlock_status) + ' · 转存' + (stateLabel[row.transfer_status] || '未完成') + ' · ' : '') + (stateLabel[row.status] || row.status);
                const when = row.created_at ? new Date(row.created_at).toLocaleString('zh-CN',{hour12:false}) : '';
                const info = (row.source || '') + (row.unlock_job_id ? ' · 解锁任务 #' + row.unlock_job_id : '') + (row.resource_id ? ' · 发布 ID ' + row.resource_id : '');
                return '<div class="rounded-xl border border-slate-200 dark:border-white/10 bg-white/70 dark:bg-white/[0.03] px-3 py-2.5"><div class="flex flex-wrap items-center justify-between gap-2"><span class="font-bold text-gray-700 dark:text-gray-200">' + escapeHtml(row.title || '未命名资源') + '</span><span class="text-[11px] ' + (row.status === 'published' ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-300') + '">' + escapeHtml(row.status === 'review' ? reviewLabel(row.message) : states) + '</span></div><div class="text-[11px] text-gray-500 dark:text-gray-400 mt-1 break-all">' + escapeHtml(info) + '</div><div class="text-[11px] text-gray-400 mt-1">' + escapeHtml(when) + '</div>' + (row.message ? '<div class="text-[11px] text-gray-500 dark:text-gray-400 mt-1">' + escapeHtml(row.message) + '</div>' : '') + '</div>';
            }).join('') + '</div>';
        } catch (error) { el.innerHTML = '<p class="text-rose-500 py-3">转发记录读取失败：' + escapeHtml(error.message || '请稍后重试') + '</p>'; }
    }

    function fcloudAccountValue(obj, key, fallback = '') {
        if (!obj || typeof obj !== 'object') return fallback;
        const value = obj[key] ?? (obj.data && obj.data[key]);
        return value === undefined || value === null || value === '' ? fallback : value;
    }

    function updateFCloudCheckinButtons() {
        const today = new Date().toLocaleDateString('sv-SE', {timeZone: 'Asia/Shanghai'});
        document.querySelectorAll('[data-checkin-action]').forEach(button => {
            button.disabled = fcloudCheckinBusy || fcloudCheckinToday === today;
            button.style.opacity = button.disabled ? '0.5' : '';
            button.style.cursor = button.disabled ? 'not-allowed' : '';
        });
    }

    function renderFCloudPanCheckin(result) {
        const status = document.getElementById('fcloudpan-checkin-status');
        const history = document.getElementById('fcloudpan-checkin-history');
        if (!status || !history) return;
        const checkin = result?.checkin?.data || result?.checkin;
        if (!checkin || typeof checkin.checkedInToday !== 'boolean') {
            status.textContent = result?.errors?.checkin || result?.message || '签到状态暂不可用';
            history.innerHTML = '<p class="text-[12px] text-amber-600 dark:text-amber-300">无法读取签到记录，请检查 Key 的 account:read 权限后点击刷新。</p>';
            updateFCloudCheckinButtons();
            return;
        }
        if (!result.cached) fcloudCheckinToday = checkin.checkedInToday ? checkin.today : null;
        const prefix = result.cached ? '缓存状态 · ' : '';
        const reward = checkin.todayReward;
        status.textContent = prefix + (checkin.checkedInToday ? '今日已签到' : '今日未签到') +
            (reward !== null && reward !== undefined ? ' · 获得 ' + reward + ' ' + (checkin.pointName || '积分') : '') +
            ' · 连续 ' + (checkin.currentStreak ?? '—') + ' 天 · 累计 ' + (checkin.totalDays ?? '—') + ' 天';
        const records = Array.isArray(checkin.recent) ? checkin.recent.filter(x => x && typeof x === 'object') : [];
        const rows = records.slice().sort((a,b) => String(b.checkedInOn || '').localeCompare(String(a.checkedInOn || '')));
        const heading = '<div class="flex items-center justify-between gap-2 mb-2"><h5 class="text-[12px] font-bold text-gray-800 dark:text-gray-200">最近签到记录</h5><button type="button" onclick="loadFCloudPanAccount(true)" class="text-[11px] text-sky-600 dark:text-sky-400">刷新记录</button></div>';
        history.innerHTML = heading + (rows.length ? '<div style="overflow-x:auto"><table style="width:100%;text-align:left;border-collapse:collapse" class="text-[12px] text-gray-700 dark:text-gray-300"><thead><tr><th style="padding:8px">签到日期</th><th style="padding:8px">奖励积分</th><th style="padding:8px">签到后积分</th><th style="padding:8px">签到时间</th></tr></thead><tbody>' + rows.map(row => {
            const rawTime = new Date(row.completedAt || '');
            const completed = Number.isNaN(rawTime.getTime()) ? '—' : rawTime.toLocaleString('zh-CN', {hour12:false});
            return '<tr style="border-top:1px solid rgba(148,163,184,.18)"><td style="padding:10px 8px;white-space:nowrap">' + escapeHtml(row.checkedInOn || '—') + '</td><td style="padding:10px 8px">' + escapeHtml(row.reward ?? '—') + '</td><td style="padding:10px 8px">' + escapeHtml(row.balanceAfter ?? '—') + '</td><td style="padding:10px 8px;white-space:nowrap">' + escapeHtml(completed) + '</td></tr>';
        }).join('') + '</tbody></table></div>' : '<p class="text-[12px] text-gray-400 py-3">暂无签到记录</p>');
        updateFCloudCheckinButtons();
    }

    function renderFCloudPanAccount(result) {
        renderFCloudPanCheckin(result);
        const el = document.getElementById('fcloudpan-account-content');
        if (!el) return;
        if (!result || result.available === false) {
            el.innerHTML = '<div class="rounded-xl bg-amber-50 dark:bg-amber-500/10 text-amber-700 dark:text-amber-300 px-3 py-2">' + escapeHtml(result?.message || '账户信息暂不可用') + '</div>';
            return;
        }
        const identity = result.identity?.data || result.identity || {};
        const credit = result.credit?.data || result.credit || {};
        const checkin = result.checkin?.data || result.checkin || {};
        // FCloudPan's cloud identity alias is generated and may vary per key;
        // this Studio instance is bound to the user's community profile name.
        const alias = '回归观影的小辣鸡';
        const honey = fcloudAccountValue(credit, 'availableBalance', '—');
        const points = fcloudAccountValue(checkin, 'points', '—');
        const pointName = fcloudAccountValue(checkin, 'pointName', '网盘积分');
        const checked = Boolean(fcloudAccountValue(checkin, 'checkedInToday', false));
        const streak = fcloudAccountValue(checkin, 'currentStreak', 0);
        const totalDays = fcloudAccountValue(checkin, 'totalDays', 0);
        const stat = (label, value, icon, color) => '<div class="rounded-xl bg-white dark:bg-black/20 border border-slate-100 dark:border-white/5 px-3 py-2.5"><div class="flex items-center justify-between text-[10px] text-gray-400"><span>' + label + '</span><i class="fa-solid ' + icon + ' text-' + color + '-500"></i></div><div class="text-xl font-black text-slate-700 dark:text-gray-100 mt-1">' + value + '</div></div>';
        el.innerHTML = '<div class="grid grid-cols-2 md:grid-cols-4 gap-2 mb-4">' + stat('账号', '1', 'fa-users', 'blue') + stat('主账号', '1', 'fa-star', 'amber') + stat('今日签到', checked ? '1' : '0', 'fa-calendar-check', 'emerald') + stat('待待任务', '0', 'fa-list-check', 'violet') + '</div>' +
            '<div class="grid grid-cols-1 md:grid-cols-2 gap-3"><div class="rounded-2xl bg-white dark:bg-black/20 border border-slate-100 dark:border-white/5 p-4"><div class="flex items-center justify-between mb-3"><h5 class="font-black text-[12px] text-slate-700 dark:text-gray-100"><i class="fa-solid fa-star text-amber-500 mr-1"></i>主账号</h5><span class="text-[10px] text-gray-400">' + (result.cached ? '缓存数据，正在刷新' : '刚刚更新') + '</span></div><div class="flex items-center gap-3"><div class="w-10 h-10 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 flex items-center justify-center"><i class="fa-solid fa-user"></i></div><div><div class="font-bold text-[12px] text-slate-700 dark:text-gray-100">' + escapeHtml(alias) + '</div><div class="text-[10px] text-gray-400">API 已授权</div></div></div><div class="grid grid-cols-3 gap-2 mt-4">' + stat('积分', points, 'fa-coins', 'amber') + stat('累计签到', totalDays, 'fa-calendar-check', 'emerald') + stat('蜂蜜余额', honey, 'fa-droplet', 'blue') + '</div><div class="mt-3 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 px-3 py-2 text-[10px] text-emerald-700 dark:text-emerald-300"><i class="fa-regular fa-clock mr-1"></i>' + (checked ? '今日已完成签到' : '今日尚未签到') + '</div></div>' +
            '<div class="rounded-2xl bg-white dark:bg-black/20 border border-slate-100 dark:border-white/5 p-4"><h5 class="font-black text-[12px] text-slate-700 dark:text-gray-100 mb-3"><i class="fa-solid fa-wave-square text-emerald-500 mr-1"></i>今日用量</h5><div class="grid grid-cols-3 gap-2">' + stat('总调用', '—', 'fa-chart-line', 'blue') + stat('成功', '—', 'fa-circle-check', 'emerald') + stat('失败', '—', 'fa-circle-xmark', 'rose') + '</div><div class="mt-4 text-[10px] text-gray-400">连续签到 ' + escapeHtml(streak) + ' 天 · 累计签到 ' + escapeHtml(totalDays) + ' 天</div></div></div>' +
            '<div class="mt-3 rounded-xl bg-blue-50 dark:bg-blue-500/10 px-3 py-2.5 text-[10px] text-blue-700 dark:text-blue-300"><i class="fa-solid fa-circle-info mr-1"></i>面板优先读取本地缓存；只有缓存过期或手动刷新时才访问 FCloudPan API。</div>';
    }

    async function loadFCloudPanAccount(force = false) {
        const el = document.getElementById('fcloudpan-account-content');
        if (!el) return false;
        const requestId = ++fcloudAccountRequest;
        if (!force) {
            try {
                const cached = JSON.parse(localStorage.getItem('embypulse:fcloudpan:account') || 'null');
                if (cached?.data?.available === true) renderFCloudPanAccount({...cached.data, cached:true});
            } catch (_) {}
        }
        try {
            const response = await fetch('/api/plugins/fcloudpan/account' + (force ? '?refresh=true' : ''), {cache:'no-store'});
            const result = await response.json();
            if (requestId !== fcloudAccountRequest) return false;
            if (!response.ok) throw new Error(result.detail || result.message || '读取失败');
            if (result.available === true) {
                try { localStorage.setItem('embypulse:fcloudpan:account', JSON.stringify({savedAt:Date.now(),data:result})); } catch (_) {}
            } else {
                try { localStorage.removeItem('embypulse:fcloudpan:account'); } catch (_) {}
            }
            // Always render refresh failures; old cached balances must not mask permission errors.
            renderFCloudPanAccount(result);
            return result.available === true;
        } catch (error) {
            if (requestId === fcloudAccountRequest) renderFCloudPanAccount({available:false,message:error.message || '账户信息读取失败，请稍后重试'});
            return false;
        }
    }

    async function runFCloudPanCheckin(mode) {
        if (fcloudCheckinBusy || !['STANDARD', 'LAS_VEGAS'].includes(mode)) return;
        fcloudCheckinBusy = true;
        updateFCloudCheckinButtons();
        const feedback = document.getElementById('fcloudpan-checkin-feedback');
        if (feedback) feedback.textContent = '正在签到…';
        try {
            const response = await fetch('/api/plugins/fcloudpan/account/checkin', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({mode})});
            const result = await response.json();
            if (!response.ok || result.status !== 'success') throw new Error(result.detail || result.message || '签到失败');
            const remote = result.data?.data || result.data || {};
            fcloudCheckinToday = remote.today || new Date().toLocaleDateString('sv-SE', {timeZone:'Asia/Shanghai'});
            const message = (mode === 'LAS_VEGAS' ? '幸运签到成功' : '标准签到成功') + '，正在更新积分与记录。';
            if (feedback) feedback.textContent = message;
            showToast('success', '签到成功', message);
            const refreshed = await loadFCloudPanAccount(true);
            if (feedback) feedback.textContent = refreshed ? '签到完成，积分和记录已更新。' : '签到已成功，但记录刷新失败。补齐读取权限后点击“刷新记录”，无需重复签到。';
        } catch (error) {
            if (feedback) feedback.textContent = error.message || '签到失败，请刷新状态后重试';
            showToast('error', '签到失败', error.message || '请稍后重试');
        } finally {
            fcloudCheckinBusy = false;
            updateFCloudCheckinButtons();
        }
    }

    let studioSchedulesTimer = null;
    async function loadStudioSchedules() {
        clearTimeout(studioSchedulesTimer);
        const localTime = value => value ? new Date(value).toLocaleString('zh-CN',{hour12:false}) : '—';
        await Promise.all(['rss','checkin'].map(async name => {
            const el = document.getElementById(name === 'rss' ? 'studio-rss-schedule' : 'studio-checkin-schedule');
            if (!el) return;
            try {
                const response = await fetch(name === 'rss' ? '/api/plugins/re0-forwarder/rss/schedule' : '/api/plugins/fcloudpan/schedule',{cache:'no-store'});
                const result = await response.json();
                if (!response.ok || result.status !== 'success') throw new Error(result.detail || '调度状态读取失败');
                const data = result.data;
                el.innerHTML = '<strong>' + (data.worker.running ? '调度器运行中' : '调度器未运行') + '</strong><div class="mt-1">' + (data.enabled ? '下次执行：' + escapeHtml(localTime(data.next_run_at)) : '定时任务已关闭') + '</div><div class="mt-1">最近检查：' + escapeHtml(localTime(data.worker.last_tick_at)) + '</div>';
                if (data.waiting_for) el.innerHTML += '<div class="mt-1 text-amber-600">' + escapeHtml(data.waiting_for) + '</div>';
                if (name === 'checkin' && data.history?.length) {
                    el.innerHTML += '<div class="mt-3 font-bold">本地签到执行记录</div>' + data.history.slice(0,5).map(row => '<div class="mt-2">' + escapeHtml(row.day) + ' · ' + (row.trigger_type === 'daily' ? '定时' : '手动') + ' · ' + ({success:'成功',failed:'失败',processing:'执行中'}[row.status] || row.status) + (row.reward != null ? ' · ' + (row.reward>0?'+':'') + escapeHtml(row.reward) + ' 积分' : '') + '<div class="text-[11px] mt-1">' + escapeHtml(row.message || '') + '</div></div>').join('');
                }
            } catch (e) { el.textContent = e.message; }
        }));
        if (!document.getElementById('plugin-config-modal')?.classList.contains('hidden')) studioSchedulesTimer=setTimeout(loadStudioSchedules,15000);
    }

    let studioRssTimer = null;
    let studioRssStarting = false;
    function rssExecutionCard(values) {
        const count = Math.max(1, Math.min(100, Number(values.rss_daily_limit) || 10));
        return '<div class="mt-3 rounded-2xl border border-blue-100 dark:border-blue-500/20 bg-white/70 dark:bg-white/[0.03] p-4"><div class="flex flex-wrap items-center gap-2"><label class="text-[12px] text-gray-700 dark:text-gray-200">本次发布数量 <input id="studio-rss-limit" type="number" min="1" max="100" value="' + count + '" class="w-20 ml-2 rounded-lg border border-gray-200 dark:border-white/10 bg-gray-50 dark:bg-black/20 px-2 py-1.5"></label><button id="studio-rss-run" type="button" onclick="runStudioRss()" class="rounded-lg bg-blue-600 hover:bg-blue-700 text-white px-3 py-2 text-[12px] font-bold">立即执行</button><button type="button" onclick="loadStudioRssRuns()" class="px-2 py-2 text-[12px] text-sky-600 dark:text-sky-400">刷新记录</button></div><p class="mt-2 text-[11px] text-gray-500 dark:text-gray-400">执行前保存当前设置。成功发布才计数；每日累计不会超过上方总额度。</p><div id="studio-rss-schedule" class="mt-3 text-[12px] text-gray-600 dark:text-gray-300" role="status">正在检查发布调度器…</div><div id="studio-rss-progress" class="mt-3 text-[12px] text-gray-700 dark:text-gray-200" role="status" aria-live="polite">正在读取执行记录…</div></div>';
    }
    async function runStudioRss() {
        if (studioRssStarting) return;
        const limit = Number(document.getElementById('studio-rss-limit')?.value);
        if (!Number.isInteger(limit) || limit < 1 || limit > 100) { showToast('error','数量无效','请输入 1–100 的整数'); return; }
        studioRssStarting = true;
        const button = document.getElementById('studio-rss-run');
        if (button) button.disabled = true;
        try {
            if (!await saveMergedCloudConfig()) return;
            const response = await fetch('/api/plugins/re0-forwarder/rss/run', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({limit})});
            const result = await response.json();
            if (!response.ok || result.status !== 'success') throw new Error(result.detail || result.message || '启动失败');
            showToast('success','任务已启动',result.message);
            await loadStudioRssRuns();
        } catch (error) { showToast('error','执行失败',error.message); }
        finally { studioRssStarting = false; if (button) button.disabled = false; }
    }
    async function stopStudioRss(id) {
        const response = await fetch('/api/plugins/re0-forwarder/rss/stop', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({run_id:id})});
        if (!response.ok) { showToast('error','停止失败','请刷新后重试'); return; }
        await loadStudioRssRuns();
    }
    async function loadStudioRssRuns() {
        clearTimeout(studioRssTimer);
        const el = document.getElementById('studio-rss-progress');
        if (!el || document.getElementById('plugin-config-modal')?.classList.contains('hidden')) return;
        const labels = {queued:'排队中',running:'执行中',completed:'已完成',exhausted:'候选不足',blocked:'待核验',cancelled:'已停止',pending:'待处理',prepared:'已核验',transferring:'解锁转存中',ready:'准备发布',publishing:'发布中',published:'已发布',duplicate:'重复跳过',skipped:'未命中规则',review:'待审核',failed:'失败',unknown:'结果待确认'};
        try {
            const response = await fetch('/api/plugins/re0-forwarder/rss/runs', {cache:'no-store'});
            const result = await response.json();
            if (!response.ok) throw new Error(result.detail || '读取执行记录失败');
            const runs = Array.isArray(result.data) ? result.data : [];
            if (!runs.length) { el.textContent = '尚未执行。可立即试运行，或等待已启用订阅的每日计划。'; return; }
            el.innerHTML = runs.slice(0,3).map((run,index) => {
                const batchName = (run.day || '') + ' · ' + (run.trigger === 'daily' ? '定时发布' : '手动执行');
                const started = run.created_at ? new Date(run.created_at.replace(' ','T') + 'Z').toLocaleTimeString('zh-CN',{hour12:false}) : '';
                // The denominator counts inspected entries, not the quota or untouched feed candidates.
                const inspectedItems = (Array.isArray(run.items) ? run.items : []).filter(item => item.stage !== 'pending');
                const heading = escapeHtml(batchName) + ' · ' + escapeHtml(labels[run.status] || run.status) + ' · 发布 / 已检查 ' + run.published + '/' + inspectedItems.length + ' 条';
                const active = ['queued','running','stopping','blocked'].includes(run.status);
                const stop = ['queued','running'].includes(run.status) ? '<button type="button" onclick="stopStudioRss(\'' + escapeHtml(run.id) + '\')" class="text-rose-500 text-[11px]">停止后续处理</button>' : '';
                const note = run.message && run.message !== '已发布 ' + run.published + '/' + run.limit_n + ' 条' ? '<p class="text-[11px] text-gray-500 dark:text-gray-400 mt-1">' + escapeHtml(run.message) + '</p>' : '';
                const entries = '<div class="mt-2 space-y-1 max-h-60 overflow-auto">' + inspectedItems.map(item => '<div class="rounded-lg bg-gray-50 dark:bg-black/20 px-2 py-2"><div class="flex justify-between gap-2"><span>' + escapeHtml(item.title) + '</span><span class="shrink-0 ' + (item.stage === 'published' ? 'text-emerald-500' : 'text-gray-500 dark:text-gray-400') + '">' + escapeHtml(labels[item.stage] || item.stage) + '</span></div><div class="mt-1 text-[11px] text-gray-500 dark:text-gray-400">' + (item.source === 'telegram' ? 'Telegram' + (item.channel ? ' @' + escapeHtml(item.channel) : '') : item.source.startsWith('tmdb') ? 'TMDB 热门' : '新增资源') + ' · ' + escapeHtml(item.message || '') + (item.remote_id ? ' · ID ' + escapeHtml(item.remote_id) : '') + '</div></div>').join('') + '</div>';
                const detail = '<p class="text-[11px] text-gray-500 dark:text-gray-400 mt-1">开始时间：' + escapeHtml(started) + ' · 发布上限：' + escapeHtml(run.limit_n) + ' 条</p>' + note + entries;
                return index === 0 || active ? '<div class="border-t border-gray-200 dark:border-white/10 pt-3 mt-2"><div class="flex flex-wrap justify-between items-center gap-2"><strong>' + heading + '</strong>' + stop + '</div>' + detail + '</div>' : '<details class="border-t border-gray-200 dark:border-white/10 pt-3 mt-3"><summary class="cursor-pointer text-[12px] text-gray-600 dark:text-gray-300">' + heading + '（展开旧批次）</summary>' + detail + '</details>';
            }).join('');
            if (runs.some(r => ['queued','running','stopping'].includes(r.status))) studioRssTimer = setTimeout(loadStudioRssRuns, 5000);
        } catch (error) { el.textContent = error.message; }
    }


    let telegramMonitorTimer = null;
    let telegramMonitorBusy = false;
    async function loadTelegramMonitorStatus() {
        clearTimeout(telegramMonitorTimer);
        const el = document.getElementById('telegram-monitor-status');
        const isOpen = () => !document.getElementById('plugin-config-modal')?.classList.contains('hidden');
        if (!el || !isOpen() || telegramMonitorBusy) return;
        telegramMonitorBusy = true;
        const count = value => Number.isFinite(Number(value)) ? Math.max(0, Math.trunc(Number(value))) : 0;
        const timeLabel = value => {
            if (value === null || value === undefined || value === '') return '尚未检查';
            const date = new Date(typeof value === 'number' ? value * 1000 : value);
            return Number.isNaN(date.getTime()) ? '未知' : date.toLocaleString('zh-CN', {hour12:false});
        };
        try {
            const response = await fetch('/api/plugins/re0-forwarder/rss/telegram/monitor', {cache:'no-store'});
            const result = await response.json();
            if (!response.ok || result.status !== 'success' || !result.data) throw new Error(result.detail || result.message || '监控状态读取失败');
            if (document.getElementById('telegram-monitor-status') !== el) return;
            const data = result.data, counts = data.counts || {};
            el.innerHTML = '<div class="font-bold">Telegram 持续监控：' + (data.enabled ? '已开启' : '已关闭') + ' · 每 ' + count(data.interval) + ' 秒检查 · 不设发布数量上限</div>' +
                '<div class="mt-1">监控进程：' + (data.worker?.running ? '运行中' : '未运行') + '；最近检查：' + escapeHtml(timeLabel(data.last_check)) + '；下次检查：' + escapeHtml(data.next_check ? timeLabel(data.next_check) : '未安排') + '</div>' +
                '<div class="mt-1">已发布 ' + count(counts.published) + ' · 去重跳过 ' + count(counts.duplicate) + ' · 待处理 ' + count(counts.pending) + ' · 待审核 ' + count(counts.review) + ' · 结果待确认 ' + count(counts.unknown) + ' · 失败 ' + count(counts.failed) + '</div>' +
                (Array.isArray(data.channels) ? data.channels : []).map(channel => '<div class="mt-2 break-words">@' + escapeHtml(channel.channel || '') + '：' + escapeHtml(timeLabel(channel.last_check)) + (channel.before_id ? ' · 正在补抓新增消息' : '') + (channel.error ? ' · ' + escapeHtml(channel.error) : '') + '</div>').join('') +
                (data.worker?.error ? '<div class="mt-2 text-rose-500">' + escapeHtml(data.worker.error) + '</div>' : '');
        } catch (error) { el.textContent = '监控状态读取失败：' + (error.message || '未知错误'); }
        finally {
            telegramMonitorBusy = false;
            if (isOpen() && document.getElementById('telegram-monitor-status')) telegramMonitorTimer = setTimeout(loadTelegramMonitorStatus, 10000);
        }
    }
    let telegramPreviewBusy = false;
    async function checkTelegramChannels() {
        if (telegramPreviewBusy) return;
        const root = document.getElementById('plugin-config-body');
        const channels = root.querySelector('[data-key="rss_telegram_channels"]')?.value || '';
        const limit = Number(root.querySelector('[data-key="rss_telegram_limit"]')?.value || 20);
        const feedback = document.getElementById('telegram-source-feedback');
        if (!channels.trim()) { feedback.textContent = '请先填写至少一个公开频道。'; return; }
        if (!Number.isInteger(limit) || limit < 1 || limit > 100) { feedback.textContent = '读取数量应为 1–100 的整数。'; return; }
        const button = document.getElementById('telegram-source-check');
        telegramPreviewBusy = true; button.disabled = true;
        feedback.textContent = '正在检查公开频道；不会保存设置或发布资源…';
        try {
            const response = await fetch('/api/plugins/re0-forwarder/rss/telegram/preview', {
                method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify({channels,limit})
            });
            const result = await response.json();
            if (!response.ok || result.status !== 'success') throw new Error(result.detail || result.message || '频道检查失败');
            feedback.innerHTML = result.data.map(row => '<div class="mt-2 rounded-lg border border-slate-200 dark:border-white/10 p-3"><strong>' + escapeHtml('@' + row.channel) + '</strong><p class="mt-1">' + (row.ok ? '读取 ' + row.scanned + ' 条消息，解析 ' + (row.telegraph_pages || 0) + ' 篇二级资源页，不支持协议的消息 ' + (row.unsupported_messages || 0) + ' 条；识别 ' + row.resources + ' 条分享；已有 TMDB 身份 ' + row.ready + ' 条，待自动搜索 ' + (row.searchable || 0) + ' 条，待人工审核 ' + row.review + ' 条。' : escapeHtml(row.message || '读取失败')) + '</p>' + (row.examples || []).map(item => '<p class="mt-1 text-[11px]">' + escapeHtml(item.title) + ' · ' + escapeHtml(item.message) + '</p>').join('') + '</div>').join('');
        } catch (error) { feedback.textContent = error.message || '频道检查失败'; }
        finally { telegramPreviewBusy = false; button.disabled = false; }
    }

    async function openMergedCloudConfig() {
        const modal = document.getElementById('plugin-config-modal');
        const content = document.getElementById('plugin-config-content');
        const body = document.getElementById('plugin-config-body');
        const title = document.getElementById('plugin-config-title');
        currentPluginId = '__merged_cloud__';
        content.classList.remove('max-w-md'); content.classList.add('max-w-5xl');
        title.textContent = 'Studio 资源中心';
        body.innerHTML = '<div class="py-10 text-center text-gray-400"><i class="fa-solid fa-spinner fa-spin text-emerald-500 text-xl"></i><p class="mt-2 text-xs">正在读取配置…</p></div>';
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
        try {
            const [fRes, rRes] = await Promise.all([fetch('/api/plugins/fcloudpan/config').then(r => r.json()), fetch('/api/plugins/re0_to_fcloudpan/config').then(r => r.json())]);
            const f = fRes.data || {}, r = rRes.data || {};
            const fSchema = f.schema || [];
            // Studio 转发复用 FCloudPan 连接配置，第二组只保留转发规则。
            const rSchema = (r.schema || []).filter(field => !['fcloudpan_base_url', 'fcloudpan_api_key'].includes(field.key) && !field.key.startsWith('rss_telegram_'));
            const telegramSchema = (r.schema || []).filter(field => field.key.startsWith('rss_telegram_'));
            const section = (icon, color, titleText, desc, target, schema, values) => '<div class="rounded-2xl border border-' + color + '-100 dark:border-' + color + '-500/20 bg-' + color + '-50/60 dark:bg-' + color + '-500/5 p-4"><div class="flex items-center gap-2 mb-1"><i class="fa-solid ' + icon + ' text-' + color + '-500"></i><h4 class="text-[13px] font-black text-gray-800 dark:text-gray-200">' + titleText + '</h4></div><p class="text-[10px] text-gray-400 mb-3">' + desc + '</p><div class="grid grid-cols-1 md:grid-cols-2 gap-3">' + schema.map(field => mergedFieldHtml(target, field, values?.[field.key])).join('') + '</div></div>';
            body.innerHTML = fcloudAccountCard();
            document.getElementById('fcloudpan-tab-account').innerHTML = section('fa-cloud', 'emerald', 'FCloudPan 连接', '只需在这里设置一次，资源搜索和 Studio 转发会共用此连接。', 'fcloudpan', fSchema, f.values || {});
            const forwardSection = section('fa-wand-magic-sparkles', 'blue', 'Studio 转发规则', '设置默认定价、自动发布和 RSS 分类订阅；连接信息沿用上方配置。', 're0_to_fcloudpan', rSchema, r.values || {});
            const telegramSection = '<div id="telegram-source-settings" class="mt-3">' + section('fa-paper-plane', 'blue', 'Telegram 来源频道', '读取公开频道正文、资源按钮和 Telegraph 二级页，无需 Bot Token。发布网盘原分享；ed2k、磁力链不直接发布，不执行影巢解锁或 115 转存。优先使用帖子中的 TMDB 身份；没有链接时自动按片名、年份和电影/剧集类型搜索，明确匹配后发布，同名歧义或无法确认的保留待审核。', 're0_to_fcloudpan', telegramSchema, r.values || {}) + '<button id="telegram-source-check" type="button" onclick="checkTelegramChannels()" class="mt-3 rounded-lg bg-blue-600 hover:bg-blue-700 text-white px-3 py-2 text-[12px] font-bold">检查频道（不发布）</button><div id="telegram-source-feedback" class="mt-2 text-[12px] text-gray-600 dark:text-gray-300 break-words" role="status" aria-live="polite"></div><div id="telegram-monitor-status" class="mt-3 text-[12px]" role="status">正在读取监控状态…</div></div>';
            const rssFeeds = '<div class="mt-3 rounded-xl border border-blue-100 dark:border-blue-500/20 bg-white/60 dark:bg-black/10 p-3"><div class="text-[11px] font-black text-gray-700 dark:text-gray-200 mb-2"><i class="fa-solid fa-rss text-orange-500 mr-1"></i>订阅 Feed 地址</div><div class="space-y-2 text-[10px] text-gray-500 dark:text-gray-400"><div><span class="font-bold">TMDB 电影周榜：</span><code class="break-all">https://re0.me/api/public/rss/tmdb-trending?media_type=movie&amp;time_window=week&amp;limit=20</code></div><div><span class="font-bold">TMDB 剧集周榜：</span><code class="break-all">https://re0.me/api/public/rss/tmdb-trending?media_type=tv&amp;time_window=week&amp;limit=20</code></div><div><span class="font-bold">新增资源：</span><code class="break-all">https://re0.me/api/public/rss/site-recent-updated?website=115</code></div><div class="text-gray-400">影巢 RSS 按每日执行时间和总额度运行；Telegram 独立持续监控，默认开启，不依赖影巢自动发布开关，也不受每日或批次数量上限限制。共享定价和关键词规则，重复不发。</div></div></div>';
            document.getElementById('fcloudpan-tab-unlock').innerHTML = forwardSection + telegramSection + rssExecutionCard(r.values || {}) + rssFeeds;
            loadStudioRssRuns();
            document.getElementById('fcloudpan-tab-checkin').insertAdjacentHTML('beforeend', '<div id="studio-checkin-schedule" class="mt-3 rounded-xl border border-slate-200 dark:border-white/10 p-3 text-[12px] text-gray-600 dark:text-gray-300" role="status">正在检查签到调度器…</div>');
            loadStudioSchedules();
            loadTelegramMonitorStatus();
            const autoCheckin = document.getElementById('fcloud-auto-checkin');
            if (autoCheckin) autoCheckin.checked = ['1', 1, true, 'true'].includes(f.values?.auto_checkin);
            const mode = document.getElementById('fcloud-checkin-mode');
            if (mode && ['STANDARD', 'LAS_VEGAS'].includes(String(f.values?.checkin_mode || '').toUpperCase())) mode.value = String(f.values.checkin_mode).toUpperCase();
            const time = document.getElementById('fcloud-checkin-time');
            if (time && /^\d{2}:\d{2}$/.test(String(f.values?.checkin_time || ''))) time.value = f.values.checkin_time;
            loadFCloudPanAccount();
            document.querySelector('#plugin-config-content button[onclick="savePluginConfig()"]')?.setAttribute('onclick','saveMergedCloudConfig()');
        } catch (error) { body.innerHTML = '<p class="text-red-500 text-center py-8">加载失败：' + escapeHtml(error.message || '未知错误') + '</p>'; }
    }

    async function saveMergedCloudConfig() {
        const grouped = { fcloudpan: {}, re0_to_fcloudpan: {} };
        document.querySelectorAll('#plugin-config-body [data-merged-target][data-key]').forEach(input => { grouped[input.dataset.mergedTarget][input.dataset.key] = input.dataset.type === 'toggle' ? input.checked : input.value; });
        try {
            for (const id of ['fcloudpan', 're0_to_fcloudpan']) {
                const response = await fetch('/api/plugins/' + id + '/config', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(grouped[id])});
                const result = await response.json(); if (!response.ok || result.status !== 'success') throw new Error(result.message || result.detail || (id + ' 保存失败'));
            }
            ++fcloudAccountRequest;
            fcloudCheckinToday = null;
            try { localStorage.removeItem('embypulse:fcloudpan:account'); } catch (_) {}
            await loadFCloudPanAccount(true);
            showToast('success', '保存成功', 'Studio 转发与 FCloudPan 配置已同步保存');
            loadStudioSchedules();
            return true;
        } catch (error) { showToast('error', '保存失败', error.message || '请稍后重试'); return false; }
    }

    async function openPluginConfig(id) {
        // 检查插件限制（复用缓存）
        if (!_cachedPlugins) {
            const pluginRes = await fetch('/api/plugins');
            const pluginData = await pluginRes.json();
            _cachedPlugins = pluginData.data || [];
        }
        const plugin = _cachedPlugins.find(p => p.id === id);

        currentPluginId = id;
        const modal = document.getElementById('plugin-config-modal');
        const content = document.getElementById('plugin-config-content');
        const body = document.getElementById('plugin-config-body');
        content.classList.remove('max-w-md', 'max-w-3xl', 'max-w-5xl');
        content.classList.add(id === 'notify_template' ? 'max-w-5xl' : 'max-w-md');
        body.style.maxHeight = id === 'notify_template' ? '72vh' : '60vh';
        try {
            const res = await (await fetch(`/api/plugins/${id}/config`)).json();
            if (res.status !== 'success') { body.innerHTML = '<p class="text-gray-400 text-center">无配置项</p>'; }
            else {
                const schema = res.data.schema || [];
                const values = res.data.values || {};
                if (schema.length === 0) { body.innerHTML = '<p class="text-[13px] text-gray-400 text-center py-4">该插件暂无配置项</p>'; }
                else {
                    // 按分组整理配置项
                    const groups = {};
                    schema.forEach(field => {
                        const groupName = field.group || '基础设置';
                        if (!groups[groupName]) groups[groupName] = [];
                        groups[groupName].push(field);
                    });

                    let html = '';
                    const groupOrder = ['日报', '周报', '月报', '基础设置'];
                    const sortedGroups = Object.keys(groups).sort((a, b) => {
                        const idxA = groupOrder.indexOf(a);
                        const idxB = groupOrder.indexOf(b);
                        if (idxA === -1 && idxB === -1) return a.localeCompare(b);
                        if (idxA === -1) return 1;
                        if (idxB === -1) return -1;
                        return idxA - idxB;
                    });

                    // 报告类型映射（用于立即发送按钮）
                    const reportTypeMap = {'日报': 'daily', '周报': 'weekly', '月报': 'monthly'};

                    sortedGroups.forEach((groupName, groupIdx) => {
                        // 添加分组标题和分割线
                        html += `<div class="${groupIdx > 0 ? 'mt-6 pt-5 border-t border-gray-200 dark:border-white/10' : ''}">
                            <div class="flex items-center justify-between mb-4">
                                <h4 class="text-[14px] font-bold text-gray-800 dark:text-gray-200 flex items-center gap-2">
                                    <span class="w-1.5 h-5 bg-brand-500 rounded-full"></span>
                                    ${groupName}
                                </h4>`;

                        // 为报告类型添加立即发送按钮
                        const reportType = reportTypeMap[groupName];
                        if (reportType) {
                            html += `<button onclick="sendReportNow('${id}', '${reportType}', this)" class="text-[11px] font-bold text-white px-3 py-1.5 rounded-lg bg-gradient-to-r from-brand-500 to-purple-500 hover:from-brand-600 hover:to-purple-600 transition-all active:scale-95 flex items-center gap-1.5 shadow-sm">
                                <i class="fa-solid fa-paper-plane text-[10px]"></i>立即发送
                            </button>`;
                        }

                        html += `</div><div class="space-y-4">`;

                        groups[groupName].forEach(field => {
                            // 跳过 action 类型（已在标题行处理）
                            if (field.type === 'action') return;

                            // 使用配置值或默认值
                            const val = values[field.key] !== undefined && values[field.key] !== null && values[field.key] !== ''
                                ? values[field.key]
                                : (field.default !== undefined ? field.default : '');
                            html += `<div><label class="text-[13px] font-bold text-gray-700 dark:text-gray-300 mb-1.5 block">${escapeHtml(field.label)}</label>`;
                            const richNotifyHelper = id === 'notify_template'
                                && field.key === 'transfer_complete'
                                && Array.isArray(field.variable_groups)
                                && field.variable_groups.length;
                            if (richNotifyHelper) {
                                html += renderNotifyTemplateVariableHelper(field);
                            } else if (field.hint) {
                                html += `<p class="text-[10px] text-gray-400 dark:text-gray-500 mb-2"><i class="fa-solid fa-circle-info mr-1"></i>${escapeHtml(field.hint)}</p>`;
                            }

                            if (field.type === 'multiselect' && field.options) {
                                // 🔥 修复：val 可能是数组或字符串
                                let selected;
                                if (Array.isArray(val)) {
                                    selected = val.map(s => String(s).trim()).filter(Boolean);
                                } else if (typeof val === 'string') {
                                    selected = val.split(',').map(s => s.trim()).filter(Boolean);
                                } else {
                                    selected = [];
                                }
                                html += `<div class="space-y-1.5" data-key="${field.key}" data-type="multiselect">`;
                                field.options.forEach(opt => {
                                    const checked = selected.includes(opt.value) ? 'checked' : '';
                                    html += `<label class="flex items-center gap-2.5 p-2.5 rounded-xl border border-gray-100 dark:border-white/5 hover:bg-gray-50 dark:hover:bg-white/5 cursor-pointer transition-colors"><input type="checkbox" value="${escapeHtml(opt.value)}" ${checked} class="w-4 h-4 rounded text-brand-500 focus:ring-brand-500 border-gray-300 dark:border-gray-600"><span class="text-[13px] font-medium text-gray-700 dark:text-gray-300">${escapeHtml(opt.label)}</span></label>`;
                                });
                                html += '</div>';
                            } else if (field.type === 'toggle') {
                                const checked = (val === true || val === 'true' || val === '1' || val === 1) ? 'checked' : '';
                                html += `<label class="relative inline-flex items-center cursor-pointer mt-1"><input type="checkbox" data-key="${field.key}" data-type="toggle" class="sr-only peer" ${checked}><div class="w-10 h-5 bg-gray-200 peer-focus:outline-none rounded-full peer dark:bg-gray-700 peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all peer-checked:bg-brand-500 shadow-inner"></div></label>`;
                            } else if (field.type === 'select' && field.options) {
                                html += `<select data-key="${field.key}" data-type="select" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">`;
                                field.options.forEach(opt => {
                                    const selected = (val === opt.value) ? 'selected' : '';
                                    html += `<option value="${escapeHtml(opt.value)}" ${selected}>${escapeHtml(opt.label)}</option>`;
                                });
                                html += '</select>';
                            } else if (field.type === 'textarea') {
                                html += `<textarea data-key="${field.key}" rows="5" placeholder="${escapeHtml(field.placeholder || '')}" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[12px] font-mono text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 resize-y">${escapeHtml(val)}</textarea>`;
                            } else if (field.key && field.key.endsWith('_cron')) {
                                // Cron 时间选择器
                                html += renderCronSelector(field.key, val);
                            } else {
                                html += `<input type="${field.type || 'text'}" data-key="${field.key}" value="${escapeHtml(val)}" placeholder="${escapeHtml(field.placeholder || '')}" class="w-full bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-xl px-4 py-2.5 text-[13px] text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500">`;
                            }
                            html += '</div>';
                        });

                        html += '</div></div>';
                    });
                    body.innerHTML = html;
                    if (id === 'notify_template') {
                        setupNotifyTemplateLivePreview(schema);
                    }
                }
            }
        } catch(e) {
            console.error('插件配置加载异常:', e);
            body.innerHTML = `<p class="text-red-500 text-center">加载失败: ${escapeHtml(e.message) || '未知错误'}</p>`;
        }
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
    }

    function renderNotifyTemplateVariableHelper(field) {
        const groups = Array.isArray(field?.variable_groups) ? field.variable_groups : [];
        if (!groups.length) return '';

        const chipHtml = item => {
            const key = String(item?.key || '').replace(/[^a-zA-Z0-9_-]/g, '');
            if (!key) return '';
            const label = escapeHtml(item?.label || key);
            return `<button type="button" data-notify-variable="${key}" onclick="insertNotifyTemplateVariable('transfer_complete','${key}')" class="inline-flex items-center gap-1 rounded-lg border border-gray-200 dark:border-white/10 bg-white/90 dark:bg-white/[0.04] px-2 py-1 text-[9px] font-bold text-gray-600 dark:text-gray-300 hover:border-brand-300 hover:bg-brand-50 hover:text-brand-600 dark:hover:border-brand-500/40 dark:hover:bg-brand-500/10 dark:hover:text-brand-300 transition-colors" title="点击插入 {${key}}">
                <span>${label}</span><code class="font-mono text-brand-500">{${key}}</code>
            </button>`;
        };

        const commonItems = Array.isArray(groups[0]?.items) ? groups[0].items.slice(0, 7) : [];
        const commonHtml = commonItems.map(chipHtml).join('');
        const allGroups = groups.map((group, groupIndex) => {
            const items = Array.isArray(group?.items) ? group.items : [];
            if (!items.length) return '';
            return `
                <div class="${groupIndex ? 'pt-2.5 mt-2.5 border-t border-gray-200/80 dark:border-white/10' : ''}">
                    <div class="mb-1.5">
                        <span class="text-[10px] font-black text-gray-700 dark:text-gray-200">${escapeHtml(group?.label || '变量')}</span>
                        ${group?.description ? `<span class="ml-1.5 text-[9px] text-gray-400">${escapeHtml(group.description)}</span>` : ''}
                    </div>
                    <div class="flex flex-wrap gap-1.5">${items.map(chipHtml).join('')}</div>
                </div>`;
        }).join('');
        const variableCount = groups.reduce((sum, group) => sum + (Array.isArray(group?.items) ? group.items.length : 0), 0);

        return `
            <div class="mb-3 rounded-xl border border-brand-100 dark:border-brand-500/20 bg-gradient-to-br from-brand-50/90 to-sky-50/70 dark:from-brand-500/10 dark:to-sky-500/5 p-3" data-notify-variable-helper="transfer_complete">
                <div class="flex items-start gap-2.5">
                    <div class="shrink-0 w-7 h-7 rounded-lg bg-brand-500/10 text-brand-500 flex items-center justify-center">
                        <i class="fa-solid fa-wand-magic-sparkles text-[11px]"></i>
                    </div>
                    <div class="min-w-0 flex-1">
                        <div class="text-[11px] font-black text-gray-800 dark:text-gray-100">图标、字段名、排版全部可编辑</div>
                        <div class="mt-1 text-[10px] leading-4 text-gray-500 dark:text-gray-400">
                            Emoji 和字段名都是普通文本，可直接替换或删除；变量只负责填充数据。空的可选变量会自动隐藏整行。<b class="text-brand-600 dark:text-brand-300">{media_icon}</b> 为动态媒体图标，也可直接换成固定 Emoji。
                        </div>
                    </div>
                </div>
                <div class="mt-2.5 flex flex-wrap gap-1.5" data-notify-common-variables>
                    ${commonHtml}
                </div>
                <details class="mt-2.5 rounded-lg border border-gray-200/80 dark:border-white/10 bg-white/60 dark:bg-black/10 px-2.5 py-2" data-notify-variable-library>
                    <summary class="cursor-pointer select-none flex items-center justify-between gap-2 text-[10px] font-bold text-gray-600 dark:text-gray-300">
                        <span><i class="fa-solid fa-code mr-1.5 text-brand-500"></i>全部变量</span>
                        <span class="text-[9px] font-normal text-gray-400">${variableCount} 个 · 点击变量即可插入</span>
                    </summary>
                    <div class="pt-2.5">${allGroups}</div>
                </details>
            </div>`;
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
        textarea.dispatchEvent(new Event('input', {bubbles: true}));
    }

    function notifyTemplatePreviewHtml(text) {
        let safe = escapeHtml(String(text || ''));
        const tags = ['b','strong','i','em','u','s','code','pre','blockquote'];
        tags.forEach(tag => {
            // Allow safe presentation attributes (e.g. <blockquote expandable>) in preview.
            safe = safe.replace(new RegExp('&lt;(/?)(' + tag + ')((?:\\s+[^&<>\\n]*)?)&gt;', 'gi'), '<$1$2$3>');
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
            return {field, key, textarea, wrapper: textarea?.closest('div') || null};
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
        previewIntro.className = 'min-w-0 h-full rounded-xl border border-brand-100 dark:border-brand-500/20 bg-brand-50/60 dark:bg-brand-500/5 px-3.5 py-3 flex items-center';
        previewIntro.innerHTML = `
            <div class="w-full flex items-center justify-between gap-3">
                <div>
                    <div class="text-[12px] font-black text-gray-800 dark:text-gray-100"><i class="fa-regular fa-eye text-brand-500 mr-1.5"></i>实时预览</div>
                    <div class="mt-1 text-[10px] text-gray-400">5 项默认全部展开 · 左右逐项对齐 · 编辑后自动刷新 · 不会发送通知</div>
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
            const {field, key, textarea, wrapper} = item;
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
                    <div data-preview-state class="text-[9px] font-bold text-gray-400">自动预览</div>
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
                headers: {'Content-Type':'application/json'},
                body: JSON.stringify({
                    template_key: key,
                    template_text: textarea.value || ''
                })
            });
            const result = await response.json();
            if (!response.ok || result.status !== 'success') {
                throw new Error(result.message || '预览生成失败');
            }
            if (notifyTemplatePreviewSeq.get(key) !== seq) return;
            content.innerHTML = notifyTemplatePreviewHtml(result.preview || '');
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

    // 渲染 Cron 时间选择器
    function renderCronSelector(key, currentValue) {
        // 解析当前 cron 值
        const parts = (currentValue || '0 9 * * *').split(' ');
        const minute = parts[0] || '0';
        const hour = parts[1] || '9';
        const dayOfMonth = parts[2] || '*';
        const month = parts[3] || '*';
        const dayOfWeek = parts[4] || '*';

        let html = `<div class="space-y-3" data-cron-group="${key}">`;

        // 时间选择
        html += `<div class="flex items-center gap-3">
            <label class="text-[12px] text-gray-500 w-12">时间</label>
            <select data-cron-part="hour" onchange="updateCronValue('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">`;
        for (let h = 0; h < 24; h++) {
            const selected = parseInt(hour) === h ? 'selected' : '';
            html += `<option value="${h}" ${selected}>${h.toString().padStart(2, '0')}:00</option>`;
        }
        html += `</select>
            <span class="text-[12px] text-gray-400">推送时间</span>
        </div>`;

        // 频率选择
        html += `<div class="flex items-center gap-3">
            <label class="text-[12px] text-gray-500 w-12">频率</label>
            <select data-cron-freq="${key}" onchange="updateCronFrequency('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">
                <option value="daily" ${dayOfMonth === '*' && dayOfWeek === '*' ? 'selected' : ''}>每天</option>
                <option value="weekly" ${dayOfMonth === '*' && dayOfWeek !== '*' ? 'selected' : ''}>每周</option>
                <option value="monthly" ${dayOfMonth !== '*' && dayOfWeek === '*' ? 'selected' : ''}>每月</option>
            </select>
        </div>`;

        // 周几选择（仅当频率为每周时显示）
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

        // 每月几号选择（仅当频率为每月时显示）
        const showMonthly = dayOfMonth !== '*' && dayOfWeek === '*';
        html += `<div class="flex items-center gap-3 ${showMonthly ? '' : 'hidden'}" data-monthly-row="${key}">
            <label class="text-[12px] text-gray-500 w-12">日期</label>
            <select data-cron-part="dayOfMonth" onchange="updateCronValue('${key}')" class="bg-gray-100 dark:bg-black/20 border border-transparent dark:border-white/5 rounded-lg px-3 py-2 text-[13px] font-bold text-gray-800 dark:text-gray-200 focus:outline-none focus:ring-2 focus:ring-brand-500 cursor-pointer">`;
        for (let d = 1; d <= 28; d++) {
            const selected = parseInt(dayOfMonth) === d ? 'selected' : '';
            html += `<option value="${d}" ${selected}>${d}日</option>`;
        }
        html += `</select>
        </div>`;

        // 隐藏的 cron 值输入框
        html += `<input type="hidden" data-key="${key}" value="${currentValue}">`;

        html += `</div>`;
        return html;
    }

    // 更新频率显示
    function updateCronFrequency(key) {
        const container = document.querySelector(`[data-cron-group="${key}"]`);
        const freqSelect = container.querySelector(`[data-cron-freq="${key}"]`);
        const weeklyRow = container.querySelector(`[data-weekly-row="${key}"]`);
        const monthlyRow = container.querySelector(`[data-monthly-row="${key}"]`);

        weeklyRow.classList.add('hidden');
        monthlyRow.classList.add('hidden');

        if (freqSelect.value === 'weekly') {
            weeklyRow.classList.remove('hidden');
        } else if (freqSelect.value === 'monthly') {
            monthlyRow.classList.remove('hidden');
        }

        updateCronValue(key);
    }

    // 更新 Cron 值
    function updateCronValue(key) {
        const container = document.querySelector(`[data-cron-group="${key}"]`);
        const freqSelect = container.querySelector(`[data-cron-freq="${key}"]`);
        const hourSelect = container.querySelector('[data-cron-part="hour"]');
        const hiddenInput = container.querySelector(`input[data-key="${key}"]`);

        const minute = '0';
        const hour = hourSelect.value;
        let dayOfMonth = '*';
        let month = '*';
        let dayOfWeek = '*';

        if (freqSelect.value === 'weekly') {
            const dayOfWeekSelect = container.querySelector('[data-cron-part="dayOfWeek"]');
            dayOfWeek = dayOfWeekSelect.value;
        } else if (freqSelect.value === 'monthly') {
            const dayOfMonthSelect = container.querySelector('[data-cron-part="dayOfMonth"]');
            dayOfMonth = dayOfMonthSelect.value;
        }

        const cronValue = `${minute} ${hour} ${dayOfMonth} ${month} ${dayOfWeek}`;
        hiddenInput.value = cronValue;
    }

    // 立即发送报告
    async function sendReportNow(pluginId, reportType, btn) {
        const originalHtml = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 发送中...';
        btn.disabled = true;

        try {
            const response = await fetch(`/api/plugins/${pluginId}/send/${reportType}`, {method: 'POST'});
            let res;
            try {
                res = await response.json();
            } catch (jsonErr) {
                // JSON 解析失败
                const text = await response.text();
                showToast('error', '发送失败', '服务器返回非JSON响应');
                btn.innerHTML = originalHtml;
                btn.disabled = false;
                return;
            }

            if (res.success || res.status === 'success') {
                btn.innerHTML = '<i class="fa-solid fa-check"></i> 已发送';
                setTimeout(() => {
                    btn.innerHTML = originalHtml;
                    btn.disabled = false;
                }, 2000);
            } else {
                showToast('error', '发送失败', res.message || '未知错误');
                btn.innerHTML = originalHtml;
                btn.disabled = false;
            }
        } catch(e) {
            showToast('error', '请求失败', e.message || '请稍后重试');
            btn.innerHTML = originalHtml;
            btn.disabled = false;
        }
    }

    function closePluginConfig() {
        const modal = document.getElementById('plugin-config-modal');
        const content = document.getElementById('plugin-config-content');
        modal.classList.add('opacity-0'); content.classList.add('scale-95'); clearTimeout(telegramMonitorTimer); telegramMonitorTimer=null;
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    async function savePluginConfig() {
        if (!currentPluginId) return;
        const config = {};
        document.querySelectorAll('#plugin-config-body input[data-key]:not([data-type])').forEach(input => {
            config[input.dataset.key] = input.value;
        });
        document.querySelectorAll('#plugin-config-body textarea[data-key]').forEach(ta => {
            config[ta.dataset.key] = ta.value;
        });
        // 处理 toggle
        document.querySelectorAll('#plugin-config-body input[data-type="toggle"]').forEach(cb => {
            config[cb.dataset.key] = cb.checked;
        });
        // 处理 select
        document.querySelectorAll('#plugin-config-body select[data-type="select"]').forEach(sel => {
            config[sel.dataset.key] = sel.value;
        });
        // 处理 multiselect
        document.querySelectorAll('#plugin-config-body [data-type="multiselect"]').forEach(container => {
            const key = container.dataset.key;
            const checked = Array.from(container.querySelectorAll('input[type="checkbox"]:checked')).map(cb => cb.value);
            config[key] = checked.join(',');
        });
        // 处理 cron 隐藏字段（已被上面的 input[data-key] 捕获，但需确保值正确）
        document.querySelectorAll('#plugin-config-body input[type="hidden"][data-key]').forEach(input => {
            config[input.dataset.key] = input.value;
        });

        const response = await fetch(`/api/plugins/${currentPluginId}/config`, { method: 'POST', headers: {'Content-Type':'application/json'}, body: JSON.stringify(config) });
        const res = await response.json();
        if (res.status === 'success') {
            // 显示成功提示
            const btn = document.querySelector('#plugin-config-content button[onclick="savePluginConfig()"]');
            const originalHtml = btn.innerHTML;
            btn.innerHTML = '<i class="fa-solid fa-check mr-1"></i>已保存';
            btn.classList.add('bg-emerald-500');
            setTimeout(() => {
                btn.innerHTML = originalHtml;
                btn.classList.remove('bg-emerald-500');
            }, 1500);
        } else {
            showToast('error', '保存失败', res.message || '请稍后重试');
        }
        // 不自动关闭弹窗，让用户确认保存成功
    }

    // ==========================================
    // 插件日志功能
    // ==========================================
    function togglePluginLogs(pluginId) {
        const logsPanel = document.getElementById(`plugin-logs-${pluginId}`);
        if (logsPanel.classList.contains('hidden')) {
            logsPanel.classList.remove('hidden');
            refreshPluginLogs(pluginId);
        } else {
            logsPanel.classList.add('hidden');
        }
    }

    async function refreshPluginLogs(pluginId) {
        const contentEl = document.getElementById(`plugin-logs-content-${pluginId}`);
        contentEl.innerHTML = '<div class="text-gray-400 text-center py-2"><i class="fa-solid fa-spinner fa-spin mr-1"></i>加载中...</div>';

        try {
            const res = await (await fetch(`/api/plugins/${pluginId}/logs`)).json();
            if (res.status === 'success' && res.data && res.data.length > 0) {
                let html = '';
                res.data.forEach(log => {
                    const levelColor = {
                        'error': 'text-red-500',
                        'warning': 'text-amber-500',
                        'info': 'text-gray-600 dark:text-gray-400'
                    }[log.level] || 'text-gray-600 dark:text-gray-400';

                    const levelIcon = {
                        'error': '❌',
                        'warning': '⚠️',
                        'info': 'ℹ️'
                    }[log.level] || 'ℹ️';

                    html += `<div class="flex items-start gap-2 py-1 border-b border-gray-100 dark:border-white/5 last:border-0">
                        <span class="text-gray-400 shrink-0">${log.created_at}</span>
                        <span class="${levelColor}">${levelIcon} ${escapeHtml(log.message)}</span>
                    </div>`;
                });
                contentEl.innerHTML = html;
            } else {
                contentEl.innerHTML = '<div class="text-gray-400 text-center py-4">暂无日志记录</div>';
            }
        } catch (e) {
            contentEl.innerHTML = '<div class="text-red-500 text-center py-2">加载失败</div>';
        }
    }

    async function clearPluginLogs(pluginId) {
        const confirmed = await showConfirm({type: 'warning', title: '清空日志', message: '确定要清空该插件的日志吗？', confirmText: '清空'}); if (!confirmed) return;

        try {
            const res = await (await fetch(`/api/plugins/${pluginId}/logs/clear`, {method: 'POST'})).json();
            if (res.status === 'success') {
                refreshPluginLogs(pluginId);
            } else {
                showToast('error', '清空失败', res.message || '请稍后重试');
            }
        } catch (e) {
            showToast('error', '网络异常', '请稍后重试');
        }
    }

    function escapeHtml(text) {
        const div = document.createElement('div');
        div.textContent = text;
        return div.innerHTML;
    }

    // 先完成首屏绘制，再请求插件列表，避免阻塞页面骨架显示。
    if (typeof requestAnimationFrame === 'function') {
        requestAnimationFrame(() => requestAnimationFrame(loadPlugins));
    } else {
        setTimeout(loadPlugins, 0);
    }
