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
            title: '订阅概览', subtitle: '追更状态、库内缺集补齐、PT 站点与推送历史', kicker: 'Subscription overview',
            icon: 'fa-rss', accent: '#4f46e5', rgb: '79, 70, 229', periods: [],
            links: [['/subscriptions', 'fa-rss', '进入订阅中心'], ['/gaps', 'fa-puzzle-piece', '缺失管理']]
        },
        downloads: {
            title: '下载概览', subtitle: '实时传输速率、下载器状态与 115 上传队列', kicker: 'Download overview',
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
        closeTimer: null, abortController: null,
        downloadsFingerprint: null, downloadsMounted: false, downloadsRoot: null,
        downloadsUploadItems: null, downloadsUploadStatus: '',
        downloadsUploadSummary: null, downloadsUploadHistoryFp: null,
        downloadsLastData: null, downloadsRetryingIds: new Set(), downloadsCancellingIds: new Set(),
        downloadsScanning: false,
        subsPushStatus: '', subsPushRequestId: 0,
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
        if (s === 'pushed' && !dryRun) return ['已推送', 'is-emerald'];
        if (s === 'would_push' || dryRun) return ['模拟命中', 'is-indigo'];
        if (s === 'failed') return ['推种失败', 'is-rose'];
        if (s === 'skipped_in_library') return ['已入库跳过', 'is-sky'];
        if (s === 'skipped_duplicate') return ['已跳过重复', 'is-neutral'];
        if (s === 'skipped_cloud') return ['网盘优先', 'is-indigo'];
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

    function renderDetailSubsPushItems(pushes) {
        const list = Array.isArray(pushes) ? pushes : [];
        if (!list.length) {
            return empty('fa-clock-rotate-left', '暂无推送历史记录', 'PT RSS、云端优先分流或手动推种记录会显示在这里');
        }
        return `<div class="detail-list">${list.map(hit => {
            const [badgeText, badgeCls] = ptPushStatusMeta(hit.status, Boolean(hit.dry_run));
            const rawTitle = hit.torrent_title || hit.title || '未命名种子';
            const seasonNum = finite(hit.season);
            const epNum = finite(hit.episode);
            const epTxt = seasonNum > 0 ? `S${String(seasonNum).padStart(2, '0')}${epNum > 0 ? `E${String(epNum).padStart(2, '0')}` : ''}` : '';
            const metaParts = [hit.site_name || 'PT 站点'];
            if (epTxt) metaParts.push(epTxt);
            if (finite(hit.size_bytes) > 0) metaParts.push(formatBytesText(hit.size_bytes));
            if (finite(hit.rule_score) > 0) metaParts.push(`评分 ${finite(hit.rule_score)}`);
            metaParts.push(dateText(hit.created_at));
            const safeMsg = redactUploadErrorText(hit.message || '');
            const safePath = hit.target_save_path ? String(hit.target_save_path).trim() : '';
            const detailNote = [safePath, safeMsg].filter(Boolean).join(' · ');
            const uj = hit.upload_job && typeof hit.upload_job === 'object' ? hit.upload_job : null;
            let inlineUploadHtml = '';
            if (uj) {
                const [uLabel, uCls] = uploadStatusMeta(uj);
                const uId = Number(uj.id) || 0;
                const uSt = String(uj.status || '').trim().toLowerCase();
                const uErr = uSt === 'failed' ? redactUploadErrorText(uj.error_message) : '';
                const retryHtml = (uSt === 'failed' && uId > 0)
                    ? `<button type="button" class="detail-dl-retry-btn" data-detail-subs-u115-retry="${safe(uId)}">重试</button>`
                    : '';
                inlineUploadHtml = `<div class="detail-push-inline-u115"><span class="detail-pill ${uCls}">${safe(uLabel)}</span>${uErr ? `<small class="detail-dl-upload-err" title="${safe(uErr)}">${safe(uErr)}</small>` : ''}${retryHtml}</div>`;
            }
            return `<div class="detail-list-row detail-push-row" title="${safe(rawTitle)}"><span class="detail-list-icon"><i class="fa-solid fa-paper-plane"></i></span><span class="detail-list-main"><strong class="detail-list-title">${safe(rawTitle)}</strong><small class="detail-list-sub">${safe(metaParts.join(' · '))}</small>${detailNote ? `<small class="detail-push-msg" title="${safe(detailNote)}">${safe(detailNote)}</small>` : ''}${inlineUploadHtml}</span><span class="detail-pill ${badgeCls}">${safe(badgeText)}</span></div>`;
        }).join('')}</div>`;
    }

    async function fetchDetailSubscriptionsPushHistory(status, signal) {
        const params = new URLSearchParams();
        params.set('page', '1');
        params.set('page_size', '50');
        const cleanStatus = String(status || '').trim();
        if (cleanStatus) params.set('status', cleanStatus);
        try {
            const res = await fetchJSON(`/api/subscription-center/pt/history?${params.toString()}`, { noCache: true, signal });
            if (!res || res.status === 'error') return null;
            const d = res.data && typeof res.data === 'object' ? res.data : res;
            const items = Array.isArray(d.items) ? d.items : (Array.isArray(res.items) ? res.items : null);
            if (!items) return null;
            return { items, total: finite(d.total !== undefined ? d.total : items.length) };
        } catch (_) {
            return null;
        }
    }

    async function refreshDetailSubscriptionsPushHistory(statusOverride) {
        if (statusOverride !== undefined) {
            state.subsPushStatus = String(statusOverride || '').trim();
        }
        const listHost = $('detail-subs-push-list');
        const countEl = $('detail-subs-push-count');
        const refreshIcon = $('detail-subs-push-refresh')?.querySelector?.('i');
        const reqId = ++state.subsPushRequestId;
        if (refreshIcon && refreshIcon.classList) refreshIcon.classList.add('fa-spin');
        try {
            const hist = await fetchDetailSubscriptionsPushHistory(state.subsPushStatus);
            if (reqId !== state.subsPushRequestId || state.kind !== 'subscriptions') return null;
            const items = hist ? hist.items : [];
            if (listHost) listHost.innerHTML = renderDetailSubsPushItems(items);
            if (countEl) {
                const total = hist && hist.total > 0 ? hist.total : items.length;
                countEl.textContent = `共 ${number(total)} 条`;
            }
            return items;
        } finally {
            if (reqId === state.subsPushRequestId && refreshIcon && refreshIcon.classList) {
                refreshIcon.classList.remove('fa-spin');
            }
        }
    }

    async function loadSubscriptions(force) {
        const [response, histRes] = await Promise.all([
            fetchJSON('/api/dashboard/subscriptions', { noCache: true }),
            fetchDetailSubscriptionsPushHistory(state.subsPushStatus),
        ]);
        const data = (response && response.data) || {};
        const subs = Array.isArray(data.subscriptions) ? data.subscriptions : [];
        const fallbackPushes = Array.isArray(data.pt_pushes) ? data.pt_pushes : [];
        const pushes = histRes ? histRes.items : fallbackPushes;
        const pushesTotal = histRes ? (histRes.total || histRes.items.length) : fallbackPushes.length;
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

        const pushesHtml = renderDetailSubsPushItems(pushes);
        const selOpt = (val, label) => `<option value="${val}"${state.subsPushStatus === val ? ' selected' : ''}>${label}</option>`;
        const pushFilterHtml = `<div class="detail-section-controls">
            <span id="detail-subs-push-count" class="detail-section-note">共 ${number(pushesTotal)} 条</span>
            <select id="detail-subs-push-status" data-detail-push-status="1" class="detail-inline-select" aria-label="按推送状态筛选">
                ${selOpt('', '全部状态')}
                ${selOpt('pushed', '已推送')}
                ${selOpt('skipped_in_library', '已入库跳过')}
                ${selOpt('skipped_cloud', '网盘优先')}
                ${selOpt('skipped_duplicate', '已跳过重复')}
                ${selOpt('failed', '失败')}
            </select>
            <button type="button" id="detail-subs-push-refresh" data-detail-push-refresh="1" class="detail-inline-btn" title="刷新推送历史"><i class="fa-solid fa-arrows-rotate"></i><span>刷新</span></button>
        </div>`;

        const gapRowHtml = `<div class="detail-list-row"><span class="detail-list-icon"><i class="fa-solid fa-puzzle-piece"></i></span><span class="detail-list-main"><strong class="detail-list-title">库内缺集：${number(gapSeries)} 部剧 / ${number(gapEpisodes)} 集待补</strong><small class="detail-list-sub">${safe(gapAutoText)} · 前往缺失管理查看详情与自动补集</small></span><a href="/gaps" class="detail-pill ${gapSeries > 0 ? 'is-amber' : 'is-emerald'}">${gapSeries > 0 ? '查看缺集' : '无缺集'}</a></div>`;

        return `<div class="detail-kpi-grid four">${kpi('fa-satellite-dish', '追更中', number(active), `共 ${number(total)} 条订阅`)}${kpi('fa-film', '电影 / 剧集', `${number(movies)} / ${number(tv)}`, `暂停 ${number(paused)} · 完成 ${number(completed)}`)}${kpi('fa-server', '活跃 PT 站', `${number(sitesEnabled)} / ${number(sitesTotal)}`, '已启用站点数量')}${kpi('fa-rss', 'PT RSS 引擎', rssState, rssMode)}</div>
            <section class="detail-section" style="margin-top:14px"><div class="detail-section-head"><h3 class="detail-section-title">库内缺集补齐</h3><span class="detail-section-note">${safe(gapAutoText)}</span></div><div class="detail-list">${gapRowHtml}</div></section>
            <div class="detail-section-grid equal"><section class="detail-section"><div class="detail-section-head"><h3 class="detail-section-title">近期活跃订阅</h3><span class="detail-section-note">最新 ${subs.length} 项</span></div>${subsHtml}</section>
            <section id="detail-subs-push-history-section" class="detail-section" data-detail-section="push-history"><div class="detail-section-head"><h3 class="detail-section-title">推送历史</h3>${pushFilterHtml}</div><div id="detail-subs-push-list">${pushesHtml}</div></section></div>`;
    }

    function dlSetText(el, val) {
        if (!el) return;
        const str = String(val == null ? '' : val);
        if (el.textContent !== str) el.textContent = str;
    }

    function dlSetClass(el, cls) {
        if (!el) return;
        if (el.className !== cls) el.className = cls;
    }

    function dlSetAttr(el, name, val) {
        if (!el || typeof el.setAttribute !== 'function') return;
        const str = String(val == null ? '' : val);
        if (typeof el.getAttribute !== 'function' || el.getAttribute(name) !== str) {
            el.setAttribute(name, str);
        }
    }

    function dlSetStyleWidth(el, widthStr) {
        if (!el || !el.style) return;
        if (el.style.width !== widthStr) el.style.width = widthStr;
    }

    function dlDedupeKey(base, seen) {
        if (!seen) return base;
        const count = (seen.get(base) || 0) + 1;
        seen.set(base, count);
        return count === 1 ? base : `${base}#${count}`;
    }

    function dlTaskKey(task, seen) {
        if (window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.getTaskKey === 'function') {
            return window.DashboardDownloadsOverview.getTaskKey(task, seen);
        }
        const t = task && typeof task === 'object' ? task : {};
        const clientPart = t.client_id !== undefined && t.client_id !== null && String(t.client_id).trim() !== ''
            ? `c:${String(t.client_id).trim()}`
            : `cn:${String(t.client_name || '').trim()}`;
        const hash = String(t.hash || '').trim().toLowerCase();
        if (hash) return dlDedupeKey(`${clientPart}::hash:${hash}`, seen);
        const id = t.id !== undefined && t.id !== null ? String(t.id).trim() : '';
        if (id) return dlDedupeKey(`${clientPart}::id:${id}`, seen);
        return dlDedupeKey(`${clientPart}::name:${String(t.name || '').trim()}::${Number(t.size) || 0}`, seen);
    }

    function dlClientKey(client, seen) {
        if (window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.getClientKey === 'function') {
            return window.DashboardDownloadsOverview.getClientKey(client, seen);
        }
        const c = client && typeof client === 'object' ? client : {};
        if (c.id !== undefined && c.id !== null && String(c.id).trim() !== '') {
            return dlDedupeKey(`cid:${String(c.id).trim()}`, seen);
        }
        return dlDedupeKey(`cname:${String(c.type || '').trim().toLowerCase()}::${String(c.name || '').trim()}`, seen);
    }

    function dlT115Key(item, seen) {
        if (window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.getTransfer115Key === 'function') {
            return window.DashboardDownloadsOverview.getTransfer115Key(item, seen);
        }
        const it = item && typeof item === 'object' ? item : {};
        if (it.id !== undefined && it.id !== null && String(it.id).trim() !== '') {
            return dlDedupeKey(`t115:${String(it.id).trim()}`, seen);
        }
        return dlDedupeKey(`t115title:${String(it.title || '').trim()}::${String(it.created_at || '').trim()}`, seen);
    }

    function dlUpload115Key(item, seen) {
        if (window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.getUpload115Key === 'function') {
            return window.DashboardDownloadsOverview.getUpload115Key(item, seen);
        }
        const it = item && typeof item === 'object' ? item : {};
        if (it.id !== undefined && it.id !== null && String(it.id).trim() !== '') {
            return dlDedupeKey(`u115:${String(it.id).trim()}`, seen);
        }
        return dlDedupeKey(`u115title:${String(it.title || '').trim()}::${String(it.created_at || '').trim()}`, seen);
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

    function redactUploadErrorText(raw) {
        const text = String(raw == null ? '' : raw).trim();
        if (!text) return '';
        return text
            .replace(/(Authorization\s*[:=]\s*Bearer\s+|Bearer\s+)[^\s,;]+/gi, '$1***')
            .replace(/(UID|CID|SEID|KID)=([^;\s]+)/gi, '$1=***')
            .replace(/(Authorization|Bearer|SecurityToken|OSSAccessKeyId|Signature|AccessKeyId|AccessKeySecret|Cookie)\s*[:=]\s*[^\s,;]+/gi, '$1=***')
            .replace(/([?&](?:token|key|secret|signature|cookie)=)[^&\s]+/gi, '$1***');
    }

    function formatUploadDurationMS(ms) {
        const n = Math.max(0, Math.round(finite(ms)));
        if (n <= 0) return '';
        if (n < 1000) return `${n}ms`;
        const totalSec = Math.round(n / 1000);
        if (totalSec < 60) return `${(n / 1000).toFixed(n < 10000 ? 1 : 0)}s`;
        const mins = Math.floor(totalSec / 60);
        const secs = totalSec % 60;
        if (mins < 60) return secs > 0 ? `${mins}m ${secs}s` : `${mins}m`;
        const hrs = Math.floor(mins / 60);
        const remMins = mins % 60;
        return remMins > 0 ? `${hrs}h ${remMins}m` : `${hrs}h`;
    }

    function formatUploadETASeconds(sec) {
        const s = Math.max(0, Math.round(finite(sec)));
        if (s <= 0) return '';
        if (s < 60) return `${s}s`;
        const m = Math.floor(s / 60);
        const remS = s % 60;
        if (m < 60) return remS > 0 ? `${m}m ${remS}s` : `${m}m`;
        const h = Math.floor(m / 60);
        const remM = m % 60;
        return remM > 0 ? `${h}h ${remM}m` : `${h}h`;
    }

    function uploadMediaTypeMeta(mediaType) {
        const t = String(mediaType || '').trim().toLowerCase();
        if (t === 'tv' || t === 'series' || t === 'show') return ['剧集', 'is-tv'];
        if (t === 'movie' || t === 'film') return ['电影', 'is-movie'];
        return ['媒体', 'is-other'];
    }

    function uploadStatusMeta(job) {
        const j = job && typeof job === 'object' ? job : {};
        const st = String(j.status || '').trim().toLowerCase();
        const mode = String(j.upload_mode || '').trim().toLowerCase();
        const pct = Math.max(0, Math.min(100, Math.round(finite(j.progress_percent) * 10) / 10));
        if (st === 'queued') return ['排队中', 'is-amber', 'fa-clock'];
        if (st === 'hashing') return ['校验秒传', 'is-indigo', 'fa-fingerprint'];
        if (st === 'uploading') {
            const pctTxt = `${pct.toFixed(pct >= 100 ? 0 : 1)}%`;
            const speedTxt = finite(j.speed_bps) > 0 ? ` · ${formatSpeedText(j.speed_bps)}` : '';
            return [`上传中 ${pctTxt}${speedTxt}`, 'is-sky', 'fa-cloud-arrow-up'];
        }
        if (st === 'completed') {
            if (mode === 'rapid') return ['秒传完成', 'is-emerald', 'fa-bolt'];
            if (mode === 'multipart') return ['上传完成', 'is-emerald', 'fa-circle-check'];
            return ['上传完成', 'is-emerald', 'fa-circle-check'];
        }
        if (st === 'failed') return ['失败', 'is-rose', 'fa-triangle-exclamation'];
        if (st === 'skipped') return ['已跳过', 'is-neutral', 'fa-forward'];
        return [st || '未知', 'is-neutral', 'fa-cloud-arrow-up'];
    }

    function mergeUpload115Jobs(summary, historyItems, statusFilter) {
        const cleanFilter = String(statusFilter || '').trim().toLowerCase();
        if (cleanFilter) {
            return Array.isArray(historyItems) ? historyItems : [];
        }
        const s = summary && typeof summary === 'object' ? summary : null;
        const active = s && Array.isArray(s.active_jobs) ? s.active_jobs : [];
        const base = Array.isArray(historyItems) && historyItems.length > 0
            ? historyItems
            : (s && Array.isArray(s.recent_jobs) ? s.recent_jobs : []);
        const byId = new Map();
        const out = [];
        for (const item of active) {
            if (!item || typeof item !== 'object') continue;
            const key = item.id !== undefined && item.id !== null ? String(item.id) : '';
            if (key && !byId.has(key)) {
                byId.set(key, item);
                out.push(item);
            } else if (!key) {
                out.push(item);
            }
        }
        for (const item of base) {
            if (!item || typeof item !== 'object') continue;
            const key = item.id !== undefined && item.id !== null ? String(item.id) : '';
            if (key && byId.has(key)) continue;
            if (key) byId.set(key, item);
            out.push(item);
        }
        return out;
    }

    function computeUpload115ListFingerprint(items) {
        const seen = new Map();
        return JSON.stringify((Array.isArray(items) ? items : []).map(it => [
            dlUpload115Key(it, seen),
            String(it.title || ''),
            String(it.media_type || ''),
            String(it.status || '').toLowerCase(),
            String(it.upload_mode || '').toLowerCase(),
            Math.max(0, Math.min(100, Math.round(finite(it.progress_percent) * 10) / 10)),
            finite(it.uploaded_bytes),
            finite(it.total_bytes),
            finite(it.speed_bps),
            finite(it.eta_seconds),
            finite(it.completed_files),
            finite(it.file_count),
            String(it.current_file || ''),
            String(it.target_path || ''),
            String(it.error_message || ''),
            finite(it.duration_ms),
            String(it.finished_at || ''),
            String(it.created_at || ''),
            state.downloadsRetryingIds.has(Number(it.id) || 0),
            state.downloadsCancellingIds.has(Number(it.id) || 0),
        ]));
    }

    function dlReconcile(container, items, getKey, createNode, updateNode) {
        if (window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.reconcileKeyedChildren === 'function') {
            return window.DashboardDownloadsOverview.reconcileKeyedChildren(container, items, getKey, createNode, updateNode);
        }
        if (!container) return;
        const existingByKey = new Map();
        for (const child of Array.from(container.children || [])) {
            const key = (child.dataset && child.dataset.dlKey)
                || (typeof child.getAttribute === 'function' ? child.getAttribute('data-dl-key') : '');
            if (key) existingByKey.set(key, child);
            else if (typeof child.remove === 'function') child.remove();
            else if (typeof container.removeChild === 'function') container.removeChild(child);
        }
        const nextKeys = new Set();
        const ordered = [];
        for (let i = 0; i < items.length; i++) {
            const item = items[i];
            const key = getKey(item, i);
            nextKeys.add(key);
            let node = existingByKey.get(key);
            if (!node) {
                node = createNode(item, key);
                if (node.dataset) node.dataset.dlKey = key;
                else if (typeof node.setAttribute === 'function') node.setAttribute('data-dl-key', key);
            }
            updateNode(node, item, key);
            ordered.push(node);
        }
        for (const [key, node] of existingByKey.entries()) {
            if (!nextKeys.has(key)) {
                if (typeof node.remove === 'function') node.remove();
                else if (typeof container.removeChild === 'function') container.removeChild(node);
            }
        }
        for (let i = 0; i < ordered.length; i++) {
            const desired = ordered[i];
            const currentAtIdx = container.children ? container.children[i] : null;
            if (currentAtIdx !== desired) {
                if (typeof container.insertBefore === 'function') container.insertBefore(desired, currentAtIdx || null);
                else if (typeof container.appendChild === 'function') container.appendChild(desired);
            }
        }
    }

    function computeDetailDownloadsFingerprint(data) {
        const d = data && typeof data === 'object' ? data : {};
        const clients = Array.isArray(d.clients) ? d.clients : [];
        const tasks = Array.isArray(d.tasks) ? d.tasks : [];
        const t115 = d.transfers_115 || {};
        const t115Items = Array.isArray(t115.items) ? t115.items : [];
        const u115 = d.upload_115 && typeof d.upload_115 === 'object' ? d.upload_115 : null;
        const u115Active = u115 && Array.isArray(u115.active_jobs) ? u115.active_jobs : [];
        const u115Recent = u115 && Array.isArray(u115.recent_jobs) ? u115.recent_jobs : [];
        const cSeen = new Map(), tSeen = new Map(), xSeen = new Map();
        const uActiveSeen = new Map(), uRecentSeen = new Map();
        const mapU = (it, seenMap) => [
            dlUpload115Key(it, seenMap), String(it.title || ''), String(it.media_type || ''),
            String(it.status || '').toLowerCase(), String(it.upload_mode || '').toLowerCase(),
            Math.max(0, Math.min(100, Math.round(finite(it.progress_percent) * 10) / 10)),
            finite(it.uploaded_bytes), finite(it.total_bytes), finite(it.speed_bps),
            finite(it.eta_seconds), finite(it.completed_files), finite(it.file_count),
            String(it.current_file || ''), String(it.target_path || ''),
            String(it.error_message || ''), finite(it.duration_ms), String(it.finished_at || ''),
        ];
        return JSON.stringify({
            dl: finite(d.dl_speed),
            up: finite(d.up_speed),
            downloading: finite(d.downloading),
            seeding: finite(d.seeding),
            paused: finite(d.paused),
            completed: finite(d.completed),
            total: finite(d.total),
            online: finite(d.online_clients),
            configured: finite(d.configured_clients),
            clients: clients.map(c => [dlClientKey(c, cSeen), String(c.name || ''), String(c.type || '').toLowerCase(), Boolean(c.enabled), Boolean(c.online), finite(c.task_count), finite(c.dl_speed), finite(c.up_speed), String(c.error || '')]),
            tasks: tasks.map(t => [dlTaskKey(t, tSeen), String(t.name || ''), Math.max(0, Math.min(100, Math.round(finite(t.progress) * 10) / 10)), finite(t.size), finite(t.dl_speed), finite(t.up_speed), String(t.state || '').toLowerCase(), String(t.client_name || ''), String(t.category || '')]),
            t115: {
                total: finite(t115.total),
                recent24h: finite(t115.recent_24h),
                items: t115Items.map(it => [dlT115Key(it, xSeen), String(it.title || ''), String(it.status || 'pending'), Boolean(it.dry_run), finite(it.processed_items), finite(it.total_items), String(it.created_at || '')]),
            },
            u115: u115 ? {
                enabled: Boolean(u115.enabled),
                activeCount: finite(u115.active_count),
                queuedCount: finite(u115.queued_count),
                speedBps: finite(u115.speed_bps),
                total: finite(u115.total),
                recent24h: finite(u115.recent_24h),
                active: u115Active.map(it => mapU(it, uActiveSeen)),
                recent: u115Recent.map(it => mapU(it, uRecentSeen)),
            } : null,
        });
    }

    function createDetailKpiNode(icon, label) {
        const card = document.createElement('article');
        card.className = 'detail-kpi';
        const i = document.createElement('i');
        i.className = `fa-solid ${icon}`;
        const labelEl = document.createElement('span');
        labelEl.className = 'detail-kpi-label';
        labelEl.textContent = label;
        const valEl = document.createElement('strong');
        valEl.className = 'detail-kpi-value';
        const noteEl = document.createElement('small');
        noteEl.className = 'detail-kpi-note';
        card.appendChild(i);
        card.appendChild(labelEl);
        card.appendChild(valEl);
        card.appendChild(noteEl);
        return { card, valEl, noteEl };
    }

    function createDetailEmptyNode(icon, title, note) {
        const box = document.createElement('div');
        box.className = 'detail-empty';
        const i = document.createElement('i');
        i.className = `fa-solid ${icon}`;
        const strong = document.createElement('strong');
        strong.textContent = title;
        const span = document.createElement('span');
        span.textContent = note;
        box.appendChild(i);
        box.appendChild(strong);
        box.appendChild(span);
        box._dlEmptyRefs = { icon: i, title: strong, note: span };
        return box;
    }

    function createDetailClientNode() {
        const card = document.createElement('article');
        card.className = 'detail-dl-client';

        const head = document.createElement('div');
        head.className = 'detail-dl-client-head';
        const left = document.createElement('div');
        left.className = 'min-w-0';
        const nameEl = document.createElement('strong');
        const subEl = document.createElement('small');
        left.appendChild(nameEl);
        left.appendChild(subEl);

        const pillEl = document.createElement('span');
        pillEl.className = 'detail-pill is-neutral';
        head.appendChild(left);
        head.appendChild(pillEl);

        const speeds = document.createElement('div');
        speeds.className = 'detail-dl-client-speeds font-mono';
        const downWrap = document.createElement('span');
        downWrap.className = 'is-down';
        const downIcon = document.createElement('i');
        downIcon.className = 'fa-solid fa-arrow-down';
        const downText = document.createElement('span');
        downWrap.appendChild(downIcon);
        downWrap.appendChild(document.createTextNode(' '));
        downWrap.appendChild(downText);

        const upWrap = document.createElement('span');
        upWrap.className = 'is-up';
        const upIcon = document.createElement('i');
        upIcon.className = 'fa-solid fa-arrow-up';
        const upText = document.createElement('span');
        upWrap.appendChild(upIcon);
        upWrap.appendChild(document.createTextNode(' '));
        upWrap.appendChild(upText);

        speeds.appendChild(downWrap);
        speeds.appendChild(upWrap);

        const errEl = document.createElement('p');
        errEl.className = 'detail-dl-client-err';

        card.appendChild(head);
        card.appendChild(speeds);

        card._dlRefs = { nameEl, subEl, pillEl, downText, upText, errEl, errAttached: false };
        return card;
    }

    function updateDetailClientNode(card, c) {
        const refs = card._dlRefs;
        const statusLabel = !c.enabled ? '已禁用' : (c.online ? '在线' : '离线');
        const statusCls = !c.enabled ? 'detail-pill is-neutral' : (c.online ? 'detail-pill is-emerald' : 'detail-pill is-rose');
        const typeLabel = String(c.type || '').toLowerCase() === 'transmission' ? 'Transmission' : 'qBittorrent';

        dlSetText(refs.nameEl, c.name || typeLabel);
        dlSetText(refs.subEl, `${typeLabel} · ${number(c.task_count)} 任务`);
        dlSetClass(refs.pillEl, statusCls);
        dlSetText(refs.pillEl, statusLabel);
        dlSetText(refs.downText, formatSpeedText(c.dl_speed));
        dlSetText(refs.upText, formatSpeedText(c.up_speed));

        if (c.error) {
            dlSetText(refs.errEl, c.error);
            if (!refs.errAttached) {
                card.appendChild(refs.errEl);
                refs.errAttached = true;
            }
        } else if (refs.errAttached) {
            if (typeof refs.errEl.remove === 'function') refs.errEl.remove();
            else if (typeof card.removeChild === 'function') card.removeChild(refs.errEl);
            refs.errAttached = false;
        }
    }

    function createDetailTaskNode() {
        const article = document.createElement('article');
        article.className = 'detail-dl-task';

        const top = document.createElement('div');
        top.className = 'detail-dl-task-top';

        const titleLine = document.createElement('div');
        titleLine.className = 'detail-dl-title-line';
        const titleEl = document.createElement('strong');
        titleEl.className = 'detail-list-title';
        titleLine.appendChild(titleEl);

        const pillEl = document.createElement('span');
        pillEl.className = 'detail-pill is-neutral';

        top.appendChild(titleLine);
        top.appendChild(pillEl);

        const rawEl = document.createElement('div');
        rawEl.className = 'detail-dl-raw';

        const meta = document.createElement('div');
        meta.className = 'detail-dl-task-meta';
        const metaSubEl = document.createElement('span');
        const pctEl = document.createElement('b');
        pctEl.className = 'font-mono';
        meta.appendChild(metaSubEl);
        meta.appendChild(pctEl);

        const progressTrack = document.createElement('div');
        progressTrack.className = 'detail-dl-progress';
        const progressFill = document.createElement('i');
        progressTrack.appendChild(progressFill);

        article.appendChild(top);
        article.appendChild(meta);
        article.appendChild(progressTrack);

        article._dlRefs = {
            titleLine,
            titleEl,
            badges: [],
            badgesSig: '',
            pillEl,
            rawEl,
            rawAttached: false,
            meta,
            metaSubEl,
            pctEl,
            progressFill,
        };
        return article;
    }

    function updateDetailTaskNode(article, t) {
        const refs = article._dlRefs;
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

        const rawTitle = parsed.raw || parsed.title;
        dlSetAttr(article, 'title', rawTitle);
        dlSetText(refs.titleEl, parsed.title);
        dlSetClass(refs.pillEl, `detail-pill ${stateCls}`);
        dlSetText(refs.pillEl, stateLabel);

        const badges = Array.isArray(parsed.badges) ? parsed.badges : [];
        const badgesSig = badges.join('\x00');
        if (refs.badgesSig !== badgesSig) {
            for (const oldTag of refs.badges) {
                if (typeof oldTag.remove === 'function') oldTag.remove();
                else if (typeof refs.titleLine.removeChild === 'function') refs.titleLine.removeChild(oldTag);
            }
            refs.badges = badges.map(b => {
                const tag = document.createElement('span');
                tag.className = 'detail-dl-spec-tag';
                tag.textContent = b;
                refs.titleLine.appendChild(tag);
                return tag;
            });
            refs.badgesSig = badgesSig;
        }

        if (parsed.raw && parsed.raw !== parsed.title) {
            dlSetAttr(refs.rawEl, 'title', parsed.raw);
            dlSetText(refs.rawEl, parsed.raw);
            if (!refs.rawAttached) {
                article.insertBefore(refs.rawEl, refs.meta);
                refs.rawAttached = true;
            }
        } else if (refs.rawAttached) {
            if (typeof refs.rawEl.remove === 'function') refs.rawEl.remove();
            else if (typeof article.removeChild === 'function') article.removeChild(refs.rawEl);
            refs.rawAttached = false;
        }

        dlSetText(refs.metaSubEl, subParts.join(' · '));
        dlSetText(refs.pctEl, `${pct.toFixed(pct >= 100 ? 0 : 1)}%`);
        dlSetClass(refs.progressFill, stateCls);
        dlSetStyleWidth(refs.progressFill, `${pct}%`);
    }

    function createDetailListRowNode(iconName) {
        const row = document.createElement('div');
        row.className = 'detail-list-row';

        const iconWrap = document.createElement('span');
        iconWrap.className = 'detail-list-icon';
        const icon = document.createElement('i');
        icon.className = `fa-solid ${iconName}`;
        iconWrap.appendChild(icon);

        const main = document.createElement('span');
        main.className = 'detail-list-main';
        const titleEl = document.createElement('strong');
        titleEl.className = 'detail-list-title';
        const subEl = document.createElement('small');
        subEl.className = 'detail-list-sub';
        main.appendChild(titleEl);
        main.appendChild(subEl);

        const pillEl = document.createElement('span');
        pillEl.className = 'detail-pill is-neutral';

        row.appendChild(iconWrap);
        row.appendChild(main);
        row.appendChild(pillEl);

        row._dlRefs = { titleEl, subEl, pillEl };
        return row;
    }

    function updateDetailT115RowNode(row, item) {
        const refs = row._dlRefs;
        const st = String(item.status || 'pending');
        const cls = st === 'completed' || st === 'success' ? 'is-emerald' : (st === 'failed' ? 'is-rose' : 'is-sky');
        const sub = `${item.processed_items || 0}/${item.total_items || 0} 项${item.dry_run ? ' · Dry-Run' : ''} · ${dateText(item.created_at)}`;
        dlSetText(refs.titleEl, item.title || '115 转存任务');
        dlSetText(refs.subEl, sub);
        dlSetClass(refs.pillEl, `detail-pill ${cls}`);
        dlSetText(refs.pillEl, st);
    }

    async function retryDashboardUploadJob(jobId, btnEl) {
        const id = Number(jobId) || 0;
        if (id <= 0 || state.downloadsRetryingIds.has(id)) return;
        state.downloadsRetryingIds.add(id);
        if (btnEl) {
            btnEl.disabled = true;
            dlSetText(btnEl, '重试中...');
        }
        try {
            const headers = { 'Content-Type': 'application/json' };
            const csrf = readCSRFCookie();
            if (csrf) headers['X-CSRF-Token'] = csrf;
            const res = await fetch(`/api/upload115/jobs/${encodeURIComponent(String(id))}/retry`, {
                method: 'POST',
                headers,
            });
            let payload = {};
            try { payload = await res.json(); } catch (_) {}
            if (!res.ok || payload.status === 'error') {
                throw new Error(redactUploadErrorText(payload.message || payload.error || `HTTP ${res.status}`));
            }
            if (typeof window.showToast === 'function') {
                try { window.showToast('success', '已重新加入 115 上传队列', ''); } catch (_) {}
            }
            state.downloadsUploadHistoryFp = null;
            if (state.kind === 'downloads') {
                await render(true, true);
            } else if (state.kind === 'subscriptions') {
                await refreshDetailSubscriptionsPushHistory();
            }
        } catch (err) {
            if (typeof window.showToast === 'function') {
                try { window.showToast('error', '重试失败', redactUploadErrorText(err && err.message)); } catch (_) {}
            }
        } finally {
            state.downloadsRetryingIds.delete(id);
            if (btnEl) {
                btnEl.disabled = false;
                dlSetText(btnEl, '重试');
            }
        }
    }

    async function cancelDashboardUploadJob(jobId, btnEl) {
        const id = Number(jobId) || 0;
        if (id <= 0 || state.downloadsCancellingIds.has(id)) return;
        state.downloadsCancellingIds.add(id);
        if (btnEl) {
            btnEl.disabled = true;
            dlSetText(btnEl, '取消中...');
        }
        try {
            const headers = { 'Content-Type': 'application/json' };
            const csrf = readCSRFCookie();
            if (csrf) headers['X-CSRF-Token'] = csrf;
            const res = await fetch(`/api/upload115/jobs/${encodeURIComponent(String(id))}/cancel`, {
                method: 'POST',
                headers,
            });
            let payload = {};
            try { payload = await res.json(); } catch (_) {}
            if (!res.ok || payload.status === 'error') {
                throw new Error(redactUploadErrorText(payload.message || payload.error || `HTTP ${res.status}`));
            }
            if (typeof window.showToast === 'function') {
                try { window.showToast('success', '已取消 115 上传任务', ''); } catch (_) {}
            }
            state.downloadsUploadHistoryFp = null;
            if (state.kind === 'downloads') {
                await refreshDownloadsUploadHistoryOnly();
            }
        } catch (err) {
            if (typeof window.showToast === 'function') {
                try { window.showToast('error', '取消失败', redactUploadErrorText(err && err.message)); } catch (_) {}
            }
        } finally {
            state.downloadsCancellingIds.delete(id);
            if (btnEl) {
                btnEl.disabled = false;
                dlSetText(btnEl, '取消');
            }
        }
    }

    async function scanDashboardUpload115(btnEl) {
        if (state.downloadsScanning) return;
        state.downloadsScanning = true;
        if (btnEl) {
            btnEl.disabled = true;
            dlSetText(btnEl, '扫描中...');
        }
        try {
            const headers = { 'Content-Type': 'application/json' };
            const csrf = readCSRFCookie();
            if (csrf) headers['X-CSRF-Token'] = csrf;
            const res = await fetch('/api/upload115/scan', {
                method: 'POST',
                headers,
            });
            let payload = {};
            try { payload = await res.json(); } catch (_) {}
            if (!res.ok || payload.status === 'error') {
                throw new Error(redactUploadErrorText(payload.message || payload.error || `HTTP ${res.status}`));
            }
            if (typeof window.showToast === 'function') {
                try { window.showToast('success', '115 监控目录扫描完成', redactUploadErrorText(payload.data?.message || '')); } catch (_) {}
            }
            state.downloadsUploadHistoryFp = null;
            if (state.kind === 'downloads') {
                await refreshDownloadsUploadHistoryOnly();
            }
        } catch (err) {
            if (typeof window.showToast === 'function') {
                try { window.showToast('error', '触发扫描失败', redactUploadErrorText(err && err.message)); } catch (_) {}
            }
        } finally {
            state.downloadsScanning = false;
            if (btnEl) {
                btnEl.disabled = false;
                dlSetText(btnEl, '立即扫描');
            }
        }
    }

    async function refreshDownloadsUploadHistoryOnly() {
        const body = $('dashboard-detail-body');
        if (!body || state.kind !== 'downloads') return null;
        const hist = await loadDownloadsUpload115History(state.abortController ? state.abortController.signal : undefined);
        if (!hist || state.kind !== 'downloads') return null;
        state.downloadsUploadItems = hist.items;
        const baseSummary = state.downloadsUploadSummary || (state.downloadsLastData && state.downloadsLastData.upload_115) || {};
        const mergedSummary = Object.assign({}, baseSummary, {
            total: hist.total || finite(baseSummary.total),
            active_count: hist.activeSummary ? finite(hist.activeSummary.active_count) : finite(baseSummary.active_count),
            queued_count: hist.activeSummary ? finite(hist.activeSummary.queued_count) : finite(baseSummary.queued_count),
            active_jobs: hist.activeSummary && Array.isArray(hist.activeSummary.active_jobs) ? hist.activeSummary.active_jobs : baseSummary.active_jobs,
        });
        state.downloadsUploadSummary = mergedSummary;
        patchDownloadsUploadSection(body, mergedSummary, hist.items);
        return hist;
    }

    function createDetailUploadRowNode() {
        const row = document.createElement('div');
        row.className = 'detail-list-row detail-dl-upload-row';

        const iconWrap = document.createElement('span');
        iconWrap.className = 'detail-list-icon detail-dl-upload-icon';
        const icon = document.createElement('i');
        icon.className = 'fa-solid fa-cloud-arrow-up';
        iconWrap.appendChild(icon);

        const main = document.createElement('span');
        main.className = 'detail-list-main';

        const topLine = document.createElement('span');
        topLine.className = 'detail-dl-upload-title-line';
        const titleEl = document.createElement('strong');
        titleEl.className = 'detail-list-title';
        const catEl = document.createElement('span');
        catEl.className = 'detail-dl-cat-tag is-movie';
        topLine.appendChild(titleEl);
        topLine.appendChild(catEl);

        const subEl = document.createElement('small');
        subEl.className = 'detail-list-sub';

        const errEl = document.createElement('small');
        errEl.className = 'detail-dl-upload-err';

        const progTrack = document.createElement('span');
        progTrack.className = 'detail-dl-progress detail-dl-upload-progress';
        const progFill = document.createElement('i');
        progTrack.appendChild(progFill);

        main.appendChild(topLine);
        main.appendChild(subEl);

        const side = document.createElement('span');
        side.className = 'detail-dl-upload-side';
        const pillEl = document.createElement('span');
        pillEl.className = 'detail-pill is-neutral';
        const retryBtn = document.createElement('button');
        retryBtn.type = 'button';
        retryBtn.className = 'detail-dl-retry-btn';
        retryBtn.textContent = '重试';
        retryBtn.addEventListener('click', ev => {
            if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
            const jobId = row._dlRefs ? row._dlRefs.jobId : 0;
            if (jobId > 0) retryDashboardUploadJob(jobId, retryBtn);
        });
        const cancelBtn = document.createElement('button');
        cancelBtn.type = 'button';
        cancelBtn.className = 'detail-dl-cancel-btn';
        cancelBtn.textContent = '取消';
        cancelBtn.addEventListener('click', ev => {
            if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
            const jobId = row._dlRefs ? row._dlRefs.jobId : 0;
            if (jobId > 0) cancelDashboardUploadJob(jobId, cancelBtn);
        });
        side.appendChild(pillEl);

        row.appendChild(iconWrap);
        row.appendChild(main);
        row.appendChild(side);

        row._dlRefs = {
            jobId: 0,
            iconWrap,
            icon,
            main,
            titleEl,
            catEl,
            subEl,
            errEl,
            errAttached: false,
            progTrack,
            progFill,
            progAttached: false,
            side,
            pillEl,
            retryBtn,
            retryAttached: false,
            cancelBtn,
            cancelAttached: false,
        };
        return row;
    }

    function updateDetailUploadRowNode(row, job) {
        const refs = row._dlRefs;
        const j = job && typeof job === 'object' ? job : {};
        const jobId = Number(j.id) || 0;
        refs.jobId = jobId;

        const st = String(j.status || '').trim().toLowerCase();
        const [catLabel, catCls] = uploadMediaTypeMeta(j.media_type);
        const [statusLabel, statusCls, iconName] = uploadStatusMeta(j);
        const parsed = typeof window.parseTorrentDisplay === 'function'
            ? window.parseTorrentDisplay(j.title || j.current_file || '未命名上传任务')
            : { title: j.title || j.current_file || '未命名上传任务', raw: j.title || '' };
        const displayTitle = parsed.title || j.title || '未命名上传任务';

        dlSetAttr(row, 'title', j.title || displayTitle);
        dlSetText(refs.titleEl, displayTitle);
        dlSetClass(refs.catEl, `detail-dl-cat-tag ${catCls}`);
        dlSetText(refs.catEl, catLabel);
        dlSetClass(refs.icon, `fa-solid ${iconName}`);
        dlSetClass(refs.iconWrap, `detail-list-icon detail-dl-upload-icon ${statusCls}`);

        const subParts = [];
        if (finite(j.total_bytes) > 0) subParts.push(formatBytesText(j.total_bytes));
        if (finite(j.file_count) > 1) subParts.push(`${finite(j.completed_files)}/${finite(j.file_count)} 文件`);
        if (st === 'uploading' && finite(j.eta_seconds) > 0) {
            subParts.push(`剩余 ${formatUploadETASeconds(j.eta_seconds)}`);
        } else if (finite(j.duration_ms) > 0) {
            subParts.push(`耗时 ${formatUploadDurationMS(j.duration_ms)}`);
        }
        const ts = j.finished_at || j.created_at;
        if (ts) subParts.push(dateText(ts));
        dlSetText(refs.subEl, subParts.join(' · ') || '等待处理');

        const isActiveProg = st === 'uploading' || st === 'hashing';
        if (isActiveProg) {
            const pct = st === 'hashing'
                ? Math.max(8, Math.min(100, Math.round(finite(j.progress_percent) * 10) / 10))
                : Math.max(0, Math.min(100, Math.round(finite(j.progress_percent) * 10) / 10));
            dlSetClass(refs.progFill, statusCls);
            dlSetStyleWidth(refs.progFill, `${pct}%`);
            if (!refs.progAttached) {
                refs.main.appendChild(refs.progTrack);
                refs.progAttached = true;
            }
        } else if (refs.progAttached) {
            if (typeof refs.progTrack.remove === 'function') refs.progTrack.remove();
            else if (typeof refs.main.removeChild === 'function') refs.main.removeChild(refs.progTrack);
            refs.progAttached = false;
        }

        const safeErr = st === 'failed' ? redactUploadErrorText(j.error_message) : '';
        if (safeErr) {
            dlSetAttr(refs.errEl, 'title', safeErr);
            dlSetText(refs.errEl, safeErr);
            if (!refs.errAttached) {
                refs.main.appendChild(refs.errEl);
                refs.errAttached = true;
            }
        } else if (refs.errAttached) {
            if (typeof refs.errEl.remove === 'function') refs.errEl.remove();
            else if (typeof refs.main.removeChild === 'function') refs.main.removeChild(refs.errEl);
            refs.errAttached = false;
        }

        dlSetClass(refs.pillEl, `detail-pill detail-dl-upload-pill ${statusCls}`);
        dlSetText(refs.pillEl, statusLabel);

        const canRetry = st === 'failed' && jobId > 0;
        if (canRetry) {
            dlSetAttr(refs.retryBtn, 'data-dl-upload-retry', String(jobId));
            const busy = state.downloadsRetryingIds.has(jobId);
            refs.retryBtn.disabled = busy;
            dlSetText(refs.retryBtn, busy ? '重试中...' : '重试');
            if (!refs.retryAttached) {
                refs.side.appendChild(refs.retryBtn);
                refs.retryAttached = true;
            }
        } else if (refs.retryAttached) {
            if (typeof refs.retryBtn.remove === 'function') refs.retryBtn.remove();
            else if (typeof refs.side.removeChild === 'function') refs.side.removeChild(refs.retryBtn);
            refs.retryAttached = false;
        }

        const canCancel = (st === 'queued' || st === 'hashing' || st === 'uploading') && jobId > 0;
        if (canCancel) {
            dlSetAttr(refs.cancelBtn, 'data-dl-upload-cancel', String(jobId));
            const busyCancel = state.downloadsCancellingIds.has(jobId);
            refs.cancelBtn.disabled = busyCancel;
            dlSetText(refs.cancelBtn, busyCancel ? '取消中...' : '取消');
            if (!refs.cancelAttached) {
                refs.side.appendChild(refs.cancelBtn);
                refs.cancelAttached = true;
            }
        } else if (refs.cancelAttached) {
            if (typeof refs.cancelBtn.remove === 'function') refs.cancelBtn.remove();
            else if (typeof refs.side.removeChild === 'function') refs.side.removeChild(refs.cancelBtn);
            refs.cancelAttached = false;
        }
    }

    function ensureDownloadsDetailRoot(body) {
        if (state.downloadsRoot && state.downloadsRoot.parentNode === body) {
            return state.downloadsRoot;
        }
        const root = document.createElement('div');
        if (root.dataset) root.dataset.dlDetailRoot = '1';
        else dlSetAttr(root, 'data-dl-detail-root', '1');

        const kpiGrid = document.createElement('div');
        kpiGrid.className = 'detail-kpi-grid four';
        const kpiDl = createDetailKpiNode('fa-arrow-down', '实时下载');
        const kpiUp = createDetailKpiNode('fa-arrow-up', '实时上传');
        const kpiTotal = createDetailKpiNode('fa-list-check', '任务总数');
        const kpiClients = createDetailKpiNode('fa-server', '在线下载器');
        kpiGrid.appendChild(kpiDl.card);
        kpiGrid.appendChild(kpiUp.card);
        kpiGrid.appendChild(kpiTotal.card);
        kpiGrid.appendChild(kpiClients.card);

        const clientsSection = document.createElement('section');
        clientsSection.className = 'detail-section';
        if (clientsSection.style) clientsSection.style.marginTop = '14px';
        const clientsHead = document.createElement('div');
        clientsHead.className = 'detail-section-head';
        const clientsTitle = document.createElement('h3');
        clientsTitle.className = 'detail-section-title';
        clientsTitle.textContent = '下载器连接状态';
        const clientsNote = document.createElement('span');
        clientsNote.className = 'detail-section-note';
        clientsNote.textContent = '只读探测 · 5 秒缓存';
        clientsHead.appendChild(clientsTitle);
        clientsHead.appendChild(clientsNote);
        const clientsHost = document.createElement('div');
        const clientsList = document.createElement('div');
        clientsList.className = 'detail-dl-clients';
        const clientsEmpty = createDetailEmptyNode('fa-plug', '暂未配置下载器', '前往系统设置「下载器配置」添加 qBittorrent 或 Transmission 后即可查看实时速率');
        clientsSection.appendChild(clientsHead);
        clientsSection.appendChild(clientsHost);

        const splitGrid = document.createElement('div');
        splitGrid.className = 'detail-section-grid equal';

        const tasksSection = document.createElement('section');
        tasksSection.className = 'detail-section';
        const tasksHead = document.createElement('div');
        tasksHead.className = 'detail-section-head';
        const tasksTitle = document.createElement('h3');
        tasksTitle.className = 'detail-section-title';
        tasksTitle.textContent = '活跃与近期任务';
        const tasksNote = document.createElement('span');
        tasksNote.className = 'detail-section-note';
        tasksHead.appendChild(tasksTitle);
        tasksHead.appendChild(tasksNote);
        const tasksHost = document.createElement('div');
        const tasksList = document.createElement('div');
        tasksList.className = 'detail-list';
        const tasksEmpty = createDetailEmptyNode('fa-cloud-arrow-down', '当前暂无活动下载任务', '下载器当前空闲，有新任务后会实时显示');
        tasksSection.appendChild(tasksHead);
        tasksSection.appendChild(tasksHost);

        const historySection = document.createElement('section');
        historySection.className = 'detail-section';
        const historyHead = document.createElement('div');
        historyHead.className = 'detail-section-head';
        const historyTitle = document.createElement('h3');
        historyTitle.className = 'detail-section-title';
        historyTitle.textContent = '115 上传队列';
        const historyNote = document.createElement('span');
        historyNote.className = 'detail-section-note';
        historyHead.appendChild(historyTitle);
        historyHead.appendChild(historyNote);

        const uploadToolbar = document.createElement('div');
        uploadToolbar.className = 'detail-dl-u115-toolbar';
        const uploadStatusSel = document.createElement('select');
        uploadStatusSel.className = 'detail-inline-select';
        dlSetAttr(uploadStatusSel, 'data-dl-u115-status', '1');
        dlSetAttr(uploadStatusSel, 'aria-label', '按 115 上传状态筛选');
        [
            ['', '全部上传状态'],
            ['uploading', '上传中'],
            ['hashing', '校验秒传'],
            ['queued', '排队中'],
            ['completed', '已完成'],
            ['failed', '失败'],
        ].forEach(([val, label]) => {
            const opt = document.createElement('option');
            opt.value = val;
            opt.textContent = label;
            uploadStatusSel.appendChild(opt);
        });
        uploadStatusSel.value = state.downloadsUploadStatus || '';
        uploadStatusSel.addEventListener('change', () => {
            state.downloadsUploadStatus = String(uploadStatusSel.value || '').trim();
            state.downloadsUploadHistoryFp = null;
            refreshDownloadsUploadHistoryOnly().catch(() => {});
        });

        const uploadActions = document.createElement('div');
        uploadActions.className = 'detail-section-controls';
        const uploadScanBtn = document.createElement('button');
        uploadScanBtn.type = 'button';
        uploadScanBtn.className = 'detail-inline-btn';
        dlSetAttr(uploadScanBtn, 'data-dl-u115-scan', '1');
        uploadScanBtn.textContent = '立即扫描';
        uploadScanBtn.addEventListener('click', ev => {
            if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
            scanDashboardUpload115(uploadScanBtn);
        });
        const uploadRefreshBtn = document.createElement('button');
        uploadRefreshBtn.type = 'button';
        uploadRefreshBtn.className = 'detail-inline-btn';
        dlSetAttr(uploadRefreshBtn, 'data-dl-u115-refresh', '1');
        uploadRefreshBtn.textContent = '刷新';
        uploadRefreshBtn.addEventListener('click', ev => {
            if (ev && typeof ev.stopPropagation === 'function') ev.stopPropagation();
            state.downloadsUploadHistoryFp = null;
            refreshDownloadsUploadHistoryOnly().catch(() => {});
        });
        uploadActions.appendChild(uploadScanBtn);
        uploadActions.appendChild(uploadRefreshBtn);
        uploadToolbar.appendChild(uploadStatusSel);
        uploadToolbar.appendChild(uploadActions);

        const uploadHost = document.createElement('div');
        uploadHost.className = 'detail-dl-history-panel';
        dlSetAttr(uploadHost, 'data-dl-history-panel', 'upload115');
        const uploadList = document.createElement('div');
        uploadList.className = 'detail-list';
        const uploadEmpty = createDetailEmptyNode('fa-cloud-arrow-up', '暂无近期 115 上传记录', '开启 115 本地直传后，待上传任务进度与结果会实时显示');

        historySection.appendChild(historyHead);
        historySection.appendChild(uploadToolbar);
        historySection.appendChild(uploadHost);

        splitGrid.appendChild(tasksSection);
        splitGrid.appendChild(historySection);

        const t115Section = document.createElement('section');
        t115Section.className = 'detail-section';
        if (t115Section.style) {
            t115Section.style.marginTop = '14px';
            t115Section.style.display = 'none';
        }
        const t115Head = document.createElement('div');
        t115Head.className = 'detail-section-head';
        const t115Title = document.createElement('h3');
        t115Title.className = 'detail-section-title';
        t115Title.textContent = '近期 115 转存记录';
        const t115Note = document.createElement('span');
        t115Note.className = 'detail-section-note';
        t115Head.appendChild(t115Title);
        t115Head.appendChild(t115Note);
        const t115List = document.createElement('div');
        t115List.className = 'detail-list';
        t115Section.appendChild(t115Head);
        t115Section.appendChild(t115List);

        root.appendChild(kpiGrid);
        root.appendChild(clientsSection);
        root.appendChild(splitGrid);
        root.appendChild(t115Section);

        root._dlDetailRefs = {
            kpiDl,
            kpiUp,
            kpiTotal,
            kpiClients,
            clientsHost,
            clientsList,
            clientsEmpty,
            clientsMode: '',
            tasksNote,
            tasksHost,
            tasksList,
            tasksEmpty,
            tasksMode: '',
            historyNote,
            uploadNoteText: '',
            uploadHost,
            uploadList,
            uploadEmpty,
            uploadMode: '',
            uploadFp: null,
            t115Section,
            t115Note,
            t115List,
            t115Visible: false,
        };

        if (typeof body.replaceChildren === 'function') {
            body.replaceChildren(root);
        } else {
            body.innerHTML = '';
            body.appendChild(root);
        }
        state.downloadsRoot = root;
        return root;
    }

    function setHostMode(host, targetEl, currentMode, nextMode) {
        if (currentMode === nextMode && targetEl.parentNode === host) return nextMode;
        if (typeof host.replaceChildren === 'function') {
            host.replaceChildren(targetEl);
        } else {
            host.innerHTML = '';
            host.appendChild(targetEl);
        }
        return nextMode;
    }

    function patchDownloadsUploadSection(body, summary, historyItems) {
        if (!state.downloadsRoot || state.downloadsRoot.parentNode !== body) return { changed: false };
        const refs = state.downloadsRoot._dlDetailRefs;
        const merged = mergeUpload115Jobs(summary, historyItems, state.downloadsUploadStatus);
        const uFp = computeUpload115ListFingerprint(merged) + '|' + String(state.downloadsUploadStatus || '');
        const activeCount = summary ? finite(summary.active_count) : merged.filter(j => j.status === 'uploading' || j.status === 'hashing').length;
        const queuedCount = summary ? finite(summary.queued_count) : merged.filter(j => j.status === 'queued').length;
        const totalCount = state.downloadsUploadStatus
            ? merged.length
            : (summary && finite(summary.total) > 0 ? finite(summary.total) : merged.length);
        const noteParts = [];
        if (activeCount > 0) noteParts.push(`上传中 ${number(activeCount)}`);
        if (queuedCount > 0) noteParts.push(`排队 ${number(queuedCount)}`);
        noteParts.push(totalCount > 0 ? `共 ${number(totalCount)} 条` : '最新 0 条');
        const nextNote = noteParts.join(' · ');

        if (refs.uploadFp === uFp && refs.uploadNoteText === nextNote && refs.uploadMode) {
            return { changed: false };
        }

        const prevScrollTop = Number(body.scrollTop) || 0;
        const prevScrollLeft = Number(body.scrollLeft) || 0;

        refs.uploadNoteText = nextNote;
        if (merged.length > 0) {
            refs.uploadMode = setHostMode(refs.uploadHost, refs.uploadList, refs.uploadMode, 'list');
            const uSeen = new Map();
            dlReconcile(
                refs.uploadList,
                merged,
                j => dlUpload115Key(j, uSeen),
                createDetailUploadRowNode,
                updateDetailUploadRowNode
            );
        } else {
            const enabled = summary ? Boolean(summary.enabled) : false;
            dlSetText(
                refs.uploadEmpty._dlEmptyRefs.note,
                enabled
                    ? '当前暂无 115 本地直传记录，监控目录检测到新文件后将自动入队'
                    : '前往「系统设置 -> 115 本地直传」启用后，可在此实时追踪上传进度'
            );
            refs.uploadMode = setHostMode(refs.uploadHost, refs.uploadEmpty, refs.uploadMode, 'empty');
        }
        refs.uploadFp = uFp;
        dlSetText(refs.historyNote, nextNote);

        if (body.scrollTop !== prevScrollTop) body.scrollTop = prevScrollTop;
        if (body.scrollLeft !== prevScrollLeft) body.scrollLeft = prevScrollLeft;
        return { changed: true };
    }

    function patchDownloadsDetail(body, rawData) {
        const data = rawData && typeof rawData === 'object' ? rawData : {};
        state.downloadsLastData = data;
        if (data.upload_115 && typeof data.upload_115 === 'object') {
            state.downloadsUploadSummary = data.upload_115;
        }
        const fp = computeDetailDownloadsFingerprint(data);
        const alreadyMounted = state.downloadsMounted && state.downloadsRoot && state.downloadsRoot.parentNode === body;
        if (alreadyMounted && fp === state.downloadsFingerprint) {
            return { changed: false, skipped: true };
        }

        const prevScrollTop = Number(body.scrollTop) || 0;
        const prevScrollLeft = Number(body.scrollLeft) || 0;

        const root = ensureDownloadsDetailRoot(body);
        const refs = root._dlDetailRefs;
        const clients = Array.isArray(data.clients) ? data.clients : [];
        const tasks = Array.isArray(data.tasks) ? data.tasks : [];
        const t115 = data.transfers_115 || { total: 0, recent_24h: 0, items: [] };
        const t115Items = Array.isArray(t115.items) ? t115.items : [];

        dlSetText(refs.kpiDl.valEl, formatSpeedText(data.dl_speed));
        dlSetText(refs.kpiDl.noteEl, `下载中 ${number(data.downloading)} 项`);
        dlSetText(refs.kpiUp.valEl, formatSpeedText(data.up_speed));
        dlSetText(refs.kpiUp.noteEl, `做种中 ${number(data.seeding)} 项`);
        dlSetText(refs.kpiTotal.valEl, number(data.total));
        dlSetText(refs.kpiTotal.noteEl, `暂停 ${number(data.paused)} · 已完成 ${number(data.completed)}`);
        dlSetText(refs.kpiClients.valEl, `${number(data.online_clients)} / ${number(data.configured_clients)}`);
        const u115Summary = data.upload_115 && typeof data.upload_115 === 'object' ? data.upload_115 : null;
        dlSetText(
            refs.kpiClients.noteEl,
            u115Summary
                ? (u115Summary.enabled ? `115 直传近 24h ${number(u115Summary.recent_24h)} 条` : '115 本地直传未开启')
                : `已配置 ${number(data.configured_clients)} 个下载器`
        );

        if (clients.length > 0) {
            refs.clientsMode = setHostMode(refs.clientsHost, refs.clientsList, refs.clientsMode, 'list');
            const cSeen = new Map();
            dlReconcile(refs.clientsList, clients, c => dlClientKey(c, cSeen), createDetailClientNode, updateDetailClientNode);
        } else {
            refs.clientsMode = setHostMode(refs.clientsHost, refs.clientsEmpty, refs.clientsMode, 'empty');
        }

        dlSetText(refs.tasksNote, `Top ${tasks.length}`);
        if (tasks.length > 0) {
            refs.tasksMode = setHostMode(refs.tasksHost, refs.tasksList, refs.tasksMode, 'list');
            const tSeen = new Map();
            dlReconcile(refs.tasksList, tasks, t => dlTaskKey(t, tSeen), createDetailTaskNode, updateDetailTaskNode);
        } else {
            dlSetText(
                refs.tasksEmpty._dlEmptyRefs.note,
                clients.length ? '下载器当前空闲，有新任务后会实时显示' : '配置下载器后将在这里汇总实时下载任务'
            );
            refs.tasksMode = setHostMode(refs.tasksHost, refs.tasksEmpty, refs.tasksMode, 'empty');
        }

        patchDownloadsUploadSection(body, data.upload_115 || state.downloadsUploadSummary, state.downloadsUploadItems);

        if (t115Items.length > 0) {
            dlSetText(refs.t115Note, `近 24h ${number(t115.recent_24h)} · 共 ${number(t115.total)} 条`);
            if (!refs.t115Visible) {
                if (refs.t115Section.style) refs.t115Section.style.display = '';
                refs.t115Visible = true;
            }
            const xSeen = new Map();
            dlReconcile(
                refs.t115List,
                t115Items,
                it => dlT115Key(it, xSeen),
                () => createDetailListRowNode('fa-cloud-arrow-up'),
                updateDetailT115RowNode
            );
        } else if (refs.t115Visible) {
            if (refs.t115Section.style) refs.t115Section.style.display = 'none';
            refs.t115Visible = false;
        }

        if (alreadyMounted) {
            if (body.scrollTop !== prevScrollTop) body.scrollTop = prevScrollTop;
            if (body.scrollLeft !== prevScrollLeft) body.scrollLeft = prevScrollLeft;
        }

        state.downloadsFingerprint = fp;
        state.downloadsMounted = true;
        return { changed: true, skipped: false };
    }

    async function loadDownloadsUpload115History(signal) {
        const params = new URLSearchParams();
        params.set('limit', '20');
        const cleanStatus = String(state.downloadsUploadStatus || '').trim();
        if (cleanStatus) params.set('status', cleanStatus);
        const res = await fetchJSON(`/api/upload115/history?${params.toString()}`, { noCache: true, signal });
        if (!res || res.status === 'error') return null;
        const d = res.data && typeof res.data === 'object' ? res.data : res;
        const items = Array.isArray(d.items) ? d.items : (Array.isArray(res.items) ? res.items : null);
        if (!items) return null;
        return {
            items,
            total: finite(d.total !== undefined ? d.total : res.total),
            activeSummary: d.active_summary || res.active_summary || null,
        };
    }

    async function loadDownloadsData(force, signal) {
        const url = force ? '/api/dashboard/downloads?refresh=1' : '/api/dashboard/downloads';
        const response = await fetchJSON(url, { noCache: true, signal });
        if (!response || response.status !== 'success' || !response.data) {
            throw new Error((response && response.message) || '下载状态暂不可用');
        }
        return response.data;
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
        if (state.abortController) {
            try { state.abortController.abort(); } catch (_) {}
            state.abortController = null;
        }
        const controller = typeof AbortController === 'function' ? new AbortController() : null;
        state.abortController = controller;
        const requestId = ++state.requestId;
        const body = $('dashboard-detail-body');
        const refresh = $('dashboard-detail-refresh');
        if (!body) return;

        const isDownloads = state.kind === 'downloads';
        const hasMountedDownloads = isDownloads && state.downloadsMounted && state.downloadsRoot && state.downloadsRoot.parentNode === body;

        if (!poll && !hasMountedDownloads) {
            body.innerHTML = '<div class="detail-loading"><i></i><i></i><i></i><i></i><i></i><i></i></div>';
        }
        const shouldSpin = !isDownloads || !poll;
        if (shouldSpin) refresh?.querySelector('i')?.classList.add('fa-spin');

        try {
            if (isDownloads) {
                const data = await loadDownloadsData(force, controller ? controller.signal : undefined);
                if (requestId !== state.requestId || state.kind !== 'downloads' || (controller && controller.signal && controller.signal.aborted)) {
                    return;
                }
                const patchRes = patchDownloadsDetail(body, data);
                if (window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.applyData === 'function') {
                    window.DashboardDownloadsOverview.applyData(data);
                }
                dlSetText($('dashboard-detail-updated'), `更新于 ${new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})}`);
                if (data && data.upload_115 && typeof data.upload_115 === 'object') {
                    const summaryFp = JSON.stringify([
                        Boolean(data.upload_115.enabled),
                        finite(data.upload_115.active_count),
                        finite(data.upload_115.queued_count),
                        finite(data.upload_115.speed_bps),
                        finite(data.upload_115.total),
                        finite(data.upload_115.recent_24h),
                    ]);
                    if (patchRes.changed || (!poll && force) || state.downloadsUploadHistoryFp !== summaryFp) {
                        try {
                            const hist = await loadDownloadsUpload115History(controller ? controller.signal : undefined);
                            if (hist && requestId === state.requestId && state.kind === 'downloads' && !(controller && controller.signal && controller.signal.aborted)) {
                                state.downloadsUploadItems = hist.items;
                                state.downloadsUploadHistoryFp = summaryFp;
                                const mergedSummary = Object.assign({}, data.upload_115, {
                                    total: hist.total || finite(data.upload_115.total),
                                    active_count: hist.activeSummary ? finite(hist.activeSummary.active_count) : finite(data.upload_115.active_count),
                                    queued_count: hist.activeSummary ? finite(hist.activeSummary.queued_count) : finite(data.upload_115.queued_count),
                                    active_jobs: hist.activeSummary && Array.isArray(hist.activeSummary.active_jobs) ? hist.activeSummary.active_jobs : data.upload_115.active_jobs,
                                });
                                state.downloadsUploadSummary = mergedSummary;
                                patchDownloadsUploadSection(body, mergedSummary, hist.items);
                            }
                        } catch (_) {
                            // Keep summary-backed upload history silently if /api/upload115/history is temporarily unavailable
                        }
                    }
                }
                return;
            }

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
            dlSetText($('dashboard-detail-updated'), `更新于 ${new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})}`);
        } catch (error) {
            if ((error && error.name === 'AbortError') || requestId !== state.requestId) return;
            if (isDownloads && state.downloadsMounted && state.downloadsRoot && state.downloadsRoot.parentNode === body) {
                return;
            }
            body.innerHTML = empty('fa-triangle-exclamation', '详情加载失败', error.message || '请检查服务连接后重新刷新');
        } finally {
            if (state.abortController === controller) state.abortController = null;
            if (requestId === state.requestId) {
                refresh?.querySelector('i')?.classList.remove('fa-spin');
            }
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
        const reopening = Boolean(state.closeTimer || state.kind);
        clearTimeout(state.closeTimer);
        state.closeTimer = null;
        if (state.abortController) {
            try { state.abortController.abort(); } catch (_) {}
            state.abortController = null;
        }
        $('dashboard-detail-refresh')?.querySelector('i')?.classList.remove('fa-spin');
        const modal = $('dashboard-detail-modal'), panel = $('dashboard-detail-panel');
        state.kind = kind;
        state.period = config.defaultPeriod || '';
        state.source = card;
        state.downloadsFingerprint = null;
        state.downloadsMounted = false;
        state.downloadsRoot = null;
        state.downloadsUploadItems = null;
        state.downloadsUploadStatus = '';
        state.downloadsUploadSummary = null;
        state.downloadsUploadHistoryFp = null;
        state.downloadsLastData = null;
        state.subsPushStatus = '';
        if (kind === 'system') state.samples = [];
        if (!reopening) {
            state.previousFocus = document.activeElement;
            state.bodyOverflow = document.body.style.overflow;
        }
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
        if (kind === 'downloads') {
            const body = $('dashboard-detail-body');
            const cached = window.DashboardDownloadsOverview && typeof window.DashboardDownloadsOverview.getLastData === 'function'
                ? window.DashboardDownloadsOverview.getLastData()
                : null;
            if (cached && body) {
                patchDownloadsDetail(body, cached);
                dlSetText($('dashboard-detail-updated'), `更新于 ${new Date().toLocaleTimeString('zh-CN',{hour:'2-digit',minute:'2-digit'})}`);
                render(false, true);
            } else {
                render(false, false);
            }
        } else {
            render(false, false);
        }
        startPolling();
    }

    function close() {
        const modal = $('dashboard-detail-modal');
        if (!modal || !state.kind) return;
        clearInterval(state.timer); state.timer = null;
        clearTimeout(state.calendarTimer);
        clearTimeout(state.closeTimer);
        if (state.abortController) {
            try { state.abortController.abort(); } catch (_) {}
            state.abortController = null;
        }
        state.requestId += 1;
        $('dashboard-detail-refresh')?.querySelector('i')?.classList.remove('fa-spin');
        state.downloadsFingerprint = null;
        state.downloadsMounted = false;
        state.downloadsRoot = null;
        state.downloadsUploadItems = null;
        state.downloadsUploadStatus = '';
        state.downloadsUploadSummary = null;
        state.downloadsUploadHistoryFp = null;
        state.downloadsLastData = null;
        state.subsPushStatus = '';
        modal.classList.add('is-closing');
        modal.classList.remove('is-visible');
        state.closeTimer = setTimeout(() => {
            state.closeTimer = null;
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
        else if (state.kind === 'downloads') state.timer = setInterval(() => { if (!document.hidden) render(true, true); }, 10000);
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
            const pushRefresh = target && typeof target.closest === 'function' ? target.closest('[data-detail-push-refresh]') : null;
            if (pushRefresh) {
                refreshDetailSubscriptionsPushHistory().catch(() => {});
                return;
            }
            const subsRetryBtn = target && typeof target.closest === 'function' ? target.closest('[data-detail-subs-u115-retry]') : null;
            if (subsRetryBtn) {
                const jobId = Number(subsRetryBtn.getAttribute('data-detail-subs-u115-retry') || 0);
                if (jobId > 0) retryDashboardUploadJob(jobId, subsRetryBtn);
                return;
            }
            const card = target && typeof target.closest === 'function' ? target.closest('[data-detail-library-id]') : null;
            if (card && card.dataset.detailLibraryId && typeof jumpToLibrary === 'function') jumpToLibrary(card.dataset.detailLibraryId);
        });
        $('dashboard-detail-body')?.addEventListener('change', event => {
            const target = event.target;
            if (target && typeof target.hasAttribute === 'function' && target.hasAttribute('data-detail-push-status')) {
                refreshDetailSubscriptionsPushHistory(target.value).catch(() => {});
            }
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
        applyDeepLinkOnInit();
    }

    function resolveDeepLinkTarget(searchStr, hashStr) {
        let detailParam = '';
        try {
            if (searchStr) {
                const params = new URLSearchParams(searchStr);
                detailParam = String(params.get('detail') || '').trim().toLowerCase();
            }
        } catch (_) {}
        const cleanHash = String(hashStr || '').replace(/^#/, '').trim().toLowerCase();
        if (detailParam === 'subscriptions' || cleanHash === 'push-history' || cleanHash === 'history') {
            return { kind: 'subscriptions', subView: 'history' };
        }
        if (detailParam === 'downloads' || cleanHash === 'upload115' || cleanHash === 'upload-queue') {
            return { kind: 'downloads', subView: 'upload115' };
        }
        return null;
    }

    function applyDeepLinkOnInit() {
        const searchStr = typeof window !== 'undefined' && window.location && typeof window.location.search === 'string' ? window.location.search : '';
        const hashStr = typeof window !== 'undefined' && window.location && typeof window.location.hash === 'string' ? window.location.hash : '';
        const target = resolveDeepLinkTarget(searchStr, hashStr);
        if (!target) return;
        if (target.kind === 'subscriptions' && target.subView === 'history' && typeof window.switchSubsCardView === 'function') {
            window.switchSubsCardView('history');
        }
        if (target.kind === 'downloads' && target.subView === 'upload115' && typeof window.switchDownloadsCardView === 'function') {
            window.switchDownloadsCardView('upload115');
        }
        const cards = typeof document.querySelectorAll === 'function' ? Array.from(document.querySelectorAll('[data-dashboard-detail]')) : [];
        const card = cards.find(c => c && c.dataset && c.dataset.dashboardDetail === target.kind);
        if (card) {
            open(target.kind, card);
        }
    }

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', init, {once:true});
    else init();
    window.openDashboardDetail = open;
    window.closeDashboardDetail = close;
    window.resolveDashboardDeepLink = resolveDeepLinkTarget;
    window.DashboardDetailSubscriptions = {
        refreshPushHistory: refreshDetailSubscriptionsPushHistory,
        setPushStatusFilter(status) {
            state.subsPushStatus = String(status || '').trim();
            return refreshDetailSubscriptionsPushHistory(state.subsPushStatus);
        },
        getPushStatusFilter: () => state.subsPushStatus,
        ptPushStatusMeta,
    };
    window.DashboardDetailDownloads = {
        retryUploadJob: retryDashboardUploadJob,
        cancelUploadJob: cancelDashboardUploadJob,
        scanUpload115: scanDashboardUpload115,
        refreshUploadHistory: refreshDownloadsUploadHistoryOnly,
        setUploadStatusFilter(status) {
            state.downloadsUploadStatus = String(status || '').trim();
            state.downloadsUploadHistoryFp = null;
            return refreshDownloadsUploadHistoryOnly();
        },
        getUploadStatusFilter: () => state.downloadsUploadStatus,
        redactUploadErrorText,
    };
})();
