(() => {
    'use strict';

    if (window.__epSettingsDownloadersLoaded) return;
    window.__epSettingsDownloadersLoaded = true;

    const API_BASE = '/api/download-center/clients';
    const state = {
        activeTab: 'clients',
    };
    let clients = [];
    let modalOpen = false;
    let highlightTimer = null;

    function esc(value) {
        return String(value == null ? '' : value)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#039;');
    }

    function notify(message, type) {
        const level = type === 'error' ? 'error' : 'success';
        if (typeof window.showSettingsToast === 'function') {
            window.showSettingsToast(message, level);
            return;
        }
        if (typeof window.showToast === 'function') {
            try {
                window.showToast(level, message, '');
                return;
            } catch (_err) {
                try {
                    window.showToast(level, message);
                    return;
                } catch (_ignored) {}
            }
        }
        console[level === 'error' ? 'error' : 'log']('[下载器配置]', message);
    }

    async function readJson(response, requireOkFlag) {
        const raw = await response.text();
        let payload = null;
        if (raw) {
            try {
                payload = JSON.parse(raw);
            } catch (_err) {
                throw new Error(`服务返回异常响应（HTTP ${response.status}）`);
            }
        }
        if (!payload || typeof payload !== 'object') {
            throw new Error(`请求失败（HTTP ${response.status}）`);
        }
        if (!response.ok || payload.status !== 'success') {
            throw new Error(payload.message || `请求失败（HTTP ${response.status}）`);
        }
        if (requireOkFlag && payload.ok === false) {
            throw new Error(payload.message || '连接测试失败');
        }
        return payload;
    }

    function setButtonBusy(btn, busy, busyText) {
        if (!btn) return;
        if (busy) {
            if (!btn.dataset.origHtml) {
                btn.dataset.origHtml = btn.innerHTML;
            }
            btn.disabled = true;
            btn.classList.add('opacity-60', 'cursor-not-allowed');
            btn.innerHTML = `<i class="fa-solid fa-spinner fa-spin"></i> <span>${esc(busyText || '处理中...')}</span>`;
        } else {
            if (btn.dataset.origHtml !== undefined) {
                btn.innerHTML = btn.dataset.origHtml;
                delete btn.dataset.origHtml;
            }
            btn.disabled = false;
            btn.classList.remove('opacity-60', 'cursor-not-allowed');
        }
    }

    function clientTypeMeta(rawType) {
        const t = String(rawType || '').toLowerCase();
        if (t === 'transmission') {
            return {
                label: 'Transmission',
                badgeCls: 'bg-amber-50 dark:bg-amber-500/10 text-amber-600 dark:text-amber-400 border border-amber-100 dark:border-white/10'
            };
        }
        return {
            label: 'qBittorrent',
            badgeCls: 'bg-sky-50 dark:bg-sky-500/10 text-sky-600 dark:text-sky-300 border border-sky-100 dark:border-white/10'
        };
    }

    function updateCountBadge() {
        const badge = document.getElementById('settings-downloaders-count');
        if (badge) {
            badge.textContent = `${clients.length} 台`;
        }
    }

    function renderClients() {
        const listEl = document.getElementById('settings-downloaders-list');
        if (!listEl) return;
        updateCountBadge();

        if (!clients.length) {
            listEl.innerHTML = `
                <div class="flex-1 flex flex-col items-center justify-center text-center rounded-2xl border border-dashed border-gray-200 dark:border-white/10 bg-gray-50/70 dark:bg-[#2C2C2E] px-5 py-8">
                    <div class="w-11 h-11 rounded-2xl bg-sky-50 dark:bg-sky-500/10 text-sky-500 flex items-center justify-center mb-3 shadow-sm">
                        <i class="fa-solid fa-cloud-arrow-down text-base"></i>
                    </div>
                    <p class="text-[13px] font-bold text-gray-800 dark:text-gray-100">暂未配置下载器</p>
                    <p class="text-[11px] text-gray-500 dark:text-gray-400 mt-1 max-w-xs leading-relaxed">添加 qBittorrent 或 Transmission 后，仪表盘与订阅推送可实时联动。</p>
                    <button type="button" data-dl-action="add" class="mt-4 min-h-10 px-4 py-2 rounded-xl bg-sky-500 hover:bg-blue-600 text-white text-[12px] font-bold inline-flex items-center justify-center gap-1.5 shadow-sm transition-all active:scale-95">
                        <i class="fa-solid fa-plus text-[11px]"></i>
                        <span>新增下载器</span>
                    </button>
                </div>
            `;
            return;
        }

        listEl.innerHTML = clients.map((item) => {
            const id = Number(item.id) || 0;
            const typeInfo = clientTypeMeta(item.client_type);
            const pills = [
                `<span class="px-2 py-0.5 rounded-md text-[10px] font-bold ${typeInfo.badgeCls}">${esc(typeInfo.label)}</span>`
            ];
            if (item.is_default) {
                pills.push('<span class="px-2 py-0.5 rounded-md text-[10px] font-bold bg-indigo-50 dark:bg-indigo-500/10 text-indigo-600 dark:text-indigo-400">默认</span>');
            }
            if (item.enabled !== false) {
                pills.push('<span class="px-2 py-0.5 rounded-md text-[10px] font-bold bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400">已启用</span>');
            } else {
                pills.push('<span class="px-2 py-0.5 rounded-md text-[10px] font-bold bg-gray-200 dark:bg-white/10 text-gray-500 dark:text-gray-400">已禁用</span>');
            }
            if (item.password_set) {
                pills.push('<span class="px-2 py-0.5 rounded-md text-[10px] font-bold bg-gray-100 dark:bg-white/10 text-gray-600 dark:text-gray-300"><i class="fa-solid fa-lock text-[9px] mr-1"></i>已设密码</span>');
            }

            const metaParts = [];
            if (item.username) {
                metaParts.push(`<span class="inline-flex items-center gap-1"><i class="fa-solid fa-user text-[10px] opacity-70"></i>${esc(item.username)}</span>`);
            }
            if (item.default_category) {
                metaParts.push(`<span class="inline-flex items-center gap-1"><i class="fa-solid fa-tag text-[10px] opacity-70"></i>${esc(item.default_category)}</span>`);
            }

            return `
                <div class="rounded-2xl border border-gray-200/80 dark:border-white/10 bg-gray-50/80 dark:bg-[#2C2C2E] p-3.5 transition-colors hover:border-gray-300" data-dl-card="${id}">
                    <div class="flex flex-wrap items-center justify-between gap-2">
                        <div class="text-[13px] font-bold text-gray-800 dark:text-gray-100 truncate">${esc(item.name || typeInfo.label)}</div>
                        <div class="flex flex-wrap items-center gap-1.5">${pills.join('')}</div>
                    </div>
                    <div class="mt-2 text-[11px] font-mono text-gray-600 dark:text-gray-300 break-all">${esc(item.base_url || item.url || '')}</div>
                    ${metaParts.length ? `<div class="mt-1.5 flex flex-wrap items-center gap-3 text-[11px] text-gray-500 dark:text-gray-400">${metaParts.join('')}</div>` : ''}
                    <div class="mt-3 pt-3 border-t border-gray-200/60 dark:border-white/5 flex flex-wrap items-center gap-2">
                        <button type="button" data-dl-action="test" data-dl-id="${id}" class="px-3 py-1.5 rounded-lg bg-cyan-50 text-cyan-600 hover:bg-cyan-100 dark:bg-cyan-500/10 dark:text-cyan-300 dark:hover:bg-cyan-900/40 text-[11px] font-bold inline-flex items-center gap-1.5 transition-all active:scale-95">
                            <i class="fa-solid fa-plug text-[10px]"></i>
                            <span>测试连接</span>
                        </button>
                        <button type="button" data-dl-action="edit" data-dl-id="${id}" class="px-3 py-1.5 rounded-lg bg-white dark:bg-[#3A3A3C] text-gray-700 dark:text-gray-200 hover:bg-gray-100 dark:hover:bg-white/10 border border-gray-200/80 dark:border-white/10 text-[11px] font-bold inline-flex items-center gap-1.5 transition-all active:scale-95">
                            <i class="fa-solid fa-pen text-[10px]"></i>
                            <span>编辑</span>
                        </button>
                        <button type="button" data-dl-action="delete" data-dl-id="${id}" class="ml-auto px-3 py-1.5 rounded-lg bg-rose-50 dark:bg-rose-500/10 text-rose-600 dark:text-rose-400 hover:bg-rose-100 dark:hover:bg-rose-900/40 text-[11px] font-bold inline-flex items-center gap-1.5 transition-all active:scale-95">
                            <i class="fa-solid fa-trash-can text-[10px]"></i>
                            <span>删除</span>
                        </button>
                    </div>
                </div>
            `;
        }).join('');
    }

    async function loadClients() {
        const listEl = document.getElementById('settings-downloaders-list');
        if (!listEl) return;
        try {
            const response = await fetch(`${API_BASE}?_t=${Date.now()}`, { cache: 'no-store' });
            const payload = await readJson(response, false);
            const items = Array.isArray(payload.clients)
                ? payload.clients
                : (Array.isArray(payload.data) ? payload.data : []);
            clients = items;
            renderClients();
        } catch (err) {
            console.error('[下载器配置] 加载失败:', err);
            listEl.innerHTML = `
                <div class="rounded-2xl border border-rose-200 dark:border-white/10 bg-rose-50 dark:bg-rose-500/10 p-4 text-center">
                    <p class="text-[12px] font-bold text-rose-600 dark:text-rose-400">${esc(err.message || '加载下载器列表失败')}</p>
                    <button type="button" data-dl-action="reload" class="mt-3 px-3 py-1.5 rounded-lg bg-white dark:bg-[#2C2C2E] text-gray-700 dark:text-gray-200 text-[11px] font-bold border border-gray-200 dark:border-white/10">
                        <i class="fa-solid fa-rotate-right mr-1"></i> 重新加载
                    </button>
                </div>
            `;
        }
    }

    function resetPasswordVisibility() {
        const pwInput = document.getElementById('dl-client-password');
        const pwIcon = document.getElementById('dl-client-password-icon');
        if (pwInput) pwInput.type = 'password';
        if (pwIcon) {
            pwIcon.classList.remove('fa-eye-slash');
            pwIcon.classList.add('fa-eye');
        }
    }

    function openModal(client) {
        const modal = document.getElementById('downloader-client-modal');
        if (!modal) return;

        const isEdit = Boolean(client && Number(client.id) > 0);
        const titleEl = document.getElementById('downloader-modal-title');
        const idEl = document.getElementById('dl-client-id');
        const nameEl = document.getElementById('dl-client-name');
        const typeEl = document.getElementById('dl-client-type');
        const urlEl = document.getElementById('dl-client-base-url');
        const userEl = document.getElementById('dl-client-username');
        const pwEl = document.getElementById('dl-client-password');
        const pwHintEl = document.getElementById('dl-client-password-hint');
        const catEl = document.getElementById('dl-client-category');
        const enabledEl = document.getElementById('dl-client-enabled');
        const defaultEl = document.getElementById('dl-client-default');
        const tlsEl = document.getElementById('dl-client-verify-tls');

        if (titleEl) titleEl.textContent = isEdit ? '编辑下载器' : '新增下载器';
        if (idEl) idEl.value = isEdit ? String(client.id) : '0';
        if (nameEl) nameEl.value = isEdit ? (client.name || '') : '';
        if (typeEl) {
            const t = String(isEdit ? (client.client_type || 'qbittorrent') : 'qbittorrent').toLowerCase();
            typeEl.value = t === 'transmission' ? 'transmission' : 'qbittorrent';
        }
        if (urlEl) urlEl.value = isEdit ? (client.base_url || client.url || '') : '';
        if (userEl) userEl.value = isEdit ? (client.username || '') : '';
        if (pwEl) {
            pwEl.value = '';
            pwEl.placeholder = isEdit ? '留空保留当前密码' : '输入登录密码（可选）';
        }
        if (pwHintEl) {
            pwHintEl.classList.toggle('hidden', !(isEdit && client.password_set));
        }
        if (catEl) catEl.value = isEdit ? (client.default_category || '') : '';
        if (enabledEl) enabledEl.checked = isEdit ? client.enabled !== false : true;
        if (defaultEl) defaultEl.checked = isEdit ? Boolean(client.is_default) : clients.length === 0;
        if (tlsEl) tlsEl.checked = isEdit ? Boolean(client.verify_tls) : true;

        resetPasswordVisibility();
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        document.documentElement.classList.add('app-modal-open');
        modalOpen = true;
        setTimeout(() => {
            if (nameEl) nameEl.focus();
        }, 30);
    }

    function closeModal() {
        const modal = document.getElementById('downloader-client-modal');
        if (!modal) return;
        const pwEl = document.getElementById('dl-client-password');
        if (pwEl) pwEl.value = '';
        resetPasswordVisibility();
        modal.classList.add('hidden');
        modal.classList.remove('flex');
        document.documentElement.classList.remove('app-modal-open');
        modalOpen = false;
    }

    function collectFormPayload() {
        const id = Number.parseInt(document.getElementById('dl-client-id')?.value || '0', 10) || 0;
        return {
            id,
            name: (document.getElementById('dl-client-name')?.value || '').trim(),
            client_type: (document.getElementById('dl-client-type')?.value || 'qbittorrent').trim().toLowerCase(),
            base_url: (document.getElementById('dl-client-base-url')?.value || '').trim(),
            username: (document.getElementById('dl-client-username')?.value || '').trim(),
            password: document.getElementById('dl-client-password')?.value || '',
            default_category: (document.getElementById('dl-client-category')?.value || '').trim(),
            enabled: Boolean(document.getElementById('dl-client-enabled')?.checked),
            is_default: Boolean(document.getElementById('dl-client-default')?.checked),
            verify_tls: Boolean(document.getElementById('dl-client-verify-tls')?.checked)
        };
    }

    function validateClientPayload(payload) {
        if (!payload.name) {
            return '请填写下载器名称';
        }
        if (!payload.base_url || !/^https?:\/\/[^/\s]+/i.test(payload.base_url)) {
            return '请填写合法的 http:// 或 https:// 地址';
        }
        if (payload.client_type !== 'qbittorrent' && payload.client_type !== 'transmission') {
            return '客户端类型仅支持 qBittorrent 或 Transmission';
        }
        return '';
    }

    async function testClientPayload(payload, btn) {
        const validationErr = validateClientPayload({
            ...payload,
            name: payload.name || payload.client_type || 'client'
        });
        if (validationErr) {
            notify(validationErr, 'error');
            return;
        }
        setButtonBusy(btn, true, '测试中...');
        try {
            const response = await fetch(`${API_BASE}/test`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    id: Number(payload.id) || 0,
                    name: payload.name || '',
                    client_type: payload.client_type || 'qbittorrent',
                    base_url: payload.base_url || '',
                    username: payload.username || '',
                    password: payload.password || '',
                    verify_tls: Boolean(payload.verify_tls)
                })
            });
            const result = await readJson(response, true);
            notify(result.message || '连接测试成功', 'success');
        } catch (err) {
            notify(err.message || '连接测试失败', 'error');
        } finally {
            setButtonBusy(btn, false);
        }
    }

    async function handleFormSubmit(event) {
        event.preventDefault();
        const payload = collectFormPayload();
        const validationErr = validateClientPayload(payload);
        if (validationErr) {
            notify(validationErr, 'error');
            return;
        }
        const saveBtn = document.getElementById('dl-client-save-btn');
        setButtonBusy(saveBtn, true, '保存中...');
        try {
            const response = await fetch(API_BASE, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(payload)
            });
            const result = await readJson(response, false);
            closeModal();
            await loadClients();
            notify(result.message || '下载器配置已保存', 'success');
        } catch (err) {
            notify(err.message || '保存失败', 'error');
        } finally {
            setButtonBusy(saveBtn, false);
        }
    }

    async function handleDeleteClient(client, btn) {
        if (!client || !client.id) return;
        let confirmed = false;
        if (typeof window.showConfirm === 'function') {
            confirmed = await window.showConfirm({
                type: 'danger',
                title: '删除下载器配置',
                message: `确定移除下载器「${client.name || client.base_url}」吗？只会移除 MediaHub 中的连接配置，不会删除下载器里的任务和文件。`,
                confirmText: '删除配置'
            });
        } else {
            notify('确认对话框组件未就绪，请刷新页面后重试', 'error');
            return;
        }
        if (!confirmed) return;

        setButtonBusy(btn, true, '删除中...');
        try {
            const response = await fetch(`${API_BASE}/${encodeURIComponent(String(client.id))}`, {
                method: 'DELETE'
            });
            const result = await readJson(response, false);
            await loadClients();
            notify(result.message || '下载器已删除', 'success');
        } catch (err) {
            notify(err.message || '删除失败', 'error');
            setButtonBusy(btn, false);
        }
    }

    function ensureStorageTabVisible() {
        if (window.SettingsTabs && typeof window.SettingsTabs.switchTab === 'function') {
            window.SettingsTabs.switchTab('storage', { persist: false });
        }
    }

    function switchTab(tabName, opts) {
        const normalized = tabName === 'upload' ? 'upload' : 'clients';
        if (!(opts && opts.activateOuter === false)) {
            ensureStorageTabVisible();
        }
        state.activeTab = normalized;
        if (typeof document.querySelectorAll === 'function') {
            document.querySelectorAll('[data-dl-tab]').forEach((btn) => {
                const active = Boolean(btn.dataset && btn.dataset.dlTab === normalized);
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-selected', active ? 'true' : 'false');
            });
            document.querySelectorAll('[data-dl-panel]').forEach((panel) => {
                const active = Boolean(panel.dataset && panel.dataset.dlPanel === normalized);
                panel.classList.toggle('hidden', !active);
            });
        }
        const addBtn = document.getElementById('settings-downloaders-add-btn');
        if (addBtn) {
            if (normalized === 'upload') {
                addBtn.classList.add('hidden');
            } else {
                addBtn.classList.remove('hidden');
            }
        }
        if (normalized === 'upload' && window.SettingsUpload115 && typeof window.SettingsUpload115.loadAll === 'function') {
            Promise.resolve(window.SettingsUpload115.loadAll()).catch(() => {});
        }
    }

    function resolveTabFromHash(rawHash) {
        const h = String(rawHash == null ? (window.location ? window.location.hash : '') : rawHash).trim().toLowerCase();
        if (h === '#upload115-settings-card' || h === '#cloud115-upload') return 'upload';
        if (h === '#downloader-clients') return 'clients';
        return '';
    }

    function applyHashTab(rawHash) {
        const target = resolveTabFromHash(rawHash);
        if (!target) return false;
        ensureStorageTabVisible();
        switchTab(target);
        const card = document.getElementById('downloader-clients');
        if (card) {
            scrollCardToCenter(card, false);
        }
        return true;
    }

    function scrollCardToCenter(card, instant) {
        if (!card) return;
        if (document.documentElement && document.documentElement.classList) {
            document.documentElement.classList.add('dl-anchor-focus');
        }
        let scroller = card.parentElement;
        while (scroller && scroller !== document.body) {
            const style = typeof window.getComputedStyle === 'function' ? window.getComputedStyle(scroller) : null;
            if (style && (style.overflowY === 'auto' || style.overflowY === 'scroll') && scroller.scrollHeight > scroller.clientHeight) {
                break;
            }
            scroller = scroller.parentElement;
        }
        if (scroller && scroller !== document.body && typeof scroller.scrollTo === 'function') {
            const scrollerRect = scroller.getBoundingClientRect();
            const cardRect = card.getBoundingClientRect();
            const targetTop = scroller.scrollTop + (cardRect.top - scrollerRect.top) - Math.max(88, (scrollerRect.height - cardRect.height) / 2);
            scroller.scrollTo({ top: Math.max(0, targetTop), behavior: instant ? 'auto' : 'smooth' });
        } else if (typeof card.scrollIntoView === 'function') {
            try {
                card.scrollIntoView({ behavior: instant ? 'auto' : 'smooth', block: 'center' });
            } catch (_) {}
        }
    }

    function highlightAnchorIfNeeded(instant, rawHash) {
        const targetTab = resolveTabFromHash(rawHash);
        if (!targetTab) return false;
        ensureStorageTabVisible();
        switchTab(targetTab);
        const card = document.getElementById('downloader-clients');
        if (!card) return true;
        scrollCardToCenter(card, instant);
        card.classList.add('dl-anchor-highlight');
        if (highlightTimer) clearTimeout(highlightTimer);
        highlightTimer = setTimeout(() => {
            card.classList.remove('dl-anchor-highlight');
        }, 2200);
        return true;
    }

    function bindEvents() {
        if (typeof document.querySelectorAll === 'function') {
            document.querySelectorAll('[data-dl-tab]').forEach((btn) => {
                btn.addEventListener('click', () => {
                    if (btn.dataset && btn.dataset.dlTab) {
                        switchTab(btn.dataset.dlTab);
                    }
                });
            });
        }

        const card = document.getElementById('downloader-clients');
        if (card) {
            card.addEventListener('click', (event) => {
                const btn = event.target && typeof event.target.closest === 'function'
                    ? event.target.closest('[data-dl-action]')
                    : null;
                if (!btn) return;
                const action = btn.dataset.dlAction;
                if (action === 'add') {
                    openModal(null);
                    return;
                }
                if (action === 'reload') {
                    void loadClients();
                    return;
                }
                const id = Number.parseInt(btn.dataset.dlId || '0', 10);
                const client = clients.find((item) => Number(item.id) === id);
                if (!client) return;
                if (action === 'edit') {
                    openModal(client);
                } else if (action === 'test') {
                    void testClientPayload({
                        id: client.id,
                        name: client.name,
                        client_type: client.client_type,
                        base_url: client.base_url || client.url,
                        username: client.username,
                        password: '',
                        verify_tls: Boolean(client.verify_tls)
                    }, btn);
                } else if (action === 'delete') {
                    void handleDeleteClient(client, btn);
                }
            });
        }

        const modal = document.getElementById('downloader-client-modal');
        if (modal) {
            modal.addEventListener('click', (event) => {
                if (event.target === modal) {
                    closeModal();
                }
            });
        }

        const closeBtn = document.getElementById('dl-client-close-btn');
        if (closeBtn) closeBtn.addEventListener('click', closeModal);

        const cancelBtn = document.getElementById('dl-client-cancel-btn');
        if (cancelBtn) cancelBtn.addEventListener('click', closeModal);

        const testBtn = document.getElementById('dl-client-test-btn');
        if (testBtn) {
            testBtn.addEventListener('click', () => {
                void testClientPayload(collectFormPayload(), testBtn);
            });
        }

        const form = document.getElementById('downloader-client-form');
        if (form) form.addEventListener('submit', handleFormSubmit);

        const pwToggle = document.getElementById('dl-client-password-toggle');
        if (pwToggle) {
            pwToggle.addEventListener('click', () => {
                const pwInput = document.getElementById('dl-client-password');
                const pwIcon = document.getElementById('dl-client-password-icon');
                if (!pwInput || !pwIcon) return;
                if (pwInput.type === 'password') {
                    pwInput.type = 'text';
                    pwIcon.classList.remove('fa-eye');
                    pwIcon.classList.add('fa-eye-slash');
                } else {
                    pwInput.type = 'password';
                    pwIcon.classList.remove('fa-eye-slash');
                    pwIcon.classList.add('fa-eye');
                }
            });
        }

        if (typeof document.addEventListener === 'function') {
            document.addEventListener('keydown', (event) => {
                if (event.key === 'Escape' && modalOpen) {
                    closeModal();
                }
            });
        }

        if (typeof window.addEventListener === 'function') {
            window.addEventListener('hashchange', () => highlightAnchorIfNeeded(false));
            window.addEventListener('load', () => {
                if (resolveTabFromHash()) {
                    if (typeof requestAnimationFrame === 'function') {
                        requestAnimationFrame(() => highlightAnchorIfNeeded(true));
                    } else {
                        highlightAnchorIfNeeded(true);
                    }
                }
            });
        }
    }

    function init() {
        bindEvents();
        const hashApplied = highlightAnchorIfNeeded(true);
        if (!hashApplied) {
            switchTab('clients', { activateOuter: false });
        }
        void loadClients().then(() => {
            if (resolveTabFromHash()) {
                if (typeof requestAnimationFrame === 'function') {
                    requestAnimationFrame(() => highlightAnchorIfNeeded(true));
                } else {
                    highlightAnchorIfNeeded(true);
                }
                // Run after app-runtime.js's 350ms page-memory scroll restoration so hash anchor wins.
                setTimeout(() => highlightAnchorIfNeeded(true), 400);
            }
        });
    }

    window.reloadSettingsDownloaders = loadClients;
    window.SettingsDownloaders = {
        state,
        switchTab,
        resolveTabFromHash,
        applyHashTab,
        loadClients,
    };

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
