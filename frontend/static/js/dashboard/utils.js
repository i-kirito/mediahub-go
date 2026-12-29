/**
 * dashboard/utils.js
 * 公共工具函数 — fetchJSON(带缓存) / 安全 DOM / 网格计算 / 懒加载
 */

/* ---- 🔥 获取当前 AbortSignal（用于取消请求） ---- */
function getDashboardSignal() {
    if (window._dashboardAbortController && window._dashboardAbortController.signal) {
        return window._dashboardAbortController.signal;
    }
    return undefined;
}

/* ---- API 缓存层 ---- */
const _apiCache = {};
const DEFAULT_CACHE_TTL = 60000; // 60s

/**
 * 统一的 JSON 请求封装（带内存缓存 + AbortSignal 支持）
 * @param {string} url
 * @param {object} opts - fetch options + { cacheTTL: ms, noCache: bool, signal: AbortSignal }
 */
async function fetchJSON(url, opts = {}) {
    const { cacheTTL = DEFAULT_CACHE_TTL, noCache = false, signal, ...fetchOpts } = opts;
    
    // 只缓存 GET 请求
    if (!noCache && (!fetchOpts.method || fetchOpts.method === 'GET')) {
        const cached = _apiCache[url];
        if (cached && Date.now() - cached.ts < cacheTTL) {
            return cached.data;
        }
    }
    
    // 合并 signal 到 fetch options
    const finalOpts = { ...fetchOpts };
    if (signal) {
        finalOpts.signal = signal;
    }
    
    // Retry transient failures (container restart / upstream hiccup) so widgets
    // recover on their own instead of staying on "数据拉取失败" until a reload.
    const method = (fetchOpts.method || 'GET').toUpperCase();
    const maxAttempts = method === 'GET' ? 3 : 1;
    let res = null;
    let lastErr = null;
    for (let attempt = 0; attempt < maxAttempts; attempt++) {
        try {
            res = await fetch(url, finalOpts);
            if (res.ok || res.status < 500 || attempt === maxAttempts - 1) break;
        } catch (err) {
            if (err && err.name === 'AbortError') throw err;
            lastErr = err;
            if (attempt === maxAttempts - 1) throw err;
        }
        await new Promise(resolve => setTimeout(resolve, 800 * (attempt + 1)));
    }
    if (!res) throw lastErr || new Error('network error');
    if (res.status === 401 || res.status === 403) {
        // Session expired: send the operator back to login instead of leaving every
        // widget stuck on "数据拉取失败".
        if (!window.__dashAuthRedirecting) {
            window.__dashAuthRedirecting = true;
            window.location.href = '/login?next=' + encodeURIComponent(location.pathname + location.search);
        }
        throw new Error(`HTTP ${res.status}`);
    }
    if (!res.ok) throw new Error(`HTTP ${res.status}`);
    const json = await res.json();
    if (!noCache && (!fetchOpts.method || fetchOpts.method === 'GET')) {
        _apiCache[url] = { data: json, ts: Date.now() };
        // 缓存上限：超 200 条时淘汰过期条目，仍超则删最旧
        const keys = Object.keys(_apiCache);
        if (keys.length > 200) {
            const now = Date.now();
            const expired = keys.filter(k => now - _apiCache[k].ts >= cacheTTL);
            expired.forEach(k => delete _apiCache[k]);
            if (Object.keys(_apiCache).length > 200) {
                const sorted = Object.entries(_apiCache).sort((a, b) => a[1].ts - b[1].ts);
                sorted.slice(0, sorted.length - 200).forEach(([k]) => delete _apiCache[k]);
            }
        }
    }
    return json;
}

/** 清除指定 URL 或全部缓存 */
function clearApiCache(url) {
    if (url) delete _apiCache[url];
    else Object.keys(_apiCache).forEach(k => delete _apiCache[k]);
}

/**
 * 带 loading/error 状态的 fetch 封装
 * @param {string} url
 * @param {HTMLElement} container - 显示 loading/error 的容器
 * @param {Function} onSuccess - (data) => void，成功时的渲染回调
 * @param {object} opts - { emptyText, errorText, checkFn }
 */
async function fetchAndRender(url, container, onSuccess, opts = {}) {
    const { emptyText = '暂无数据', errorText = '加载失败', checkFn, signal } = opts;
    try {
        // 🔥 传递 signal 给 fetchJSON
        const json = await fetchJSON(url, { signal });
        if (checkFn && !checkFn(json)) {
            container.innerHTML = `<div class="text-[13px] text-gray-400 text-center py-8">${escapeHtml(emptyText)}</div>`;
            return null;
        }
        onSuccess(json);
        return json;
    } catch (e) {
        // 🔥 AbortError 不显示错误
        if (e.name === 'AbortError') {
            return null;
        }
        container.innerHTML = `<div class="text-[13px] text-gray-400 text-center py-8">${escapeHtml(errorText)}</div>`;
        return null;
    }
}

/** HTML 转义 — 防 XSS */
function escapeHtml(str) {
    if (typeof str !== 'string') return '';
    const map = { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' };
    return str.replace(/[&<>"']/g, c => map[c]);
}

/** 安全创建文本节点 */
function safeText(parent, text) {
    parent.appendChild(document.createTextNode(text));
}

/**
 * 网格内容溢出控制 — 按整行隐藏，绝不露出半截行
 * 用容器自身的实际高度（flex-1 撑开后的值），不硬编码偏移量
 */
function fitGridContent(containerId, scrollMode) {
    const container = document.getElementById(containerId);
    if (!container || container.children.length === 0) return;
    if (window.innerWidth < 768) {
        container.style.maxHeight = '';
        container.style.overflow = '';
        Array.from(container.children).forEach(child => { child.style.display = ''; });
        return;
    }

    // 先全部显示，清除之前的限制
    const children = Array.from(container.children);
    children.forEach(child => { child.style.display = ''; });
    container.style.maxHeight = 'none';
    container.style.overflow = 'visible';
    void container.offsetHeight;

    const widget = container.closest('.widget-item');
    if (!widget) return;
    const widgetRect = widget.getBoundingClientRect();
    const containerRect = container.getBoundingClientRect();
    const availH = widgetRect.bottom - containerRect.top - 24;

    if (availH < 40) {
        container.style.maxHeight = '60px';
        container.style.overflow = 'auto';
        return;
    }
    container.style.display = '';

    // 🔥 滚动模式：不隐藏内容，允许滚动查看全部
    if (scrollMode) {
        container.style.maxHeight = Math.floor(availH) + 'px';
        container.style.overflowY = 'auto';
        return;
    }

    const containerTop = containerRect.top;

    // 按行分组（同一行的子项 top 值相近，容差 3px）
    const rows = [];
    children.forEach(child => {
        const rect = child.getBoundingClientRect();
        const relTop = rect.top - containerTop;
        const relBottom = rect.bottom - containerTop;
        let row = rows.find(r => Math.abs(r.top - relTop) < 3);
        if (!row) {
            row = { top: relTop, bottom: relBottom, children: [] };
            rows.push(row);
        }
        row.bottom = Math.max(row.bottom, relBottom);
        row.children.push(child);
    });
    rows.sort((a, b) => a.top - b.top);

    // 找出能完整放下的最大行数（容差 5px，避免亚像素误差裁掉整行）
    let visibleRows = 0;
    for (let i = 0; i < rows.length; i++) {
        if (rows[i].bottom <= availH + 5) {
            visibleRows = i + 1;
        } else {
            break;
        }
    }

    // 隐藏超出行
    for (let i = 0; i < rows.length; i++) {
        rows[i].children.forEach(child => { child.style.display = i < visibleRows ? '' : 'none'; });
    }

    // maxHeight 精确到最后可见行底边
    if (visibleRows > 0) {
        container.style.maxHeight = Math.ceil(rows[visibleRows - 1].bottom) + 'px';
    } else {
        container.style.maxHeight = '0';
    }
    container.style.overflow = 'hidden';
}

/**
 * IntersectionObserver 懒加载 — widget 进入视口时才执行 fetchFn
 * @param {string} widgetId - data-id
 * @param {Function} fetchFn - 要执行的加载函数
 */
function lazyLoadWidget(widgetId, fetchFn) {
    let done = false;
    const run = () => { if (done) return; done = true; fetchFn(); };
    const el = document.querySelector(`.widget-item[data-id="${widgetId}"]`);
    if (!el) { run(); return; }
    let observer = null;
    try {
        observer = new IntersectionObserver((entries) => {
            if (entries[0].isIntersecting) {
                if (observer) observer.disconnect();
                run();
            }
        }, { rootMargin: '600px' });
        observer.observe(el);
    } catch (_) {
        run();
        return;
    }
    // Safety net: a widget that stays out of view (or a detached grid) must not sit
    // on its loading spinner forever.
    setTimeout(run, 1200);
}

const DASHBOARD_POSTER_FALLBACK = '/static/img/logo-app-2.png';
const SAFE_DASH_EMBY_ID_RE = /^[A-Za-z0-9_.-]{1,128}$/;
const SAFE_DASH_TMDB_FILE_RE = /^\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$/i;
const SAFE_DASH_TMDB_ABS_RE = /^https?:\/\/image\.tmdb\.org(?::443)?\/t\/p\/[A-Za-z0-9_]{1,24}(\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp))$/i;
const SAFE_DASH_FBZ_IMG_RE = /^\/Items\/([A-Za-z0-9_.-]{1,128})\/Images\/Primary(?:[/?].*)?$/i;
const SAFE_DASH_PROXY_IMG_RE = /^\/api\/proxy\/image\/([A-Za-z0-9_.-]{1,128})\/primary$/i;
const SAFE_DASH_STATIC_ASSET_RE = /^\/static\/[A-Za-z0-9_./-]+\.(?:png|jpg|jpeg|webp|svg|ico)$/i;
const SAFE_DASH_DOUBAN_HOST_RE = /^img[1-9]\.doubanio\.com$/;
const SAFE_DASH_DOUBAN_PATH_RE = /^\/view\/photo\/[A-Za-z0-9_-]{1,40}\/public\/p[0-9]{4,16}\.(?:jpg|jpeg|png|webp)$/i;
const SAFE_DASH_BGM_PATH_RE = /^\/pic\/cover\/[lcmsg]\/[0-9a-f]{2}\/[0-9a-f]{2}\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$/i;

function isSafeDashboardItemId(value) {
    if (value === null || value === undefined || typeof value === 'boolean') return false;
    const id = String(value).trim();
    if (!id || id === '0' || id === '.' || id === '..' || id.includes('..')) return false;
    return SAFE_DASH_EMBY_ID_RE.test(id);
}

function normalizeDashboardExternalPosterUrl(rawUrl) {
    const s = String(rawUrl == null ? '' : rawUrl).trim();
    if (!s || /[?#\\@%\s]/.test(s)) return '';
    let isHttp = false;
    let rest = '';
    if (s.startsWith('https://')) {
        rest = s.slice(8);
    } else if (s.startsWith('http://')) {
        rest = s.slice(7);
        isHttp = true;
    } else {
        return '';
    }
    if (!rest || rest.includes('//') || rest.includes('..')) return '';
    const slash = rest.indexOf('/');
    if (slash <= 0) return '';
    let authority = rest.slice(0, slash).toLowerCase();
    const pathname = rest.slice(slash);
    if (isHttp) {
        if (authority.endsWith(':80')) authority = authority.slice(0, -3);
        if (!authority || authority.includes(':')) return '';
        if (authority === 'lain.bgm.tv' && SAFE_DASH_BGM_PATH_RE.test(pathname)) {
            return `https://${authority}${pathname}`;
        }
        return '';
    }
    if (authority.endsWith(':443')) authority = authority.slice(0, -4);
    if (!authority || authority.includes(':')) return '';
    if (SAFE_DASH_DOUBAN_HOST_RE.test(authority) && SAFE_DASH_DOUBAN_PATH_RE.test(pathname)) {
        return `https://${authority}${pathname}`;
    }
    if (authority === 'lain.bgm.tv' && SAFE_DASH_BGM_PATH_RE.test(pathname)) {
        return `https://${authority}${pathname}`;
    }
    return '';
}

function resolveDashboardPosterUrl(rawPath, size = 'w185') {
    const s = String(rawPath == null ? '' : rawPath).trim();
    if (!s) return '';
    const safeSize = size === 'w342' ? 'w342' : 'w185';

    // Strict allowlist for internal MediaHub proxy or static asset paths.
    if (s.startsWith('/api/proxy/') || s.startsWith('/static/')) {
        if (s.includes('..') || /[\s\\#]/.test(s) || s.startsWith('//')) return '';
        const qIdx = s.indexOf('?');
        const rawPathPart = qIdx === -1 ? s : s.slice(0, qIdx);
        if (/(?:%2e|%2f)/i.test(rawPathPart) || rawPathPart.includes('..') || rawPathPart.includes('//')) {
            return '';
        }
        let parsed;
        try {
            parsed = new URL(s, 'https://hub.local');
        } catch (_) {
            return '';
        }
        if (parsed.origin !== 'https://hub.local' || parsed.hash) return '';
        const pathname = parsed.pathname;
        if (/(?:%2e|%2f)/i.test(pathname) || pathname.includes('..') || pathname.includes('//')) {
            return '';
        }
        const imgMatch = SAFE_DASH_PROXY_IMG_RE.exec(pathname);
        if (imgMatch) {
            if (!isSafeDashboardItemId(imgMatch[1])) return '';
            const base = `/api/proxy/image/${encodeURIComponent(imgMatch[1])}/primary`;
            if (qIdx === -1) return base;
            const keys = [...parsed.searchParams.keys()];
            if (keys.length === 1 && keys[0] === 'v') {
                const v = String(parsed.searchParams.get('v') || '').trim();
                if (isSafeDashboardItemId(v)) return `${base}?v=${encodeURIComponent(v)}`;
            }
            return '';
        }
        if (pathname === '/api/proxy/tmdb_poster') {
            const p = String(parsed.searchParams.get('path') || '').trim();
            if (SAFE_DASH_TMDB_FILE_RE.test(p)) {
                return `/api/proxy/tmdb_poster?path=${encodeURIComponent(p)}&size=${encodeURIComponent(safeSize)}`;
            }
            return '';
        }
        if (pathname === '/api/proxy/external_poster') {
            const extUrl = normalizeDashboardExternalPosterUrl(parsed.searchParams.get('url') || '');
            if (extUrl) {
                return `/api/proxy/external_poster?url=${encodeURIComponent(extUrl)}`;
            }
            return '';
        }
        if (pathname.startsWith('/static/')) {
            if (qIdx !== -1 || parsed.search) return '';
            if (SAFE_DASH_STATIC_ASSET_RE.test(pathname)) return pathname;
            return '';
        }
        return '';
    }

    // Raw FBZ / Emby item primary image path -> MediaHub image proxy.
    const fbzRel = SAFE_DASH_FBZ_IMG_RE.exec(s);
    if (fbzRel) {
        if (!isSafeDashboardItemId(fbzRel[1])) return '';
        return `/api/proxy/image/${encodeURIComponent(fbzRel[1])}/primary`;
    }

    // TMDB single-file relative path -> MediaHub TMDB poster proxy.
    if (SAFE_DASH_TMDB_FILE_RE.test(s)) {
        return `/api/proxy/tmdb_poster?path=${encodeURIComponent(s)}&size=${encodeURIComponent(safeSize)}`;
    }

    // Full TMDB image URL -> MediaHub TMDB poster proxy.
    const tmdbAbs = SAFE_DASH_TMDB_ABS_RE.exec(s);
    if (tmdbAbs) {
        return `/api/proxy/tmdb_poster?path=${encodeURIComponent(tmdbAbs[1])}&size=${encodeURIComponent(safeSize)}`;
    }

    // Allowlisted external hosts (Douban / Bangumi, upgrading http://lain.bgm.tv -> https://).
    const extUrl = normalizeDashboardExternalPosterUrl(s);
    if (extUrl) {
        return `/api/proxy/external_poster?url=${encodeURIComponent(extUrl)}`;
    }

    // Full FBZ / Emby URL pointing at /Items/<id>/Images/Primary -> strip credentials and proxy.
    if (s.startsWith('http://') || s.startsWith('https://')) {
        try {
            const parsed = new URL(s);
            const fbzAbs = SAFE_DASH_FBZ_IMG_RE.exec(parsed.pathname);
            if (fbzAbs && isSafeDashboardItemId(fbzAbs[1])) {
                return `/api/proxy/image/${encodeURIComponent(fbzAbs[1])}/primary`;
            }
        } catch (_) {}
    }

    return '';
}

function normalizeCalendarPosterSeriesId(item) {
    if (!item || typeof item !== 'object') return '';
    for (const candidate of [item.emby_series_id, item.series_id, item.emby_id, item.emby_item_id]) {
        if (isSafeDashboardItemId(candidate)) return String(candidate).trim();
    }
    return '';
}

function resolveCalendarPosterSources(item, options = {}) {
    const fallbackImg = (options && options.fallbackImg) || DASHBOARD_POSTER_FALLBACK;
    const size = (options && options.size) || 'w185';
    const obj = item && typeof item === 'object' ? item : { poster_path: item };

    const seriesId = normalizeCalendarPosterSeriesId(obj);
    const seriesProxyUrl = seriesId ? `/api/proxy/image/${encodeURIComponent(seriesId)}/primary` : '';
    const explicitUrl = resolveDashboardPosterUrl(obj.poster_url, size);
    const pathUrl = resolveDashboardPosterUrl(obj.poster_path, size);

    const status = String(obj.status || '').trim().toLowerCase();
    const isInLibrary = Boolean(obj.in_library) || status === 'ready' || status === 'in_library';

    const ordered = isInLibrary
        ? [seriesProxyUrl, explicitUrl, pathUrl]
        : [pathUrl, explicitUrl, seriesProxyUrl];

    const candidates = [];
    for (const url of ordered) {
        if (!url || url === fallbackImg || candidates.includes(url)) continue;
        candidates.push(url);
    }

    if (candidates.length > 0) {
        return { primary: candidates[0], fallback: candidates[1] || '', hasPoster: true };
    }
    return { primary: fallbackImg, fallback: '', hasPoster: false };
}

function handleDashboardCalendarPosterError(imgEl, fallbackImg = DASHBOARD_POSTER_FALLBACK) {
    if (!imgEl) return;
    const ds = imgEl.dataset || (imgEl.dataset = {});
    const fallback = typeof ds.fallbackPoster === 'string' ? ds.fallbackPoster.trim() : '';
    if (fallback && ds.fallbackTried !== '1') {
        ds.fallbackTried = '1';
        imgEl.src = fallback;
        return;
    }
    imgEl.onerror = null;
    imgEl.src = fallbackImg;
    if (imgEl.style) {
        imgEl.style.objectFit = 'contain';
        imgEl.style.padding = '8px';
    }
}

window.fetchJSON = fetchJSON;
window.clearApiCache = clearApiCache;
window.fetchAndRender = fetchAndRender;
window.escapeHtml = escapeHtml;
window.safeText = safeText;
window.fitGridContent = fitGridContent;
window.lazyLoadWidget = lazyLoadWidget;
window.getDashboardSignal = getDashboardSignal;
window.resolveDashboardPosterUrl = resolveDashboardPosterUrl;
window.resolveCalendarPosterSources = resolveCalendarPosterSources;
window.handleDashboardCalendarPosterError = handleDashboardCalendarPosterError;
