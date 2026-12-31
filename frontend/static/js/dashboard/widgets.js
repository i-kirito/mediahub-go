/**
 * dashboard/widgets.js
 * 所有 widget 数据请求 + DOM 渲染
 * 使用 escapeHtml() 防 XSS,使用 fetchJSON() 统一请求
 */

/* ---- 全局配置(由模板注入) ---- */
let embyBaseUrl = '';
let embyServerId = '';
function setEmbyConfig(url, serverId) { embyBaseUrl = window.EmbyLinks.base; embyServerId = serverId || window.EmbyLinks.serverId; }

/* 首页卡片缩略图：降低公网首屏海报体积（后端仅对带参请求缩图）。 */
const HOME_THUMB_PARAMS = 'w=240&q=70';
function withHomeThumb(url) {
    return url + (url.includes('?') ? '&' : '?') + HOME_THUMB_PARAMS;
}

const SAFE_WIDGET_EMBY_ID_RE = /^[A-Za-z0-9_.-]{1,128}$/;
const SAFE_WIDGET_TMDB_FILE_RE = /^\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$/i;
const SAFE_WIDGET_TMDB_ABS_RE = /^https?:\/\/image\.tmdb\.org(?::443)?\/t\/p\/[A-Za-z0-9_]{1,24}(\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp))$/i;
const SAFE_WIDGET_FBZ_IMG_RE = /^\/Items\/([A-Za-z0-9_.-]{1,128})\/Images\/Primary(?:[/?].*)?$/i;
const SAFE_WIDGET_PROXY_IMG_RE = /^\/api\/proxy\/image\/([A-Za-z0-9_.-]{1,128})\/primary$/i;
const SAFE_WIDGET_STATIC_ASSET_RE = /^\/static\/[A-Za-z0-9_./-]+\.(?:png|jpg|jpeg|webp|svg|ico)$/i;
const SAFE_WIDGET_DOUBAN_HOST_RE = /^img[1-9]\.doubanio\.com$/;
const SAFE_WIDGET_DOUBAN_PATH_RE = /^\/view\/photo\/[A-Za-z0-9_-]{1,40}\/public\/p[0-9]{4,16}\.(?:jpg|jpeg|png|webp)$/i;
const SAFE_WIDGET_BGM_PATH_RE = /^\/pic\/cover\/[lcmsg]\/[0-9a-f]{2}\/[0-9a-f]{2}\/[A-Za-z0-9_-]{4,80}\.(?:jpg|jpeg|png|webp)$/i;

function isSafeWidgetItemId(value) {
    if (value === null || value === undefined || typeof value === 'boolean') return false;
    const id = String(value).trim();
    if (!id || id === '0' || id === '.' || id === '..' || id.includes('..')) return false;
    return SAFE_WIDGET_EMBY_ID_RE.test(id);
}

function normalizeWidgetExternalPosterUrl(rawUrl) {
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
        if (authority === 'lain.bgm.tv' && SAFE_WIDGET_BGM_PATH_RE.test(pathname)) {
            return `https://${authority}${pathname}`;
        }
        return '';
    }
    if (authority.endsWith(':443')) authority = authority.slice(0, -4);
    if (!authority || authority.includes(':')) return '';
    if (SAFE_WIDGET_DOUBAN_HOST_RE.test(authority) && SAFE_WIDGET_DOUBAN_PATH_RE.test(pathname)) {
        return `https://${authority}${pathname}`;
    }
    if (authority === 'lain.bgm.tv' && SAFE_WIDGET_BGM_PATH_RE.test(pathname)) {
        return `https://${authority}${pathname}`;
    }
    return '';
}

function resolveWidgetPosterFallback(rawPath, size = 'w185') {
    const s = String(rawPath == null ? '' : rawPath).trim();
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
        const imgMatch = SAFE_WIDGET_PROXY_IMG_RE.exec(pathname);
        if (imgMatch) {
            if (!isSafeWidgetItemId(imgMatch[1])) return '';
            const base = `/api/proxy/image/${encodeURIComponent(imgMatch[1])}/primary`;
            if (qIdx === -1) return base;
            const keys = [...parsed.searchParams.keys()];
            if (keys.length === 1 && keys[0] === 'v') {
                const v = String(parsed.searchParams.get('v') || '').trim();
                if (isSafeWidgetItemId(v)) return `${base}?v=${encodeURIComponent(v)}`;
            }
            return '';
        }
        if (pathname === '/api/proxy/tmdb_poster') {
            const p = String(parsed.searchParams.get('path') || '').trim();
            if (SAFE_WIDGET_TMDB_FILE_RE.test(p)) {
                return `/api/proxy/tmdb_poster?path=${encodeURIComponent(p)}&size=${encodeURIComponent(safeSize)}`;
            }
            return '';
        }
        if (pathname === '/api/proxy/external_poster') {
            const extUrl = normalizeWidgetExternalPosterUrl(parsed.searchParams.get('url') || '');
            if (extUrl) {
                return `/api/proxy/external_poster?url=${encodeURIComponent(extUrl)}`;
            }
            return '';
        }
        if (pathname.startsWith('/static/')) {
            if (qIdx !== -1 || parsed.search) return '';
            if (SAFE_WIDGET_STATIC_ASSET_RE.test(pathname)) return pathname;
            return '';
        }
        return '';
    }
    const fbzRel = SAFE_WIDGET_FBZ_IMG_RE.exec(s);
    if (fbzRel) {
        if (!isSafeWidgetItemId(fbzRel[1])) return '';
        return `/api/proxy/image/${encodeURIComponent(fbzRel[1])}/primary`;
    }
    if (SAFE_WIDGET_TMDB_FILE_RE.test(s)) {
        return `/api/proxy/tmdb_poster?path=${encodeURIComponent(s)}&size=${encodeURIComponent(safeSize)}`;
    }
    const tmdbAbs = SAFE_WIDGET_TMDB_ABS_RE.exec(s);
    if (tmdbAbs) {
        return `/api/proxy/tmdb_poster?path=${encodeURIComponent(tmdbAbs[1])}&size=${encodeURIComponent(safeSize)}`;
    }
    const extUrl = normalizeWidgetExternalPosterUrl(s);
    if (extUrl) {
        return `/api/proxy/external_poster?url=${encodeURIComponent(extUrl)}`;
    }
    if (s.startsWith('http://') || s.startsWith('https://')) {
        try {
            const parsed = new URL(s);
            const fbzAbs = SAFE_WIDGET_FBZ_IMG_RE.exec(parsed.pathname);
            if (fbzAbs && isSafeWidgetItemId(fbzAbs[1])) {
                return `/api/proxy/image/${encodeURIComponent(fbzAbs[1])}/primary`;
            }
        } catch (_) {}
    }
    return '';
}

/* ---- 导航跳转 ---- */
function isSafeLibraryOpenUrl(urlValue) {
    const raw = String(urlValue || '').trim();
    if (!raw || /^\/api\/library\/open\/\.\.?(?:$|\?)/.test(raw)) return false;
    return /^\/api\/library\/open\/[A-Za-z0-9._~%!$'()*+-]+(?:\?[A-Za-z0-9._~+*%&=-]*)?$/.test(raw);
}

function extractFbzUrlRoute(urlValue) {
    const raw = String(urlValue || '').trim();
    if (!raw) return null;
    try {
        const baseOrigin = (window.EmbyLinks && window.EmbyLinks.base)
            || (typeof location !== 'undefined' && location && location.origin)
            || 'https://localhost';
        const parsed = new URL(raw, baseOrigin + '/');
        if (!['http:', 'https:'].includes(parsed.protocol) || parsed.username || parsed.password) return null;
        const m = parsed.pathname.match(/^\/(movie|tv|collection|album|book|library)\/([^/?#]+)\/?$/i);
        if (!m) return null;
        return { kind: m[1].toLowerCase(), id: decodeURIComponent(m[2]) };
    } catch (_) {
        return null;
    }
}

function jumpToEmby(itemId, mediaType, itemUrl) {
    if (!embyBaseUrl) {
        const label = (window.EmbyLinks && window.EmbyLinks.serverLabel) || 'Emby';
        showToast('warning', `无法打开 ${label}`, `请先在系统设置中配置 ${label} 地址`);
        return;
    }
    const rawUrl = String(itemUrl || '').trim();
    if (rawUrl) {
        if (isSafeLibraryOpenUrl(rawUrl)) {
            window.open(rawUrl, '_blank', 'noopener,noreferrer');
            return;
        }
        if (window.EmbyLinks && typeof window.EmbyLinks.fromUrl === 'function') {
            const resolved = window.EmbyLinks.fromUrl(rawUrl, itemId, mediaType);
            if (resolved && resolved !== '#') {
                window.open(resolved, '_blank', 'noopener,noreferrer');
                return;
            }
        }
    }
    const cleanId = String(itemId || '').trim();
    if (cleanId) {
        window.EmbyLinks.openItem(cleanId, embyServerId, mediaType);
    }
}
function jumpToLibrary(libraryId) {
    if (!embyBaseUrl) return;
    window.EmbyLinks.openLibrary(libraryId, embyServerId);
}
function jumpToUserInsight(userId) { window.location.href = `/details?uid=${userId}`; }

/* ---- 订阅概览 & 下载概览格式化工具 ---- */
function formatDashBytes(bytes) {
    const n = Number(bytes);
    if (!Number.isFinite(n) || n <= 0) return '0 B';
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    let val = n;
    let idx = 0;
    while (val >= 1024 && idx < units.length - 1) {
        val /= 1024;
        idx++;
    }
    return `${val >= 100 || idx === 0 ? val.toFixed(0) : val.toFixed(1)} ${units[idx]}`;
}

function formatDashSpeed(bytesPerSec) {
    return `${formatDashBytes(bytesPerSec)}/s`;
}

function formatDashPushBadge(status, dryRun) {
    const s = String(status || '').toLowerCase();
    if (s === 'pushed' && !dryRun) return { label: '已推送', cls: 'is-emerald' };
    if (s === 'would_push' || dryRun) return { label: '模拟命中', cls: 'is-indigo' };
    if (s === 'failed') return { label: '失败', cls: 'is-rose' };
    if (s === 'skipped_in_library') return { label: '已入库跳过', cls: 'is-sky' };
    if (s === 'skipped_cloud') return { label: '网盘优先', cls: 'is-indigo' };
    if (s === 'skipped_duplicate') return { label: '已跳过重复', cls: 'is-neutral' };
    return { label: status || '记录', cls: 'is-neutral' };
}

function redactDashUploadSecrets(raw) {
    const text = String(raw == null ? '' : raw).trim();
    if (!text) return '';
    return text
        .replace(/(Authorization\s*[:=]\s*Bearer\s+|Bearer\s+)[^\s,;]+/gi, '$1***')
        .replace(/(UID|CID|SEID|KID)=([^;\s]+)/gi, '$1=***')
        .replace(/(Authorization|Bearer|SecurityToken|OSSAccessKeyId|Signature|AccessKeyId|AccessKeySecret|Cookie)\s*[:=]\s*[^\s,;]+/gi, '$1=***')
        .replace(/([?&](?:token|key|secret|signature|cookie)=)[^&\s]+/gi, '$1***');
}

function readDashCSRFCookie() {
    try {
        const cookie = document && document.cookie ? String(document.cookie) : '';
        const match = cookie.match(/(?:^|;\s*)ep_csrf=([^;]+)/);
        return match ? decodeURIComponent(match[1]) : '';
    } catch (_) {
        return '';
    }
}

function formatDashShortTime(iso) {
    if (!iso) return '';
    const d = new Date(iso);
    if (Number.isNaN(d.getTime())) return String(iso).slice(5, 16).replace('T', ' ');
    return d.toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
}

function formatDashUpload115Meta(job) {
    const j = job && typeof job === 'object' ? job : {};
    const st = String(j.status || '').trim().toLowerCase();
    const mode = String(j.upload_mode || '').trim().toLowerCase();
    const pct = Math.max(0, Math.min(100, Math.round((Number(j.progress_percent) || 0) * 10) / 10));
    if (st === 'queued') return { label: '排队中', cls: 'is-amber', pct };
    if (st === 'hashing') return { label: '校验秒传', cls: 'is-indigo', pct: Math.max(8, pct) };
    if (st === 'uploading') {
        const pctTxt = `${pct.toFixed(pct >= 100 ? 0 : 1)}%`;
        const spd = Number(j.speed_bps) > 0 ? ` · ${formatDashSpeed(j.speed_bps)}` : '';
        return { label: `上传中 ${pctTxt}${spd}`, cls: 'is-sky', pct };
    }
    if (st === 'completed') {
        return { label: mode === 'rapid' ? '秒传完成' : '上传完成', cls: 'is-emerald', pct: 100 };
    }
    if (st === 'failed') return { label: '失败', cls: 'is-rose', pct };
    if (st === 'skipped') return { label: '已跳过', cls: 'is-neutral', pct };
    return { label: st || '待处理', cls: 'is-neutral', pct };
}

/* ---- 智能解析种子标题与规格微标签 ---- */
const TORRENT_EXT_RE = /\.(?:mkv|mp4|avi|ts|m2ts|iso|rmvb|mov|wmv)$/i;
const TORRENT_LEADING_BRACKET_RE = /^[\s]*[\[【]([^\]】]+)[\]】][\s._-]*/;
const TORRENT_TAG_ONLY_RE = /^(?:4k|uhd|hdr\d*\+?|dv|dovi|1080[pi]|720p|2160p|bd|bdrip|web-?dl|h\.?26[45]|x26[45]|hevc|aac|flac|中字|双语|国语|粤语|简繁|繁简|完结|全集|合集|动画|电影|剧集|无水印|高码|高码率|特效字幕|内封|外挂)$/i;
const TORRENT_SEASON_RE = /(?:^|[\s._\-\[\(（])(S\d{1,2}(?:E\d{1,3}(?:-E?\d{1,3})?|-S\d{1,2})?)(?=$|[\s._\-\]\)）])/i;
const TORRENT_CN_SEASON_RE = /第\s*(\d{1,2})\s*季/;
const TORRENT_RES_RE = /(?:^|[\s._\-\[\(（])(2160p|4K|UHD|1080[pi]|720p)(?=$|[\s._\-\]\)）])/i;
const TORRENT_DV_RE = /(?:^|[\s._\-\[\(（])(DoVi|DV|Dolby[\s._-]?Vision)(?=$|[\s._\-\]\)）])/i;
const TORRENT_HDR_RE = /(?:^|[\s._\-\[\(（])(HDR10\+|HDR10|HDR)(?=$|[\s._\-\]\)）])/i;
const TORRENT_YEAR_RE = /(?:^|[\s._\-\[\(（])((?:19|20)\d{2})(?=$|[\s._\-\]\)）])/;
const TORRENT_CUTOFF_RE = /(?:^|[\s._\-\[\(（])(?:S\d{1,2}(?:E\d{1,3}(?:-E?\d{1,3})?|-S\d{1,2})?|Season[\s._-]?\d{1,2}|EP?\d{1,3}(?:-E?P?\d{1,3})?|Complete|2160p|1080[pi]|720p|4K|UHD|WEB-?DL|WEBRip|Blu-?Ray|BDRip|REMUX|HDTV|DVDRip|H\.?26[45]|x26[45]|HEVC|AV1|AAC\d*\.?\d*|DDP\d*\.?\d*|TrueHD|Atmos|DTS|FLAC|HDR10\+?|HDR|DoVi|DV|\d{2,3}FPS|10bit|8bit|friDay|DSNP|ATVP|AMZN|HMAX|NF|Baha|B-Global|MYTVSUPER|KKTV|WeTV|Youku|MGTV|IQ)(?=$|[\s._\-\]\)）])/i;
const TORRENT_CJK_RE = /[\u3400-\u9fff\uf900-\ufaff]/;
const TORRENT_ROMAN_SUFFIX_RE = /^(?:I{1,3}|IV|V|VI{0,3}|IX|X|SP|OVA|OAD|PV|MV)$/i;

function parseTorrentDisplay(rawName) {
    const raw = String(rawName == null ? '' : rawName).trim();
    if (!raw) return { title: '未命名任务', badges: [], raw: '' };

    const stripped = raw.replace(TORRENT_EXT_RE, '').trim();

    let seasonBadge = '';
    const seasonMatch = stripped.match(TORRENT_SEASON_RE);
    if (seasonMatch) {
        seasonBadge = seasonMatch[1].toUpperCase();
    } else {
        const cnSeason = stripped.match(TORRENT_CN_SEASON_RE);
        if (cnSeason) {
            seasonBadge = `S${String(Number(cnSeason[1])).padStart(2, '0')}`;
        }
    }

    let resBadge = '';
    const resMatch = stripped.match(TORRENT_RES_RE);
    if (resMatch) {
        const token = resMatch[1].toLowerCase();
        if (token === '2160p' || token === '4k' || token === 'uhd') resBadge = '4K';
        else if (token === '1080p' || token === '1080i') resBadge = '1080p';
        else if (token === '720p') resBadge = '720p';
    }

    let rangeBadge = '';
    if (TORRENT_DV_RE.test(stripped)) rangeBadge = 'DV';
    else if (TORRENT_HDR_RE.test(stripped)) rangeBadge = 'HDR';

    let yearBadge = '';
    const yearMatch = stripped.match(TORRENT_YEAR_RE);
    if (yearMatch) yearBadge = yearMatch[1];

    const badges = [];
    if (seasonBadge) {
        badges.push(seasonBadge);
        if (resBadge) badges.push(resBadge);
        else if (rangeBadge) badges.push(rangeBadge);
    } else if (resBadge) {
        if (rangeBadge) {
            badges.push(resBadge, rangeBadge);
        } else if (yearBadge) {
            badges.push(yearBadge, resBadge);
        } else {
            badges.push(resBadge);
        }
    } else {
        if (yearBadge) badges.push(yearBadge);
        if (rangeBadge && badges.length < 2) badges.push(rangeBadge);
    }

    let working = stripped;
    // Unwrap leading bracketed CJK title (e.g. [我独自生活].Home.Alone...) or drop pure tag brackets.
    for (let guard = 0; guard < 3; guard++) {
        const bm = working.match(TORRENT_LEADING_BRACKET_RE);
        if (!bm) break;
        const inner = bm[1].trim();
        const rest = working.slice(bm[0].length).trim();
        if (!rest) {
            working = inner;
            break;
        }
        if (TORRENT_TAG_ONLY_RE.test(inner)) {
            working = rest;
            continue;
        }
        if (TORRENT_CJK_RE.test(inner)) {
            working = `${inner} ${rest}`;
            break;
        }
        break;
    }

    // Find earliest technical / year cutoff position after index 0.
    let cutIndex = working.length;
    const techMatch = TORRENT_CUTOFF_RE.exec(working);
    if (techMatch && techMatch.index > 0 && techMatch.index < cutIndex) {
        cutIndex = techMatch.index;
    }
    const yrExec = TORRENT_YEAR_RE.exec(working);
    if (yrExec && yrExec.index > 0 && yrExec.index < cutIndex) {
        cutIndex = yrExec.index;
    }

    let title = working.slice(0, cutIndex);
    title = title.replace(/[._]+/g, ' ').replace(/\s+/g, ' ').trim();
    title = title.replace(/[\s\-·:：(\[【]+$/, '').trim();

    // Remove trailing pure-Latin English alias after a CJK title (e.g. "流星幻剑 Meteor Magic Sword" -> "流星幻剑").
    if (TORRENT_CJK_RE.test(title)) {
        const trailingLatin = title.match(/^(.+[\u3400-\u9fff\uf900-\ufaff\d])\s+([A-Za-z][A-Za-z0-9\s'&:!?,.-]+)$/);
        if (trailingLatin) {
            const cjkPrefix = trailingLatin[1].trim();
            const latinTail = trailingLatin[2].trim();
            const cjkCount = (cjkPrefix.match(/[\u3400-\u9fff\uf900-\ufaff]/g) || []).length;
            const latinLetterCount = (latinTail.match(/[A-Za-z]/g) || []).length;
            if (cjkCount >= 2 && latinLetterCount >= 3 && !TORRENT_ROMAN_SUFFIX_RE.test(latinTail)) {
                title = cjkPrefix;
            }
        }
    }

    if (!title) title = raw;
    return { title, badges: badges.slice(0, 2), raw };
}
window.parseTorrentDisplay = parseTorrentDisplay;

/* ---- 订阅概览卡片 ---- */
async function fetchSubscriptionsOverview() {
    const listEl = document.getElementById('subs-overview-list');
    if (!listEl) return;
    const setText = (id, val) => {
        const el = document.getElementById(id);
        if (el) el.textContent = String(val);
    };
    try {
        const json = await fetchJSON('/api/dashboard/subscriptions', { noCache: true, signal: getDashboardSignal() });
        if (!json || json.status !== 'success' || !json.data) {
            listEl.innerHTML = '<div class="dash-bento-empty"><span>订阅数据暂不可用</span></div>';
            return;
        }
        const d = json.data;
        const active = Number(d.active) || 0;
        const total = Number(d.total) || 0;
        const movies = Number(d.movies) || 0;
        const tv = Number(d.tv) || 0;
        const sitesEnabled = Number(d.pt_sites_enabled) || 0;
        const sitesTotal = Number(d.pt_sites_total) || 0;

        setText('subs-kpi-active', active);
        setText('subs-kpi-total', total);

        const splitEl = document.getElementById('subs-kpi-split');
        if (splitEl) {
            splitEl.innerHTML = `${movies}<span class="dash-kpi-sep">/</span>${tv}`;
        }
        const sitesEl = document.getElementById('subs-kpi-sites');
        if (sitesEl) {
            sitesEl.innerHTML = `${sitesEnabled}<span class="dash-kpi-sep">/</span>${sitesTotal}`;
            sitesEl.classList.toggle('is-emerald', sitesEnabled > 0);
        }
        const sitesTile = document.getElementById('subs-kpi-sites-tile');
        if (sitesTile) {
            sitesTile.classList.toggle('is-emerald', sitesEnabled > 0);
            sitesTile.classList.toggle('is-neutral', sitesEnabled <= 0);
        }

        const pill = document.getElementById('subs-pt-pill');
        if (pill) {
            if (d.pt_rss_enabled) {
                pill.textContent = 'RSS 运行中';
                pill.className = 'dash-bento-pill is-emerald';
            } else {
                pill.textContent = 'RSS 待开启';
                pill.className = 'dash-bento-pill is-neutral';
            }
        }

        const gapPill = document.getElementById('subs-gap-pill');
        if (gapPill) {
            const gapSeries = Number(d.gap_series_count) || 0;
            const gapEpisodes = Number(d.gap_missing_episodes) || 0;
            const gapAuto = Boolean(d.gap_autofill_enabled);
            if (gapSeries > 0 || gapAuto) {
                gapPill.textContent = gapSeries > 0
                    ? `缺集 ${gapSeries} 部/${gapEpisodes} 集${gapAuto ? ' · 自动补' : ''}`
                    : '自动补集已开';
                gapPill.className = `dash-bento-pill ${gapSeries > 0 ? 'is-amber' : 'is-emerald'}`;
                gapPill.classList.remove('hidden');
            } else {
                gapPill.textContent = '';
                gapPill.classList.add('hidden');
            }
        }

        const subs = Array.isArray(d.subscriptions) ? d.subscriptions : [];
        const pushes = Array.isArray(d.pt_pushes) ? d.pt_pushes : [];

        if (subs.length > 0) {
            const cardsHtml = subs.slice(0, 6).map(item => {
                const isTV = String(item.media_type || '').toLowerCase() === 'tv';
                const seasonNum = Number(item.season) || 0;
                const yearNum = Number(item.year) || 0;
                const totalEps = Number(item.total_episodes) || 0;
                const dlEps = item.downloaded_episodes !== undefined && item.downloaded_episodes !== null && Number.isFinite(Number(item.downloaded_episodes))
                    ? Math.max(0, Number(item.downloaded_episodes))
                    : 0;
                const metaParts = [];
                if (isTV) {
                    metaParts.push(seasonNum > 0 ? `剧集 S${String(seasonNum).padStart(2, '0')}` : '剧集');
                } else {
                    metaParts.push('电影');
                }
                if (yearNum > 0) metaParts.push(String(yearNum));

                const epPillHtml = isTV && totalEps > 0
                    ? `<span class="dash-sub-ep-pill font-mono${dlEps > 0 ? ' is-progress' : ''}">${dlEps}/${totalEps}</span>`
                    : '';
                const epPct = isTV && totalEps > 0 && dlEps > 0
                    ? Math.max(4, Math.min(100, Math.round((dlEps / totalEps) * 100)))
                    : 0;
                const epProgressHtml = epPct > 0
                    ? `<span class="dash-sub-progress" aria-hidden="true"><i style="width:${epPct}%"></i></span>`
                    : '';

                const rawPoster = (typeof item.poster_url === 'string' && item.poster_url.trim())
                    ? item.poster_url.trim()
                    : (typeof item.poster_path === 'string' ? item.poster_path.trim() : '');
                let posterSrc = '';
                if (typeof window.resolveDashboardPosterUrl === 'function') {
                    posterSrc = window.resolveDashboardPosterUrl(rawPoster, 'w185');
                } else {
                    posterSrc = resolveWidgetPosterFallback(rawPoster, 'w185');
                }
                const posterImg = posterSrc
                    ? `<img src="${escapeHtml(posterSrc)}" loading="lazy" decoding="async" alt="" onerror="this.onerror=null;this.remove()">`
                    : '';
                const titleText = item.title || '未命名订阅';

                return `<div class="dash-sub-card">
                    <div class="dash-sub-poster ${isTV ? 'is-tv' : 'is-movie'}">
                        <i class="fa-solid ${isTV ? 'fa-tv' : 'fa-film'}" aria-hidden="true"></i>
                        ${posterImg}
                    </div>
                    <div class="dash-sub-main">
                        <div class="dash-sub-title" title="${escapeHtml(titleText)}">${escapeHtml(titleText)}</div>
                        <div class="dash-sub-meta">${escapeHtml(metaParts.join(' · '))}</div>
                    </div>
                    ${epPillHtml}
                    ${epProgressHtml}
                </div>`;
            }).join('');
            listEl.innerHTML = `<div class="dash-subs-grid">${cardsHtml}</div>`;
        } else if (pushes.length > 0) {
            listEl.innerHTML = pushes.slice(0, 4).map(hit => {
                const badge = formatDashPushBadge(hit.status, Boolean(hit.dry_run));
                return `<div class="dash-bento-row">
                    <span class="dash-bento-row-dot is-emerald"></span>
                    <span class="dash-bento-row-title">${escapeHtml(hit.title || '未命名种子')}</span>
                    <span class="dash-bento-chip is-neutral">${escapeHtml(hit.site_name || 'PT')}</span>
                    <span class="dash-bento-chip ${badge.cls}">${escapeHtml(badge.label)}</span>
                </div>`;
            }).join('');
        } else {
            listEl.innerHTML = '<div class="dash-bento-empty"><i class="fa-solid fa-rss"></i><span>暂无活跃订阅，点击右上角前往订阅中心</span></div>';
        }
        if (_subsCardState.view === 'history') {
            fetchDashboardPushHistory(false).catch(() => {});
        }
    } catch (e) {
        if (e && e.name !== 'AbortError') {
            listEl.innerHTML = '<div class="dash-bento-empty"><span>订阅概览加载失败</span></div>';
        }
    }
}

/* ---- 订阅概览卡片内嵌「推送历史」子视图 ---- */
const _subsCardState = {
    view: 'active',
    items: [],
    loaded: false,
    seq: 0,
};

function renderDashboardPushHistoryList(items) {
    const listEl = document.getElementById('subs-history-list');
    if (!listEl) return;
    const rows = Array.isArray(items) ? items : [];
    if (!rows.length) {
        listEl.innerHTML = '<div class="dash-bento-empty"><i class="fa-solid fa-clock-rotate-left"></i><span>暂无符合条件的推送记录</span></div>';
        return;
    }
    listEl.innerHTML = rows.slice(0, 12).map(hit => {
        const badge = formatDashPushBadge(hit.status, Boolean(hit.dry_run));
        const rawTitle = hit.torrent_title || hit.title || '未命名种子';
        const parsed = parseTorrentDisplay(rawTitle);
        const epTxt = Number(hit.season) > 0
            ? `S${String(Number(hit.season)).padStart(2, '0')}${Number(hit.episode) > 0 ? `E${String(Number(hit.episode)).padStart(2, '0')}` : ''}`
            : '';
        const metaParts = [hit.site_name || 'PT'];
        if (epTxt) metaParts.push(epTxt);
        if (Number(hit.size_bytes) > 0) metaParts.push(formatDashBytes(hit.size_bytes));
        const ts = formatDashShortTime(hit.created_at);
        if (ts) metaParts.push(ts);
        const uj = hit.upload_job && typeof hit.upload_job === 'object' ? hit.upload_job : null;
        const ujChip = uj
            ? `<span class="dash-bento-chip ${formatDashUpload115Meta(uj).cls}">${escapeHtml(formatDashUpload115Meta(uj).label)}</span>`
            : '';
        return `<div class="dash-hist-row" title="${escapeHtml(rawTitle)}">
            <div class="dash-hist-row-head">
                <span class="dash-bento-row-title">${escapeHtml(parsed.title || rawTitle)}</span>
                <span class="dash-bento-chip ${badge.cls}">${escapeHtml(badge.label)}</span>
                ${ujChip}
            </div>
            <div class="dash-hist-row-meta">
                <span>${escapeHtml(metaParts.join(' · '))}</span>
                ${hit.message ? `<span class="dash-hist-row-msg" title="${escapeHtml(redactDashUploadSecrets(hit.message))}">${escapeHtml(redactDashUploadSecrets(hit.message))}</span>` : ''}
            </div>
        </div>`;
    }).join('');
}

async function fetchDashboardPushHistory(force = false) {
    const listEl = document.getElementById('subs-history-list');
    if (!listEl) return [];
    const reqSeq = ++_subsCardState.seq;
    const statusSel = document.getElementById('dash-subs-hist-status');
    const status = statusSel ? String(statusSel.value || '').trim() : '';
    const params = new URLSearchParams();
    params.set('page', '1');
    params.set('page_size', '20');
    if (status) params.set('status', status);
    try {
        const res = await fetchJSON(`/api/subscription-center/pt/history?${params.toString()}`, {
            noCache: true,
            signal: typeof getDashboardSignal === 'function' ? getDashboardSignal() : undefined,
        });
        if (reqSeq !== _subsCardState.seq) return _subsCardState.items;
        const d = (res && res.data && typeof res.data === 'object') ? res.data : (res || {});
        const items = Array.isArray(d.items) ? d.items : [];
        _subsCardState.items = items;
        _subsCardState.loaded = true;
        renderDashboardPushHistoryList(items);
        return items;
    } catch (e) {
        if (e && e.name === 'AbortError') return _subsCardState.items;
        if (reqSeq === _subsCardState.seq && !_subsCardState.loaded) {
            listEl.innerHTML = '<div class="dash-bento-empty"><span>推送历史加载失败</span></div>';
        }
        return _subsCardState.items;
    }
}

function refreshDashboardPushHistory(event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const icon = document.getElementById('dash-subs-hist-refresh-icon');
    if (icon && icon.classList) icon.classList.add('fa-spin');
    return fetchDashboardPushHistory(true).finally(() => {
        setTimeout(() => {
            if (icon && icon.classList) icon.classList.remove('fa-spin');
        }, 300);
    });
}

function switchSubsCardView(view, event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const next = view === 'history' ? 'history' : 'active';
    _subsCardState.view = next;
    const isHistory = next === 'history';
    if (document && typeof document.querySelectorAll === 'function') {
        document.querySelectorAll('[data-subs-view]').forEach(btn => {
            const active = btn.getAttribute('data-subs-view') === next;
            if (btn.classList) btn.classList.toggle('is-active', active);
            if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-selected', active ? 'true' : 'false');
        });
    }
    const kpisEl = document.getElementById('subs-kpis-bar');
    const activeList = document.getElementById('subs-overview-list');
    const historyPanel = document.getElementById('subs-history-panel');
    if (kpisEl && kpisEl.classList) kpisEl.classList.toggle('hidden', isHistory);
    if (activeList && activeList.classList) activeList.classList.toggle('hidden', isHistory);
    if (historyPanel && historyPanel.classList) historyPanel.classList.toggle('hidden', !isHistory);
    if (isHistory) {
        fetchDashboardPushHistory(true).catch(() => {});
    }
    return next;
}

window.switchSubsCardView = switchSubsCardView;
window.fetchDashboardPushHistory = fetchDashboardPushHistory;
window.refreshDashboardPushHistory = refreshDashboardPushHistory;
window.DashboardSubsHistory = {
    state: _subsCardState,
    switchView: switchSubsCardView,
    fetchHistory: fetchDashboardPushHistory,
    refresh: refreshDashboardPushHistory,
    renderList: renderDashboardPushHistoryList,
    formatBadge: formatDashPushBadge,
};

/* ---- 下载概览卡片（无闪烁指纹对比 + 按稳定 key 原地差量更新） ---- */
const DOWNLOADS_OVERVIEW_CACHE_KEY = 'ep_dashboard_downloads_overview_v1';
const DOWNLOADS_OVERVIEW_CACHE_TTL = 60000;

const _dlOverviewState = {
    seq: 0,
    controller: null,
    hasRendered: false,
    lastFingerprint: null,
    lastData: null,
    activeManualRefreshes: 0,
    spinTimer: null,
};

function _dlSetText(el, val) {
    if (!el) return;
    const str = String(val == null ? '' : val);
    if (el.textContent !== str) el.textContent = str;
}

function _dlSetClass(el, cls) {
    if (!el) return;
    if (el.className !== cls) el.className = cls;
}

function _dlSetAttr(el, name, val) {
    if (!el || typeof el.setAttribute !== 'function') return;
    const str = String(val == null ? '' : val);
    if (typeof el.getAttribute !== 'function' || el.getAttribute(name) !== str) {
        el.setAttribute(name, str);
    }
}

function _dlSetStyleWidth(el, widthStr) {
    if (!el || !el.style) return;
    if (el.style.width !== widthStr) el.style.width = widthStr;
}

function _dlDedupeKey(base, seen) {
    if (!seen) return base;
    const count = (seen.get(base) || 0) + 1;
    seen.set(base, count);
    return count === 1 ? base : `${base}#${count}`;
}

function getDownloadTaskKey(task, seen) {
    const t = task && typeof task === 'object' ? task : {};
    const clientPart = t.client_id !== undefined && t.client_id !== null && String(t.client_id).trim() !== ''
        ? `c:${String(t.client_id).trim()}`
        : `cn:${String(t.client_name || '').trim()}`;
    const hash = String(t.hash || '').trim().toLowerCase();
    if (hash) return _dlDedupeKey(`${clientPart}::hash:${hash}`, seen);
    const id = t.id !== undefined && t.id !== null ? String(t.id).trim() : '';
    if (id) return _dlDedupeKey(`${clientPart}::id:${id}`, seen);
    return _dlDedupeKey(`${clientPart}::name:${String(t.name || '').trim()}::${Number(t.size) || 0}`, seen);
}

function getDownloadClientKey(client, seen) {
    const c = client && typeof client === 'object' ? client : {};
    if (c.id !== undefined && c.id !== null && String(c.id).trim() !== '') {
        return _dlDedupeKey(`cid:${String(c.id).trim()}`, seen);
    }
    return _dlDedupeKey(`cname:${String(c.type || '').trim().toLowerCase()}::${String(c.name || '').trim()}`, seen);
}

function getDownloadPushKey(hit, seen) {
    const h = hit && typeof hit === 'object' ? hit : {};
    if (h.id !== undefined && h.id !== null && String(h.id).trim() !== '') {
        return _dlDedupeKey(`pid:${String(h.id).trim()}`, seen);
    }
    return _dlDedupeKey(`ptitle:${String(h.site_name || '').trim()}::${String(h.title || '').trim()}::${String(h.created_at || '').trim()}`, seen);
}

function getDownloadTransfer115Key(item, seen) {
    const it = item && typeof item === 'object' ? item : {};
    if (it.id !== undefined && it.id !== null && String(it.id).trim() !== '') {
        return _dlDedupeKey(`t115:${String(it.id).trim()}`, seen);
    }
    return _dlDedupeKey(`t115title:${String(it.title || '').trim()}::${String(it.created_at || '').trim()}`, seen);
}

function getDownloadUpload115Key(item, seen) {
    const it = item && typeof item === 'object' ? item : {};
    if (it.id !== undefined && it.id !== null && String(it.id).trim() !== '') {
        return _dlDedupeKey(`u115:${String(it.id).trim()}`, seen);
    }
    return _dlDedupeKey(`u115title:${String(it.title || '').trim()}::${String(it.created_at || '').trim()}`, seen);
}

function reconcileKeyedChildren(container, items, getKey, createNode, updateNode) {
    if (!container) return;
    const existingByKey = new Map();
    const currentChildren = Array.from(container.children || []);
    for (const child of currentChildren) {
        const key = (child.dataset && child.dataset.dlKey)
            || (typeof child.getAttribute === 'function' ? child.getAttribute('data-dl-key') : '');
        if (key) {
            existingByKey.set(key, child);
        } else if (typeof child.remove === 'function') {
            child.remove();
        } else if (typeof container.removeChild === 'function') {
            container.removeChild(child);
        }
    }

    const nextKeys = new Set();
    const orderedNodes = [];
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
        orderedNodes.push(node);
    }

    for (const [key, node] of existingByKey.entries()) {
        if (!nextKeys.has(key)) {
            if (typeof node.remove === 'function') node.remove();
            else if (typeof container.removeChild === 'function') container.removeChild(node);
        }
    }

    for (let i = 0; i < orderedNodes.length; i++) {
        const desired = orderedNodes[i];
        const currentAtIdx = container.children ? container.children[i] : null;
        if (currentAtIdx !== desired) {
            if (typeof container.insertBefore === 'function') {
                container.insertBefore(desired, currentAtIdx || null);
            } else if (typeof container.appendChild === 'function') {
                container.appendChild(desired);
            }
        }
    }
}

function computeDownloadsCardFingerprint(d) {
    if (!d || typeof d !== 'object') return '';
    const configured = Number(d.configured_clients) || 0;
    const online = Number(d.online_clients) || 0;
    const tasks = Array.isArray(d.tasks) ? d.tasks : [];
    const pushes = Array.isArray(d.pt_pushes) ? d.pt_pushes : [];
    const t115Items = Array.isArray(d.transfers_115?.items) ? d.transfers_115.items : [];

    let mode = 'empty:idle';
    let rows = [];
    const seen = new Map();
    if (tasks.length > 0) {
        mode = 'tasks';
        rows = tasks.slice(0, 4).map(t => [
            getDownloadTaskKey(t, seen),
            String(t.name || ''),
            Math.max(0, Math.min(100, Math.round((Number(t.progress) || 0) * 10) / 10)),
            Number(t.size) || 0,
            Number(t.dl_speed) || 0,
            Number(t.up_speed) || 0,
            String(t.state || '').toLowerCase(),
        ]);
    } else if (t115Items.length > 0) {
        mode = 't115';
        rows = t115Items.slice(0, 4).map(it => [
            getDownloadTransfer115Key(it, seen),
            String(it.title || ''),
            String(it.status || 'pending'),
        ]);
    } else if (configured === 0) {
        mode = 'empty:unconfigured';
    } else if (online === 0) {
        mode = 'empty:offline';
    }

    return JSON.stringify({
        configured,
        online,
        dl: Number(d.dl_speed) || 0,
        up: Number(d.up_speed) || 0,
        downloading: Math.max(0, Number(d.downloading) || 0),
        seeding: Math.max(0, Number(d.seeding) || 0),
        paused: Math.max(0, Number(d.paused) || 0),
        pushesCount: pushes.length,
        mode,
        rows,
    });
}

function computeDownloadsDetailFingerprint(d) {
    if (!d || typeof d !== 'object') return '';
    const clients = Array.isArray(d.clients) ? d.clients : [];
    const tasks = Array.isArray(d.tasks) ? d.tasks : [];
    const pushes = Array.isArray(d.pt_pushes) ? d.pt_pushes : [];
    const t115 = d.transfers_115 || {};
    const t115Items = Array.isArray(t115.items) ? t115.items : [];
    const u115 = d.upload_115 && typeof d.upload_115 === 'object' ? d.upload_115 : null;
    const u115Active = u115 && Array.isArray(u115.active_jobs) ? u115.active_jobs : [];
    const u115Recent = u115 && Array.isArray(u115.recent_jobs) ? u115.recent_jobs : [];

    const clientSeen = new Map();
    const taskSeen = new Map();
    const pushSeen = new Map();
    const t115Seen = new Map();
    const u115ActiveSeen = new Map();
    const u115RecentSeen = new Map();

    const mapUploadJobFp = (it, seenMap) => [
        getDownloadUpload115Key(it, seenMap),
        String(it.title || ''),
        String(it.media_type || ''),
        String(it.status || '').toLowerCase(),
        String(it.upload_mode || '').toLowerCase(),
        Math.max(0, Math.min(100, Math.round((Number(it.progress_percent) || 0) * 10) / 10)),
        Number(it.uploaded_bytes) || 0,
        Number(it.total_bytes) || 0,
        Number(it.speed_bps) || 0,
        Number(it.eta_seconds) || 0,
        Number(it.completed_files) || 0,
        Number(it.file_count) || 0,
        String(it.current_file || ''),
        String(it.target_path || ''),
        String(it.error_message || ''),
        Number(it.duration_ms) || 0,
        String(it.finished_at || ''),
    ];

    return JSON.stringify({
        dl: Number(d.dl_speed) || 0,
        up: Number(d.up_speed) || 0,
        downloading: Number(d.downloading) || 0,
        seeding: Number(d.seeding) || 0,
        paused: Number(d.paused) || 0,
        completed: Number(d.completed) || 0,
        total: Number(d.total) || 0,
        online: Number(d.online_clients) || 0,
        configured: Number(d.configured_clients) || 0,
        clients: clients.map(c => [
            getDownloadClientKey(c, clientSeen),
            String(c.name || ''),
            String(c.type || '').toLowerCase(),
            Boolean(c.enabled),
            Boolean(c.online),
            Number(c.task_count) || 0,
            Number(c.dl_speed) || 0,
            Number(c.up_speed) || 0,
            String(c.error || ''),
        ]),
        tasks: tasks.map(t => [
            getDownloadTaskKey(t, taskSeen),
            String(t.name || ''),
            Math.max(0, Math.min(100, Math.round((Number(t.progress) || 0) * 10) / 10)),
            Number(t.size) || 0,
            Number(t.dl_speed) || 0,
            Number(t.up_speed) || 0,
            String(t.state || '').toLowerCase(),
            String(t.client_name || ''),
            String(t.category || ''),
        ]),
        pushes: pushes.map(h => [
            getDownloadPushKey(h, pushSeen),
            String(h.title || ''),
            String(h.site_name || ''),
            String(h.status || '').toLowerCase(),
            Boolean(h.dry_run),
            Number(h.size_bytes) || 0,
            String(h.created_at || ''),
        ]),
        t115: {
            total: Number(t115.total) || 0,
            recent24h: Number(t115.recent_24h) || 0,
            items: t115Items.map(it => [
                getDownloadTransfer115Key(it, t115Seen),
                String(it.title || ''),
                String(it.status || 'pending'),
                Boolean(it.dry_run),
                Number(it.processed_items) || 0,
                Number(it.total_items) || 0,
                String(it.created_at || ''),
            ]),
        },
        u115: u115 ? {
            enabled: Boolean(u115.enabled),
            activeCount: Number(u115.active_count) || 0,
            queuedCount: Number(u115.queued_count) || 0,
            speedBps: Number(u115.speed_bps) || 0,
            total: Number(u115.total) || 0,
            recent24h: Number(u115.recent_24h) || 0,
            active: u115Active.map(it => mapUploadJobFp(it, u115ActiveSeen)),
            recent: u115Recent.map(it => mapUploadJobFp(it, u115RecentSeen)),
        } : null,
    });
}

function _createDownloadCardTaskRow() {
    const row = document.createElement('div');
    row.className = 'dash-dl-task-row';

    const head = document.createElement('div');
    head.className = 'dash-dl-task-head';

    const left = document.createElement('div');
    left.className = 'dash-dl-task-left';

    const dot = document.createElement('span');
    dot.className = 'dash-dl-state-dot is-sky';
    _dlSetAttr(dot, 'aria-hidden', 'true');

    const title = document.createElement('span');
    title.className = 'dash-dl-task-title';

    left.appendChild(dot);
    left.appendChild(title);

    const telemetry = document.createElement('div');
    telemetry.className = 'dash-dl-task-telemetry font-mono';

    const speed = document.createElement('span');
    speed.className = 'dash-dl-speed-tag is-idle';

    const size = document.createElement('span');
    size.className = 'dash-dl-size-tag font-mono';

    const pct = document.createElement('span');
    pct.className = 'dash-dl-pct';

    telemetry.appendChild(speed);
    telemetry.appendChild(pct);

    head.appendChild(left);
    head.appendChild(telemetry);

    const track = document.createElement('div');
    track.className = 'dash-dl-progress-track';

    const fill = document.createElement('div');
    fill.className = 'dash-dl-progress-fill is-idle';
    track.appendChild(fill);

    row.appendChild(head);
    row.appendChild(track);

    row._dlRefs = {
        left,
        dot,
        title,
        badges: [],
        badgesSig: '',
        telemetry,
        speed,
        size,
        sizeAttached: false,
        pct,
        fill,
    };
    return row;
}

function _updateDownloadCardTaskRow(row, t) {
    const refs = row._dlRefs;
    const parsed = parseTorrentDisplay(t.name);
    const pct = Math.max(0, Math.min(100, Math.round((Number(t.progress) || 0) * 10) / 10));
    const st = String(t.state || '').toLowerCase();
    const dlSpeed = Number(t.dl_speed) || 0;
    const upSpeed = Number(t.up_speed) || 0;
    const sizeBytes = Number(t.size) || 0;
    const isSeeding = st === 'seeding' || st === 'completed';
    const isError = st === 'error';
    const isAmber = st === 'paused' || st === 'stalled' || st === 'queued';

    let dotCls = 'dash-dl-state-dot is-sky';
    if (dlSpeed > 0) dotCls = 'dash-dl-state-dot is-sky is-live';
    else if (isError) dotCls = 'dash-dl-state-dot is-rose';
    else if (isSeeding) dotCls = 'dash-dl-state-dot is-emerald';
    else if (isAmber) dotCls = 'dash-dl-state-dot is-amber';

    let fillCls = 'dash-dl-progress-fill is-sky';
    if (pct <= 0) fillCls = 'dash-dl-progress-fill is-idle';
    else if (isError) fillCls = 'dash-dl-progress-fill is-rose';
    else if (isSeeding) fillCls = 'dash-dl-progress-fill is-emerald';
    else if (isAmber && dlSpeed <= 0) fillCls = 'dash-dl-progress-fill is-amber';

    let speedText = '等待中';
    let speedCls = 'dash-dl-speed-tag is-idle';
    if (dlSpeed > 0) {
        speedText = `↓ ${formatDashSpeed(dlSpeed)}`;
        speedCls = 'dash-dl-speed-tag is-down';
    } else if (upSpeed > 0) {
        speedText = `↑ ${formatDashSpeed(upSpeed)}`;
        speedCls = 'dash-dl-speed-tag is-up';
    } else if (isSeeding) {
        speedText = '做种中';
    } else if (st === 'paused') {
        speedText = '已暂停';
    } else if (isError) {
        speedText = '异常';
    }

    const rawTitle = parsed.raw || parsed.title;
    _dlSetAttr(row, 'title', rawTitle);
    _dlSetAttr(refs.title, 'title', rawTitle);
    _dlSetText(refs.title, parsed.title);
    _dlSetClass(refs.dot, dotCls);

    const badgesSig = parsed.badges.join('\x00');
    if (refs.badgesSig !== badgesSig) {
        for (const oldBadge of refs.badges) {
            if (typeof oldBadge.remove === 'function') oldBadge.remove();
            else if (typeof refs.left.removeChild === 'function') refs.left.removeChild(oldBadge);
        }
        refs.badges = parsed.badges.map((b, idx) => {
            const span = document.createElement('span');
            span.className = `dash-dl-spec-tag${idx === 1 || b === '4K' ? ' is-accent' : ''}`;
            span.textContent = b;
            refs.left.appendChild(span);
            return span;
        });
        refs.badgesSig = badgesSig;
    }

    _dlSetClass(refs.speed, speedCls);
    _dlSetText(refs.speed, speedText);

    if (sizeBytes > 0) {
        _dlSetText(refs.size, formatDashBytes(sizeBytes));
        if (!refs.sizeAttached) {
            refs.telemetry.insertBefore(refs.size, refs.pct);
            refs.sizeAttached = true;
        }
    } else if (refs.sizeAttached) {
        if (typeof refs.size.remove === 'function') refs.size.remove();
        else if (typeof refs.telemetry.removeChild === 'function') refs.telemetry.removeChild(refs.size);
        refs.sizeAttached = false;
    }

    _dlSetText(refs.pct, `${pct.toFixed(pct >= 100 ? 0 : 1)}%`);
    _dlSetClass(refs.fill, fillCls);
    _dlSetStyleWidth(refs.fill, `${pct}%`);
}

function _createDownloadCardT115Row() {
    const row = document.createElement('div');
    row.className = 'dash-bento-row';

    const dot = document.createElement('span');
    dot.className = 'dash-bento-row-dot is-emerald';

    const title = document.createElement('span');
    title.className = 'dash-bento-row-title';

    const statusChip = document.createElement('span');
    statusChip.className = 'dash-bento-chip is-sky';

    row.appendChild(dot);
    row.appendChild(title);
    row.appendChild(statusChip);

    row._dlRefs = { title, statusChip };
    return row;
}

function _updateDownloadCardT115Row(row, item) {
    const refs = row._dlRefs;
    const st = String(item.status || 'pending');
    const cls = st === 'completed' || st === 'success' ? 'is-emerald' : (st === 'failed' ? 'is-rose' : 'is-sky');
    _dlSetText(refs.title, item.title || '115 转存');
    _dlSetClass(refs.statusChip, `dash-bento-chip ${cls}`);
    _dlSetText(refs.statusChip, st);
}

function _createDownloadCardEmptyRow() {
    const row = document.createElement('div');
    row.className = 'dash-bento-empty';
    const icon = document.createElement('i');
    const text = document.createElement('span');
    row.appendChild(icon);
    row.appendChild(text);
    row._dlRefs = { icon, text, iconAttached: true };
    return row;
}

function _updateDownloadCardEmptyRow(row, info) {
    const refs = row._dlRefs;
    if (info.icon) {
        _dlSetClass(refs.icon, `fa-solid ${info.icon}`);
        if (!refs.iconAttached) {
            row.insertBefore(refs.icon, refs.text);
            refs.iconAttached = true;
        }
    } else if (refs.iconAttached) {
        if (typeof refs.icon.remove === 'function') refs.icon.remove();
        else if (typeof row.removeChild === 'function') row.removeChild(refs.icon);
        refs.iconAttached = false;
    }
    _dlSetText(refs.text, info.text);
}

function _readDownloadsOverviewCache() {
    try {
        if (typeof sessionStorage === 'undefined' || !sessionStorage) return null;
        const raw = sessionStorage.getItem(DOWNLOADS_OVERVIEW_CACHE_KEY);
        if (!raw) return null;
        const parsed = JSON.parse(raw);
        if (!parsed || !parsed.data || typeof parsed.data !== 'object') return null;
        if (Date.now() - Number(parsed.ts || 0) >= DOWNLOADS_OVERVIEW_CACHE_TTL) return null;
        return parsed.data;
    } catch (_) {
        return null;
    }
}

function _writeDownloadsOverviewCache(data) {
    try {
        if (typeof sessionStorage === 'undefined' || !sessionStorage) return;
        sessionStorage.setItem(DOWNLOADS_OVERVIEW_CACHE_KEY, JSON.stringify({ data, ts: Date.now() }));
    } catch (_) {}
}

function applyDownloadsOverviewData(d) {
    if (!d || typeof d !== 'object') return { changed: false, skipped: true };
    _dlOverviewState.lastData = d;
    _writeDownloadsOverviewCache(d);

    const listEl = document.getElementById('dl-overview-list');
    if (!listEl) return { changed: false, skipped: true };

    const fingerprint = computeDownloadsCardFingerprint(d);
    if (_dlOverviewState.hasRendered && fingerprint === _dlOverviewState.lastFingerprint) {
        return { changed: false, skipped: true };
    }

    const updateChip = (wrapId, countId, count) => {
        const n = Math.max(0, Number(count) || 0);
        _dlSetText(document.getElementById(countId), n);
        const wrap = document.getElementById(wrapId);
        if (wrap && wrap.classList) {
            const shouldZero = n === 0;
            if (typeof wrap.classList.contains !== 'function' || wrap.classList.contains('is-zero') !== shouldZero) {
                wrap.classList.toggle('is-zero', shouldZero);
            }
        }
    };

    const configured = Number(d.configured_clients) || 0;
    const online = Number(d.online_clients) || 0;
    const tasks = Array.isArray(d.tasks) ? d.tasks : [];
    const pushes = Array.isArray(d.pt_pushes) ? d.pt_pushes : [];
    const t115Items = Array.isArray(d.transfers_115?.items) ? d.transfers_115.items : [];

    const pill = document.getElementById('dl-client-pill');
    if (pill) {
        if (configured === 0) {
            _dlSetText(pill, '未配置');
            _dlSetClass(pill, 'dash-bento-pill is-neutral');
        } else if (online > 0) {
            _dlSetText(pill, `${online}/${configured} 在线`);
            _dlSetClass(pill, 'dash-bento-pill is-emerald');
        } else {
            _dlSetText(pill, '离线');
            _dlSetClass(pill, 'dash-bento-pill is-amber');
        }
    }

    _dlSetText(document.getElementById('dl-speed-down'), formatDashSpeed(d.dl_speed));
    _dlSetText(document.getElementById('dl-speed-up'), formatDashSpeed(d.up_speed));
    updateChip('dl-chip-wrap-downloading', 'dl-chip-downloading', d.downloading);
    updateChip('dl-chip-wrap-seeding', 'dl-chip-seeding', d.seeding);
    updateChip('dl-chip-wrap-paused', 'dl-chip-paused', d.paused);
    updateChip('dl-chip-wrap-pushes', 'dl-chip-pushes', pushes.length);

    const seen = new Map();
    if (tasks.length > 0) {
        reconcileKeyedChildren(
            listEl,
            tasks.slice(0, 4),
            t => `task:${getDownloadTaskKey(t, seen)}`,
            _createDownloadCardTaskRow,
            _updateDownloadCardTaskRow
        );
    } else if (t115Items.length > 0) {
        reconcileKeyedChildren(
            listEl,
            t115Items.slice(0, 4),
            it => `t115:${getDownloadTransfer115Key(it, seen)}`,
            _createDownloadCardT115Row,
            _updateDownloadCardT115Row
        );
    } else {
        const emptyInfo = configured === 0
            ? { key: 'empty:unconfigured', icon: 'fa-plug', text: '暂未配置下载器，可在系统设置中接入' }
            : (online === 0
                ? { key: 'empty:offline', icon: 'fa-circle-pause', text: '下载器当前离线，点击卡片查看详情' }
                : { key: 'empty:idle', icon: 'fa-circle-check', text: '下载器空闲，当前暂无活动任务' });
        reconcileKeyedChildren(
            listEl,
            [emptyInfo],
            info => info.key,
            _createDownloadCardEmptyRow,
            _updateDownloadCardEmptyRow
        );
    }

    _dlOverviewState.hasRendered = true;
    _dlOverviewState.lastFingerprint = fingerprint;
    if (d.upload_115 && typeof d.upload_115 === 'object') {
        _syncDownloadCardUpload115Badge(d.upload_115);
        if (_dlUpload115CardState.view === 'upload115') {
            _applyUpload115SummaryToCard(d.upload_115);
        }
    }
    return { changed: true, skipped: false };
}

/* ---- 下载概览卡片内嵌「115 上传队列」子视图 ---- */
const _dlUpload115CardState = {
    view: 'tasks',
    items: [],
    summary: null,
    seq: 0,
    retryingIds: new Set(),
    cancellingIds: new Set(),
};

function _syncDownloadCardUpload115Badge(summary) {
    const s = summary && typeof summary === 'object' ? summary : null;
    if (!s) return;
    const active = Math.max(0, Number(s.active_count) || 0);
    const queued = Math.max(0, Number(s.queued_count) || 0);
    const pending = active + queued;
    const badge = document.getElementById('dl-u115-tab-badge');
    if (badge) {
        _dlSetText(badge, pending);
        if (badge.classList) badge.classList.toggle('hidden', pending === 0);
    }
    const summaryEl = document.getElementById('dash-dl-u115-live-summary');
    if (summaryEl) {
        if (active > 0) {
            const spd = Number(s.speed_bps) > 0 ? ` · ${formatDashSpeed(s.speed_bps)}` : '';
            _dlSetText(summaryEl, `上传中 ${active}${spd}`);
        } else if (queued > 0) {
            _dlSetText(summaryEl, `排队 ${queued}`);
        } else {
            _dlSetText(summaryEl, '空闲');
        }
    }
}

function _applyUpload115SummaryToCard(summary) {
    _dlUpload115CardState.summary = summary;
    _syncDownloadCardUpload115Badge(summary);
    const statusSel = document.getElementById('dash-dl-u115-status');
    const filterStatus = statusSel ? String(statusSel.value || '').trim() : '';
    if (!filterStatus) {
        const active = Array.isArray(summary.active_jobs) ? summary.active_jobs : [];
        const recent = Array.isArray(summary.recent_jobs) ? summary.recent_jobs : [];
        const seen = new Set();
        const merged = [];
        for (const item of [...active, ...recent]) {
            if (!item || typeof item !== 'object') continue;
            const idKey = item.id !== undefined && item.id !== null ? String(item.id) : '';
            if (idKey && seen.has(idKey)) continue;
            if (idKey) seen.add(idKey);
            merged.push(item);
        }
        if (merged.length > 0 || !_dlUpload115CardState.items.length) {
            _dlUpload115CardState.items = merged;
            renderDashboardUpload115QueueList(merged);
        }
    }
}

function renderDashboardUpload115QueueList(items) {
    const listEl = document.getElementById('dl-u115-list');
    if (!listEl) return;
    const rows = Array.isArray(items) ? items : [];
    if (!rows.length) {
        listEl.innerHTML = '<div class="dash-bento-empty"><i class="fa-solid fa-cloud-arrow-up"></i><span>暂无 115 本地直传任务</span></div>';
        return;
    }
    listEl.innerHTML = rows.slice(0, 12).map(job => {
        const st = String(job.status || '').trim().toLowerCase();
        const meta = formatDashUpload115Meta(job);
        const jobId = Number(job.id) || 0;
        const parsed = parseTorrentDisplay(job.title || job.current_file || '未命名上传任务');
        const mediaLabel = String(job.media_type || '').toLowerCase() === 'tv' ? '剧集' : (String(job.media_type || '').toLowerCase() === 'movie' ? '电影' : '媒体');
        const metaParts = [mediaLabel];
        if (Number(job.total_bytes) > 0) metaParts.push(formatDashBytes(job.total_bytes));
        if (Number(job.file_count) > 1) metaParts.push(`${Number(job.completed_files) || 0}/${Number(job.file_count)} 文件`);
        const ts = formatDashShortTime(job.finished_at || job.created_at);
        if (ts) metaParts.push(ts);
        const safeErr = st === 'failed' ? redactDashUploadSecrets(job.error_message) : '';
        const retrying = _dlUpload115CardState.retryingIds.has(jobId);
        const cancelling = _dlUpload115CardState.cancellingIds.has(jobId);
        const showProgress = st === 'uploading' || st === 'hashing' || st === 'queued';
        const actions = [];
        if (st === 'failed' && jobId > 0) {
            actions.push(`<button type="button" class="dash-u115-mini-btn is-retry" data-dash-u115-retry="${jobId}" onclick="retryDashboardCardUpload115Job(${jobId}, event)"${retrying ? ' disabled' : ''}>${retrying ? '重试中...' : '重试'}</button>`);
        }
        if ((st === 'queued' || st === 'hashing' || st === 'uploading') && jobId > 0) {
            actions.push(`<button type="button" class="dash-u115-mini-btn is-cancel" data-dash-u115-cancel="${jobId}" onclick="cancelDashboardCardUpload115Job(${jobId}, event)"${cancelling ? ' disabled' : ''}>${cancelling ? '取消中...' : '取消'}</button>`);
        }
        return `<div class="dash-u115-row" title="${escapeHtml(job.title || parsed.title)}">
            <div class="dash-u115-row-head">
                <span class="dash-bento-row-title">${escapeHtml(parsed.title || job.title || '未命名任务')}</span>
                <span class="dash-bento-chip ${meta.cls}">${escapeHtml(meta.label)}</span>
                ${actions.join('')}
            </div>
            <div class="dash-u115-row-meta"><span>${escapeHtml(metaParts.join(' · '))}</span></div>
            ${showProgress ? `<div class="dash-dl-progress-track"><div class="dash-dl-progress-fill ${meta.cls}" style="width:${meta.pct}%"></div></div>` : ''}
            ${safeErr ? `<div class="dash-u115-row-err" title="${escapeHtml(safeErr)}">${escapeHtml(safeErr)}</div>` : ''}
        </div>`;
    }).join('');
}

async function fetchDashboardUpload115Queue(force = false) {
    const listEl = document.getElementById('dl-u115-list');
    if (!listEl) return [];
    const reqSeq = ++_dlUpload115CardState.seq;
    const statusSel = document.getElementById('dash-dl-u115-status');
    const status = statusSel ? String(statusSel.value || '').trim() : '';
    const params = new URLSearchParams();
    params.set('limit', '20');
    params.set('offset', '0');
    if (status) params.set('status', status);
    try {
        const res = await fetchJSON(`/api/upload115/history?${params.toString()}`, {
            noCache: true,
            signal: typeof getDashboardSignal === 'function' ? getDashboardSignal() : undefined,
        });
        if (reqSeq !== _dlUpload115CardState.seq) return _dlUpload115CardState.items;
        const d = (res && res.data && typeof res.data === 'object') ? res.data : (res || {});
        const items = Array.isArray(d.items) ? d.items : (Array.isArray(res?.items) ? res.items : []);
        const summary = d.active_summary || res?.active_summary || _dlUpload115CardState.summary;
        _dlUpload115CardState.items = items;
        if (summary) {
            _dlUpload115CardState.summary = summary;
            _syncDownloadCardUpload115Badge(summary);
        }
        renderDashboardUpload115QueueList(items);
        return items;
    } catch (e) {
        if (e && e.name === 'AbortError') return _dlUpload115CardState.items;
        if (reqSeq === _dlUpload115CardState.seq && !_dlUpload115CardState.items.length) {
            listEl.innerHTML = '<div class="dash-bento-empty"><span>115 上传队列加载失败</span></div>';
        }
        return _dlUpload115CardState.items;
    }
}

function refreshDashboardUpload115Queue(event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const icon = document.getElementById('dash-dl-u115-refresh-icon');
    if (icon && icon.classList) icon.classList.add('fa-spin');
    return fetchDashboardUpload115Queue(true).finally(() => {
        setTimeout(() => {
            if (icon && icon.classList) icon.classList.remove('fa-spin');
        }, 300);
    });
}

async function triggerDashboardUpload115Scan(event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const btn = document.getElementById('dash-dl-u115-scan');
    if (btn) {
        btn.disabled = true;
        btn.textContent = '扫描中...';
    }
    try {
        const headers = { 'Content-Type': 'application/json' };
        const csrf = readDashCSRFCookie();
        if (csrf) headers['X-CSRF-Token'] = csrf;
        const res = await fetch('/api/upload115/scan', { method: 'POST', headers });
        let payload = {};
        try { payload = await res.json(); } catch (_) {}
        if (!res.ok || payload.status === 'error') {
            throw new Error(redactDashUploadSecrets(payload.message || payload.error || `HTTP ${res.status}`));
        }
        if (typeof showToast === 'function') {
            showToast('success', '115 监控目录扫描完成', redactDashUploadSecrets(payload.data?.message || ''));
        }
        await fetchDashboardUpload115Queue(true);
    } catch (err) {
        if (typeof showToast === 'function') {
            showToast('error', '触发扫描失败', redactDashUploadSecrets(err && err.message));
        }
    } finally {
        if (btn) {
            btn.disabled = false;
            btn.textContent = '扫描';
        }
    }
}

async function retryDashboardCardUpload115Job(jobId, event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const id = Number(jobId) || 0;
    if (id <= 0 || _dlUpload115CardState.retryingIds.has(id)) return;
    _dlUpload115CardState.retryingIds.add(id);
    renderDashboardUpload115QueueList(_dlUpload115CardState.items);
    try {
        const headers = { 'Content-Type': 'application/json' };
        const csrf = readDashCSRFCookie();
        if (csrf) headers['X-CSRF-Token'] = csrf;
        const res = await fetch(`/api/upload115/jobs/${encodeURIComponent(String(id))}/retry`, { method: 'POST', headers });
        let payload = {};
        try { payload = await res.json(); } catch (_) {}
        if (!res.ok || payload.status === 'error') {
            throw new Error(redactDashUploadSecrets(payload.message || payload.error || `HTTP ${res.status}`));
        }
        if (typeof showToast === 'function') showToast('success', '已重新加入 115 上传队列', '');
        await fetchDashboardUpload115Queue(true);
    } catch (err) {
        if (typeof showToast === 'function') showToast('error', '重试失败', redactDashUploadSecrets(err && err.message));
    } finally {
        _dlUpload115CardState.retryingIds.delete(id);
        renderDashboardUpload115QueueList(_dlUpload115CardState.items);
    }
}

async function cancelDashboardCardUpload115Job(jobId, event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const id = Number(jobId) || 0;
    if (id <= 0 || _dlUpload115CardState.cancellingIds.has(id)) return;
    _dlUpload115CardState.cancellingIds.add(id);
    renderDashboardUpload115QueueList(_dlUpload115CardState.items);
    try {
        const headers = { 'Content-Type': 'application/json' };
        const csrf = readDashCSRFCookie();
        if (csrf) headers['X-CSRF-Token'] = csrf;
        const res = await fetch(`/api/upload115/jobs/${encodeURIComponent(String(id))}/cancel`, { method: 'POST', headers });
        let payload = {};
        try { payload = await res.json(); } catch (_) {}
        if (!res.ok || payload.status === 'error') {
            throw new Error(redactDashUploadSecrets(payload.message || payload.error || `HTTP ${res.status}`));
        }
        if (typeof showToast === 'function') showToast('success', '已取消 115 上传任务', '');
        await fetchDashboardUpload115Queue(true);
    } catch (err) {
        if (typeof showToast === 'function') showToast('error', '取消失败', redactDashUploadSecrets(err && err.message));
    } finally {
        _dlUpload115CardState.cancellingIds.delete(id);
        renderDashboardUpload115QueueList(_dlUpload115CardState.items);
    }
}

function switchDownloadsCardView(view, event) {
    if (event && typeof event.stopPropagation === 'function') event.stopPropagation();
    const next = view === 'upload115' ? 'upload115' : 'tasks';
    _dlUpload115CardState.view = next;
    const isUpload = next === 'upload115';
    if (document && typeof document.querySelectorAll === 'function') {
        document.querySelectorAll('[data-dl-view]').forEach(btn => {
            const active = btn.getAttribute('data-dl-view') === next;
            if (btn.classList) btn.classList.toggle('is-active', active);
            if (typeof btn.setAttribute === 'function') btn.setAttribute('aria-selected', active ? 'true' : 'false');
        });
    }
    const speedBar = document.getElementById('dl-speed-bar');
    const tasksList = document.getElementById('dl-overview-list');
    const uploadPanel = document.getElementById('dl-u115-panel');
    if (speedBar && speedBar.classList) speedBar.classList.toggle('hidden', isUpload);
    if (tasksList && tasksList.classList) tasksList.classList.toggle('hidden', isUpload);
    if (uploadPanel && uploadPanel.classList) uploadPanel.classList.toggle('hidden', !isUpload);
    if (isUpload) {
        const lastU115 = _dlOverviewState.lastData && _dlOverviewState.lastData.upload_115;
        if (lastU115 && typeof lastU115 === 'object') {
            _applyUpload115SummaryToCard(lastU115);
        }
        fetchDashboardUpload115Queue(true).catch(() => {});
    }
    return next;
}

window.switchDownloadsCardView = switchDownloadsCardView;
window.fetchDashboardUpload115Queue = fetchDashboardUpload115Queue;
window.refreshDashboardUpload115Queue = refreshDashboardUpload115Queue;
window.triggerDashboardUpload115Scan = triggerDashboardUpload115Scan;
window.retryDashboardCardUpload115Job = retryDashboardCardUpload115Job;
window.cancelDashboardCardUpload115Job = cancelDashboardCardUpload115Job;

function _renderDownloadsCardInitialError(listEl, text) {
    if (!listEl || _dlOverviewState.hasRendered) return;
    reconcileKeyedChildren(
        listEl,
        [{ key: 'empty:error', icon: '', text }],
        info => info.key,
        _createDownloadCardEmptyRow,
        _updateDownloadCardEmptyRow
    );
}

async function fetchDownloadsOverview(forceRefresh = false) {
    const listEl = document.getElementById('dl-overview-list');
    if (!listEl) return;

    if (!_dlOverviewState.hasRendered) {
        const cached = _dlOverviewState.lastData || _readDownloadsOverviewCache();
        if (cached) {
            applyDownloadsOverviewData(cached);
        }
    }

    const reqSeq = ++_dlOverviewState.seq;
    if (_dlOverviewState.controller) {
        try { _dlOverviewState.controller.abort(); } catch (_) {}
        _dlOverviewState.controller = null;
    }

    const controller = typeof AbortController === 'function' ? new AbortController() : null;
    _dlOverviewState.controller = controller;

    const dashSignal = typeof getDashboardSignal === 'function' ? getDashboardSignal() : undefined;
    const onDashAbort = () => {
        if (controller) {
            try { controller.abort(); } catch (_) {}
        }
    };
    if (dashSignal && controller) {
        if (dashSignal.aborted) {
            onDashAbort();
            return;
        }
        if (typeof dashSignal.addEventListener === 'function') {
            dashSignal.addEventListener('abort', onDashAbort, { once: true });
        }
    }

    try {
        const url = forceRefresh ? '/api/dashboard/downloads?refresh=1' : '/api/dashboard/downloads';
        const json = await fetchJSON(url, {
            noCache: true,
            signal: controller ? controller.signal : dashSignal,
        });
        if (reqSeq !== _dlOverviewState.seq || (controller && controller.signal && controller.signal.aborted)) {
            return { stale: true, changed: false };
        }
        if (!json || json.status !== 'success' || !json.data) {
            _renderDownloadsCardInitialError(listEl, '下载状态暂不可用');
            return { changed: false, skipped: true };
        }
        return applyDownloadsOverviewData(json.data);
    } catch (e) {
        if (e && e.name === 'AbortError') return { aborted: true, changed: false };
        if (reqSeq !== _dlOverviewState.seq) return { stale: true, changed: false };
        _renderDownloadsCardInitialError(listEl, '下载概览暂不可用');
        return { error: true, changed: false };
    } finally {
        if (dashSignal && typeof dashSignal.removeEventListener === 'function') {
            dashSignal.removeEventListener('abort', onDashAbort);
        }
        if (_dlOverviewState.controller === controller) {
            _dlOverviewState.controller = null;
        }
    }
}

function refreshDownloadsOverview(event) {
    if (event) event.stopPropagation();
    const icon = document.getElementById('dl-refresh-icon');
    _dlOverviewState.activeManualRefreshes += 1;
    if (_dlOverviewState.spinTimer) {
        clearTimeout(_dlOverviewState.spinTimer);
        _dlOverviewState.spinTimer = null;
    }
    if (icon) icon.classList.add('fa-spin');
    const tasks = [fetchDownloadsOverview(true)];
    if (_dlUpload115CardState.view === 'upload115') {
        tasks.push(fetchDashboardUpload115Queue(true));
    }
    return Promise.all(tasks).then(([first]) => first).finally(() => {
        _dlOverviewState.activeManualRefreshes = Math.max(0, _dlOverviewState.activeManualRefreshes - 1);
        if (_dlOverviewState.activeManualRefreshes === 0) {
            _dlOverviewState.spinTimer = setTimeout(() => {
                _dlOverviewState.spinTimer = null;
                if (_dlOverviewState.activeManualRefreshes === 0 && icon) {
                    icon.classList.remove('fa-spin');
                }
            }, 350);
        }
    });
}

window.DashboardDownloadsOverview = {
    getLastData: () => _dlOverviewState.lastData || _readDownloadsOverviewCache(),
    applyData: applyDownloadsOverviewData,
    computeCardFingerprint: computeDownloadsCardFingerprint,
    computeDetailFingerprint: computeDownloadsDetailFingerprint,
    getTaskKey: getDownloadTaskKey,
    getClientKey: getDownloadClientKey,
    getPushKey: getDownloadPushKey,
    getTransfer115Key: getDownloadTransfer115Key,
    getUpload115Key: getDownloadUpload115Key,
    reconcileKeyedChildren,
    switchView: switchDownloadsCardView,
    fetchUpload115Queue: fetchDashboardUpload115Queue,
    refreshUpload115Queue: refreshDashboardUpload115Queue,
    triggerUpload115Scan: triggerDashboardUpload115Scan,
    redactUploadSecrets: redactDashUploadSecrets,
    resetState: () => {
        if (_dlOverviewState.controller) {
            try { _dlOverviewState.controller.abort(); } catch (_) {}
        }
        if (_dlOverviewState.spinTimer) clearTimeout(_dlOverviewState.spinTimer);
        _dlOverviewState.seq = 0;
        _dlOverviewState.controller = null;
        _dlOverviewState.hasRendered = false;
        _dlOverviewState.lastFingerprint = null;
        _dlOverviewState.lastData = null;
        _dlOverviewState.activeManualRefreshes = 0;
        _dlOverviewState.spinTimer = null;
    },
};

/* ---- 系统监控(缓存优先 + 后台刷新) ---- */
const SYSMON_CACHE_KEY = 'ep_system_monitor_cache_v2';
const SYSMON_CACHE_TTL = 60000; // 1分钟缓存

function fetchSystemMonitor() {
    const setBar = (id, val) => {
        const bar = document.getElementById(`${id}-bar`);
        const txt = document.getElementById(`${id}-val`);
        if (!bar || !txt) return;
        if (!Number.isFinite(val) || val < 0 || val > 100) return;
        bar.style.width = `${val}%`;
        txt.textContent = `${val}%`;
        bar.className = 'h-1.5 rounded-full transition-all duration-1000 ease-out ';
        if (val > 85) bar.className += 'bg-red-500';
        else if (id.includes('cpu')) bar.className += 'bg-indigo-500';
        else if (id.includes('ram')) bar.className += 'bg-emerald-500';
        else bar.className += 'bg-amber-500';
    };

    // 🔥 先从缓存读取,立即显示旧数据
    try {
        const cached = JSON.parse(localStorage.getItem(SYSMON_CACHE_KEY));
        if (cached && cached.data && Date.now() - cached.ts < SYSMON_CACHE_TTL) {
            setBar('sys-cpu', cached.data.cpu);
            setBar('sys-ram', cached.data.memory);
            setBar('sys-disk', cached.data.disk);
        }
    } catch (_) {}

    // 🔥 后台请求新数据
    const options = { noCache: true };
    if (window._dashboardAbortController && window._dashboardAbortController.signal) {
        options.signal = window._dashboardAbortController.signal;
    }
    return fetchJSON('/api/system/monitor', options)
        .then(json => {
            if (json.status === 'success') {
                const data = {
                    cpu: Math.round(json.data.cpu),
                    memory: Math.round(json.data.memory),
                    disk: Math.round(json.data.disk)
                };
                setBar('sys-cpu', data.cpu);
                setBar('sys-ram', data.memory);
                setBar('sys-disk', data.disk);
                // 🔥 更新缓存
                localStorage.setItem(SYSMON_CACHE_KEY, JSON.stringify({ data, ts: Date.now() }));
            }
        }).catch(e => {
            if (e.name !== 'AbortError') {
                // 只处理非取消错误
            }
        });
}

/* ---- 仪表盘核心数据(带 localStorage 缓存 5 分钟) ---- */
const DASH_CACHE_KEY = 'ep_dashboard_data_cache_v2';
const DASH_CACHE_TTL = 300000;

function isFiniteCount(value) {
    return typeof value === 'number' && Number.isInteger(value) && value >= 0;
}

window._dashboardStatsPending = window._dashboardStatsPending || { library: false, added: false };
window._dashboardStatsRetryTimer = window._dashboardStatsRetryTimer || null;
window._dashboardStatsRetryRunning = false;
function scheduleDashboardStatsRetry() {
    if (window._dashboardStatsRetryTimer || window._dashboardStatsRetryRunning ||
        !Object.values(window._dashboardStatsPending).some(Boolean)) return;
    window._dashboardStatsRetryTimer = setTimeout(async () => {
        window._dashboardStatsRetryTimer = null;
        window._dashboardStatsRetryRunning = true;
        let continueRetry = true;
        try {
            const signal = getDashboardSignal();
            if (signal?.aborted || !document.getElementById('dashboard-grid')) { continueRetry = false; return; }
            if (document.hidden) return;
            const tasks = [];
            if (window._dashboardStatsPending.library) tasks.push(fetchDashboardData(window._dashboardStatsUserId, true));
            if (window._dashboardStatsPending.added && typeof fetchAddedStats === 'function') tasks.push(fetchAddedStats(true));
            await Promise.allSettled(tasks);
        } finally {
            window._dashboardStatsRetryRunning = false;
            if (continueRetry) scheduleDashboardStatsRetry();
        }
    }, 30000);
}
function markDashboardStatsPending(kind, pending, userId) {
    if (userId !== undefined && userId !== null) window._dashboardStatsUserId = userId;
    window._dashboardStatsPending[kind] = Boolean(pending);
    if (!Object.values(window._dashboardStatsPending).some(Boolean)) {
        if (window._dashboardStatsRetryTimer) clearTimeout(window._dashboardStatsRetryTimer);
        window._dashboardStatsRetryTimer = null;
        return;
    }
    scheduleDashboardStatsRetry();
}

function validLibraryStats(data) {
    const lib = data && data.library;
    return Boolean(lib && ['movie', 'series', 'episode'].every(key => isFiniteCount(lib[key])));
}

function renderLibraryStatus(data) {
    const state = data?.library_status?.state || 'ready';
    const message = state === 'stale' ? '暂用上次统计' : (state === 'unavailable' ? '统计暂不可用，稍后重试' : '');
    const anchor = document.getElementById('lib-episodes');
    const card = anchor?.closest('.widget-item') || anchor?.parentElement?.parentElement;
    if (!card) return;
    let note = card.querySelector('[data-library-stats-status]');
    if (!message) { if (note) note.remove(); return; }
    if (!note) {
        note = document.createElement('div');
        note.dataset.libraryStatsStatus = '';
        note.className = 'text-[10px] text-amber-500 px-5 pb-2';
        card.appendChild(note);
    }
    note.textContent = message;
}

async function fetchDashboardData(userId, force = false) {
    const normalizedUserId = (userId === null || userId === undefined || String(userId).trim() === '') ? 'all' : String(userId).trim();
    const cacheKey = DASH_CACHE_KEY + '_' + normalizedUserId;
    let signal = null;
    let cachedData = null;
    try {
        let data = null;
        try {
            const cached = JSON.parse(localStorage.getItem(cacheKey));
            if (cached && validLibraryStats(cached.data)) cachedData = cached.data;
            const fresh = cachedData && Date.now() - Number(cached.ts || 0) < DASH_CACHE_TTL;
            if (!force && fresh) data = cachedData;
            // 全站 init 与独立统计使用不同缓存键。init 的可信馆藏仅作为
            // retry 失败时的 last-good，不得因此跳过本次网络请求或刷新时间。
            if (!cachedData && normalizedUserId === 'all') {
                const initCached = JSON.parse(localStorage.getItem('ep_dashboard_init_cache_v2'));
                const initDashboard = initCached?.data?.dashboard;
                if (validLibraryStats(initDashboard)) cachedData = initDashboard;
            }
        } catch (_) {}
        if (!data) {
            signal = getDashboardSignal();
            const json = await fetchJSON(`/api/stats/dashboard?user_id=${encodeURIComponent(normalizedUserId)}`, { noCache: true, signal });
            if (signal?.aborted || !document.getElementById('dashboard-grid')) return;
            if (json.status !== 'success') throw new Error('stats unavailable');
            data = json.data;
            const state = data?.library_status?.state || 'ready';
            if ((!validLibraryStats(data) || state === 'unavailable') && cachedData) {
                data = {...data, library: cachedData.library, library_status: {state: 'stale', message: '暂用上次统计'}};
            }
            if (validLibraryStats(data) && (data.library_status?.state || 'ready') === 'ready') {
                localStorage.setItem(cacheKey, JSON.stringify({ data, ts: Date.now() }));
            }
        }
        const lib = data.library || {};
        const setText = (id, val) => { const el = document.getElementById(id); if (el) el.textContent = val; };
        setText('lib-movies', isFiniteCount(lib.movie) ? lib.movie : '—');
        setText('lib-series', isFiniteCount(lib.series) ? lib.series : '—');
        setText('lib-episodes', isFiniteCount(lib.episode) ? lib.episode : '—');
        renderLibraryStatus(data);
        markDashboardStatsPending('library', (data.library_status?.state || 'ready') !== 'ready' || !validLibraryStats(data), normalizedUserId);
        setText('stat-plays', data.total_plays || '0');
        setText('stat-users', data.active_users || '0');
        setText('stat-duration', Math.round((data.total_duration || 0) / 3600) || '0');
    } catch (error) {
        if (error?.name === 'AbortError' || signal?.aborted) return;
        if (cachedData) {
            const lib = cachedData.library;
            const setText = (id, val) => { const el = document.getElementById(id); if (el) el.textContent = val; };
            setText('lib-movies', lib.movie); setText('lib-series', lib.series); setText('lib-episodes', lib.episode);
            renderLibraryStatus({library_status: {state: 'stale'}});
        } else {
            renderLibraryStatus({library_status: {state: 'unavailable'}});
        }
        markDashboardStatsPending('library', true, normalizedUserId);
    }
}

/* ---- 媒体库列表(stale-while-revalidate 缓存) ---- */
const LIB_CACHE_KEY = 'ep_libraries_cache_v3';
const LIB_CACHE_TTL = 600000; // 10分钟

// 手动刷新媒体库
let _librariesRefreshTs = 0;  // 刷新时间戳

function refreshLibraries(event) {
    event.stopPropagation();
    const icon = document.getElementById('libraries-refresh-icon');
    if (icon) icon.classList.add('fa-spin');

    // 更新刷新时间戳,强制图片重新加载
    _librariesRefreshTs = Date.now();

    // 清除前端缓存
    localStorage.removeItem(LIB_CACHE_KEY);

    // 清除后端图片缓存
    fetchJSON('/api/proxy/clear_cache', { method: 'POST' })
        .catch(() => {})  // 忽略错误,继续刷新
        .finally(() => {
            // 重新获取媒体库
            fetchLibraries().finally(() => {
                setTimeout(() => {
                    if (icon) icon.classList.remove('fa-spin');
                }, 500);
            });
        });
}

async function fetchLibraries() {
    const container = document.getElementById('library-container');
    // 先尝试缓存秒出
    try {
        const cached = JSON.parse(localStorage.getItem(LIB_CACHE_KEY));
        if (cached && cached.html) {
            container.innerHTML = cached.html;
            requestAnimationFrame(() => autoFitLibraryHeight());
            // 缓存未过期就不刷新
            if (Date.now() - cached.ts < LIB_CACHE_TTL) return;
        }
    } catch (_) {}
    // 请求新数据
    await fetchAndRender('/api/stats/libraries', container, (json) => {
        let html = '';
        json.data.forEach(lib => {
            // 🔥 添加版本参数,使用 ImageTag + 刷新时间戳
            const imageTag = lib.ImageTag || '';
            const tsParam = _librariesRefreshTs ? `&_ts=${_librariesRefreshTs}` : '';
            const versionParam = imageTag ? `?v=${imageTag}${tsParam}` : (tsParam ? `?${tsParam.slice(1)}` : '');
            const imgUrl = withHomeThumb(`/api/proxy/image/${encodeURIComponent(lib.Id)}/primary${versionParam}`);
            const name = escapeHtml(lib.Name);
            html += `<div onclick="jumpToLibrary('${escapeHtml(lib.Id)}')" class="lib-card relative aspect-video rounded-2xl overflow-hidden cursor-pointer bg-gray-200 dark:bg-apple-hoverDark">
                <img src="${imgUrl}" class="lib-cover" alt="${name}" onload="autoFitLibraryHeight()" onerror="this.src='/static/img/logo-app-320.png'" loading="lazy">
                <div class="absolute bottom-0 inset-x-0 p-3 pb-3 flex justify-center items-end bg-gradient-to-t from-black/60 to-transparent"><h4 class="text-white font-semibold text-sm md:text-[15px] truncate w-full text-center tracking-widest drop-shadow-md">${name}</h4></div>
            </div>`;
        });
        container.innerHTML = html;
        localStorage.setItem(LIB_CACHE_KEY, JSON.stringify({ html, ts: Date.now() }));
        requestAnimationFrame(() => autoFitLibraryHeight());
    }, { checkFn: j => j.status === 'success' && j.data && j.data.length > 0, emptyText: '暂无媒体库' });
}

/* ---- 最近入库(stale-while-revalidate 缓存) ---- */
const LATEST_CACHE_KEY = 'ep_latest_cache_v3';  // v3: 角标移入封面容器右上角，强制清理旧缓存
const LATEST_CACHE_TTL = 600000;

function buildLatestHtml(data) {
    let html = '';
    data.forEach(item => {
        // 🔥 封面优先 TMDB URL,否则使用代理 API
        const poster = item.Poster || '';
        let imgUrl;
        if (poster && poster.includes('image.tmdb.org')) {
            imgUrl = poster;
        } else {
            // 🔥 添加版本参数,使用 ImageTag 作为版本标识
            const imageTag = item.ImageTag || '';
            const versionParam = imageTag ? `?v=${imageTag}` : '';
            imgUrl = withHomeThumb(`/api/proxy/image/${encodeURIComponent(item.Id)}/primary${versionParam}`);
        }
        let title = item.Name;
        let badge = '';
        let titleSuffix = ''; // 标题后缀:集数范围
        // 🔥 处理剧集集数范围显示 - Type 是 'Series' 而不是 'Episode'
        if (item.Type === 'Series' && (item.SeasonIndex != null || item.SeasonIndex !== undefined)) {
            const epCount = item.EpisodeCount || 1;
            const epMin = item.EpisodeMin;
            const epMax = item.EpisodeMax;
            const seasonLabel = item.SeasonIndex != null ? `S${String(item.SeasonIndex).padStart(2,'0')}` : '';
            // 多集入库:显示 +N 徽章,标题显示完整集数范围
            if (epCount > 1 && epMin != null && epMax != null) {
                badge = `<span class="absolute top-1.5 right-1.5 bg-brand-500/95 text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">+${epCount}</span>`;
                titleSuffix = `<span class="text-[10px] text-gray-400 dark:text-gray-500 ml-1 font-mono">${seasonLabel}E${String(epMin).padStart(2,'0')}-E${String(epMax).padStart(2,'0')}</span>`;
            } else if (epMin != null) {
                // 单集或连续集
                if (epMin === epMax || epCount === 1) {
                    badge = `<span class="absolute top-1.5 right-1.5 bg-black/75 text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">${seasonLabel}E${String(epMin).padStart(2,'0')}</span>`;
                } else if (epMax != null) {
                    badge = `<span class="absolute top-1.5 right-1.5 bg-black/75 text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">${seasonLabel}E${String(epMin).padStart(2,'0')}-${String(epMax).padStart(2,'0')}</span>`;
                    titleSuffix = `<span class="text-[10px] text-gray-400 dark:text-gray-500 ml-1 font-mono">${seasonLabel}E${String(epMin).padStart(2,'0')}-E${String(epMax).padStart(2,'0')}</span>`;
                }
            } else if (item.SeasonIndex != null) {
                // 只有季信息
                badge = `<span class="absolute top-1.5 right-1.5 bg-black/75 text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">S${String(item.SeasonIndex).padStart(2,'0')}</span>`;
            }
            if (item.SeriesName) {
                title = item.SeriesName;
            }
        }
        html += `<div onclick="jumpToEmby('${escapeHtml(item.Id)}')" class="poster-card cursor-pointer">
            <div class="poster-img-wrap bg-gray-100 dark:bg-apple-hoverDark border border-gray-100 dark:border-white/5">
                ${badge}<img src="${imgUrl}" loading="lazy" class="transition-all duration-300 opacity-0" onload="this.style.opacity='1'" onerror="this.src='/static/img/logo-app-320.png';this.style.opacity='1'">
            </div>
            <div class="poster-title-wrap"><h4 class="poster-title font-medium text-gray-900 dark:text-gray-100 leading-tight transition-colors line-clamp-2">${escapeHtml(title)}${titleSuffix}</h4></div>
        </div>`;
    });
    return html;
}

async function fetchLatest() {
    const container = document.getElementById('latest-container');

    // 🔥 先从缓存渲染(秒出)
    let cachedHtml = '';
    try {
        const cached = JSON.parse(localStorage.getItem(LATEST_CACHE_KEY));
        if (cached && cached.html) {
            cachedHtml = cached.html;
            container.innerHTML = cachedHtml;
            requestAnimationFrame(() => autoFitPosterGrid('widget-latest', 'latest-container', 2));
        }
    } catch (_) {}

    // 🔥 使用全局 AbortSignal(如果存在)
    const options = {};
    if (window._dashboardAbortController && window._dashboardAbortController.signal) {
        options.signal = window._dashboardAbortController.signal;
    }

    // 🔥 不 await,让请求异步进行(不阻塞)
    fetchAndRender('/api/stats/latest?limit=30', container, (json) => {
        const html = buildLatestHtml(json.data);
        if (html !== cachedHtml) {
            container.innerHTML = html;
            localStorage.setItem(LATEST_CACHE_KEY, JSON.stringify({ html, ts: Date.now() }));
            requestAnimationFrame(() => autoFitPosterGrid('widget-latest', 'latest-container', 2));
        }
    }, { checkFn: j => j.status === 'success' && j.data && j.data.length > 0, ...options });
}

/* ---- 最近播放(缓存优先 + 后台刷新) ---- */
const RECENT_CACHE_KEY = 'ep_recent_play_cache';
const RECENT_CACHE_VERSION = 7;
const RECENT_CACHE_TTL = 300000; // 5分钟(播放变化比入库频繁)

function recentPosterLoaded(image) {
    if (image._recentRetryTimer) {
        clearTimeout(image._recentRetryTimer);
        image._recentRetryTimer = null;
    }
    image.dataset.recentPosterState = 'loaded';
    image.style.opacity = '1';
}

function retryRecentPoster(image) {
    if (!image || !image.isConnected) return;
    const retry = Number(image.dataset.recentRetry || '0');
    if (retry >= 2) {
        image.onerror = null;
        image.onload = null;
        image.dataset.recentPosterState = 'fallback';
        image.src = '/static/img/logo-app-320.png';
        image.style.opacity = '1';
        return;
    }
    image.dataset.recentRetry = String(retry + 1);
    image.dataset.recentPosterState = 'retrying';
    const original = image.dataset.recentSrc || image.src;
    const separator = original.includes('?') ? '&' : '?';
    const retrySrc = `${original}${separator}nocache=true&_retry=${Date.now()}`;
    image._recentRetryTimer = setTimeout(() => {
        image._recentRetryTimer = null;
        if (!image.isConnected) return;
        image.src = retrySrc;
        image.dataset.recentPosterState = 'loading';
    }, retry === 0 ? 800 : 2400);
}

function recentInteger(value) {
    if (value === null || value === undefined || typeof value === 'boolean') return null;
    if (typeof value === 'string' && value.trim() === '') return null;
    const number = Number(value);
    return Number.isInteger(number) && number >= 0 ? number : null;
}

function recentFormatSeasonEpisode(season, episode) {
    return `S${String(season).padStart(2, '0')}E${String(episode).padStart(2, '0')}`;
}

function recentCompareEpisodeTuple(a, b) {
    if (a.season !== b.season) return a.season - b.season;
    return a.episode - b.episode;
}

const RECENT_SE_REGEX = /(?:^|[^A-Za-z0-9])S(\d{1,4})(?:\s*E|\s*,\s*Ep?\.?\s*)(\d{1,4})(?![A-Za-z0-9])/i;
const RECENT_SE_TITLE_CUT_REGEX = /\s*(?:[-·–—]\s*)?S\d{1,4}(?:\s*E|\s*,\s*Ep?\.?\s*)\d{1,4}(?![A-Za-z0-9])/i;
const RECENT_CN_TITLE_CUT_REGEX = /\s*(?:[-·–—]\s*|\s+)第\s*\d{1,5}\s*[集话期]/;
const RECENT_CN_EP_REGEX = /第\s*(\d{1,5})\s*[集话期]/;

function recentEpisodeIdentity(item) {
    if (!item || typeof item !== 'object') return null;
    let season = recentInteger(item.SeasonIndex ?? item.ParentIndexNumber);
    let episode = recentInteger(item.EpisodeIndex ?? item.IndexNumber);
    if (season === null || episode === null) {
        const text = `${item.ItemName || ''} ${item.DisplayName || ''}`;
        const match = text.match(RECENT_SE_REGEX);
        if (match) {
            if (season === null) season = Number(match[1]);
            if (episode === null) episode = Number(match[2]);
        }
    }
    return season !== null && episode !== null ? { season, episode } : null;
}

function recentConfidentSeriesTitle(item) {
    if (!item || typeof item !== 'object') return '';
    const explicit = String(item.SeriesName || '').trim();
    if (explicit) return explicit;
    const raw = String(item.DisplayName || item.ItemName || '').trim();
    const seMarker = raw.search(RECENT_SE_TITLE_CUT_REGEX);
    if (seMarker > 0) return raw.slice(0, seMarker).trim();
    const epMarker = raw.search(RECENT_CN_TITLE_CUT_REGEX);
    if (epMarker > 0) return raw.slice(0, epMarker).trim();
    return '';
}

function recentSeriesTitle(item) {
    if (!item || typeof item !== 'object') return '';
    const confident = recentConfidentSeriesTitle(item);
    if (confident) return confident;
    return String(item.DisplayName || item.ItemName || '').trim();
}

function recentIsSeriesEntry(item, episode = recentEpisodeIdentity(item)) {
    if (!item || typeof item !== 'object') return false;
    if (episode !== null) return true;
    if (String(item.SeriesId || item.SeriesItemId || '').trim()) return true;
    if (String(item.SeriesName || '').trim()) return true;
    const itemType = String(item.ItemType || item.Type || '').trim().toLowerCase();
    if (itemType === 'episode' || itemType === 'series' || itemType === 'season') return true;
    if (itemType !== 'audio') {
        const raw = String(item.DisplayName || item.ItemName || '').trim();
        if (raw.search(RECENT_CN_TITLE_CUT_REGEX) > 0) return true;
    }
    return false;
}

function recentSeriesKey(item, episode = recentEpisodeIdentity(item)) {
    if (!item || typeof item !== 'object') return '';
    const seriesId = String(item.SeriesId || item.SeriesItemId || '').trim();
    if (seriesId) return `id:${seriesId}`;
    if (!recentIsSeriesEntry(item, episode)) return '';
    const itemType = String(item.ItemType || item.Type || '').trim().toLowerCase();
    const itemId = String(item.ItemId || item.Id || '').trim();
    const posterId = String(item.PosterItemId || '').trim();
    if ((itemType === 'episode' || episode !== null) && posterId && posterId !== itemId) {
        return `id:${posterId}`;
    }
    const title = recentSeriesTitle(item).toLocaleLowerCase();
    return title ? `name:${title}` : '';
}

function recentDisplayName(item) {
    if (!item || typeof item !== 'object') return '';
    const distinct = recentInteger(item._recentDistinctEpisodeCount);
    if (distinct !== null && distinct <= 1) {
        return String(item.DisplayName || item.ItemName || '');
    }
    const minSeason = recentInteger(item._recentMinSeason ?? item._recentSeasonIndex);
    const maxSeason = recentInteger(item._recentMaxSeason ?? item._recentSeasonIndex);
    const first = recentInteger(item._recentMinEpisode);
    const last = recentInteger(item._recentMaxEpisode);
    const series = recentSeriesTitle(item);
    if (minSeason === null || maxSeason === null || first === null || last === null) {
        if (distinct !== null && distinct > 1 && series) return series;
        return String(item.DisplayName || item.ItemName || '');
    }
    if (minSeason === maxSeason && first === last) {
        if (distinct !== null && distinct > 1 && series) return series;
        return String(item.DisplayName || item.ItemName || '');
    }
    const range = minSeason === maxSeason
        ? `${recentFormatSeasonEpisode(minSeason, first)}-E${String(last).padStart(2, '0')}`
        : `${recentFormatSeasonEpisode(minSeason, first)}-${recentFormatSeasonEpisode(maxSeason, last)}`;
    return series ? `${series} · ${range}` : range;
}

function collapseRecentConsecutive(data) {
    const collapsed = [];
    const seriesGroups = new Map();
    const exactGroups = new Map();

    const syncSeriesCard = (state) => {
        const card = state.card;
        card._recentDistinctEpisodeCount = state.episodeTokens.size;
        card._recentMinSeason = state.minEp ? state.minEp.season : null;
        card._recentMinEpisode = state.minEp ? state.minEp.episode : null;
        card._recentMaxSeason = state.maxEp ? state.maxEp.season : null;
        card._recentMaxEpisode = state.maxEp ? state.maxEp.episode : null;
        card._recentSeasonIndex = (state.minEp && state.maxEp && state.minEp.season === state.maxEp.season)
            ? state.minEp.season
            : (state.minEp ? state.minEp.season : null);
    };

    (Array.isArray(data) ? data : []).forEach(item => {
        if (!item || typeof item !== 'object') return;
        const identity = String(item.ItemId || item.Id || '').trim();
        const title = String(item.DisplayName || item.ItemName || '').trim();
        const user = String(item.UserName || item.User || item.UserId || '').trim();
        const exactKey = `${identity || title}\u001f${user}`;
        const episode = recentEpisodeIdentity(item);
        const isSeries = recentIsSeriesEntry(item, episode);
        const seriesKey = isSeries ? recentSeriesKey(item, episode) : '';

        if (isSeries && seriesKey) {
            const idKey = seriesKey.startsWith('id:') ? seriesKey : '';
            const confidentTitle = recentConfidentSeriesTitle(item).toLocaleLowerCase();
            const nameKey = confidentTitle ? `name:${confidentTitle}` : (seriesKey.startsWith('name:') ? seriesKey : '');
            const userPrefix = `${user}\u001f`;

            let state = seriesGroups.get(userPrefix + seriesKey);
            if (!state && idKey && nameKey) {
                const byName = seriesGroups.get(userPrefix + nameKey);
                if (byName && !byName.idKey) {
                    state = byName;
                    state.idKey = idKey;
                    state.card._recentSeriesKey = idKey;
                    seriesGroups.set(userPrefix + idKey, state);
                }
            }

            const rawSeriesId = String(item.SeriesId || item.SeriesItemId || '').trim();
            const rawItemType = String(item.ItemType || item.Type || '').trim().toLowerCase();
            const hasDistinctEpisodeId = Boolean(identity) && identity !== rawSeriesId && rawItemType !== 'series';
            const cnEpMatch = !episode ? `${item.ItemName || ''} ${item.DisplayName || ''}`.match(RECENT_CN_EP_REGEX) : null;
            const epToken = episode
                ? recentFormatSeasonEpisode(episode.season, episode.episode)
                : (hasDistinctEpisodeId
                    ? `id:${identity}`
                    : (cnEpMatch
                        ? `cn-ep:${Number(cnEpMatch[1])}`
                        : (title ? `title:${title.toLocaleLowerCase()}` : (identity ? `id:${identity}` : 'unknown'))));

            if (state) {
                const prevHadSeriesId = Boolean(String(state.card.SeriesId || state.card.SeriesItemId || '').trim());
                state.card._recentRepeatCount += 1;
                state.card._recentMergedCount += 1;
                if (!state.card.SeriesId && item.SeriesId) state.card.SeriesId = item.SeriesId;
                if (!state.card.SeriesItemId && item.SeriesItemId) state.card.SeriesItemId = item.SeriesItemId;
                if (!state.card.SeriesName && item.SeriesName) state.card.SeriesName = item.SeriesName;
                if (!state.card.PosterItemId && item.PosterItemId) {
                    state.card.PosterItemId = item.PosterItemId;
                    if (!state.card.ImageTag && item.ImageTag) state.card.ImageTag = item.ImageTag;
                } else if (
                    !state.card.ImageTag
                    && item.ImageTag
                    && (state.card.PosterItemId || state.card.ItemId || state.card.Id || '') === (item.PosterItemId || item.ItemId || item.Id || '')
                ) {
                    state.card.ImageTag = item.ImageTag;
                }
                const itemHasSeriesId = Boolean(String(item.SeriesId || item.SeriesItemId || '').trim());
                if ((!state.card.ItemUrl || (!prevHadSeriesId && itemHasSeriesId)) && item.ItemUrl) {
                    state.card.ItemUrl = item.ItemUrl;
                }
                state.episodeTokens.add(epToken);
                if (episode) {
                    if (!state.minEp || recentCompareEpisodeTuple(episode, state.minEp) < 0) {
                        state.minEp = { season: episode.season, episode: episode.episode };
                    }
                    if (!state.maxEp || recentCompareEpisodeTuple(episode, state.maxEp) > 0) {
                        state.maxEp = { season: episode.season, episode: episode.episode };
                    }
                }
                if (nameKey && !seriesGroups.has(userPrefix + nameKey)) {
                    seriesGroups.set(userPrefix + nameKey, state);
                }
                syncSeriesCard(state);
                return;
            }

            const copy = {
                ...item,
                _recentRepeatCount: 1,
                _recentMergedCount: 1,
                _recentExactKey: exactKey,
                _recentSeriesKey: seriesKey,
                _recentUser: user,
                _recentSeasonIndex: episode ? episode.season : null,
                _recentMinSeason: episode ? episode.season : null,
                _recentMinEpisode: episode ? episode.episode : null,
                _recentMaxSeason: episode ? episode.season : null,
                _recentMaxEpisode: episode ? episode.episode : null,
                _recentDistinctEpisodeCount: 1,
            };
            state = {
                card: copy,
                idKey,
                episodeTokens: new Set([epToken]),
                minEp: episode ? { season: episode.season, episode: episode.episode } : null,
                maxEp: episode ? { season: episode.season, episode: episode.episode } : null,
            };
            seriesGroups.set(userPrefix + seriesKey, state);
            if (nameKey && !seriesGroups.has(userPrefix + nameKey)) {
                seriesGroups.set(userPrefix + nameKey, state);
            }
            syncSeriesCard(state);
            collapsed.push(copy);
            return;
        }

        const canDedupeExact = Boolean(identity || title);
        const existingCard = canDedupeExact ? exactGroups.get(exactKey) : null;
        if (existingCard) {
            existingCard._recentRepeatCount += 1;
            existingCard._recentMergedCount += 1;
            if (!existingCard.PosterItemId && item.PosterItemId) {
                existingCard.PosterItemId = item.PosterItemId;
                if (!existingCard.ImageTag && item.ImageTag) existingCard.ImageTag = item.ImageTag;
            } else if (
                !existingCard.ImageTag
                && item.ImageTag
                && (existingCard.PosterItemId || existingCard.ItemId || existingCard.Id || '') === (item.PosterItemId || item.ItemId || item.Id || '')
            ) {
                existingCard.ImageTag = item.ImageTag;
            }
            if (!existingCard.ItemUrl && item.ItemUrl) existingCard.ItemUrl = item.ItemUrl;
            return;
        }

        const copy = {
            ...item,
            _recentRepeatCount: 1,
            _recentMergedCount: 1,
            _recentExactKey: exactKey,
            _recentSeriesKey: '',
            _recentUser: user,
            _recentSeasonIndex: null,
            _recentMinSeason: null,
            _recentMinEpisode: null,
            _recentMaxSeason: null,
            _recentMaxEpisode: null,
            _recentDistinctEpisodeCount: 0,
        };
        if (canDedupeExact) {
            exactGroups.set(exactKey, copy);
        }
        collapsed.push(copy);
    });
    return collapsed;
}

function recentJumpTarget(item) {
    if (!item || typeof item !== 'object') return null;
    const isFbz = Boolean(window.EmbyLinks && window.EmbyLinks.style === 'fbz');
    const isFbzRoutableId = (id) => Boolean(id) && !/^\d+$/.test(id);
    const itemId = String(item.ItemId || item.Id || '').trim();
    const seriesId = String(item.SeriesId || item.SeriesItemId || '').trim();
    const posterId = String(item.PosterItemId || '').trim();
    const rawType = String(item.ItemType || item.Type || '').trim();
    const lowerType = rawType.toLowerCase();
    const rawUrl = String(item.ItemUrl || '').trim();
    const episode = recentEpisodeIdentity(item);

    if (isFbz) {
        if (recentIsSeriesEntry(item, episode)) {
            const seriesTarget = isFbzRoutableId(seriesId)
                ? seriesId
                : (((lowerType === 'episode' || lowerType === 'season' || episode !== null) && posterId && posterId !== itemId && isFbzRoutableId(posterId))
                    ? posterId
                    : ((lowerType === 'series' && isFbzRoutableId(itemId)) ? itemId : ''));
            const urlRoute = extractFbzUrlRoute(rawUrl);
            const trustedSeriesUrl = isSafeLibraryOpenUrl(rawUrl)
                ? rawUrl
                : ((urlRoute
                    && urlRoute.kind === 'tv'
                    && isFbzRoutableId(urlRoute.id)
                    && (seriesTarget ? urlRoute.id === seriesTarget : (lowerType === 'series' || urlRoute.id !== itemId)))
                    ? rawUrl
                    : '');
            const resolvedSeriesId = seriesTarget || (!isSafeLibraryOpenUrl(trustedSeriesUrl) && trustedSeriesUrl && urlRoute ? urlRoute.id : '');
            if (resolvedSeriesId || trustedSeriesUrl) {
                return { id: resolvedSeriesId, type: 'Series', url: trustedSeriesUrl };
            }
            if (isFbzRoutableId(itemId)) {
                const fallbackType = lowerType === 'season' ? 'Season' : 'Episode';
                if (window.EmbyLinks && typeof window.EmbyLinks.openPath === 'function') {
                    return {
                        id: '',
                        type: fallbackType,
                        url: window.EmbyLinks.openPath(itemId, { mediaType: fallbackType, name: recentSeriesTitle(item) }),
                    };
                }
                return { id: itemId, type: 'Series', url: '' };
            }
            return null;
        }
        const urlRoute = extractFbzUrlRoute(rawUrl);
        const trustedItemUrl = (isSafeLibraryOpenUrl(rawUrl) || (urlRoute && isFbzRoutableId(urlRoute.id))) ? rawUrl : '';
        if (trustedItemUrl || isFbzRoutableId(itemId)) {
            return { id: isFbzRoutableId(itemId) ? itemId : '', type: rawType || 'Movie', url: trustedItemUrl };
        }
        return null;
    }

    const targetId = itemId || seriesId;
    if (targetId || rawUrl) {
        return { id: targetId, type: rawType, url: targetId ? '' : rawUrl };
    }
    return null;
}

function buildRecentHtml(data) {
    let html = '';
    collapseRecentConsecutive(data).slice(0, 60).forEach(item => {
        const itemId = item.ItemId || item.Id || '';
        const posterId = item.PosterItemId || itemId;
        // 🔥 添加版本参数,使用 ImageTag 作为版本标识
        const imageTag = item.ImageTag || '';
        const versionParam = imageTag ? `?v=${imageTag}` : '';
        const imgUrl = withHomeThumb(`/api/proxy/image/${encodeURIComponent(posterId)}/primary${versionParam}`);
        const repeatBadge = item._recentDistinctEpisodeCount > 1
            ? `<span class="absolute top-1.5 right-1.5 bg-black/60 text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md z-10">${item._recentDistinctEpisodeCount} 集</span>`
            : (item._recentRepeatCount > 1 ? `<span class="absolute top-1.5 right-1.5 bg-black/60 text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md z-10">×${item._recentRepeatCount}</span>` : '');
        const jump = recentJumpTarget(item);
        const cardAttrs = jump
            ? `data-jump-id="${escapeHtml(jump.id)}" data-jump-type="${escapeHtml(jump.type)}" data-jump-url="${escapeHtml(jump.url)}" onclick="jumpToEmby(this.dataset.jumpId, this.dataset.jumpType, this.dataset.jumpUrl)" class="poster-card cursor-pointer"`
            : 'class="poster-card cursor-default"';
        html += `<div ${cardAttrs}>
            <div class="poster-img-wrap bg-gray-100 dark:bg-apple-hoverDark border border-gray-100 dark:border-white/5">
                ${repeatBadge}<img src="${escapeHtml(imgUrl)}" data-recent-src="${escapeHtml(imgUrl)}" data-recent-retry="0" data-recent-poster-state="loading" loading="lazy" decoding="async" class="transition-all duration-300 opacity-0" onload="recentPosterLoaded(this)" onerror="retryRecentPoster(this)">
                <div class="absolute bottom-0 left-0 right-0 p-2 bg-gradient-to-t from-black/60 to-transparent flex items-end"><p class="text-[10px] text-white font-medium truncate flex items-center w-full drop-shadow-md"><i class="fa-solid fa-play text-[8px] mr-1.5 opacity-80"></i>${escapeHtml(item.UserName)}</p></div>
            </div>
            <div class="poster-title-wrap"><h4 class="poster-title font-medium text-gray-900 dark:text-gray-100 leading-tight transition-colors line-clamp-2">${escapeHtml(recentDisplayName(item))}</h4></div>
        </div>`;
    });
    return html;
}

async function fetchRecentActivity(userId) {
    const container = document.getElementById('recent-container');
    const safeUserId = (userId === null || userId === undefined || String(userId).trim() === '') ? 'all' : String(userId).trim();
    const cacheKey = RECENT_CACHE_KEY + '_' + safeUserId;

    // 🔥 先从缓存渲染(秒出)
    let cachedHtml = '';
    try {
        const cached = JSON.parse(localStorage.getItem(cacheKey));
        if (cached && cached.html && cached.version === RECENT_CACHE_VERSION) {
            cachedHtml = cached.html;
            container.innerHTML = cachedHtml;
            requestAnimationFrame(() => autoFitPosterGrid('widget-recent-play', 'recent-container', 2));
        }
    } catch (_) {}

    // 🔥 使用全局 AbortSignal(如果存在)
    const options = {};
    if (window._dashboardAbortController && window._dashboardAbortController.signal) {
        options.signal = window._dashboardAbortController.signal;
    }

    // 🔥 不 await,让请求异步进行(不阻塞)
    fetchAndRender(`/api/stats/recent?user_id=${encodeURIComponent(safeUserId)}&limit=100`, container, (json) => {
        const html = buildRecentHtml(json.data);
        if (html !== cachedHtml) {
            container.innerHTML = html;
            try {
                localStorage.setItem(cacheKey, JSON.stringify({ html, ts: Date.now(), version: RECENT_CACHE_VERSION }));
            } catch (_) {}
            requestAnimationFrame(() => autoFitPosterGrid('widget-recent-play', 'recent-container', 2));
        }
    }, { checkFn: j => j.status === 'success' && j.data && j.data.length > 0, ...options });
}

/* ---- 白金观影榜 ---- */
let currentTopPeriod = 'all';
function switchTopUsers(period) {
    currentTopPeriod = period;
    ['yesterday', 'day', 'week', 'month', 'all'].forEach(p => {
        const btn = document.getElementById(`top-btn-${p}`);
        if (!btn) return;
        btn.className = p === period
            ? 'top-users-btn rounded bg-white dark:bg-gray-600 shadow-sm text-gray-900 dark:text-white transition font-medium'
            : 'top-users-btn rounded text-gray-500 hover:text-gray-900 dark:hover:text-white transition';
    });
    fetchTopUsers(period);
}

async function fetchTopUsers(period) {
    const container = document.getElementById('top-users-container');
    container.innerHTML = '<div class="flex justify-center items-center h-32"><i class="fa-solid fa-spinner fa-spin text-gray-300"></i></div>';
    // 🔥 不 await,使用 AbortSignal
    fetchAndRender(`/api/stats/top_users_list?period=${period}`, container, (json) => {
        let html = '';
        json.data.forEach((user, index) => {
            const rankClass = index === 0 ? 'bg-brand-500 text-white' : index === 1 ? 'bg-gray-800 text-white dark:bg-gray-300 dark:text-black' : index === 2 ? 'bg-gray-400 text-white dark:bg-gray-600 dark:text-white' : 'bg-gray-100 text-gray-500 dark:bg-apple-hoverDark dark:text-gray-400';
            const userName = escapeHtml(user.UserName);
                        html += `<div onclick="jumpToUserInsight('${escapeHtml(user.UserId)}')" class="user-rank-card flex items-center justify-between p-2.5 rounded-xl">
                <div class="flex items-center min-w-0">
                    <div class="top-users-rank-num rounded-md ${rankClass} flex items-center justify-center font-bold mr-3 shrink-0 shadow-sm">${index + 1}</div>
                    <div class="top-users-avatar relative rounded-full overflow-hidden bg-gray-100 dark:bg-apple-hoverDark shrink-0 mr-3 shadow-sm ring-1 ring-black/5 dark:ring-white/10 flex items-center justify-center">
                        <i class="fa-regular fa-user text-gray-500 dark:text-gray-300 text-sm absolute z-0" aria-hidden="true"></i>
                        <img src="/api/proxy/user_image/${encodeURIComponent(user.UserId)}" onload="this.style.opacity='1'" onerror="this.style.opacity='0'" class="absolute inset-0 w-full h-full object-cover opacity-0 transition-opacity duration-300 z-10">
                    </div>
                    <div class="truncate"><p class="top-users-name font-medium text-gray-900 dark:text-white truncate">${userName}</p><p class="top-users-meta text-gray-500 mt-0.5">${user.Plays} 次播放</p></div>
                </div>
                <div class="flex items-center pl-3"><p class="top-users-hours font-semibold text-gray-900 dark:text-white tracking-tight text-right w-12">${(user.TotalTime/3600).toFixed(1)}<span class="top-users-hours-unit font-normal opacity-60 ml-0.5">h</span></p><i class="fa-solid fa-chevron-right text-[10px] text-gray-300 dark:text-gray-600 user-rank-arrow ml-2"></i></div>
            </div>`;
        });
        container.innerHTML = html;
    }, { checkFn: j => j.status === 'success' && j.data && j.data.length > 0, signal: getDashboardSignal() });
}

/* ---- 今日追剧日历 ---- */
let _todayCalendarTimer = null;
let _todayCalendarPolls = 0;
function releaseCalendarPoster(image) {
    const release = image._calendarRelease;
    image._calendarRelease = null;
    if (release) release();
}

function calendarPosterLoaded(image) {
    clearTimeout(image._calendarRetryTimer);
    image.dataset.calendarState = 'loaded';
    releaseCalendarPoster(image);
}

function retryCalendarPoster(image) {
    if (!image.isConnected) {
        clearTimeout(image._calendarRetryTimer);
        releaseCalendarPoster(image);
        return;
    }
    if (image.dataset.calendarState === 'retrying') return;
    const source = image.dataset.calendarSrc;
    const attempts = Number(image.dataset.calendarRetry || 0);
    if (!source || attempts >= 2) {
        const tmdb = image.dataset.calendarTmdb;
        if (tmdb && image.dataset.calendarTmdbTried !== '1') {
            image.dataset.calendarTmdbTried = '1';
            image.dataset.calendarState = 'loading';
            image.src = tmdb;
            return;
        }
        image.onerror = null;
        image.onload = null;
        image.dataset.calendarState = 'fallback';
        image.src = '/static/img/logo-app-2.png';
        releaseCalendarPoster(image);
        return;
    }
    image.dataset.calendarState = 'retrying';
    image.dataset.calendarRetry = String(attempts + 1);
    image._calendarRetryTimer = setTimeout(() => {
        if (!image.isConnected || image.dataset.calendarState === 'loaded') {
            releaseCalendarPoster(image);
            return;
        }
        image.dataset.calendarState = 'loading';
        const retryUrl = new URL(source, window.location.origin);
        retryUrl.searchParams.set('nocache', 'true');
        retryUrl.searchParams.set('_retry', String(Date.now()));
        image.src = retryUrl.pathname + retryUrl.search;
    }, attempts === 0 ? 800 : 2400);
}

function stopCalendarPosters(container) {
    const loader = container._calendarPosters;
    if (!loader) return;
    loader.stopped = true;
    loader.observer?.disconnect();
    loader.pending.length = 0;
    loader.active.forEach(image => {
        clearTimeout(image._calendarRetryTimer);
        image.onload = null;
        image.onerror = null;
        image._calendarRelease = null;
    });
    loader.active.clear();
    container._calendarPosters = null;
}

function loadCalendarPosters(container, retryFailed = false) {
    let loader = container._calendarPosters;
    if (!loader) {
        loader = { active: new Set(), pending: [], observer: null, stopped: false };
        loader.pump = () => {
            while (!loader.stopped && loader.active.size < 2 && loader.pending.length) {
                const image = loader.pending.shift();
                if (!image.isConnected) continue;
                loader.active.add(image);
                image._calendarRelease = () => {
                    loader.active.delete(image);
                    loader.pump();
                };
                image.onload = () => calendarPosterLoaded(image);
                image.onerror = () => retryCalendarPoster(image);
                image.dataset.calendarState = 'loading';
                image.src = image.dataset.calendarSrc;
            }
        };
        loader.enqueue = image => {
            if (loader.stopped || !image.isConnected || image.dataset.calendarState !== 'pending') return;
            image.dataset.calendarState = 'queued';
            loader.pending.push(image);
            loader.pump();
        };
        if (typeof IntersectionObserver !== 'undefined') {
            loader.observer = new IntersectionObserver(entries => {
                entries.forEach(entry => {
                    if (!entry.isIntersecting) return;
                    loader.observer.unobserve(entry.target);
                    loader.enqueue(entry.target);
                });
            }, { root: container, rootMargin: '64px 0px' });
        }
        container._calendarPosters = loader;
    }
    container.querySelectorAll('img[data-calendar-src]').forEach(image => {
        if (!image.dataset.calendarSrc) return;
        if (retryFailed && image.dataset.calendarState === 'fallback') {
            image.dataset.calendarRetry = '0';
            image.dataset.calendarState = 'pending';
        }
        if (image.dataset.calendarState !== 'pending') return;
        if (loader.observer) loader.observer.observe(image);
        else loader.enqueue(image);
    });
}

async function fetchTodayCalendar(poll = false) {
    clearTimeout(_todayCalendarTimer);
    if (!poll) _todayCalendarPolls = 0;
    const c = document.getElementById('calendar-today-container');
    if (!c) return;
    const signal = getDashboardSignal();
    // 🔥 使用 AbortSignal
    try {
        const json = await fetchJSON('/api/calendar/weekly?compact=1', { signal, noCache: true });
        if (signal?.aborted) return;
        if (json.error || !json.days) { stopCalendarPosters(c); c.innerHTML = `<div class="text-[13px] text-gray-400 text-center py-8">${escapeHtml(json.error || '排期查询失败，请打开详情查看')}</div>`; return; }
        if (json.updating && !document.hidden && ++_todayCalendarPolls <= 200) {
            _todayCalendarTimer = setTimeout(() => {
                if (!signal?.aborted && document.getElementById('calendar-today-container') === c) fetchTodayCalendar(true);
            }, 3000);
        }
        const today = json.days.find(d => d.is_today);
        if (!today || !today.items || today.items.length === 0) { stopCalendarPosters(c); c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-8">今天暂无可展示的剧集排期</div>'; return; }
        // 首页卡片只展示排期，详细查询进度保留在追剧日历页面。
        let html = '';
        today.items.forEach(ep => {
            const stMap = { ready: { cls: 'bg-emerald-500', label: '已入库' }, missing: { cls: 'bg-red-500', label: '缺失' }, today: { cls: 'bg-amber-500', label: '今日' }, upcoming: { cls: 'bg-gray-400', label: '待播' } };
            const s = stMap[ep.status] || stMap.upcoming;
            const epNum = typeof ep.episode === 'string' ? `E${ep.episode}` : `E${String(ep.episode).padStart(2,'0')}`;
            const resolved = typeof window.resolveCalendarPosterSources === 'function'
                ? window.resolveCalendarPosterSources(ep, { size: 'w185', fallbackImg: '/static/img/logo-app-2.png' })
                : (() => {
                    let sid = '';
                    for (const c of [ep.emby_series_id, ep.series_id, ep.emby_id, ep.emby_item_id]) {
                        if (isSafeWidgetItemId(c)) {
                            sid = String(c).trim();
                            break;
                        }
                    }
                    const p = sid ? `/api/proxy/image/${encodeURIComponent(sid)}/primary` : '';
                    return p ? { primary: p, fallback: '', hasPoster: true } : { primary: '/static/img/logo-app-2.png', fallback: '', hasPoster: false };
                })();
            const maybeThumb = url => (url && (url.startsWith('/api/proxy/image/') || url.startsWith('/api/proxy/smart_image')))
                ? withHomeThumb(url)
                : url;
            const primaryPoster = resolved.hasPoster ? maybeThumb(resolved.primary) : '';
            const fallbackPoster = resolved.fallback ? maybeThumb(resolved.fallback) : '';
            const posterPlaceholder = 'data:image/svg+xml,%3Csvg xmlns=%27http://www.w3.org/2000/svg%27 width=%271%27 height=%271%27%3E%3Crect width=%271%27 height=%271%27 fill=%27%23e5e7eb%27/%3E%3C/svg%3E';
            html += `<div class="flex items-center gap-3 p-2 rounded-xl hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
                <div class="cal-poster rounded-lg overflow-hidden bg-gray-100 dark:bg-gray-800 shrink-0 shadow-sm"><img src="${primaryPoster ? posterPlaceholder : '/static/img/logo-app-2.png'}" data-calendar-src="${escapeHtml(primaryPoster)}" data-calendar-state="${primaryPoster ? 'pending' : 'fallback'}" data-calendar-tmdb="${escapeHtml(fallbackPoster)}" alt="${escapeHtml(ep.series_name)}" class="w-full h-full object-cover" decoding="async"></div>
                <div class="flex-1 min-w-0">
                    <p class="cal-series-name font-semibold text-gray-800 dark:text-gray-200 truncate">${escapeHtml(ep.series_name)}</p>
                    <p class="cal-ep-num text-gray-500 mt-0.5">S${String(ep.season).padStart(2,'0')}${epNum}</p>
                </div>
                <span class="cal-badge font-bold text-white rounded-full ${s.cls} shrink-0 shadow-sm">${s.label}</span>
            </div>`;
        });
        if (c._calendarMarkup !== html || !c.querySelector('img[data-calendar-src]')) {
            stopCalendarPosters(c);
            c.innerHTML = html;
            c._calendarMarkup = html;
        }
        loadCalendarPosters(c, !poll);
    } catch (e) {
        if (e.name !== 'AbortError') {
            stopCalendarPosters(c);
            c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-8">加载失败</div>';
        }
    }
}

/* ---- 媒体库质量 ---- */
async function fetchQualityChart() {
    const c = document.getElementById('quality-container');
    // 🔥 不 await,使用 AbortSignal
    fetchAndRender('/api/insight/quality?compact=1', c, (json) => {
        const data = json.data || {};
        const m = data.movies || {};
        const counts = data.counts || {};
        const countOf = (key) => typeof counts[key] === 'number' ? counts[key] : (m[key] || []).length;
        const items = [
            { label: '4K', count: countOf('4k'), color: 'bg-cyan-500', bg: 'bg-cyan-100 dark:bg-cyan-500/15' },
            { label: '1080P', count: countOf('1080p'), color: 'bg-blue-500', bg: 'bg-blue-100 dark:bg-blue-500/15' },
            { label: '720P', count: countOf('720p'), color: 'bg-violet-500', bg: 'bg-violet-100 dark:bg-violet-500/15' },
            { label: 'SD', count: countOf('sd'), color: 'bg-gray-400', bg: 'bg-gray-100 dark:bg-gray-500/15' }
        ];
        const total = items.reduce((a, b) => a + b.count, 0) || 1;
        let html = '<div class="w-full space-y-3">';
        items.forEach(it => {
            const pct = Math.round(it.count / total * 100);
            html += `<div><div class="flex justify-between text-[11px] font-bold mb-1"><span class="text-gray-600 dark:text-gray-400">${it.label}</span><span class="text-gray-800 dark:text-gray-200 font-mono">${it.count} <span class="text-gray-400 font-normal">(${pct}%)</span></span></div><div class="w-full h-2 rounded-full ${it.bg} overflow-hidden"><div class="${it.color} h-2 rounded-full transition-all duration-700 ease-out" style="width:${pct}%"></div></div></div>`;
        });
        const hevc = countOf('hevc'); const h264 = countOf('h264');
        if (hevc + h264 > 0) {
            html += `<div class="flex gap-3 mt-2 pt-2 border-t border-gray-100 dark:border-white/5"><span class="text-[10px] font-bold text-gray-500"><i class="fa-solid fa-microchip text-[9px] mr-1 text-emerald-500"></i>HEVC ${hevc}</span><span class="text-[10px] font-bold text-gray-500"><i class="fa-solid fa-microchip text-[9px] mr-1 text-blue-500"></i>H.264 ${h264}</span></div>`;
        }
        html += '</div>';
        c.innerHTML = html;
    }, { checkFn: j => j.status === 'success', signal: getDashboardSignal() });
}

/* ---- 终端分布 ---- */
async function fetchClientsChart() {
    const c = document.getElementById('clients-container');
    // 🔥 不 await,使用 AbortSignal
    fetchAndRender('/api/clients/data', c, (json) => {
        const pie = json.charts.pie;
        const colors = ['bg-violet-500','bg-pink-500','bg-amber-500','bg-emerald-500','bg-blue-500','bg-red-500','bg-indigo-500','bg-teal-500'];
        const bgColors = ['bg-violet-100 dark:bg-violet-500/15','bg-pink-100 dark:bg-pink-500/15','bg-amber-100 dark:bg-amber-500/15','bg-emerald-100 dark:bg-emerald-500/15','bg-blue-100 dark:bg-blue-500/15','bg-red-100 dark:bg-red-500/15','bg-indigo-100 dark:bg-indigo-500/15','bg-teal-100 dark:bg-teal-500/15'];
        const total = pie.data.reduce((a, b) => a + b, 0) || 1;
        let html = '<div class="w-full space-y-3">';
        pie.labels.slice(0, 5).forEach((label, i) => {
            const count = pie.data[i]; const pct = Math.round(count / total * 100);
            html += `<div><div class="flex justify-between text-[11px] font-bold mb-1"><span class="text-gray-600 dark:text-gray-400 truncate">${escapeHtml(label)}</span><span class="text-gray-800 dark:text-gray-200 font-mono shrink-0 ml-2">${count} <span class="text-gray-400 font-normal">(${pct}%)</span></span></div><div class="w-full h-2 rounded-full ${bgColors[i % bgColors.length]} overflow-hidden"><div class="${colors[i % colors.length]} h-2 rounded-full transition-all duration-700 ease-out" style="width:${pct}%"></div></div></div>`;
        });
        html += '</div>';
        c.innerHTML = html;
    }, { checkFn: j => j.status === 'success' && j.charts, signal: getDashboardSignal() });
}

/* ---- 外部服务连通性(缓存优先 + 手动刷新) ---- */
const CONNECTIVITY_CACHE_KEY = 'ep_connectivity_cache_v2';
const CONNECTIVITY_CACHE_TTL = 300000; // 5分钟缓存

function renderConnectivity(data) {
    const c = document.getElementById('connectivity-container');
    if (!c) return;
    // The Go backend nests the probes under data.services; legacy Python returned
    // them flat. Accept both shapes so the widget never shows "状态数据暂不可用".
    const src = (data && data.services) ? data.services : data;
    if (!src || !src.tg || !src.tmdb || !src.webhook) {
        c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-4">状态数据暂不可用</div>';
        return;
    }
    data = src;

    const svc = (icon, iconCls, name, ok, ping) => {
        const statusDot = ok ? 'bg-emerald-500 shadow-emerald-500/50' : 'bg-red-500 shadow-red-500/50';
        const latency = ok ? `<span class="text-[11px] font-bold font-mono text-emerald-600 dark:text-emerald-400">${ping}<span class="text-[9px] font-normal ml-0.5">ms</span></span>` : '<span class="text-[11px] font-bold text-red-500">离线</span>';
        return `<div class="flex items-center gap-2.5 p-2 rounded-xl bg-gray-50/80 dark:bg-white/[0.03] border border-gray-100/50 dark:border-white/5"><div class="w-7 h-7 rounded-lg ${iconCls} flex items-center justify-center shrink-0"><i class="${icon} text-white text-[11px]"></i></div><div class="flex-1 min-w-0"><p class="text-[11px] font-semibold text-gray-800 dark:text-gray-200 truncate">${escapeHtml(name)}</p></div><span class="inline-block w-1.5 h-1.5 rounded-full ${statusDot} shadow-sm mr-1 shrink-0"></span>${latency}</div>`;
    };
    const webhookTime = data.webhook.last_active === '暂无记录' ? '无记录' : data.webhook.last_active.slice(5,16).replace('T',' ');
    c.innerHTML = svc('fa-brands fa-telegram', 'bg-sky-500', 'Telegram', data.tg.ok, data.tg.ping)
        + svc('fa-solid fa-film', 'bg-amber-500', 'TMDB', data.tmdb.ok, data.tmdb.ping)
        + `<div class="flex items-center gap-2.5 p-2 rounded-xl bg-gray-50/80 dark:bg-white/[0.03] border border-gray-100/50 dark:border-white/5"><div class="w-7 h-7 rounded-lg bg-purple-500 flex items-center justify-center shrink-0"><i class="fa-solid fa-bolt text-white text-[11px]"></i></div><div class="flex-1"><p class="text-[11px] font-semibold text-gray-800 dark:text-gray-200">Webhook</p></div><span class="text-[10px] font-medium text-gray-500 font-mono truncate">${escapeHtml(webhookTime)}</span></div>`;
}

async function fetchConnectivity(forceRefresh = false) {
    const c = document.getElementById('connectivity-container');
    
    // 🔥 先从缓存读取并立即渲染（不管是否过期）
    let cachedData = null;
    let cacheTs = 0;
    try {
        const cached = JSON.parse(localStorage.getItem(CONNECTIVITY_CACHE_KEY));
        if (cached && cached.data) {
            cachedData = cached.data;
            cacheTs = cached.ts || 0;
            renderConnectivity(cachedData);  // ← 立即渲染缓存
        }
    } catch (_) {}
    
    // 🔥 如果强制刷新或缓存过期，后台刷新
    const cacheExpired = !cachedData || (Date.now() - cacheTs > CONNECTIVITY_CACHE_TTL);
    
    if (forceRefresh || cacheExpired) {
        try {
            const json = await fetchJSON('/api/system/network_summary', { noCache: true, signal: getDashboardSignal() });
            if (!json.success) { 
                // 请求失败但有缓存，继续显示缓存
                if (!cachedData) {
                    c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-4">检测失败</div>'; 
                }
                return; 
            }
            // 🔥 保存缓存
            localStorage.setItem(CONNECTIVITY_CACHE_KEY, JSON.stringify({ data: json.data, ts: Date.now() }));
            renderConnectivity(json.data);
        } catch (e) {
            // 网络错误时，如果有缓存就继续显示缓存
            if (e.name !== 'AbortError' && !cachedData) {
                c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-4">网络异常</div>'; 
            }
        }
    }
}

// 🔥 手动刷新外部服务
function refreshConnectivity(event) {
    event.stopPropagation();
    const icon = document.getElementById('connectivity-refresh-icon');
    if (icon) icon.classList.add('fa-spin');
    fetchConnectivity(true).finally(() => {
        setTimeout(() => {
            if (icon) icon.classList.remove('fa-spin');
        }, 500);
    });
}

/* ---- 后台任务健康(带 localStorage 缓存 5 分钟) ---- */
const TASKS_CACHE_KEY = 'ep_tasks_cache';
const TASKS_CACHE_TTL = 300000;

async function fetchTasksHealth() {
    const c = document.getElementById('tasks-health-container');
    // 🔥 使用 AbortSignal
    try {
        let json = null;
        try {
            const cached = JSON.parse(localStorage.getItem(TASKS_CACHE_KEY));
            if (cached && Date.now() - cached.ts < TASKS_CACHE_TTL) json = cached.data;
        } catch (_) {}
        if (!json) {
            json = await fetchJSON('/api/tasks', { noCache: true, signal: getDashboardSignal() });
            localStorage.setItem(TASKS_CACHE_KEY, JSON.stringify({ data: json, ts: Date.now() }));
        }
        if (json.status !== 'success' || !json.data) { c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-8">暂无数据</div>'; return; }
        let allTasks = []; json.data.forEach(g => { if (g.tasks) allTasks = allTasks.concat(g.tasks); });
        if (allTasks.length === 0) { c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-8">暂无任务</div>'; return; }

        const failed = allTasks.filter(t => t.LastExecutionResult && t.LastExecutionResult.Status === 'Failed');
        const running = allTasks.filter(t => t.State === 'Running');
        const ok = allTasks.length - failed.length - running.length;

        // 状态统计
        let html = '<div class="flex items-center gap-2 mb-2 flex-wrap">';
        if (ok > 0) html += `<span class="inline-flex items-center gap-1 text-[10px] font-bold px-2 py-0.5 rounded-full bg-emerald-100 text-emerald-700 dark:bg-emerald-500/15 dark:text-emerald-400"><span class="w-1.5 h-1.5 rounded-full bg-emerald-500"></span>${ok} 正常</span>`;
        if (running.length > 0) html += `<span class="inline-flex items-center gap-1 text-[10px] font-bold px-2 py-0.5 rounded-full bg-blue-100 text-blue-700 dark:bg-blue-500/15 dark:text-blue-400"><span class="w-1.5 h-1.5 rounded-full bg-blue-500 animate-pulse"></span>${running.length} 运行中</span>`;
        if (failed.length > 0) html += `<span class="inline-flex items-center gap-1 text-[10px] font-bold px-2 py-0.5 rounded-full bg-red-100 text-red-700 dark:bg-red-500/15 dark:text-red-400"><span class="w-1.5 h-1.5 rounded-full bg-red-500"></span>${failed.length} 失败</span>`;
        html += '</div>';

        // 任务列表:失败优先,然后运行中,最后正常
        const priorityTasks = [...failed, ...running, ...allTasks.filter(t => !failed.includes(t) && !running.includes(t))].slice(0, 6);
        priorityTasks.forEach(t => {
            const isFailed = t.LastExecutionResult && t.LastExecutionResult.Status === 'Failed';
            const isRunning = t.State === 'Running';
            const dotCls = isRunning ? 'bg-blue-500 animate-pulse' : isFailed ? 'bg-red-500' : 'bg-emerald-500';
            html += `<div class="flex items-center gap-2 py-1 px-1"><span class="w-1.5 h-1.5 rounded-full ${dotCls} shrink-0"></span><span class="text-[11px] font-medium text-gray-700 dark:text-gray-300 truncate flex-1">${escapeHtml(t.Name || t.OriginalName)}</span></div>`;
        });
        c.innerHTML = html;
    } catch (e) {
        if (e.name !== 'AbortError') {
            c.innerHTML = '<div class="text-[13px] text-gray-400 text-center py-8">加载失败</div>';
        }
    }
}

/* ---- 今日待处理：只聚合本地状态，点击可直达对应页面 ---- */
async function fetchAttention() {
    const container = document.getElementById('attention-container');
    const totalEl = document.getElementById('attention-total');
    if (!container) return;
    const destinations = {requests: '/requests_admin', automation: '/requests_admin', notifications: '/notify'};
    const icons = {requests: 'fa-clapperboard', automation: 'fa-wand-magic-sparkles', notifications: 'fa-bell'};
    try {
        const json = await fetchJSON('/api/dashboard/attention', {noCache: true, signal: getDashboardSignal()});
        const data = json.data || {};
        const items = (Array.isArray(data.items) ? data.items : []).filter(item => item && item.key !== 'downloads');
        if (totalEl) totalEl.textContent = data.total ? String(data.total) : '无异常';
        if (!items.some(item => Number(item.count) > 0)) {
            container.innerHTML = '<div class="col-span-full h-full min-h-20 flex items-center justify-center gap-2 text-[12px] font-bold text-emerald-500"><i class="fa-solid fa-circle-check"></i>当前没有需要立即处理的事项</div>';
            return;
        }
        container.innerHTML = items.filter(item => Number(item.count) > 0).map(item => {
            const key = Object.prototype.hasOwnProperty.call(destinations, item.key) ? item.key : 'requests';
            return `<a href="${destinations[key]}" class="flex items-center gap-3 p-3 rounded-xl bg-orange-50/70 hover:bg-orange-100 dark:bg-orange-500/10 dark:hover:bg-orange-500/15 transition-colors min-w-0">
                <span class="w-9 h-9 rounded-xl bg-white dark:bg-white/10 text-orange-500 flex items-center justify-center shrink-0"><i class="fa-solid ${icons[key]}"></i></span>
                <span class="min-w-0 flex-1"><span class="block text-[12px] font-bold text-gray-800 dark:text-gray-200 truncate">${escapeHtml(item.label)}</span><span class="block text-[10px] text-gray-400 truncate">${escapeHtml(item.detail)}</span></span>
                <strong class="text-lg tabular-nums text-orange-500">${Number(item.count) || 0}</strong>
            </a>`;
        }).join('');
    } catch (e) {
        if (e.name !== 'AbortError') container.innerHTML = '<div class="col-span-full text-center py-6 text-[12px] text-gray-400">待处理摘要加载失败</div>';
    }
}

// 清理旧版 localStorage 缓存 key（charts.js 版本已接管）
try { localStorage.removeItem('ep_added_stats_cache'); } catch(_) {}

/* ---- 正在热播 ---- */
function formatTicks(ticks) {
    if (!ticks) return '00:00';
    let totalSeconds = Math.floor(ticks / 10000000);
    let h = Math.floor(totalSeconds / 3600);
    let m = Math.floor((totalSeconds % 3600) / 60);
    let s = totalSeconds % 60;
    if (h > 0) return `${h}:${m.toString().padStart(2, '0')}:${s.toString().padStart(2, '0')}`;
    return `${m.toString().padStart(2, '0')}:${s.toString().padStart(2, '0')}`;
}

async function fetchNowPlaying() {
    const container = document.getElementById('nowplaying-container');
    const countEl = document.getElementById('nowplaying-count');
    if (!container) return;

    try {
        const json = await fetchJSON('/api/stats/live', { noCache: true });

        if (json.status !== 'success' || !json.data || json.data.length === 0) {
            if (countEl) countEl.textContent = '';
            container.innerHTML = `
                <div class="flex flex-col justify-center items-center h-full text-gray-300 dark:text-gray-600 py-8">
                    <i class="fa-solid fa-satellite-dish text-3xl mb-3 opacity-20"></i>
                    <span class="np-empty-title font-medium opacity-60">当前暂无播放</span>
                </div>`;
            return;
        }

        const sessions = json.data;
        if (countEl) countEl.textContent = `${sessions.length} 设备在线`;

        // 自适应：根据容器宽度决定布局
        const width = container.offsetWidth;
        const isNarrow = width < 300;

        let html = '';
        sessions.forEach(s => {
            const item = s.NowPlayingItem || {};
            const playState = s.PlayState || {};
            const imgTargetId = item.PrimaryImageItemId || item.SeriesId || item.ParentId || s.ItemId || item.Id;
            const jumpId = item.Id || s.ItemId;
            const rawTitle = item.SeriesName ? `${item.SeriesName} - ${item.Name}` : (item.Name || '未知内容');
            const safeTitleForUrl = encodeURIComponent(rawTitle);
            const imgUrl = withHomeThumb(`/api/proxy/smart_image?item_id=${imgTargetId}&type=Primary&name=${safeTitleForUrl}`);

            let percentage = 0, currentStr = '00:00', totalStr = '00:00';
            if (item.RunTimeTicks && item.RunTimeTicks > 0) {
                percentage = Math.round((playState.PositionTicks / item.RunTimeTicks) * 100);
                currentStr = formatTicks(playState.PositionTicks);
                totalStr = formatTicks(item.RunTimeTicks);
            }

            const userName = escapeHtml(s.UserName || '未知用户');
            const titleText = escapeHtml(rawTitle);
            const mediaType = item.Type === 'Episode' ? '剧集' : item.Type === 'Movie' ? '电影' : '媒体';

            if (isNarrow) {
                html += `
                <div class="flex items-center gap-2.5 p-2 rounded-xl hover:bg-gray-50 dark:hover:bg-white/5 cursor-pointer transition-colors group/np" onclick="jumpToEmby('${jumpId}')">
                    <img src="${imgUrl}" class="np-poster-narrow rounded-lg object-cover shrink-0 shadow-sm bg-gray-200 dark:bg-gray-800" onerror="this.src='/static/img/logo-app-2.png';this.style.padding='4px';this.style.opacity='0.3';">
                    <div class="flex-1 min-w-0">
                        <div class="np-title font-bold text-gray-800 dark:text-gray-200 truncate">${titleText}</div>
                        <div class="flex items-center gap-2 mt-1">
                            <div class="flex-1 h-1 bg-gray-200 dark:bg-gray-700 rounded-full overflow-hidden">
                                <div class="h-full bg-brand-500 rounded-full transition-all" style="width:${percentage}%"></div>
                            </div>
                            <span class="np-time font-mono text-gray-400 shrink-0">${currentStr}</span>
                        </div>
                    </div>
                </div>`;
            } else {
                html += `
                <div class="flex items-center gap-3 p-2 rounded-xl hover:bg-gray-50 dark:hover:bg-white/5 cursor-pointer transition-colors group/np" onclick="jumpToEmby('${jumpId}')">
                    <img src="${imgUrl}" class="np-poster rounded-lg object-cover shrink-0 shadow-md bg-gray-200 dark:bg-gray-800" onerror="this.src='/static/img/logo-app-2.png';this.style.padding='6px';this.style.opacity='0.3';">
                    <div class="flex-1 min-w-0">
                        <div class="np-type font-bold text-brand-500 dark:text-brand-400 mb-0.5">${mediaType}</div>
                        <div class="np-title font-bold text-gray-800 dark:text-gray-200 truncate">${titleText}</div>
                        <div class="np-user text-gray-400 dark:text-gray-500 mt-0.5 flex items-center gap-1">
                            <i class="fa-solid fa-user text-[9px]"></i> ${userName}
                        </div>
                        <div class="mt-2 flex items-center gap-2">
                            <div class="flex-1 h-1.5 bg-gray-200 dark:bg-gray-700 rounded-full overflow-hidden">
                                <div class="h-full bg-gradient-to-r from-brand-500 to-brand-400 rounded-full transition-all" style="width:${percentage}%"></div>
                            </div>
                            <span class="np-time font-mono text-gray-400 dark:text-gray-500 shrink-0">${currentStr} / ${totalStr}</span>
                        </div>
                    </div>
                </div>`;
            }
        });

        container.innerHTML = html;
    } catch (e) {
        console.error('[NowPlaying] 加载失败:', e);
    }
}

/* ---- 导出到全局 ---- */
window.setEmbyConfig = setEmbyConfig;
window.jumpToEmby = jumpToEmby;
window.jumpToLibrary = jumpToLibrary;
window.jumpToUserInsight = jumpToUserInsight;
window.fetchSubscriptionsOverview = fetchSubscriptionsOverview;
window.fetchDownloadsOverview = fetchDownloadsOverview;
window.refreshDownloadsOverview = refreshDownloadsOverview;
window.formatDashBytes = formatDashBytes;
window.formatDashSpeed = formatDashSpeed;
window.fetchSystemMonitor = fetchSystemMonitor;
window.fetchDashboardData = fetchDashboardData;
window.fetchLibraries = fetchLibraries;
window.refreshLibraries = refreshLibraries;
window.fetchLatest = fetchLatest;
window.fetchRecentActivity = fetchRecentActivity;
window.collapseRecentConsecutive = collapseRecentConsecutive;
window.recentDisplayName = recentDisplayName;
window.recentSeriesKey = recentSeriesKey;
window.recentJumpTarget = recentJumpTarget;
window.buildRecentHtml = buildRecentHtml;
window.switchTopUsers = switchTopUsers;
window.fetchTopUsers = fetchTopUsers;
window.fetchTodayCalendar = fetchTodayCalendar;
window.fetchQualityChart = fetchQualityChart;
window.fetchClientsChart = fetchClientsChart;
window.fetchConnectivity = fetchConnectivity;
window.refreshConnectivity = refreshConnectivity;
window.fetchTasksHealth = fetchTasksHealth;
window.fetchAttention = fetchAttention;
window.fetchNowPlaying = fetchNowPlaying;
