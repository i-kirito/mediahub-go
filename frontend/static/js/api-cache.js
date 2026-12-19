/**
 * API 响应缓存层 — localStorage + 按接口区分 TTL
 * 支持同步读取：页面加载瞬间即可渲染缓存数据
 */
const ApiCache = (() => {
    const DEFAULT_TTL = 60000;
    const PREFIX = 'ep_api_';
    const CACHE_RULES = [
        { test: path => path.startsWith('/api/manage/requests/posters'), ttl: 86400000 },
        { test: path => path === '/api/settings' || path === '/api/auth/settings', ttl: 300000 },
        { test: path => path === '/api/points/config', ttl: 300000 },
        { test: path => path === '/api/routes' || path === '/api/manage/libraries', ttl: 300000 },
        { test: path => path === '/api/manage/tags' || path === '/api/manage/template/default', ttl: 300000 },
        { test: path => path === '/api/users' || path.startsWith('/api/users/directory') || path.startsWith('/api/manage/users'), ttl: 30000 },
        { test: path => path.startsWith('/api/points/users'), ttl: 30000 },
        { test: path => path === '/api/db/health' || path === '/api/stats/live', ttl: 0 },
        { test: path => path.startsWith('/api/notifications') || path.startsWith('/api/operations'), ttl: 0 },
        { test: path => path.startsWith('/api/manage/requests') || path.startsWith('/api/manage/feedback'), ttl: 0 },
    ];

    function resolveTTL(url, options) {
        if (options && Number.isFinite(options.cacheTTL)) {
            return Math.max(0, options.cacheTTL);
        }
        let path = url;
        try { path = new URL(url, window.location.origin).pathname; } catch (e) {}
        const rule = CACHE_RULES.find(item => item.test(path));
        return rule ? rule.ttl : DEFAULT_TTL;
    }

    function readCache(key, ttl) {
        if (ttl <= 0) return null;
        try {
            const raw = localStorage.getItem(key);
            if (!raw) return null;
            const obj = JSON.parse(raw);
            const effectiveTTL = Number.isFinite(obj.ttl) ? Math.min(obj.ttl, ttl) : ttl;
            if (Date.now() - obj.ts < effectiveTTL) return obj.data;
            localStorage.removeItem(key);
        } catch (e) {}
        return null;
    }

    function writeCache(key, data, ttl) {
        if (ttl <= 0) return;
        const value = JSON.stringify({ ts: Date.now(), ttl: ttl, data: data });
        try {
            localStorage.setItem(key, value);
        } catch (e) {
            // localStorage 满了，清掉旧缓存再试
            try {
                for (let i = localStorage.length - 1; i >= 0; i--) {
                    const k = localStorage.key(i);
                    if (k && k.startsWith(PREFIX)) localStorage.removeItem(k);
                }
                localStorage.setItem(key, value);
            } catch (e2) {}
        }
    }

    // 同步读取缓存（页面渲染前即可调用）
    function getSync(url, options) {
        const ttl = resolveTTL(url, options || {});
        return readCache(PREFIX + url, ttl);
    }

    async function cachedFetch(url, options) {
        options = options || {};
        const fetchOptions = { ...options };
        delete fetchOptions.cacheTTL;
        delete fetchOptions.noCache;
        const method = (fetchOptions.method || 'GET').toUpperCase();
        const ttl = resolveTTL(url, options);
        const bypass = method !== 'GET' || options.noCache || ttl <= 0 ||
            ['no-cache', 'no-store', 'reload'].includes(fetchOptions.cache);
        if (bypass) return window.fetch(url, fetchOptions);

        const key = PREFIX + url;
        const cached = readCache(key, ttl);
        if (cached !== null) {
            return new Response(JSON.stringify(cached), {
                status: 200,
                headers: { 'Content-Type': 'application/json' }
            });
        }

        const res = await window.fetch(url, fetchOptions);
        if (res.ok) {
            try {
                const clone = res.clone();
                const json = await clone.json();
                writeCache(key, json, ttl);
            } catch (e) {}
        }
        return res;
    }

    function invalidate(urlPattern) {
        for (let i = localStorage.length - 1; i >= 0; i--) {
            const k = localStorage.key(i);
            if (k && k.startsWith(PREFIX) && (!urlPattern || k.indexOf(urlPattern) !== -1)) {
                localStorage.removeItem(k);
            }
        }
    }

    return { fetch: cachedFetch, invalidate, getSync };
})();
