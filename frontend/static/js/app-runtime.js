(function () {
    'use strict';

    const nativeFetch = window.fetch.bind(window);
    const polls = new Map();
    const UI_STATE_PREFIX = 'embypulse.admin-ui.v1';
    const LIST_STATE_SCHEMA = 2;
    let activeDialog = null;
    let dialogOpener = null;
    let domSyncFrame = 0;
    let domSyncNeedDialogs = false;
    const domSyncRoots = new Set();
    const SKIP_SYNC_TAGS = new Set(['IMG', 'SVG', 'PATH', 'BR', 'HR', 'SOURCE', 'PICTURE', 'CIRCLE', 'RECT', 'LINE', 'POLYLINE', 'POLYGON']);

    function installAdminUxStyles() {
        const runtimeVersion = (() => {
            try { return new URL(document.currentScript?.src || '', location.href).searchParams.get('v') || '1'; }
            catch (_) { return '1'; }
        })();
        if (!document.getElementById('embypulse-admin-ux-styles')) {
            const link = document.createElement('link');
            link.id = 'embypulse-admin-ux-styles';
            link.rel = 'stylesheet';
            link.href = `/static/css/admin-ux.css?v=${encodeURIComponent(runtimeVersion)}`;
            document.head.appendChild(link);
        }
        if (!document.getElementById('embypulse-admin-table-tools')) {
            const tableScript = document.createElement('script');
            tableScript.id = 'embypulse-admin-table-tools';
            tableScript.src = `/static/js/admin-table.js?v=${encodeURIComponent(runtimeVersion)}`;
            tableScript.defer = true;
            document.head.appendChild(tableScript);
        }
    }
    installAdminUxStyles();

    function stateKey(scope) {
        return `${UI_STATE_PREFIX}:${location.pathname}:${String(scope || 'page')}`;
    }

    const uiState = {
        get(scope, fallback = null, storage = sessionStorage) {
            try {
                const parsed = JSON.parse(storage.getItem(stateKey(scope)) || 'null');
                return parsed && parsed.value !== undefined ? parsed.value : fallback;
            } catch (_) { return fallback; }
        },
        set(scope, value, storage = sessionStorage) {
            try { storage.setItem(stateKey(scope), JSON.stringify({ value, savedAt: Date.now() })); } catch (_) {}
            return value;
        },
        tab(scope, allowed, fallback) {
            const value = this.get(`tab:${scope}`, fallback);
            return Array.isArray(allowed) && allowed.includes(value) ? value : fallback;
        },
        saveTab(scope, value) { return this.set(`tab:${scope}`, value); }
    };

    const PREFERENCE_BLOCKED_KEYS = /(password|passwd|token|secret|cookie|authorization|api[_-]?key|(^|[_-])key($|[_-])|license|credential|private)/i;

    function sanitizePreference(value, key = '', depth = 0) {
        if (depth > 5 || PREFERENCE_BLOCKED_KEYS.test(String(key))) return undefined;
        if (value == null || typeof value === 'boolean' || typeof value === 'number') return value;
        if (typeof value === 'string') return value.slice(0, 300);
        if (Array.isArray(value)) return value.slice(0, 100).map(item => sanitizePreference(item, key, depth + 1)).filter(item => item !== undefined);
        if (typeof value === 'object') {
            const safe = {};
            Object.entries(value).slice(0, 100).forEach(([childKey, childValue]) => {
                const sanitized = sanitizePreference(childValue, childKey, depth + 1);
                if (sanitized !== undefined) safe[childKey] = sanitized;
            });
            return safe;
        }
        return undefined;
    }

    function migrateListState(saved) {
        if (!saved || typeof saved !== 'object' || Array.isArray(saved)) return null;
        const schema = saved.__schema == null ? 1 : Number(saved.__schema);
        if (schema > LIST_STATE_SCHEMA || schema < 1) return null;
        const migrated = { ...saved };
        // v1 为历史无版本结构；字段本身保持兼容，仅补齐当前结构版本。
        migrated.__schema = LIST_STATE_SCHEMA;
        return migrated;
    }

    const listState = {
        load(scope, defaults = {}) {
            const saved = uiState.get(`list:${scope}`, {}, localStorage);
            const migrated = migrateListState(saved);
            if (!migrated) {
                this.clear(scope);
                return { ...defaults };
            }
            if (saved.__schema !== LIST_STATE_SCHEMA) uiState.set(`list:${scope}`, migrated, localStorage);
            const compatible = { ...migrated };
            delete compatible.__schema;
            return { ...defaults, ...compatible };
        },
        save(scope, value) {
            const sanitized = sanitizePreference(value);
            const safe = sanitized && typeof sanitized === 'object' && !Array.isArray(sanitized) ? sanitized : {};
            safe.__schema = LIST_STATE_SCHEMA;
            return uiState.set(`list:${scope}`, safe, localStorage);
        },
        clear(scope) {
            try { localStorage.removeItem(stateKey(`list:${scope}`)); } catch (_) {}
        }
    };

    function diagnosticCode() {
        try { return crypto.randomUUID().replace(/-/g, '').slice(0, 8).toUpperCase(); }
        catch (_) { return `${Date.now().toString(36)}${Math.random().toString(36).slice(2)}`.slice(-8).toUpperCase(); }
    }

    function attachDiagnostic(error, code) {
        if (!error || !code) return error;
        error.diagnosticId = code;
        if (!String(error.message || '').includes('诊断码')) error.message = `${error.message || '操作失败'}（诊断码 ${code}）`;
        return error;
    }

    class ApiError extends Error {
        constructor(message, options = {}) {
            super(message || '请求失败');
            this.name = 'ApiError';
            this.status = options.status || 0;
            this.url = options.url || '';
            this.body = options.body;
            this.code = options.code || '';
        }
    }

    function toast(type, title, message) {
        if (typeof window.showToast === 'function') {
            window.showToast(type || 'info', title || '提示', message || '');
        }
    }

    function escapeHtml(value) {
        return String(value == null ? '' : value)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#039;');
    }

    function safeLocalUrl(value) {
        if (!value) return '';
        try {
            const parsed = new URL(String(value), location.origin);
            return parsed.origin === location.origin ? `${parsed.pathname}${parsed.search}${parsed.hash}` : '';
        } catch (_) { return ''; }
    }

    // 动态数据默认走文本节点；确需拼接模板时使用 AppRuntime.html`...${value}`，
    // 插值会统一转义，避免用户名、标题、日志等内容进入可执行 HTML。
    function setText(target, value) {
        const element = typeof target === 'string' ? document.querySelector(target) : target;
        if (element) element.textContent = String(value == null ? '' : value);
        return element;
    }

    function html(strings, ...values) {
        return strings.reduce((result, part, index) => {
            const value = index < values.length ? values[index] : '';
            const safeValue = Array.isArray(value)
                ? value.map(item => escapeHtml(item)).join('')
                : escapeHtml(value);
            return result + part + safeValue;
        }, '');
    }

    function errorMessage(body, fallback) {
        if (!body) return fallback;
        return body.message || body.detail || body.error || fallback;
    }

    async function request(url, options = {}) {
        const method = String(options.method || 'GET').toUpperCase();
        const timeout = Number(options.timeout || (method === 'GET' ? 15000 : 30000));
        const retries = Math.max(0, Number(options.retries == null ? (method === 'GET' ? 1 : 0) : options.retries));
        const externalSignal = options.signal;
        const fetchOptions = { credentials: 'same-origin', ...options };
        delete fetchOptions.timeout;
        delete fetchOptions.retries;
        delete fetchOptions.silent;

        let lastError;
        for (let attempt = 0; attempt <= retries; attempt += 1) {
            const controller = new AbortController();
            const timer = window.setTimeout(() => controller.abort('timeout'), timeout);
            const abortExternal = () => controller.abort(externalSignal.reason || 'cancelled');
            if (externalSignal) {
                if (externalSignal.aborted) abortExternal();
                else externalSignal.addEventListener('abort', abortExternal, { once: true });
            }
            fetchOptions.signal = controller.signal;
            const started = performance.now();
            try {
                const response = await nativeFetch(url, fetchOptions);
                const elapsed = Math.round(performance.now() - started);
                if (elapsed > 5000) {
                    report('slow_api', `接口响应耗时 ${elapsed}ms`, { url: String(url), method, elapsed });
                }
                return response;
            } catch (error) {
                lastError = error;
                if (externalSignal && externalSignal.aborted) throw error;
                if (attempt < retries && navigator.onLine) {
                    await new Promise(resolve => window.setTimeout(resolve, 350 * (attempt + 1)));
                    continue;
                }
            } finally {
                window.clearTimeout(timer);
                if (externalSignal) externalSignal.removeEventListener('abort', abortExternal);
            }
        }

        const message = !navigator.onLine
            ? '网络已断开，请检查连接后重试'
            : (lastError && lastError.name === 'AbortError' ? '请求超时，请稍后重试' : '网络请求失败');
        const error = new ApiError(message, { url: String(url), code: lastError && lastError.name });
        const id = report('api_error', message, { url: String(url), method, cause: String(lastError || '') });
        attachDiagnostic(error, id);
        throw error;
    }

    async function json(url, options = {}) {
        const response = await request(url, options);
        let body = null;
        try {
            body = await response.json();
        } catch (_) {
            const message = response.ok ? '服务器返回了无法识别的数据' : `请求失败（HTTP ${response.status}）`;
            const error = new ApiError(message, { status: response.status, url: String(url) });
            const id = report('api_error', message, { url: String(url), method: String(options.method || 'GET').toUpperCase(), status: response.status });
            throw attachDiagnostic(error, id);
        }
        if (!response.ok || (body && body.status === 'error')) {
            const message = errorMessage(body, `请求失败（HTTP ${response.status}）`);
            if (response.status === 401) toast('warning', '登录已失效', '请重新登录后继续操作');
            const error = new ApiError(message, { status: response.status, url: String(url), body });
            const id = report('api_error', message, { url: String(url), method: String(options.method || 'GET').toUpperCase(), status: response.status });
            throw attachDiagnostic(error, id);
        }
        return body;
    }

    function stopPoll(key) {
        const state = polls.get(key);
        if (!state) return;
        state.stopped = true;
        if (state.timer) window.clearTimeout(state.timer);
        polls.delete(key);
    }

    function every(key, callback, interval, options = {}) {
        stopPoll(key);
        const state = { key, callback, interval: Math.max(1000, Number(interval) || 60000), options, timer: null, stopped: false, running: false, unchanged: 0 };
        polls.set(key, state);

        const schedule = (delay) => {
            if (state.stopped) return;
            state.timer = window.setTimeout(run, Math.max(250, delay));
        };
        const run = async () => {
            if (state.stopped) return;
            if ((document.hidden && options.pauseWhenHidden !== false) || (!navigator.onLine && options.pauseWhenOffline !== false)) {
                schedule(state.interval);
                return;
            }
            if (state.running) {
                schedule(state.interval);
                return;
            }
            state.running = true;
            try {
                const changed = await callback();
                state.unchanged = changed === false ? Math.min(state.unchanged + 1, 4) : 0;
            } catch (error) {
                if (!options.silent) toast('error', options.errorTitle || '刷新失败', error.message || '请稍后重试');
                state.unchanged = Math.min(state.unchanged + 1, 4);
            } finally {
                state.running = false;
                const backoff = options.backoff === false ? 1 : Math.min(1 + state.unchanged, Number(options.maxBackoff || 4));
                schedule(state.interval * backoff);
            }
        };
        if (options.immediate) run(); else schedule(state.interval);
        return () => stopPoll(key);
    }

    function isVisible(element) {
        if (!element || element.hidden) return false;
        const style = window.getComputedStyle(element);
        return style.display !== 'none' && style.visibility !== 'hidden' && Number(style.opacity || 1) !== 0;
    }

    function dialogCandidates() {
        return Array.from(document.querySelectorAll('[data-app-modal], .fixed.inset-0'))
            .filter(element => isVisible(element) && element.querySelector('button, input, select, textarea, [tabindex]'));
    }

    function closeButton(dialog) {
        const explicit = dialog.querySelector('[data-modal-close], [aria-label*="关闭"], [title*="关闭"]');
        if (explicit) return explicit;
        return Array.from(dialog.querySelectorAll('button')).find(button => {
            const marker = `${button.getAttribute('onclick') || ''} ${button.getAttribute('@click') || ''} ${button.getAttribute('x-on:click') || ''}`.toLowerCase();
            return marker.includes('close') || !!button.querySelector('.fa-xmark');
        }) || null;
    }

    function syncDialogs() {
        const dialogs = dialogCandidates();
        const next = dialogs.length ? dialogs[dialogs.length - 1] : null;
        dialogs.forEach(dialog => {
            dialog.dataset.appModal = '';
            if (!dialog.hasAttribute('role')) dialog.setAttribute('role', 'dialog');
            dialog.setAttribute('aria-modal', 'true');
            const heading = dialog.querySelector('h1, h2, h3, [data-modal-title]');
            if (heading) {
                if (!heading.id) heading.id = `app-dialog-title-${Math.random().toString(36).slice(2, 9)}`;
                if (!dialog.hasAttribute('aria-label') && !dialog.hasAttribute('aria-labelledby')) dialog.setAttribute('aria-labelledby', heading.id);
            } else if (!dialog.hasAttribute('aria-label')) {
                dialog.setAttribute('aria-label', '操作窗口');
            }
            const closer = closeButton(dialog);
            if (closer && !closer.hasAttribute('aria-label')) closer.setAttribute('aria-label', '关闭窗口');
            const surface = Array.from(dialog.children).find(child => child.matches?.('div, section, article') && child.querySelector('button, input, select, textarea'));
            if (surface) {
                surface.dataset.appModalSurface = '';
                const actionBar = Array.from(surface.children).reverse().find(child => child.querySelector?.('button') && /(^|\s)border-t(\s|$)/.test(child.className || ''));
                if (actionBar) actionBar.dataset.modalActions = '';
            }
        });
        if (next && next !== activeDialog) {
            dialogOpener = document.activeElement;
            activeDialog = next;
            document.documentElement.classList.add('app-modal-open');
            next.classList.remove('app-modal-enter');
            void next.offsetWidth;
            next.classList.add('app-modal-enter');
            window.setTimeout(() => next.classList.remove('app-modal-enter'), 320);
            window.setTimeout(() => {
                const focusable = closeButton(next) || next.querySelector('input, select, textarea, button, [tabindex]:not([tabindex="-1"])');
                if (focusable && isVisible(focusable)) focusable.focus({ preventScroll: true });
            }, 30);
        } else if (!next && activeDialog) {
            activeDialog = null;
            document.documentElement.classList.remove('app-modal-open');
            if (dialogOpener && document.contains(dialogOpener) && typeof dialogOpener.focus === 'function') dialogOpener.focus({ preventScroll: true });
            dialogOpener = null;
        }
    }

    function trapDialogKey(event) {
        if (!activeDialog || !isVisible(activeDialog)) return;
        if (event.key === 'Escape') {
            const closer = closeButton(activeDialog);
            if (closer) {
                event.preventDefault();
                closer.click();
            }
            return;
        }
        if (event.key !== 'Tab') return;
        const focusable = Array.from(activeDialog.querySelectorAll('button:not([disabled]), input:not([disabled]), select:not([disabled]), textarea:not([disabled]), a[href], [tabindex]:not([tabindex="-1"])')).filter(isVisible);
        if (!focusable.length) return;
        const first = focusable[0];
        const last = focusable[focusable.length - 1];
        if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
        else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
    }

    function report(type, message, context = {}) {
        return String(context.diagnostic_id || diagnosticCode());
    }

    function showState(container, type, message, retry, options = {}) {
        if (!container) return;
        const icon = type === 'error' ? 'fa-triangle-exclamation text-red-400' : type === 'empty' ? 'fa-inbox text-gray-300' : 'fa-spinner fa-spin text-brand-500';
        const reason = options.reason ? `<p class="app-state-reason">${escapeHtml(options.reason)}</p>` : '';
        const retryMarkup = typeof retry === 'function' ? `<button type="button" data-app-retry class="app-state-action">${escapeHtml(options.retryLabel || '重新加载')}</button>` : '';
        const actionUrl = safeLocalUrl(options.actionUrl);
        const action = actionUrl ? `<a href="${escapeHtml(actionUrl)}" class="app-state-action app-state-action-secondary">${escapeHtml(options.actionLabel || '前往处理')}</a>` : '';
        const role = type === 'error' ? 'alert' : 'status';
        container.innerHTML = `<div class="app-state app-state-${escapeHtml(type || 'empty')}" role="${role}"><span class="app-state-icon"><i class="fa-solid ${icon}"></i></span><p class="app-state-title">${escapeHtml(message || '')}</p>${reason}<div class="app-state-actions">${retryMarkup}${action}</div></div>`;
        const retryButton = container.querySelector('[data-app-retry]');
        if (retryButton) retryButton.addEventListener('click', retry, { once: true });
    }

    function setBusy(target, busy, label = '正在更新') {
        const element = typeof target === 'string' ? document.querySelector(target) : target;
        if (!element) return;
        if (busy) {
            element.setAttribute('aria-busy', 'true');
            element.dataset.appBusy = '';
            if (label) element.setAttribute('aria-label', String(label).slice(0, 120));
        } else {
            element.removeAttribute('aria-busy');
            delete element.dataset.appBusy;
        }
    }

    function skeleton(container, options = {}) {
        const element = typeof container === 'string' ? document.querySelector(container) : container;
        if (!element) return;
        const count = Math.min(12, Math.max(1, Number(options.count) || 4));
        const columns = Math.min(4, Math.max(1, Number(options.columns) || 2));
        const rows = Array.from({ length: count }, (_, index) => {
            const item = document.createElement('div');
            item.className = 'app-skeleton-card';
            item.setAttribute('aria-hidden', 'true');
            item.innerHTML = '<span class="app-skeleton-avatar"></span><span class="app-skeleton-lines"><i></i><i></i><i></i></span>';
            item.style.setProperty('--app-skeleton-delay', `${Math.min(index * 35, 210)}ms`);
            return item;
        });
        const grid = document.createElement('div');
        grid.className = 'app-skeleton-grid';
        grid.style.setProperty('--app-skeleton-columns', String(columns));
        grid.setAttribute('role', 'status');
        grid.setAttribute('aria-label', String(options.label || '正在加载内容'));
        grid.replaceChildren(...rows);
        element.replaceChildren(grid);
        setBusy(element, true, options.label || '正在加载内容');
    }

    function finishSkeleton(container) {
        const element = typeof container === 'string' ? document.querySelector(container) : container;
        if (!element) return;
        setBusy(element, false);
        element.classList.add('app-region-updated');
        window.setTimeout(() => element.classList.remove('app-region-updated'), 260);
    }

    function normalizeActionSemantics(root = document) {
        const elements = [...(root.matches?.('button, a[role="button"]') ? [root] : []), ...Array.from(root.querySelectorAll?.('button, a[role="button"]') || [])];
        elements.forEach(element => {
            element.classList.add('app-interactive');
            if (element.dataset.actionTone) return;
            const marker = `${element.textContent || ''} ${element.getAttribute('aria-label') || ''} ${element.getAttribute('title') || ''} ${element.getAttribute('onclick') || ''}`.toLowerCase();
            if (/(删除|清空|移除|封禁|注销|delete|remove|clear|destroy|\bban\b)/i.test(marker)) element.dataset.actionTone = 'danger';
            else if (/(重启|重放|强制|restart|replay|force)/i.test(marker)) element.dataset.actionTone = 'warning';
        });
    }

    function normalizeAccessibility(root = document) {
        const iconLabels = [
            ['fa-xmark', '关闭'], ['fa-close', '关闭'], ['fa-rotate', '刷新'], ['fa-arrows-rotate', '刷新'],
            ['fa-chevron-left', '返回'], ['fa-arrow-left', '返回'], ['fa-trash', '删除'], ['fa-ellipsis', '更多操作']
        ];
        const buttons = [...(root.matches?.('button') ? [root] : []), ...Array.from(root.querySelectorAll?.('button') || [])];
        buttons.forEach(button => {
            if (button.disabled) button.setAttribute('aria-disabled', 'true');
            else button.removeAttribute('aria-disabled');
            if (button.hasAttribute('aria-label') || String(button.textContent || '').trim()) return;
            const fromTitle = String(button.getAttribute('title') || '').trim();
            const matched = iconLabels.find(([className]) => button.querySelector(`.${className}`));
            const label = fromTitle || matched?.[1];
            if (label) button.setAttribute('aria-label', label);
        });
    }

    function isDialogMutationTarget(node) {
        if (!node || node.nodeType !== 1) return false;
        if (node.matches?.('[data-app-modal], .fixed.inset-0')) return true;
        if (activeDialog && (node === activeDialog || node.contains?.(activeDialog))) return true;
        return Boolean(node.querySelector?.('[data-app-modal], .fixed.inset-0'));
    }

    function scheduleDomSync(root, needDialogs = false) {
        if (root && root.isConnected !== false) {
            domSyncRoots.add(root);
        }
        if (needDialogs) {
            domSyncNeedDialogs = true;
        }
        if (!domSyncNeedDialogs && domSyncRoots.size === 0) return;
        if (domSyncFrame) return;
        domSyncFrame = window.requestAnimationFrame(() => {
            domSyncFrame = 0;
            const shouldSyncDialogs = domSyncNeedDialogs;
            domSyncNeedDialogs = false;
            const roots = Array.from(domSyncRoots);
            domSyncRoots.clear();
            if (shouldSyncDialogs) {
                syncDialogs();
            }
            roots.forEach(candidate => {
                normalizeActionSemantics(candidate);
                normalizeAccessibility(candidate);
            });
        });
    }

    function pageScrollContainer() {
        const main = document.querySelector('main');
        return main?.parentElement || document.scrollingElement;
    }

    function installPageMemory() {
        const container = pageScrollContainer();
        if (!container || location.pathname.startsWith('/login')) return;
        if ('scrollRestoration' in history) history.scrollRestoration = 'manual';
        const scope = `scroll:${location.search}`;
        let timer = null;
        const save = () => uiState.set(scope, { top: Number(container.scrollTop || 0), left: Number(container.scrollLeft || 0) });
        const remembered = uiState.get(scope, null);
        if (remembered && Number(remembered.top) > 0) {
            const restore = () => container.scrollTo({ top: Number(remembered.top), left: Number(remembered.left || 0), behavior: 'auto' });
            requestAnimationFrame(restore);
            window.setTimeout(restore, 350);
        }
        container.addEventListener('scroll', () => {
            window.clearTimeout(timer);
            timer = window.setTimeout(save, 120);
        }, { passive: true });
        window.addEventListener('pagehide', save);
    }

    function installOfflineBanner() {
        const banner = document.createElement('div');
        banner.id = 'app-offline-banner';
        banner.className = 'fixed left-1/2 -translate-x-1/2 top-3 z-[500] hidden rounded-full bg-amber-500 text-white px-4 py-2 text-xs font-bold shadow-xl';
        banner.textContent = '网络已断开，恢复后将自动刷新';
        document.body.appendChild(banner);
        const sync = () => banner.classList.toggle('hidden', navigator.onLine);
        window.addEventListener('online', () => { sync(); polls.forEach(state => { state.unchanged = 0; }); });
        window.addEventListener('offline', sync);
        sync();
    }

    window.AppRuntime = { ApiError, request, json, every, stopPoll, toast, escapeHtml, setText, html, showState, setBusy, skeleton, finishSkeleton, report, nativeFetch, uiState, listState, diagnosticCode, attachDiagnostic, normalizeActionSemantics, normalizeAccessibility };
    window.apiFetch = request;
    window.apiJson = json;

    window.addEventListener('error', event => {
        if (!event.message || /ResizeObserver loop/i.test(event.message)) return;
        report('js_error', event.message, { source: event.filename, line: event.lineno, column: event.colno, stack: event.error && event.error.stack });
    });
    window.addEventListener('unhandledrejection', event => {
        const reason = event.reason;
        report('promise_rejection', reason && reason.message ? reason.message : String(reason || 'Promise rejected'), { stack: reason && reason.stack });
    });
    document.addEventListener('keydown', trapDialogKey, true);
    document.addEventListener('DOMContentLoaded', () => {
        installOfflineBanner();
        installPageMemory();
        normalizeActionSemantics();
        normalizeAccessibility();
        const observer = new MutationObserver(records => {
            let needDialogs = false;
            const addedRoots = [];
            for (const record of records) {
                if (record.type === 'childList') {
                    for (const node of record.addedNodes) {
                        if (!node || node.nodeType !== 1) continue;
                        if (isDialogMutationTarget(node) || node.closest?.('[data-app-modal], .fixed.inset-0')) {
                            needDialogs = true;
                        }
                        if (!SKIP_SYNC_TAGS.has(node.tagName)) {
                            addedRoots.push(node);
                        }
                    }
                    for (const node of record.removedNodes) {
                        if (!node || node.nodeType !== 1) continue;
                        if (isDialogMutationTarget(node) || record.target?.closest?.('[data-app-modal], .fixed.inset-0')) {
                            needDialogs = true;
                        }
                    }
                } else if (record.type === 'attributes') {
                    if (isDialogMutationTarget(record.target)) {
                        needDialogs = true;
                    }
                }
            }
            if (!needDialogs && addedRoots.length === 0) return;
            addedRoots.forEach(root => scheduleDomSync(root, false));
            if (needDialogs) scheduleDomSync(null, true);
        });
        observer.observe(document.body, { subtree: true, attributes: true, attributeFilter: ['class', 'style', 'hidden', 'x-show'], childList: true });
        syncDialogs();
    });
    window.addEventListener('beforeunload', () => polls.forEach((_, key) => stopPoll(key)));
})();
