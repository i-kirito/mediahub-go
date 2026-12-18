/**
 * dashboard/charts.js
 * Chart.js 图表管理 — 趋势图 + 入库统计
 * 使用 .update() 替代 destroy/recreate 提升性能
 */

let currentTrendDim = 'day';

function switchTrend(dim) {
    currentTrendDim = dim;
    ['day', 'week', 'month'].forEach(d => {
        const btn = document.getElementById(`trend-btn-${d}`);
        if (!btn) return;
        btn.className = d === dim
            ? 'trend-btn bg-white dark:bg-gray-600 shadow-sm text-gray-900 dark:text-white transition font-medium'
            : 'trend-btn text-gray-500 hover:text-gray-900 dark:hover:text-white transition';
    });
    initTrendChart('all', dim);
}

async function initTrendChart(userId, dimension = 'day') {
    const isDark = document.documentElement.classList.contains('dark');
    const textColor = isDark ? '#6b7280' : '#9ca3af';

    // 🔥 使用 AbortSignal，不阻塞
    fetchJSON(`/api/stats/trend?user_id=${userId}&dimension=${dimension}`, { signal: getDashboardSignal() })
        .then(json => {
            const canvasEl = document.getElementById('trendChart');
            if (!canvasEl) return;
            if (canvasEl.parentElement) {
                canvasEl.parentElement.querySelectorAll('.skeleton').forEach(el => el.remove());
            }
            canvasEl.classList.remove('hidden');
            const ctx = canvasEl.getContext('2d');
            const data = json.data || {};
            const labels = Object.keys(data);
            const values = Object.values(data).map(v => Math.round(v / 3600));

            const gradient = ctx.createLinearGradient(0, 0, 0, 300);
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
            if (window._trendChart && window._trendChart.canvas === canvasEl) {
                window._trendChart.data = chartData;
                window._trendChart.options = chartOpts;
                window._trendChart.update();
            } else {
                if (window._trendChart) {
                    try { window._trendChart.destroy(); } catch (_) {}
                }
                window._trendChart = new Chart(ctx, { type: 'line', data: chartData, options: chartOpts });
            }
        })
        .catch(e => {
            if (e.name !== 'AbortError') {
                console.error('[TrendChart] 加载失败:', e);
            }
        });
}

/* ---- 入库统计柱状图（服务端缓存 + 前端缓存） ---- */
const ADDED_CACHE_KEY = 'ep_added_stats_v3';
const ADDED_CACHE_TTL = 300000; // 5分钟

function currentWeekKey(now = new Date()) {
    const date = new Date(now.getFullYear(), now.getMonth(), now.getDate());
    const offset = (date.getDay() + 6) % 7;
    date.setDate(date.getDate() - offset);
    return `${date.getFullYear()}-${String(date.getMonth() + 1).padStart(2, '0')}-${String(date.getDate()).padStart(2, '0')}`;
}

function validAddedStats(data) {
    const integer = value => typeof value === 'number' && Number.isInteger(value) && value >= 0;
    return Boolean(data && integer(data.total_this_week) && Array.isArray(data.trend) && data.trend.length === 7 &&
        data.trend.every(integer) && data.trend.reduce((sum, value) => sum + Number(value), 0) === Number(data.total_this_week));
}

function renderAddedStatus(data) {
    const state = data?.state || 'ready';
    const message = state === 'stale' ? '暂用上次统计' : (state === 'unavailable' ? '统计暂不可用，稍后重试' : '');
    const total = document.getElementById('added-week-total');
    const card = total?.closest('.widget-item') || total?.parentElement?.parentElement;
    if (!card) return;
    let note = card.querySelector('[data-added-stats-status]');
    if (!message) { if (note) note.remove(); return; }
    if (!note) {
        note = document.createElement('div');
        note.dataset.addedStatsStatus = '';
        note.className = 'text-[10px] text-amber-500 px-5 pb-2';
        card.appendChild(note);
    }
    note.textContent = message;
}

function applyAddedStats(data) {
    const total = document.getElementById('added-week-total');
    if (total) total.textContent = validAddedStats(data) ? String(Number(data.total_this_week)) : '—';
    renderAddedStatus(data);
    if (validAddedStats(data)) renderAddedChart(data);
    else {
        const wrapper = document.getElementById('addedStatsChart')?.parentElement?.querySelector('.added-chart-wrapper');
        if (wrapper) wrapper.remove();
    }
}

async function fetchAddedStats(force = false) {
    const container = document.getElementById('addedStatsChart');
    
    // 🔥 先从 localStorage 缓存渲染（秒出）
    try {
        const cached = localStorage.getItem(ADDED_CACHE_KEY);
        if (cached) {
            const { data, ts, week } = JSON.parse(cached);
            if (!force && week === currentWeekKey() && validAddedStats(data) && Date.now() - ts < ADDED_CACHE_TTL) {
                applyAddedStats(data);
            }
        }
    } catch (e) {}
    
    // 🔥 后台请求新数据（不阻塞，使用 AbortSignal）
    try {
        const signal = getDashboardSignal();
        const json = await fetchJSON('/api/stats/recent_added', { noCache: true, signal });
        if (signal?.aborted || !document.getElementById('addedStatsChart')) return;
        if (json.status !== 'success') throw new Error('stats unavailable');
        const d = json.data;

        applyAddedStats(d);
            
        const ready = (d.state || 'ready') === 'ready' && validAddedStats(d);
        if (ready) localStorage.setItem(ADDED_CACHE_KEY, JSON.stringify({ data: d, ts: Date.now(), week: currentWeekKey() }));
        markDashboardStatsPending('added', !ready);
    } catch (e) {
        if (e.name === 'AbortError') return;
        applyAddedStats({total_this_week: null, trend: null, state: 'unavailable'});
        markDashboardStatsPending('added', true);
    }
}

function renderAddedChart(d) {
    const canvas = document.getElementById('addedStatsChart');
    if (!canvas) {
        console.error('[Dashboard] 找不到 addedStatsChart 元素');
        return;
    }


    if (!validAddedStats(d)) return;
    const data = d.trend.map(Number);
    
    const labels = ['一', '二', '三', '四', '五', '六', '日'];
    const isDark = document.documentElement.classList.contains('dark');
    const barColor = isDark ? '#f97316' : '#fb923c';
    const textColor = isDark ? '#9ca3af' : '#6b7280';
    const maxVal = Math.max(...data, 1);

    // 获取容器
    let container = canvas.parentElement;
    
    // 创建或获取 wrapper
    let chartWrapper = container.querySelector('.added-chart-wrapper');
    if (!chartWrapper) {
        chartWrapper = document.createElement('div');
        chartWrapper.className = 'added-chart-wrapper';
        chartWrapper.style.cssText = 'display:flex;align-items:flex-end;justify-content:space-between;height:100%;width:100%;padding:0 2px;';
        canvas.style.display = 'none';
        container.appendChild(chartWrapper);
    }

    // 清空并渲染柱状图
    chartWrapper.innerHTML = '';
    data.forEach((val, i) => {
        const col = document.createElement('div');
        col.style.cssText = 'display:flex;flex-direction:column;align-items:center;flex:1;max-width:32px;height:100%;';

        // 数值
        const num = document.createElement('span');
        num.textContent = val;
        num.style.cssText = `font-size:10px;font-weight:700;font-family:ui-monospace,monospace;color:${textColor};margin-bottom:2px;flex-shrink:0;`;

        // 柱子容器（跟随父容器高度）
        const barContainer = document.createElement('div');
        barContainer.style.cssText = 'width:100%;flex:1;position:relative;flex-shrink:0;min-height:20px;';

        // 柱子（绝对定位，从底部向上生长）
        const bar = document.createElement('div');
        const heightPct = maxVal > 0 ? (val / maxVal) * 100 : 0;
        bar.style.cssText = `position:absolute;bottom:0;left:0;right:0;background:${barColor};border-radius:3px 3px 0 0;min-height:2px;height:${heightPct}%;transition:height 0.5s ease;`;

        // 星期标签
        const label = document.createElement('span');
        label.textContent = labels[i];
        label.style.cssText = `font-size:9px;font-weight:500;color:${textColor};margin-top:3px;opacity:0.7;flex-shrink:0;`;

        barContainer.appendChild(bar);
        col.appendChild(num);
        col.appendChild(barContainer);
        col.appendChild(label);
        chartWrapper.appendChild(col);
    });
}

window.switchTrend = switchTrend;
window.initTrendChart = initTrendChart;
window.fetchAddedStats = fetchAddedStats;
window.currentTrendDim = currentTrendDim;
// 让外部能读到当前维度
Object.defineProperty(window, 'currentTrendDim', {
    get: () => currentTrendDim,
    set: (v) => { currentTrendDim = v; }
});
