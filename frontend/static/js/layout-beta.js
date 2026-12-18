(function () {
    const storageKey = 'desktopSidebarCollapsed';
    let resizeTimer = null;

    function readCollapsedState() {
        try {
            return localStorage.getItem(storageKey) === '1';
        } catch (_) {
            return false;
        }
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

    function initDesktopSidebar() {
        applyDesktopSidebarState(readCollapsedState());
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

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', initDesktopSidebar);
    } else {
        initDesktopSidebar();
    }
    window.addEventListener('resize', initDesktopSidebar);
})();
