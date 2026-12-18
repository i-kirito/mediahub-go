(function installDownloadsSelectAll(root) {
    'use strict';

    const originalFactory = root.downloadCenter;
    const PATCH_MARKER = '__epDownloadsSelectAll';

    if (typeof originalFactory !== 'function' || originalFactory[PATCH_MARKER]) return;

    function visibleKeys(manager) {
        const tasks = Array.isArray(manager.filteredTasks) ? manager.filteredTasks : [];
        const seen = new Set();
        const keys = [];
        tasks.forEach(task => {
            const key = typeof manager.key === 'function' ? manager.key(task) : '';
            if (key && !seen.has(key)) {
                seen.add(key);
                keys.push(key);
            }
        });
        return keys;
    }

    function patchedFactory(...args) {
        const manager = originalFactory.apply(this, args);
        if (!manager || manager[PATCH_MARKER]) return manager;

        manager.visibleTaskCount = function visibleTaskCount() {
            return visibleKeys(this).length;
        };
        manager.visibleSelectedCount = function visibleSelectedCount() {
            const selected = this.selected instanceof Set ? this.selected : new Set();
            return visibleKeys(this).filter(key => selected.has(key)).length;
        };
        manager.allVisibleSelected = function allVisibleSelected() {
            const keys = visibleKeys(this);
            const selected = this.selected instanceof Set ? this.selected : new Set();
            return keys.length > 0 && keys.every(key => selected.has(key));
        };
        manager.toggleSelectAllVisible = function toggleSelectAllVisible() {
            const keys = visibleKeys(this);
            if (!keys.length) return;

            const selected = this.selected instanceof Set ? this.selected : new Set();
            const shouldClear = keys.every(key => selected.has(key));
            // Batch actions include hidden selections, so replacement/clear is
            // safer than carrying stale tasks across a live filter change.
            this.selected = shouldClear ? new Set() : new Set(keys);
        };
        manager[PATCH_MARKER] = true;
        return manager;
    }

    patchedFactory[PATCH_MARKER] = true;
    patchedFactory.__epOriginalFactory = originalFactory;
    root.downloadCenter = patchedFactory;
})(typeof window === 'undefined' ? globalThis : window);
