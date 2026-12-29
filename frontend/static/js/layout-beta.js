(function () {
    const storageKey = 'desktopSidebarCollapsed';
    const WIDTH_STORAGE_KEY = 'desktopSidebarWidth';
    const MIN_WIDTH = 180;
    const MAX_WIDTH = 380;
    const DEFAULT_WIDTH = 240;
    const COMPACT_THRESHOLD = 225;
    const NARROW_THRESHOLD = 215;
    const EXPAND_DRAG_THRESHOLD = 18;
    const KEYBOARD_STEP = 16;

    let resizeTimer = null;
    let isDragging = false;
    let activePointerId;
    let startX = 0;
    let startWidth = DEFAULT_WIDTH;
    let currentDragWidth = DEFAULT_WIDTH;
    let dragZoom = 1;
    let wasCollapsed = false;
    let didMove = false;
    let didExpand = false;
    let lastMoveEvent = null;
    let windowPointerListenersBound = false;

    function getCurrentZoom() {
        if (typeof window.epGetPageZoom === 'function') {
            const z = Number(window.epGetPageZoom());
            if (Number.isFinite(z) && z > 0) return z;
        }
        return 1;
    }

    function readCollapsedState() {
        try {
            return localStorage.getItem(storageKey) === '1';
        } catch (_) {
            return false;
        }
    }

    function readSavedWidth() {
        try {
            const raw = localStorage.getItem(WIDTH_STORAGE_KEY);
            if (raw === null || String(raw).trim() === '') return null;
            const parsed = Number(raw);
            return Number.isFinite(parsed) ? parsed : null;
        } catch (_) {
            return null;
        }
    }

    function computeMaxWidth(viewportWidth, zoom) {
        const vw = Number(viewportWidth) > 0 ? Number(viewportWidth) : window.innerWidth;
        const z = Number(zoom) > 0 ? Number(zoom) : 1;
        return Math.max(MIN_WIDTH, Math.min(MAX_WIDTH, Math.floor((vw / z) * 0.45)));
    }

    function clampDesktopSidebarWidth(width, viewportWidth, zoom) {
        const maxW = computeMaxWidth(viewportWidth, zoom);
        const num = typeof width === 'number'
            ? width
            : (typeof width === 'string' && width.trim() !== '' ? Number(width) : NaN);
        const target = Number.isFinite(num) ? num : DEFAULT_WIDTH;
        return Math.round(Math.max(MIN_WIDTH, Math.min(maxW, target)));
    }

    function getCurrentAppliedWidth() {
        const style = document.documentElement && document.documentElement.style;
        const prop = style && typeof style.getPropertyValue === 'function'
            ? style.getPropertyValue('--desktop-sidebar-width')
            : '';
        if (prop) {
            const parsed = parseFloat(prop);
            if (Number.isFinite(parsed)) {
                return clampDesktopSidebarWidth(parsed, window.innerWidth, getCurrentZoom());
            }
        }
        const saved = readSavedWidth();
        return clampDesktopSidebarWidth(
            saved !== null ? saved : DEFAULT_WIDTH,
            window.innerWidth,
            getCurrentZoom()
        );
    }

    function applyDesktopSidebarWidth(width, options) {
        const opts = options || {};
        const vw = Number(opts.viewportWidth) > 0 ? Number(opts.viewportWidth) : window.innerWidth;
        const zoom = Number(opts.zoom) > 0 ? Number(opts.zoom) : getCurrentZoom();
        const maxW = computeMaxWidth(vw, zoom);
        const clamped = clampDesktopSidebarWidth(width, vw, zoom);

        if (vw >= 768) {
            if (document.documentElement && document.documentElement.style && typeof document.documentElement.style.setProperty === 'function') {
                document.documentElement.style.setProperty('--desktop-sidebar-width', clamped + 'px');
            }
            document.documentElement.classList.toggle('sidebar-compact', clamped <= COMPACT_THRESHOLD);
            document.documentElement.classList.toggle('sidebar-narrow', clamped <= NARROW_THRESHOLD);
        } else {
            document.documentElement.classList.remove('sidebar-compact');
            document.documentElement.classList.remove('sidebar-narrow');
        }

        const resizer = document.getElementById('desktopSidebarResizer');
        if (resizer) {
            resizer.setAttribute('aria-valuemin', String(MIN_WIDTH));
            resizer.setAttribute('aria-valuemax', String(maxW));
            resizer.setAttribute('aria-valuenow', String(clamped));
        }

        if (opts.persist) {
            try {
                localStorage.setItem(WIDTH_STORAGE_KEY, String(clamped));
            } catch (_) {}
        }

        return clamped;
    }

    function resetDesktopSidebarWidth() {
        try {
            localStorage.removeItem(WIDTH_STORAGE_KEY);
        } catch (_) {}
        const applied = applyDesktopSidebarWidth(DEFAULT_WIDTH, { persist: false });
        window.dispatchEvent(new Event('resize'));
        return applied;
    }

    function applyDesktopSidebarState(collapsed) {
        const nextCollapsed = window.innerWidth >= 768 && Boolean(collapsed);
        document.documentElement.classList.toggle('sidebar-collapsed', nextCollapsed);

        const toggle = document.getElementById('desktopSidebarToggle');
        const icon = document.getElementById('desktopSidebarToggleIcon');
        const actionLabel = nextCollapsed ? '展开侧边栏' : '收起侧边栏';
        if (toggle) {
            toggle.setAttribute('aria-expanded', nextCollapsed ? 'false' : 'true');
            toggle.setAttribute('aria-label', actionLabel);
            toggle.setAttribute('title', actionLabel);
        }
        if (icon) {
            icon.className = nextCollapsed
                ? 'fa-solid fa-chevron-right text-[11px]'
                : 'fa-solid fa-chevron-left text-[11px]';
        }
    }

    function onResizerPointerDown(e) {
        if (!e || (e.button !== undefined && e.button !== 0)) return;
        if (window.innerWidth < 768) return;

        if (typeof e.preventDefault === 'function') e.preventDefault();

        const resizer = document.getElementById('desktopSidebarResizer');
        dragZoom = getCurrentZoom();
        startX = Number(e.clientX) || 0;
        wasCollapsed = document.documentElement.classList.contains('sidebar-collapsed');
        startWidth = wasCollapsed ? MIN_WIDTH : getCurrentAppliedWidth();
        currentDragWidth = startWidth;
        didMove = false;
        didExpand = false;
        isDragging = true;
        activePointerId = e.pointerId;
        lastMoveEvent = null;

        document.documentElement.classList.add('sidebar-resizing');
        if (resizer && typeof resizer.setPointerCapture === 'function' && activePointerId !== undefined) {
            try {
                resizer.setPointerCapture(activePointerId);
            } catch (_) {}
        }
    }

    function onResizerPointerMove(e) {
        if (!isDragging || !e) return;
        if (e === lastMoveEvent) return;
        if (activePointerId !== undefined && e.pointerId !== undefined && e.pointerId !== activePointerId) return;
        lastMoveEvent = e;

        const clientX = Number(e.clientX) || 0;
        const deltaLogical = (clientX - startX) / dragZoom;

        if (wasCollapsed) {
            if (deltaLogical < EXPAND_DRAG_THRESHOLD) return;
            applyDesktopSidebarState(false);
            try {
                localStorage.setItem(storageKey, '0');
            } catch (_) {}
            wasCollapsed = false;
            didExpand = true;
            startX = clientX;
            startWidth = MIN_WIDTH;
            currentDragWidth = applyDesktopSidebarWidth(MIN_WIDTH, { persist: false, zoom: dragZoom });
            return;
        }

        if (Math.abs(clientX - startX) >= 1) {
            didMove = true;
        }
        currentDragWidth = applyDesktopSidebarWidth(startWidth + deltaLogical, {
            persist: false,
            zoom: dragZoom
        });
    }

    function finishResizerDrag(e) {
        if (!isDragging) return;
        if (e && activePointerId !== undefined && e.pointerId !== undefined && e.pointerId !== activePointerId) return;

        const resizer = document.getElementById('desktopSidebarResizer');
        const pointerIdToRelease = activePointerId;
        const shouldCommit = !wasCollapsed && (didExpand || didMove);
        const finalWidth = currentDragWidth;
        const finalZoom = dragZoom;

        isDragging = false;
        activePointerId = undefined;
        lastMoveEvent = null;
        document.documentElement.classList.remove('sidebar-resizing');

        if (resizer && typeof resizer.releasePointerCapture === 'function' && pointerIdToRelease !== undefined) {
            try {
                resizer.releasePointerCapture(pointerIdToRelease);
            } catch (_) {}
        }

        if (shouldCommit) {
            applyDesktopSidebarWidth(finalWidth, { persist: true, zoom: finalZoom });
            window.dispatchEvent(new Event('resize'));
        }
    }

    function onResizerDoubleClick(e) {
        if (e && typeof e.preventDefault === 'function') e.preventDefault();
        resetDesktopSidebarWidth();
    }

    function onResizerKeyDown(e) {
        if (!e || window.innerWidth < 768) return;
        const key = e.key;
        const collapsed = document.documentElement.classList.contains('sidebar-collapsed');

        if (key === 'ArrowLeft') {
            if (typeof e.preventDefault === 'function') e.preventDefault();
            if (collapsed) return;
            applyDesktopSidebarWidth(getCurrentAppliedWidth() - KEYBOARD_STEP, { persist: true });
            window.dispatchEvent(new Event('resize'));
            return;
        }

        if (key === 'ArrowRight') {
            if (typeof e.preventDefault === 'function') e.preventDefault();
            if (collapsed) {
                applyDesktopSidebarState(false);
                try {
                    localStorage.setItem(storageKey, '0');
                } catch (_) {}
                applyDesktopSidebarWidth(MIN_WIDTH, { persist: true });
            } else {
                applyDesktopSidebarWidth(getCurrentAppliedWidth() + KEYBOARD_STEP, { persist: true });
            }
            window.dispatchEvent(new Event('resize'));
            return;
        }

        if (key === 'Home') {
            if (typeof e.preventDefault === 'function') e.preventDefault();
            applyDesktopSidebarWidth(MIN_WIDTH, { persist: true });
            window.dispatchEvent(new Event('resize'));
            return;
        }

        if (key === 'End') {
            if (typeof e.preventDefault === 'function') e.preventDefault();
            applyDesktopSidebarWidth(computeMaxWidth(window.innerWidth, getCurrentZoom()), { persist: true });
            window.dispatchEvent(new Event('resize'));
            return;
        }

        if (key === 'Enter' || key === '0') {
            if (typeof e.preventDefault === 'function') e.preventDefault();
            resetDesktopSidebarWidth();
        }
    }

    function bindDesktopSidebarResizer() {
        const resizer = document.getElementById('desktopSidebarResizer');
        if (!resizer || resizer.__desktopSidebarResizeBound) return;
        resizer.__desktopSidebarResizeBound = true;

        resizer.addEventListener('pointerdown', onResizerPointerDown);
        resizer.addEventListener('pointermove', onResizerPointerMove);
        resizer.addEventListener('pointerup', finishResizerDrag);
        resizer.addEventListener('pointercancel', finishResizerDrag);
        resizer.addEventListener('dblclick', onResizerDoubleClick);
        resizer.addEventListener('keydown', onResizerKeyDown);

        if (!windowPointerListenersBound) {
            windowPointerListenersBound = true;
            window.addEventListener('pointermove', onResizerPointerMove);
            window.addEventListener('pointerup', finishResizerDrag);
            window.addEventListener('pointercancel', finishResizerDrag);
        }
    }

    function initDesktopSidebar() {
        applyDesktopSidebarState(readCollapsedState());
        if (!isDragging) {
            const savedWidth = readSavedWidth();
            applyDesktopSidebarWidth(savedWidth !== null ? savedWidth : DEFAULT_WIDTH, { persist: false });
        }
        bindDesktopSidebarResizer();
    }

    function toggleDesktopSidebar() {
        const collapsed = !document.documentElement.classList.contains('sidebar-collapsed');
        applyDesktopSidebarState(collapsed);
        try {
            localStorage.setItem(storageKey, collapsed ? '1' : '0');
        } catch (_) {}

        window.clearTimeout(resizeTimer);
        resizeTimer = window.setTimeout(function () {
            window.dispatchEvent(new Event('resize'));
        }, 240);
    }

    window.applyDesktopSidebarState = applyDesktopSidebarState;
    window.initDesktopSidebar = initDesktopSidebar;
    window.toggleDesktopSidebar = toggleDesktopSidebar;
    window.clampDesktopSidebarWidth = clampDesktopSidebarWidth;
    window.applyDesktopSidebarWidth = applyDesktopSidebarWidth;
    window.resetDesktopSidebarWidth = resetDesktopSidebarWidth;

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', initDesktopSidebar);
    } else {
        initDesktopSidebar();
    }
    window.addEventListener('resize', initDesktopSidebar);
    window.addEventListener('ep-zoom-change', initDesktopSidebar);
})();
