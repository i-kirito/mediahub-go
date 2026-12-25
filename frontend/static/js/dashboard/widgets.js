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

/* ---- 自定义输入对话框 ---- */
function showDashInputDialog(options) {
    const { title = '输入', placeholder = '', defaultValue = '', onConfirm } = options;

    // 创建遮罩层
    const overlay = document.createElement('div');
    overlay.className = 'fixed inset-0 z-[300] bg-black/50 backdrop-blur-sm flex items-center justify-center p-4';
    overlay.id = 'dash-input-dialog-overlay';

    // 创建对话框
    overlay.innerHTML = `
        <div class="bg-white dark:bg-[#1C1C1E] rounded-2xl shadow-2xl w-full max-w-sm border border-gray-100 dark:border-white/10 transform transition-all duration-300 scale-95 opacity-0" id="dash-input-dialog-content">
            <div class="px-6 py-4 border-b border-gray-100 dark:border-white/5">
                <h3 class="text-[16px] font-bold text-gray-800 dark:text-gray-100">${escapeHtml(title)}</h3>
            </div>
            <div class="p-6">
                <input type="text" id="dash-input-dialog-input" value="${escapeHtml(defaultValue)}" placeholder="${escapeHtml(placeholder)}" class="w-full px-4 py-3 rounded-xl border border-gray-200/80 dark:border-white/10 bg-gray-50 dark:bg-black/20 focus:ring-2 focus:ring-brand-500 outline-none text-[14px] transition-all shadow-sm dark:text-white">
            </div>
            <div class="px-6 py-4 border-t border-gray-100 dark:border-white/5 bg-gray-50/50 dark:bg-black/20 rounded-b-2xl flex justify-end gap-3">
                <button id="dash-input-dialog-cancel" class="px-5 py-2.5 bg-gray-100 dark:bg-[#2C2C2E] text-gray-600 dark:text-gray-300 rounded-xl text-[13px] font-bold hover:bg-gray-200 dark:hover:bg-[#3A3A3C] transition-colors">取消</button>
                <button id="dash-input-dialog-confirm" class="px-6 py-2.5 bg-brand-500 text-white rounded-xl text-[13px] font-bold hover:bg-brand-600 transition-colors shadow-md shadow-brand-500/20">确定</button>
            </div>
        </div>
    `;

    document.body.appendChild(overlay);

    // 获取元素
    const content = overlay.querySelector('#dash-input-dialog-content');
    const input = overlay.querySelector('#dash-input-dialog-input');
    const cancelBtn = overlay.querySelector('#dash-input-dialog-cancel');
    const confirmBtn = overlay.querySelector('#dash-input-dialog-confirm');

    // 动画进入
    requestAnimationFrame(() => {
        content.classList.remove('scale-95', 'opacity-0');
        content.classList.add('scale-100', 'opacity-100');
    });

    // 聚焦输入框
    setTimeout(() => input.focus(), 100);

    // 关闭函数
    const close = () => {
        content.classList.remove('scale-100', 'opacity-100');
        content.classList.add('scale-95', 'opacity-0');
        setTimeout(() => overlay.remove(), 200);
    };

    // 事件绑定
    cancelBtn.onclick = close;
    confirmBtn.onclick = () => {
        const value = input.value;
        close();
        if (onConfirm) onConfirm(value);
    };
    input.onkeydown = (e) => {
        if (e.key === 'Enter') {
            confirmBtn.click();
        } else if (e.key === 'Escape') {
            close();
        }
    };
    overlay.onclick = (e) => {
        if (e.target === overlay) close();
    };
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

/* ---- 天气(后端缓存,前端直接调用) ---- */
let _weatherGreeting = '';  // 自定义问候语(从后端加载)
let _weatherGreetingLoaded = false;  // 是否已加载

function setWeatherCity() {
    const current = localStorage.getItem('ep_weather_city') || '';
    showDashInputDialog({
        title: '设置城市',
        placeholder: '请输入城市名(如:北京、上海、Tokyo)',
        defaultValue: current,
        onConfirm: (city) => {
            if (city && city.trim() !== '') {
                localStorage.setItem('ep_weather_city', city.trim());
                // 强制刷新后端缓存
                fetchJSON('/api/system/weather/refresh?city=' + encodeURIComponent(city.trim()), { method: 'POST' })
                    .then(() => fetchWeather(true))
                    .catch(() => fetchWeather(true));
            }
        }
    });
}

function setWeatherGreeting() {
    const current = _weatherGreeting || '';
    showDashInputDialog({
        title: '修改称呼',
        placeholder: '请输入自定义称呼(如:主人、小明)',
        defaultValue: current,
        onConfirm: (name) => {
            if (name !== null) {
                _weatherGreeting = name.trim();
                _weatherGreetingLoaded = true;
                // 保存到后端配置
                fetchJSON('/api/settings/weather_greeting', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ weather_greeting: _weatherGreeting })
                }).then(() => {
                    updateWeatherGreeting();
                }).catch(() => {
                    updateWeatherGreeting();
                });
            }
        }
    });
}

function updateWeatherGreeting() {
    const hour = new Date().getHours();
    let timeGreeting = '你好';
    if (hour < 6) timeGreeting = '夜深了';
    else if (hour < 12) timeGreeting = '早上好';
    else if (hour < 18) timeGreeting = '下午好';
    else timeGreeting = '晚上好';

    const name = _weatherGreeting || '管家';
    const greetingEl = document.getElementById('weather-greeting');
    if (greetingEl) {
        greetingEl.textContent = timeGreeting + ',' + name;
    }
}

// 从后端加载问候语配置
// 使用公开只读子集 /api/settings/public，避免没有 settings 权限的子账号被 403。
function loadWeatherGreeting() {
    return fetchJSON('/api/settings/public').then(res => {
        const data = res.data || res;
        if (res.status === 'success' && data && data.weather_greeting) {
            _weatherGreeting = data.weather_greeting;
        }
        _weatherGreetingLoaded = true;
    }).catch(() => {
        _weatherGreetingLoaded = true;
    });
}

// 统一应用天气接口响应并写入本地缓存，避免刷新时重复请求。
function applyWeatherPayload(json, city) {
    if (!json || json.loading || !json.success || !json.data) return false;
    const current = (json.data.current_condition || [])[0];
    if (!current) return false;
    const forecast = json.data.forecast || [];
    applyWeatherData(current);
    applyForecast(forecast);
    localStorage.setItem(WEATHER_CACHE_KEY, JSON.stringify({ data: current, forecast, city, ts: Date.now() }));
    return true;
}

// 刷新按钮(带动画)
function refreshWeatherBtn(btn) {
    const icon = btn.querySelector('i');
    if (icon.classList.contains('animate-spin')) return;  // 防止重复点击

    icon.classList.add('animate-spin');

    // 强制刷新后端缓存，并直接使用刷新响应渲染，省去二次 GET。
    const city = localStorage.getItem('ep_weather_city') || '北京';
    fetchJSON('/api/system/weather/refresh?city=' + encodeURIComponent(city), { method: 'POST' })
        .then(json => {
            if (!applyWeatherPayload(json, city)) return fetchWeather(true);
        })
        .catch(() => fetchWeather(true))
        .finally(() => {
            setTimeout(() => {
                icon.classList.remove('animate-spin');
            }, 500);
        });
}

const WEATHER_CACHE_KEY = 'ep_weather_cache_v3';
const WEATHER_CACHE_TTL = 1800000; // 30分钟

let _weatherRetryCount = 0;
const _WEATHER_MAX_RETRIES = 3;

function fetchWeather(forceRefresh = false) {
    const city = localStorage.getItem('ep_weather_city') || '北京';
    const cityEl = document.getElementById('weather-city');
    if (cityEl) cityEl.textContent = city;

    // 🔥 每次都重新加载问候语(确保跨设备同步)
    loadWeatherGreeting().finally(() => {
        updateWeatherGreeting();
    });

    // 🔥 先从 localStorage 缓存秒出，再后台刷新
    if (!forceRefresh) {
        try {
            const cached = localStorage.getItem(WEATHER_CACHE_KEY);
            if (cached) {
                const { data, forecast, city: cachedCity, ts } = JSON.parse(cached);
                if (data && cachedCity === city && Date.now() - ts < WEATHER_CACHE_TTL) {
                    applyWeatherData(data);
                    applyForecast(forecast || []);
                    // 缓存有效，后台静默刷新
                    _weatherBackgroundRefresh(city);
                    return Promise.resolve();
                }
            }
        } catch (e) {}
    }

    // 🔥 无缓存或强制刷新，走网络请求
    return fetchJSON(`/api/system/weather?city=${encodeURIComponent(city)}`, { noCache: true })
        .then(json => {
            if (json.loading) {
                if (_weatherRetryCount < _WEATHER_MAX_RETRIES) {
                    _weatherRetryCount++;
                    document.getElementById('weather-desc').textContent = '加载中...';
                    setTimeout(() => fetchWeather(true), 3000);
                } else {
                    document.getElementById('weather-desc').textContent = '数据加载超时';
                }
                return;
            }
            _weatherRetryCount = 0;
            if (!applyWeatherPayload(json, city)) throw new Error('no data');
        })
        .catch(() => { document.getElementById('weather-desc').textContent = '数据拉取失败'; });
}

function _weatherBackgroundRefresh(city) {
    fetchJSON(`/api/system/weather?city=${encodeURIComponent(city)}`, { noCache: true })
        .then(json => { applyWeatherPayload(json, city); })
        .catch(() => {});
}

function translateWeatherDesc(raw) {
    if (!raw) return '未知';
    const s = raw.trim();
    if (/[一-龥]/.test(s)) return s;
    const lower = s.toLowerCase();
    const map = {
        'clear':'晴朗','sunny':'晴天','partly cloudy':'多云','partly clear':'多云',
        'cloudy':'阴天','overcast':'阴天','mist':'薄雾','fog':'大雾',
        'rain':'有雨','light rain':'小雨','moderate rain':'中雨','heavy rain':'大雨',
        'torrential rain':'暴雨','drizzle':'毛毛雨','light drizzle':'毛毛雨',
        'showers':'阵雨','rain shower':'阵雨','light rain shower':'小阵雨',
        'moderate or heavy rain shower':'中到大阵雨','torrential rain shower':'暴雨',
        'snow':'下雪','light snow':'小雪','moderate snow':'中雪','heavy snow':'大雪',
        'blizzard':'暴风雪','sleet':'雨夹雪','light sleet':'小雨夹雪',
        'ice pellets':'冰粒','freezing rain':'冻雨','freezing fog':'冻雾',
        'thundery outbreaks':'雷阵雨','thunder':'雷阵雨','thunderstorm':'雷暴',
        'patchy rain possible':'局部小雨','patchy light rain':'局部小雨',
        'patchy light drizzle':'局部毛毛雨','patchy light snow':'局部小雪',
        'patchy moderate snow':'局部中雪','patchy heavy snow':'局部大雪',
        'moderate rain at times':'时有中雨','light freezing rain':'小冻雨',
        'moderate or heavy freezing rain':'中到大冻雨','moderate or heavy sleet':'中到大雨夹雪',
        'light snow showers':'小阵雪','moderate or heavy snow showers':'中到大阵雪',
        'light sleet showers':'小雨夹雪阵雨','moderate or heavy sleet showers':'中到大雨夹雪阵雨'
    };
    if (map[lower]) return map[lower];
    if (lower.includes('thunder')) return '雷阵雨';
    if (lower.includes('snow')) return '小雪';
    if (lower.includes('sleet')) return '雨夹雪';
    if (lower.includes('heavy rain') || lower.includes('torrential')) return '大雨';
    if (lower.includes('rain') || lower.includes('drizzle')) return '小雨';
    if (lower.includes('shower')) return '阵雨';
    if (lower.includes('fog') || lower.includes('mist')) return '雾';
    if (lower.includes('cloud') || lower.includes('overcast')) return '多云';
    if (lower.includes('clear') || lower.includes('sunny')) return '晴天';
    return s;
}

function applyWeatherData(current) {
    document.getElementById('weather-temp').textContent = current.temp_C + '°';
    document.getElementById('weather-humidity').textContent = current.humidity + '%';

    const rawZh = current.lang_zh && current.lang_zh[0] && current.lang_zh[0].value;
    const rawEn = current.weatherDesc && current.weatherDesc[0] && current.weatherDesc[0].value;
    // lang_zh 有时返回英文（wttr.in），必须验证是真中文才用
    const desc = (rawZh && /[一-龥]/.test(rawZh)) ? rawZh : translateWeatherDesc(rawEn);

    document.getElementById('weather-desc').textContent = desc;
    document.getElementById('weather-icon').textContent = getWeatherIcon(desc);
}

function applyForecast(forecast) {
    const el = document.getElementById('weather-forecast');
    if (!el) return;
    if (!forecast || forecast.length === 0) { el.innerHTML = ''; return; }

    const weekDays = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'];
    const today = new Date().toISOString().slice(0, 10);

    el.innerHTML = forecast.slice(0, 4).map((day, i) => {
        const label = day.date === today ? '今天' : weekDays[new Date(day.date + 'T00:00:00').getDay()];
        const icon = getWeatherIcon(day.desc);
        const descText = translateWeatherDesc(day.desc);
        return `<div class="weather-forecast-item">
            <span class="weather-forecast-day text-gray-500 dark:text-gray-400">${label}</span>
            <span class="weather-forecast-icon">${icon}</span>
            <span class="weather-forecast-desc text-[10px] text-gray-400 dark:text-gray-500">${descText}</span>
            <span class="weather-forecast-temp text-gray-800 dark:text-gray-200">${day.max}°/${day.min}°</span>
        </div>`;
    }).join('');
}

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

/* ---- 天气图标映射(补全) ---- */
function getWeatherIcon(desc) {
    const d = (desc || '').toLowerCase();
    if (d.includes('rain') || d.includes('shower') || d.includes('drizzle') || d.includes('雨')) return '🌧️';
    if (d.includes('clear') || d.includes('sunny') || d === '晴') return '☀️';
    if (d.includes('cloud') || d.includes('overcast') || d.includes('多云') || d.includes('阴')) return '☁️';
    if (d.includes('snow') || d.includes('sleet') || d.includes('雪')) return '❄️';
    if (d.includes('雾') || d.includes('霾') || d.includes('fog') || d.includes('mist')) return '🌫️';
    if (d.includes('雷') || d.includes('thunder')) return '⛈️';
    return '🌤️';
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
                badge = `<span class="absolute top-1.5 right-1.5 bg-brand-500/90 backdrop-blur-sm text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">+${epCount}</span>`;
                titleSuffix = `<span class="text-[10px] text-gray-400 dark:text-gray-500 ml-1 font-mono">${seasonLabel}E${String(epMin).padStart(2,'0')}-E${String(epMax).padStart(2,'0')}</span>`;
            } else if (epMin != null) {
                // 单集或连续集
                if (epMin === epMax || epCount === 1) {
                    badge = `<span class="absolute top-1.5 right-1.5 bg-black/60 backdrop-blur-sm text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">${seasonLabel}E${String(epMin).padStart(2,'0')}</span>`;
                } else if (epMax != null) {
                    badge = `<span class="absolute top-1.5 right-1.5 bg-black/60 backdrop-blur-sm text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">${seasonLabel}E${String(epMin).padStart(2,'0')}-${String(epMax).padStart(2,'0')}</span>`;
                    titleSuffix = `<span class="text-[10px] text-gray-400 dark:text-gray-500 ml-1 font-mono">${seasonLabel}E${String(epMin).padStart(2,'0')}-E${String(epMax).padStart(2,'0')}</span>`;
                }
            } else if (item.SeasonIndex != null) {
                // 只有季信息
                badge = `<span class="absolute top-1.5 right-1.5 bg-black/60 backdrop-blur-sm text-white text-[9px] font-bold px-1.5 py-0.5 rounded-md shadow-sm z-10 pointer-events-none">S${String(item.SeasonIndex).padStart(2,'0')}</span>`;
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
                        <img src="/api/proxy/user_image/${encodeURIComponent(user.UserId)}" onload="this.style.opacity = this.naturalWidth === this.naturalHeight ? '1' : '0'" onerror="this.style.opacity='0'" class="absolute inset-0 w-full h-full object-cover opacity-0 transition-opacity duration-300 z-10">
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
        image.src = '/static/img/logo-app-320.png';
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
            const seriesId = String(ep.series_id || '').trim();
            const poster = seriesId ? withHomeThumb(`/api/proxy/smart_image?item_id=${encodeURIComponent(seriesId)}&name=${encodeURIComponent(ep.series_name || '')}&type=Primary&v=${encodeURIComponent('calendar:' + (ep.poster_path || ''))}`) : '';
            const posterPlaceholder = 'data:image/svg+xml,%3Csvg xmlns=%27http://www.w3.org/2000/svg%27 width=%271%27 height=%271%27%3E%3Crect width=%271%27 height=%271%27 fill=%27%23e5e7eb%27/%3E%3C/svg%3E';
            const tmdbPoster = /^\/[A-Za-z0-9._~!$&'()*+,;=:@%\/-]+$/.test(ep.poster_path || '') ? 'https://image.tmdb.org/t/p/w185' + ep.poster_path : '';
            html += `<div class="flex items-center gap-3 p-2 rounded-xl hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
                <div class="cal-poster rounded-lg overflow-hidden bg-gray-100 dark:bg-gray-800 shrink-0 shadow-sm"><img src="${poster ? posterPlaceholder : '/static/img/logo-app-320.png'}" data-calendar-src="${poster}" data-calendar-state="${poster ? 'pending' : 'fallback'}" data-calendar-tmdb="${tmdbPoster}" alt="${escapeHtml(ep.series_name)}" class="w-full h-full object-cover" decoding="async"></div>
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
    const destinations = {requests: '/requests_admin', automation: '/requests_admin', notifications: '/operations'};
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
window.setWeatherCity = setWeatherCity;
window.fetchWeather = fetchWeather;
window.getWeatherIcon = getWeatherIcon;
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
