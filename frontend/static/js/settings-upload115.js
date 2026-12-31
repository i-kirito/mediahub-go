(() => {
    'use strict';

    if (window.__epSettingsUpload115Loaded) return;
    window.__epSettingsUpload115Loaded = true;

    const API_BASE = '/api/upload115';
    const DASHBOARD_UPLOAD_QUEUE_URL = '/?detail=downloads#upload115';
    const state = {
        config: null,
        status: null,
        saving: false,
        scanning: false,
        bound: false,
    };

    function $(id) {
        return document.getElementById(id);
    }

    function readCSRFCookie() {
        try {
            const cookie = document && document.cookie ? String(document.cookie) : '';
            const match = cookie.match(/(?:^|;\s*)ep_csrf=([^;]+)/);
            return match ? decodeURIComponent(match[1]) : '';
        } catch (_) {
            return '';
        }
    }

    function redactSecrets(raw) {
        const text = String(raw == null ? '' : raw).trim();
        if (!text) return '';
        return text
            .replace(/(Authorization\s*[:=]\s*Bearer\s+|Bearer\s+)[^\s,;]+/gi, '$1***')
            .replace(/(UID|CID|SEID|KID)=([^;\s]+)/gi, '$1=***')
            .replace(/(Authorization|Bearer|SecurityToken|OSSAccessKeyId|Signature|AccessKeyId|AccessKeySecret|Cookie)\s*[:=]\s*[^\s,;]+/gi, '$1=***')
            .replace(/([?&](?:token|key|secret|signature|cookie)=)[^&\s]+/gi, '$1***');
    }

    function formatSpeed(bps) {
        const v = Number(bps) || 0;
        if (v <= 0) return '0 B/s';
        if (v >= 1024 * 1024) return `${(v / (1024 * 1024)).toFixed(1)} MB/s`;
        if (v >= 1024) return `${(v / 1024).toFixed(1)} KB/s`;
        return `${Math.round(v)} B/s`;
    }

    function formatTime(iso) {
        if (!iso) return '尚未扫描';
        const d = new Date(iso);
        if (Number.isNaN(d.getTime())) return String(iso).slice(0, 19).replace('T', ' ');
        return d.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit', second: '2-digit' });
    }

    function notify(message, type) {
        const level = type === 'error' ? 'error' : (type === 'warning' ? 'warning' : 'success');
        const safeMsg = redactSecrets(message);
        if (typeof window.showSettingsToast === 'function') {
            window.showSettingsToast(safeMsg, level);
            return;
        }
        if (typeof window.showToast === 'function') {
            try {
                window.showToast(level, safeMsg, '');
                return;
            } catch (_) {
                try { window.showToast(level, safeMsg); return; } catch (_ignored) {}
            }
        }
        console[level === 'error' ? 'error' : 'log']('[115 本地直传]', safeMsg);
    }

    async function requestJSON(path, options) {
        const opts = Object.assign({ headers: {}, cache: 'no-store' }, options || {});
        opts.headers = Object.assign({}, opts.headers);
        const method = String(opts.method || 'GET').toUpperCase();
        if (method !== 'GET' && method !== 'HEAD' && method !== 'OPTIONS') {
            const csrf = readCSRFCookie();
            if (csrf && !opts.headers['X-CSRF-Token']) {
                opts.headers['X-CSRF-Token'] = csrf;
            }
        }
        if (opts.body && typeof opts.body !== 'string') {
            opts.headers['Content-Type'] = 'application/json';
            opts.body = JSON.stringify(opts.body);
        }
        const response = await fetch(`${API_BASE}${path}`, opts);
        let payload = null;
        try {
            payload = await response.json();
        } catch (_) {
            throw new Error(`服务返回异常响应（HTTP ${response.status}）`);
        }
        if (!payload || typeof payload !== 'object') {
            throw new Error(`请求失败（HTTP ${response.status}）`);
        }
        if (!response.ok || payload.status === 'error') {
            throw new Error(redactSecrets(payload.message || payload.error || `请求失败（HTTP ${response.status}）`));
        }
        return payload;
    }

    function setButtonBusy(btn, busy, label) {
        if (!btn) return;
        if (busy) {
            if (btn.dataset && !btn.dataset.origHtml) {
                btn.dataset.origHtml = btn.innerHTML;
            }
            btn.disabled = true;
            btn.classList.add('opacity-60', 'cursor-not-allowed');
            btn.textContent = label || '处理中...';
        } else {
            if (btn.dataset && btn.dataset.origHtml !== undefined) {
                btn.innerHTML = btn.dataset.origHtml;
                delete btn.dataset.origHtml;
            }
            btn.disabled = false;
            btn.classList.remove('opacity-60', 'cursor-not-allowed');
        }
    }

    function syncEnabledLabel() {
        const cb = $('u115-enabled');
        const label = $('u115-enabled-label');
        if (cb && label) {
            label.textContent = cb.checked ? '已启用' : '已停用';
        }
    }

    function formatDirEntry(dirName, cid) {
        const cleanName = String(dirName || '').trim();
        const cleanCid = String(cid || '').trim();
        if (cleanName && cleanCid) return `${cleanName} (${cleanCid})`;
        if (cleanName) return cleanName;
        if (cleanCid) return `CID ${cleanCid}`;
        return '未配置';
    }

    function syncCustomOverrideControls() {
        const toggle = $('u115-custom-cid-toggle');
        if (!toggle) return;
        const customOn = Boolean(toggle.checked);
        const movieInput = $('u115-movie-cid');
        const tvInput = $('u115-tv-cid');
        if (movieInput) {
            movieInput.disabled = !customOn;
            movieInput.required = customOn;
        }
        if (tvInput) {
            tvInput.disabled = !customOn;
            tvInput.required = customOn;
        }
        const badge = $('u115-dirs-mode-badge');
        if (badge) {
            badge.textContent = customOn ? '自定义覆盖' : '自动继承';
            badge.className = `u115-cfg-pill ${customOn ? 'is-amber' : 'is-emerald'}`;
        }
    }

    function renderUnifiedDirsSummary(cfg) {
        const textEl = $('u115-unified-dirs-text');
        const toggle = $('u115-custom-cid-toggle');
        const details = $('u115-advanced-cid-details');
        const hasUnified = Boolean(cfg.unified_movie_cid || cfg.unified_tv_cid);
        const isInheriting = hasUnified ? cfg.inherits_unified_dirs !== false : true;
        const isCustom = hasUnified && !isInheriting;

        if (toggle) {
            toggle.checked = isCustom;
        }
        if (details && isCustom) {
            details.open = true;
        }
        syncCustomOverrideControls();

        if (textEl) {
            const movieLabel = isCustom
                ? formatDirEntry('', cfg.movie_target_cid)
                : formatDirEntry(cfg.unified_movie_dir_name, cfg.unified_movie_cid || cfg.movie_target_cid);
            const tvLabel = isCustom
                ? formatDirEntry('', cfg.tv_target_cid)
                : formatDirEntry(cfg.unified_tv_dir_name, cfg.unified_tv_cid || cfg.tv_target_cid);
            textEl.textContent = `电影：${movieLabel} · 剧集：${tvLabel}`;
        }
    }

    function renderConfig(cfg) {
        if (!cfg || typeof cfg !== 'object') return;
        state.config = cfg;
        const setVal = (id, v) => {
            const el = $(id);
            if (el) el.value = v == null ? '' : String(v);
        };
        const setChecked = (id, v) => {
            const el = $(id);
            if (el) el.checked = Boolean(v);
        };

        setChecked('u115-enabled', cfg.enabled);
        setVal('u115-watch-dir', cfg.watch_dir || '/media/待上传/');
        setVal('u115-movie-cid', cfg.movie_target_cid || '');
        setVal('u115-tv-cid', cfg.tv_target_cid || '');
        setVal('u115-max-concurrency', cfg.max_concurrency != null ? cfg.max_concurrency : 1);
        setVal('u115-upload-delay', cfg.upload_delay_seconds != null ? cfg.upload_delay_seconds : 3);
        setVal('u115-speed-limit', cfg.speed_limit_kbps != null ? cfg.speed_limit_kbps : 0);
        setVal('u115-settle-seconds', cfg.settle_seconds != null ? cfg.settle_seconds : 60);
        setVal('u115-poll-interval', cfg.poll_interval_seconds != null ? cfg.poll_interval_seconds : 30);
        setVal('u115-max-retries', cfg.max_retries != null ? cfg.max_retries : 3);
        setChecked('u115-scan-standalone', cfg.scan_standalone_files !== false);
        setChecked('u115-delete-torrent', cfg.delete_torrent_after_upload !== false);
        setChecked('u115-delete-local', cfg.delete_local_after_upload !== false);
        syncEnabledLabel();
        renderUnifiedDirsSummary(cfg);

        if (!state.status && typeof cfg.has_115_cookie === 'boolean') {
            const cookieEl = $('u115-cookie-state');
            if (cookieEl) {
                cookieEl.textContent = cfg.has_115_cookie ? '已就绪（已脱敏）' : '未配置（请到「账号与备用中转」设置）';
                cookieEl.className = `u115-cfg-stat-val ${cfg.has_115_cookie ? 'is-ok' : 'is-warn'}`;
            }
        }
    }

    function renderStatus(st) {
        if (!st || typeof st !== 'object') return;
        state.status = st;

        const active = st.active_summary && typeof st.active_summary === 'object' ? st.active_summary : {};
        const activeCount = Math.max(0, Number(active.active_count) || 0);
        const queuedCount = Math.max(0, Number(active.queued_count) || 0);
        const speedBps = Math.max(0, Number(active.speed_bps) || 0);

        const pill = $('u115-status-pill');
        if (pill) {
            let label = '已停用';
            let cls = 'is-neutral';
            if (!st.has_115_cookie) {
                label = st.enabled ? '缺少 115 Cookie' : '未配置凭据';
                cls = 'is-amber';
            } else if (st.enabled && activeCount > 0) {
                label = `上传中 · ${activeCount} 项`;
                cls = 'is-sky';
            } else if (st.enabled && st.running) {
                label = '运行中';
                cls = 'is-emerald';
            } else if (st.enabled) {
                label = '已启用 · 待机';
                cls = 'is-sky';
            }
            pill.textContent = label;
            pill.className = `u115-cfg-pill ${cls}`;
        }

        const cookieEl = $('u115-cookie-state');
        if (cookieEl) {
            cookieEl.textContent = st.has_115_cookie ? '已就绪（已脱敏）' : '未配置（请到「账号与备用中转」设置）';
            cookieEl.className = `u115-cfg-stat-val ${st.has_115_cookie ? 'is-ok' : 'is-warn'}`;
        }

        const dirEl = $('u115-dir-state');
        if (dirEl) {
            dirEl.textContent = st.watch_dir_exists ? '目录可访问' : '目录不存在';
            dirEl.className = `u115-cfg-stat-val ${st.watch_dir_exists ? 'is-ok' : 'is-warn'}`;
            dirEl.title = String(st.watch_dir || '');
        }

        const queueEl = $('u115-queue-state');
        if (queueEl) {
            const parts = [`进行中 ${activeCount}`, `排队 ${queuedCount}`];
            if (speedBps > 0) parts.push(formatSpeed(speedBps));
            queueEl.textContent = parts.join(' · ');
        }

        const histEl = $('u115-history-state');
        if (histEl) {
            const total = Math.max(0, Number(st.total_jobs) || 0);
            const completed = Math.max(0, Number(st.completed_jobs) || 0);
            const failed = Math.max(0, Number(st.failed_jobs) || 0);
            histEl.textContent = `完成 ${completed} / 共 ${total}${failed > 0 ? ` · 失败 ${failed}` : ''}`;
        }

        const scanMeta = $('u115-last-scan-meta');
        if (scanMeta) {
            scanMeta.textContent = `上次扫描：${formatTime(st.last_scan_at)}`;
        }

        const scanErr = $('u115-last-scan-error');
        if (scanErr) {
            const safeErr = redactSecrets(st.last_scan_error);
            if (safeErr) {
                scanErr.textContent = `最近扫描异常：${safeErr}`;
                scanErr.classList.remove('hidden');
            } else {
                scanErr.textContent = '';
                scanErr.classList.add('hidden');
            }
        }
    }

    function parseIntField(id, fallback) {
        const el = $(id);
        if (!el) return fallback;
        const parsed = Number.parseInt(String(el.value || '').trim(), 10);
        return Number.isFinite(parsed) ? parsed : fallback;
    }

    function collectPayload() {
        const customToggle = $('u115-custom-cid-toggle');
        const useUnified = customToggle ? !customToggle.checked : false;
        const payload = {
            enabled: Boolean($('u115-enabled') && $('u115-enabled').checked),
            watch_dir: String(($('u115-watch-dir') && $('u115-watch-dir').value) || '').trim(),
            max_concurrency: parseIntField('u115-max-concurrency', 1),
            upload_delay_seconds: parseIntField('u115-upload-delay', 3),
            speed_limit_kbps: parseIntField('u115-speed-limit', 0),
            settle_seconds: parseIntField('u115-settle-seconds', 60),
            poll_interval_seconds: parseIntField('u115-poll-interval', 30),
            max_retries: parseIntField('u115-max-retries', 3),
            scan_standalone_files: Boolean($('u115-scan-standalone') && $('u115-scan-standalone').checked),
            delete_torrent_after_upload: Boolean($('u115-delete-torrent') && $('u115-delete-torrent').checked),
            delete_local_after_upload: Boolean($('u115-delete-local') && $('u115-delete-local').checked),
        };
        if (useUnified) {
            payload.use_unified_dirs = true;
        } else {
            if (customToggle) payload.use_unified_dirs = false;
            payload.movie_target_cid = String(($('u115-movie-cid') && $('u115-movie-cid').value) || '').trim();
            payload.tv_target_cid = String(($('u115-tv-cid') && $('u115-tv-cid').value) || '').trim();
        }
        return payload;
    }

    function validatePayload(payload) {
        const watchDir = String(payload && payload.watch_dir || '').trim();
        if (!watchDir || !watchDir.startsWith('/')) {
            return '监控目录必须是以 / 开头的绝对路径';
        }
        const pathParts = watchDir.split('/');
        const cleanStack = [];
        for (const seg of pathParts) {
            if (!seg || seg === '.') continue;
            if (seg === '..') {
                if (cleanStack.length > 0) cleanStack.pop();
            } else {
                cleanStack.push(seg);
            }
        }
        if (cleanStack.length === 0) {
            return '监控目录不能为根目录 /';
        }
        if (!payload || payload.use_unified_dirs !== true) {
            const movieCid = String(payload && payload.movie_target_cid || '').trim();
            if (!movieCid || !/^\d+$/.test(movieCid)) {
                return '电影目标 CID 不能为空且必须为纯数字';
            }
            const tvCid = String(payload && payload.tv_target_cid || '').trim();
            if (!tvCid || !/^\d+$/.test(tvCid)) {
                return '剧集目标 CID 不能为空且必须为纯数字';
            }
        }
        if (payload.max_concurrency < 1 || payload.max_concurrency > 3) {
            return '并发上传数范围为 1 至 3';
        }
        if (payload.upload_delay_seconds < 0 || payload.upload_delay_seconds > 300) {
            return '任务间隔延迟范围为 0 至 300 秒';
        }
        if (payload.speed_limit_kbps < 0) {
            return '限速（KB/s）不能为负数';
        }
        if (payload.settle_seconds < 0 || payload.settle_seconds > 3600) {
            return '文件静默等待范围为 0 至 3600 秒';
        }
        if (payload.poll_interval_seconds < 5 || payload.poll_interval_seconds > 3600) {
            return '轮询间隔范围为 5 至 3600 秒';
        }
        if (payload.max_retries < 0 || payload.max_retries > 10) {
            return '最大重试次数范围为 0 至 10';
        }
        return '';
    }

    async function loadConfig() {
        const res = await requestJSON('/config', { method: 'GET' });
        const cfg = res.data || {};
        renderConfig(cfg);
        return cfg;
    }

    async function loadStatus() {
        const res = await requestJSON('/status', { method: 'GET' });
        const st = res.data || {};
        renderStatus(st);
        return st;
    }

    async function loadAll() {
        if (!$('upload115-settings-card')) return null;
        try {
            const [cfg, st] = await Promise.all([loadConfig(), loadStatus()]);
            return { config: cfg, status: st };
        } catch (err) {
            const pill = $('u115-status-pill');
            if (pill) {
                pill.textContent = '加载失败';
                pill.className = 'u115-cfg-pill is-rose';
            }
            const errEl = $('u115-last-scan-error');
            if (errEl) {
                errEl.textContent = redactSecrets(err && err.message ? err.message : '加载 115 直传配置失败');
                errEl.classList.remove('hidden');
            }
            return null;
        }
    }

    async function saveConfig(event) {
        if (event && typeof event.preventDefault === 'function') event.preventDefault();
        if (state.saving) return null;
        const payload = collectPayload();
        const errMsg = validatePayload(payload);
        if (errMsg) {
            notify(errMsg, 'error');
            return null;
        }
        const btn = $('u115-save-btn');
        state.saving = true;
        setButtonBusy(btn, true, '保存中...');
        try {
            const res = await requestJSON('/config', {
                method: 'PUT',
                body: payload,
            });
            if (res.data) renderConfig(res.data);
            await loadStatus().catch(() => {});
            notify(res.message || '115 本地直传配置已保存', 'success');
            return res.data || payload;
        } catch (err) {
            notify(err.message || '保存配置失败', 'error');
            return null;
        } finally {
            state.saving = false;
            setButtonBusy(btn, false);
        }
    }

    async function triggerScan() {
        if (state.scanning) return null;
        const btn = $('u115-scan-btn');
        const resultBox = $('u115-scan-result');
        state.scanning = true;
        setButtonBusy(btn, true, '扫描中...');
        try {
            const res = await requestJSON('/scan', { method: 'POST' });
            const d = res.data || {};
            const summaryText = d.message
                ? redactSecrets(d.message)
                : `扫描完成：qB 发现 ${Number(d.scanned_qb) || 0}（入队 ${Number(d.enqueued_qb) || 0}），独立文件发现 ${Number(d.scanned_standalone) || 0}（入队 ${Number(d.enqueued_standalone) || 0}）`;
            if (resultBox) {
                resultBox.textContent = summaryText;
                resultBox.classList.remove('hidden');
            }
            await loadStatus().catch(() => {});
            notify(summaryText, 'success');
            return d;
        } catch (err) {
            notify(err.message || '触发扫描失败', 'error');
            return null;
        } finally {
            state.scanning = false;
            setButtonBusy(btn, false);
        }
    }

    function bindEvents() {
        if (state.bound) return;
        const form = $('upload115-config-form');
        if (form) form.addEventListener('submit', saveConfig);

        const enabledCb = $('u115-enabled');
        if (enabledCb) enabledCb.addEventListener('change', syncEnabledLabel);

        const customToggle = $('u115-custom-cid-toggle');
        if (customToggle) customToggle.addEventListener('change', syncCustomOverrideControls);

        const gotoRoutingBtn = $('u115-goto-routing-btn');
        if (gotoRoutingBtn) {
            gotoRoutingBtn.addEventListener('click', () => {
                if (window.SettingsTabs && typeof window.SettingsTabs.switchTab === 'function') {
                    window.SettingsTabs.switchTab('storage');
                }
                if (window.SettingsCloud115 && typeof window.SettingsCloud115.switchTab === 'function') {
                    window.SettingsCloud115.switchTab('routing');
                }
                const card = document.getElementById('cloud115-unified-card');
                if (card && typeof card.scrollIntoView === 'function') {
                    try {
                        card.scrollIntoView({ behavior: 'smooth', block: 'center' });
                    } catch (_) {}
                }
            });
        }

        const scanBtn = $('u115-scan-btn');
        if (scanBtn) scanBtn.addEventListener('click', triggerScan);

        const viewQueueLink = $('u115-view-queue-link');
        if (viewQueueLink && typeof viewQueueLink.setAttribute === 'function') {
            viewQueueLink.setAttribute('href', DASHBOARD_UPLOAD_QUEUE_URL);
        }

        const refreshBtn = $('u115-refresh-btn');
        if (refreshBtn) {
            refreshBtn.addEventListener('click', async () => {
                setButtonBusy(refreshBtn, true, '刷新中...');
                try {
                    await loadStatus();
                    notify('115 本地直传状态已更新', 'success');
                } catch (err) {
                    notify(err.message || '刷新状态失败', 'error');
                } finally {
                    setButtonBusy(refreshBtn, false);
                }
            });
        }
        state.bound = true;
    }

    function init() {
        if (!$('upload115-settings-card')) return;
        bindEvents();
        loadAll();
    }

    function getUploadQueueUrl() {
        return DASHBOARD_UPLOAD_QUEUE_URL;
    }

    function openUploadQueue() {
        if (typeof window !== 'undefined' && window.location) {
            window.location.href = DASHBOARD_UPLOAD_QUEUE_URL;
        }
        return DASHBOARD_UPLOAD_QUEUE_URL;
    }

    window.SettingsUpload115 = {
        DASHBOARD_UPLOAD_QUEUE_URL,
        state,
        loadConfig,
        loadStatus,
        loadAll,
        saveConfig,
        triggerScan,
        collectPayload,
        validatePayload,
        renderConfig,
        renderStatus,
        redactSecrets,
        getUploadQueueUrl,
        openUploadQueue,
        init,
    };

    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', init);
    } else {
        init();
    }
})();
