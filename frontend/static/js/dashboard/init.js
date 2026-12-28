/**
 * dashboard/init.js
 * 仪表盘入口 — 初始化布局、加载所有 widget 数据
 * 🔥 优化版：使用聚合 API 一次性获取首屏数据 + 后端预热缓存支持
 * 依赖: state.js, utils.js, layout.js, widgets.js, charts.js
 */

/* ---- 🔥 全局请求控制器 - 在文件开头立即初始化 ---- */
window._dashboardAbortController = null;

function cancelDashboardRequests() {
    if (window._dashboardAbortController) {
        window._dashboardAbortController.abort();
        window._dashboardAbortController = null;
    }
    window.AppRuntime?.stopPoll('dashboard.system-monitor');
    window.AppRuntime?.stopPoll('dashboard.now-playing');
    window.AppRuntime?.stopPoll('dashboard.subscriptions-overview');
    window.AppRuntime?.stopPoll('dashboard.downloads-overview');
    if (window._dashboardStatsRetryTimer) clearTimeout(window._dashboardStatsRetryTimer);
    window._dashboardStatsRetryTimer = null;
    if (window._dashboardStatsPending) window._dashboardStatsPending = { library: false, added: false };
}

// 页面卸载时取消请求
window.addEventListener('beforeunload', cancelDashboardRequests);

// 🔥 点击导航链接时立即取消请求 + 强制跳转
document.addEventListener('click', (e) => {
    const link = e.target && typeof e.target.closest === 'function' ? e.target.closest('a[href]') : null;
    if (link && link.href && !link.href.includes('#') && !link.target) {
        const href = link.href;
        if (href !== window.location.href && !href.startsWith('javascript:')) {
            cancelDashboardRequests();
            try { window.stop(); } catch (_) {}
            e.preventDefault();
            e.stopPropagation();
            window.location.href = href;
        }
    }
}, true);

/* ---- 🔥 后端预热状态检测 ---- */
let _backendPreloaded = false;

async function checkBackendPreloadStatus() {
    try {
        const json = await fetchJSON('/api/dashboard/preload_status', { noCache: true, timeout: 3000 });
        if (json.status === 'success' && json.data.cached) {
            _backendPreloaded = true;
            return true;
        }
        return false;
    } catch (e) {
        return false;
    }
}

/* ---- 看板管理 Modal ---- */
function openDashManager() {
    const modal = document.getElementById('dash-manager-modal');
    const content = document.getElementById('dash-manager-content');
    const list = document.getElementById('widget-toggle-list');
    const state = DashboardState.get();
    const names = DashboardState.widgetNames;

    list.innerHTML = state.order.map(id => {
        const isChecked = state.visible[id] !== false;
        return `<div class="p-3.5 rounded-xl border border-gray-100 dark:border-white/5 hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
            <div class="flex items-center justify-between">
                <span class="text-[14px] font-bold text-gray-800 dark:text-gray-200">${escapeHtml(names[id] || id)}</span>
                <label class="relative inline-flex items-center cursor-pointer">
                    <input type="checkbox" class="sr-only peer" ${isChecked ? 'checked' : ''} onchange="toggleWidgetVisibility('${id}', this.checked)">
                    <div class="w-9 h-5 bg-gray-200 peer-focus:outline-none rounded-full peer dark:bg-gray-700 peer-checked:after:translate-x-full peer-checked:after:border-white after:content-[''] after:absolute after:top-[2px] after:left-[2px] after:bg-white after:border-gray-300 after:border after:rounded-full after:h-4 after:w-4 after:transition-all dark:border-gray-600 peer-checked:bg-brand-500 shadow-inner"></div>
                </label>
            </div>
            <p class="text-[11px] text-gray-400 mt-1.5">点击卡片右上角 <i class="fa-solid fa-ellipsis text-[9px]"></i> 菜单调节宽度</p>
        </div>`;
    }).join('');

    modal.classList.remove('hidden'); modal.classList.add('flex');
    setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
}

function closeDashManager() {
    const modal = document.getElementById('dash-manager-modal');
    const content = document.getElementById('dash-manager-content');
    modal.classList.add('opacity-0'); content.classList.add('scale-95');
    setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
}

function toggleWidgetVisibility(id, isVisible) {
    const el = document.querySelector(`.widget-item[data-id="${id}"]`);
    if (isVisible) {
        el.classList.remove('hidden');
        el.style.animation = 'pulse 0.5s cubic-bezier(0.4, 0, 0.6, 1)';
    } else {
        el.classList.add('hidden');
    }
    DashboardState.setVisible(id, isVisible);
}

function resetDashboardLayout() {
    DashboardState.reset();
    location.reload();
}

/* ---- 骨架屏渲染 ---- */
function showSkeletons() {
    // 订阅概览 / 下载概览骨架
    ['subs-kpi-active', 'subs-kpi-total', 'subs-kpi-split', 'subs-kpi-sites'].forEach(id => {
        const el = document.getElementById(id);
        if (el) el.innerHTML = '<span class="skeleton skeleton-text inline-block" style="width:36px"></span>';
    });

    // 🔥 服务器状态不显示骨架屏，保持 --% 状态，等待 fetchSystemMonitor 更新
    // 因为 fetchSystemMonitor 会先从缓存读取，再后台刷新

    // 入库统计骨架
    const addedTotal = document.getElementById('added-week-total');
    if (addedTotal) addedTotal.innerHTML = '<span class="skeleton skeleton-text skeleton-text-lg inline-block" style="width:50px"></span>';

    // 媒体库储量骨架
    ['lib-movies', 'lib-series', 'lib-episodes'].forEach(id => {
        const el = document.getElementById(id);
        if (el) el.innerHTML = '<span class="skeleton skeleton-text skeleton-text-lg inline-block" style="width:40px"></span>';
    });

    // 核心指标骨架
    ['stat-plays', 'stat-users', 'stat-duration'].forEach(id => {
        const el = document.getElementById(id);
        if (el) el.innerHTML = '<span class="skeleton skeleton-text skeleton-text-lg inline-block" style="width:50px"></span>';
    });

    // 媒体库列表骨架
    const libContainer = document.getElementById('library-container');
    if (libContainer) {
        let libSkeleton = '<div class="grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-3 w-full">';
        for (let i = 0; i < 6; i++) {
            libSkeleton += `<div class="skeleton aspect-video rounded-2xl"></div>`;
        }
        libSkeleton += '</div>';
        libContainer.innerHTML = libSkeleton;
    }

    // 白金观影榜骨架
    const topContainer = document.getElementById('top-users-container');
    if (topContainer) {
        let topSkeleton = '';
        for (let i = 0; i < 5; i++) {
            topSkeleton += `<div class="skeleton-row"><div class="skeleton skeleton-avatar"></div><div class="flex-1"><div class="skeleton skeleton-text" style="width:60%"></div><div class="skeleton skeleton-text-sm mt-1" style="width:40%"></div></div></div>`;
        }
        topContainer.innerHTML = topSkeleton;
    }

    // 趋势图骨架
    const trendChart = document.getElementById('trendChart');
    if (trendChart && trendChart.parentElement) {
        trendChart.parentElement.innerHTML = '<div class="skeleton w-full h-full rounded-xl" style="min-height:200px"></div><canvas id="trendChart" class="hidden"></canvas>';
    }

    // 追剧日历骨架
    const calendarContainer = document.getElementById('calendar-today-container');
    if (calendarContainer) {
        let calSkeleton = '';
        for (let i = 0; i < 3; i++) {
            calSkeleton += '<div class="flex items-center gap-3 p-2"><div class="skeleton w-10 h-14 rounded-lg shrink-0"></div><div class="flex-1"><div class="skeleton skeleton-text" style="width:70%"></div><div class="skeleton skeleton-text-sm mt-1" style="width:40%"></div></div></div>';
        }
        calendarContainer.innerHTML = calSkeleton;
    }

    // 媒体库质量骨架
    const qualityContainer = document.getElementById('quality-container');
    if (qualityContainer) {
        let qSkeleton = '<div class="w-full space-y-3">';
        for (let i = 0; i < 4; i++) {
            qSkeleton += '<div><div class="skeleton skeleton-text-sm mb-1" style="width:30%"></div><div class="skeleton h-2 rounded-full w-full"></div></div>';
        }
        qSkeleton += '</div>';
        qualityContainer.innerHTML = qSkeleton;
    }

    // 终端分布骨架
    const clientsContainer = document.getElementById('clients-container');
    if (clientsContainer) {
        let clSkeleton = '<div class="w-full space-y-3">';
        for (let i = 0; i < 4; i++) {
            clSkeleton += '<div><div class="skeleton skeleton-text-sm mb-1" style="width:40%"></div><div class="skeleton h-2 rounded-full w-full"></div></div>';
        }
        clSkeleton += '</div>';
        clientsContainer.innerHTML = clSkeleton;
    }

    // 外部服务骨架
    const connectivityContainer = document.getElementById('connectivity-container');
    if (connectivityContainer) {
        let connSkeleton = '';
        for (let i = 0; i < 3; i++) {
            connSkeleton += '<div class="flex items-center gap-2.5 p-2 rounded-xl"><div class="skeleton w-7 h-7 rounded-lg shrink-0"></div><div class="flex-1"><div class="skeleton skeleton-text" style="width:60%"></div></div><div class="skeleton w-8 h-3 rounded"></div></div>';
        }
        connectivityContainer.innerHTML = connSkeleton;
    }

    // 后台任务骨架
    const tasksContainer = document.getElementById('tasks-health-container');
    if (tasksContainer) {
        let taskSkeleton = '<div class="flex gap-2 mb-2"><div class="skeleton w-16 h-5 rounded-full"></div><div class="skeleton w-16 h-5 rounded-full"></div></div>';
        for (let i = 0; i < 3; i++) {
            taskSkeleton += '<div class="flex items-center gap-2 py-1"><div class="skeleton w-1.5 h-1.5 rounded-full shrink-0"></div><div class="skeleton skeleton-text flex-1" style="width:70%"></div></div>';
        }
        tasksContainer.innerHTML = taskSkeleton;
    }

    const attentionContainer = document.getElementById('attention-container');
    if (attentionContainer) {
        attentionContainer.innerHTML = '<div class="col-span-full space-y-2"><div class="skeleton h-12 rounded-xl"></div><div class="skeleton h-12 rounded-xl"></div></div>';
    }
}

/* ---- 🔥 主初始化（缓存优先 + 后台刷新） ---- */

/* ---- 🔥 缓存管理 ---- */
const CACHE_KEYS = {
    dashboard: 'ep_dashboard_init_cache_v2',
    addedStats: 'ep_added_stats_cache'
};
const CACHE_TTL = 60000; // 1分钟缓存

function initHasValidLibrary(data) {
    const lib = data?.dashboard?.library;
    return Boolean(lib && ['movie', 'series', 'episode'].every(key =>
        typeof lib[key] === 'number' && Number.isInteger(lib[key]) && lib[key] >= 0));
}

function renderInitDashboard(data) {
    const dashboard = data?.dashboard;
    if (!dashboard) return;
    const lib = dashboard.library || {};
    const valid = initHasValidLibrary(data);
    document.getElementById('lib-movies').textContent = valid ? lib.movie : '—';
    document.getElementById('lib-series').textContent = valid ? lib.series : '—';
    document.getElementById('lib-episodes').textContent = valid ? lib.episode : '—';
    document.getElementById('stat-plays').textContent = dashboard.total_plays ?? '0';
    document.getElementById('stat-users').textContent = dashboard.active_users ?? '0';
    document.getElementById('stat-duration').textContent = Math.round((dashboard.total_duration || 0) / 3600) || '0';
    if (typeof renderLibraryStatus === 'function') renderLibraryStatus(dashboard);
}

// 从当前版本且未过期的缓存立即渲染。
function renderFromCache() {
    try {
        const cached = localStorage.getItem(CACHE_KEYS.dashboard);
        if (cached) {
            const { data, ts } = JSON.parse(cached);
            if (data && Date.now() - Number(ts || 0) < CACHE_TTL) {
                // 立即渲染缓存数据
                renderInitDashboard(data);
                if (data.libraries && data.libraries.length > 0) {
                    renderLibraries(data.libraries);
                }
                if (data.trend) {
                    initTrendChartWithData(data.trend);
                }
                if (data.top_users && data.top_users.length > 0) {
                    renderTopUsersList(data.top_users);
                }
                return true;
            }
        }
    } catch (e) {
        console.warn('[Dashboard] 缓存解析失败:', e);
    }
    return false;
}

// 渲染媒体库列表
function renderLibraries(libraries) {
    const container = document.getElementById('library-container');
    if (!container || !libraries.length) return;
    let html = '';
    libraries.forEach(lib => {
        const imageTag = lib.ImageTag || '';
        const versionParam = imageTag ? `?v=${imageTag}` : '';
        // rv 为一次性缓存修订号：媒体库封面没有 ImageTag，旧响应会被浏览器缓存 24h，
        // 提升 rv 可强制所有客户端重新拉取一次（之后由后端 5 分钟 TTL 保证新鲜）。
        const imgUrl = `/api/proxy/image/${encodeURIComponent(lib.Id)}/primary${versionParam}${versionParam ? '&' : '?'}w=320&q=72&rv=3`;
        const name = escapeHtml(lib.Name);
        html += `<div onclick="jumpToLibrary('${escapeHtml(lib.Id)}')" class="lib-card relative aspect-video rounded-2xl overflow-hidden cursor-pointer bg-gray-200 dark:bg-apple-hoverDark">
            <img src="${imgUrl}" class="lib-cover" alt="${name}" onload="autoFitLibraryHeight()" onerror="this.src='/static/img/logo-app-320.png'" loading="lazy">
            <div class="absolute bottom-0 inset-x-0 p-3 pb-3 flex justify-center items-end bg-gradient-to-t from-black/60 to-transparent"><h4 class="text-white font-semibold text-sm md:text-[15px] truncate w-full text-center tracking-widest drop-shadow-md">${name}</h4></div>
        </div>`;
    });
    container.innerHTML = html;
    requestAnimationFrame(() => autoFitLibraryHeight());
}

/** 通用海报网格自动高度 — 根据内容计算最优 grid-row span
 *  @param {string} widgetId  - widget data-id
 *  @param {string} containerId - 容器元素 id
 *  @param {number} [maxRows] - 限制显示行数（超出滚动），0 或省略 = 显示全部
 */
let _autoFitTimers = {};
function autoFitPosterGrid(widgetId, containerId, maxRows) {
    clearTimeout(_autoFitTimers[widgetId]);
    _autoFitTimers[widgetId] = setTimeout(() => _doAutoFitPosterGrid(widgetId, containerId, maxRows || 0), 80);
}

const LIBRARY_GRID_LAYOUT_VERSION = 'v540';
function migrateLibraryGridLayout(state) {
    if (!state || window.innerWidth < 768) return state;
    try {
        const migrationKey = `ep_library_grid_layout_${LIBRARY_GRID_LAYOUT_VERSION}`;
        if (localStorage.getItem(migrationKey) === '1') return state;
        if (state.manualHeights) delete state.manualHeights['widget-library'];
        localStorage.setItem(migrationKey, '1');
        DashboardState.update({ manualHeights: state.manualHeights || {} });
    } catch (_) {}
    return state;
}

function _doAutoFitPosterGrid(widgetId, containerId, maxRows) {
    const widget = document.querySelector(`.widget-item[data-id="${widgetId}"]`);
    const container = document.getElementById(containerId);
    if (!widget || !container || window.innerWidth < 768) return;

    const cards = container.children;
    if (!cards.length) return;

    // 旧的溢出适配会给超出行写入 display:none；重新计算前必须恢复全部卡片，
    // 否则刷新后隐藏的行无法参与尺寸测量，拖宽或缩放窗口也不会再出现。
    Array.from(cards).forEach(card => {
        card.style.display = '';
        if (widgetId === 'widget-library') {
            card.style.width = '';
            card.style.height = '';
            card.style.aspectRatio = '';
            card.style.maxHeight = '';
        }
    });
    container.style.maxHeight = 'none';
    container.style.overflow = 'visible';
    if (widgetId === 'widget-library') container.style.gridAutoRows = '';
    void container.offsetHeight;

    // 用户拖动过高度后，以手动尺寸为准。内容超出时在组件内部滚动，
    // 后续图片加载、数据刷新和 ResizeObserver 不再把卡片重新撑大。
    const state = migrateLibraryGridLayout(DashboardState.get());
    const firstCard = cards[0];
    const containerW = container.clientWidth;
    const cardW = firstCard.offsetWidth || 120;
    const style = getComputedStyle(container);
    const colGap = parseFloat(style.columnGap) || 12;
    const rowGap = parseFloat(style.rowGap) || 16;
    const colsPerRow = Math.max(1, Math.floor((containerW + colGap) / (cardW + colGap)));
    const totalRows = Math.ceil(cards.length / colsPerRow);
    const cardH = firstCard.offsetHeight || 180;

    const title = widget.querySelector('h3');
    const titleStyle = title ? getComputedStyle(title) : null;
    const titleH = title
        ? title.offsetHeight + (parseFloat(titleStyle.marginTop) || 0) + (parseFloat(titleStyle.marginBottom) || 0)
        : 36;
    const widgetStyle = getComputedStyle(widget);
    const padTop = parseFloat(widgetStyle.paddingTop) || 24;
    const padBot = parseFloat(widgetStyle.paddingBottom) || 24;

    if (state?.manualHeights?.[widgetId] === true) {
        container.style.overflowX = 'hidden';
        if (container.classList.contains('adaptive-grid-poster')) {
            // 按单张理想宽度约 128px 均匀铺满整行（标准半宽卡片下为一行 6 张），配合封面 width:100% 与 max-height 避免大间距和标题裁切
            const idealCardW = 128;
            const fillCols = Math.max(2, Math.round((containerW + colGap) / (idealCardW + colGap)));
            container.style.gridTemplateColumns = `repeat(${fillCols}, minmax(0, 1fr))`;
            container.style.maxHeight = '';
            container.style.overflowY = 'auto';
            return;
        }
        if (widgetId === 'widget-library' && cardH > 0) {
            // 媒体库按整行截断可见高度，避免底部露出半截下一行，超出部分通过内部滚动查看。
            // 可见行始终拉伸铺满卡片剩余高度，消除底部空白；手动拉高后自然多展示一行。
            const availableH = Math.max(cardH, widget.clientHeight - padTop - padBot - titleH);
            const desiredRows = maxRows > 0 ? Math.min(totalRows, maxRows) : totalRows;
            const naturalFitRows = Math.max(1, Math.min(totalRows, Math.floor((availableH + rowGap) / (cardH + rowGap))));
            const showRows = Math.max(desiredRows, naturalFitRows);
            const fittedCardH = Math.floor((availableH - (showRows - 1) * rowGap) / showRows);
            if (fittedCardH >= 80) {
                container.style.gridAutoRows = fittedCardH + 'px';
                Array.from(cards).forEach(card => {
                    card.style.width = '100%';
                    card.style.height = '100%';
                    card.style.aspectRatio = 'auto';
                    card.style.maxHeight = 'none';
                });
                const exactRowsH = Math.ceil(showRows * fittedCardH + (showRows - 1) * rowGap);
                container.style.maxHeight = exactRowsH + 'px';
                container.style.overflowY = totalRows > showRows ? 'auto' : 'visible';
                return;
            }
            const fitRows = naturalFitRows;
            if (totalRows > fitRows) {
                const exactRowsH = Math.ceil(fitRows * cardH + (fitRows - 1) * rowGap);
                container.style.maxHeight = exactRowsH + 'px';
                container.style.overflowY = 'auto';
            } else {
                container.style.maxHeight = '';
                container.style.overflowY = 'visible';
            }
            return;
        }
        container.style.maxHeight = '';
        container.style.overflowY = 'auto';
        return;
    }

    if (container.classList.contains('adaptive-grid-poster')) {
        container.style.gridTemplateColumns = '';
    }

    // 计算显示行数和内容高度
    const displayRows = maxRows > 0 ? Math.min(totalRows, maxRows) : totalRows;
    const contentH = displayRows * (cardH + rowGap) - rowGap;

    const neededPx = titleH + contentH + padTop + padBot;
    const neededSpan = Math.max(3, Math.ceil((neededPx + Layout.GAP) / (Layout.ROW_H + Layout.GAP)));

    const curSpan = parseInt((widget.style.gridRow || '').replace(/\D/g, '')) || 0;
    if (neededSpan !== curSpan) {
        widget.style.gridRow = `span ${neededSpan}`;
    }

    if (widgetId === 'widget-library') {
        // 网格行高以 60px 为粒度，neededSpan 取整后卡片下方常会留下几十像素空白。
        // 媒体库卡片改为按可见行数拉伸铺满容器高度，既消除底部空白，也让封面更饱满。
        const widgetH = neededSpan * Layout.ROW_H + (neededSpan - 1) * Layout.GAP;
        const availableH = Math.max(0, widgetH - padTop - padBot - titleH);
        const rowsToShow = Math.max(1, displayRows);
        const fittedCardH = Math.floor((availableH - (rowsToShow - 1) * rowGap) / rowsToShow);
        if (fittedCardH >= 80) {
            container.style.gridAutoRows = fittedCardH + 'px';
            Array.from(cards).forEach(card => {
                card.style.width = '100%';
                card.style.height = '100%';
                card.style.aspectRatio = 'auto';
                card.style.maxHeight = 'none';
            });
            const exactRowsH = Math.ceil(rowsToShow * fittedCardH + (rowsToShow - 1) * rowGap);
            container.style.maxHeight = exactRowsH + 'px';
            container.style.overflowY = totalRows > rowsToShow ? 'auto' : 'visible';
        } else if (maxRows > 0 && totalRows > maxRows) {
            container.style.maxHeight = Math.max(0, Math.ceil(contentH)) + 'px';
            container.style.overflowY = 'auto';
        } else {
            container.style.maxHeight = 'none';
            container.style.overflowY = 'visible';
        }
    } else if (maxRows > 0 && totalRows > maxRows) {
        // 限制行数时：按精确整行高度限制可见区域，避免底部露出半截下一行
        const widgetH = neededSpan * Layout.ROW_H + (neededSpan - 1) * Layout.GAP;
        const maxContainerH = widgetH - padTop - padBot - titleH;
        const clampedH = Math.min(Math.ceil(contentH), Math.max(0, maxContainerH));
        container.style.maxHeight = Math.max(0, clampedH) + 'px';
        container.style.overflowY = 'auto';
    } else {
        container.style.maxHeight = 'none';
        container.style.overflowY = 'visible';
    }

    if (state && state.sizes[widgetId]) {
        const { w } = Layout.parseSizeStr(state.sizes[widgetId]);
        const nextSize = `${w}x${neededSpan}`;
        if (state.sizes[widgetId] !== nextSize) {
            state.sizes[widgetId] = nextSize;
            DashboardState.update({ sizes: state.sizes });
        }
    }
}

/** 媒体库专用封装 */
function autoFitLibraryHeight() {
    autoFitPosterGrid('widget-library', 'library-container', 2);
}

// 比较数据是否有变化
function hasDataChanged(oldData, newData, keys) {
    if (!oldData || !newData) return true;
    for (const key of keys) {
        if (JSON.stringify(oldData[key]) !== JSON.stringify(newData[key])) {
            return true;
        }
    }
    return false;
}

async function init() {
    // 仪表盘聚合接口展示全站口径；恢复请求必须沿用同一范围。
    const dashboardStatsUserId = 'all';

    // 🔥 布局引擎异步初始化（不阻塞其他操作）
    Layout.init().then(() => Layout.setupResizeObserver()).catch(() => {});

    // 创建请求控制器
    window._dashboardAbortController = new AbortController();
    const signal = window._dashboardAbortController.signal;

    // 🔥 先尝试从缓存渲染（不阻塞）
    const hasCache = renderFromCache();

    // 🔥 后端预热状态检测（不阻塞，异步进行）
    checkBackendPreloadStatus().then(backendReady => {
        if (!hasCache && !backendReady) {
            showSkeletons();
        }
    });

    // 获取旧缓存用于比较
    let oldCacheData = null;
    try {
        const oldCache = localStorage.getItem(CACHE_KEYS.dashboard);
        if (oldCache) {
            oldCacheData = JSON.parse(oldCache).data;
        }
    } catch (e) {}

    // ===== 🔥 后台刷新数据（每次都请求） =====
    fetchJSON('/api/dashboard/init', { signal, noCache: true }).then(initRes => {
        if (signal.aborted) return;
        if (initRes.status === 'success') {
            const data = initRes.data;

            // 保留其余初始化数据；统计异常时沿用最后一次可信馆藏，避免污染缓存。
            const libraryValid = initHasValidLibrary(data);
            const libraryState = data.dashboard?.library_status?.state || 'ready';
            const libraryReady = libraryValid && libraryState === 'ready';
            if (libraryReady) localStorage.setItem(CACHE_KEYS.dashboard, JSON.stringify({ data, ts: Date.now() }));
            markDashboardStatsPending('library', !libraryReady, dashboardStatsUserId);
            const shouldUseBrowserFallback = (!libraryValid || libraryState === 'unavailable') && initHasValidLibrary(oldCacheData);
            const displayData = shouldUseBrowserFallback ? {
                ...data,
                dashboard: {
                    ...(data.dashboard || {}),
                    library: oldCacheData.dashboard.library,
                    library_status: {state: 'stale', message: '暂用上次统计'}
                }
            } : data;

            // 🔥 检查核心数据是否有变化，有变化才更新 UI
            const coreChanged = hasDataChanged(oldCacheData, displayData, ['dashboard', 'libraries', 'top_users', 'trend']);
            
            if (coreChanged || !hasCache) {
                // 更新核心数据
                renderInitDashboard(displayData);

                if (data.libraries && data.libraries.length > 0) {
                    renderLibraries(data.libraries);
                }

                if (data.top_users && data.top_users.length > 0) {
                    renderTopUsersList(data.top_users);
                }

                if (data.trend) {
                    initTrendChartWithData(data.trend);
                }
            }
        }
        else {
            markDashboardStatsPending('library', true, dashboardStatsUserId);
        }
    }).catch(e => {
        if (e.name !== 'AbortError') {
            console.error('[Dashboard] 刷新失败:', e);
            markDashboardStatsPending('library', true, dashboardStatsUserId);
        }
    });

    // ===== 🔥 P1：系统监控单独加载（不阻塞） =====
    fetchSystemMonitor().catch(() => {});

    // 页面隐藏或离线时由共享运行时自动暂停，避免后台标签持续占用接口。
    window.AppRuntime?.every('dashboard.system-monitor', fetchSystemMonitor, 30000, { silent: true, maxBackoff: 4 });

    // ===== 🔥 P2：非核心数据立即并行加载（不再人为延迟2秒） =====
    if (!signal.aborted) {
        fetchSubscriptionsOverview().catch(() => {});
        fetchDownloadsOverview().catch(() => {});
        fetchTodayCalendar().catch(() => {});
        fetchConnectivity().catch(() => {});
        fetchTasksHealth().catch(() => {});
        fetchAttention().catch(() => {});
        fetchAddedStats().catch(() => {});

        // 🔥 正在热播 + 订阅/下载概览：按共享运行时周期刷新（页面隐藏或离线自动暂停）
        fetchNowPlaying().catch(() => {});
        window.AppRuntime?.every('dashboard.now-playing', fetchNowPlaying, 10000, { silent: true, maxBackoff: 4 });
        window.AppRuntime?.every('dashboard.subscriptions-overview', fetchSubscriptionsOverview, 60000, { silent: true, maxBackoff: 4 });
        window.AppRuntime?.every('dashboard.downloads-overview', fetchDownloadsOverview, 15000, { silent: true, maxBackoff: 4 });
    }

    // ===== 🔥 P3：延迟加载海报列表（懒加载） =====
    setTimeout(() => {
        if (signal.aborted) return;
        lazyLoadWidget('widget-latest', fetchLatest);
        lazyLoadWidget('widget-recent-play', () => fetchRecentActivity('all'));
        lazyLoadWidget('widget-quality', fetchQualityChart);
        lazyLoadWidget('widget-clients', fetchClientsChart);
    }, 100);
}

/* ---- 渲染白金观影榜 ---- */
function renderTopUsersList(data) {
    const container = document.getElementById('top-users-container');
    if (!container) return;
    // 🔥 修复：确保 data 是数组，否则降级到独立 API
    if (!Array.isArray(data) || data.length === 0) {
        fetchTopUsers('all');
        return;
    }
    let html = '';
    data.forEach((user, index) => {
        const rankClass = index === 0 ? 'bg-brand-500 text-white' : index === 1 ? 'bg-gray-800 text-white dark:bg-gray-300 dark:text-black' : index === 2 ? 'bg-gray-400 text-white dark:bg-gray-600 dark:text-white' : 'bg-gray-100 text-gray-500 dark:bg-apple-hoverDark dark:text-gray-400';
        const userName = escapeHtml(user.UserName);
                html += `<div onclick="jumpToUserInsight('${escapeHtml(user.UserId)}')" class="user-rank-card flex items-center justify-between p-2.5 rounded-xl">
            <div class="flex items-center min-w-0">
                <div class="w-6 h-6 rounded-md ${rankClass} flex items-center justify-center font-bold text-[11px] mr-3 shrink-0 shadow-sm">${index + 1}</div>
                <div class="relative w-9 h-9 rounded-full overflow-hidden bg-gray-100 dark:bg-apple-hoverDark shrink-0 mr-3 shadow-sm ring-1 ring-black/5 dark:ring-white/10 flex items-center justify-center">
                    <i class="fa-regular fa-user text-gray-500 dark:text-gray-300 text-sm absolute z-0" aria-hidden="true"></i>
                    <img src="/api/proxy/user_image/${encodeURIComponent(user.UserId)}" onload="this.style.opacity = this.naturalWidth === this.naturalHeight ? '1' : '0'" onerror="this.style.opacity='0'" class="absolute inset-0 w-full h-full object-cover opacity-0 transition-opacity duration-300 z-10">
                </div>
                <div class="truncate"><p class="text-[14px] font-medium text-gray-900 dark:text-white truncate">${userName}</p><p class="text-[11px] text-gray-500 mt-0.5">${user.Plays} 次播放</p></div>
            </div>
            <div class="flex items-center pl-3"><p class="text-[14px] font-semibold text-gray-900 dark:text-white tracking-tight text-right w-12">${Math.round(user.TotalTime/3600)}<span class="text-[9px] font-normal opacity-60 ml-0.5">h</span></p><i class="fa-solid fa-chevron-right text-[10px] text-gray-300 dark:text-gray-600 user-rank-arrow ml-2"></i></div>
        </div>`;
    });
    container.innerHTML = html;
}

/* ---- 趋势图数据初始化 ---- */
function initTrendChartWithData(data) {
    // 直接使用数据渲染趋势图，并移除骨架屏
    const ctx = document.getElementById('trendChart');
    if (!ctx) return;
    if (ctx.parentElement) {
        ctx.parentElement.querySelectorAll('.skeleton').forEach(el => el.remove());
    }
    ctx.classList.remove('hidden');

    const isDark = document.documentElement.classList.contains('dark');
    const textColor = isDark ? '#6b7280' : '#9ca3af';

    const labels = Object.keys(data);
    const values = Object.values(data).map(v => Math.round(v / 3600));

    const gradient = ctx.getContext('2d').createLinearGradient(0, 0, 0, 300);
    gradient.addColorStop(0, isDark ? 'rgba(0, 122, 255, 0.3)' : 'rgba(0, 122, 255, 0.15)');
    gradient.addColorStop(1, 'rgba(0, 122, 255, 0.0)');
    const borderColor = '#007AFF';

    const chartData = {
        labels: labels.length > 0 ? labels : ['无数据'],
        datasets: [{
            label: '播放时长',
            data: values.length > 0 ? values : [0],
            borderColor, backgroundColor: gradient,
            borderWidth: 2.5,
            pointBackgroundColor: borderColor,
            pointBorderColor: isDark ? '#1C1C1E' : '#fff',
            pointBorderWidth: 2, pointRadius: 0, pointHoverRadius: 5,
            fill: true, tension: 0.4
        }]
    };

    const chartOpts = {
        responsive: true, maintainAspectRatio: false,
        interaction: { mode: 'index', intersect: false },
        plugins: {
            legend: { display: false },
            tooltip: {
                backgroundColor: isDark ? 'rgba(28,28,30,0.9)' : 'rgba(255,255,255,0.9)',
                titleColor: isDark ? '#F5F5F7' : '#1C1C1E',
                bodyColor: isDark ? '#A1A1A6' : '#6E6E73',
                borderColor: isDark ? 'rgba(255,255,255,0.1)' : 'rgba(0,0,0,0.05)',
                borderWidth: 1, padding: 10, displayColors: false,
                titleFont: { size: 13, weight: '600' }, bodyFont: { size: 12 },
                callbacks: { label: (ctx) => ctx.parsed.y + ' 小时' }
            }
        },
        scales: {
            y: { beginAtZero: true, border: { display: false }, grid: { display: false }, ticks: { display: false } },
            x: { border: { display: false }, grid: { display: false }, ticks: { font: { family: 'ui-monospace, SFPro, sans-serif', size: 10 }, color: textColor, maxTicksLimit: 6, maxRotation: 0 } }
        }
    };

    // 复用已有实例或创建新实例（若旧 canvas 已被骨架屏替换则重建）
    if (window._trendChart && window._trendChart.canvas === ctx) {
        window._trendChart.data = chartData;
        window._trendChart.options = chartOpts;
        window._trendChart.update();
    } else if (typeof Chart !== 'undefined') {
        if (window._trendChart) {
            try { window._trendChart.destroy(); } catch (_) {}
        }
        window._trendChart = new Chart(ctx.getContext('2d'), { type: 'line', data: chartData, options: chartOpts });
    } else {
        // Chart.js 尚未加载（defer），等加载后再渲染
        window._pendingTrendData = data;
    }
}

// 主题切换时重绘图表
window.addEventListener('theme-changed', () => {
    initTrendChart('all', window.currentTrendDim || 'day');
    fetchAddedStats();
});

/* ---- 卡片菜单（宽度调节/隐藏） ---- */
let currentMenuWidgetId = null;

function toggleWidgetMenu(event, widgetId) {
    event.stopPropagation();
    const popup = document.getElementById('widget-menu-popup');
    const isVisible = !popup.classList.contains('hidden') && currentMenuWidgetId === widgetId;

    if (isVisible) {
        hideWidgetMenu();
        return;
    }

    currentMenuWidgetId = widgetId;
    const btn = event.currentTarget;
    const rect = btn.getBoundingClientRect();

    // 更新宽度按钮高亮
    const state = DashboardState.get();
    const { w } = Layout.parseSizeStr(state.sizes[widgetId] || document.querySelector(`[data-id="${widgetId}"]`)?.dataset.defaultSize || '1x3');
    popup.querySelectorAll('#widget-menu-width-btns .w-btn').forEach(btnEl => {
        const btnW = parseInt(btnEl.dataset.w);
        const active = btnW === w;
        btnEl.className = 'w-btn px-2.5 py-1.5 rounded-lg text-[12px] font-bold transition-all '
            + (active ? 'bg-brand-500 text-white shadow-sm' : 'bg-gray-100 dark:bg-gray-700 text-gray-600 dark:text-gray-300 hover:bg-gray-200 dark:hover:bg-gray-600');
    });

    // 定位弹窗
    popup.style.top = `${rect.bottom + 8}px`;
    popup.style.right = `${window.innerWidth - rect.right}px`;
    popup.classList.remove('hidden');

    // 点击其他地方关闭
    setTimeout(() => {
        document.addEventListener('click', closeWidgetMenuOnOutsideClick, { once: true });
    }, 10);
}

function closeWidgetMenuOnOutsideClick(e) {
    const popup = document.getElementById('widget-menu-popup');
    if (!popup.contains(e.target)) {
        hideWidgetMenu();
    } else {
        setTimeout(() => document.addEventListener('click', closeWidgetMenuOnOutsideClick, { once: true }), 10);
    }
}

function hideWidgetMenu() {
    const popup = document.getElementById('widget-menu-popup');
    popup.classList.add('hidden');
    currentMenuWidgetId = null;
}

function setWidgetSizeFromMenu(w) {
    if (!currentMenuWidgetId) return;
    const el = document.querySelector(`[data-id="${currentMenuWidgetId}"]`);
    if (!el) return;
    const state = DashboardState.get();
    const { h } = Layout.parseSizeStr(state.sizes[currentMenuWidgetId] || el.dataset.defaultSize || '1x3');
    setWidgetSize(currentMenuWidgetId, `${w}x${h}`);
    hideWidgetMenu();
}

function hideWidgetFromMenu() {
    if (!currentMenuWidgetId) return;
    const el = document.querySelector(`[data-id="${currentMenuWidgetId}"]`);
    if (el) {
        el.classList.add('hidden');
        DashboardState.setVisible(currentMenuWidgetId, false);
    }
    hideWidgetMenu();
}

// 点击弹窗内部不关闭
document.getElementById('widget-menu-popup')?.addEventListener('click', e => e.stopPropagation());

// 导出到全局
window.autoFitPosterGrid = autoFitPosterGrid;
window.autoFitLibraryHeight = autoFitLibraryHeight;
window.openDashManager = openDashManager;
window.closeDashManager = closeDashManager;
window.toggleWidgetVisibility = toggleWidgetVisibility;
window.resetDashboardLayout = resetDashboardLayout;
window.toggleWidgetMenu = toggleWidgetMenu;
window.setWidgetSizeFromMenu = setWidgetSizeFromMenu;
window.hideWidgetFromMenu = hideWidgetFromMenu;

// 启动
init();

// Chart.js defer 加载完成后，渲染可能被跳过的趋势图
function _flushPendingTrend() {
    if (window._pendingTrendData && typeof Chart !== 'undefined') {
        initTrendChartWithData(window._pendingTrendData);
        window._pendingTrendData = null;
    }
}
if (document.readyState === 'loading') {
    document.addEventListener('DOMContentLoaded', _flushPendingTrend);
} else {
    // DOMContentLoaded 已触发，Chart.js 应该已加载，直接渲染
    _flushPendingTrend();
}
