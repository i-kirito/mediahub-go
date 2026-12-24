    let globalToastTimer = null;
    let globalToastSignature = '';
    let globalToastShownAt = 0;

    function dismissGlobalToast() {
        const toast = document.getElementById('global-toast');
        if (!toast) return;
        if (globalToastTimer) {
            clearTimeout(globalToastTimer);
            globalToastTimer = null;
        }
        toast.classList.remove('is-visible', 'translate-y-0', 'opacity-100');
        toast.classList.add('-translate-y-20', 'opacity-0', 'pointer-events-none');
    }

    function restartGlobalToastProgress(toast, duration) {
        const bar = toast.querySelector('[data-global-toast-progress]');
        if (!bar) return;
        bar.style.transition = 'none';
        bar.style.transform = 'scaleX(1)';
        void bar.offsetWidth;
        bar.style.transition = `transform ${Math.max(300, duration)}ms linear`;
        bar.style.transform = 'scaleX(0)';
    }

    function scheduleGlobalToastDismiss(duration) {
        if (globalToastTimer) clearTimeout(globalToastTimer);
        const toast = document.getElementById('global-toast');
        if (toast) restartGlobalToastProgress(toast, duration);
        globalToastTimer = setTimeout(dismissGlobalToast, duration);
    }

    function showToast(type, title, message, durationOrOptions) {
        const toast = document.getElementById('global-toast');
        if (!toast) { console.warn('Toast container not found'); return; }

        const opts = (durationOrOptions && typeof durationOrOptions === 'object') ? durationOrOptions : {};
        const durationArg = typeof durationOrOptions === 'number' ? durationOrOptions : Number(opts.duration || 0);
        const safeTitle = String(title || '').trim();
        let safeBody = String(message || '').trim();
        const chips = Array.isArray(opts.chips) ? opts.chips.filter(Boolean) : [];

        // If body carries a single parenthetical path like "（剧集 / ...）" and caller didn't pass explicit chips,
        // extract the path cleanly into a monospace chip so long 115 paths never cramp the sentence.
        if (!chips.length && safeBody) {
            const pathMatch = safeBody.match(/（([^（）]{6,120}\/[^（）]{2,120})）/);
            if (pathMatch) {
                chips.push({ text: pathMatch[1].trim(), kind: 'path', icon: 'fa-solid fa-folder-tree' });
                safeBody = safeBody.replace(pathMatch[0], '').replace(/\s{2,}/g, ' ').replace(/，\s*，/g, '，').trim();
            }
        }

        const fullMsg = safeTitle + (safeBody ? ' - ' + safeBody : '');
        const signature = `${type || 'info'}|${fullMsg}|${chips.map(c => (typeof c === 'string' ? c : c.text)).join(',')}`;
        const now = Date.now();

        toast.classList.add('app-toast-card');
        let iconEl = toast.querySelector('[data-global-toast-icon]');
        if (!iconEl) {
            iconEl = document.createElement('span');
            iconEl.dataset.globalToastIcon = '';
            iconEl.className = 'app-toast-icon';
            iconEl.setAttribute('aria-hidden', 'true');
            toast.prepend(iconEl);
        }
        let messageWrap = toast.querySelector('[data-global-toast-message]');
        if (!messageWrap) {
            messageWrap = document.createElement('div');
            messageWrap.dataset.globalToastMessage = '';
            messageWrap.className = 'app-toast-content';
            toast.insertBefore(messageWrap, toast.querySelector('[data-global-toast-close]') || null);
        }
        let titleEl = messageWrap.querySelector('[data-global-toast-title]');
        if (!titleEl) {
            titleEl = document.createElement('div');
            titleEl.dataset.globalToastTitle = '';
            titleEl.className = 'app-toast-title';
            messageWrap.appendChild(titleEl);
        }
        let bodyEl = messageWrap.querySelector('[data-global-toast-body]');
        if (!bodyEl) {
            bodyEl = document.createElement('div');
            bodyEl.dataset.globalToastBody = '';
            bodyEl.className = 'app-toast-body hidden';
            messageWrap.appendChild(bodyEl);
        }
        let chipsEl = messageWrap.querySelector('[data-global-toast-chips]');
        if (!chipsEl) {
            chipsEl = document.createElement('div');
            chipsEl.dataset.globalToastChips = '';
            chipsEl.className = 'app-toast-chips hidden';
            messageWrap.appendChild(chipsEl);
        }
        let closeButton = toast.querySelector('[data-global-toast-close]');
        if (!closeButton) {
            closeButton = document.createElement('button');
            closeButton.type = 'button';
            closeButton.dataset.globalToastClose = '';
            closeButton.className = 'app-toast-close';
            closeButton.setAttribute('aria-label', '关闭提示');
            closeButton.innerHTML = '<i class="fa-solid fa-xmark text-[11px]"></i>';
            toast.append(closeButton);
        }
        if (!closeButton.dataset.dismissBound) {
            closeButton.dataset.dismissBound = '1';
            closeButton.addEventListener('click', dismissGlobalToast);
        }

        titleEl.textContent = safeTitle || safeBody;
        if (safeTitle && safeBody) {
            bodyEl.textContent = safeBody;
            bodyEl.classList.remove('hidden');
        } else {
            bodyEl.textContent = '';
            bodyEl.classList.add('hidden');
        }

        chipsEl.replaceChildren();
        if (chips.length) {
            chips.forEach((chip) => {
                const text = typeof chip === 'string' ? chip : String(chip.text || '').trim();
                if (!text) return;
                const el = document.createElement('span');
                const isPath = typeof chip === 'object' && chip.kind === 'path';
                el.className = isPath ? 'app-toast-chip app-toast-chip--path' : 'app-toast-chip';
                el.title = text;
                if (typeof chip === 'object' && chip.icon) {
                    const ico = document.createElement('i');
                    ico.className = `${chip.icon} text-[9.5px] opacity-80 shrink-0`;
                    el.appendChild(ico);
                }
                const txt = document.createElement('span');
                txt.className = 'truncate';
                txt.textContent = text;
                el.appendChild(txt);
                chipsEl.appendChild(el);
            });
            chipsEl.classList.remove('hidden');
        } else {
            chipsEl.classList.add('hidden');
        }

        const isCompact = !(safeTitle && safeBody) && chips.length === 0;
        toast.classList.toggle('is-compact', isCompact);

        toast.setAttribute('role', type === 'error' ? 'alert' : 'status');
        toast.setAttribute('aria-live', type === 'error' ? 'assertive' : 'polite');
        toast.setAttribute('aria-atomic', 'true');

        const diagnosticMatch = fullMsg.match(/诊断码\s+([A-Z0-9-]{6,20})/i);
        let diagnosticButton = toast.querySelector('[data-global-toast-diagnostic]');
        if (diagnosticMatch) {
            if (!diagnosticButton) {
                diagnosticButton = document.createElement('button');
                diagnosticButton.type = 'button';
                diagnosticButton.dataset.globalToastDiagnostic = '';
                diagnosticButton.className = 'ml-1 px-2.5 h-7 rounded-full shrink-0 text-[10.5px] font-extrabold bg-black/5 dark:bg-white/10 hover:bg-black/10 dark:hover:bg-white/15 transition';
                toast.insertBefore(diagnosticButton, closeButton);
            }
            diagnosticButton.textContent = '复制诊断码';
            diagnosticButton.dataset.diagnosticId = diagnosticMatch[1].toUpperCase();
            diagnosticButton.onclick = async () => {
                try {
                    await navigator.clipboard.writeText(diagnosticButton.dataset.diagnosticId);
                    diagnosticButton.textContent = '已复制';
                } catch (_) {
                    diagnosticButton.textContent = diagnosticButton.dataset.diagnosticId;
                }
            };
            diagnosticButton.classList.remove('hidden');
        } else if (diagnosticButton) {
            diagnosticButton.classList.add('hidden');
        }

        const toneMap = {
            success: { cls: 'tone-success', icon: 'fa-solid fa-circle-check' },
            error:   { cls: 'tone-error',   icon: 'fa-solid fa-circle-xmark' },
            warning: { cls: 'tone-warning', icon: 'fa-solid fa-triangle-exclamation' },
            info:    { cls: 'tone-info',    icon: 'fa-solid fa-circle-info' },
        };
        const tone = toneMap[type] || toneMap.info;
        toast.classList.remove('tone-success', 'tone-error', 'tone-warning', 'tone-info');
        toast.classList.add(tone.cls);
        iconEl.innerHTML = `<i class="${tone.icon}"></i>`;

        toast.classList.remove('-translate-y-20', 'opacity-0', 'pointer-events-none');
        toast.classList.add('is-visible', 'translate-y-0', 'opacity-100');

        const defaultDuration = type === 'error' ? 6500 : type === 'warning' ? 5200 : (isCompact ? 3200 : 5200);
        const finalDuration = durationArg > 0 ? durationArg : defaultDuration;
        toast.dataset.dismissDuration = String(finalDuration);
        scheduleGlobalToastDismiss(finalDuration);

        if (signature === globalToastSignature && now - globalToastShownAt < 1200) {
            toast.classList.add('app-toast-repeated');
            window.setTimeout(() => toast.classList.remove('app-toast-repeated'), 220);
        }
        globalToastSignature = signature;
        globalToastShownAt = now;

        if (!toast.dataset.dismissEventsBound) {
            toast.dataset.dismissEventsBound = '1';
            toast.addEventListener('mouseenter', () => {
                if (globalToastTimer) clearTimeout(globalToastTimer);
                globalToastTimer = null;
                const bar = toast.querySelector('[data-global-toast-progress]');
                if (bar) {
                    const cs = getComputedStyle(bar);
                    bar.style.transition = 'none';
                    bar.style.transform = cs.transform;
                }
            });
            toast.addEventListener('mouseleave', () => {
                if (toast.classList.contains('is-visible')) {
                    scheduleGlobalToastDismiss(Number(toast.dataset.dismissDuration) || 3500);
                }
            });
        }
    }

    window.showToast = showToast;
    window.dismissGlobalToast = dismissGlobalToast;
    let globalConfirmResolve = null;
    let globalConfirmMode = 'confirm';
    let globalConfirmInput = null;
    let globalConfirmOpener = null;

    function appendDialogElement(parent, tag, className, text) {
        const element = document.createElement(tag);
        if (className) element.className = className;
        if (text !== undefined) element.textContent = String(text);
        parent.appendChild(element);
        return element;
    }

    function finishGlobalDialog(accepted) {
        const container = document.getElementById('global-confirm-container');
        if (container) container.replaceChildren();
        const resolve = globalConfirmResolve;
        const value = accepted ? (globalConfirmMode === 'prompt' ? String(globalConfirmInput?.value || '') : true) : (globalConfirmMode === 'prompt' ? null : false);
        globalConfirmResolve = null;
        globalConfirmInput = null;
        document.documentElement.classList.remove('app-confirm-open');
        if (globalConfirmOpener && document.contains(globalConfirmOpener)) globalConfirmOpener.focus({preventScroll:true});
        globalConfirmOpener = null;
        if (resolve) resolve(value);
    }

    function showGlobalDialog(options = {}, mode = 'confirm') {
        return new Promise((resolve) => {
            if (globalConfirmResolve) finishGlobalDialog(false);
            const container = document.getElementById('global-confirm-container');
            if (!container) return resolve(mode === 'prompt' ? null : false);
            globalConfirmResolve = resolve;
            globalConfirmMode = mode;
            globalConfirmOpener = document.activeElement;

            const tone = ['danger', 'warning', 'info'].includes(options.type) ? options.type : 'warning';
            const root = appendDialogElement(container, 'div', `app-confirm-root tone-${tone}`);
            root.dataset.appModal = '';
            const backdrop = appendDialogElement(root, 'div', 'app-confirm-backdrop');
            backdrop.addEventListener('click', confirmCancel);
            const dialog = appendDialogElement(root, 'section', 'app-confirm-dialog');
            dialog.dataset.appModalSurface = '';
            dialog.setAttribute('role', 'dialog');
            dialog.setAttribute('aria-modal', 'true');

            const body = appendDialogElement(dialog, 'div', 'app-confirm-body');
            const icon = appendDialogElement(body, 'span', 'app-confirm-icon');
            appendDialogElement(icon, 'i', `fa-solid ${tone === 'danger' ? 'fa-circle-exclamation' : tone === 'info' ? 'fa-circle-info' : 'fa-triangle-exclamation'}`);
            const title = appendDialogElement(body, 'h3', '', options.title || (mode === 'prompt' ? '请输入内容' : '确认操作'));
            title.id = 'global-confirm-title';
            dialog.setAttribute('aria-labelledby', title.id);
            if (options.message) {
                const description = appendDialogElement(body, 'p', 'app-confirm-message', options.message);
                description.id = 'global-confirm-description';
                dialog.setAttribute('aria-describedby', description.id);
            }

            if (Array.isArray(options.stats) && options.stats.length) {
                const stats = appendDialogElement(body, 'div', 'app-confirm-stats');
                options.stats.slice(0, 6).forEach(item => {
                    const card = appendDialogElement(stats, 'div', 'app-confirm-stat');
                    appendDialogElement(card, 'strong', '', item?.value ?? '—');
                    appendDialogElement(card, 'small', '', item?.label ?? '');
                });
            }

            if (mode === 'prompt') {
                const field = appendDialogElement(body, 'label', 'app-confirm-field');
                if (options.inputLabel) appendDialogElement(field, 'span', '', options.inputLabel);
                globalConfirmInput = appendDialogElement(field, options.multiline ? 'textarea' : 'input', 'app-confirm-input');
                if (!options.multiline) globalConfirmInput.type = options.inputType || 'text';
                globalConfirmInput.value = String(options.defaultValue || '');
                globalConfirmInput.placeholder = String(options.placeholder || '');
                globalConfirmInput.maxLength = Math.min(1000, Math.max(1, Number(options.maxLength) || 200));
                if (options.autocomplete) globalConfirmInput.autocomplete = String(options.autocomplete);
            }

            const footer = appendDialogElement(dialog, 'footer', 'app-confirm-actions');
            footer.dataset.modalActions = '';
            if (!options.hideCancel) {
                const cancel = appendDialogElement(footer, 'button', 'app-confirm-cancel', options.cancelText || '取消');
                cancel.type = 'button';
                cancel.addEventListener('click', confirmCancel);
            }
            const accept = appendDialogElement(footer, 'button', 'app-confirm-accept', options.confirmText || '确定');
            accept.type = 'button';
            accept.addEventListener('click', confirmOk);
            root.addEventListener('keydown', event => {
                if (event.key === 'Escape') { event.preventDefault(); confirmCancel(); }
                if (event.key === 'Enter' && mode === 'prompt' && !options.multiline) { event.preventDefault(); confirmOk(); }
                if (event.key === 'Tab') {
                    const focusable = Array.from(dialog.querySelectorAll('button:not([disabled]), input:not([disabled]), textarea:not([disabled]), [tabindex]:not([tabindex="-1"])'));
                    if (!focusable.length) return;
                    const first = focusable[0], last = focusable[focusable.length - 1];
                    if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
                    else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
                }
            });
            document.documentElement.classList.add('app-confirm-open');
            requestAnimationFrame(() => (globalConfirmInput || accept).focus({preventScroll:true}));
        });
    }

    function showConfirm(options) { return showGlobalDialog(options, 'confirm'); }
    function showPrompt(options) { return showGlobalDialog(options, 'prompt'); }
    function confirmOk() { finishGlobalDialog(true); }
    function confirmCancel() { finishGlobalDialog(false); }

    window.showConfirm = showConfirm;
    window.showPrompt = showPrompt;
    window.confirmOk = confirmOk;
    window.confirmCancel = confirmCancel;
