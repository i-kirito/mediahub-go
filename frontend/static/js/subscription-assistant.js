(function (global) {
    'use strict';

    const API_BASE = '/api/subscription-center/assistant';
    const MODAL_ID = 'sc-sae-modal';
    const NAV_KEYS = [
        'overview',
        'pending',
        'pause',
        'probe',
        'completion',
        'wash',
        'download',
        'recognition',
        'policies',
        'ops',
    ];
    const OPS_TABS = ['audits', 'fingerprints', 'snapshots', 'runs'];
    const PAUSE_SOURCES = ['request', 'manual', 'popular', 'mp_import', 'gap_autofill', 'fbz_subscription'];
    const PROBE_REASONS = ['no_download', 'airing_gap', 'pre_air', 'auto_source'];
    const POLICY_DOMAINS = [
        'pending',
        'pause',
        'paused_probe',
        'completion_guard',
        'postcheck',
        'wash_lifecycle',
        'download_monitor',
        'recognition_guard',
    ];
    const DOMAIN_LABELS = {
        pending: '订阅待定',
        pause: '智能暂停',
        paused_probe: '低频探活',
        completion_guard: '完结守卫',
        postcheck: '完结复核',
        wash_lifecycle: '洗版时限',
        download_monitor: '下载监控',
        recognition_guard: '识别守卫',
    };
    const RESET_SCOPE_META = {
        fingerprints: {
            title: '清空删种指纹',
            message: '确认清空所有 24h 删种坏种指纹吗？清空后相关种子可能被重新检索命中。',
            confirmText: '确认清空',
        },
        snapshots: {
            title: '清空完结快照',
            message: '确认清空所有 180d 完结复核快照吗？清空后将无法复核历史完结剧集的新增集数。',
            confirmText: '确认清空',
        },
        audits: {
            title: '清空识别审计',
            message: '确认清空全部识别守卫审计记录吗？此操作不可恢复。',
            confirmText: '确认清空',
        },
        all_managed_states: {
            title: '重置全部托管状态',
            message: '确认重置所有订阅助手托管状态吗？这会清除待定标记与托管暂停锁，但不会覆盖手动暂停 (external)。',
            confirmText: '确认重置',
        },
    };
    const GUARD_MODE_LABELS = {
        off: '关闭',
        loose: '宽松',
        balanced: '均衡',
        strict: '严格',
    };
    const RECOG_MODE_LABELS = {
        off: '关闭',
        audit: '仅审计',
        loose: '宽松',
        balanced: '均衡',
        strict: '严格',
    };
    const DECISION_BADGE_CLASS = {
        allow: 'sc-sae-badge--emerald',
        audit: 'sc-sae-badge--sky',
        block: 'sc-sae-badge--amber',
        hard_block: 'sc-sae-badge--rose',
    };

    const state = {
        initialized: false,
        activeNav: 'overview',
        activeOpsTab: 'audits',
        summary: null,
        config: null,
        policies: [],
        editingPolicyId: 0,
        auditsPage: 1,
        auditsPageSize: 20,
        auditsTotal: 0,
        runsPage: 1,
        runsPageSize: 20,
        runsTotal: 0,
        filterKey: '',
        busyRun: false,
        busySave: false,
    };

    function byId(id) {
        return global.document && typeof global.document.getElementById === 'function'
            ? global.document.getElementById(id)
            : null;
    }

    function queryAll(sel) {
        return global.document && typeof global.document.querySelectorAll === 'function'
            ? Array.from(global.document.querySelectorAll(sel))
            : [];
    }

    function escapeHTML(val) {
        return String(val == null ? '' : val)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    function notify(type, title, message) {
        if (typeof global.showToast === 'function') {
            global.showToast(type, title, message || '');
        }
    }

    async function confirmAction(opts) {
        const payload = Object.assign({
            type: 'danger',
            title: '确认操作',
            message: '',
            confirmText: '确认继续',
            cancelText: '取消',
        }, opts || {});
        if (typeof global.showConfirm === 'function') {
            return Boolean(await global.showConfirm(payload));
        }
        notify('warning', '无法确认操作', '当前页面缺少确认弹窗组件，已取消高风险操作');
        return false;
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
            const msg = (body && (body.message || body.detail || body.error)) || ('请求失败 (' + resp.status + ')');
            throw new Error(msg);
        }
        return body;
    }

    function formatTime(raw) {
        const s = String(raw || '').trim();
        if (!s) return '-';
        if (global.SubscriptionCenter && typeof global.SubscriptionCenter.formatBeijingDateTime === 'function') {
            return global.SubscriptionCenter.formatBeijingDateTime(s) || s.slice(0, 19).replace('T', ' ');
        }
        return s.slice(0, 19).replace('T', ' ');
    }

    function splitTokens(raw) {
        return String(raw || '')
            .split(/[\n,]+/)
            .map(s => s.trim())
            .filter(Boolean);
    }

    function joinTokens(list) {
        return Array.isArray(list) ? list.filter(Boolean).join('\n') : '';
    }

    function numVal(id, fallback, isFloat) {
        const el = byId(id);
        if (!el) return fallback;
        const n = isFloat ? parseFloat(el.value) : parseInt(el.value, 10);
        return Number.isFinite(n) ? n : fallback;
    }

    function setText(id, val) {
        const el = byId(id);
        if (el) el.textContent = String(val == null ? '' : val);
    }

    function setVal(id, val) {
        const el = byId(id);
        if (el) el.value = val == null ? '' : String(val);
    }

    function setChecked(id, val) {
        const el = byId(id);
        if (el) el.checked = Boolean(val);
    }

    function getChecked(id) {
        const el = byId(id);
        return Boolean(el && el.checked);
    }

    function setPill(el, text, cls) {
        if (!el) return;
        el.textContent = text;
        el.className = 'sc-sae-state-pill ' + cls;
    }

    function syncStatusPills(summary) {
        const enabled = Boolean(summary && summary.enabled);
        const dryRun = summary ? Boolean(summary.dry_run) : true;
        const recogMode = String((summary && summary.recognition_mode) || 'audit');
        const guardMode = String((summary && summary.completion_guard_mode) || 'balanced');

        const statusText = enabled ? '已开启' : '未开启';
        const statusCls = enabled ? 'sc-sae-badge--emerald' : 'sc-sae-badge--slate';
        const modeText = dryRun ? '演练模式' : ('守卫:' + (GUARD_MODE_LABELS[guardMode] || guardMode) + ' · 识别:' + (RECOG_MODE_LABELS[recogMode] || recogMode));
        const modeCls = dryRun ? 'sc-sae-badge--amber' : 'sc-sae-badge--indigo';

        setPill(byId('sc-sae-status-pill'), statusText, statusCls);
        setPill(byId('sc-sae-mode-pill'), modeText, modeCls);
        setPill(byId('sc-sae-modal-status-pill'), statusText, statusCls);
        setPill(byId('sc-sae-modal-mode-pill'), modeText, modeCls);
    }

    function syncLifecycleStats(counts) {
        const c = counts && typeof counts === 'object' ? counts : {};
        setText('sc-sae-cnt-pending', c.pending_judge || 0);
        setText('sc-sae-cnt-download', c.download_pending || 0);
        setText('sc-sae-cnt-guard', c.guard_veto || 0);
        setText('sc-sae-cnt-managed', c.managed_paused || 0);
        setText('sc-sae-cnt-external', c.external_paused || 0);
        setText('sc-sae-kpi-pending', c.pending_judge || 0);
        setText('sc-sae-kpi-download', c.download_pending || 0);
        setText('sc-sae-kpi-guard', c.guard_veto || 0);
        setText('sc-sae-kpi-managed', c.managed_paused || 0);
        setText('sc-sae-kpi-external', c.external_paused || 0);
    }

    function renderSummary(summary) {
        state.summary = summary || null;
        syncStatusPills(summary);
        syncLifecycleStats(summary && summary.lifecycle_counts ? summary.lifecycle_counts : {});
        const recog = summary && summary.recognition_24h && typeof summary.recognition_24h === 'object'
            ? summary.recognition_24h
            : {};
        const blocked24h = Number(recog.block || 0) + Number(recog.hard_block || 0);
        setText('sc-sae-cnt-audit24h', blocked24h);
        setText('sc-sae-kpi-meta', String((summary && summary.policies_count) || 0) + ' / ' + String((summary && summary.active_snapshots) || 0));
        const lastRun = summary && summary.last_run ? summary.last_run : null;
        const lastRunText = lastRun
            ? (formatTime(lastRun.started_at) + ' · ' + (lastRun.domain_scope || 'all') + (lastRun.dry_run ? ' [演练]' : '') + ' · 扫描 ' + (lastRun.scanned_count || 0) + ' 条')
            : '暂无运行记录';
        setText('sc-sae-last-run-text', lastRunText);
    }

    function syncFilterUI(filterKey) {
        state.filterKey = String(filterKey || '').trim();
        queryAll('[data-sc-sae-filter]').forEach(btn => {
            const k = btn.getAttribute('data-sc-sae-filter') || '';
            const active = Boolean(state.filterKey && k === state.filterKey);
            btn.classList.toggle('is-active', active);
            btn.setAttribute('aria-pressed', active ? 'true' : 'false');
        });
        const clearBtn = byId('sc-sae-filter-clear');
        if (clearBtn) {
            clearBtn.classList.toggle('hidden', !state.filterKey);
        }
    }

    async function loadSummary() {
        try {
            const res = await apiFetch('/summary');
            const data = res.data || res;
            renderSummary(data);
            return data;
        } catch (err) {
            notify('error', '加载订阅助手概览失败', err.message);
            return null;
        }
    }

    function populateConfigForm(cfg) {
        const c = cfg && typeof cfg === 'object' ? cfg : {};
        state.config = c;
        setChecked('sc-sae-f-enabled', c.enabled);
        setChecked('sc-sae-f-dryrun', c.dry_run !== false);
        setChecked('sc-sae-f-notify-enabled', c.notify_enabled !== false);
        setVal('sc-sae-f-interval-minutes', c.interval_minutes || 30);

        setVal('sc-sae-f-auto-tv-pending-days', c.auto_tv_pending_days != null ? c.auto_tv_pending_days : 7);
        setVal('sc-sae-f-auto-tv-pending-episodes', c.auto_tv_pending_episodes != null ? c.auto_tv_pending_episodes : 3);
        setChecked('sc-sae-f-pending-undated-season', c.pending_undated_season !== false);
        setChecked('sc-sae-f-pending-consume-volatility', c.pending_consume_volatility !== false);

        const pauseSources = new Set(Array.isArray(c.auto_pause_source_tags) ? c.auto_pause_source_tags : []);
        queryAll('[data-sc-sae-pause-source]').forEach(cb => {
            const k = cb.getAttribute('data-sc-sae-pause-source') || '';
            cb.checked = pauseSources.has(k);
        });
        setVal('sc-sae-f-auto-pause-requesters', joinTokens(c.auto_pause_requesters));
        setVal('sc-sae-f-pre-air-movie-days', c.pre_air_movie_days != null ? c.pre_air_movie_days : 7);
        setVal('sc-sae-f-pre-air-tv-days', c.pre_air_tv_days != null ? c.pre_air_tv_days : 14);
        setVal('sc-sae-f-airing-gap-days', c.airing_gap_days != null ? c.airing_gap_days : 30);
        setVal('sc-sae-f-no-download-tv-days', c.no_download_tv_days != null ? c.no_download_tv_days : 180);
        setVal('sc-sae-f-no-download-movie-days', c.no_download_movie_days != null ? c.no_download_movie_days : 365);
        setVal('sc-sae-f-no-download-action', c.no_download_action || 'pause');

        setVal('sc-sae-f-paused-probe-after-days', c.paused_probe_after_days != null ? c.paused_probe_after_days : 30);
        setVal('sc-sae-f-paused-probe-interval-hours', c.paused_probe_interval_hours != null ? c.paused_probe_interval_hours : 144);
        const probeReasons = new Set(Array.isArray(c.paused_probe_reasons) ? c.paused_probe_reasons : ['no_download', 'airing_gap']);
        queryAll('[data-sc-sae-probe-reason]').forEach(cb => {
            const k = cb.getAttribute('data-sc-sae-probe-reason') || '';
            cb.checked = k !== 'external' && probeReasons.has(k);
        });

        setVal('sc-sae-f-completion-guard-mode', c.completion_guard_mode || 'balanced');
        setVal('sc-sae-f-volatility-window-days', c.volatility_window_days != null ? c.volatility_window_days : 3);
        setVal('sc-sae-f-cadence-multiplier', c.cadence_multiplier != null ? c.cadence_multiplier : 2.5);
        setVal('sc-sae-f-cadence-min-window-days', c.cadence_min_window_days != null ? c.cadence_min_window_days : 7);
        setVal('sc-sae-f-cadence-min-episodes', c.cadence_min_episodes != null ? c.cadence_min_episodes : 3);
        setVal('sc-sae-f-season-cooldown-days', c.season_cooldown_days != null ? c.season_cooldown_days : 14);
        setVal('sc-sae-f-guard-timeout-days', c.guard_timeout_days != null ? c.guard_timeout_days : 7);
        setVal('sc-sae-f-snapshot-retention-days', c.snapshot_retention_days != null ? c.snapshot_retention_days : 180);
        setVal('sc-sae-f-postcheck-interval-hours', c.postcheck_interval_hours != null ? c.postcheck_interval_hours : 12);

        setVal('sc-sae-f-wash-expire-movie-days', c.wash_expire_movie_days != null ? c.wash_expire_movie_days : 14);
        setVal('sc-sae-f-wash-expire-tv-days', c.wash_expire_tv_days != null ? c.wash_expire_tv_days : 7);
        setChecked('sc-sae-f-wash-backfill-episodes', c.wash_backfill_episodes !== false);
        setChecked('sc-sae-f-wash-episode-to-season', c.wash_episode_to_season !== false);

        setChecked('sc-sae-f-download-monitor-dryrun', c.download_monitor_dry_run !== false);
        setChecked('sc-sae-f-detect-manual-delete', c.detect_manual_delete !== false);
        setChecked('sc-sae-f-delete-files-on-cleanup', c.delete_files_on_cleanup !== false);
        setVal('sc-sae-f-download-check-interval-minutes', c.download_check_interval_minutes != null ? c.download_check_interval_minutes : 30);
        setVal('sc-sae-f-stalled-window-minutes', c.stalled_window_minutes != null ? c.stalled_window_minutes : 720);
        setVal('sc-sae-f-stalled-progress-threshold', c.stalled_progress_threshold != null ? c.stalled_progress_threshold : 10);
        setVal('sc-sae-f-queue-grace-multiplier', c.queue_grace_multiplier != null ? c.queue_grace_multiplier : 2);
        setVal('sc-sae-f-stalled-retry-limit', c.stalled_retry_limit != null ? c.stalled_retry_limit : 3);
        setVal('sc-sae-f-fingerprint-retention-hours', c.fingerprint_retention_hours != null ? c.fingerprint_retention_hours : 24);
        setVal('sc-sae-f-excluded-tags', joinTokens(c.excluded_tags));
        setVal('sc-sae-f-fatal-tracker-patterns', joinTokens(c.fatal_tracker_patterns));

        setVal('sc-sae-f-recognition-mode', c.recognition_mode || 'audit');
        setVal('sc-sae-f-recognition-audit-retention-days', c.recognition_audit_retention_days != null ? c.recognition_audit_retention_days : 30);
        setVal('sc-sae-f-recognition-notify-cooldown-minutes', c.recognition_notify_cooldown_minutes != null ? c.recognition_notify_cooldown_minutes : 15);
        setChecked('sc-sae-f-recognition-check-media-type', c.recognition_check_media_type !== false);
        setChecked('sc-sae-f-recognition-check-format', c.recognition_check_format !== false);
        setChecked('sc-sae-f-recognition-check-tmdb', c.recognition_check_tmdb !== false);
        setChecked('sc-sae-f-recognition-check-season-episode', c.recognition_check_season_episode !== false);
        setVal('sc-sae-f-recognition-allow-keywords', joinTokens(c.recognition_allow_keywords));
        setVal('sc-sae-f-recognition-block-keywords', joinTokens(c.recognition_block_keywords));
        setVal('sc-sae-f-recognition-hard-block-keywords', joinTokens(c.recognition_hard_block_keywords));
    }

    function collectConfigForm() {
        const autoPauseSourceTags = [];
        queryAll('[data-sc-sae-pause-source]').forEach(cb => {
            const k = cb.getAttribute('data-sc-sae-pause-source') || '';
            if (cb.checked && PAUSE_SOURCES.includes(k)) autoPauseSourceTags.push(k);
        });
        const pausedProbeReasons = [];
        queryAll('[data-sc-sae-probe-reason]').forEach(cb => {
            const k = cb.getAttribute('data-sc-sae-probe-reason') || '';
            if (cb.checked && PROBE_REASONS.includes(k)) pausedProbeReasons.push(k);
        });
        const fatalRaw = byId('sc-sae-f-fatal-tracker-patterns') ? byId('sc-sae-f-fatal-tracker-patterns').value : '';
        const fatalPatterns = String(fatalRaw || '').split('\n').map(s => s.trim()).filter(Boolean);

        return {
            enabled: getChecked('sc-sae-f-enabled'),
            dry_run: getChecked('sc-sae-f-dryrun'),
            notify_enabled: getChecked('sc-sae-f-notify-enabled'),
            interval_minutes: numVal('sc-sae-f-interval-minutes', 30, false),

            auto_tv_pending_days: numVal('sc-sae-f-auto-tv-pending-days', 7, false),
            auto_tv_pending_episodes: numVal('sc-sae-f-auto-tv-pending-episodes', 3, false),
            pending_undated_season: getChecked('sc-sae-f-pending-undated-season'),
            pending_consume_volatility: getChecked('sc-sae-f-pending-consume-volatility'),

            auto_pause_source_tags: autoPauseSourceTags,
            auto_pause_requesters: splitTokens(byId('sc-sae-f-auto-pause-requesters') ? byId('sc-sae-f-auto-pause-requesters').value : ''),
            pre_air_movie_days: numVal('sc-sae-f-pre-air-movie-days', 7, false),
            pre_air_tv_days: numVal('sc-sae-f-pre-air-tv-days', 14, false),
            airing_gap_days: numVal('sc-sae-f-airing-gap-days', 30, false),
            no_download_tv_days: numVal('sc-sae-f-no-download-tv-days', 180, false),
            no_download_movie_days: numVal('sc-sae-f-no-download-movie-days', 365, false),
            no_download_action: (byId('sc-sae-f-no-download-action') && byId('sc-sae-f-no-download-action').value) || 'pause',

            paused_probe_after_days: numVal('sc-sae-f-paused-probe-after-days', 30, false),
            paused_probe_interval_hours: numVal('sc-sae-f-paused-probe-interval-hours', 144, false),
            paused_probe_reasons: pausedProbeReasons,

            completion_guard_mode: (byId('sc-sae-f-completion-guard-mode') && byId('sc-sae-f-completion-guard-mode').value) || 'balanced',
            volatility_window_days: numVal('sc-sae-f-volatility-window-days', 3, false),
            cadence_multiplier: numVal('sc-sae-f-cadence-multiplier', 2.5, true),
            cadence_min_window_days: numVal('sc-sae-f-cadence-min-window-days', 7, false),
            cadence_min_episodes: numVal('sc-sae-f-cadence-min-episodes', 3, false),
            season_cooldown_days: numVal('sc-sae-f-season-cooldown-days', 14, false),
            guard_timeout_days: numVal('sc-sae-f-guard-timeout-days', 7, false),
            snapshot_retention_days: numVal('sc-sae-f-snapshot-retention-days', 180, false),
            postcheck_interval_hours: numVal('sc-sae-f-postcheck-interval-hours', 12, false),

            wash_expire_movie_days: numVal('sc-sae-f-wash-expire-movie-days', 14, false),
            wash_expire_tv_days: numVal('sc-sae-f-wash-expire-tv-days', 7, false),
            wash_backfill_episodes: getChecked('sc-sae-f-wash-backfill-episodes'),
            wash_episode_to_season: getChecked('sc-sae-f-wash-episode-to-season'),

            download_monitor_dry_run: getChecked('sc-sae-f-download-monitor-dryrun'),
            detect_manual_delete: getChecked('sc-sae-f-detect-manual-delete'),
            delete_files_on_cleanup: getChecked('sc-sae-f-delete-files-on-cleanup'),
            download_check_interval_minutes: numVal('sc-sae-f-download-check-interval-minutes', 30, false),
            stalled_window_minutes: numVal('sc-sae-f-stalled-window-minutes', 720, false),
            stalled_progress_threshold: numVal('sc-sae-f-stalled-progress-threshold', 10, true),
            queue_grace_multiplier: numVal('sc-sae-f-queue-grace-multiplier', 2, true),
            stalled_retry_limit: numVal('sc-sae-f-stalled-retry-limit', 3, false),
            fingerprint_retention_hours: numVal('sc-sae-f-fingerprint-retention-hours', 24, false),
            excluded_tags: splitTokens(byId('sc-sae-f-excluded-tags') ? byId('sc-sae-f-excluded-tags').value : ''),
            fatal_tracker_patterns: fatalPatterns,

            recognition_mode: (byId('sc-sae-f-recognition-mode') && byId('sc-sae-f-recognition-mode').value) || 'audit',
            recognition_audit_retention_days: numVal('sc-sae-f-recognition-audit-retention-days', 30, false),
            recognition_notify_cooldown_minutes: numVal('sc-sae-f-recognition-notify-cooldown-minutes', 15, false),
            recognition_check_media_type: getChecked('sc-sae-f-recognition-check-media-type'),
            recognition_check_format: getChecked('sc-sae-f-recognition-check-format'),
            recognition_check_tmdb: getChecked('sc-sae-f-recognition-check-tmdb'),
            recognition_check_season_episode: getChecked('sc-sae-f-recognition-check-season-episode'),
            recognition_allow_keywords: splitTokens(byId('sc-sae-f-recognition-allow-keywords') ? byId('sc-sae-f-recognition-allow-keywords').value : ''),
            recognition_block_keywords: splitTokens(byId('sc-sae-f-recognition-block-keywords') ? byId('sc-sae-f-recognition-block-keywords').value : ''),
            recognition_hard_block_keywords: splitTokens(byId('sc-sae-f-recognition-hard-block-keywords') ? byId('sc-sae-f-recognition-hard-block-keywords').value : ''),
        };
    }

    async function loadConfig() {
        try {
            const res = await apiFetch('/config');
            populateConfigForm(res.data || {});
            return res.data || {};
        } catch (err) {
            notify('error', '加载订阅助手配置失败', err.message);
            return null;
        }
    }

    async function saveConfig() {
        if (state.busySave) return false;
        state.busySave = true;
        const btn = byId('sc-sae-save-config-btn');
        if (btn) btn.disabled = true;
        try {
            const payload = collectConfigForm();
            const res = await apiFetch('/config', { method: 'PUT', body: payload });
            populateConfigForm(res.data || payload);
            notify('success', '订阅助手配置已保存', '');
            await loadSummary();
            return true;
        } catch (err) {
            notify('error', '保存配置失败', err.message);
            return false;
        } finally {
            state.busySave = false;
            if (btn) btn.disabled = false;
        }
    }

    function showRunBanner(text, toneClass) {
        const box = byId('sc-sae-run-banner');
        if (!box) return;
        box.textContent = text;
        box.className = 'sc-sae-banner ' + (toneClass || 'sc-sae-banner--info');
    }

    async function runAssistant(opts) {
        if (state.busyRun) return null;
        const req = Object.assign({
            scope: 'all',
            dry_run: true,
        }, opts || {});
        state.busyRun = true;
        const quickBtn = byId('sc-sae-run-quick-btn');
        const scopeBtn = byId('sc-sae-run-scope-btn');
        const footBtn = byId('sc-sae-modal-run-btn');
        if (quickBtn) quickBtn.disabled = true;
        if (scopeBtn) scopeBtn.disabled = true;
        if (footBtn) footBtn.disabled = true;
        try {
            const res = await apiFetch('/run', { method: 'POST', body: req });
            const d = res.data || {};
            const run = d.run || {};
            const msg = '巡检完成 [' + (run.domain_scope || req.scope) + (run.dry_run ? ' · 演练' : ' · 实干') + ']：扫描 '
                + (run.scanned_count || 0) + '，待定 ' + (run.pending_count || 0)
                + '，暂停 ' + (run.paused_count || 0) + '，唤醒 ' + (run.resumed_count || 0)
                + '，守卫拦截 ' + (run.guard_vetoed_count || 0) + '，复活 ' + (run.reopened_count || 0)
                + '，洗版到期 ' + (run.wash_expired_count || 0) + '，坏种清理 ' + (run.torrents_cleaned_count || 0);
            showRunBanner(msg, 'sc-sae-banner--success');
            notify('success', '订阅助手巡检完成', msg);
            await loadSummary();
            if (global.SubscriptionCenter && typeof global.SubscriptionCenter.loadContents === 'function') {
                await global.SubscriptionCenter.loadContents();
            }
            if (state.activeNav === 'ops' && state.activeOpsTab === 'runs') {
                await loadRuns();
            }
            return d;
        } catch (err) {
            showRunBanner('巡检失败：' + err.message, 'sc-sae-banner--error');
            notify('error', '巡检失败', err.message);
            return null;
        } finally {
            state.busyRun = false;
            if (quickBtn) quickBtn.disabled = false;
            if (scopeBtn) scopeBtn.disabled = false;
            if (footBtn) footBtn.disabled = false;
        }
    }

    function syncPolicyDomainsVisibility() {
        const wrap = byId('sc-sae-p-domains-wrap');
        if (!wrap) return;
        const excludeAll = getChecked('sc-sae-p-exclude-all');
        wrap.classList.toggle('hidden', excludeAll);
    }

    function resetPolicyForm() {
        state.editingPolicyId = 0;
        setText('sc-sae-policy-form-title', '新建例外策略');
        setVal('sc-sae-p-id', '');
        setVal('sc-sae-p-name', '');
        setVal('sc-sae-p-priority', 100);
        setChecked('sc-sae-p-enabled', true);
        setChecked('sc-sae-p-exclude-all', true);
        setVal('sc-sae-p-tmdb-id', 0);
        setVal('sc-sae-p-media-type', 'all');
        setVal('sc-sae-p-season', -1);
        setVal('sc-sae-p-source-tag', '');
        setVal('sc-sae-p-requester', '');
        setVal('sc-sae-p-title-pattern', '');
        setVal('sc-sae-p-note', '');
        queryAll('[data-sc-sae-policy-domain]').forEach(cb => { cb.checked = false; });
        syncPolicyDomainsVisibility();
    }

    function editPolicy(policy) {
        if (!policy) return resetPolicyForm();
        state.editingPolicyId = Number(policy.id || 0);
        setText('sc-sae-policy-form-title', '编辑例外策略 #' + state.editingPolicyId);
        setVal('sc-sae-p-id', state.editingPolicyId);
        setVal('sc-sae-p-name', policy.name || '');
        setVal('sc-sae-p-priority', policy.priority != null ? policy.priority : 100);
        setChecked('sc-sae-p-enabled', policy.enabled !== false);
        setChecked('sc-sae-p-exclude-all', policy.exclude_all !== false);
        setVal('sc-sae-p-tmdb-id', policy.match_tmdb_id || 0);
        setVal('sc-sae-p-media-type', policy.match_media_type || 'all');
        setVal('sc-sae-p-season', policy.match_season != null ? policy.match_season : -1);
        setVal('sc-sae-p-source-tag', policy.match_source_tag || '');
        setVal('sc-sae-p-requester', policy.match_requester_name || '');
        setVal('sc-sae-p-title-pattern', policy.match_title_pattern || '');
        setVal('sc-sae-p-note', policy.note || '');
        const domains = new Set(Array.isArray(policy.excluded_domains) ? policy.excluded_domains : []);
        queryAll('[data-sc-sae-policy-domain]').forEach(cb => {
            const k = cb.getAttribute('data-sc-sae-policy-domain') || '';
            cb.checked = domains.has(k);
        });
        syncPolicyDomainsVisibility();
    }

    // Build stable-identity policy payload (never emits subscription_id or id_only).
    function collectPolicyForm() {
        const excludedDomains = [];
        queryAll('[data-sc-sae-policy-domain]').forEach(cb => {
            const k = cb.getAttribute('data-sc-sae-policy-domain') || '';
            if (cb.checked && POLICY_DOMAINS.includes(k)) excludedDomains.push(k);
        });
        const name = (byId('sc-sae-p-name') ? byId('sc-sae-p-name').value : '').trim();
        const matchTMDBID = numVal('sc-sae-p-tmdb-id', 0, false);
        const matchMediaType = (byId('sc-sae-p-media-type') && byId('sc-sae-p-media-type').value) || 'all';
        const matchSeason = numVal('sc-sae-p-season', -1, false);
        const matchSourceTag = (byId('sc-sae-p-source-tag') ? byId('sc-sae-p-source-tag').value : '').trim();
        const matchRequesterName = (byId('sc-sae-p-requester') ? byId('sc-sae-p-requester').value : '').trim();
        const matchTitlePattern = (byId('sc-sae-p-title-pattern') ? byId('sc-sae-p-title-pattern').value : '').trim();
        const excludeAll = getChecked('sc-sae-p-exclude-all');
        const note = (byId('sc-sae-p-note') ? byId('sc-sae-p-note').value : '').trim();

        return {
            name,
            enabled: getChecked('sc-sae-p-enabled'),
            priority: numVal('sc-sae-p-priority', 100, false),
            match_tmdb_id: Math.max(0, matchTMDBID),
            match_media_type: matchMediaType,
            match_season: matchSeason,
            match_source_tag: matchSourceTag,
            match_requester_name: matchRequesterName,
            match_title_pattern: matchTitlePattern,
            exclude_all: excludeAll,
            excluded_domains: excludeAll ? [] : excludedDomains,
            note,
        };
    }

    function describePolicyMatch(p) {
        const parts = [];
        if (p.match_tmdb_id > 0) parts.push('TMDB:' + p.match_tmdb_id);
        if (p.match_media_type && p.match_media_type !== 'all') parts.push('类型:' + p.match_media_type);
        if (p.match_season != null && p.match_season >= 0) parts.push('S' + String(p.match_season).padStart(2, '0'));
        if (p.match_source_tag) parts.push('来源:' + p.match_source_tag);
        if (p.match_requester_name) parts.push('求片人:' + p.match_requester_name);
        if (p.match_title_pattern) parts.push('标题:' + p.match_title_pattern);
        return parts.length ? parts.join(' · ') : '全局条件';
    }

    function renderPolicies() {
        const tbody = byId('sc-sae-policies-tbody');
        if (!tbody) return;
        if (!state.policies.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">暂无例外策略</td></tr>';
            return;
        }
        tbody.innerHTML = state.policies.map(p => {
            const scopeText = p.exclude_all
                ? '<span class="sc-sae-badge sc-sae-badge--exempt">全部域豁免</span>'
                : (Array.isArray(p.excluded_domains) && p.excluded_domains.length
                    ? p.excluded_domains.map(d => '<span class="sc-sae-badge sc-sae-badge--indigo">' + escapeHTML(DOMAIN_LABELS[d] || d) + '</span>').join(' ')
                    : '<span class="sc-muted">未选择域</span>');
            const statusChip = p.enabled
                ? '<span class="sc-sae-badge sc-sae-badge--emerald">启用</span>'
                : '<span class="sc-sae-badge sc-sae-badge--slate">停用</span>';
            return '<tr>'
                + '<td><div class="font-bold text-xs">' + escapeHTML(p.name) + '</div><div class="text-[11px] sc-muted">优先级 ' + escapeHTML(p.priority) + '</div></td>'
                + '<td class="text-xs">' + escapeHTML(describePolicyMatch(p)) + '</td>'
                + '<td><div class="flex flex-wrap gap-1">' + scopeText + '</div></td>'
                + '<td>' + statusChip + '</td>'
                + '<td class="text-right"><div class="inline-flex gap-1.5">'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-sae-policy-edit="' + escapeHTML(p.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-sae-policy-delete="' + escapeHTML(p.id) + '">删除</button>'
                + '</div></td></tr>';
        }).join('');
    }

    async function loadPolicies() {
        try {
            const res = await apiFetch('/policies');
            state.policies = Array.isArray(res.items) ? res.items : (Array.isArray(res.data) ? res.data : []);
            renderPolicies();
            return state.policies;
        } catch (err) {
            notify('error', '加载例外策略失败', err.message);
            return [];
        }
    }

    async function savePolicy() {
        const payload = collectPolicyForm();
        if (!payload.name) {
            notify('warning', '请填写策略名称', '');
            return false;
        }
        const hasIdentity = payload.match_tmdb_id > 0
            || (payload.match_media_type && payload.match_media_type !== 'all')
            || payload.match_season >= 0
            || Boolean(payload.match_source_tag)
            || Boolean(payload.match_requester_name)
            || Boolean(payload.match_title_pattern);
        if (!hasIdentity) {
            notify('warning', '请至少填写一项稳定匹配条件', '支持 TMDB ID、媒体类型、季号、来源标签、求片人或标题正则');
            return false;
        }
        try {
            if (state.editingPolicyId > 0) {
                await apiFetch('/policies/' + state.editingPolicyId, { method: 'PUT', body: payload });
                notify('success', '例外策略已更新', payload.name);
            } else {
                await apiFetch('/policies', { method: 'POST', body: payload });
                notify('success', '例外策略已创建', payload.name);
            }
            resetPolicyForm();
            await Promise.all([loadPolicies(), loadSummary()]);
            return true;
        } catch (err) {
            notify('error', '保存例外策略失败', err.message);
            return false;
        }
    }

    async function deletePolicy(id) {
        const policy = state.policies.find(p => Number(p.id) === Number(id));
        const ok = await confirmAction({
            type: 'danger',
            title: '删除例外策略',
            message: '确认删除例外策略「' + (policy ? policy.name : id) + '」吗？',
            confirmText: '确认删除',
        });
        if (!ok) return false;
        try {
            await apiFetch('/policies/' + id, { method: 'DELETE' });
            if (Number(state.editingPolicyId) === Number(id)) resetPolicyForm();
            notify('success', '例外策略已删除', '');
            await Promise.all([loadPolicies(), loadSummary()]);
            return true;
        } catch (err) {
            notify('error', '删除例外策略失败', err.message);
            return false;
        }
    }

    async function previewPolicy() {
        const payload = collectPolicyForm();
        const box = byId('sc-sae-policy-preview-box');
        const meta = byId('sc-sae-policy-preview-meta');
        const tbody = byId('sc-sae-policy-preview-tbody');
        try {
            const res = await apiFetch('/policies/preview', { method: 'POST', body: { policy: payload } });
            const d = res.data || {};
            const items = Array.isArray(d.items) ? d.items : [];
            const total = Number(d.matched_total != null ? d.matched_total : items.length);
            if (box) box.classList.remove('hidden');
            if (meta) meta.textContent = '实时预览命中 ' + total + ' 条订阅';
            if (tbody) {
                if (!items.length) {
                    tbody.innerHTML = '<tr><td colspan="4" class="text-center py-4 sc-muted">当前条件未命中任何订阅</td></tr>';
                } else {
                    tbody.innerHTML = items.map(it => {
                        const idText = 'TMDB:' + (it.tmdb_id || 0) + ' · ' + (it.media_type || '-') + (it.season > 0 ? ' · S' + String(it.season).padStart(2, '0') : '');
                        const exemptText = it.exclude_all
                            ? '全部域豁免'
                            : (Array.isArray(it.excluded_domains) && it.excluded_domains.length
                                ? it.excluded_domains.map(k => DOMAIN_LABELS[k] || k).join(' / ')
                                : '无');
                        return '<tr>'
                            + '<td class="font-bold text-xs">' + escapeHTML(it.title || '-') + '</td>'
                            + '<td class="text-xs font-mono">' + escapeHTML(idText) + '</td>'
                            + '<td class="text-xs">' + escapeHTML((it.source_tag || '-') + (it.requester_name ? ' / ' + it.requester_name : '')) + '</td>'
                            + '<td class="text-xs">' + escapeHTML(exemptText) + '</td></tr>';
                    }).join('');
                }
            }
            return d;
        } catch (err) {
            notify('error', '策略预览失败', err.message);
            return null;
        }
    }

    async function loadAudits() {
        const params = new URLSearchParams();
        params.set('page', String(state.auditsPage));
        params.set('page_size', String(state.auditsPageSize));
        const decision = byId('sc-sae-audit-decision') ? byId('sc-sae-audit-decision').value : '';
        const channel = byId('sc-sae-audit-channel') ? byId('sc-sae-audit-channel').value : '';
        const q = byId('sc-sae-audit-q') ? byId('sc-sae-audit-q').value.trim() : '';
        if (decision) params.set('decision', decision);
        if (channel) params.set('channel', channel);
        if (q) params.set('q', q);

        try {
            const res = await apiFetch('/audits?' + params.toString());
            const items = Array.isArray(res.items) ? res.items : [];
            state.auditsTotal = Number(res.total || 0);
            const tbody = byId('sc-sae-audits-tbody');
            if (tbody) {
                if (!items.length) {
                    tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">暂无识别审计记录</td></tr>';
                } else {
                    tbody.innerHTML = items.map(a => {
                        const cls = DECISION_BADGE_CLASS[a.decision] || 'sc-sae-badge--slate';
                        return '<tr>'
                            + '<td class="text-[11px] font-mono">' + escapeHTML(formatTime(a.created_at)) + '</td>'
                            + '<td class="text-xs">' + escapeHTML((a.channel || '-') + ' / ' + (a.provider || '-')) + '</td>'
                            + '<td><span class="sc-sae-badge ' + cls + '">' + escapeHTML(a.decision || '-') + '</span></td>'
                            + '<td class="text-xs">' + escapeHTML(a.candidate_title || '-') + '</td>'
                            + '<td class="text-xs"><div class="font-bold">' + escapeHTML(a.reason_code || '-') + '</div><div class="sc-muted">' + escapeHTML(a.reason_detail || a.matched_rule || '') + '</div></td></tr>';
                    }).join('');
                }
            }
            const totalPages = Math.max(1, Math.ceil(state.auditsTotal / state.auditsPageSize));
            setText('sc-sae-audits-page-info', '共 ' + state.auditsTotal + ' 条 · 第 ' + state.auditsPage + ' / ' + totalPages + ' 页');
            const prev = byId('sc-sae-audits-prev');
            const next = byId('sc-sae-audits-next');
            if (prev) prev.disabled = state.auditsPage <= 1;
            if (next) next.disabled = state.auditsPage * state.auditsPageSize >= state.auditsTotal;
            return items;
        } catch (err) {
            notify('error', '加载识别审计失败', err.message);
            return [];
        }
    }

    async function loadFingerprints() {
        try {
            const res = await apiFetch('/fingerprints?active_only=1');
            const items = Array.isArray(res.items) ? res.items : [];
            const tbody = byId('sc-sae-fingerprints-tbody');
            if (tbody) {
                if (!items.length) {
                    tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">暂无删种指纹</td></tr>';
                } else {
                    tbody.innerHTML = items.map(fp => {
                        const hash = fp.info_hash || fp.torrent_guid || fp.title_fingerprint || '-';
                        return '<tr>'
                            + '<td class="text-xs font-mono">#' + escapeHTML(fp.subscription_id) + '</td>'
                            + '<td class="text-xs font-mono">' + escapeHTML(hash) + '</td>'
                            + '<td class="text-xs">' + escapeHTML(fp.reason || '-') + '</td>'
                            + '<td class="text-[11px] font-mono">' + escapeHTML(formatTime(fp.expires_at)) + '</td>'
                            + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-sae-fp-delete="' + escapeHTML(fp.id) + '">移除</button></td></tr>';
                    }).join('');
                }
            }
            return items;
        } catch (err) {
            notify('error', '加载删种指纹失败', err.message);
            return [];
        }
    }

    async function deleteFingerprint(id) {
        const ok = await confirmAction({
            type: 'warning',
            title: '移除删种指纹',
            message: '确认移除指纹 #' + id + ' 吗？移除后该资源可能在下次检索时重新命中。',
            confirmText: '确认移除',
        });
        if (!ok) return false;
        try {
            await apiFetch('/fingerprints/' + id, { method: 'DELETE' });
            notify('success', '删种指纹已移除', '');
            await Promise.all([loadFingerprints(), loadSummary()]);
            return true;
        } catch (err) {
            notify('error', '移除指纹失败', err.message);
            return false;
        }
    }

    async function loadSnapshots() {
        try {
            const res = await apiFetch('/snapshots?active_only=1');
            const items = Array.isArray(res.items) ? res.items : [];
            const tbody = byId('sc-sae-snapshots-tbody');
            if (tbody) {
                if (!items.length) {
                    tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">暂无完结快照</td></tr>';
                } else {
                    tbody.innerHTML = items.map(sn => {
                        const identity = '#' + sn.subscription_id + ' · TMDB:' + sn.tmdb_id + (sn.season > 0 ? ' S' + String(sn.season).padStart(2, '0') : '');
                        return '<tr>'
                            + '<td class="text-xs font-mono">' + escapeHTML(identity) + '</td>'
                            + '<td class="text-xs">' + escapeHTML((sn.snapshot_aired_episodes || 0) + ' / ' + (sn.snapshot_total_episodes || 0)) + '</td>'
                            + '<td class="text-xs">' + escapeHTML(sn.tmdb_status || '-') + '</td>'
                            + '<td class="text-xs">' + escapeHTML(sn.reopened_count || 0) + '</td>'
                            + '<td class="text-[11px] font-mono">复核:' + escapeHTML(formatTime(sn.next_recheck_at)) + ' / 过期:' + escapeHTML(formatTime(sn.expires_at)) + '</td></tr>';
                    }).join('');
                }
            }
            return items;
        } catch (err) {
            notify('error', '加载完结快照失败', err.message);
            return [];
        }
    }

    async function loadRuns() {
        const params = new URLSearchParams();
        params.set('page', String(state.runsPage));
        params.set('page_size', String(state.runsPageSize));
        try {
            const res = await apiFetch('/runs?' + params.toString());
            const items = Array.isArray(res.items) ? res.items : [];
            state.runsTotal = Number(res.total || 0);
            const tbody = byId('sc-sae-runs-tbody');
            if (tbody) {
                if (!items.length) {
                    tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">暂无运行记录</td></tr>';
                } else {
                    tbody.innerHTML = items.map(run => {
                        const modeBadge = run.dry_run
                            ? '<span class="sc-sae-badge sc-sae-badge--amber">演练</span>'
                            : '<span class="sc-sae-badge sc-sae-badge--emerald">实干</span>';
                        const stats = '扫:' + (run.scanned_count || 0)
                            + ' 待:' + (run.pending_count || 0)
                            + ' 停:' + (run.paused_count || 0)
                            + ' 醒:' + (run.resumed_count || 0)
                            + ' 守:' + (run.guard_vetoed_count || 0)
                            + ' 复:' + (run.reopened_count || 0)
                            + ' 洗:' + (run.wash_expired_count || 0)
                            + ' 清:' + (run.torrents_cleaned_count || 0);
                        return '<tr>'
                            + '<td class="text-[11px] font-mono">' + escapeHTML(formatTime(run.started_at)) + '</td>'
                            + '<td class="text-xs">' + escapeHTML((run.trigger_mode || '-') + ' / ' + (run.domain_scope || 'all')) + '</td>'
                            + '<td><div class="flex flex-wrap gap-1">' + modeBadge + '<span class="sc-sae-badge sc-sae-badge--slate">' + escapeHTML(run.status || '-') + '</span></div></td>'
                            + '<td class="text-xs font-mono">' + escapeHTML(stats) + '</td></tr>';
                    }).join('');
                }
            }
            const totalPages = Math.max(1, Math.ceil(state.runsTotal / state.runsPageSize));
            setText('sc-sae-runs-page-info', '共 ' + state.runsTotal + ' 条 · 第 ' + state.runsPage + ' / ' + totalPages + ' 页');
            const prev = byId('sc-sae-runs-prev');
            const next = byId('sc-sae-runs-next');
            if (prev) prev.disabled = state.runsPage <= 1;
            if (next) next.disabled = state.runsPage * state.runsPageSize >= state.runsTotal;
            return items;
        } catch (err) {
            notify('error', '加载运行记录失败', err.message);
            return [];
        }
    }

    async function resetGlobalScope(scope) {
        const meta = RESET_SCOPE_META[scope];
        if (!meta) return false;
        const ok = await confirmAction({
            type: 'danger',
            title: meta.title,
            message: meta.message,
            confirmText: meta.confirmText,
        });
        if (!ok) return false;
        try {
            const res = await apiFetch('/reset', { method: 'POST', body: { scope } });
            const affected = res.data && res.data.affected != null ? res.data.affected : 0;
            notify('success', meta.title + '成功', '共影响 ' + affected + ' 条记录');
            await loadSummary();
            if (state.activeNav === 'ops') {
                await switchOpsTab(state.activeOpsTab);
            }
            if (global.SubscriptionCenter && typeof global.SubscriptionCenter.loadContents === 'function') {
                await global.SubscriptionCenter.loadContents();
            }
            return true;
        } catch (err) {
            notify('error', meta.title + '失败', err.message);
            return false;
        }
    }

    async function resetSubscriptionState(subscriptionId) {
        const id = Number(subscriptionId || 0);
        if (!id) return false;
        const ok = await confirmAction({
            type: 'warning',
            title: '重置单条订阅助手状态',
            message: '确认重置订阅 #' + id + ' 的待定标记、托管暂停锁、删种指纹与完结快照吗？',
            confirmText: '确认重置',
        });
        if (!ok) return false;
        try {
            await apiFetch('/states/' + id + '/reset', {
                method: 'POST',
                body: {
                    clear_pause_lock: true,
                    clear_pending: true,
                    clear_fingerprints: true,
                    clear_snapshot: true,
                },
            });
            notify('success', '订阅状态已重置', '订阅 #' + id);
            await loadSummary();
            if (global.SubscriptionCenter && typeof global.SubscriptionCenter.loadContents === 'function') {
                await global.SubscriptionCenter.loadContents();
            }
            return true;
        } catch (err) {
            notify('error', '重置订阅状态失败', err.message);
            return false;
        }
    }

    function switchNav(navKey) {
        const target = NAV_KEYS.includes(navKey) ? navKey : 'overview';
        state.activeNav = target;
        queryAll('[data-sc-sae-nav]').forEach(btn => {
            btn.classList.toggle('is-active', btn.getAttribute('data-sc-sae-nav') === target);
        });
        queryAll('[data-sc-sae-pane]').forEach(pane => {
            pane.classList.toggle('hidden', pane.getAttribute('data-sc-sae-pane') !== target);
        });
        if (target === 'policies') {
            return loadPolicies();
        }
        if (target === 'ops') {
            return switchOpsTab(state.activeOpsTab);
        }
        return Promise.resolve();
    }

    function switchOpsTab(tabKey) {
        const target = OPS_TABS.includes(tabKey) ? tabKey : 'audits';
        state.activeOpsTab = target;
        queryAll('[data-sc-sae-ops-tab]').forEach(btn => {
            btn.classList.toggle('is-active', btn.getAttribute('data-sc-sae-ops-tab') === target);
        });
        queryAll('[data-sc-sae-ops-pane]').forEach(pane => {
            pane.classList.toggle('hidden', pane.getAttribute('data-sc-sae-ops-pane') !== target);
        });
        if (target === 'audits') return loadAudits();
        if (target === 'fingerprints') return loadFingerprints();
        if (target === 'snapshots') return loadSnapshots();
        if (target === 'runs') return loadRuns();
        return Promise.resolve();
    }

    async function openModal(navKey, opsTab) {
        if (global.SubscriptionCenter && typeof global.SubscriptionCenter.openModal === 'function') {
            global.SubscriptionCenter.openModal(MODAL_ID);
        } else {
            const el = byId(MODAL_ID);
            if (el) el.classList.remove('hidden');
        }
        const targetNav = navKey || 'overview';
        if (opsTab) state.activeOpsTab = opsTab;
        await Promise.all([loadSummary(), loadConfig()]);
        await switchNav(targetNav);
    }

    function closeModal() {
        if (global.SubscriptionCenter && typeof global.SubscriptionCenter.closeModal === 'function') {
            global.SubscriptionCenter.closeModal(MODAL_ID);
        } else {
            const el = byId(MODAL_ID);
            if (el) el.classList.add('hidden');
        }
    }

    function bindEvents() {
        const doc = global.document;
        if (!doc || typeof doc.addEventListener !== 'function') return;

        doc.addEventListener('click', ev => {
            const t = ev && ev.target;
            if (!t || !t.closest) return;

            const filterBtn = t.closest('[data-sc-sae-filter]');
            if (filterBtn) {
                const key = filterBtn.getAttribute('data-sc-sae-filter') || '';
                if (global.SubscriptionCenter && typeof global.SubscriptionCenter.setLifecycleFilter === 'function') {
                    global.SubscriptionCenter.setLifecycleFilter(key);
                } else {
                    syncFilterUI(state.filterKey === key ? '' : key);
                }
                return;
            }

            const navBtn = t.closest('[data-sc-sae-nav]');
            if (navBtn) {
                switchNav(navBtn.getAttribute('data-sc-sae-nav') || 'overview');
                return;
            }

            const opsTabBtn = t.closest('[data-sc-sae-ops-tab]');
            if (opsTabBtn) {
                switchOpsTab(opsTabBtn.getAttribute('data-sc-sae-ops-tab') || 'audits');
                return;
            }

            const resetScopeBtn = t.closest('[data-sc-sae-reset-scope]');
            if (resetScopeBtn) {
                resetGlobalScope(resetScopeBtn.getAttribute('data-sc-sae-reset-scope') || '');
                return;
            }

            const editPolicyBtn = t.closest('[data-sc-sae-policy-edit]');
            if (editPolicyBtn) {
                const id = Number(editPolicyBtn.getAttribute('data-sc-sae-policy-edit') || 0);
                const found = state.policies.find(p => Number(p.id) === id);
                if (found) editPolicy(found);
                return;
            }

            const delPolicyBtn = t.closest('[data-sc-sae-policy-delete]');
            if (delPolicyBtn) {
                deletePolicy(Number(delPolicyBtn.getAttribute('data-sc-sae-policy-delete') || 0));
                return;
            }

            const delFpBtn = t.closest('[data-sc-sae-fp-delete]');
            if (delFpBtn) {
                deleteFingerprint(Number(delFpBtn.getAttribute('data-sc-sae-fp-delete') || 0));
            }
        });

        doc.addEventListener('change', ev => {
            const t = ev && ev.target;
            if (!t) return;
            if (t.id === 'sc-sae-p-exclude-all') {
                syncPolicyDomainsVisibility();
            }
        });

        const onClick = (id, fn) => {
            const el = byId(id);
            if (el && typeof el.addEventListener === 'function') el.addEventListener('click', fn);
        };
        onClick('sc-sae-open-btn', () => openModal('overview'));
        onClick('sc-sae-audit-24h', () => openModal('ops', 'audits'));
        onClick('sc-sae-filter-clear', () => {
            if (global.SubscriptionCenter && typeof global.SubscriptionCenter.setLifecycleFilter === 'function') {
                global.SubscriptionCenter.setLifecycleFilter(state.filterKey);
            } else {
                syncFilterUI('');
            }
        });
        onClick('sc-sae-run-quick-btn', () => runAssistant({ scope: 'all', dry_run: true }));
        onClick('sc-sae-modal-run-btn', () => runAssistant({ scope: 'all', dry_run: true }));
        onClick('sc-sae-run-scope-btn', () => {
            const scope = (byId('sc-sae-run-scope') && byId('sc-sae-run-scope').value) || 'all';
            const dryRun = getChecked('sc-sae-run-dryrun');
            return runAssistant({ scope, dry_run: dryRun });
        });
        onClick('sc-sae-save-config-btn', saveConfig);
        onClick('sc-sae-policy-new-btn', resetPolicyForm);
        onClick('sc-sae-policy-save-btn', savePolicy);
        onClick('sc-sae-policy-preview-btn', previewPolicy);
        onClick('sc-sae-audit-refresh-btn', () => { state.auditsPage = 1; return loadAudits(); });
        onClick('sc-sae-audits-prev', () => { if (state.auditsPage > 1) { state.auditsPage -= 1; return loadAudits(); } });
        onClick('sc-sae-audits-next', () => { if (state.auditsPage * state.auditsPageSize < state.auditsTotal) { state.auditsPage += 1; return loadAudits(); } });
        onClick('sc-sae-fp-refresh-btn', loadFingerprints);
        onClick('sc-sae-snap-refresh-btn', loadSnapshots);
        onClick('sc-sae-runs-refresh-btn', () => { state.runsPage = 1; return loadRuns(); });
        onClick('sc-sae-runs-prev', () => { if (state.runsPage > 1) { state.runsPage -= 1; return loadRuns(); } });
        onClick('sc-sae-runs-next', () => { if (state.runsPage * state.runsPageSize < state.runsTotal) { state.runsPage += 1; return loadRuns(); } });
    }

    async function init() {
        if (!state.initialized) {
            state.initialized = true;
            bindEvents();
            syncPolicyDomainsVisibility();
        }
        return loadSummary();
    }

    global.MediaHubSubscriptionAssistant = {
        state,
        NAV_KEYS,
        OPS_TABS,
        POLICY_DOMAINS,
        DOMAIN_LABELS,
        init,
        openModal,
        closeModal,
        switchNav,
        switchOpsTab,
        syncFilterUI,
        syncLifecycleStats,
        loadSummary,
        loadConfig,
        populateConfigForm,
        collectConfigForm,
        saveConfig,
        runAssistant,
        loadPolicies,
        editPolicy,
        resetPolicyForm,
        collectPolicyForm,
        savePolicy,
        deletePolicy,
        previewPolicy,
        loadAudits,
        loadFingerprints,
        deleteFingerprint,
        loadSnapshots,
        loadRuns,
        resetGlobalScope,
        resetSubscriptionState,
    };
})(typeof window !== 'undefined' ? window : globalThis);
