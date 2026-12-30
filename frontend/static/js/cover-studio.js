(() => {
    'use strict';

    const API_BASE = '/api/plugins/cover_studio';
    const modal = document.getElementById('cover-studio-modal');
    if (!modal) return;

    const COLOR_FIELD_IDS = [
        'cs-title-color',
        'cs-subtitle-color',
        'cs-badge-bg',
        'cs-bg-color1',
        'cs-bg-color2',
        'cs-overlay-color',
        'cs-accent-color',
    ];

    const MOTION_PRESETS = Object.freeze({
        smooth: { frames: 18, fps: 12 },
        balanced: { frames: 16, fps: 10 },
        light: { frames: 10, fps: 8 },
    });

    const state = {
        activeTab: 'studio',
        activeInspector: 'motion',
        stageView: 'preview',
        fbzStaticOptOut: false,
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
        previewMime: 'image/gif',
        previewStats: { width: 768, height: 432, frames: 12, sizeBytes: 0, mime: 'image/gif' },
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

    function defaultLayers() {
        return [
            { id: 'background', kind: 'background', visible: true },
            { id: 'posters', kind: 'posters', visible: true },
            { id: 'overlay', kind: 'overlay', visible: true },
            { id: 'badge', kind: 'badge', visible: true },
            { id: 'title', kind: 'title', visible: true },
            { id: 'subtitle', kind: 'subtitle', visible: true },
        ];
    }

    function defaultDesign() {
        return {
            version: 1,
            mode: 'fbz',
            fbz_style: 'fbz_imax',
            theme_id: 'curated:cinema-gold',
            layout: 'poster-wall',
            width: 1920,
            height: 1080,
            format: 'gif',
            animated: true,
            resolution: '720p',
            frames: 16,
            fps: 10,
            anim_duration: 12,
            reduce_colors: 'medium',
            color_mode: 'auto',
            accent_color: '#58dda3',
            color_ratio: 0.8,
            title_offset_y: 0,
            background: { color: '#0f172a', color2: '#1e1b4b', direction: 'diagonal', asset_id: '', blur: 12, brightness: 1.0 },
            posters: { asset_ids: [], columns: 3, rows: 2, gap: 22, radius: 20, rotation: -10, scale: 1.0, offset_x: 0, offset_y: 0, opacity: 0.96 },
            overlay: { color: '#090b14', opacity: 0.62, direction: 'left', vignette: 0.42 },
            title: { text: '精选影库', font: 'auto', size: 124, x: 0.07, y: 0.46, color: '#ffffff', weight: 800, letter_spacing: 2, shadow: 0.75, align: 'left', visible: true },
            subtitle: { text: 'CINEMA COLLECTION', font: 'wide', size: 38, x: 0.072, y: 0.59, color: '#cbd5e1', weight: 600, letter_spacing: 6, shadow: 0.5, align: 'left', visible: true },
            badge: { text: 'MEDIAHUB', auto_count: true, font: 'stream', size: 28, color: '#ffffff', bg_color: '#6366f1', radius: 999, visible: true },
            layers: defaultLayers(),
        };
    }

    function ensureDesignShape(d) {
        const def = defaultDesign();
        const out = d || def;
        out.background = { ...def.background, ...(out.background || {}) };
        out.posters = { ...def.posters, ...(out.posters || {}) };
        if (!Array.isArray(out.posters.asset_ids)) out.posters.asset_ids = [];
        out.overlay = { ...def.overlay, ...(out.overlay || {}) };
        out.title = { ...def.title, ...(out.title || {}) };
        out.subtitle = { ...def.subtitle, ...(out.subtitle || {}) };
        out.badge = { ...def.badge, ...(out.badge || {}) };
        if (!Array.isArray(out.layers) || out.layers.length === 0) {
            out.layers = defaultLayers();
        }
        return out;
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

    function switchInspectorTab(pane) {
        state.activeInspector = pane || 'motion';
        modal.querySelectorAll('[data-cs-inspector]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csInspector === state.activeInspector);
        });
        modal.querySelectorAll('[data-cs-inspector-pane]').forEach(el => {
            el.classList.toggle('hidden', el.dataset.csInspectorPane !== state.activeInspector);
        });
        if (state.activeInspector === 'layers') {
            renderQuickPosterStrip();
        }
    }

    function switchStageView(view) {
        state.stageView = view === 'current' ? 'current' : 'preview';
        modal.querySelectorAll('[data-cs-stage-view]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csStageView === state.stageView);
        });
        const curStage = document.getElementById('cs-current-cover-stage');
        if (curStage) {
            curStage.classList.toggle('hidden', state.stageView !== 'current');
        }
    }

    function updateMotionStatusPill(stats) {
        const dot = document.getElementById('cs-motion-dot');
        const txt = document.getElementById('cs-motion-pill-text');
        if (!dot || !txt) return;
        const d = state.design;
        const isGif = Boolean(d.animated || d.format === 'gif');
        dot.classList.toggle('is-live', isGif);
        const s = stats || state.previewStats || {};
        if (isGif) {
            const frames = Number(s.frames > 1 ? s.frames : (d.frames || 16));
            const fps = Number(d.fps || 10);
            const sizePart = s.sizeBytes > 0 ? ` · ${formatBytes(s.sizeBytes)}` : '';
            txt.textContent = `动态 GIF 播放中 · ${frames}帧 · ${fps}fps${sizePart}`;
        } else {
            const fmt = String(d.format || 'png').toUpperCase();
            const dims = s.width && s.height ? `${s.width}×${s.height}` : `${d.width}×${d.height}`;
            const sizePart = s.sizeBytes > 0 ? ` · ${formatBytes(s.sizeBytes)}` : '';
            txt.textContent = `静态 ${fmt} · ${dims}${sizePart}`;
        }
    }

    function updateColorPillUI(inputId, hexValue) {
        const hex = String(hexValue || '#000000').trim().toUpperCase();
        const swatch = document.getElementById(`${inputId}-swatch`);
        const label = document.getElementById(`${inputId}-hex`);
        if (swatch) swatch.style.background = hex;
        if (label) label.textContent = hex;
    }

    function updateSliderReadouts() {
        const setTxt = (id, text) => {
            const el = document.getElementById(id);
            if (el) el.textContent = text;
        };
        const num = (id, fb) => {
            const v = Number(document.getElementById(id)?.value);
            return Number.isFinite(v) ? v : fb;
        };
        setTxt('cs-frames-val', `${Math.round(num('cs-frames-input', 16))} 帧`);
        setTxt('cs-fps-val', `${Math.round(num('cs-fps-input', 10))} FPS`);
        setTxt('cs-anim-duration-val', `${Math.round(num('cs-anim-duration', 12))} 秒`);
        setTxt('cs-title-offset-y-val', `${Math.round(num('cs-title-offset-y', 0))} px`);
        setTxt('cs-color-ratio-val', `${Math.round(num('cs-color-ratio', 0.8) * 100)}%`);
        setTxt('cs-poster-radius-val', `${Math.round(num('cs-poster-radius', 20))} px`);
        setTxt('cs-poster-opacity-val', `${Math.round(num('cs-poster-opacity', 0.96) * 100)}%`);
        setTxt('cs-poster-gap-val', `${Math.round(num('cs-poster-gap', 22))} px`);
        setTxt('cs-poster-scale-val', `${num('cs-poster-scale', 1.0).toFixed(2)}×`);
        setTxt('cs-poster-cols-val', `${Math.round(num('cs-poster-cols', 3))} 列`);
        setTxt('cs-poster-rows-val', `${Math.round(num('cs-poster-rows', 2))} 行`);
        setTxt('cs-poster-rotation-val', `${Math.round(num('cs-poster-rotation', -10))}°`);
        setTxt('cs-title-size-val', `${Math.round(num('cs-title-size', 124))} px`);
        setTxt('cs-subtitle-size-val', `${Math.round(num('cs-subtitle-size', 38))} px`);
        setTxt('cs-title-spacing-val', `${num('cs-title-spacing', 2).toFixed(1)}`);
        setTxt('cs-title-shadow-val', `${num('cs-title-shadow', 0.75).toFixed(2)}`);
        setTxt('cs-bg-blur-val', `${Math.round(num('cs-bg-blur', 12))} px`);
        setTxt('cs-bg-brightness-val', `${num('cs-bg-brightness', 1.0).toFixed(2)}×`);
        setTxt('cs-overlay-opacity-val', `${Math.round(num('cs-overlay-opacity', 0.62) * 100)}%`);
        setTxt('cs-overlay-vignette-val', `${Math.round(num('cs-overlay-vignette', 0.42) * 100)}%`);

        const f = Math.round(num('cs-frames-input', 16));
        const fps = Math.round(num('cs-fps-input', 10));
        modal.querySelectorAll('[data-cs-motion-preset]').forEach(btn => {
            const p = MOTION_PRESETS[btn.dataset.csMotionPreset];
            btn.classList.toggle('is-active', Boolean(p && p.frames === f && p.fps === fps));
        });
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
        const layerClearBtn = document.getElementById('cs-layers-clear-posters-btn');
        const hint = document.getElementById('cs-layers-poster-hint');
        if (pill) {
            pill.textContent = ids.length > 0 ? `自选 ${ids.length} 张海报` : '自动海报';
            pill.className = 'cs-pill ' + (ids.length > 0 ? 'cs-pill-ok' : 'cs-pill-info');
        }
        if (clearBtn) clearBtn.classList.toggle('hidden', ids.length === 0);
        if (layerClearBtn) layerClearBtn.classList.toggle('hidden', ids.length === 0);
        if (hint) {
            hint.textContent = ids.length > 0
                ? `已自选 ${ids.length} 张海报入槽；点击下方缩略图可增删，或一键恢复自动拉取。`
                : '默认自动拉取当前媒体库海报；也可点击下方已上传素材一键入槽。';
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
            empty.classList.remove('hidden');
            if (subEl) subEl.textContent = state.gatewayReady ? '应用新封面时将自动备份旧封面' : '离线预览模式 · 仅本地预览与下载';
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
                    empty.classList.remove('hidden');
                }
            };
            img.onerror = () => {
                if (loadSeq !== state.coverLoadSeq) return;
                img.classList.add('hidden');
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

    function getLayerVisible(kind) {
        const layers = Array.isArray(state.design.layers) ? state.design.layers : defaultLayers();
        const found = layers.find(l => String(l.kind || '').toLowerCase() === kind);
        return found ? found.visible !== false : true;
    }

    function setLayerVisible(kind, visible) {
        if (!Array.isArray(state.design.layers) || state.design.layers.length === 0) {
            state.design.layers = defaultLayers();
        }
        const found = state.design.layers.find(l => String(l.kind || '').toLowerCase() === kind);
        if (found) found.visible = Boolean(visible);
        else state.design.layers.push({ id: kind, kind, visible: Boolean(visible) });
    }

    function syncControlsFromDesign() {
        const d = ensureDesignShape(state.design);
        state.design = d;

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
        setVal('cs-poster-opacity', d.posters?.opacity ?? 0.96);
        setVal('cs-frames-input', d.frames || 16);
        setVal('cs-fps-input', d.fps || 10);
        setVal('cs-anim-duration', d.anim_duration || 12);
        setVal('cs-reduce-colors', d.reduce_colors || 'medium');
        setVal('cs-color-mode', d.color_mode || 'auto');
        setVal('cs-accent-color', d.accent_color || '#58dda3');
        setVal('cs-color-ratio', d.color_ratio ?? 0.8);
        setVal('cs-title-offset-y', d.title_offset_y ?? 0);

        setVal('cs-layer-title', d.title?.visible !== false && getLayerVisible('title'));
        setVal('cs-layer-subtitle', d.subtitle?.visible !== false && getLayerVisible('subtitle'));
        setVal('cs-layer-badge', d.badge?.visible !== false && getLayerVisible('badge'));
        setVal('cs-layer-posters', getLayerVisible('posters'));
        setVal('cs-layer-overlay', getLayerVisible('overlay'));

        // Sync segmented controls
        modal.querySelectorAll('[data-cs-weight]').forEach(btn => {
            btn.classList.toggle('is-active', Number(btn.dataset.csWeight) === Number(d.title?.weight || 800));
        });
        modal.querySelectorAll('[data-cs-bg-dir]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csBgDir === (d.background?.direction || 'diagonal'));
        });
        modal.querySelectorAll('[data-cs-overlay-dir]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csOverlayDir === (d.overlay?.direction || 'left'));
        });
        modal.querySelectorAll('[data-cs-reduce-colors]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csReduceColors === (d.reduce_colors || 'medium'));
        });
        modal.querySelectorAll('[data-cs-color-mode]').forEach(btn => {
            btn.classList.toggle('is-active', btn.dataset.csColorMode === (d.color_mode || 'auto'));
        });

        // Sync color swatch capsules
        COLOR_FIELD_IDS.forEach(id => {
            const el = document.getElementById(id);
            if (el) updateColorPillUI(id, el.value);
        });

        const isAnim = Boolean(d.animated || d.format === 'gif');
        ['cs-res-select', 'cs-frames-input', 'cs-fps-input', 'cs-anim-duration'].forEach(id => {
            const el = document.getElementById(id);
            if (!el) return;
            el.disabled = !isAnim;
            el.closest?.('.cs-slider-field, .cs-field')?.classList?.toggle('cs-is-dimmed', !isAnim);
        });
        modal.querySelectorAll('[data-cs-motion-preset], [data-cs-reduce-colors]').forEach(btn => {
            btn.disabled = !isAnim;
        });

        updateSliderReadouts();
        updateMotionStatusPill();
        updatePosterSelectionBadge();
        renderPickers();
    }

    function readDesignFromControls() {
        const d = ensureDesignShape(state.design);
        state.design = d;
        const val = id => document.getElementById(id)?.value ?? '';
        const num = (id, fb) => {
            const el = document.getElementById(id);
            if (!el) return fb;
            const n = Number(el.value);
            return Number.isFinite(n) ? n : fb;
        };
        const chk = (id, fb = false) => {
            const el = document.getElementById(id);
            return el ? Boolean(el.checked) : fb;
        };

        const animEl = document.getElementById('cs-animated-toggle');
        const fmtEl = document.getElementById('cs-format-select');
        if (animEl) {
            d.animated = Boolean(animEl.checked);
        }
        if (fmtEl && fmtEl.value) {
            d.format = d.animated ? 'gif' : fmtEl.value;
            if (d.format === 'gif') d.animated = true;
        } else {
            d.format = d.animated ? 'gif' : (d.format || 'png');
        }
        d.resolution = val('cs-res-select') || d.resolution || '720p';
        d.frames = num('cs-frames-input', d.frames || 16);
        d.fps = num('cs-fps-input', d.fps || 10);
        d.anim_duration = num('cs-anim-duration', d.anim_duration || 12);
        if (document.getElementById('cs-reduce-colors')) d.reduce_colors = val('cs-reduce-colors') || 'medium';
        if (document.getElementById('cs-color-mode')) d.color_mode = val('cs-color-mode') || 'auto';
        if (document.getElementById('cs-accent-color')) d.accent_color = val('cs-accent-color') || '#58dda3';
        d.color_ratio = num('cs-color-ratio', d.color_ratio ?? 0.8);
        d.title_offset_y = num('cs-title-offset-y', d.title_offset_y ?? 0);

        if (document.getElementById('cs-title-text')) d.title.text = val('cs-title-text');
        if (document.getElementById('cs-title-font')) d.title.font = val('cs-title-font') || 'auto';
        if (document.getElementById('cs-title-color')) d.title.color = val('cs-title-color') || '#ffffff';
        d.title.size = num('cs-title-size', d.title.size || 124);
        d.title.weight = num('cs-title-weight', d.title.weight || 800);
        d.title.letter_spacing = num('cs-title-spacing', d.title.letter_spacing ?? 2);
        d.title.shadow = num('cs-title-shadow', d.title.shadow ?? 0.75);
        d.title.visible = chk('cs-layer-title', d.title.visible !== false);

        if (document.getElementById('cs-subtitle-text')) d.subtitle.text = val('cs-subtitle-text');
        if (document.getElementById('cs-subtitle-color')) d.subtitle.color = val('cs-subtitle-color') || '#cbd5e1';
        d.subtitle.size = num('cs-subtitle-size', d.subtitle.size || 38);
        d.subtitle.visible = chk('cs-layer-subtitle', d.subtitle.visible !== false);

        if (document.getElementById('cs-badge-text')) d.badge.text = val('cs-badge-text');
        if (document.getElementById('cs-badge-bg')) d.badge.bg_color = val('cs-badge-bg') || '#6366f1';
        d.badge.auto_count = chk('cs-badge-autocount', d.badge.auto_count !== false);
        d.badge.visible = chk('cs-layer-badge', d.badge.visible !== false);

        if (document.getElementById('cs-bg-color1')) d.background.color = val('cs-bg-color1') || '#0f172a';
        if (document.getElementById('cs-bg-color2')) d.background.color2 = val('cs-bg-color2') || '#1e1b4b';
        if (document.getElementById('cs-bg-dir')) d.background.direction = val('cs-bg-dir') || 'diagonal';
        if (document.getElementById('cs-bg-asset')) d.background.asset_id = val('cs-bg-asset') || '';
        d.background.blur = num('cs-bg-blur', d.background.blur ?? 12);
        d.background.brightness = num('cs-bg-brightness', d.background.brightness ?? 1.0);

        if (document.getElementById('cs-overlay-color')) d.overlay.color = val('cs-overlay-color') || '#090b14';
        d.overlay.opacity = num('cs-overlay-opacity', d.overlay.opacity ?? 0.62);
        if (document.getElementById('cs-overlay-dir')) d.overlay.direction = val('cs-overlay-dir') || 'left';
        d.overlay.vignette = num('cs-overlay-vignette', d.overlay.vignette ?? 0.42);

        d.posters.columns = num('cs-poster-cols', d.posters.columns || 3);
        d.posters.rows = num('cs-poster-rows', d.posters.rows || 2);
        d.posters.gap = num('cs-poster-gap', d.posters.gap ?? 22);
        d.posters.radius = num('cs-poster-radius', d.posters.radius ?? 20);
        d.posters.rotation = num('cs-poster-rotation', d.posters.rotation ?? -10);
        d.posters.scale = num('cs-poster-scale', d.posters.scale ?? 1.0);
        d.posters.opacity = num('cs-poster-opacity', d.posters.opacity ?? 0.96);

        setLayerVisible('title', d.title.visible);
        setLayerVisible('subtitle', d.subtitle.visible);
        setLayerVisible('badge', d.badge.visible);
        setLayerVisible('posters', chk('cs-layer-posters', getLayerVisible('posters')));
        setLayerVisible('overlay', chk('cs-layer-overlay', getLayerVisible('overlay')));
    }

    function renderFBZPreviewMarkup(st) {
        const src = `${API_BASE}/fbz-previews/${encodeURIComponent(st.id)}?v=cover-studio-v4`;
        return `<div class="cs-diorama">
            <img class="cs-fbz-preview-gif" src="${src}" alt="${escapeHtml(st.name)}" loading="lazy" decoding="async">
            <span class="cs-fbz-preview-fallback hidden">${escapeHtml(st.name)}</span>
        </div>`;
    }

    function renderSubXLayoutThumb(layoutId) {
        switch (layoutId) {
            case 'diagonal':
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:14%;top:10%;width:16%;height:78%;transform:rotate(-12deg)"></span><span class="cs-lt-block" style="right:34%;top:16%;width:16%;height:78%;transform:rotate(-12deg);opacity:.72"></span></div>`;
            case 'fan':
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:26%;top:22%;width:16%;height:60%;transform:rotate(-18deg);opacity:.65"></span><span class="cs-lt-block" style="right:18%;top:16%;width:16%;height:64%"></span><span class="cs-lt-block" style="right:10%;top:22%;width:16%;height:60%;transform:rotate(18deg);opacity:.78"></span></div>`;
            case 'stack':
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:12%;top:18%;width:22%;height:64%;opacity:.45"></span><span class="cs-lt-block" style="right:20%;top:15%;width:22%;height:68%;opacity:.72"></span><span class="cs-lt-block" style="right:28%;top:12%;width:22%;height:72%"></span></div>`;
            case 'minimal':
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:14%;top:14%;width:26%;height:72%"></span></div>`;
            case 'filmstrip':
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:6%;top:22%;width:52%;height:56%;opacity:.35"></span><span class="cs-lt-block" style="right:36%;top:30%;width:18%;height:40%"></span><span class="cs-lt-block" style="right:14%;top:30%;width:18%;height:40%"></span></div>`;
            case 'spotlight':
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:32%;top:24%;width:14%;height:52%;opacity:.6"></span><span class="cs-lt-block" style="right:18%;top:14%;width:20%;height:72%"></span><span class="cs-lt-block" style="right:8%;top:24%;width:14%;height:52%;opacity:.6"></span></div>`;
            case 'banner':
                return `<div class="cs-layout-thumb"><span class="cs-lt-block" style="left:8%;top:10%;width:25%;height:52%"></span><span class="cs-lt-block" style="left:37%;top:10%;width:26%;height:52%;opacity:.82"></span><span class="cs-lt-block" style="left:67%;top:10%;width:25%;height:52%;opacity:.65"></span><span class="cs-lt-bar" style="top:76%;left:10%;width:44%"></span></div>`;
            default: // poster-wall
                return `<div class="cs-layout-thumb"><span class="cs-lt-bar"></span><span class="cs-lt-block" style="right:34%;top:10%;width:15%;height:36%"></span><span class="cs-lt-block" style="right:34%;top:52%;width:15%;height:36%;opacity:.75"></span><span class="cs-lt-block" style="right:14%;top:16%;width:15%;height:36%;opacity:.85"></span><span class="cs-lt-block" style="right:14%;top:58%;width:15%;height:36%;opacity:.6"></span></div>`;
        }
    }

    function renderPickers() {
        const fbzGrid = document.getElementById('cs-fbz-grid');
        if (fbzGrid) {
            const fbzStyles = state.catalog.fbz_styles || [];
            const fbzKey = fbzStyles.map(st => `${st.id}:${st.name}:${st.slots || 4}`).join('|');
            if (!fbzGrid.dataset || fbzGrid.dataset.renderedKey !== fbzKey || !fbzGrid.innerHTML) {
                fbzGrid.innerHTML = fbzStyles.map(st => `
                <button type="button" data-cs-fbz="${escapeHtml(st.id)}" class="cs-diorama-card ${state.design.fbz_style === st.id ? 'is-selected' : ''}" title="${escapeHtml(st.description)}">
                    ${renderFBZPreviewMarkup(st)}
                    <div class="cs-diorama-meta">
                        <div class="cs-style-head">
                            <span class="cs-style-name">${escapeHtml(st.name)}</span>
                            <span class="cs-style-tag">${Number(st.slots || 4)} 槽</span>
                        </div>
                        <div class="cs-style-desc">${escapeHtml(st.description)}</div>
                    </div>
                </button>`).join('');
                if (fbzGrid.dataset) {
                    fbzGrid.dataset.renderedKey = fbzKey;
                }
                fbzGrid.querySelectorAll('.cs-fbz-preview-gif').forEach(img => {
                    img.addEventListener('error', () => {
                        img.classList.add('hidden');
                        img.parentElement?.querySelector('.cs-fbz-preview-fallback')?.classList.remove('hidden');
                    });
                });
                fbzGrid.querySelectorAll('[data-cs-fbz]').forEach(btn => {
                    btn.addEventListener('click', () => {
                        state.design.mode = 'fbz';
                        state.design.fbz_style = btn.dataset.csFbz;
                        if (!state.fbzStaticOptOut) {
                            state.design.animated = true;
                            state.design.format = 'gif';
                        }
                        switchStageView('preview');
                        syncControlsFromDesign();
                        schedulePreview(80);
                    });
                });
            } else {
                fbzGrid.querySelectorAll('[data-cs-fbz]').forEach(btn => {
                    btn.classList.toggle('is-selected', btn.dataset.csFbz === state.design.fbz_style);
                });
            }
        }

        const layoutGrid = document.getElementById('cs-layout-grid');
        if (layoutGrid) {
            layoutGrid.innerHTML = (state.catalog.subx_layouts || []).map(l => `
                <button type="button" data-cs-layout="${escapeHtml(l.id)}" class="cs-layout-card ${state.design.layout === l.id ? 'is-selected' : ''}" title="${escapeHtml(l.description)}">
                    ${renderSubXLayoutThumb(l.id)}
                    <div class="cs-style-name">${escapeHtml(l.name)}</div>
                </button>`).join('');
            layoutGrid.querySelectorAll('[data-cs-layout]').forEach(btn => {
                btn.addEventListener('click', () => {
                    state.design.mode = 'subx';
                    state.design.layout = btn.dataset.csLayout;
                    switchStageView('preview');
                    syncControlsFromDesign();
                    schedulePreview(100);
                });
            });
        }

        const themeGrid = document.getElementById('cs-theme-grid');
        if (themeGrid) {
            themeGrid.innerHTML = (state.catalog.curated_themes || []).map(th => {
                const dots = (th.preview_hex || []).map(hex => `<span class="cs-swatch-dot" style="background:${escapeHtml(hex)}"></span>`).join('');
                return `
                <button type="button" data-cs-theme="${escapeHtml(th.id)}" class="cs-theme-card ${state.design.theme_id === th.id ? 'is-selected' : ''}" title="${escapeHtml(th.description)}">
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
                    const keepAnim = Boolean(state.design.mode === 'subx' && state.design.animated);
                    state.design = ensureDesignShape(structuredClone(found.design));
                    if (keepTitle) state.design.title.text = keepTitle;
                    if (keepSub) state.design.subtitle.text = keepSub;
                    state.design.mode = 'subx';
                    state.design.theme_id = found.id;
                    state.design.animated = keepAnim;
                    state.design.format = keepAnim ? 'gif' : 'png';
                    switchStageView('preview');
                    syncControlsFromDesign();
                    schedulePreview(100);
                });
            });
        }
    }

    function renderQuickPosterStrip() {
        const strip = document.getElementById('cs-quick-poster-strip');
        if (!strip) return;
        const posterAssets = (state.assets || []).filter(a => a.category !== 'background').slice(0, 12);
        if (!posterAssets.length) {
            strip.innerHTML = `<div class="cs-empty-state cs-span-full">暂无已入库素材，可前往「素材库」上传或拉取当前库海报</div>`;
            return;
        }
        const selected = new Set(Array.isArray(state.design.posters?.asset_ids) ? state.design.posters.asset_ids : []);
        strip.innerHTML = posterAssets.map(a => {
            const on = selected.has(a.id);
            return `
            <button type="button" data-cs-quick-poster="${escapeHtml(a.id)}" class="cs-quick-poster-item ${on ? 'is-selected' : ''}" title="${escapeHtml(a.name)}">
                <img class="cs-quick-poster-img" src="${API_BASE}/assets/${encodeURIComponent(a.id)}" alt="${escapeHtml(a.name)}" loading="lazy">
                ${on ? `<span class="cs-quick-poster-check"><i class="fa-solid fa-check"></i></span>` : ''}
            </button>`;
        }).join('');
        strip.querySelectorAll('[data-cs-quick-poster]').forEach(btn => {
            btn.addEventListener('click', () => {
                const id = btn.dataset.csQuickPoster;
                const cur = Array.isArray(state.design.posters.asset_ids) ? [...state.design.posters.asset_ids] : [];
                const idx = cur.indexOf(id);
                if (idx >= 0) cur.splice(idx, 1);
                else cur.push(id);
                state.design.posters.asset_ids = cur;
                updatePosterSelectionBadge();
                renderQuickPosterStrip();
                schedulePreview(120);
            });
        });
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
            state.previewStats = {
                width: Number(w) || state.design.width,
                height: Number(h) || state.design.height,
                frames: Number(f) || 1,
                sizeBytes,
                mime: nextMime,
            };
            committedObjectUrl = true;
            if (prevObjectUrl && prevObjectUrl !== nextObjectUrl) {
                try { URL.revokeObjectURL(prevObjectUrl); } catch (_) {}
            }

            updateMotionStatusPill(state.previewStats);

            if (meta) {
                const srcLabel = formatPosterSourceLabel(posterSource, posterCount);
                const fmtTag = nextMime.includes('gif') ? 'GIF' : (nextMime.includes('jpeg') ? 'JPEG' : 'PNG');
                const parts = [
                    state.design.mode.toUpperCase(),
                    fmtTag,
                    `${w}×${h}`,
                    `${f} 帧`,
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
                ? `预览渲染超时（>${Math.round(timeoutMs / 1000)}s），请尝试降低帧数或切换静态格式重试`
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
            state.fbzStaticOptOut = false;
            state.design = defaultDesign();
            if (lib.name) state.design.title.text = lib.name;
            syncControlsFromDesign();
            renderQuickPosterStrip();
            await renderPreview();
            showNotice('success', `已重置「${lib.name}」为默认 FBZ 动态 GIF 封面设计`);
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
                    state.design = ensureDesignShape(structuredClone(tpl.design));
                    state.fbzStaticOptOut = state.design.mode === 'fbz' && !state.design.animated;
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
            renderQuickPosterStrip();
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
        setPreviewLoading(true, '正在加载媒体库与动态封面引擎…');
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
                state.design = ensureDesignShape(structuredClone(savedProj.design));
                state.fbzStaticOptOut = state.design.mode === 'fbz' && !state.design.animated;
            } else {
                state.fbzStaticOptOut = false;
                state.design = defaultDesign();
                const lib = currentLibrary();
                if (lib.name && state.design.title) state.design.title.text = lib.name;
            }
            syncControlsFromDesign();
            renderQuickPosterStrip();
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
        document.getElementById('cs-refresh-posters-btn')?.addEventListener('click', () => {
            switchStageView('preview');
            renderPreview({ refreshPosters: true });
        });
        document.getElementById('cs-layers-refresh-posters-btn')?.addEventListener('click', () => {
            switchStageView('preview');
            renderPreview({ refreshPosters: true });
        });
        document.getElementById('cs-goto-assets-btn')?.addEventListener('click', () => switchTab('assets'));
        document.getElementById('cs-render-btn')?.addEventListener('click', () => {
            switchStageView('preview');
            renderPreview();
        });
        document.getElementById('cs-retry-preview-btn')?.addEventListener('click', () => renderPreview());
        document.getElementById('cs-download-btn')?.addEventListener('click', downloadPreview);
        document.getElementById('cs-save-project-btn')?.addEventListener('click', saveProject);
        document.getElementById('cs-reset-project-btn')?.addEventListener('click', resetCurrentProject);

        const clearCustomPosters = () => {
            state.design.posters.asset_ids = [];
            updatePosterSelectionBadge();
            renderQuickPosterStrip();
            schedulePreview(80);
            showNotice('info', '已恢复自动拉取媒体库海报');
        };
        document.getElementById('cs-clear-posters-btn')?.addEventListener('click', clearCustomPosters);
        document.getElementById('cs-layers-clear-posters-btn')?.addEventListener('click', clearCustomPosters);

        document.getElementById('cs-apply-one-btn')?.addEventListener('click', () => triggerGenerate(false));
        document.getElementById('cs-apply-all-btn')?.addEventListener('click', () => triggerGenerate(true));
        document.getElementById('cs-reload-history-btn')?.addEventListener('click', loadJobsHistoryBackups);

        modal.addEventListener('click', e => {
            if (e.target === modal) closeModal();
        });

        modal.querySelectorAll('[data-cs-tab]').forEach(btn => {
            btn.addEventListener('click', () => switchTab(btn.dataset.csTab));
        });

        modal.querySelectorAll('[data-cs-inspector]').forEach(btn => {
            btn.addEventListener('click', () => switchInspectorTab(btn.dataset.csInspector));
        });

        modal.querySelectorAll('[data-cs-stage-view]').forEach(btn => {
            btn.addEventListener('click', () => switchStageView(btn.dataset.csStageView));
        });

        modal.querySelectorAll('[data-cs-mode]').forEach(btn => {
            btn.addEventListener('click', () => {
                const nextMode = btn.dataset.csMode;
                if (nextMode === state.design.mode) return;
                state.design.mode = nextMode;
                if (nextMode === 'fbz') {
                    if (!state.fbzStaticOptOut) {
                        state.design.animated = true;
                        state.design.format = 'gif';
                    }
                } else {
                    state.design.animated = false;
                    state.design.format = 'png';
                }
                switchStageView('preview');
                syncControlsFromDesign();
                schedulePreview(80);
            });
        });

        document.getElementById('cs-library-select')?.addEventListener('change', e => {
            state.selectedLibraryId = e.target.value;
            const saved = state.projects.get(state.selectedLibraryId);
            if (saved && saved.design) {
                state.design = ensureDesignShape(structuredClone(saved.design));
                state.fbzStaticOptOut = state.design.mode === 'fbz' && !state.design.animated;
            } else {
                state.fbzStaticOptOut = false;
                state.design = defaultDesign();
                const lib = currentLibrary();
                state.design.title.text = lib.name || '精选影库';
            }
            syncControlsFromDesign();
            renderQuickPosterStrip();
            loadCurrentLibraryCover();
            schedulePreview(80);
        });

        document.getElementById('cs-animated-toggle')?.addEventListener('change', e => {
            const on = Boolean(e.target.checked);
            if (state.design.mode === 'fbz') {
                state.fbzStaticOptOut = !on;
            }
            const fmtSel = document.getElementById('cs-format-select');
            if (fmtSel) fmtSel.value = on ? 'gif' : 'png';
            readDesignFromControls();
            syncControlsFromDesign();
            schedulePreview(80);
        });

        document.getElementById('cs-format-select')?.addEventListener('change', e => {
            const isGif = e.target.value === 'gif';
            if (state.design.mode === 'fbz') {
                state.fbzStaticOptOut = !isGif;
            }
            const anim = document.getElementById('cs-animated-toggle');
            if (anim) anim.checked = isGif;
            readDesignFromControls();
            syncControlsFromDesign();
            schedulePreview(80);
        });

        // Motion rhythm presets
        modal.querySelectorAll('[data-cs-motion-preset]').forEach(btn => {
            btn.addEventListener('click', () => {
                const preset = MOTION_PRESETS[btn.dataset.csMotionPreset];
                if (!preset) return;
                state.design.animated = true;
                state.design.format = 'gif';
                state.fbzStaticOptOut = false;
                state.design.frames = preset.frames;
                state.design.fps = preset.fps;
                syncControlsFromDesign();
                schedulePreview(100);
            });
        });

        // Weight segmented controls
        modal.querySelectorAll('[data-cs-weight]').forEach(btn => {
            btn.addEventListener('click', () => {
                const w = Number(btn.dataset.csWeight) || 800;
                state.design.title.weight = w;
                syncControlsFromDesign();
                schedulePreview(140);
            });
        });

        // Background gradient presets
        modal.querySelectorAll('[data-cs-bg-preset]').forEach(btn => {
            btn.addEventListener('click', () => {
                if (btn.dataset.csC1) state.design.background.color = btn.dataset.csC1;
                if (btn.dataset.csC2) state.design.background.color2 = btn.dataset.csC2;
                syncControlsFromDesign();
                schedulePreview(120);
            });
        });

        // Gradient & overlay direction segmented buttons
        modal.querySelectorAll('[data-cs-bg-dir]').forEach(btn => {
            btn.addEventListener('click', () => {
                state.design.background.direction = btn.dataset.csBgDir || 'diagonal';
                syncControlsFromDesign();
                schedulePreview(120);
            });
        });

        modal.querySelectorAll('[data-cs-overlay-dir]').forEach(btn => {
            btn.addEventListener('click', () => {
                state.design.overlay.direction = btn.dataset.csOverlayDir || 'left';
                syncControlsFromDesign();
                schedulePreview(120);
            });
        });

        modal.querySelectorAll('[data-cs-reduce-colors]').forEach(btn => {
            btn.addEventListener('click', () => {
                state.design.reduce_colors = btn.dataset.csReduceColors || 'medium';
                syncControlsFromDesign();
                schedulePreview(120);
            });
        });

        modal.querySelectorAll('[data-cs-color-mode]').forEach(btn => {
            btn.addEventListener('click', () => {
                state.design.color_mode = btn.dataset.csColorMode || 'auto';
                syncControlsFromDesign();
                schedulePreview(120);
            });
        });

        // Quick color swatch dots
        modal.querySelectorAll('[data-cs-swatch-target]').forEach(btn => {
            btn.addEventListener('click', () => {
                const targetId = btn.dataset.csSwatchTarget;
                const hex = btn.dataset.csSwatchColor;
                const input = document.getElementById(targetId);
                if (!input || !hex) return;
                input.value = hex;
                updateColorPillUI(targetId, hex);
                if (targetId === 'cs-accent-color') {
                    state.design.color_mode = 'custom';
                    const modeEl = document.getElementById('cs-color-mode');
                    if (modeEl) modeEl.value = 'custom';
                }
                readDesignFromControls();
                syncControlsFromDesign();
                schedulePreview(140);
            });
        });

        // Native color inputs synced with pill chip & Hex text
        COLOR_FIELD_IDS.forEach(id => {
            const el = document.getElementById(id);
            if (!el) return;
            const onColor = (delay) => {
                updateColorPillUI(id, el.value);
                if (id === 'cs-accent-color') {
                    state.design.color_mode = 'custom';
                    const modeEl = document.getElementById('cs-color-mode');
                    if (modeEl) modeEl.value = 'custom';
                    modal.querySelectorAll('[data-cs-color-mode]').forEach(btn => {
                        btn.classList.toggle('is-active', btn.dataset.csColorMode === 'custom');
                    });
                }
                readDesignFromControls();
                schedulePreview(delay);
            };
            el.addEventListener('input', () => onColor(280));
            el.addEventListener('change', () => onColor(120));
        });

        // Range sliders with instant numeric capsule feedback
        [
            'cs-frames-input', 'cs-fps-input', 'cs-anim-duration', 'cs-title-offset-y',
            'cs-color-ratio', 'cs-poster-radius', 'cs-poster-opacity',
            'cs-poster-gap', 'cs-poster-scale', 'cs-poster-cols', 'cs-poster-rows',
            'cs-poster-rotation', 'cs-title-size', 'cs-subtitle-size', 'cs-title-spacing',
            'cs-title-shadow', 'cs-bg-blur', 'cs-bg-brightness', 'cs-overlay-opacity',
            'cs-overlay-vignette',
        ].forEach(id => {
            const el = document.getElementById(id);
            if (!el) return;
            el.addEventListener('input', () => {
                updateSliderReadouts();
                readDesignFromControls();
                updateMotionStatusPill();
                schedulePreview(320);
            });
            el.addEventListener('change', () => {
                updateSliderReadouts();
                readDesignFromControls();
                updateMotionStatusPill();
                schedulePreview(120);
            });
        });

        // Text inputs, selects & toggles
        [
            'cs-res-select', 'cs-title-text', 'cs-title-font', 'cs-subtitle-text',
            'cs-badge-text', 'cs-badge-autocount', 'cs-bg-asset',
            'cs-layer-title', 'cs-layer-subtitle', 'cs-layer-badge',
            'cs-layer-posters', 'cs-layer-overlay',
        ].forEach(id => {
            const el = document.getElementById(id);
            if (!el) return;
            el.addEventListener('change', () => schedulePreview(140));
            if (el.tagName === 'INPUT' && el.type === 'text') {
                el.addEventListener('input', () => schedulePreview(360));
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
        switchInspectorTab('motion');
        switchStageView('preview');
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
    window.CoverStudioPanel = Object.freeze({
        open: openModal,
        close: closeModal,
        switchTab,
        switchInspectorTab,
        switchStageView,
        renderPreview,
        state,
    });
    window.PluginPanelLoader?.register('cover_studio', { open: openModal });
})();
