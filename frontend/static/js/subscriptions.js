(function (global) {
    'use strict';

    const API_BASE = '/api/subscription-center';
    const VIEW_MODE_STORAGE_KEY = 'mh_subs_view_mode_v1';
    const ACTIVE_TAB_STORAGE_KEY = 'mh_subs_active_tab_v1';
    const VALID_TABS = new Set(['contents', 'templates', 'popular', 'pt', 'providers']);
    const DEFAULT_CONTENT_STATUS = 'active';
    const DEFAULT_CONTENT_SORT = 'updated_desc';
    const VALID_CONTENT_STATUSES = new Set(['active', 'paused', 'wash_pending', 'completed']);
    const VALID_CONTENT_SORTS = new Set(['updated_desc', 'updated_asc', 'created_desc', 'created_asc', 'matched_desc', 'title_asc']);
    const PT_LAST_SEARCH_STORAGE_KEY = 'mh_subs_pt_last_search_v1';
    const PT_LAST_SEARCH_TTL_MS = 24 * 60 * 60 * 1000;
    const PT_LAST_SEARCH_MAX_CANDIDATES = 500;
    const PT_LAST_SEARCH_MAX_BYTES = 400 * 1024;
    const RH_PREFS_STORAGE_KEY = 'mh_subs_rh_prefs_v1';
    const CONTENT_SOURCE_LABELS = { request: '求片', manual: '手动', popular: '榜单', mp_import: 'MP 导入', gap_autofill: '缺集补齐', fbz_subscription: 'FBZ 订阅' };
    const RESOURCE_SOURCE_LABELS = { aiying: '爱影', hdhive: '影巢', tg_monitor: 'TG', hhkan: '好好看' };
    const WASH_SOURCE_LABELS = { cloud: '仅网盘', pt: '仅 PT', cloud_first: '网盘优先', pt_first: 'PT 优先' };
    const WASH_QUALITY_LABELS = { '4k': '4K', '4k_remux': '4K 原盘', '1080p_remux': '1080p+', 'any_higher': '任意更高' };
    const WASH_ACTION_LABELS = { already_satisfied: '已达目标画质', would_wash: '预演命中', washed: '已提交洗版', skipped: '已跳过', no_match: '暂无更高画质候选', error: '洗版失败' };
    const SAFE_POSTER_FILE_RE = /^[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$/i;
    const SAFE_POSTER_SIZE_RE = /^[A-Za-z0-9_]{1,24}$/;
    const SAFE_DOUBAN_POSTER_HOST_RE = /^img[1-9]\.doubanio\.com$/;
    const SAFE_DOUBAN_POSTER_PATH_RE = /^\/view\/photo\/[A-Za-z0-9_-]{1,40}\/public\/p[0-9]{4,16}\.(jpg|jpeg|png|webp)$/i;
    const SAFE_BANGUMI_POSTER_PATH_RE = /^\/pic\/cover\/[lcmsg]\/[0-9a-f]{2}\/[0-9a-f]{2}\/[A-Za-z0-9_-]{4,80}\.(jpg|jpeg|png|webp)$/i;
    const SAFE_EMBY_PROXY_IMAGE_RE = /^\/api\/proxy\/image\/([A-Za-z0-9_-]{1,128})\/primary$/i;
    const SAFE_FBZ_ITEM_PRIMARY_RE = /^\/Items\/([A-Za-z0-9_-]{1,128})\/Images\/Primary(?:[/?].*)?$/i;
    const POPULAR_MAX_FETCH_LIMIT = 100;
    const POPULAR_DEFAULT_FETCH_LIMIT = 20;
    const PT_MP_DIMENSIONS = [
        { key: 'site', label: '站点', icon: 'fa-server' },
        { key: 'season', label: '季', icon: 'fa-tv' },
        { key: 'promotion', label: '促销状态', icon: 'fa-gift' },
        { key: 'videoCodec', label: '视频编码', icon: 'fa-video' },
        { key: 'quality', label: '质量', icon: 'fa-award' },
        { key: 'resolution', label: '分辨率', icon: 'fa-desktop' },
        { key: 'releaseGroup', label: '制作组', icon: 'fa-users' },
    ];
    const PT_MP_SORT_OPTIONS = [
        { key: 'default', label: '默认' },
        { key: 'seeders', label: '做种数' },
        { key: 'size_desc', label: '文件大小' },
        { key: 'pub_date', label: '发布时间' },
        { key: 'score', label: '评分' },
        { key: 'site', label: '站点' },
    ];
    const PT_RELEASE_GROUP_STOPWORDS = new Set([
        'DL', 'RIP', 'HDR', 'HDR10', 'HDR10P', 'HDR10PLUS', 'SDR', 'DV', 'DOVI',
        'HEVC', 'AVC', 'H264', 'H265', 'X264', 'X265', 'AV1', 'VP9', 'VC1', 'MPEG2', 'XVID', 'DIVX',
        '10BIT', '8BIT', '12BIT', 'AAC', 'AC3', 'EAC3', 'DDP', 'DD', 'DTS', 'DTSHD', 'MA',
        'TRUEHD', 'ATMOS', 'FLAC', 'LPCM', 'PCM', 'OPUS', 'MP3', 'REMUX', 'BLURAY', 'RAY',
        'HDTV', 'WEBRIP', 'BDRIP', 'DVDRIP', 'HDRIP', '2160P', '1080P', '1080I', '720P', '480P',
        '576P', '4K', '8K', 'UHD', 'PROPER', 'REPACK', 'INTERNAL', 'COMPLETE', 'DIY', 'ISO',
        'BDMV', 'MKV', 'MP4', 'AVI', 'TS', 'M2TS', 'ENG', 'CHS', 'CHT', 'JPN', 'KOR', 'SUB',
        'DUB', 'WEB', 'HD', 'SD', 'HQ', 'FPS', '60FPS', '30FPS', '24FPS', 'DDP5', 'DD5',
        'DTS5', 'AC35', 'AAC2', 'DD2', 'FREE', '2XFREE', '50', '30', '2X', '1', '2', '3',
    ]);
    const PT_BRACKET_IGNORED_RE = /^(?:free|2xfree|50%|30%|2x|2160p|1080p|1080i|720p|480p|4k|uhd|hdr|hdr10\+?|dovi|dv|hevc|avc|h\.?265|h\.?264|x265|x264|av1|vp9|remux|bluray|web-?dl|webrip|hdtv|bdrip|dvdrip|10bit|8bit|aac|ac3|ddp|dts|atmos|flac|mp4|mkv|iso|bdmv|s\d{1,2}(?:e\d{1,3})?|ep?\d{1,3}|19\d\d|20\d\d|中字|中文字幕|简繁|双语|国语|粤语|日语|英语|内封|外挂|合集|全集|完结|连载|原盘|无删减|高码|官种|禁转)$/i;
    const CN_SEASON_NUMS = { '一': 1, '二': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9, '十': 10 };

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
        contentStatus: DEFAULT_CONTENT_STATUS,
        contentSort: DEFAULT_CONTENT_SORT,
        page: 1,
        pageSize: 36,
        total: 0,
        contents: [],
        selectedContentIDs: new Set(),
        fbzSyncing: false,
        templates: [],
        popularConfig: null,
        popularCatalog: null,
        popularCharts: [],
        popularRuns: [],
        popularRunsFilter: 'valid',
        popularRunsFilterExplicit: false,
        popularFilter: 'enabled',
        popularSearch: '',
        popularLoading: false,
        popularLoadSeq: 0,
        popularMutationSeq: 0,
        popularConfigWriteSeq: 0,
        popularAbortCtrl: null,
        popularTogglingKeys: new Set(),
        popularExpandedKeys: new Set(),
        popularParamDrafts: {},
        popularGlobalSaving: false,
        popularSyncing: false,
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
        ptSitesSummary: null,
        ptSitesSearch: '',
        ptSitesFilter: 'all',
        ptSitesSort: 'priority',
        editingPTSite: null,
        ptTogglingProxyIDs: new Set(),
        ptAllSubscriptions: [],
        ptSnapshots: [],
        ptSearchCandidates: [],
        ptSearchSiteStatuses: [],
        ptSearchFilterSite: 'all',
        ptMPFilters: {
            site: new Set(),
            season: new Set(),
            promotion: new Set(),
            videoCodec: new Set(),
            quality: new Set(),
            resolution: new Set(),
            releaseGroup: new Set(),
        },
        ptMPMatchedOnly: false,
        ptMPFreeOnly: false,
        ptMPMissingOnly: false,
        ptMPKeyword: '',
        ptMPSort: 'default',
        ptMPOpenPopover: '',
        ptPushedKeys: new Set(),
        ptRestoredAt: 0,
        ptLastSavedAt: 0,
        ptHistory: [],
        ptHistoryView: 'dispatch',
        ptHistoryFingerprint: '',
        upload115Jobs: [],
        upload115Total: 0,
        upload115ActiveSummary: null,
        upload115Fingerprint: '',
        upload115LiveBarFp: '',
        upload115PollTimer: null,
        upload115AbortCtrl: null,
        upload115PollSeq: 0,
        upload115RetryingIDs: new Set(),
        upload115CancellingIDs: new Set(),
        ptMPMode: 'json',
        rhLoaded: false,
        rhProviders: [],
        rhDraftSelectedKeys: new Set(),
        rhDraftInitialized: false,
        rhVerifyResults: {},
        rhVerifyInFlight: 0,
        rhDisabledFoldOpen: false,
        rhModalLegacy: false,
        sources: [],
        autoConfig: null,
        washConfig: null,
        washDraftSource: '',
        washPanelOpen: false,
        washRunning: false,
        rhCandidates: [],
        rhSnapshots: [],
        rhActiveSnapshot: null,
        openModalStack: [],
        contentsLoaded: false,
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

    function normalizeExternalPosterURL(raw) {
        const s = String(raw == null ? '' : raw).trim();
        if (!s) return '';
        let isHTTP = false;
        let afterScheme = '';
        if (s.startsWith('https://')) {
            afterScheme = s.slice('https://'.length);
        } else if (s.startsWith('http://')) {
            isHTTP = true;
            afterScheme = s.slice('http://'.length);
        } else {
            return '';
        }
        if (/[?#\\@%\s]/.test(s)) return '';
        if (!afterScheme || afterScheme.includes('//') || afterScheme.includes('..')) return '';
        const slash = afterScheme.indexOf('/');
        if (slash <= 0) return '';
        let authority = afterScheme.slice(0, slash).toLowerCase();
        const path = afterScheme.slice(slash);
        if (isHTTP) {
            if (authority.endsWith(':80')) {
                authority = authority.slice(0, -3);
            }
            if (!authority || authority.includes(':')) return '';
            if (authority === 'lain.bgm.tv' && SAFE_BANGUMI_POSTER_PATH_RE.test(path)) {
                return 'https://' + authority + path;
            }
            return '';
        }
        if (authority.endsWith(':443')) {
            authority = authority.slice(0, -4);
        }
        if (!authority || authority.includes(':')) return '';
        if (SAFE_DOUBAN_POSTER_HOST_RE.test(authority) && SAFE_DOUBAN_POSTER_PATH_RE.test(path)) {
            return 'https://' + authority + path;
        }
        if (authority === 'lain.bgm.tv' && SAFE_BANGUMI_POSTER_PATH_RE.test(path)) {
            return 'https://' + authority + path;
        }
        return '';
    }

    function posterProxyURL(rawPath, size) {
        const s = String(rawPath == null ? '' : rawPath).trim();
        if (s) {
            const proxyMatch = SAFE_EMBY_PROXY_IMAGE_RE.exec(s);
            if (proxyMatch) {
                return '/api/proxy/image/' + encodeURIComponent(proxyMatch[1]) + '/primary';
            }
            const fbzMatch = SAFE_FBZ_ITEM_PRIMARY_RE.exec(s);
            if (fbzMatch) {
                return '/api/proxy/image/' + encodeURIComponent(fbzMatch[1]) + '/primary';
            }
        }
        const norm = normalizePosterPath(rawPath);
        if (norm) {
            const sz = size || 'w185';
            return '/api/proxy/tmdb_poster?path=' + encodeURIComponent(norm) + '&size=' + encodeURIComponent(sz);
        }
        const extURL = normalizeExternalPosterURL(rawPath);
        if (extURL) {
            return '/api/proxy/external_poster?url=' + encodeURIComponent(extURL);
        }
        return '';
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

    function notify(type, title, msg) {
        if (typeof global.showToast === 'function') {
            global.showToast(type, title, msg || '');
        }
    }

    function readCSRFCookie() {
        try {
            const cookie = global.document && global.document.cookie ? String(global.document.cookie) : '';
            const match = cookie.match(/(?:^|;\s*)ep_csrf=([^;]+)/);
            return match ? decodeURIComponent(match[1]) : '';
        } catch (_) {
            return '';
        }
    }

    async function apiFetch(path, options) {
        const opts = Object.assign({ headers: {} }, options || {});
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

    async function upload115Fetch(path, options) {
        const opts = Object.assign({ headers: {} }, options || {});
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
        const res = await global.fetch('/api/upload115' + path, opts);
        let payload = {};
        try {
            payload = await res.json();
        } catch (_) {}
        if (!res.ok || payload.status === 'error') {
            throw new Error(redactUpload115Secrets(payload.message || payload.error || ('请求失败 HTTP ' + res.status)));
        }
        return payload;
    }

    function byId(id) {
        return global.document ? global.document.getElementById(id) : null;
    }

    function nativeConfirm(options) {
        const opts = options || {};
        if (typeof global.confirm === 'function') {
            return Boolean(global.confirm(opts.message || opts.title || '确认操作'));
        }
        return true;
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
        return nativeConfirm(opts);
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
        if (id === 'sc-pt-site-modal') state.editingPTSite = null;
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

    function resolveInitialContentFilters(search) {
        let status = DEFAULT_CONTENT_STATUS;
        let sort = DEFAULT_CONTENT_SORT;
        let hasExplicitContentFilter = false;
        try {
            if (typeof search === 'string' && search) {
                const params = new URLSearchParams(search);
                if (params.has('status')) {
                    hasExplicitContentFilter = true;
                    const rawStatus = String(params.get('status') || '').trim().toLowerCase();
                    if (rawStatus === '' || rawStatus === 'all') {
                        status = '';
                    } else if (VALID_CONTENT_STATUSES.has(rawStatus)) {
                        status = rawStatus;
                    }
                }
                if (params.has('sort')) {
                    hasExplicitContentFilter = true;
                    const rawSort = String(params.get('sort') || '').trim().toLowerCase();
                    if (VALID_CONTENT_SORTS.has(rawSort)) {
                        sort = rawSort;
                    }
                }
            }
        } catch (_) {}
        return { status, sort, hasExplicitContentFilter };
    }

    function syncKPIActiveState() {
        const doc = global.document;
        if (!doc || typeof doc.querySelectorAll !== 'function') return;
        const q = byId('sc-filter-q') ? byId('sc-filter-q').value.trim() : '';
        const mt = byId('sc-filter-media-type') ? byId('sc-filter-media-type').value : '';
        const stEl = byId('sc-filter-status');
        const status = stEl ? stEl.value : state.contentStatus;
        const src = byId('sc-filter-source') ? byId('sc-filter-source').value : '';
        const isAll = !q && !mt && !status && !src;
        doc.querySelectorAll('[data-sc-kpi]').forEach(btn => {
            const kind = btn.getAttribute('data-sc-kpi');
            let active = false;
            if (kind === 'all') active = isAll;
            else if (kind === 'active') active = status === 'active';
            else if (kind === 'wash_pending') active = status === 'wash_pending';
            else if (kind === 'movie') active = mt === 'movie';
            else if (kind === 'tv') active = mt === 'tv';
            btn.classList.toggle('is-active', active);
        });
        syncWashCardVisibility(false);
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
            state.contentStatus = '';
        } else if (kind === 'active') {
            const cur = stEl ? stEl.value : state.contentStatus;
            const next = cur === 'active' ? '' : 'active';
            if (stEl) stEl.value = next;
            state.contentStatus = next;
        } else if (kind === 'wash_pending') {
            const cur = stEl ? stEl.value : state.contentStatus;
            const next = cur === 'wash_pending' ? '' : 'wash_pending';
            if (stEl) stEl.value = next;
            state.contentStatus = next;
        } else if (kind === 'movie') {
            if (mtEl) mtEl.value = mtEl.value === 'movie' ? '' : 'movie';
        } else if (kind === 'tv') {
            if (mtEl) mtEl.value = mtEl.value === 'tv' ? '' : 'tv';
        }
        state.page = 1;
        syncKPIActiveState();
        if (kind === 'wash_pending' && state.contentStatus === 'wash_pending') {
            syncWashCardVisibility(true);
        } else if (state.washPanelOpen) {
            setWashPanelOpen(false);
        }
        return loadContents();
    }

    function getNavAccess() {
        const isAdmin = global.__EP_NAV_IS_ADMIN === undefined ? true : Boolean(global.__EP_NAV_IS_ADMIN);
        const hasSubscriptions = isAdmin;
        return { isAdmin, hasSubscriptions };
    }

    function applyNavPermissionsUI() {
        const access = getNavAccess();
        if (access.hasSubscriptions || !global.document || typeof global.document.querySelectorAll !== 'function') {
            return;
        }
        const adminTabs = new Set(['contents', 'templates', 'popular', 'pt', 'providers']);
        global.document.querySelectorAll('[data-sc-tab]').forEach(btn => {
            const tab = btn.getAttribute('data-sc-tab');
            if (adminTabs.has(tab)) btn.classList.add('hidden');
        });
        const contentsPanel = byId('sc-panel-contents');
        if (contentsPanel) contentsPanel.classList.add('hidden');
    }

    function switchTab(tab) {
        const access = getNavAccess();
        const resolvedTab = tab === 'mp-import' ? 'templates' : tab;
        if (!access.hasSubscriptions || !VALID_TABS.has(resolvedTab)) {
            return;
        }
        state.activeTab = resolvedTab;
        try {
            if (VALID_TABS.has(resolvedTab) && global.sessionStorage && typeof global.sessionStorage.setItem === 'function') {
                global.sessionStorage.setItem(ACTIVE_TAB_STORAGE_KEY, resolvedTab);
            }
        } catch (_) {}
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
        if (resolvedTab === 'contents' && !state.contentsLoaded && access.hasSubscriptions) {
            loadContents();
        }
        if (resolvedTab === 'templates' && !state.autoConfig && access.hasSubscriptions) {
            loadAutoRunner();
        }
        if (resolvedTab === 'popular' && !state.popularCatalog) {
            loadPopularTab(false);
        }
        if (resolvedTab === 'pt') {
            populatePTSearchSubscriptions();
            if (!state.ptLoaded) {
                loadPTTab();
            } else {
                loadPTSubscriptionOptions();
                loadUpload115History({ silent: true });
            }
            startUpload115Polling();
        } else {
            stopUpload115Polling();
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
            'sc-pop-movie-tpl',
            'sc-pop-tv-tpl',
            'sc-mp-target-template',
        ];
        selectIds.forEach(id => {
            const el = byId(id);
            if (!el) return;
            const prev = el.value;
            let html = '<option value="">' + escapeHTML('使用默认规则模板') + '</option>';
            state.templates.forEach(tpl => {
                const tag = tpl.is_default ? ' [默认]' : '';
                html += '<option value="' + escapeHTML(tpl.id) + '">' + escapeHTML(tpl.name + tag) + '</option>';
            });
            el.innerHTML = html;
            if (prev) el.value = prev;
        });
    }

    // ==================== Tab 1: Content Subscriptions ====================

    function syncAutoRunnerBadge(cfg) {
        const badge = byId('sc-auto-status-badge');
        if (!badge) return;
        const on = Boolean(cfg && cfg.enabled);
        badge.textContent = on ? '自动追更中' : '手动触发';
        if (badge.classList) {
            badge.classList.toggle('sc-chip-success', on);
            badge.classList.toggle('sc-chip-neutral', !on);
        }
    }

    async function loadAutoRunner() {
        const enabled = byId('sc-auto-enabled');
        if (!enabled) return;
        try {
            const res = await apiFetch('/auto-runner/config');
            state.autoConfig = res.data;
            enabled.checked = Boolean(state.autoConfig.enabled);
            enabled.disabled = false;
            syncAutoRunnerBadge(state.autoConfig);
            const intervalEl = byId('sc-auto-interval');
            const limitEl = byId('sc-auto-limit');
            const cooldownEl = byId('sc-auto-cooldown');
            if (intervalEl) intervalEl.value = state.autoConfig.interval_minutes;
            if (limitEl) limitEl.value = state.autoConfig.max_per_run;
            if (cooldownEl) cooldownEl.value = state.autoConfig.cooldown_minutes;
        } catch (err) {
            notify('error', '加载追更设置失败', err.message);
        }
    }

    async function saveAutoRunner(toggleOnly) {
        const enabled = byId('sc-auto-enabled');
        const save = byId('sc-auto-save');
        if (!state.autoConfig || !enabled || enabled.disabled) return;
        enabled.disabled = true;
        if (save) save.disabled = true;
        const intervalEl = byId('sc-auto-interval');
        const limitEl = byId('sc-auto-limit');
        const cooldownEl = byId('sc-auto-cooldown');
        const body = toggleOnly ? { enabled: enabled.checked } : {
            enabled: enabled.checked,
            interval_minutes: Number(intervalEl ? intervalEl.value : (state.autoConfig.interval_minutes || 30)),
            max_per_run: Number(limitEl ? limitEl.value : (state.autoConfig.max_per_run || 10)),
            cooldown_minutes: Number(cooldownEl ? cooldownEl.value : (state.autoConfig.cooldown_minutes || 120)),
        };
        try {
            const res = await apiFetch('/auto-runner/config', { method: 'PUT', body });
            state.autoConfig = res.data;
            syncAutoRunnerBadge(state.autoConfig);
            notify('success', '追更设置已保存', '');
        } catch (err) {
            enabled.checked = Boolean(state.autoConfig.enabled);
            syncAutoRunnerBadge(state.autoConfig);
            notify('error', '保存追更设置失败', err.message);
        } finally {
            enabled.disabled = false;
            if (save) save.disabled = false;
        }
    }

    async function runAutoRunner() {
        const button = byId('sc-auto-run');
        if (!button || button.disabled) return;
        const label = button.querySelector('span');
        button.disabled = true;
        if (label) label.textContent = '执行中…';
        try {
            await apiFetch('/auto-runner/run', { method: 'POST' });
            notify('success', '已启动 115 自动追更', '');
        } catch (err) {
            notify('error', '自动追更执行失败', err.message);
        } finally {
            await loadContents();
            button.disabled = false;
            if (label) label.textContent = '立即执行';
        }
    }

    function setWashPanelOpen(open) {
        state.washPanelOpen = Boolean(open);
        const body = byId('sc-wash-body');
        const toggleBtn = byId('sc-wash-toggle-btn');
        if (body && body.classList) {
            body.classList.toggle('hidden', !state.washPanelOpen);
        }
        if (toggleBtn && typeof toggleBtn.setAttribute === 'function') {
            toggleBtn.setAttribute('aria-expanded', state.washPanelOpen ? 'true' : 'false');
        }
        if (state.washPanelOpen && !state.washConfig) {
            loadWashConfig();
        }
    }

    function syncWashCardVisibility(autoExpand) {
        const card = byId('sc-wash-card');
        const stEl = byId('sc-filter-status');
        const curStatus = stEl ? stEl.value : state.contentStatus;
        const isWashView = curStatus === 'wash_pending';
        if (card) {
            if (card.classList) {
                card.classList.toggle('hidden', !isWashView);
                card.classList.toggle('is-highlighted', isWashView);
            }
            card.hidden = !isWashView;
            if (isWashView) {
                if (typeof card.removeAttribute === 'function') {
                    card.removeAttribute('hidden');
                }
                if (typeof card.setAttribute === 'function') {
                    card.setAttribute('aria-hidden', 'false');
                }
            } else {
                if (typeof card.setAttribute === 'function') {
                    card.setAttribute('hidden', '');
                    card.setAttribute('aria-hidden', 'true');
                }
            }
        }
        if (!isWashView) {
            const body = byId('sc-wash-body');
            const bodyVisible = Boolean(body && body.classList && !body.classList.contains('hidden'));
            if (state.washPanelOpen || bodyVisible) {
                setWashPanelOpen(false);
            } else {
                const toggleBtn = byId('sc-wash-toggle-btn');
                if (toggleBtn && typeof toggleBtn.setAttribute === 'function') {
                    toggleBtn.setAttribute('aria-expanded', 'false');
                }
            }
            return false;
        }
        if (autoExpand && !state.washPanelOpen) {
            setWashPanelOpen(true);
        }
        return true;
    }

    function selectWashSource(source) {
        const val = Object.prototype.hasOwnProperty.call(WASH_SOURCE_LABELS, source) ? source : 'cloud_first';
        state.washDraftSource = val;
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-wash-source]').forEach(btn => {
                const active = btn.getAttribute('data-sc-wash-source') === val;
                if (btn.classList) btn.classList.toggle('is-active', active);
                if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-checked', active ? 'true' : 'false');
            });
        }
        const sumSource = byId('sc-wash-summary-source');
        if (sumSource) sumSource.textContent = WASH_SOURCE_LABELS[val] || val;
    }

    function renderWashConfig(cfg) {
        const c = Object.assign({
            enabled: false,
            source: 'cloud_first',
            target_quality: '4k',
            interval_minutes: 180,
            max_per_run: 10,
        }, cfg || {});
        selectWashSource(c.source);
        const qEl = byId('sc-wash-target-quality');
        if (qEl) qEl.value = c.target_quality || '4k';
        const enEl = byId('sc-wash-enabled');
        if (enEl) enEl.checked = Boolean(c.enabled);
        const ivEl = byId('sc-wash-interval');
        if (ivEl) ivEl.value = String(c.interval_minutes || 180);
        const maxEl = byId('sc-wash-max-per-run');
        if (maxEl) maxEl.value = String(c.max_per_run || 10);

        const sumSource = byId('sc-wash-summary-source');
        if (sumSource) sumSource.textContent = WASH_SOURCE_LABELS[c.source] || c.source;
        const sumQuality = byId('sc-wash-summary-quality');
        if (sumQuality) sumQuality.textContent = WASH_QUALITY_LABELS[c.target_quality] || c.target_quality;
        const sumAuto = byId('sc-wash-summary-auto');
        if (sumAuto) {
            sumAuto.textContent = c.enabled ? '自动洗版' : '手动触发';
            if (sumAuto.classList) {
                sumAuto.classList.toggle('sc-chip-success', Boolean(c.enabled));
                sumAuto.classList.toggle('sc-chip-neutral', !c.enabled);
            }
        }
    }

    async function loadWashConfig() {
        const card = byId('sc-wash-card');
        if (!card) return;
        try {
            const res = await apiFetch('/wash/config');
            state.washConfig = res.data || null;
            renderWashConfig(state.washConfig);
        } catch (err) {
            notify('error', '加载洗版设置失败', err.message);
        }
    }

    function collectWashConfigDraft() {
        const qEl = byId('sc-wash-target-quality');
        const enEl = byId('sc-wash-enabled');
        const ivEl = byId('sc-wash-interval');
        const maxEl = byId('sc-wash-max-per-run');
        const prev = state.washConfig || {};
        const fallbackInterval = Number(prev.interval_minutes) || 180;
        const fallbackMaxPerRun = Number(prev.max_per_run) || 10;
        return {
            enabled: Boolean(enEl && enEl.checked),
            source: state.washDraftSource || 'cloud_first',
            target_quality: (qEl && qEl.value) || '4k',
            interval_minutes: ivEl ? (Number(ivEl.value) || fallbackInterval) : fallbackInterval,
            max_per_run: maxEl ? (Number(maxEl.value) || fallbackMaxPerRun) : fallbackMaxPerRun,
        };
    }

    async function saveWashConfig() {
        const saveBtn = byId('sc-wash-save-btn');
        if (saveBtn) saveBtn.disabled = true;
        try {
            const body = collectWashConfigDraft();
            const res = await apiFetch('/wash/config', { method: 'PUT', body });
            state.washConfig = res.data || body;
            renderWashConfig(state.washConfig);
            notify('success', '洗版策略已保存', (WASH_SOURCE_LABELS[state.washConfig.source] || state.washConfig.source) + ' · ' + (WASH_QUALITY_LABELS[state.washConfig.target_quality] || state.washConfig.target_quality));
        } catch (err) {
            notify('error', '保存洗版设置失败', err.message);
        } finally {
            if (saveBtn) saveBtn.disabled = false;
        }
    }

    function formatWashSingleSummary(item) {
        if (!item) return '未返回洗版结果';
        const srcTag = item.source === 'cloud' ? '网盘' : (item.source === 'pt' ? 'PT' : '');
        const prov = item.provider ? (srcTag ? (srcTag + '/' + item.provider) : item.provider) : srcTag;
        const head = WASH_ACTION_LABELS[item.action] || item.action || '完成';
        const parts = [head];
        if (prov) parts.push('来源：' + prov);
        if (item.candidate_title) parts.push(item.candidate_title);
        else if (item.message) parts.push(item.message);
        return parts.join(' · ');
    }

    async function runWashBatch(dryRun) {
        if (state.washRunning) return;
        const btn = byId(dryRun ? 'sc-wash-dryrun-btn' : 'sc-wash-run-btn');
        const banner = byId('sc-wash-result-banner');
        state.washRunning = true;
        if (btn) btn.disabled = true;
        try {
            const body = { dry_run: Boolean(dryRun) };
            if (state.washDraftSource) {
                body.source_override = state.washDraftSource;
            }
            const res = await apiFetch('/wash/run', {
                method: 'POST',
                body,
            });
            const d = res.data || {};
            const modeLabel = dryRun ? '洗版预演' : '洗版执行';
            const summary = d.processed === 0
                ? '当前没有待洗版订阅'
                : ('处理 ' + (d.processed || 0) + ' 条：'
                    + (dryRun ? ('命中 ' + (d.would_wash_count || 0)) : ('已提交 ' + (d.washed_count || 0)))
                    + ' · 已达标 ' + (d.satisfied_count || 0)
                    + ' · 无匹配 ' + (d.no_match_count || 0)
                    + (d.skipped_count ? (' · 跳过 ' + d.skipped_count) : '')
                    + (d.error_count ? (' · 失败 ' + d.error_count) : ''));
            if (banner) {
                banner.textContent = modeLabel + '完成 · ' + summary;
                if (banner.classList) banner.classList.remove('hidden');
            }
            notify(d.error_count > 0 ? 'warning' : 'success', modeLabel + '完成', summary);
            if (!dryRun) {
                await loadContents();
            }
        } catch (err) {
            notify('error', dryRun ? '预演试跑失败' : '立即洗版失败', err.message);
        } finally {
            state.washRunning = false;
            if (btn) btn.disabled = false;
        }
    }

    async function runWashForSubscription(id, triggerBtn) {
        if (!id) return;
        if (triggerBtn) triggerBtn.disabled = true;
        try {
            const body = {
                subscription_id: id,
                dry_run: false,
            };
            if (state.washDraftSource) {
                body.source_override = state.washDraftSource;
            }
            const res = await apiFetch('/wash/run', {
                method: 'POST',
                body,
            });
            const d = res.data || {};
            const first = Array.isArray(d.items) && d.items.length > 0 ? d.items[0] : null;
            const detail = formatWashSingleSummary(first);
            const toastType = !first ? 'info'
                : (first.action === 'washed' || first.action === 'already_satisfied' ? 'success'
                    : (first.action === 'error' ? 'error' : 'warning'));
            notify(toastType, (first && first.title ? first.title : '洗版结果'), detail);
            await loadContents();
        } catch (err) {
            notify('error', '洗版失败', err.message);
        } finally {
            if (triggerBtn) triggerBtn.disabled = false;
        }
    }

    async function markSubscriptionCompleted(id, triggerBtn) {
        if (!id) return;
        if (triggerBtn) triggerBtn.disabled = true;
        try {
            await apiFetch('/contents/batch', {
                method: 'POST',
                body: {
                    action: 'set_status',
                    status: 'completed',
                    ids: [id],
                },
            });
            notify('success', '已标记为已完成', '');
            await loadContents();
        } catch (err) {
            notify('error', '标记已完成失败', err.message);
        } finally {
            if (triggerBtn) triggerBtn.disabled = false;
        }
    }

    async function loadContents(options) {
        const opts = options && typeof options === 'object' ? options : {};
        const q = byId('sc-filter-q') ? byId('sc-filter-q').value.trim() : '';
        const mt = byId('sc-filter-media-type') ? byId('sc-filter-media-type').value : '';
        const stEl = byId('sc-filter-status');
        const status = stEl ? stEl.value : state.contentStatus;
        const src = byId('sc-filter-source') ? byId('sc-filter-source').value : '';
        const sortEl = byId('sc-filter-sort');
        const rawSort = sortEl ? sortEl.value : state.contentSort;
        const sort = VALID_CONTENT_SORTS.has(rawSort) ? rawSort : DEFAULT_CONTENT_SORT;
        state.contentStatus = status;
        state.contentSort = sort;
        const params = new URLSearchParams();
        params.set('page', String(state.page));
        params.set('page_size', String(state.pageSize));
        if (q) params.set('q', q);
        if (mt) params.set('media_type', mt);
        if (status) params.set('status', status);
        if (src) params.set('source_tag', src);
        params.set('sort', sort);

        try {
            const res = await apiFetch('/contents?' + params.toString());
            const data = res.data || res;
            state.contentsLoaded = true;
            state.contents = Array.isArray(data.items) ? data.items : [];
            state.total = Number(data.total || 0);
            renderContentStats(data.stats || {});
            syncKPIActiveState();
            renderContents();
            populatePTSearchSubscriptions();
            if (opts.notifySuccess) {
                notify('success', '订阅列表已刷新', '当前共 ' + state.total + ' 条订阅');
            }
            return true;
        } catch (err) {
            notify('error', '加载订阅失败', err.message);
            return false;
        }
    }

    async function refreshContentsFromButton() {
        const btn = byId('sc-btn-refresh-contents');
        const icon = btn && typeof btn.querySelector === 'function' ? btn.querySelector('i') : null;
        if (btn) btn.disabled = true;
        if (icon && icon.classList) icon.classList.add('fa-spin');
        try {
            await loadContents({ notifySuccess: true });
        } finally {
            if (btn) btn.disabled = false;
            if (icon && icon.classList) icon.classList.remove('fa-spin');
        }
    }

    async function syncFBZSubscriptions() {
        if (state.fbzSyncing) return;
        state.fbzSyncing = true;
        const btn = byId('sc-sync-fbz-btn');
        const icon = btn && typeof btn.querySelector === 'function' ? btn.querySelector('i') : null;
        if (btn) btn.disabled = true;
        if (icon && icon.classList) icon.classList.add('fa-spin');
        try {
            const res = await apiFetch('/fbz-sync', { method: 'POST' });
            const d = (res && res.data) ? res.data : {};
            if (d.unsupported) {
                notify('warning', 'FBZ 暂不支持订阅同步', '当前 FBZ 版本未提供资源源订阅接口');
                return;
            }
            const parts = [];
            if (d.created) parts.push('新增 ' + d.created);
            if (d.linked) parts.push('关联 ' + d.linked);
            if (d.resumed) parts.push('恢复 ' + d.resumed);
            if (d.paused) parts.push('暂停 ' + d.paused);
            if (d.unlinked) parts.push('解绑 ' + d.unlinked);
            if (d.reconciled) parts.push('同步完成 ' + d.reconciled);
            if (parts.length === 0) {
                notify('info', 'FBZ 订阅已是最新', '共检查 ' + (d.fetched || 0) + ' 条，暂无变更');
            } else {
                notify('success', 'FBZ 订阅同步完成', parts.join('，'));
            }
            await loadContents();
        } catch (err) {
            notify('error', 'FBZ 订阅同步失败', err.message);
        } finally {
            state.fbzSyncing = false;
            if (btn) btn.disabled = false;
            if (icon && icon.classList) icon.classList.remove('fa-spin');
        }
    }

    function renderContentStats(stats) {
        const set = (id, val) => {
            const el = byId(id);
            if (el) el.textContent = String(val || 0);
        };
        set('sc-stat-total', stats.total);
        set('sc-stat-active', stats.active);
        set('sc-stat-wash-pending', stats.wash_pending);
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
        const totalPages = Math.max(1, Math.ceil(state.total / Math.max(1, state.pageSize)));
        if (state.page > totalPages) {
            state.page = totalPages;
        }
        if (pageInfo) {
            pageInfo.textContent = '共 ' + state.total + ' 条 · 第 ' + state.page + ' / ' + totalPages + ' 页';
        }
        const prevBtn = byId('sc-page-prev');
        const nextBtn = byId('sc-page-next');
        if (prevBtn) prevBtn.disabled = state.page <= 1;
        if (nextBtn) nextBtn.disabled = state.page * state.pageSize >= state.total;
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
            grid.innerHTML = '<div class="sc-poster-empty sc-muted">暂无匹配的订阅记录，可前往「规则与导入」点击「添加订阅」开始追更</div>';
            return;
        }
        grid.innerHTML = state.contents.map((item, idx) => {
            const isSelected = state.selectedContentIDs.has(item.id);
            const checked = isSelected ? 'checked' : '';
            const isTV = item.media_type === 'tv';
            const isWashPending = item.status === 'wash_pending';
            const isCompleted = item.status === 'completed';
            const isActive = !isCompleted && !isWashPending && Boolean(item.enabled) && item.status === 'active';
            const isWaiting = isActive && !isTV && Boolean(item.last_provider);
            const dotCls = isWashPending ? 'is-wash-pending' : (isCompleted ? 'is-completed' : (isActive ? 'is-active' : 'is-paused'));
            const totalEps = Number(item.total_episodes || 0);
            const dlEps = Array.isArray(item.downloaded_episodes)
                ? item.downloaded_episodes.length
                : (item.downloaded_episodes != null && Number.isFinite(Number(item.downloaded_episodes)) ? Number(item.downloaded_episodes) : 0);
            const hasEpProgress = isTV && totalEps > 0;
            const missingEps = (isActive && hasEpProgress && !isCompleted && !isWashPending) ? Math.max(0, totalEps - dlEps) : 0;
            const rawPct = hasEpProgress ? Math.round((dlEps / totalEps) * 100) : 0;
            const pct = hasEpProgress
                ? (dlEps >= totalEps ? 100 : Math.max(0, Math.min(99, rawPct)))
                : 0;
            const isDone = hasEpProgress && (dlEps >= totalEps || isCompleted || isWashPending);
            const statusPillHTML = isWashPending
                ? '<span class="sc-poster-status is-wash-pending">待洗版</span>'
                : (isCompleted
                    ? '<span class="sc-poster-status is-completed">已完成</span>'
                    : (!isActive ? '<span class="sc-poster-status is-paused">已暂停</span>'
                        : (missingEps > 0
                            ? '<span class="sc-poster-status is-chasing">缺 ' + escapeHTML(missingEps) + ' 集</span>'
                            : (isWaiting ? '<span class="sc-poster-status">待入库</span>' : ''))));
            const posterURL = posterProxyURL(item.poster_path, 'w185');
            const imgLoadAttrs = idx < 6
                ? 'loading="eager" fetchpriority="high" decoding="async"'
                : 'loading="lazy" decoding="async"';
            const posterImgHTML = posterURL
                ? '<img class="sc-poster-img" src="' + escapeHTML(posterURL) + '" ' + imgLoadAttrs + ' alt="' + escapeHTML(item.title) + '" onload="this.classList.add(\'is-loaded\')" onerror="this.remove()">'
                : '';
            let epText = '';
            if (hasEpProgress) {
                epText = (item.season > 0 ? 'S' + String(item.season).padStart(2, '0') + ' · ' : '') + dlEps + '/' + totalEps;
            } else if (isTV) {
                epText = item.season > 0
                    ? ('S' + String(item.season).padStart(2, '0') + ' · 追更')
                    : ('剧集' + (item.year > 0 ? ' · ' + item.year : ''));
            } else {
                epText = '电影' + (item.year > 0 ? ' · ' + item.year : '');
            }
            const epRightHTML = hasEpProgress
                ? '<span class="sc-poster-ep-meta"><span class="sc-poster-ep-pct' + (isDone ? ' is-done' : '') + '">' + pct + '%</span><span class="sc-poster-dot ' + dotCls + '" aria-hidden="true"></span></span>'
                : '<span class="sc-poster-dot ' + dotCls + '" aria-hidden="true"></span>';
            let progressHTML = '';
            if (hasEpProgress) {
                progressHTML = '<div class="sc-poster-progress" role="progressbar" aria-label="已入库集数" aria-valuemax="' + escapeHTML(totalEps) + '" aria-valuenow="' + escapeHTML(Math.min(dlEps, totalEps)) + '"><span class="sc-poster-progress-bar' + (isDone ? ' is-done' : '') + '" style="width:' + pct + '%"></span></div>';
            }
            const washActionsHTML = (isWashPending && state.contentStatus === 'wash_pending')
                ? '<div class="sc-poster-wash-actions">'
                    + '<button type="button" class="sc-poster-wash-btn sc-poster-wash-btn--primary" data-sc-action="wash-now" data-sc-id="' + escapeHTML(item.id) + '" title="立即洗版"><i class="fa-solid fa-wand-magic-sparkles" aria-hidden="true"></i><span>立即洗版</span></button>'
                    + '<button type="button" class="sc-poster-wash-btn sc-poster-wash-btn--done" data-sc-action="mark-completed" data-sc-id="' + escapeHTML(item.id) + '" title="标记已完成" aria-label="标记已完成"><i class="fa-solid fa-check" aria-hidden="true"></i><span>完成</span></button>'
                    + '</div>'
                : '';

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
                + '<span class="sc-poster-source">' + escapeHTML(CONTENT_SOURCE_LABELS[item.source_tag] || '手动') + (item.source_tag !== 'fbz_subscription' && item.fbz_linked === true ? '<span class="sc-fbz-link-tag"> · FBZ</span>' : '') + '</span>'
                + statusPillHTML
                + '<div class="sc-poster-overlay' + (hasEpProgress ? ' has-progress' : '') + '">'
                + '<div class="sc-poster-title" title="' + escapeHTML(item.title) + '">' + escapeHTML(item.title) + '</div>'
                + '<div class="sc-poster-ep-row">'
                + '<span class="sc-poster-ep-text">' + escapeHTML(epText) + '</span>'
                + epRightHTML
                + '</div>'
                + '</div>'
                + progressHTML
                + '</div>'
                + washActionsHTML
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
            tbody.innerHTML = '<tr><td colspan="6" class="text-center py-10 sc-muted">暂无匹配的订阅记录，可前往「规则与导入」点击「添加订阅」开始追更</td></tr>';
            syncBatchBar();
            return;
        }
        tbody.innerHTML = state.contents.map(item => {
            const checked = state.selectedContentIDs.has(item.id) ? 'checked' : '';
            const isTV = item.media_type === 'tv';
            const mtChip = isTV
                ? '<span class="sc-chip sc-chip-primary">剧集' + (item.season > 0 ? ' S' + escapeHTML(item.season) : '') + '</span>'
                : '<span class="sc-chip sc-chip-neutral">电影</span>';
            const srcChip = '<span class="sc-chip sc-chip-neutral">' + escapeHTML(CONTENT_SOURCE_LABELS[item.source_tag] || item.source_tag) + '</span>'
                + (item.source_tag !== 'fbz_subscription' && item.fbz_linked === true ? '<span class="sc-chip sc-chip-primary sc-fbz-link-chip">FBZ</span>' : '');
            const statusChip = item.status === 'wash_pending'
                ? '<span class="sc-chip sc-chip-wash">待洗版</span>'
                : (item.status === 'completed'
                    ? '<span class="sc-chip sc-chip-success">已完成</span>'
                    : (item.enabled && item.status === 'active'
                        ? '<span class="sc-chip sc-chip-success">' + (isTV ? '追更中' : (item.last_provider ? '待入库' : '已启用')) + '</span>'
                        : '<span class="sc-chip sc-chip-warning">已暂停</span>'));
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
                + (item.status === 'wash_pending'
                    ? '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-action="wash-now" data-sc-id="' + escapeHTML(item.id) + '"><i class="fa-solid fa-wand-magic-sparkles"></i><span>立即洗版</span></button>'
                      + '<button type="button" class="ra-act-btn ra-act-btn--emerald" data-sc-action="mark-completed" data-sc-id="' + escapeHTML(item.id) + '"><i class="fa-solid fa-check"></i><span>标记已完成</span></button>'
                    : '')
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
        const srcLabel = CONTENT_SOURCE_LABELS[item.source_tag] || item.source_tag || '手动';
        const saveDir = item.effective_save_dir || (isTV ? '/115转存/剧集' : '/115转存/电影');

        box.innerHTML = '<div class="sc-edit-summary-thumb">'
            + '<div class="sc-edit-summary-thumb-fallback' + (isTV ? ' is-tv' : '') + '">' + escapeHTML(titleInitial(item.title)) + '</div>'
            + thumbImgHTML
            + '</div>'
            + '<div class="sc-edit-summary-info">'
            + '<div class="sc-edit-summary-title" title="' + escapeHTML(item.title) + '">' + escapeHTML(item.title) + '</div>'
            + '<div class="sc-edit-summary-meta">'
            + '<span class="sc-chip sc-chip-primary">' + escapeHTML(typeParts.join(' · ')) + '</span>'
            + (isTV && totalEps > 0 ? '<span class="sc-chip sc-chip-success">已入库 ' + escapeHTML(dlEps) + '/' + escapeHTML(totalEps) + ' 集</span>' : '')
            + '<span class="sc-chip sc-chip-neutral">命中 ' + escapeHTML(item.match_count || 0) + '</span>'
            + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(srcLabel) + '</span>'
            + (item.source_tag !== 'fbz_subscription' && item.fbz_linked === true ? '<span class="sc-chip sc-chip-primary sc-fbz-link-chip">FBZ</span>' : '')
            + '</div>'
            + (isTV && totalEps > 0 ? '<progress class="sc-library-progress" aria-label="已入库集数" value="' + escapeHTML(dlEps) + '" max="' + escapeHTML(totalEps) + '"></progress>' : '')
            + (item.requester_name ? '<div class="text-[11px] sc-muted">申请人 ' + escapeHTML(item.requester_name) + '</div>' : '')
            + (item.last_provider && item.status !== 'completed' && item.status !== 'wash_pending' ? '<div class="text-[11px] sc-muted">最近提交 · ' + escapeHTML(RESOURCE_SOURCE_LABELS[item.last_provider] || item.last_provider) + '</div>' : '')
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
            const isFBZLinked = Boolean(item && (item.source_tag === 'fbz_subscription' || item.fbz_linked === true));
            const ok = await confirmAction({
                type: 'danger',
                title: '删除订阅',
                message: '确认删除订阅「' + (item ? item.title : id) + '」吗？' + (isFBZLinked ? '（将同步删除 FBZ 侧对应订阅）' : ''),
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
        if (state.ptSearchCandidates.length > 0) {
            renderPTSearchResults(null);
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
            const hasFBZLinked = ids.some(id => {
                const it = state.contents.find(c => c.id === id);
                return Boolean(it && (it.source_tag === 'fbz_subscription' || it.fbz_linked === true));
            });
            const ok = await confirmAction({
                type: 'danger',
                title: '批量删除订阅',
                message: '确认删除选中的 ' + ids.length + ' 条订阅吗？' + (hasFBZLinked ? '（其中包含 FBZ 联动订阅，将同步删除 FBZ 侧对应订阅）' : ''),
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
        if (subEl) subEl.textContent = autoTransfer ? '正在提交 115 转存...' : '正在检索已启用的资源源...';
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
                const targetPath = (d.transfer && d.transfer.target_path) || d.save_dir || '-';
                subEl.textContent = '目标目录: ' + targetPath + ' · 命中 ' + (d.matched_count || 0) + ' / 共 ' + (d.total_candidates || 0) + ' 条';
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
        if (!Number(data.matched_count) && !cands.some(c => c.matched)) {
            const reasonLabels = { no_match: '无匹配', disabled: '未启用', unauthorized: '未授权', timeout: '超时', search_failed: '搜索失败', points_exceeded: '超过积分上限', auth_required: '缺少凭据', blocked: '站点验证拦截', error: '搜索失败' };
            const sources = Array.isArray(data.attempted_providers) ? data.attempted_providers : [];
            const reasons = data.provider_reasons || {};
            html += '<div class="sc-surface-tonal space-y-2"><div class="font-bold text-[13px]">没有可转存的匹配资源</div>'
                + '<div class="flex flex-wrap gap-1.5">' + sources.map(key => {
                    const reason = reasons[key];
                    return '<span class="sc-chip sc-chip-neutral">' + escapeHTML(RESOURCE_SOURCE_LABELS[key] || key)
                        + ' · ' + escapeHTML(reasonLabels[reason] || reason || '未通过规则') + '</span>';
                }).join('') + (sources.length ? '' : '<span class="sc-muted text-[12px]">没有启用的可用资源源</span>') + '</div></div>';
        }
        if (cands.length === 0) {
            bodyEl.innerHTML = html;
            return;
        }
        html += cands.map(c => {
            const tags = (c.matched_tags || []).map(t => '<span class="sc-chip sc-chip-primary">' + escapeHTML(t) + '</span>').join(' ');
            const stateBadge = c.matched
                ? '<span class="sc-chip sc-chip-success">命中 · 评分 ' + escapeHTML(c.score) + '</span>'
                : '<span class="sc-chip sc-chip-danger">淘汰</span>';
            const slug = String(c.slug || '').trim();
            const transferBtnHtml = slug && c.matched
                ? '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-transfer-slug="' + escapeHTML(slug) + '"><i class="fa-solid fa-cloud-arrow-up"></i><span>手动转存至 115</span></button>'
                : (!slug ? '<button type="button" class="ra-act-btn ra-act-btn--slate" disabled title="该候选缺少资源标识，无法触发转存">缺少标识</button>' : '');
            return '<div class="sc-surface-tonal space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div class="font-bold text-[13px] break-all">' + escapeHTML(c.title) + '</div>'
                + '<div class="shrink-0">' + stateBadge + '</div></div>'
                + '<div class="flex flex-wrap items-center gap-1.5 text-[11px]">'
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(RESOURCE_SOURCE_LABELS[c.provider] || c.provider || '来源未知') + '</span>'
                + render115StatusBadge(c.check_115_status, c.check_115_message)
                + (c.locked ? '<span class="sc-chip sc-chip-warning">解锁 ' + escapeHTML(c.unlock_points || 0) + ' 积分</span>' : '')
                + (c.share_size ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.share_size) + '</span>' : '')
                + tags + '</div>'
                + (c.reject_reason ? '<div class="text-[11px] sc-danger-text">淘汰原因：' + escapeHTML(c.reject_reason) + '</div>' : '')
                + '<div class="flex justify-end">'
                + transferBtnHtml + '</div></div>';
        }).join('');
        bodyEl.innerHTML = html;
    }

    // ==================== Tab 2: Rule Templates ====================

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
            container.innerHTML = '<div class="sc-tpl-empty py-8 text-center sc-muted text-[13px]">暂无规则模板</div>';
            return;
        }
        const mediaMap = { all: '全部', tv: '剧集', movie: '电影' };
        container.innerHTML = state.templates.map(tpl => {
            const cfg = tpl.rule_config || {};
            const resTags = (cfg.resolutions || []).map(r => '<span class="sc-chip sc-chip-indigo">' + escapeHTML(r) + '</span>').join(' ');
            const isoOn = cfg.allow_single_iso !== false;
            const discOn = cfg.block_disc_fragments !== false;
            const mediaLabel = mediaMap[tpl.media_type] || tpl.media_type || '全部';
            const desc = String(tpl.description || '').trim();
            return '<div class="sc-tpl-card sc-tpl-item' + (tpl.is_default ? ' is-default' : '') + '">'
                + '<div class="sc-tpl-card-head">'
                + '<div class="sc-tpl-card-title">' + escapeHTML(tpl.name) + '</div>'
                + '<div class="sc-tpl-card-badges">'
                + (tpl.is_default ? '<span class="sc-chip sc-chip-indigo">默认</span>' : '')
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(mediaLabel) + '</span>'
                + '</div>'
                + '</div>'
                + (desc ? '<p class="sc-tpl-card-desc">' + escapeHTML(desc) + '</p>' : '')
                + '<div class="sc-tpl-card-tags">'
                + (isoOn
                    ? '<span class="sc-chip sc-chip-success"><i class="fa-solid fa-circle-check text-[10px]" aria-hidden="true"></i>放行单文件 ISO</span>'
                    : '<span class="sc-chip sc-chip-warning">禁止 ISO</span>')
                + (discOn ? '<span class="sc-chip sc-chip-success"><i class="fa-solid fa-circle-check text-[10px]" aria-hidden="true"></i>防原盘目录碎片</span>' : '')
                + resTags + '</div>'
                + '<div class="sc-tpl-card-foot">'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate sc-tpl-act-pill" data-sc-tpl-action="edit" data-sc-id="' + escapeHTML(tpl.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose sc-tpl-act-pill" data-action-tone="danger" data-sc-tpl-action="delete" data-sc-id="' + escapeHTML(tpl.id) + '">删除</button>'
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

    // ==================== Tab 3: Popular Auto-Subscription (Live FBZ Rankings) ====================

    function clampPopularLimit(val) {
        const n = Math.floor(Number(val));
        if (!Number.isFinite(n) || n <= 0) return POPULAR_DEFAULT_FETCH_LIMIT;
        if (n > POPULAR_MAX_FETCH_LIMIT) return POPULAR_MAX_FETCH_LIMIT;
        return n;
    }

    function normalizePopularKind(raw) {
        const s = String(raw || '').trim().toLowerCase();
        if (s === 'movie' || s === 'movies' || s === 'film') return 'movie';
        if (s === 'tv' || s === 'series' || s === 'show' || s === 'shows' || s === 'anime') return 'tv';
        return 'mixed';
    }

    function popularKindMeta(kind) {
        const norm = normalizePopularKind(kind);
        if (norm === 'movie') return { label: '电影', cls: 'sc-kind-pill sc-kind-pill--movie' };
        if (norm === 'tv') return { label: '剧集', cls: 'sc-kind-pill sc-kind-pill--tv' };
        return { label: '综合', cls: 'sc-kind-pill sc-kind-pill--mixed' };
    }

    function getPopularSourceState(chartKey, fallbackCfg) {
        const cfg = state.popularConfig || {};
        const sources = cfg.sources || {};
        let saved = sources[chartKey];
        if (!saved) {
            if (fallbackCfg && typeof fallbackCfg === 'object') {
                saved = fallbackCfg;
            } else {
                const ch = (state.popularCharts || []).find(item => item && item.chart_key === chartKey);
                saved = (ch && ch.config && typeof ch.config === 'object') ? ch.config : {};
            }
        }
        return {
            enabled: !!saved.enabled,
            min_rating: Number.isFinite(Number(saved.min_rating)) ? Math.max(0, Math.min(10, Number(saved.min_rating))) : 0,
            min_year: Number.isFinite(Number(saved.min_year)) ? Math.max(0, Math.min(2100, Math.floor(Number(saved.min_year)))) : 0,
            max_items: clampPopularLimit(saved.max_items),
        };
    }

    function parseTimestampMs(raw) {
        const s = String(raw || '').trim();
        if (!s) return NaN;
        if (/^\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}:\d{2}(?:\.\d+)?$/.test(s)) {
            return Date.parse(s.replace(/\s+/, 'T') + 'Z');
        }
        return Date.parse(s);
    }

    function pad2(n) {
        return n < 10 ? ('0' + n) : String(n);
    }

    function formatBeijingDateTime(raw) {
        const s = String(raw || '').trim();
        if (!s) return '';
        const ms = parseTimestampMs(s);
        if (!Number.isFinite(ms)) return s;
        const d = new Date(ms);
        try {
            if (typeof Intl !== 'undefined' && typeof Intl.DateTimeFormat === 'function') {
                const fmt = new Intl.DateTimeFormat('en-GB', {
                    timeZone: 'Asia/Shanghai',
                    year: 'numeric',
                    month: '2-digit',
                    day: '2-digit',
                    hour: '2-digit',
                    minute: '2-digit',
                    second: '2-digit',
                    hour12: false,
                });
                if (typeof fmt.formatToParts === 'function') {
                    const map = Object.create(null);
                    fmt.formatToParts(d).forEach(part => { map[part.type] = part.value; });
                    if (map.year && map.month && map.day && map.hour && map.minute && map.second) {
                        const hh = map.hour === '24' ? '00' : map.hour;
                        return map.year + '-' + map.month + '-' + map.day + ' ' + hh + ':' + map.minute + ':' + map.second;
                    }
                }
            }
        } catch (_) {}
        const bj = new Date(ms + 8 * 3600 * 1000);
        return bj.getUTCFullYear() + '-' + pad2(bj.getUTCMonth() + 1) + '-' + pad2(bj.getUTCDate())
            + ' ' + pad2(bj.getUTCHours()) + ':' + pad2(bj.getUTCMinutes()) + ':' + pad2(bj.getUTCSeconds());
    }

    function formatBeijingTimeHHMM(raw) {
        const s = String(raw || '').trim();
        if (!s) return '';
        const ms = parseTimestampMs(s);
        if (!Number.isFinite(ms)) {
            const m = s.match(/(?:T|\s)(\d{2}:\d{2})/);
            return m ? m[1] : s.slice(0, 16).replace('T', ' ');
        }
        const formatted = formatBeijingDateTime(s);
        return formatted.length >= 16 ? formatted.slice(11, 16) : formatted;
    }

    function formatRunDuration(startedAt, finishedAt) {
        const startMs = parseTimestampMs(startedAt);
        const endMs = parseTimestampMs(finishedAt);
        if (!Number.isFinite(startMs) || !Number.isFinite(endMs)) return '';
        const diffMs = endMs - startMs;
        if (diffMs < 0) return '';
        if (diffMs < 1000) return '<1s';
        const totalSec = Math.round(diffMs / 1000);
        if (totalSec < 60) return totalSec + 's';
        const mins = Math.floor(totalSec / 60);
        const secs = totalSec % 60;
        if (mins < 60) return secs > 0 ? (mins + 'm ' + secs + 's') : (mins + 'm');
        const hrs = Math.floor(mins / 60);
        const remMins = mins % 60;
        return remMins > 0 ? (hrs + 'h ' + remMins + 'm') : (hrs + 'h');
    }

    function formatShortTimestamp(raw) {
        const s = String(raw || '').trim();
        if (!s) return '';
        return s.slice(0, 16).replace('T', ' ');
    }

    function formatShortTimeHHMM(raw) {
        return formatBeijingTimeHHMM(raw);
    }

    function formatPopularThresholdSummary(sc) {
        if (!sc) return '';
        const parts = [];
        if (Number(sc.min_rating) > 0) parts.push('≥' + Number(sc.min_rating) + '分');
        if (Number(sc.min_year) > 0) parts.push('≥' + Math.floor(Number(sc.min_year)) + '年');
        if (Number(sc.max_items) > 0 && Number(sc.max_items) !== POPULAR_DEFAULT_FETCH_LIMIT) {
            parts.push('限' + Math.floor(Number(sc.max_items)) + '条');
        }
        return parts.join(' · ');
    }

    function popularChartNameMap() {
        const map = Object.create(null);
        (state.popularCharts || []).forEach(ch => {
            if (ch && ch.chart_key) map[ch.chart_key] = ch.name || ch.chart_key;
        });
        return map;
    }

    function computePopularChartStats() {
        const charts = Array.isArray(state.popularCharts) ? state.popularCharts : [];
        let enabled = 0;
        let movie = 0;
        let tv = 0;
        let mixed = 0;
        charts.forEach(ch => {
            const st = getPopularSourceState(ch.chart_key, ch.config);
            if (st.enabled) enabled++;
            const k = normalizePopularKind(ch.kind);
            if (k === 'movie') movie++;
            else if (k === 'tv') tv++;
            else mixed++;
        });
        return { total: charts.length, enabled, movie, tv, mixed };
    }

    function renderPopularFilterPills() {
        const wrap = byId('sc-pop-filter-pills');
        if (!wrap) return;
        const stats = computePopularChartStats();
        const defs = [
            { key: 'all', label: '全部 (' + stats.total + ')' },
            { key: 'enabled', label: '已开启 (' + stats.enabled + ')' },
            { key: 'movie', label: '电影 (' + stats.movie + ')' },
            { key: 'tv', label: '剧集 (' + stats.tv + ')' },
            { key: 'mixed', label: '综合 (' + stats.mixed + ')' },
        ];
        wrap.innerHTML = defs.map(d =>
            '<button type="button" class="sc-pop-filter-btn' + (state.popularFilter === d.key ? ' is-active' : '') + '" data-sc-pop-filter="' + escapeHTML(d.key) + '">'
            + escapeHTML(d.label) + '</button>'
        ).join('');
    }

    function renderPopularCatalogMeta() {
        const metaEl = byId('sc-pop-catalog-meta');
        if (!metaEl) return;
        const cat = state.popularCatalog;
        if (state.popularLoading && !cat) {
            metaEl.textContent = '正在从 FBZ 获取榜单目录...';
            return;
        }
        if (!cat) {
            metaEl.textContent = '尚未加载 FBZ 排行榜目录';
            return;
        }
        if (!cat.fbz_configured) {
            metaEl.innerHTML = '<span class="sc-chip sc-chip-warning">FBZ 未配置</span><span>请先在系统设置中配置媒体服地址与 API Key</span>';
            return;
        }
        if (!cat.fbz_available) {
            metaEl.innerHTML = '<span class="sc-chip sc-chip-danger">FBZ 暂不可达</span><span>' + escapeHTML(cat.fbz_error || '无法连接 FBZ 排行榜接口') + '</span>';
            return;
        }
        const stats = computePopularChartStats();
        const syncedTime = formatBeijingTimeHHMM(cat.fetched_at);
        metaEl.textContent = stats.total + ' 个榜单 · 已开启 ' + stats.enabled + ' 个' + (syncedTime ? ' · 同步于 ' + syncedTime : '');
    }

    function setPopularFilter(filterKey) {
        const valid = new Set(['all', 'enabled', 'movie', 'tv', 'mixed']);
        state.popularFilter = valid.has(filterKey) ? filterKey : 'all';
        renderPopularFilterPills();
        renderPopularChartsGrid();
    }

    function setPopularSearch(query) {
        state.popularSearch = String(query || '').trim();
        renderPopularChartsGrid();
    }

    function getPopularParamDraft(chartKey, fallbackCfg) {
        const persisted = getPopularSourceState(chartKey, fallbackCfg);
        const draft = (state.popularParamDrafts && state.popularParamDrafts[chartKey]) || null;
        if (!draft) return persisted;
        return {
            enabled: persisted.enabled,
            min_rating: Number.isFinite(Number(draft.min_rating)) ? Math.max(0, Math.min(10, Number(draft.min_rating))) : persisted.min_rating,
            min_year: Number.isFinite(Number(draft.min_year)) ? Math.max(0, Math.min(2100, Math.floor(Number(draft.min_year)))) : persisted.min_year,
            max_items: clampPopularLimit(draft.max_items != null ? draft.max_items : persisted.max_items),
        };
    }

    function syncPopularDraftInput(chartKey, field, rawValue) {
        if (!chartKey) return;
        if (!state.popularParamDrafts || typeof state.popularParamDrafts !== 'object') {
            state.popularParamDrafts = {};
        }
        const cur = getPopularParamDraft(chartKey);
        if (field === 'min_rating') {
            const v = Number(rawValue);
            cur.min_rating = Number.isFinite(v) ? Math.max(0, Math.min(10, v)) : 0;
        } else if (field === 'min_year') {
            const v = Math.floor(Number(rawValue));
            cur.min_year = Number.isFinite(v) ? Math.max(0, Math.min(2100, v)) : 0;
        } else if (field === 'max_items') {
            cur.max_items = clampPopularLimit(rawValue);
        }
        state.popularParamDrafts[chartKey] = {
            min_rating: cur.min_rating,
            min_year: cur.min_year,
            max_items: cur.max_items,
        };
    }

    async function loadPopularTab(forceRefresh) {
        const reqSeq = ++state.popularLoadSeq;
        if (state.popularAbortCtrl && typeof state.popularAbortCtrl.abort === 'function') {
            try { state.popularAbortCtrl.abort(); } catch (_) {}
        }
        let signal;
        if (typeof global.AbortController === 'function') {
            state.popularAbortCtrl = new global.AbortController();
            signal = state.popularAbortCtrl.signal;
        } else {
            state.popularAbortCtrl = null;
        }

        state.popularLoading = true;
        renderPopularCatalogMeta();
        const grid = byId('sc-pop-sources-grid');
        if (grid && !state.popularCatalog) {
            grid.innerHTML = '<div class="sc-pop-empty-state"><div class="sc-pop-empty-icon"><i class="fa-solid fa-spinner fa-spin"></i></div><div class="sc-pop-empty-title">正在实时获取 FBZ 排行榜榜单...</div><div class="sc-pop-empty-desc">榜单目录动态来自您的 FBZ 服务器，请稍候</div></div>';
        }

        const chartsPath = forceRefresh ? '/popular/charts?refresh=1' : '/popular/charts';
        const fetchOpts = signal ? { signal } : {};
        try {
            const [chartsRes, runsRes] = await Promise.all([
                apiFetch(chartsPath, fetchOpts),
                apiFetch('/popular/runs?limit=20', fetchOpts),
            ]);
            if (reqSeq !== state.popularLoadSeq) return;
            const catalog = chartsRes.data || {};
            state.popularCatalog = catalog;
            state.popularCharts = Array.isArray(catalog.charts) ? catalog.charts : [];
            state.popularConfig = catalog.config || state.popularConfig || { sources: {} };
            if (!state.popularConfig.sources || typeof state.popularConfig.sources !== 'object') {
                state.popularConfig.sources = {};
            }
            state.popularRuns = Array.isArray(runsRes.data) ? runsRes.data : [];
            if (!state.popularRunsFilterExplicit) {
                const validCount = state.popularRuns.filter(isValidPopularRun).length;
                const emptyCount = state.popularRuns.length - validCount;
                state.popularRunsFilter = (validCount > 0 && emptyCount > 0) ? 'valid' : 'all';
            }
            state.popularLoading = false;
            renderPopularConfig();
            renderPopularRuns();
        } catch (err) {
            if (reqSeq !== state.popularLoadSeq) return;
            if (err && err.name === 'AbortError') return;
            state.popularLoading = false;
            state.popularCatalog = {
                fbz_configured: true,
                fbz_available: false,
                fbz_error: err ? err.message : '加载 FBZ 排行榜失败',
                charts: [],
                config: state.popularConfig || { sources: {} },
            };
            state.popularCharts = [];
            renderPopularConfig();
            notify('error', '加载榜单配置失败', err ? err.message : '');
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
        if (byId('sc-pop-chart-search') && byId('sc-pop-chart-search').value !== state.popularSearch) {
            byId('sc-pop-chart-search').value = state.popularSearch;
        }
        renderPopularCatalogMeta();
        renderPopularFilterPills();
        renderPopularChartsGrid();
    }

    function renderPopularChartsGrid() {
        const grid = byId('sc-pop-sources-grid');
        if (!grid) return;

        const cat = state.popularCatalog;
        if (!cat) {
            if (state.popularLoading) {
                grid.innerHTML = '<div class="sc-pop-empty-state"><div class="sc-pop-empty-icon"><i class="fa-solid fa-spinner fa-spin"></i></div><div class="sc-pop-empty-title">正在获取 FBZ 排行榜榜单...</div></div>';
            } else {
                grid.innerHTML = '<div class="sc-pop-empty-state"><div class="sc-pop-empty-icon"><i class="fa-solid fa-ranking-star"></i></div><div class="sc-pop-empty-title">尚未获取 FBZ 排行榜目录</div><div class="sc-pop-empty-actions"><button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-pop-retry-charts><i class="fa-solid fa-arrows-rotate"></i><span>重新获取</span></button></div></div>';
            }
            return;
        }

        if (!cat.fbz_configured || !cat.fbz_available) {
            const title = !cat.fbz_configured ? '尚未配置 FBZ 媒体服' : '暂时无法获取 FBZ 排行榜';
            const desc = cat.fbz_error || (!cat.fbz_configured
                ? '榜单自动订阅已切换为实时读取 FBZ 排行榜（不再使用硬编码默认榜单），请先在系统设置中配置 FBZ / Emby 地址与 API Key。'
                : '请检查 FBZ 服务是否在线并已升级至支持 /api/rankings 的版本，随后点击重新获取。');
            grid.innerHTML = '<div class="sc-pop-empty-state">'
                + '<div class="sc-pop-empty-icon"><i class="fa-solid fa-triangle-exclamation"></i></div>'
                + '<div class="sc-pop-empty-title">' + escapeHTML(title) + '</div>'
                + '<div class="sc-pop-empty-desc">' + escapeHTML(desc) + '</div>'
                + '<div class="sc-pop-empty-actions">'
                + '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-pop-retry-charts><i class="fa-solid fa-arrows-rotate"></i><span>重新获取</span></button>'
                + '</div></div>';
            return;
        }

        const charts = Array.isArray(state.popularCharts) ? state.popularCharts : [];
        if (charts.length === 0) {
            grid.innerHTML = '<div class="sc-pop-empty-state">'
                + '<div class="sc-pop-empty-icon"><i class="fa-solid fa-inbox"></i></div>'
                + '<div class="sc-pop-empty-title">FBZ 暂无可用外部排行榜</div>'
                + '<div class="sc-pop-empty-desc">请在 FBZ 中启用排行榜插件，或点击下方「同步 FBZ 榜单」触发上游同步。</div>'
                + '<div class="sc-pop-empty-actions">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-pop-sync-charts><i class="fa-solid fa-cloud-arrow-down"></i><span>同步 FBZ 榜单</span></button>'
                + '<button type="button" class="ra-head-btn ra-btn-sm" data-sc-pop-retry-charts><i class="fa-solid fa-arrows-rotate"></i><span>重新获取</span></button>'
                + '</div></div>';
            return;
        }

        const kw = String(state.popularSearch || '').trim().toLowerCase();
        const filtered = charts.filter(ch => {
            const st = getPopularSourceState(ch.chart_key, ch.config);
            const normKind = normalizePopularKind(ch.kind);
            if (state.popularFilter === 'enabled' && !st.enabled) return false;
            if (state.popularFilter === 'movie' && normKind !== 'movie') return false;
            if (state.popularFilter === 'tv' && normKind !== 'tv') return false;
            if (state.popularFilter === 'mixed' && normKind !== 'mixed') return false;
            if (kw) {
                const hay = [ch.name, ch.chart_key, ch.source_plugin, ch.description].join(' ').toLowerCase();
                if (!hay.includes(kw)) return false;
            }
            return true;
        });

        if (filtered.length === 0) {
            const stats = computePopularChartStats();
            if (state.popularFilter === 'enabled' && !state.popularSearch && stats.enabled === 0) {
                grid.innerHTML = '<div class="sc-pop-empty-state">'
                    + '<div class="sc-pop-empty-icon"><i class="fa-solid fa-fire"></i></div>'
                    + '<div class="sc-pop-empty-title">暂未开启自动订阅榜单</div>'
                    + '<div class="sc-pop-empty-desc">已同步 ' + escapeHTML(charts.length) + ' 个 FBZ 榜单，点击下方按钮浏览并开启需要自动追更的榜单</div>'
                    + '<div class="sc-pop-empty-actions">'
                    + '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-pop-filter="all"><span>浏览全部榜单 (' + escapeHTML(charts.length) + ')</span></button>'
                    + '</div></div>';
                return;
            }
            grid.innerHTML = '<div class="sc-pop-empty-state">'
                + '<div class="sc-pop-empty-icon"><i class="fa-solid fa-filter-circle-xmark"></i></div>'
                + '<div class="sc-pop-empty-title">当前筛选条件下没有匹配的 FBZ 榜单</div>'
                + '<div class="sc-pop-empty-desc">已隐藏其余 ' + escapeHTML(charts.length) + ' 个榜单，可切换分类或清空关键字查看全部。</div>'
                + '<div class="sc-pop-empty-actions">'
                + '<button type="button" class="ra-head-btn ra-btn-sm" data-sc-pop-clear-filter><span>清除筛选</span></button>'
                + '</div></div>';
            return;
        }

        grid.innerHTML = filtered.map(ch => {
            const key = ch.chart_key;
            const sc = getPopularSourceState(key, ch.config);
            const kindMeta = popularKindMeta(ch.kind);
            const toggling = state.popularTogglingKeys.has(key);
            const isExpanded = state.popularExpandedKeys.has(key);
            const draft = isExpanded ? getPopularParamDraft(key, ch.config) : sc;
            const desc = String(ch.description || '').trim();
            const thresholdSummary = formatPopularThresholdSummary(sc);
            const subHTML = (desc || thresholdSummary)
                ? ('<div class="sc-source-card-sub">'
                    + (desc ? '<span class="sc-source-card-desc" title="' + escapeHTML(desc) + '">' + escapeHTML(desc) + '</span>' : '<span class="sc-source-card-desc"></span>')
                    + (thresholdSummary ? '<span class="sc-source-param-badge" title="自定义过滤参数：' + escapeHTML(thresholdSummary) + '">' + escapeHTML(thresholdSummary) + '</span>' : '')
                    + '</div>')
                : '';
            const drawerHTML = isExpanded
                ? ('<div class="sc-source-params-drawer" data-sc-pop-drawer="' + escapeHTML(key) + '">'
                    + '<div class="sc-source-metrics">'
                    + '<div class="sc-source-metric-cell"><label class="sc-source-metric-label">最低评分</label><input type="number" step="0.1" min="0" max="10" data-sc-src-field="min_rating" data-sc-chart-key="' + escapeHTML(key) + '" class="sc-input sc-input--sm sc-source-metric-input" placeholder="不限" value="' + escapeHTML(draft.min_rating || 0) + '"></div>'
                    + '<div class="sc-source-metric-cell"><label class="sc-source-metric-label">最早年份</label><input type="number" min="0" max="2100" data-sc-src-field="min_year" data-sc-chart-key="' + escapeHTML(key) + '" class="sc-input sc-input--sm sc-source-metric-input" placeholder="不限" value="' + escapeHTML(draft.min_year || 0) + '"></div>'
                    + '<div class="sc-source-metric-cell"><label class="sc-source-metric-label">抓取上限</label><input type="number" min="1" max="100" data-sc-src-field="max_items" data-sc-chart-key="' + escapeHTML(key) + '" class="sc-input sc-input--sm sc-source-metric-input" value="' + escapeHTML(draft.max_items || POPULAR_DEFAULT_FETCH_LIMIT) + '"></div>'
                    + '</div>'
                    + '<div class="sc-source-params-actions">'
                    + '<button type="button" class="ra-act-btn ra-act-btn--slate sc-source-params-btn" data-sc-pop-params-close="' + escapeHTML(key) + '">收起</button>'
                    + '<button type="button" class="ra-act-btn ra-act-btn--violet sc-source-params-btn" data-sc-pop-params-save="' + escapeHTML(key) + '"' + (toggling ? ' disabled' : '') + '>保存参数</button>'
                    + '</div>'
                    + '</div>')
                : '';
            return '<div class="sc-source-card' + (isExpanded ? ' is-expanded' : '') + '" data-sc-source-card="' + escapeHTML(key) + '">'
                + '<div class="sc-source-card-head">'
                + '<span class="sc-source-card-title-wrap">'
                + '<span class="' + kindMeta.cls + '">' + escapeHTML(kindMeta.label) + '</span>'
                + '<span class="sc-source-card-name" title="' + escapeHTML(ch.name || key) + '">' + escapeHTML(ch.name || key) + '</span>'
                + '<span class="sc-source-count-badge">' + escapeHTML(Number(ch.item_count || 0)) + ' 条</span>'
                + '</span>'
                + '<span class="sc-source-card-head-actions">'
                + '<button type="button" class="sc-source-gear-btn' + (isExpanded ? ' is-open' : '') + (thresholdSummary ? ' has-custom' : '') + '" data-sc-pop-gear="' + escapeHTML(key) + '" aria-expanded="' + (isExpanded ? 'true' : 'false') + '" aria-label="设置 ' + escapeHTML(ch.name || key) + ' 过滤参数" title="过滤参数"><i class="fa-solid fa-gear" aria-hidden="true"></i></button>'
                + '<input type="checkbox" data-sc-src-field="enabled" data-sc-chart-key="' + escapeHTML(key) + '"'
                + (sc.enabled ? ' checked' : '') + (toggling ? ' disabled' : '')
                + ' aria-label="开启或关闭 ' + escapeHTML(ch.name || key) + ' 自动订阅">'
                + '</span>'
                + '</div>'
                + subHTML
                + drawerHTML
                + '</div>';
        }).join('');
    }

    function closePopularChartParams(chartKey) {
        const key = String(chartKey || '').trim();
        if (!key) return;
        state.popularExpandedKeys.delete(key);
        if (state.popularParamDrafts) delete state.popularParamDrafts[key];
        renderPopularChartsGrid();
    }

    function togglePopularChartParams(chartKey) {
        const key = String(chartKey || '').trim();
        if (!key) return;
        if (state.popularExpandedKeys.has(key)) {
            closePopularChartParams(key);
            return;
        }
        state.popularExpandedKeys.add(key);
        renderPopularChartsGrid();
    }

    function syncChartParamsSaveBtnDOM(chartKey, fallbackBtn, disabled) {
        const seen = new Set();
        if (fallbackBtn) {
            seen.add(fallbackBtn);
            fallbackBtn.disabled = !!disabled;
        }
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const nodes = global.document.querySelectorAll('[data-sc-pop-params-save]');
            if (nodes && typeof nodes.forEach === 'function') {
                nodes.forEach(btn => {
                    if (!btn || seen.has(btn) || typeof btn.getAttribute !== 'function') return;
                    if (btn.getAttribute('data-sc-pop-params-save') !== chartKey) return;
                    seen.add(btn);
                    btn.disabled = !!disabled;
                });
            }
        }
    }

    async function savePopularChartParams(chartKey, triggerEl) {
        const key = String(chartKey || '').trim();
        if (!key) return;
        if (state.popularTogglingKeys.has(key)) return;

        const mutSeq = ++state.popularMutationSeq;
        const cfgWriteSeq = state.popularConfigWriteSeq;
        const cardEl = triggerEl && typeof triggerEl.closest === 'function' ? triggerEl.closest('[data-sc-source-card]') : null;
        const cur = getPopularSourceState(key);
        const thresholds = readCardThresholds(key, cardEl);

        state.popularTogglingKeys.add(key);
        syncChartToggleCheckboxDOM(key, null, undefined, true);
        syncChartParamsSaveBtnDOM(key, triggerEl, true);
        let shouldRerender = false;
        try {
            const res = await apiFetch('/popular/charts/toggle', {
                method: 'POST',
                body: {
                    chart_key: key,
                    enabled: !!cur.enabled,
                    min_rating: thresholds.min_rating,
                    min_year: thresholds.min_year,
                    max_items: thresholds.max_items,
                    auto_enable_scheduler: false,
                },
            });
            const data = res.data || {};
            const latestChart = (state.popularCharts || []).find(c => c && c.chart_key === key) || null;
            const chartName = (latestChart && latestChart.name) ? latestChart.name : key;

            if (cfgWriteSeq === state.popularConfigWriteSeq) {
                if (!state.popularConfig || typeof state.popularConfig !== 'object') {
                    state.popularConfig = { sources: {} };
                }
                if (!state.popularConfig.sources || typeof state.popularConfig.sources !== 'object') {
                    state.popularConfig.sources = {};
                }
                const nextSource = (data.source && typeof data.source === 'object')
                    ? Object.assign({}, data.source)
                    : Object.assign({ enabled: !!cur.enabled }, thresholds);
                state.popularConfig.sources[key] = nextSource;
                if (latestChart) {
                    latestChart.config = Object.assign({}, nextSource);
                }
                if (data.config && typeof data.config === 'object' && mutSeq === state.popularMutationSeq) {
                    const topFields = Object.assign({}, data.config);
                    delete topFields.sources;
                    Object.assign(state.popularConfig, topFields);
                }
                if (mutSeq === state.popularMutationSeq && byId('sc-pop-enabled')) {
                    byId('sc-pop-enabled').checked = !!(state.popularConfig && state.popularConfig.enabled);
                }
                if (state.popularParamDrafts) delete state.popularParamDrafts[key];
                state.popularExpandedKeys.delete(key);
                shouldRerender = true;
            }
            notify('success', '过滤参数已保存', chartName);
        } catch (err) {
            notify('error', '保存过滤参数失败', err ? err.message : '');
        } finally {
            state.popularTogglingKeys.delete(key);
            if (shouldRerender) {
                renderPopularCatalogMeta();
                renderPopularFilterPills();
                renderPopularChartsGrid();
            }
            const latestChart = (state.popularCharts || []).find(c => c && c.chart_key === key) || null;
            const finalEnabled = getPopularSourceState(key, latestChart && latestChart.config).enabled;
            syncChartToggleCheckboxDOM(key, null, finalEnabled, false);
            syncChartParamsSaveBtnDOM(key, triggerEl, false);
        }
    }

    function readCardThresholds(chartKey, cardEl) {
        const fallback = getPopularParamDraft(chartKey);
        if (!cardEl || typeof cardEl.querySelector !== 'function') {
            return {
                min_rating: fallback.min_rating,
                min_year: fallback.min_year,
                max_items: fallback.max_items,
            };
        }
        const rEl = cardEl.querySelector('[data-sc-src-field="min_rating"]');
        const yEl = cardEl.querySelector('[data-sc-src-field="min_year"]');
        const mEl = cardEl.querySelector('[data-sc-src-field="max_items"]');
        return {
            min_rating: rEl ? Math.max(0, Math.min(10, Number(rEl.value || 0) || 0)) : fallback.min_rating,
            min_year: yEl ? Math.max(0, Math.min(2100, Math.floor(Number(yEl.value || 0) || 0))) : fallback.min_year,
            max_items: mEl ? clampPopularLimit(mEl.value) : fallback.max_items,
        };
    }

    function syncChartToggleCheckboxDOM(chartKey, fallbackInputEl, enabled, disabled) {
        const seen = new Set();
        if (fallbackInputEl) {
            seen.add(fallbackInputEl);
            if (typeof enabled === 'boolean') fallbackInputEl.checked = enabled;
            if (typeof disabled === 'boolean') fallbackInputEl.disabled = disabled;
        }
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const nodes = global.document.querySelectorAll('[data-sc-source-card] input[data-sc-src-field="enabled"]');
            if (nodes && typeof nodes.forEach === 'function') {
                nodes.forEach(el => {
                    if (!el || seen.has(el) || typeof el.getAttribute !== 'function') return;
                    if (el.getAttribute('data-sc-chart-key') !== chartKey) return;
                    seen.add(el);
                    if (typeof enabled === 'boolean') el.checked = enabled;
                    if (typeof disabled === 'boolean') el.disabled = disabled;
                });
            }
        }
    }

    async function togglePopularChart(chartKey, nextEnabled, inputEl) {
        const key = String(chartKey || '').trim();
        if (!key) return;
        if (state.popularTogglingKeys.has(key)) {
            if (inputEl) inputEl.checked = !nextEnabled;
            return;
        }
        const mutSeq = ++state.popularMutationSeq;
        const cfgWriteSeq = state.popularConfigWriteSeq;
        const persisted = getPopularSourceState(key);

        state.popularTogglingKeys.add(key);
        syncChartToggleCheckboxDOM(key, inputEl, undefined, true);
        syncChartParamsSaveBtnDOM(key, null, true);
        try {
            const res = await apiFetch('/popular/charts/toggle', {
                method: 'POST',
                body: {
                    chart_key: key,
                    enabled: !!nextEnabled,
                    min_rating: persisted.min_rating,
                    min_year: persisted.min_year,
                    max_items: persisted.max_items,
                    auto_enable_scheduler: !!nextEnabled,
                },
            });
            const data = res.data || {};
            const latestChart = (state.popularCharts || []).find(c => c && c.chart_key === key) || null;
            const chartName = (latestChart && latestChart.name) ? latestChart.name : key;

            if (cfgWriteSeq === state.popularConfigWriteSeq) {
                if (!state.popularConfig || typeof state.popularConfig !== 'object') {
                    state.popularConfig = { sources: {} };
                }
                if (!state.popularConfig.sources || typeof state.popularConfig.sources !== 'object') {
                    state.popularConfig.sources = {};
                }
                const nextSource = (data.source && typeof data.source === 'object')
                    ? Object.assign({}, data.source)
                    : Object.assign({ enabled: !!nextEnabled }, {
                        min_rating: persisted.min_rating,
                        min_year: persisted.min_year,
                        max_items: persisted.max_items,
                    });
                state.popularConfig.sources[key] = nextSource;
                if (data.config && typeof data.config === 'object' && mutSeq === state.popularMutationSeq) {
                    const topFields = Object.assign({}, data.config);
                    delete topFields.sources;
                    Object.assign(state.popularConfig, topFields);
                }
                if (latestChart) {
                    latestChart.config = Object.assign({}, nextSource);
                }
                if (mutSeq === state.popularMutationSeq && byId('sc-pop-enabled')) {
                    byId('sc-pop-enabled').checked = !!(state.popularConfig && state.popularConfig.enabled);
                }
            }
            renderPopularCatalogMeta();
            renderPopularFilterPills();
            if (state.popularFilter === 'enabled') {
                renderPopularChartsGrid();
            }
            if (nextEnabled) {
                if (data.auto_enabled_scheduler) {
                    notify('success', '已开启自动订阅', '已开启「' + chartName + '」，并已自动启用定时订阅');
                } else {
                    notify('success', '已开启榜单', '已开启「' + chartName + '」自动订阅');
                }
            } else {
                notify('info', '已关闭榜单', '已关闭「' + chartName + '」自动订阅');
            }
        } catch (err) {
            const latestChart = (state.popularCharts || []).find(c => c && c.chart_key === key) || null;
            const rollbackEnabled = getPopularSourceState(key, latestChart && latestChart.config).enabled;
            syncChartToggleCheckboxDOM(key, inputEl, rollbackEnabled, false);
            notify('error', '切换榜单开关失败', err ? err.message : '');
        } finally {
            state.popularTogglingKeys.delete(key);
            const latestChart = (state.popularCharts || []).find(c => c && c.chart_key === key) || null;
            const finalEnabled = getPopularSourceState(key, latestChart && latestChart.config).enabled;
            syncChartToggleCheckboxDOM(key, inputEl, finalEnabled, false);
            syncChartParamsSaveBtnDOM(key, null, false);
        }
    }

    function syncChartsConfigFromPopularConfig() {
        const sources = (state.popularConfig && state.popularConfig.sources) || {};
        (state.popularCharts || []).forEach(ch => {
            if (ch && ch.chart_key && sources[ch.chart_key]) {
                ch.config = Object.assign({}, sources[ch.chart_key]);
            }
        });
    }

    async function togglePopularGlobalEnabled(nextEnabled, inputEl) {
        if (state.popularGlobalSaving) {
            if (inputEl) inputEl.checked = !nextEnabled;
            return;
        }
        const mutSeq = ++state.popularMutationSeq;
        state.popularConfigWriteSeq++;
        state.popularGlobalSaving = true;
        if (inputEl) inputEl.disabled = true;
        try {
            const payload = collectPopularConfig();
            payload.enabled = !!nextEnabled;
            const res = await apiFetch('/popular/config', { method: 'PUT', body: payload });
            const nextCfg = res.data || payload;
            if (mutSeq === state.popularMutationSeq) {
                state.popularConfig = nextCfg;
                syncChartsConfigFromPopularConfig();
                if (byId('sc-pop-enabled')) byId('sc-pop-enabled').checked = !!state.popularConfig.enabled;
            }
            if (nextCfg.enabled) {
                notify('success', '定时订阅已启用', '将按计划自动抓取已开启的 FBZ 榜单');
            } else {
                notify('info', '定时订阅已暂停', '已暂停定时调度，已开启的榜单清单已保留');
            }
        } catch (err) {
            if (inputEl) inputEl.checked = !nextEnabled;
            notify('error', '更新定时开关失败', err ? err.message : '');
        } finally {
            state.popularGlobalSaving = false;
            if (inputEl) inputEl.disabled = false;
        }
    }

    async function syncFBZPopularCharts() {
        if (state.popularSyncing) return;
        state.popularSyncing = true;
        const btn = byId('sc-btn-popular-sync-charts');
        if (btn) btn.disabled = true;
        try {
            const res = await apiFetch('/popular/charts/sync', { method: 'POST', body: {} });
            const data = res.data || {};
            if (data.catalog) {
                ++state.popularLoadSeq;
                if (state.popularAbortCtrl && typeof state.popularAbortCtrl.abort === 'function') {
                    try { state.popularAbortCtrl.abort(); } catch (_) {}
                }
                state.popularAbortCtrl = null;
                state.popularLoading = false;
                state.popularCatalog = data.catalog;
                state.popularCharts = Array.isArray(data.catalog.charts) ? data.catalog.charts : [];
                if (data.catalog.config) state.popularConfig = data.catalog.config;
                renderPopularConfig();
            } else {
                await loadPopularTab(true);
            }
            const sync = data.sync || {};
            notify('success', 'FBZ 榜单同步完成', '更新 ' + (sync.charts_updated || 0) + ' 个榜单 · 写入 ' + (sync.entries_written || 0) + ' 条记录');
        } catch (err) {
            notify('error', '同步 FBZ 榜单失败', err ? err.message : '');
        } finally {
            state.popularSyncing = false;
            if (btn) btn.disabled = false;
        }
    }

    function collectPopularConfig() {
        const sources = {};
        (state.popularCharts || []).forEach(ch => {
            if (ch && ch.chart_key) {
                sources[ch.chart_key] = getPopularSourceState(ch.chart_key, ch.config);
            }
        });
        const existing = (state.popularConfig && state.popularConfig.sources) ? state.popularConfig.sources : {};
        Object.keys(existing).forEach(k => {
            sources[k] = getPopularSourceState(k, existing[k]);
        });
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-source-card]').forEach(card => {
                const key = card.getAttribute('data-sc-source-card');
                if (!key) return;
                const fallback = sources[key] || getPopularSourceState(key);
                const enabledEl = card.querySelector('[data-sc-src-field="enabled"]');
                sources[key] = {
                    enabled: enabledEl ? !!enabledEl.checked : fallback.enabled,
                    min_rating: fallback.min_rating,
                    min_year: fallback.min_year,
                    max_items: fallback.max_items,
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
        const mutSeq = ++state.popularMutationSeq;
        state.popularConfigWriteSeq++;
        try {
            const res = await apiFetch('/popular/config', { method: 'PUT', body: collectPopularConfig() });
            if (mutSeq === state.popularMutationSeq && res.data) {
                state.popularConfig = res.data;
                syncChartsConfigFromPopularConfig();
            }
            renderPopularCatalogMeta();
            renderPopularFilterPills();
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
            await loadPopularTab(false);
            await loadContents();
            if (run.id) await openPopularRunDetail(run.id);
        } catch (err) {
            notify('error', '执行失败', err.message);
        }
    }

    function isValidPopularRun(run) {
        if (!run) return false;
        return (Number(run.fetched_count) || 0) > 0
            || (Number(run.added_count) || 0) > 0
            || (Number(run.would_add_count) || 0) > 0
            || Boolean(String(run.error_message || '').trim())
            || run.status === 'failed'
            || run.status === 'partial'
            || run.status === 'running';
    }

    function setPopularRunsFilter(mode) {
        state.popularRunsFilter = mode === 'valid' ? 'valid' : 'all';
        state.popularRunsFilterExplicit = true;
        renderPopularRuns();
    }

    function popularRunStatusMeta(run) {
        const status = String((run && run.status) || '').trim().toLowerCase();
        const fetched = Number((run && run.fetched_count) || 0);
        const added = Number((run && run.added_count) || 0);
        const hasErr = Boolean(String((run && run.error_message) || '').trim());
        if (status === 'completed') {
            if (fetched === 0 && !hasErr) return { cls: 'sc-chip-neutral', label: '无抓取' };
            if (added > 0) return { cls: 'sc-chip-success', label: '已入库' };
            return { cls: 'sc-chip-success', label: '已完成' };
        }
        if (status === 'partial') return { cls: 'sc-chip-warning', label: '部分失败' };
        if (status === 'failed') return { cls: 'sc-chip-danger', label: '失败' };
        if (status === 'running') return { cls: 'sc-chip-primary', label: '运行中' };
        return { cls: 'sc-chip-neutral', label: status || '未知' };
    }

    function formatPopularDecisionLabel(decision) {
        switch (String(decision || '').trim().toLowerCase()) {
            case 'added':
                return '已新增';
            case 'would_add':
                return '预演新增';
            case 'skipped_library':
            case 'skipped_in_library':
                return '库中已有';
            case 'skipped_existing':
                return '已在订阅';
            case 'filtered':
                return '规则过滤';
            case 'failed':
                return '失败';
            default:
                return String(decision || '未知');
        }
    }

    function renderPopularRuns() {
        const tbody = byId('sc-pop-runs-tbody');
        const foldBar = byId('sc-pop-runs-fold-bar');
        const allRuns = Array.isArray(state.popularRuns) ? state.popularRuns : [];
        const validRuns = allRuns.filter(isValidPopularRun);
        const emptyCount = allRuns.length - validRuns.length;

        let activeFilter = state.popularRunsFilter === 'valid' ? 'valid' : 'all';
        if (!state.popularRunsFilterExplicit) {
            activeFilter = (validRuns.length > 0 && emptyCount > 0) ? 'valid' : 'all';
            state.popularRunsFilter = activeFilter;
        }

        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('#sc-pop-runs-filter [data-sc-pop-runs-filter]').forEach(btn => {
                btn.classList.toggle('is-active', btn.getAttribute('data-sc-pop-runs-filter') === activeFilter);
            });
        }

        const displayRuns = activeFilter === 'valid' ? validRuns : allRuns;
        const foldedCount = activeFilter === 'valid' ? emptyCount : 0;

        if (foldBar) {
            if (foldedCount > 0) {
                foldBar.classList.remove('hidden');
                foldBar.innerHTML = '<span>已折叠 ' + escapeHTML(foldedCount) + ' 条无抓取记录</span>'
                    + '<button type="button" class="sc-pop-runs-fold-btn" data-sc-pop-runs-filter="all">查看全部</button>';
            } else {
                foldBar.classList.add('hidden');
                foldBar.innerHTML = '';
            }
        }

        if (!tbody) return;
        if (allRuns.length === 0) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-8 sc-muted">暂无运行记录</td></tr>';
            return;
        }
        if (displayRuns.length === 0) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-8 sc-muted">暂无有效运行记录，可点击下方「查看全部」浏览历史空跑记录</td></tr>';
            return;
        }
        tbody.innerHTML = displayRuns.map(run => {
            const stMeta = popularRunStatusMeta(run);
            const bjTime = formatBeijingDateTime(run.started_at);
            const dur = formatRunDuration(run.started_at, run.finished_at);
            const dryBadge = run.dry_run ? '<span class="sc-chip sc-chip-neutral sc-pop-run-dry-badge">演练</span>' : '';
            const isValid = isValidPopularRun(run);
            let statsHTML = '';
            if (!isValid) {
                statsHTML = '<span class="sc-pop-run-empty-note">未开启榜单，本轮无抓取</span>';
            } else {
                const added = Number(run.added_count || 0);
                const wouldAdd = Number(run.would_add_count || 0);
                const pills = [
                    '<span class="sc-pop-stat-pill">抓取 ' + escapeHTML(Number(run.fetched_count || 0)) + '</span>',
                    '<span class="sc-pop-stat-pill' + (added > 0 ? ' is-added' : '') + '">新增 ' + escapeHTML(added) + '</span>',
                ];
                if (run.dry_run || wouldAdd > 0) {
                    pills.push('<span class="sc-pop-stat-pill">预演 ' + escapeHTML(wouldAdd) + '</span>');
                }
                pills.push('<span class="sc-pop-stat-pill">库已有 ' + escapeHTML(Number(run.skipped_library_count || 0)) + '</span>');
                pills.push('<span class="sc-pop-stat-pill">已订 ' + escapeHTML(Number(run.skipped_existing_count || 0)) + '</span>');
                pills.push('<span class="sc-pop-stat-pill">过滤 ' + escapeHTML(Number(run.filtered_count || 0)) + '</span>');
                statsHTML = '<div class="sc-pop-run-stats">' + pills.join('') + '</div>';
            }
            return '<tr>'
                + '<td><div class="sc-pop-run-id-row"><span class="font-bold">#' + escapeHTML(run.id) + '</span>' + dryBadge + '</div>'
                + '<div class="sc-pop-run-time-row"><span class="font-mono">' + escapeHTML(bjTime || '-') + '</span>'
                + (dur ? '<span class="sc-pop-run-duration">耗时 ' + escapeHTML(dur) + '</span>' : '') + '</div></td>'
                + '<td><span class="sc-chip ' + stMeta.cls + '">' + escapeHTML(stMeta.label) + '</span></td>'
                + '<td>' + statsHTML + '</td>'
                + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pop-run-id="' + escapeHTML(run.id) + '">查看明细</button></td>'
                + '</tr>';
        }).join('');
    }

    async function openPopularRunDetail(runID) {
        try {
            const res = await apiFetch('/popular/runs/' + runID);
            const run = res.data || {};
            const nameMap = popularChartNameMap();
            const bjTime = formatBeijingDateTime(run.started_at);
            const dur = formatRunDuration(run.started_at, run.finished_at);
            const stMeta = popularRunStatusMeta(run);
            if (byId('sc-pop-run-modal-title')) byId('sc-pop-run-modal-title').textContent = '运行 #' + run.id + ' 判定明细';
            if (byId('sc-pop-run-modal-meta')) {
                byId('sc-pop-run-modal-meta').innerHTML = ''
                    + (bjTime ? '<span class="sc-chip sc-chip-neutral font-mono">' + escapeHTML(bjTime) + ' (北京时间)</span>' : '')
                    + (dur ? '<span class="sc-chip sc-chip-neutral">耗时 ' + escapeHTML(dur) + '</span>' : '')
                    + '<span class="sc-chip ' + stMeta.cls + '">' + escapeHTML(stMeta.label) + '</span>'
                    + (run.dry_run ? '<span class="sc-chip sc-chip-neutral">演练</span>' : '')
                    + '<span class="sc-chip sc-chip-primary">抓取 ' + escapeHTML(Number(run.fetched_count || 0)) + '</span>'
                    + '<span class="sc-chip sc-chip-success">新增 ' + escapeHTML(Number(run.added_count || 0)) + '</span>'
                    + ((run.dry_run || Number(run.would_add_count || 0) > 0) ? '<span class="sc-chip sc-chip-neutral">预演 ' + escapeHTML(Number(run.would_add_count || 0)) + '</span>' : '')
                    + '<span class="sc-chip sc-chip-neutral">过滤 ' + escapeHTML(Number(run.filtered_count || 0)) + '</span>'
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
                        const srcLabel = nameMap[it.source] || it.source;
                        const decLabel = formatPopularDecisionLabel(it.decision);
                        return '<tr>'
                            + '<td class="text-[11px]" title="' + escapeHTML(it.source) + '">' + escapeHTML(srcLabel) + '</td>'
                            + '<td><div class="font-bold">' + escapeHTML(it.title) + '</div><div class="text-[11px] sc-muted">' + escapeHTML(it.year || '-') + ' · ★' + escapeHTML(it.rating || '-') + '</div></td>'
                            + '<td><span class="sc-chip ' + decCls + '">' + escapeHTML(decLabel) + '</span></td>'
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
            const syncPopover = byId('sc-pt-mp-sync-popover');
            if (syncPopover && !syncPopover.classList.contains('hidden')) {
                const insideSyncWrap = ev.target && ev.target.closest ? ev.target.closest('.pt-mp-sync-wrap') : null;
                if (!insideSyncWrap) {
                    closePTMPSyncPopover();
                }
            }

            if (ev.target && ev.target.classList && (ev.target.classList.contains('sc-modal-root') || ev.target.classList.contains('sc-drawer-root')) && ev.target.id) {
                closeModal(ev.target.id);
                return;
            }

            const tabBtn = ev.target.closest ? ev.target.closest('[data-sc-tab]') : null;
            if (tabBtn) { switchTab(tabBtn.getAttribute('data-sc-tab')); return; }

            const histViewBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-hist-view]') : null;
            if (histViewBtn) {
                setPTHistoryView(histViewBtn.getAttribute('data-sc-pt-hist-view') || 'dispatch');
                return;
            }

            const u115RetryBtn = ev.target.closest ? ev.target.closest('[data-sc-u115-retry]') : null;
            if (u115RetryBtn) {
                const jobId = Number(u115RetryBtn.getAttribute('data-sc-u115-retry') || 0);
                if (jobId > 0) retryUpload115Job(jobId, u115RetryBtn);
                return;
            }

            const u115CancelBtn = ev.target.closest ? ev.target.closest('[data-sc-u115-cancel]') : null;
            if (u115CancelBtn) {
                const jobId = Number(u115CancelBtn.getAttribute('data-sc-u115-cancel') || 0);
                if (jobId > 0) cancelUpload115Job(jobId, u115CancelBtn);
                return;
            }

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

            const washSourceBtn = ev.target.closest ? ev.target.closest('[data-sc-wash-source]') : null;
            if (washSourceBtn) {
                selectWashSource(washSourceBtn.getAttribute('data-sc-wash-source') || 'cloud_first');
                return;
            }

            const rowAction = ev.target.closest ? ev.target.closest('[data-sc-action]') : null;
            if (rowAction) {
                const action = rowAction.getAttribute('data-sc-action');
                const id = Number(rowAction.getAttribute('data-sc-id'));
                const item = state.contents.find(c => c.id === id);
                if (action === 'wash-now') runWashForSubscription(id, rowAction);
                if (action === 'mark-completed') markSubscriptionCompleted(id, rowAction);
                if (action === 'edit' && item) openContentModal(item);
                if (action === 'search') openSearchDrawer(id, false, '');
                if (action === 'delete') deleteContentSubscription(item || id, false);
                return;
            }

            if (!ev.target.closest || !ev.target.closest('.sc-poster-check-wrap, .sc-poster-wash-actions, [data-sc-select-id], [data-sc-action]')) {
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

            const popRunsFilterBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-runs-filter]') : null;
            if (popRunsFilterBtn) {
                setPopularRunsFilter(popRunsFilterBtn.getAttribute('data-sc-pop-runs-filter') || 'all');
                return;
            }

            const popFilterBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-filter]') : null;
            if (popFilterBtn) {
                setPopularFilter(popFilterBtn.getAttribute('data-sc-pop-filter') || 'all');
                return;
            }

            const popRetryBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-retry-charts]') : null;
            if (popRetryBtn) {
                loadPopularTab(true);
                return;
            }

            const popSyncBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-sync-charts]') : null;
            if (popSyncBtn) {
                syncFBZPopularCharts();
                return;
            }

            const popClearFilterBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-clear-filter]') : null;
            if (popClearFilterBtn) {
                state.popularFilter = 'all';
                state.popularSearch = '';
                if (byId('sc-pop-chart-search')) byId('sc-pop-chart-search').value = '';
                renderPopularFilterPills();
                renderPopularChartsGrid();
                return;
            }

            const popGearBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-gear]') : null;
            if (popGearBtn) {
                togglePopularChartParams(popGearBtn.getAttribute('data-sc-pop-gear') || '');
                return;
            }

            const popParamsCloseBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-params-close]') : null;
            if (popParamsCloseBtn) {
                const key = popParamsCloseBtn.getAttribute('data-sc-pop-params-close') || '';
                if (key) closePopularChartParams(key);
                return;
            }

            const popParamsSaveBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-params-save]') : null;
            if (popParamsSaveBtn) {
                const key = popParamsSaveBtn.getAttribute('data-sc-pop-params-save') || '';
                if (key) savePopularChartParams(key, popParamsSaveBtn);
                return;
            }

            const ptSiteFilterBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-site-filter]') : null;
            if (ptSiteFilterBtn) {
                setPTSitesFilter(ptSiteFilterBtn.getAttribute('data-sc-pt-site-filter') || 'all');
                return;
            }

            const ptProxyBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-proxy-toggle]') : null;
            if (ptProxyBtn) {
                if (typeof ev.stopPropagation === 'function') ev.stopPropagation();
                if (typeof ev.preventDefault === 'function') ev.preventDefault();
                const id = Number(ptProxyBtn.getAttribute('data-sc-pt-proxy-toggle'));
                const site = state.ptSites.find(s => s.id === id);
                if (site) togglePTSiteProxy(site, ptProxyBtn);
                return;
            }

            const ptSiteLink = ev.target.closest ? ev.target.closest('[data-sc-pt-site-link]') : null;
            if (ptSiteLink) {
                if (typeof ev.stopPropagation === 'function') ev.stopPropagation();
                return;
            }

            const ptCardEl = ev.target.closest ? ev.target.closest('[data-sc-pt-card-id]') : null;
            if (ptCardEl) {
                const id = Number(ptCardEl.getAttribute('data-sc-pt-card-id'));
                const site = state.ptSites.find(s => s.id === id);
                if (site) openPTSiteModal(site);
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
                const rawSite = ptFilterSiteBtn.getAttribute('data-sc-pt-filter-site') || 'all';
                state.ptSearchFilterSite = rawSite;
                state.ptMPFilters.site.clear();
                if (rawSite !== 'all') {
                    const matchedStatus = (state.ptSearchSiteStatuses || []).find(st => String(st.site_id) === String(rawSite));
                    const matchedCand = (state.ptSearchCandidates || []).find(c => String(c.site_id) === String(rawSite));
                    const siteLabel = (matchedStatus && matchedStatus.site_name) || (matchedCand && extractPTSite(matchedCand)) || '';
                    if (siteLabel) state.ptMPFilters.site.add(siteLabel);
                }
                renderPTSearchResults(null);
                savePTLastSearchState();
                return;
            }

            const ptClearSavedBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-clear-saved]') : null;
            if (ptClearSavedBtn) {
                clearSavedPTSearch();
                return;
            }

            const mpMissingToggle = ev.target.closest ? ev.target.closest('[data-sc-mp-missing-toggle]') : null;
            if (mpMissingToggle) {
                setPTMPMissingOnly(!state.ptMPMissingOnly);
                return;
            }

            const mpSortTrigger = ev.target.closest ? ev.target.closest('[data-sc-mp-open="sort"]') : null;
            if (mpSortTrigger) {
                togglePTMPPopover('sort', mpSortTrigger);
                return;
            }

            const mpSortPick = ev.target.closest ? ev.target.closest('[data-sc-mp-sort]') : null;
            if (mpSortPick) {
                setPTMPSort(mpSortPick.getAttribute('data-sc-mp-sort') || 'default');
                closePTMPPopover();
                return;
            }

            const mpDimBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-dim]') : null;
            if (mpDimBtn) {
                togglePTMPPopover(mpDimBtn.getAttribute('data-sc-mp-dim') || '', mpDimBtn);
                return;
            }

            const mpChipBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-chip-dim]') : null;
            if (mpChipBtn) {
                const dim = mpChipBtn.getAttribute('data-sc-mp-chip-dim') || '';
                const val = mpChipBtn.getAttribute('data-sc-mp-chip-val') || '';
                togglePTMPFilterValue(dim, val);
                return;
            }

            const mpDimClearBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-clear-dim]') : null;
            if (mpDimClearBtn) {
                clearPTMPDimension(mpDimClearBtn.getAttribute('data-sc-mp-clear-dim') || '');
                return;
            }

            const mpRemoveTagBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-remove-tag]') : null;
            if (mpRemoveTagBtn) {
                const kind = mpRemoveTagBtn.getAttribute('data-sc-mp-remove-tag') || '';
                const val = mpRemoveTagBtn.getAttribute('data-sc-mp-remove-val') || '';
                removePTMPActiveTag(kind, val);
                return;
            }

            const mpClosePopoverBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-close-popover]') : null;
            if (mpClosePopoverBtn) {
                closePTMPPopover();
                return;
            }

            if (state.ptMPOpenPopover) {
                const insideControls = ev.target && ev.target.closest ? ev.target.closest('#sc-pt-result-controls') : null;
                if (!insideControls) {
                    closePTMPPopover();
                }
            }

            const ptPushBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-push-idx]') : null;
            if (ptPushBtn && !ptPushBtn.disabled) {
                const idx = Number(ptPushBtn.getAttribute('data-sc-pt-push-idx'));
                pushPTSearchCandidate(idx, false, ptPushBtn);
                return;
            }

            const rhPresetBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-preset]') : null;
            if (rhPresetBtn) {
                applyRHSelectionPreset(rhPresetBtn.getAttribute('data-sc-rh-preset') || '');
                return;
            }

            const rhChipPingBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-chip-ping]') : null;
            if (rhChipPingBtn) {
                const key = rhChipPingBtn.getAttribute('data-sc-rh-chip-ping') || '';
                if (key) verifySelectedRHProviders([key]);
                return;
            }

            const rhEmbeddedPanelBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-embedded-panel]') : null;
            if (rhEmbeddedPanelBtn) {
                const panelId = rhEmbeddedPanelBtn.getAttribute('data-sc-rh-embedded-panel') || '';
                if (panelId) openEmbeddedPluginPanel(panelId, rhEmbeddedPanelBtn);
                return;
            }

            const rhHDHivePanelBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-hdhive-panel]') : null;
            if (rhHDHivePanelBtn) {
                openHDHiveConfigPanel(rhHDHivePanelBtn);
                return;
            }

            const rhToggleSourceBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-toggle-source]') : null;
            if (rhToggleSourceBtn) {
                const key = rhToggleSourceBtn.getAttribute('data-sc-rh-toggle-source') || '';
                const source = state.sources.find(p => p.key === key);
                if (source) saveSourceSettings(rhToggleSourceBtn, { key, enabled: !source.enabled });
                return;
            }

            const rhProvAct = ev.target.closest ? ev.target.closest('[data-sc-rh-action]') : null;
            if (rhProvAct) {
                const action = rhProvAct.getAttribute('data-sc-rh-action');
                const key = rhProvAct.getAttribute('data-sc-rh-key') || '';
                const prov = state.rhProviders.find(p => p.provider_key === key);
                const source = state.sources.find(p => p.key === key);
                if (action === 'config') {
                    if (key === 'hdhive' || key === 'aiying') {
                        openEmbeddedPluginPanel(key, rhProvAct);
                    } else if (prov) {
                        openRHProviderModal(prov);
                    } else if (source && source.legacy) {
                        openRHProviderModal(source);
                    }
                }
                if (action === 'toggle' && source) saveSourceSettings(rhProvAct, { key, enabled: !source.enabled });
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

        doc.addEventListener('input', ev => {
            const t = ev && ev.target;
            if (!t || !t.hasAttribute || !t.hasAttribute('data-sc-src-field')) return;
            const field = t.getAttribute('data-sc-src-field') || '';
            if (field !== 'min_rating' && field !== 'min_year' && field !== 'max_items') return;
            const chartKey = t.getAttribute('data-sc-chart-key') || (t.closest && t.closest('[data-sc-source-card]') ? t.closest('[data-sc-source-card]').getAttribute('data-sc-source-card') : '');
            if (chartKey) syncPopularDraftInput(chartKey, field, t.value);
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
            if (t.id === 'sc-filter-media-type' || t.id === 'sc-filter-status' || t.id === 'sc-filter-source' || t.id === 'sc-filter-sort') {
                if (t.id === 'sc-filter-status') {
                    state.contentStatus = t.value;
                } else if (t.id === 'sc-filter-sort') {
                    state.contentSort = VALID_CONTENT_SORTS.has(t.value) ? t.value : DEFAULT_CONTENT_SORT;
                }
                state.page = 1;
                syncKPIActiveState();
                if (t.id === 'sc-filter-status' && t.value === 'wash_pending') {
                    syncWashCardVisibility(true);
                } else if (state.washPanelOpen) {
                    setWashPanelOpen(false);
                }
                loadContents();
                return;
            }
            if (t.id === 'sc-pop-enabled') {
                togglePopularGlobalEnabled(Boolean(t.checked), t);
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-src-field')) {
                const field = t.getAttribute('data-sc-src-field') || '';
                const chartKey = t.getAttribute('data-sc-chart-key') || (t.closest && t.closest('[data-sc-source-card]') ? t.closest('[data-sc-source-card]').getAttribute('data-sc-source-card') : '');
                if (field === 'enabled' && chartKey) {
                    togglePopularChart(chartKey, Boolean(t.checked), t);
                    return;
                }
                if (chartKey && (field === 'min_rating' || field === 'min_year' || field === 'max_items')) {
                    syncPopularDraftInput(chartKey, field, t.value);
                    return;
                }
            }
            if (t.id === 'sc-f-status') {
                const en = byId('sc-f-enabled');
                if (en) en.checked = t.value === 'active';
                return;
            }
            if (t.id === 'sc-f-enabled') {
                const st = byId('sc-f-status');
                if (st) {
                    if (t.checked && st.value !== 'active') st.value = 'active';
                    else if (!t.checked && st.value === 'active') st.value = 'paused';
                }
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
            if (t.hasAttribute && t.hasAttribute('data-sc-mp-opt-dim')) {
                const dim = t.getAttribute('data-sc-mp-opt-dim') || '';
                const val = t.getAttribute('data-sc-mp-opt-val') || '';
                togglePTMPFilterValue(dim, val, Boolean(t.checked));
                return;
            }
            if (t.id === 'sc-pt-res-matched-only') {
                state.ptMPMatchedOnly = Boolean(t.checked);
                renderPTSearchResults(null);
                savePTLastSearchState();
                return;
            }
            if (t.id === 'sc-pt-res-free-only') {
                state.ptMPFreeOnly = Boolean(t.checked);
                renderPTSearchResults(null);
                savePTLastSearchState();
                return;
            }
            if (t.id === 'sc-pt-res-missing-only') {
                setPTMPMissingOnly(Boolean(t.checked));
                return;
            }
            if (t.id === 'sc-pt-res-sort') {
                state.ptMPSort = String(t.value || 'default');
                renderPTSearchResults(null);
                savePTLastSearchState();
                return;
            }
            if (t.id === 'sc-pt-sites-sort') {
                setPTSitesSort(t.value || 'priority');
                return;
            }
            if (t.id === 'sc-pt-hist-status') {
                loadPTHistory();
                return;
            }
            if (t.id === 'sc-u115-hist-status') {
                loadUpload115History({ silent: false });
                return;
            }
            if (t.id === 'sc-pt-search-sub') {
                const subId = Number(t.value || 0);
                const pool = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
                const sub = pool.find(c => c.id === subId);
                if (sub && byId('sc-pt-search-keyword') && !byId('sc-pt-search-keyword').value.trim()) {
                    byId('sc-pt-search-keyword').value = sub.title || '';
                }
                if (state.ptSearchCandidates.length > 0) {
                    renderPTSearchResults(null);
                    savePTLastSearchState();
                }
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-rh-search-provider')) {
                const key = t.getAttribute('data-sc-rh-search-provider') || '';
                if (key) {
                    if (t.checked) state.rhDraftSelectedKeys.add(key);
                    else state.rhDraftSelectedKeys.delete(key);
                    syncRHSelectionUI();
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

        if (typeof global.addEventListener === 'function') {
            global.addEventListener('popstate', () => {
                const access = getNavAccess();
                if (!access.hasSubscriptions) return;
                const searchStr = global.location && typeof global.location.search === 'string' ? global.location.search : '';
                applyURLFiltersAndSync(searchStr, { reload: true });
            });
        }

        doc.addEventListener('toggle', ev => {
            const t = ev && ev.target;
            if (t && t.classList && t.classList.contains('sc-rh-disabled-fold')) {
                state.rhDisabledFoldOpen = Boolean(t.open);
            }
        }, true);

        const onClick = (id, fn) => { const el = byId(id); if (el) el.addEventListener('click', fn); };
        onClick('sc-btn-refresh-contents', refreshContentsFromButton);
        onClick('sc-sync-fbz-btn', syncFBZSubscriptions);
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
        onClick('sc-wash-toggle-btn', () => setWashPanelOpen(!state.washPanelOpen));
        onClick('sc-wash-save-btn', saveWashConfig);
        onClick('sc-wash-run-btn', () => runWashBatch(false));
        onClick('sc-btn-export-backup', exportBackupJSON);
        onClick('sc-btn-open-import', () => openModal('sc-backup-import-modal'));
        onClick('sc-btn-confirm-import', importBackupJSON);
        onClick('sc-page-prev', () => { if (state.page > 1) { state.page--; loadContents(); } });
        onClick('sc-page-next', () => { if (state.page * state.pageSize < state.total) { state.page++; loadContents(); } });
        onClick('sc-btn-add-template', () => openTemplateModal(null));
        onClick('sc-btn-save-template', saveTemplateFromModal);
        onClick('sc-btn-popular-sync-charts', syncFBZPopularCharts);
        onClick('sc-btn-popular-save', savePopularConfig);
        onClick('sc-btn-popular-run', () => triggerPopularRun());
        onClick('sc-btn-popular-refresh-runs', () => loadPopularTab(false));
        const popSearchInput = byId('sc-pop-chart-search');
        if (popSearchInput) {
            popSearchInput.addEventListener('input', ev => {
                setPopularSearch(ev && ev.target ? ev.target.value : popSearchInput.value);
            });
        }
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
        onClick('sc-btn-pt-refresh-sites', () => refreshPTSitesData(0));
        onClick('sc-btn-pt-sync-mp-toggle', togglePTMPSyncPopover);
        onClick('sc-btn-pt-sync-mp-now', syncMPFromPopover);
        onClick('sc-btn-pt-add-site', () => openPTSiteModal(null));
        onClick('sc-btn-pt-save-site', savePTSiteFromModal);
        onClick('sc-btn-pt-modal-test', () => {
            if (state.editingPTSite) testPTSite(state.editingPTSite);
        });
        onClick('sc-btn-pt-modal-refresh', () => {
            if (state.editingPTSite) refreshPTSitesData(state.editingPTSite.id);
        });
        onClick('sc-btn-pt-modal-toggle', () => {
            if (state.editingPTSite) togglePTSiteEnabled(state.editingPTSite, true);
        });
        onClick('sc-btn-pt-modal-delete', () => {
            if (state.editingPTSite) deletePTSite(state.editingPTSite, true);
        });
        onClick('sc-btn-pt-open-mp-import', () => {
            closePTMPSyncPopover();
            const box = byId('sc-pt-mp-import-result');
            if (box) box.classList.add('hidden');
            openModal('sc-pt-mp-import-modal');
        });
        const ptSitesSearchEl = byId('sc-pt-sites-search');
        if (ptSitesSearchEl) {
            ptSitesSearchEl.addEventListener('input', ev => {
                setPTSitesSearch(ev && ev.target ? ev.target.value : ptSitesSearchEl.value);
            });
        }
        const ptSitesGridEl = byId('sc-pt-sites-grid');
        if (ptSitesGridEl && typeof ptSitesGridEl.addEventListener === 'function') {
            ptSitesGridEl.addEventListener('error', ev => {
                const img = ev && ev.target;
                if (img && img.hasAttribute && img.hasAttribute('data-sc-pt-icon-img')) {
                    img.onerror = null;
                    if (img.parentElement && img.parentElement.classList) {
                        img.parentElement.classList.remove('has-loaded-img');
                    }
                    if (typeof img.remove === 'function') img.remove();
                }
            }, true);
        }
        onClick('sc-btn-pt-mp-import-run', importMPSites);
        onClick('sc-btn-pt-sync-snapshot', syncPTSnapshot);
        onClick('sc-btn-pt-search', runPTSearch);
        onClick('sc-btn-pt-refresh-history', refreshPTHistoryAndUpload115);
        onClick('sc-u115-live-action', () => {
            if (state.ptHistoryView === 'upload115') {
                triggerUpload115ScanFromQueue(byId('sc-u115-live-action'));
            } else {
                setPTHistoryView('upload115');
            }
        });
        if (doc && typeof doc.addEventListener === 'function') {
            doc.addEventListener('visibilitychange', () => {
                if (doc.hidden) {
                    stopUpload115Polling();
                } else if (state.activeTab === 'pt') {
                    refreshPTHistoryAndUpload115({ silent: true });
                    startUpload115Polling();
                }
            });
        }
        onClick('sc-pt-mp-clear-all', resetPTMPFilters);
        onClick('sc-pt-mp-reset-all', resetPTMPFilters);
        onClick('sc-pt-mp-close-all', closePTMPPopover);
        onClick('sc-auto-save', () => saveAutoRunner(false));
        onClick('sc-auto-run', runAutoRunner);
        const autoSwitch = byId('sc-auto-enabled');
        if (autoSwitch) autoSwitch.addEventListener('change', () => saveAutoRunner(true));
        onClick('sc-btn-rh-refresh', loadRHProviders);
        onClick('sc-btn-rh-verify-selected', () => verifySelectedRHProviders());
        onClick('sc-btn-rh-save-selection', saveRHProviderSelection);
        onClick('sc-btn-rh-save-provider', saveRHProviderFromModal);
        onClick('sc-btn-rh-search', runRHSearch);
        onClick('sc-btn-rh-check115', check115ForCurrentResults);
        onClick('sc-btn-rh-refresh-snapshots', ev => {
            if (ev && typeof ev.preventDefault === 'function') ev.preventDefault();
            if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
            loadRHSnapshots();
        });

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
                if (closeTopModal()) {
                    if (typeof ev.preventDefault === 'function') ev.preventDefault();
                    return;
                }
                const syncPop = byId('sc-pt-mp-sync-popover');
                if (syncPop && !syncPop.classList.contains('hidden')) {
                    closePTMPSyncPopover();
                    if (typeof ev.preventDefault === 'function') ev.preventDefault();
                    return;
                }
                if (state.ptMPOpenPopover) {
                    closePTMPPopover();
                    if (typeof ev.preventDefault === 'function') ev.preventDefault();
                }
                return;
            }
            if ((ev.key === 'Enter' || ev.key === ' ') && ev.target && ev.target.closest) {
                const ptCard = ev.target.closest('[data-sc-pt-card-id]');
                if (ptCard && ev.target === ptCard) {
                    if (typeof ev.preventDefault === 'function') ev.preventDefault();
                    const id = Number(ptCard.getAttribute('data-sc-pt-card-id'));
                    const site = state.ptSites.find(s => s.id === id);
                    if (site) openPTSiteModal(site);
                    return;
                }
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
                state.ptMPKeyword = ptResFilter.value.trim();
                renderPTSearchResults(null);
                savePTLastSearchState();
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
        const sitesPromise = loadPTSites();
        const subsPromise = loadPTSubscriptionOptions();
        const p = Promise.all([
            loadPTConfig(),
            sitesPromise,
            subsPromise,
            loadPTSnapshots(),
            loadPTHistory(),
            loadUpload115History({ silent: true }),
        ]).then(() => {
            if (state.ptSearchCandidates.length === 0) {
                restorePTLastSearchState();
            }
            if (state.activeTab === 'pt') {
                startUpload115Polling();
            }
        });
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

    function formatPTTrafficBytes(bytes) {
        const n = Number(bytes || 0);
        if (!Number.isFinite(n) || n <= 0) return '0.00 B';
        const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
        let v = n;
        let idx = 0;
        while (v >= 1024 && idx < units.length - 1) {
            v /= 1024;
            idx++;
        }
        return v.toFixed(2) + ' ' + units[idx];
    }

    function computePTTrafficBarPct(bytes, maxBytes) {
        const v = Number(bytes || 0);
        const m = Number(maxBytes || 0);
        if (!Number.isFinite(v) || v <= 0) return 0;
        if (!Number.isFinite(m) || m <= 0) return 100;
        const unit = 1024 * 1024; // 1 MiB base for smooth log scaling across GB..TB
        const num = Math.log1p(v / unit);
        const den = Math.log1p(Math.max(v, m) / unit);
        if (den <= 0) return 0;
        return Math.max(4, Math.min(100, Math.round((num / den) * 100)));
    }

    const PT_AVATAR_CLASSES = [
        'pt-mp-avatar--0', 'pt-mp-avatar--1', 'pt-mp-avatar--2', 'pt-mp-avatar--3',
        'pt-mp-avatar--4', 'pt-mp-avatar--5', 'pt-mp-avatar--6', 'pt-mp-avatar--7',
    ];

    function siteMonogramInfo(site) {
        const name = String((site && site.name) || '').trim();
        const domain = String((site && site.domain) || '').trim().toLowerCase();
        const seed = domain || name || 'pt';
        let hash = 0;
        for (let i = 0; i < seed.length; i++) {
            hash = ((hash << 5) - hash + seed.charCodeAt(i)) | 0;
        }
        const colorIndex = Math.abs(hash) % PT_AVATAR_CLASSES.length;
        const src = name || domain || '?';
        const letter = src.slice(0, 1).toUpperCase();
        return { letter, colorIndex, colorClass: PT_AVATAR_CLASSES[colorIndex] };
    }

    function safeExternalSiteURL(rawURL, domain) {
        const raw = String(rawURL || '').trim();
        if (/^https?:\/\/[^\s"'<>]+$/i.test(raw)) {
            return raw;
        }
        const d = String(domain || '').trim();
        if (d && /^[a-zA-Z0-9.-]+(?::\d+)?$/.test(d)) {
            return 'https://' + d + '/';
        }
        return '';
    }

    function computePTSitesSummary(sites, serverSummary) {
        if (serverSummary && typeof serverSummary === 'object' && typeof serverSummary.total_sites === 'number') {
            return serverSummary;
        }
        const list = Array.isArray(sites) ? sites : [];
        let enabled = 0;
        let disabled = 0;
        let proxy = 0;
        let totalUp = 0;
        let totalDown = 0;
        let totalSeeding = 0;
        let totalSeedingSize = 0;
        let lastSyncedAt = '';
        list.forEach(s => {
            if (s.enabled) enabled++;
            else disabled++;
            if (s.proxy_enabled) proxy++;
            const st = s.stats || {};
            totalUp += Number(st.upload_bytes || 0);
            totalDown += Number(st.download_bytes || 0);
            totalSeeding += Number(st.seeding || 0);
            totalSeedingSize += Number(st.seeding_size_bytes || 0);
            if (st.synced_at && st.synced_at > lastSyncedAt) lastSyncedAt = st.synced_at;
        });
        return {
            total_sites: list.length,
            enabled_sites: enabled,
            disabled_sites: disabled,
            proxy_sites: proxy,
            total_upload_bytes: totalUp,
            total_download_bytes: totalDown,
            total_seeding: totalSeeding,
            total_seeding_size_bytes: totalSeedingSize,
            last_synced_at: lastSyncedAt,
        };
    }

    function filterAndSortPTSites(sites, opts) {
        const list = Array.isArray(sites) ? sites.slice() : [];
        const cfg = opts || {};
        const q = String(cfg.search != null ? cfg.search : state.ptSitesSearch).trim().toLowerCase();
        const filter = String(cfg.filter != null ? cfg.filter : state.ptSitesFilter);
        const sort = String(cfg.sort != null ? cfg.sort : state.ptSitesSort);

        const filtered = list.filter(s => {
            if (filter === 'enabled' && !s.enabled) return false;
            if (filter === 'disabled' && s.enabled) return false;
            if (filter === 'proxy' && !s.proxy_enabled) return false;
            if (q) {
                const hay = (String(s.name || '') + ' ' + String(s.domain || '') + ' ' + String(s.site_url || '')).toLowerCase();
                if (!hay.includes(q)) return false;
            }
            return true;
        });

        const ratioScore = s => {
            const st = (s && s.stats) || {};
            if (st.ratio_infinite) return Number.MAX_SAFE_INTEGER;
            return Number(st.ratio || 0);
        };

        filtered.sort((a, b) => {
            const sa = a.stats || {};
            const sb = b.stats || {};
            if (sort === 'upload') {
                const d = Number(sb.upload_bytes || 0) - Number(sa.upload_bytes || 0);
                if (d !== 0) return d;
            } else if (sort === 'download') {
                const d = Number(sb.download_bytes || 0) - Number(sa.download_bytes || 0);
                if (d !== 0) return d;
            } else if (sort === 'ratio') {
                const d = ratioScore(b) - ratioScore(a);
                if (d !== 0) return d;
            } else if (sort === 'name') {
                const c = String(a.name || '').localeCompare(String(b.name || ''), 'zh-CN');
                if (c !== 0) return c;
            } else {
                // Default: priority (enabled first, then ascending priority)
                if (Boolean(a.enabled) !== Boolean(b.enabled)) return a.enabled ? -1 : 1;
                const pd = Number(a.priority || 100) - Number(b.priority || 100);
                if (pd !== 0) return pd;
            }
            return Number(a.id || 0) - Number(b.id || 0);
        });
        return filtered;
    }

    function setPTSitesFilter(filter) {
        const next = ['all', 'enabled', 'disabled', 'proxy'].includes(filter) ? filter : 'all';
        state.ptSitesFilter = next;
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-pt-site-filter]').forEach(btn => {
                const active = btn.getAttribute('data-sc-pt-site-filter') === next;
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-pressed', active ? 'true' : 'false');
            });
        }
        renderPTSitesGrid();
    }

    function setPTSitesSearch(q) {
        state.ptSitesSearch = String(q || '');
        renderPTSitesGrid();
    }

    function setPTSitesSort(sort) {
        state.ptSitesSort = ['priority', 'upload', 'download', 'ratio', 'name'].includes(sort) ? sort : 'priority';
        const sel = byId('sc-pt-sites-sort');
        if (sel && sel.value !== state.ptSitesSort) sel.value = state.ptSitesSort;
        renderPTSitesGrid();
    }

    function togglePTMPSyncPopover() {
        const pop = byId('sc-pt-mp-sync-popover');
        const btn = byId('sc-btn-pt-sync-mp-toggle');
        if (!pop) return;
        const nextHidden = !pop.classList.contains('hidden');
        pop.classList.toggle('hidden', nextHidden);
        if (btn) btn.setAttribute('aria-expanded', nextHidden ? 'false' : 'true');
    }

    function closePTMPSyncPopover() {
        const pop = byId('sc-pt-mp-sync-popover');
        const btn = byId('sc-btn-pt-sync-mp-toggle');
        if (pop) pop.classList.add('hidden');
        if (btn) btn.setAttribute('aria-expanded', 'false');
    }

    function renderPTSitesSummary() {
        const box = byId('sc-pt-sites-summary');
        if (!box) return;
        const sum = computePTSitesSummary(state.ptSites, state.ptSitesSummary);
        box.innerHTML = ''
            + '<span class="pt-mp-summary-pill">' + escapeHTML(sum.enabled_sites) + ' / ' + escapeHTML(sum.total_sites) + ' 启用</span>'
            + '<span class="pt-mp-summary-pill pt-mp-summary-pill--up">↑ ' + escapeHTML(formatPTTrafficBytes(sum.total_upload_bytes)) + '</span>'
            + '<span class="pt-mp-summary-pill pt-mp-summary-pill--down">↓ ' + escapeHTML(formatPTTrafficBytes(sum.total_download_bytes)) + '</span>'
            + '<span class="pt-mp-summary-pill pt-mp-summary-pill--seed">做种 ' + escapeHTML(sum.total_seeding) + ' · ' + escapeHTML(formatPTTrafficBytes(sum.total_seeding_size_bytes)) + '</span>';
    }

    function proxyIconSVG(enabled) {
        if (enabled) {
            return '<svg class="pt-mp-proxy-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
                + '<rect x="3" y="4" width="18" height="12" rx="2"></rect>'
                + '<path d="M8 20h8M12 16v4"></path>'
                + '</svg>';
        }
        return '<svg class="pt-mp-proxy-svg" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true">'
            + '<circle cx="12" cy="12" r="9"></circle>'
            + '<path d="M4.9 4.9l14.2 14.2"></path>'
            + '</svg>';
    }

    async function loadPTSites() {
        try {
            const res = await apiFetch('/pt/sites');
            state.ptSites = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            state.ptSitesSummary = res.summary || null;
            renderPTSitesSummary();
            renderPTSitesGrid();
            renderPTSearchSiteChips();
            if (state.editingPTSite && state.editingPTSite.id) {
                const fresh = state.ptSites.find(s => s.id === state.editingPTSite.id);
                if (fresh) {
                    state.editingPTSite = fresh;
                    renderPTSiteModalStatsBanner(fresh);
                }
            }
        } catch (err) {
            notify('error', '加载 PT 站点失败', err.message);
        }
    }

    function renderPTSitesGrid() {
        const grid = byId('sc-pt-sites-grid');
        if (!grid) return;
        if (!state.ptSites.length) {
            grid.innerHTML = '<div class="pt-mp-empty sc-muted">暂无 PT 站点，可点击「新增站点」或「从 MP 同步」</div>';
            return;
        }
        const items = filterAndSortPTSites(state.ptSites);
        if (!items.length) {
            grid.innerHTML = '<div class="pt-mp-empty sc-muted">没有符合当前搜索或筛选条件的 PT 站点</div>';
            return;
        }

        // Compute fleet max upload/download across ALL sites so filtering preserves visual scale.
        let fleetMaxUp = 0;
        let fleetMaxDown = 0;
        state.ptSites.forEach(s => {
            const st = s.stats || {};
            const u = Number(st.upload_bytes || 0);
            const d = Number(st.download_bytes || 0);
            if (u > fleetMaxUp) fleetMaxUp = u;
            if (d > fleetMaxDown) fleetMaxDown = d;
        });

        grid.innerHTML = items.map(site => {
            const st = site.stats || {};
            const upBytes = Number(st.upload_bytes || 0);
            const downBytes = Number(st.download_bytes || 0);
            const upPct = computePTTrafficBarPct(upBytes, fleetMaxUp);
            const downPct = computePTTrafficBarPct(downBytes, fleetMaxDown);
            const mono = siteMonogramInfo(site);
            const hasIcon = Boolean(site.has_icon && site.icon_url && String(site.icon_url).startsWith('/api/subscription-center/pt/sites/'));
            const iconImgHTML = hasIcon
                ? '<img class="pt-mp-avatar-img" src="' + escapeHTML(site.icon_url) + '" alt="" loading="lazy" decoding="async" data-sc-pt-icon-img="1" onload="this.parentElement&&this.parentElement.classList.add(\'has-loaded-img\')" onerror="this.onerror=null;this.remove()">'
                : '';
            const unread = Number(st.message_unread || 0);
            const unreadHTML = unread > 0
                ? '<span class="pt-mp-unread-badge" title="未读站内信 ' + escapeHTML(unread) + '">' + escapeHTML(unread > 99 ? '99+' : unread) + '</span>'
                : '';
            const extURL = safeExternalSiteURL(site.site_url, site.domain);
            const displayURL = site.site_url ? (site.site_url.endsWith('/') ? site.site_url : site.site_url + '/') : (extURL || site.domain || '-');
            const urlHTML = extURL
                ? '<a class="pt-mp-card-url" href="' + escapeHTML(extURL) + '" target="_blank" rel="noopener noreferrer" data-sc-pt-site-link="1" title="' + escapeHTML(displayURL) + '">' + escapeHTML(displayURL) + '</a>'
                : '<span class="pt-mp-card-url">' + escapeHTML(displayURL) + '</span>';

            const ratioTxt = st.has_data
                ? (st.ratio_infinite ? '∞' : Number(st.ratio || 0).toFixed(2))
                : '-';
            const bonusTxt = st.has_data ? Math.round(Number(st.bonus || 0)).toLocaleString('en-US') : '-';
            const rssShort = site.last_rss_status === 'ok'
                ? ('正常(' + (site.last_rss_count || 0) + ')')
                : (site.last_rss_status === 'error' ? '异常' : '未跑');
            const cardTitleAttr = '分享率 ' + ratioTxt + ' · 做种 ' + (st.seeding || 0) + ' · 魔力 ' + bonusTxt + ' · RSS ' + rssShort;
            const isToggling = state.ptTogglingProxyIDs.has(site.id);

            return '<article class="pt-mp-card' + (site.enabled ? '' : ' is-disabled') + '" data-sc-pt-card-id="' + escapeHTML(site.id) + '" tabindex="0" role="button" aria-label="查看或编辑站点 ' + escapeHTML(site.name) + '" title="' + escapeHTML(cardTitleAttr) + '">'
                + '<div class="pt-mp-card-hover-tip" aria-hidden="true">'
                + '<span>分享率 ' + escapeHTML(ratioTxt) + '</span>'
                + '<span>做种 ' + escapeHTML(st.seeding || 0) + '</span>'
                + '<span>魔力 ' + escapeHTML(bonusTxt) + '</span>'
                + '<span>RSS ' + escapeHTML(rssShort) + '</span>'
                + '</div>'
                + '<div class="pt-mp-card-top">'
                + '<div class="pt-mp-card-ident">'
                + '<div class="pt-mp-avatar ' + mono.colorClass + '">'
                + '<span class="pt-mp-avatar-fallback" aria-hidden="true">' + escapeHTML(mono.letter) + '</span>'
                + iconImgHTML
                + '</div>'
                + '<div class="pt-mp-card-title-wrap">'
                + '<span class="pt-mp-card-name">' + escapeHTML(site.name) + '</span>'
                + unreadHTML
                + '</div>'
                + '</div>'
                + '<button type="button" class="pt-mp-proxy-btn ' + (site.proxy_enabled ? 'is-on' : 'is-off') + '" data-sc-pt-proxy-toggle="' + escapeHTML(site.id) + '" aria-pressed="' + (site.proxy_enabled ? 'true' : 'false') + '" aria-label="' + (site.proxy_enabled ? '关闭代理' : '开启代理') + '" title="' + (site.proxy_enabled ? '代理已开启，点击关闭' : '直连模式，点击开启代理') + '"' + (isToggling ? ' disabled' : '') + '>'
                + proxyIconSVG(Boolean(site.proxy_enabled))
                + '</button>'
                + '</div>'
                + '<div class="pt-mp-card-url-row">' + urlHTML + '</div>'
                + '<div class="pt-mp-traffic">'
                + '<div class="pt-mp-traffic-row">'
                + '<span class="pt-mp-traffic-label"><span class="pt-mp-arrow pt-mp-arrow--up" aria-hidden="true">↑</span><span class="pt-mp-traffic-val">' + escapeHTML(formatPTTrafficBytes(upBytes)) + '</span></span>'
                + '<span class="pt-mp-bar-track" aria-hidden="true"><span class="pt-mp-bar-fill pt-mp-bar-fill--up" style="--pt-bar-w:' + escapeHTML(upPct) + '%"></span></span>'
                + '</div>'
                + '<div class="pt-mp-traffic-row">'
                + '<span class="pt-mp-traffic-label"><span class="pt-mp-arrow pt-mp-arrow--down" aria-hidden="true">↓</span><span class="pt-mp-traffic-val">' + escapeHTML(formatPTTrafficBytes(downBytes)) + '</span></span>'
                + '<span class="pt-mp-bar-track" aria-hidden="true"><span class="pt-mp-bar-fill pt-mp-bar-fill--down" style="--pt-bar-w:' + escapeHTML(downPct) + '%"></span></span>'
                + '</div>'
                + '</div>'
                + '</article>';
        }).join('');
    }

    async function togglePTSiteProxy(site, btnEl) {
        if (!site || !site.id || state.ptTogglingProxyIDs.has(site.id)) return;
        const nextProxy = !Boolean(site.proxy_enabled);
        state.ptTogglingProxyIDs.add(site.id);
        if (btnEl) btnEl.disabled = true;
        let needRerender = false;
        try {
            const res = await apiFetch('/pt/sites/' + site.id, {
                method: 'PUT',
                body: { proxy_enabled: nextProxy },
            });
            const updated = res.data || Object.assign({}, site, { proxy_enabled: nextProxy });
            state.ptSites = state.ptSites.map(s => (s.id === site.id ? updated : s));
            state.ptSitesSummary = null;
            needRerender = true;
            notify('success', nextProxy ? '已开启站点代理' : '已关闭站点代理', site.name);
        } catch (err) {
            notify('error', '切换代理状态失败', err.message);
        } finally {
            state.ptTogglingProxyIDs.delete(site.id);
            if (needRerender) {
                renderPTSitesSummary();
                renderPTSitesGrid();
            } else {
                const grid = byId('sc-pt-sites-grid');
                if (grid && typeof grid.querySelector === 'function') {
                    const liveBtn = grid.querySelector('[data-sc-pt-proxy-toggle="' + String(site.id) + '"]');
                    if (liveBtn) liveBtn.disabled = false;
                }
            }
            if (btnEl) btnEl.disabled = false;
        }
    }

    async function syncMPFromPopover() {
        const includeInactive = Boolean(byId('sc-pt-sync-include-inactive') && byId('sc-pt-sync-include-inactive').checked);
        const forceIcons = Boolean(byId('sc-pt-sync-force-icons') && byId('sc-pt-sync-force-icons').checked);
        const btn = byId('sc-btn-pt-sync-mp-now');
        if (btn) btn.disabled = true;
        try {
            const res = await apiFetch('/pt/import-mp-sites', {
                method: 'POST',
                body: {
                    mode: 'api',
                    include_inactive: includeInactive,
                    sync_stats: true,
                    sync_icons: true,
                    force_icons: forceIcons,
                },
            });
            const d = res.data || {};
            closePTMPSyncPopover();
            notify(
                'success',
                'MoviePilot 同步完成',
                '新增 ' + (d.added || 0) + ' · 更新 ' + (d.updated || 0) + ' · 数据 ' + (d.stats_synced || 0) + ' · 图标 ' + (d.icons_synced || 0)
            );
            await Promise.all([loadPTSites(), loadPTSnapshots()]);
        } catch (err) {
            notify('error', '从 MP 同步失败', err.message);
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    async function refreshPTSitesData(siteId) {
        const btn = siteId ? byId('sc-btn-pt-modal-refresh') : byId('sc-btn-pt-refresh-sites');
        if (btn) btn.disabled = true;
        try {
            const res = await apiFetch('/pt/mp-snapshot/sync', {
                method: 'POST',
                body: {
                    site_id: Number(siteId || 0),
                    sync_icons: true,
                    force_icons: Boolean(siteId > 0),
                },
            });
            const d = res.data || {};
            state.ptSnapshots = Array.isArray(d.items) ? d.items : state.ptSnapshots;
            renderPTSnapshots(d);
            await loadPTSites();
            notify('success', siteId ? '站点数据已刷新' : 'PT 站点数据与图标已刷新', '快照 ' + (d.total || 0) + ' 站 · 新图标 ' + (d.icons_synced || 0));
        } catch (err) {
            // Even if MP isn't configured, still refresh local site list so button stays useful.
            await loadPTSites();
            notify('warning', 'MP 快照未更新，已刷新本地站点', err.message);
        } finally {
            if (btn) btn.disabled = false;
        }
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

    function renderPTSiteModalStatsBanner(site) {
        const banner = byId('sc-pt-site-stats-banner');
        const editActions = byId('sc-pt-site-modal-edit-actions');
        const toggleBtn = byId('sc-btn-pt-modal-toggle');
        const isEdit = Boolean(site && site.id);
        if (editActions) editActions.classList.toggle('hidden', !isEdit);
        if (toggleBtn && isEdit) {
            toggleBtn.innerHTML = '<span>' + (site.enabled ? '停用' : '启用') + '</span>';
        }
        if (!banner) return;
        if (!isEdit) {
            banner.classList.add('hidden');
            banner.innerHTML = '';
            return;
        }
        const st = site.stats || {};
        const mono = siteMonogramInfo(site);
        const hasIcon = Boolean(site.has_icon && site.icon_url && String(site.icon_url).startsWith('/api/subscription-center/pt/sites/'));
        const iconHTML = hasIcon
            ? '<img class="pt-mp-avatar-img" src="' + escapeHTML(site.icon_url) + '" alt="" onload="this.parentElement&&this.parentElement.classList.add(\'has-loaded-img\')" onerror="this.onerror=null;this.remove()">'
            : '';
        const ratioTxt = st.has_data ? (st.ratio_infinite ? '∞' : Number(st.ratio || 0).toFixed(2)) : '-';
        const bonusTxt = st.has_data ? Math.round(Number(st.bonus || 0)).toLocaleString('en-US') : '-';
        const seedingTxt = st.has_data ? (String(st.seeding || 0) + ' · ' + formatPTTrafficBytes(st.seeding_size_bytes)) : '-';
        const levelUserTxt = [st.user_level, st.username].filter(Boolean).join(' · ') || '-';
        const syncedTxt = st.updated_at_remote || (st.synced_at ? st.synced_at.slice(0, 19).replace('T', ' ') : '未同步');
        const rssTxt = site.last_rss_status === 'ok'
            ? ('正常 · ' + (site.last_rss_count || 0) + ' 条')
            : (site.last_rss_status === 'error' ? ('失败: ' + (site.last_rss_error || '错误')) : '未运行');

        banner.classList.remove('hidden');
        banner.innerHTML = ''
            + '<div class="pt-mp-modal-stats-head">'
            + '<div class="pt-mp-modal-stats-ident">'
            + '<div class="pt-mp-avatar ' + mono.colorClass + '"><span class="pt-mp-avatar-fallback" aria-hidden="true">' + escapeHTML(mono.letter) + '</span>' + iconHTML + '</div>'
            + '<div class="min-w-0">'
            + '<div class="pt-mp-modal-stats-title">' + escapeHTML(site.name) + '</div>'
            + '<div class="pt-mp-modal-stats-domain">' + escapeHTML(site.domain) + ' · ' + escapeHTML(site.adapter_type) + '</div>'
            + '</div>'
            + '</div>'
            + '<div class="flex flex-wrap items-center gap-1.5">'
            + (site.enabled ? '<span class="sc-chip sc-chip-success">已启用</span>' : '<span class="sc-chip sc-chip-neutral">已停用</span>')
            + (site.proxy_enabled ? '<span class="sc-chip sc-chip-indigo">走代理</span>' : '<span class="sc-chip sc-chip-neutral">直连</span>')
            + (site.has_rss_url ? '<span class="sc-chip sc-chip-success">RSS 已配置</span>' : '')
            + (site.has_cookie ? '<span class="sc-chip sc-chip-primary">Cookie 已配置</span>' : '')
            + (site.has_api_key ? '<span class="sc-chip sc-chip-primary">API Key 已配置</span>' : '')
            + '</div>'
            + '</div>'
            + '<div class="pt-mp-modal-stats-grid">'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">上传量</div><div class="pt-mp-stat-v pt-mp-stat-v--up">↑ ' + escapeHTML(formatPTTrafficBytes(st.upload_bytes)) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">下载量</div><div class="pt-mp-stat-v pt-mp-stat-v--down">↓ ' + escapeHTML(formatPTTrafficBytes(st.download_bytes)) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">分享率</div><div class="pt-mp-stat-v">' + escapeHTML(ratioTxt) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">魔力值</div><div class="pt-mp-stat-v">' + escapeHTML(bonusTxt) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">做种数 & 体积</div><div class="pt-mp-stat-v">' + escapeHTML(seedingTxt) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">等级 / 用户名</div><div class="pt-mp-stat-v" title="' + escapeHTML(levelUserTxt) + '">' + escapeHTML(levelUserTxt) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">未读消息 / 同步</div><div class="pt-mp-stat-v" title="' + escapeHTML(syncedTxt) + '">' + escapeHTML(st.message_unread || 0) + ' · ' + escapeHTML(syncedTxt) + '</div></div>'
            + '<div class="pt-mp-stat-cell"><div class="pt-mp-stat-k">最近 RSS 状态</div><div class="pt-mp-stat-v" title="' + escapeHTML(rssTxt) + '">' + escapeHTML(rssTxt) + '</div></div>'
            + '</div>';
    }

    function openPTSiteModal(site) {
        const isEdit = Boolean(site && site.id);
        state.editingPTSite = isEdit ? site : null;
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setText('sc-pt-site-modal-title', isEdit ? ('站点详情与编辑 · ' + site.name) : '新增 PT 站点');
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
        renderPTSiteModalStatsBanner(isEdit ? site : null);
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
            state.editingPTSite = null;
            loadPTSites();
        } catch (err) {
            notify('error', '保存站点失败', err.message);
        }
    }

    async function togglePTSiteEnabled(site, fromModal) {
        try {
            const res = await apiFetch('/pt/sites/' + site.id, {
                method: 'PUT',
                body: { enabled: !site.enabled },
            });
            notify('success', site.enabled ? '已停用站点' : '已启用站点', site.name);
            if (fromModal && res && res.data) {
                state.editingPTSite = res.data;
                const enabledChk = byId('sc-pt-f-enabled');
                if (enabledChk) enabledChk.checked = Boolean(res.data.enabled);
                renderPTSiteModalStatsBanner(res.data);
            }
            loadPTSites();
        } catch (err) {
            notify('error', '切换站点状态失败', err.message);
        }
    }

    async function deletePTSite(site, closeAfter) {
        if (!site || !site.id) return false;
        const ok = await confirmAction({
            type: 'danger',
            title: '删除 PT 站点',
            message: '确认删除 PT 站点「' + site.name + '」吗？',
            confirmText: '确认删除',
        });
        if (!ok) return false;
        try {
            await apiFetch('/pt/sites/' + site.id, { method: 'DELETE' });
            notify('success', 'PT 站点已删除', site.name);
            if (closeAfter) {
                closeModal('sc-pt-site-modal');
                state.editingPTSite = null;
            }
            loadPTSites();
            return true;
        } catch (err) {
            notify('error', '删除站点失败', err.message);
            return false;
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
        const includeInactive = Boolean(byId('sc-pt-mp-include-inactive') && byId('sc-pt-mp-include-inactive').checked);
        const payload = state.ptMPMode === 'api'
            ? {
                mode: 'api',
                base_url: (byId('sc-pt-mp-base-url') && byId('sc-pt-mp-base-url').value.trim()) || '',
                token: (byId('sc-pt-mp-token') && byId('sc-pt-mp-token').value.trim()) || '',
                include_inactive: includeInactive,
                sync_stats: true,
                sync_icons: true,
            }
            : {
                mode: 'json',
                raw_json: (byId('sc-pt-mp-raw-json') && byId('sc-pt-mp-raw-json').value) || '',
                include_inactive: includeInactive,
            };
        try {
            const res = await apiFetch('/pt/import-mp-sites', { method: 'POST', body: payload });
            const d = res.data || {};
            const box = byId('sc-pt-mp-import-result');
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '<div class="font-bold">导入完成：新增 ' + escapeHTML(d.added || 0)
                    + ' · 更新 ' + escapeHTML(d.updated || 0)
                    + ' · 跳过 ' + escapeHTML(d.skipped || 0)
                    + (d.icons_synced ? (' · 图标 ' + escapeHTML(d.icons_synced)) : '')
                    + '</div>';
            }
            if (byId('sc-pt-mp-token')) byId('sc-pt-mp-token').value = '';
            notify('success', 'MP PT 站点导入完成', '新增 ' + (d.added || 0) + '，更新 ' + (d.updated || 0));
            loadPTSites();
            loadPTSnapshots();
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
            await loadPTSites();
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
        const rawId = c.guid ? redactSensitiveURL(c.guid) : String(c.torrent_id || c.title || '');
        return String(c.site_id || 0) + ':' + rawId;
    }

    function redactSensitiveURL(raw) {
        const s = String(raw == null ? '' : raw);
        if (!s) return '';
        return s
            .replace(/([a-z][a-z0-9+.-]*:\/\/)([^\/\s@:]+):([^\/\s@]+)@/gi, '$1****:****@')
            .replace(/([?&;](?:passkey|authkey|apikey|api_key|token|key|secret|auth|sign|dlkey|password|rsskey|torrent_pass)=)([^&#;\s]+)/gi, '$1****')
            .replace(/((?:%253F|%2526|%253B|%3F|%26|[?&;])(?:passkey|authkey|apikey|api_key|token|key|secret|auth|sign|dlkey|password|rsskey|torrent_pass)%253D)((?:(?!%2526|%2523|%253B|%26|%23|[&#;\s]).)+)/gi, '$1****')
            .replace(/((?:%3F|%26|%3B|[?&;])(?:passkey|authkey|apikey|api_key|token|key|secret|auth|sign|dlkey|password|rsskey|torrent_pass)%3D)((?:(?!%26|%23|%3B|[&#;\s]).)+)/gi, '$1****');
    }

    function sanitizePTCandidateForStorage(c) {
        if (!c || typeof c !== 'object') return c;
        const copy = Object.assign({}, c);
        if (copy.download_url) copy.download_url = redactSensitiveURL(copy.download_url);
        if (copy.magnet_url) copy.magnet_url = redactSensitiveURL(copy.magnet_url);
        if (copy.guid) copy.guid = redactSensitiveURL(copy.guid);
        return copy;
    }

    function formatSavedClock(ts) {
        const d = new Date(Number(ts) || Date.now());
        if (Number.isNaN(d.getTime())) return '--:--';
        return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
    }

    function savePTLastSearchState() {
        if (!global.localStorage || typeof global.localStorage.setItem !== 'function') return false;
        if (state.ptSearchCandidates.length === 0 && state.ptSearchSiteStatuses.length === 0) return false;
        const savedAt = state.ptLastSavedAt > 0 ? state.ptLastSavedAt : Date.now();
        state.ptLastSavedAt = savedAt;
        let selectedSiteIDs = [];
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            selectedSiteIDs = Array.from(global.document.querySelectorAll('[data-sc-pt-search-site]'))
                .filter(cb => cb.checked)
                .map(cb => Number(cb.getAttribute('data-sc-pt-search-site')))
                .filter(n => Number.isFinite(n) && n > 0);
        }
        const dims = {};
        PT_MP_DIMENSIONS.forEach(d => {
            dims[d.key] = Array.from(state.ptMPFilters[d.key] || []);
        });
        const payload = {
            savedAt,
            keyword: (byId('sc-pt-search-keyword') && byId('sc-pt-search-keyword').value.trim()) || '',
            subscription_id: Number((byId('sc-pt-search-sub') && byId('sc-pt-search-sub').value) || 0),
            media_type: (byId('sc-pt-search-media-type') && byId('sc-pt-search-media-type').value) || '',
            free_only: Boolean(byId('sc-pt-search-free-only') && byId('sc-pt-search-free-only').checked),
            selectedSiteIDs,
            filterSite: state.ptSearchFilterSite || 'all',
            sort: state.ptMPSort || 'default',
            matchedOnly: Boolean(state.ptMPMatchedOnly),
            resFreeOnly: Boolean(state.ptMPFreeOnly),
            missingOnly: Boolean(state.ptMPMissingOnly),
            filterKeyword: String(state.ptMPKeyword || ''),
            dims,
            siteStatuses: Array.isArray(state.ptSearchSiteStatuses) ? state.ptSearchSiteStatuses : [],
            candidates: state.ptSearchCandidates.slice(0, PT_LAST_SEARCH_MAX_CANDIDATES).map(sanitizePTCandidateForStorage),
            pushedKeys: Array.from(state.ptPushedKeys).map(k => redactSensitiveURL(k)),
        };
        try {
            let serialized = JSON.stringify(payload);
            while (serialized.length > PT_LAST_SEARCH_MAX_BYTES && payload.candidates.length > 1) {
                const nextLen = Math.max(1, Math.floor(payload.candidates.length * 0.7));
                payload.candidates = payload.candidates.slice(0, nextLen);
                serialized = JSON.stringify(payload);
            }
            if (serialized.length > PT_LAST_SEARCH_MAX_BYTES) {
                payload.candidates = [];
                serialized = JSON.stringify(payload);
            }
            global.localStorage.setItem(PT_LAST_SEARCH_STORAGE_KEY, serialized);
            return true;
        } catch (_) {
            return false;
        }
    }

    function restorePTLastSearchState() {
        if (state.ptSearchCandidates.length > 0) return false;
        if (!global.localStorage || typeof global.localStorage.getItem !== 'function') return false;
        let raw = null;
        try {
            raw = global.localStorage.getItem(PT_LAST_SEARCH_STORAGE_KEY);
        } catch (_) {
            return false;
        }
        if (!raw) return false;
        let saved;
        try {
            saved = JSON.parse(raw);
        } catch (_) {
            try { global.localStorage.removeItem && global.localStorage.removeItem(PT_LAST_SEARCH_STORAGE_KEY); } catch (_) {}
            return false;
        }
        const savedAt = Number(saved && saved.savedAt);
        if (!saved || !Number.isFinite(savedAt) || (Date.now() - savedAt) > PT_LAST_SEARCH_TTL_MS) {
            try { global.localStorage.removeItem && global.localStorage.removeItem(PT_LAST_SEARCH_STORAGE_KEY); } catch (_) {}
            return false;
        }
        const candidates = Array.isArray(saved.candidates) ? saved.candidates.slice(0, PT_LAST_SEARCH_MAX_CANDIDATES).map(sanitizePTCandidateForStorage) : [];
        const siteStatuses = Array.isArray(saved.siteStatuses) ? saved.siteStatuses : [];
        if (candidates.length === 0 && siteStatuses.length === 0) return false;

        if (byId('sc-pt-search-keyword')) byId('sc-pt-search-keyword').value = String(saved.keyword || '');
        if (byId('sc-pt-search-sub')) byId('sc-pt-search-sub').value = saved.subscription_id > 0 ? String(saved.subscription_id) : '';
        if (byId('sc-pt-search-media-type')) byId('sc-pt-search-media-type').value = String(saved.media_type || '');
        if (byId('sc-pt-search-free-only')) byId('sc-pt-search-free-only').checked = Boolean(saved.free_only);

        if (Array.isArray(saved.selectedSiteIDs) && saved.selectedSiteIDs.length > 0 && global.document && typeof global.document.querySelectorAll === 'function') {
            const selSet = new Set(saved.selectedSiteIDs.map(Number));
            const cbs = Array.from(global.document.querySelectorAll('[data-sc-pt-search-site]'));
            if (cbs.length > 0) {
                cbs.forEach(cb => {
                    cb.checked = selSet.has(Number(cb.getAttribute('data-sc-pt-search-site')));
                });
                syncPTSiteSelectionUI(true);
            }
        }

        state.ptSearchFilterSite = String(saved.filterSite || 'all');
        state.ptMPSort = String(saved.sort || 'default');
        state.ptMPMatchedOnly = Boolean(saved.matchedOnly);
        state.ptMPFreeOnly = Boolean(saved.resFreeOnly);
        state.ptMPMissingOnly = Boolean(saved.missingOnly);
        state.ptMPKeyword = String(saved.filterKeyword || '');

        if (byId('sc-pt-res-sort')) byId('sc-pt-res-sort').value = state.ptMPSort;
        if (byId('sc-pt-res-matched-only')) byId('sc-pt-res-matched-only').checked = state.ptMPMatchedOnly;
        if (byId('sc-pt-res-free-only')) byId('sc-pt-res-free-only').checked = state.ptMPFreeOnly;
        if (byId('sc-pt-res-missing-only')) byId('sc-pt-res-missing-only').checked = state.ptMPMissingOnly;
        if (byId('sc-pt-res-filter')) byId('sc-pt-res-filter').value = state.ptMPKeyword;

        PT_MP_DIMENSIONS.forEach(d => {
            const arr = saved.dims && Array.isArray(saved.dims[d.key]) ? saved.dims[d.key] : [];
            state.ptMPFilters[d.key] = new Set(arr);
        });

        state.ptSearchCandidates = candidates;
        state.ptSearchSiteStatuses = siteStatuses;
        state.ptPushedKeys = new Set(Array.isArray(saved.pushedKeys) ? saved.pushedKeys.map(k => redactSensitiveURL(k)) : []);
        state.ptRestoredAt = savedAt;
        state.ptLastSavedAt = savedAt;

        renderPTSearchResults(null);
        return true;
    }

    function clearSavedPTSearch() {
        try {
            if (global.localStorage && typeof global.localStorage.removeItem === 'function') {
                global.localStorage.removeItem(PT_LAST_SEARCH_STORAGE_KEY);
            }
        } catch (_) {}
        state.ptSearchCandidates = [];
        state.ptSearchSiteStatuses = [];
        state.ptPushedKeys.clear();
        state.ptRestoredAt = 0;
        state.ptLastSavedAt = 0;
        closePTMPPopover();
        resetPTMPFilters({ render: false, resetSort: false });
        const statusBox = byId('sc-pt-search-status');
        if (statusBox) {
            statusBox.innerHTML = '';
            statusBox.classList.add('hidden');
        }
        const controls = byId('sc-pt-result-controls');
        if (controls) controls.classList.add('hidden');
        const banner = byId('sc-pt-missing-banner');
        if (banner) {
            banner.innerHTML = '';
            banner.classList.add('hidden');
        }
        const tbody = byId('sc-pt-search-tbody');
        if (tbody) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">输入关键词或选择订阅后点击「开始搜种」</td></tr>';
        }
    }

    function formatEpisodeRanges(nums) {
        if (!nums) return '';
        const unique = Array.from(new Set(
            Array.from(nums)
                .map(n => Number(n))
                .filter(n => Number.isInteger(n) && n > 0)
        )).sort((a, b) => a - b);
        if (unique.length === 0) return '';
        const segments = [];
        let start = unique[0];
        let prev = unique[0];
        for (let i = 1; i <= unique.length; i++) {
            const cur = unique[i];
            if (cur === prev + 1) {
                prev = cur;
            } else {
                segments.push(start === prev
                    ? ('E' + padTwoDigits(start))
                    : ('E' + padTwoDigits(start) + '-E' + padTwoDigits(prev)));
                start = cur;
                prev = cur;
            }
        }
        if (segments.length > 4) {
            return segments.slice(0, 4).join(', ') + ' 等 ' + unique.length + ' 集';
        }
        return segments.join(', ');
    }

    function resolvePTMissingContext(subID, keyword, subscriptions) {
        const list = Array.isArray(subscriptions) ? subscriptions : [];
        const norm = s => String(s == null ? '' : s).trim().toLowerCase();
        const sid = Number(subID || 0);
        let sub = null;
        let autoMatched = false;

        if (sid > 0) {
            const found = list.find(s => s && Number(s.id) === sid);
            if (!found || found.media_type !== 'tv') return null;
            sub = found;
        } else {
            const kw = norm(keyword);
            if (!kw) return null;
            const tvSubs = list.filter(s => s && s.media_type === 'tv');
            const exact = tvSubs.filter(s => norm(s.title) === kw || (s.original_title && norm(s.original_title) === kw));
            if (exact.length === 1) {
                sub = exact[0];
                autoMatched = true;
            } else if (exact.length > 1) {
                const activeExact = exact.filter(s => s.status === 'active');
                if (activeExact.length === 1) {
                    sub = activeExact[0];
                    autoMatched = true;
                }
            } else {
                const partial = tvSubs.filter(s => {
                    const t = norm(s.title);
                    const ot = norm(s.original_title);
                    return (t && (t.indexOf(kw) !== -1 || kw.indexOf(t) !== -1))
                        || (ot && (ot.indexOf(kw) !== -1 || kw.indexOf(ot) !== -1));
                });
                if (partial.length === 1) {
                    sub = partial[0];
                    autoMatched = true;
                } else if (partial.length > 1) {
                    const activePartial = partial.filter(s => s.status === 'active');
                    if (activePartial.length === 1) {
                        sub = activePartial[0];
                        autoMatched = true;
                    }
                }
            }
        }
        if (!sub) return null;

        const season = Number(sub.season || 0);
        const startEp = Math.max(1, Number(sub.start_episode || 1));
        const totalEps = Number(sub.total_episodes || 0);
        const downloadedSet = new Set();
        if (Array.isArray(sub.downloaded_episodes)) {
            sub.downloaded_episodes.forEach(ep => {
                const n = Number(ep);
                if (Number.isInteger(n) && n > 0) downloadedSet.add(n);
            });
        }
        const downloadedCount = downloadedSet.size;
        const missingEpisodes = [];
        const missingSet = new Set();
        if (totalEps > 0) {
            for (let ep = startEp; ep <= totalEps; ep++) {
                if (!downloadedSet.has(ep)) {
                    missingEpisodes.push(ep);
                    missingSet.add(ep);
                }
            }
        }
        return {
            subscription: sub,
            id: sub.id,
            title: sub.title || '',
            season,
            startEp,
            totalEps,
            downloadedSet,
            downloadedCount,
            missingEpisodes,
            missingSet,
            missingCount: missingEpisodes.length,
            missingRangesText: formatEpisodeRanges(missingEpisodes),
            autoMatched,
        };
    }

    function extractPTEpisodeRange(c) {
        if (!c) return null;
        const structEp = Number(c.episode || 0);
        if (Number.isFinite(structEp) && structEp > 0) {
            const start = Math.floor(structEp);
            const endRaw = Number(c.episode_end || 0);
            const end = Number.isFinite(endRaw) && endRaw >= start ? Math.floor(endRaw) : start;
            return { start, end, isSeasonPack: false };
        }
        const text = [c.title || '', c.subtitle || ''].filter(Boolean).join(' ');
        if (!text) return null;

        // Ranges
        let m = text.match(/S\d{1,2}E(\d{1,4})\s*[-~～]\s*S\d{1,2}E(\d{1,4})(?!\d)/i)
            || text.match(/S\d{1,2}E(\d{1,4})\s*[-~～]\s*E?(\d{1,4})(?!\d)/i)
            || text.match(/(?:^|[\s.\[\(_\-【（])EP?(\d{1,4})\s*[-~～]\s*EP?(\d{1,4})(?=$|[\s.\]\)\-_】）])/i)
            || text.match(/第\s*(\d{1,4})\s*[-~～至到]\s*第?\s*(\d{1,4})\s*集/);
        if (m) {
            const s = Number(m[1]);
            const e = Number(m[2]);
            if (s > 0 && e >= s && e <= 9999) {
                return { start: s, end: e, isSeasonPack: false };
            }
        }
        m = text.match(/全\s*(\d{1,4})\s*集/) || text.match(/更新至第?\s*(\d{1,4})\s*集/);
        if (m) {
            const n = Number(m[1]);
            if (n > 0 && n <= 9999) {
                return { start: 1, end: n, isSeasonPack: false };
            }
        }

        // Single episode
        m = text.match(/S\d{1,2}E(\d{1,4})(?!\d)/i)
            || text.match(/(?:^|[\s.\[\(_\-【（])EP?(\d{1,4})(?=$|[\s.\]\)\-_】）])/i)
            || text.match(/第\s*(\d{1,4})\s*集/);
        if (m) {
            const ep = Number(m[1]);
            if (ep > 0 && ep <= 9999) {
                return { start: ep, end: ep, isSeasonPack: false };
            }
        }

        // Season pack
        if (/\bcomplete\b|全集|全季/i.test(text)) {
            return { isSeasonPack: true };
        }
        const seasonTag = extractPTSeason(c);
        if (seasonTag && seasonTag !== '无季标') {
            return { isSeasonPack: true };
        }
        return null;
    }

    function evaluatePTCandidateMissing(c, meta, ctx) {
        if (!ctx) return { status: 'unknown', matchedMissing: [], label: '' };
        const metaSeason = (meta && meta.season) || extractPTSeason(c);
        if (ctx.season > 0) {
            const rangeM = String(metaSeason || '').match(/^S(\d{2})-S(\d{2})$/);
            if (rangeM) {
                const s1 = Number(rangeM[1]);
                const s2 = Number(rangeM[2]);
                if (ctx.season < s1 || ctx.season > s2) {
                    return { status: 'wrong_season', matchedMissing: [], label: '非当前季' };
                }
            } else {
                let candSeason = Number(c && c.season || 0);
                if (!(candSeason > 0)) {
                    const singleM = String(metaSeason || '').match(/^S(\d{2})$/);
                    if (singleM) candSeason = Number(singleM[1]);
                }
                if (candSeason > 0 && candSeason !== ctx.season) {
                    return { status: 'wrong_season', matchedMissing: [], label: '非当前季' };
                }
            }
        }

        const range = extractPTEpisodeRange(c);
        if (!range) {
            return { status: 'unknown', matchedMissing: [], label: '' };
        }
        if (range.isSeasonPack) {
            if (ctx.missingCount > 0 || ctx.totalEps === 0) {
                return { status: 'missing', matchedMissing: ctx.missingEpisodes.slice(), label: '全季包·含缺集' };
            }
            return { status: 'downloaded', matchedMissing: [], label: '全季已入库' };
        }

        const matchedMissing = [];
        if (ctx.totalEps > 0) {
            for (let i = 0; i < ctx.missingEpisodes.length; i++) {
                const ep = ctx.missingEpisodes[i];
                if (ep >= range.start && ep <= range.end) {
                    matchedMissing.push(ep);
                }
            }
        } else {
            const effStart = Math.max(range.start, ctx.startEp);
            const cap = Math.min(range.end, effStart + 5000);
            for (let ep = effStart; ep <= cap; ep++) {
                if (!ctx.downloadedSet.has(ep)) {
                    matchedMissing.push(ep);
                }
            }
        }
        if (matchedMissing.length > 0) {
            const label = (range.start === range.end && matchedMissing.length === 1)
                ? ('缺集 E' + padTwoDigits(matchedMissing[0]))
                : ('含缺集 ' + formatEpisodeRanges(matchedMissing));
            return { status: 'missing', matchedMissing, label };
        }
        if (ctx.totalEps > 0) {
            let hasOutOfRangeUndownloaded = false;
            if (range.start < ctx.startEp) {
                const lowEnd = Math.min(range.end, ctx.startEp - 1);
                for (let ep = range.start; ep <= lowEnd; ep++) {
                    if (!ctx.downloadedSet.has(ep)) {
                        hasOutOfRangeUndownloaded = true;
                        break;
                    }
                }
            }
            if (!hasOutOfRangeUndownloaded && range.end > ctx.totalEps) {
                const highStart = Math.max(range.start, ctx.totalEps + 1);
                const highCap = Math.min(range.end, highStart + 5000);
                for (let ep = highStart; ep <= highCap; ep++) {
                    if (!ctx.downloadedSet.has(ep)) {
                        hasOutOfRangeUndownloaded = true;
                        break;
                    }
                }
            }
            if (hasOutOfRangeUndownloaded) {
                return { status: 'unknown', matchedMissing: [], label: '' };
            }
        } else if (range.start < ctx.startEp) {
            const lowEnd = Math.min(range.end, ctx.startEp - 1);
            for (let ep = range.start; ep <= lowEnd; ep++) {
                if (!ctx.downloadedSet.has(ep)) {
                    return { status: 'unknown', matchedMissing: [], label: '' };
                }
            }
        }
        const epLabel = range.start === range.end
            ? ('E' + padTwoDigits(range.start))
            : ('E' + padTwoDigits(range.start) + '-E' + padTwoDigits(range.end));
        return { status: 'downloaded', matchedMissing: [], label: '已入库 ' + epLabel };
    }

    function getCurrentPTMissingContext() {
        const subID = Number((byId('sc-pt-search-sub') && byId('sc-pt-search-sub').value) || 0);
        const keyword = (byId('sc-pt-search-keyword') && byId('sc-pt-search-keyword').value.trim()) || '';
        const pool = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
        return resolvePTMissingContext(subID, keyword, pool);
    }

    function padTwoDigits(n) {
        return String(Math.floor(Number(n) || 0)).padStart(2, '0');
    }

    function ptCandidateSearchText(c) {
        if (!c) return '';
        return [
            c.title || '',
            c.subtitle || '',
            Array.isArray(c.matched_tags) ? c.matched_tags.join(' ') : '',
        ].filter(Boolean).join(' ');
    }

    function extractPTSite(c) {
        if (!c) return '未知站点';
        const name = String(c.site_name || '').trim();
        if (name) return name;
        const domain = String(c.site_domain || '').trim();
        if (domain) return domain;
        return '未知站点';
    }

    function extractPTSeason(c) {
        if (!c) return '无季标';
        const text = [c.title || '', c.subtitle || ''].filter(Boolean).join(' ');

        const rangeMatch = text.match(/(?:^|[\s.\[\(_\-【（])S(\d{1,2})\s*[-~～]\s*S?(\d{1,2})(?=$|[\s.\]\)\-_】）])/i)
            || text.match(/\bSeason\s*(\d{1,2})\s*[-~～]\s*(?:Season\s*)?(\d{1,2})\b/i)
            || text.match(/第\s*(\d{1,2})\s*[-~～至到]\s*(?:第\s*)?(\d{1,2})\s*季/);
        if (rangeMatch) {
            const s1 = Number(rangeMatch[1]);
            const s2 = Number(rangeMatch[2]);
            if (s1 > 0 && s2 > s1 && s2 <= 99) {
                return 'S' + padTwoDigits(s1) + '-S' + padTwoDigits(s2);
            }
        }

        const structuredSeason = Number(c.season || 0);
        if (Number.isFinite(structuredSeason) && structuredSeason > 0 && structuredSeason <= 99) {
            return 'S' + padTwoDigits(structuredSeason);
        }

        const singleMatch = text.match(/(?:^|[\s.\[\(_\-【（])S(\d{1,2})(?:E\d{1,3}|[\s.\]\)\-_】）]|$)/i)
            || text.match(/\bSeason\s*(\d{1,2})\b/i)
            || text.match(/第\s*(\d{1,2})\s*季/);
        if (singleMatch) {
            const s = Number(singleMatch[1]);
            if (s > 0 && s <= 99) return 'S' + padTwoDigits(s);
        }

        const cnMatch = text.match(/第([一二三四五六七八九十])季/);
        if (cnMatch && CN_SEASON_NUMS[cnMatch[1]]) {
            return 'S' + padTwoDigits(CN_SEASON_NUMS[cnMatch[1]]);
        }

        if (/\b(?:complete|full)[\s._-]*series\b|全季|全部季|全套合集/i.test(text)) {
            return '全季';
        }

        return '无季标';
    }

    function extractPTPromotion(c) {
        if (!c) return '普通';
        if (c.is_2x_free) return '2xFree';

        const disc = String(c.discount || '').trim();
        if (disc) {
            const u = disc.toUpperCase();
            if ((u.indexOf('2X') !== -1 || u.indexOf('双倍') !== -1 || u.indexOf('2倍') !== -1) && (u.indexOf('FREE') !== -1 || u.indexOf('免费') !== -1)) {
                return '2xFree';
            }
            if ((u.indexOf('2X') !== -1 || u.indexOf('双倍') !== -1) && u.indexOf('50') !== -1) {
                return '2x50%';
            }
            if ((u.indexOf('2X') !== -1 || u.indexOf('双倍') !== -1) && u.indexOf('30') !== -1) {
                return '2x30%';
            }
            if (u.indexOf('FREE') !== -1 || u.indexOf('免费') !== -1) {
                return 'Free';
            }
            if (u.indexOf('50') !== -1 || u.indexOf('半价') !== -1) {
                return '50%';
            }
            if (u.indexOf('30') !== -1) {
                return '30%';
            }
            if (/^_?2X(?:UP|_UP)?$|2X上传|双倍上传/.test(u)) {
                return '2x';
            }
            if (u !== 'NORMAL' && u !== '普通' && u !== 'NONE') {
                return disc;
            }
        }

        if (c.is_free) return 'Free';

        const hay = ptCandidateSearchText(c);
        if (/(?:2x[\s._-]*free|_2x_free|free[\s._-]*2x|2x免费|2倍免费|双倍免费)/i.test(hay)) {
            return '2xFree';
        }
        if (/(?:2x[\s._-]*50%|_2x_percent_50|2x半价|双倍50%)/i.test(hay)) {
            return '2x50%';
        }
        if (/(?:2x[\s._-]*30%|_2x_percent_30)/i.test(hay)) {
            return '2x30%';
        }
        const cleanedFreeHay = hay.replace(/\b(?:ad|drm|region|royalty|hands|tax|risk|error|bug)[\s._-]*free\b/gi, '');
        if (/(?:\[free\]|\(free\)|【免费】|\[免费\]|\bfree\b|免费下载|免费种)/i.test(cleanedFreeHay)) {
            return 'Free';
        }
        if (/(?:\[50%\]|\(50%\)|\b50%\s*(?:off|down|免费)?\b|半价)/i.test(hay)) {
            return '50%';
        }
        if (/(?:\[30%\]|\(30%\)|\b30%\s*(?:off|down)?\b)/i.test(hay)) {
            return '30%';
        }
        if (/(?:\[2x\]|\(2x\)|\b2xup\b|2x上传|双倍上传)/i.test(hay)) {
            return '2x';
        }
        return '普通';
    }

    function extractPTVideoCodec(c) {
        if (!c) return '未标明';
        const explicit = String(c.video_codec || c.codec || '').trim();
        const hay = [explicit, ptCandidateSearchText(c)].filter(Boolean).join(' ');
        if (/(?:^|[\s.\[\(_\-/])(?:HEVC|H\.?265|x265)(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'H.265 / HEVC';
        }
        if (/(?:^|[\s.\[\(_\-/])(?:AVC|H\.?264|x264)(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'H.264 / AVC';
        }
        if (/(?:^|[\s.\[\(_\-/])AV1(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'AV1';
        }
        if (/(?:^|[\s.\[\(_\-/])VP9(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'VP9';
        }
        if (/(?:^|[\s.\[\(_\-/])VC-?1(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'VC-1';
        }
        if (/(?:^|[\s.\[\(_\-/])MPEG-?2(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'MPEG2';
        }
        if (/(?:^|[\s.\[\(_\-/])XviD(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'XviD';
        }
        if (/(?:^|[\s.\[\(_\-/])DivX(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'DivX';
        }
        return '未标明';
    }

    function extractPTQuality(c) {
        if (!c) return '其他';
        const explicit = String(c.quality || c.source || '').trim();
        const hay = [explicit, ptCandidateSearchText(c)].filter(Boolean).join(' ');
        if (/(?:^|[\s.\[\(_\-/])(?:BD-?)?REMUX(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'Remux';
        }
        if (/\.iso(?=$|[\s.\]\)\-_])|(?:^|[\s.\[\(_\-/])(?:BDMV|UHD[\s._-]*BD|Blu-?Ray[\s._-]*DIY|DIY[\s._-]*BDMV|FULL[\s._-]*DISC|DVDISO)(?=$|[\s.\]\)\-_/])|原盘/i.test(hay)) {
            return '原盘/ISO';
        }
        if (/(?:^|[\s.\[\(_\-/])BD-?Rip(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'BDRip';
        }
        if (/(?:^|[\s.\[\(_\-/])(?:UHD[\s._-]*)?Blu-?Ray(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'BluRay';
        }
        if (/(?:^|[\s.\[\(_\-/])WEB-?DL(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'WEB-DL';
        }
        if (/(?:^|[\s.\[\(_\-/])WEB-?Rip(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'WEBRip';
        }
        if (/(?:^|[\s.\[\(_\-/])HDTV(?:Rip)?(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'HDTV';
        }
        if (/(?:^|[\s.\[\(_\-/])DVD-?Rip(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'DVDRip';
        }
        if (/(?:^|[\s.\[\(_\-/])HD-?Rip(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'HDRip';
        }
        if (/(?:^|[\s.\[\(_\-/])WEB(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return 'WEB-DL';
        }
        return '其他';
    }

    function extractPTResolution(c) {
        if (!c) return '未标明';
        const explicit = String(c.resolution || '').trim();
        const hay = [explicit, ptCandidateSearchText(c)].filter(Boolean).join(' ');
        if (/(?:^|[\s.\[\(_\-/])(?:4320p|8K)(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return '4320p / 8K';
        }
        if (/(?:^|[\s.\[\(_\-/])(?:2160p|4K|UHD)(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return '2160p / 4K';
        }
        if (/(?:^|[\s.\[\(_\-/])1080p(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return '1080p';
        }
        if (/(?:^|[\s.\[\(_\-/])1080i(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return '1080i';
        }
        if (/(?:^|[\s.\[\(_\-/])720p(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return '720p';
        }
        if (/(?:^|[\s.\[\(_\-/])(?:480[pi]|576[pi]|SD)(?=$|[\s.\]\)\-_/])/i.test(hay)) {
            return '480p / SD';
        }
        return '未标明';
    }

    function isValidReleaseGroupToken(raw) {
        const token = String(raw == null ? '' : raw).trim().replace(/^[\s._-]+|[\s._-]+$/g, '');
        if (!token || token.length < 2 || token.length > 32) return false;
        if (/^\d+(?:\.\d+)?$/.test(token)) return false;
        if (/^S\d{1,2}(?:E\d{1,3})?$/i.test(token) || /^E\d{1,3}$/i.test(token)) return false;
        const compact = token.replace(/[^A-Za-z0-9]/g, '').toUpperCase();
        if (!compact || PT_RELEASE_GROUP_STOPWORDS.has(compact)) return false;
        if (PT_BRACKET_IGNORED_RE.test(token)) return false;
        return true;
    }

    function extractPTReleaseGroup(c) {
        if (!c) return '未知';
        const structured = [c.release_group, c.group, c.subgroup];
        for (let i = 0; i < structured.length; i++) {
            const val = String(structured[i] || '').trim();
            if (val && isValidReleaseGroupToken(val)) return val;
        }

        let title = String(c.title || '').trim();
        if (!title) return '未知';
        title = title.replace(/\.(?:mkv|mp4|iso|ts|avi|m2ts|strm|nfo|torrent)$/i, '').trim();

        // Pattern 1: -Group@Site or -Group at end
        const dashAtMatch = title.match(/-([A-Za-z0-9][A-Za-z0-9._]{1,20}@[A-Za-z0-9][A-Za-z0-9._]{1,20})$/);
        if (dashAtMatch && isValidReleaseGroupToken(dashAtMatch[1])) {
            return dashAtMatch[1];
        }

        // Pattern 2: @Group at end
        const atMatch = title.match(/@([A-Za-z0-9][A-Za-z0-9._-]{1,26})$/);
        if (atMatch && isValidReleaseGroupToken(atMatch[1])) {
            return atMatch[1];
        }

        // Pattern 3: -Group at end (safe against WEB-DL, DTS-HD, VC-1, etc.)
        const dashMatch = title.match(/-([A-Za-z0-9][A-Za-z0-9._]{1,26})$/);
        if (dashMatch && isValidReleaseGroupToken(dashMatch[1])) {
            return dashMatch[1];
        }

        // Pattern 4: trailing [Group] or leading [Group]
        const trailBracket = title.match(/\[([^\[\]]{2,28})\]$/);
        if (trailBracket && isValidReleaseGroupToken(trailBracket[1])) {
            return trailBracket[1].trim();
        }
        const leadBracket = title.match(/^\[([^\[\]]{2,28})\]/);
        if (leadBracket && isValidReleaseGroupToken(leadBracket[1])) {
            return leadBracket[1].trim();
        }

        return '未知';
    }

    function extractPTCandidateMeta(c) {
        return {
            site: extractPTSite(c),
            season: extractPTSeason(c),
            promotion: extractPTPromotion(c),
            videoCodec: extractPTVideoCodec(c),
            quality: extractPTQuality(c),
            resolution: extractPTResolution(c),
            releaseGroup: extractPTReleaseGroup(c),
        };
    }

    function parsePTPubDateTimestamp(raw) {
        const s = String(raw == null ? '' : raw).trim();
        if (!s) return 0;
        let ts = Date.parse(s);
        if (Number.isFinite(ts)) return ts;
        if (/^\d{4}-\d{2}-\d{2}\s+\d{2}:\d{2}/.test(s)) {
            ts = Date.parse(s.replace(/\s+/, 'T'));
            if (Number.isFinite(ts)) return ts;
        }
        const numeric = Number(s);
        if (Number.isFinite(numeric) && numeric > 0) {
            return numeric < 1e12 ? numeric * 1000 : numeric;
        }
        return 0;
    }

    function sortPTDimensionOptions(dim, entries) {
        const orderMaps = {
            promotion: ['2xFree', 'Free', '2x50%', '50%', '2x30%', '30%', '2x', '普通'],
            videoCodec: ['H.265 / HEVC', 'H.264 / AVC', 'AV1', 'VP9', 'VC-1', 'MPEG2', 'XviD', 'DivX', '未标明'],
            quality: ['Remux', '原盘/ISO', 'BluRay', 'WEB-DL', 'WEBRip', 'BDRip', 'HDTV', 'DVDRip', 'HDRip', '其他'],
            resolution: ['4320p / 8K', '2160p / 4K', '1080p', '1080i', '720p', '480p / SD', '未标明'],
        };
        const tailValues = new Set(['无季标', '普通', '未标明', '其他', '未知', '未知站点']);
        return entries.slice().sort((a, b) => {
            const aTail = tailValues.has(a.value) ? 1 : 0;
            const bTail = tailValues.has(b.value) ? 1 : 0;
            if (aTail !== bTail) return aTail - bTail;
            if (orderMaps[dim]) {
                const ia = orderMaps[dim].indexOf(a.value);
                const ib = orderMaps[dim].indexOf(b.value);
                if (ia !== -1 || ib !== -1) {
                    if (ia === -1) return 1;
                    if (ib === -1) return -1;
                    return ia - ib;
                }
            }
            if (dim === 'season') {
                if (a.value === '全季') return -1;
                if (b.value === '全季') return 1;
                return a.value.localeCompare(b.value, 'zh-CN');
            }
            return (b.count - a.count) || a.value.localeCompare(b.value, 'zh-CN');
        });
    }

    function candidateMatchesPTFilters(entry, skipDim) {
        const c = entry.c;
        const meta = entry.meta;
        for (let i = 0; i < PT_MP_DIMENSIONS.length; i++) {
            const dimKey = PT_MP_DIMENSIONS[i].key;
            if (dimKey === skipDim) continue;
            const selectedSet = state.ptMPFilters[dimKey];
            if (selectedSet && selectedSet.size > 0 && !selectedSet.has(meta[dimKey])) {
                return false;
            }
        }
        if (state.ptMPMatchedOnly && !c.rule_matched) {
            return false;
        }
        if (state.ptMPFreeOnly && !(c.is_free || c.is_2x_free || meta.promotion === 'Free' || meta.promotion === '2xFree')) {
            return false;
        }
        if (state.ptMPMissingOnly && entry.missingCtx) {
            if (!entry.missingEval || entry.missingEval.status !== 'missing') {
                return false;
            }
        }
        const kw = String(state.ptMPKeyword || '').trim().toLowerCase();
        if (kw) {
            const hay = [
                c.title || '',
                c.subtitle || '',
                c.site_name || '',
                meta.season,
                meta.promotion,
                meta.videoCodec,
                meta.quality,
                meta.resolution,
                meta.releaseGroup,
                Array.isArray(c.matched_tags) ? c.matched_tags.join(' ') : '',
            ].join(' ').toLowerCase();
            if (hay.indexOf(kw) === -1) return false;
        }
        return true;
    }

    function aggregatePTFilterOptions(annotatedEntries) {
        const optionsByDim = {};
        PT_MP_DIMENSIONS.forEach(dim => {
            const allValues = new Map();
            annotatedEntries.forEach(entry => {
                const v = entry.meta[dim.key];
                if (!allValues.has(v)) allValues.set(v, 0);
            });
            annotatedEntries.forEach(entry => {
                if (candidateMatchesPTFilters(entry, dim.key)) {
                    const v = entry.meta[dim.key];
                    allValues.set(v, (allValues.get(v) || 0) + 1);
                }
            });
            const list = [];
            allValues.forEach((count, value) => {
                list.push({ value, count });
            });
            optionsByDim[dim.key] = sortPTDimensionOptions(dim.key, list);
        });
        return optionsByDim;
    }

    function countActivePTMPFilters() {
        let count = 0;
        PT_MP_DIMENSIONS.forEach(d => {
            if (state.ptMPFilters[d.key]) count += state.ptMPFilters[d.key].size;
        });
        if (state.ptMPMatchedOnly) count++;
        if (state.ptMPFreeOnly) count++;
        if (state.ptMPMissingOnly) count++;
        if (String(state.ptMPKeyword || '').trim()) count++;
        return count;
    }

    function syncPTSiteStatusSelectionFromMP() {
        const siteSet = state.ptMPFilters.site;
        if (!siteSet || siteSet.size !== 1) {
            state.ptSearchFilterSite = 'all';
            return;
        }
        const onlyName = Array.from(siteSet)[0];
        const foundStatus = (state.ptSearchSiteStatuses || []).find(st => st.site_name === onlyName);
        if (foundStatus) {
            state.ptSearchFilterSite = String(foundStatus.site_id);
            return;
        }
        const foundCand = (state.ptSearchCandidates || []).find(c => extractPTSite(c) === onlyName);
        state.ptSearchFilterSite = foundCand ? String(foundCand.site_id) : 'all';
    }

    function togglePTMPFilterValue(dim, value, explicitChecked) {
        const set = state.ptMPFilters[dim];
        if (!set || !value) return;
        const shouldAdd = explicitChecked === undefined ? !set.has(value) : Boolean(explicitChecked);
        if (shouldAdd) set.add(value);
        else set.delete(value);
        if (dim === 'site') {
            syncPTSiteStatusSelectionFromMP();
        }
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function clearPTMPDimension(dim) {
        const set = state.ptMPFilters[dim];
        if (!set) return;
        set.clear();
        if (dim === 'site') state.ptSearchFilterSite = 'all';
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function setPTMPMatchedOnly(val) {
        const next = Boolean(val);
        state.ptMPMatchedOnly = next;
        const el = byId('sc-pt-res-matched-only');
        if (el) el.checked = next;
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function setPTMPFreeOnly(val) {
        const next = Boolean(val);
        state.ptMPFreeOnly = next;
        const el = byId('sc-pt-res-free-only');
        if (el) el.checked = next;
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function setPTMPMissingOnly(val) {
        const next = Boolean(val);
        state.ptMPMissingOnly = next;
        const el = byId('sc-pt-res-missing-only');
        if (el) el.checked = next;
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function setPTMPKeyword(val) {
        const next = String(val == null ? '' : val).trim();
        state.ptMPKeyword = next;
        const el = byId('sc-pt-res-filter');
        if (el) el.value = next;
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function setPTMPSort(sortKey) {
        const next = String(sortKey || 'default');
        state.ptMPSort = next;
        const sel = byId('sc-pt-res-sort');
        if (sel) sel.value = next;
        renderPTSearchResults(null);
        savePTLastSearchState();
    }

    function removePTMPActiveTag(kind, val) {
        if (kind === 'matchedOnly') {
            setPTMPMatchedOnly(false);
            return;
        }
        if (kind === 'freeOnly') {
            setPTMPFreeOnly(false);
            return;
        }
        if (kind === 'missingOnly') {
            setPTMPMissingOnly(false);
            return;
        }
        if (kind === 'keyword') {
            setPTMPKeyword('');
            return;
        }
        if (state.ptMPFilters[kind]) {
            state.ptMPFilters[kind].delete(val);
            if (kind === 'site') syncPTSiteStatusSelectionFromMP();
            renderPTSearchResults(null);
            savePTLastSearchState();
        }
    }

    function resetPTMPFilters(options) {
        const opts = options || {};
        PT_MP_DIMENSIONS.forEach(d => {
            if (state.ptMPFilters[d.key]) state.ptMPFilters[d.key].clear();
        });
        state.ptSearchFilterSite = 'all';
        state.ptMPMatchedOnly = false;
        state.ptMPFreeOnly = false;
        state.ptMPMissingOnly = false;
        state.ptMPKeyword = '';
        const matchedEl = byId('sc-pt-res-matched-only');
        if (matchedEl) matchedEl.checked = false;
        const freeEl = byId('sc-pt-res-free-only');
        if (freeEl) freeEl.checked = false;
        const missingEl = byId('sc-pt-res-missing-only');
        if (missingEl) missingEl.checked = false;
        const kwEl = byId('sc-pt-res-filter');
        if (kwEl) kwEl.value = '';
        if (opts.resetSort) {
            state.ptMPSort = 'default';
            const sortEl = byId('sc-pt-res-sort');
            if (sortEl) sortEl.value = 'default';
        }
        if (opts.render !== false) {
            renderPTSearchResults(null);
            savePTLastSearchState();
        }
    }

    function positionPTMPPopover(popoverEl, triggerEl) {
        if (!popoverEl || !popoverEl.style) return;
        if (!triggerEl || typeof triggerEl.getBoundingClientRect !== 'function') {
            popoverEl.style.left = '0px';
            return;
        }
        const shell = byId('sc-pt-result-controls');
        if (!shell || typeof shell.getBoundingClientRect !== 'function') {
            popoverEl.style.left = '0px';
            return;
        }
        try {
            const shellRect = shell.getBoundingClientRect();
            const trigRect = triggerEl.getBoundingClientRect();
            const popWidth = popoverEl.offsetWidth || 264;
            const maxLeft = Math.max(0, (shellRect.width || 320) - popWidth);
            const desired = Math.max(0, Math.min(maxLeft, trigRect.left - shellRect.left));
            popoverEl.style.left = Math.round(desired) + 'px';
        } catch (_) {
            popoverEl.style.left = '0px';
        }
    }

    function closePTMPPopover() {
        state.ptMPOpenPopover = '';
        const sortMenu = byId('sc-pt-mp-sort-menu');
        const dimPopover = byId('sc-pt-mp-dim-popover');
        const allPanel = byId('sc-pt-mp-all-panel');
        if (sortMenu) sortMenu.classList.add('hidden');
        if (dimPopover) dimPopover.classList.add('hidden');
        if (allPanel) allPanel.classList.add('hidden');
        syncPTMPToolbarOpenState();
    }

    function togglePTMPPopover(target, triggerEl) {
        if (!target || state.ptMPOpenPopover === target) {
            closePTMPPopover();
            return;
        }
        state.ptMPOpenPopover = target;
        renderPTSearchResults(null);
        if (target === 'sort') {
            positionPTMPPopover(byId('sc-pt-mp-sort-menu'), triggerEl || byId('sc-pt-mp-sort-btn'));
        } else if (target !== 'all') {
            positionPTMPPopover(byId('sc-pt-mp-dim-popover'), triggerEl);
        }
    }

    function syncPTMPToolbarOpenState() {
        const sortBtn = byId('sc-pt-mp-sort-btn');
        if (sortBtn) {
            const sortOpen = state.ptMPOpenPopover === 'sort';
            sortBtn.classList.toggle('is-open', sortOpen);
            sortBtn.setAttribute('aria-expanded', sortOpen ? 'true' : 'false');
        }
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-mp-dim]').forEach(btn => {
                const dim = btn.getAttribute('data-sc-mp-dim');
                const open = state.ptMPOpenPopover === dim;
                btn.classList.toggle('is-open', open);
                btn.setAttribute('aria-expanded', open ? 'true' : 'false');
            });
        }
    }

    function getPTMPSortLabel(sortKey) {
        const found = PT_MP_SORT_OPTIONS.find(o => o.key === sortKey);
        if (found) return found.label;
        if (sortKey === 'size_asc') return '文件大小 ↑';
        return '默认';
    }

    function renderPTMPControlsUI(annotatedEntries, filteredEntries, optionsByDim, sortBy, missingCtx) {
        const total = annotatedEntries.length;
        const matched = filteredEntries.length;
        const activeFilterCount = countActivePTMPFilters();
        const missingMatchCount = missingCtx
            ? annotatedEntries.filter(e => e.missingEval && e.missingEval.status === 'missing').length
            : 0;

        // 1. Left purple resource count pill
        const countTextEl = byId('sc-pt-mp-count-text');
        if (countTextEl) {
            countTextEl.textContent = activeFilterCount > 0
                ? (matched + ' / ' + total + ' 个资源')
                : (matched + ' 个资源');
        }

        // 2. Sort button label & active state
        const sortLabelEl = byId('sc-pt-mp-sort-label');
        if (sortLabelEl) {
            sortLabelEl.textContent = getPTMPSortLabel(sortBy);
        }
        const sortBtn = byId('sc-pt-mp-sort-btn');
        if (sortBtn) {
            sortBtn.classList.toggle('is-selected', sortBy !== 'default');
        }

        // 2b. Missing-episode toggle button & banner
        const missingBtn = byId('sc-pt-mp-missing-btn');
        if (missingBtn) {
            missingBtn.classList.toggle('is-selected', Boolean(state.ptMPMissingOnly));
            missingBtn.setAttribute('aria-pressed', state.ptMPMissingOnly ? 'true' : 'false');
        }
        const missingBanner = byId('sc-pt-missing-banner');
        if (missingBanner) {
            if (missingCtx) {
                const seasonStr = missingCtx.season > 0 ? (' S' + padTwoDigits(missingCtx.season)) : '';
                let detail = '';
                if (missingCtx.totalEps > 0) {
                    detail = missingCtx.missingCount > 0
                        ? ('已入库 ' + missingCtx.downloadedCount + '/' + missingCtx.totalEps + ' 集 · 还差 ' + missingCtx.missingCount + ' 集（' + missingCtx.missingRangesText + '）')
                        : ('已入库 ' + missingCtx.downloadedCount + '/' + missingCtx.totalEps + ' 集 · 全部集数已入库');
                } else {
                    detail = '已入库 ' + missingCtx.downloadedCount + ' 集';
                }
                missingBanner.classList.remove('hidden');
                missingBanner.classList.remove('is-warn');
                missingBanner.innerHTML = '<span class="sc-mp-missing-banner-text">'
                    + '<i class="fa-solid fa-tv text-xs" aria-hidden="true"></i>'
                    + '<span>追更比对：' + escapeHTML(missingCtx.title + seasonStr) + ' · ' + escapeHTML(detail) + '</span>'
                    + '</span>'
                    + '<button type="button" class="sc-mini-btn" data-sc-mp-missing-toggle="true">'
                    + (state.ptMPMissingOnly ? '显示全部种子' : '仅看还差集')
                    + '</button>';
            } else if (state.ptMPMissingOnly) {
                missingBanner.classList.remove('hidden');
                missingBanner.classList.add('is-warn');
                missingBanner.innerHTML = '<span class="sc-mp-missing-banner-text">'
                    + '<i class="fa-solid fa-circle-info text-xs" aria-hidden="true"></i>'
                    + '<span>未匹配到在追剧集，请在上方「绑定内容订阅」选择剧集后筛选还差集</span>'
                    + '</span>';
            } else {
                missingBanner.classList.add('hidden');
                missingBanner.classList.remove('is-warn');
                missingBanner.innerHTML = '';
            }
        }

        // 3. 7 Dimension pills + 综合筛选 pill badges & active highlight
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-mp-dim]').forEach(btn => {
                const dim = btn.getAttribute('data-sc-mp-dim');
                const count = dim === 'all'
                    ? activeFilterCount
                    : ((state.ptMPFilters[dim] && state.ptMPFilters[dim].size) || 0);
                btn.classList.toggle('is-selected', count > 0);
            });
            global.document.querySelectorAll('[data-sc-mp-badge]').forEach(badge => {
                const dim = badge.getAttribute('data-sc-mp-badge');
                if (dim === 'missing') {
                    const showCount = missingCtx ? missingMatchCount : 0;
                    badge.textContent = String(showCount);
                    badge.classList.toggle('hidden', showCount <= 0);
                    return;
                }
                const count = dim === 'all'
                    ? activeFilterCount
                    : ((state.ptMPFilters[dim] && state.ptMPFilters[dim].size) || 0);
                badge.textContent = String(count);
                badge.classList.toggle('hidden', count <= 0);
            });
        }

        // 4. Active tags bar
        const activeBar = byId('sc-pt-mp-active-bar');
        const activeTagsBox = byId('sc-pt-mp-active-tags');
        if (activeBar && activeTagsBox) {
            const tagsHTML = [];
            PT_MP_DIMENSIONS.forEach(d => {
                const selected = state.ptMPFilters[d.key];
                if (!selected || selected.size === 0) return;
                selected.forEach(val => {
                    tagsHTML.push(
                        '<span class="sc-mp-tag">'
                        + '<span class="sc-mp-tag-dim">' + escapeHTML(d.label) + ':</span>'
                        + '<span class="sc-mp-tag-val" title="' + escapeHTML(val) + '">' + escapeHTML(val) + '</span>'
                        + '<button type="button" class="sc-mp-tag-remove" data-sc-mp-remove-tag="' + escapeHTML(d.key) + '" data-sc-mp-remove-val="' + escapeHTML(val) + '" aria-label="移除 ' + escapeHTML(d.label + ' ' + val) + '"><i class="fa-solid fa-xmark"></i></button>'
                        + '</span>'
                    );
                });
            });
            if (state.ptMPMatchedOnly) {
                tagsHTML.push(
                    '<span class="sc-mp-tag">'
                    + '<span class="sc-mp-tag-dim">规则:</span>'
                    + '<span class="sc-mp-tag-val">仅规则命中</span>'
                    + '<button type="button" class="sc-mp-tag-remove" data-sc-mp-remove-tag="matchedOnly" aria-label="移除仅规则命中"><i class="fa-solid fa-xmark"></i></button>'
                    + '</span>'
                );
            }
            if (state.ptMPFreeOnly) {
                tagsHTML.push(
                    '<span class="sc-mp-tag">'
                    + '<span class="sc-mp-tag-dim">免费:</span>'
                    + '<span class="sc-mp-tag-val">仅看免费</span>'
                    + '<button type="button" class="sc-mp-tag-remove" data-sc-mp-remove-tag="freeOnly" aria-label="移除仅看免费"><i class="fa-solid fa-xmark"></i></button>'
                    + '</span>'
                );
            }
            if (state.ptMPMissingOnly) {
                tagsHTML.push(
                    '<span class="sc-mp-tag">'
                    + '<span class="sc-mp-tag-dim">缺集:</span>'
                    + '<span class="sc-mp-tag-val">仅看还差集</span>'
                    + '<button type="button" class="sc-mp-tag-remove" data-sc-mp-remove-tag="missingOnly" aria-label="移除仅看还差集"><i class="fa-solid fa-xmark"></i></button>'
                    + '</span>'
                );
            }
            if (String(state.ptMPKeyword || '').trim()) {
                tagsHTML.push(
                    '<span class="sc-mp-tag">'
                    + '<span class="sc-mp-tag-dim">关键词:</span>'
                    + '<span class="sc-mp-tag-val" title="' + escapeHTML(state.ptMPKeyword) + '">' + escapeHTML(state.ptMPKeyword) + '</span>'
                    + '<button type="button" class="sc-mp-tag-remove" data-sc-mp-remove-tag="keyword" aria-label="移除关键词筛选"><i class="fa-solid fa-xmark"></i></button>'
                    + '</span>'
                );
            }
            activeBar.classList.toggle('hidden', tagsHTML.length === 0);
            activeTagsBox.innerHTML = tagsHTML.join('');
        }

        // 5. Sort dropdown menu
        const sortMenu = byId('sc-pt-mp-sort-menu');
        if (sortMenu) {
            const isSortOpen = state.ptMPOpenPopover === 'sort';
            sortMenu.classList.toggle('hidden', !isSortOpen);
            if (isSortOpen) {
                sortMenu.innerHTML = PT_MP_SORT_OPTIONS.map(opt => {
                    const active = sortBy === opt.key;
                    return '<button type="button" class="sc-mp-sort-item' + (active ? ' is-active' : '') + '" data-sc-mp-sort="' + escapeHTML(opt.key) + '" role="option" aria-selected="' + (active ? 'true' : 'false') + '">'
                        + '<span>' + escapeHTML(opt.label) + '</span>'
                        + (active ? '<i class="fa-solid fa-check sc-mp-sort-check" aria-hidden="true"></i>' : '')
                        + '</button>';
                }).join('');
            }
        }

        // 6. Single-dimension multi-select popover
        const dimPopover = byId('sc-pt-mp-dim-popover');
        if (dimPopover) {
            const openDimMeta = PT_MP_DIMENSIONS.find(d => d.key === state.ptMPOpenPopover);
            dimPopover.classList.toggle('hidden', !openDimMeta);
            if (openDimMeta) {
                const opts = optionsByDim[openDimMeta.key] || [];
                const selectedSet = state.ptMPFilters[openDimMeta.key] || new Set();
                const listHTML = opts.length === 0
                    ? '<div class="sc-mp-opt-empty">当前结果集无可选项</div>'
                    : opts.map(o => {
                        const checked = selectedSet.has(o.value);
                        return '<label class="sc-mp-opt-row' + (checked ? ' is-selected' : '') + '">'
                            + '<span class="sc-mp-opt-label">'
                            + '<input type="checkbox" data-sc-mp-opt-dim="' + escapeHTML(openDimMeta.key) + '" data-sc-mp-opt-val="' + escapeHTML(o.value) + '" ' + (checked ? 'checked' : '') + '>'
                            + '<span title="' + escapeHTML(o.value) + '">' + escapeHTML(o.value) + '</span>'
                            + '</span>'
                            + '<span class="sc-mp-opt-count">' + escapeHTML(o.count) + '</span>'
                            + '</label>';
                    }).join('');
                dimPopover.innerHTML = '<div class="sc-mp-popover-head">'
                    + '<span class="sc-mp-popover-title"><i class="fa-solid ' + escapeHTML(openDimMeta.icon) + ' text-[11px]" aria-hidden="true"></i><span>' + escapeHTML(openDimMeta.label) + '</span>'
                    + (selectedSet.size > 0 ? '<span class="sc-chip sc-chip-primary">已选 ' + selectedSet.size + '</span>' : '')
                    + '</span>'
                    + '<div class="sc-mp-popover-actions">'
                    + (selectedSet.size > 0 ? '<button type="button" class="sc-mini-btn" data-sc-mp-clear-dim="' + escapeHTML(openDimMeta.key) + '">清空</button>' : '')
                    + '<button type="button" class="sc-mp-popover-close" data-sc-mp-close-popover="true" aria-label="关闭"><i class="fa-solid fa-xmark text-xs"></i></button>'
                    + '</div>'
                    + '</div>'
                    + '<div class="sc-mp-popover-list">' + listHTML + '</div>';
            }
        }

        // 7. Unified 综合筛选 panel (100% two-way synced with top 7 pills)
        const allPanel = byId('sc-pt-mp-all-panel');
        const allDimsBox = byId('sc-pt-mp-all-dims');
        if (allPanel) {
            const isAllOpen = state.ptMPOpenPopover === 'all';
            allPanel.classList.toggle('hidden', !isAllOpen);
        }
        if (allDimsBox) {
            allDimsBox.innerHTML = PT_MP_DIMENSIONS.map(d => {
                const opts = optionsByDim[d.key] || [];
                const selectedSet = state.ptMPFilters[d.key] || new Set();
                const chipsHTML = opts.length === 0
                    ? '<span class="text-[11px] sc-muted">暂无选项</span>'
                    : opts.map(o => {
                        const isSel = selectedSet.has(o.value);
                        return '<button type="button" class="sc-mp-all-chip' + (isSel ? ' is-selected' : '') + '" data-sc-mp-chip-dim="' + escapeHTML(d.key) + '" data-sc-mp-chip-val="' + escapeHTML(o.value) + '" aria-pressed="' + (isSel ? 'true' : 'false') + '">'
                            + '<span>' + escapeHTML(o.value) + '</span>'
                            + '<span class="sc-mp-all-chip-count">' + escapeHTML(o.count) + '</span>'
                            + '</button>';
                    }).join('');
                return '<div class="sc-mp-all-dim-group">'
                    + '<div class="sc-mp-all-dim-head">'
                    + '<span><i class="fa-solid ' + escapeHTML(d.icon) + ' mr-1.5" aria-hidden="true"></i>' + escapeHTML(d.label) + '</span>'
                    + (selectedSet.size > 0 ? '<button type="button" class="sc-mini-btn" data-sc-mp-clear-dim="' + escapeHTML(d.key) + '">清除 (' + selectedSet.size + ')</button>' : '')
                    + '</div>'
                    + '<div class="sc-mp-all-dim-chips">' + chipsHTML + '</div>'
                    + '</div>';
            }).join('');
        }

        syncPTMPToolbarOpenState();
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
            state.ptRestoredAt = 0;
            state.ptLastSavedAt = Date.now();
            closePTMPPopover();
            resetPTMPFilters({ render: false, resetSort: false });
            renderPTSearchResults(d);
            savePTLastSearchState();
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
            const hasStatus = list.length > 0 || state.ptRestoredAt > 0;
            statusBox.classList.toggle('hidden', !hasStatus);
            if (hasStatus) {
                const allActive = state.ptSearchFilterSite === 'all' ? ' is-active' : '';
                let pillsHTML = '';
                if (list.length > 0) {
                    pillsHTML += '<button type="button" class="sc-pt-status-pill' + allActive + '" data-sc-pt-filter-site="all">全部站点 (' + escapeHTML(state.ptSearchCandidates.length) + ')</button>';
                    pillsHTML += list.map(st => {
                        const active = String(state.ptSearchFilterSite) === String(st.site_id) ? ' is-active' : '';
                        if (st.error) {
                            return '<button type="button" class="sc-pt-status-pill is-error' + active + '" data-sc-pt-filter-site="' + escapeHTML(st.site_id) + '" title="' + escapeHTML(st.error) + '">' + escapeHTML(st.site_name) + ': ' + escapeHTML(st.error) + '</button>';
                        }
                        return '<button type="button" class="sc-pt-status-pill' + active + '" data-sc-pt-filter-site="' + escapeHTML(st.site_id) + '">' + escapeHTML(st.site_name) + ' (' + escapeHTML(st.count || 0) + ')</button>';
                    }).join('');
                }
                if (state.ptRestoredAt > 0) {
                    pillsHTML += '<span class="sc-pt-restored-pill"><i class="fa-solid fa-clock-rotate-left text-[10px]" aria-hidden="true"></i><span>已恢复上次搜索（' + escapeHTML(formatSavedClock(state.ptRestoredAt)) + '）</span></span>';
                }
                if (state.ptRestoredAt > 0 || state.ptSearchCandidates.length > 0) {
                    pillsHTML += '<button type="button" class="sc-mini-btn sc-pt-clear-saved-btn" data-sc-pt-clear-saved="true">清空结果</button>';
                }
                statusBox.innerHTML = pillsHTML;
            } else {
                statusBox.innerHTML = '';
            }
        }

        const controls = byId('sc-pt-result-controls');
        if (controls) {
            controls.classList.toggle('hidden', state.ptSearchCandidates.length === 0);
        }

        // Sync inputs (keeps legacy DOM property mutations and state helpers 100% consistent)
        const matchedOnlyEl = byId('sc-pt-res-matched-only');
        if (matchedOnlyEl) state.ptMPMatchedOnly = Boolean(matchedOnlyEl.checked);
        const freeOnlyEl = byId('sc-pt-res-free-only');
        if (freeOnlyEl) state.ptMPFreeOnly = Boolean(freeOnlyEl.checked);
        const missingOnlyEl = byId('sc-pt-res-missing-only');
        if (missingOnlyEl) state.ptMPMissingOnly = Boolean(missingOnlyEl.checked);
        const filterEl = byId('sc-pt-res-filter');
        if (filterEl) state.ptMPKeyword = filterEl.value.trim();
        const sortEl = byId('sc-pt-res-sort');
        if (sortEl && sortEl.value) {
            state.ptMPSort = sortEl.value;
        }
        const sortBy = state.ptMPSort || 'default';
        const missingCtx = getCurrentPTMissingContext();

        const annotated = state.ptSearchCandidates.map((c, origIdx) => {
            const meta = extractPTCandidateMeta(c);
            const missingEval = missingCtx ? evaluatePTCandidateMissing(c, meta, missingCtx) : null;
            return {
                c,
                origIdx,
                meta,
                missingCtx,
                missingEval,
            };
        });
        const optionsByDim = aggregatePTFilterOptions(annotated);

        let entries = annotated.filter(e => candidateMatchesPTFilters(e, ''));
        if (state.ptSearchFilterSite && state.ptSearchFilterSite !== 'all' && state.ptMPFilters.site.size === 0) {
            entries = entries.filter(e => String(e.c.site_id) === String(state.ptSearchFilterSite));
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
            if (sortBy === 'pub_date') {
                const ta = parsePTPubDateTimestamp(a.c.pub_date);
                const tb = parsePTPubDateTimestamp(b.c.pub_date);
                return (tb - ta) || (a.origIdx - b.origIdx);
            }
            if (sortBy === 'site') {
                return a.meta.site.localeCompare(b.meta.site, 'zh-CN')
                    || (Number(b.c.rule_score || 0) - Number(a.c.rule_score || 0))
                    || (a.origIdx - b.origIdx);
            }
            if (sortBy === 'score') {
                return (Number(b.c.rule_score || 0) - Number(a.c.rule_score || 0))
                    || (Number(b.c.seeders || 0) - Number(a.c.seeders || 0))
                    || (a.origIdx - b.origIdx);
            }
            return (Number(b.c.rule_score || 0) - Number(a.c.rule_score || 0)) || (a.origIdx - b.origIdx);
        });

        renderPTMPControlsUI(annotated, entries, optionsByDim, sortBy, missingCtx);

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
        tbody.innerHTML = entries.map(({ c, origIdx, missingEval }) => {
            const promo = c.is_2x_free
                ? '<span class="sc-chip sc-chip-success">2xFree</span>'
                : (c.is_free ? '<span class="sc-chip sc-chip-success">Free</span>' : (c.discount ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.discount) + '</span>' : ''));
            let epStatusHTML = '';
            if (missingEval && missingEval.label) {
                const epCls = missingEval.status === 'missing'
                    ? 'is-missing'
                    : (missingEval.status === 'downloaded' ? 'is-downloaded' : 'is-wrong-season');
                epStatusHTML = '<span class="sc-chip sc-pt-ep-pill ' + epCls + '">' + escapeHTML(missingEval.label) + '</span>';
            }
            const evalHTML = c.rule_matched
                ? '<span class="sc-chip sc-chip-primary">评分 ' + escapeHTML(c.rule_score || 0) + '</span> '
                    + (c.matched_tags || []).slice(0, 4).map(t => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(t) + '</span>').join(' ')
                : '<span class="sc-chip sc-chip-danger">规则淘汰</span><div class="text-[11px] sc-danger-text mt-1">' + escapeHTML(c.reject_reason || '') + '</div>';
            const isPushed = state.ptPushedKeys.has(ptCandidateKey(c));
            return '<tr>'
                + '<td><div class="flex flex-wrap items-center gap-1.5"><span class="sc-chip sc-chip-neutral">' + escapeHTML(c.site_name) + '</span>'
                + epStatusHTML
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

    function formatPTPushErrorMessage(rawMsg) {
        const base = String(rawMsg == null ? '' : rawMsg).trim() || '推送失败';
        const hint = '请点击「开始搜种」刷新最新下载链接';
        if (base.indexOf(hint) !== -1) return base;
        if (/过期|expired|失效|invalid|脱敏|\*{4}|passkey|authkey|apikey|api_key|token|下载链接|缓存/i.test(base)) {
            return base + '（' + hint + '）';
        }
        return base;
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
        if (c.download_method) payload.download_method = c.download_method;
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
                savePTLastSearchState();
            }
            if (d.status === 'failed') {
                notify('error', '推送失败', formatPTPushErrorMessage(d.message || d.error || '推送失败'));
            } else {
                notify(ok ? 'success' : 'warning', d.status === 'pushed' ? '已推送至 qBittorrent' : (d.status === 'would_push' ? 'Dry-Run 演练成功' : '推送未执行'), d.message || '');
            }
            loadPTHistory();
        } catch (err) {
            notify('error', '推送失败', formatPTPushErrorMessage(err && err.message));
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

    function redactUpload115Secrets(raw) {
        const text = String(raw == null ? '' : raw).trim();
        if (!text) return '';
        return text
            .replace(/(Authorization\s*[:=]\s*Bearer\s+|Bearer\s+)[^\s,;]+/gi, '$1***')
            .replace(/(UID|CID|SEID|KID)=([^;\s]+)/gi, '$1=***')
            .replace(/(Authorization|Bearer|SecurityToken|OSSAccessKeyId|Signature|AccessKeyId|AccessKeySecret|Cookie)\s*[:=]\s*[^\s,;]+/gi, '$1=***')
            .replace(/([?&](?:token|key|secret|signature|cookie)=)[^&\s]+/gi, '$1***');
    }

    function formatUpload115Speed(bps) {
        const v = Number(bps) || 0;
        if (v <= 0) return '0 B/s';
        if (v >= 1024 * 1024) return (v / (1024 * 1024)).toFixed(1) + ' MB/s';
        if (v >= 1024) return (v / 1024).toFixed(1) + ' KB/s';
        return Math.round(v) + ' B/s';
    }

    function formatUpload115Duration(ms) {
        const n = Math.max(0, Math.round(Number(ms) || 0));
        if (n <= 0) return '';
        if (n < 1000) return n + 'ms';
        const sec = Math.round(n / 1000);
        if (sec < 60) return (n / 1000).toFixed(n < 10000 ? 1 : 0) + 's';
        const min = Math.floor(sec / 60);
        const remS = sec % 60;
        if (min < 60) return remS > 0 ? (min + 'm ' + remS + 's') : (min + 'm');
        const hr = Math.floor(min / 60);
        const remM = min % 60;
        return remM > 0 ? (hr + 'h ' + remM + 'm') : (hr + 'h');
    }

    function formatUpload115ETA(seconds) {
        const s = Math.max(0, Math.round(Number(seconds) || 0));
        if (s <= 0) return '';
        if (s < 60) return s + 's';
        const m = Math.floor(s / 60);
        const remS = s % 60;
        if (m < 60) return remS > 0 ? (m + 'm ' + remS + 's') : (m + 'm');
        const h = Math.floor(m / 60);
        const remM = m % 60;
        return remM > 0 ? (h + 'h ' + remM + 'm') : (h + 'h');
    }

    function upload115StatusMeta(job) {
        const j = job && typeof job === 'object' ? job : {};
        const st = String(j.status || '').trim().toLowerCase();
        const mode = String(j.upload_mode || '').trim().toLowerCase();
        const pct = Math.max(0, Math.min(100, Math.round((Number(j.progress_percent) || 0) * 10) / 10));
        if (st === 'queued') return { label: '排队中', chipCls: 'is-amber', barCls: 'is-amber', isActive: false, pct };
        if (st === 'hashing') return { label: '校验秒传', chipCls: 'is-indigo', barCls: 'is-indigo', isActive: true, pct: Math.max(8, pct) };
        if (st === 'uploading') {
            return {
                label: '上传中 ' + pct.toFixed(pct >= 100 ? 0 : 1) + '%',
                chipCls: 'is-sky',
                barCls: 'is-sky',
                isActive: true,
                pct,
            };
        }
        if (st === 'completed') {
            const label = mode === 'rapid' ? '秒传完成' : (mode === 'multipart' ? '分片完成' : '上传完成');
            return { label, chipCls: 'is-emerald', barCls: 'is-emerald', isActive: false, pct: 100 };
        }
        if (st === 'failed') return { label: '上传失败', chipCls: 'is-rose', barCls: 'is-rose', isActive: false, pct };
        if (st === 'skipped') return { label: '已跳过', chipCls: 'is-neutral', barCls: 'is-neutral', isActive: false, pct };
        return { label: st || '待处理', chipCls: 'is-neutral', barCls: 'is-neutral', isActive: false, pct };
    }

    function upload115SourceLabel(sourceType) {
        const s = String(sourceType || '').trim().toLowerCase();
        if (s === 'qb') return 'qB 联动';
        if (s === 'standalone') return '独立扫描';
        if (s === 'manual') return '手动任务';
        return s || '本地目录';
    }

    function upload115MediaTypeLabel(mediaType) {
        const m = String(mediaType || '').trim().toLowerCase();
        if (m === 'tv' || m === 'series') return '剧集';
        if (m === 'movie') return '电影';
        return '媒体';
    }

    function renderInlineUploadJobHTML(uj) {
        if (!uj || typeof uj !== 'object') return '';
        const meta = upload115StatusMeta(uj);
        const st = String(uj.status || '').trim().toLowerCase();
        const jobId = Number(uj.id) || 0;
        const details = [];
        if (st === 'uploading' && Number(uj.speed_bps) > 0) {
            details.push(formatUpload115Speed(uj.speed_bps));
        }
        if (st === 'uploading' && Number(uj.eta_seconds) > 0) {
            details.push('剩余 ' + formatUpload115ETA(uj.eta_seconds));
        }
        if (Number(uj.file_count) > 1) {
            details.push((Number(uj.completed_files) || 0) + '/' + Number(uj.file_count) + ' 文件');
        }
        if (st === 'completed' && Number(uj.duration_ms) > 0) {
            details.push('耗时 ' + formatUpload115Duration(uj.duration_ms));
        }
        if (uj.target_path) {
            details.push(uj.target_path);
        }
        const safeErr = st === 'failed' ? redactUpload115Secrets(uj.error_message) : '';
        const retrying = state.upload115RetryingIDs.has(jobId);

        let html = '<div class="sc-u115-inline" data-sc-u115-job-id="' + escapeHTML(String(jobId)) + '">';
        html += '<div class="sc-u115-inline-head">';
        html += '<span class="sc-u115-pill ' + meta.chipCls + '">' + escapeHTML(meta.label) + '</span>';
        if (details.length) {
            html += '<span class="sc-u115-inline-meta" title="' + escapeHTML(details.join(' · ')) + '">' + escapeHTML(details.join(' · ')) + '</span>';
        }
        if (st === 'failed' && jobId > 0) {
            html += '<button type="button" class="sc-u115-retry-btn" data-sc-u115-retry="' + escapeHTML(String(jobId)) + '"' + (retrying ? ' disabled' : '') + '>'
                + (retrying ? '重试中...' : '重试') + '</button>';
        }
        html += '</div>';
        if (st === 'uploading' || st === 'hashing' || st === 'queued') {
            html += '<div class="sc-u115-bar-track"><div class="sc-u115-bar-fill ' + meta.barCls + '" style="width:' + meta.pct + '%"></div></div>';
        }
        if (safeErr) {
            html += '<div class="sc-u115-inline-err" title="' + escapeHTML(safeErr) + '">' + escapeHTML(safeErr) + '</div>';
        }
        html += '</div>';
        return html;
    }

    function reconcileKeyedTableBody(tbody, wrapEl, rowsSpec, emptyHTML) {
        if (!tbody) return;
        const prevScrollTop = wrapEl ? (Number(wrapEl.scrollTop) || 0) : 0;
        const prevScrollLeft = wrapEl ? (Number(wrapEl.scrollLeft) || 0) : 0;

        const supportsDOM = Boolean(
            global.document
            && typeof global.document.createElement === 'function'
            && tbody.children
            && typeof tbody.appendChild === 'function'
            && typeof tbody.insertBefore === 'function'
            && typeof tbody.removeChild === 'function'
        );

        if (!rowsSpec.length) {
            if (tbody.innerHTML !== emptyHTML) {
                tbody.innerHTML = emptyHTML;
            }
            if (wrapEl) {
                if (wrapEl.scrollTop !== prevScrollTop) wrapEl.scrollTop = prevScrollTop;
                if (wrapEl.scrollLeft !== prevScrollLeft) wrapEl.scrollLeft = prevScrollLeft;
            }
            return;
        }

        if (!supportsDOM) {
            tbody.innerHTML = rowsSpec.map(spec => '<tr data-sc-row-key="' + escapeHTML(spec.key) + '">' + spec.cellsHTML + '</tr>').join('');
            return;
        }

        const existingByKey = new Map();
        for (const ch of Array.from(tbody.children)) {
            const key = (ch.dataset && ch.dataset.scRowKey)
                || (typeof ch.getAttribute === 'function' ? ch.getAttribute('data-sc-row-key') : '');
            if (key) {
                existingByKey.set(key, ch);
            } else {
                tbody.removeChild(ch);
            }
        }

        const nextKeys = new Set();
        const ordered = [];
        for (let i = 0; i < rowsSpec.length; i++) {
            const spec = rowsSpec[i];
            nextKeys.add(spec.key);
            let tr = existingByKey.get(spec.key);
            const hasStructFp = spec.structFp !== undefined;
            const nextStructFp = hasStructFp ? String(spec.structFp) : '';
            if (!tr) {
                tr = global.document.createElement('tr');
                if (tr.dataset) tr.dataset.scRowKey = spec.key;
                else if (typeof tr.setAttribute === 'function') tr.setAttribute('data-sc-row-key', spec.key);
                tr.innerHTML = spec.cellsHTML;
                if (tr.dataset) {
                    tr.dataset.scRowFp = spec.fp;
                    if (hasStructFp) tr.dataset.scRowStructFp = nextStructFp;
                }
            } else {
                const prevFp = tr.dataset ? tr.dataset.scRowFp : '';
                if (prevFp !== spec.fp) {
                    const prevStructFp = tr.dataset ? tr.dataset.scRowStructFp : undefined;
                    const structUnchanged = !hasStructFp || prevStructFp === nextStructFp;
                    const patched = structUnchanged
                        && typeof spec.tryPatchInPlace === 'function'
                        && spec.tryPatchInPlace(tr);
                    if (!patched) {
                        tr.innerHTML = spec.cellsHTML;
                    }
                    if (tr.dataset) {
                        tr.dataset.scRowFp = spec.fp;
                        if (hasStructFp) tr.dataset.scRowStructFp = nextStructFp;
                    }
                }
            }
            ordered.push(tr);
        }

        for (const [k, node] of existingByKey.entries()) {
            if (!nextKeys.has(k)) {
                tbody.removeChild(node);
            }
        }

        for (let i = 0; i < ordered.length; i++) {
            const desired = ordered[i];
            const currentAtIdx = tbody.children[i] || null;
            if (currentAtIdx !== desired) {
                tbody.insertBefore(desired, currentAtIdx);
            }
        }

        if (wrapEl) {
            if (wrapEl.scrollTop !== prevScrollTop) wrapEl.scrollTop = prevScrollTop;
            if (wrapEl.scrollLeft !== prevScrollLeft) wrapEl.scrollLeft = prevScrollLeft;
        }
    }

    function computePTHistoryRowFingerprint(h) {
        const uj = h && h.upload_job && typeof h.upload_job === 'object' ? h.upload_job : null;
        return JSON.stringify([
            h.id, h.created_at, h.site_name, h.torrent_title, h.season, h.episode,
            h.size_bytes, h.rule_score, h.status, Boolean(h.dry_run), h.target_save_path, h.message,
            uj ? [
                uj.id, uj.status, uj.upload_mode,
                Math.round((Number(uj.progress_percent) || 0) * 10) / 10,
                Number(uj.speed_bps) || 0, Number(uj.eta_seconds) || 0,
                Number(uj.completed_files) || 0, Number(uj.file_count) || 0,
                uj.target_path || '', uj.error_message || '', Number(uj.duration_ms) || 0,
                state.upload115RetryingIDs.has(Number(uj.id) || 0),
            ] : null,
        ]);
    }

    async function loadPTHistory(options) {
        const opts = options && typeof options === 'object' ? options : {};
        const status = byId('sc-pt-hist-status') ? byId('sc-pt-hist-status').value : '';
        const params = new URLSearchParams();
        params.set('page', '1');
        params.set('page_size', '50');
        if (status) params.set('status', status);
        try {
            const fetchOpts = opts.signal ? { signal: opts.signal } : {};
            const res = await apiFetch('/pt/history?' + params.toString(), fetchOpts);
            const d = res.data || res;
            state.ptHistory = Array.isArray(d.items) ? d.items : [];
            renderPTHistoryTable();
        } catch (err) {
            if (err && err.name === 'AbortError') return;
            if (!opts.silent) {
                notify('error', '加载推送历史失败', err.message);
            }
        }
    }

    function renderPTHistoryTable() {
        const tbody = byId('sc-pt-history-tbody');
        if (!tbody) return;
        const wrapEl = byId('sc-pt-history-table-wrap');
        const items = Array.isArray(state.ptHistory) ? state.ptHistory : [];
        const rowsSpec = items.map((h, idx) => {
            const epTxt = h.season > 0 ? ('S' + String(h.season).padStart(2, '0') + (h.episode > 0 ? 'E' + String(h.episode).padStart(2, '0') : '')) : '';
            const uj = h.upload_job && typeof h.upload_job === 'object' ? h.upload_job : null;
            const ujStatus = uj ? String(uj.status || '').trim().toLowerCase() : '';
            const ujDetails = [];
            if (uj) {
                if (ujStatus === 'uploading' && Number(uj.speed_bps) > 0) ujDetails.push(formatUpload115Speed(uj.speed_bps));
                if (ujStatus === 'uploading' && Number(uj.eta_seconds) > 0) ujDetails.push('剩余 ' + formatUpload115ETA(uj.eta_seconds));
                if (Number(uj.file_count) > 1) ujDetails.push((Number(uj.completed_files) || 0) + '/' + Number(uj.file_count) + ' 文件');
                if (ujStatus === 'completed' && Number(uj.duration_ms) > 0) ujDetails.push('耗时 ' + formatUpload115Duration(uj.duration_ms));
                if (uj.target_path) ujDetails.push(uj.target_path);
            }
            const hasMeta = ujDetails.length > 0;
            const structFp = JSON.stringify([
                h.id, h.created_at, h.site_name, h.torrent_title, h.season, h.episode,
                h.size_bytes, h.rule_score, h.status, Boolean(h.dry_run), h.target_save_path, h.message,
                uj ? [
                    uj.id, ujStatus, String(uj.upload_mode || '').trim().toLowerCase(),
                    uj.current_file || '', Number(uj.completed_files) || 0, Number(uj.file_count) || 0,
                    uj.target_path || '', uj.error_message || '', Number(uj.duration_ms) || 0,
                    state.upload115RetryingIDs.has(Number(uj.id) || 0),
                    hasMeta,
                ] : null,
            ]);
            const cellsHTML = ''
                + '<td><div class="text-[12px] font-mono">' + escapeHTML((h.created_at || '').slice(0, 19).replace('T', ' ')) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(h.site_name || '-') + '</div></td>'
                + '<td><div class="font-bold text-[12px]">' + escapeHTML(h.torrent_title) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML([epTxt, formatBytesHuman(h.size_bytes), h.rule_score ? ('评分 ' + h.rule_score) : ''].filter(Boolean).join(' · ')) + '</div></td>'
                + '<td>' + renderPTStatusBadge(h.status, h.dry_run) + '</td>'
                + '<td><div class="text-[11px] font-mono sc-muted">' + escapeHTML(h.target_save_path || '-') + '</div>'
                + (h.message ? '<div class="text-[12px] mt-0.5">' + escapeHTML(h.message) + '</div>' : '')
                + (uj ? renderInlineUploadJobHTML(uj) : '')
                + '</td>';
            return {
                key: h.id !== undefined && h.id !== null ? ('pt:' + String(h.id)) : ('pt-idx:' + idx + ':' + String(h.torrent_title || '')),
                fp: computePTHistoryRowFingerprint(h),
                structFp,
                cellsHTML,
                tryPatchInPlace(tr) {
                    if (!uj || typeof tr.querySelector !== 'function') return false;
                    if (ujStatus !== 'uploading' && ujStatus !== 'hashing') return false;
                    const box = tr.querySelector('.sc-u115-inline');
                    const fill = box ? box.querySelector('.sc-u115-bar-fill') : null;
                    const pill = box ? box.querySelector('.sc-u115-pill') : null;
                    const metaEl = box ? box.querySelector('.sc-u115-inline-meta') : null;
                    if (!box || !fill || !pill) return false;
                    if (ujDetails.length > 0 && !metaEl) return false;
                    if (ujDetails.length === 0 && metaEl) return false;
                    const meta = upload115StatusMeta(uj);
                    pill.className = 'sc-u115-pill ' + meta.chipCls;
                    pill.textContent = meta.label;
                    fill.className = 'sc-u115-bar-fill ' + meta.barCls;
                    if (fill.style) fill.style.width = meta.pct + '%';
                    if (metaEl) {
                        const txt = ujDetails.join(' · ');
                        metaEl.textContent = txt;
                        if (typeof metaEl.setAttribute === 'function') metaEl.setAttribute('title', txt);
                    }
                    return true;
                },
            };
        });

        const nextFp = rowsSpec.map(r => r.key + '=' + r.fp).join('|');
        if (nextFp === state.ptHistoryFingerprint && tbody.innerHTML !== '') {
            return;
        }
        state.ptHistoryFingerprint = nextFp;
        reconcileKeyedTableBody(
            tbody,
            wrapEl,
            rowsSpec,
            '<tr><td colspan="4" class="text-center py-8 sc-muted">暂无推送记录</td></tr>'
        );
    }

    function setPTHistoryView(view) {
        const next = view === 'upload115' ? 'upload115' : 'dispatch';
        state.ptHistoryView = next;
        const isUpload = next === 'upload115';

        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-pt-hist-view]').forEach(btn => {
                const active = btn.getAttribute('data-sc-pt-hist-view') === next;
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-selected', active ? 'true' : 'false');
            });
        }
        const ptStatusSel = byId('sc-pt-hist-status');
        const u115StatusSel = byId('sc-u115-hist-status');
        const ptWrap = byId('sc-pt-history-table-wrap');
        const u115Wrap = byId('sc-u115-queue-table-wrap');
        if (ptStatusSel) ptStatusSel.classList.toggle('hidden', isUpload);
        if (u115StatusSel) u115StatusSel.classList.toggle('hidden', !isUpload);
        if (ptWrap) ptWrap.classList.toggle('hidden', isUpload);
        if (u115Wrap) u115Wrap.classList.toggle('hidden', !isUpload);

        renderUpload115LiveBar();
        if (isUpload) {
            renderUpload115QueueTable();
            loadUpload115History({ silent: true });
        } else {
            renderPTHistoryTable();
        }
    }

    function renderUpload115LiveBar() {
        const bar = byId('sc-u115-live-bar');
        const badge = byId('sc-u115-active-badge');
        const summary = state.upload115ActiveSummary && typeof state.upload115ActiveSummary === 'object'
            ? state.upload115ActiveSummary
            : { active_count: 0, queued_count: 0, progress_percent: 0, speed_bps: 0, file_count: 0, completed_files: 0, active_jobs: [] };
        const activeCount = Math.max(0, Number(summary.active_count) || 0);
        const queuedCount = Math.max(0, Number(summary.queued_count) || 0);
        const totalPending = activeCount + queuedCount;
        const activeJobs = Array.isArray(summary.active_jobs) ? summary.active_jobs : [];
        const primaryJob = activeJobs[0] || null;
        const inUploadView = state.ptHistoryView === 'upload115';
        const visible = totalPending > 0 || inUploadView;

        if (badge) {
            badge.textContent = String(totalPending);
            badge.classList.toggle('hidden', totalPending === 0);
        }
        if (!bar) return;

        const pct = primaryJob
            ? Math.max(0, Math.min(100, Math.round((Number(primaryJob.progress_percent) || Number(summary.progress_percent) || 0) * 10) / 10))
            : Math.max(0, Math.min(100, Math.round((Number(summary.progress_percent) || 0) * 10) / 10));
        const speedBps = Number(summary.speed_bps) || (primaryJob ? Number(primaryJob.speed_bps) || 0 : 0);
        const completedFiles = primaryJob ? (Number(primaryJob.completed_files) || 0) : (Number(summary.completed_files) || 0);
        const fileCount = primaryJob ? (Number(primaryJob.file_count) || 0) : (Number(summary.file_count) || 0);

        const nextBarFp = JSON.stringify([
            visible, inUploadView, activeCount, queuedCount, pct, speedBps, completedFiles, fileCount,
            primaryJob ? [primaryJob.id, primaryJob.title, primaryJob.status, primaryJob.current_file, primaryJob.eta_seconds] : null,
            state.upload115Total,
        ]);
        if (nextBarFp === state.upload115LiveBarFp) return;
        state.upload115LiveBarFp = nextBarFp;

        bar.classList.toggle('hidden', !visible);
        if (!visible) return;

        const dotEl = byId('sc-u115-live-dot');
        const titleEl = byId('sc-u115-live-title');
        const pillEl = byId('sc-u115-live-state-pill');
        const subEl = byId('sc-u115-live-sub');
        const fillEl = byId('sc-u115-live-fill');
        const pctEl = byId('sc-u115-live-pct');
        const speedEl = byId('sc-u115-live-speed');
        const filesEl = byId('sc-u115-live-files');
        const queuedEl = byId('sc-u115-live-queued');
        const actionBtn = byId('sc-u115-live-action');

        if (primaryJob) {
            const pMeta = upload115StatusMeta(primaryJob);
            if (dotEl) dotEl.className = 'sc-u115-live-dot is-live';
            if (titleEl) titleEl.textContent = primaryJob.title || primaryJob.current_file || '115 上传任务进行中';
            if (pillEl) {
                pillEl.className = 'sc-u115-pill ' + pMeta.chipCls;
                pillEl.textContent = pMeta.label;
            }
            const subParts = [];
            if (primaryJob.current_file) subParts.push('当前文件：' + primaryJob.current_file);
            if (primaryJob.target_path) subParts.push('目标：' + primaryJob.target_path);
            if (Number(primaryJob.eta_seconds) > 0) subParts.push('预计剩余 ' + formatUpload115ETA(primaryJob.eta_seconds));
            if (activeCount > 1) subParts.push('共 ' + activeCount + ' 个并发任务');
            if (subEl) subEl.textContent = subParts.join(' · ') || '正在传输至 115 网盘';
            if (fillEl) {
                fillEl.className = 'sc-u115-bar-fill ' + pMeta.barCls;
                if (fillEl.style) fillEl.style.width = pMeta.pct + '%';
            }
            if (pctEl) pctEl.textContent = pMeta.pct.toFixed(pMeta.pct >= 100 ? 0 : 1) + '%';
        } else if (queuedCount > 0) {
            if (dotEl) dotEl.className = 'sc-u115-live-dot is-queued';
            if (titleEl) titleEl.textContent = '115 上传队列待处理';
            if (pillEl) {
                pillEl.className = 'sc-u115-pill is-amber';
                pillEl.textContent = '排队中';
            }
            if (subEl) subEl.textContent = '当前有 ' + queuedCount + ' 个任务正在等待调度上传';
            if (fillEl) {
                fillEl.className = 'sc-u115-bar-fill is-amber';
                if (fillEl.style) fillEl.style.width = '6%';
            }
            if (pctEl) pctEl.textContent = '0%';
        } else {
            if (dotEl) dotEl.className = 'sc-u115-live-dot is-idle';
            if (titleEl) titleEl.textContent = '115 本地直传队列';
            if (pillEl) {
                pillEl.className = 'sc-u115-pill is-neutral';
                pillEl.textContent = '空闲';
            }
            if (subEl) subEl.textContent = '累计 ' + (Number(state.upload115Total) || state.upload115Jobs.length) + ' 条任务记录（覆盖 qB、自定义 RSS 与手动放入）';
            if (fillEl) {
                fillEl.className = 'sc-u115-bar-fill is-neutral';
                if (fillEl.style) fillEl.style.width = '0%';
            }
            if (pctEl) pctEl.textContent = '0%';
        }

        if (speedEl) speedEl.textContent = formatUpload115Speed(speedBps);
        if (filesEl) filesEl.textContent = completedFiles + '/' + fileCount + ' 文件';
        if (queuedEl) queuedEl.textContent = '排队 ' + queuedCount;
        if (actionBtn) actionBtn.textContent = inUploadView ? '立即扫描' : '查看队列';
    }

    function computeUpload115QueueRowFingerprint(j) {
        return JSON.stringify([
            j.id, j.source_type, j.media_type, j.title, j.current_file,
            j.status, j.upload_mode,
            Math.round((Number(j.progress_percent) || 0) * 10) / 10,
            Number(j.uploaded_bytes) || 0, Number(j.total_bytes) || 0,
            Number(j.speed_bps) || 0, Number(j.eta_seconds) || 0,
            Number(j.completed_files) || 0, Number(j.file_count) || 0,
            j.target_path, j.error_message, Number(j.duration_ms) || 0,
            j.created_at, j.finished_at,
            state.upload115RetryingIDs.has(Number(j.id) || 0),
            state.upload115CancellingIDs.has(Number(j.id) || 0),
        ]);
    }

    function renderUpload115QueueTable() {
        const tbody = byId('sc-u115-queue-tbody');
        if (!tbody) return;
        const wrapEl = byId('sc-u115-queue-table-wrap');
        const items = Array.isArray(state.upload115Jobs) ? state.upload115Jobs : [];

        const rowsSpec = items.map((j, idx) => {
            const meta = upload115StatusMeta(j);
            const st = String(j.status || '').trim().toLowerCase();
            const jobId = Number(j.id) || 0;
            const safeErr = st === 'failed' ? redactUpload115Secrets(j.error_message) : '';
            const retrying = state.upload115RetryingIDs.has(jobId);
            const cancelling = state.upload115CancellingIDs.has(jobId);
            const subParts = [
                (Number(j.completed_files) || 0) + '/' + (Number(j.file_count) || 0) + ' 文件',
                formatBytesHuman(j.total_bytes),
                Number(j.duration_ms) > 0 ? ('耗时 ' + formatUpload115Duration(j.duration_ms)) : '',
            ].filter(Boolean);
            const progMeta = [];
            if (st === 'uploading' && Number(j.speed_bps) > 0) progMeta.push(formatUpload115Speed(j.speed_bps));
            if (st === 'uploading' && Number(j.eta_seconds) > 0) progMeta.push('剩余 ' + formatUpload115ETA(j.eta_seconds));
            if (Number(j.total_bytes) > 0 && (st === 'uploading' || st === 'hashing')) {
                progMeta.push(formatBytesHuman(j.uploaded_bytes) + ' / ' + formatBytesHuman(j.total_bytes));
            }
            const actionBtns = [];
            if (st === 'failed' && jobId > 0) {
                actionBtns.push('<button type="button" class="sc-u115-retry-btn" data-sc-u115-retry="' + escapeHTML(String(jobId)) + '"' + (retrying ? ' disabled' : '') + '>' + (retrying ? '重试中...' : '重试') + '</button>');
            }
            if ((st === 'queued' || st === 'hashing' || st === 'uploading') && jobId > 0) {
                actionBtns.push('<button type="button" class="sc-u115-cancel-btn" data-sc-u115-cancel="' + escapeHTML(String(jobId)) + '"' + (cancelling ? ' disabled' : '') + '>' + (cancelling ? '取消中...' : '取消') + '</button>');
            }

            const cellsHTML = ''
                + '<td><div class="text-[12px] font-mono">' + escapeHTML((j.created_at || '').slice(0, 19).replace('T', ' ')) + '</div>'
                + '<div class="sc-u115-src-row"><span class="sc-u115-tag">' + escapeHTML(upload115SourceLabel(j.source_type)) + '</span>'
                + '<span class="sc-u115-tag is-media">' + escapeHTML(upload115MediaTypeLabel(j.media_type)) + '</span></div></td>'
                + '<td><div class="font-bold text-[12px]">' + escapeHTML(j.title || j.local_path || '未命名任务') + '</div>'
                + (j.current_file ? '<div class="text-[11px] font-mono sc-muted truncate" title="' + escapeHTML(j.current_file) + '">' + escapeHTML(j.current_file) + '</div>' : '')
                + '<div class="text-[11px] sc-muted sc-u115-num">' + escapeHTML(subParts.join(' · ')) + '</div></td>'
                + '<td><div class="sc-u115-prog-cell"><div class="sc-u115-inline-head"><span class="sc-u115-pill ' + meta.chipCls + '">' + escapeHTML(meta.label) + '</span>'
                + (progMeta.length ? '<span class="sc-u115-inline-meta">' + escapeHTML(progMeta.join(' · ')) + '</span>' : '') + '</div>'
                + '<div class="sc-u115-bar-track"><div class="sc-u115-bar-fill ' + meta.barCls + '" style="width:' + meta.pct + '%"></div></div></div></td>'
                + '<td><div class="text-[11px] font-mono sc-muted">' + escapeHTML(j.target_path || '-') + '</div>'
                + (safeErr ? '<div class="sc-u115-inline-err" title="' + escapeHTML(safeErr) + '">' + escapeHTML(safeErr) + '</div>' : '')
                + (actionBtns.length ? '<div class="sc-u115-row-actions">' + actionBtns.join('') + '</div>' : '') + '</td>';

            const hasMeta = progMeta.length > 0;
            const structFp = JSON.stringify([
                j.id, j.source_type, j.media_type, j.title, j.local_path || '',
                j.current_file || '', st, String(j.upload_mode || '').trim().toLowerCase(),
                Number(j.completed_files) || 0, Number(j.file_count) || 0,
                Number(j.total_bytes) || 0, Number(j.duration_ms) || 0,
                j.target_path || '', j.error_message || '',
                j.created_at || '', j.finished_at || '',
                retrying, cancelling, hasMeta,
            ]);

            return {
                key: jobId > 0 ? ('u115:' + String(jobId)) : ('u115-idx:' + idx),
                fp: computeUpload115QueueRowFingerprint(j),
                structFp,
                cellsHTML,
                tryPatchInPlace(tr) {
                    if ((st !== 'uploading' && st !== 'hashing') || typeof tr.querySelector !== 'function') return false;
                    const fill = tr.querySelector('.sc-u115-bar-fill');
                    const pill = tr.querySelector('.sc-u115-pill');
                    const metaEl = tr.querySelector('.sc-u115-inline-meta');
                    if (!fill || !pill) return false;
                    if (progMeta.length > 0 && !metaEl) return false;
                    if (progMeta.length === 0 && metaEl) return false;
                    pill.className = 'sc-u115-pill ' + meta.chipCls;
                    pill.textContent = meta.label;
                    fill.className = 'sc-u115-bar-fill ' + meta.barCls;
                    if (fill.style) fill.style.width = meta.pct + '%';
                    if (metaEl) metaEl.textContent = progMeta.join(' · ');
                    return true;
                },
            };
        });

        const nextFp = rowsSpec.map(r => r.key + '=' + r.fp).join('|');
        if (nextFp === state.upload115Fingerprint && tbody.innerHTML !== '') {
            return;
        }
        state.upload115Fingerprint = nextFp;
        reconcileKeyedTableBody(
            tbody,
            wrapEl,
            rowsSpec,
            '<tr><td colspan="4" class="text-center py-8 sc-muted">暂无 115 本地直传任务</td></tr>'
        );
    }

    async function loadUpload115History(options) {
        const opts = options && typeof options === 'object' ? options : {};
        const statusSel = byId('sc-u115-hist-status');
        const status = state.ptHistoryView === 'upload115' && statusSel ? statusSel.value : '';
        const params = new URLSearchParams();
        params.set('limit', '50');
        params.set('offset', '0');
        if (status) params.set('status', status);
        try {
            const fetchOpts = opts.signal ? { signal: opts.signal } : {};
            const res = await upload115Fetch('/history?' + params.toString(), fetchOpts);
            const d = res.data && typeof res.data === 'object' ? res.data : res;
            if (!Array.isArray(d.items) && !Array.isArray(res.items)) {
                return null;
            }
            state.upload115Jobs = Array.isArray(d.items) ? d.items : res.items;
            state.upload115Total = Number(d.total !== undefined ? d.total : res.total) || state.upload115Jobs.length;
            state.upload115ActiveSummary = d.active_summary || res.active_summary || null;
            renderUpload115LiveBar();
            renderUpload115QueueTable();
            return d;
        } catch (err) {
            if (err && err.name === 'AbortError') return null;
            if (!opts.silent) {
                notify('error', '加载 115 上传队列失败', err.message);
            }
            return null;
        }
    }

    async function refreshPTHistoryAndUpload115(options) {
        const opts = options && typeof options === 'object' ? options : {};
        const tasks = [loadUpload115History({ silent: Boolean(opts.silent), signal: opts.signal })];
        if (state.ptHistoryView === 'dispatch' || !opts.silent) {
            tasks.push(loadPTHistory({ silent: Boolean(opts.silent), signal: opts.signal }));
        }
        await Promise.all(tasks);
    }

    async function retryUpload115Job(jobId, btn) {
        const id = Number(jobId) || 0;
        if (id <= 0 || state.upload115RetryingIDs.has(id)) return;
        state.upload115RetryingIDs.add(id);
        if (btn) {
            btn.disabled = true;
            btn.textContent = '重试中...';
        }
        try {
            await upload115Fetch('/jobs/' + encodeURIComponent(String(id)) + '/retry', { method: 'POST' });
            notify('success', '上传任务已重新入队', '115 本地直传引擎将尽快开始处理');
            state.ptHistoryFingerprint = '';
            state.upload115Fingerprint = '';
            await refreshPTHistoryAndUpload115({ silent: true });
        } catch (err) {
            state.ptHistoryFingerprint = '';
            state.upload115Fingerprint = '';
            notify('error', '重试 115 上传任务失败', err.message);
        } finally {
            state.upload115RetryingIDs.delete(id);
            if (btn && btn.isConnected !== false) {
                btn.disabled = false;
                btn.textContent = '重试';
            }
            renderPTHistoryTable();
            renderUpload115QueueTable();
        }
    }

    async function cancelUpload115Job(jobId, btn) {
        const id = Number(jobId) || 0;
        if (id <= 0 || state.upload115CancellingIDs.has(id)) return;
        state.upload115CancellingIDs.add(id);
        if (btn) {
            btn.disabled = true;
            btn.textContent = '取消中...';
        }
        try {
            await upload115Fetch('/jobs/' + encodeURIComponent(String(id)) + '/cancel', { method: 'POST' });
            notify('success', '已取消 115 上传任务', '');
            state.ptHistoryFingerprint = '';
            state.upload115Fingerprint = '';
            await refreshPTHistoryAndUpload115({ silent: true });
        } catch (err) {
            state.ptHistoryFingerprint = '';
            state.upload115Fingerprint = '';
            notify('error', '取消 115 上传任务失败', err.message);
        } finally {
            state.upload115CancellingIDs.delete(id);
            if (btn && btn.isConnected !== false) {
                btn.disabled = false;
                btn.textContent = '取消';
            }
            renderPTHistoryTable();
            renderUpload115QueueTable();
        }
    }

    async function triggerUpload115ScanFromQueue(btn) {
        if (btn) {
            btn.disabled = true;
            btn.textContent = '扫描中...';
        }
        try {
            const res = await upload115Fetch('/scan', { method: 'POST' });
            const d = res.data || {};
            const msg = 'qB 入队 ' + (Number(d.enqueued_qb) || 0) + ' · 独立文件入队 ' + (Number(d.enqueued_standalone) || 0);
            notify('success', '115 监控目录扫描完成', d.message || msg);
            await refreshPTHistoryAndUpload115({ silent: true });
        } catch (err) {
            notify('error', '触发扫描失败', err.message);
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.textContent = state.ptHistoryView === 'upload115' ? '立即扫描' : '查看队列';
            }
        }
    }

    function stopUpload115Polling() {
        if (state.upload115PollTimer) {
            clearTimeout(state.upload115PollTimer);
            state.upload115PollTimer = null;
        }
        if (state.upload115AbortCtrl) {
            try { state.upload115AbortCtrl.abort(); } catch (_) {}
            state.upload115AbortCtrl = null;
        }
    }

    function getUpload115PollIntervalMs() {
        const s = state.upload115ActiveSummary;
        const hasBusy = Boolean(s && ((Number(s.active_count) || 0) > 0 || (Number(s.queued_count) || 0) > 0));
        if (hasBusy) return 3000;
        return state.ptHistoryView === 'upload115' ? 10000 : 15000;
    }

    function startUpload115Polling() {
        stopUpload115Polling();
        if (state.activeTab !== 'pt') return;
        if (global.document && global.document.hidden) return;
        if (typeof global.setTimeout !== 'function') return;
        const delay = getUpload115PollIntervalMs();
        const timer = global.setTimeout(async () => {
            state.upload115PollTimer = null;
            if (state.activeTab !== 'pt' || (global.document && global.document.hidden)) return;
            const seq = ++state.upload115PollSeq;
            const ctrl = typeof global.AbortController === 'function' ? new global.AbortController() : null;
            state.upload115AbortCtrl = ctrl;
            try {
                await refreshPTHistoryAndUpload115({ silent: true, signal: ctrl ? ctrl.signal : undefined });
            } finally {
                if (state.upload115AbortCtrl === ctrl) state.upload115AbortCtrl = null;
                if (seq === state.upload115PollSeq && state.activeTab === 'pt' && !(global.document && global.document.hidden)) {
                    startUpload115Polling();
                }
            }
        }, delay);
        if (timer && typeof timer.unref === 'function') {
            timer.unref();
        }
        state.upload115PollTimer = timer;
    }

    // ==================== Tab 6: Resource Providers (SubX Phase 1B) ====================

    function populateRHSearchSubscriptions() {
        const sel = byId('sc-rh-search-sub');
        if (!sel) return;
        const prev = sel.value;
        const list = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
        let html = '<option value="">不绑定订阅（按默认规则过滤）</option>';
        list.forEach(sub => {
            const seasonTag = sub.media_type === 'tv' && sub.season > 0 ? (' S' + String(sub.season).padStart(2, '0')) : '';
            const tmdbTag = sub.tmdb_id > 0 ? (' · TMDB:' + sub.tmdb_id) : '';
            html += '<option value="' + escapeHTML(sub.id) + '">' + escapeHTML(sub.title + seasonTag + (sub.year ? ' (' + sub.year + ')' : '') + tmdbTag) + '</option>';
        });
        sel.innerHTML = html;
        if (prev) sel.value = prev;
    }

    function loadRHPrefs() {
        try {
            if (!global.localStorage || typeof global.localStorage.getItem !== 'function') return;
            const raw = global.localStorage.getItem(RH_PREFS_STORAGE_KEY);
            if (!raw) return;
            const prefs = JSON.parse(raw);
            if (prefs && typeof prefs === 'object') {
                if (byId('sc-rh-search-verify115') && typeof prefs.verify115 === 'boolean') {
                    byId('sc-rh-search-verify115').checked = prefs.verify115;
                }
                if (byId('sc-rh-search-expand') && typeof prefs.expand === 'boolean') {
                    byId('sc-rh-search-expand').checked = prefs.expand;
                }
            }
        } catch (_) {}
    }

    function saveRHPrefs() {
        try {
            if (!global.localStorage || typeof global.localStorage.setItem !== 'function') return;
            const payload = {
                verify115: Boolean(byId('sc-rh-search-verify115') && byId('sc-rh-search-verify115').checked),
                expand: Boolean(byId('sc-rh-search-expand') && byId('sc-rh-search-expand').checked),
            };
            global.localStorage.setItem(RH_PREFS_STORAGE_KEY, JSON.stringify(payload));
        } catch (_) {}
    }

    async function loadProvidersTab() {
        state.rhLoaded = true;
        loadRHPrefs();
        await Promise.all([
            loadRHProviders(),
            loadPTSubscriptionOptions(),
            loadRHSnapshots(),
        ]);
    }

    const ALLOWED_EMBEDDED_PANELS = Object.freeze({
        hdhive: Object.freeze({
            label: '影巢',
            panelPath: '/api/plugin-center/panels/hdhive',
            cssPath: '/static/css/plugin-panels/hdhive.css',
            jsPath: '/static/js/plugin-panels/hdhive.js',
            modalId: 'hdhive-panel-modal',
            globalOpenFn: 'openHDHivePanel',
        }),
        aiying: Object.freeze({
            label: '爱影',
            panelPath: '/api/plugin-center/panels/aiying',
            cssPath: '/static/css/plugin-panels/aiying.css',
            jsPath: '/static/js/plugin-panels/aiying.js',
            modalId: 'aiying-panel-modal',
            globalOpenFn: 'openAiyingPanel',
        }),
    });

    function resolveSubscriptionsAssetVersion() {
        try {
            if (global.document && typeof global.document.querySelector === 'function') {
                const scriptEl = global.document.querySelector('script[src*="/static/js/subscriptions.js"]');
                if (scriptEl && scriptEl.src) {
                    const u = new URL(scriptEl.src, (global.location && global.location.origin) || 'http://127.0.0.1');
                    const v = u.searchParams.get('v') || '';
                    if (v) {
                        const base = v.split('-bento-')[0];
                        return (base ? (base + '-bento-v15') : 'bento-v15');
                    }
                }
            }
        } catch (_) {}
        return 'bento-v15';
    }

    function ensureSubscriptionsPluginPanelLoader() {
        if (typeof global.showToast !== 'function') {
            global.showToast = () => {};
        }
        if (typeof global.showConfirm !== 'function') {
            global.showConfirm = opts => Promise.resolve(nativeConfirm(opts));
        }
        if (global.PluginPanelLoader && typeof global.PluginPanelLoader.register === 'function') {
            return global.PluginPanelLoader;
        }
        const idPattern = /^[a-z][a-z0-9_]*$/;
        const registrations = new Map();
        const loadingPanels = new Map();
        const loadedStyles = new Map();
        const loadedScripts = new Map();

        function assertPluginId(pluginId) {
            if (!idPattern.test(String(pluginId || ''))) {
                throw new Error('插件标识不合法');
            }
        }

        function getEmbeddedSpec(pluginId) {
            assertPluginId(pluginId);
            const spec = ALLOWED_EMBEDDED_PANELS[pluginId];
            if (!spec) {
                throw new Error('仅支持原地打开影巢或爱影配置面板');
            }
            return spec;
        }

        function trustedEmbeddedAssetUrl(pluginId, assetPath, type) {
            const spec = getEmbeddedSpec(pluginId);
            const origin = (global.location && global.location.origin) || 'http://127.0.0.1';
            const expectedPath = type === 'script' ? spec.jsPath : spec.cssPath;
            const url = new URL(assetPath, origin);
            if (url.origin !== origin || url.pathname !== expectedPath) {
                throw new Error('插件资源路径未通过安全校验');
            }
            url.searchParams.set('v', resolveSubscriptionsAssetVersion());
            return url.href;
        }

        function loadStyle(pluginId, assetPath) {
            const spec = getEmbeddedSpec(pluginId);
            const url = trustedEmbeddedAssetUrl(pluginId, assetPath, 'style');
            if (loadedStyles.has(url)) return loadedStyles.get(url);
            const promise = new Promise((resolve, reject) => {
                const link = global.document.createElement('link');
                link.rel = 'stylesheet';
                link.href = url;
                link.dataset.pluginPanelAsset = pluginId;
                link.onload = resolve;
                link.onerror = () => reject(new Error(spec.label + '样式加载失败'));
                global.document.head.appendChild(link);
            });
            loadedStyles.set(url, promise);
            promise.catch(() => loadedStyles.delete(url));
            return promise;
        }

        function loadScript(pluginId, assetPath) {
            const spec = getEmbeddedSpec(pluginId);
            const url = trustedEmbeddedAssetUrl(pluginId, assetPath, 'script');
            if (loadedScripts.has(url)) return loadedScripts.get(url);
            const promise = new Promise((resolve, reject) => {
                const script = global.document.createElement('script');
                script.src = url;
                script.async = true;
                script.dataset.pluginPanelAsset = pluginId;
                script.onload = resolve;
                script.onerror = () => reject(new Error(spec.label + '脚本加载失败'));
                global.document.head.appendChild(script);
            });
            loadedScripts.set(url, promise);
            promise.catch(() => loadedScripts.delete(url));
            return promise;
        }

        function register(pluginId, lifecycle) {
            assertPluginId(pluginId);
            if (!lifecycle || typeof lifecycle.open !== 'function') {
                throw new Error('插件面板入口无效');
            }
            if (!registrations.has(pluginId)) {
                registrations.set(pluginId, Object.freeze({ open: lifecycle.open }));
            }
        }

        function getRegistration(pluginId) {
            return registrations.get(pluginId) || null;
        }

        async function ensureEmbeddedPanelLoaded(pluginId) {
            const spec = getEmbeddedSpec(pluginId);
            const host = byId('plugin-panel-host');
            if (!host) throw new Error('插件面板容器不存在');
            const rootSelector = '[data-plugin-panel-root="' + pluginId + '"]';
            const alreadyMounted = typeof host.querySelector === 'function'
                ? Boolean(host.querySelector(rootSelector))
                : Boolean(byId(spec.modalId));
            if (registrations.has(pluginId) && alreadyMounted) return;
            if (loadingPanels.has(pluginId)) return loadingPanels.get(pluginId);

            const promise = (async () => {
                const resp = await global.fetch(spec.panelPath, {
                    credentials: 'same-origin',
                    headers: { Accept: 'text/html' },
                });
                if (!resp || !resp.ok) {
                    throw new Error(spec.label + '配置面板加载失败 (' + (resp ? resp.status : 'network') + ')');
                }
                const html = await resp.text();
                const root = global.document.createElement('div');
                if (root.dataset) root.dataset.pluginPanelRoot = pluginId;
                else if (typeof root.setAttribute === 'function') root.setAttribute('data-plugin-panel-root', pluginId);
                root.innerHTML = html;
                host.appendChild(root);
                try {
                    await loadStyle(pluginId, spec.cssPath);
                    await loadScript(pluginId, spec.jsPath);
                    const fallbackFn = spec.globalOpenFn && typeof global[spec.globalOpenFn] === 'function'
                        ? global[spec.globalOpenFn]
                        : null;
                    if (!registrations.has(pluginId) && fallbackFn) {
                        register(pluginId, { open: fallbackFn });
                    }
                    if (!registrations.has(pluginId)) {
                        throw new Error(spec.label + '面板未注册启动入口');
                    }
                } catch (err) {
                    if (typeof root.remove === 'function') root.remove();
                    throw err;
                }
            })().finally(() => loadingPanels.delete(pluginId));

            loadingPanels.set(pluginId, promise);
            return promise;
        }

        const loader = Object.freeze({
            register,
            getRegistration,
            open: async (pluginId) => {
                const spec = getEmbeddedSpec(pluginId);
                await ensureEmbeddedPanelLoaded(pluginId);
                const lifecycle = registrations.get(pluginId);
                if (lifecycle && typeof lifecycle.open === 'function') {
                    return lifecycle.open();
                }
                if (spec.globalOpenFn && typeof global[spec.globalOpenFn] === 'function') {
                    return global[spec.globalOpenFn]();
                }
                throw new Error(spec.label + '面板入口不可用');
            },
        });
        global.PluginPanelLoader = loader;
        return loader;
    }

    async function openEmbeddedPluginPanel(pluginId, triggerBtn) {
        const key = String(pluginId || '').trim().toLowerCase();
        const spec = ALLOWED_EMBEDDED_PANELS[key];
        if (!spec) {
            notify('error', '打开配置面板失败', '不支持的内置面板：' + key);
            return false;
        }
        const origHTML = triggerBtn ? triggerBtn.innerHTML : undefined;
        if (triggerBtn) {
            triggerBtn.disabled = true;
            triggerBtn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i><span>加载中</span>';
        }
        try {
            const loader = ensureSubscriptionsPluginPanelLoader();
            const existing = typeof loader.getRegistration === 'function' ? loader.getRegistration(key) : null;
            const host = byId('plugin-panel-host');
            const rootSelector = '[data-plugin-panel-root="' + key + '"]';
            const mounted = host && typeof host.querySelector === 'function'
                ? Boolean(host.querySelector(rootSelector))
                : Boolean(byId(spec.modalId));
            if (existing && mounted) {
                await existing.open();
                return true;
            }
            if (spec.globalOpenFn && typeof global[spec.globalOpenFn] === 'function' && mounted) {
                await global[spec.globalOpenFn]();
                return true;
            }
            await loader.open(key, triggerBtn);
            return true;
        } catch (err) {
            notify('error', '打开' + spec.label + '配置失败', (err && err.message) || '请稍后重试');
            return false;
        } finally {
            if (triggerBtn && origHTML !== undefined) {
                triggerBtn.disabled = false;
                triggerBtn.innerHTML = origHTML;
            }
        }
    }

    async function openHDHiveConfigPanel(triggerBtn) {
        return openEmbeddedPluginPanel('hdhive', triggerBtn);
    }

    async function openAiyingConfigPanel(triggerBtn) {
        return openEmbeddedPluginPanel('aiying', triggerBtn);
    }

    function getRHSelectableProviders() {
        const list = (Array.isArray(state.rhProviders) ? state.rhProviders : [])
            .filter(p => p && p.provider_key)
            .map(p => p);
        const sourcesArr = Array.isArray(state.sources) ? state.sources : [];
        const embeddedMeta = [
            { key: 'aiying', displayName: '爱影 (Aiying)', defaultPriority: 10, flag: 'is_aiying' },
            { key: 'hdhive', displayName: '影巢 (HDHive)', defaultPriority: 20, flag: 'is_hdhive' },
        ];
        embeddedMeta.forEach(meta => {
            const src = sourcesArr.find(s => s && s.key === meta.key);
            if (src && !list.some(p => p.provider_key === meta.key)) {
                const cachedVerify = state.rhVerifyResults[meta.key] || null;
                const entry = {
                    provider_key: meta.key,
                    display_name: meta.displayName,
                    enabled: Boolean(src.enabled),
                    priority: Number.isFinite(Number(src.priority)) ? Number(src.priority) : meta.defaultPriority,
                    max_credit: Number(src.max_credit || 0),
                    last_status: (cachedVerify && cachedVerify.status) || '',
                    last_error: (cachedVerify && cachedVerify.message) || '',
                };
                entry[meta.flag] = true;
                list.push(entry);
            }
        });
        list.sort((a, b) => {
            const pa = Number.isFinite(Number(a.priority)) ? Number(a.priority) : 100;
            const pb = Number.isFinite(Number(b.priority)) ? Number(b.priority) : 100;
            if (pa !== pb) return pa - pb;
            return String(a.provider_key || '').localeCompare(String(b.provider_key || ''));
        });
        return list;
    }

    async function loadRHProviders(options) {
        const opts = options && typeof options === 'object' ? options : {};
        try {
            const [res, settings] = await Promise.all([apiFetch('/providers'), apiFetch('/sources')]);
            state.rhProviders = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            state.sources = Array.isArray(settings.items) ? settings.items : [];
            const selectable = getRHSelectableProviders();
            if (!opts.preserveSelection || !state.rhDraftInitialized) {
                state.rhDraftSelectedKeys = new Set(
                    selectable.filter(p => p && p.enabled).map(p => p.provider_key)
                );
                state.rhDraftInitialized = true;
            } else {
                const validKeys = new Set(selectable.map(p => p.provider_key));
                state.rhDraftSelectedKeys = new Set(
                    Array.from(state.rhDraftSelectedKeys).filter(k => validKeys.has(k))
                );
            }
            renderRHProviders();
            renderRHProviderChips();
            if (Object.keys(state.rhVerifyResults).length > 0) {
                renderRHVerifySummary();
            }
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
            case 'rate_limited':
                return '<span class="sc-chip sc-chip-warning">限流退避</span>';
            case 'disabled':
                return '<span class="sc-chip sc-chip-neutral">已停用</span>';
            case 'uncertain':
                return '<span class="sc-chip sc-chip-warning">结果未知</span>';
            case 'error':
                return '<span class="sc-chip sc-chip-danger">异常</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral">未检测</span>';
        }
    }

    function rhProviderMonogram(p, idx) {
        const key = String((p && p.provider_key) || '').toLowerCase();
        const toneClasses = [
            'sc-rh-monogram--0',
            'sc-rh-monogram--1',
            'sc-rh-monogram--2',
            'sc-rh-monogram--3',
            'sc-rh-monogram--4',
            'sc-rh-monogram--5',
            'sc-rh-monogram--6',
            'sc-rh-monogram--7',
            'sc-rh-monogram--8',
        ];
        const presets = {
            aiying: { label: 'AY', tone: 1 },
            hdhive: { label: 'HD', tone: 5 },
            tg_monitor: { label: 'TG', tone: 6 },
            hhkan: { label: 'HH', tone: 2 },
            mikan: { label: 'MK', tone: 0 },
            guanying: { label: 'GY', tone: 1 },
            wn4k: { label: '4K', tone: 2 },
            framehdr: { label: 'FH', tone: 3 },
            quanyibao: { label: 'QY', tone: 4 },
            juying: { label: 'JY', tone: 5 },
            sidhub: { label: 'SH', tone: 6 },
            gimy: { label: 'GM', tone: 7 },
            dian115: { label: 'D1', tone: 8 },
        };
        if (presets[key]) {
            return { label: presets[key].label, toneClass: toneClasses[presets[key].tone] };
        }
        const fallback = (key || String((p && p.display_name) || 'RH')).replace(/[^A-Za-z0-9\u4e00-\u9fa5]/g, '').slice(0, 2).toUpperCase() || 'RH';
        return { label: fallback, toneClass: toneClasses[(idx || 0) % toneClasses.length] };
    }

    function formatProviderHost(rawURL) {
        const s = String(rawURL || '').trim();
        if (!s) return '-';
        return s.replace(/^https?:\/\//i, '').replace(/\/+$/, '');
    }

    function renderRHEnabledStatusChip(p, source) {
        if (source && source.legacy) return '';
        const errTitle = p && p.last_error ? (' title="' + escapeHTML(p.last_error) + '"') : '';
        switch (p && p.last_status) {
            case 'ok':
                return '<span class="sc-chip sc-chip-success">正常</span>';
            case 'already_checked':
                return '<span class="sc-chip sc-chip-success">已签到</span>';
            case 'blocked':
                return '<span class="sc-chip sc-chip-danger"' + errTitle + '>CF/验证拦截</span>';
            case 'auth_required':
                return '<span class="sc-chip sc-chip-warning"' + errTitle + '>需凭据</span>';
            case 'region_blocked':
                return '<span class="sc-chip sc-chip-warning"' + errTitle + '>地区受限</span>';
            case 'uncertain':
                return '<span class="sc-chip sc-chip-warning"' + errTitle + '>结果未知</span>';
            case 'error':
                return '<span class="sc-chip sc-chip-danger"' + errTitle + '>异常</span>';
            default:
                return '';
        }
    }

    function renderRHProviderCard(source, idx, providers, isDisabledCompact) {
        const p = Object.assign({}, providers.get(source.key), {
            provider_key: source.key,
            display_name: source.name,
            enabled: source.enabled,
            priority: source.priority,
            max_credit: source.max_credit,
            legacy: Boolean(source.legacy),
        });
        const caps = p.capabilities || {};
        const mono = rhProviderMonogram(p, idx);
        const displayName = p.display_name || p.provider_key;
        const domainHTML = p.base_url
            ? '<div class="sc-rh-card-domain font-mono" title="' + escapeHTML(p.base_url) + '">' + escapeHTML(formatProviderHost(p.base_url)) + '</div>'
            : (!source.legacy && p.provider_key === 'hhkan' ? '<div class="sc-rh-card-domain">内置协议直连</div>' : '');
        const headHTML = '<div class="sc-rh-card-head">'
            + '<span class="sc-rh-monogram ' + escapeHTML(mono.toneClass) + '" aria-hidden="true">' + escapeHTML(mono.label) + '</span>'
            + '<div class="sc-rh-card-meta">'
            + '<div class="sc-rh-card-title-row">'
            + '<span class="sc-rh-card-title" title="' + escapeHTML(displayName) + '">' + escapeHTML(displayName) + '</span>'
            + '<span class="sc-rh-priority-badge" title="优先级 ' + escapeHTML(source.priority) + '">P' + escapeHTML(source.priority) + '</span>'
            + '</div>'
            + domainHTML
            + '</div>'
            + '<button type="button" class="sc-rh-status-toggle ' + (p.enabled ? 'is-on' : 'is-off') + '" data-sc-rh-action="toggle" data-sc-rh-key="' + escapeHTML(p.provider_key) + '">'
            + '<span class="sc-status-dot ' + (p.enabled ? 'is-on' : 'is-off') + '" aria-hidden="true"></span>'
            + '<span>' + (p.enabled ? '已启用' : '已停用') + '</span></button>'
            + '</div>';

        const isHDHive = source.key === 'hdhive';
        const isAiying = source.key === 'aiying';
        const isEmbedded = isHDHive || isAiying;
        const embeddedPanelAttrs = isHDHive
            ? 'data-sc-rh-embedded-panel="hdhive" data-sc-rh-hdhive-panel="1"'
            : 'data-sc-rh-embedded-panel="aiying"';
        if (isDisabledCompact) {
            const cardTitleAttr = p.last_error ? (' title="' + escapeHTML(p.last_error) + '"') : '';
            const compactActions = isEmbedded
                ? ('<button type="button" class="ra-act-btn ra-act-btn--violet sc-rh-act-pill" ' + embeddedPanelAttrs + '><i class="fa-solid fa-sliders"></i><span>配置</span></button>'
                    + '<button type="button" class="ra-act-btn ra-act-btn--emerald sc-rh-act-pill" data-sc-rh-toggle-source="' + escapeHTML(source.key) + '"><i class="fa-solid fa-power-off"></i><span>启用</span></button>')
                : '<button type="button" class="ra-act-btn ra-act-btn--violet sc-rh-act-pill" data-sc-rh-action="config" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-sliders"></i><span>配置</span></button>';
            return '<div class="sc-rh-provider-card is-disabled-compact"' + cardTitleAttr + '>'
                + headHTML
                + '<div class="sc-rh-card-actions sc-rh-card-actions--compact">'
                + compactActions
                + '</div>'
                + '</div>';
        }

        const chips = [];
        const statusChip = renderRHEnabledStatusChip(p, source);
        if (statusChip) chips.push(statusChip);
        if (Number(p.max_credit) > 0) {
            chips.push('<span class="sc-chip sc-chip-primary">上限 ' + escapeHTML(p.max_credit) + ' 积分</span>');
        }
        const chipsHTML = chips.length ? '<div class="sc-rh-card-chips">' + chips.join('') + '</div>' : '';
        const errHTML = (!source.legacy && p.last_error)
            ? '<div class="sc-rh-card-error" title="' + escapeHTML(p.last_error) + '">' + escapeHTML(p.last_error) + '</div>'
            : '';
        const checkinBtn = (!source.legacy && caps.checkin)
            ? '<button type="button" class="ra-act-btn ra-act-btn--emerald sc-rh-act-pill" data-sc-rh-action="checkin" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-calendar-check"></i><span>签到</span></button>'
            : '';
        const primaryConfigBtn = isEmbedded
            ? '<button type="button" class="ra-act-btn ra-act-btn--violet sc-rh-act-pill" ' + embeddedPanelAttrs + '><i class="fa-solid fa-sliders"></i><span>配置</span></button>'
            : '<button type="button" class="ra-act-btn ra-act-btn--violet sc-rh-act-pill" data-sc-rh-action="config" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-sliders"></i><span>配置</span></button>';
        const secondaryActions = isEmbedded
            ? '<button type="button" class="ra-act-btn ra-act-btn--slate sc-rh-act-pill" data-sc-rh-toggle-source="' + escapeHTML(source.key) + '"><i class="fa-solid fa-power-off"></i><span>停用</span></button>'
            : (source.legacy
                ? '<a href="/plugins" class="ra-act-btn ra-act-btn--slate sc-rh-act-pill sc-rh-plugin-link"><i class="fa-solid fa-puzzle-piece"></i><span>插件中心</span></a>'
                : '<button type="button" class="ra-act-btn ra-act-btn--slate sc-rh-act-pill" data-sc-rh-action="ping" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-plug"></i><span>测试</span></button>' + checkinBtn);

        return '<div class="sc-rh-provider-card is-enabled">'
            + '<div class="space-y-2">'
            + headHTML
            + chipsHTML
            + errHTML
            + '</div>'
            + '<div class="sc-rh-card-actions">'
            + primaryConfigBtn
            + secondaryActions
            + '</div>'
            + '</div>';
    }

    function renderRHProviders() {
        const grid = byId('sc-rh-providers-grid');
        if (!grid) return;
        if (!state.sources.length) {
            grid.innerHTML = '<div class="col-span-full py-8 text-center sc-muted">暂无资源站配置</div>';
            return;
        }
        const providers = new Map(state.rhProviders.map(p => [p.provider_key, p]));
        const enabledSources = [];
        const disabledSources = [];
        state.sources.forEach(src => {
            if (src && src.enabled) enabledSources.push(src);
            else if (src) disabledSources.push(src);
        });
        const enabledHTML = enabledSources.map((source, idx) => renderRHProviderCard(source, idx, providers, false)).join('');
        let disabledHTML = '';
        if (disabledSources.length > 0) {
            const foldOpen = enabledSources.length === 0 ? true : Boolean(state.rhDisabledFoldOpen);
            disabledHTML = '<details class="sc-rh-disabled-fold"' + (foldOpen ? ' open' : '') + '>'
                + '<summary class="sc-rh-disabled-summary">'
                + '<span>已停用资源源（' + escapeHTML(disabledSources.length) + ' 个）</span>'
                + '<i class="fa-solid fa-chevron-down sc-rh-disabled-chevron" aria-hidden="true"></i>'
                + '</summary>'
                + '<div class="sc-providers-grid sc-rh-disabled-grid">'
                + disabledSources.map((source, idx) => renderRHProviderCard(source, enabledSources.length + idx, providers, true)).join('')
                + '</div>'
                + '</details>';
        }
        grid.innerHTML = enabledHTML + disabledHTML;
    }

    function getRHProviderEffectiveStatus(prov) {
        if (!prov) return { status: '', message: '', latency_ms: 0 };
        const v = state.rhVerifyResults[prov.provider_key];
        if (v && v.status) {
            return {
                status: v.status,
                message: v.message || prov.last_error || '',
                latency_ms: Number(v.latency_ms || 0),
            };
        }
        return {
            status: prov.last_status || '',
            message: prov.last_error || '',
            latency_ms: 0,
        };
    }

    function rhChipStatusMeta(status) {
        switch (status) {
            case 'ok':
            case 'already_checked':
                return { dotCls: 'is-ok', label: '可用', chipCls: 'sc-chip-success' };
            case 'blocked':
                return { dotCls: 'is-danger', label: 'CF拦截', chipCls: 'sc-chip-danger' };
            case 'auth_required':
                return { dotCls: 'is-warn', label: '需Cookie', chipCls: 'sc-chip-warning' };
            case 'region_blocked':
                return { dotCls: 'is-warn', label: '地区受限', chipCls: 'sc-chip-warning' };
            case 'rate_limited':
                return { dotCls: 'is-warn', label: '限流退避', chipCls: 'sc-chip-warning' };
            case 'disabled':
                return { dotCls: 'is-unknown', label: '已停用', chipCls: 'sc-chip-neutral' };
            case 'error':
                return { dotCls: 'is-danger', label: '异常', chipCls: 'sc-chip-danger' };
            default:
                return { dotCls: 'is-unknown', label: '未验证', chipCls: 'sc-chip-neutral' };
        }
    }

    function isRHSelectionDirty() {
        const selectable = getRHSelectableProviders();
        const savedKeys = new Set(selectable.filter(p => p && p.enabled).map(p => p.provider_key));
        if (savedKeys.size !== state.rhDraftSelectedKeys.size) return true;
        for (const k of state.rhDraftSelectedKeys) {
            if (!savedKeys.has(k)) return true;
        }
        return false;
    }

    function syncRHSelectionUI() {
        const selectable = getRHSelectableProviders();
        const total = selectable.length;
        let selected = 0;
        let usable = 0;
        selectable.forEach(p => {
            if (state.rhDraftSelectedKeys.has(p.provider_key)) selected++;
            const st = getRHProviderEffectiveStatus(p).status;
            if (st === 'ok' || st === 'already_checked') usable++;
        });
        const countEl = byId('sc-rh-selected-count');
        if (countEl) {
            countEl.textContent = '已选 ' + selected + ' / ' + total + ' 站 · 可用 ' + usable + ' 站';
        }
        const unsavedEl = byId('sc-rh-unsaved-badge');
        if (unsavedEl) {
            unsavedEl.classList.toggle('hidden', !isRHSelectionDirty());
        }
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-rh-chip]').forEach(pill => {
                const key = pill.getAttribute('data-sc-rh-chip') || '';
                pill.classList.toggle('is-checked', state.rhDraftSelectedKeys.has(key));
            });
        }
    }

    function syncRHVerifyButtonsDisabled() {
        const busy = state.rhVerifyInFlight > 0;
        const batchBtn = byId('sc-btn-rh-verify-selected');
        if (batchBtn) batchBtn.disabled = busy;
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-rh-chip-ping]').forEach(btn => {
                btn.disabled = busy;
            });
        }
    }

    function renderRHProviderChips() {
        const box = byId('sc-rh-search-provider-chips');
        const verifyBusy = state.rhVerifyInFlight > 0;
        const selectable = getRHSelectableProviders();
        if (box) {
            if (!selectable.length) {
                box.innerHTML = '';
            } else {
                box.innerHTML = selectable.map(p => {
                    const checked = state.rhDraftSelectedKeys.has(p.provider_key);
                    const eff = getRHProviderEffectiveStatus(p);
                    const sm = rhChipStatusMeta(eff.status);
                    const titleAttr = eff.message ? (' title="' + escapeHTML(eff.message) + '"') : '';
                    return '<span class="sc-rh-chip-pill' + (checked ? ' is-checked' : '') + '" data-sc-rh-chip="' + escapeHTML(p.provider_key) + '">'
                        + '<label class="sc-rh-chip-check">'
                        + '<input type="checkbox" data-sc-rh-search-provider="' + escapeHTML(p.provider_key) + '" ' + (checked ? 'checked' : '') + '>'
                        + '<span class="sc-rh-chip-name">' + escapeHTML(p.display_name || p.provider_key) + '</span>'
                        + '<span class="sc-rh-chip-state ' + sm.dotCls + '"' + titleAttr + '>'
                        + '<span class="sc-rh-chip-dot ' + sm.dotCls + '" aria-hidden="true"></span>'
                        + '<span>' + escapeHTML(sm.label) + '</span>'
                        + '</span>'
                        + '</label>'
                        + '<button type="button" class="sc-rh-chip-ping" data-sc-rh-chip-ping="' + escapeHTML(p.provider_key) + '" title="验证 ' + escapeHTML(p.display_name || p.provider_key) + ' 连通性"' + (verifyBusy ? ' disabled' : '') + '>验</button>'
                        + '</span>';
                }).join('');
            }
        }
        syncRHSelectionUI();
    }

    function renderRHVerifySummary() {
        const box = byId('sc-rh-verify-summary');
        if (!box) return;
        const selectable = getRHSelectableProviders();
        const keys = selectable
            .map(p => p.provider_key)
            .filter(k => Object.prototype.hasOwnProperty.call(state.rhVerifyResults, k));
        Object.keys(state.rhVerifyResults).forEach(k => {
            if (keys.indexOf(k) === -1) keys.push(k);
        });
        if (keys.length === 0) {
            box.classList.add('hidden');
            box.innerHTML = '';
            return;
        }
        let okCount = 0;
        let failCount = 0;
        const cardsHTML = keys.map(key => {
            const v = state.rhVerifyResults[key];
            const prov = selectable.find(p => p.provider_key === key);
            const name = (prov && prov.display_name) || key;
            const sm = rhChipStatusMeta(v.status);
            if (v.ok || v.status === 'ok' || v.status === 'already_checked') okCount++;
            else failCount++;
            const needsConfig = v.status === 'auth_required' || v.status === 'blocked' || (key === 'aiying' && v.status === 'disabled');
            const cfgBtnHTML = key === 'hdhive'
                ? '<div class="sc-rh-verify-foot"><button type="button" class="sc-mini-btn sc-rh-verify-cfg-btn" data-sc-rh-embedded-panel="hdhive" data-sc-rh-hdhive-panel="1">去配置</button></div>'
                : (key === 'aiying'
                    ? '<div class="sc-rh-verify-foot"><button type="button" class="sc-mini-btn sc-rh-verify-cfg-btn" data-sc-rh-embedded-panel="aiying">去配置</button></div>'
                    : '<div class="sc-rh-verify-foot"><button type="button" class="sc-mini-btn sc-rh-verify-cfg-btn" data-sc-rh-action="config" data-sc-rh-key="' + escapeHTML(key) + '">去配置</button></div>');
            return '<div class="sc-rh-verify-item">'
                + '<div class="sc-rh-verify-item-head">'
                + '<span class="sc-rh-verify-name" title="' + escapeHTML(name) + '">' + escapeHTML(name) + '</span>'
                + '<span class="sc-rh-verify-badges">'
                + '<span class="sc-chip ' + sm.chipCls + '">' + escapeHTML(sm.label) + '</span>'
                + (v.latency_ms > 0 ? '<span class="sc-rh-verify-latency">' + escapeHTML(v.latency_ms) + ' ms</span>' : '')
                + '</span>'
                + '</div>'
                + (v.message ? '<div class="sc-rh-verify-msg">' + escapeHTML(v.message) + '</div>' : '')
                + (needsConfig ? cfgBtnHTML : '')
                + '</div>';
        }).join('');
        box.classList.remove('hidden');
        box.innerHTML = '<div class="sc-rh-verify-head">'
            + '<span>站点连通性实测结果</span>'
            + '<span class="sc-rh-verify-badges">'
            + '<span class="sc-chip sc-chip-success">可用 ' + okCount + '</span>'
            + '<span class="sc-chip ' + (failCount > 0 ? 'sc-chip-danger' : 'sc-chip-neutral') + '">不可用 ' + failCount + '</span>'
            + '</span>'
            + '</div>'
            + '<div class="sc-rh-verify-grid">' + cardsHTML + '</div>';
    }

    async function verifySelectedRHProviders(keysOptional) {
        if (state.rhVerifyInFlight > 0) return [];
        const selectable = getRHSelectableProviders();
        let targetKeys = [];
        if (Array.isArray(keysOptional) && keysOptional.length > 0) {
            targetKeys = keysOptional.map(k => String(k || '').trim()).filter(Boolean);
        } else if (state.rhDraftSelectedKeys.size > 0) {
            targetKeys = selectable
                .map(p => p.provider_key)
                .filter(k => state.rhDraftSelectedKeys.has(k));
        } else {
            targetKeys = selectable.map(p => p.provider_key);
        }
        if (targetKeys.length === 0) return [];

        const btn = byId('sc-btn-rh-verify-selected');
        const btnLabel = btn && typeof btn.querySelector === 'function' ? btn.querySelector('span') : null;
        state.rhVerifyInFlight++;
        syncRHVerifyButtonsDisabled();
        if (btnLabel) btnLabel.textContent = '验证中 0/' + targetKeys.length + '...';

        const concurrency = Math.min(3, targetKeys.length);
        let cursor = 0;
        let completed = 0;
        const results = new Array(targetKeys.length);

        async function runWorker() {
            while (cursor < targetKeys.length) {
                const idx = cursor++;
                const key = targetKeys[idx];
                const started = Date.now();
                try {
                    const res = await apiFetch('/providers/' + encodeURIComponent(key) + '/ping', { method: 'POST' });
                    const d = res.data || {};
                    const ok = Boolean(d.ok) || d.status === 'ok';
                    const status = d.status || (ok ? 'ok' : 'error');
                    const rec = {
                        provider_key: key,
                        ok,
                        status,
                        message: d.message || (ok ? '连通正常' : '连通失败'),
                        latency_ms: Number(d.latency_ms != null ? d.latency_ms : (Date.now() - started)),
                        checkedAt: Date.now(),
                    };
                    state.rhVerifyResults[key] = rec;
                    results[idx] = rec;
                } catch (err) {
                    const rec = {
                        provider_key: key,
                        ok: false,
                        status: 'error',
                        message: (err && err.message) || '验证请求失败',
                        latency_ms: Date.now() - started,
                        checkedAt: Date.now(),
                    };
                    state.rhVerifyResults[key] = rec;
                    results[idx] = rec;
                }
                completed++;
                if (btnLabel) btnLabel.textContent = '验证中 ' + completed + '/' + targetKeys.length + '...';
            }
        }

        try {
            await Promise.all(Array.from({ length: concurrency }, () => runWorker()));
            await loadRHProviders({ preserveSelection: true });
            renderRHVerifySummary();
            const okCount = results.filter(r => r && (r.ok || r.status === 'ok' || r.status === 'already_checked')).length;
            const failCount = results.length - okCount;
            notify(
                failCount === 0 ? 'success' : 'warning',
                '验证完成',
                '验证完成：可用 ' + okCount + ' / 不可用 ' + failCount
            );
            return results;
        } finally {
            state.rhVerifyInFlight = Math.max(0, state.rhVerifyInFlight - 1);
            if (state.rhVerifyInFlight === 0) {
                syncRHVerifyButtonsDisabled();
                if (btnLabel) btnLabel.textContent = '验证选中站点';
            }
        }
    }

    async function saveRHProviderSelection() {
        const selectable = getRHSelectableProviders();
        if (selectable.length === 0) {
            notify('warning', '暂无可保存站点', '资源站列表尚未加载完成，请稍后重试');
            return false;
        }
        const btn = byId('sc-btn-rh-save-selection');
        if (btn) btn.disabled = true;
        try {
            const items = selectable.map(p => ({
                key: p.provider_key,
                enabled: state.rhDraftSelectedKeys.has(p.provider_key),
            }));
            await apiFetch('/sources', { method: 'PUT', body: { items } });
            saveRHPrefs();
            await loadRHProviders();
            const refreshed = getRHSelectableProviders();
            const enabledProviders = refreshed.filter(p => p && p.enabled);
            const enabledCount = enabledProviders.length;
            const totalCount = refreshed.length;
            const riskyEnabled = enabledProviders.filter(p => {
                const st = getRHProviderEffectiveStatus(p).status;
                return st === 'blocked' || st === 'auth_required' || st === 'error';
            });
            let msg = '已保存资源站勾选（启用 ' + enabledCount + ' / ' + totalCount + ' 站）';
            if (riskyEnabled.length > 0) {
                msg += '；注意：其中 ' + riskyEnabled.length + ' 个已启用站点当前存在拦截/需配置或异常状态';
            }
            notify('success', '保存成功', msg);
            return true;
        } catch (err) {
            notify('error', '保存勾选失败', err.message);
            return false;
        } finally {
            if (btn) btn.disabled = false;
        }
    }

    function applyRHSelectionPreset(preset) {
        const selectable = getRHSelectableProviders();
        if (preset === 'all') {
            state.rhDraftSelectedKeys = new Set(selectable.map(p => p.provider_key));
        } else if (preset === 'clear') {
            state.rhDraftSelectedKeys = new Set();
        } else if (preset === 'usable') {
            const usableKeys = selectable
                .filter(p => {
                    const st = getRHProviderEffectiveStatus(p).status;
                    return st === 'ok' || st === 'already_checked';
                })
                .map(p => p.provider_key);
            if (usableKeys.length === 0) {
                notify('warning', '尚无可用资源站', '尚无已验证可用的资源站，请先点击「验证选中站点」检测连通性');
                return false;
            }
            state.rhDraftSelectedKeys = new Set(usableKeys);
        } else {
            return false;
        }
        renderRHProviderChips();
        return true;
    }

    function openRHProviderModal(prov) {
        if (!prov) return;
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };
        const setHidden = (id, hide) => { const el = byId(id); if (el && el.classList) el.classList.toggle('hidden', Boolean(hide)); };

        const key = String(prov.provider_key || prov.key || '').trim();
        const sourceRec = (state.sources || []).find(s => s && s.key === key) || null;
        const isLegacy = Boolean(prov.legacy)
            || (Boolean(sourceRec && sourceRec.legacy) && !state.rhProviders.some(p => p && p.provider_key === key));
        state.rhModalLegacy = isLegacy;

        const displayName = prov.display_name || prov.name || (sourceRec && sourceRec.name) || key;
        const errBanner = byId('sc-rh-modal-error-banner');
        const errMsg = !isLegacy && prov.last_error ? String(prov.last_error).trim() : '';
        if (errBanner) {
            errBanner.textContent = errMsg ? ('最近异常：' + errMsg) : '';
            errBanner.classList.toggle('hidden', !errMsg);
        }

        setVal('sc-rh-f-key', key);
        setChk('sc-rh-f-enabled', prov.enabled);

        if (isLegacy) {
            const isHDHive = key.toLowerCase() === 'hdhive';
            setText('sc-rh-modal-title', '配置插件源 · ' + displayName);
            setText('sc-rh-f-enabled-label', '启用该内置插件源');
            setVal('sc-rh-f-legacy-priority', prov.priority != null ? prov.priority : (sourceRec ? sourceRec.priority : 10));
            setVal('sc-rh-f-legacy-credit', prov.max_credit != null ? prov.max_credit : (sourceRec ? sourceRec.max_credit : 0));
            setHidden('sc-rh-legacy-fields', false);
            setHidden('sc-rh-wrap-legacy-credit', !isHDHive);
            setHidden('sc-rh-wrap-base-url', true);
            setHidden('sc-rh-wrap-creds', true);
            setHidden('sc-rh-wrap-advanced', true);
            setHidden('sc-rh-hhkan-fields', true);
            openModal('sc-rh-provider-modal');
            return;
        }

        const isHHKan = key.toLowerCase() === 'hhkan';

        setText('sc-rh-modal-title', '配置资源站 · ' + displayName);
        setText('sc-rh-f-enabled-label', '启用该资源站参与聚合搜索');
        setHidden('sc-rh-legacy-fields', true);
        setHidden('sc-rh-wrap-legacy-credit', true);
        setHidden('sc-rh-wrap-base-url', false);
        setHidden('sc-rh-wrap-creds', false);
        setHidden('sc-rh-wrap-advanced', false);

        setVal('sc-rh-f-base-url', prov.base_url || '');
        setVal('sc-rh-f-mirrors', Array.isArray(prov.mirror_urls) ? prov.mirror_urls.join('\n') : '');
        setVal('sc-rh-f-proxy-url', prov.proxy_url || '');
        setVal('sc-rh-f-username', prov.username || '');
        setVal('sc-rh-f-priority', prov.priority != null ? prov.priority : 100);
        setVal('sc-rh-f-max-credit', prov.max_credit != null ? prov.max_credit : 0);

        setHidden('sc-rh-hhkan-fields', !isHHKan);
        [
            'sc-rh-wrap-mirrors',
            'sc-rh-wrap-username',
            'sc-rh-wrap-max-credit',
            'sc-rh-wrap-cookie',
            'sc-rh-wrap-password',
            'sc-rh-wrap-api-creds',
        ].forEach(id => setHidden(id, isHHKan));

        const baseUrlInput = byId('sc-rh-f-base-url');
        if (isHHKan) {
            setText('sc-rh-f-base-url-label', '外部后端地址（可选，留空直连内置好好看协议）');
            if (baseUrlInput) baseUrlInput.placeholder = '留空直连内置好好看协议';
            setText('sc-rh-f-app-token-label', '外部后端访问令牌（可选，AES-GCM 加密存储）');
            const extra = (prov.extra && typeof prov.extra === 'object') ? prov.extra : {};
            setVal('sc-rh-f-hhkan-limit', extra.default_limit != null ? extra.default_limit : 20);
            setVal('sc-rh-f-hhkan-probe-max', extra.probe_max != null ? extra.probe_max : 5);
            setVal('sc-rh-f-hhkan-timeout', extra.timeout_seconds != null ? extra.timeout_seconds : 30);
            setVal('sc-rh-f-hhkan-cid', extra.offline_target_cid != null ? extra.offline_target_cid : '');
            setChk('sc-rh-f-hhkan-dry-run', Boolean(extra.offline_dry_run));
            setChk('sc-rh-f-hhkan-whole-season', Boolean(extra.allow_whole_season));
        } else {
            setText('sc-rh-f-base-url-label', '站点主地址 (base_url)');
            if (baseUrlInput) baseUrlInput.placeholder = 'https://example.com/';
            setText('sc-rh-f-app-token-label', 'App Token (x-app-user-token)');
        }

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
        const clampInt = (raw, def, minV, maxV) => {
            const n = parseInt(String(raw != null ? raw : ''), 10);
            if (!Number.isFinite(n)) return def;
            return Math.max(minV, Math.min(maxV, n));
        };
        if (state.rhModalLegacy) {
            const body = {
                key,
                enabled: Boolean(byId('sc-rh-f-enabled') && byId('sc-rh-f-enabled').checked),
                priority: clampInt(byId('sc-rh-f-legacy-priority') ? byId('sc-rh-f-legacy-priority').value : 10, 10, 0, 9999),
            };
            if (key.toLowerCase() === 'hdhive') {
                body.max_credit = clampInt(byId('sc-rh-f-legacy-credit') ? byId('sc-rh-f-legacy-credit').value : 0, 0, 0, 999999);
            }
            try {
                await apiFetch('/sources', { method: 'PUT', body });
                notify('success', '插件源配置已保存', key);
                closeModal('sc-rh-provider-modal');
                await loadRHProviders({ preserveSelection: true });
            } catch (err) {
                notify('error', '保存插件源配置失败', err.message);
            }
            return;
        }
        const isHHKan = key.toLowerCase() === 'hhkan';
        const payload = {
            enabled: Boolean(byId('sc-rh-f-enabled') && byId('sc-rh-f-enabled').checked),
            base_url: (byId('sc-rh-f-base-url') && byId('sc-rh-f-base-url').value.trim()) || '',
            mirror_urls: isHHKan ? [] : splitCSV(byId('sc-rh-f-mirrors') ? byId('sc-rh-f-mirrors').value : ''),
            proxy_url: (byId('sc-rh-f-proxy-url') && byId('sc-rh-f-proxy-url').value.trim()) || '',
            username: isHHKan ? '' : ((byId('sc-rh-f-username') && byId('sc-rh-f-username').value.trim()) || ''),
            priority: Number((byId('sc-rh-f-priority') && byId('sc-rh-f-priority').value) || 100),
            max_credit: isHHKan ? 0 : Number((byId('sc-rh-f-max-credit') && byId('sc-rh-f-max-credit').value) || 0),
            cookie: isHHKan ? '' : ((byId('sc-rh-f-cookie') && byId('sc-rh-f-cookie').value.trim()) || ''),
            clear_cookie: isHHKan ? false : Boolean(byId('sc-rh-f-clear-cookie') && byId('sc-rh-f-clear-cookie').checked),
            password: isHHKan ? '' : ((byId('sc-rh-f-password') && byId('sc-rh-f-password').value.trim()) || ''),
            clear_password: isHHKan ? false : Boolean(byId('sc-rh-f-clear-password') && byId('sc-rh-f-clear-password').checked),
            api_id: isHHKan ? '' : ((byId('sc-rh-f-api-id') && byId('sc-rh-f-api-id').value.trim()) || ''),
            clear_api_id: isHHKan ? false : Boolean(byId('sc-rh-f-clear-api-id') && byId('sc-rh-f-clear-api-id').checked),
            api_key: isHHKan ? '' : ((byId('sc-rh-f-api-key') && byId('sc-rh-f-api-key').value.trim()) || ''),
            clear_api_key: isHHKan ? false : Boolean(byId('sc-rh-f-clear-api-key') && byId('sc-rh-f-clear-api-key').checked),
            app_token: (byId('sc-rh-f-app-token') && byId('sc-rh-f-app-token').value.trim()) || '',
            clear_app_token: Boolean(byId('sc-rh-f-clear-app-token') && byId('sc-rh-f-clear-app-token').checked),
        };
        if (isHHKan) {
            payload.extra = {
                default_limit: clampInt(byId('sc-rh-f-hhkan-limit') ? byId('sc-rh-f-hhkan-limit').value : 20, 20, 1, 50),
                probe_max: clampInt(byId('sc-rh-f-hhkan-probe-max') ? byId('sc-rh-f-hhkan-probe-max').value : 5, 5, 1, 50),
                timeout_seconds: clampInt(byId('sc-rh-f-hhkan-timeout') ? byId('sc-rh-f-hhkan-timeout').value : 30, 30, 5, 120),
                offline_target_cid: (byId('sc-rh-f-hhkan-cid') && byId('sc-rh-f-hhkan-cid').value.trim()) || '',
                offline_dry_run: Boolean(byId('sc-rh-f-hhkan-dry-run') && byId('sc-rh-f-hhkan-dry-run').checked),
                allow_whole_season: Boolean(byId('sc-rh-f-hhkan-whole-season') && byId('sc-rh-f-hhkan-whole-season').checked),
            };
        }
        try {
            await apiFetch('/providers/' + encodeURIComponent(key), { method: 'PUT', body: payload });
            delete state.rhVerifyResults[key];
            if (state.rhDraftInitialized) {
                if (payload.enabled) state.rhDraftSelectedKeys.add(key);
                else state.rhDraftSelectedKeys.delete(key);
            }
            notify('success', '资源站配置已保存', key);
            closeModal('sc-rh-provider-modal');
            await loadRHProviders({ preserveSelection: true });
            renderRHVerifySummary();
        } catch (err) {
            notify('error', '保存资源站配置失败', err.message);
        }
    }

    async function saveSourceSettings(button, body) {
        button.disabled = true;
        try {
            await apiFetch('/sources', { method: 'PUT', body });
            if (body && body.key && typeof body.enabled === 'boolean' && state.rhDraftInitialized) {
                if (body.enabled) state.rhDraftSelectedKeys.add(body.key);
                else state.rhDraftSelectedKeys.delete(body.key);
            }
            await loadRHProviders({ preserveSelection: true });
            notify('success', '资源源设置已保存', '');
        } catch (err) {
            notify('error', '保存资源源设置失败', err.message);
        } finally {
            button.disabled = false;
        }
    }

    async function pingRHProvider(prov) {
        if (!prov || !prov.provider_key) return;
        const key = prov.provider_key;
        const started = Date.now();
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(key) + '/ping', { method: 'POST' });
            const d = res.data || {};
            const ok = Boolean(d.ok) || d.status === 'ok';
            const status = d.status || (ok ? 'ok' : 'error');
            state.rhVerifyResults[key] = {
                provider_key: key,
                ok,
                status,
                message: d.message || (ok ? '连通正常' : '连通失败'),
                latency_ms: Number(d.latency_ms != null ? d.latency_ms : (Date.now() - started)),
                checkedAt: Date.now(),
            };
            notify(ok ? 'success' : 'warning', (prov.display_name || key) + ' 连通测试', d.message || (ok ? '连通正常' : '连通失败'));
            await loadRHProviders({ preserveSelection: true });
            renderRHVerifySummary();
        } catch (err) {
            state.rhVerifyResults[key] = {
                provider_key: key,
                ok: false,
                status: 'error',
                message: (err && err.message) || '测试连通失败',
                latency_ms: Date.now() - started,
                checkedAt: Date.now(),
            };
            notify('error', '测试连通失败', err.message);
            await loadRHProviders({ preserveSelection: true });
            renderRHVerifySummary();
        }
    }

    async function checkinRHProvider(prov) {
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(prov.provider_key) + '/checkin', { method: 'POST' });
            const d = res.data || {};
            notify(d.ok ? 'success' : 'warning', (prov.display_name || prov.provider_key) + ' 签到结果', d.message || d.status);
            await loadRHProviders({ preserveSelection: true });
        } catch (err) {
            notify('error', '签到失败', err.message);
            await loadRHProviders({ preserveSelection: true });
        }
    }

    async function runRHSearch() {
        const subID = Number((byId('sc-rh-search-sub') && byId('sc-rh-search-sub').value) || 0);
        const keyword = (byId('sc-rh-search-keyword') && byId('sc-rh-search-keyword').value.trim()) || '';
        const verify115 = Boolean(byId('sc-rh-search-verify115') && byId('sc-rh-search-verify115').checked);
        const expandLinks = Boolean(byId('sc-rh-search-expand') && byId('sc-rh-search-expand').checked);

        let providers = [];
        let hasCheckboxes = false;
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const cbs = Array.from(global.document.querySelectorAll('[data-sc-rh-search-provider]'));
            if (cbs.length > 0) {
                hasCheckboxes = true;
                cbs.forEach(cb => {
                    if (cb.checked) providers.push(cb.getAttribute('data-sc-rh-search-provider'));
                });
            }
        }
        if (hasCheckboxes && providers.length === 0) {
            notify('warning', '请选择资源站', '请至少勾选一个资源站');
            return;
        }
        const listBox = byId('sc-rh-results-list');
        if (listBox) listBox.innerHTML = '<div class="py-8 text-center sc-muted">正在并发检索已选资源源并按规则评分...</div>';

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
                    link_id: meta.link_id || meta.slug || c.id || '',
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
                const unlockedURL = String(d.share_url || d.url).trim();
                c.url = unlockedURL;
                c.share_url = unlockedURL;
                c.passcode = d.passcode || '';
                const lowerURL = unlockedURL.toLowerCase();
                if (lowerURL.indexOf('magnet:') === 0) {
                    c.link_type = 'magnet';
                    c.transferable = true;
                } else if (lowerURL.indexOf('ed2k:') === 0) {
                    c.link_type = 'ed2k';
                    c.transferable = true;
                } else if (/^https?:\/\/(?:www\.)?(?:115\.com|115cdn\.com|anxia\.com)\/s\//i.test(unlockedURL)) {
                    c.link_type = '115';
                    c.transferable = true;
                } else {
                    c.link_type = 'other';
                    c.transferable = false;
                }
                renderRHSearchResults(null);
                notify(
                    'success',
                    '资源解锁成功',
                    d.message || (c.transferable
                        ? '现在可直接触发 115 转存'
                        : '已获取分享链接（非 115/磁力/电驴，不支持直接转存 115）')
                );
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
        const countEl = byId('sc-rh-snapshots-count');
        if (countEl) {
            countEl.textContent = state.rhSnapshots.length + ' 条';
        }
        const tbody = byId('sc-rh-snapshots-tbody');
        if (!tbody) return;
        if (!state.rhSnapshots.length) {
            tbody.innerHTML = '<tr><td colspan="3" class="text-center py-6 sc-muted">暂无择优决策快照</td></tr>';
            return;
        }
        tbody.innerHTML = state.rhSnapshots.map(sn => {
            const statusText = sn.status === 'ok' ? '正常' : (sn.status === 'empty' ? '无命中' : (sn.status || '正常'));
            return '<tr>'
                + '<td><div class="font-bold text-[12px]">#' + escapeHTML(sn.id) + (sn.subscription_id > 0 ? (' · 订阅 #' + escapeHTML(sn.subscription_id)) : '') + '</div>'
                + '<div class="text-[11px] font-mono sc-muted">' + escapeHTML(formatBeijingDateTime(sn.created_at)) + '</div></td>'
                + '<td><span class="sc-chip ' + (sn.status === 'ok' ? 'sc-chip-success' : 'sc-chip-neutral') + '">' + escapeHTML(statusText) + '</span>'
                + '<div class="text-[11px] sc-muted mt-1">' + escapeHTML(sn.message || '') + '</div></td>'
                + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-rh-snapshot-id="' + escapeHTML(sn.id) + '">明细</button></td>'
                + '</tr>';
        }).join('');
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
            + decisions.map(d => {
                const outcomeLabel = d.outcome === 'selected' ? '选中' : (d.outcome === 'skipped' ? '淘汰' : (d.outcome || ''));
                return '<div class="sc-snap-row">'
                    + '<div class="min-w-0 flex-1">'
                    + '<span class="sc-chip ' + (d.outcome === 'selected' ? 'sc-chip-success' : 'sc-chip-neutral') + ' mr-1.5">' + escapeHTML(outcomeLabel) + '</span>'
                    + '<span class="sc-chip sc-chip-primary mr-1.5">评分 ' + escapeHTML(d.score || 0) + '</span>'
                    + '<span class="font-bold">' + escapeHTML(d.title) + '</span>'
                    + '<span class="text-[11px] sc-muted ml-1.5">(' + escapeHTML(d.source) + ')</span>'
                    + '</div>'
                    + '<div class="text-[11px] sc-muted">' + escapeHTML(d.reason || '') + '</div>'
                    + '</div>';
            }).join('')
            + '</div>';
    }


    function applyURLFiltersAndSync(searchStr, options) {
        const opts = options && typeof options === 'object' ? options : {};
        const filters = resolveInitialContentFilters(searchStr);
        state.contentStatus = filters.status;
        state.contentSort = filters.sort;
        const statusEl = byId('sc-filter-status');
        if (statusEl) statusEl.value = filters.status;
        const sortEl = byId('sc-filter-sort');
        if (sortEl) sortEl.value = filters.sort;
        syncKPIActiveState();
        syncWashCardVisibility(filters.status === 'wash_pending');
        if (opts.reload) {
            state.page = 1;
            loadContents();
        }
        return filters;
    }

    async function init() {
        bindEvents();
        setViewMode(state.viewMode, false);
        applyNavPermissionsUI();
        const access = getNavAccess();
        const searchStr = global.location && typeof global.location.search === 'string' ? global.location.search : '';
        const initialContentFilters = applyURLFiltersAndSync(searchStr, { reload: false });

        if (!access.hasSubscriptions) {
            return;
        }
        let initialTab = '';
        try {
            if (searchStr) {
                const params = new URLSearchParams(searchStr);
                initialTab = String(params.get('tab') || '').trim().toLowerCase();
            }
        } catch (_) {}
        let savedTab = '';
        if (!initialTab && !initialContentFilters.hasExplicitContentFilter) {
            try {
                if (global.sessionStorage && typeof global.sessionStorage.getItem === 'function') {
                    savedTab = String(global.sessionStorage.getItem(ACTIVE_TAB_STORAGE_KEY) || '').trim();
                }
            } catch (_) {}
        }
        const targetTab = initialTab || savedTab;
        if (targetTab && (VALID_TABS.has(targetTab) || targetTab === 'mp-import') && targetTab !== 'contents') {
            switchTab(targetTab);
        }
        await Promise.all([loadTemplates(), loadAutoRunner(), loadWashConfig()]);
        await loadContents();
    }

    global.SubscriptionCenter = {
        state,
        PT_MP_DIMENSIONS,
        PT_MP_SORT_OPTIONS,
        escapeHTML,
        normalizePosterPath,
        normalizeExternalPosterURL,
        posterProxyURL,
        setViewMode,
        renderContentsGrid,
        renderContentsTable,
        splitCSV,
        confirmAction,
        openModal,
        closeModal,
        closeTopModal,
        applyKPIFilter,
        resolveInitialContentFilters,
        switchTab,
        switchMPMode,
        switchPTMPMode,
        loadTemplates,
        loadAutoRunner,
        saveAutoRunner,
        runAutoRunner,
        loadWashConfig,
        saveWashConfig,
        selectWashSource,
        setWashPanelOpen,
        syncWashCardVisibility,
        runWashBatch,
        runWashForSubscription,
        markSubscriptionCompleted,
        loadContents,
        refreshContentsFromButton,
        openContentModal,
        saveContentFromModal,
        deleteContentSubscription,
        jumpToPTSearchForSubscription,
        openTemplateModal,
        renderSearchCandidates,
        searchTMDBForModal,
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
        renderPTSitesGrid,
        renderPTSitesSummary,
        formatPTTrafficBytes,
        computePTTrafficBarPct,
        siteMonogramInfo,
        filterAndSortPTSites,
        setPTSitesFilter,
        setPTSitesSearch,
        setPTSitesSort,
        togglePTSiteProxy,
        syncMPFromPopover,
        refreshPTSitesData,
        deletePTSite,
        loadPTSubscriptionOptions,
        openPTSiteModal,
        syncPTSiteSelectionUI,
        applyPTSitePreset,
        selectOnlyPTSite,
        redactSensitiveURL,
        ptCandidateKey,
        sanitizePTCandidateForStorage,
        savePTLastSearchState,
        restorePTLastSearchState,
        clearSavedPTSearch,
        formatEpisodeRanges,
        resolvePTMissingContext,
        extractPTEpisodeRange,
        evaluatePTCandidateMissing,
        formatPTPushErrorMessage,
        extractPTSite,
        extractPTSeason,
        extractPTPromotion,
        extractPTVideoCodec,
        extractPTQuality,
        extractPTResolution,
        extractPTReleaseGroup,
        extractPTCandidateMeta,
        parsePTPubDateTimestamp,
        aggregatePTFilterOptions,
        togglePTMPFilterValue,
        clearPTMPDimension,
        setPTMPMatchedOnly,
        setPTMPFreeOnly,
        setPTMPMissingOnly,
        setPTMPKeyword,
        setPTMPSort,
        removePTMPActiveTag,
        resetPTMPFilters,
        togglePTMPPopover,
        closePTMPPopover,
        runPTRSS,
        runPTSearch,
        renderPTSearchResults,
        pushPTSearchCandidate,
        loadPTHistory,
        renderPTHistoryTable,
        setPTHistoryView,
        loadUpload115History,
        renderUpload115LiveBar,
        renderUpload115QueueTable,
        refreshPTHistoryAndUpload115,
        retryUpload115Job,
        cancelUpload115Job,
        triggerUpload115ScanFromQueue,
        startUpload115Polling,
        stopUpload115Polling,
        upload115StatusMeta,
        redactUpload115Secrets,
        importMPSites,
        syncPTSnapshot,
        loadProvidersTab,
        loadRHProviders,
        loadRHPrefs,
        saveRHPrefs,
        getRHProviderEffectiveStatus,
        isRHSelectionDirty,
        syncRHSelectionUI,
        renderRHProviders,
        renderRHProviderChips,
        renderRHVerifySummary,
        verifySelectedRHProviders,
        saveRHProviderSelection,
        applyRHSelectionPreset,
        openRHProviderModal,
        saveRHProviderFromModal,
        saveSourceSettings,
        pingRHProvider,
        checkinRHProvider,
        runRHSearch,
        check115ForCurrentResults,
        unlockRHCandidate,
        transferRHCandidate,
        loadRHSnapshots,
        renderRHSnapshots,
        renderRHSnapshotDetail,
        viewRHSnapshotDetail,
        getRHSelectableProviders,
        openEmbeddedPluginPanel,
        openHDHiveConfigPanel,
        openAiyingConfigPanel,
        formatBeijingDateTime,
        formatBeijingTimeHHMM,
        formatRunDuration,
        isValidPopularRun,
        setPopularRunsFilter,
        renderPopularRuns,
        openPopularRunDetail,
        formatBytesHuman,
        loadPopularTab,
        renderPopularConfig,
        renderPopularChartsGrid,
        togglePopularChartParams,
        closePopularChartParams,
        savePopularChartParams,
        syncPopularDraftInput,
        collectPopularConfig,
        savePopularConfig,
        togglePopularChart,
        togglePopularGlobalEnabled,
        syncFBZPopularCharts,
        setPopularFilter,
        setPopularSearch,
        triggerPopularRun,
        posterProxyURL,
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
