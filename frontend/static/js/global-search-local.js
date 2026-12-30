(function (root, factory) {
    if (typeof module === 'object' && module.exports) {
        module.exports = factory();
    } else {
        root.GlobalSearchLocal = factory();
    }
})(typeof globalThis !== 'undefined' ? globalThis : this, function () {
    'use strict';

    const FALLBACK_POSTER = '/static/img/logo-app-320.png';
    const SUB_CACHE_TTL_MS = 30 * 1000;
    const SUB_PAGE_SIZE = 200;
    const SUB_MAX_PAGES = 10;
    const MAX_TMDB_RESULTS = 12;
    const SAFE_TMDB_POSTER_RE = /^[A-Za-z0-9_.-]{4,120}\.(?:jpg|jpeg|png|webp)$/i;
    const SAFE_TMDB_SIZE_RE = /^(?:w92|w154|w185|w300|w342|w500|w780|original)$/;

    function escapeHtml(value) {
        if (typeof globalThis !== 'undefined' && globalThis.AppRuntime && typeof globalThis.AppRuntime.escapeHtml === 'function') {
            return globalThis.AppRuntime.escapeHtml(value == null ? '' : String(value));
        }
        return String(value == null ? '' : value)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    function normalizeMediaType(raw) {
        const s = String(raw == null ? '' : raw).trim().toLowerCase();
        if (s === 'movie' || s === 'film' || s === '电影' || s === '影片') return 'movie';
        if (s === 'tv' || s === 'series' || s === 'show' || s === '剧集' || s === '电视剧') return 'tv';
        return '';
    }

    function normalizeTitleKey(title) {
        return String(title == null ? '' : title)
            .trim()
            .toLowerCase()
            .replace(/[\s\-_:：·•.,!！?？'"“”‘’()（）\[\]【】/\\]+/g, '');
    }

    function parseTMDBID(value) {
        const n = Number(value);
        return Number.isFinite(n) && n > 0 ? Math.trunc(n) : 0;
    }

    function parseReleaseYear(item) {
        if (!item || typeof item !== 'object') return 0;
        const candidates = [item.year, item.release_date, item.first_air_date];
        for (const raw of candidates) {
            const s = String(raw == null ? '' : raw).trim();
            if (!s) continue;
            const m = s.match(/^(\d{4})/);
            if (m) {
                const yr = Number(m[1]);
                if (Number.isFinite(yr) && yr > 0) return yr;
            }
        }
        return 0;
    }

    function formatTodayLocal(now) {
        const d = now instanceof Date ? now : new Date();
        const y = d.getFullYear();
        const m = String(d.getMonth() + 1).padStart(2, '0');
        const day = String(d.getDate()).padStart(2, '0');
        return `${y}-${m}-${day}`;
    }

    function getReleaseDateString(item) {
        if (!item || typeof item !== 'object') return '';
        const raw = item.release_date || item.first_air_date || '';
        return String(raw).trim();
    }

    function isUnreleasedItem(item, todayStr) {
        if (!item || typeof item !== 'object') return false;
        if (item.is_unreleased === true) return true;
        if (String(item.availability_status || '').trim().toLowerCase() === 'unreleased') return true;

        const today = String(todayStr || formatTodayLocal()).trim().slice(0, 10);
        const dateStr = getReleaseDateString(item);
        if (!dateStr) {
            return true;
        }
        if (/^\d{4}-\d{2}-\d{2}/.test(dateStr)) {
            return dateStr.slice(0, 10) > today;
        }
        if (/^\d{4}$/.test(dateStr)) {
            return Number(dateStr) > Number(today.slice(0, 4));
        }
        return false;
    }

    function buildSubscriptionIndex(items) {
        const movieKeys = new Set();
        const tvKeys = new Set();
        const tvSeasonsByTMDB = new Map();
        const titleYearKeys = new Set();

        const list = Array.isArray(items) ? items : [];
        for (const sub of list) {
            if (!sub || typeof sub !== 'object') continue;
            const mt = normalizeMediaType(sub.media_type || sub.type);
            if (!mt) continue;
            const tid = parseTMDBID(sub.tmdb_id);
            const yr = parseReleaseYear(sub);
            const season = mt === 'tv' ? Math.max(1, Number(sub.season) || 1) : 0;

            if (mt === 'movie') {
                if (tid > 0) movieKeys.add(`movie:${tid}`);
            } else if (mt === 'tv') {
                if (tid > 0) {
                    tvKeys.add(`tv:${tid}:${season}`);
                    let set = tvSeasonsByTMDB.get(tid);
                    if (!set) {
                        set = new Set();
                        tvSeasonsByTMDB.set(tid, set);
                    }
                    set.add(season);
                }
            }

            const titleKeys = [normalizeTitleKey(sub.title), normalizeTitleKey(sub.original_title)].filter(Boolean);
            for (const tk of titleKeys) {
                titleYearKeys.add(`${mt}:${tk}:${yr}:${season}`);
            }
        }

        return { movieKeys, tvKeys, tvSeasonsByTMDB, titleYearKeys };
    }

    function getSubscribedSeasons(index, item) {
        if (!index || !item) return [];
        const mt = normalizeMediaType(item.media_type || item.type);
        if (mt !== 'tv') return [];
        const tid = parseTMDBID(item.tmdb_id ?? item.id);
        if (tid > 0 && index.tvSeasonsByTMDB && index.tvSeasonsByTMDB.has(tid)) {
            return Array.from(index.tvSeasonsByTMDB.get(tid)).sort((a, b) => a - b);
        }
        return [];
    }

    function isItemSubscribed(index, item, season) {
        if (!index || !item) return false;
        const mt = normalizeMediaType(item.media_type || item.type);
        if (!mt) return false;
        const tid = parseTMDBID(item.tmdb_id ?? item.id);
        const s = mt === 'tv' ? Math.max(1, Number(season) || 1) : 0;

        if (mt === 'movie') {
            if (tid > 0 && index.movieKeys.has(`movie:${tid}`)) return true;
        } else if (mt === 'tv') {
            if (tid > 0 && index.tvKeys.has(`tv:${tid}:${s}`)) return true;
        }

        if (tid <= 0) {
            const yr = parseReleaseYear(item);
            const titleKeys = [
                normalizeTitleKey(item.title || item.name),
                normalizeTitleKey(item.original_title || item.original_name),
            ].filter(Boolean);
            for (const tk of titleKeys) {
                if (index.titleYearKeys.has(`${mt}:${tk}:${yr}:${s}`)) return true;
            }
        }
        return false;
    }

    function dedupeTMDBAgainstLocal(localItems, tmdbItems, todayStr) {
        const localTypedIDs = new Set();
        const localTitleYearKeys = new Set();

        for (const loc of Array.isArray(localItems) ? localItems : []) {
            if (!loc || typeof loc !== 'object') continue;
            const mt = normalizeMediaType(loc.media_type || loc.type);
            if (!mt) continue;
            const tid = parseTMDBID(loc.tmdb_id);
            if (tid > 0) {
                localTypedIDs.add(`${mt}:${tid}`);
            } else {
                const tk = normalizeTitleKey(loc.title || loc.name);
                const yr = parseReleaseYear(loc);
                if (tk) {
                    localTitleYearKeys.add(`${mt}:${tk}:${yr}`);
                }
            }
        }

        const seen = new Set();
        const out = [];
        for (const raw of Array.isArray(tmdbItems) ? tmdbItems : []) {
            if (!raw || typeof raw !== 'object') continue;
            const mt = normalizeMediaType(raw.media_type || raw.type);
            if (mt !== 'movie' && mt !== 'tv') continue;
            const tid = parseTMDBID(raw.tmdb_id ?? raw.id);
            if (tid <= 0) continue;

            const typedKey = `${mt}:${tid}`;
            if (seen.has(typedKey)) continue;
            seen.add(typedKey);

            // Already in local library either via local search results or backend Emby check.
            if (raw.in_library === true || Number(raw.local_status) === 1 || String(raw.availability_status || '') === 'in_library') {
                continue;
            }
            if (localTypedIDs.has(typedKey)) {
                continue;
            }

            const yr = parseReleaseYear(raw);
            const titleKeys = [
                normalizeTitleKey(raw.title || raw.name),
                normalizeTitleKey(raw.original_title || raw.original_name),
            ].filter(Boolean);
            let matchedFallbackLocal = false;
            for (const tk of titleKeys) {
                if (localTitleYearKeys.has(`${mt}:${tk}:${yr}`) || localTitleYearKeys.has(`${mt}:${tk}:0`)) {
                    matchedFallbackLocal = true;
                    break;
                }
            }
            if (matchedFallbackLocal) continue;

            const releaseDate = getReleaseDateString(raw);
            const unreleased = isUnreleasedItem(raw, todayStr);
            out.push({
                key: typedKey,
                tmdb_id: tid,
                media_type: mt,
                title: String(raw.title || raw.name || '未知影片').trim(),
                original_title: String(raw.original_title || raw.original_name || '').trim(),
                release_date: releaseDate,
                year: yr > 0 ? String(yr) : '',
                year_num: yr,
                poster_path: String(raw.poster_path || raw.poster || '').trim(),
                overview: String(raw.overview || '').trim(),
                vote_average: Number(raw.vote_average) || 0,
                is_unreleased: unreleased,
                availability_status: unreleased ? 'unreleased' : 'not_in_library',
            });
            if (out.length >= MAX_TMDB_RESULTS) break;
        }
        return out;
    }

    function buildSubscriptionPayload(item, season) {
        const mt = normalizeMediaType(item && (item.media_type || item.type)) || 'movie';
        const yr = parseReleaseYear(item);
        const s = mt === 'tv' ? Math.max(1, Number(season) || 1) : 0;
        return {
            title: String((item && (item.title || item.name)) || '').trim(),
            original_title: String((item && (item.original_title || item.original_name)) || '').trim(),
            media_type: mt,
            tmdb_id: parseTMDBID(item && (item.tmdb_id ?? item.id)),
            year: yr,
            season: s,
            poster_path: String((item && (item.poster_path || item.poster)) || '').trim(),
            overview: String((item && item.overview) || '').trim(),
            source_tag: 'manual',
            status: 'active',
            enabled: true,
        };
    }

    function extractTMDBPosterPath(rawValue) {
        const s = String(rawValue == null ? '' : rawValue).trim();
        if (!s) return '';
        if (s.startsWith('/')) {
            const bare = s.slice(1);
            return SAFE_TMDB_POSTER_RE.test(bare) ? '/' + bare : '';
        }
        if (SAFE_TMDB_POSTER_RE.test(s)) {
            return '/' + s;
        }
        if (s.startsWith('https://image.tmdb.org/t/p/') || s.startsWith('https://image.tmdb.org:443/t/p/')) {
            if (/[?#@]/.test(s)) return '';
            const rest = s.replace(/^https:\/\/image\.tmdb\.org(?::443)?\/t\/p\//, '');
            const slash = rest.indexOf('/');
            if (slash <= 0) return '';
            const size = rest.slice(0, slash);
            const file = rest.slice(slash + 1);
            if (!SAFE_TMDB_SIZE_RE.test(size) || !SAFE_TMDB_POSTER_RE.test(file)) return '';
            return '/' + file;
        }
        return '';
    }

    function resolveTMDBPosterUrls(item, canUseAdminProxy) {
        const raw = String((item && (item.poster_path || item.poster)) || '').trim();
        const normPath = extractTMDBPosterPath(raw);
        let external = '';
        if (normPath) {
            external = `https://image.tmdb.org/t/p/w342${normPath}`;
        } else if (/^https?:\/\//i.test(raw)) {
            external = raw;
        }
        if (canUseAdminProxy && normPath) {
            return {
                primary: `/api/proxy/tmdb_poster?path=${encodeURIComponent(normPath)}&size=w185`,
                fallback: external || FALLBACK_POSTER,
            };
        }
        return {
            primary: external || FALLBACK_POSTER,
            fallback: FALLBACK_POSTER,
        };
    }

    function renderLocalCardHTML(item, opts) {
        const safeUrlFn = opts && typeof opts.safeSearchUrl === 'function'
            ? opts.safeSearchUrl
            : (v) => String(v || FALLBACK_POSTER);
        const embyUrlFn = opts && typeof opts.buildEmbyUrl === 'function'
            ? opts.buildEmbyUrl
            : (it) => (typeof globalThis !== 'undefined' && globalThis.EmbyLinks && typeof globalThis.EmbyLinks.fromUrl === 'function'
                ? globalThis.EmbyLinks.fromUrl(it.emby_url, it.item_id || it.id || it.Id || it.emby_id)
                : '#');

        const cleanOverview = item.overview ? String(item.overview).replace(/<[^>]*>?/gm, '') : '暂无剧集简介';
        let badgesHtml = '';
        if (Array.isArray(item.badges) && item.badges.length > 0) {
            badgesHtml = item.badges.map((b) => {
                const colorClass = b.color
                    ? String(b.color).replace(/[^a-zA-Z0-9_:/\[\].%\-\s]/g, '')
                    : 'bg-gray-100 text-gray-600 dark:bg-[#3A3A3C] dark:text-gray-300 border border-gray-200/50 dark:border-white/5';
                return `<span class="px-2 py-0.5 text-[10px] font-bold rounded-md ${colorClass} shadow-sm whitespace-nowrap">${escapeHtml(b.text)}</span>`;
            }).join('');
        }
        const yearText = item.year
            ? `<span class="text-[12px] font-mono font-bold text-gray-400 ml-2 shrink-0">${escapeHtml(item.year)}</span>`
            : '';
        const embyUrl = embyUrlFn(item);
        const posterUrl = safeUrlFn(item.poster);

        return `<a href="${escapeHtml(embyUrl)}" target="_blank" rel="noopener noreferrer" data-gs-local-item="1" class="flex gap-3.5 sm:gap-4 p-3 mb-2 bg-transparent hover:bg-gray-50 dark:hover:bg-black/20 rounded-[16px] cursor-pointer transition-all group border border-transparent hover:border-gray-200/60 dark:hover:border-white/5 hover:shadow-sm">
            <img src="${escapeHtml(posterUrl)}" loading="lazy" decoding="async" onerror="this.onerror=null;this.src='${FALLBACK_POSTER}';" class="w-16 h-24 object-cover rounded-[10px] bg-gray-100 dark:bg-[#2C2C2E] shrink-0 border border-gray-200/50 dark:border-white/5 shadow-sm group-hover:scale-105 transition-transform">
            <div class="flex-1 min-w-0 flex flex-col justify-center overflow-hidden">
                <div class="flex items-center mb-1.5 overflow-hidden">
                    <h4 class="font-bold text-[15px] text-gray-900 dark:text-white truncate group-hover:text-brand-500 transition-colors">${escapeHtml(item.name || item.title || '')}</h4>${yearText}
                </div>
                <div class="flex flex-wrap gap-1.5 mb-1.5">${badgesHtml}</div>
                <p class="text-[11px] text-gray-500 dark:text-gray-400 line-clamp-2 leading-relaxed break-all overflow-wrap-anywhere">${escapeHtml(cleanOverview)}</p>
            </div>
        </a>`;
    }

    function renderTMDBCardHTML(item, subIndex, opts) {
        const canSubscribe = Boolean(opts && opts.canSubscribe);
        const selectedSeason = item.media_type === 'tv'
            ? Math.max(1, Number((opts && opts.selectedSeason) || 1))
            : 0;
        const subscribedForSeason = canSubscribe && isItemSubscribed(subIndex, item, selectedSeason);
        const subscribedSeasons = canSubscribe ? getSubscribedSeasons(subIndex, item) : [];
        const hasAnySubscription = subscribedForSeason || subscribedSeasons.length > 0;

        const posterUrls = resolveTMDBPosterUrls(item, canSubscribe);
        const typeLabel = item.media_type === 'tv' ? '剧集' : '电影';
        const typeBadgeClass = item.media_type === 'tv' ? 'ep-gs-badge-tv' : 'ep-gs-badge-movie';
        const statusBadge = item.is_unreleased
            ? '<span class="ep-gs-badge ep-gs-badge-unreleased" data-gs-status-badge="unreleased">未上映</span>'
            : '<span class="ep-gs-badge ep-gs-badge-missing" data-gs-status-badge="not_in_library">未入库</span>';
        const subscribedBadge = hasAnySubscription
            ? `<span class="ep-gs-badge ep-gs-badge-subscribed" data-gs-subscribed-badge="1">${
                item.media_type === 'tv' && subscribedSeasons.length > 0
                    ? `已订阅 S${escapeHtml(subscribedSeasons.join('/S'))}`
                    : '已订阅'
            }</span>`
            : '';

        const dateLabel = item.release_date
            ? item.release_date
            : (item.year ? item.year : '上映日期待定');
        const overview = item.overview || (item.is_unreleased ? '该条目尚未上映，可提前加入 MediaHub 订阅中心等待自动追更。' : '暂无简介');

        let actionHtml = '';
        if (canSubscribe) {
            let seasonSelectHtml = '';
            if (item.media_type === 'tv') {
                const seasonOptions = [];
                for (let s = 1; s <= 10; s++) {
                    const mark = subscribedSeasons.includes(s) ? ' (已订)' : '';
                    seasonOptions.push(`<option value="${s}"${s === selectedSeason ? ' selected' : ''}>第 ${s} 季${mark}</option>`);
                }
                seasonSelectHtml = `<select class="ep-gs-season-select" data-gs-season-select="${escapeHtml(item.key)}" aria-label="选择订阅季">${seasonOptions.join('')}</select>`;
            }
            const btnLabel = subscribedForSeason
                ? '<i class="fa-solid fa-check text-[11px]"></i><span>已订阅</span>'
                : '<i class="fa-solid fa-plus text-[11px]"></i><span>订阅</span>';
            const btnClass = subscribedForSeason ? 'ep-gs-sub-btn is-subscribed' : 'ep-gs-sub-btn';
            const disabledAttr = subscribedForSeason ? ' disabled aria-disabled="true"' : '';
            actionHtml = `<div class="ep-gs-card-actions">${seasonSelectHtml}<button type="button" class="${btnClass}" data-gs-sub-btn="${escapeHtml(item.key)}" data-gs-season="${selectedSeason}"${disabledAttr}>${btnLabel}</button></div>`;
        } else {
            actionHtml = `<div class="ep-gs-card-actions"><a href="/request" class="ep-gs-readonly-link" title="前往求片大厅"><i class="fa-solid fa-paper-plane text-[10px]"></i><span>去求片</span></a></div>`;
        }

        return `<div class="ep-gs-tmdb-card" data-gs-tmdb-card="${escapeHtml(item.key)}" data-gs-tmdb-id="${item.tmdb_id}" data-gs-media-type="${escapeHtml(item.media_type)}">
            <img src="${escapeHtml(posterUrls.primary)}" data-poster-fallback="${escapeHtml(posterUrls.fallback)}" onerror="this.onerror=null;this.src=this.dataset.posterFallback || '${FALLBACK_POSTER}';" loading="lazy" decoding="async" class="ep-gs-poster" alt="${escapeHtml(item.title)}">
            <div class="ep-gs-card-body">
                <div class="ep-gs-card-head">
                    <h4 class="ep-gs-card-title" title="${escapeHtml(item.title)}">${escapeHtml(item.title)}</h4>
                    <span class="ep-gs-card-date">${escapeHtml(dateLabel)}</span>
                </div>
                <div class="ep-gs-badges" data-gs-badges="${escapeHtml(item.key)}">
                    <span class="ep-gs-badge ${typeBadgeClass}">${typeLabel}</span>
                    ${statusBadge}
                    ${subscribedBadge}
                </div>
                <p class="ep-gs-card-overview">${escapeHtml(overview)}</p>
                ${actionHtml}
            </div>
        </div>`;
    }

    function createController(options) {
        const opts = options || {};
        const fetchFn = opts.fetch || (typeof globalThis !== 'undefined' && globalThis.fetch ? globalThis.fetch.bind(globalThis) : null);
        const canSubscribe = Boolean(opts.canSubscribe);
        const container = opts.container;
        const loadingEl = opts.loadingEl;
        const getTodayStr = typeof opts.getTodayStr === 'function' ? opts.getTodayStr : () => formatTodayLocal();
        const notify = typeof opts.notify === 'function' ? opts.notify : () => {};

        let requestSeq = 0;
        let abortController = null;
        let subCacheItems = [];
        let subCacheFetchedAt = 0;
        let subCachePromise = null;
        let currentItemsByKey = new Map();
        let currentSubIndex = buildSubscriptionIndex([]);
        const submittingKeys = new Set();

        function setLoading(active) {
            if (!loadingEl || !loadingEl.classList) return;
            loadingEl.classList.toggle('hidden', !active);
        }

        async function loadSubscriptions(force) {
            if (!canSubscribe || !fetchFn) {
                currentSubIndex = buildSubscriptionIndex([]);
                return currentSubIndex;
            }
            const now = Date.now();
            if (!force && subCacheFetchedAt > 0 && now - subCacheFetchedAt < SUB_CACHE_TTL_MS) {
                return currentSubIndex;
            }
            if (subCachePromise) {
                return subCachePromise;
            }
            subCachePromise = (async () => {
                try {
                    const collected = [];
                    for (let page = 1; page <= SUB_MAX_PAGES; page++) {
                        const res = await fetchFn(`/api/subscription-center/contents?page=${page}&page_size=${SUB_PAGE_SIZE}`, {
                            headers: { Accept: 'application/json' },
                        });
                        if (!res || !res.ok) {
                            throw new Error(`load subscriptions failed: HTTP ${res ? res.status : 'unknown'}`);
                        }
                        const data = await res.json();
                        const pageItems = Array.isArray(data && data.items)
                            ? data.items
                            : (Array.isArray(data && data.data && data.data.items) ? data.data.items : []);
                        collected.push(...pageItems);
                        const total = Number((data && data.total) ?? (data && data.data && data.data.total) ?? collected.length);
                        if (pageItems.length < SUB_PAGE_SIZE || collected.length >= total) {
                            break;
                        }
                    }
                    subCacheItems = collected;
                    subCacheFetchedAt = Date.now();
                    currentSubIndex = buildSubscriptionIndex(subCacheItems);
                } catch (_) {
                    // Best-effort cache; keep previous index without disrupting search.
                } finally {
                    subCachePromise = null;
                }
                return currentSubIndex;
            })();
            return subCachePromise;
        }

        function renderCombined(localItems, tmdbState, subIndex) {
            if (!container) return;
            const localList = Array.isArray(localItems) ? localItems : [];
            const tmdbItems = Array.isArray(tmdbState && tmdbState.items) ? tmdbState.items : [];
            const tmdbPending = Boolean(tmdbState && tmdbState.pending);
            const tmdbError = String((tmdbState && tmdbState.error) || '');

            currentItemsByKey = new Map();
            for (const it of tmdbItems) {
                currentItemsByKey.set(it.key, it);
            }

            let html = '';

            // Group 1: Local library matches (instant render)
            if (localList.length > 0) {
                html += `<section class="ep-gs-section" data-gs-section="local">
                    <div class="ep-gs-section-header">
                        <span class="ep-gs-section-title"><i class="fa-solid fa-database text-brand-500"></i> 本地媒体库</span>
                        <span class="ep-gs-section-count">已入库 · ${localList.length}</span>
                    </div>
                    <div class="ep-gs-local-list">
                        ${localList.map((it) => renderLocalCardHTML(it, opts)).join('')}
                    </div>
                </section>`;
            }

            // Group 2: TMDB un-ingested / unreleased candidates
            const tmdbHeading = canSubscribe ? '未入库 / 未上映 · 可订阅' : '未入库 / 未上映';
            if (tmdbPending) {
                html += `<section class="ep-gs-section" data-gs-section="tmdb-loading">
                    <div class="ep-gs-section-header">
                        <span class="ep-gs-section-title"><i class="fa-solid fa-film text-amber-500"></i> ${tmdbHeading}</span>
                        <span class="ep-gs-section-count">检索中</span>
                    </div>
                    <div class="ep-gs-inline-status"><i class="fa-solid fa-spinner fa-spin"></i><span>正在同步检索 TMDB（含未上映）...</span></div>
                </section>`;
            } else if (tmdbItems.length > 0) {
                html += `<section class="ep-gs-section" data-gs-section="tmdb">
                    <div class="ep-gs-section-header">
                        <span class="ep-gs-section-title"><i class="fa-solid fa-film text-amber-500"></i> ${tmdbHeading}</span>
                        <span class="ep-gs-section-count">${tmdbItems.length} 条</span>
                    </div>
                    <div class="ep-gs-tmdb-list">
                        ${tmdbItems.map((it) => renderTMDBCardHTML(it, subIndex, { canSubscribe, selectedSeason: it.media_type === 'tv' ? 1 : 0 })).join('')}
                    </div>
                </section>`;
            } else if (tmdbError && localList.length > 0) {
                html += `<div class="ep-gs-inline-status ep-gs-inline-muted"><i class="fa-solid fa-circle-info"></i><span>${escapeHtml(tmdbError)}</span></div>`;
            }

            if (!html) {
                const emptyText = tmdbError ? `未找到本地资源（${escapeHtml(tmdbError)}）` : '未找到本地资源或 TMDB 影视条目';
                html = `<div class="text-center py-12 text-gray-400 font-medium">${emptyText}</div>`;
            }

            container.innerHTML = html;
        }

        function refreshCardSubscriptionState(cardEl, item, season) {
            if (!cardEl || !item) return;
            const subscribedForSeason = isItemSubscribed(currentSubIndex, item, season);
            const subscribedSeasons = getSubscribedSeasons(currentSubIndex, item);
            const hasAny = subscribedForSeason || subscribedSeasons.length > 0;

            const badgesEl = cardEl.querySelector('[data-gs-badges]');
            if (badgesEl) {
                let subBadge = badgesEl.querySelector('[data-gs-subscribed-badge]');
                if (hasAny) {
                    const text = item.media_type === 'tv' && subscribedSeasons.length > 0
                        ? `已订阅 S${subscribedSeasons.join('/S')}`
                        : '已订阅';
                    if (!subBadge) {
                        subBadge = cardEl.ownerDocument.createElement('span');
                        subBadge.className = 'ep-gs-badge ep-gs-badge-subscribed';
                        subBadge.setAttribute('data-gs-subscribed-badge', '1');
                        badgesEl.appendChild(subBadge);
                    }
                    subBadge.textContent = text;
                }
            }

            const selectEl = cardEl.querySelector('[data-gs-season-select]');
            if (selectEl && item.media_type === 'tv') {
                Array.from(selectEl.options || []).forEach((opt) => {
                    const s = Number(opt.value);
                    if (s > 0) {
                        opt.textContent = subscribedSeasons.includes(s) ? `第 ${s} 季 (已订)` : `第 ${s} 季`;
                    }
                });
            }

            const btn = cardEl.querySelector('[data-gs-sub-btn]');
            if (btn) {
                btn.setAttribute('data-gs-season', String(season));
                if (subscribedForSeason) {
                    btn.disabled = true;
                    btn.setAttribute('aria-disabled', 'true');
                    btn.classList.add('is-subscribed');
                    btn.innerHTML = '<i class="fa-solid fa-check text-[11px]"></i><span>已订阅</span>';
                } else {
                    btn.disabled = false;
                    btn.removeAttribute('aria-disabled');
                    btn.classList.remove('is-subscribed');
                    btn.innerHTML = '<i class="fa-solid fa-plus text-[11px]"></i><span>订阅</span>';
                }
            }
        }

        async function handleSubscribeClick(btn) {
            if (!canSubscribe || !btn || btn.disabled) return;
            const key = btn.getAttribute('data-gs-sub-btn') || '';
            const item = currentItemsByKey.get(key);
            if (!item) return;

            const cardEl = btn.closest ? btn.closest('[data-gs-tmdb-card]') : null;
            const selectEl = cardEl ? cardEl.querySelector('[data-gs-season-select]') : null;
            const season = item.media_type === 'tv'
                ? Math.max(1, Number((selectEl && selectEl.value) || btn.getAttribute('data-gs-season') || 1))
                : 0;
            const lockKey = `${key}:${season}`;
            if (submittingKeys.has(lockKey)) return;

            submittingKeys.add(lockKey);
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin text-[11px]"></i><span>订阅中...</span>';

            try {
                const payload = buildSubscriptionPayload(item, season);
                const res = await fetchFn('/api/subscription-center/contents', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                    body: JSON.stringify(payload),
                });
                let data = {};
                try {
                    data = await res.json();
                } catch (_) {}

                if (res.status === 409 || (data && data.error === 'duplicate')) {
                    subCacheItems.push({
                        media_type: payload.media_type,
                        tmdb_id: payload.tmdb_id,
                        season: payload.season,
                        title: payload.title,
                        original_title: payload.original_title,
                        year: payload.year,
                    });
                    currentSubIndex = buildSubscriptionIndex(subCacheItems);
                    refreshCardSubscriptionState(cardEl, item, season);
                    notify('info', '已在订阅中心', `${item.title}${payload.media_type === 'tv' ? ` 第 ${payload.season} 季` : ''} 已存在订阅`);
                    return;
                }

                if (!res.ok || (data && data.status === 'error')) {
                    throw new Error((data && (data.message || data.detail || data.error)) || `订阅失败（HTTP ${res.status}）`);
                }

                const saved = (data && data.data) || payload;
                subCacheItems.push(saved);
                if (subCacheFetchedAt > 0) {
                    subCacheFetchedAt = Date.now();
                }
                currentSubIndex = buildSubscriptionIndex(subCacheItems);
                refreshCardSubscriptionState(cardEl, item, season);
                notify(
                    'success',
                    '已加入订阅中心',
                    `${item.title}${payload.media_type === 'tv' ? ` · 第 ${payload.season} 季` : ''}${item.is_unreleased ? '（未上映，将在上映有源后自动追更）' : ''}`
                );
            } catch (err) {
                btn.disabled = false;
                btn.classList.remove('is-subscribed');
                btn.innerHTML = '<i class="fa-solid fa-plus text-[11px]"></i><span>订阅</span>';
                notify('error', '订阅失败', String((err && err.message) || '请稍后重试'));
            } finally {
                submittingKeys.delete(lockKey);
            }
        }

        function handleSeasonChange(selectEl) {
            if (!selectEl) return;
            const key = selectEl.getAttribute('data-gs-season-select') || '';
            const item = currentItemsByKey.get(key);
            if (!item) return;
            const cardEl = selectEl.closest ? selectEl.closest('[data-gs-tmdb-card]') : null;
            const season = Math.max(1, Number(selectEl.value) || 1);
            refreshCardSubscriptionState(cardEl, item, season);
        }

        function bindEvents() {
            if (!container || container._gsLocalBound) return;
            container._gsLocalBound = true;
            container.addEventListener('click', (ev) => {
                const target = ev && ev.target;
                const btn = target && target.closest ? target.closest('[data-gs-sub-btn]') : null;
                if (!btn) return;
                ev.preventDefault();
                ev.stopPropagation();
                handleSubscribeClick(btn);
            });
            container.addEventListener('change', (ev) => {
                const target = ev && ev.target;
                const sel = target && target.closest ? target.closest('[data-gs-season-select]') : null;
                if (!sel) return;
                handleSeasonChange(sel);
            });
        }

        function cancel() {
            requestSeq += 1;
            if (abortController) {
                try { abortController.abort(); } catch (_) {}
                abortController = null;
            }
            setLoading(false);
        }

        async function search(rawQuery) {
            const query = String(rawQuery == null ? '' : rawQuery).trim();
            if (!query || !fetchFn) {
                cancel();
                return;
            }
            cancel();
            const seq = requestSeq;
            abortController = typeof AbortController !== 'undefined' ? new AbortController() : null;
            const signal = abortController ? abortController.signal : undefined;
            setLoading(true);
            bindEvents();

            let localItems = [];
            let localDone = false;
            let localFailed = false;

            const localPromise = fetchFn(`/api/library/search?query=${encodeURIComponent(query)}`, { signal })
                .then(async (res) => {
                    if (!res.ok) throw new Error(`HTTP ${res.status}`);
                    const data = await res.json();
                    return Array.isArray(data && data.data) ? data.data : (Array.isArray(data && data.items) ? data.items : []);
                })
                .then((items) => {
                    localItems = items;
                    localDone = true;
                    if (seq === requestSeq) {
                        renderCombined(localItems, { pending: true, items: [] }, currentSubIndex);
                    }
                    return items;
                })
                .catch((err) => {
                    if (err && err.name === 'AbortError') return [];
                    localFailed = true;
                    localDone = true;
                    return [];
                });

            const tmdbPromise = fetchFn(`/api/requests/search?query=${encodeURIComponent(query)}`, { signal })
                .then(async (res) => {
                    const data = await res.json().catch(() => ({}));
                    if (!res.ok || (data && data.status === 'error')) {
                        throw new Error((data && (data.message || data.detail || data.error)) || `TMDB 检索失败（HTTP ${res.status}）`);
                    }
                    const items = Array.isArray(data && data.data) ? data.data : (Array.isArray(data && data.items) ? data.items : []);
                    return { items, error: '' };
                })
                .catch((err) => {
                    if (err && err.name === 'AbortError') return { items: [], error: '', aborted: true };
                    return { items: [], error: 'TMDB 暂不可用，当前仅展示本地库结果' };
                });

            const subPromise = loadSubscriptions(false);

            try {
                const [, tmdbRes, subIndex] = await Promise.all([localPromise, tmdbPromise, subPromise]);
                if (seq !== requestSeq || (tmdbRes && tmdbRes.aborted)) return;

                if (localFailed && tmdbRes.error && localItems.length === 0) {
                    if (container) {
                        container.innerHTML = '<div class="text-center py-10 text-red-500 font-medium">搜索失败，请稍后重试</div>';
                    }
                    return;
                }

                const dedupedTMDB = dedupeTMDBAgainstLocal(localItems, tmdbRes.items, getTodayStr());
                renderCombined(localItems, { pending: false, items: dedupedTMDB, error: tmdbRes.error }, subIndex);
            } finally {
                if (seq === requestSeq) {
                    setLoading(false);
                }
            }
        }

        function invalidateSubscriptionCache() {
            subCacheFetchedAt = 0;
        }

        return {
            search,
            cancel,
            bindEvents,
            loadSubscriptions,
            invalidateSubscriptionCache,
            handleSubscribeClick,
            handleSeasonChange,
            getState: () => ({
                canSubscribe,
                subCacheItems: subCacheItems.slice(),
                currentItemsByKey: new Map(currentItemsByKey),
            }),
        };
    }

    return {
        normalizeMediaType,
        normalizeTitleKey,
        parseReleaseYear,
        formatTodayLocal,
        isUnreleasedItem,
        buildSubscriptionIndex,
        getSubscribedSeasons,
        isItemSubscribed,
        dedupeTMDBAgainstLocal,
        buildSubscriptionPayload,
        extractTMDBPosterPath,
        resolveTMDBPosterUrls,
        renderLocalCardHTML,
        renderTMDBCardHTML,
        createController,
    };
});
