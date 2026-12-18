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

window.fetchJSON = fetchJSON;
window.clearApiCache = clearApiCache;
window.fetchAndRender = fetchAndRender;
window.escapeHtml = escapeHtml;
window.safeText = safeText;
window.fitGridContent = fitGridContent;
window.lazyLoadWidget = lazyLoadWidget;
window.getDashboardSignal = getDashboardSignal;
