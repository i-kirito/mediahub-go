(function (global) {
    'use strict';

    const API_BASE = '/api/subscription-center/assistant';
    const MODAL_ID = 'sa-plugin-panel-modal';
    const TARGET_URL = '/subscriptions?assistant=1';

    let eventsBound = false;

    function byId(id) {
        return global.document && typeof global.document.getElementById === 'function'
            ? global.document.getElementById(id)
            : null;
    }

    function setText(id, val) {
        const el = byId(id);
        if (el) el.textContent = String(val == null ? '' : val);
    }

    function showNotice(text, toneClass) {
        const box = byId('sa-panel-notice');
        if (!box) return;
        box.textContent = text;
        box.className = 'sa-panel-notice ' + (toneClass || 'sa-panel-notice--info');
    }

    function hideNotice() {
        const box = byId('sa-panel-notice');
        if (box) box.classList.add('hidden');
    }

    async function apiFetch(path, opts) {
        const options = Object.assign({ credentials: 'same-origin' }, opts || {});
        const headers = Object.assign({ Accept: 'application/json' }, options.headers || {});
        if (options.body && typeof options.body !== 'string') {
            headers['Content-Type'] = 'application/json';
            options.body = JSON.stringify(options.body);
        }
        options.headers = headers;
        const resp = await global.fetch(API_BASE + path, options);
        let body = {};
        try {
            body = await resp.json();
        } catch (_) {
            body = {};
        }
        if (!resp.ok || (body && body.status === 'error')) {
            throw new Error((body && (body.message || body.detail || body.error)) || ('请求失败 (' + resp.status + ')'));
        }
        return body;
    }

    function renderSummary(data) {
        const s = data && typeof data === 'object' ? data : {};
        const c = s.lifecycle_counts && typeof s.lifecycle_counts === 'object' ? s.lifecycle_counts : {};
        const recog = s.recognition_24h && typeof s.recognition_24h === 'object' ? s.recognition_24h : {};
        const statusPill = byId('sa-panel-status-pill');
        if (statusPill) {
            statusPill.textContent = s.enabled ? '已开启' : '未开启';
            statusPill.className = 'sa-panel-pill ' + (s.enabled ? 'sa-panel-pill--emerald' : 'sa-panel-pill--slate');
        }
        const modePill = byId('sa-panel-mode-pill');
        if (modePill) {
            modePill.textContent = s.dry_run !== false ? '演练模式' : '实干模式';
            modePill.className = 'sa-panel-pill ' + (s.dry_run !== false ? 'sa-panel-pill--amber' : 'sa-panel-pill--indigo');
        }
        setText('sa-panel-kpi-pending', c.pending_judge || 0);
        setText('sa-panel-kpi-download', c.download_pending || 0);
        setText('sa-panel-kpi-guard', c.guard_veto || 0);
        setText('sa-panel-kpi-managed', c.managed_paused || 0);
        setText('sa-panel-kpi-external', c.external_paused || 0);
        setText('sa-panel-kpi-audit', Number(recog.block || 0) + Number(recog.hard_block || 0));
        setText(
            'sa-panel-meta-counts',
            '删种指纹 ' + (s.active_fingerprints || 0) + ' · 完结快照 ' + (s.active_snapshots || 0) + ' · 例外策略 ' + (s.policies_count || 0)
        );
        const lastRun = s.last_run || null;
        setText(
            'sa-panel-last-run',
            lastRun
                ? (String(lastRun.started_at || '').slice(0, 19).replace('T', ' ') + ' · ' + (lastRun.domain_scope || 'all') + ' · 扫描 ' + (lastRun.scanned_count || 0))
                : '暂无运行记录'
        );
    }

    async function refreshSummary() {
        try {
            const res = await apiFetch('/summary');
            renderSummary(res.data || res);
            return res.data || res;
        } catch (err) {
            showNotice('读取概览失败：' + err.message, 'sa-panel-notice--error');
            return null;
        }
    }

    async function runDryCheck() {
        const btn = byId('sa-panel-dryrun-btn');
        if (btn) btn.disabled = true;
        try {
            const res = await apiFetch('/run', {
                method: 'POST',
                body: { scope: 'all', dry_run: true },
            });
            const run = (res.data && res.data.run) ? res.data.run : {};
            showNotice(
                '演练巡检完成：扫描 ' + (run.scanned_count || 0) + ' 条，待定 ' + (run.pending_count || 0) + '，暂停 ' + (run.paused_count || 0),
                'sa-panel-notice--success'
            );
            await refreshSummary();
            return res.data || null;
        } catch (err) {
            showNotice('演练巡检失败：' + err.message, 'sa-panel-notice--error');
            return null;
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    function jumpToAssistant() {
        close();
        if (global.location) {
            global.location.href = TARGET_URL;
        }
    }

    function close() {
        const modal = byId(MODAL_ID);
        if (modal) modal.classList.add('hidden');
    }

    function bindEvents() {
        if (eventsBound || !global.document) return;
        eventsBound = true;
        const modal = byId(MODAL_ID);
        if (modal && typeof modal.addEventListener === 'function') {
            modal.addEventListener('click', ev => {
                const t = ev && ev.target;
                if (t && t.closest && t.closest('[data-sa-panel-close]')) {
                    close();
                }
            });
        }
        const onClick = (id, fn) => {
            const el = byId(id);
            if (el && typeof el.addEventListener === 'function') el.addEventListener('click', fn);
        };
        onClick('sa-panel-refresh-btn', refreshSummary);
        onClick('sa-panel-dryrun-btn', runDryCheck);
        onClick('sa-panel-jump-btn', jumpToAssistant);

        if (typeof global.document.addEventListener === 'function') {
            global.document.addEventListener('keydown', ev => {
                const m = byId(MODAL_ID);
                if (ev && ev.key === 'Escape' && m && !m.classList.contains('hidden')) {
                    close();
                }
            });
        }
    }

    async function open() {
        bindEvents();
        hideNotice();
        const modal = byId(MODAL_ID);
        if (modal) modal.classList.remove('hidden');
        await refreshSummary();
    }

    global.MediaHubSubscriptionAssistantPanel = {
        TARGET_URL,
        open,
        close,
        refreshSummary,
        runDryCheck,
        jumpToAssistant,
    };

    if (global.PluginPanelLoader && typeof global.PluginPanelLoader.register === 'function') {
        global.PluginPanelLoader.register('subscription_assistant', {
            open,
            close,
        });
    }
})(typeof window !== 'undefined' ? window : globalThis);
