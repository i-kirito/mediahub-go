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
        toast.classList.remove('translate-y-0', 'opacity-100');
        toast.classList.add('-translate-y-20', 'opacity-0', 'pointer-events-none');
    }

    function scheduleGlobalToastDismiss(duration) {
        if (globalToastTimer) clearTimeout(globalToastTimer);
        globalToastTimer = setTimeout(dismissGlobalToast, duration);
    }

    function showToast(type, title, message, duration) {
        const toast = document.getElementById('global-toast');
        if (!toast) { console.warn('Toast container not found'); return; }
        const msg = title + (message ? ' - ' + message : '');
        const signature = `${type || 'info'}|${msg}`;
        const now = Date.now();
        let messageElement = toast.querySelector('[data-global-toast-message]');
        if (!messageElement) {
            messageElement = document.createElement('span');
            messageElement.dataset.globalToastMessage = '';
            messageElement.className = 'min-w-0 break-words';
            toast.prepend(messageElement);
        }
        let closeButton = toast.querySelector('[data-global-toast-close]');
        if (!closeButton) {
            closeButton = document.createElement('button');
            closeButton.type = 'button';
            closeButton.dataset.globalToastClose = '';
            closeButton.className = 'ml-1 w-7 h-7 -mr-2 rounded-full flex items-center justify-center shrink-0 opacity-70 hover:opacity-100 hover:bg-black/5 dark:hover:bg-white/10 transition';
            closeButton.setAttribute('aria-label', '关闭提示');
            closeButton.innerHTML = '<i class="fa-solid fa-xmark text-[11px]"></i>';
            toast.append(closeButton);
        }
        if (!closeButton.dataset.dismissBound) {
            closeButton.dataset.dismissBound = '1';
            closeButton.addEventListener('click', dismissGlobalToast);
        }
        messageElement.textContent = msg;
        toast.setAttribute('role', type === 'error' ? 'alert' : 'status');
        toast.setAttribute('aria-live', type === 'error' ? 'assertive' : 'polite');
        toast.setAttribute('aria-atomic', 'true');

        const diagnosticMatch = msg.match(/诊断码\s+([A-Z0-9-]{6,20})/i);
        let diagnosticButton = toast.querySelector('[data-global-toast-diagnostic]');
        if (diagnosticMatch) {
            if (!diagnosticButton) {
                diagnosticButton = document.createElement('button');
                diagnosticButton.type = 'button';
                diagnosticButton.dataset.globalToastDiagnostic = '';
                diagnosticButton.className = 'ml-1 px-2 h-7 rounded-lg shrink-0 text-[10px] font-black bg-black/5 dark:bg-white/10 hover:bg-black/10 dark:hover:bg-white/15 transition';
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

        const paletteClasses = [
            'bg-white/95', 'dark:bg-[#2C2C2E]/95', 'dark:border-white/10',
            'border-green-200', 'text-green-600', 'dark:text-green-400',
            'border-red-200', 'text-red-600', 'dark:text-red-400',
            'border-amber-200', 'text-amber-600', 'dark:text-amber-400',
            'border-blue-200', 'text-blue-600', 'dark:text-blue-400'
        ];
        toast.classList.remove(...paletteClasses);
        if (type === 'success') {
            toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-green-200', 'text-green-600', 'dark:border-white/10', 'dark:text-green-400');
        } else if (type === 'error') {
            toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-red-200', 'text-red-600', 'dark:border-white/10', 'dark:text-red-400');
        } else if (type === 'warning') {
            toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-amber-200', 'text-amber-600', 'dark:border-white/10', 'dark:text-amber-400');
        } else {
            toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-blue-200', 'text-blue-600', 'dark:border-white/10', 'dark:text-blue-400');
        }
        toast.classList.remove('-translate-y-20', 'opacity-0', 'pointer-events-none');
        toast.classList.add('translate-y-0', 'opacity-100');
        const defaultDuration = type === 'error' ? 6000 : type === 'warning' ? 5000 : 3500;
        toast.dataset.dismissDuration = String(Number(duration) > 0 ? Number(duration) : defaultDuration);
        scheduleGlobalToastDismiss(Number(toast.dataset.dismissDuration));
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
            });
            toast.addEventListener('mouseleave', () => {
                if (toast.classList.contains('opacity-100')) {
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
