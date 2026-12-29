(() => {
    'use strict';

    const API_BASE = '/api/plugins/cover_studio';
    const modal = document.getElementById('cover-studio-modal');
    if (!modal) return;

    const state = {
        activeTab: 'studio',
        gatewayReady: false,
        catalog: { fbz_styles: [], subx_layouts: [], curated_themes: [], font_presets: [] },
        libraries: [],
        projects: new Map(),
        templates: [],
        assets: [],
        fonts: { presets: [], system: [], uploads: [], has_cjk: false },
        schedules: [],
        jobs: [],
        history: [],
        backups: [],
        selectedLibraryId: '',
        design: defaultDesign(),
        previewUrl: '',
        previewObjectUrl: null,
        previewBlob: null,
        previewMime: 'image/png',
        previewTimer: null,
        previewSeq: 0,
        previewAbortController: null,
        previewImageCleanup: null,
        coverLoadSeq: 0,
        jobPollTimer: null,
        loadingJobs: false,
        jobPollFailures: 0,
        lastBackupsSig: '',
        lastHistorySig: '',
        hadActiveJobs: false,
        rendering: false,
    };

    function defaultDesign() {
        return {
            version: 1,
            mode: 'fbz',
            fbz_style: 'fbz_imax',
            theme_id: 'curated:cinema-gold',
            layout: 'poster-wall',
            width: 1920,
            height: 1080,
            format: 'png',
            animated: false,
            resolution: '720p',
            frames: 16,
            fps: 10,
            background: { color: '#0f172a', color2: '#1e1b4b', direction: 'diagonal', asset_id: '', blur: 12, brightness: 1.0 },
            posters: { asset_ids: [], columns: 3, rows: 2, gap: 22, radius: 20, rotation: -10, scale: 1.0, offset_x: 0, offset_y: 0, opacity: 0.96 },
            overlay: { color: '#090b14', opacity: 0.62, direction: 'left', vignette: 0.42 },
            title: { text: '精选影库', font: 'auto', size: 124, x: 0.07, y: 0.46, color: '#ffffff', weight: 800, letter_spacing: 2, shadow: 0.75, align: 'left', visible: true },
            subtitle: { text: 'CINEMA COLLECTION', font: 'wide', size: 38, x: 0.072, y: 0.59, color: '#cbd5e1', weight: 600, letter_spacing: 6, shadow: 0.5, align: 'left', visible: true },
            badge: { text: 'MEDIAHUB', auto_count: true, font: 'stream', size: 28, color: '#ffffff', bg_color: '#6366f1', radius: 999, visible: true },
        };
    }

    function escapeHtml(val) {
        return String(val ?? '').replace(/[&<>'"]/g, ch => ({
            '&': '&amp;',
            '<': '&lt;',
            '>': '&gt;',
            "'": '&#39;',
            '"': '&quot;',
        }[ch]));
    }

    function getCsrfToken() {
        const meta = document.querySelector?.('meta[name="csrf-token"]');
        if (meta && meta.content) return meta.content;
        const m = String(document.cookie || '').match(/(?:^|;\s*)(?:csrf_token|csrftoken)=([^;]+)/i);
        return m ? decodeURIComponent(m[1]) : '';
    }

    async function apiRequest(path, opts = {}) {
        const headers = { ...(opts.headers || {}) };
        const method = String(opts.method || 'GET').toUpperCase();
        if (method !== 'GET' && method !== 'HEAD') {
            const csrf = getCsrfToken();
            if (csrf && !headers['X-CSRF-Token']) headers['X-CSRF-Token'] = csrf;
        }
        const res = await fetch(API_BASE + path, {
            credentials: 'same-origin',
            ...opts,
            headers,
        });
        if (opts.rawResponse) {
            if (!res.ok) {
                let msg = `请求失败 (${res.status})`;
                try {
                    const j = await res.json();
                    msg = j.message || j.error || msg;
                } catch (_) {}
                throw new Error(msg);
            }
            return res;
        }
        const body = await res.json().catch(() => ({}));
        if (!res.ok || !(body.status === 'success' || body.success === true)) {
            throw new Error(body.message || body.error || `请求失败 (${res.status})`);
        }
        return body.data;
    }

    async function confirmAction(title, message) {
        if (typeof window.showConfirm === 'function') {
            return Boolean(await window.showConfirm(title, message));
        }
        return typeof window.confirm === 'function' ? window.confirm(`${title}\n${message}`) : true;
    }

    function showNotice(type, text) {
        const bar = document.getElementById('cs-notice-bar');
        const txt = document.getElementById('cs-notice-text');
        if (!bar || !txt) return;
        bar.dataset.type = type || 'info';
        txt.textContent = text || '';
        bar.classList.remove('hidden');
    }

    function hideNotice() {
        document.getElementById('cs-notice-bar')?.classList.add('hidden');
    }

    function formatBytes(n) {
        const v = Number(n || 0);
        if (v < 1024) return `${v} B`;
        if (v < 1048576) return `${(v / 1024).toFixed(1)} KiB`;
        return `${(v / 1048576).toFixed(2)} MiB`;
    }

    function switchTab(tab) {
        state.activeTab = tab || 'studio';
        modal.querySelectorAll('[data-cs-tab]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csTab === state.activeTab);
        });
        modal.querySelectorAll('[data-cs-section]').forEach(sec => {
            sec.classList.toggle('hidden', sec.dataset.csSection !== state.activeTab);
        });
        if (state.activeTab === 'templates') loadTemplates();
        if (state.activeTab === 'assets') loadAssets();
        if (state.activeTab === 'fonts') loadFonts();
        if (state.activeTab === 'schedules') loadSchedules();
        if (state.activeTab === 'history') loadJobsHistoryBackups();
    }

    function setPreviewLoading(visible, text) {
        const loading = document.getElementById('cs-preview-loading');
        if (!loading) return;
        const label = document.getElementById('cs-preview-loading-text');
        if (label && text) label.textContent = text;
        loading.classList.toggle('hidden', !visible);
        loading.hidden = !visible;
    }

    function setPreviewError(message) {
        const box = document.getElementById('cs-preview-error');
        const txt = document.getElementById('cs-preview-error-text');
        const show = Boolean(message);
        if (txt && show) txt.textContent = message;
        if (box) {
            box.classList.toggle('hidden', !show);
            box.hidden = !show;
        }
    }

    function updatePosterSelectionBadge() {
        const ids = Array.isArray(state.design.posters?.asset_ids) ? state.design.posters.asset_ids : [];
        const pill = document.getElementById('cs-poster-selection-pill');
        const clearBtn = document.getElementById('cs-clear-posters-btn');
        if (pill) {
            pill.textContent = ids.length > 0 ? `自选 ${ids.length} 张海报` : '自动海报';
            pill.className = 'cs-pill ' + (ids.length > 0 ? 'cs-pill-ok' : 'cs-pill-info');
        }
        if (clearBtn) {
            clearBtn.classList.toggle('hidden', ids.length === 0);
        }
    }

    function loadCurrentLibraryCover() {
        const loadSeq = (state.coverLoadSeq || 0) + 1;
        state.coverLoadSeq = loadSeq;
        const img = document.getElementById('cs-current-cover-img');
        const empty = document.getElementById('cs-current-cover-empty');
        const titleEl = document.getElementById('cs-current-cover-title');
        const subEl = document.getElementById('cs-current-cover-sub');
        const lib = currentLibrary();
        if (titleEl) {
            titleEl.textContent = `${lib.name || '当前媒体库'} · 现有封面`;
        }
        if (!img || !empty) return;
        if (!state.gatewayReady || !lib.id || lib.id === 'preview-offline') {
            img.onload = null;
            img.onerror = null;
            img.classList.add('hidden');
            img.removeAttribute?.('src');
            empty.textContent = state.gatewayReady ? '暂无现有封面' : '离线预览模式';
            empty.classList.remove('hidden');
            if (subEl) subEl.textContent = state.gatewayReady ? '应用新封面时将自动备份旧封面' : '未连接媒体服务器，仅本地预览与下载';
            return;
        }
        const coverUrl = `${API_BASE}/libraries/${encodeURIComponent(lib.id)}/cover?t=${Date.now()}`;
        if (typeof img.addEventListener === 'function') {
            img.onload = () => {
                if (loadSeq !== state.coverLoadSeq) return;
                if (img.naturalWidth > 0) {
                    img.classList.remove('hidden');
                    empty.classList.add('hidden');
                    if (subEl) subEl.textContent = `当前线上封面 (${img.naturalWidth}×${img.naturalHeight}) · 覆盖前自动备份`;
                } else {
                    img.classList.add('hidden');
                    empty.textContent = '暂无现有封面';
                    empty.classList.remove('hidden');
                }
            };
            img.onerror = () => {
                if (loadSeq !== state.coverLoadSeq) return;
                img.classList.add('hidden');
                empty.textContent = '暂无现有封面';
                empty.classList.remove('hidden');
                if (subEl) subEl.textContent = '当前媒体库尚未设置封面，可直接生成应用';
            };
        }
        img.src = coverUrl;
    }

    function formatPosterSourceLabel(source, count) {
        const n = Number(count || 0);
        switch (String(source || '').toLowerCase()) {
            case 'media': return n > 0 ? `真实海报 ${n} 张` : '真实海报';
            case 'custom': return n > 0 ? `自选素材 ${n} 张` : '自选素材';
            case 'assets': return n > 0 ? `库素材 ${n} 张` : '库素材';
            case 'placeholder': return '内置艺术占位';
            default: return '';
        }
    }

    function blobToDataUrl(blob) {
        return new Promise((resolve, reject) => {
            if (typeof FileReader !== 'function' || !blob) {
                reject(new Error('浏览器不支持 DataURL 回退'));
                return;
            }
            const reader = new FileReader();
            reader.onload = () => resolve(String(reader.result || ''));
            reader.onerror = () => reject(new Error('读取预览图片数据失败'));
            reader.readAsDataURL(blob);
        });
    }

    function clearPreviewImageCleanup() {
        if (typeof state.previewImageCleanup === 'function') {
            const fn = state.previewImageCleanup;
            state.previewImageCleanup = null;
            try { fn(); } catch (_) {}
        }
    }

    function loadImageElement(img, src, fallbackBlob, seq) {
        if (!img) return Promise.resolve();
        // Lightweight unit-test DOM mocks do not dispatch real browser load events.
        if (typeof img.addEventListener !== 'function' || typeof window.Image !== 'function') {
            img.src = src;
            img.classList?.remove('cs-preview-hidden');
            return Promise.resolve();
        }
        const trySrc = (candidateSrc) => new Promise((resolve, reject) => {
            clearPreviewImageCleanup();
            let settled = false;
            const cleanup = () => {
                clearTimeout(timer);
                img.removeEventListener('load', onLoad);
                img.removeEventListener('error', onError);
                if (state.previewImageCleanup === cleanup) {
                    state.previewImageCleanup = null;
                }
                if (!settled) {
                    settled = true;
                    resolve();
                }
            };
            const timer = setTimeout(() => {
                if (settled) return;
                settled = true;
                cleanup();
                reject(new Error('预览图片解码超时'));
            }, 15000);
            const onLoad = () => {
                if (settled) return;
                const currentAttr = typeof img.getAttribute === 'function' ? img.getAttribute('src') : null;
                if (currentAttr && currentAttr !== candidateSrc) {
                    return;
                }
                settled = true;
                cleanup();
                if (seq !== state.previewSeq) {
                    resolve();
                    return;
                }
                if (img.naturalWidth > 0 && img.naturalHeight > 0) {
                    img.classList?.remove('cs-preview-hidden');
                    resolve();
                } else {
                    reject(new Error('预览图片尺寸为空'));
                }
            };
            const onError = () => {
                if (settled) return;
                settled = true;
                cleanup();
                reject(new Error('浏览器未能解码预览图片'));
            };
            const prevRawSrc = img.src;
            const prevSrc = img.getAttribute?.('src') ?? prevRawSrc;
            state.previewImageCleanup = cleanup;
            img.addEventListener('load', onLoad);
            img.addEventListener('error', onError);
            img.src = candidateSrc;
            if ((candidateSrc === prevSrc || candidateSrc === prevRawSrc) && img.complete && img.naturalWidth > 0) {
                onLoad();
            }
        });

        return trySrc(src).catch(async (err) => {
            if (seq !== state.previewSeq) return;
            if (fallbackBlob && typeof src === 'string' && !src.startsWith('data:')) {
                const dataUrl = await blobToDataUrl(fallbackBlob);
                if (seq !== state.previewSeq) return;
                return trySrc(dataUrl);
            }
            throw err;
        });
    }

    function syncControlsFromDesign() {
        const d = state.design;
        modal.querySelectorAll('[data-cs-mode]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csMode === d.mode);
        });
        document.getElementById('cs-fbz-panel')?.classList.toggle('hidden', d.mode !== 'fbz');
        document.getElementById('cs-subx-panel')?.classList.toggle('hidden', d.mode !== 'subx');

        const setVal = (id, v) => {
            const el = document.getElementById(id);
            if (!el) return;
            if (el.type === 'checkbox') el.checked = Boolean(v);
            else el.value = v ?? '';
        };
        setVal('cs-animated-toggle', d.animated);
        setVal('cs-format-select', d.animated ? 'gif' : (d.format || 'png'));
        setVal('cs-res-select', d.resolution || '720p');
        setVal('cs-title-text', d.title?.text || '');
        setVal('cs-title-font', d.title?.font || 'auto');
        setVal('cs-title-color', d.title?.color || '#ffffff');
        setVal('cs-title-size', d.title?.size || 124);
        setVal('cs-title-weight', d.title?.weight || 800);
        setVal('cs-title-spacing', d.title?.letter_spacing ?? 2);
        setVal('cs-title-shadow', d.title?.shadow ?? 0.75);
        setVal('cs-subtitle-text', d.subtitle?.text || '');
        setVal('cs-subtitle-color', d.subtitle?.color || '#cbd5e1');
        setVal('cs-subtitle-size', d.subtitle?.size || 38);
        setVal('cs-badge-text', d.badge?.text || '');
        setVal('cs-badge-bg', d.badge?.bg_color || '#6366f1');
        setVal('cs-badge-autocount', d.badge?.auto_count !== false);
        setVal('cs-bg-color1', d.background?.color || '#0f172a');
        setVal('cs-bg-color2', d.background?.color2 || '#1e1b4b');
        setVal('cs-bg-dir', d.background?.direction || 'diagonal');
        setVal('cs-bg-asset', d.background?.asset_id || '');
        setVal('cs-bg-blur', d.background?.blur ?? 12);
        setVal('cs-bg-brightness', d.background?.brightness ?? 1.0);
        setVal('cs-overlay-color', d.overlay?.color || '#090b14');
        setVal('cs-overlay-opacity', d.overlay?.opacity ?? 0.62);
        setVal('cs-overlay-dir', d.overlay?.direction || 'left');
        setVal('cs-overlay-vignette', d.overlay?.vignette ?? 0.42);
        setVal('cs-poster-cols', d.posters?.columns || 3);
        setVal('cs-poster-rows', d.posters?.rows || 2);
        setVal('cs-poster-gap', d.posters?.gap ?? 22);
        setVal('cs-poster-radius', d.posters?.radius ?? 20);
        setVal('cs-poster-rotation', d.posters?.rotation ?? -10);
        setVal('cs-poster-scale', d.posters?.scale ?? 1.0);
        setVal('cs-frames-input', d.frames || 16);
        setVal('cs-fps-input', d.fps || 10);

        const isAnim = Boolean(d.animated || d.format === 'gif');
        ['cs-res-select', 'cs-frames-input', 'cs-fps-input'].forEach(id => {
            const el = document.getElementById(id);
            if (!el) return;
            el.disabled = !isAnim;
            el.closest?.('.cs-field')?.classList?.toggle('cs-is-dimmed', !isAnim);
        });

        updatePosterSelectionBadge();
        renderPickers();
    }

    function readDesignFromControls() {
        const d = state.design;
        const val = id => document.getElementById(id)?.value ?? '';
        const num = (id, fb) => {
            const n = Number(val(id));
            return Number.isFinite(n) ? n : fb;
        };
        const chk = id => Boolean(document.getElementById(id)?.checked);

        d.animated = chk('cs-animated-toggle');
        d.format = d.animated ? 'gif' : (val('cs-format-select') || 'png');
        if (d.format === 'gif') d.animated = true;
        d.resolution = val('cs-res-select') || '720p';
        d.frames = num('cs-frames-input', 16);
        d.fps = num('cs-fps-input', 10);

        d.title.text = val('cs-title-text');
        d.title.font = val('cs-title-font') || 'auto';
        d.title.color = val('cs-title-color') || '#ffffff';
        d.title.size = num('cs-title-size', 124);
        d.title.weight = num('cs-title-weight', 800);
        d.title.letter_spacing = num('cs-title-spacing', 2);
        d.title.shadow = num('cs-title-shadow', 0.75);

        d.subtitle.text = val('cs-subtitle-text');
        d.subtitle.color = val('cs-subtitle-color') || '#cbd5e1';
        d.subtitle.size = num('cs-subtitle-size', 38);

        d.badge.text = val('cs-badge-text');
        d.badge.bg_color = val('cs-badge-bg') || '#6366f1';
        d.badge.auto_count = chk('cs-badge-autocount');

        d.background.color = val('cs-bg-color1') || '#0f172a';
        d.background.color2 = val('cs-bg-color2') || '#1e1b4b';
        d.background.direction = val('cs-bg-dir') || 'diagonal';
        d.background.asset_id = val('cs-bg-asset') || '';
        d.background.blur = num('cs-bg-blur', 12);
        d.background.brightness = num('cs-bg-brightness', 1.0);

        d.overlay.color = val('cs-overlay-color') || '#090b14';
        d.overlay.opacity = num('cs-overlay-opacity', 0.62);
        d.overlay.direction = val('cs-overlay-dir') || 'left';
        d.overlay.vignette = num('cs-overlay-vignette', 0.42);

        d.posters.columns = num('cs-poster-cols', 3);
        d.posters.rows = num('cs-poster-rows', 2);
        d.posters.gap = num('cs-poster-gap', 22);
        d.posters.radius = num('cs-poster-radius', 20);
        d.posters.rotation = num('cs-poster-rotation', -10);
        d.posters.scale = num('cs-poster-scale', 1.0);
    }

    function renderPickers() {
        const fbzGrid = document.getElementById('cs-fbz-grid');
        if (fbzGrid) {
            fbzGrid.innerHTML = (state.catalog.fbz_styles || []).map(st => `
                <button type="button" data-cs-fbz="${escapeHtml(st.id)}" class="cs-style-card ${state.design.fbz_style === st.id ? 'is-selected' : ''}">
                    <div class="cs-style-head">
                        <span class="cs-style-name">${escapeHtml(st.name)}</span>
                        <span class="cs-style-tag">${Number(st.slots || 4)} 槽</span>
                    </div>
                    <div class="cs-style-desc">${escapeHtml(st.description)}</div>
                </button>`).join('');
            fbzGrid.querySelectorAll('[data-cs-fbz]').forEach(btn => {
                btn.addEventListener('click', () => {
                    state.design.mode = 'fbz';
                    state.design.fbz_style = btn.dataset.csFbz;
                    syncControlsFromDesign();
                    schedulePreview();
                });
            });
        }

        const layoutGrid = document.getElementById('cs-layout-grid');
        if (layoutGrid) {
            layoutGrid.innerHTML = (state.catalog.subx_layouts || []).map(l => `
                <button type="button" data-cs-layout="${escapeHtml(l.id)}" class="cs-chip ${state.design.layout === l.id ? 'is-selected' : ''}" title="${escapeHtml(l.description)}">
                    ${escapeHtml(l.name)}
                </button>`).join('');
            layoutGrid.querySelectorAll('[data-cs-layout]').forEach(btn => {
                btn.addEventListener('click', () => {
                    state.design.mode = 'subx';
                    state.design.layout = btn.dataset.csLayout;
                    syncControlsFromDesign();
                    schedulePreview();
                });
            });
        }

        const themeGrid = document.getElementById('cs-theme-grid');
        if (themeGrid) {
            themeGrid.innerHTML = (state.catalog.curated_themes || []).map(th => {
                const dots = (th.preview_hex || []).map(hex => `<span class="cs-swatch-dot" style="background:${escapeHtml(hex)}"></span>`).join('');
                return `
                <button type="button" data-cs-theme="${escapeHtml(th.id)}" class="cs-theme-card ${state.design.theme_id === th.id ? 'is-selected' : ''}">
                    <div class="cs-swatch-row">${dots}</div>
                    <div class="cs-style-name">${escapeHtml(th.name)}</div>
                    <div class="cs-style-desc">${escapeHtml(th.description)}</div>
                </button>`;
            }).join('');
            themeGrid.querySelectorAll('[data-cs-theme]').forEach(btn => {
                btn.addEventListener('click', () => {
                    const found = (state.catalog.curated_themes || []).find(t => t.id === btn.dataset.csTheme);
                    if (!found) return;
                    const keepTitle = state.design.title?.text || '';
                    const keepSub = state.design.subtitle?.text || '';
                    state.design = structuredClone(found.design);
                    if (keepTitle) state.design.title.text = keepTitle;
                    if (keepSub) state.design.subtitle.text = keepSub;
                    state.design.mode = 'subx';
                    state.design.theme_id = found.id;
                    syncControlsFromDesign();
                    schedulePreview();
                });
            });
        }
    }

    function renderFontOptions() {
        const sel = document.getElementById('cs-title-font');
        if (!sel) return;
        const presets = state.catalog.font_presets || [];
        const uploads = state.fonts.uploads || [];
        let html = presets.map(p => `<option value="${escapeHtml(p.id)}">${escapeHtml(p.name)} (${escapeHtml(p.id)})</option>`).join('');
        if (uploads.length > 0) {
            html += `<optgroup label="已上传字体">` + uploads.map(u => `<option value="${escapeHtml(u.id)}">${escapeHtml(u.name)}</option>`).join('') + `</optgroup>`;
        }
        sel.innerHTML = html;
        sel.value = state.design.title?.font || 'auto';
    }

    function renderLibrarySelector() {
        const sel = document.getElementById('cs-library-select');
        if (!sel) return;
        const libs = state.libraries || [];
        let html = '';
        if (libs.length === 0) {
            html = `<option value="preview-offline">离线预览模式（合成示例库）</option>`;
            state.selectedLibraryId = 'preview-offline';
        } else {
            html = libs.map(l => `<option value="${escapeHtml(l.id)}">${escapeHtml(l.name || l.id)} (${Number(l.item_count || 0)} 项)${l.has_project ? ' · 已配置' : ''}</option>`).join('');
            if (!state.selectedLibraryId || !libs.some(l => l.id === state.selectedLibraryId)) {
                state.selectedLibraryId = libs[0].id;
            }
        }
        sel.innerHTML = html;
        sel.value = state.selectedLibraryId;
    }

    function renderBackgroundAssetOptions() {
        const sel = document.getElementById('cs-bg-asset');
        if (!sel) return;
        const cur = state.design.background?.asset_id || '';
        const opts = [`<option value="">纯渐变背景</option>`];
        (state.assets || []).forEach(a => {
            opts.push(`<option value="${escapeHtml(a.id)}">${escapeHtml(a.name)} (${a.width}×${a.height})</option>`);
        });
        sel.innerHTML = opts.join('');
        sel.value = cur;
    }

    function currentLibrary() {
        return (state.libraries || []).find(l => l.id === state.selectedLibraryId) || {
            id: state.selectedLibraryId || 'preview-offline',
            name: state.design.title?.text || '精选影库',
            item_count: 24,
        };
    }

    function schedulePreview(delayMs = 220) {
        clearTimeout(state.previewTimer);
        state.previewTimer = setTimeout(() => renderPreview(), delayMs);
    }

    async function renderPreview(opts = {}) {
        readDesignFromControls();
        const refreshPosters = Boolean(opts && opts.refreshPosters);
        const seq = ++state.previewSeq;
        clearPreviewImageCleanup();
        if (state.previewAbortController) {
            try { state.previewAbortController.abort(); } catch (_) {}
            state.previewAbortController = null;
        }
        const controller = typeof AbortController === 'function' ? new AbortController() : null;
        state.previewAbortController = controller;

        const img = document.getElementById('cs-preview-img');
        const meta = document.getElementById('cs-preview-meta');
        const isGif = Boolean(state.design.animated || state.design.format === 'gif');
        setPreviewError('');
        setPreviewLoading(true, isGif ? '正在服务端渲染动态 GIF 封面…' : '正在服务端渲染封面…');
        state.rendering = true;

        const timeoutMs = isGif ? 45000 : 25000;
        let timedOut = false;
        const fetchTimeout = controller ? setTimeout(() => {
            timedOut = true;
            try { controller.abort(); } catch (_) {}
        }, timeoutMs) : null;

        let nextObjectUrl = null;
        let committedObjectUrl = false;
        const revokePendingObjectUrl = () => {
            if (nextObjectUrl && !committedObjectUrl) {
                const pendingUrl = nextObjectUrl;
                nextObjectUrl = null;
                try { URL.revokeObjectURL(pendingUrl); } catch (_) {}
            }
        };

        try {
            const lib = currentLibrary();
            const reqOpts = {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    library_id: lib.id,
                    library_name: lib.name,
                    item_count: Number(lib.item_count || 0),
                    design: state.design,
                    preview_mode: 'fast',
                    refresh_posters: refreshPosters,
                }),
                rawResponse: true,
            };
            if (controller) reqOpts.signal = controller.signal;
            const res = await apiRequest('/preview?delivery=url', reqOpts);
            if (seq !== state.previewSeq) return;

            const ct = String(res.headers?.get?.('Content-Type') || '').toLowerCase();
            let nextSrc = '';
            let nextPreviewUrl = '';
            let nextBlob = null;
            let nextMime = 'image/png';
            let w = state.design.width;
            let h = state.design.height;
            let f = '1';
            let sizeBytes = 0;
            let posterSource = '';
            let posterCount = 0;

            if (ct.includes('application/json')) {
                const payload = await res.json();
                if (seq !== state.previewSeq) return;
                if (!(payload && (payload.status === 'success' || payload.success === true) && payload.data?.preview_url)) {
                    throw new Error(payload?.message || payload?.error || '服务端未返回有效预览地址');
                }
                const info = payload.data;
                nextSrc = String(info.preview_url);
                nextPreviewUrl = nextSrc;
                nextMime = info.mime_type || 'image/png';
                w = info.width || w;
                h = info.height || h;
                f = String(info.frames || 1);
                sizeBytes = Number(info.size_bytes || 0);
                posterSource = info.poster_source || '';
                posterCount = Number(info.poster_count || 0);
            } else if (!ct || ct.startsWith('image/')) {
                const headerUrl = res.headers?.get?.('X-Cover-Preview-URL') || '';
                nextMime = res.headers?.get?.('Content-Type') || 'image/png';
                w = res.headers?.get?.('X-Cover-Width') || w;
                h = res.headers?.get?.('X-Cover-Height') || h;
                f = res.headers?.get?.('X-Cover-Frames') || '1';
                posterSource = res.headers?.get?.('X-Cover-Poster-Source') || '';
                posterCount = Number(res.headers?.get?.('X-Cover-Poster-Count') || 0);
                nextBlob = await res.blob();
                if (seq !== state.previewSeq) return;
                if (nextBlob && typeof nextBlob.size === 'number' && nextBlob.size === 0) {
                    throw new Error('服务端返回了空图像数据');
                }
                sizeBytes = Number(nextBlob?.size || 0);
                if (headerUrl) {
                    nextSrc = headerUrl;
                    nextPreviewUrl = headerUrl;
                } else {
                    nextObjectUrl = URL.createObjectURL(nextBlob);
                    nextSrc = nextObjectUrl;
                    nextPreviewUrl = '';
                }
            } else {
                throw new Error(`服务端返回了非图像内容 (${ct || 'unknown'})`);
            }

            const prevObjectUrl = state.previewObjectUrl;
            await loadImageElement(img, nextSrc, nextBlob, seq);
            if (seq !== state.previewSeq) {
                revokePendingObjectUrl();
                return;
            }
            state.previewUrl = nextPreviewUrl;
            state.previewObjectUrl = nextObjectUrl;
            state.previewBlob = nextBlob;
            state.previewMime = nextMime;
            committedObjectUrl = true;
            if (prevObjectUrl && prevObjectUrl !== nextObjectUrl) {
                try { URL.revokeObjectURL(prevObjectUrl); } catch (_) {}
            }

            if (meta) {
                const srcLabel = formatPosterSourceLabel(posterSource, posterCount);
                const parts = [
                    state.design.mode.toUpperCase(),
                    `${w}×${h}`,
                    `${f} 帧`,
                    nextMime,
                    sizeBytes > 0 ? formatBytes(sizeBytes) : '',
                    srcLabel,
                ].filter(Boolean);
                meta.textContent = parts.join(' · ');
            }
        } catch (err) {
            revokePendingObjectUrl();
            if (seq !== state.previewSeq) return;
            if (err?.name === 'AbortError' && !timedOut) return;
            const msg = timedOut
                ? `预览渲染超时（>${Math.round(timeoutMs / 1000)}s），请尝试切换静态格式或重试`
                : (err?.message || '未知错误');
            setPreviewError('预览渲染失败：' + msg);
            showNotice('error', '预览渲染失败：' + msg);
        } finally {
            revokePendingObjectUrl();
            if (fetchTimeout) clearTimeout(fetchTimeout);
            if (seq === state.previewSeq) {
                if (state.previewAbortController === controller) {
                    state.previewAbortController = null;
                }
                state.rendering = false;
                setPreviewLoading(false);
            }
        }
    }

    function downloadPreview() {
        const href = state.previewUrl
            ? `${state.previewUrl}${state.previewUrl.includes('?') ? '&' : '?'}download=1`
            : state.previewObjectUrl;
        if (!href) {
            showNotice('info', '请先生成预览后再下载');
            return;
        }
        const ext = state.previewMime.includes('gif') ? 'gif' : (state.previewMime.includes('jpeg') ? 'jpg' : 'png');
        const a = document.createElement('a');
        a.href = href;
        a.download = `cover-${currentLibrary().id || 'preview'}.${ext}`;
        document.body.appendChild(a);
        a.click();
        a.remove();
    }

    async function resetCurrentProject() {
        const lib = currentLibrary();
        const ok = await confirmAction('重置当前库封面配置', `确定将「${lib.name}」的封面设计恢复为默认配置吗？`);
        if (!ok) return;
        try {
            if (state.projects.has(lib.id)) {
                await apiRequest(`/projects/${encodeURIComponent(lib.id)}`, { method: 'DELETE' });
                state.projects.delete(lib.id);
                const foundLib = state.libraries.find(l => l.id === lib.id);
                if (foundLib) foundLib.has_project = false;
                renderLibrarySelector();
            }
            state.design = defaultDesign();
            if (lib.name) state.design.title.text = lib.name;
            syncControlsFromDesign();
            await renderPreview();
            showNotice('success', `已重置「${lib.name}」的封面设计`);
        } catch (err) {
            showNotice('error', '重置配置失败：' + err.message);
        }
    }

    async function saveProject() {
        readDesignFromControls();
        const lib = currentLibrary();
        try {
            const saved = await apiRequest('/projects', {
                method: 'PUT',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    library_id: lib.id,
                    library_name: lib.name,
                    design: state.design,
                }),
            });
            state.projects.set(saved.library_id, saved);
            const foundLib = state.libraries.find(l => l.id === saved.library_id);
            if (foundLib) foundLib.has_project = true;
            renderLibrarySelector();
            showNotice('success', `已保存「${lib.name}」的封面项目配置`);
        } catch (err) {
            showNotice('error', '保存配置失败：' + err.message);
        }
    }

    async function triggerGenerate(batch) {
        readDesignFromControls();
        const lib = currentLibrary();
        if (batch) {
            const ok = await confirmAction('批量生成并应用封面', '将为所有媒体库生成封面并写入媒体服务器（覆盖前自动备份旧封面），是否继续？');
            if (!ok) return;
        }
        try {
            const payload = batch
                ? { library_ids: state.libraries.map(l => l.id), apply_to_server: true }
                : { library_id: lib.id, library_name: lib.name, design: state.design, apply_to_server: state.libraries.length > 0 };
            const job = await apiRequest('/generate', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(payload),
            });
            showNotice('success', `已提交异步生成任务 #${job.id.slice(0, 8)}（共 ${job.total_count} 个库），可在「任务与恢复」查看进度`);
            startJobPolling();
            loadJobsHistoryBackups();
        } catch (err) {
            showNotice('error', '提交生成任务失败：' + err.message);
        }
    }

    async function loadTemplates() {
        const box = document.getElementById('cs-templates-list');
        try {
            state.templates = await apiRequest('/templates');
            if (!box) return;
            if (!state.templates.length) {
                box.innerHTML = `<div class="cs-empty-state">暂无自定义模板，可在上方保存当前设计或导入 JSON 模板</div>`;
                return;
            }
            box.innerHTML = state.templates.map(t => `
                <div class="cs-bento-card">
                    <div class="cs-card-head">
                        <div class="cs-item-main">
                            <div class="cs-style-name">${escapeHtml(t.name)}</div>
                            <div class="cs-card-sub">${escapeHtml(t.description || `${t.mode.toUpperCase()} 模板`)}</div>
                        </div>
                        <span class="cs-pill cs-pill-info">${escapeHtml(t.mode || 'subx')}</span>
                    </div>
                    <div class="cs-btn-group">
                        <button type="button" data-cs-tpl-apply="${escapeHtml(t.id)}" class="cs-btn cs-btn-primary cs-btn-sm">套用</button>
                        <a href="${API_BASE}/templates/${encodeURIComponent(t.id)}/export" class="cs-btn cs-btn-secondary cs-btn-sm">导出 JSON</a>
                        <button type="button" data-cs-tpl-del="${escapeHtml(t.id)}" class="cs-btn cs-btn-danger cs-btn-sm">删除</button>
                    </div>
                </div>`).join('');
            box.querySelectorAll('[data-cs-tpl-apply]').forEach(btn => {
                btn.addEventListener('click', () => {
                    const tpl = state.templates.find(x => x.id === btn.dataset.csTplApply);
                    if (!tpl) return;
                    state.design = structuredClone(tpl.design);
                    syncControlsFromDesign();
                    switchTab('studio');
                    renderPreview();
                    showNotice('success', `已套用模板「${tpl.name}」`);
                });
            });
            box.querySelectorAll('[data-cs-tpl-del]').forEach(btn => {
                btn.addEventListener('click', async () => {
                    const ok = await confirmAction('删除模板', '确定删除该封面模板吗？此操作不可撤销。');
                    if (!ok) return;
                    try {
                        await apiRequest(`/templates/${encodeURIComponent(btn.dataset.csTplDel)}`, { method: 'DELETE' });
                        showNotice('success', '模板已删除');
                        loadTemplates();
                    } catch (err) {
                        showNotice('error', err.message);
                    }
                });
            });
        } catch (err) {
            if (box) box.innerHTML = `<div class="cs-empty-state">${escapeHtml(err.message)}</div>`;
        }
    }

    async function loadAssets() {
        const box = document.getElementById('cs-assets-grid');
        try {
            state.assets = await apiRequest('/assets');
            renderBackgroundAssetOptions();
            if (!box) return;
            if (!state.assets.length) {
                box.innerHTML = `<div class="cs-empty-state">暂无素材，可上传本地图片或从当前媒体库一键拉取海报</div>`;
                return;
            }
            const selectedPosters = new Set(Array.isArray(state.design.posters?.asset_ids) ? state.design.posters.asset_ids : []);
            box.innerHTML = state.assets.map(a => {
                const isSelectedPoster = selectedPosters.has(a.id);
                return `
                <div class="cs-media-card">
                    <img class="cs-media-thumb" src="${API_BASE}/assets/${encodeURIComponent(a.id)}" alt="${escapeHtml(a.name)}" loading="lazy">
                    <div class="cs-media-body">
                        <div class="cs-media-name" title="${escapeHtml(a.name)}">${escapeHtml(a.name)}</div>
                        <div class="cs-media-meta">${a.width}×${a.height} · ${formatBytes(a.size_bytes)}</div>
                        <div class="cs-btn-group">
                            <button type="button" data-cs-asset-poster="${escapeHtml(a.id)}" class="cs-btn ${isSelectedPoster ? 'cs-btn-primary' : 'cs-btn-secondary'} cs-btn-sm">${isSelectedPoster ? '已选海报' : '加入海报'}</button>
                            <button type="button" data-cs-asset-bg="${escapeHtml(a.id)}" class="cs-btn cs-btn-secondary cs-btn-sm">设为背景</button>
                            <button type="button" data-cs-asset-del="${escapeHtml(a.id)}" class="cs-btn cs-btn-danger cs-btn-sm">删除</button>
                        </div>
                    </div>
                </div>`;
            }).join('');
            box.querySelectorAll('[data-cs-asset-poster]').forEach(btn => {
                btn.addEventListener('click', () => {
                    const id = btn.dataset.csAssetPoster;
                    const cur = Array.isArray(state.design.posters.asset_ids) ? [...state.design.posters.asset_ids] : [];
                    const idx = cur.indexOf(id);
                    if (idx >= 0) {
                        cur.splice(idx, 1);
                        showNotice('info', '已从自选海报槽移出');
                    } else {
                        cur.push(id);
                        showNotice('success', `已加入海报槽（当前共 ${cur.length} 张）`);
                    }
                    state.design.posters.asset_ids = cur;
                    updatePosterSelectionBadge();
                    loadAssets();
                    schedulePreview(120);
                });
            });
            box.querySelectorAll('[data-cs-asset-bg]').forEach(btn => {
                btn.addEventListener('click', () => {
                    state.design.background.asset_id = btn.dataset.csAssetBg;
                    syncControlsFromDesign();
                    switchTab('studio');
                    renderPreview();
                    showNotice('success', '已设为当前封面背景');
                });
            });
            box.querySelectorAll('[data-cs-asset-del]').forEach(btn => {
                btn.addEventListener('click', async () => {
                    const ok = await confirmAction('删除素材', '确定删除该图片素材吗？');
                    if (!ok) return;
                    const delId = btn.dataset.csAssetDel;
                    try {
                        await apiRequest(`/assets/${encodeURIComponent(delId)}`, { method: 'DELETE' });
                        let affectedDesign = false;
                        if (Array.isArray(state.design.posters?.asset_ids) && state.design.posters.asset_ids.includes(delId)) {
                            state.design.posters.asset_ids = state.design.posters.asset_ids.filter(id => id !== delId);
                            affectedDesign = true;
                        }
                        if (state.design.background?.asset_id === delId) {
                            state.design.background.asset_id = '';
                            affectedDesign = true;
                        }
                        updatePosterSelectionBadge();
                        showNotice('success', '素材已删除');
                        loadAssets();
                        if (affectedDesign) {
                            schedulePreview(120);
                        }
                    } catch (err) {
                        showNotice('error', err.message);
                    }
                });
            });
        } catch (err) {
            if (box) box.innerHTML = `<div class="cs-empty-state">${escapeHtml(err.message)}</div>`;
        }
    }

    async function loadFonts() {
        try {
            state.fonts = await apiRequest('/fonts');
            renderFontOptions();
            const sum = document.getElementById('cs-font-summary');
            if (sum) {
                sum.textContent = `CJK 中文引擎：${state.fonts.has_cjk ? '已就绪（无豆腐块）' : '待上传 CJK 字体'} · 系统字体 ${(state.fonts.system || []).length} 款 · 自定义 ${(state.fonts.uploads || []).length} 款`;
            }
            const presetsBox = document.getElementById('cs-font-presets-grid');
            if (presetsBox) {
                presetsBox.innerHTML = (state.fonts.presets || []).map(p => `
                    <button type="button" data-cs-preset-font="${escapeHtml(p.id)}" class="cs-style-card ${state.design.title?.font === p.id ? 'is-selected' : ''}">
                        <div class="cs-style-head">
                            <span class="cs-style-name">${escapeHtml(p.name)}</span>
                            <span class="cs-style-tag">${escapeHtml(p.id)}</span>
                        </div>
                        <div class="cs-style-desc">${escapeHtml(p.description)}</div>
                    </button>`).join('');
                presetsBox.querySelectorAll('[data-cs-preset-font]').forEach(btn => {
                    btn.addEventListener('click', () => {
                        state.design.title.font = btn.dataset.csPresetFont;
                        syncControlsFromDesign();
                        switchTab('studio');
                        renderPreview();
                    });
                });
            }
            const upBox = document.getElementById('cs-uploaded-fonts-list');
            if (upBox) {
                const uploads = state.fonts.uploads || [];
                upBox.innerHTML = uploads.length ? uploads.map(f => `
                    <div class="cs-list-item">
                        <div class="cs-item-main">
                            <div class="cs-style-name">${escapeHtml(f.name)}</div>
                            <div class="cs-media-meta">${escapeHtml(f.format.toUpperCase())} · ${formatBytes(f.size_bytes)} · ${f.has_cjk ? '支持中文' : '西文字体'}</div>
                        </div>
                        <button type="button" data-cs-font-del="${escapeHtml(f.id)}" class="cs-btn cs-btn-danger cs-btn-sm">删除</button>
                    </div>`).join('') : `<div class="cs-empty-state">尚未上传自定义字体</div>`;
                upBox.querySelectorAll('[data-cs-font-del]').forEach(btn => {
                    btn.addEventListener('click', async () => {
                        const ok = await confirmAction('删除自定义字体', '确定删除该字体文件吗？');
                        if (!ok) return;
                        try {
                            await apiRequest(`/fonts/${encodeURIComponent(btn.dataset.csFontDel)}`, { method: 'DELETE' });
                            showNotice('success', '字体已删除');
                            loadFonts();
                        } catch (err) {
                            showNotice('error', err.message);
                        }
                    });
                });
            }
            const sysBox = document.getElementById('cs-system-fonts-list');
            if (sysBox) {
                const sys = state.fonts.system || [];
                sysBox.innerHTML = sys.length ? sys.map(f => `
                    <div class="cs-list-item">
                        <div class="cs-item-main">
                            <div class="cs-style-name">${escapeHtml(f.name)}</div>
                            <div class="cs-media-meta">${escapeHtml(f.format.toUpperCase())} · ${formatBytes(f.size_bytes)}</div>
                        </div>
                        <span class="cs-pill ${f.has_cjk ? 'cs-pill-ok' : 'cs-pill-info'}">${f.has_cjk ? 'CJK 中文' : 'Latin'}</span>
                    </div>`).join('') : `<div class="cs-empty-state">未扫描到系统字体</div>`;
            }
        } catch (err) {
            showNotice('error', '加载字体失败：' + err.message);
        }
    }

    async function loadSchedules() {
        const box = document.getElementById('cs-schedules-list');
        try {
            state.schedules = await apiRequest('/schedules');
            if (!box) return;
            if (!state.schedules.length) {
                box.innerHTML = `<div class="cs-empty-state">暂无定时封面刷新计划</div>`;
                return;
            }
            box.innerHTML = state.schedules.map(sc => {
                const scopeLabel = Array.isArray(sc.library_ids) && sc.library_ids.length > 0
                    ? `指定 ${sc.library_ids.length} 个库`
                    : '全部媒体库';
                const lastRunInfo = sc.last_run_at
                    ? ` · 上次 ${escapeHtml(sc.last_run_at.slice(0, 19).replace('T', ' '))} (${escapeHtml(sc.last_status || 'ok')})`
                    : '';
                return `
                <div class="cs-list-item">
                    <div class="cs-item-main">
                        <div class="cs-style-name">${escapeHtml(sc.name)}</div>
                        <div class="cs-media-meta">Cron: <span class="cs-mono">${escapeHtml(sc.cron_expr)}</span> · ${escapeHtml(scopeLabel)} · ${sc.apply_to_server ? '自动回写服务器' : '仅生成存档'}${sc.next_run_at ? ' · 下次 ' + escapeHtml(sc.next_run_at.slice(0, 19).replace('T', ' ')) : ''}${lastRunInfo}${sc.last_error ? ' · 错误: ' + escapeHtml(sc.last_error) : ''}</div>
                    </div>
                    <div class="cs-btn-group">
                        <span class="cs-pill ${sc.enabled ? 'cs-pill-ok' : 'cs-pill-warn'}">${sc.enabled ? '已启用' : '已暂停'}</span>
                        <button type="button" data-cs-sched-run="${escapeHtml(sc.id)}" class="cs-btn cs-btn-primary cs-btn-sm">立即执行</button>
                        <button type="button" data-cs-sched-toggle="${escapeHtml(sc.id)}" class="cs-btn cs-btn-secondary cs-btn-sm">${sc.enabled ? '暂停' : '启用'}</button>
                        <button type="button" data-cs-sched-del="${escapeHtml(sc.id)}" class="cs-btn cs-btn-danger cs-btn-sm">删除</button>
                    </div>
                </div>`;
            }).join('');
            box.querySelectorAll('[data-cs-sched-run]').forEach(btn => {
                btn.addEventListener('click', async () => {
                    try {
                        const job = await apiRequest(`/schedules/${encodeURIComponent(btn.dataset.csSchedRun)}/run`, { method: 'POST' });
                        showNotice('success', `已立即触发定时任务，生成任务 #${job.id.slice(0, 8)}（共 ${job.total_count} 个库）`);
                        startJobPolling();
                        loadSchedules();
                        loadJobsHistoryBackups();
                    } catch (err) {
                        showNotice('error', '立即执行失败：' + err.message);
                    }
                });
            });
            box.querySelectorAll('[data-cs-sched-toggle]').forEach(btn => {
                btn.addEventListener('click', async () => {
                    const cur = state.schedules.find(x => x.id === btn.dataset.csSchedToggle);
                    if (!cur) return;
                    try {
                        await apiRequest(`/schedules/${encodeURIComponent(cur.id)}`, {
                            method: 'PUT',
                            headers: { 'Content-Type': 'application/json' },
                            body: JSON.stringify({ ...cur, enabled: !cur.enabled }),
                        });
                        loadSchedules();
                    } catch (err) {
                        showNotice('error', err.message);
                    }
                });
            });
            box.querySelectorAll('[data-cs-sched-del]').forEach(btn => {
                btn.addEventListener('click', async () => {
                    const ok = await confirmAction('删除定时任务', '确定删除该定时封面刷新任务吗？');
                    if (!ok) return;
                    try {
                        await apiRequest(`/schedules/${encodeURIComponent(btn.dataset.csSchedDel)}`, { method: 'DELETE' });
                        showNotice('success', '定时任务已删除');
                        loadSchedules();
                    } catch (err) {
                        showNotice('error', err.message);
                    }
                });
            });
        } catch (err) {
            if (box) box.innerHTML = `<div class="cs-empty-state">${escapeHtml(err.message)}</div>`;
        }
    }

    function stopJobPolling() {
        if (state.jobPollTimer) {
            clearInterval(state.jobPollTimer);
            state.jobPollTimer = null;
        }
    }

    function startJobPolling() {
        state.hadActiveJobs = true;
        if (state.jobPollTimer) return;
        state.jobPollFailures = 0;
        state.jobPollTimer = setInterval(() => {
            if (modal.classList.contains('hidden')) {
                stopJobPolling();
                return;
            }
            if (state.loadingJobs) return;
            loadJobsHistoryBackups();
        }, 1500);
    }

    async function loadJobsHistoryBackups() {
        if (state.loadingJobs) return;
        state.loadingJobs = true;
        try {
            const [jobs, history, backups] = await Promise.all([
                apiRequest('/jobs'),
                apiRequest('/history'),
                apiRequest('/backups'),
            ]);
            state.jobPollFailures = 0;
            state.jobs = jobs || [];
            state.history = history || [];
            state.backups = backups || [];

            const hasActive = state.jobs.some(j => j.status === 'pending' || j.status === 'running');
            if (hasActive) {
                startJobPolling();
            } else if (state.hadActiveJobs) {
                state.hadActiveJobs = false;
                stopJobPolling();
                loadCurrentLibraryCover();
            }

            const jobsBox = document.getElementById('cs-jobs-list');
            if (jobsBox) {
                jobsBox.innerHTML = state.jobs.length ? state.jobs.map(j => {
                    const cls = j.status === 'succeeded' ? 'cs-pill-ok' : (j.status === 'failed' ? 'cs-pill-err' : (j.status === 'cancelled' ? 'cs-pill-warn' : 'cs-pill-info'));
                    const pct = j.total_count > 0 ? Math.min(100, Math.round((Number(j.done_count || 0) / Number(j.total_count)) * 100)) : 0;
                    const progressHtml = (j.status === 'pending' || j.status === 'running')
                        ? `<div class="cs-progress-track"><div class="cs-progress-fill" style="width:${pct}%"></div></div>`
                        : '';
                    return `
                    <div class="cs-list-item">
                        <div class="cs-item-main">
                            <div class="cs-style-name">#${escapeHtml(j.id.slice(0, 8))} · ${escapeHtml(j.kind)} (${j.done_count}/${j.total_count})</div>
                            <div class="cs-media-meta">成功 ${j.success_count} · 失败 ${j.failed_count}${j.last_error ? ' · ' + escapeHtml(j.last_error) : ''}</div>
                            ${progressHtml}
                        </div>
                        <div class="cs-btn-group">
                            <span class="cs-pill ${cls}">${escapeHtml(j.status)}</span>
                            ${(j.status === 'pending' || j.status === 'running') ? `<button type="button" data-cs-job-cancel="${escapeHtml(j.id)}" class="cs-btn cs-btn-danger cs-btn-sm">取消</button>` : ''}
                            ${j.output_history_id ? `<a href="${API_BASE}/jobs/${encodeURIComponent(j.id)}/download" class="cs-btn cs-btn-secondary cs-btn-sm">下载</a>` : ''}
                        </div>
                    </div>`;
                }).join('') : `<div class="cs-empty-state">暂无生成任务记录</div>`;
                jobsBox.querySelectorAll('[data-cs-job-cancel]').forEach(btn => {
                    btn.addEventListener('click', async () => {
                        try {
                            await apiRequest(`/jobs/${encodeURIComponent(btn.dataset.csJobCancel)}/cancel`, { method: 'POST' });
                            loadJobsHistoryBackups();
                        } catch (err) {
                            showNotice('error', err.message);
                        }
                    });
                });
            }

            const backupsSig = state.backups.length
                ? state.backups.map(b => `${b.id}:${b.restored_at || ''}:${b.size_bytes || 0}`).join('|')
                : '__empty__';
            const backupsBox = document.getElementById('cs-backups-list');
            if (backupsBox && (backupsSig !== state.lastBackupsSig || !backupsBox.innerHTML)) {
                state.lastBackupsSig = backupsSig;
                backupsBox.innerHTML = state.backups.length ? state.backups.map(b => `
                    <div class="cs-list-item">
                        <img class="cs-backup-thumb" src="${API_BASE}/backups/${encodeURIComponent(b.id)}/image" alt="${escapeHtml(b.library_name || b.library_id)}" loading="lazy">
                        <div class="cs-item-main">
                            <div class="cs-style-name">${escapeHtml(b.library_name || b.library_id)}</div>
                            <div class="cs-media-meta">${escapeHtml(b.mime_type)} · ${formatBytes(b.size_bytes)} · ${escapeHtml((b.created_at || '').slice(0, 19).replace('T', ' '))}${b.restored_at ? ' · 已恢复' : ''}</div>
                        </div>
                        <button type="button" data-cs-backup-restore="${escapeHtml(b.id)}" class="cs-btn cs-btn-primary cs-btn-sm">一键恢复</button>
                    </div>`).join('') : `<div class="cs-empty-state">暂无旧封面备份（应用新封面覆盖前将自动备份）</div>`;
                backupsBox.querySelectorAll('[data-cs-backup-restore]').forEach(btn => {
                    btn.addEventListener('click', async () => {
                        const ok = await confirmAction('恢复旧封面', '确定将备份的旧封面写回媒体服务器吗？');
                        if (!ok) return;
                        try {
                            await apiRequest(`/backups/${encodeURIComponent(btn.dataset.csBackupRestore)}/restore`, { method: 'POST' });
                            showNotice('success', '已成功将旧封面恢复至媒体服务器');
                            loadCurrentLibraryCover();
                            loadJobsHistoryBackups();
                        } catch (err) {
                            showNotice('error', '恢复失败：' + err.message);
                        }
                    });
                });
            }

            const historySig = state.history.length
                ? state.history.map(h => `${h.id}:${h.applied ? 1 : 0}:${h.size_bytes || 0}`).join('|')
                : '__empty__';
            const histBox = document.getElementById('cs-history-grid');
            if (histBox && (historySig !== state.lastHistorySig || !histBox.innerHTML)) {
                state.lastHistorySig = historySig;
                histBox.innerHTML = state.history.length ? state.history.map(h => `
                    <div class="cs-media-card">
                        <img class="cs-media-thumb" src="${API_BASE}/history/${encodeURIComponent(h.id)}/image" alt="${escapeHtml(h.library_name || h.library_id)}" loading="lazy">
                        <div class="cs-media-body">
                            <div class="cs-media-name">${escapeHtml(h.library_name || h.library_id)}</div>
                            <div class="cs-media-meta">${escapeHtml(h.mode.toUpperCase())} · ${escapeHtml(h.style_or_layout)} · ${formatBytes(h.size_bytes)}${h.applied ? ' · 已应用' : ''}</div>
                            <div class="cs-btn-group">
                                <a href="${API_BASE}/history/${encodeURIComponent(h.id)}/image?download=1" class="cs-btn cs-btn-secondary cs-btn-sm">下载原图</a>
                            </div>
                        </div>
                    </div>`).join('') : `<div class="cs-empty-state">暂无渲染历史</div>`;
            }
        } catch (err) {
            state.jobPollFailures = (state.jobPollFailures || 0) + 1;
            if (state.jobPollFailures >= 3) {
                stopJobPolling();
            }
            showNotice('error', '加载任务历史失败：' + err.message);
        } finally {
            state.loadingJobs = false;
        }
    }

    async function loadInitialData() {
        setPreviewLoading(true, '正在加载媒体库与配置…');
        setPreviewError('');
        try {
            const [status, catalog, libraries, projects, assets, fonts] = await Promise.all([
                apiRequest('/status'),
                apiRequest('/catalog'),
                apiRequest('/libraries').catch(() => []),
                apiRequest('/projects').catch(() => []),
                apiRequest('/assets').catch(() => []),
                apiRequest('/fonts').catch(() => ({ presets: [], system: [], uploads: [], has_cjk: false })),
            ]);
            state.gatewayReady = Boolean(status && status.gateway_ready);
            state.catalog = catalog || state.catalog;
            state.libraries = Array.isArray(libraries) ? libraries : [];
            state.projects.clear();
            (projects || []).forEach(p => state.projects.set(p.library_id, p));
            state.assets = assets || [];
            state.fonts = fonts || state.fonts;

            const pill = document.getElementById('cs-status-pill');
            if (pill && status) {
                const cjkTag = status.has_cjk_font ? '' : ' · 缺中文字体';
                pill.textContent = (status.gateway_ready
                    ? `${String(status.media_server_type || 'emby').toUpperCase()} 已连接`
                    : '离线预览模式') + cjkTag;
                pill.className = 'cs-pill ' + (!status.has_cjk_font ? 'cs-pill-warn' : (status.gateway_ready ? 'cs-pill-ok' : 'cs-pill-info'));
            }
            renderLibrarySelector();
            renderFontOptions();
            renderBackgroundAssetOptions();
            loadCurrentLibraryCover();

            const savedProj = state.projects.get(state.selectedLibraryId);
            if (savedProj && savedProj.design) {
                state.design = structuredClone(savedProj.design);
            } else {
                const lib = currentLibrary();
                if (lib.name && state.design.title) state.design.title.text = lib.name;
            }
            syncControlsFromDesign();
            await renderPreview();
        } catch (err) {
            setPreviewLoading(false);
            setPreviewError('初始化封面工坊失败：' + (err.message || '未知错误'));
            showNotice('error', '初始化封面工坊失败：' + err.message);
        }
    }

    function bindEvents() {
        document.getElementById('cs-close-btn')?.addEventListener('click', closeModal);
        document.getElementById('cs-notice-close')?.addEventListener('click', hideNotice);
        document.getElementById('cs-refresh-btn')?.addEventListener('click', () => loadInitialData());
        document.getElementById('cs-refresh-posters-btn')?.addEventListener('click', () => renderPreview({ refreshPosters: true }));
        document.getElementById('cs-render-btn')?.addEventListener('click', () => renderPreview());
        document.getElementById('cs-retry-preview-btn')?.addEventListener('click', () => renderPreview());
        document.getElementById('cs-download-btn')?.addEventListener('click', downloadPreview);
        document.getElementById('cs-save-project-btn')?.addEventListener('click', saveProject);
        document.getElementById('cs-reset-project-btn')?.addEventListener('click', resetCurrentProject);
        document.getElementById('cs-clear-posters-btn')?.addEventListener('click', () => {
            state.design.posters.asset_ids = [];
            updatePosterSelectionBadge();
            schedulePreview(80);
            showNotice('info', '已恢复自动拉取媒体库海报');
        });
        document.getElementById('cs-apply-one-btn')?.addEventListener('click', () => triggerGenerate(false));
        document.getElementById('cs-apply-all-btn')?.addEventListener('click', () => triggerGenerate(true));
        document.getElementById('cs-reload-history-btn')?.addEventListener('click', loadJobsHistoryBackups);

        modal.addEventListener('click', e => {
            if (e.target === modal) closeModal();
        });

        modal.querySelectorAll('[data-cs-tab]').forEach(btn => {
            btn.addEventListener('click', () => switchTab(btn.dataset.csTab));
        });

        modal.querySelectorAll('[data-cs-mode]').forEach(btn => {
            btn.addEventListener('click', () => {
                state.design.mode = btn.dataset.csMode;
                syncControlsFromDesign();
                schedulePreview();
            });
        });

        document.getElementById('cs-library-select')?.addEventListener('change', e => {
            state.selectedLibraryId = e.target.value;
            const saved = state.projects.get(state.selectedLibraryId);
            if (saved && saved.design) {
                state.design = structuredClone(saved.design);
            } else {
                const lib = currentLibrary();
                state.design.title.text = lib.name || '精选影库';
            }
            syncControlsFromDesign();
            loadCurrentLibraryCover();
            schedulePreview();
        });

        document.getElementById('cs-animated-toggle')?.addEventListener('change', e => {
            const fmtSel = document.getElementById('cs-format-select');
            if (fmtSel) fmtSel.value = e.target.checked ? 'gif' : 'png';
            readDesignFromControls();
            syncControlsFromDesign();
            schedulePreview();
        });

        document.getElementById('cs-format-select')?.addEventListener('change', e => {
            const anim = document.getElementById('cs-animated-toggle');
            if (anim) anim.checked = e.target.value === 'gif';
            readDesignFromControls();
            syncControlsFromDesign();
            schedulePreview();
        });

        [
            'cs-res-select', 'cs-title-text', 'cs-title-font', 'cs-title-color', 'cs-title-size',
            'cs-title-weight', 'cs-title-spacing', 'cs-title-shadow', 'cs-subtitle-text',
            'cs-subtitle-color', 'cs-subtitle-size', 'cs-badge-text', 'cs-badge-bg',
            'cs-badge-autocount', 'cs-bg-color1', 'cs-bg-color2', 'cs-bg-dir', 'cs-bg-asset',
            'cs-bg-blur', 'cs-bg-brightness', 'cs-overlay-color', 'cs-overlay-opacity',
            'cs-overlay-dir', 'cs-overlay-vignette', 'cs-poster-cols', 'cs-poster-rows',
            'cs-poster-gap', 'cs-poster-radius', 'cs-poster-rotation', 'cs-poster-scale',
            'cs-frames-input', 'cs-fps-input',
        ].forEach(id => {
            const el = document.getElementById(id);
            if (!el) return;
            el.addEventListener('change', () => schedulePreview(160));
            if (el.tagName === 'INPUT' && (el.type === 'text' || el.type === 'number' || el.type === 'color')) {
                el.addEventListener('input', () => schedulePreview(380));
            }
        });

        // Templates save & JSON import
        document.getElementById('cs-template-form')?.addEventListener('submit', async e => {
            e.preventDefault();
            readDesignFromControls();
            const name = document.getElementById('cs-tpl-name')?.value?.trim();
            const description = document.getElementById('cs-tpl-desc')?.value?.trim() || '';
            if (!name) return;
            try {
                await apiRequest('/templates', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ name, description, design: state.design }),
                });
                document.getElementById('cs-tpl-name').value = '';
                document.getElementById('cs-tpl-desc').value = '';
                showNotice('success', `模板「${name}」已保存`);
                loadTemplates();
            } catch (err) {
                showNotice('error', err.message);
            }
        });

        const tplImportInput = document.getElementById('cs-template-import-input');
        document.getElementById('cs-template-import-btn')?.addEventListener('click', () => tplImportInput?.click());
        tplImportInput?.addEventListener('change', async () => {
            const file = tplImportInput.files?.[0];
            tplImportInput.value = '';
            if (!file) return;
            try {
                const text = await file.text();
                await apiRequest('/templates/import', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: text,
                });
                showNotice('success', 'JSON 模板导入成功');
                loadTemplates();
            } catch (err) {
                showNotice('error', '导入模板失败：' + err.message);
            }
        });

        // Assets upload & import from media
        const assetInput = document.getElementById('cs-asset-upload-input');
        document.getElementById('cs-asset-upload-btn')?.addEventListener('click', () => assetInput?.click());
        assetInput?.addEventListener('change', async () => {
            const file = assetInput.files?.[0];
            assetInput.value = '';
            if (!file) return;
            const fd = new FormData();
            fd.append('file', file);
            fd.append('category', document.getElementById('cs-asset-category')?.value || 'poster');
            fd.append('library_id', state.selectedLibraryId || '');
            try {
                await apiRequest('/assets', { method: 'POST', body: fd });
                showNotice('success', '素材上传成功');
                loadAssets();
            } catch (err) {
                showNotice('error', '上传素材失败：' + err.message);
            }
        });

        document.getElementById('cs-asset-import-media-btn')?.addEventListener('click', async () => {
            try {
                const imported = await apiRequest('/assets/import-media', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ library_id: state.selectedLibraryId, limit: 8 }),
                });
                showNotice('success', `已从媒体库拉取 ${(imported || []).length} 张海报素材`);
                loadAssets();
            } catch (err) {
                showNotice('error', '拉取媒体海报失败：' + err.message);
            }
        });

        // Fonts upload
        const fontInput = document.getElementById('cs-font-upload-input');
        document.getElementById('cs-font-upload-btn')?.addEventListener('click', () => fontInput?.click());
        fontInput?.addEventListener('change', async () => {
            const file = fontInput.files?.[0];
            fontInput.value = '';
            if (!file) return;
            const fd = new FormData();
            fd.append('file', file);
            try {
                await apiRequest('/fonts', { method: 'POST', body: fd });
                showNotice('success', '自定义字体上传成功');
                loadFonts();
            } catch (err) {
                showNotice('error', '字体上传失败：' + err.message);
            }
        });

        // Schedules create & preset chips
        modal.querySelectorAll('[data-cs-cron]').forEach(btn => {
            btn.addEventListener('click', () => {
                const el = document.getElementById('cs-sched-cron');
                if (el) el.value = btn.dataset.csCron;
            });
        });

        document.getElementById('cs-schedule-form')?.addEventListener('submit', async e => {
            e.preventDefault();
            const name = document.getElementById('cs-sched-name')?.value?.trim();
            const cronExpr = document.getElementById('cs-sched-cron')?.value?.trim();
            const applyToServer = Boolean(document.getElementById('cs-sched-apply')?.checked);
            const scope = document.getElementById('cs-sched-scope')?.value || 'all';
            const libraryIds = (scope === 'current' && state.selectedLibraryId && state.selectedLibraryId !== 'preview-offline')
                ? [state.selectedLibraryId]
                : [];
            if (!name || !cronExpr) return;
            try {
                await apiRequest('/schedules', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ name, cron_expr: cronExpr, library_ids: libraryIds, apply_to_server: applyToServer, enabled: true }),
                });
                document.getElementById('cs-sched-name').value = '';
                showNotice('success', '定时封面刷新任务已添加');
                loadSchedules();
            } catch (err) {
                showNotice('error', '添加定时任务失败：' + err.message);
            }
        });

        document.addEventListener('keydown', e => {
            if (e.key === 'Escape' && !modal.classList.contains('hidden')) closeModal();
        });
    }

    async function openModal() {
        modal.classList.remove('hidden');
        document.body?.classList?.add('cs-panel-open');
        hideNotice();
        switchTab('studio');
        await loadInitialData();
    }

    function closeModal() {
        clearTimeout(state.previewTimer);
        state.previewTimer = null;
        stopJobPolling();
        state.previewSeq++;
        clearPreviewImageCleanup();
        if (state.previewAbortController) {
            try { state.previewAbortController.abort(); } catch (_) {}
            state.previewAbortController = null;
        }
        state.rendering = false;
        setPreviewLoading(false);
        modal.classList.add('hidden');
        document.body?.classList?.remove('cs-panel-open');
    }

    bindEvents();
    window.CoverStudioPanel = Object.freeze({ open: openModal, close: closeModal, switchTab, renderPreview, state });
    window.PluginPanelLoader?.register('cover_studio', { open: openModal });
})();
