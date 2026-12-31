(() => {
    'use strict';

    if (window.__epSettingsCloud115Loaded) return;
    window.__epSettingsCloud115Loaded = true;

    const ROUTING_CHANNEL_DEFS = [
        { key: '115', label: '115 网盘', panMatches: ['115', 'cloud115'] },
        { key: 'offline', label: '离线下载（ED2K / 磁力）', panMatches: ['115', 'cloud115', 'offline', 'ed2k', 'magnet'], requireOffline: true },
        { key: 'guangYa', label: '光鸭云盘', panMatches: ['guangya'] },
        { key: '123', label: '123 云盘', panMatches: ['123', '123pan'] },
    ];

    const state = {
        activeTab: 'routing',
        routingLoaded: false,
        routingSaving: false,
        storageRouting: null,
        storageAccounts: [],
        accountLoaded: false,
        accountSaving: false,
        accountConfig: null,
        accountStatus: null,
        pendingClears: new Set(),
        bound: false,
        dirPicker: {
            open: false,
            reqSeq: 0,
            channelKey: '',
            mediaField: 'movie',
            refKind: '',
            accountId: '',
            accountName: '',
            breadcrumbs: [{ id: '', name: '根目录' }],
            currentId: '',
            currentName: '根目录',
            items: [],
        },
    };

    function $(id) {
        return document.getElementById(id);
    }

    function esc(value) {
        return String(value == null ? '' : value).replace(/[&<>'"]/g, ch => ({
            '&': '&amp;',
            '<': '&lt;',
            '>': '&gt;',
            "'": '&#39;',
            '"': '&quot;',
        })[ch]);
    }

    function readCSRFCookie() {
        try {
            const cookie = document && document.cookie ? String(document.cookie) : '';
            const match = cookie.match(/(?:^|;\s*)ep_csrf=([^;]+)/);
            return match ? decodeURIComponent(match[1]) : '';
        } catch (_) {
            return '';
        }
    }

    function redactSecrets(raw) {
        const text = String(raw == null ? '' : raw).trim();
        if (!text) return '';
        return text
            .replace(/(Authorization\s*[:=]\s*Bearer\s+|Bearer\s+)[^\s,;]+/gi, '$1***')
            .replace(/(UID|CID|SEID|KID)=([^;\s]+)/gi, '$1=***')
            .replace(/(Authorization|Bearer|SecurityToken|OSSAccessKeyId|Signature|AccessKeyId|AccessKeySecret|Cookie)\s*[:=]\s*[^\s,;]+/gi, '$1=***')
            .replace(/([?&](?:token|key|secret|signature|cookie)=)[^&\s]+/gi, '$1***');
    }

    function notify(message, type) {
        const level = type === 'error' ? 'error' : (type === 'warning' ? 'warning' : 'success');
        const safeMsg = redactSecrets(message);
        if (typeof window.showSettingsToast === 'function') {
            window.showSettingsToast(safeMsg, level);
            return;
        }
        if (typeof window.showToast === 'function') {
            try {
                window.showToast(level, safeMsg, '');
                return;
            } catch (_) {
                try { window.showToast(level, safeMsg); return; } catch (_ignored) {}
            }
        }
        console[level === 'error' ? 'error' : 'log']('[115 统一配置]', safeMsg);
    }

    async function requestJSON(url, options) {
        const opts = Object.assign({ headers: {}, cache: 'no-store' }, options || {});
        opts.headers = Object.assign({}, opts.headers);
        const method = String(opts.method || 'GET').toUpperCase();
        if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS') {
            const csrf = readCSRFCookie();
            if (csrf && !opts.headers['X-CSRF-Token']) {
                opts.headers['X-CSRF-Token'] = csrf;
            }
        }
        if (opts.body && typeof opts.body !== 'string') {
            opts.headers['Content-Type'] = 'application/json';
            opts.body = JSON.stringify(opts.body);
        }
        const response = await fetch(url, opts);
        let payload = null;
        try {
            payload = await response.json();
        } catch (_) {
            throw new Error(`服务返回异常响应（HTTP ${response.status}）`);
        }
        if (!payload || typeof payload !== 'object') {
            throw new Error(`请求失败（HTTP ${response.status}）`);
        }
        if (!response.ok || payload.status === 'error' || payload.success === false) {
            throw new Error(redactSecrets(payload.message || payload.detail || payload.error || `请求失败（HTTP ${response.status}）`));
        }
        return payload;
    }

    function setButtonBusy(btn, busy, label) {
        if (!btn) return;
        if (busy) {
            if (btn.dataset && btn.dataset.origHtml === undefined) {
                btn.dataset.origHtml = btn.innerHTML;
            }
            btn.disabled = true;
            btn.classList.add('opacity-60', 'cursor-not-allowed');
            if (label) btn.textContent = label;
        } else {
            if (btn.dataset && btn.dataset.origHtml !== undefined) {
                btn.innerHTML = btn.dataset.origHtml;
                delete btn.dataset.origHtml;
            }
            btn.disabled = false;
            btn.classList.remove('opacity-60', 'cursor-not-allowed');
        }
    }

    function refreshUpload115View() {
        if (window.SettingsUpload115 && typeof window.SettingsUpload115.loadAll === 'function') {
            return Promise.resolve(window.SettingsUpload115.loadAll()).catch(() => {});
        }
        return Promise.resolve();
    }

    // ---------------- Tab Navigation & Hash Sync ----------------

    function ensureStorageTabVisible() {
        if (window.SettingsTabs && typeof window.SettingsTabs.switchTab === 'function') {
            window.SettingsTabs.switchTab('storage', { persist: false });
        }
    }

    function switchTab(tabName, opts) {
        if (tabName === 'upload') {
            if (!(opts && opts.activateOuter === false)) {
                ensureStorageTabVisible();
            }
            if (window.SettingsDownloaders && typeof window.SettingsDownloaders.switchTab === 'function') {
                window.SettingsDownloaders.switchTab('upload');
            }
            return;
        }
        const normalized = ['routing', 'account'].includes(tabName) ? tabName : 'routing';
        if (!(opts && opts.activateOuter === false)) {
            ensureStorageTabVisible();
        }
        state.activeTab = normalized;
        document.querySelectorAll('[data-s115-tab]').forEach(btn => {
            const active = btn.dataset && btn.dataset.s115Tab === normalized;
            btn.classList.toggle('is-active', active);
            btn.setAttribute('aria-selected', active ? 'true' : 'false');
        });
        document.querySelectorAll('[data-s115-panel]').forEach(panel => {
            const active = panel.dataset && panel.dataset.s115Panel === normalized;
            panel.classList.toggle('hidden', !active);
        });
        if (normalized === 'routing' && !state.routingLoaded) {
            loadRouting(false);
        } else if (normalized === 'account' && !state.accountLoaded) {
            loadAccount(false);
        }
    }

    function resolveTabFromHash(rawHash) {
        const h = String(rawHash == null ? (window.location ? window.location.hash : '') : rawHash).trim().toLowerCase();
        if (h === '#cloud115-account') return 'account';
        if (h === '#cloud115-unified-card' || h === '#cloud115-routing') return 'routing';
        return '';
    }

    function applyHashTab(rawHash) {
        const target = resolveTabFromHash(rawHash);
        if (!target) return false;
        ensureStorageTabVisible();
        switchTab(target);
        const card = $('cloud115-unified-card');
        if (card && typeof card.scrollIntoView === 'function') {
            try {
                card.scrollIntoView({ behavior: 'smooth', block: 'start' });
            } catch (_) {}
        }
        return true;
    }

    // ---------------- Tab 1: FBZ Default Storage Routing ----------------

    function ensureStorageRoutingConfig() {
        if (!state.storageRouting || typeof state.storageRouting !== 'object') {
            state.storageRouting = {
                defaultDeliveryAction: 'save_inbox',
                autoWakeOrganizer: true,
                preferSeriesDirForMissing: true,
                channels: {},
            };
        }
        if (!state.storageRouting.channels || typeof state.storageRouting.channels !== 'object') {
            state.storageRouting.channels = {};
        }
        return state.storageRouting;
    }

    function formatDirDisplay(name, id) {
        const cleanName = String(name || '').trim();
        const cleanId = String(id || '').trim();
        if (cleanName && cleanId && cleanId !== '0' && !cleanName.includes(cleanId)) {
            return `${cleanName} (${cleanId})`;
        }
        return cleanName || (cleanId && cleanId !== '0' ? cleanId : '未选择目录');
    }

    function renderRouting() {
        const cfg = ensureStorageRoutingConfig();
        const actionEl = $('s115-routing-action');
        if (actionEl) actionEl.value = cfg.defaultDeliveryAction || 'save_inbox';
        const wakeEl = $('s115-routing-auto-wake');
        if (wakeEl) wakeEl.checked = Boolean(cfg.autoWakeOrganizer);
        const preferEl = $('s115-routing-prefer-series');
        if (preferEl) preferEl.checked = Boolean(cfg.preferSeriesDirForMissing);

        const container = $('s115-routing-channels');
        if (!container) return;
        const accounts = Array.isArray(state.storageAccounts) ? state.storageAccounts : [];

        const renderChannelCard = (def, eligible) => {
            const ch = cfg.channels[def.key] || {};
            const selectedKey = ch.accountId ? `${ch.accountRefKind || ''}|${ch.accountId}` : '';
            const listToUse = eligible.length ? eligible : accounts;
            const optionItems = ['<option value="">未选择账号</option>'].concat(listToUse.map(acc => {
                const val = `${acc.refKind || ''}|${acc.id || ''}`;
                const label = `${acc.name || acc.id} (${acc.provider || acc.panType || acc.refKind || 'storage'})`;
                return `<option value="${esc(val)}" ${val === selectedKey ? 'selected' : ''}>${esc(label)}</option>`;
            }));
            if (selectedKey && !listToUse.some(acc => `${acc.refKind || ''}|${acc.id || ''}` === selectedKey)) {
                optionItems.push(`<option value="${esc(selectedKey)}" selected>${esc(ch.accountName || ch.accountId)} (${esc(ch.accountProvider || ch.accountRefKind || '已配置')})</option>`);
            }
            const movieLabel = formatDirDisplay(ch.movieDirName, ch.movieDirId);
            const tvLabel = formatDirDisplay(ch.tvDirName, ch.tvDirId);
            const hasAcc = Boolean(ch.accountId && ch.accountRefKind);
            return `<div class="s115-channel-card" data-s115-channel="${esc(def.key)}">
                <div class="s115-channel-head">
                    <strong class="s115-channel-title">${esc(def.label)}</strong>
                    <label class="s115-inline-toggle">
                        <input type="checkbox" ${ch.createSubfolder ? 'checked' : ''} data-s115-subfolder="${esc(def.key)}" class="u115-cfg-checkbox">
                        <span>自动建子目录</span>
                    </label>
                </div>
                <div>
                    <label class="u115-cfg-label">网盘账号</label>
                    <select data-s115-account-select="${esc(def.key)}" class="u115-cfg-input">${optionItems.join('')}</select>
                </div>
                <div>
                    <div class="u115-cfg-label">电影收件箱目录</div>
                    <div class="s115-dir-row">
                        <div class="s115-dir-pill" title="${esc(movieLabel)}">${esc(movieLabel)}</div>
                        <button type="button" data-s115-browse-channel="${esc(def.key)}" data-s115-browse-field="movie" ${hasAcc ? '' : 'disabled'} class="s115-browse-btn"><i class="fa-regular fa-folder-open"></i><span>浏览</span></button>
                    </div>
                </div>
                <div>
                    <div class="u115-cfg-label">剧集收件箱目录</div>
                    <div class="s115-dir-row">
                        <div class="s115-dir-pill" title="${esc(tvLabel)}">${esc(tvLabel)}</div>
                        <button type="button" data-s115-browse-channel="${esc(def.key)}" data-s115-browse-field="tv" ${hasAcc ? '' : 'disabled'} class="s115-browse-btn"><i class="fa-regular fa-folder-open"></i><span>浏览</span></button>
                    </div>
                </div>
            </div>`;
        };

        const primaryCards = [];
        const secondaryCards = [];
        ROUTING_CHANNEL_DEFS.forEach(def => {
            const ch = cfg.channels[def.key] || {};
            const eligible = accounts.filter(acc => {
                const pan = String(acc.panType || acc.provider || '').toLowerCase();
                if (def.requireOffline) {
                    return Boolean(acc.supportsEd2kOffline || pan.includes('115') || acc.supportsTransfer);
                }
                return def.panMatches.some(m => pan.includes(m));
            });
            const isPrimaryKey = def.key === '115' || def.key === 'offline';
            const isConfigured = Boolean(ch.accountId || ch.movieDirId || ch.tvDirId);
            const cardHtml = renderChannelCard(def, eligible);
            if (isPrimaryKey || isConfigured || eligible.length > 0) {
                primaryCards.push(cardHtml);
            } else {
                secondaryCards.push(cardHtml);
            }
        });

        let html = '';
        if (primaryCards.length) {
            html += `<div class="s115-channels-grid">${primaryCards.join('')}</div>`;
        } else {
            html += '<p class="text-[12px] text-gray-400">暂未检测到已绑定的云盘账号，可展开下方通道手动选择。</p>';
        }
        if (secondaryCards.length) {
            html += `<details class="s115-routing-more">
                <summary class="s115-routing-more-summary">
                    <i class="fa-solid fa-layer-group text-gray-400"></i>
                    <span>更多未绑定网盘通道（${secondaryCards.length}）</span>
                    <i class="fa-solid fa-chevron-down s115-chevron ml-auto" aria-hidden="true"></i>
                </summary>
                <div class="s115-channels-grid mt-3">${secondaryCards.join('')}</div>
            </details>`;
        }
        container.innerHTML = html;
    }

    async function loadRouting(showToastOnError) {
        const statusEl = $('s115-routing-status');
        const bodyEl = $('s115-routing-body');
        try {
            const [routingRes, accountsRes] = await Promise.all([
                requestJSON('/api/plugins/hdhive/storage-routing', { method: 'GET' }),
                requestJSON('/api/plugins/hdhive/fbz/accounts', { method: 'GET' }).catch(() => ({ items: [] })),
            ]);
            state.storageRouting = routingRes.config || (routingRes.data && routingRes.data.config) || { defaultDeliveryAction: 'save_inbox', channels: {} };
            state.storageAccounts = Array.isArray(accountsRes.items)
                ? accountsRes.items
                : (Array.isArray(accountsRes.accounts) ? accountsRes.accounts : []);
            state.routingLoaded = true;
            if (statusEl) {
                statusEl.classList.add('hidden');
                statusEl.textContent = '';
            }
            if (bodyEl) bodyEl.classList.remove('hidden');
            renderRouting();
            return state.storageRouting;
        } catch (err) {
            state.routingLoaded = true;
            if (bodyEl) bodyEl.classList.add('hidden');
            if (statusEl) {
                statusEl.textContent = `当前未连接 FBZ 默认存储路由接口（${redactSecrets(err && err.message ? err.message : '不可用')}），可在「账号与备用中转」或「本地直传」中配置回退目录。`;
                statusEl.classList.remove('hidden');
            }
            if (showToastOnError) {
                notify(err && err.message ? err.message : '读取存储路由失败', 'warning');
            }
            return null;
        }
    }

    function selectRoutingAccount(channelKey, compositeVal) {
        const cfg = ensureStorageRoutingConfig();
        const ch = Object.assign({}, cfg.channels[channelKey] || {});
        if (!compositeVal) {
            ch.accountRefKind = '';
            ch.accountId = '';
            ch.accountProvider = '';
            ch.accountName = '';
            ch.movieDirId = '';
            ch.movieDirName = '';
            ch.tvDirId = '';
            ch.tvDirName = '';
        } else {
            const parts = String(compositeVal).split('|');
            const refKind = parts[0] || '';
            const accId = parts.slice(1).join('|');
            const found = (state.storageAccounts || []).find(a => String(a.refKind || '') === refKind && String(a.id || '') === accId);
            ch.accountRefKind = refKind;
            ch.accountId = accId;
            ch.accountProvider = (found && found.provider) || ch.accountProvider || '';
            ch.accountName = (found && found.name) || accId;
            ch.movieDirId = '';
            ch.movieDirName = '';
            ch.tvDirId = '';
            ch.tvDirName = '';
        }
        cfg.channels[channelKey] = ch;
        renderRouting();
    }

    function toggleRoutingSubfolder(channelKey, checked) {
        const cfg = ensureStorageRoutingConfig();
        cfg.channels[channelKey] = Object.assign({}, cfg.channels[channelKey] || {}, { createSubfolder: Boolean(checked) });
    }

    async function saveRouting() {
        if (state.routingSaving) return null;
        const btn = $('s115-routing-save-btn');
        const cfg = ensureStorageRoutingConfig();
        const actionEl = $('s115-routing-action');
        const wakeEl = $('s115-routing-auto-wake');
        const preferEl = $('s115-routing-prefer-series');
        if (actionEl) cfg.defaultDeliveryAction = actionEl.value || 'save_inbox';
        if (wakeEl) cfg.autoWakeOrganizer = Boolean(wakeEl.checked);
        if (preferEl) cfg.preferSeriesDirForMissing = Boolean(preferEl.checked);

        state.routingSaving = true;
        setButtonBusy(btn, true, '保存中...');
        try {
            const res = await requestJSON('/api/plugins/hdhive/storage-routing', {
                method: 'PUT',
                body: cfg,
            });
            state.storageRouting = res.config || (res.data && res.data.config) || cfg;
            renderRouting();
            await refreshUpload115View();
            notify(res.message || '默认存储路由已保存，并已同步至 115 转存与本地直传', 'success');
            return state.storageRouting;
        } catch (err) {
            notify(err && err.message ? err.message : '保存存储路由失败', 'error');
            return null;
        } finally {
            state.routingSaving = false;
            setButtonBusy(btn, false);
        }
    }

    // ---------------- Visual Cloud Directory Picker Modal ----------------

    async function openDirPicker(channelKey, mediaField) {
        const cfg = ensureStorageRoutingConfig();
        const ch = cfg.channels[channelKey] || {};
        if (!ch.accountRefKind || !ch.accountId) {
            notify('请先选择网盘账号后再浏览云盘目录', 'warning');
            return;
        }
        const nextSeq = state.dirPicker.reqSeq || 0;
        state.dirPicker = {
            open: true,
            reqSeq: nextSeq,
            channelKey,
            mediaField: mediaField === 'tv' ? 'tv' : 'movie',
            refKind: ch.accountRefKind,
            accountId: ch.accountId,
            accountName: ch.accountName || ch.accountId,
            breadcrumbs: [{ id: '', name: '根目录' }],
            currentId: '',
            currentName: '根目录',
            items: [],
        };
        const modal = $('s115-dir-picker-modal');
        const subtitle = $('s115-dir-picker-subtitle');
        if (subtitle) {
            subtitle.textContent = `${ch.accountName || ch.accountId} · ${mediaField === 'tv' ? '剧集收件箱目录' : '电影收件箱目录'}`;
        }
        if (modal) modal.classList.remove('hidden');
        await loadDirPickerLevel('', [{ id: '', name: '根目录' }]);
    }

    function renderDirPicker() {
        const dp = state.dirPicker;
        const crumbsEl = $('s115-dir-picker-breadcrumbs');
        const listEl = $('s115-dir-picker-list');
        const selEl = $('s115-dir-picker-selected');
        if (crumbsEl) {
            crumbsEl.innerHTML = dp.breadcrumbs.map((crumb, idx) => `
                ${idx > 0 ? '<span class="text-gray-400">/</span>' : ''}
                <button type="button" data-s115-crumb-idx="${idx}" class="s115-dir-crumb">${esc(crumb.name)}</button>
            `).join('');
        }
        if (selEl) {
            selEl.textContent = `当前：${dp.breadcrumbs.map(c => c.name).join(' / ')}`;
        }
        if (listEl) {
            if (!dp.items.length) {
                listEl.innerHTML = '<div class="s115-dir-empty">该目录下暂无子文件夹，可直接选定当前目录。</div>';
            } else {
                listEl.innerHTML = dp.items.map(dir => `
                    <button type="button" data-s115-dir-id="${esc(dir.id)}" data-s115-dir-name="${esc(dir.name || dir.id)}" class="s115-dir-item">
                        <i class="fa-solid fa-folder text-amber-500"></i>
                        <span class="truncate flex-1">${esc(dir.name || dir.id)}</span>
                        <i class="fa-solid fa-chevron-right text-[10px] text-gray-400"></i>
                    </button>
                `).join('');
            }
        }
    }

    async function loadDirPickerLevel(parentId, nextTrail) {
        const dp = state.dirPicker;
        const seq = ++dp.reqSeq;
        const listEl = $('s115-dir-picker-list');
        if (listEl) {
            listEl.innerHTML = '<div class="s115-dir-empty"><i class="fa-solid fa-spinner fa-spin mr-1"></i>正在加载云盘目录…</div>';
        }
        try {
            const qs = new URLSearchParams({
                ref_kind: dp.refKind,
                account_id: dp.accountId,
            });
            if (parentId) qs.set('parent_id', parentId);
            const body = await requestJSON(`/api/plugins/hdhive/fbz/cloud-dirs?${qs.toString()}`, { method: 'GET' });
            if (state.dirPicker !== dp || !dp.open || dp.reqSeq !== seq) return;
            if (Array.isArray(nextTrail) && nextTrail.length) {
                dp.breadcrumbs = nextTrail;
                const last = nextTrail[nextTrail.length - 1];
                dp.currentId = last.id;
                dp.currentName = last.name;
            }
            dp.items = Array.isArray(body.items) ? body.items : (Array.isArray(body.dirs) ? body.dirs : []);
            renderDirPicker();
        } catch (err) {
            if (state.dirPicker !== dp || !dp.open || dp.reqSeq !== seq) return;
            if (listEl) {
                listEl.innerHTML = `<div class="s115-dir-error">${esc(redactSecrets(err && err.message ? err.message : '加载目录失败'))}</div>`;
            }
        }
    }

    async function enterDirPicker(dirId, dirName) {
        const dp = state.dirPicker;
        const nextTrail = dp.breadcrumbs.concat([{ id: dirId, name: dirName || dirId }]);
        await loadDirPickerLevel(dirId, nextTrail);
    }

    async function jumpDirCrumb(index) {
        const dp = state.dirPicker;
        if (index < 0 || index >= dp.breadcrumbs.length) return;
        const nextTrail = dp.breadcrumbs.slice(0, index + 1);
        const target = nextTrail[nextTrail.length - 1];
        await loadDirPickerLevel(target.id, nextTrail);
    }

    function confirmDirPicker() {
        const dp = state.dirPicker;
        const cfg = ensureStorageRoutingConfig();
        const ch = Object.assign({}, cfg.channels[dp.channelKey] || {});
        const fullLabel = dp.breadcrumbs.length > 1
            ? '/' + dp.breadcrumbs.slice(1).map(c => c.name).join('/')
            : '根目录';
        if (dp.mediaField === 'tv') {
            ch.tvDirId = dp.currentId || '0';
            ch.tvDirName = fullLabel;
        } else {
            ch.movieDirId = dp.currentId || '0';
            ch.movieDirName = fullLabel;
        }
        cfg.channels[dp.channelKey] = ch;
        closeDirPicker();
        renderRouting();
    }

    function closeDirPicker() {
        state.dirPicker.open = false;
        state.dirPicker.reqSeq = (state.dirPicker.reqSeq || 0) + 1;
        const modal = $('s115-dir-picker-modal');
        if (modal) modal.classList.add('hidden');
    }

    // ---------------- Tab 2: 115 Account & Backup VIP Relay ----------------

    function renderAccountStatus(st) {
        state.accountStatus = st || {};
        const pillsEl = $('s115-account-status-pills');
        if (!pillsEl) return;
        const s = state.accountStatus;
        const primaryOk = Boolean(s.has_cookie || s.configured);
        const relayConfigured = Boolean(s.relay_offline_configured);
        const relayActive = Boolean(s.relay_offline_active);
        const dryRun = s.dry_run !== false;

        const pill = (cls, text) => `<span class="u115-cfg-pill ${cls}">${esc(text)}</span>`;
        const relayPill = relayActive
            ? pill('is-emerald', '备用 VIP 中转已就绪')
            : (relayConfigured ? pill('is-amber', '备用小号已配置（未开启）') : pill('is-neutral', '备用中转未配置'));
        pillsEl.innerHTML = [
            pill(primaryOk ? 'is-emerald' : 'is-amber', primaryOk ? '主号凭据已配置' : '主号 Cookie 未配置'),
            relayPill,
            pill(dryRun ? 'is-amber' : 'is-sky', dryRun ? 'Dry-Run 演练模式' : '实时转存已就绪'),
        ].join('');
    }

    function updateClearButtonVisual(fieldKey) {
        const isPending = state.pendingClears.has(fieldKey);
        const btnId = fieldKey === 'cookie' ? 's115-clear-cookie-btn' : 's115-clear-relay-cookie-btn';
        const inputId = fieldKey === 'cookie' ? 's115-cookie' : 's115-relay-cookie';
        const btn = $(btnId);
        const input = $(inputId);
        if (btn) {
            btn.classList.toggle('is-danger', isPending);
            btn.textContent = isPending ? '已标记清除（点此撤销）' : '清除已保存密文';
        }
        if (input) {
            input.disabled = isPending;
            if (isPending) input.value = '';
        }
    }

    function toggleSecretClear(fieldKey) {
        if (fieldKey !== 'cookie' && fieldKey !== 'relay_offline_cookie') return;
        if (state.pendingClears.has(fieldKey)) {
            state.pendingClears.delete(fieldKey);
        } else {
            state.pendingClears.add(fieldKey);
        }
        updateClearButtonVisual(fieldKey);
    }

    function renderAccountConfig(values) {
        const v = values && typeof values === 'object' ? values : {};
        state.accountConfig = v;
        state.pendingClears.clear();

        const cookieInput = $('s115-cookie');
        const cookieBadge = $('s115-cookie-mask-badge');
        const clearCookieBtn = $('s115-clear-cookie-btn');
        if (cookieInput) {
            cookieInput.value = '';
            cookieInput.disabled = false;
            cookieInput.placeholder = v.has_cookie
                ? `已加密保存（${v.cookie || '****'}），留空保留原值`
                : '登录 115.com 后复制完整 Cookie';
        }
        if (cookieBadge) {
            cookieBadge.textContent = v.has_cookie ? `已保存 ${v.cookie || '****'}` : '未配置';
            cookieBadge.className = `u115-cfg-pill ${v.has_cookie ? 'is-emerald' : 'is-neutral'}`;
        }
        if (clearCookieBtn) {
            clearCookieBtn.classList.toggle('hidden', !v.has_cookie);
            updateClearButtonVisual('cookie');
        }

        const relayInput = $('s115-relay-cookie');
        const relayBadge = $('s115-relay-mask-badge');
        const clearRelayBtn = $('s115-clear-relay-cookie-btn');
        if (relayInput) {
            relayInput.value = '';
            relayInput.disabled = false;
            relayInput.placeholder = v.has_relay_offline_cookie
                ? `已加密保存（${v.relay_offline_cookie || '****'}），留空保留原值`
                : '填入备用 115 VIP 小号 Cookie（主号离线配额耗尽兜底）';
        }
        if (relayBadge) {
            relayBadge.textContent = v.has_relay_offline_cookie ? `已保存 ${v.relay_offline_cookie || '****'}` : '未配置';
            relayBadge.className = `u115-cfg-pill ${v.has_relay_offline_cookie ? 'is-emerald' : 'is-neutral'}`;
        }
        if (clearRelayBtn) {
            clearRelayBtn.classList.toggle('hidden', !v.has_relay_offline_cookie);
            updateClearButtonVisual('relay_offline_cookie');
        }

        const setChecked = (id, val) => {
            const el = $(id);
            if (el) el.checked = Boolean(val);
        };
        const setVal = (id, val) => {
            const el = $(id);
            if (el) el.value = val == null ? '' : String(val);
        };

        setChecked('s115-auto-offline', v.auto_offline);
        setChecked('s115-notify-enabled', v.notify_enabled !== false);
        setChecked('s115-dry-run', v.dry_run !== false);
        setChecked('s115-relay-enabled', v.relay_offline_enabled !== false);
        setVal('s115-relay-temp-dir', v.relay_offline_temp_dir || '/临时离线中转');
        setVal('s115-relay-timeout', v.relay_offline_poll_timeout_sec != null ? v.relay_offline_poll_timeout_sec : 90);
        setVal('s115-folders', v.folders || '');
        setVal('s115-offline-folders', v.offline_folders || '');
    }

    async function loadAccount(showToastOnError) {
        try {
            const [cfgRes, statusRes] = await Promise.all([
                requestJSON('/api/plugins/cloud115/config', { method: 'GET' }),
                requestJSON('/api/plugins/cloud115/status', { method: 'GET' }).catch(() => null),
            ]);
            const values = (cfgRes.data && cfgRes.data.values) || cfgRes.config || {};
            renderAccountConfig(values);
            if (statusRes) renderAccountStatus(statusRes);
            state.accountLoaded = true;
            return { config: values, status: statusRes };
        } catch (err) {
            state.accountLoaded = true;
            if (showToastOnError) {
                notify(err && err.message ? err.message : '读取 115 账号配置失败', 'error');
            }
            return null;
        }
    }

    async function testConnectivity(target, btn) {
        const resultBox = $('s115-probe-result');
        setButtonBusy(btn, true, '检测中...');
        if (resultBox) {
            resultBox.classList.remove('hidden');
            resultBox.innerHTML = '<div class="text-gray-400"><i class="fa-solid fa-spinner fa-spin mr-1.5"></i>正在校验 115 连通性…</div>';
        }
        try {
            const payload = { target: target || 'all' };
            const cookieInput = $('s115-cookie');
            const relayInput = $('s115-relay-cookie');
            if (cookieInput && !cookieInput.disabled && cookieInput.value.trim()) {
                payload.cookie = cookieInput.value.trim();
            }
            if (relayInput && !relayInput.disabled && relayInput.value.trim()) {
                payload.relay_offline_cookie = relayInput.value.trim();
            }
            const data = await requestJSON('/api/plugins/cloud115/test', {
                method: 'POST',
                body: payload,
            });
            const lines = [];
            if (data.primary) {
                const p = data.primary;
                lines.push(`<div class="s115-probe-line ${p.ok ? 'is-ok' : 'is-warn'}">
                    <i class="fa-solid ${p.ok ? 'fa-circle-check' : 'fa-triangle-exclamation'}"></i>
                    <div class="min-w-0 flex-1">
                        <div class="font-bold">${esc(redactSecrets(p.message || ''))}</div>
                        ${p.folders_warning ? `<div class="s115-probe-warn">转存目录格式提醒：${esc(p.folders_warning)}</div>` : ''}
                        ${p.offline_folders_warning ? `<div class="s115-probe-warn">离线目录格式提醒：${esc(p.offline_folders_warning)}</div>` : ''}
                    </div>
                </div>`);
            }
            if (data.relay) {
                const r = data.relay;
                lines.push(`<div class="s115-probe-line ${r.ok ? 'is-ok' : 'is-warn'}">
                    <i class="fa-solid ${r.ok ? 'fa-circle-check' : 'fa-triangle-exclamation'}"></i>
                    <div class="min-w-0 flex-1"><div class="font-bold">${esc(redactSecrets(r.message || ''))}</div></div>
                </div>`);
            }
            if (resultBox) {
                resultBox.innerHTML = lines.join('') || '<div class="text-gray-400">未返回检测项</div>';
            }
            return data;
        } catch (err) {
            if (resultBox) {
                resultBox.innerHTML = `<div class="s115-probe-line is-err"><i class="fa-solid fa-circle-xmark"></i><span>${esc(redactSecrets(err && err.message ? err.message : '检测失败'))}</span></div>`;
            }
            return null;
        } finally {
            setButtonBusy(btn, false);
        }
    }

    function collectAccountPayload() {
        const timeoutRaw = Number.parseInt(String(($('s115-relay-timeout') && $('s115-relay-timeout').value) || '90').trim(), 10);
        const timeoutSec = Number.isFinite(timeoutRaw) ? Math.max(15, Math.min(300, timeoutRaw)) : 90;
        const payload = {
            auto_offline: Boolean($('s115-auto-offline') && $('s115-auto-offline').checked),
            notify_enabled: Boolean($('s115-notify-enabled') && $('s115-notify-enabled').checked),
            dry_run: Boolean($('s115-dry-run') && $('s115-dry-run').checked),
            relay_offline_enabled: Boolean($('s115-relay-enabled') && $('s115-relay-enabled').checked),
            relay_offline_temp_dir: String(($('s115-relay-temp-dir') && $('s115-relay-temp-dir').value) || '/临时离线中转').trim() || '/临时离线中转',
            relay_offline_poll_timeout_sec: timeoutSec,
            folders: String(($('s115-folders') && $('s115-folders').value) || '').trim(),
            offline_folders: String(($('s115-offline-folders') && $('s115-offline-folders').value) || '').trim(),
        };
        if (state.pendingClears.has('cookie')) {
            payload.clear_cookie = true;
        } else {
            const rawCookie = String(($('s115-cookie') && $('s115-cookie').value) || '').trim();
            if (rawCookie) payload.cookie = rawCookie;
        }
        if (state.pendingClears.has('relay_offline_cookie')) {
            payload.clear_relay_offline_cookie = true;
        } else {
            const rawRelay = String(($('s115-relay-cookie') && $('s115-relay-cookie').value) || '').trim();
            if (rawRelay) payload.relay_offline_cookie = rawRelay;
        }
        return payload;
    }

    async function saveAccount(event) {
        if (event && typeof event.preventDefault === 'function') event.preventDefault();
        if (state.accountSaving) return null;
        const btn = $('s115-account-save-btn');
        const payload = collectAccountPayload();
        state.accountSaving = true;
        setButtonBusy(btn, true, '保存中...');
        try {
            const res = await requestJSON('/api/plugins/cloud115/config', {
                method: 'PUT',
                body: payload,
            });
            const values = (res.data && res.data.values) || res.config || {};
            renderAccountConfig(values);
            const st = await requestJSON('/api/plugins/cloud115/status', { method: 'GET' }).catch(() => null);
            if (st) renderAccountStatus(st);
            await refreshUpload115View();
            notify('115 账号与备用中转配置已保存', 'success');
            return values;
        } catch (err) {
            notify(err && err.message ? err.message : '保存 115 账号配置失败', 'error');
            return null;
        } finally {
            state.accountSaving = false;
            setButtonBusy(btn, false);
        }
    }

    // ---------------- Event Binding & Bootstrap ----------------

    function bindEvents() {
        if (state.bound) return;

        document.querySelectorAll('[data-s115-tab]').forEach(btn => {
            btn.addEventListener('click', () => {
                if (btn.dataset && btn.dataset.s115Tab) {
                    switchTab(btn.dataset.s115Tab);
                }
            });
        });

        const refreshRoutingBtn = $('s115-routing-refresh-btn');
        if (refreshRoutingBtn) {
            refreshRoutingBtn.addEventListener('click', () => loadRouting(true));
        }

        const saveRoutingBtn = $('s115-routing-save-btn');
        if (saveRoutingBtn) {
            saveRoutingBtn.addEventListener('click', saveRouting);
        }

        const channelsContainer = $('s115-routing-channels');
        if (channelsContainer) {
            channelsContainer.addEventListener('change', event => {
                const target = event.target;
                if (!target || !target.dataset) return;
                if (target.dataset.s115AccountSelect) {
                    selectRoutingAccount(target.dataset.s115AccountSelect, target.value);
                } else if (target.dataset.s115Subfolder) {
                    toggleRoutingSubfolder(target.dataset.s115Subfolder, target.checked);
                }
            });
            channelsContainer.addEventListener('click', event => {
                const btn = event.target && typeof event.target.closest === 'function'
                    ? event.target.closest('[data-s115-browse-channel]')
                    : null;
                if (!btn || btn.disabled) return;
                openDirPicker(btn.dataset.s115BrowseChannel, btn.dataset.s115BrowseField || 'movie');
            });
        }

        const dirModal = $('s115-dir-picker-modal');
        if (dirModal) {
            dirModal.addEventListener('click', event => {
                if (event.target === dirModal) {
                    closeDirPicker();
                    return;
                }
                const target = event.target;
                if (!target || typeof target.closest !== 'function') return;
                const crumbBtn = target.closest('[data-s115-crumb-idx]');
                if (crumbBtn) {
                    jumpDirCrumb(Number(crumbBtn.dataset.s115CrumbIdx));
                    return;
                }
                const dirBtn = target.closest('[data-s115-dir-id]');
                if (dirBtn) {
                    enterDirPicker(dirBtn.dataset.s115DirId, dirBtn.dataset.s115DirName);
                }
            });
        }

        const dirCloseBtn = $('s115-dir-picker-close');
        if (dirCloseBtn) dirCloseBtn.addEventListener('click', closeDirPicker);
        const dirCancelBtn = $('s115-dir-picker-cancel');
        if (dirCancelBtn) dirCancelBtn.addEventListener('click', closeDirPicker);
        const dirConfirmBtn = $('s115-dir-picker-confirm');
        if (dirConfirmBtn) dirConfirmBtn.addEventListener('click', confirmDirPicker);

        const accountForm = $('s115-account-form');
        if (accountForm) accountForm.addEventListener('submit', saveAccount);

        const testPrimaryBtn = $('s115-test-primary-btn');
        if (testPrimaryBtn) testPrimaryBtn.addEventListener('click', () => testConnectivity('primary', testPrimaryBtn));
        const testRelayBtn = $('s115-test-relay-btn');
        if (testRelayBtn) testRelayBtn.addEventListener('click', () => testConnectivity('relay', testRelayBtn));
        const testAllBtn = $('s115-test-all-btn');
        if (testAllBtn) testAllBtn.addEventListener('click', () => testConnectivity('all', testAllBtn));

        const clearCookieBtn = $('s115-clear-cookie-btn');
        if (clearCookieBtn) clearCookieBtn.addEventListener('click', () => toggleSecretClear('cookie'));
        const clearRelayBtn = $('s115-clear-relay-cookie-btn');
        if (clearRelayBtn) clearRelayBtn.addEventListener('click', () => toggleSecretClear('relay_offline_cookie'));

        if (typeof window.addEventListener === 'function') {
            window.addEventListener('hashchange', () => applyHashTab());
        }
        if (typeof document.addEventListener === 'function') {
            document.addEventListener('keydown', event => {
                if (event && event.key === 'Escape' && state.dirPicker.open) {
                    closeDirPicker();
                }
            });
        }
        state.bound = true;
    }

    function init() {
        if (!$('cloud115-unified-card')) return;
        bindEvents();
        const hashApplied = applyHashTab();
        if (!hashApplied) {
            switchTab('routing', { activateOuter: false });
        }
        // Preload both routing and account status cleanly so tab switches are instant.
        if (!state.routingLoaded) loadRouting(false);
        if (!state.accountLoaded) loadAccount(false);
    }

    window.SettingsCloud115 = {
        state,
        switchTab,
        resolveTabFromHash,
        applyHashTab,
        loadRouting,
        renderRouting,
        selectRoutingAccount,
        toggleRoutingSubfolder,
        saveRouting,
        openDirPicker,
        enterDirPicker,
        jumpDirCrumb,
        confirmDirPicker,
        closeDirPicker,
        loadAccount,
        renderAccountConfig,
        renderAccountStatus,
        collectAccountPayload,
        saveAccount,
        testConnectivity,
        toggleSecretClear,
        redactSecrets,
        init,
    };

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
