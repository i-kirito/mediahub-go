(function (global) {
    'use strict';

    const API_BASE = '/api/subscription-center';
    const VIEW_MODE_STORAGE_KEY = 'mh_subs_view_mode_v1';
    const SAFE_POSTER_FILE_RE = /^[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$/i;
    const SAFE_POSTER_SIZE_RE = /^[A-Za-z0-9_]{1,24}$/;
    const POPULAR_SOURCES_META = [
        { key: 'tmdb_trending_movie', label: 'TMDB 本周热门电影', group: 'TMDB' },
        { key: 'tmdb_trending_tv', label: 'TMDB 本周热门剧集', group: 'TMDB' },
        { key: 'tmdb_popular_movie', label: 'TMDB 流行电影', group: 'TMDB' },
        { key: 'tmdb_popular_tv', label: 'TMDB 流行剧集', group: 'TMDB' },
        { key: 'tmdb_on_the_air_tv', label: 'TMDB 正在热播剧集', group: 'TMDB' },
        { key: 'douban_movie', label: '豆瓣热门电影', group: '豆瓣' },
        { key: 'douban_tv', label: '豆瓣热门剧集', group: '豆瓣' },
        { key: 'douban_animation', label: '豆瓣热门动画', group: '豆瓣' },
        { key: 'bangumi_calendar', label: 'Bangumi 当季放送表', group: 'Bangumi' },
    ];

    function loadSavedViewMode() {
        try {
            if (global.localStorage && typeof global.localStorage.getItem === 'function') {
                const saved = global.localStorage.getItem(VIEW_MODE_STORAGE_KEY);
                if (saved === 'table' || saved === 'grid') return saved;
            }
        } catch (_) {}
        return 'grid';
    }

    const state = {
        activeTab: 'contents',
        viewMode: loadSavedViewMode(),
        page: 1,
        pageSize: 24,
        total: 0,
        contents: [],
        selectedContentIDs: new Set(),
        templates: [],
        popularConfig: null,
        popularRuns: [],
        mpMode: 'json',
        mpPreviewItems: [],
        mpSelectedKeys: new Set(),
        activeSearchSubID: 0,
        transferringSlug: '',
        editingContent: null,
        ptLoaded: false,
        ptLoadPromise: null,
        ptConfig: null,
        ptClients: [],
        ptSites: [],
        ptAllSubscriptions: [],
        ptSnapshots: [],
        ptSearchCandidates: [],
        ptSearchSiteStatuses: [],
        ptSearchFilterSite: 'all',
        ptPushedKeys: new Set(),
        ptHistory: [],
        ptMPMode: 'json',
        rhLoaded: false,
        rhProviders: [],
        rhCandidates: [],
        rhSnapshots: [],
        rhActiveSnapshot: null,
        openModalStack: [],
    };

    const MODAL_IDS = [
        'sc-content-modal',
        'sc-backup-import-modal',
        'sc-template-modal',
        'sc-pop-run-modal',
        'sc-search-drawer',
        'sc-pt-site-modal',
        'sc-pt-mp-import-modal',
        'sc-rh-provider-modal',
        'sc-pt-test-modal',
    ];

    function escapeHTML(val) {
        return String(val == null ? '' : val)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    function normalizePosterPath(raw) {
        const s = String(raw == null ? '' : raw).trim();
        if (!s) return '';
        const normalizeExt = p => {
            const dot = p.lastIndexOf('.');
            return dot < 0 ? p : p.slice(0, dot) + p.slice(dot).toLowerCase();
        };
        if (s.startsWith('/')) {
            const bare = s.slice(1);
            return SAFE_POSTER_FILE_RE.test(bare) ? normalizeExt('/' + bare) : '';
        }
        if (SAFE_POSTER_FILE_RE.test(s)) {
            return normalizeExt('/' + s);
        }
        if (s.startsWith('https://image.tmdb.org/t/p/') || s.startsWith('https://image.tmdb.org:443/t/p/')) {
            if (s.indexOf('?') !== -1 || s.indexOf('#') !== -1 || s.indexOf('@') !== -1) return '';
            const rest = s.replace(/^https:\/\/image\.tmdb\.org(?::443)?\/t\/p\//, '');
            const slash = rest.indexOf('/');
            if (slash <= 0) return '';
            const size = rest.slice(0, slash);
            const file = rest.slice(slash + 1);
            if (!SAFE_POSTER_SIZE_RE.test(size) || !SAFE_POSTER_FILE_RE.test(file)) return '';
            return normalizeExt('/' + file);
        }
        return '';
    }

    function posterProxyURL(rawPath, size) {
        const norm = normalizePosterPath(rawPath);
        if (!norm) return '';
        const sz = size || 'w185';
        return '/api/proxy/tmdb_poster?path=' + encodeURIComponent(norm) + '&size=' + encodeURIComponent(sz);
    }

    function titleInitial(title) {
        const s = String(title == null ? '' : title).trim();
        return s ? s.slice(0, 1).toUpperCase() : '?';
    }

    function setViewMode(mode, persist) {
        const next = mode === 'table' ? 'table' : 'grid';
        state.viewMode = next;
        if (persist !== false) {
            try {
                if (global.localStorage && typeof global.localStorage.setItem === 'function') {
                    global.localStorage.setItem(VIEW_MODE_STORAGE_KEY, next);
                }
            } catch (_) {}
        }
        const gridWrap = byId('sc-contents-grid-wrap');
        const tableWrap = byId('sc-contents-table-wrap');
        if (gridWrap) gridWrap.classList.toggle('hidden', next !== 'grid');
        if (tableWrap) tableWrap.classList.toggle('hidden', next !== 'table');
        const gridSelectAll = byId('sc-select-all-grid');
        const gridSelectLabel = gridSelectAll && gridSelectAll.closest ? gridSelectAll.closest('.sc-view-select-all') : null;
        if (gridSelectLabel) gridSelectLabel.classList.toggle('hidden', next !== 'grid');
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-view]').forEach(btn => {
                const active = btn.getAttribute('data-sc-view') === next;
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-pressed', active ? 'true' : 'false');
            });
        }
    }

    function splitCSV(val) {
        return String(val || '')
            .split(/[,，\n]/)
            .map(s => s.trim())
            .filter(Boolean);
    }

    function parseSandboxLines(text) {
        return String(text || '')
            .split(/\r?\n/)
            .map(line => line.trim())
            .filter(Boolean)
            .map(line => {
                const parts = line.split('|');
                const title = (parts[0] || '').trim();
                const sizeGB = parts.length > 1 ? parseFloat(parts[1]) : 0;
                return {
                    title,
                    filename: title,
                    size_gb: Number.isFinite(sizeGB) && sizeGB > 0 ? sizeGB : 0,
                };
            });
    }

    function notify(type, title, msg) {
        if (typeof global.showToast === 'function') {
            global.showToast(type, title, msg || '');
        }
    }

    async function apiFetch(path, options) {
        const opts = Object.assign({ headers: {} }, options || {});
        if (opts.body && typeof opts.body !== 'string') {
            opts.headers['Content-Type'] = 'application/json';
            opts.body = JSON.stringify(opts.body);
        }
        const res = await global.fetch(API_BASE + path, opts);
        let payload = {};
        try {
            payload = await res.json();
        } catch (_) {}
        if (!res.ok || payload.status === 'error') {
            throw new Error(payload.message || payload.error || ('请求失败 HTTP ' + res.status));
        }
        return payload;
    }

    function byId(id) {
        return global.document ? global.document.getElementById(id) : null;
    }

    async function confirmAction(options) {
        const opts = Object.assign({
            type: 'danger',
            title: '确认操作',
            message: '',
            confirmText: '确认删除',
            cancelText: '取消',
        }, options || {});
        if (typeof global.showConfirm === 'function') {
            return Boolean(await global.showConfirm(opts));
        }
        if (typeof global.confirm === 'function') {
            return Boolean(global.confirm(opts.message || opts.title));
        }
        return true;
    }

    function isConfirmDialogOpen() {
        const doc = global.document;
        if (!doc) return false;
        if (doc.documentElement && doc.documentElement.classList && doc.documentElement.classList.contains('app-confirm-open')) {
            return true;
        }
        if (typeof doc.querySelector === 'function' && doc.querySelector('.app-confirm-root')) {
            return true;
        }
        return false;
    }

    function openModal(id) {
        const el = byId(id);
        if (!el) return;
        el.classList.remove('hidden');
        state.openModalStack = state.openModalStack.filter(item => item !== id);
        state.openModalStack.push(id);
    }

    function closeModal(id) {
        const el = byId(id);
        if (el) el.classList.add('hidden');
        state.openModalStack = state.openModalStack.filter(item => item !== id);
    }

    function closeTopModal() {
        if (isConfirmDialogOpen()) return false;
        for (let i = state.openModalStack.length - 1; i >= 0; i--) {
            const id = state.openModalStack[i];
            const el = byId(id);
            if (el && !el.classList.contains('hidden')) {
                closeModal(id);
                return true;
            }
        }
        for (let i = MODAL_IDS.length - 1; i >= 0; i--) {
            const id = MODAL_IDS[i];
            const el = byId(id);
            if (el && !el.classList.contains('hidden')) {
                closeModal(id);
                return true;
            }
        }
        return false;
    }

    function syncKPIActiveState() {
        const doc = global.document;
        if (!doc || typeof doc.querySelectorAll !== 'function') return;
        const q = byId('sc-filter-q') ? byId('sc-filter-q').value.trim() : '';
        const mt = byId('sc-filter-media-type') ? byId('sc-filter-media-type').value : '';
        const status = byId('sc-filter-status') ? byId('sc-filter-status').value : '';
        const src = byId('sc-filter-source') ? byId('sc-filter-source').value : '';
        const isAll = !q && !mt && !status && !src;
        doc.querySelectorAll('[data-sc-kpi]').forEach(btn => {
            const kind = btn.getAttribute('data-sc-kpi');
            let active = false;
            if (kind === 'all') active = isAll;
            else if (kind === 'active') active = status === 'active';
            else if (kind === 'movie') active = mt === 'movie';
            else if (kind === 'tv') active = mt === 'tv';
            btn.classList.toggle('is-active', active);
        });
    }

    function applyKPIFilter(kind) {
        const qEl = byId('sc-filter-q');
        const mtEl = byId('sc-filter-media-type');
        const stEl = byId('sc-filter-status');
        const srcEl = byId('sc-filter-source');
        if (kind === 'all') {
            if (qEl) qEl.value = '';
            if (mtEl) mtEl.value = '';
            if (stEl) stEl.value = '';
            if (srcEl) srcEl.value = '';
        } else if (kind === 'active') {
            if (stEl) stEl.value = stEl.value === 'active' ? '' : 'active';
        } else if (kind === 'movie') {
            if (mtEl) mtEl.value = mtEl.value === 'movie' ? '' : 'movie';
        } else if (kind === 'tv') {
            if (mtEl) mtEl.value = mtEl.value === 'tv' ? '' : 'tv';
        }
        state.page = 1;
        syncKPIActiveState();
        return loadContents();
    }

    function switchTab(tab) {
        const resolvedTab = tab === 'mp-import' ? 'templates' : tab;
        state.activeTab = resolvedTab;
        const panels = ['contents', 'templates', 'popular', 'pt', 'providers'];
        panels.forEach(name => {
            const p = byId('sc-panel-' + name);
            if (p) p.classList.toggle('hidden', name !== resolvedTab);
        });
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-tab]').forEach(btn => {
                const active = btn.getAttribute('data-sc-tab') === resolvedTab;
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-selected', active ? 'true' : 'false');
            });
        }
        if (resolvedTab === 'popular' && !state.popularConfig) {
            loadPopularTab();
        }
        if (resolvedTab === 'pt') {
            populatePTSearchSubscriptions();
            if (!state.ptLoaded) {
                loadPTTab();
            } else {
                loadPTSubscriptionOptions();
            }
        }
        if (resolvedTab === 'providers') {
            populateRHSearchSubscriptions();
            if (!state.rhLoaded) {
                loadProvidersTab();
            } else {
                loadPTSubscriptionOptions();
            }
        }
    }

    function populateTemplateSelects() {
        const selectIds = [
            'sc-f-template-id',
            'sc-batch-template-select',
            'sc-sandbox-template',
            'sc-pop-movie-tpl',
            'sc-pop-tv-tpl',
            'sc-mp-target-template',
        ];
        selectIds.forEach(id => {
            const el = byId(id);
            if (!el) return;
            const prev = el.value;
            const placeholder = id === 'sc-sandbox-template' ? '不使用模板（仅测自定义正则）' : '使用默认规则模板';
            let html = '<option value="">' + escapeHTML(placeholder) + '</option>';
            state.templates.forEach(tpl => {
                const tag = tpl.is_default ? ' [默认]' : '';
                html += '<option value="' + escapeHTML(tpl.id) + '">' + escapeHTML(tpl.name + tag) + '</option>';
            });
            el.innerHTML = html;
            if (prev) el.value = prev;
            if (id === 'sc-sandbox-template' && !el.value && state.templates.length > 0) {
                el.value = String(state.templates[0].id);
            }
        });
    }

    // ==================== Tab 1: Content Subscriptions ====================

    async function loadContents() {
        const q = byId('sc-filter-q') ? byId('sc-filter-q').value.trim() : '';
        const mt = byId('sc-filter-media-type') ? byId('sc-filter-media-type').value : '';
        const status = byId('sc-filter-status') ? byId('sc-filter-status').value : '';
        const src = byId('sc-filter-source') ? byId('sc-filter-source').value : '';
        const params = new URLSearchParams();
        params.set('page', String(state.page));
        params.set('page_size', String(state.pageSize));
        if (q) params.set('q', q);
        if (mt) params.set('media_type', mt);
        if (status) params.set('status', status);
        if (src) params.set('source_tag', src);

        try {
            const res = await apiFetch('/contents?' + params.toString());
            const data = res.data || res;
            state.contents = Array.isArray(data.items) ? data.items : [];
            state.total = Number(data.total || 0);
            renderContentStats(data.stats || {});
            syncKPIActiveState();
            renderContents();
            populatePTSearchSubscriptions();
        } catch (err) {
            notify('error', '加载订阅失败', err.message);
        }
    }

    function renderContentStats(stats) {
        const set = (id, val) => {
            const el = byId(id);
            if (el) el.textContent = String(val || 0);
        };
        set('sc-stat-total', stats.total);
        set('sc-stat-active', stats.active);
        set('sc-stat-movies', stats.movies);
        set('sc-stat-tv', stats.tv_shows);
    }

    function syncSelectAllCheckboxes() {
        const allChecked = state.contents.length > 0 && state.contents.every(c => state.selectedContentIDs.has(c.id));
        const tableAll = byId('sc-select-all-contents');
        const gridAll = byId('sc-select-all-grid');
        if (tableAll) tableAll.checked = allChecked;
        if (gridAll) gridAll.checked = allChecked;
    }

    function syncBatchBar() {
        const bar = byId('sc-batch-bar');
        const cnt = byId('sc-batch-count');
        const grid = byId('sc-contents-grid');
        const hasSel = state.selectedContentIDs.size > 0;
        if (cnt) cnt.textContent = String(state.selectedContentIDs.size);
        if (bar) bar.classList.toggle('hidden', !hasSel);
        if (grid && grid.classList) grid.classList.toggle('has-selection', hasSel);
        syncSelectAllCheckboxes();
    }

    function renderContents() {
        const pageInfo = byId('sc-contents-page-info');
        const totalPages = Math.max(1, Math.ceil(state.total / state.pageSize));
        if (pageInfo) {
            pageInfo.textContent = '共 ' + state.total + ' 条 · 第 ' + state.page + ' / ' + totalPages + ' 页';
        }
        const countPill = byId('sc-contents-count-pill');
        if (countPill) {
            countPill.textContent = '共 ' + state.total + ' 条';
        }
        renderContentsGrid();
        renderContentsTable();
        syncBatchBar();
    }

    function renderContentsGrid() {
        const grid = byId('sc-contents-grid');
        if (!grid) return;
        if (state.contents.length === 0) {
            grid.innerHTML = '<div class="sc-poster-empty sc-muted">暂无匹配的订阅记录，点击右上角「添加订阅」开始追更</div>';
            return;
        }
        grid.innerHTML = state.contents.map((item, idx) => {
            const isSelected = state.selectedContentIDs.has(item.id);
            const checked = isSelected ? 'checked' : '';
            const isTV = item.media_type === 'tv';
            const isCompleted = item.status === 'completed';
            const isActive = !isCompleted && Boolean(item.enabled) && item.status === 'active';
            const dotCls = isCompleted ? 'is-completed' : (isActive ? 'is-active' : 'is-paused');
            const statusPillHTML = isCompleted
                ? '<span class="sc-poster-status is-completed">已完成</span>'
                : (!isActive ? '<span class="sc-poster-status is-paused">已暂停</span>' : '');
            const posterURL = posterProxyURL(item.poster_path, 'w185');
            const imgLoadAttrs = idx < 6
                ? 'loading="eager" fetchpriority="high" decoding="async"'
                : 'loading="lazy" decoding="async"';
            const posterImgHTML = posterURL
                ? '<img class="sc-poster-img" src="' + escapeHTML(posterURL) + '" ' + imgLoadAttrs + ' alt="' + escapeHTML(item.title) + '" onload="this.classList.add(\'is-loaded\')" onerror="this.remove()">'
                : '';
            const totalEps = Number(item.total_episodes || 0);
            const dlEps = Array.isArray(item.downloaded_episodes)
                ? item.downloaded_episodes.length
                : (item.downloaded_episodes != null && Number.isFinite(Number(item.downloaded_episodes)) ? Number(item.downloaded_episodes) : 0);
            let epText = '';
            if (isTV && totalEps > 0) {
                epText = (item.season > 0 ? 'S' + String(item.season).padStart(2, '0') + ' · ' : '') + dlEps + '/' + totalEps + ' 集';
            } else if (isTV) {
                epText = item.season > 0
                    ? ('S' + String(item.season).padStart(2, '0') + ' · 追更')
                    : ('剧集' + (item.year > 0 ? ' · ' + item.year : ''));
            } else {
                epText = '电影' + (item.year > 0 ? ' · ' + item.year : '');
            }
            let progressHTML = '';
            if (isTV && totalEps > 0) {
                const pct = Math.max(0, Math.min(100, Math.round((dlEps / totalEps) * 100)));
                const isDone = pct >= 100 || isCompleted;
                progressHTML = '<div class="sc-poster-progress"><span class="sc-poster-progress-bar' + (isDone ? ' is-done' : '') + '" style="width:' + pct + '%"></span></div>';
            }

            return '<article class="sc-poster-card' + (isSelected ? ' is-selected' : '') + '" data-sc-card-id="' + escapeHTML(item.id) + '" role="button" tabindex="0" aria-label="编辑订阅 ' + escapeHTML(item.title) + '">'
                + '<div class="sc-poster-media">'
                + '<div class="sc-poster-fallback' + (isTV ? ' is-tv' : '') + '">'
                + '<span class="sc-poster-initial">' + escapeHTML(titleInitial(item.title)) + '</span>'
                + '</div>'
                + posterImgHTML
                + '<div class="sc-poster-scrim"></div>'
                + '<label class="sc-poster-check-wrap" title="选中此订阅">'
                + '<input type="checkbox" data-sc-select-id="' + escapeHTML(item.id) + '" ' + checked + '>'
                + '</label>'
                + statusPillHTML
                + '<div class="sc-poster-overlay">'
                + '<div class="sc-poster-title" title="' + escapeHTML(item.title) + '">' + escapeHTML(item.title) + '</div>'
                + '<div class="sc-poster-ep-row">'
                + '<span class="sc-poster-ep-text">' + escapeHTML(epText) + '</span>'
                + '<span class="sc-poster-dot ' + dotCls + '" aria-hidden="true"></span>'
                + '</div>'
                + '</div>'
                + progressHTML
                + '</div>'
                + '</article>';
        }).join('');
        if (typeof grid.querySelectorAll === 'function') {
            grid.querySelectorAll('.sc-poster-img').forEach(img => {
                if (img.complete && img.naturalWidth > 0) {
                    img.classList.add('is-loaded');
                }
            });
        }
    }

    function renderContentsTable() {
        const tbody = byId('sc-contents-tbody');
        if (!tbody) return;
        const pageInfo = byId('sc-contents-page-info');
        if (pageInfo) {
            const totalPages = Math.max(1, Math.ceil(state.total / state.pageSize));
            pageInfo.textContent = '共 ' + state.total + ' 条 · 第 ' + state.page + ' / ' + totalPages + ' 页';
        }
        if (state.contents.length === 0) {
            tbody.innerHTML = '<tr><td colspan="6" class="text-center py-10 sc-muted">暂无匹配的订阅记录，点击右上角「添加订阅」开始追更</td></tr>';
            syncBatchBar();
            return;
        }
        tbody.innerHTML = state.contents.map(item => {
            const checked = state.selectedContentIDs.has(item.id) ? 'checked' : '';
            const isTV = item.media_type === 'tv';
            const mtChip = isTV
                ? '<span class="sc-chip sc-chip-primary">剧集' + (item.season > 0 ? ' S' + escapeHTML(item.season) : '') + '</span>'
                : '<span class="sc-chip sc-chip-neutral">电影</span>';
            const srcMap = { manual: '手动', popular: '榜单', mp_import: 'MP导入' };
            const srcChip = '<span class="sc-chip sc-chip-neutral">' + escapeHTML(srcMap[item.source_tag] || item.source_tag) + '</span>';
            const statusChip = item.status === 'completed'
                ? '<span class="sc-chip sc-chip-success">已完成</span>'
                : (item.enabled && item.status === 'active'
                    ? '<span class="sc-chip sc-chip-success">追更中</span>'
                    : '<span class="sc-chip sc-chip-warning">已暂停</span>');
            const metaLine = [
                item.year > 0 ? String(item.year) : '',
                item.tmdb_id > 0 ? 'TMDB:' + item.tmdb_id : '',
                item.original_title && item.original_title !== item.title ? item.original_title : '',
            ].filter(Boolean).join(' · ');
            const thumbURL = posterProxyURL(item.poster_path, 'w185');
            const thumbImgHTML = thumbURL
                ? '<img class="sc-table-thumb-img" src="' + escapeHTML(thumbURL) + '" loading="lazy" decoding="async" alt="" onload="this.classList.add(\'is-loaded\')" onerror="this.remove()">'
                : '';
            return '<tr>'
                + '<td><input type="checkbox" data-sc-select-id="' + escapeHTML(item.id) + '" ' + checked + '></td>'
                + '<td><div class="sc-table-media-cell">'
                + '<div class="sc-table-thumb">'
                + '<div class="sc-table-thumb-fallback' + (isTV ? ' is-tv' : '') + '">' + escapeHTML(titleInitial(item.title)) + '</div>'
                + thumbImgHTML
                + '</div>'
                + '<div class="sc-table-media-info">'
                + '<div class="font-bold text-[14px] truncate">' + escapeHTML(item.title) + '</div>'
                + (metaLine ? '<div class="text-[11px] sc-muted mt-0.5 truncate">' + escapeHTML(metaLine) + '</div>' : '')
                + '</div></div></td>'
                + '<td><div class="flex flex-wrap gap-1">' + mtChip + srcChip + '</div></td>'
                + '<td><div class="text-[12px] font-bold">' + escapeHTML(item.rule_template_name || '默认规则模板') + '</div>'
                + '<div class="text-[11px] sc-muted font-mono mt-0.5">' + escapeHTML(item.effective_save_dir || (isTV ? '/115转存/剧集' : '/115转存/电影')) + '</div></td>'
                + '<td><div class="flex items-center gap-1.5">' + statusChip + '<span class="text-[11px] sc-muted">命中 ' + escapeHTML(item.match_count || 0) + '</span></div></td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-action="search" data-sc-id="' + escapeHTML(item.id) + '"><i class="fa-solid fa-magnifying-glass"></i><span>搜索</span></button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-action="edit" data-sc-id="' + escapeHTML(item.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-action="delete" data-sc-id="' + escapeHTML(item.id) + '">删除</button>'
                + '</div></td></tr>';
        }).join('');
        if (typeof tbody.querySelectorAll === 'function') {
            tbody.querySelectorAll('.sc-table-thumb-img').forEach(img => {
                if (img.complete && img.naturalWidth > 0) {
                    img.classList.add('is-loaded');
                }
            });
        }
        syncBatchBar();
    }

    function renderContentEditSummary(item) {
        const box = byId('sc-content-edit-summary');
        if (!box) return;
        if (!item) {
            box.innerHTML = '';
            box.classList.add('hidden');
            return;
        }
        const isTV = item.media_type === 'tv';
        const thumbURL = posterProxyURL(item.poster_path, 'w185');
        const thumbImgHTML = thumbURL
            ? '<img class="sc-edit-summary-thumb-img" src="' + escapeHTML(thumbURL) + '" decoding="async" alt="" onerror="this.remove()">'
            : '';
        const typeParts = [isTV ? '剧集' : '电影'];
        if (isTV && item.season > 0) typeParts.push('S' + String(item.season).padStart(2, '0'));
        if (item.year > 0) typeParts.push(String(item.year));
        const totalEps = Number(item.total_episodes || 0);
        const dlEps = Array.isArray(item.downloaded_episodes)
            ? item.downloaded_episodes.length
            : (item.downloaded_episodes != null && Number.isFinite(Number(item.downloaded_episodes)) ? Number(item.downloaded_episodes) : 0);
        const srcMap = { manual: '手动', popular: '榜单', mp_import: 'MP导入' };
        const srcLabel = srcMap[item.source_tag] || item.source_tag || '手动';
        const saveDir = item.effective_save_dir || (isTV ? '/115转存/剧集' : '/115转存/电影');

        box.innerHTML = '<div class="sc-edit-summary-thumb">'
            + '<div class="sc-edit-summary-thumb-fallback' + (isTV ? ' is-tv' : '') + '">' + escapeHTML(titleInitial(item.title)) + '</div>'
            + thumbImgHTML
            + '</div>'
            + '<div class="sc-edit-summary-info">'
            + '<div class="sc-edit-summary-title" title="' + escapeHTML(item.title) + '">' + escapeHTML(item.title) + '</div>'
            + '<div class="sc-edit-summary-meta">'
            + '<span class="sc-chip sc-chip-primary">' + escapeHTML(typeParts.join(' · ')) + '</span>'
            + (isTV && totalEps > 0 ? '<span class="sc-chip sc-chip-success">已更 ' + escapeHTML(dlEps) + '/' + escapeHTML(totalEps) + ' 集</span>' : '')
            + '<span class="sc-chip sc-chip-neutral">命中 ' + escapeHTML(item.match_count || 0) + '</span>'
            + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(srcLabel) + '</span>'
            + '</div>'
            + '<div class="sc-edit-summary-dir font-mono" title="' + escapeHTML(saveDir) + '">' + escapeHTML(saveDir) + '</div>'
            + '</div>';
        box.classList.remove('hidden');
    }

    function openContentModal(item) {
        state.editingContent = item || null;
        const isEdit = Boolean(item);
        const titleEl = byId('sc-content-modal-title');
        if (titleEl) titleEl.textContent = isEdit ? '编辑内容订阅' : '添加内容订阅';
        const tmdbBox = byId('sc-tmdb-search-box');
        if (tmdbBox) tmdbBox.classList.toggle('hidden', isEdit);
        const editActions = byId('sc-content-modal-edit-actions');
        if (editActions) editActions.classList.toggle('hidden', !isEdit);
        renderContentEditSummary(item || null);

        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        setVal('sc-f-id', item ? item.id : '');
        setVal('sc-f-title', item ? item.title : '');
        setVal('sc-f-original-title', item ? item.original_title : '');
        setVal('sc-f-media-type', item ? item.media_type : 'movie');
        setVal('sc-f-tmdb-id', item ? item.tmdb_id : 0);
        setVal('sc-f-year', item ? item.year : 0);
        setVal('sc-f-season', item ? item.season : 0);
        setVal('sc-f-start-episode', item ? (item.start_episode || 0) : 0);
        setVal('sc-f-total-episodes', item ? (item.total_episodes || 0) : 0);
        setVal('sc-f-template-id', item && item.rule_template_id ? item.rule_template_id : '');
        setVal('sc-f-status', item ? item.status : 'active');
        setVal('sc-f-save-dir', item ? item.save_dir_override : '');
        setVal('sc-f-include-regex', item ? item.include_regex : '');
        setVal('sc-f-exclude-regex', item ? item.exclude_regex : '');
        setVal('sc-f-poster-path', item ? item.poster_path : '');
        setVal('sc-f-overview', item ? item.overview : '');
        const en = byId('sc-f-enabled');
        if (en) en.checked = item ? !!item.enabled : true;
        const tmdbRes = byId('sc-tmdb-search-results');
        if (tmdbRes) { tmdbRes.innerHTML = ''; tmdbRes.classList.add('hidden'); }
        openModal('sc-content-modal');
    }

    async function deleteContentSubscription(itemOrId, closeModalAfter) {
        const id = typeof itemOrId === 'object' && itemOrId ? Number(itemOrId.id) : Number(itemOrId);
        const item = typeof itemOrId === 'object' && itemOrId ? itemOrId : state.contents.find(c => c.id === id);
        if (!id) return;
        try {
            const ok = await confirmAction({
                type: 'danger',
                title: '删除订阅',
                message: '确认删除订阅「' + (item ? item.title : id) + '」吗？',
                confirmText: '确认删除',
            });
            if (!ok) return;
            await apiFetch('/contents/' + id, { method: 'DELETE' });
            state.selectedContentIDs.delete(id);
            const selectAll = byId('sc-select-all-contents');
            if (selectAll) selectAll.checked = false;
            const gridAll = byId('sc-select-all-grid');
            if (gridAll) gridAll.checked = false;
            if (closeModalAfter) {
                state.editingContent = null;
                closeModal('sc-content-modal');
            }
            syncBatchBar();
            notify('success', '已删除', '');
            await loadContents();
        } catch (err) {
            notify('error', '删除失败', err.message);
        }
    }

    async function jumpToPTSearchForSubscription(item) {
        if (!item) return;
        switchTab('pt');
        if (state.ptLoadPromise) {
            try { await state.ptLoadPromise; } catch (_) {}
        }
        populatePTSearchSubscriptions();
        const subSel = byId('sc-pt-search-sub');
        if (subSel) {
            subSel.value = String(item.id);
        }
        const kwInput = byId('sc-pt-search-keyword');
        if (kwInput) {
            kwInput.value = item.title || '';
        }
        const card = byId('sc-pt-search-card');
        if (card && typeof card.scrollIntoView === 'function') {
            card.scrollIntoView({ behavior: 'smooth', block: 'start' });
        }
        if (kwInput && typeof kwInput.focus === 'function') {
            kwInput.focus();
        }
    }

    async function saveContentFromModal() {
        const id = Number(byId('sc-f-id') ? byId('sc-f-id').value : 0);
        const tplRaw = byId('sc-f-template-id') ? byId('sc-f-template-id').value : '';
        const editing = (id > 0 && state.editingContent && state.editingContent.id === id) ? state.editingContent : null;
        const payload = {
            title: byId('sc-f-title').value.trim(),
            original_title: byId('sc-f-original-title').value.trim(),
            media_type: byId('sc-f-media-type').value,
            tmdb_id: Number(byId('sc-f-tmdb-id').value || 0),
            year: Number(byId('sc-f-year').value || 0),
            season: Number(byId('sc-f-season').value || 0),
            rule_template_id: tplRaw ? Number(tplRaw) : null,
            status: byId('sc-f-status').value,
            save_dir_override: byId('sc-f-save-dir').value.trim(),
            include_regex: byId('sc-f-include-regex').value.trim(),
            exclude_regex: byId('sc-f-exclude-regex').value.trim(),
            poster_path: byId('sc-f-poster-path').value.trim(),
            overview: byId('sc-f-overview').value.trim(),
            enabled: byId('sc-f-enabled').checked,
        };
        const startEpEl = byId('sc-f-start-episode');
        const totalEpEl = byId('sc-f-total-episodes');
        if (startEpEl) {
            payload.start_episode = Number(startEpEl.value || 0);
        } else if (editing && typeof editing.start_episode === 'number') {
            payload.start_episode = editing.start_episode;
        }
        if (totalEpEl) {
            payload.total_episodes = Number(totalEpEl.value || 0);
        } else if (editing && typeof editing.total_episodes === 'number') {
            payload.total_episodes = editing.total_episodes;
        }
        if (editing) {
            if (editing.imdb_id) payload.imdb_id = editing.imdb_id;
            if (Array.isArray(editing.downloaded_episodes)) payload.downloaded_episodes = editing.downloaded_episodes.slice();
            if (editing.rule_config && typeof editing.rule_config === 'object') payload.rule_config = editing.rule_config;
        }
        try {
            if (id > 0) {
                await apiFetch('/contents/' + id, { method: 'PUT', body: payload });
                notify('success', '更新成功', '订阅已保存');
            } else {
                await apiFetch('/contents', { method: 'POST', body: payload });
                notify('success', '创建成功', '订阅已添加');
            }
            state.editingContent = null;
            closeModal('sc-content-modal');
            await loadContents();
        } catch (err) {
            notify('error', '保存订阅失败', err.message);
        }
    }

    async function searchTMDBForModal() {
        const input = byId('sc-tmdb-search-input');
        const box = byId('sc-tmdb-search-results');
        if (!input || !box) return;
        const query = input.value.trim();
        if (!query) return;
        box.classList.remove('hidden');
        box.innerHTML = '<div class="text-[12px] sc-muted py-2">正在检索 TMDB...</div>';
        try {
            const res = await global.fetch('/api/requests/search?query=' + encodeURIComponent(query));
            let data = {};
            try {
                data = await res.json();
            } catch (_) {}
            if (!res.ok || data.status === 'error') {
                throw new Error(data.message || data.error || ('TMDB 搜索失败 HTTP ' + res.status));
            }
            const items = Array.isArray(data.data) ? data.data : (Array.isArray(data.results) ? data.results : []);
            if (items.length === 0) {
                box.innerHTML = '<div class="text-[12px] sc-muted py-2">未找到匹配的 TMDB 条目</div>';
                return;
            }
            box.innerHTML = items.slice(0, 8).map((m, idx) => {
                const mt = (m.media_type === 'tv' || m.type === 'tv') ? 'tv' : 'movie';
                const yr = m.year || (m.release_date || m.first_air_date || '').slice(0, 4);
                return '<button type="button" data-sc-tmdb-pick="' + idx + '" class="sc-tmdb-pick-btn">'
                    + '<span class="text-xs font-bold truncate">' + escapeHTML(m.title || m.name) + ' <span class="sc-muted">(' + escapeHTML(yr || '-') + ')</span></span>'
                    + '<span class="sc-chip sc-chip-primary shrink-0">' + (mt === 'tv' ? '剧集' : '电影') + ' #' + escapeHTML(m.tmdb_id || m.id) + '</span>'
                    + '</button>';
            }).join('');
            box._items = items.slice(0, 8);
        } catch (err) {
            box.innerHTML = '<div class="text-xs sc-danger-text py-2">' + escapeHTML(err.message) + '</div>';
        }
    }

    async function runBatchContents(action) {
        const ids = Array.from(state.selectedContentIDs);
        if (ids.length === 0) return;
        if (action === 'delete') {
            const ok = await confirmAction({
                type: 'danger',
                title: '批量删除订阅',
                message: '确认删除选中的 ' + ids.length + ' 条订阅吗？',
                confirmText: '确认删除',
            });
            if (!ok) return;
        }
        const body = { action, ids };
        if (action === 'apply_template') {
            const raw = byId('sc-batch-template-select') ? byId('sc-batch-template-select').value : '';
            body.rule_template_id = raw ? Number(raw) : null;
        }
        try {
            const res = await apiFetch('/contents/batch', { method: 'POST', body });
            state.selectedContentIDs.clear();
            notify('success', '批量操作完成', '已处理 ' + ((res.data && res.data.affected) || ids.length) + ' 条订阅');
            await loadContents();
        } catch (err) {
            notify('error', '批量操作失败', err.message);
        }
    }

    async function exportBackupJSON() {
        try {
            const res = await apiFetch('/contents/backup/export');
            const payload = res.data || res;
            const jsonText = JSON.stringify(payload, null, 2);
            if (global.Blob && global.URL && global.URL.createObjectURL && global.document) {
                const blob = new global.Blob([jsonText], { type: 'application/json;charset=utf-8' });
                const url = global.URL.createObjectURL(blob);
                const a = global.document.createElement('a');
                a.href = url;
                a.download = 'mediahub-subscriptions-backup.json';
                global.document.body.appendChild(a);
                a.click();
                a.remove();
                global.URL.revokeObjectURL(url);
            }
            notify('success', '导出成功', '已导出不含密钥的订阅 JSON 备份');
        } catch (err) {
            notify('error', '导出失败', err.message);
        }
    }

    async function importBackupJSON() {
        const raw = byId('sc-backup-json-input') ? byId('sc-backup-json-input').value.trim() : '';
        const mode = byId('sc-backup-mode') ? byId('sc-backup-mode').value : 'skip_existing';
        if (!raw) {
            notify('warning', '缺少数据', '请粘贴或选择 JSON 备份内容');
            return;
        }
        let parsed;
        try {
            parsed = JSON.parse(raw);
        } catch (err) {
            notify('error', 'JSON 格式无效', err.message);
            return;
        }
        const body = Array.isArray(parsed)
            ? { mode, subscriptions: parsed }
            : { mode, backup: parsed, subscriptions: parsed.subscriptions || parsed.items || [] };
        try {
            const res = await apiFetch('/contents/backup/import', { method: 'POST', body });
            const d = res.data || {};
            closeModal('sc-backup-import-modal');
            notify('success', '备份导入完成', '新增 ' + (d.added || 0) + ' / 更新 ' + (d.updated || 0) + ' / 跳过 ' + (d.skipped || 0));
            await loadContents();
        } catch (err) {
            notify('error', '备份导入失败', err.message);
        }
    }

    async function openSearchDrawer(subID, autoTransfer, candidateSlug, triggerBtn) {
        if (autoTransfer && state.transferringSlug) {
            return;
        }
        state.activeSearchSubID = subID;
        const sub = state.contents.find(c => c.id === subID);
        const titleEl = byId('sc-drawer-title');
        const subEl = byId('sc-drawer-subtitle');
        const bodyEl = byId('sc-drawer-body');
        if (titleEl) titleEl.textContent = '候选搜索 · ' + (sub ? sub.title : ('#' + subID));
        if (subEl) subEl.textContent = autoTransfer ? '正在提交 115 转存...' : '正在并发检索可用资源源并执行规则过滤打分...';
        if (bodyEl && !autoTransfer) {
            bodyEl.innerHTML = '<div class="py-10 text-center sc-muted">正在搜索候选资源...</div>';
        }
        if (autoTransfer) {
            state.transferringSlug = candidateSlug || '__auto__';
            if (triggerBtn) {
                triggerBtn.disabled = true;
                triggerBtn.textContent = '转存中...';
            }
        }
        openModal('sc-search-drawer');
        try {
            const reqBody = { auto_transfer: !!autoTransfer };
            if (candidateSlug) reqBody.candidate_slug = candidateSlug;
            const res = await apiFetch('/contents/' + subID + '/search', { method: 'POST', body: reqBody });
            const d = res.data || {};
            if (subEl) {
                subEl.textContent = '目标目录: ' + (d.save_dir || '-') + ' · 命中 ' + (d.matched_count || 0) + ' / 共 ' + (d.total_candidates || 0) + ' 条';
            }
            if (d.transfer) {
                notify(d.transfer.success ? 'success' : 'error', d.transfer.success ? '115 转存已提交' : '115 转存未成功', d.transfer.message || d.transfer.error || '');
            }
            renderSearchCandidates(d);
            await loadContents();
        } catch (err) {
            if (bodyEl) bodyEl.innerHTML = '<div class="sc-chip sc-chip-danger">' + escapeHTML(err.message) + '</div>';
            notify('error', '搜索失败', err.message);
        } finally {
            if (autoTransfer) {
                state.transferringSlug = '';
                if (triggerBtn) {
                    triggerBtn.disabled = false;
                }
            }
        }
    }

    function renderSearchCandidates(data) {
        const bodyEl = byId('sc-drawer-body');
        if (!bodyEl) return;
        const cands = Array.isArray(data.candidates) ? data.candidates : [];
        let html = '';
        if (data.transfer) {
            const cls = data.transfer.success ? 'sc-chip-success' : 'sc-chip-danger';
            html += '<div class="sc-surface-tonal p-3 space-y-1"><span class="sc-chip ' + cls + '">'
                + (data.transfer.success ? '转存已提交' : '转存失败') + '</span>'
                + '<div class="text-[12px] font-bold mt-1">' + escapeHTML(data.transfer.message || data.transfer.error || '') + '</div>'
                + '<div class="text-[11px] sc-muted font-mono">目标目录: ' + escapeHTML(data.transfer.target_path || '') + '</div></div>';
        }
        if (cands.length === 0) {
            html += '<div class="py-10 text-center sc-muted text-[13px]">未检索到候选资源（可在插件中心配置 HDHive / 好好看 / TG 频道源）</div>';
            bodyEl.innerHTML = html;
            return;
        }
        html += cands.map(c => {
            const tags = (c.matched_tags || []).map(t => '<span class="sc-chip sc-chip-primary">' + escapeHTML(t) + '</span>').join(' ');
            const stateBadge = c.matched
                ? '<span class="sc-chip sc-chip-success">命中 · 评分 ' + escapeHTML(c.score) + '</span>'
                : '<span class="sc-chip sc-chip-danger">淘汰</span>';
            const slug = String(c.slug || '').trim();
            const transferBtnHtml = slug
                ? '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-transfer-slug="' + escapeHTML(slug) + '"><i class="fa-solid fa-cloud-arrow-up"></i><span>手动转存至 115</span></button>'
                : '<button type="button" class="ra-act-btn ra-act-btn--slate" disabled title="该候选缺少资源标识，无法触发转存"><i class="fa-solid fa-ban"></i><span>缺少标识</span></button>';
            return '<div class="sc-surface-tonal space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div class="font-bold text-[13px] break-all">' + escapeHTML(c.title) + '</div>'
                + '<div class="shrink-0">' + stateBadge + '</div></div>'
                + '<div class="flex flex-wrap items-center gap-1.5 text-[11px]">'
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.provider || 'source') + '</span>'
                + (c.share_size ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.share_size) + '</span>' : '')
                + tags + '</div>'
                + (c.reject_reason ? '<div class="text-[11px] sc-danger-text">淘汰原因：' + escapeHTML(c.reject_reason) + '</div>' : '')
                + '<div class="flex justify-end">'
                + transferBtnHtml + '</div></div>';
        }).join('');
        bodyEl.innerHTML = html;
    }

    // ==================== Tab 2: Rule Templates & Sandbox ====================

    async function loadTemplates() {
        try {
            const res = await apiFetch('/rule-templates');
            state.templates = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            populateTemplateSelects();
            renderTemplatesList();
        } catch (err) {
            notify('error', '加载规则模板失败', err.message);
        }
    }

    function renderTemplatesList() {
        const countEl = byId('sc-templates-count');
        if (countEl) countEl.textContent = '共 ' + state.templates.length + ' 个';
        const container = byId('sc-templates-list');
        if (!container) return;
        if (state.templates.length === 0) {
            container.innerHTML = '<div class="py-8 text-center sc-muted text-[13px]">暂无规则模板</div>';
            return;
        }
        const mediaMap = { all: '全部', tv: '剧集', movie: '电影' };
        container.innerHTML = state.templates.map(tpl => {
            const cfg = tpl.rule_config || {};
            const resTags = (cfg.resolutions || []).map(r => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(r) + '</span>').join(' ');
            const isoOn = cfg.allow_single_iso !== false;
            const discOn = cfg.block_disc_fragments !== false;
            const mediaLabel = mediaMap[tpl.media_type] || tpl.media_type || '全部';
            const desc = String(tpl.description || '').trim();
            return '<div class="sc-tpl-card">'
                + '<div class="sc-tpl-card-head">'
                + '<div class="sc-tpl-card-title">' + escapeHTML(tpl.name) + '</div>'
                + '<div class="sc-tpl-card-badges">'
                + (tpl.is_default ? '<span class="sc-chip sc-chip-primary">默认</span>' : '')
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(mediaLabel) + '</span>'
                + '</div>'
                + '</div>'
                + (desc ? '<p class="sc-tpl-card-desc">' + escapeHTML(desc) + '</p>' : '')
                + '<div class="sc-tpl-card-tags">'
                + (isoOn ? '<span class="sc-chip sc-chip-success">放行单文件 ISO</span>' : '<span class="sc-chip sc-chip-warning">禁止 ISO</span>')
                + (discOn ? '<span class="sc-chip sc-chip-success">防原盘目录碎片</span>' : '')
                + resTags + '</div>'
                + '<div class="sc-tpl-card-foot">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-tpl-action="sandbox" data-sc-id="' + escapeHTML(tpl.id) + '">沙盒试跑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-tpl-action="edit" data-sc-id="' + escapeHTML(tpl.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-tpl-action="delete" data-sc-id="' + escapeHTML(tpl.id) + '">删除</button>'
                + '</div></div>';
        }).join('');
    }

    function openTemplateModal(tpl) {
        const titleEl = byId('sc-tpl-modal-title');
        if (titleEl) titleEl.textContent = tpl ? '编辑规则模板' : '新建规则模板';
        const cfg = (tpl && tpl.rule_config) || {};
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        setVal('sc-tpl-id', tpl ? tpl.id : '');
        setVal('sc-tpl-name', tpl ? tpl.name : '');
        setVal('sc-tpl-media-type', tpl ? tpl.media_type : 'all');
        setVal('sc-tpl-desc', tpl ? tpl.description : '');
        setVal('sc-tpl-resolutions', (cfg.resolutions || []).join(', '));
        setVal('sc-tpl-hdr-pref', (cfg.hdr_preferred || []).join(', '));
        setVal('sc-tpl-hdr-excl', (cfg.hdr_excluded || []).join(', '));
        setVal('sc-tpl-codec-pref', (cfg.codecs_preferred || []).join(', '));
        setVal('sc-tpl-codec-excl', (cfg.codecs_excluded || []).join(', '));
        setVal('sc-tpl-must-inc', (cfg.must_include || []).join(', '));
        setVal('sc-tpl-must-exc', tpl ? (cfg.must_exclude || []).join(', ') : '/BDMV/, /VIDEO_TS/, .m2ts, .vob, 澳门新葡京, 博彩, 性感荷官');
        setVal('sc-tpl-inc-re', tpl ? (tpl.include_regex || cfg.include_regex || '') : '');
        setVal('sc-tpl-exc-re', tpl ? (tpl.exclude_regex || cfg.exclude_regex || '') : '');
        setVal('sc-tpl-min-gb', cfg.min_size_gb || 0);
        setVal('sc-tpl-max-gb', cfg.max_size_gb || 0);
        if (byId('sc-tpl-allow-iso')) byId('sc-tpl-allow-iso').checked = cfg.allow_single_iso !== false;
        if (byId('sc-tpl-block-disc')) byId('sc-tpl-block-disc').checked = cfg.block_disc_fragments !== false;
        if (byId('sc-tpl-is-default')) byId('sc-tpl-is-default').checked = !!(tpl && tpl.is_default);
        openModal('sc-template-modal');
    }

    async function saveTemplateFromModal() {
        const id = Number(byId('sc-tpl-id') ? byId('sc-tpl-id').value : 0);
        const payload = {
            name: byId('sc-tpl-name').value.trim(),
            media_type: byId('sc-tpl-media-type').value,
            description: byId('sc-tpl-desc').value.trim(),
            is_default: byId('sc-tpl-is-default').checked,
            include_regex: byId('sc-tpl-inc-re').value.trim(),
            exclude_regex: byId('sc-tpl-exc-re').value.trim(),
            rule_config: {
                resolutions: splitCSV(byId('sc-tpl-resolutions').value),
                hdr_preferred: splitCSV(byId('sc-tpl-hdr-pref').value),
                hdr_excluded: splitCSV(byId('sc-tpl-hdr-excl').value),
                codecs_preferred: splitCSV(byId('sc-tpl-codec-pref').value),
                codecs_excluded: splitCSV(byId('sc-tpl-codec-excl').value),
                must_include: splitCSV(byId('sc-tpl-must-inc').value),
                must_exclude: splitCSV(byId('sc-tpl-must-exc').value),
                min_size_gb: Number(byId('sc-tpl-min-gb').value || 0),
                max_size_gb: Number(byId('sc-tpl-max-gb').value || 0),
                allow_single_iso: byId('sc-tpl-allow-iso').checked,
                block_disc_fragments: byId('sc-tpl-block-disc').checked,
            },
        };
        try {
            if (id > 0) {
                await apiFetch('/rule-templates/' + id, { method: 'PUT', body: payload });
                notify('success', '更新成功', '规则模板已保存');
            } else {
                await apiFetch('/rule-templates', { method: 'POST', body: payload });
                notify('success', '创建成功', '规则模板已创建');
            }
            closeModal('sc-template-modal');
            await loadTemplates();
        } catch (err) {
            notify('error', '保存规则模板失败', err.message);
        }
    }

    async function runRuleSandbox(compileOnly) {
        const tplRaw = byId('sc-sandbox-template') ? byId('sc-sandbox-template').value : '';
        const body = {
            template_id: tplRaw ? Number(tplRaw) : null,
            include_regex: byId('sc-sandbox-include-regex') ? byId('sc-sandbox-include-regex').value.trim() : '',
            exclude_regex: byId('sc-sandbox-exclude-regex') ? byId('sc-sandbox-exclude-regex').value.trim() : '',
        };
        const summaryEl = byId('sc-sandbox-summary');
        const resultsEl = byId('sc-sandbox-results');
        try {
            if (compileOnly) {
                await apiFetch('/rule-templates/compile', { method: 'POST', body });
                if (summaryEl) summaryEl.textContent = '规则编译校验通过';
                notify('success', '编译成功', '规则配置与正则表达式语法合法');
                return;
            }
            body.samples = parseSandboxLines(byId('sc-sandbox-samples') ? byId('sc-sandbox-samples').value : '');
            const res = await apiFetch('/rule-templates/test', { method: 'POST', body });
            const d = res.data || {};
            if (summaryEl) summaryEl.textContent = '命中 ' + (d.matched_count || 0) + ' / ' + (d.total || 0);
            if (resultsEl) {
                resultsEl.innerHTML = (d.results || []).map(r => {
                    const badge = r.matched
                        ? '<span class="sc-chip sc-chip-success">命中 · 评分 ' + escapeHTML(r.score) + '</span>'
                        : '<span class="sc-chip sc-chip-danger">拦截</span>';
                    const tags = (r.matched_tags || []).map(t => '<span class="sc-chip sc-chip-primary">' + escapeHTML(t) + '</span>').join(' ');
                    return '<div class="sc-surface-tonal p-3 space-y-1.5">'
                        + '<div class="flex items-start justify-between gap-2">'
                        + '<span class="font-mono text-[12px] font-bold break-all">' + escapeHTML(r.title) + '</span>'
                        + '<span class="shrink-0">' + badge + '</span></div>'
                        + (tags ? '<div class="flex flex-wrap gap-1">' + tags + '</div>' : '')
                        + (r.reject_reason ? '<div class="text-[11px] sc-danger-text">' + escapeHTML(r.reject_reason) + '</div>' : '')
                        + '</div>';
                }).join('');
            }
        } catch (err) {
            if (summaryEl) summaryEl.textContent = '校验失败: ' + err.message;
            notify('error', '规则校验失败', err.message);
        }
    }

    // ==================== Tab 3: Popular Auto-Subscription ====================

    async function loadPopularTab() {
        try {
            const [cfgRes, runsRes] = await Promise.all([
                apiFetch('/popular/config'),
                apiFetch('/popular/runs?limit=20'),
            ]);
            state.popularConfig = cfgRes.data || {};
            state.popularRuns = Array.isArray(runsRes.data) ? runsRes.data : [];
            renderPopularConfig();
            renderPopularRuns();
        } catch (err) {
            notify('error', '加载榜单配置失败', err.message);
        }
    }

    function renderPopularConfig() {
        const cfg = state.popularConfig || {};
        if (byId('sc-pop-enabled')) byId('sc-pop-enabled').checked = !!cfg.enabled;
        if (byId('sc-pop-skip-lib')) byId('sc-pop-skip-lib').checked = cfg.skip_in_library !== false;
        if (byId('sc-pop-skip-exist')) byId('sc-pop-skip-exist').checked = cfg.skip_existing_subscription !== false;
        if (byId('sc-pop-cron')) byId('sc-pop-cron').value = cfg.cron_expr || '0 */6 * * *';
        if (byId('sc-pop-interval')) byId('sc-pop-interval').value = String(cfg.interval_minutes || 360);
        if (byId('sc-pop-max-add')) byId('sc-pop-max-add').value = String(cfg.max_add_per_run || 10);
        if (byId('sc-pop-movie-tpl')) byId('sc-pop-movie-tpl').value = cfg.default_movie_template_id ? String(cfg.default_movie_template_id) : '';
        if (byId('sc-pop-tv-tpl')) byId('sc-pop-tv-tpl').value = cfg.default_tv_template_id ? String(cfg.default_tv_template_id) : '';

        const grid = byId('sc-pop-sources-grid');
        if (!grid) return;
        const sources = cfg.sources || {};
        grid.innerHTML = POPULAR_SOURCES_META.map(meta => {
            const sc = sources[meta.key] || { enabled: false, min_rating: 7.0, min_year: 2020, max_items: 10 };
            return '<div class="sc-surface-tonal p-3 space-y-2" data-sc-source-card="' + escapeHTML(meta.key) + '">'
                + '<label class="flex items-center justify-between gap-2 cursor-pointer">'
                + '<span class="text-[13px] font-bold">' + escapeHTML(meta.label) + ' <span class="sc-chip sc-chip-neutral ml-1">' + escapeHTML(meta.group) + '</span></span>'
                + '<input type="checkbox" data-sc-src-field="enabled" ' + (sc.enabled ? 'checked' : '') + '></label>'
                + '<div class="grid grid-cols-3 gap-2">'
                + '<div><label class="block text-[10px] sc-muted mb-1">最低评分</label><input type="number" step="0.1" min="0" max="10" data-sc-src-field="min_rating" class="sc-input sc-input--sm" value="' + escapeHTML(sc.min_rating || 0) + '"></div>'
                + '<div><label class="block text-[10px] sc-muted mb-1">最早年份</label><input type="number" min="0" max="2100" data-sc-src-field="min_year" class="sc-input sc-input--sm" value="' + escapeHTML(sc.min_year || 0) + '"></div>'
                + '<div><label class="block text-[10px] sc-muted mb-1">最大抓取</label><input type="number" min="1" max="50" data-sc-src-field="max_items" class="sc-input sc-input--sm" value="' + escapeHTML(sc.max_items || 10) + '"></div>'
                + '</div></div>';
        }).join('');
    }

    function collectPopularConfig() {
        const sources = {};
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-source-card]').forEach(card => {
                const key = card.getAttribute('data-sc-source-card');
                sources[key] = {
                    enabled: !!card.querySelector('[data-sc-src-field="enabled"]').checked,
                    min_rating: Number(card.querySelector('[data-sc-src-field="min_rating"]').value || 0),
                    min_year: Number(card.querySelector('[data-sc-src-field="min_year"]').value || 0),
                    max_items: Number(card.querySelector('[data-sc-src-field="max_items"]').value || 10),
                };
            });
        }
        const mTpl = byId('sc-pop-movie-tpl') ? byId('sc-pop-movie-tpl').value : '';
        const tTpl = byId('sc-pop-tv-tpl') ? byId('sc-pop-tv-tpl').value : '';
        return {
            enabled: byId('sc-pop-enabled') ? byId('sc-pop-enabled').checked : false,
            dry_run_default: false,
            skip_in_library: byId('sc-pop-skip-lib') ? byId('sc-pop-skip-lib').checked : true,
            skip_existing_subscription: byId('sc-pop-skip-exist') ? byId('sc-pop-skip-exist').checked : true,
            cron_expr: byId('sc-pop-cron') ? byId('sc-pop-cron').value.trim() : '0 */6 * * *',
            interval_minutes: Number(byId('sc-pop-interval') ? byId('sc-pop-interval').value : 360),
            max_add_per_run: Number(byId('sc-pop-max-add') ? byId('sc-pop-max-add').value : 10),
            default_movie_template_id: mTpl ? Number(mTpl) : null,
            default_tv_template_id: tTpl ? Number(tTpl) : null,
            sources,
        };
    }

    async function savePopularConfig() {
        try {
            const res = await apiFetch('/popular/config', { method: 'PUT', body: collectPopularConfig() });
            state.popularConfig = res.data;
            notify('success', '保存成功', '榜单自动订阅配置已更新');
        } catch (err) {
            notify('error', '保存配置失败', err.message);
        }
    }

    async function triggerPopularRun() {
        try {
            const res = await apiFetch('/popular/run', { method: 'POST', body: { dry_run: false } });
            const run = res.data || {};
            notify('success', '榜单自动订阅执行完成', '抓取 ' + (run.fetched_count || 0) + ' · 新增 ' + (run.added_count || 0) + ' · 库跳过 ' + (run.skipped_library_count || 0));
            await loadPopularTab();
            await loadContents();
            if (run.id) await openPopularRunDetail(run.id);
        } catch (err) {
            notify('error', '执行失败', err.message);
        }
    }

    function renderPopularRuns() {
        const tbody = byId('sc-pop-runs-tbody');
        if (!tbody) return;
        if (state.popularRuns.length === 0) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-8 sc-muted">暂无运行记录</td></tr>';
            return;
        }
        tbody.innerHTML = state.popularRuns.map(run => {
            const statusCls = run.status === 'completed' ? 'sc-chip-success' : (run.status === 'partial' ? 'sc-chip-warning' : 'sc-chip-danger');
            return '<tr>'
                + '<td><div class="font-bold">#' + escapeHTML(run.id) + '</div><div class="text-[11px] sc-muted">' + escapeHTML((run.started_at || '').slice(0, 19).replace('T', ' ')) + '</div></td>'
                + '<td><span class="sc-chip ' + (run.dry_run ? 'sc-chip-neutral' : 'sc-chip-primary') + '">' + (run.dry_run ? 'Dry-Run' : '真实入库') + '</span></td>'
                + '<td><span class="sc-chip ' + statusCls + '">' + escapeHTML(run.status) + '</span></td>'
                + '<td class="text-[12px]">抓取 ' + escapeHTML(run.fetched_count) + ' · 新增 ' + escapeHTML(run.added_count) + ' · 预演 ' + escapeHTML(run.would_add_count) + ' · 库跳过 ' + escapeHTML(run.skipped_library_count) + ' · 已订 ' + escapeHTML(run.skipped_existing_count) + '</td>'
                + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pop-run-id="' + escapeHTML(run.id) + '">查看明细</button></td>'
                + '</tr>';
        }).join('');
    }

    async function openPopularRunDetail(runID) {
        try {
            const res = await apiFetch('/popular/runs/' + runID);
            const run = res.data || {};
            if (byId('sc-pop-run-modal-title')) byId('sc-pop-run-modal-title').textContent = '运行 #' + run.id + ' 判定明细';
            if (byId('sc-pop-run-modal-meta')) {
                byId('sc-pop-run-modal-meta').innerHTML = '<span class="sc-chip sc-chip-neutral">模式: ' + (run.dry_run ? 'Dry-Run' : '真实入库') + '</span>'
                    + '<span class="sc-chip sc-chip-primary">抓取: ' + escapeHTML(run.fetched_count) + '</span>'
                    + '<span class="sc-chip sc-chip-success">新增/预演: ' + escapeHTML((run.added_count || 0) + (run.would_add_count || 0)) + '</span>'
                    + (run.error_message ? '<div class="w-full text-[11px] sc-warn-text">来源告警：' + escapeHTML(run.error_message) + '</div>' : '');
            }
            const tbody = byId('sc-pop-run-items-tbody');
            if (tbody) {
                const items = Array.isArray(run.items) ? run.items : [];
                if (items.length === 0) {
                    tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">本轮无逐条明细</td></tr>';
                } else {
                    tbody.innerHTML = items.map(it => {
                        const decCls = (it.decision === 'added' || it.decision === 'would_add') ? 'sc-chip-success' : (it.decision === 'failed' ? 'sc-chip-danger' : 'sc-chip-neutral');
                        return '<tr>'
                            + '<td class="text-[11px] font-mono">' + escapeHTML(it.source) + '</td>'
                            + '<td><div class="font-bold">' + escapeHTML(it.title) + '</div><div class="text-[11px] sc-muted">' + escapeHTML(it.year || '-') + ' · ★' + escapeHTML(it.rating || '-') + '</div></td>'
                            + '<td><span class="sc-chip ' + decCls + '">' + escapeHTML(it.decision) + '</span></td>'
                            + '<td class="text-[12px] sc-muted">' + escapeHTML(it.reason || '') + '</td></tr>';
                    }).join('');
                }
            }
            openModal('sc-pop-run-modal');
        } catch (err) {
            notify('error', '读取明细失败', err.message);
        }
    }

    // ==================== Tab 4: MoviePilot Import ====================

    function switchMPMode(mode) {
        state.mpMode = mode;
        const jsonBox = byId('sc-mp-mode-json');
        const apiBox = byId('sc-mp-mode-api');
        if (jsonBox) jsonBox.classList.toggle('hidden', mode !== 'json');
        if (apiBox) apiBox.classList.toggle('hidden', mode !== 'api');
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-mp-mode]').forEach(btn => {
                btn.classList.toggle('is-active', btn.getAttribute('data-sc-mp-mode') === mode);
            });
        }
    }

    async function previewMPImport(mode) {
        const body = { mode };
        if (mode === 'json') {
            body.raw_json = byId('sc-mp-raw-json') ? byId('sc-mp-raw-json').value.trim() : '';
        } else {
            body.base_url = byId('sc-mp-base-url') ? byId('sc-mp-base-url').value.trim() : '';
            body.token = byId('sc-mp-token') ? byId('sc-mp-token').value.trim() : '';
        }
        try {
            const res = await apiFetch('/mp-import/preview', { method: 'POST', body });
            const d = res.data || {};
            state.mpPreviewItems = Array.isArray(d.items) ? d.items : [];
            state.mpSelectedKeys = new Set(
                state.mpPreviewItems.filter(it => !it.already_in_mediahub).map(it => it.key)
            );
            renderMPPreview(d);
            notify('success', '预览完成', '共解析 ' + state.mpPreviewItems.length + ' 条订阅');
        } catch (err) {
            notify('error', '预览失败', err.message);
        }
    }

    function renderMPPreview(data) {
        const section = byId('sc-mp-preview-section');
        if (section) section.classList.remove('hidden');
        const statsEl = byId('sc-mp-preview-stats');
        if (statsEl) {
            statsEl.innerHTML = '<span class="sc-chip sc-chip-primary">共 ' + escapeHTML(data.total || 0) + ' 条</span>'
                + '<span class="sc-chip sc-chip-warning">已在订阅: ' + escapeHTML(data.already_in_mediahub_count || 0) + '</span>'
                + '<span class="sc-chip sc-chip-success">已在媒体库: ' + escapeHTML(data.already_in_library_count || 0) + '</span>';
        }
        const tbody = byId('sc-mp-preview-tbody');
        if (!tbody) return;
        if (state.mpPreviewItems.length === 0) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">未解析到可导入的订阅条目</td></tr>';
            return;
        }
        tbody.innerHTML = state.mpPreviewItems.map(it => {
            const checked = state.mpSelectedKeys.has(it.key) ? 'checked' : '';
            const badges = [];
            if (it.already_in_mediahub) badges.push('<span class="sc-chip sc-chip-warning">已在订阅中</span>');
            if (it.already_in_library) badges.push('<span class="sc-chip sc-chip-success">已在媒体库</span>');
            if (badges.length === 0) badges.push('<span class="sc-chip sc-chip-primary">可新导入</span>');
            return '<tr>'
                + '<td><input type="checkbox" data-sc-mp-key="' + escapeHTML(it.key) + '" ' + checked + '></td>'
                + '<td><div class="font-bold">' + escapeHTML(it.title) + '</div><div class="text-[11px] sc-muted">'
                + escapeHTML((it.year || '-') + (it.tmdb_id ? ' · TMDB:' + it.tmdb_id : '') + (it.season > 0 ? ' · S' + it.season : '')) + '</div></td>'
                + '<td><span class="sc-chip sc-chip-neutral">' + (it.media_type === 'tv' ? '剧集' : '电影') + '</span></td>'
                + '<td><div class="flex flex-wrap gap-1">' + badges.join('') + '</div></td>'
                + '<td class="text-[11px] font-mono sc-muted">' + escapeHTML([it.include_regex, it.exclude_regex].filter(Boolean).join(' / ') || '-') + '</td>'
                + '</tr>';
        }).join('');
    }

    async function executeMPImport() {
        const chosen = state.mpPreviewItems.filter(it => state.mpSelectedKeys.has(it.key));
        if (chosen.length === 0) {
            notify('warning', '未选择条目', '请至少勾选一条待导入订阅');
            return;
        }
        const tplRaw = byId('sc-mp-target-template') ? byId('sc-mp-target-template').value : '';
        const enabled = byId('sc-mp-import-enabled') ? byId('sc-mp-import-enabled').checked : true;
        try {
            const res = await apiFetch('/mp-import/execute', {
                method: 'POST',
                body: {
                    items: chosen,
                    rule_template_id: tplRaw ? Number(tplRaw) : null,
                    enabled,
                },
            });
            const d = res.data || {};
            const box = byId('sc-mp-execute-result');
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '导入完成：<strong>新增 ' + escapeHTML(d.added || 0) + '</strong> · 跳过 ' + escapeHTML(d.skipped || 0) + ' · 失败 ' + escapeHTML(d.failed || 0);
            }
            notify('success', 'MP 订阅导入完成', '新增 ' + (d.added || 0) + ' / 跳过 ' + (d.skipped || 0));
            await loadContents();
        } catch (err) {
            notify('error', '导入失败', err.message);
        }
    }

    // ==================== Event Wiring ====================

    function bindEvents() {
        const doc = global.document;
        if (!doc) return;

        doc.addEventListener('click', ev => {
            if (ev.target && ev.target.classList && (ev.target.classList.contains('sc-modal-root') || ev.target.classList.contains('sc-drawer-root')) && ev.target.id) {
                closeModal(ev.target.id);
                return;
            }

            const tabBtn = ev.target.closest ? ev.target.closest('[data-sc-tab]') : null;
            if (tabBtn) { switchTab(tabBtn.getAttribute('data-sc-tab')); return; }

            const viewBtn = ev.target.closest ? ev.target.closest('[data-sc-view]') : null;
            if (viewBtn) { setViewMode(viewBtn.getAttribute('data-sc-view')); return; }

            const kpiBtn = ev.target.closest ? ev.target.closest('[data-sc-kpi]') : null;
            if (kpiBtn) { applyKPIFilter(kpiBtn.getAttribute('data-sc-kpi')); return; }

            const mpModeBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-mode]') : null;
            if (mpModeBtn) { switchMPMode(mpModeBtn.getAttribute('data-sc-mp-mode')); return; }

            const closeBtn = ev.target.closest ? ev.target.closest('[data-sc-close-modal]') : null;
            if (closeBtn) { closeModal(closeBtn.getAttribute('data-sc-close-modal')); return; }

            const batchBtn = ev.target.closest ? ev.target.closest('[data-sc-batch]') : null;
            if (batchBtn) { runBatchContents(batchBtn.getAttribute('data-sc-batch')); return; }

            const rowAction = ev.target.closest ? ev.target.closest('[data-sc-action]') : null;
            if (rowAction) {
                const action = rowAction.getAttribute('data-sc-action');
                const id = Number(rowAction.getAttribute('data-sc-id'));
                const item = state.contents.find(c => c.id === id);
                if (action === 'edit' && item) openContentModal(item);
                if (action === 'search') openSearchDrawer(id, false, '');
                if (action === 'delete') deleteContentSubscription(item || id, false);
                return;
            }

            if (!ev.target.closest || !ev.target.closest('.sc-poster-check-wrap, [data-sc-select-id], [data-sc-action]')) {
                const posterCard = ev.target.closest ? ev.target.closest('[data-sc-card-id]') : null;
                if (posterCard) {
                    const cardId = Number(posterCard.getAttribute('data-sc-card-id'));
                    const cardItem = state.contents.find(c => c.id === cardId);
                    if (cardItem) openContentModal(cardItem);
                    return;
                }
            }

            const transferBtn = ev.target.closest ? ev.target.closest('[data-sc-transfer-slug]') : null;
            if (transferBtn && !transferBtn.disabled && state.activeSearchSubID > 0) {
                const slug = String(transferBtn.getAttribute('data-sc-transfer-slug') || '').trim();
                if (slug) {
                    openSearchDrawer(state.activeSearchSubID, true, slug, transferBtn);
                }
                return;
            }

            const tplAction = ev.target.closest ? ev.target.closest('[data-sc-tpl-action]') : null;
            if (tplAction) {
                const action = tplAction.getAttribute('data-sc-tpl-action');
                const id = Number(tplAction.getAttribute('data-sc-id'));
                const tpl = state.templates.find(t => t.id === id);
                if (action === 'edit' && tpl) openTemplateModal(tpl);
                if (action === 'sandbox') {
                    if (byId('sc-sandbox-template')) byId('sc-sandbox-template').value = String(id);
                    runRuleSandbox(false);
                }
                if (action === 'delete') {
                    confirmAction({
                        type: 'danger',
                        title: '删除规则模板',
                        message: '确认删除规则模板「' + (tpl ? tpl.name : id) + '」吗？',
                        confirmText: '确认删除',
                    }).then(ok => {
                        if (!ok) return;
                        return apiFetch('/rule-templates/' + id, { method: 'DELETE' })
                            .then(() => { notify('success', '已删除模板', ''); loadTemplates(); });
                    }).catch(err => notify('error', '删除失败', err.message));
                }
                return;
            }

            const popRunBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-run-id]') : null;
            if (popRunBtn) {
                openPopularRunDetail(Number(popRunBtn.getAttribute('data-sc-pop-run-id')));
                return;
            }

            const ptMPModeBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-mp-mode]') : null;
            if (ptMPModeBtn) {
                switchPTMPMode(ptMPModeBtn.getAttribute('data-sc-pt-mp-mode'));
                return;
            }

            const ptSiteAct = ev.target.closest ? ev.target.closest('[data-sc-pt-site-action]') : null;
            if (ptSiteAct) {
                const action = ptSiteAct.getAttribute('data-sc-pt-site-action');
                const id = Number(ptSiteAct.getAttribute('data-sc-id'));
                const site = state.ptSites.find(s => s.id === id);
                if (action === 'search-site' && site) {
                    selectOnlyPTSite(id, { autoSearch: false, focusInput: true, scrollToSearch: true });
                    return;
                }
                if (action === 'edit' && site) openPTSiteModal(site);
                if (action === 'test' && site) testPTSite(site);
                if (action === 'toggle' && site) togglePTSiteEnabled(site);
                if (action === 'delete' && site) {
                    confirmAction({
                        type: 'danger',
                        title: '删除 PT 站点',
                        message: '确认删除 PT 站点「' + site.name + '」吗？',
                        confirmText: '确认删除',
                    }).then(ok => {
                        if (!ok) return;
                        return apiFetch('/pt/sites/' + id, { method: 'DELETE' })
                            .then(() => { notify('success', 'PT 站点已删除', ''); loadPTSites(); });
                    }).catch(err => notify('error', '删除站点失败', err.message));
                }
                return;
            }

            const ptPresetBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-sites-preset]') : null;
            if (ptPresetBtn) {
                applyPTSitePreset(ptPresetBtn.getAttribute('data-sc-pt-sites-preset'));
                return;
            }

            const ptOnlyBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-only-site]') : null;
            if (ptOnlyBtn) {
                selectOnlyPTSite(Number(ptOnlyBtn.getAttribute('data-sc-pt-only-site')), { autoSearch: true });
                return;
            }

            const ptFilterSiteBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-filter-site]') : null;
            if (ptFilterSiteBtn) {
                state.ptSearchFilterSite = ptFilterSiteBtn.getAttribute('data-sc-pt-filter-site') || 'all';
                renderPTSearchResults(null);
                return;
            }

            const ptPushBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-push-idx]') : null;
            if (ptPushBtn && !ptPushBtn.disabled) {
                const idx = Number(ptPushBtn.getAttribute('data-sc-pt-push-idx'));
                pushPTSearchCandidate(idx, false, ptPushBtn);
                return;
            }

            const rhProvAct = ev.target.closest ? ev.target.closest('[data-sc-rh-action]') : null;
            if (rhProvAct) {
                const action = rhProvAct.getAttribute('data-sc-rh-action');
                const key = rhProvAct.getAttribute('data-sc-rh-key') || '';
                const prov = state.rhProviders.find(p => p.provider_key === key);
                if (action === 'config' && prov) openRHProviderModal(prov);
                if (action === 'toggle' && prov) toggleRHProviderEnabled(prov);
                if (action === 'ping' && prov) pingRHProvider(prov);
                if (action === 'checkin' && prov) checkinRHProvider(prov);
                return;
            }

            const rhUnlockBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-unlock-idx]') : null;
            if (rhUnlockBtn) {
                unlockRHCandidate(Number(rhUnlockBtn.getAttribute('data-sc-rh-unlock-idx')));
                return;
            }

            const rhTransferBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-transfer-idx]') : null;
            if (rhTransferBtn) {
                const idx = Number(rhTransferBtn.getAttribute('data-sc-rh-transfer-idx'));
                transferRHCandidate(idx, false);
                return;
            }

            const rhSnapBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-snapshot-id]') : null;
            if (rhSnapBtn) {
                viewRHSnapshotDetail(Number(rhSnapBtn.getAttribute('data-sc-rh-snapshot-id')));
                return;
            }

            const tmdbPick = ev.target.closest ? ev.target.closest('[data-sc-tmdb-pick]') : null;
            if (tmdbPick) {
                const box = byId('sc-tmdb-search-results');
                const idx = Number(tmdbPick.getAttribute('data-sc-tmdb-pick'));
                const picked = box && box._items ? box._items[idx] : null;
                if (picked) {
                    const mt = (picked.media_type === 'tv' || picked.type === 'tv') ? 'tv' : 'movie';
                    byId('sc-f-title').value = picked.title || picked.name || '';
                    byId('sc-f-original-title').value = picked.original_title || picked.original_name || '';
                    byId('sc-f-media-type').value = mt;
                    byId('sc-f-tmdb-id').value = String(picked.tmdb_id || picked.id || 0);
                    byId('sc-f-year').value = String(picked.year || (picked.release_date || picked.first_air_date || '').slice(0, 4) || 0);
                    byId('sc-f-season').value = mt === 'tv' ? '1' : '0';
                    byId('sc-f-poster-path').value = picked.poster_path || '';
                    byId('sc-f-overview').value = picked.overview || '';
                    box.classList.add('hidden');
                }
            }
        });

        doc.addEventListener('change', ev => {
            const t = ev.target;
            if (!t) return;
            if (t.id === 'sc-select-all-contents' || t.id === 'sc-select-all-grid') {
                if (t.checked) state.contents.forEach(c => state.selectedContentIDs.add(c.id));
                else state.selectedContentIDs.clear();
                renderContents();
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-select-id')) {
                const id = Number(t.getAttribute('data-sc-select-id'));
                if (t.checked) state.selectedContentIDs.add(id);
                else state.selectedContentIDs.delete(id);
                if (doc.querySelectorAll) {
                    doc.querySelectorAll('[data-sc-select-id="' + id + '"]').forEach(cb => {
                        cb.checked = t.checked;
                        const card = cb.closest ? cb.closest('.sc-poster-card') : null;
                        if (card) card.classList.toggle('is-selected', t.checked);
                    });
                }
                syncBatchBar();
                return;
            }
            if (t.id === 'sc-mp-select-all') {
                if (t.checked) state.mpPreviewItems.forEach(it => state.mpSelectedKeys.add(it.key));
                else state.mpSelectedKeys.clear();
                renderMPPreview({
                    total: state.mpPreviewItems.length,
                    already_in_mediahub_count: state.mpPreviewItems.filter(i => i.already_in_mediahub).length,
                    already_in_library_count: state.mpPreviewItems.filter(i => i.already_in_library).length,
                });
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-mp-key')) {
                const k = t.getAttribute('data-sc-mp-key');
                if (t.checked) state.mpSelectedKeys.add(k);
                else state.mpSelectedKeys.delete(k);
                return;
            }
            if (t.id === 'sc-filter-media-type' || t.id === 'sc-filter-status' || t.id === 'sc-filter-source') {
                state.page = 1;
                loadContents();
                return;
            }
            if (t.id === 'sc-backup-file' || t.id === 'sc-mp-json-file' || t.id === 'sc-pt-mp-json-file') {
                const file = t.files && t.files[0];
                if (!file) return;
                const reader = new global.FileReader();
                reader.onload = () => {
                    const targetId = t.id === 'sc-backup-file'
                        ? 'sc-backup-json-input'
                        : (t.id === 'sc-pt-mp-json-file' ? 'sc-pt-mp-raw-json' : 'sc-mp-raw-json');
                    if (byId(targetId)) byId(targetId).value = String(reader.result || '');
                };
                reader.readAsText(file);
            }
            if (t.id === 'sc-pt-search-site-select') {
                const val = String(t.value || '');
                if (val === 'all') {
                    applyPTSitePreset('all');
                } else if (val.startsWith('site:')) {
                    selectOnlyPTSite(Number(val.slice(5)), { autoSearch: false });
                }
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-pt-search-site')) {
                syncPTSiteSelectionUI(true);
                return;
            }
            if (t.id === 'sc-pt-res-matched-only' || t.id === 'sc-pt-res-free-only' || t.id === 'sc-pt-res-sort') {
                renderPTSearchResults(null);
                return;
            }
            if (t.id === 'sc-pt-hist-status') {
                loadPTHistory();
                return;
            }
            if (t.id === 'sc-pt-search-sub') {
                const subId = Number(t.value || 0);
                const pool = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
                const sub = pool.find(c => c.id === subId);
                if (sub && byId('sc-pt-search-keyword') && !byId('sc-pt-search-keyword').value.trim()) {
                    byId('sc-pt-search-keyword').value = sub.title || '';
                }
                return;
            }
            if (t.id === 'sc-rh-search-sub') {
                const subId = Number(t.value || 0);
                const pool = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
                const sub = pool.find(c => c.id === subId);
                if (sub && byId('sc-rh-search-keyword') && !byId('sc-rh-search-keyword').value.trim()) {
                    byId('sc-rh-search-keyword').value = sub.title || '';
                }
                return;
            }
        });

        const onClick = (id, fn) => { const el = byId(id); if (el) el.addEventListener('click', fn); };
        onClick('sc-btn-refresh-contents', loadContents);
        onClick('sc-btn-add-content', () => openContentModal(null));
        onClick('sc-btn-save-content', saveContentFromModal);
        onClick('sc-btn-modal-delete-content', () => {
            if (state.editingContent) deleteContentSubscription(state.editingContent, true);
        });
        onClick('sc-btn-modal-search-content', () => {
            if (!state.editingContent) return;
            const id = state.editingContent.id;
            closeModal('sc-content-modal');
            openSearchDrawer(id, false, '');
        });
        onClick('sc-btn-modal-pt-search', () => {
            if (!state.editingContent) return;
            const item = state.editingContent;
            closeModal('sc-content-modal');
            jumpToPTSearchForSubscription(item);
        });
        onClick('sc-btn-tmdb-search', searchTMDBForModal);
        onClick('sc-btn-export-backup', exportBackupJSON);
        onClick('sc-btn-open-import', () => openModal('sc-backup-import-modal'));
        onClick('sc-btn-confirm-import', importBackupJSON);
        onClick('sc-page-prev', () => { if (state.page > 1) { state.page--; loadContents(); } });
        onClick('sc-page-next', () => { if (state.page * state.pageSize < state.total) { state.page++; loadContents(); } });
        onClick('sc-btn-add-template', () => openTemplateModal(null));
        onClick('sc-btn-save-template', saveTemplateFromModal);
        onClick('sc-btn-sandbox-compile', () => runRuleSandbox(true));
        onClick('sc-btn-sandbox-run', () => runRuleSandbox(false));
        onClick('sc-btn-popular-save', savePopularConfig);
        onClick('sc-btn-popular-run', () => triggerPopularRun());
        onClick('sc-btn-popular-refresh-runs', loadPopularTab);
        onClick('sc-btn-mp-preview-json', () => previewMPImport('json'));
        onClick('sc-btn-mp-preview-api', () => previewMPImport('api'));
        onClick('sc-btn-mp-select-new', () => {
            state.mpSelectedKeys = new Set(state.mpPreviewItems.filter(it => !it.already_in_mediahub).map(it => it.key));
            renderMPPreview({
                total: state.mpPreviewItems.length,
                already_in_mediahub_count: state.mpPreviewItems.filter(i => i.already_in_mediahub).length,
                already_in_library_count: state.mpPreviewItems.filter(i => i.already_in_library).length,
            });
        });
        onClick('sc-btn-mp-execute', executeMPImport);
        onClick('sc-btn-pt-save-config', savePTConfig);
        onClick('sc-btn-pt-rss-run', () => runPTRSS(false));
        onClick('sc-btn-pt-refresh-sites', loadPTSites);
        onClick('sc-btn-pt-add-site', () => openPTSiteModal(null));
        onClick('sc-btn-pt-save-site', savePTSiteFromModal);
        onClick('sc-btn-pt-open-mp-import', () => {
            const box = byId('sc-pt-mp-import-result');
            if (box) box.classList.add('hidden');
            openModal('sc-pt-mp-import-modal');
        });
        onClick('sc-btn-pt-mp-import-run', importMPSites);
        onClick('sc-btn-pt-sync-snapshot', syncPTSnapshot);
        onClick('sc-btn-pt-search', runPTSearch);
        onClick('sc-btn-pt-refresh-history', loadPTHistory);
        onClick('sc-btn-rh-refresh', loadRHProviders);
        onClick('sc-btn-rh-save-provider', saveRHProviderFromModal);
        onClick('sc-btn-rh-search', runRHSearch);
        onClick('sc-btn-rh-check115', check115ForCurrentResults);
        onClick('sc-btn-rh-refresh-snapshots', loadRHSnapshots);

        const contentForm = byId('sc-content-form');
        if (contentForm) {
            contentForm.addEventListener('submit', ev => {
                if (ev && typeof ev.preventDefault === 'function') ev.preventDefault();
                saveContentFromModal();
            });
        }

        doc.addEventListener('keydown', ev => {
            if (!ev) return;
            if (ev.key === 'Escape') {
                if (ev.defaultPrevented || isConfirmDialogOpen()) return;
                if (closeTopModal() && typeof ev.preventDefault === 'function') {
                    ev.preventDefault();
                }
                return;
            }
            if ((ev.key === 'Enter' || ev.key === ' ') && ev.target && ev.target.closest) {
                const card = ev.target.closest('[data-sc-card-id]');
                if (card && ev.target === card) {
                    if (typeof ev.preventDefault === 'function') ev.preventDefault();
                    const id = Number(card.getAttribute('data-sc-card-id'));
                    const item = state.contents.find(c => c.id === id);
                    if (item) openContentModal(item);
                }
            }
        });

        const ptKwInput = byId('sc-pt-search-keyword');
        if (ptKwInput) {
            ptKwInput.addEventListener('keydown', ev => {
                if (ev && ev.key === 'Enter') {
                    if (typeof ev.preventDefault === 'function') ev.preventDefault();
                    runPTSearch();
                }
            });
        }

        const ptResFilter = byId('sc-pt-res-filter');
        if (ptResFilter) {
            ptResFilter.addEventListener('input', () => {
                renderPTSearchResults(null);
            });
        }

        const qInput = byId('sc-filter-q');
        if (qInput) {
            let timer = null;
            qInput.addEventListener('input', () => {
                clearTimeout(timer);
                timer = setTimeout(() => { state.page = 1; loadContents(); }, 250);
            });
        }
    }

    // ==================== Tab 5: PT Subscription Engine & Sites ====================

    function formatBytesHuman(bytes) {
        const n = Number(bytes || 0);
        if (!Number.isFinite(n) || n <= 0) return '-';
        const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
        let v = n;
        let idx = 0;
        while (v >= 1024 && idx < units.length - 1) {
            v /= 1024;
            idx++;
        }
        return v.toFixed(v >= 100 ? 0 : (v >= 10 ? 1 : 2)) + ' ' + units[idx];
    }

    function populatePTSearchSubscriptions() {
        const sel = byId('sc-pt-search-sub');
        if (!sel) return;
        const prev = sel.value;
        const list = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
        let html = '<option value="">不绑定订阅（按默认高质量模板评分）</option>';
        list.forEach(sub => {
            const seasonTag = sub.media_type === 'tv' && sub.season > 0 ? (' S' + String(sub.season).padStart(2, '0')) : '';
            html += '<option value="' + escapeHTML(sub.id) + '">' + escapeHTML(sub.title + seasonTag + (sub.year ? ' (' + sub.year + ')' : '')) + '</option>';
        });
        sel.innerHTML = html;
        if (prev) sel.value = prev;
    }

    async function loadPTSubscriptionOptions() {
        const pageSize = 100;
        const maxPages = 20;
        const collected = [];
        const seenIDs = new Set();
        try {
            for (let page = 1; page <= maxPages; page++) {
                const params = new URLSearchParams();
                params.set('page', String(page));
                params.set('page_size', String(pageSize));
                const res = await apiFetch('/contents?' + params.toString());
                const data = res.data || res;
                const items = Array.isArray(data.items) ? data.items : [];
                const total = Number(data.total || 0);
                items.forEach(it => {
                    if (it && !seenIDs.has(it.id)) {
                        seenIDs.add(it.id);
                        collected.push(it);
                    }
                });
                if (items.length < pageSize || (total > 0 && collected.length >= total)) {
                    break;
                }
            }
            if (collected.length > 0 || state.contents.length === 0) {
                state.ptAllSubscriptions = collected;
            }
            populatePTSearchSubscriptions();
            populateRHSearchSubscriptions();
        } catch (_) {
            populatePTSearchSubscriptions();
            populateRHSearchSubscriptions();
        }
    }

    async function loadPTTab() {
        state.ptLoaded = true;
        const p = Promise.all([
            loadPTConfig(),
            loadPTSites(),
            loadPTSubscriptionOptions(),
            loadPTSnapshots(),
            loadPTHistory(),
        ]);
        state.ptLoadPromise = p;
        return p;
    }

    async function loadPTConfig() {
        try {
            const res = await apiFetch('/pt/config');
            const cfg = res.data || {};
            state.ptConfig = cfg;
            state.ptClients = Array.isArray(cfg.download_clients) ? cfg.download_clients : [];
            renderPTConfig(cfg);
        } catch (err) {
            notify('error', '加载 PT 引擎配置失败', err.message);
        }
    }

    function renderPTConfig(cfg) {
        const setChecked = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        setChecked('sc-pt-rss-enabled', cfg.rss_enabled);
        setChecked('sc-pt-prefer-free', cfg.prefer_free_only);
        setChecked('sc-pt-skip-lib', cfg.skip_in_library !== false);
        setVal('sc-pt-rss-interval', cfg.rss_interval_minutes || 15);
        setVal('sc-pt-save-path', cfg.default_save_path || '/media/待上传/');
        setVal('sc-pt-category', cfg.default_category || '115');
        setVal('sc-pt-max-push', cfg.max_push_per_tick || 10);

        const sel = byId('sc-pt-default-client');
        if (sel) {
            let html = '<option value="">自动选择默认 qBittorrent</option>';
            state.ptClients.forEach(c => {
                const tag = c.is_default ? ' [默认]' : '';
                html += '<option value="' + escapeHTML(c.id) + '">' + escapeHTML(c.name + ' (' + c.client_type + ')' + tag) + '</option>';
            });
            sel.innerHTML = html;
            sel.value = cfg.default_client_id ? String(cfg.default_client_id) : '';
        }

        const pushClientSel = byId('sc-pt-push-client');
        if (pushClientSel) {
            const prev = pushClientSel.value;
            let html = '<option value="">使用引擎默认下载器</option>';
            state.ptClients.forEach(c => {
                const tag = c.is_default ? ' [默认]' : '';
                html += '<option value="' + escapeHTML(c.id) + '">' + escapeHTML(c.name + ' (' + c.client_type + ')' + tag) + '</option>';
            });
            pushClientSel.innerHTML = html;
            if (prev) pushClientSel.value = prev;
        }
        const pushPathEl = byId('sc-pt-push-save-path');
        if (pushPathEl && !pushPathEl.value) {
            pushPathEl.value = cfg.default_save_path || '';
        }
        const pushCatEl = byId('sc-pt-push-category');
        if (pushCatEl && !pushCatEl.value) {
            pushCatEl.value = cfg.default_category || '';
        }
    }

    async function savePTConfig() {
        const clientRaw = byId('sc-pt-default-client') ? byId('sc-pt-default-client').value : '';
        const payload = {
            rss_enabled: Boolean(byId('sc-pt-rss-enabled') && byId('sc-pt-rss-enabled').checked),
            rss_interval_minutes: Number((byId('sc-pt-rss-interval') && byId('sc-pt-rss-interval').value) || 15),
            dry_run_default: false,
            default_client_id: clientRaw ? Number(clientRaw) : null,
            default_save_path: (byId('sc-pt-save-path') && byId('sc-pt-save-path').value.trim()) || '/media/待上传/',
            default_category: (byId('sc-pt-category') && byId('sc-pt-category').value.trim()) || '115',
            prefer_free_only: Boolean(byId('sc-pt-prefer-free') && byId('sc-pt-prefer-free').checked),
            max_push_per_tick: Number((byId('sc-pt-max-push') && byId('sc-pt-max-push').value) || 10),
            skip_in_library: Boolean(byId('sc-pt-skip-lib') && byId('sc-pt-skip-lib').checked),
        };
        try {
            const res = await apiFetch('/pt/config', { method: 'PUT', body: payload });
            state.ptConfig = res.data || payload;
            renderPTConfig(state.ptConfig);
            notify('success', 'PT 引擎配置已保存', '');
        } catch (err) {
            notify('error', '保存配置失败', err.message);
        }
    }

    async function runPTRSS(dryRun) {
        const isDry = Boolean(dryRun);
        const box = byId('sc-pt-rss-result');
        if (box) {
            box.classList.remove('hidden');
            box.innerHTML = '<div class="sc-muted">正在拉取站点 RSS 并匹配内容订阅...</div>';
        }
        try {
            const res = await apiFetch('/pt/rss/run', {
                method: 'POST',
                body: { dry_run: isDry },
            });
            const d = res.data || {};
            if (box) {
                const matchesHTML = (d.matches || []).slice(0, 10).map(m => (
                    '<div class="flex flex-wrap items-center justify-between gap-2 py-1 sc-divider-top">'
                    + '<div class="min-w-0 truncate"><b>' + escapeHTML(m.site_name) + '</b> · ' + escapeHTML(m.torrent_title) + '</div>'
                    + '<div class="flex items-center gap-1.5">' + renderPTStatusBadge(m.status, m.dry_run) + '<span class="sc-muted">' + escapeHTML(m.message || '') + '</span></div>'
                    + '</div>'
                )).join('');
                box.innerHTML = '<div class="flex flex-wrap items-center gap-2">'
                    + '<span class="sc-chip sc-chip-primary">RSS 执行完成</span>'
                    + '<span class="sc-chip sc-chip-neutral">轮询站点 ' + escapeHTML(d.sites_polled || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">解析种子 ' + escapeHTML(d.fetched_total || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-primary">命中订阅 ' + escapeHTML(d.matched_total || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-success">已推送 ' + escapeHTML(d.pushed_count || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">防重跳过 ' + escapeHTML(d.skipped_duplicate || 0) + '</span>'
                    + (d.failed_count ? '<span class="sc-chip sc-chip-danger">失败 ' + escapeHTML(d.failed_count) + '</span>' : '')
                    + '</div>' + matchesHTML;
            }
            notify('success', 'RSS 执行完成', '命中 ' + (d.matched_total || 0) + ' 条，已推送 ' + (d.pushed_count || 0) + ' 条');
            loadPTSites();
            loadPTHistory();
        } catch (err) {
            if (box) box.innerHTML = '<div class="sc-danger-text font-bold">' + escapeHTML(err.message) + '</div>';
            notify('error', 'RSS 执行失败', err.message);
        }
    }

    async function loadPTSites() {
        try {
            const res = await apiFetch('/pt/sites');
            state.ptSites = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderPTSitesTable();
            renderPTSearchSiteChips();
        } catch (err) {
            notify('error', '加载 PT 站点失败', err.message);
        }
    }

    function renderPTSitesTable() {
        const tbody = byId('sc-pt-sites-tbody');
        if (!tbody) return;
        if (!state.ptSites.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-8 sc-muted">暂无 PT 站点，可点击「新增站点」或「从 MP 导入站点」</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptSites.map(site => {
            const credBadges = [
                site.has_rss_url ? '<span class="sc-chip sc-chip-success" title="' + escapeHTML(site.rss_url_masked || '') + '">RSS 已配置</span>' : '<span class="sc-chip sc-chip-neutral">无 RSS</span>',
                site.has_cookie ? '<span class="sc-chip sc-chip-primary">Cookie 已配置</span>' : '',
                site.has_api_key ? '<span class="sc-chip sc-chip-primary">API Key 已配置</span>' : '',
            ].filter(Boolean).join(' ');
            const rssStatus = site.last_rss_status === 'ok'
                ? '<span class="sc-chip sc-chip-success">成功 · ' + escapeHTML(site.last_rss_count || 0) + ' 条</span>'
                : (site.last_rss_status === 'error'
                    ? '<span class="sc-chip sc-chip-danger" title="' + escapeHTML(site.last_rss_error || '') + '">失败</span><div class="text-[11px] sc-danger-text mt-1 sc-truncate-220">' + escapeHTML(site.last_rss_error || '') + '</div>'
                    : '<span class="sc-chip sc-chip-neutral">未运行</span>');
            return '<tr>'
                + '<td><div class="font-black">' + escapeHTML(site.name) + '</div>'
                + '<div class="text-[11px] sc-muted font-mono">' + escapeHTML(site.domain) + ' · ' + escapeHTML(site.adapter_type) + '</div></td>'
                + '<td><div class="flex flex-wrap gap-1">' + credBadges + '</div>'
                + (site.rss_url_masked ? '<div class="text-[11px] sc-muted font-mono sc-truncate-260 mt-1">' + escapeHTML(site.rss_url_masked) + '</div>' : '')
                + '</td>'
                + '<td><div class="flex flex-wrap gap-1">'
                + (site.enabled ? '<span class="sc-chip sc-chip-success">已启用</span>' : '<span class="sc-chip sc-chip-neutral">已停用</span>')
                + (site.rss_enabled ? '<span class="sc-chip sc-chip-neutral">RSS</span>' : '')
                + (site.search_enabled ? '<span class="sc-chip sc-chip-neutral">搜索</span>' : '')
                + (site.proxy_enabled ? '<span class="sc-chip sc-chip-warning">代理</span>' : '')
                + '<span class="sc-chip sc-chip-neutral">P' + escapeHTML(site.priority || 100) + '</span>'
                + '</div></td>'
                + '<td>' + rssStatus + '</td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + (site.enabled && site.search_enabled ? '<button type="button" class="ra-act-btn ra-act-btn--blue" data-sc-pt-site-action="search-site" data-sc-id="' + escapeHTML(site.id) + '">搜资源</button>' : '')
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pt-site-action="test" data-sc-id="' + escapeHTML(site.id) + '">测试</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pt-site-action="edit" data-sc-id="' + escapeHTML(site.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-pt-site-action="toggle" data-sc-id="' + escapeHTML(site.id) + '">' + (site.enabled ? '停用' : '启用') + '</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-pt-site-action="delete" data-sc-id="' + escapeHTML(site.id) + '">删除</button>'
                + '</div></td>'
                + '</tr>';
        }).join('');
    }

    function getSearchablePTSites() {
        return state.ptSites.filter(s => s.enabled && s.search_enabled);
    }

    function syncPTSiteSelectionUI(rebuildOptions) {
        const searchable = getSearchablePTSites();
        const doc = global.document;
        let selectedIDs = [];
        if (doc && typeof doc.querySelectorAll === 'function') {
            const cbs = Array.from(doc.querySelectorAll('[data-sc-pt-search-site]'));
            cbs.forEach(cb => {
                const sid = Number(cb.getAttribute('data-sc-pt-search-site'));
                if (cb.checked) selectedIDs.push(sid);
                const pill = cb.closest ? cb.closest('.sc-site-pill') : null;
                if (pill && pill.classList) pill.classList.toggle('is-checked', Boolean(cb.checked));
            });
            if (cbs.length === 0 && searchable.length > 0) {
                selectedIDs = searchable.map(s => s.id);
            }
        } else {
            selectedIDs = searchable.map(s => s.id);
        }

        const countEl = byId('sc-pt-site-selected-count');
        if (countEl) {
            countEl.textContent = '已选 ' + selectedIDs.length + ' / ' + searchable.length + ' 站';
        }

        const sel = byId('sc-pt-search-site-select');
        if (sel) {
            if (rebuildOptions !== false) {
                let html = '<option value="all">全部启用站点（' + searchable.length + ' 站）</option>';
                html += '<option value="custom">自定义多选（已选 ' + selectedIDs.length + ' 站）</option>';
                searchable.forEach(s => {
                    html += '<option value="site:' + escapeHTML(s.id) + '">仅搜 · ' + escapeHTML(s.name) + '</option>';
                });
                sel.innerHTML = html;
            }
            if (searchable.length > 0 && selectedIDs.length === searchable.length) {
                sel.value = 'all';
            } else if (selectedIDs.length === 1) {
                sel.value = 'site:' + selectedIDs[0];
            } else {
                sel.value = 'custom';
            }
        }
        return selectedIDs;
    }

    function renderPTSearchSiteChips() {
        const box = byId('sc-pt-search-site-chips');
        const searchable = getSearchablePTSites();
        if (box) {
            if (!searchable.length) {
                box.innerHTML = '<span class="sc-muted">暂无启用搜索的 PT 站点</span>';
            } else {
                box.innerHTML = searchable.map(s => (
                    '<span class="sc-site-pill is-checked" data-sc-pt-pill="' + escapeHTML(s.id) + '">'
                    + '<label class="sc-site-pill-check">'
                    + '<input type="checkbox" data-sc-pt-search-site="' + escapeHTML(s.id) + '" checked>'
                    + '<span>' + escapeHTML(s.name) + '</span>'
                    + '</label>'
                    + '<button type="button" class="sc-site-pill-only" data-sc-pt-only-site="' + escapeHTML(s.id) + '" title="仅搜索 ' + escapeHTML(s.name) + '">单搜</button>'
                    + '</span>'
                )).join('');
            }
        }
        syncPTSiteSelectionUI(true);
    }

    function applyPTSitePreset(preset) {
        const doc = global.document;
        if (!doc || typeof doc.querySelectorAll !== 'function') return;
        const cbs = Array.from(doc.querySelectorAll('[data-sc-pt-search-site]'));
        cbs.forEach(cb => {
            if (preset === 'all') cb.checked = true;
            else if (preset === 'clear') cb.checked = false;
            else if (preset === 'invert') cb.checked = !cb.checked;
        });
        syncPTSiteSelectionUI(true);
    }

    function selectOnlyPTSite(siteId, options) {
        const opts = options || {};
        const targetId = Number(siteId);
        const doc = global.document;
        if (doc && typeof doc.querySelectorAll === 'function') {
            const cbs = Array.from(doc.querySelectorAll('[data-sc-pt-search-site]'));
            cbs.forEach(cb => {
                cb.checked = Number(cb.getAttribute('data-sc-pt-search-site')) === targetId;
            });
        }
        syncPTSiteSelectionUI(true);
        if (opts.scrollToSearch) {
            const card = byId('sc-pt-search-card');
            if (card && typeof card.scrollIntoView === 'function') {
                card.scrollIntoView({ behavior: 'smooth', block: 'start' });
            }
        }
        const kwInput = byId('sc-pt-search-keyword');
        const kw = (kwInput && kwInput.value.trim()) || '';
        const subID = Number((byId('sc-pt-search-sub') && byId('sc-pt-search-sub').value) || 0);
        if (opts.autoSearch && (kw || subID > 0)) {
            return runPTSearch();
        }
        if ((opts.focusInput || opts.autoSearch) && kwInput && typeof kwInput.focus === 'function') {
            kwInput.focus();
        }
        return null;
    }

    function openPTSiteModal(site) {
        const isEdit = Boolean(site && site.id);
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setText('sc-pt-site-modal-title', isEdit ? ('编辑 PT 站点 · ' + site.name) : '新增 PT 站点');
        setVal('sc-pt-f-id', isEdit ? site.id : '');
        setVal('sc-pt-f-name', isEdit ? site.name : '');
        setVal('sc-pt-f-adapter', isEdit ? site.adapter_type : 'nexusphp');
        setVal('sc-pt-f-site-url', isEdit ? site.site_url : '');
        setVal('sc-pt-f-domain', isEdit ? site.domain : '');
        // NEVER backfill plaintext credentials into inputs!
        setVal('sc-pt-f-rss-url', '');
        setVal('sc-pt-f-cookie', '');
        setVal('sc-pt-f-api-key', '');
        setText('sc-pt-f-rss-hint', isEdit && site.has_rss_url ? ('当前已配置（脱敏）：' + (site.rss_url_masked || '已加密')) : '当前未配置');
        setText('sc-pt-f-cookie-hint', isEdit && site.has_cookie ? ('当前已配置（脱敏）：' + (site.cookie_masked || '****')) : '当前未配置');
        setText('sc-pt-f-apikey-hint', isEdit && site.has_api_key ? ('当前已配置（脱敏）：' + (site.api_key_masked || '****')) : '当前未配置');
        setVal('sc-pt-f-ua', isEdit ? (site.user_agent || '') : '');
        setVal('sc-pt-f-priority', isEdit ? (site.priority || 100) : 100);
        setChk('sc-pt-f-enabled', isEdit ? site.enabled : true);
        setChk('sc-pt-f-rss-enabled', isEdit ? site.rss_enabled : true);
        setChk('sc-pt-f-search-enabled', isEdit ? site.search_enabled : true);
        setChk('sc-pt-f-proxy-enabled', isEdit ? site.proxy_enabled : false);
        openModal('sc-pt-site-modal');
    }

    async function savePTSiteFromModal() {
        const id = Number((byId('sc-pt-f-id') && byId('sc-pt-f-id').value) || 0);
        const payload = {
            name: (byId('sc-pt-f-name') && byId('sc-pt-f-name').value.trim()) || '',
            adapter_type: (byId('sc-pt-f-adapter') && byId('sc-pt-f-adapter').value) || 'nexusphp',
            site_url: (byId('sc-pt-f-site-url') && byId('sc-pt-f-site-url').value.trim()) || '',
            domain: (byId('sc-pt-f-domain') && byId('sc-pt-f-domain').value.trim()) || '',
            rss_url: (byId('sc-pt-f-rss-url') && byId('sc-pt-f-rss-url').value.trim()) || '',
            cookie: (byId('sc-pt-f-cookie') && byId('sc-pt-f-cookie').value.trim()) || '',
            api_key: (byId('sc-pt-f-api-key') && byId('sc-pt-f-api-key').value.trim()) || '',
            user_agent: (byId('sc-pt-f-ua') && byId('sc-pt-f-ua').value.trim()) || '',
            priority: Number((byId('sc-pt-f-priority') && byId('sc-pt-f-priority').value) || 100),
            enabled: Boolean(byId('sc-pt-f-enabled') && byId('sc-pt-f-enabled').checked),
            rss_enabled: Boolean(byId('sc-pt-f-rss-enabled') && byId('sc-pt-f-rss-enabled').checked),
            search_enabled: Boolean(byId('sc-pt-f-search-enabled') && byId('sc-pt-f-search-enabled').checked),
            proxy_enabled: Boolean(byId('sc-pt-f-proxy-enabled') && byId('sc-pt-f-proxy-enabled').checked),
        };
        try {
            if (id > 0) {
                await apiFetch('/pt/sites/' + id, { method: 'PUT', body: payload });
                notify('success', 'PT 站点已更新', '');
            } else {
                await apiFetch('/pt/sites', { method: 'POST', body: payload });
                notify('success', 'PT 站点已创建', '');
            }
            closeModal('sc-pt-site-modal');
            loadPTSites();
        } catch (err) {
            notify('error', '保存站点失败', err.message);
        }
    }

    async function togglePTSiteEnabled(site) {
        try {
            await apiFetch('/pt/sites/' + site.id, {
                method: 'PUT',
                body: { enabled: !site.enabled },
            });
            notify('success', site.enabled ? '已停用站点' : '已启用站点', site.name);
            loadPTSites();
        } catch (err) {
            notify('error', '切换站点状态失败', err.message);
        }
    }

    async function testPTSite(site) {
        const title = byId('sc-pt-test-modal-title');
        const body = byId('sc-pt-test-modal-body');
        if (title) title.textContent = '站点测试 · ' + site.name;
        if (body) body.innerHTML = '<div class="sc-muted">正在测试连通性与解析...</div>';
        openModal('sc-pt-test-modal');
        try {
            const res = await apiFetch('/pt/sites/' + site.id + '/test', { method: 'POST' });
            const d = res.data || {};
            const samplesHTML = (d.samples || []).map(sp => (
                '<div class="sc-surface-tonal p-2.5">'
                + '<div class="font-bold text-[12px]">' + escapeHTML(sp.title) + '</div>'
                + '<div class="text-[11px] sc-muted mt-0.5">'
                + (sp.discount ? '<span class="sc-chip sc-chip-success mr-1">' + escapeHTML(sp.discount) + '</span>' : '')
                + escapeHTML(formatBytesHuman(sp.size_bytes))
                + (sp.season > 0 ? (' · S' + String(sp.season).padStart(2, '0') + (sp.episode > 0 ? 'E' + String(sp.episode).padStart(2, '0') : '')) : '')
                + '</div></div>'
            )).join('');
            if (body) {
                body.innerHTML = '<div class="flex flex-wrap items-center gap-2">'
                    + (d.ok ? '<span class="sc-chip sc-chip-success">测试通过</span>' : '<span class="sc-chip sc-chip-danger">测试失败</span>')
                    + '<span class="sc-chip sc-chip-neutral">模式: ' + escapeHTML(d.mode || '-') + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">条目: ' + escapeHTML(d.item_count || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(d.latency_ms || 0) + ' ms</span>'
                    + '</div>'
                    + '<div class="text-xs ' + (d.ok ? 'sc-muted' : 'sc-danger-text font-bold') + '">' + escapeHTML(d.message || '') + '</div>'
                    + (samplesHTML ? '<div class="space-y-2">' + samplesHTML + '</div>' : '');
            }
            loadPTSites();
        } catch (err) {
            if (body) body.innerHTML = '<div class="sc-danger-text font-bold">' + escapeHTML(err.message) + '</div>';
        }
    }

    function switchPTMPMode(mode) {
        state.ptMPMode = mode === 'api' ? 'api' : 'json';
        if (byId('sc-pt-mp-mode-json')) byId('sc-pt-mp-mode-json').classList.toggle('hidden', state.ptMPMode !== 'json');
        if (byId('sc-pt-mp-mode-api')) byId('sc-pt-mp-mode-api').classList.toggle('hidden', state.ptMPMode !== 'api');
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-pt-mp-mode]').forEach(btn => {
                btn.classList.toggle('is-active', btn.getAttribute('data-sc-pt-mp-mode') === state.ptMPMode);
            });
        }
    }

    async function importMPSites() {
        const payload = state.ptMPMode === 'api'
            ? {
                mode: 'api',
                base_url: (byId('sc-pt-mp-base-url') && byId('sc-pt-mp-base-url').value.trim()) || '',
                token: (byId('sc-pt-mp-token') && byId('sc-pt-mp-token').value.trim()) || '',
            }
            : {
                mode: 'json',
                raw_json: (byId('sc-pt-mp-raw-json') && byId('sc-pt-mp-raw-json').value) || '',
            };
        try {
            const res = await apiFetch('/pt/import-mp-sites', { method: 'POST', body: payload });
            const d = res.data || {};
            const box = byId('sc-pt-mp-import-result');
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '<div class="font-bold">导入完成：新增 ' + escapeHTML(d.added || 0)
                    + ' · 更新 ' + escapeHTML(d.updated || 0)
                    + ' · 跳过 ' + escapeHTML(d.skipped || 0) + '</div>';
            }
            if (byId('sc-pt-mp-token')) byId('sc-pt-mp-token').value = '';
            notify('success', 'MP PT 站点导入完成', '新增 ' + (d.added || 0) + '，更新 ' + (d.updated || 0));
            loadPTSites();
        } catch (err) {
            notify('error', '导入 PT 站点失败', err.message);
        }
    }

    async function loadPTSnapshots() {
        try {
            const res = await apiFetch('/pt/mp-snapshot');
            const d = res.data || {};
            state.ptSnapshots = Array.isArray(d.items) ? d.items : [];
            renderPTSnapshots(d);
        } catch (_) {}
    }

    async function syncPTSnapshot() {
        const payload = {
            base_url: (byId('sc-pt-snap-base-url') && byId('sc-pt-snap-base-url').value.trim()) || '',
            token: (byId('sc-pt-snap-token') && byId('sc-pt-snap-token').value.trim()) || '',
        };
        try {
            const res = await apiFetch('/pt/mp-snapshot/sync', { method: 'POST', body: payload });
            const d = res.data || {};
            state.ptSnapshots = Array.isArray(d.items) ? d.items : [];
            if (byId('sc-pt-snap-token')) byId('sc-pt-snap-token').value = '';
            renderPTSnapshots(d);
            notify('success', 'MP 站点快照已同步', '共 ' + state.ptSnapshots.length + ' 个站点');
        } catch (err) {
            notify('error', '同步 MP 快照失败', err.message);
        }
    }

    function renderPTSnapshots(data) {
        const meta = byId('sc-pt-snapshot-meta');
        if (meta) {
            meta.textContent = state.ptSnapshots.length
                ? (state.ptSnapshots.length + ' 站点 · ' + (data.synced_at ? data.synced_at.slice(0, 19).replace('T', ' ') : '已缓存'))
                : '未同步';
        }
        const tbody = byId('sc-pt-snapshot-tbody');
        if (!tbody) return;
        if (!state.ptSnapshots.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">暂无快照数据</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptSnapshots.map(sn => {
            const ratioTxt = sn.ratio_infinite ? '∞' : Number(sn.ratio || 0).toFixed(2);
            return '<tr>'
                + '<td><div class="font-bold">' + escapeHTML(sn.name) + '</div><div class="text-[11px] sc-muted font-mono">' + escapeHTML(sn.domain) + '</div></td>'
                + '<td>' + escapeHTML(sn.username || '-') + '<div class="text-[11px] sc-muted">' + escapeHTML(sn.user_level || '') + '</div></td>'
                + '<td><div class="font-mono text-[12px]">↑ ' + escapeHTML(formatBytesHuman(sn.upload_bytes)) + ' / ↓ ' + escapeHTML(formatBytesHuman(sn.download_bytes)) + '</div>'
                + '<div class="text-[11px] sc-muted">分享率 ' + escapeHTML(ratioTxt) + '</div></td>'
                + '<td><div>魔力 ' + escapeHTML(Math.round(sn.bonus || 0)) + '</div><div class="text-[11px] sc-muted">做种 ' + escapeHTML(sn.seeding || 0) + ' (' + escapeHTML(formatBytesHuman(sn.seeding_size_bytes)) + ')</div></td>'
                + '<td class="text-[11px] sc-muted">' + escapeHTML((sn.synced_at || '').slice(0, 19).replace('T', ' ')) + '</td>'
                + '</tr>';
        }).join('');
    }

    function ptCandidateKey(c) {
        if (!c) return '';
        return String(c.site_id || 0) + ':' + String(c.guid || c.torrent_id || c.title || '');
    }

    async function runPTSearch() {
        const subID = Number((byId('sc-pt-search-sub') && byId('sc-pt-search-sub').value) || 0);
        const keyword = (byId('sc-pt-search-keyword') && byId('sc-pt-search-keyword').value.trim()) || '';
        const freeOnly = Boolean(byId('sc-pt-search-free-only') && byId('sc-pt-search-free-only').checked);
        const mediaType = (byId('sc-pt-search-media-type') && byId('sc-pt-search-media-type').value) || '';
        let siteIDs;
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const checkboxes = Array.from(global.document.querySelectorAll('[data-sc-pt-search-site]'));
            if (checkboxes.length > 0) {
                siteIDs = [];
                checkboxes.forEach(cb => {
                    if (cb.checked) siteIDs.push(Number(cb.getAttribute('data-sc-pt-search-site')));
                });
                if (siteIDs.length === 0) {
                    notify('warning', '请选择站点', '请至少选择一个 PT 站点');
                    return;
                }
            }
        }
        const tbody = byId('sc-pt-search-tbody');
        if (tbody) tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">正在并发检索 PT 站点中...</td></tr>';
        try {
            const res = await apiFetch('/pt/search', {
                method: 'POST',
                body: {
                    keyword,
                    subscription_id: subID || undefined,
                    media_type: mediaType || undefined,
                    site_ids: siteIDs,
                    free_only: freeOnly,
                },
            });
            const d = res.data || {};
            state.ptSearchCandidates = Array.isArray(d.candidates) ? d.candidates : [];
            state.ptSearchSiteStatuses = Array.isArray(d.site_statuses) ? d.site_statuses : [];
            state.ptSearchFilterSite = 'all';
            renderPTSearchResults(d);
        } catch (err) {
            if (tbody) tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-danger-text font-bold">' + escapeHTML(err.message) + '</td></tr>';
            notify('error', 'PT 搜种失败', err.message);
        }
    }

    function renderPTSearchResults(data) {
        if (data && Array.isArray(data.site_statuses)) {
            state.ptSearchSiteStatuses = data.site_statuses;
        }
        const statusBox = byId('sc-pt-search-status');
        if (statusBox) {
            const list = state.ptSearchSiteStatuses || [];
            statusBox.classList.toggle('hidden', list.length === 0);
            if (list.length > 0) {
                const allActive = state.ptSearchFilterSite === 'all' ? ' is-active' : '';
                let pillsHTML = '<button type="button" class="sc-pt-status-pill' + allActive + '" data-sc-pt-filter-site="all">全部站点 (' + escapeHTML(state.ptSearchCandidates.length) + ')</button>';
                pillsHTML += list.map(st => {
                    const active = String(state.ptSearchFilterSite) === String(st.site_id) ? ' is-active' : '';
                    if (st.error) {
                        return '<button type="button" class="sc-pt-status-pill is-error' + active + '" data-sc-pt-filter-site="' + escapeHTML(st.site_id) + '" title="' + escapeHTML(st.error) + '">' + escapeHTML(st.site_name) + ': ' + escapeHTML(st.error) + '</button>';
                    }
                    return '<button type="button" class="sc-pt-status-pill' + active + '" data-sc-pt-filter-site="' + escapeHTML(st.site_id) + '">' + escapeHTML(st.site_name) + ' (' + escapeHTML(st.count || 0) + ')</button>';
                }).join('');
                statusBox.innerHTML = pillsHTML;
            } else {
                statusBox.innerHTML = '';
            }
        }

        const controls = byId('sc-pt-result-controls');
        if (controls) {
            controls.classList.toggle('hidden', state.ptSearchCandidates.length === 0);
        }

        const matchedOnly = Boolean(byId('sc-pt-res-matched-only') && byId('sc-pt-res-matched-only').checked);
        const freeOnly = Boolean(byId('sc-pt-res-free-only') && byId('sc-pt-res-free-only').checked);
        const filterQuery = (byId('sc-pt-res-filter') && byId('sc-pt-res-filter').value.trim().toLowerCase()) || '';
        const sortBy = (byId('sc-pt-res-sort') && byId('sc-pt-res-sort').value) || 'score';

        let entries = state.ptSearchCandidates.map((c, origIdx) => ({ c, origIdx }));
        if (state.ptSearchFilterSite && state.ptSearchFilterSite !== 'all') {
            entries = entries.filter(e => String(e.c.site_id) === String(state.ptSearchFilterSite));
        }
        if (matchedOnly) {
            entries = entries.filter(e => Boolean(e.c.rule_matched));
        }
        if (freeOnly) {
            entries = entries.filter(e => Boolean(e.c.is_free || e.c.is_2x_free));
        }
        if (filterQuery) {
            entries = entries.filter(e => {
                const hay = [
                    e.c.title || '',
                    e.c.subtitle || '',
                    e.c.site_name || '',
                    Array.isArray(e.c.matched_tags) ? e.c.matched_tags.join(' ') : '',
                ].join(' ').toLowerCase();
                return hay.indexOf(filterQuery) !== -1;
            });
        }

        entries.sort((a, b) => {
            if (sortBy === 'seeders') {
                return (Number(b.c.seeders || 0) - Number(a.c.seeders || 0)) || (a.origIdx - b.origIdx);
            }
            if (sortBy === 'size_desc') {
                return (Number(b.c.size_bytes || 0) - Number(a.c.size_bytes || 0)) || (a.origIdx - b.origIdx);
            }
            if (sortBy === 'size_asc') {
                return (Number(a.c.size_bytes || 0) - Number(b.c.size_bytes || 0)) || (a.origIdx - b.origIdx);
            }
            return (Number(b.c.rule_score || 0) - Number(a.c.rule_score || 0)) || (a.origIdx - b.origIdx);
        });

        const resCount = byId('sc-pt-res-count');
        if (resCount) {
            resCount.textContent = '显示 ' + entries.length + ' / ' + state.ptSearchCandidates.length + ' 条';
        }

        const tbody = byId('sc-pt-search-tbody');
        if (!tbody) return;
        if (!state.ptSearchCandidates.length) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">未检索到匹配的 PT 种子</td></tr>';
            return;
        }
        if (!entries.length) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">当前筛选条件下无匹配种子，可放宽筛选条件查看</td></tr>';
            return;
        }
        tbody.innerHTML = entries.map(({ c, origIdx }) => {
            const promo = c.is_2x_free
                ? '<span class="sc-chip sc-chip-success">2xFree</span>'
                : (c.is_free ? '<span class="sc-chip sc-chip-success">Free</span>' : (c.discount ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.discount) + '</span>' : ''));
            const evalHTML = c.rule_matched
                ? '<span class="sc-chip sc-chip-primary">评分 ' + escapeHTML(c.rule_score || 0) + '</span> '
                    + (c.matched_tags || []).slice(0, 4).map(t => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(t) + '</span>').join(' ')
                : '<span class="sc-chip sc-chip-danger">规则淘汰</span><div class="text-[11px] sc-danger-text mt-1">' + escapeHTML(c.reject_reason || '') + '</div>';
            const isPushed = state.ptPushedKeys.has(ptCandidateKey(c));
            return '<tr>'
                + '<td><div class="flex items-center gap-1.5"><span class="sc-chip sc-chip-neutral">' + escapeHTML(c.site_name) + '</span>'
                + '<span class="font-bold">' + escapeHTML(c.title) + '</span></div>'
                + (c.subtitle ? '<div class="text-[11px] sc-muted mt-1">' + escapeHTML(c.subtitle) + '</div>' : '')
                + '</td>'
                + '<td><div class="flex flex-wrap items-center gap-1">' + promo + '<span class="font-mono text-[12px]">' + escapeHTML(formatBytesHuman(c.size_bytes)) + '</span></div>'
                + '<div class="text-[11px] sc-muted mt-0.5">做种 ' + escapeHTML(c.seeders || 0) + ' · 吸血 ' + escapeHTML(c.leechers || 0) + '</div></td>'
                + '<td>' + evalHTML + '</td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap items-center justify-end gap-1.5">'
                + (isPushed ? '<span class="sc-chip sc-chip-success">已推送</span>' : '')
                + '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-pt-push-idx="' + origIdx + '" data-sc-pt-push-dry="false"><i class="fa-solid fa-paper-plane"></i><span>推送到 qB</span></button>'
                + '</div></td>'
                + '</tr>';
        }).join('');
    }

    async function pushPTSearchCandidate(idx, dryRun, triggerBtn) {
        const c = state.ptSearchCandidates[idx];
        if (!c) return;
        const payload = {
            site_id: c.site_id,
            subscription_id: c.matched_subscription_id || undefined,
            torrent_id: c.torrent_id || '',
            title: c.title,
            download_url: c.download_url || '',
            magnet_url: c.magnet_url || '',
            guid: c.guid || '',
            info_hash: c.info_hash || '',
            size_bytes: c.size_bytes || 0,
            season: c.season || 0,
            episode: c.episode || 0,
            rule_score: c.rule_score || 0,
            dry_run: Boolean(dryRun),
        };
        const clientRaw = (byId('sc-pt-push-client') && byId('sc-pt-push-client').value.trim()) || '';
        const savePathRaw = (byId('sc-pt-push-save-path') && byId('sc-pt-push-save-path').value.trim()) || '';
        const categoryRaw = (byId('sc-pt-push-category') && byId('sc-pt-push-category').value.trim()) || '';
        if (clientRaw && Number(clientRaw) > 0) payload.client_id = Number(clientRaw);
        if (savePathRaw) payload.save_path = savePathRaw;
        if (categoryRaw) payload.category = categoryRaw;

        if (triggerBtn) triggerBtn.disabled = true;
        try {
            const res = await apiFetch('/pt/push', { method: 'POST', body: payload });
            const d = res.data || {};
            const ok = d.status === 'pushed' || d.status === 'would_push';
            if (d.status === 'pushed') {
                state.ptPushedKeys.add(ptCandidateKey(c));
                renderPTSearchResults(null);
            }
            notify(ok ? 'success' : 'warning', d.status === 'pushed' ? '已推送至 qBittorrent' : (d.status === 'would_push' ? 'Dry-Run 演练成功' : '推送未执行'), d.message || '');
            loadPTHistory();
        } catch (err) {
            notify('error', '推送失败', err.message);
        } finally {
            if (triggerBtn) triggerBtn.disabled = false;
        }
    }

    function renderPTStatusBadge(status, dryRun) {
        switch (status) {
            case 'would_push':
                return '<span class="sc-chip sc-chip-warning">演练 would_push</span>';
            case 'pushed':
                return '<span class="sc-chip sc-chip-success">已推送 pushed</span>';
            case 'skipped_duplicate':
                return '<span class="sc-chip sc-chip-neutral">已跳过 duplicate</span>';
            case 'skipped_in_library':
                return '<span class="sc-chip sc-chip-primary">已入库跳过</span>';
            case 'failed':
                return '<span class="sc-chip sc-chip-danger">失败 failed</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral">' + escapeHTML(status || (dryRun ? 'dry_run' : '-')) + '</span>';
        }
    }

    async function loadPTHistory() {
        const status = byId('sc-pt-hist-status') ? byId('sc-pt-hist-status').value : '';
        const params = new URLSearchParams();
        params.set('page', '1');
        params.set('page_size', '50');
        if (status) params.set('status', status);
        try {
            const res = await apiFetch('/pt/history?' + params.toString());
            const d = res.data || res;
            state.ptHistory = Array.isArray(d.items) ? d.items : [];
            renderPTHistoryTable();
        } catch (err) {
            notify('error', '加载推送历史失败', err.message);
        }
    }

    function renderPTHistoryTable() {
        const tbody = byId('sc-pt-history-tbody');
        if (!tbody) return;
        if (!state.ptHistory.length) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-8 sc-muted">暂无推送记录</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptHistory.map(h => {
            const epTxt = h.season > 0 ? ('S' + String(h.season).padStart(2, '0') + (h.episode > 0 ? 'E' + String(h.episode).padStart(2, '0') : '')) : '';
            return '<tr>'
                + '<td><div class="text-[12px] font-mono">' + escapeHTML((h.created_at || '').slice(0, 19).replace('T', ' ')) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(h.site_name || '-') + '</div></td>'
                + '<td><div class="font-bold text-[12px]">' + escapeHTML(h.torrent_title) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML([epTxt, formatBytesHuman(h.size_bytes), h.rule_score ? ('评分 ' + h.rule_score) : ''].filter(Boolean).join(' · ')) + '</div></td>'
                + '<td>' + renderPTStatusBadge(h.status, h.dry_run) + '</td>'
                + '<td><div class="text-[11px] font-mono sc-muted">' + escapeHTML(h.target_save_path || '-') + '</div>'
                + '<div class="text-[12px] mt-0.5">' + escapeHTML(h.message || '') + '</div></td>'
                + '</tr>';
        }).join('');
    }

    // ==================== Tab 6: Resource Providers (SubX Phase 1B) ====================

    function populateRHSearchSubscriptions() {
        const sel = byId('sc-rh-search-sub');
        if (!sel) return;
        const prev = sel.value;
        const list = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
        let html = '<option value="">不绑定订阅（按默认 Phase 1A 规则门控）</option>';
        list.forEach(sub => {
            const seasonTag = sub.media_type === 'tv' && sub.season > 0 ? (' S' + String(sub.season).padStart(2, '0')) : '';
            const tmdbTag = sub.tmdb_id > 0 ? (' · TMDB:' + sub.tmdb_id) : '';
            html += '<option value="' + escapeHTML(sub.id) + '">' + escapeHTML(sub.title + seasonTag + (sub.year ? ' (' + sub.year + ')' : '') + tmdbTag) + '</option>';
        });
        sel.innerHTML = html;
        if (prev) sel.value = prev;
    }

    async function loadProvidersTab() {
        state.rhLoaded = true;
        await Promise.all([
            loadRHProviders(),
            loadPTSubscriptionOptions(),
            loadRHSnapshots(),
        ]);
    }

    async function loadRHProviders() {
        try {
            const res = await apiFetch('/providers');
            state.rhProviders = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderRHProviders();
            renderRHProviderChips();
        } catch (err) {
            notify('error', '加载资源站列表失败', err.message);
        }
    }

    function renderRHStatusBadge(status) {
        switch (status) {
            case 'ok':
            case 'already_checked':
                return '<span class="sc-chip sc-chip-success">' + escapeHTML(status === 'already_checked' ? '已签到' : '正常') + '</span>';
            case 'blocked':
                return '<span class="sc-chip sc-chip-danger">CF/验证拦截</span>';
            case 'auth_required':
                return '<span class="sc-chip sc-chip-warning">需凭据/Cookie</span>';
            case 'region_blocked':
                return '<span class="sc-chip sc-chip-warning">地区受限</span>';
            case 'uncertain':
                return '<span class="sc-chip sc-chip-warning">结果未知</span>';
            case 'error':
                return '<span class="sc-chip sc-chip-danger">异常</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral">未检测</span>';
        }
    }

    function renderRHProviders() {
        const grid = byId('sc-rh-providers-grid');
        if (!grid) return;
        if (!state.rhProviders.length) {
            grid.innerHTML = '<div class="col-span-full py-8 text-center sc-muted">暂无资源站配置</div>';
            return;
        }
        grid.innerHTML = state.rhProviders.map(p => {
            const caps = p.capabilities || {};
            const creds = [];
            if (p.has_cookie) creds.push('Cookie ' + escapeHTML(p.cookie_masked || '****'));
            if (p.has_password) creds.push('密码已配');
            if (p.has_api_id || p.has_api_key) creds.push('Dev API 已配');
            if (p.has_app_token) creds.push('Token 已配');
            const credHTML = creds.length
                ? creds.map(c => '<span class="sc-chip sc-chip-neutral">' + c + '</span>').join(' ')
                : '<span class="text-[11px] sc-muted">未配置私有凭据</span>';
            const checkinBtn = caps.checkin
                ? '<button type="button" class="ra-act-btn ra-act-btn--emerald" data-sc-rh-action="checkin" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-calendar-check"></i><span>签到</span></button>'
                : '';
            return '<div class="sc-rh-provider-card ' + (p.enabled ? 'is-enabled' : '') + '">'
                + '<div class="space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div class="min-w-0">'
                + '<div class="font-extrabold text-[14px] truncate">' + escapeHTML(p.display_name || p.provider_key) + '</div>'
                + '<div class="text-[11px] font-mono sc-muted truncate">' + escapeHTML(p.base_url || '-') + '</div>'
                + '</div>'
                + '<button type="button" class="ra-act-btn ' + (p.enabled ? 'ra-act-btn--solid-blue' : 'ra-act-btn--slate') + ' shrink-0" data-sc-rh-action="toggle" data-sc-rh-key="' + escapeHTML(p.provider_key) + '">'
                + (p.enabled ? '已启用' : '已停用') + '</button>'
                + '</div>'
                + '<div class="flex flex-wrap items-center gap-1.5">'
                + renderRHStatusBadge(p.last_status)
                + (p.max_credit > 0 ? '<span class="sc-chip sc-chip-primary">上限 ' + escapeHTML(p.max_credit) + ' 积分</span>' : '')
                + (caps.requires_tmdb ? '<span class="sc-chip sc-chip-neutral">TMDB索引</span>' : '')
                + '</div>'
                + '<div class="flex flex-wrap gap-1">' + credHTML + '</div>'
                + (p.last_error ? '<div class="text-[11px] sc-danger-text line-clamp-2" title="' + escapeHTML(p.last_error) + '">' + escapeHTML(p.last_error) + '</div>' : '')
                + '</div>'
                + '<div class="flex flex-wrap items-center gap-1.5 pt-2 sc-divider-top">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-rh-action="config" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-sliders"></i><span>配置</span></button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-rh-action="ping" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-plug"></i><span>测试连通</span></button>'
                + checkinBtn
                + '</div>'
                + '</div>';
        }).join('');
    }

    function renderRHProviderChips() {
        const box = byId('sc-rh-search-provider-chips');
        if (!box) return;
        if (!state.rhProviders.length) {
            box.innerHTML = '';
            return;
        }
        box.innerHTML = state.rhProviders.map(p => (
            '<label class="sc-site-chip-check">'
            + '<input type="checkbox" data-sc-rh-search-provider="' + escapeHTML(p.provider_key) + '" ' + (p.enabled ? 'checked' : '') + '> '
            + '<span>' + escapeHTML(p.display_name || p.provider_key) + '</span>'
            + '</label>'
        )).join('');
    }

    function openRHProviderModal(prov) {
        if (!prov) return;
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setText('sc-rh-modal-title', '配置资源站 · ' + (prov.display_name || prov.provider_key));
        setVal('sc-rh-f-key', prov.provider_key);
        setVal('sc-rh-f-base-url', prov.base_url || '');
        setVal('sc-rh-f-mirrors', Array.isArray(prov.mirror_urls) ? prov.mirror_urls.join('\n') : '');
        setVal('sc-rh-f-proxy-url', prov.proxy_url || '');
        setVal('sc-rh-f-username', prov.username || '');
        setVal('sc-rh-f-priority', prov.priority != null ? prov.priority : 100);
        setVal('sc-rh-f-max-credit', prov.max_credit != null ? prov.max_credit : 0);
        setChk('sc-rh-f-enabled', prov.enabled);

        // NEVER backfill plaintext credentials; reset inputs and clear checkboxes
        ['sc-rh-f-cookie', 'sc-rh-f-password', 'sc-rh-f-api-id', 'sc-rh-f-api-key', 'sc-rh-f-app-token'].forEach(id => setVal(id, ''));
        ['sc-rh-f-clear-cookie', 'sc-rh-f-clear-password', 'sc-rh-f-clear-api-id', 'sc-rh-f-clear-api-key', 'sc-rh-f-clear-app-token'].forEach(id => setChk(id, false));

        setText('sc-rh-f-cookie-hint', prov.has_cookie ? ('当前已配置（脱敏）：' + (prov.cookie_masked || '****')) : '当前未配置');
        setText('sc-rh-f-password-hint', prov.has_password ? ('当前已配置（脱敏）：' + (prov.password_masked || '****')) : '当前未配置');
        setText('sc-rh-f-api-id-hint', prov.has_api_id ? ('当前已配置（脱敏）：' + (prov.api_id_masked || '****')) : '当前未配置');
        setText('sc-rh-f-api-key-hint', prov.has_api_key ? ('当前已配置（脱敏）：' + (prov.api_key_masked || '****')) : '当前未配置');
        setText('sc-rh-f-app-token-hint', prov.has_app_token ? ('当前已配置（脱敏）：' + (prov.app_token_masked || '****')) : '当前未配置');
        openModal('sc-rh-provider-modal');
    }

    async function saveRHProviderFromModal() {
        const key = (byId('sc-rh-f-key') && byId('sc-rh-f-key').value.trim()) || '';
        if (!key) return;
        const payload = {
            enabled: Boolean(byId('sc-rh-f-enabled') && byId('sc-rh-f-enabled').checked),
            base_url: (byId('sc-rh-f-base-url') && byId('sc-rh-f-base-url').value.trim()) || '',
            mirror_urls: splitCSV(byId('sc-rh-f-mirrors') ? byId('sc-rh-f-mirrors').value : ''),
            proxy_url: (byId('sc-rh-f-proxy-url') && byId('sc-rh-f-proxy-url').value.trim()) || '',
            username: (byId('sc-rh-f-username') && byId('sc-rh-f-username').value.trim()) || '',
            priority: Number((byId('sc-rh-f-priority') && byId('sc-rh-f-priority').value) || 100),
            max_credit: Number((byId('sc-rh-f-max-credit') && byId('sc-rh-f-max-credit').value) || 0),
            cookie: (byId('sc-rh-f-cookie') && byId('sc-rh-f-cookie').value.trim()) || '',
            clear_cookie: Boolean(byId('sc-rh-f-clear-cookie') && byId('sc-rh-f-clear-cookie').checked),
            password: (byId('sc-rh-f-password') && byId('sc-rh-f-password').value.trim()) || '',
            clear_password: Boolean(byId('sc-rh-f-clear-password') && byId('sc-rh-f-clear-password').checked),
            api_id: (byId('sc-rh-f-api-id') && byId('sc-rh-f-api-id').value.trim()) || '',
            clear_api_id: Boolean(byId('sc-rh-f-clear-api-id') && byId('sc-rh-f-clear-api-id').checked),
            api_key: (byId('sc-rh-f-api-key') && byId('sc-rh-f-api-key').value.trim()) || '',
            clear_api_key: Boolean(byId('sc-rh-f-clear-api-key') && byId('sc-rh-f-clear-api-key').checked),
            app_token: (byId('sc-rh-f-app-token') && byId('sc-rh-f-app-token').value.trim()) || '',
            clear_app_token: Boolean(byId('sc-rh-f-clear-app-token') && byId('sc-rh-f-clear-app-token').checked),
        };
        try {
            await apiFetch('/providers/' + encodeURIComponent(key), { method: 'PUT', body: payload });
            notify('success', '资源站配置已保存', key);
            closeModal('sc-rh-provider-modal');
            loadRHProviders();
        } catch (err) {
            notify('error', '保存资源站配置失败', err.message);
        }
    }

    async function toggleRHProviderEnabled(prov) {
        try {
            await apiFetch('/providers/' + encodeURIComponent(prov.provider_key), {
                method: 'PUT',
                body: { enabled: !prov.enabled },
            });
            notify('success', prov.enabled ? '已停用资源站' : '已启用资源站', prov.display_name || prov.provider_key);
            loadRHProviders();
        } catch (err) {
            notify('error', '切换资源站状态失败', err.message);
        }
    }

    async function pingRHProvider(prov) {
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(prov.provider_key) + '/ping', { method: 'POST' });
            const d = res.data || {};
            notify(d.ok ? 'success' : 'warning', (prov.display_name || prov.provider_key) + ' 连通测试', d.message || (d.ok ? '连通正常' : '连通失败'));
            loadRHProviders();
        } catch (err) {
            notify('error', '测试连通失败', err.message);
            loadRHProviders();
        }
    }

    async function checkinRHProvider(prov) {
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(prov.provider_key) + '/checkin', { method: 'POST' });
            const d = res.data || {};
            notify(d.ok ? 'success' : 'warning', (prov.display_name || prov.provider_key) + ' 签到结果', d.message || d.status);
            loadRHProviders();
        } catch (err) {
            notify('error', '签到失败', err.message);
            loadRHProviders();
        }
    }

    async function runRHSearch() {
        const subID = Number((byId('sc-rh-search-sub') && byId('sc-rh-search-sub').value) || 0);
        const keyword = (byId('sc-rh-search-keyword') && byId('sc-rh-search-keyword').value.trim()) || '';
        const verify115 = Boolean(byId('sc-rh-search-verify115') && byId('sc-rh-search-verify115').checked);
        const expandLinks = Boolean(byId('sc-rh-search-expand') && byId('sc-rh-search-expand').checked);

        let providers = [];
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const cbs = Array.from(global.document.querySelectorAll('[data-sc-rh-search-provider]'));
            cbs.forEach(cb => {
                if (cb.checked) providers.push(cb.getAttribute('data-sc-rh-search-provider'));
            });
        }
        const listBox = byId('sc-rh-results-list');
        if (listBox) listBox.innerHTML = '<div class="py-8 text-center sc-muted">正在并发检索资源站并套用 Phase 1A 规则门控...</div>';

        try {
            const res = await apiFetch('/providers/search', {
                method: 'POST',
                body: {
                    keyword,
                    subscription_id: subID || undefined,
                    providers: providers.length ? providers : undefined,
                    verify_115: verify115,
                    expand_external_links: expandLinks,
                    save_snapshot: true,
                },
            });
            const d = res.data || {};
            state.rhCandidates = Array.isArray(d.candidates) ? d.candidates : [];
            renderRHSearchResults(d);
            loadRHSnapshots();
        } catch (err) {
            if (listBox) listBox.innerHTML = '<div class="py-6 text-center sc-danger-text font-bold">' + escapeHTML(err.message) + '</div>';
            notify('error', '资源站检索失败', err.message);
        }
    }

    function render115StatusBadge(status, msg) {
        if (!status) return '';
        const title = msg ? (' title="' + escapeHTML(msg) + '"') : '';
        switch (status) {
            case 'valid':
                return '<span class="sc-chip sc-chip-success"' + title + '>115 有效</span>';
            case 'invalid':
                return '<span class="sc-chip sc-chip-danger"' + title + '>115 失效</span>';
            case 'unknown':
                return '<span class="sc-chip sc-chip-warning"' + title + '>115 未知</span>';
            case 'unsupported':
                return '<span class="sc-chip sc-chip-neutral"' + title + '>非115分享</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral"' + title + '>' + escapeHTML(status) + '</span>';
        }
    }

    function renderRHSearchResults(data) {
        const stBox = byId('sc-rh-search-status');
        if (stBox && data && Array.isArray(data.provider_statuses)) {
            stBox.classList.toggle('hidden', data.provider_statuses.length === 0);
            stBox.innerHTML = data.provider_statuses.map(st => {
                const cls = st.status === 'ok' ? 'sc-chip-success' : (st.status === 'blocked' ? 'sc-chip-danger' : 'sc-chip-warning');
                const label = st.status === 'ok' ? (st.count + ' 条') : (st.message || st.status);
                return '<span class="sc-chip ' + cls + '" title="' + escapeHTML(st.message || '') + '">' + escapeHTML(st.provider + ': ' + label) + '</span>';
            }).join('');
        }
        const box = byId('sc-rh-results-list');
        if (!box) return;
        if (!state.rhCandidates.length) {
            box.innerHTML = '<div class="py-8 text-center sc-muted text-[13px]">未检索到匹配候选资源</div>';
            return;
        }
        box.innerHTML = state.rhCandidates.map((c, idx) => {
            const ruleBadge = c.rule_matched
                ? '<span class="sc-chip sc-chip-success">规则通过</span>'
                : '<span class="sc-chip sc-chip-danger" title="' + escapeHTML(c.rule_reject || '') + '">规则拦截: ' + escapeHTML(c.rule_reject || '未命中') + '</span>';
            const linkBadge = c.locked
                ? '<span class="sc-chip sc-chip-warning">需解锁 (' + escapeHTML(c.credit_cost || 0) + ' 积分)</span>'
                : '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.link_type || 'other') + '</span>';
            const tagsHTML = (c.score_tags || []).slice(0, 5).map(t => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(t) + '</span>').join(' ');
            const actionBtn = c.locked
                ? '<button type="button" class="ra-act-btn ra-act-btn--amber" data-sc-rh-unlock-idx="' + idx + '"><i class="fa-solid fa-unlock-keyhole"></i><span>解锁 (' + escapeHTML(c.credit_cost || 0) + ' 积分)</span></button>'
                : (c.transferable
                    ? '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-rh-transfer-idx="' + idx + '" data-sc-rh-transfer-dry="false"><i class="fa-solid fa-cloud-arrow-up"></i><span>转存 115</span></button>'
                    : '<button type="button" class="ra-act-btn ra-act-btn--slate" disabled title="非 115/magnet/ed2k 链接不支持直接转存">不可转存</button>');
            const metaLine = [
                c.subgroup ? ('字幕组: ' + c.subgroup) : '',
                c.size_text || (c.size_gb > 0 ? (c.size_gb.toFixed(2) + ' GB') : ''),
                c.published_at || '',
            ].filter(Boolean).join(' · ');
            return '<div class="sc-rh-result-card">'
                + '<div class="flex flex-col lg:flex-row lg:items-center justify-between gap-3">'
                + '<div class="min-w-0 space-y-1.5">'
                + '<div class="flex flex-wrap items-center gap-1.5">'
                + '<span class="sc-chip sc-chip-primary">评分 ' + escapeHTML(c.score || 0) + '</span>'
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.provider) + '</span>'
                + linkBadge
                + ruleBadge
                + render115StatusBadge(c.check_115_status, c.check_115_message)
                + '</div>'
                + '<div class="font-bold text-[14px] break-all">' + escapeHTML(c.title) + '</div>'
                + (metaLine ? '<div class="text-[11px] sc-muted">' + escapeHTML(metaLine) + '</div>' : '')
                + (tagsHTML ? '<div class="flex flex-wrap gap-1">' + tagsHTML + '</div>' : '')
                + '</div>'
                + '<div class="flex flex-wrap items-center gap-1.5 shrink-0">' + actionBtn + '</div>'
                + '</div>'
                + '</div>';
        }).join('');
    }

    async function check115ForCurrentResults() {
        const urls = [];
        const seen = new Set();
        state.rhCandidates.forEach(c => {
            const u = c.share_url || c.url || '';
            if (u && !seen.has(u)) {
                seen.add(u);
                urls.push(u);
            }
        });
        if (!urls.length) {
            notify('warning', '无可验活链接', '请先执行多站搜索');
            return;
        }
        try {
            const res = await apiFetch('/providers/check-115', { method: 'POST', body: { urls } });
            const list = (res.data && Array.isArray(res.data.results)) ? res.data.results : (Array.isArray(res.results) ? res.results : []);
            const map = {};
            list.forEach(item => { map[item.url] = item; });
            state.rhCandidates.forEach(c => {
                const u = c.share_url || c.url || '';
                if (u && map[u]) {
                    c.check_115_status = map[u].status;
                    c.check_115_message = map[u].message || '';
                }
            });
            renderRHSearchResults(null);
            const validCount = list.filter(i => i.status === 'valid').length;
            notify('success', '批量 115 验活完成', '有效 ' + validCount + ' / ' + list.length);
        } catch (err) {
            notify('error', '批量验活失败', err.message);
        }
    }

    async function unlockRHCandidate(idx) {
        const c = state.rhCandidates[idx];
        if (!c || !c.locked) return;
        const meta = c.unlock_meta || {};
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(c.provider) + '/unlock', {
                method: 'POST',
                body: {
                    link_id: meta.link_id || '',
                    detail_url: meta.detail_url || c.detail_url || '',
                    post_id: meta.post_id || '',
                    resource_index: Number(meta.resource_index || 0),
                    url_index: Number(meta.url_index || 0),
                    role_index: Number(meta.role_index || 0),
                    expected_cost: Number(c.credit_cost || meta.cost || meta.points || 0),
                    meta,
                },
            });
            const d = res.data || {};
            if (d.ok && (d.share_url || d.url)) {
                c.locked = false;
                c.url = d.share_url || d.url;
                c.share_url = d.share_url || d.url;
                c.passcode = d.passcode || '';
                c.link_type = c.url.indexOf('magnet:') === 0 ? 'magnet' : (c.url.indexOf('ed2k:') === 0 ? 'ed2k' : '115');
                c.transferable = true;
                renderRHSearchResults(null);
                notify('success', '资源解锁成功', d.message || '现在可直接触发 115 转存');
            } else {
                notify('warning', '解锁未完成', d.message || d.status || '');
            }
        } catch (err) {
            notify('error', '资源解锁失败', err.message);
        }
    }

    async function transferRHCandidate(idx, dryRun) {
        const c = state.rhCandidates[idx];
        if (!c) return;
        const subID = Number((byId('sc-rh-search-sub') && byId('sc-rh-search-sub').value) || 0);
        try {
            const res = await apiFetch('/providers/transfer', {
                method: 'POST',
                body: {
                    subscription_id: subID || undefined,
                    title: c.title,
                    dry_run: Boolean(dryRun),
                    candidate: c,
                },
            });
            const d = res.data || {};
            notify('success', '已提交 115 转存', d.message || d.target_path || '');
        } catch (err) {
            notify('error', '115 转存失败', err.message);
        }
    }

    async function loadRHSnapshots() {
        try {
            const res = await apiFetch('/providers/snapshots?limit=20');
            state.rhSnapshots = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderRHSnapshots();
        } catch (_) {}
    }

    function renderRHSnapshots() {
        const tbody = byId('sc-rh-snapshots-tbody');
        if (!tbody) return;
        if (!state.rhSnapshots.length) {
            tbody.innerHTML = '<tr><td colspan="3" class="text-center py-6 sc-muted">暂无择优决策快照</td></tr>';
            return;
        }
        tbody.innerHTML = state.rhSnapshots.map(sn => (
            '<tr>'
            + '<td><div class="font-bold text-[12px]">#' + escapeHTML(sn.id) + (sn.subscription_id > 0 ? (' · 订阅 #' + escapeHTML(sn.subscription_id)) : '') + '</div>'
            + '<div class="text-[11px] font-mono sc-muted">' + escapeHTML((sn.created_at || '').slice(0, 19).replace('T', ' ')) + '</div></td>'
            + '<td><span class="sc-chip ' + (sn.status === 'ok' ? 'sc-chip-success' : 'sc-chip-neutral') + '">' + escapeHTML(sn.status || 'ok') + '</span>'
            + '<div class="text-[11px] sc-muted mt-1">' + escapeHTML(sn.message || '') + '</div></td>'
            + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-rh-snapshot-id="' + escapeHTML(sn.id) + '">明细</button></td>'
            + '</tr>'
        )).join('');
        if (!state.rhActiveSnapshot && state.rhSnapshots.length > 0) {
            renderRHSnapshotDetail(state.rhSnapshots[0]);
        }
    }

    async function viewRHSnapshotDetail(id) {
        const local = state.rhSnapshots.find(s => s.id === id);
        if (local && Array.isArray(local.decisions)) {
            renderRHSnapshotDetail(local);
            return;
        }
        try {
            const res = await apiFetch('/providers/snapshots/' + id);
            if (res.data) renderRHSnapshotDetail(res.data);
        } catch (err) {
            notify('error', '加载快照明细失败', err.message);
        }
    }

    function renderRHSnapshotDetail(snap) {
        state.rhActiveSnapshot = snap;
        const box = byId('sc-rh-snapshot-detail');
        if (!box) return;
        const decisions = Array.isArray(snap.decisions) ? snap.decisions : [];
        if (!decisions.length) {
            box.innerHTML = '<div class="text-[12px] font-bold">快照 #' + escapeHTML(snap.id) + '</div><div class="text-[12px] sc-muted">本次检索无候选判定记录</div>';
            return;
        }
        box.innerHTML = '<div class="flex flex-wrap items-center justify-between gap-2 pb-2 sc-divider-bottom">'
            + '<div class="font-bold text-[13px]">快照 #' + escapeHTML(snap.id) + ' · ' + escapeHTML(snap.message || '') + '</div>'
            + '<span class="sc-chip sc-chip-neutral">共 ' + decisions.length + ' 条判定</span>'
            + '</div>'
            + '<div class="space-y-1 max-h-72 overflow-y-auto">'
            + decisions.map(d => (
                '<div class="sc-snap-row">'
                + '<div class="min-w-0 flex-1">'
                + '<span class="sc-chip ' + (d.outcome === 'selected' ? 'sc-chip-success' : 'sc-chip-neutral') + ' mr-1.5">' + escapeHTML(d.outcome) + '</span>'
                + '<span class="sc-chip sc-chip-primary mr-1.5">评分 ' + escapeHTML(d.score || 0) + '</span>'
                + '<span class="font-bold">' + escapeHTML(d.title) + '</span>'
                + '<span class="text-[11px] sc-muted ml-1.5">(' + escapeHTML(d.source) + ')</span>'
                + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(d.reason || '') + '</div>'
                + '</div>'
            )).join('')
            + '</div>';
    }


    async function init() {
        bindEvents();
        setViewMode(state.viewMode, false);
        await loadTemplates();
        await loadContents();
    }

    global.SubscriptionCenter = {
        state,
        escapeHTML,
        normalizePosterPath,
        setViewMode,
        renderContentsGrid,
        renderContentsTable,
        splitCSV,
        parseSandboxLines,
        confirmAction,
        openModal,
        closeModal,
        closeTopModal,
        applyKPIFilter,
        switchTab,
        switchMPMode,
        switchPTMPMode,
        loadTemplates,
        loadContents,
        openContentModal,
        saveContentFromModal,
        deleteContentSubscription,
        jumpToPTSearchForSubscription,
        openTemplateModal,
        renderSearchCandidates,
        searchTMDBForModal,
        runRuleSandbox,
        loadPopularTab,
        collectPopularConfig,
        triggerPopularRun,
        previewMPImport,
        executeMPImport,
        openSearchDrawer,
        loadPTTab,
        loadPTConfig,
        savePTConfig,
        loadPTSites,
        loadPTSubscriptionOptions,
        openPTSiteModal,
        syncPTSiteSelectionUI,
        applyPTSitePreset,
        selectOnlyPTSite,
        runPTRSS,
        runPTSearch,
        renderPTSearchResults,
        pushPTSearchCandidate,
        loadPTHistory,
        importMPSites,
        syncPTSnapshot,
        loadProvidersTab,
        loadRHProviders,
        openRHProviderModal,
        saveRHProviderFromModal,
        toggleRHProviderEnabled,
        pingRHProvider,
        checkinRHProvider,
        runRHSearch,
        check115ForCurrentResults,
        unlockRHCandidate,
        transferRHCandidate,
        loadRHSnapshots,
        viewRHSnapshotDetail,
        formatBytesHuman,
        init,
    };

    if (global.document && typeof global.document.addEventListener === 'function') {
        if (global.document.readyState === 'loading') {
            global.document.addEventListener('DOMContentLoaded', init);
        } else if (byId('sc-root')) {
            init();
        }
    }
})(typeof window !== 'undefined' ? window : globalThis);
