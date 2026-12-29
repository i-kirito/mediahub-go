/**
 * dashboard/details.js
 * 五张核心卡片的按需详情层。仅在用户打开时请求，不增加仪表盘首屏负载。
 */
(function () {
    'use strict';

    const CONFIG = {
        storage: {
            title: '媒体库储量', subtitle: '馆藏结构、媒体库与最近入库', kicker: 'Library overview',
            icon: 'fa-layer-group', accent: '#3b82f6', rgb: '59, 130, 246', periods: [],
            links: [['/content', 'fa-ranking-star', '内容排行']]
        },
        subscriptions: {
            title: '订阅概览', subtitle: '追更状态、库内缺集补齐、PT 站点与近期推送记录', kicker: 'Subscription overview',
            icon: 'fa-rss', accent: '#4f46e5', rgb: '79, 70, 229', periods: [],
            links: [['/subscriptions', 'fa-rss', '进入订阅中心'], ['/gaps', 'fa-puzzle-piece', '缺失管理']]
        },
        downloads: {
            title: '下载概览', subtitle: '实时传输速率、下载器状态与近期任务', kicker: 'Download overview',
            icon: 'fa-cloud-arrow-down', accent: '#0ea5e9', rgb: '14, 165, 233', periods: [],
            links: [['/subscriptions', 'fa-rss', '订阅与 PT'], ['/settings#downloader-clients', 'fa-sliders', '下载器配置']]
        },
        calendar: {
            title: '追剧日历', subtitle: '一周更新、入库状态与缺失剧集', kicker: 'Series calendar',
            icon: 'fa-calendar-days', accent: '#f43f5e', rgb: '244, 63, 94',
            periods: [['-1', '上周'], ['0', '本周'], ['1', '下周']], defaultPeriod: '0',
            links: [['/calendar', 'fa-calendar-week', '完整追剧日历'], ['/gaps', 'fa-puzzle-piece', '缺失管理']]
        },
        operations: {
            title: '核心运营指标', subtitle: '播放、活跃观众与观看趋势', kicker: 'Operation insights',
            icon: 'fa-chart-line', accent: '#8b5cf6', rgb: '139, 92, 246',
            periods: [['week', '近 7 天'], ['month', '近 30 天'], ['all', '全部']], defaultPeriod: 'week',
            links: [['/user_operations', 'fa-user-group', '用户运营'], ['/details', 'fa-magnifying-glass-chart', '数据洞察'], ['/content', 'fa-ranking-star', '内容排行']]
        },
        system: {
            title: '服务器状态', subtitle: '资源占用与本次查看期间的变化', kicker: 'Live monitor',
            icon: 'fa-microchip', accent: '#6366f1', rgb: '99, 102, 241', periods: [],
            links: [['/settings', 'fa-stethoscope', '系统诊断']]
        },
        added: {
            title: '本周入库汇总', subtitle: '每日增量与最近进入媒体库的内容', kicker: 'Weekly arrivals',
            icon: 'fa-box-open', accent: '#f97316', rgb: '249, 115, 22', periods: [],
            links: [['/gaps', 'fa-puzzle-piece', '缺失管理'], ['/content', 'fa-photo-film', '内容排行']]
        },
        nowplaying: {
            title: '正在热播', subtitle: '实时播放会话、设备和传输状态', kicker: 'Live sessions',
            icon: 'fa-satellite-dish', accent: '#ef4444', rgb: '239, 68, 68', periods: [],
            links: [['/history', 'fa-clock-rotate-left', '播放历史'], ['/clients', 'fa-desktop', '客户端管控']]
        }
    };

    const state = {
        kind: null, period: null, source: null, requestId: 0, timer: null,
        samples: [], previousFocus: null, bodyOverflow: ''
    };
    let chartUid = 0;
    const dismissedCalendarNotices = new Set();

    function calendarNoticeDismissed(key) {
        if (dismissedCalendarNotices.has(key)) return true;
        try {
            const saved = JSON.parse(sessionStorage.getItem('ep.calendar.notices.v1') || '[]');
            return Array.isArray(saved) && saved.includes(key);
        } catch (_) { return false; }
    }

    function dismissCalendarDetailNotice(button) {
        const notice = button.closest('[data-calendar-notice]');
        if (!notice) return;
        const key = notice.dataset.calendarNotice;
        dismissedCalendarNotices.add(key);
        if (dismissedCalendarNotices.size > 32) dismissedCalendarNotices.delete(dismissedCalendarNotices.values().next().value);
        try {
            const saved = JSON.parse(sessionStorage.getItem('ep.calendar.notices.v1') || '[]');
            const keys = Array.isArray(saved) ? saved.filter(value => typeof value === 'string') : [];
            sessionStorage.setItem('ep.calendar.notices.v1', JSON.stringify([...new Set([...keys, key])].slice(-32)));
        } catch (_) { /* Hiding a notice must still work without storage. */ }
        notice.remove();
    }

    const $ = id => document.getElementById(id);
    const safe = value => escapeHtml(String(value == null ? '' : value));
    const finite = value => Number.isFinite(Number(value)) ? Number(value) : 0;
    const number = value => new Intl.NumberFormat('zh-CN').format(Math.round(finite(value)));
    const hours = seconds => `${(finite(seconds) / 3600).toFixed(finite(seconds) >= 36000 ? 0 : 1)} h`;
    const percent = value => `${Math.max(0, Math.min(100, Math.round(finite(value))))}%`;
    const dateText = value => {
        if (!value) return '时间未知';
        const d = new Date(value);
        return Number.isNaN(d.getTime()) ? String(value).slice(0, 16).replace('T', ' ') : d.toLocaleString('zh-CN', {month:'2-digit', day:'2-digit', hour:'2-digit', minute:'2-digit'});
    };

    function kpi(icon, label, value, note) {
        return `<article class="detail-kpi"><i class="fa-solid ${icon}"></i><span class="detail-kpi-label">${safe(label)}</span><strong class="detail-kpi-value">${safe(value)}</strong>${note ? `<small class="detail-kpi-note">${safe(note)}</small>` : ''}</article>`;
    }

    function empty(icon, title, note) {
        return `<div class="detail-empty"><i class="fa-solid ${icon}"></i><strong>${safe(title)}</strong><span>${safe(note)}</span></div>`;
    }

    function lineChart(points, formatter) {
        const entries = (points || []).filter(item => Number.isFinite(Number(item.value)));
        if (!entries.length) return empty('fa-chart-line', '暂无趋势数据', '产生更多记录后将在这里形成趋势');
        if (entries.length === 1) entries.push({...entries[0], label: ''});
        const width = 720, height = 180, px = 25, py = 22;
        const values = entries.map(item => finite(item.value));
        const max = Math.max(...values, 1), min = Math.min(...values, 0);
        const range = Math.max(max - min, 1);
        const coords = entries.map((item, index) => ({
            x: px + index * ((width - px * 2) / Math.max(entries.length - 1, 1)),
            y: py + (max - finite(item.value)) / range * (height - py * 2), item
        }));
        const path = coords.map((p, i) => `${i ? 'L' : 'M'}${p.x.toFixed(1)},${p.y.toFixed(1)}`).join(' ');
        const area = `${path} L${coords[coords.length - 1].x},${height - py} L${coords[0].x},${height - py} Z`;
        const gradient = `detailAreaGradient-${++chartUid}`;
        const labels = coords.filter((_, i) => i === 0 || i === coords.length - 1 || (coords.length > 6 && i === Math.floor(coords.length / 2)))
            .map(p => `<text class="detail-chart-label" x="${p.x}" y="176" text-anchor="${p.x < width / 3 ? 'start' : p.x > width * 2 / 3 ? 'end' : 'middle'}">${safe(String(p.item.label || '').slice(5))}</text>`).join('');
        const dots = coords.map(p => `<circle class="detail-chart-dot" cx="${p.x}" cy="${p.y}" r="3"><title>${safe(p.item.label)} · ${safe(formatter ? formatter(p.item.value) : number(p.item.value))}</title></circle>`).join('');
        return `<svg class="detail-chart" viewBox="0 0 ${width} ${height}" preserveAspectRatio="none" role="img" aria-label="趋势图">
            <defs><linearGradient id="${gradient}" x1="0" y1="0" x2="0" y2="1"><stop offset="0" stop-color="var(--detail-accent)" stop-opacity=".28"/><stop offset="1" stop-color="var(--detail-accent)" stop-opacity=".015"/></linearGradient></defs>
            <line class="detail-chart-grid" x1="${px}" y1="45" x2="${width-px}" y2="45"/><line class="detail-chart-grid" x1="${px}" y1="95" x2="${width-px}" y2="95"/><line class="detail-chart-grid" x1="${px}" y1="145" x2="${width-px}" y2="145"/>
            <path d="${area}" fill="url(#${gradient})"/><path class="detail-chart-line" d="${path}"/>${dots}${labels}</svg>`;
    }

    function barChart(values, labels) {
        const data = Array.isArray(values) ? values.map(finite) : [];
        const max = Math.max(...data, 1);
        return `<div class="detail-bars">${data.map((value, index) => `<div class="detail-bar-col"><span class="detail-bar-value">${number(value)}</span><span class="detail-bar-track"><i class="detail-bar-fill" style="height:${Math.max(2, value / max * 100)}%"></i></span><span class="detail-bar-label">${safe(labels[index] || '')}</span></div>`).join('')}</div>`;
    }

    function listRow(icon, title, sub, value) {
        return `<div class="detail-list-row"><span class="detail-list-icon"><i class="fa-solid ${icon}"></i></span><span class="detail-list-main"><strong class="detail-list-title">${safe(title)}</strong><small class="detail-list-sub">${safe(sub)}</small></span>${value ? `<b class="detail-list-value">${safe(value)}</b>` : ''}</div>`;
    }

    function activeUserRow(item, index) {
        const userId = String(item.UserId || '');
        const name = item.UserName || '未知用户';
        const initial = String(name).trim().slice(0, 1).toUpperCase() || '?';
        const avatar = userId
            ? `<img src="/api/proxy/user_image/${encodeURIComponent(userId)}" alt="" loading="lazy" onerror="this.remove()">`
            : '';
        return `<div class="detail-list-row detail-user-row"><span class="detail-user-rank">${index + 1}</span><span class="detail-user-avatar"><b>${safe(initial)}</b>${avatar}</span><span class="detail-list-main"><strong class="detail-list-title">${safe(name)}</strong><small class="detail-list-sub">${number(item.Plays)} 次播放</small></span><b class="detail-list-value">${safe(hours(item.TotalTime))}</b></div>`;
    }

    function posterStrip(items) {
        if (!Array.isArray(items) || !items.length) return empty('fa-photo-film', '暂无最近入库', '有新内容进入媒体库后会显示在这里');
        return `<div class="detail-poster-strip">${items.slice(0, 12).map(item => {
            const id = item.SeriesId || item.Id || '';
            const name = item.Name || '未知内容';
            const src = `/api/proxy/smart_image?item_id=${encodeURIComponent(id)}&type=Primary&name=${encodeURIComponent(name)}`;
            return `<div class="detail-poster"><img src="${src}" alt="" loading="lazy" onerror="this.onerror=null;this.src='/static/img/logo-app-2.png';this.style.objectFit='contain';this.style.padding='12px'"><span>${safe(name)}</span></div>`;
        }).join('')}</div>`;
    }

    function libraryGrid(libraries) {
        if (!Array.isArray(libraries) || !libraries.length) return empty('fa-folder-open', '暂无媒体库', '请检查 Emby 连接和媒体库权限');
        return `<div class="detail-library-grid">${libraries.map(item => {
            const id = String(item.Id || '');
            const name = item.Name || '未命名媒体库';
            const tag = item.ImageTag || '';
            const version = tag ? `?v=${encodeURIComponent(tag)}` : '';
            const src = `/api/proxy/image/${encodeURIComponent(id)}/primary${version}`;
            const count = item.Count == null ? '读取失败' : `${number(item.Count)} ${item.CountUnit || '项'}`;
            return `<article class="detail-library-card"><button type="button" class="detail-library-main" data-detail-library-id="${safe(id)}" aria-label="进入 ${safe(name)}"><img src="${src}" alt="" loading="lazy" onerror="this.onerror=null;this.src='/static/img/logo-app-2.png';this.style.objectFit='contain';this.style.padding='18px'"><span class="detail-library-shade"></span><span class="detail-library-copy"><strong>${safe(name)}</strong><small>${safe(count)}</small></span></button><div class="detail-library-actions"><button type="button" data-detail-library-id="${safe(id)}" title="进入 Emby 媒体库"><i class="fa-solid fa-arrow-up-right-from-square"></i></button></div></article>`;
        }).join('')}</div>`;
    }

    async function get(url, force) {
        return fetchJSON(url, { noCache: Boolean(force), cacheTTL: 45000 });
    }

    async function loadStorage(force) {
        const [dashboardRes, librariesRes, latestRes] = await Promise.all([
            get('/api/stats/dashboard', force), get('/api/stats/library_details', force), get('/api/stats/latest?limit=12', force)
        ]);
        const data = dashboardRes.data || {}, lib = data.library || {};
        const libraries = Array.isArray(librariesRes.data) ? librariesRes.data : [];
        const latest = Array.isArray(latestRes.data) ? latestRes.data : [];
        const valid = ['movie','series','episode'].every(key => typeof lib[key] === 'number' && Number.isInteger(lib[key]) && lib[key] >= 0);
        const total = valid ? finite(lib.movie) + finite(lib.series) + finite(lib.episode) : null;
        const status = data.library_status?.state || 'ready';
        const notice = status === 'stale' ? '<div class="detail-notice is-warning">暂用上次统计，后台正在重试。</div>' : (status === 'unavailable' ? '<div class="detail-notice is-warning">统计暂不可用，请稍后刷新。</div>' : '');
        const value = input => valid ? number(input) : '—';
        return `${notice}<div class="detail-kpi-grid four">${kpi('fa-film','电影',value(lib.movie),'完整电影条目')}${kpi('fa-tv','剧集',value(lib.series),'系列作品')}${kpi('fa-layer-group','总集数',value(lib.episode),'剧集单集')}${kpi('fa-photo-film','馆藏合计',value(total),'全部媒体条目')}</div>
            <section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">媒体库分布</h3><span class="detail-section-note">封面与顶层资源数量 · 5 分钟缓存</span></div>${libraryGrid(libraries)}</section>
            <section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">最近入库</h3><span class="detail-section-note">最近 ${latest.length} 项</span></div>${posterStrip(latest)}</section>`;
    }

    function formatBytesText(bytes) {
        const n = finite(bytes);
        if (n <= 0) return '0 B';
        const units = ['B', 'KB', 'MB', 'GB', 'TB'];
        let val = n;
        let idx = 0;
        while (val >= 1024 && idx < units.length - 1) {
            val /= 1024;
            idx++;
        }
        return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`;
    }

    function formatSpeedText(bytesPerSec) {
        return `${formatBytesText(bytesPerSec)}/s`;
    }

    function ptPushStatusMeta(status, dryRun) {
        const s = String(status || '').toLowerCase();
        if (s === 'pushed' && !dryRun) return ['已推种', 'is-emerald'];
        if (s === 'would_push' || dryRun) return ['模拟命中', 'is-indigo'];
        if (s === 'failed') return ['推种失败', 'is-rose'];
        if (s === 'skipped_in_library') return ['库中已有', 'is-neutral'];
        if (s === 'skipped_duplicate') return ['已去重', 'is-neutral'];
        return [status || '记录', 'is-neutral'];
    }

    function downloadStateMeta(stateName) {
        const s = String(stateName || '').toLowerCase();
        if (s === 'downloading') return ['下载中', 'is-sky'];
        if (s === 'seeding') return ['做种中', 'is-emerald'];
        if (s === 'paused') return ['已暂停', 'is-amber'];
        if (s === 'completed') return ['已完成', 'is-indigo'];
        if (s === 'stalled') return ['等待连接', 'is-amber'];
        if (s === 'queued') return ['队列中', 'is-neutral'];
        if (s === 'error') return ['异常', 'is-rose'];
        return [stateName || '未知', 'is-neutral'];
    }

    const SAFE_DETAIL_EMBY_ID_RE = /^[A-Za-z0-9_.-]{1,128}$/;
    const SAFE_DETAIL_TMDB_FILE_RE = /^\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$/i;
    const SAFE_DETAIL_TMDB_ABS_RE = /^https?:\/\/image\.tmdb\.org(?::443)?\/t\/p\/[A-Za-z0-9_]{1,24}(\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp))$/i;
    const SAFE_DETAIL_FBZ_IMG_RE = /^\/Items\/([A-Za-z0-9_.-]{1,128})\/Images\/Primary(?:[/?].*)?$/i;
    const SAFE_DETAIL_PROXY_IMG_RE = /^\/api\/proxy\/image\/([A-Za-z0-9_.-]{1,128})\/primary$/i;
    const SAFE_DETAIL_STATIC_ASSET_RE = /^\/static\/[A-Za-z0-9_./-]+\.(?:png|jpg|jpeg|webp|svg|ico)$/i;
    const SAFE_DETAIL_DOUBAN_HOST_RE = /^img[1-9]\.doubanio\.com$/;
    const SAFE_DETAIL_DOUBAN_PATH_RE = /^\/view\/photo\/[A-Za-z0-9_-]{1,40}\/public\/p[0-9]{4,16}\.(?:jpg|jpeg|png|webp)$/i;
    const SAFE_DETAIL_BGM_PATH_RE = /^\/pic\/cover\/[lcmsg]\/[0-9a-f]{2}\/[0-9a-f]{2}\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$/i;

    function isSafeDetailItemId(value) {
        if (value === null || value === undefined || typeof value === 'boolean') return false;
        const id = String(value).trim();
        if (!id || id === '0' || id === '.' || id === '..' || id.includes('..')) return false;
        return SAFE_DETAIL_EMBY_ID_RE.test(id);
    }

    function normalizeDetailExternalPosterUrl(rawUrl) {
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
            if (authority === 'lain.bgm.tv' && SAFE_DETAIL_BGM_PATH_RE.test(pathname)) {
                return `https://${authority}${pathname}`;
            }
            return '';
        }
        if (authority.endsWith(':443')) authority = authority.slice(0, -4);
        if (!authority || authority.includes(':')) return '';
        if (SAFE_DETAIL_DOUBAN_HOST_RE.test(authority) && SAFE_DETAIL_DOUBAN_PATH_RE.test(pathname)) {
            return `https://${authority}${pathname}`;
        }
        if (authority === 'lain.bgm.tv' && SAFE_DETAIL_BGM_PATH_RE.test(pathname)) {
            return `https://${authority}${pathname}`;
        }
        return '';
    }

    function resolveDetailPosterUrl(rawPath, size = 'w185') {
        if (typeof window.resolveDashboardPosterUrl === 'function') {
            return window.resolveDashboardPosterUrl(rawPath, size);
        }
        const s = typeof rawPath === 'string' ? rawPath.trim() : '';
        if (!s) return '';
        const safeSize = size === 'w342' ? 'w342' : 'w185';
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
            const imgMatch = SAFE_DETAIL_PROXY_IMG_RE.exec(pathname);
            if (imgMatch) {
                if (!isSafeDetailItemId(imgMatch[1])) return '';
                const base = `/api/proxy/image/${encodeURIComponent(imgMatch[1])}/primary`;
                if (qIdx === -1) return base;
                const keys = [...parsed.searchParams.keys()];
                if (keys.length === 1 && keys[0] === 'v') {
                    const v = String(parsed.searchParams.get('v') || '').trim();
                    if (isSafeDetailItemId(v)) return `${base}?v=${encodeURIComponent(v)}`;
                }
                return '';
            }
            if (pathname === '/api/proxy/tmdb_poster') {
                const p = String(parsed.searchParams.get('path') || '').trim();
                if (SAFE_DETAIL_TMDB_FILE_RE.test(p)) {
                    return `/api/proxy/tmdb_poster?path=${encodeURIComponent(p)}&size=${encodeURIComponent(safeSize)}`;
                }
                return '';
            }
            if (pathname === '/api/proxy/external_poster') {
                const extUrl = normalizeDetailExternalPosterUrl(parsed.searchParams.get('url') || '');
                if (extUrl) {
                    return `/api/proxy/external_poster?url=${encodeURIComponent(extUrl)}`;
                }
                return '';
            }
            if (pathname.startsWith('/static/')) {
                if (qIdx !== -1 || parsed.search) return '';
                if (SAFE_DETAIL_STATIC_ASSET_RE.test(pathname)) return pathname;
                return '';
            }
            return '';
        }
        const fbzMatch = SAFE_DETAIL_FBZ_IMG_RE.exec(s);
        if (fbzMatch) {
            if (!isSafeDetailItemId(fbzMatch[1])) return '';
            return `/api/proxy/image/${encodeURIComponent(fbzMatch[1])}/primary`;
        }
        if (SAFE_DETAIL_TMDB_FILE_RE.test(s)) {
            return `/api/proxy/tmdb_poster?path=${encodeURIComponent(s)}&size=${encodeURIComponent(safeSize)}`;
        }
        const tmdbAbs = SAFE_DETAIL_TMDB_ABS_RE.exec(s);
        if (tmdbAbs) {
            return `/api/proxy/tmdb_poster?path=${encodeURIComponent(tmdbAbs[1])}&size=${encodeURIComponent(safeSize)}`;
        }
        const extUrl = normalizeDetailExternalPosterUrl(s);
        if (extUrl) {
            return `/api/proxy/external_poster?url=${encodeURIComponent(extUrl)}`;
        }
        if (s.startsWith('http://') || s.startsWith('https://')) {
            try {
                const parsed = new URL(s);
                const fbzAbs = SAFE_DETAIL_FBZ_IMG_RE.exec(parsed.pathname);
                if (fbzAbs && isSafeDetailItemId(fbzAbs[1])) {
                    return `/api/proxy/image/${encodeURIComponent(fbzAbs[1])}/primary`;
                }
            } catch (_) {}
        }
        return '';
    }

    function resolveDetailCalendarPoster(item) {
        if (typeof window.resolveCalendarPosterSources === 'function') {
            return window.resolveCalendarPosterSources(item, { size: 'w185', fallbackImg: '/static/img/logo-app-2.png' });
        }
        const obj = item && typeof item === 'object' ? item : {};
        let sid = '';
        for (const c of [obj.emby_series_id, obj.series_id, obj.emby_id, obj.emby_item_id]) {
            if (isSafeDetailItemId(c)) { sid = String(c).trim(); break; }
        }
        const seriesUrl = sid ? `/api/proxy/image/${encodeURIComponent(sid)}/primary` : '';
        const explicitUrl = resolveDetailPosterUrl(obj.poster_url, 'w185');
        const pathUrl = resolveDetailPosterUrl(obj.poster_path, 'w185');
        const st = String(obj.status || '').trim().toLowerCase();
        const inLib = Boolean(obj.in_library) || st === 'ready' || st === 'in_library';
        const ordered = inLib ? [seriesUrl, explicitUrl, pathUrl] : [pathUrl, explicitUrl, seriesUrl];
        const list = [];
        for (const u of ordered) {
            if (u && u !== '/static/img/logo-app-2.png' && !list.includes(u)) list.push(u);
        }
        return list.length
            ? { primary: list[0], fallback: list[1] || '', hasPoster: true }
            : { primary: '/static/img/logo-app-2.png', fallback: '', hasPoster: false };
    }

    async function loadSubscriptions(force) {
        const response = await fetchJSON('/api/dashboard/subscriptions', { noCache: true });
        const data = (response && response.data) || {};
        const subs = Array.isArray(data.subscriptions) ? data.subscriptions : [];
        const pushes = Array.isArray(data.pt_pushes) ? data.pt_pushes : [];
        const active = finite(data.active);
        const total = finite(data.total);
        const movies = finite(data.movies);
        const tv = finite(data.tv);
        const paused = finite(data.paused);
        const completed = finite(data.completed);
        const sitesEnabled = finite(data.pt_sites_enabled);
        const sitesTotal = finite(data.pt_sites_total);
        const rssState = data.pt_rss_enabled ? '运行中' : '未开启';
        const rssMode = '实推模式';
        const gapSeries = finite(data.gap_series_count);
        const gapEpisodes = finite(data.gap_missing_episodes);
        const gapAutoText = data.gap_autofill_enabled ? '自动补集已开启' : '自动补集未开启';

        const subSourceLabel = (src) => {
            if (src === 'popular') return '热门自动';
            if (src === 'mp_import') return 'MP 导入';
            if (src === 'request') return '求片转入';
            if (src === 'gap_autofill') return '缺集升格';
            return '手动添加';
        };

        const subsHtml = subs.length
            ? `<div class="detail-list">${subs.map(item => {
                const isTV = String(item.media_type || '').toLowerCase() === 'tv';
                const tag = isTV
                    ? (finite(item.season) > 0 ? `剧集 · S${String(finite(item.season)).padStart(2, '0')}` : '剧集')
                    : (finite(item.year) > 0 ? `电影 · ${finite(item.year)}` : '电影');
                const totalEps = finite(item.total_episodes);
                const dlEps = Math.max(0, finite(item.downloaded_episodes));
                const metaParts = [tag, subSourceLabel(item.source)];
                if (totalEps > 0) metaParts.push(`已更 ${dlEps}/${totalEps}`);
                const rawPoster = (typeof item.poster_url === 'string' && item.poster_url.trim())
                    ? item.poster_url.trim()
                    : (typeof item.poster_path === 'string' ? item.poster_path.trim() : '');
                const posterSrc = resolveDetailPosterUrl(rawPoster, 'w185');
                const posterImg = posterSrc
                    ? `<img src="${safe(posterSrc)}" alt="" loading="lazy" decoding="async" onerror="this.onerror=null;this.remove()">`
                    : '';
                return `<div class="detail-list-row"><span class="detail-sub-poster ${isTV ? 'is-tv' : 'is-movie'}"><i class="fa-solid ${isTV ? 'fa-tv' : 'fa-film'}" aria-hidden="true"></i>${posterImg}</span><span class="detail-list-main"><strong class="detail-list-title">${safe(item.title || '未命名订阅')}</strong><small class="detail-list-sub">${safe(metaParts.join(' · '))}</small></span><span class="detail-pill is-indigo">追更中</span></div>`;
            }).join('')}</div>`
            : empty('fa-rss', '暂无活跃订阅', '前往订阅中心添加电影或剧集后会自动展示');

        const pushesHtml = pushes.length
            ? `<div class="detail-list">${pushes.map(hit => {
                const [badgeText, badgeCls] = ptPushStatusMeta(hit.status, Boolean(hit.dry_run));
                const meta = `${hit.site_name || 'PT 站点'} · ${dateText(hit.created_at)}`;
                return `<div class="detail-list-row"><span class="detail-list-icon"><i class="fa-solid fa-paper-plane"></i></span><span class="detail-list-main"><strong class="detail-list-title">${safe(hit.title || '未命名种子')}</strong><small class="detail-list-sub">${safe(meta)}</small></span><span class="detail-pill ${badgeCls}">${safe(badgeText)}</span></div>`;
            }).join('')}</div>`
            : empty('fa-bolt', '暂无 PT 推送记录', 'PT RSS 或搜索命中后会在这里记录');

        const gapRowHtml = `<div class="detail-list-row"><span class="detail-list-icon"><i class="fa-solid fa-puzzle-piece"></i></span><span class="detail-list-main"><strong class="detail-list-title">库内缺集：${number(gapSeries)} 部剧 / ${number(gapEpisodes)} 集待补</strong><small class="detail-list-sub">${safe(gapAutoText)} · 前往缺失管理查看详情与自动补集</small></span><a href="/gaps" class="detail-pill ${gapSeries > 0 ? 'is-amber' : 'is-emerald'}">${gapSeries > 0 ? '查看缺集' : '无缺集'}</a></div>`;

        return `<div class="detail-kpi-grid four">${kpi('fa-satellite-dish', '追更中', number(active), `共 ${number(total)} 条订阅`)}${kpi('fa-film', '电影 / 剧集', `${number(movies)} / ${number(tv)}`, `暂停 ${number(paused)} · 完成 ${number(completed)}`)}${kpi('fa-server', '活跃 PT 站', `${number(sitesEnabled)} / ${number(sitesTotal)}`, '已启用站点数量')}${kpi('fa-rss', 'PT RSS 引擎', rssState, rssMode)}</div>
            <section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">库内缺集补齐</h3><span class="detail-section-note">${safe(gapAutoText)}</span></div><div class="detail-list">${gapRowHtml}</div></section>
            <div class="detail-section-grid equal"><section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">近期活跃订阅</h3><span class="detail-section-note">最新 ${subs.length} 项</span></div>${subsHtml}</section>
            <section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">近期 PT 推送命中</h3><span class="detail-section-note">最新 ${pushes.length} 条</span></div>${pushesHtml}</section></div>`;
    }

    async function loadDownloads(force) {
        const url = force ? '/api/dashboard/downloads?refresh=1' : '/api/dashboard/downloads';
        const response = await fetchJSON(url, { noCache: true });
        const data = (response && response.data) || {};
        const clients = Array.isArray(data.clients) ? data.clients : [];
        const tasks = Array.isArray(data.tasks) ? data.tasks : [];
        const pushes = Array.isArray(data.pt_pushes) ? data.pt_pushes : [];
        const t115 = data.transfers_115 || { total: 0, recent_24h: 0, items: [] };
        const t115Items = Array.isArray(t115.items) ? t115.items : [];

        const clientsHtml = clients.length
            ? `<div class="detail-dl-clients">${clients.map(c => {
                const statusLabel = !c.enabled ? '已禁用' : (c.online ? '在线' : '离线');
                const statusCls = !c.enabled ? 'is-neutral' : (c.online ? 'is-emerald' : 'is-rose');
                const typeLabel = String(c.type || '').toLowerCase() === 'transmission' ? 'Transmission' : 'qBittorrent';
                return `<article class="detail-dl-client"><div class="detail-dl-client-head"><div class="min-w-0"><strong>${safe(c.name || typeLabel)}</strong><small>${safe(typeLabel)} · ${number(c.task_count)} 任务</small></div><span class="detail-pill ${statusCls}">${safe(statusLabel)}</span></div><div class="detail-dl-client-speeds font-mono"><span class="is-down"><i class="fa-solid fa-arrow-down"></i> ${safe(formatSpeedText(c.dl_speed))}</span><span class="is-up"><i class="fa-solid fa-arrow-up"></i> ${safe(formatSpeedText(c.up_speed))}</span></div>${c.error ? `<p class="detail-dl-client-err">${safe(c.error)}</p>` : ''}</article>`;
            }).join('')}</div>`
            : empty('fa-plug', '暂未配置下载器', '前往系统设置「下载器配置」添加 qBittorrent 或 Transmission 后即可查看实时速率');

        const tasksHtml = tasks.length
            ? `<div class="detail-list">${tasks.map(t => {
                const [stateLabel, stateCls] = downloadStateMeta(t.state);
                const parsed = typeof window.parseTorrentDisplay === 'function'
                    ? window.parseTorrentDisplay(t.name)
                    : { title: t.name || '未命名任务', badges: [], raw: t.name || '' };
                const pct = Math.max(0, Math.min(100, Math.round(finite(t.progress) * 10) / 10));
                const speedParts = [];
                if (finite(t.dl_speed) > 0) speedParts.push(`↓ ${formatSpeedText(t.dl_speed)}`);
                if (finite(t.up_speed) > 0) speedParts.push(`↑ ${formatSpeedText(t.up_speed)}`);
                const subParts = [t.client_name || '下载器', formatBytesText(t.size)];
                if (t.category) subParts.push(t.category);
                if (speedParts.length) subParts.push(speedParts.join(' · '));
                const badgeTags = (parsed.badges || []).map(b => `<span class="detail-dl-spec-tag">${safe(b)}</span>`).join('');
                const rawSub = parsed.raw && parsed.raw !== parsed.title
                    ? `<div class="detail-dl-raw" title="${safe(parsed.raw)}">${safe(parsed.raw)}</div>`
                    : '';
                return `<article class="detail-dl-task" title="${safe(parsed.raw || parsed.title)}"><div class="detail-dl-task-top"><div class="detail-dl-title-line"><strong class="detail-list-title">${safe(parsed.title)}</strong>${badgeTags}</div><span class="detail-pill ${stateCls}">${safe(stateLabel)}</span></div>${rawSub}<div class="detail-dl-task-meta"><span>${safe(subParts.join(' · '))}</span><b class="font-mono">${safe(pct.toFixed(pct >= 100 ? 0 : 1))}%</b></div><div class="detail-dl-progress"><i class="${stateCls}" style="width:${pct}%"></i></div></article>`;
            }).join('')}</div>`
            : empty('fa-cloud-arrow-down', '当前暂无活动下载任务', clients.length ? '下载器当前空闲，有新任务后会实时显示' : '配置下载器或启用 PT 推种后将在这里汇总');

        const pushesHtml = pushes.length
            ? `<div class="detail-list">${pushes.map(hit => {
                const [badgeText, badgeCls] = ptPushStatusMeta(hit.status, Boolean(hit.dry_run));
                const sub = `${hit.site_name || 'PT 站点'}${finite(hit.size_bytes) > 0 ? ' · ' + formatBytesText(hit.size_bytes) : ''} · ${dateText(hit.created_at)}`;
                return `<div class="detail-list-row"><span class="detail-list-icon"><i class="fa-solid fa-paper-plane"></i></span><span class="detail-list-main"><strong class="detail-list-title">${safe(hit.title || '未命名种子')}</strong><small class="detail-list-sub">${safe(sub)}</small></span><span class="detail-pill ${badgeCls}">${safe(badgeText)}</span></div>`;
            }).join('')}</div>`
            : empty('fa-paper-plane', '暂无近期 PT 推种记录', '执行 PT 自动或手动推种后会显示历史记录');

        const transfer115Section = t115Items.length
            ? `<section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">近期 115 转存记录</h3><span class="detail-section-note">近 24h ${number(t115.recent_24h)} · 共 ${number(t115.total)} 条</span></div><div class="detail-list">${t115Items.map(item => {
                const st = String(item.status || 'pending');
                const cls = st === 'completed' || st === 'success' ? 'is-emerald' : (st === 'failed' ? 'is-rose' : 'is-sky');
                const sub = `${item.processed_items || 0}/${item.total_items || 0} 项${item.dry_run ? ' · Dry-Run' : ''} · ${dateText(item.created_at)}`;
                return `<div class="detail-list-row"><span class="detail-list-icon"><i class="fa-solid fa-cloud-arrow-up"></i></span><span class="detail-list-main"><strong class="detail-list-title">${safe(item.title || '115 转存任务')}</strong><small class="detail-list-sub">${safe(sub)}</small></span><span class="detail-pill ${cls}">${safe(st)}</span></div>`;
            }).join('')}</div></section>`
            : '';

        return `<div class="detail-kpi-grid four">${kpi('fa-arrow-down', '实时下载', formatSpeedText(data.dl_speed), `下载中 ${number(data.downloading)} 项`)}${kpi('fa-arrow-up', '实时上传', formatSpeedText(data.up_speed), `做种中 ${number(data.seeding)} 项`)}${kpi('fa-list-check', '任务总数', number(data.total), `暂停 ${number(data.paused)} · 已完成 ${number(data.completed)}`)}${kpi('fa-server', '在线下载器', `${number(data.online_clients)} / ${number(data.configured_clients)}`, `近期推种 ${number(pushes.length)} 条`)}</div>
            <section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">下载器连接状态</h3><span class="detail-section-note">只读探测 · 5 秒缓存</span></div>${clientsHtml}</section>
            <div class="detail-section-grid equal"><section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">活跃与近期任务</h3><span class="detail-section-note">Top ${tasks.length}</span></div>${tasksHtml}</section>
            <section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">近期 PT 推种历史</h3><span class="detail-section-note">最新 ${pushes.length} 条</span></div>${pushesHtml}</section></div>${transfer115Section}`;
    }

    async function loadOperations(period, force) {
        const [posterRes, usersRes] = await Promise.all([
            get(`/api/stats/poster_data?period=${encodeURIComponent(period)}`, force),
            get(`/api/stats/top_users_list?period=${encodeURIComponent(period)}`, force)
        ]);
        const data = posterRes.data || {}, users = Array.isArray(usersRes.data) ? usersRes.data : [];
        const daily = (data.daily_stats || []).sort((a,b) => String(a.date).localeCompare(String(b.date))).map(item => ({label:item.date, value:finite(item.duration)/3600}));
        const top = Array.isArray(data.top_list) ? data.top_list : [];
        return `<div class="detail-kpi-grid four">${kpi('fa-play','播放次数',number(data.plays),'当前所选周期')}${kpi('fa-clock','观看时长',`${number(data.hours)} h`,'累计有效播放')}${kpi('fa-users','上榜用户',number(users.length), '观看时长前列')}${kpi('fa-fire','连续活跃',`${number(data.streak_days)} 天`,'全站活跃节奏')}</div>
            <div class="detail-section-grid"><section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">每日观看趋势</h3><span class="detail-section-note">单位：小时</span></div>${lineChart(daily, value => `${finite(value).toFixed(1)} h`)}</section>
            <section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">活跃用户</h3><span class="detail-section-note">按观看时长</span></div><div class="detail-list">${users.length ? users.map(activeUserRow).join('') : empty('fa-users','暂无活跃用户','当前周期没有播放记录')}</div></section></div>
            <section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">热门内容</h3><span class="detail-section-note">当前周期 Top ${top.length}</span></div><div class="detail-list">${top.length ? top.slice(0, 6).map((item, index) => listRow('fa-clapperboard', `${index + 1}. ${item.ItemName || '未知内容'}`, `${number(item.Count)} 次播放`, hours(item.Duration))).join('') : empty('fa-clapperboard','暂无排行数据','当前周期还没有足够记录')}</div></section>`;
    }

    function calendarStatus(status) {
        return {
            ready: ['已入库', 'is-ready'], missing: ['缺失', 'is-missing'],
            today: ['今日更新', 'is-today'], upcoming: ['待播', 'is-upcoming']
        }[status] || ['待确认', 'is-upcoming'];
    }

    function calendarEpisode(item) {
        const episode = typeof item.episode === 'string'
            ? item.episode.split('-').map(value => `E${String(value).padStart(2, '0')}`).join('–')
            : `E${String(item.episode || 0).padStart(2, '0')}`;
        return `S${String(item.season || 0).padStart(2, '0')}${episode}`;
    }

    async function loadCalendar(period, force) {
        const offset = Number.parseInt(period || '0', 10) || 0;
        const response = await fetchJSON(`/api/calendar/weekly?offset=${offset}&refresh=${force ? 'true' : 'false'}`, {noCache: true});
        if (response.error || response.status === 'error') return {html: empty('fa-calendar-xmark', '追剧日历暂不可用', response.error || response.message || '请求失败'), updating: false};
        const days = Array.isArray(response.days) ? response.days : [];
        const items = days.flatMap(day => Array.isArray(day.items) ? day.items : []);
        const counts = items.reduce((result, item) => {
            const key = ['ready', 'missing', 'today', 'upcoming'].includes(item.status) ? item.status : 'upcoming';
            result[key] += 1;
            return result;
        }, {ready: 0, missing: 0, today: 0, upcoming: 0});
        const dayCards = days.map(day => {
            const date = day.date ? new Date(`${day.date}T00:00:00`) : null;
            const dateLabel = date && !Number.isNaN(date.getTime()) ? `${date.getMonth() + 1}/${date.getDate()}` : day.date || '—';
            const episodes = Array.isArray(day.items) ? day.items : [];
            const content = episodes.length ? episodes.map(item => {
                const status = calendarStatus(item.status);
                const posterInfo = resolveDetailCalendarPoster(item);
                const fallbackAttr = posterInfo.fallback ? ` data-fallback-poster="${safe(posterInfo.fallback)}"` : '';
                const placeholderStyle = posterInfo.hasPoster ? '' : ' style="object-fit:contain;padding:8px"';
                const note = item.ep_name || item.overview || item.series_overview || '暂无单集简介';
                return `<article class="detail-calendar-item"><img src="${safe(posterInfo.primary)}"${fallbackAttr}${placeholderStyle} alt="" loading="lazy" onerror="window.handleDashboardCalendarPosterError ? window.handleDashboardCalendarPosterError(this) : (this.onerror=null,this.src='/static/img/logo-app-2.png',this.style.objectFit='contain',this.style.padding='8px')"><div class="detail-calendar-copy"><div><strong>${safe(item.series_name || '未知剧集')}</strong><span class="detail-calendar-status ${status[1]}">${status[0]}</span></div><b>${safe(calendarEpisode(item))}</b><p>${safe(note)}</p></div></article>`;
            }).join('') : `<div class="detail-calendar-rest"><i class="fa-solid fa-mug-hot"></i><span>${response.updating ? '排期正在后台查询' : response.warning ? '排期未能完整查询' : '暂无已公布排期'}</span></div>`;
            return `<section class="detail-calendar-day${day.is_today ? ' is-today' : ''}"><header><div><span>${safe(day.weekday_cn || '')}</span><strong>${safe(dateLabel)}</strong></div><small>${episodes.length ? `${episodes.length} 部更新` : '休息日'}</small></header><div class="detail-calendar-items">${content}</div></section>`;
        }).join('');
        const progress = response.refresh_total ? ` · ${response.refresh_completed || 0}/${response.refresh_total}` : '';
        const notice = response.progress_message || (response.updating ? `${response.refresh_phase || '后台正在查询'}${progress}。暂时保留可用旧排期，可以离开页面。` : response.warning || (!items.length ? response.empty_reason : ''));
        const noticeKey = `${response.notice_id || response.date_range || period}:${response.updating ? 'progress' : response.warning || response.empty_reason || 'info'}`;
        return {updating: Boolean(response.updating), html: `<div class="detail-calendar-hero"><div><span>追剧周视图</span><strong>${safe(response.date_range || '本周')}</strong><small>自动核对 TMDB 播出计划与 Emby 实际入库状态</small></div><i class="fa-solid fa-calendar-check"></i></div>
            <div class="detail-kpi-grid four detail-calendar-kpis">${kpi('fa-layer-group','本周更新',number(items.length),'合并同剧连续集')}${kpi('fa-circle-check','已入库',number(counts.ready),'已有本地文件')}${kpi('fa-triangle-exclamation','待补齐',number(counts.missing),'已播但尚未入库')}${kpi('fa-clock','待播出',number(counts.today + counts.upcoming),'今日及未来剧集')}</div>
            ${notice && !calendarNoticeDismissed(noticeKey) ? `<div class="detail-calendar-rest" role="status" data-calendar-notice="${safe(noticeKey)}" style="display:flex;align-items:flex-start;gap:12px;text-align:left"><span style="flex:1">${safe(notice)}</span><button type="button" data-calendar-dismiss aria-label="关闭排期提示" title="仅关闭提示，不停止任务" class="w-7 h-7 shrink-0 rounded-lg hover:bg-gray-200/50 dark:hover:bg-white/10"><i class="fa-solid fa-xmark" aria-hidden="true"></i></button></div>` : ''}
            <div class="detail-calendar-week">${dayCards || empty('fa-calendar-days','暂无已公布排期',response.empty_reason || '当前媒体库没有匹配到剧集')}</div>`};
    }

    function pushSystemSample(data) {
        state.samples.push({label: new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit',second:'2-digit'}), cpu:finite(data.cpu), memory:finite(data.memory), disk:finite(data.disk)});
        if (state.samples.length > 24) state.samples.shift();
    }

    async function loadSystem(force) {
        const response = await get('/api/system/monitor', true);
        const data = response.data || {};
        pushSystemSample(data);
        const samples = state.samples.map(item => ({label:item.label, value:item.cpu}));
        const gauge = (label, value, icon) => `<div class="detail-gauge"><div class="detail-gauge-ring" style="--value:${Math.min(100, Math.max(0, finite(value)))}"><strong class="detail-gauge-value">${percent(value)}</strong></div><span class="detail-gauge-label"><i class="fa-solid ${icon} mr-1"></i>${safe(label)}</span></div>`;
        return `<div class="detail-gauges">${gauge('CPU 使用率',data.cpu,'fa-microchip')}${gauge('内存占用',data.memory,'fa-memory')}${gauge('系统盘空间',data.disk,'fa-hard-drive')}</div>
            <div class="detail-section-grid equal"><section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">CPU 实时变化</h3><span class="detail-section-note">详情开启期间 · 5秒采样</span></div>${lineChart(samples, percent)}</section>
            <section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">状态判断</h3><span class="detail-section-note">最近采样</span></div><div class="detail-list">${[['CPU',data.cpu,'fa-microchip'],['内存',data.memory,'fa-memory'],['系统盘',data.disk,'fa-hard-drive']].map(item => listRow(item[2],`${item[0]} ${finite(item[1]) >= 85 ? '需要关注' : '运行平稳'}`,finite(item[1]) >= 85 ? '已超过 85% 建议检查资源占用' : '当前未触发高负载阈值',percent(item[1]))).join('')}</div></section></div>`;
    }

    async function loadAdded(force) {
        const [statsRes, latestRes] = await Promise.all([get('/api/stats/recent_added', force), get('/api/stats/latest?limit=12', force)]);
        const data = statsRes.data || {}, latest = Array.isArray(latestRes.data) ? latestRes.data : [];
        const integer = value => typeof value === 'number' && Number.isInteger(value) && value >= 0;
        const valid = integer(data.total_this_week) && Array.isArray(data.trend) && data.trend.length === 7 && data.trend.every(integer) && data.trend.reduce((sum,value) => sum + Number(value), 0) === Number(data.total_this_week);
        const trend = valid ? data.trend.map(Number) : [];
        const status = data.state || 'ready';
        const notice = status === 'stale' ? '<div class="detail-notice is-warning">暂用上次统计，后台正在重试。</div>' : (status === 'unavailable' ? '<div class="detail-notice is-warning">统计暂不可用，请稍后刷新。</div>' : '');
        const busiest = Math.max(...trend, 0), busiestIndex = trend.indexOf(busiest);
        const labels = ['周一','周二','周三','周四','周五','周六','周日'];
        return `${notice}<div class="detail-kpi-grid">${kpi('fa-box-open','本周入库',valid ? number(data.total_this_week) : '—','电影、剧集与单集')}${kpi('fa-calendar-day','单日最高',valid ? number(busiest) : '—',valid ? (busiest ? labels[busiestIndex] : '本周暂无新增') : '等待统计恢复')}${kpi('fa-photo-film','最近内容',number(latest.length),'可查看的最近条目')}</div>
            <div class="detail-section-grid"><section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">每日入库趋势</h3><span class="detail-section-note">本周一至周日</span></div>${valid ? barChart(trend, ['一','二','三','四','五','六','日']) : empty('fa-chart-column','统计暂不可用','恢复后显示本周趋势')}</section>
            <section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">入库节奏</h3><span class="detail-section-note">自动分析</span></div><div class="detail-list">${listRow('fa-bolt', busiest ? `${labels[busiestIndex]}最活跃` : '等待新内容', busiest ? `当天新增 ${busiest} 项内容` : '本周尚未检测到入库', busiest ? `${busiest} 项` : '—')}${listRow('fa-chart-simple','周进度',`当前已记录 ${trend.filter(v=>v>0).length} 个入库日`,'本周')}</div></section></div>
            <section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">最近入库内容</h3><span class="detail-section-note">最近进入媒体库的内容</span></div>${posterStrip(latest)}</section>`;
    }

    function sessionTitle(session) {
        const item = session.NowPlayingItem || {};
        return item.SeriesName ? `${item.SeriesName} · ${item.Name || ''}` : (item.Name || '未知内容');
    }

    async function loadNowPlaying(force) {
        const response = await get('/api/stats/live', true);
        const sessions = Array.isArray(response.data) ? response.data : [];
        if (!sessions.length) return empty('fa-satellite-dish', '当前暂无播放', '有用户开始播放后，会在这里实时显示会话详情');
        const direct = sessions.filter(s => !s.TranscodingInfo).length;
        const transcode = sessions.length - direct;
        const cards = sessions.map(session => {
            const item = session.NowPlayingItem || {}, play = session.PlayState || {};
            const total = finite(item.RunTimeTicks), current = finite(play.PositionTicks);
            const progress = total > 0 ? Math.min(100, current / total * 100) : 0;
            const imageId = item.PrimaryImageItemId || item.SeriesId || item.ParentId || item.Id || '';
            const title = sessionTitle(session);
            const src = `/api/proxy/smart_image?item_id=${encodeURIComponent(imageId)}&type=Primary&name=${encodeURIComponent(title)}`;
            const method = session.TranscodingInfo ? '转码' : (play.PlayMethod === 'DirectStream' ? '直通' : '直连');
            return `<article class="detail-session"><img class="detail-session-poster" src="${src}" alt="" loading="lazy" onerror="this.onerror=null;this.src='/static/img/logo-app-2.png';this.style.objectFit='contain';this.style.padding='8px'"><div class="min-w-0"><h3 class="detail-session-title">${safe(title)}</h3><div class="detail-session-meta"><span><i class="fa-solid fa-user mr-1"></i>${safe(session.UserName || '未知用户')}</span><span><i class="fa-solid fa-display mr-1"></i>${safe(session.DeviceName || session.Client || '未知设备')}</span><span><i class="fa-solid fa-clock mr-1"></i>${safe(formatTicks(current))} / ${safe(formatTicks(total))}</span></div><div class="detail-session-progress"><i style="width:${progress}%"></i></div></div><span class="detail-session-state">${safe(method)}</span></article>`;
        }).join('');
        return `<div class="detail-kpi-grid">${kpi('fa-circle-play','活跃会话',number(sessions.length),'当前正在播放')}${kpi('fa-link','直接播放',number(direct),'直连或直通')}${kpi('fa-gears','转码会话',number(transcode),transcode ? '正在消耗服务器资源' : '当前没有转码')}</div><div class="detail-list" style="margin-top:14px">${cards}</div>`;
    }

    async function render(force, poll = false) {
        if (!state.kind) return;
        clearTimeout(state.calendarTimer);
        if (!poll) state.calendarPolls = 0;
        const requestId = ++state.requestId;
        const body = $('dashboard-detail-body');
        const refresh = $('dashboard-detail-refresh');
        if (!body) return;
        if (!poll) body.innerHTML = '<div class="detail-loading"><i></i><i></i><i></i><i></i><i></i><i></i></div>';
        refresh?.querySelector('i')?.classList.add('fa-spin');
        try {
            let html;
            let calendarUpdating = false;
            if (state.kind === 'storage') html = await loadStorage(force);
            else if (state.kind === 'operations') html = await loadOperations(state.period, force);
            else if (state.kind === 'calendar') {
                const calendar = await loadCalendar(state.period, force);
                html = calendar.html;
                calendarUpdating = calendar.updating;
            }
            else if (state.kind === 'subscriptions') html = await loadSubscriptions(force);
            else if (state.kind === 'downloads') html = await loadDownloads(force);
            else if (state.kind === 'system') html = await loadSystem(force);
            else if (state.kind === 'added') html = await loadAdded(force);
            else html = await loadNowPlaying(force);
            if (requestId !== state.requestId || !state.kind) return;
            body.innerHTML = html;
            if (calendarUpdating && !document.hidden && ++state.calendarPolls <= 200) {
                state.calendarTimer = setTimeout(() => {
                    if (state.kind === 'calendar' && requestId === state.requestId) render(false, true);
                }, 3000);
            }
            $('dashboard-detail-updated').textContent = `更新于 ${new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})}`;
        } catch (error) {
            if (requestId !== state.requestId) return;
            body.innerHTML = empty('fa-triangle-exclamation', '详情加载失败', error.message || '请检查服务连接后重新刷新');
        } finally {
            refresh?.querySelector('i')?.classList.remove('fa-spin');
        }
    }

    function renderPeriods(config) {
        const container = $('dashboard-detail-periods');
        container.innerHTML = (config.periods || []).map(([value, label]) => `<button type="button" class="dashboard-detail-period${state.period === value ? ' is-active' : ''}" data-detail-period="${safe(value)}">${safe(label)}</button>`).join('');
    }

    function renderFooter(config) {
        $('dashboard-detail-footer').innerHTML = (config.links || []).map(([href, icon, label]) => `<a href="${href}" class="dashboard-detail-link"><i class="fa-solid ${icon}"></i>${safe(label)}<i class="fa-solid fa-arrow-right text-[8px] opacity-50"></i></a>`).join('');
    }

    function setTheme(config) {
        const modal = $('dashboard-detail-modal');
        modal.style.setProperty('--detail-accent', config.accent);
        modal.style.setProperty('--detail-accent-rgb', config.rgb);
        $('dashboard-detail-icon').innerHTML = `<i class="fa-solid ${config.icon}"></i>`;
        $('dashboard-detail-title').textContent = config.title;
        $('dashboard-detail-subtitle').textContent = config.subtitle;
        $('dashboard-detail-kicker').textContent = config.kicker;
    }

    function open(kind, card) {
        const config = CONFIG[kind];
        if (!config) return;
        const modal = $('dashboard-detail-modal'), panel = $('dashboard-detail-panel');
        state.kind = kind;
        state.period = config.defaultPeriod || '';
        state.source = card;
        if (kind === 'system') state.samples = [];
        state.previousFocus = document.activeElement;
        state.bodyOverflow = document.body.style.overflow;
        document.body.style.overflow = 'hidden';
        setTheme(config); renderPeriods(config); renderFooter(config);
        const rect = card.getBoundingClientRect();
        const x = (rect.left + rect.width / 2 - window.innerWidth / 2) * .18;
        const y = (rect.top + rect.height / 2 - window.innerHeight / 2) * .18;
        panel.style.setProperty('--detail-shift-x', `${x}px`);
        panel.style.setProperty('--detail-shift-y', `${y}px`);
        modal.classList.remove('is-closing');
        modal.classList.add('is-open');
        modal.setAttribute('aria-hidden', 'false');
        requestAnimationFrame(() => requestAnimationFrame(() => modal.classList.add('is-visible')));
        setTimeout(() => $('dashboard-detail-refresh')?.focus({preventScroll:true}), 260);
        render(false);
        startPolling();
    }

    function close() {
        const modal = $('dashboard-detail-modal');
        if (!modal || !state.kind) return;
        clearInterval(state.timer); state.timer = null;
        clearTimeout(state.calendarTimer);
        state.requestId += 1;
        modal.classList.add('is-closing');
        modal.classList.remove('is-visible');
        setTimeout(() => {
            modal.classList.remove('is-open', 'is-closing');
            modal.setAttribute('aria-hidden', 'true');
            $('dashboard-detail-body').innerHTML = '';
            document.body.style.overflow = state.bodyOverflow;
            state.previousFocus?.focus?.({preventScroll:true});
            state.kind = null; state.source = null;
        }, 230);
    }

    function startPolling() {
        clearInterval(state.timer);
        if (state.kind === 'system') state.timer = setInterval(() => { if (!document.hidden) render(true); }, 5000);
        else if (state.kind === 'nowplaying') state.timer = setInterval(() => { if (!document.hidden) render(true); }, 10000);
        else if (state.kind === 'downloads') state.timer = setInterval(() => { if (!document.hidden) render(true); }, 10000);
    }

    function init() {
        document.querySelectorAll('[data-dashboard-detail]').forEach(card => {
            card.tabIndex = 0;
            card.setAttribute('role', 'button');
            card.setAttribute('aria-label', `查看${CONFIG[card.dataset.dashboardDetail]?.title || ''}详情`);
            card.addEventListener('click', event => {
                const target = event.target;
                if (target && typeof target.closest === 'function' && target.closest('button,a,input,select,textarea,.widget-drag-handle,[onclick]')) return;
                open(card.dataset.dashboardDetail, card);
            });
            card.addEventListener('keydown', event => {
                if (event.target !== card) return;
                if (event.key === 'Enter' || event.key === ' ') { event.preventDefault(); open(card.dataset.dashboardDetail, card); }
            });
        });
        document.querySelectorAll('[data-detail-close]').forEach(element => element.addEventListener('click', close));
        $('dashboard-detail-refresh')?.addEventListener('click', () => render(true));
        $('dashboard-detail-periods')?.addEventListener('click', event => {
            const target = event.target;
            const button = target && typeof target.closest === 'function' ? target.closest('[data-detail-period]') : null;
            if (!button || state.period === button.dataset.detailPeriod) return;
            state.period = button.dataset.detailPeriod;
            renderPeriods(CONFIG[state.kind]);
            // 日历切周只读取对应周缓存；只有标题栏刷新按钮才强制重扫
            // TMDB 与 Emby。否则连续切周会并发启动多轮全库扫描并触发反代超时。
            render(state.kind !== 'calendar');
        });
        $('dashboard-detail-body')?.addEventListener('click', event => {
            const target = event.target;
            const dismiss = target && typeof target.closest === 'function' ? target.closest('[data-calendar-dismiss]') : null;
            if (dismiss) { dismissCalendarDetailNotice(dismiss); return; }
            const card = target && typeof target.closest === 'function' ? target.closest('[data-detail-library-id]') : null;
            if (card && card.dataset.detailLibraryId && typeof jumpToLibrary === 'function') jumpToLibrary(card.dataset.detailLibraryId);
        });
        document.addEventListener('keydown', event => {
            if (event.key === 'Escape' && state.kind) close();
            if (event.key === 'Tab' && state.kind) {
                const panel = $('dashboard-detail-panel');
                const focusable = panel ? Array.from(panel.querySelectorAll('button:not([disabled]),a[href]')) : [];
                if (!focusable.length) return;
                const first = focusable[0], last = focusable[focusable.length - 1];
                if (event.shiftKey && document.activeElement === first) { event.preventDefault(); last.focus(); }
                else if (!event.shiftKey && document.activeElement === last) { event.preventDefault(); first.focus(); }
            }
        });
    }

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init, {once:true});
    else init();
    window.openDashboardDetail = open;
    window.closeDashboardDetail = close;
})();
