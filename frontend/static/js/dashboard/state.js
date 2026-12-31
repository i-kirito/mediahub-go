/**
 * dashboard/state.js
 * 统一的仪表盘状态管理 — 封装 localStorage + 服务端同步
 * 🔥 按设备独立存储（mobile / desktop）
 */
const EP_STORAGE_KEY = 'ep_dashboard_state';

/** 检测当前设备类型：mobile (<768px) / desktop (≥768px) */
function _getDevice() {
    return window.innerWidth < 768 ? 'mobile' : 'desktop';
}

const DashboardState = {
    _state: null,
    _saveTimer: null,
    _serverLoaded: false,

    /** 默认 widget 顺序 */
    defaultOrder: [
        'widget-attention', 'widget-subscriptions', 'widget-downloads', 'widget-sysmon', 'widget-added-stats', 'widget-storage',
        'widget-stats', 'widget-library', 'widget-latest', 'widget-recent-play',
        'widget-trend', 'widget-top-users', 'widget-quality',
        'widget-clients', 'widget-connectivity', 'widget-tasks', 'widget-nowplaying'
    ],

    /** Widget 中文名映射 */
    widgetNames: {
        'widget-attention': '今日待处理', 'widget-subscriptions': '订阅概览', 'widget-downloads': '下载概览',
        'widget-sysmon': '服务器监控', 'widget-added-stats': '入库汇总',
        'widget-storage': '媒体库储量', 'widget-stats': '核心运营指标', 'widget-library': '我的媒体库',
        'widget-latest': '最近入库媒体', 'widget-recent-play': '全站最近播放', 'widget-trend': '趋势追踪',
        'widget-top-users': '白金观影榜', 'widget-quality': '媒体库质量',
        'widget-clients': '终端分布', 'widget-connectivity': '外部服务', 'widget-tasks': '后台任务',
        'widget-nowplaying': '正在热播'
    },

    /** 自动迁移旧版天气卡片：原地替换为订阅概览 + 下载概览并清理残留配置 */
    _migrateLegacyWeather(state, defaultSizes) {
        if (!state || typeof state !== 'object') return false;
        const LEGACY_ID = 'widget-weather';
        const REPLACEMENTS = ['widget-subscriptions', 'widget-downloads'];
        let changed = false;

        if (!Array.isArray(state.order)) state.order = [...this.defaultOrder];
        if (!state.visible || typeof state.visible !== 'object') state.visible = {};
        if (!state.sizes || typeof state.sizes !== 'object') state.sizes = {};
        if (!state.manualHeights || typeof state.manualHeights !== 'object') state.manualHeights = {};

        const hadInOrder = state.order.includes(LEGACY_ID);
        if (hadInOrder) {
            const nextOrder = [];
            const seen = new Set();
            state.order.forEach(id => {
                if (id === LEGACY_ID) {
                    REPLACEMENTS.forEach(repId => {
                        if (!seen.has(repId)) {
                            seen.add(repId);
                            nextOrder.push(repId);
                        }
                    });
                } else if (!seen.has(id)) {
                    seen.add(id);
                    nextOrder.push(id);
                }
            });
            state.order = nextOrder;
            changed = true;
        }

        if (Object.prototype.hasOwnProperty.call(state.sizes, LEGACY_ID)) {
            delete state.sizes[LEGACY_ID];
            changed = true;
        }
        if (Object.prototype.hasOwnProperty.call(state.visible, LEGACY_ID)) {
            delete state.visible[LEGACY_ID];
            changed = true;
        }
        if (Object.prototype.hasOwnProperty.call(state.manualHeights, LEGACY_ID)) {
            delete state.manualHeights[LEGACY_ID];
            changed = true;
        }

        REPLACEMENTS.forEach(repId => {
            if (!state.order.includes(repId)) {
                state.order.push(repId);
                changed = true;
            }
            if (state.sizes[repId] === undefined) {
                state.sizes[repId] = (defaultSizes && defaultSizes[repId]) || '2x3';
            }
            if (state.visible[repId] === undefined) {
                state.visible[repId] = true;
            }
        });

        return changed;
    },

    /** 清理已下线卡片的历史布局配置（只保留当前有效卡片） */
    _pruneRemovedWidgets(state) {
        if (!state || typeof state !== 'object') return false;
        const validIds = new Set(this.defaultOrder);
        let changed = false;

        if (Array.isArray(state.order)) {
            const nextOrder = state.order.filter(id => validIds.has(id));
            if (nextOrder.length !== state.order.length) {
                state.order = nextOrder;
                changed = true;
            }
        }
        ['sizes', 'visible', 'manualHeights'].forEach(field => {
            const map = state[field];
            if (!map || typeof map !== 'object') return;
            Object.keys(map).forEach(id => {
                if (!validIds.has(id)) {
                    delete map[id];
                    changed = true;
                }
            });
        });

        return changed;
    },

    /** 从服务端 / localStorage 加载状态 */
    async load() {
        const device = _getDevice();
        const storageKey = `${EP_STORAGE_KEY}_${device}`;

        let saved = null;
        const raw = localStorage.getItem(storageKey);
        if (raw) try { saved = JSON.parse(raw); } catch (_) {}

        const defaultSizes = {};
        document.querySelectorAll('.widget-item[data-id]').forEach(el => {
            defaultSizes[el.dataset.id] = el.dataset.defaultSize || '1x1';
        });

        if (!saved) {
            saved = { order: [...this.defaultOrder], visible: {}, sizes: { ...defaultSizes }, manualHeights: {} };
            this.defaultOrder.forEach(id => saved.visible[id] = true);
        }
        if (!saved.sizes) saved.sizes = { ...defaultSizes };
        if (!saved.visible || typeof saved.visible !== 'object') saved.visible = {};
        if (!saved.manualHeights || typeof saved.manualHeights !== 'object') saved.manualHeights = {};

        let needsPersist = this._migrateLegacyWeather(saved, defaultSizes);
        if (this._pruneRemovedWidgets(saved)) needsPersist = true;

        const oldToNew = { '1x1': null, '2x1': null, '3x1': null, '4x1': null, '1x2': null, '2x2': null, '3x2': null, '4x2': null };
        this.defaultOrder.forEach(id => {
            if (saved.sizes[id] === undefined) saved.sizes[id] = defaultSizes[id] || '1x3';
            if (typeof saved.sizes[id] === 'number') saved.sizes[id] = saved.sizes[id] + 'x3';
            const s = String(saved.sizes[id]);
            if (s in oldToNew) {
                const [ow, oh] = s.split('x').map(Number);
                saved.sizes[id] = `${ow}x${oh <= 2 ? oh * 3 : oh}`;
            }
            if (!saved.order.includes(id)) { saved.order.push(id); saved.visible[id] = true; }
            if (saved.visible[id] === undefined) saved.visible[id] = true;
        });

        this._state = saved;

        try {
            const res = await fetch(`/api/dashboard/layout?device=${device}`);
            const json = await res.json();
            if (json.status === 'success' && json.data) {
                this._state = { ...saved, ...json.data };
                if (!this._state.sizes || typeof this._state.sizes !== 'object') this._state.sizes = { ...defaultSizes };
                if (!this._state.visible || typeof this._state.visible !== 'object') this._state.visible = {};
                if (!this._state.manualHeights || typeof this._state.manualHeights !== 'object') this._state.manualHeights = {};
                this._serverLoaded = true;
                if (this._migrateLegacyWeather(this._state, defaultSizes)) {
                    needsPersist = true;
                }
                if (this._pruneRemovedWidgets(this._state)) {
                    needsPersist = true;
                }
                this.defaultOrder.forEach(id => {
                    if (this._state.sizes[id] === undefined) this._state.sizes[id] = defaultSizes[id] || '1x3';
                    if (!this._state.order.includes(id)) { this._state.order.push(id); this._state.visible[id] = true; }
                    if (this._state.visible[id] === undefined) this._state.visible[id] = true;
                });
                localStorage.setItem(storageKey, JSON.stringify(this._state));
            }
        } catch (e) {}

        if (this._migrateStatCardHeights()) needsPersist = true;
        if (needsPersist) this._persist();

        return this._state;
    },

    /** 一次性迁移：未被手动调整过的 2x3 统计卡片收敛为 2x2 */
    _migrateStatCardHeights() {
        const compactIds = ['widget-storage', 'widget-stats'];
        let changed = false;
        compactIds.forEach(id => {
            const manual = this._state.manualHeights && this._state.manualHeights[id] === true;
            if (!manual && this._state.sizes && this._state.sizes[id] === '2x3') {
                this._state.sizes[id] = '2x2';
                changed = true;
            }
        });
        return changed;
    },

    /** 获取当前状态（只读快照） */
    get() {
        return this._state;
    },

    /** 更新状态字段并自动持久化（防抖 300ms） */
    update(patch) {
        Object.assign(this._state, patch);
        clearTimeout(this._saveTimer);
        this._saveTimer = setTimeout(() => this._persist(), 300);
    },

    /** 更新单个 widget 的可见性 */
    setVisible(id, visible) {
        this._state.visible[id] = visible;
        this._persist();
    },

    /** 更新单个 widget 的尺寸 */
    setSize(id, size, options = {}) {
        this._state.sizes[id] = size;
        if (options.manualHeight === true) this._state.manualHeights[id] = true;
        this._persist();
    },

    /** 更新排序 */
    setOrder(order) {
        this._state.order = order;
        this._persist();
    },

    /** 重置为默认 */
    reset() {
        const device = _getDevice();
        localStorage.removeItem(`${EP_STORAGE_KEY}_${device}`);
        fetch(`/api/dashboard/layout?device=${device}`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({})
        }).catch(() => {});
        this._state = null;
    },

    /** 内部：写 localStorage + 同步服务端 */
    _persist() {
        const device = _getDevice();
        const storageKey = `${EP_STORAGE_KEY}_${device}`;
        localStorage.setItem(storageKey, JSON.stringify(this._state));
        fetch(`/api/dashboard/layout?device=${device}`, {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(this._state)
        }).then(() => {}).catch(() => {});
    }
};

window.DashboardState = DashboardState;
