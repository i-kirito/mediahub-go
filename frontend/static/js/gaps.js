/* Extracted from templates/gaps.html; keep global scope for backward compatibility. */
const globalColorThief = new ColorThief();
window.applyThemeColor = function(imgElement, cardId) {
    if (imgElement.complete && imgElement.getAttribute('data-color-done') !== 'true') {
        try {
            const color = globalColorThief.getColor(imgElement);
            const card = document.getElementById(cardId);
            const tintId = cardId.replace('card-', 'tint-');
            const tint = document.getElementById(tintId);

            if (card && tint) {
                const isDark = document.documentElement.classList.contains('dark');
                tint.style.background = `linear-gradient(135deg, rgb(${color[0]}, ${color[1]}, ${color[2]}) 0%, transparent 80%)`;

                const borderTint = isDark ? `rgba(${color[0]}, ${color[1]}, ${color[2]}, 0.3)` : `rgba(${color[0]}, ${color[1]}, ${color[2]}, 0.4)`;
                const shadowTint = `0 16px 40px -10px rgba(${color[0]}, ${color[1]}, ${color[2]}, 0.5)`;

                // 存储颜色数据，避免重复绑定事件
                card._gapBorderTint = borderTint;
                card._gapShadowTint = shadowTint;

                if (!card._gapListenersBound) {
                    card._gapListenersBound = true;
                    card.addEventListener('mouseenter', () => {
                        card.style.boxShadow = card._gapShadowTint || '';
                        card.style.borderColor = card._gapBorderTint || '';
                    });
                    card.addEventListener('mouseleave', () => {
                        card.style.boxShadow = '';
                        card.style.borderColor = '';
                    });
                }
            }
            imgElement.setAttribute('data-color-done', 'true');
        } catch(e) {}
    }
};

document.addEventListener('alpine:init', () => {
    Alpine.data('gapManager', () => {
        return {
        isScanning: false, hasScanned: false,
        scanProgress: 0, scanTotal: 0, scanItem: '等待启航...',
        pollInterval: null,
        silentPollInterval: null,
        _searchDebounceTimer: null,

        // 🔔 Toast 通知系统
        toasts: [],
        toastId: 0,

        // 🔔 Confirm 确认框系统
        confirmData: { open: false, type: 'warning', title: '', message: '', onConfirm: null, confirmText: '确定', cancelText: '取消' },
        _lastResultsJson: '',

        gapData: [],
        searchQuery: '',
        debouncedSearchQuery: '',
        displayLimit: 24,
        selectedSeries: [], // 🔥 批量选中的剧集 ID
        rescanningSeries: {},
        
        ignoreModal: { open: false, items: [], searchQuery: '' },
        ignoreFilter: 'all',      
        ignoreDisplayLimit: 50, // 🔥 回收站分页限制防卡顿
        ignoreSelectedItems: [], // 🔥 选中的忽略项
        ignoreSearchQuery: '', // 🔥 回收站搜索关键词
        
        configModal: { open: false, libraries: [], excludedLibraries: [], cache_interval_hours: '6' },
        episodeGroupModal: {
            open: false, loading: false, saving: false, series: null,
            source: 'standard', selectedId: '', groups: [], preview: null
        },
        resolver: { open: false, isLoading: false, isSubmitting: false, tmdbId: null, seriesId: '', seriesName: '', season: 0, episodes: [], targetDesc: '', targetType: 'single', genes: [], results: [], selectedItems: [], sourceEpObj: null, sourceEpsArray: [] },

        // 影巢相关
        showSourceModal: false,
        hdhiveSearching: false,
        hdhiveResult: null,

        // 文件夹选择
        folderModalOpen: false,
        pendingFolderSelect: null,

        init() {
            // 🔥 localStorage 缓存：秒出数据
            this._loadFromCache();
            this.checkStatus();
            this.startSilentPolling();
            this.triggerVerify();

            // 🔥 搜索防抖：300ms
            this.$watch('searchQuery', () => {
                clearTimeout(this._searchDebounceTimer);
                this._searchDebounceTimer = setTimeout(() => {
                    this.debouncedSearchQuery = this.searchQuery;
                }, 300);
            });

            document.addEventListener('visibilitychange', () => {
                if (!document.hidden && !this.isScanning) {
                    this.triggerVerify();
                    this.checkStatusSilent();
                }
            });
        },

        _GAPS_CACHE_KEY: 'ep_gaps_cache',

        _loadFromCache() {
            try {
                const cached = localStorage.getItem(this._GAPS_CACHE_KEY);
                if (cached) {
                    const { data, ts } = JSON.parse(cached);
                    if (data && data.length > 0 && Date.now() - ts < 86400000) {
                        this._lastResultsJson = JSON.stringify(data);
                        this.mountData(data, true);
                    }
                }
            } catch(e) {}
        },

        _saveToCache(data) {
            try {
                localStorage.setItem(this._GAPS_CACHE_KEY, JSON.stringify({ data, ts: Date.now() }));
            } catch(e) {}
        },

        get filteredGaps() {
            if (!this.debouncedSearchQuery) return this.gapData;
            const q = this.debouncedSearchQuery.toLowerCase();
            return this.gapData.filter(s => s.series_name.toLowerCase().includes(q));
        },

        get displayedGaps() { 
            return this.filteredGaps.slice(0, this.displayLimit); 
        },
        
        loadMore() { this.displayLimit += 24; },

        // 🔔 Toast 通知方法
        showToast(type, title, message = '', duration = 4000) {
            const id = ++this.toastId;
            this.toasts.push({ id, type, title, message });
            setTimeout(() => this.removeToast(id), duration);
            return id;
        },
        removeToast(id) {
            const idx = this.toasts.findIndex(t => t.id === id);
            if (idx > -1) this.toasts.splice(idx, 1);
        },

        // 🔔 Confirm 确认框方法
        showConfirm(options) {
            return new Promise((resolve) => {
                this.confirmData = {
                    open: true,
                    type: options.type || 'warning',
                    title: options.title || '确认操作',
                    message: options.message || '',
                    confirmText: options.confirmText || '确定',
                    cancelText: options.cancelText || '取消',
                    confirmBtnType: options.confirmBtnType || 'primary',
                    onConfirm: () => {
                        this.confirmData.open = false;
                        resolve(true);
                    },
                    onCancel: () => {
                        this.confirmData.open = false;
                        resolve(false);
                    }
                };
            });
        },

        // 🔥 全选/取消全选本页剧集
        toggleSelectAll() {
            if (this.selectedSeries.length === this.displayedGaps.length && this.displayedGaps.length > 0) {
                this.selectedSeries = [];
            } else {
                this.selectedSeries = this.displayedGaps.map(s => s.series_id);
            }
        },

        // 🔥 批量忽略引擎（单次请求）
        async batchIgnoreSeries() {
            if (this.selectedSeries.length === 0) return;
            const confirmed = await this.showConfirm({
                type: 'danger',
                title: '批量忽略剧集',
                message: `确定要批量永久忽略选中的 ${this.selectedSeries.length} 部剧集吗？\n(后续可在回收站恢复)`,
                confirmText: '确定忽略',
                confirmBtnType: 'danger'
            });
            if (!confirmed) return;

            const items = this.selectedSeries.map(sId => {
                const series = this.gapData.find(s => s.series_id === sId);
                return series ? { series_id: series.series_id, series_name: series.series_name } : null;
            }).filter(Boolean);

            try {
                const res = await fetch('/api/gaps/ignore/batch_series', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({ items })
                });
                const data = await res.json();
                if (data.status === 'success') {
                    this.gapData = this.gapData.filter(s => !this.selectedSeries.includes(s.series_id));
                    this._lastResultsJson = JSON.stringify(this.gapData);
                    this._saveToCache(this.gapData);
                    this.selectedSeries = [];
                    this.showToast('success', '批量忽略成功', `已忽略 ${items.length} 部剧集`);
                } else {
                    this.showToast('error', '批量忽略失败', data.message || '');
                }
            } catch (e) {
                this.showToast('error', '批量忽略失败');
            }
        },

        // 🔥 过滤与分页后的忽略列表（防卡顿 + 搜索）
        get filteredIgnoreItems() {
            let items = this.ignoreModal.items;

            // 按分类过滤
            if (this.ignoreFilter === 'perfect') {
                items = items.filter(i => i.type === 'perfect');
            } else if (this.ignoreFilter === 'ignored') {
                items = items.filter(i => i.type === 'record');
            }

            // 按搜索关键词过滤
            if (this.ignoreSearchQuery) {
                const q = this.ignoreSearchQuery.toLowerCase();
                items = items.filter(i => i.series_name.toLowerCase().includes(q));
            }

            return items;
        },

        get paginatedIgnoreItems() {
            return this.filteredIgnoreItems.slice(0, this.ignoreDisplayLimit);
        },

        // 🔥 全选/取消全选
        get ignoreSelectedAll() {
            return this.paginatedIgnoreItems.length > 0 && this.paginatedIgnoreItems.every(i => this.ignoreSelectedItems.includes(i.id + '_' + i.target));
        },

        toggleIgnoreSelectAll() {
            const currentPageIds = this.paginatedIgnoreItems.map(i => i.id + '_' + i.target);
            if (this.ignoreSelectedAll) {
                // 取消当前页全选
                this.ignoreSelectedItems = this.ignoreSelectedItems.filter(id => !currentPageIds.includes(id));
            } else {
                // 选中当前页所有
                currentPageIds.forEach(id => {
                    if (!this.ignoreSelectedItems.includes(id)) {
                        this.ignoreSelectedItems.push(id);
                    }
                });
            }
        },

        toggleIgnoreItem(item) {
            const key = item.id + '_' + item.target;
            const idx = this.ignoreSelectedItems.indexOf(key);
            if (idx > -1) {
                this.ignoreSelectedItems.splice(idx, 1);
            } else {
                this.ignoreSelectedItems.push(key);
            }
        },

        // 🔥 批量恢复（单次请求）
        async batchUnignore() {
            if (this.ignoreSelectedItems.length === 0) return;
            const confirmed = await this.showConfirm({
                type: 'warning',
                title: '恢复选中项',
                message: `确定要恢复选中的 ${this.ignoreSelectedItems.length} 项吗？`,
                confirmText: '确定恢复'
            });
            if (!confirmed) return;

            const items = this.ignoreSelectedItems.map(key => {
                const [id, target] = key.split('_');
                const item = this.ignoreModal.items.find(i => i.id == id && i.target === target);
                return item ? { id: item.id, type: item.type } : null;
            }).filter(Boolean);

            try {
                const res = await fetch('/api/gaps/unignore/batch', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({ items })
                });
                if ((await res.json()).status === 'success') {
                    this.showToast('success', '恢复成功', `已恢复 ${items.length} 项`);
                }
            } catch(e) { this.showToast('error', '批量恢复失败'); }

            this.ignoreSelectedItems = [];
            try {
                const res = await fetch(`/api/gaps/ignores?_t=${new Date().getTime()}`);
                const data = await res.json();
                if (data.status === 'success') { this.ignoreModal.items = data.data; }
            } catch(e) { this.showToast('error', '刷新列表失败'); }
        },

        // 🔥 批量删除（彻底删除，单次请求）
        async batchDeleteIgnore() {
            if (this.ignoreSelectedItems.length === 0) return;
            const confirmed = await this.showConfirm({
                type: 'danger',
                title: '彻底删除',
                message: `确定要彻底删除选中的 ${this.ignoreSelectedItems.length} 项吗？\n此操作不可恢复！`,
                confirmText: '确定删除',
                confirmBtnType: 'danger'
            });
            if (!confirmed) return;

            const items = this.ignoreSelectedItems.map(key => {
                const [id, target] = key.split('_');
                return { id: parseInt(id), target };
            });

            try {
                const res = await fetch('/api/gaps/ignore/batch_delete', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({ items })
                });
                if ((await res.json()).status === 'success') {
                    this.showToast('success', '删除成功', `已删除 ${items.length} 项`);
                }
            } catch(e) { this.showToast('error', '批量删除失败'); }

            this.ignoreSelectedItems = [];
            try {
                const res = await fetch(`/api/gaps/ignores?_t=${new Date().getTime()}`);
                const data = await res.json();
                if (data.status === 'success') { this.ignoreModal.items = data.data; }
            } catch(e) { this.showToast('error', '刷新列表失败'); }
        },

        // 🔥 单个删除
        async deleteIgnoreItem(item) {
            const confirmed = await this.showConfirm({
                type: 'danger',
                title: '彻底删除',
                message: `确定要彻底删除《${item.series_name}》的这条记录吗？\n此操作不可恢复！`,
                confirmText: '确定删除',
                confirmBtnType: 'danger'
            });
            if (!confirmed) return;
            try {
                await fetch('/api/gaps/ignore/delete', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({ id: item.id, target: item.target }) });
                this.ignoreModal.items = this.ignoreModal.items.filter(i => !(i.id === item.id && i.target === item.target));
                this.ignoreSelectedItems = this.ignoreSelectedItems.filter(k => !k.startsWith(item.id + '_'));
            } catch(e) { this.showToast('error', '删除失败'); }
        },

        setIgnoreFilter(filter) {
            this.ignoreFilter = filter;
            this.ignoreDisplayLimit = 50;
            this.ignoreSelectedItems = []; // 切换分类时清空选择
        },

        loadMoreIgnoreItems() {
            this.ignoreDisplayLimit += 50;
        },
        
        async triggerVerify() {
            try { await fetch('/api/gaps/scan/verify', { method: 'POST' }); } catch(e) {}
        },

        startSilentPolling() {
            if (this.silentPollInterval) this.silentPollInterval();
            this.silentPollInterval = window.AppRuntime.every('gaps.silent-status', () => {
                if (this.isScanning) return false;
                return this.checkStatusSilent();
            }, 15000, { silent: true, maxBackoff: 4 });
        },

        async checkStatusSilent() {
            try {
                const res = await fetch(`/api/gaps/scan/progress?_t=${new Date().getTime()}`, { cache: 'no-store' });
                const data = await res.json();
                if (data.status === 'success' && !data.data.is_scanning) {
                    const newJson = JSON.stringify(data.data.results);
                    if (this._lastResultsJson !== newJson) {
                        this._lastResultsJson = newJson;
                        this.mountData(data.data.results);
                    }
                }
            } catch(e) {}
        },

        async openConfigModal() {
            try {
                // 并行获取配置和媒体库列表
                const [configRes, libsRes] = await Promise.all([
                    fetch(`/api/gaps/config?_t=${new Date().getTime()}`),
                    fetch(`/api/gaps/libraries?_t=${new Date().getTime()}`)
                ]);

                const configData = await configRes.json();
                if (configData.status === 'success') {
                    this.configModal.excludedLibraries = configData.data.excluded_libraries || [];
                    // 🔥 新增：缓存间隔配置
                    this.configModal.cache_interval_hours = configData.data.cache_interval_hours || '6';
                }

                const libsData = await libsRes.json();
                if (libsData.status === 'success') {
                    this.configModal.libraries = libsData.data || [];
                }
            } catch(e) { this.showToast('error', '加载配置失败'); }
            this.configModal.open = true;
        },
        closeConfigModal() { this.configModal.open = false; },

        async openEpisodeGroupModal(series) {
            this.episodeGroupModal = {
                open: true, loading: true, saving: false, series,
                source: series.episode_source === 'episode_group' ? 'episode_group' : 'standard',
                selectedId: series.episode_group_id || '', groups: [], preview: null
            };
            try {
                const url = `/api/gaps/series/${encodeURIComponent(series.series_id)}/episode-groups?tmdb_id=${encodeURIComponent(series.tmdb_id)}&_t=${Date.now()}`;
                const response = await fetch(url, { cache: 'no-store' });
                const result = await response.json();
                if (result.status !== 'success') throw new Error(result.message || '加载失败');
                this.episodeGroupModal.groups = result.data.groups || [];
                const current = result.data.current || {};
                this.episodeGroupModal.source = current.episode_source === 'episode_group' ? 'episode_group' : 'standard';
                this.episodeGroupModal.selectedId = current.episode_group_id || '';
                if (this.episodeGroupModal.source === 'episode_group' && this.episodeGroupModal.selectedId) {
                    await this.loadEpisodeGroupPreview(this.episodeGroupModal.selectedId);
                }
            } catch (error) {
                this.showToast('error', '剧集组加载失败', error.message || '请检查 TMDB 配置');
            } finally {
                this.episodeGroupModal.loading = false;
            }
        },

        closeEpisodeGroupModal() {
            if (!this.episodeGroupModal.saving) this.episodeGroupModal.open = false;
        },

        chooseEpisodeSource(source) {
            this.episodeGroupModal.source = source;
            if (source === 'standard') this.episodeGroupModal.preview = null;
        },

        async chooseEpisodeGroup(groupId) {
            this.episodeGroupModal.source = 'episode_group';
            this.episodeGroupModal.selectedId = groupId;
            await this.loadEpisodeGroupPreview(groupId);
        },

        async loadEpisodeGroupPreview(groupId) {
            this.episodeGroupModal.preview = null;
            try {
                const response = await fetch(`/api/gaps/episode-groups/${encodeURIComponent(groupId)}/preview?_t=${Date.now()}`, { cache: 'no-store' });
                const result = await response.json();
                if (result.status !== 'success') throw new Error(result.message || '预览失败');
                this.episodeGroupModal.preview = result.data;
            } catch (error) {
                this.showToast('error', '预览加载失败', error.message || '请稍后重试');
            }
        },

        async saveEpisodeGroup() {
            const modal = this.episodeGroupModal;
            if (!modal.series || modal.saving) return;
            if (modal.source === 'episode_group' && !modal.selectedId) {
                this.showToast('warning', '请选择剧集组');
                return;
            }
            modal.saving = true;
            try {
                const response = await fetch(`/api/gaps/series/${encodeURIComponent(modal.series.series_id)}/episode-group`, {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({
                        tmdb_id: modal.series.tmdb_id,
                        series_name: modal.series.series_name,
                        episode_source: modal.source,
                        episode_group_id: modal.source === 'episode_group' ? modal.selectedId : ''
                    })
                });
                const result = await response.json();
                if (result.status !== 'success') throw new Error(result.message || '保存失败');
                const selected = modal.groups.find(item => item.id === modal.selectedId);
                modal.series.episode_source = modal.source;
                modal.series.episode_group_id = modal.source === 'episode_group' ? modal.selectedId : '';
                modal.series.episode_group_name = modal.source === 'episode_group' && selected ? selected.name : '';
                modal.series.episode_group_type = modal.source === 'episode_group' && selected ? selected.type : 0;
                modal.open = false;
                this.showToast('success', '集序配置已保存', '重新扫描后将按新集序检查缺集');
            } catch (error) {
                this.showToast('error', '保存失败', error.message || '请稍后重试');
            } finally {
                modal.saving = false;
            }
        },

        async saveConfig() {
            try {
                const res = await fetch('/api/gaps/config', {
                    method: 'POST', headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({
                        excluded_libraries: JSON.stringify(this.configModal.excludedLibraries),
                        cache_interval_hours: this.configModal.cache_interval_hours  // 🔥 新增：缓存间隔
                    })
                });
                if ((await res.json()).status === 'success') { this.closeConfigModal(); this.showToast('success', '保存成功', '配置已更新'); }
            } catch(e) { this.showToast('error', '保存失败'); }
        },

        async checkStatus() {
            try {
                const res = await fetch(`/api/gaps/scan/progress?_t=${new Date().getTime()}`, { cache: 'no-store' });
                const data = await res.json();
                if (data.status === 'success') {
                    if (data.data.is_scanning) { this.startPolling(); }
                    else if (data.data.results && data.data.results.length > 0) {
                        const newJson = JSON.stringify(data.data.results);
                        // 数据未变化时跳过重新渲染，避免图片重复加载
                        if (newJson === this._lastResultsJson) return;
                        this._lastResultsJson = newJson;
                        this.mountData(data.data.results);
                    }
                }
            } catch(e) { /* 静默轮询失败，不打扰用户 */ }
        },

        async startScan() {
            this.displayLimit = 24; 
            this.selectedSeries = [];
            try {
                const res = await fetch('/api/gaps/scan/start', { method: 'POST' });
                const data = await res.json();
                if (data.status === 'success') { this.startPolling(); } else { this.showToast('error', '启动失败', data.message); }
            } catch(e) { this.showToast('error', '网络请求异常', '无法连接到服务器'); }
        },

        async rescanSeries(series) {
            const seriesId = String(series.series_id || '');
            if (!seriesId || this.rescanningSeries[seriesId]) return;
            this.rescanningSeries = { ...this.rescanningSeries, [seriesId]: true };
            try {
                const response = await fetch(`/api/gaps/scan/series/${encodeURIComponent(seriesId)}`, {
                    method: 'POST', cache: 'no-store'
                });
                const result = await response.json();
                if (result.status !== 'success') throw new Error(result.message || '扫描失败');

                const progressResponse = await fetch(`/api/gaps/scan/progress?_t=${Date.now()}`, { cache: 'no-store' });
                const progress = await progressResponse.json();
                if (progress.status === 'success') {
                    const rows = progress.data.results || [];
                    this._lastResultsJson = JSON.stringify(rows);
                    this.mountData(rows);
                }
                const count = Number(result.data?.gap_count || 0);
                this.showToast('success', '单剧扫描完成', count > 0 ? `发现 ${count} 集缺失` : '这部剧当前没有缺集');
            } catch (error) {
                this.showToast('error', '单剧扫描失败', error.message || '请稍后重试');
            } finally {
                const next = { ...this.rescanningSeries };
                delete next[seriesId];
                this.rescanningSeries = next;
            }
        },

        startPolling() {
            this.isScanning = true;
            if (this.pollInterval) this.pollInterval();
            this.pollInterval = window.AppRuntime.every('gaps.active-scan', async () => {
                try {
                    const res = await fetch(`/api/gaps/scan/progress?_t=${new Date().getTime()}`, { cache: 'no-store' });
                    const data = await res.json();
                    if (data.status === 'success') {
                        const state = data.data;
                        this.isScanning = state.is_scanning; this.scanProgress = state.progress;
                        this.scanTotal = state.total; this.scanItem = state.current_item;

                        if (!this.isScanning) {
                            if (this.pollInterval) this.pollInterval();
                            this.pollInterval = null;
                            if (state.error) this.showToast('error', '扫描出错', state.error);
                            else {
                                this._lastResultsJson = JSON.stringify(state.results);
                                this.mountData(state.results);
                            }
                        }
                    }
                } catch(e) {}
            }, 1000, { silent: true, backoff: false });
        },

        mountData(rawResults, silent = false) {
            this.gapData = rawResults.map(series => {
                const grouped = {};
                series.gaps.forEach(ep => { if (!grouped[ep.season]) grouped[ep.season] = []; grouped[ep.season].push(ep); });
                const groupedArr = [];
                for(let s in grouped) {
                    grouped[s].sort((a,b) => a.episode - b.episode);
                    groupedArr.push({ season_num: s, episodes: grouped[s] });
                }
                series.grouped_gaps = groupedArr.sort((a,b) => parseInt(a.season_num) - parseInt(b.season_num));
                return series;
            });
            this.hasScanned = true;

            const currentIds = this.gapData.map(s => s.series_id);
            this.selectedSeries = this.selectedSeries.filter(id => currentIds.includes(id));

            // 🔥 保存到 localStorage 缓存
            if (!silent) {
                this._saveToCache(rawResults);
            }
        },

        async openIgnoreModal() {
            this.ignoreModal.open = true;
            this.ignoreFilter = 'all';
            this.ignoreDisplayLimit = 50;
            this.ignoreSearchQuery = '';
            this.ignoreSelectedItems = [];
            try {
                const res = await fetch(`/api/gaps/ignores?_t=${new Date().getTime()}`);
                const data = await res.json();
                if (data.status === 'success') { this.ignoreModal.items = data.data; }
            } catch(e) { this.showToast('error', '加载忽略列表失败'); }
        },

        closeIgnoreModal() { this.ignoreModal.open = false; },

        async unignoreItem(item) {
            try {
                const res = await fetch('/api/gaps/unignore', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({ id: item.id, type: item.type }) });
                if ((await res.json()).status === 'success') {
                    this.ignoreModal.items = this.ignoreModal.items.filter(i => i.id !== item.id);
                }
            } catch(e) { this.showToast('error', '恢复失败'); }
        },

        async ignoreSeries(series) {
            const confirmed = await this.showConfirm({
                type: 'danger',
                title: '忽略剧集',
                message: `确定要永久忽略《${series.series_name}》的全部缺集提醒吗？\n(后续可在回收站恢复)`,
                confirmText: '确定忽略',
                confirmBtnType: 'danger'
            });
            if (!confirmed) return;
            try {
                const res = await fetch('/api/gaps/ignore/series', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({ series_id: series.series_id, series_name: series.series_name }) });
                if ((await res.json()).status === 'success') { 
                    this.gapData = this.gapData.filter(s => s.series_id !== series.series_id); 
                    this._lastResultsJson = JSON.stringify(this.gapData);
                    this.selectedSeries = this.selectedSeries.filter(id => id !== series.series_id);
                }
            } catch(e) { this.showToast('error', '忽略失败'); }
        },

        // 保存待搜索的信息，用于来源选择后使用
        pendingSearch: { series: null, season: 0, episodes: [], type: 'single', ep: null, epsArray: [] },

        // 点击集数或一键补齐时，先弹出来源选择
        async openResolver(series, ep) {
            this.pendingSearch = { series, season: ep.season, episodes: [ep.episode], type: 'single', ep, epsArray: [] };
            this.showSourceModal = true;
        },

        async openResolverMulti(series, season_num, epsArray) {
            const missingEps = epsArray.filter(e => e.status === 0 || e.status === 2).map(e => e.episode);
            if(missingEps.length === 0) return;
            this.pendingSearch = { series, season: season_num, episodes: missingEps, type: 'multi', ep: null, epsArray };
            this.showSourceModal = true;
        },

        // 选择MP后执行原有逻辑
        async doMPSearch() {
            this.showSourceModal = false;
            const p = this.pendingSearch;
            if (!p.series) return;

            this.resolver.open = true; this.resolver.isLoading = true; this.resolver.targetType = p.type;
            this.resolver.tmdbId = p.series.tmdb_id;
            this.resolver.seriesId = p.series.series_id; this.resolver.seriesName = p.series.series_name; this.resolver.season = p.season;
            this.resolver.episodes = p.episodes;
            this.resolver.targetDesc = p.type === 'single'
                ? `${p.series.series_name} S${String(p.season).padStart(2,'0')}E${String(p.episodes[0]).padStart(2,'0')}`
                : `${p.series.series_name} S${String(p.season).padStart(2,'0')} 批量提取 [${p.episodes.join(', ')}]`;
            this.resolver.genes = []; this.resolver.results = []; this.resolver.selectedItems = [];
            if (p.type === 'single') this.resolver.sourceEpObj = p.ep;
            else this.resolver.sourceEpsArray = p.epsArray;

            try {
                const res = await fetch('/api/gaps/search_mp', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({ series_id: p.series.series_id, series_name: p.series.series_name, season: p.season, episodes: p.episodes }) });
                const data = await res.json();
                if (data.status === 'success') {
                    this.resolver.genes = data.data.genes; this.resolver.results = data.data.results;
                    // 🔥 只有集数匹配比例 > 0 才自动勾选第一个
                    if(this.resolver.results.length > 0 && this.resolver.results[0].ui_episode_match_ratio > 0) this.resolver.selectedItems = [0];
                } else { this.showToast('error', '搜索失败', data.message); }
            } catch(e) { this.showToast('error', '网络请求异常'); }
            this.resolver.isLoading = false;
        },

        // 选择影巢后直接搜索并展示结果
        async doHDHiveSearch() {
            this.showSourceModal = false;
            const p = this.pendingSearch;
            if (!p.series) return;

            this.resolver.open = true;
            this.resolver.isLoading = true;
            this.resolver.results = [];
            this.resolver.selectedItems = [];
            this.resolver.targetDesc = `${p.series.series_name} S${String(p.season).padStart(2,'0')} - 影巢115资源`;

            try {
                const searchRes = await fetch('/api/gaps/search_hdhive', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({
                        series_name: p.series.series_name,
                        tmdb_id: p.series.tmdb_id,
                        season: p.season,
                        episodes: p.episodes,
                        type: 'tv'
                    })
                });
                const searchData = await searchRes.json();

                if (searchData.status !== 'success') {
                    this.showToast('error', '影巢搜索失败', searchData.message || '未知错误');
                    this.resolver.isLoading = false;
                    this.resolver.open = false;
                    return;
                }

                // 处理返回的115资源列表
                const resources = searchData.data;
                if (!resources || !Array.isArray(resources) || resources.length === 0) {
                    this.showToast('warning', '未找到资源', '未找到115网盘资源');
                    this.resolver.isLoading = false;
                    this.resolver.open = false;
                    return;
                }

                // 转换为resolver可用的格式（影巢资源专用）
                this.resolver.results = resources.map((r, index) => ({
                    index: index,
                    ui_title: r.title || '未知资源',
                    ui_size: r.share_size || '未知大小',  // 直接使用share_size字符串
                    ui_site: '影巢115',
                    ui_seeders: r.unlock_points || 0,
                    match_score: r.is_unlocked ? 100 : (r.unlock_points === 0 || r.unlock_points === null ? 90 : 80),
                    // 影巢专用描述字段
                    hdhive_info: {
                        resolution: r.video_resolution || [],
                        source: r.source || [],
                        subtitle_lang: r.subtitle_language || [],
                        subtitle_type: r.subtitle_type || [],
                        remark: r.remark || '',
                        is_official: r.is_official,
                        validate_status: r.validate_status,
                        unlocked_count: r.unlocked_users_count || 0,
                        // 新增：分享人信息
                        uploader: r.user ? (r.user.username || r.user.name || r.user.nickname || '') : '',
                        // 新增：解锁状态
                        is_unlocked: r.is_unlocked,
                        unlock_points: r.unlock_points
                    },
                    ui_labels: [
                        r.is_official ? '官方' : '',
                        r.validate_status === 'valid' ? '有效' : '',
                        r.is_unlocked ? '✅已解锁' : (r.unlock_points === 0 || r.unlock_points === null ? '🆓免费' : `🔴${r.unlock_points}积分`),
                        ...(r.video_resolution || []),
                        ...(r.source || [])
                    ].filter(Boolean),
                    slug: r.slug,
                    is_pack: false,
                    extracted_tags: ['115'],
                    // 标记为影巢资源，用于区分显示
                    is_hdhive: true,
                    // 保存原始数据用于提交
                    _raw: r
                }));

                // 默认选中第一个
                if (this.resolver.results.length > 0) {
                    this.resolver.selectedItems = [0];
                }

            } catch(e) {
                this.showToast('error', '操作失败', e.message);
            }
            this.resolver.isLoading = false;
        },

        // 切换搜索结果选中状态（支持多选）
        toggleResolverSelection(index) {
            const idx = this.resolver.selectedItems.indexOf(index);
            if (idx > -1) {
                this.resolver.selectedItems.splice(idx, 1);
            } else {
                this.resolver.selectedItems.push(index);
            }
        },

        closeResolver() { this.resolver.open = false; },

        async sendToMP() {
            if(this.resolver.selectedItems.length === 0) return;

            // 批量下载：逐个提交
            const selectedResults = this.resolver.selectedItems.map(i => this.resolver.results[i]);

            this.resolver.isSubmitting = true;
            let successCount = 0;
            let failCount = 0;

            for (const perfectTorrentObject of selectedResults) {
                try {
                    const res = await fetch('/api/gaps/download', {
                        method: 'POST',
                        headers: {'Content-Type': 'application/json'},
                        body: JSON.stringify({
                            series_id: this.resolver.seriesId,
                            series_name: this.resolver.seriesName,
                            tmdbid: this.resolver.tmdbId,
                            season: this.resolver.season,
                            episodes: this.resolver.episodes,
                            torrent_info: perfectTorrentObject
                        })
                    });
                    const data = await res.json();
                    if (data.status === 'success') {
                        successCount++;
                    } else {
                        failCount++;
                    }
                } catch(e) { failCount++; }
            }

            this.resolver.isSubmitting = false;

            // 显示结果提示
            if (selectedResults.length > 1) {
                // 批量提交
                this.showToast(successCount > 0 ? 'success' : 'error', '批量提交完成', `成功 ${successCount} 个${failCount > 0 ? `，失败 ${failCount} 个` : ''}`);
            } else {
                // 单个提交
                if (successCount > 0) {
                    this.showToast('success', '提交成功', '已提交到 MoviePilot，下载即将开始');
                } else if (failCount > 0) {
                    this.showToast('error', '提交失败', '请重试');
                }
            }

            this.closeResolver();
            await this.checkStatus();
        },

        // 显示来源选择弹窗或执行解锁
        showSourceSelect() {
            if(this.resolver.selectedItems.length === 0) return;
            // 如果是影巢搜索，直接解锁
            if(this.resolver.targetDesc && this.resolver.targetDesc.includes('影巢')) {
                this.sendToHDHive();
            } else if (this.resolver.results && this.resolver.results.length > 0) {
                // MP搜索结果已加载，直接提交下载
                this.sendToMP();
            } else {
                // 初始状态，弹出来源选择框
                this.showSourceModal = true;
            }
        },

        // 影巢搜索并转存
        async sendToHDHive() {
            if(this.resolver.selectedItems.length === 0) return;

            const selectedResults = this.resolver.selectedItems.map(i => this.resolver.results[i]);
            const selectedResource = selectedResults[0]; // 只处理第一个选中的

            if (!selectedResource || !selectedResource.slug) {
                this.showToast('error', '资源信息不完整');
                return;
            }

            // 先尝试解锁，检查是否需要选择文件夹
            this.resolver.isSubmitting = true;

            try {
                const unlockRes = await fetch('/api/gaps/download_hdhive', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({
                        slug: selectedResource.slug
                    })
                });
                const unlockData = await unlockRes.json();

                if (unlockData.status === 'need_folder') {
                    // 需要选择文件夹
                    this.resolver.isSubmitting = false;
                    this.showFolderSelect(unlockData.folders, selectedResource.slug);
                    return;
                }

                if (unlockData.status === 'queued' || unlockData.status === 'success') {
                    const jobId = unlockData.data?.job_id;
                    const queued = unlockData.status === 'queued';
                    this.showToast(
                        'success',
                        queued ? '已加入解锁队列' : '转存成功',
                        `${unlockData.message || (queued ? '系统将按速率限制自动解锁并转存' : '资源已转存到115')}${jobId ? ` · 任务 #${jobId}` : ''}`,
                        5000
                    );
                    this.closeResolver();
                } else {
                    this.showToast('error', '解锁失败', unlockData.message || '未知错误');
                }
            } catch(e) {
                this.showToast('error', '操作失败', e.message);
            }

            this.resolver.isSubmitting = false;
        },

        // 显示文件夹选择弹窗
        showFolderSelect(folders, slug) {
            this.pendingFolderSelect = { folders, slug };
            this.folderModalOpen = true;
        },

        // 选择文件夹并转存
        async selectFolderAndTransfer(folderCid) {
            if (!this.pendingFolderSelect) return;

            this.folderModalOpen = false;
            this.resolver.isSubmitting = true;

            const { slug } = this.pendingFolderSelect;

            try {
                const unlockRes = await fetch('/api/gaps/download_hdhive', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({
                        slug: slug,
                        folder_cid: folderCid
                    })
                });
                const unlockData = await unlockRes.json();

                if (unlockData.status === 'queued' || unlockData.status === 'success') {
                    const jobId = unlockData.data?.job_id;
                    const queued = unlockData.status === 'queued';
                    this.showToast(
                        'success',
                        queued ? '已加入解锁队列' : '转存成功',
                        `${unlockData.message || (queued ? '系统将自动解锁并转存' : '资源已转存到115')}${jobId ? ` · 任务 #${jobId}` : ''}`,
                        5000
                    );
                    this.closeResolver();
                } else {
                    this.showToast('error', '转存失败', unlockData.message || '未知错误');
                }
            } catch(e) {
                this.showToast('error', '操作失败', e.message);
            }

            this.resolver.isSubmitting = false;
            this.pendingFolderSelect = null;
        },

        async ignoreGap() {
            try {
                const res = await fetch('/api/gaps/ignore', { method: 'POST', headers: {'Content-Type': 'application/json'}, body: JSON.stringify({ series_id: this.resolver.seriesId, series_name: this.resolver.seriesName, season_number: this.resolver.season, episode_number: this.resolver.episodes[0] }) });
                const data = await res.json();
                if (data.status === 'success') {
                    this.closeResolver();
                    await this.checkStatus();
                } else {
                    this.showToast('error', '忽略失败', data.message || '');
                }
            } catch(e) { this.showToast('error', '忽略失败'); }
        },

        formatBytes(bytes) {
            if(!bytes || bytes === 0) return '0 B';
            const k = 1024, sizes = ['B', 'KB', 'MB', 'GB', 'TB'], i = Math.floor(Math.log(bytes) / Math.log(k));
            return parseFloat((bytes / Math.pow(k, i)).toFixed(2)) + ' ' + sizes[i];
        },

        parseSize(sizeStr) {
            if (!sizeStr) return 0;
            const match = sizeStr.match(/([\d.]+)\s*(B|KB|MB|GB|TB)/i);
            if (!match) return 0;
            const num = parseFloat(match[1]);
            const unit = match[2].toUpperCase();
            const units = ['B', 'KB', 'MB', 'GB', 'TB'];
            const index = units.indexOf(unit);
            if (index === -1) return 0;
            return num * Math.pow(1024, index);
        }
    };
    });
});
