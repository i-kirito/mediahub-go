(function installDownloadCenterFlickerFix(root) {
    'use strict';

    const originalFactory = root.downloadCenter;
    if (typeof originalFactory !== 'function' || originalFactory.__epFlickerFix) return;

    const clientId = snapshot => snapshot?.client?.id == null ? '' : String(snapshot.client.id);

    function mergeSnapshots(manager, clients, snapshots) {
        const activeIds = new Set(clients.map(client => String(client.id)));
        snapshots.forEach(snapshot => {
            const id = clientId(snapshot);
            if (id) manager.clientSnapshots[id] = snapshot;
        });
        Object.keys(manager.clientSnapshots).forEach(id => {
            if (!activeIds.has(id)) delete manager.clientSnapshots[id];
        });
        return clients.map(client => {
            const cached = manager.clientSnapshots[String(client.id)];
            if (!cached) return { client: { ...client }, tasks: [] };
            return {
                ...cached,
                client: { ...(cached.client || {}), ...client },
                tasks: Array.isArray(cached.tasks) ? cached.tasks : [],
            };
        });
    }

    function summaryForSnapshots(snapshots, fallback) {
        const tasks = snapshots.flatMap(snapshot =>
            Array.isArray(snapshot.tasks) ? snapshot.tasks : []
        );
        const count = status => tasks.filter(task => task.status === status).length;
        const sum = field => snapshots.reduce(
            (total, snapshot) => total + (Number(snapshot[field]) || 0),
            0
        );
        return {
            ...(fallback || {}),
            total: tasks.length,
            downloading: count('downloading'),
            queued: count('queued'),
            paused: count('paused'),
            error: tasks.filter(task => ['error', 'stalled'].includes(task.status)).length,
            completed: tasks.filter(task => ['seeding', 'completed'].includes(task.status)).length,
            download_speed: sum('download_speed'),
            upload_speed: sum('upload_speed'),
            disk_free: sum('disk_free'),
        };
    }

    function applySnapshotData(manager, payload) {
        const clients = Array.isArray(payload?.clients) ? payload.clients : manager.clients;
        const snapshots = Array.isArray(payload?.snapshots) ? payload.snapshots : [];
        const errors = Array.isArray(payload?.errors) ? payload.errors : [];
        const successfulIds = new Set(snapshots.map(clientId).filter(Boolean));
        const merged = mergeSnapshots(manager, clients, snapshots);
        const tasks = [];

        merged.forEach(snapshot => {
            const client = snapshot.client || {};
            (snapshot.tasks || []).forEach(task => tasks.push({
                ...task,
                client_id: client.id,
                client_name: client.name,
                client_type: client.client_type,
            }));
        });

        manager.clients = clients;
        manager.errors = errors;
        manager.tasks = tasks;
        const hasMissingSnapshot = clients.some(client =>
            !successfulIds.has(String(client.id))
        );
        manager.summary = errors.length || hasMissingSnapshot
            ? summaryForSnapshots(merged, payload?.summary)
            : (payload?.summary || {});
    }

    async function stableLoad(force = false) {
        if (!force && this.traffic.open) return;
        const hasActive = this.tasks.some(task =>
            ['downloading', 'queued', 'checking'].includes(task.status)
            || Number(task.download_speed)
            || Number(task.upload_speed)
        );
        if (
            !force
            && this.hasLoaded
            && Date.now() - this.lastRefreshAt < (hasActive ? 2800 : 8000)
        ) return;
        if (this.refreshing) {
            this.refreshQueued = this.refreshQueued || force;
            return;
        }

        this.refreshing = true;
        if (!this.hasLoaded) this.loading = true;
        try {
            const data = await this.api(
                '/api/download-center/snapshot' + (force ? '?force=true' : '')
            );
            applySnapshotData(this, data || {});
            this.lastRefreshAt = Date.now();
            if (this.detail.open && this.detail.task) {
                const current = this.tasks.find(task =>
                    this.key(task) === this.key(this.detail.task)
                );
                if (current) this.detail.task = current;
            }
        } catch (error) {
            this.notify(error.message, 'error');
            try {
                const clients = await this.api('/api/download-center/clients');
                if (Array.isArray(clients) && (clients.length || !this.clients.length)) {
                    this.clients = clients;
                }
            } catch (_) {
                // Keep the last rendered snapshot when both reads fail.
            }
        } finally {
            this.loading = false;
            this.hasLoaded = true;
            this.refreshing = false;
            if (this.refreshQueued) {
                const queued = this.refreshQueued;
                this.refreshQueued = false;
                setTimeout(() => this.load(queued), 0);
            }
        }
    }

    function patchedFactory(...args) {
        const manager = originalFactory.apply(this, args);
        if (!manager || manager.__epFlickerFix) return manager;
        manager.__epFlickerFix = true;
        manager.hasLoaded = false;
        manager.clientSnapshots = {};
        manager.load = stableLoad;
        manager.clientError = function clientError(id) {
            return this.errors.some(error => String(error.client_id) === String(id));
        };
        return manager;
    }

    patchedFactory.__epFlickerFix = true;
    patchedFactory.__epOriginalFactory = originalFactory;
    root.downloadCenter = patchedFactory;
})(typeof window === 'undefined' ? globalThis : window);
