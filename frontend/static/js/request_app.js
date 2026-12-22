/* ============================================================
   MediaHub 玩家社区 - 核心逻辑驱动 (高容错稳定版 + 全选修复)
   ============================================================ */
async function toBase64(url) { try { const res = await fetch(url); if (!res.ok) throw new Error(`HTTP ${res.status}`); const blob = await res.blob(); return new Promise((resolve) => { const reader = new FileReader(); reader.onloadend = () => resolve(reader.result); reader.readAsDataURL(blob); }); } catch (e) { return null; } }
async function applyPhysicalBlur(base64Url) { return new Promise((resolve) => { const img = new Image(); img.onload = () => { const canvas = document.createElement('canvas'); const ctx = canvas.getContext('2d'); canvas.width = 400; canvas.height = 800; ctx.filter = 'blur(40px) brightness(0.4)'; const scale = Math.max(canvas.width / img.width, canvas.height / img.height); ctx.drawImage(img, (canvas.width / 2) - (img.width / 2) * scale, (canvas.height / 2) - (img.height / 2) * scale, img.width * scale, img.height * scale); resolve(canvas.toDataURL('image/jpeg', 0.8)); }; img.onerror = () => resolve(base64Url); img.src = base64Url; }); }
window.tmdbCache = {};
window.fallbackPoster = async function(img, title) { if (img.getAttribute('data-fallback-done')) return; img.setAttribute('data-fallback-done', 'true'); img.src = '/static/img/logo-app-2.png'; img.classList.add('opacity-30', 'object-contain', 'p-4'); if (!title || title === 'undefined' || title === 'null') return; try { const seriesTitle = String(title).replace(/\s*[-–—]\s*S\d+E\d+\b.*$/i, '').trim(); const query = seriesTitle || title; const res = await fetch(`/api/requests/search?query=${encodeURIComponent(query)}`); const data = await res.json(); if (data.status === 'success' && data.data.length > 0) { const match = data.data.find(d => d.poster_path) || data.data[0]; if (match.poster_path) { img.src = match.poster_path; img.classList.remove('opacity-30', 'object-contain', 'p-4'); img.classList.add('object-cover'); } } } catch(e) {} };
window.fallbackReportPoster = async function(imgEl, title) { if(imgEl.getAttribute('data-fallback-done')) return; imgEl.setAttribute('data-fallback-done', 'true'); imgEl.src = '/static/img/logo-app-2.png'; imgEl.classList.add('poster-fallback'); try { const seriesTitle = String(title || '').replace(/\s*[-–—]\s*S\d+E\d+\b.*$/i, '').trim(); const res = await fetch(`/api/requests/search?query=${encodeURIComponent(seriesTitle || title)}`); const data = await res.json(); if (data.status === 'success' && data.data.length > 0) { const match = data.data.find(d => d.poster_path) || data.data[0]; if (match.poster_path) { const b64 = await toBase64(match.poster_path); if(b64) { imgEl.src = b64; imgEl.classList.remove('poster-fallback'); imgEl.style.objectFit = "cover"; } } } } catch(e) {} };

const REQUEST_IMAGE_FALLBACK = '/static/img/logo-app-2.png';

window.getSafeSmartImageUrl = function(itemOrId, type = 'Primary') {
    const rawId = itemOrId && typeof itemOrId === 'object'
        ? (itemOrId.PosterId || itemOrId.Id || itemOrId.ItemId)
        : itemOrId;
    const itemId = rawId === undefined || rawId === null ? '' : String(rawId).trim();
    if (!itemId || itemId === 'undefined' || itemId === 'null') return REQUEST_IMAGE_FALLBACK;
    const imageType = type === 'Backdrop' ? 'Backdrop' : 'Primary';
    let url = `/api/proxy/smart_image?item_id=${encodeURIComponent(itemId)}&type=${imageType}`;
    if (itemOrId && typeof itemOrId === 'object') {
        const rawName = itemOrId.ItemName || itemOrId.Name || itemOrId.SeriesName || '';
        const itemName = String(rawName).trim();
        if (itemName && itemName !== 'undefined' && itemName !== 'null') {
            url += `&name=${encodeURIComponent(itemName)}`;
        }
    }
    return url;
};

window.getSafeSmartImageStyle = function(itemOrId, type = 'Primary') {
    return `background-image: url('${window.getSafeSmartImageUrl(itemOrId, type)}')`;
};

window.getSafeUserImageUrl = function(userId) {
    const normalizedUserId = userId === undefined || userId === null ? '' : String(userId).trim();
    if (!normalizedUserId || normalizedUserId === 'undefined' || normalizedUserId === 'null') {
        return '/static/img/avatar-default.svg';
    }
    return `/api/proxy/user_image/${encodeURIComponent(normalizedUserId)}?avatar=v298`;
};

function installPreloginImageBindingGuards(AlpineRuntime) {
    if (!AlpineRuntime || typeof AlpineRuntime.interceptInit !== 'function') return;

    AlpineRuntime.interceptInit((element) => {
        const srcAttribute = element.hasAttribute(':src')
            ? ':src'
            : (element.hasAttribute('x-bind:src') ? 'x-bind:src' : '');
        const srcExpression = srcAttribute ? element.getAttribute(srcAttribute) : '';

        if (srcExpression && srcExpression.includes('/api/proxy/smart_image?item_id=${showcaseModal.data')) {
            const imageType = srcExpression.includes('&type=Backdrop') ? 'Backdrop' : 'Primary';
            element.setAttribute(srcAttribute, `getSafeSmartImageUrl(showcaseModal.data, '${imageType}')`);
        }

        const styleAttribute = element.hasAttribute(':style')
            ? ':style'
            : (element.hasAttribute('x-bind:style') ? 'x-bind:style' : '');
        const styleExpression = styleAttribute ? element.getAttribute(styleAttribute) : '';

        if (styleExpression && styleExpression.includes('/api/proxy/smart_image?item_id=${userStats?.top_fav')) {
            element.setAttribute(styleAttribute, "getSafeSmartImageStyle(userStats?.top_fav, 'Primary')");
        }

        if (srcExpression && srcExpression.includes('/api/proxy/smart_image?item_id=${userStats?.top_fav')) {
            element.setAttribute(srcAttribute, "getSafeSmartImageUrl(userStats?.top_fav, 'Primary')");
        }

        if (srcExpression && srcExpression.includes('/api/proxy/user_image/') && srcExpression.includes('userId')) {
            element.setAttribute(srcAttribute, 'getSafeUserImageUrl(userId)');
        }
    });
}

// 🔥 处理封面 URL：优先 TMDB 公网 URL，内网地址转为代理 URL
window.getSafePosterUrl = function(item) {
    if (!item || !item.Id) return REQUEST_IMAGE_FALLBACK;
    
    const poster = item.Poster || '';
    // 如果 Poster 是 TMDB 公网 URL，直接返回
    if (poster && poster.includes('image.tmdb.org')) {
        return poster;
    }
    // 如果 Poster 是 Emby 内网地址，转换为代理 URL
    if (poster && (poster.includes('/emby/Items/') || poster.includes('&api_key='))) {
        return window.getSafeSmartImageUrl(item, 'Primary');
    }
    // 如果 Poster 为空，使用代理 API
    if (!poster) {
        return window.getSafeSmartImageUrl(item, 'Primary');
    }
    return poster;
};

document.addEventListener('alpine:init', () => {
    installPreloginImageBindingGuards(Alpine);
    Alpine.data('dragScroll', () => ({ isDown: false, isDragging: false, startX: 0, scrollLeft: 0, start(e) { this.isDown = true; this.isDragging = false; this.startX = e.pageX - this.$el.offsetLeft; this.scrollLeft = this.$el.scrollLeft; }, end() { this.isDown = false; setTimeout(() => { this.isDragging = false; }, 50); }, move(e) { if (!this.isDown) return; this.isDragging = true; e.preventDefault(); const walk = (e.pageX - this.$el.offsetLeft - this.startX) * 1.5; this.$el.scrollLeft = this.scrollLeft - walk; } }));

    // Chart.js 实例存储（放在 Alpine 响应式系统外，避免 Proxy 干扰 Chart.js 内部操作）
    const _charts = { hour: null, device: null, client: null, trend: null };

    Alpine.data('requestApp', () => ({
        scrolled: false, lastScrollTop: 0, isScrollingDown: false, isLoaded: false, isLoggedIn: false, isDarkMode: false, exploreDataLoaded: false, _rafId: null,
        userId: '', userName: '', expireDate: '未知', serverUrl: '', showServerUrl: false, 
        loginMode: 'login', // 🔥 登录/注册模式切换
        loginForm: { username: '', password: '' }, isLoggingIn: false, showLoginPassword: false,
        registerForm: { code: '', username: '', password: '' }, isRegistering: false, showRegisterPassword: false, // 🔥 注册表单 + 密码显示
        bindingReminder: { show: false, error: '' },
        welcomeModal: { show: false, message: '', expireText: '', password: '' }, showWelcomePassword: false, // 🔥 欢迎弹窗 + 密码显示
        currentTab: 'explore', searchQuery: '', isSearching: false, searchResults: [], recommendResults: [], recommendRow1: [], recommendRow2: [], recommendRow3: [],
        codeResult: null, isCodeSearching: false, unlockBusy: false, pushBusy: {}, searchSequence: 0,
        serverDashboard: null, serverLatest: [], serverTopRated: [], serverGenres: [], serverTopMovies: [], serverTopSeries: [],
        showcaseModal: { open: false, isLoading: false, data: null }, queueModal: { open: false, activeTab: 'request' }, myQueue: [], myFeedbacks: [],
        userStats: null, userBadges: [], userTrend: null, isStatsLoading: false, statsLoaded: false,
        trendDimension: 'day', trendDataCache: {},
        quickImport: { open: false, shareUrl: '', scope: 'season', episode: '' },
        isModalOpen: false, activeItem: null, tvSeasons: [], isLoadingSeasons: false, isCheckingLocal: false, selectedSeasons: [], isSubmitting: false,
        toast: { show: false, message: '', type: 'success' }, feedbackModal: { open: false, itemName: '', posterPath: '', issueType: '缺少字幕', desc: '' }, feedbackIssues: ['缺少字幕', '字幕错位', '视频卡顿/花屏', '清晰度太低', '音轨无声/音画不同步', '其他问题'], isFeedbackSubmitting: false,
        posterStudio: { open: false, isLoading: false, isSaving: false, period: 'month', periodLabel: '本月 观影报告', data: null, useCoverBg: false, top1BgBase64: null },
        msgModalOpen: false, userMessages: [], userUnreadCount: 0, userNewMessage: '', userSending: false, showEmojiPicker: false, userMuteInfo: null,
        
        // 🔥 积分引擎相关变量
        points: 0, isLoadingPoints: false, hasCheckedIn: false, isCheckingIn: false,
        
        // 🔥 PWA 图标相关变量
        iconModalOpen: false, iconsLoading: false, availableIcons: [], currentIcon: 'default',
        checkinReward: 0, showRewardBubble: false, rewardBubbleTimer: null,
        
        // 🔥 求片积分配置
        requestCostConfig: { enabled: false, cost: 0, mode: 'per_request' },
        
        // 🔥 用户求片权限
        reqFree: 0,  // 0=跟随全局, 1=免费
        reqFreeCount: -1,  // -1=无限次, >=0=剩余次数
        
        // 公告相关
        announcements: [],
        announcementDetail: { show: false, data: null, index: 0 },
        announcementScrollInterval: null,
        currentAnnouncementIndex: 0,

        // 🔥 下拉刷新状态
        pullState: { startY: 0, pulling: false, threshold: 60 },
        
        // 🔥 加载登录背景海报
        async loadLoginBackground() {
            try {
                const res = await fetch('/api/wallpaper');
                const data = await res.json();
                if (data.status === 'success' && data.url) {
                    // 预加载图片
                    const img = new Image();
                    img.src = data.url;
                    img.onload = () => {
                        const el = document.getElementById('login-bg-poster');
                        if (el) {
                            el.style.backgroundImage = `url('${data.url}')`;
                            el.classList.remove('opacity-0', 'scale-[1.02]');
                            el.classList.add('opacity-100', 'scale-100');
                        }
                    };
                }
            } catch(e) {
                console.log('加载背景失败:', e);
            }
        },
        
        handlePullStart(e) {
            if (window.scrollY === 0) {
                this.pullState.startY = e.touches[0].clientY;
                this.pullState.pulling = true;
            }
        },
        
        handlePullMove(e) {
            if (!this.pullState.pulling || !this.isLoggedIn) return;
            const currentY = e.touches[0].clientY;
            const diff = currentY - this.pullState.startY;
            
            if (diff > 0 && window.scrollY === 0) {
                // 阻止原生下拉刷新
                e.preventDefault();
                
                const indicator = document.getElementById('pull-indicator');
                const icon = document.getElementById('pull-icon');
                const text = document.getElementById('pull-text');
                
                const progress = Math.min(diff / 150, 1);
                indicator.style.transform = `translateY(${Math.min(diff * 0.4, 50) - 50}px)`;
                
                if (diff >= this.pullState.threshold) {
                    indicator.classList.add('visible');
                    icon.className = 'fa-solid fa-arrow-up text-brand-500';
                    text.textContent = '释放刷新';
                } else {
                    indicator.classList.add('visible');
                    icon.className = 'fa-solid fa-arrow-down text-brand-500';
                    text.textContent = '下拉刷新';
                }
            }
        },
        
        async handlePullEnd(e) {
            if (!this.pullState.pulling) return;
            this.pullState.pulling = false;
            
            const indicator = document.getElementById('pull-indicator');
            const icon = document.getElementById('pull-icon');
            const text = document.getElementById('pull-text');
            
            const currentY = e.changedTouches[0].clientY;
            const diff = currentY - this.pullState.startY;
            
            if (diff >= this.pullState.threshold && this.isLoggedIn) {
                // 触发刷新
                indicator.classList.add('refreshing');
                icon.className = 'fa-solid fa-spinner fa-spin text-brand-500';
                text.textContent = '刷新中...';
                
                await this.doRefresh();
                
                indicator.classList.remove('refreshing', 'visible');
                indicator.style.transform = 'translateY(-50px)';
            } else {
                indicator.classList.remove('visible');
                indicator.style.transform = 'translateY(-50px)';
            }
        },

        async doRefresh() {
            // 🔥 局部刷新：只刷新当前 tab 的内容，不重置页面
            this.showToast('刷新中...', 'success');

            // 只刷新当前 tab 的数据
            if (this.currentTab === 'explore') {
                this.exploreDataLoaded = false;
                await this.loadExploreData();
                await this.loadAnnouncements();
            } else if (this.currentTab === 'profile') {
                this.statsLoaded = false;
                await this.loadProfileStats();
            } else {
                // request tab 或其他 —— 只刷新 dashboard
                await this.loadServerData();
            }

            this.showToast('刷新完成', 'success');
        },

        async initTheme() { 
            // Keep the existing responsive marquee in sync with both search routes.
            ['searchResults', 'codeResult', 'isSearching', 'isCodeSearching'].forEach(key => {
                this.$watch(key, () => this.syncTrendingVisibility());
            });
            // Windows Chrome 下避免布局容器把页面锁定为视口高度，恢复正常纵向滚动。
            if (!document.getElementById('request-scroll-fix')) {
                const style = document.createElement('style');
                style.id = 'request-scroll-fix';
                style.textContent = 'html,body{height:auto!important;min-height:100%;overflow-y:auto}main>div{contain:layout style!important}';
                document.head.appendChild(style);
            }
            this.isDarkMode = document.documentElement.classList.contains('dark'); 
            
            // 🔥 从 URL 参数恢复 tab 状态 + 检测邀请码（合并，避免重复声明）
            const urlParams = new URLSearchParams(window.location.search);
            
            // 恢复 tab 状态
            const tabParam = urlParams.get('tab');
            if (tabParam && ['explore', 'request', 'profile'].includes(tabParam)) {
                this.currentTab = tabParam;
            }
            
            // 检测邀请码，自动切换到注册模式
            const inviteCode = urlParams.get('code');
            if (inviteCode) {
                this.loginMode = 'register';
                this.registerForm.code = inviteCode;
            }
            
            // 🔥 加载求片积分配置
            this.loadRequestCostConfig();
            
            // 🔥 检查是否刚退出登录（防止自动重新登录）
            if (sessionStorage.getItem('user_logout_redirect')) {
                sessionStorage.removeItem('user_logout_redirect');
                this.isLoggedIn = false;
                this.isLoaded = true;
                return;
            }
            
            // 检查是否刚被登出（避免刷新死循环）
            if (sessionStorage.getItem('account_deleted_redirect')) {
                sessionStorage.removeItem('account_deleted_redirect');
                // 先清除服务端 session
                try {
                    await fetch('/api/requests/logout', { method: 'POST' });
                } catch(e) {}
                this.isLoggedIn = false;
                this.isLoaded = true;
                this.showToast('账号已被删除，请重新登录', 'error');
                return;
            }
            
            if (sessionStorage.getItem('account_disabled_redirect')) {
                sessionStorage.removeItem('account_disabled_redirect');
                try {
                    await fetch('/api/requests/logout', { method: 'POST' });
                } catch(e) {}
                this.isLoggedIn = false;
                this.isLoaded = true;
                this.showToast('您的账号已被禁用，如需启用请联系管理员', 'error');
                return;
            }
            
            try {
                // 🔥 并行加载：登录检查 + 推荐数据
                const [res] = await Promise.all([
                    fetch('/api/requests/check'),
                    this.loadRecommendations()  // 预加载推荐数据
                ]);
                const data = await res.json();
                if (data.status === 'success') {
                    this.isLoggedIn = true;
                    this.userId = data.user.Id;
                    this.userName = data.user.Name;
                    this.expireDate = data.user.expire_date;
                    this.serverUrl = data.server_url;
                    this.check115LoginReminder();
                    this.loadServerData();
                    this.loadUserMessages();
                    this.loadAnnouncements();

                    // 🔥 根据恢复的 tab 状态加载对应数据
                    if (this.currentTab === 'explore') {
                        this.loadExploreData();
                    } else if (this.currentTab === 'profile') {
                        this.loadProfileStats();
                    }
                    
                    // 过期提示
                    if (data.user.expired) {
                        this.showToast('您的账号已过期，请及时续费', 'error');
                    }
                } else if (data.account_deleted) {
                    // 账号已被删除，设置标记并显示登录页
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    this.isLoggedIn = false;
                    this.isLoaded = true;
                    this.showToast('账号已被删除，请重新登录', 'error');
                    return;
                } else if (data.disabled) {
                    // 账号被封禁
                    sessionStorage.setItem('account_disabled_redirect', 'true');
                    this.isLoggedIn = false;
                    this.isLoaded = true;
                    this.showToast('您的账号已被禁用，如需启用请联系管理员', 'error');
                    return;
                }
            } catch(e) {} 
            this.isLoaded = true; 
        },
        handleScroll() {
            // 🔥 使用 requestAnimationFrame 节流，避免频繁重绘
            if (this._rafId) return;
            this._rafId = requestAnimationFrame(() => {
                const st = window.pageYOffset || document.documentElement.scrollTop;
                this.scrolled = st > 50;
                this.isScrollingDown = st > this.lastScrollSt && st > 50;
                this.lastScrollSt = st <= 0 ? 0 : st;
                this._rafId = null;
            });
        },
        toggleTheme() { this.isDarkMode = !this.isDarkMode; localStorage.setItem('ep_theme', this.isDarkMode ? 'dark' : 'light'); document.documentElement.classList.toggle('dark', this.isDarkMode); if (this.currentTab === 'profile' && this.statsLoaded) setTimeout(() => this.renderCharts(), 150); },
        showToast(msg, type = 'success') { this.toast = { show: true, message: msg, type }; setTimeout(() => this.toast.show = false, 3000); },
        async copyToClipboard(text) { try { await navigator.clipboard.writeText(text); } catch(e) { const input = document.createElement('input'); input.value = text; document.body.appendChild(input); input.select(); document.exec_command('copy'); document.body.removeChild(input); } },
        
        // 🔥 加载求片积分配置
        async loadRequestCostConfig() {
            try {
                const res = await fetch('/api/user/points/info');
                const data = await res.json();
                if (data.status === 'success') {
                    this.requestCostConfig.enabled = data.data.config.enable_req_cost === '1';
                    // 🔥 修复：使用 !== undefined 判断，允许值为 0
                    const costValue = parseInt(data.data.config.req_cost);
                    this.requestCostConfig.cost = !isNaN(costValue) ? costValue : 50;
                    this.requestCostConfig.mode = data.data.config.req_cost_mode || 'per_request';
                    // 🔥 用户求片权限
                    this.reqFree = data.data.req_free || 0;
                    this.reqFreeCount = data.data.req_free_count ?? -1;
                }
            } catch(e) {}
        },
        
        // 🔥 计算求片积分（实时）
        calculateRequestCost(seasonsCount, mediaType) {
            if (!this.requestCostConfig.enabled) return 0;
            if (this.requestCostConfig.mode === 'per_season' && mediaType === 'tv' && seasonsCount > 0) {
                return this.requestCostConfig.cost * seasonsCount;
            }
            return this.requestCostConfig.cost;
        },
        
        // 🔥 求片季数变化时重新计算积分（用于 modal_request_confirm.html）
        calculateCost() {
            // 这个函数不需要做任何事，因为 calculateRequestCost 是实时计算的
            // 但需要触发 Alpine.js 的响应式更新
            this.selectedSeasons = [...this.selectedSeasons];
        },
        
        // 🔥 我的追剧相关方法
        // 🔥 我的追剧相关方法和变量 - 多季选择优化版
        mySeries: [],
        mySeriesLoading: false,
        mySeriesModalOpen: false,
        selectedSeries: null,
        selectedEpisodesBySeason: {},  // 🔥 按季存储: {season: [episodes]}
        selectedEpisodes: [],  // 🔥 单季选择（兼容旧版本）
        selectedSeason: null,  // 🔥 当前选中的季
        submittingUpdate: false,
        updateCostInfo: { enabled: false, cost: 0, mode: 'per_series', base_cost: 0 },
        mySeriesCacheInfo: { exists: false, expired: false, updated_at: '', interval_hours: 6 },
        mySeriesRefreshing: false,
        
        // 🔥 媒体库设置相关
        libSettingsModalOpen: false,
        libSettingsLoading: false,
        libSettingsSaving: false,
        libSettingsVip: false,
        libSettingsAdmin: false,
        libSettingsCanModify: false,
        libList: [],
        libHiddenIds: [],  // 保存原始隐藏ID列表
        
        // 🔥 PWA 主题相关方法
        async loadPwaIcons() {
            this.iconsLoading = true;
            try {
                const res = await fetch('/api/pwa/icons');
                const json = await res.json();
                if (json.status === 'success') {
                    this.availableIcons = json.icons;
                }
                
                // 获取当前用户选择的图标
                const userRes = await fetch('/api/pwa/user_icon');
                const userJson = await userRes.json();
                if (userJson.status === 'success' && userJson.icon_id) {
                    this.currentIcon = userJson.icon_id;
                }
            } catch (e) {
                console.error('加载图标失败', e);
            }
            this.iconsLoading = false;
        },
        
        async selectIcon(iconId) {
            if (this.currentIcon === iconId) return;
            
            try {
                // 保存到数据库
                const res = await fetch('/api/pwa/set_user_icon', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ icon_id: iconId })
                });
                const json = await res.json();
                
                if (json.status === 'success') {
                    this.currentIcon = iconId;
                    
                    // 更新 manifest
                    const link = document.querySelector('link[rel="manifest"]');
                    if (link) {
                        link.href = `/api/pwa/manifest.json?t=${Date.now()}`;
                    }
                    
                    // 提示用户
                    this.showToast('图标已设置，卸载后重新安装 PWA 应用即可生效', 'success');
                } else {
                    this.showToast(json.detail || '设置失败', 'error');
                }
            } catch (e) {
                console.error('设置图标失败', e);
                this.showToast('设置图标失败', 'error');
            }
        },
        
        
        
        
        
        openMySeriesModal() {
            this.mySeriesModalOpen = true;
            this.mySeriesLoading = true;
            this.mySeries = [];
            this.selectedSeries = null;
            this.selectedEpisodesBySeason = {};
            this.mySeriesCacheInfo = { exists: false, expired: false, updated_at: '', interval_hours: 6 };
            fetch('/api/user/my_series')
                .then(r => r.json())
                .then(res => {
                    if (res.status === 'success') {
                        this.mySeries = res.data || [];
                        this.updateCostInfo = res.update_cost_info || { enabled: false, cost: 0, mode: 'per_series', base_cost: 0 };
                        this.mySeriesCacheInfo = res.cache_info || { exists: false, expired: false, updated_at: '', interval_hours: 6 };
                    } else {
                        this.showToast(res.message || '加载失败', 'error');
                    }
                })
                .catch(() => {
                    this.showToast('网络错误', 'error');
                })
                .finally(() => {
                    this.mySeriesLoading = false;
                });
        },
        
        refreshMySeriesCache() {
            this.mySeriesRefreshing = true;
            fetch('/api/user/my_series/refresh', { method: 'POST' })
                .then(r => r.json())
                .then(res => {
                    if (res.status === 'success') {
                        this.showToast(res.message || '已触发扫描', 'success');
                        setTimeout(() => {
                            this.mySeriesLoading = true;
                            fetch('/api/user/my_series')
                                .then(r => r.json())
                                .then(res2 => {
                                    if (res2.status === 'success') {
                                        this.mySeries = res2.data || [];
                                        this.mySeriesCacheInfo = res2.cache_info || this.mySeriesCacheInfo;
                                    }
                                })
                                .finally(() => {
                                    this.mySeriesLoading = false;
                                    this.mySeriesRefreshing = false;
                                });
                        }, 5000);
                    } else {
                        this.showToast(res.message || '刷新失败', 'error');
                        this.mySeriesRefreshing = false;
                    }
                })
                .catch(() => {
                    this.showToast('网络错误', 'error');
                    this.mySeriesRefreshing = false;
                });
        },
        
        selectSeriesForUpdate(series) {
            this.selectedSeries = series;
            this.selectedEpisodesBySeason = {};
            // 初始化每季的空数组
            if (series.seasons) {
                series.seasons.forEach(s => {
                    this.selectedEpisodesBySeason[s.season] = [];
                });
            }
        },
        
        // 🔥 按季选择集数的方法
        toggleEpisodeBySeason(season, ep) {
            const key = season.toString();
            if (!this.selectedEpisodesBySeason[key]) {
                this.selectedEpisodesBySeason[key] = [];
            }
            const idx = this.selectedEpisodesBySeason[key].indexOf(ep);
            if (idx > -1) {
                this.selectedEpisodesBySeason[key].splice(idx, 1);
            } else {
                this.selectedEpisodesBySeason[key].push(ep);
            }
            // 强制触发 Alpine 更新
            this.selectedEpisodesBySeason = {...this.selectedEpisodesBySeason};
        },
        
        isEpisodeSelected(season, ep) {
            const key = season.toString();
            return this.selectedEpisodesBySeason[key]?.includes(ep) || false;
        },
        
        selectAllSeasonEpisodes(season, eps) {
            const key = season.toString();
            if (!eps || !eps.length) return;
            if (this.isSeasonAllSelected(season, eps)) {
                this.selectedEpisodesBySeason[key] = [];
            } else {
                this.selectedEpisodesBySeason[key] = [...eps];
            }
            this.selectedEpisodesBySeason = {...this.selectedEpisodesBySeason};
        },
        
        clearSeasonEpisodes(season) {
            const key = season.toString();
            this.selectedEpisodesBySeason[key] = [];
            this.selectedEpisodesBySeason = {...this.selectedEpisodesBySeason};
        },
        
        isSeasonAllSelected(season, eps) {
            const key = season.toString();
            if (!eps || !eps.length) return false;
            const selected = this.selectedEpisodesBySeason[key] || [];
            return selected.length === eps.length;
        },
        
        getTotalSelectedEpisodes() {
            let total = 0;
            for (const key in this.selectedEpisodesBySeason) {
                total += (this.selectedEpisodesBySeason[key]?.length || 0);
            }
            return total;
        },
        
        // 🔥 根据收费模式计算实际扣分
        calculateUpdateCost() {
            if (!this.updateCostInfo.enabled) return 0;
            const mode = this.updateCostInfo.mode || 'per_series';
            // 🔥 修复：使用 !== undefined 判断，允许值为 0
            let baseCost = 20;  // 默认值
            if (this.updateCostInfo.base_cost !== undefined) {
                baseCost = this.updateCostInfo.base_cost;
            } else if (this.updateCostInfo.cost !== undefined) {
                baseCost = this.updateCostInfo.cost;
            }
            
            if (mode === 'per_series') {
                // 按剧收费：只扣一次
                return baseCost;
            } else if (mode === 'per_season') {
                // 按季收费：按有选择的季数扣分
                const seasonCount = Object.keys(this.selectedEpisodesBySeason).filter(k => this.selectedEpisodesBySeason[k]?.length > 0).length;
                return baseCost * seasonCount;
            } else if (mode === 'per_episode') {
                // 按集收费：按集数扣分
                return baseCost * this.getTotalSelectedEpisodes();
            }
            return baseCost;
        },
        
        // 🔥 判断集数是否已在追新中
        isEpisodeAlreadyRequested(seasonInfo, ep) {
            const status = seasonInfo.request_status;
            if (!status) return false;
            // 只有待审批(0)、下载中(1)、手动接单(4)、待入库(7)才算"追新中"
            if (status.status === undefined || [0, 1, 4, 7].indexOf(status.status) === -1) return false;
            const requestedEps = (status.episodes || '').split(',').map(e => parseInt(e)).filter(e => !isNaN(e));
            return requestedEps.indexOf(ep) !== -1;
        },
        
        // 🔥 判断是否可以选择该集数
        canSelectEpisode(seasonInfo, ep) {
            return !this.isEpisodeAlreadyRequested(seasonInfo, ep);
        },
        
        // 🔥 获取已追新的集数列表
        getAlreadyRequestedEpisodes(seasonInfo) {
            const status = seasonInfo.request_status;
            if (!status) return [];
            if (status.status === undefined || [0, 1, 4, 7].indexOf(status.status) === -1) return [];
            return (status.episodes || '').split(',').filter(e => e.trim());
        },
        
        // 🔥 获取集数按钮样式
        getEpisodeButtonClass(seasonInfo, ep) {
            if (this.isEpisodeAlreadyRequested(seasonInfo, ep)) {
                // 已追新：禁用样式
                return 'bg-amber-100 dark:bg-amber-500/20 text-amber-600 dark:text-amber-400 cursor-not-allowed opacity-60';
            }
            if (this.isEpisodeSelected(seasonInfo.season, ep)) {
                // 已选中：橙色
                return 'bg-orange-500 text-white shadow-md';
            }
            // 未选中：灰色可点击
            return 'bg-slate-100 dark:bg-white/10 text-slate-600 dark:text-slate-400 hover:bg-orange-100 dark:hover:bg-orange-500/20';
        },
        
        // 🔥 提交多季追新请求（一次性批量提交）
        submitMultiSeasonUpdateRequest() {
            if (!this.selectedSeries || this.getTotalSelectedEpisodes() === 0) return;
            
            this.submittingUpdate = true;
            
            // 🔥 按季构建请求列表
            const requests = [];
            for (const season in this.selectedEpisodesBySeason) {
                const eps = this.selectedEpisodesBySeason[season];
                if (eps && eps.length > 0) {
                    requests.push({
                        series_id: this.selectedSeries.series_id,
                        tmdb_id: this.selectedSeries.tmdb_id,
                        title: this.selectedSeries.series_name,
                        year: this.selectedSeries.year || '',
                        poster_path: this.selectedSeries.poster || '',
                        season: parseInt(season),
                        episodes: eps.sort((a, b) => a - b)
                    });
                }
            }
            
            if (requests.length === 0) {
                this.submittingUpdate = false;
                return;
            }
            
            // 🔥 一次性批量提交所有季（后端统一扣分）
            fetch('/api/user/request_update_batch', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    requests: requests,
                    series_name: this.selectedSeries.series_name,
                    tmdb_id: this.selectedSeries.tmdb_id
                })
            })
            .then(r => r.json())
            .then(res => {
                if (res.status === 'success') {
                    this.showToast(`成功提交追新请求`, 'success');
                    this.selectedSeries = null;
                    this.selectedEpisodesBySeason = {};
                    // 刷新列表显示状态
                    this.mySeriesLoading = true;
                    fetch('/api/user/my_series')
                        .then(r => r.json())
                        .then(res => {
                            if (res.status === 'success') {
                                this.mySeries = res.data || [];
                            }
                        })
                        .finally(() => {
                            this.mySeriesLoading = false;
                        });
                } else {
                    this.showToast(res.message || '提交失败', 'error');
                }
            })
            .catch(() => {
                this.showToast('网络错误', 'error');
            })
            .finally(() => {
                this.submittingUpdate = false;
            });
        },
        
        getRequestStatusText(status) {
            const statusMap = {
                0: '待审批',
                1: '下载中',
                2: '已完成',
                3: '已拒绝',
                4: '手动接单',
                7: '待入库',
                8: '追更中'
            };
            return statusMap[status] || '未知';
        },
        
        getRequestStatusClass(status) {
            const classMap = {
                0: 'bg-yellow-100 text-yellow-700 dark:bg-yellow-500/20 dark:text-yellow-400',
                1: 'bg-blue-100 text-blue-700 dark:bg-blue-500/20 dark:text-blue-400',
                2: 'bg-green-100 text-green-700 dark:bg-green-500/20 dark:text-green-400',
                3: 'bg-red-100 text-red-700 dark:bg-red-500/20 dark:text-red-400',
                4: 'bg-purple-100 text-purple-700 dark:bg-purple-500/20 dark:text-purple-400',
                7: 'bg-emerald-100 text-emerald-700 dark:bg-emerald-500/20 dark:text-emerald-400',
                8: 'bg-cyan-100 text-cyan-700 dark:bg-cyan-500/20 dark:text-cyan-400'
            };
            return classMap[status] || 'bg-gray-100 text-gray-700';
        },
        
        // 🔥 媒体库设置方法
        loadLibrarySettings() {
            this.libSettingsLoading = true;
            this.libList = [];
            fetch('/api/user/libraries')
                .then(r => r.json())
                .then(res => {
                    if (res.status === 'success') {
                        this.libList = res.data || [];
                        this.libSettingsVip = res.vip_self_service === true;
                        this.libSettingsAdmin = res.administrator_self_service === true;
                        this.libSettingsCanModify = res.can_modify_libraries === true;
                        // 保存原始隐藏ID列表
                        this.libHiddenIds = this.libList.filter(l => l.hidden).map(l => l.id);
                    } else {
                        this.showToast(res.message || '加载失败', 'error');
                    }
                })
                .catch(() => {
                    this.showToast('网络错误', 'error');
                })
                .finally(() => {
                    this.libSettingsLoading = false;
                });
        },
        
        toggleLibrary(libId) {
            if (!this.libSettingsCanModify) return;
            const lib = this.libList.find(l => l.id === libId);
            if (lib) {
                lib.hidden = !lib.hidden;
            }
        },
        
        saveLibrarySettings() {
            if (!this.libSettingsCanModify) {
                this.showToast('当前账号无权修改媒体库显示设置', 'error');
                return;
            }
            this.libSettingsSaving = true;
            const hiddenIds = this.libList.filter(l => l.hidden).map(l => l.id);
            fetch('/api/user/hidden_libraries', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ hidden_libraries: hiddenIds })
            })
                .then(r => r.json())
                .then(res => {
                    if (res.status === 'success') {
                        this.libSettingsVip = res.vip_self_service === true;
                        this.libSettingsAdmin = res.administrator_self_service === true;
                        this.libSettingsCanModify = res.can_modify_libraries === true;
                        this.showToast(res.message || '设置已保存', 'success');
                        this.libHiddenIds = hiddenIds;
                        setTimeout(() => {
                            this.libSettingsModalOpen = false;
                        }, 1500);
                    } else {
                        this.showToast(res.message || '保存失败', 'error');
                    }
                })
                .catch(() => {
                    this.showToast('网络错误', 'error');
                })
                .finally(() => {
                    this.libSettingsSaving = false;
                });
        },
        
        // 🔥 单季集数选择方法（兼容 tab_profile.html）
        toggleEpisodeSelection(ep) {
            const idx = this.selectedEpisodes.indexOf(ep);
            if (idx > -1) {
                this.selectedEpisodes.splice(idx, 1);
            } else {
                this.selectedEpisodes.push(ep);
            }
        },
        
        selectAllMissingEpisodes() {
            if (!this.selectedSeries?.seasons?.[0]?.missing_eps) return;
            const allEps = this.selectedSeries.seasons[0].missing_eps;
            if (this.selectedEpisodes.length === allEps.length) {
                this.selectedEpisodes = [];
            } else {
                this.selectedEpisodes = [...allEps];
            }
        },
        
        // 🔥 清空所有选中的集数
        clearAllEpisodes() {
            this.selectedEpisodes = [];
        },
        
        submitUpdateRequest() {
            if (!this.selectedSeries || !this.selectedEpisodes.length) return;
            
            this.submittingUpdate = true;
            
            // 🔥 从 selectedSeries 中获取季号（单季模式）
            const season = this.selectedSeries?.seasons?.[0]?.season || 1;
            
            fetch('/api/user/request_update', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    series_id: this.selectedSeries.series_id,
                    tmdb_id: this.selectedSeries.tmdb_id,
                    title: this.selectedSeries.series_name,
                    year: this.selectedSeries.year || '',
                    poster_path: this.selectedSeries.poster || '',
                    season: season,  // 🔥 修复：使用正确的季号
                    episodes: this.selectedEpisodes
                })
            })
            .then(r => r.json())
            .then(res => {
                if (res.status === 'success') {
                    this.showToast(res.message || '追新请求已提交', 'success');
                    this.selectedSeries = null;
                    this.selectedEpisodes = [];
                    this.openMySeriesModal();
                } else {
                    this.showToast(res.message || '提交失败', 'error');
                }
            })
            .catch(() => {
                this.showToast('网络错误', 'error');
            })
            .finally(() => {
                this.submittingUpdate = false;
            });
        },
        async check115LoginReminder(attempt = 0) {
            if (!this.isLoggedIn || !this.userId) return;
            const userId = String(this.userId);
            const run = this._bindingReminderRun = (this._bindingReminderRun || 0) + 1;
            const stillCurrent = () => this.isLoggedIn && String(this.userId) === userId && this._bindingReminderRun === run;
            try {
                const response = await fetch('/api/user/115-binding/login-reminder', { cache: 'no-store', credentials: 'same-origin' });
                if (!response.ok) {
                    if (response.status >= 500) throw new Error('temporary binding reminder failure');
                    return;
                }
                const data = await response.json();
                if (!stillCurrent() || String(data.user_id) !== userId) return;
                if (data.required !== true || !data.reminder_id) {
                    this.bindingReminder.show = false;
                    return;
                }
                const key = 'ep115-login-reminder:' + userId;
                let seen = this._bindingReminderSeen;
                try { seen = sessionStorage.getItem(key) || seen; } catch (_) {}
                if (seen === data.reminder_id) return;
                this._bindingReminderSeen = data.reminder_id;
                try { sessionStorage.setItem(key, data.reminder_id); } catch (_) {}
                this.bindingReminder = { show: true, error: '' };
                this.$nextTick(() => {
                    if (!this.welcomeModal.show && this.$refs.bindingReminderConfirm) this.$refs.bindingReminderConfirm.focus();
                });
            } catch (_) {
                // An unavailable status is never treated as an unbound account.
                if (stillCurrent() && attempt < 2) {
                    setTimeout(() => { if (stillCurrent()) this.check115LoginReminder(attempt + 1); }, (attempt + 1) * 1500);
                }
            }
        },
        confirm115LoginReminder() {
            const openBinding = window.__ep115Open115Binding;
            if (typeof openBinding !== 'function') {
                this.bindingReminder.error = '绑定页面仍在加载，请稍后再点确认。';
                return;
            }
            this.switchTab('profile');
            this.bindingReminder.show = false;
            this.$nextTick(() => {
                const dialog = document.getElementById('ep115-profile-dialog');
                if (!dialog || dialog.getAttribute('aria-hidden') !== 'false') openBinding();
            });
        },
        async login() { 
            if(!this.loginForm.username) return; 
            this.isLoggingIn = true; 
            try { 
                const res = await fetch('/api/requests/auth', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(this.loginForm) }); 
                const data = await res.json(); 
                if (data.status === 'success') { 
                    const checkRes = await fetch('/api/requests/check'); 
                    const checkData = await checkRes.json(); 
                    if (checkData.status === 'success') { 
                        this.userId = checkData.user.Id; 
                        this.userName = checkData.user.Name; 
                        this.expireDate = checkData.user.expire_date; 
                        this.serverUrl = checkData.server_url; 
                    } 
                    this.isLoggedIn = true;
                    this.check115LoginReminder();
                    // 🔥 登录成功后加载所有数据
                    this.loadServerData();
                    this.loadUserMessages();
                    this.loadAnnouncements();
                    this.loadPointsData();
                    this.loadRequestCostConfig();

                    // 🔥 根据当前 tab 加载对应数据
                    if (this.currentTab === 'explore') {
                        this.loadExploreData();
                    } else if (this.currentTab === 'profile') {
                        this.loadProfileStats();
                    }
                    
                    if (data.expired) {
                        this.showToast(data.message || '账号已过期，请及时续费', 'error');
                    } else {
                        this.showToast('登录成功');
                    }
                } else {
                    this.showToast(data.message, 'error'); 
                } 
            } catch(e) { 
                this.showToast('网络错误', 'error'); 
            } 
            this.isLoggingIn = false; 
        },
        
        // 🔥 注册函数
        async handleRegister() {
            if(!this.registerForm.code || !this.registerForm.username || !this.registerForm.password) {
                this.showToast('请填写完整信息', 'error');
                return;
            }
            
            if(this.registerForm.username.length < 2) {
                this.showToast('用户名至少2个字符', 'error');
                return;
            }
            
            if(this.registerForm.password.length < 4) {
                this.showToast('密码至少4个字符', 'error');
                return;
            }
            
            this.isRegistering = true;
            
            try {
                const res = await fetch('/api/requests/register', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify(this.registerForm)
                });
                const data = await res.json();
                
                if (data.status === 'success') {
                    // 注册成功，自动登录
                    this.userId = data.user.Id;
                    this.userName = data.user.Name;
                    this.expireDate = data.expire_date || '永久';
                    this.serverUrl = data.server_url || '';
                    this.isLoggedIn = true;
                    this.check115LoginReminder();

                    // 🔥 注册成功后加载所有数据
                    this.loadServerData();
                    this.loadUserMessages();
                    this.loadAnnouncements();
                    this.loadPointsData();
                    this.loadRequestCostConfig();
                    // 🔥 默认 tab 是 explore，立即加载
                    this.loadExploreData();
                    
                    // 🔥 显示欢迎弹窗（Quill 编辑器保存的是 HTML）
                    if (data.welcome_message) {
                        this.welcomeModal.message = data.welcome_message;
                    } else {
                        this.welcomeModal.message = '感谢您的注册！请遵守社区规则，享受观影乐趣。';
                    }
                    this.welcomeModal.expireText = data.expire_days === -1 ? '永久有效' : `${data.expire_days} 天`;
                    this.welcomeModal.password = this.registerForm.password; // 🔥 保存密码供显示
                    this.showWelcomePassword = false; // 默认隐藏密码
                    this.welcomeModal.show = true;
                    
                    // 清空 URL 参数（避免刷新时再次触发注册模式）
                    window.history.replaceState({}, document.title, window.location.pathname);
                    
                    // 清空注册表单
                    this.registerForm = { code: '', username: '', password: '' };
                } else {
                    this.showToast(data.message, 'error');
                }
            } catch(e) {
                this.showToast('网络错误', 'error');
            }
            
            this.isRegistering = false;
        },
        async handleLogin() {
            this.isLoggingIn = true;
            try {
                const res = await fetch('/api/requests/auth', { 
                    method: 'POST', 
                    headers: { 'Content-Type': 'application/json' }, 
                    body: JSON.stringify(this.loginForm) 
                });
                const data = await res.json();
                
                if (data.status === 'success') {
                    // 过期用户也允许登录
                    if (data.expired) {
                        this.showToast(data.message || '账号已过期，请及时续费', 'error');
                    }
                    // 🔥 强制清除缓存后刷新（防止显示其他用户的数据）
                    window.location.href = window.location.href.split('?')[0] + '?_t=' + Date.now();
                } else {
                    this.showToast(data.message, 'error');
                    this.isLoggingIn = false;
                }
            } catch(e) {
                this.showToast('网络错误', 'error');
                this.isLoggingIn = false;
            }
        },
        async logout() { 
            try { 
                await fetch('/api/requests/logout', { method: 'POST' }); 
                // 🔥 设置退出标记，防止刷新后自动重新登录
                sessionStorage.setItem('user_logout_redirect', 'true');
                window.location.reload(); 
            } catch (e) {
                sessionStorage.setItem('user_logout_redirect', 'true');
                window.location.reload();
            } 
        },

        async loadServerData() {
            // 🔥 P1: 只加载 dashboard 数据，explore 数据延迟到切换 tab 时加载
            try {
                const dash = await fetch('/api/stats/dashboard?user_id=all').then(r => r.json());
                if (dash.status === 'success') this.serverDashboard = dash.data;
            } catch(e) {}
        },

        async loadExploreData() {
            // 🔥 P1: explore tab 数据懒加载，首次切换到 explore 时触发
            if (this.exploreDataLoaded) return;
            this.exploreDataLoaded = true;
            try {
                const [hub, lat, topM, topS] = await Promise.all([
                    fetch('/api/requests/hub_data').then(r => r.json()),
                    fetch('/api/requests/safe_latest?limit=15').then(r => r.json()),
                    fetch('/api/requests/safe_top?category=Movie').then(r => r.json()),
                    fetch('/api/requests/safe_top?category=Episode').then(r => r.json())
                ]);

                // 检测账号是否被删除
                if (lat.account_deleted || topM.account_deleted || topS.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    this.isLoaded = true;
                    return;
                }

                if (hub.status === 'success' && hub.data) { this.serverTopRated = Array.isArray(hub.data.top_rated) ? hub.data.top_rated : []; this.serverGenres = Array.isArray(hub.data.genres) ? hub.data.genres : []; }
                if (lat.status === 'success') this.serverLatest = Array.isArray(lat.data) ? lat.data : [];
                if (topM.status === 'success') this.serverTopMovies = Array.isArray(topM.data) ? topM.data : [];
                if (topS.status === 'success') this.serverTopSeries = Array.isArray(topS.data) ? topS.data : [];
            } catch(e) {}
            this.loadRecommendations();
        },

        async loadRecommendations() {
            const sanitizeTrending = (list) => {
                const seen = new Set();
                const out = [];
                for (const it of (Array.isArray(list) ? list : [])) {
                    if (!it || typeof it !== 'object') continue;
                    const title = String(it.title || it.name || it.Name || it.ItemName || '').trim();
                    if (!title || /^trending$/i.test(title)) continue;
                    const poster = String(it.poster_path || it.smart_poster || it.poster || it.Poster || it.image || it.cover_url || '').trim();
                    if (!poster) continue;
                    const key = `${it.media_type || it.ItemType || ''}:${it.tmdb_id || it.id || it.Id || it.ItemId || ''}`;
                    if (seen.has(key)) continue;
                    seen.add(key);
                    out.push({ ...it, title, poster_path: poster });
                }
                return out;
            };
            // 24h cache; v2 discards legacy entries polluted by the literal "trending" search term.
            const cacheKey = 'ep_trending_cache_v2';
            const cached = localStorage.getItem(cacheKey);
            if (cached) {
                try {
                    const { data, timestamp } = JSON.parse(cached);
                    const cachedItems = sanitizeTrending(data);
                    if (Date.now() - timestamp < 24 * 60 * 60 * 1000 && cachedItems.length > 0) {
                        this.recommendResults = cachedItems;
                        const third = Math.ceil(cachedItems.length / 3);
                        this.recommendRow1 = cachedItems.slice(0, third);
                        this.recommendRow2 = cachedItems.slice(third, third * 2);
                        this.recommendRow3 = cachedItems.slice(third * 2);
                        this.ensureHomeTrending();
                        return;
                    }
                } catch(e) {}
            }

            try {
                const res = await fetch(`/api/requests/trending`);
                const data = await res.json();
                const fetchedItems = sanitizeTrending(data && data.status === 'success' ? (data.data || data.items) : []);
                if (fetchedItems.length > 0) {
                    let validItems = fetchedItems.sort(() => 0.5 - Math.random());
                    this.recommendResults = validItems;
                    const third = Math.ceil(validItems.length / 3);
                    this.recommendRow1 = validItems.slice(0, third);
                    this.recommendRow2 = validItems.slice(third, third * 2);
                    this.recommendRow3 = validItems.slice(third * 2);
                    this.ensureHomeTrending();

                    try {
                        localStorage.setItem(cacheKey, JSON.stringify({
                            data: validItems,
                            timestamp: Date.now()
                        }));
                    } catch(e) {}
                }
            } catch(e) { console.log("无热门数据"); }
            // 趋势接口偶发超时或返回空列表时，使用已加载的全网榜单作为兜底。
            if (!this.recommendResults.length) {
                const smartPosterFor = (item) => {
                    const explicit = item.poster_path || item.smart_poster || item.poster || item.Poster || item.image || item.cover_url || item.backdrop_path;
                    if (explicit) return explicit;
                    const rawId = item.Id || item.ItemId || '';
                    return rawId ? getSafeSmartImageUrl(rawId, 'Primary') : '/static/img/logo-app-2.png';
                };
                const fallback = [...(this.serverLatest || []), ...(this.serverTopMovies || []), ...(this.serverTopSeries || [])]
                    .filter((item, index, list) => {
                        if (!item) return false;
                        const key = item.tmdb_id || item.id || item.Id || item.ItemId;
                        if (!key) return false;
                        return list.findIndex(x => x && (x.tmdb_id || x.id || x.Id || x.ItemId) === key) === index;
                    })
                    .map(item => ({ ...item, poster_path: smartPosterFor(item) }))
                    .slice(0, 18);
                if (fallback.length) {
                    const validFallback = sanitizeTrending(fallback);
                    this.recommendResults = validFallback;
                    const third = Math.ceil(validFallback.length / 3);
                    this.recommendRow1 = validFallback.slice(0, third);
                    this.recommendRow2 = validFallback.slice(third, third * 2);
                    this.recommendRow3 = validFallback.slice(third * 2);
                    this.ensureHomeTrending();
                }
            }
            if (!this.recommendResults.length) {
                setTimeout(() => { if (!this.recommendResults.length && !this.searchQuery.trim()) this.loadRecommendations(); }, 2500);
            }
        },

        syncTrendingVisibility() {
            const panel = document.getElementById('request-trending-strip');
            if (panel) panel.style.display = (!this.searchResults.length && !this.codeResult && !this.isCodeSearching && !this.isSearching) ? '' : 'none';
        },

        clearSearchResults() {
            ++this.searchSequence;
            this.searchQuery = '';
            this.searchResults = [];
            this.codeResult = null;
            this.isSearching = false;
            this.isCodeSearching = false;
            this.syncTrendingVisibility();
        },

        ensureHomeTrending() {
            const host = document.querySelector('main > div[x-show="currentTab === \'request\'"]');
            if (!host || !this.recommendResults.length) return;
            let panel = host.querySelector('#request-trending-strip');
            if (!panel) {
                panel = document.createElement('section');
                panel.id = 'request-trending-strip';
                panel.style.cssText = 'margin:1rem 0 2.5rem;width:100%;max-width:none;padding:0 clamp(12px,2vw,32px);overflow:hidden;box-sizing:border-box;';
                const results = host.querySelector('[x-show="searchResults.length > 0"]');
                if (results && results.parentNode) results.parentNode.insertBefore(panel, results.nextSibling);
                else host.appendChild(panel);
            }
            panel.style.display = (!this.searchResults.length && !this.codeResult && !this.isCodeSearching && !this.isSearching) ? '' : 'none';
            const rows = [this.recommendRow1, this.recommendRow2, this.recommendRow3];
            panel.innerHTML = '<div style="display:flex;align-items:center;justify-content:center;margin-bottom:16px"><h3 style="flex:1;text-align:center;font-size:12px;font-weight:900;letter-spacing:.28em;color:#94a3b8;text-transform:uppercase;margin:0">TRENDING NOW 全球热播趋势</h3><span style="position:absolute;right:clamp(12px,2vw,32px);font-size:10px;color:#94a3b8">滚动浏览</span></div>' + rows.map((items, ri) => '<div style="display:flex;width:100%;overflow:hidden;margin-bottom:' + (ri === rows.length - 1 ? '0' : '18px') + ';mask-image:linear-gradient(to right,transparent,#000 3%,#000 97%,transparent)"><div class="request-trend-track" data-row="' + ri + '" style="display:flex;gap:clamp(8px,1vw,16px);animation:requestTrend' + (ri % 2 ? 'Right' : 'Left') + ' ' + (55 + ri * 10) + 's linear infinite"></div></div>').join('');
            rows.forEach((items, ri) => {
                const track = panel.querySelector('[data-row="' + ri + '"]');
                [...items, ...items].forEach(item => {
                    const card = document.createElement('button'); card.type = 'button'; card.style.cssText = 'flex:0 0 clamp(88px,9vw,148px);width:clamp(88px,9vw,148px);border:0;background:transparent;padding:0;text-align:left;cursor:pointer';
                    card.innerHTML = '<img src="' + (item.poster_path || item.poster || item.image || '/static/img/logo-app-2.png') + '" alt="" style="display:block;width:100%;aspect-ratio:.7;object-fit:cover;border-radius:12px;background:#e2e8f0">';
                    card.addEventListener('click', () => this.openModal(item)); track.appendChild(card);
                });
            });
            if (!document.getElementById('request-trending-style')) { const style = document.createElement('style'); style.id = 'request-trending-style'; style.textContent = '@keyframes requestTrendLeft{from{transform:translateX(0)}to{transform:translateX(-50%)}}@keyframes requestTrendRight{from{transform:translateX(-50%)}to{transform:translateX(0)}}@media(prefers-reduced-motion:reduce){.request-trend-track{animation:none!important}}'; document.head.appendChild(style); }
        },

        switchTab(tab) {
            // 🔥 立即切换 UI，提升响应速度
            this.currentTab = tab;

            // 🔥 更新 URL 参数（不刷新页面）
            const url = new URL(window.location);
            url.searchParams.set('tab', tab);
            window.history.replaceState({}, '', url);

            // 🔥 立即滚动到顶部，不等待 $nextTick
            window.scrollTo(0, 0);

            // 🔥 延迟加载数据，让 UI 先响应
            requestAnimationFrame(() => {
                if (tab === 'explore') {
                    this.loadExploreData();
                } else if (tab === 'request') {
                    // 🔥 request tab 确保推荐数据已加载
                    if (!this.recommendResults.length) {
                        this.loadRecommendations();
                    }
                } else if (tab === 'profile') {
                    if (!this.statsLoaded) this.loadProfileStats();
                    else setTimeout(() => this.renderCharts(), 100);
                }
            });
        },

        async openShowcaseModal(itemId, fallbackItem = null) { 
            const finalId = itemId || (fallbackItem ? fallbackItem.ItemId || fallbackItem.Id : ''); 
            this.showcaseModal.data = fallbackItem || { Name: '加载中...' }; 
            this.showcaseModal.open = true; 
            this.showcaseModal.isLoading = true; 
            document.body.style.overflow = 'hidden'; 
            try { 
                const res = await fetch(`/api/requests/item_info?item_id=${finalId}`); 
                if(res.ok) { 
                    const data = await res.json(); 
                    if (data.status === 'success') {
                        // 核心修复：合并数据，防止覆盖掉已有字段
                        this.showcaseModal.data = { ...fallbackItem, ...data.data }; 
                    }
                } 
            } catch(e) {} finally { this.showcaseModal.isLoading = false; } 
        },
       closeShowcaseModal() { this.showcaseModal.open = false; document.body.style.overflow = ''; },
        openQueueModal(tab) { this.queueModal.activeTab = tab; this.queueModal.open = true; document.body.style.overflow = 'hidden'; if(tab === 'request') this.loadQueue(); else this.loadMyFeedback(); },
        closeQueueModal() { this.queueModal.open = false; document.body.style.overflow = ''; },

        async submitRequest(mode = 'wish') { 
            if (mode !== 'quick' && this.activeItem.media_type === 'movie' && this.activeItem.local_status === 2) return; 
            if (mode === 'quick' && (!this.quickImport.shareUrl.trim() || (this.activeItem.media_type === 'tv' && this.selectedSeasons.length < 1))) {
                this.showToast('请填写 115 分享链接；剧集至少选择一季', 'error'); return;
            }
            if (mode === 'quick' && this.activeItem.media_type === 'tv' && this.quickImport.scope === 'episode' && (!Number.isInteger(Number(this.quickImport.episode)) || Number(this.quickImport.episode) < 1 || Number(this.quickImport.episode) > 1000)) {
                this.showToast('请填写有效集数', 'error'); return;
            }
            this.isSubmitting = true; 
            const seasons = this.activeItem.media_type === 'tv' ? this.selectedSeasons.map(Number).filter(s => s > 0) : [0]; 
            if (this.activeItem.media_type === 'tv' && seasons.length === 0) { 
                this.showToast('❌ 请至少选择一季', 'error'); 
                this.isSubmitting = false; 
                return; 
            } 
            const payload = { 
                tmdb_id: this.activeItem.tmdb_id, 
                media_type: this.activeItem.media_type, 
                title: this.activeItem.title, 
                year: this.activeItem.year, 
                poster_path: this.activeItem.poster_path, 
                overview: this.activeItem.overview, 
                seasons: seasons 
            }; 
            if (mode === 'quick') Object.assign(payload, { share_url: this.quickImport.shareUrl.trim(), quick_scope: this.activeItem.media_type === 'movie' ? 'movie' : this.quickImport.scope, episodes: this.quickImport.scope === 'episode' && this.activeItem.media_type === 'tv' ? [Number(this.quickImport.episode)] : [] });
            try { 
                const res = await fetch(mode === 'quick' ? '/api/requests/quick-transfer' : '/api/requests/submit', { 
                    method: 'POST', 
                    headers: { 'Content-Type': 'application/json' }, 
                    body: JSON.stringify(payload) 
                }); 
                const text = await res.text(); 
                let data = {}; 
                try { 
                    data = JSON.parse(text); 
                } catch(e) { 
                    data = { message: text }; 
                }
                
                // 检测账号是否被删除
                if (data.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    this.isLoaded = true;
                    return;
                }
                
                if (res.ok && data.status === 'success') { 
                    this.showToast('✅ ' + (data.message || '心愿已发送！')); 
                    this.closeModal(); 
                    this.openQueueModal('request'); 
                } else { 
                    this.showToast('❌ ' + (data.message || data.detail || '提交异常'), 'error'); 
                } 
            } catch (e) { 
                this.showToast('网络异常', 'error'); 
            } finally { 
                this.isSubmitting = false; 
            } 
        },
        openFeedbackModal(itemName, posterPath = '') { this.feedbackModal.itemName = itemName; this.feedbackModal.posterPath = posterPath; this.feedbackModal.issueType = '缺少字幕'; this.feedbackModal.desc = ''; this.feedbackModal.open = true; if(this.isModalOpen) this.closeModal(); if(this.showcaseModal.open) this.closeShowcaseModal(); },
        async submitFeedback() { 
            this.isFeedbackSubmitting = true; 
            try { 
                const res = await fetch('/api/requests/feedback/submit', { 
                    method: 'POST', 
                    headers: { 'Content-Type': 'application/json' }, 
                    body: JSON.stringify({ 
                        item_name: this.feedbackModal.itemName, 
                        issue_type: this.feedbackModal.issueType, 
                        description: this.feedbackModal.desc, 
                        poster_path: this.feedbackModal.posterPath 
                    }) 
                }); 
                const text = await res.text(); 
                let data = {}; 
                try { 
                    data = JSON.parse(text); 
                } catch(e) { 
                    data = { message: text }; 
                }
                
                // 检测账号是否被删除
                if (data.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    this.isLoaded = true;
                    return;
                }
                
                if (res.ok && (data.status === 'success' || !data.detail)) { 
                    this.showToast(data.message || '反馈成功'); 
                    this.feedbackModal.open = false; 
                    this.openQueueModal('feedback'); 
                } else { 
                    this.showToast(data.message || data.detail || '报错失败', 'error'); 
                } 
            } catch(e) { 
                this.showToast('网络错误', 'error'); 
            } finally { 
                this.isFeedbackSubmitting = false; 
            } 
        },
        async searchMedia() { 
// EP code-search start
            // 编号形态（SSIS-001 / abc_123 / 200GANA-3270 / FC2-1192061）→ 走 MOMO 番号搜索；
            // 其余仍走 TMDB。
            // ⚠️ v8：必须与后端 CODE_RE 保持一致（允许数字开头的素人号），
            //    否则前端会把这批番号丢给 TMDB 标题搜索，后端闸门根本轮不到。
            if (/^[A-Za-z0-9]{2,10}[-_]\d{2,7}$/.test(this.searchQuery.trim())) return this.codeSearch();
            // EP code-search end

            const query = this.searchQuery.trim();
            if (!query) { this.clearSearchResults(); return; }
            const sequence = ++this.searchSequence;
            this.codeResult = null;
            this.isCodeSearching = false;
            this.searchResults = [];
            this.isSearching = true;
            if (this.currentTab !== 'request') this.currentTab = 'request'; 
            window.scrollTo(0, 0); 
            try { 
                const res = await fetch(`/api/requests/search?query=${encodeURIComponent(query)}`);
                const data = await res.json();
                // Both search types share a sequence so late responses cannot restore old results.
                if (sequence !== this.searchSequence) return;
                
                // 检测账号是否被删除
                if (data.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    this.isLoaded = true;
                    return;
                }
                
                if (data.status === 'success') { 
                    this.searchResults = Array.isArray(data.data) ? data.data : (Array.isArray(data.items) ? data.items : []); 
                    if (this.searchResults.length === 0) this.showToast('未找到结果', 'error'); 
                } else {
                    this.showToast(data.message || '搜索失败，请重试', 'error');
                } 
            } catch (e) {
                if (sequence === this.searchSequence) this.showToast('网络错误', 'error');
            } finally {
                if (sequence === this.searchSequence) this.isSearching = false;
            }
        },

// EP code-search start
        async codeSearch() {
            const code = this.searchQuery.trim().toUpperCase().replace(/_/g, '-');
            if (!code) return;
            const sequence = ++this.searchSequence;
            if (this.currentTab !== 'request') this.currentTab = 'request';
            this.isSearching = false;
            this.isCodeSearching = true;
            this.codeResult = null;
            this.searchResults = [];
            window.scrollTo(0, 0);
            try {
                const res = await fetch(`/api/requests/code-search?code=${encodeURIComponent(code)}&limit=10`);
                const data = await res.json();
                if (sequence !== this.searchSequence) return;
                if (data.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    return;
                }
                if (data.status === 'success') {
                    this.codeResult = data;
                    if (!data.data?.movie) this.showToast('未找到该编号的影片信息', 'error');
                } else {
                    this.showToast(data.message || '编号搜索失败', 'error');
                }
            } catch (e) {
                if (sequence === this.searchSequence) this.showToast('网络错误', 'error');
            } finally {
                if (sequence === this.searchSequence) this.isCodeSearching = false;
            }
        },

        // 只读报价：刷新「当前积分」用（比如刚在别处赚了分）
        async loadUnlockState() {
            const d = this.codeResult?.data;
            if (!d) return;
            try {
                const res = await fetch(`/api/requests/code-search/unlock-state?code=${encodeURIComponent(d.code || '')}`);
                if (res.status === 401) { this.showToast('请先登录', 'error'); return; }
                const out = await res.json();
                if (out.status === 'success') {
                    d.unlocked = out.data.unlocked;
                    d.unlock_cost = out.data.cost;
                    d.balance = out.data.balance;
                }
            } catch (e) {
                this.showToast('刷新失败', 'error');
            }
        },

        // 扣积分解锁磁力链。成功后重新拉一次搜索结果 —— 服务端这才会吐出 magnets
        async unlockMagnets() {
            const d = this.codeResult?.data;
            if (!d || this.unlockBusy) return;
            this.unlockBusy = true;
            try {
                const res = await fetch('/api/requests/code-search/unlock', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ code: d.code, movie_id: d.movie?.id || '', title: d.movie?.title || '' })
                });
                if (res.status === 401) { this.showToast('请先登录', 'error'); return; }
                const out = await res.json();
                if (out.status === 'success') {
                    const cost = out.data?.cost || 0;
                    this.showToast(out.data?.already ? '这个编号之前就解锁过了'
                                                     : (cost ? `已解锁，扣 ${cost} 积分` : '已解锁'), 'success');
                    await this.codeSearch();
                } else {
                    if (out.data) {
                        if (out.data.balance !== undefined) d.balance = out.data.balance;
                        if (out.data.cost !== undefined) d.unlock_cost = out.data.cost;
                    }
                    this.showToast(out.message || '解锁失败', 'error');
                }
            } catch (e) {
                this.showToast('网络错误', 'error');
            } finally {
                this.unlockBusy = false;
            }
        },

        // 一键入库：本站只做校验与转发，真正推送由 MOMO（CloudDrive2 → 115）执行
        async pushMagnet(m) {
            const d = this.codeResult?.data;
            if (!d) {
                this.showToast('请先搜索一个番号', 'error');
                return;
            }
            const magnetUrl = String(m?.magnet || '').trim();
            const hash = String(m?.hash || '').trim();
            if (!hash && !magnetUrl) {
                this.showToast('这条资源缺少磁力信息，请刷新后重试', 'error');
                return;
            }
            const busyKey = hash || magnetUrl;
            if (this.pushBusy[busyKey]) return;
            this.pushBusy = Object.assign({}, this.pushBusy, { [busyKey]: true });
            try {
                const res = await fetch('/api/requests/code-search/push', {
                    method: 'POST',
                    credentials: 'same-origin',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ code: d.code, hash, magnet_url: magnetUrl, title: m.name || '' })
                });
                if (res.status === 401) {
                    this.isLoggedIn = false;
                    this.showToast('登录已失效，请重新登录后重试', 'error');
                    return;
                }
                let out;
                try {
                    out = await res.json();
                } catch (_) {
                    out = { status: 'error', message: '请求失败（HTTP ' + res.status + '）' };
                }
                if (out.status === 'success') {
                    const dir = (out.data?.save_path || '').split('/').filter(Boolean).pop() || '默认目录';
                    this.showToast(out.data?.already_exists
                        ? '115 里已经有这条了（' + dir + '）'
                        : '已推送 ' + d.code + ' 到 CD2 → ' + dir, 'success');
                } else {
                    this.showToast(out.message || '入库失败', 'error');
                }
            } catch (e) {
                this.showToast('网络错误，请稍后重试', 'error');
            } finally {
                const next = Object.assign({}, this.pushBusy);
                delete next[busyKey];
                this.pushBusy = next;
            }
        },

        // Keep the button state keyed exactly the same way as pushMagnet().
        // Using the raw m.hash expression in the template left stale disabled
        // attributes on cards after Alpine re-rendered the resource list.
        isPushBusy(m) {
            const key = String(m?.hash || m?.magnet || '').trim();
            return Boolean(key && this.pushBusy?.[key]);
        },

        copyMagnet(m) {
            if (!m?.magnet) return;
            navigator.clipboard?.writeText(m.magnet).then(
                () => this.showToast('磁力链已复制', 'success'),
                () => this.showToast('复制失败', 'error')
            );
        },

        // 封面走**站内同源代理** —— 直连 JavDB 的 CDN 会被 Cloudflare 按 UA 拦成 403，
        // 且不同设备/网络的可达性差异很大。代理后与客户端网络无关。
        coverSrc() {
            const d = this.codeResult?.data;
            if (!d?.movie?.cover_url) return '/static/img/logo-app-2.png';
            return '/api/requests/code-search/cover?code=' + encodeURIComponent(d.code || '');
        },

        // 代理也拿不到时退回占位图，避免一直显示裂图（打一次标记防死循环）
        coverFallback(ev) {
            const el = ev?.target;
            if (el && !el.dataset.coverFb) {
                el.dataset.coverFb = '1';
                el.src = '/static/img/logo-app-2.png';
            }
        },

        // 番号级「115 画质」徽标。数据来自 115 索引（cms-online.db），**不是** MOMO。
        // 与标题行那个「Emby 可看」是两个不同口径，别混：
        //   「Emby 可看」= MOMO 的 in_emby，已经进了 Emby、能直接播
        //   「115 有」   = 云盘索引里有这个番号的资源（**不代表** Emby 能看）
        // 实测：115 有 8177 个番号，Emby 真能播的只有 158 个。
        libraryBadges() {
            const lib = this.codeResult?.data?.library;
            if (!lib?.in_library) return [];
            const out = [];
            if (lib.resolution === '4K') {
                out.push({ text: '4K', cls: 'bg-amber-500', title: '115 云盘里是 4K 版本' });
            } else if (lib.resolution) {
                out.push({ text: lib.resolution, cls: 'bg-slate-400',
                           title: lib.resolution_assumed
                               ? '文件名未标注分辨率，按 1080p 片源推断'
                               : '文件名标注的分辨率' });
            }
            if (lib.cnsub) {
                out.push({ text: lib.cnsub, cls: 'bg-emerald-500', title: '含中文字幕' });
            }
            if (lib.size_gb) {
                out.push({ text: lib.size_gb.toFixed(2) + ' GB', cls: 'bg-slate-500',
                           title: (lib.file || '') +
                                  (lib.files > 1 ? '（云盘里共 ' + lib.files + ' 个文件，取最大）' : '') });
            }
            return out;
        },
        // EP code-search end

        async loadProfileStats() {
            if (!this.userId) return;
            this.isStatsLoading = true;
            
            // 🔥 先加载积分数据（优先级高）
            this.loadPointsData();
            
            try {
                const [stats, badges, trendDay, trendWeek, trendMonth] = await Promise.all([
                    fetch(`/api/stats/user_details?user_id=${this.userId}`).then(r => r.json()),
                    fetch(`/api/stats/badges?user_id=${this.userId}`).then(r => r.json()),
                    fetch(`/api/stats/trend?dimension=day&user_id=${this.userId}`).then(r => r.json()),
                    fetch(`/api/stats/trend?dimension=week&user_id=${this.userId}`).then(r => r.json()),
                    fetch(`/api/stats/trend?dimension=month&user_id=${this.userId}`).then(r => r.json())
                ]);
                if (stats.status === 'success') this.userStats = stats.data;
                if (badges.status === 'success') this.userBadges = badges.data;
                this.trendDataCache = {
                    day: trendDay.status === 'success' ? trendDay.data : {},
                    week: trendWeek.status === 'success' ? trendWeek.data : {},
                    month: trendMonth.status === 'success' ? trendMonth.data : {}
                };
                this.userTrend = this.trendDataCache[this.trendDimension] || {};
                this.statsLoaded = true;
                this.renderCharts();
            } catch(e) {
                console.log('加载画像失败:', e);
            }
            this.isStatsLoading = false;
        },
        
        // 🔥 加载积分数据
        async loadPointsData() {
            if (!this.isLoggedIn) return;
            this.isLoadingPoints = true;
            try {
                const res = await fetch('/api/user/points/info');
                const data = await res.json();
                if (data.status === 'success') {
                    this.points = data.data.points || 0;
                    this.points = data.data.points || 0;
                    this.hasCheckedIn = data.data.has_checked_in || false;
                    const config = data.data.config || {};
                    const min = parseInt(config.checkin_min) || 10;
                    const max = parseInt(config.checkin_max) || 30;
                    this.checkinReward = Math.floor((min + max) / 2);
                    this.isLoadingPoints = false;
                }
            } catch(e) {
                console.log('加载积分失败:', e);
            }
            this.isLoadingPoints = false;
        },
        
        // 🔥 签到方法
        async checkIn(e) {
            if (this.hasCheckedIn || this.isCheckingIn) return;
            this.isCheckingIn = true;
            try {
                const res = await fetch('/api/user/points/checkin', { method: 'POST' });
                const data = await res.json();
                if (data.status === 'success') {
                    this.hasCheckedIn = true;
                    this.checkinReward = data.reward || 0;
                    this.points = data.balance || (this.points + this.checkinReward);
                    this.showRewardBubble = true;
                    setTimeout(() => this.showRewardBubble = false, 3000);
                    this.showToast(`签到成功！获得 ${this.checkinReward} 积分`, 'success');
                } else {
                    this.showToast(data.message || '签到失败', 'error');
                }
            } catch(e) {
                this.showToast('签到失败', 'error');
            }
            this.isCheckingIn = false;
        },
        
        // 🔥 初始化积分（用于 tab_profile.html）

        renderTrendChart() {
            try {
                if (!window.Chart) return;
                const trendData = this.userTrend || {};
                if (Object.keys(trendData).length === 0) return;
                const canvas = document.getElementById('profileTrendChart');
                if (!canvas) return;
                const isDark = this.isDarkMode; const textColor = isDark ? '#a1a1aa' : '#64748b';
                const dim = this.trendDimension;
                const labels = Object.keys(trendData).map(k => {
                    if (dim === 'week') { const parts = k.split('-'); return 'W' + parts[1]; }
                    if (dim === 'month') { return k.substring(5).replace(/^0/, '') + '月'; }
                    return k.substring(5);
                });
                const values = Object.values(trendData).map(v => parseFloat((v / 3600).toFixed(1)));
                const barColor = isDark ? '#38bdf8' : '#0ea5e9';

                if (_charts.trend) {
                    // 已有图表 → 只更新数据，不动 options
                    const chart = _charts.trend;
                    chart.data.labels = labels;
                    chart.data.datasets[0].data = values;
                    chart.data.datasets[0].backgroundColor = barColor;
                    chart.update('none');
                } else {
                    // 首次创建
                    _charts.trend = new Chart(canvas.getContext('2d'), {
                        type: 'bar',
                        data: { labels, datasets: [{ data: values, backgroundColor: barColor, borderRadius: 6, borderSkipped: false }] },
                        options: {
                            responsive: true, maintainAspectRatio: false,
                            plugins: { legend: { display: false }, tooltip: { callbacks: { label: (c) => c.raw + ' 小时' } } },
                            scales: {
                                x: { grid: { display: false }, ticks: { color: textColor, maxTicksLimit: 8, font: { size: 9 } } },
                                y: { grid: { color: isDark ? 'rgba(255,255,255,0.05)' : 'rgba(0,0,0,0.05)' }, ticks: { color: textColor, font: { size: 9 }, callback: (v) => v + 'h' }, beginAtZero: true }
                            }
                        }
                    });
                }
            } catch (e) { console.error("趋势图渲染异常", e); }
        },

        renderCharts() {
            this.$nextTick(() => {
                try {
                    if (!window.Chart || !this.userStats) return;
                    const isDark = this.isDarkMode; const textColor = isDark ? '#a1a1aa' : '#64748b';
                    const macaronColors = ['#10b981', '#3b82f6', '#8b5cf6', '#6366f1', '#14b8a6', '#64748b'];
                    const warmColors = ['#f43f5e', '#f59e0b', '#ec4899', '#f97316', '#d946ef', '#64748b'];

                    const hourlyData = this.userStats.hourly || {};
                    if (document.getElementById('profileHourChart')) { if (_charts.hour) _charts.hour.destroy(); const ctx = document.getElementById('profileHourChart').getContext('2d'); let labels = [], values = []; for(let i=0; i<24; i++) { labels.push(String(i).padStart(2, '0')); values.push(hourlyData[String(i).padStart(2, '0')] || 0); } _charts.hour = new Chart(ctx, { type: 'bar', data: { labels, datasets: [{ data: values, backgroundColor: isDark ? '#818cf8' : '#6366f1', borderRadius: 4 }] }, options: { responsive: true, maintainAspectRatio: false, plugins: { legend: { display: false } }, scales: { x: { grid: { display: false }, ticks: { color: textColor, font: {size: 9} } }, y: { display: false } } } }); }

                    this.renderTrendChart();
                    
                    const devices = this.userStats.devices || [];
                    if (document.getElementById('profileDeviceChart') && devices.length > 0) {
                        if (_charts.device) _charts.device.destroy(); const ctx = document.getElementById('profileDeviceChart').getContext('2d'); let labels = [], values = [], others = 0;
                        devices.forEach((d, i) => { let name = d.Device || d.device || d.name || d.Client || '未知'; let val = d.Plays || d.count || 0; if(i<4){ labels.push(name); values.push(val); } else { others += val; } });
                        if(others > 0){ labels.push('其他'); values.push(others); }
                        _charts.device = new Chart(ctx, { type: 'doughnut', data: { labels, datasets: [{ data: values, backgroundColor: macaronColors, borderWidth: 2, borderColor: isDark ? '#000' : '#fff' }] }, options: { responsive: true, maintainAspectRatio: false, cutout: '65%', plugins: { legend: { position: 'right', labels: { boxWidth: 6, font: {size: 9}, color: textColor } } } } });
                    }
                    
                    const clients = this.userStats.clients || [];
                    if (document.getElementById('profileClientChart') && clients.length > 0) {
                        if (_charts.client) _charts.client.destroy(); const ctx = document.getElementById('profileClientChart').getContext('2d'); let labels = [], values = [], others = 0;
                        clients.forEach((c, i) => { let name = c.Client || c.client || c.name || '未知'; let val = c.Plays || c.count || 0; if(i<4){ labels.push(name); values.push(val); } else { others += val; } });
                        if(others > 0){ labels.push('其他'); values.push(others); }
                        _charts.client = new Chart(ctx, { type: 'doughnut', data: { labels, datasets: [{ data: values, backgroundColor: warmColors, borderWidth: 2, borderColor: isDark ? '#000' : '#fff' }] }, options: { responsive: true, maintainAspectRatio: false, cutout: '65%', plugins: { legend: { position: 'right', labels: { boxWidth: 6, font: {size: 9}, color: textColor } } } } });
                    }
                } catch (e) { console.error("图表数据异常保护", e); }
            });
        },

        switchTrendDimension(dim) {
            this.trendDimension = dim;
            this.userTrend = this.trendDataCache[dim] || {};
            this.renderTrendChart();
        },

        getTrendSummary() {
            const data = this.userTrend || {};
            const values = Object.values(data).map(v => v / 3600);
            if (values.length === 0) return { total: 0, avg: 0, peak: 0 };
            const total = values.reduce((a, b) => a + b, 0);
            const dim = this.trendDimension;
            const divisor = dim === 'week' ? values.length : dim === 'month' ? values.length : values.length;
            return {
                total: total >= 100 ? Math.round(total) : parseFloat(total.toFixed(1)),
                avg: parseFloat((total / divisor).toFixed(1)),
                peak: parseFloat(Math.max(...values).toFixed(1))
            };
        },

        getMoviePct() { if (!this.userStats || !this.userStats.preference) return 50; const pref = this.userStats.preference; const total = pref.movie_plays + pref.episode_plays; if (total === 0) return 50; return Math.round((pref.movie_plays / total) * 100); },
        getPrefText() { const pct = this.getMoviePct(); if (pct === 50 && (!this.userStats || this.userStats.overview.total_plays === 0)) return "尚无观看记录，探索中..."; if (pct > 70) return "「沉浸长片爱好者，偏爱电影的光影」"; if (pct < 30) return "「剧情连贯控，追剧是最大乐趣」"; return "「雨露均沾，电影与剧集我全都要」"; },
        
        // 🔥 修复3：补上丢失的“全选/全消”函数引擎
        toggleSelectAllSeasons() {
            const availableSeasons = this.tvSeasons.map(s => s.season_number);
            if (this.selectedSeasons.length === availableSeasons.length && availableSeasons.length > 0) {
                this.selectedSeasons = []; // 已经全选了，就执行全消
            } else {
                this.selectedSeasons = availableSeasons;
            }
        },

        async openModal(item) { this.quickImport = { open: false, shareUrl: '', scope: 'season', episode: '' }; this.activeItem = item; this.isModalOpen = true; this.tvSeasons = []; this.selectedSeasons = []; document.body.style.overflow = 'hidden'; if (item.media_type === 'tv') { this.isLoadingSeasons = true; try { const res = await fetch(`/api/requests/tv/${item.tmdb_id}`); const data = await res.json(); if (data.status === 'success') { this.tvSeasons = data.seasons; if (this.tvSeasons.some(s => s.exists_locally)) this.activeItem.local_status = 2; } } catch (e) {} this.isLoadingSeasons = false; } else if (item.media_type === 'movie') { this.isCheckingLocal = true; try { const res = await fetch(`/api/requests/check/movie/${item.tmdb_id}`); const data = await res.json(); if (data.status === 'success' && data.exists) this.activeItem.local_status = 2; } catch(e) {} this.isCheckingLocal = false; } },
        closeModal() { this.isModalOpen = false; document.body.style.overflow = ''; },
        async loadQueue() { try { const res = await fetch('/api/requests/my'); const data = await res.json(); if (data.status === 'success') this.myQueue = data.data; } catch (e) {} },
        async loadMyFeedback() { try { const res = await fetch('/api/requests/feedback/my'); const data = await res.json(); if (data.status === 'success') this.myFeedbacks = data.data; } catch (e) {} },
        
        async openMyPosterStudio() { this.posterStudio.open = true; document.body.style.overflow = 'hidden'; this.setMyPosterTheme('#1a1a1a', 'white', '#eab308'); await this.setMyPosterPeriod('month'); },
        closeMyPosterStudio() { this.posterStudio.open = false; document.body.style.overflow = ''; },
        setMyPosterTheme(bg, text, hl) { const canvas = document.getElementById('my-capture-target'); if(!canvas) return; canvas.style.setProperty('--p-theme-bg', bg); canvas.style.setProperty('--p-theme-text', text); canvas.style.setProperty('--p-theme-highlight', hl); this.posterStudio.useCoverBg = false; document.getElementById('my-poster-bg-img').style.opacity = '0'; if(text === '#333') { canvas.style.setProperty('--p-theme-pill-bg', '#e5e7eb'); canvas.style.setProperty('--p-theme-pill-text', '#1f2937'); canvas.style.setProperty('--p-theme-card', 'rgba(0,0,0,0.03)'); document.getElementById('my-poster-bg-gradient').style.background = 'transparent'; document.getElementById('my-p-footer').style.color = 'rgba(0,0,0,0.3)'; } else { canvas.style.setProperty('--p-theme-pill-bg', 'rgba(255,255,255,0.15)'); canvas.style.setProperty('--p-theme-pill-text', 'white'); canvas.style.setProperty('--p-theme-card', 'rgba(255,255,255,0.08)'); document.getElementById('my-poster-bg-gradient').style.background = 'linear-gradient(to bottom, rgba(0,0,0,0.1), rgba(0,0,0,0.5))'; document.getElementById('my-p-footer').style.color = 'rgba(255,255,255,0.4)'; } },
        toggleMyCoverBg() { this.posterStudio.useCoverBg = !this.posterStudio.useCoverBg; const bgImg = document.getElementById('my-poster-bg-img'); const canvas = document.getElementById('my-capture-target'); if(!this.posterStudio.useCoverBg) { bgImg.style.opacity = '0'; if(canvas.style.getPropertyValue('--p-theme-text') === '#333') document.getElementById('my-poster-bg-gradient').style.background = 'transparent'; else document.getElementById('my-poster-bg-gradient').style.background = 'linear-gradient(to bottom, rgba(0,0,0,0.1), rgba(0,0,0,0.5))'; } else { bgImg.style.opacity = '1'; canvas.style.setProperty('--p-theme-card', 'rgba(255,255,255,0.08)'); canvas.style.setProperty('--p-theme-pill-bg', 'rgba(255,255,255,0.15)'); canvas.style.setProperty('--p-theme-pill-text', 'white'); canvas.style.setProperty('--p-theme-text', 'white'); document.getElementById('my-poster-bg-gradient').style.background = 'linear-gradient(to bottom, rgba(0,0,0,0.1) 0%, rgba(0,0,0,0.8) 100%)'; document.getElementById('my-p-footer').style.color = 'rgba(255,255,255,0.5)'; if(this.posterStudio.top1BgBase64) bgImg.style.backgroundImage = `url('${this.posterStudio.top1BgBase64}')`; } },
        async setMyPosterPeriod(period) { this.posterStudio.period = period; const now = new Date(); const y = now.getFullYear(); const m = now.getMonth() + 1; if (period === 'year') this.posterStudio.periodLabel = `${y} 年度观影报告`; else if (period === 'month') this.posterStudio.periodLabel = `${y}年${m}月 观影报告`; else if (period === 'week') { const day = now.getDay() || 7; const start = new Date(now); start.setDate(now.getDate() - day + 1); const end = new Date(now); end.setDate(now.getDate() - day + 7); this.posterStudio.periodLabel = `${start.getMonth()+1}/${start.getDate()} - ${end.getMonth()+1}/${end.getDate()} 周报`; } else this.posterStudio.periodLabel = '历史全量 观影报告'; await this.loadMyPosterData(); },
        async loadMyPosterData() { this.posterStudio.isLoading = true; try { const avatarEl = document.getElementById('my-p-avatar'); const avatarUrl = `/api/proxy/user_image/${encodeURIComponent(this.userId)}`; const b64Avatar = await toBase64(avatarUrl); if (this.userId && avatarEl) { avatarEl.style.backgroundImage = `url("${b64Avatar || avatarUrl}")`; avatarEl.innerHTML = ''; } const res = await fetch(`/api/stats/poster_data?user_id=${this.userId}&period=${this.posterStudio.period}`); const json = await res.json(); const data = json.data; if (data && Array.isArray(data.top_list)) data.top_list = [...data.top_list].sort((a,b) => (Number(b?.Duration) || 0) - (Number(a?.Duration) || 0)); this.posterStudio.data = data; this.posterStudio.top1BgBase64 = null; if (data.plays > 0) { const list = data.top_list; const renderRank = async (rank, idx) => { if(list[idx]) { const realImg = document.getElementById(`my-rank${rank}-img`); if(!realImg) return; realImg.removeAttribute('data-fallback-done'); const poster = list[idx]; const b64 = await toBase64(poster.smart_poster || `/api/proxy/smart_image?item_id=${poster.PosterId || poster.ItemId}&name=${encodeURIComponent(poster.ItemName)}&type=Primary`); if(b64) { realImg.src = b64; realImg.style.objectFit = "cover"; realImg.style.padding = "0"; if(rank === 1) { this.posterStudio.top1BgBase64 = await applyPhysicalBlur(b64); if(this.posterStudio.useCoverBg) document.getElementById('my-poster-bg-img').style.backgroundImage = `url('${this.posterStudio.top1BgBase64}')`; } } else { window.fallbackReportPoster(realImg, list[idx].ItemName); } } }; await Promise.all([renderRank(1, 0), renderRank(2, 1), renderRank(3, 2)]); const smPromises = []; const max = Math.min(list.length, 10); for(let i=3; i<max; i++) { smPromises.push((async () => { const poster = list[i]; const b64 = await toBase64(poster.smart_poster || `/api/proxy/smart_image?item_id=${poster.PosterId || poster.ItemId}&name=${encodeURIComponent(poster.ItemName)}&type=Primary`); const imgEl = document.getElementById(`my-sm-img-${i-3}`); if(imgEl) { if(b64) { imgEl.src = b64; imgEl.style.objectFit = "cover"; } else window.fallbackReportPoster(imgEl, list[i].ItemName); } })()); } await Promise.all(smPromises); const area = document.getElementById('my-mood-area'); if(area) { area.innerHTML = ''; let html = ''; const mood = data.mood_data; if(mood) { if(mood.genres && mood.genres.length > 0) { const iconMap = {'剧情': '🎬', '喜剧': '😂', '动作': '⚔️', '科幻': '🛸', '悬疑': '🕵️‍♂️', '爱情': '❤️', '动画': '🦄', '恐怖': '👻', '犯罪': '🔪'}; let tagsHtml = ''; mood.genres.forEach(g => tagsHtml += `<div class="my-mood-tag-pill"><span>${iconMap[g]||'🏷️'}</span> <span>${g}</span></div>`); html += `<div class="my-mood-card"><div class="my-mood-title">观影基因重组</div><div class="my-mood-tags-container">${tagsHtml}</div></div>`; } if(mood.binge_day) { const bingeHours = Number(mood.binge_day.hours) || 0; const bingePct = Math.max(4, Math.min(100, (bingeHours / 24) * 100)).toFixed(1); html += `<div class="my-mood-card my-mood-card--binge"><div class="my-mood-binge-head"><div><div class="my-mood-binge-kicker">BINGE PEAK</div><div class="my-mood-title">极度沉迷时刻</div></div><div class="my-mood-binge-icon">🔥</div></div><div class="my-mood-binge-grid"><div class="my-mood-binge-stat"><div class="my-mood-binge-value">${mood.binge_day.date}</div><div class="my-mood-binge-label">这一天最疯狂</div></div><div class="my-mood-binge-sep"></div><div class="my-mood-binge-stat my-mood-binge-stat--accent"><div class="my-mood-binge-value">${mood.binge_day.hours} <span>H</span></div><div class="my-mood-binge-label">一口气看了</div></div></div><div class="my-mood-binge-track"><span style="width:${bingePct}%"></span></div><div class="my-mood-binge-foot"><span>单日沉浸强度</span><span>${bingePct}%</span></div></div>`; } if(mood.late_night) html += `<div class="my-mood-card"><div class="my-mood-title">深夜刺客出没</div><div class="my-mood-data-container"><div class="my-mood-data-box" style="flex:1;"><div class="my-mood-data-val">凌晨 ${mood.late_night.time}</div><div class="my-mood-data-sub">正在看: ${mood.late_night.name}</div></div></div></div>`; } area.innerHTML = html; } } this.$nextTick(() => { const wrapper = document.getElementById('my-poster-preview-area'); const scaleWrapper = document.getElementById('my-scale-wrapper'); if(wrapper && scaleWrapper) { const scale = Math.min((wrapper.clientWidth - 40) / 400, 1); scaleWrapper.style.transform = `scale(${scale})`; } }); } catch(e) {} this.posterStudio.isLoading = false; },
        async saveMyPoster() {
            if (this.posterStudio.isSaving) return;
            this.posterStudio.isSaving = true;
            const source = document.getElementById('my-capture-target');
            const scaleWrapper = document.getElementById('my-scale-wrapper');
            const previewArea = document.getElementById('my-poster-preview-area');
            const oldTransform = scaleWrapper?.style.transform || '';
            const oldTransition = scaleWrapper?.style.transition || '';
            const oldScrollTop = previewArea?.scrollTop || 0;
            try {
                if (!source || typeof html2canvas !== 'function') throw new Error('Poster canvas is unavailable');

                const avatarEl = source.querySelector('#my-p-avatar');
                if (this.userId && avatarEl) {
                    const avatarUrl = `/api/proxy/user_image/${encodeURIComponent(this.userId)}`;
                    const avatarData = await toBase64(avatarUrl);
                    const avatarSource = avatarData || avatarUrl;
                    avatarEl.style.backgroundImage = `url("${avatarSource}")`;
                    await new Promise(resolve => {
                        const image = new Image();
                        const done = () => resolve();
                        image.addEventListener('load', done, { once: true });
                        image.addEventListener('error', done, { once: true });
                        setTimeout(done, 3000);
                        image.src = avatarSource;
                    });
                }

                if (document.fonts?.ready) await document.fonts.ready;
                const images = Array.from(source.querySelectorAll('img'));
                await Promise.all(images.map(img => {
                    if (img.complete) return img.decode?.().catch(() => {}) || Promise.resolve();
                    return new Promise(resolve => {
                        const done = () => resolve();
                        img.addEventListener('load', done, { once: true });
                        img.addEventListener('error', done, { once: true });
                        setTimeout(done, 4000);
                    });
                }));

                source.classList.add('is-exporting');
                if (scaleWrapper) {
                    scaleWrapper.style.transition = 'none';
                    scaleWrapper.style.transform = 'none';
                }
                if (previewArea) previewArea.scrollTop = 0;
                await new Promise(resolve => requestAnimationFrame(() => requestAnimationFrame(resolve)));

                const width = Math.max(400, Math.round(source.offsetWidth || 400));
                const height = Math.max(1, Math.ceil(source.scrollHeight || source.offsetHeight));
                const sourceBackground = getComputedStyle(source).backgroundColor;
                const sourceBg = source.querySelector('#my-poster-bg-img');
                const hideBackground = sourceBg && Number.parseFloat(getComputedStyle(sourceBg).opacity || '0') <= 0.01;

                const canvas = await html2canvas(source, {
                    scale: 2,
                    useCORS: true,
                    allowTaint: false,
                    backgroundColor: sourceBackground && sourceBackground !== 'rgba(0, 0, 0, 0)' ? sourceBackground : '#1a1a1a',
                    logging: false,
                    width,
                    height,
                    scrollX: 0,
                    scrollY: 0,
                    windowWidth: Math.max(width, 400),
                    windowHeight: Math.max(height, 400),
                    onclone: doc => {
                        const clone = doc.getElementById('my-capture-target');
                        const cloneWrapper = doc.getElementById('my-scale-wrapper');
                        if (cloneWrapper) {
                            cloneWrapper.style.transition = 'none';
                            cloneWrapper.style.transform = 'none';
                        }
                        if (!clone) return;
                        clone.classList.add('is-exporting');
                        Object.assign(clone.style, {
                            width: `${width}px`,
                            height: 'auto',
                            minHeight: '0',
                            transform: 'none',
                            boxShadow: 'none',
                            transition: 'none'
                        });
                        if (hideBackground) {
                            const cloneBg = clone.querySelector('#my-poster-bg-img');
                            if (cloneBg) cloneBg.style.display = 'none';
                        }
                    }
                });
                const blob = await new Promise((resolve, reject) => canvas.toBlob(b => b ? resolve(b) : reject(new Error('PNG export failed')), 'image/png'));
                const objectUrl = URL.createObjectURL(blob);
                const link = document.createElement('a');
                link.download = `MediaHub_${this.userName}.png`;
                link.href = objectUrl;
                link.style.display = 'none';
                document.body.appendChild(link);
                link.click();
                link.remove();
                setTimeout(() => URL.revokeObjectURL(objectUrl), 30000);
                this.showToast('海报已保存！');
            } catch(e) {
                console.error('[MyPoster] save failed', e);
                this.showToast('生成失败', 'error');
            } finally {
                source?.classList.remove('is-exporting');
                if (scaleWrapper) {
                    scaleWrapper.style.transition = oldTransition;
                    scaleWrapper.style.transform = oldTransform;
                }
                if (previewArea) previewArea.scrollTop = oldScrollTop;
                this.posterStudio.isSaving = false;
            }
        },

        async loadUserMessages() {
            if (!this.isLoggedIn) return;
            try {
                // 同时加载消息和禁言状态
                const [msgRes, muteRes] = await Promise.all([
                    fetch('/api/user/messages'),
                    fetch('/api/user/mute_status')
                ]);
                const msgData = await msgRes.json();
                const muteData = await muteRes.json();
                
                // 检测账号是否被删除
                if (msgData.account_deleted || muteData.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    this.isLoaded = true;
                    return;
                }
                
                if (msgData.status === 'success') {
                    this.userMessages = msgData.data.messages || [];
                    this.userUnreadCount = msgData.data.unread || 0;
                    this.$nextTick(() => {
                        const list = document.getElementById('user-message-list');
                        if (list) list.scrollTop = list.scrollHeight;
                    });
                }
                
                if (muteData.status === 'success') {
                    this.userMuteInfo = muteData.data;
                }
            } catch(e) {}
        },

        // 用户消息轮询（页面不可见时暂停，节省资源）
        startUserMsgPolling() {
            this.stopUserMsgPolling();
            const poll = async () => {
                if (!this.msgModalOpen || !this.isLoggedIn) return;
                if (document.visibilityState === 'visible' && navigator.onLine) {
                    await this.loadUserMessages();
                }
                if (this.msgModalOpen && this.isLoggedIn) {
                    this._msgPollInterval = setTimeout(poll, 5000);
                }
            };
            this._msgPollInterval = setTimeout(poll, 5000);
        },

        stopUserMsgPolling() {
            if (this._msgPollInterval) {
                clearTimeout(this._msgPollInterval);
                this._msgPollInterval = null;
            }
        },

        // 🔥 打开消息弹窗
        openMsgModal() {
            this.msgModalOpen = true;
            this.loadUserMessages();
            this.startUserMsgPolling();
        },

        // 🔥 关闭消息弹窗
        closeMsgModal() {
            this.msgModalOpen = false;
            this.stopUserMsgPolling();
        },

        async sendUserMessage() {
            // 检查是否被禁言
            if (this.userMuteInfo && this.userMuteInfo.is_muted) {
                let msg = '您已被禁言，无法发送消息';
                if (this.userMuteInfo.reason) msg += `\n原因：${this.userMuteInfo.reason}`;
                if (this.userMuteInfo.until) msg += `\n解禁时间：${this.formatMuteUntil(this.userMuteInfo.until)}`;
                else msg += '\n禁言状态：永久';
                this.showToast(msg, 'error');
                return;
            }
            
            if (!this.userNewMessage.trim() || this.userSending) return;
            this.userSending = true;
            try {
                const res = await fetch('/api/user/messages/send', {
                    method: 'POST',
                    headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify({ content: this.userNewMessage.trim() })
                });
                const data = await res.json();
                
                // 检测账号是否被删除
                if (data.account_deleted) {
                    this.showToast('账号已被删除，请重新登录', 'error');
                    this.isLoggedIn = false;
                    sessionStorage.setItem('account_deleted_redirect', 'true');
                    try { await fetch('/api/requests/logout', { method: 'POST' }); } catch(e) {}
                    this.isLoaded = true;
                    return;
                }
                
                if (data.status === 'success') {
                    this.userNewMessage = '';
                    await this.loadUserMessages();
                } else {
                    this.showToast(data.message || '发送失败', 'error');
                }
            } catch(e) {
                this.showToast('网络错误', 'error');
            }
            this.userSending = false;
        },

        formatMuteUntil(dateStr) {
            if (!dateStr) return '';
            const date = new Date(dateStr);
            return date.toLocaleDateString('zh-CN', { year: 'numeric', month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' });
        },

        formatUserMsgTime(timeStr) {
            if (!timeStr) return '';
            const date = new Date(timeStr);
            const now = new Date();
            const isToday = date.toDateString() === now.toDateString();
            if (isToday) {
                return date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
            } else {
                return date.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' });
            }
        },

        // ==================== 公告相关 ====================
        async loadAnnouncements() {
            try {
                const res = await fetch('/api/user/announcements');
                const data = await res.json();
                if (data.status === 'success') {
                    this.announcements = data.data || [];
                    console.log('加载公告:', this.announcements.length, '条', this.announcements);
                    if (this.announcements.length > 0) {
                        // 🔥 使用 setTimeout 确保 DOM 完全渲染后再启动滚动
                        setTimeout(() => this.startAnnouncementScroll(), 100);
                        
                        // 🔥 检查是否有未读公告，自动弹出第一个未读公告
                        const unreadAnn = this.announcements.find(a => a.is_new);
                        if (unreadAnn) {
                            setTimeout(() => {
                                this.openAnnouncementDetail(unreadAnn);
                            }, 500);
                        }
                    }
                }
            } catch(e) {
                console.log('加载公告失败:', e);
            }
        },

        startAnnouncementScroll() {
            if (this.announcementScrollInterval) {
                clearInterval(this.announcementScrollInterval);
            }
            
            // 🔥 无论公告数量，都需要设置第一个公告项可见
            this.currentAnnouncementIndex = 0;
            this.updateAnnouncementVisibility();
            
            // 只有大于1条公告时才启动滚动
            if (this.announcements.length > 1) {
                this.announcementScrollInterval = setInterval(() => {
                    this.nextAnnouncement();
                }, 5000);
            }
        },

        nextAnnouncement() {
            if (this.announcements.length <= 1) return;
            this.currentAnnouncementIndex = (this.currentAnnouncementIndex + 1) % this.announcements.length;
            this.updateAnnouncementVisibility();
        },

        prevAnnouncement() {
            if (this.announcements.length <= 1) return;
            this.currentAnnouncementIndex = (this.currentAnnouncementIndex - 1 + this.announcements.length) % this.announcements.length;
            this.updateAnnouncementVisibility();
        },

        updateAnnouncementVisibility() {
            const items = document.querySelectorAll('.announcement-item');
            items.forEach((item, index) => {
                if (index === this.currentAnnouncementIndex) {
                    item.style.opacity = '1';
                    item.style.pointerEvents = 'auto';
                } else {
                    item.style.opacity = '0';
                    item.style.pointerEvents = 'none';
                }
            });
        },

        formatAnnouncementTime(timeStr) {
            if (!timeStr) return '';
            
            // 处理 SQLite 的 datetime('now','localtime') 格式
            let date;
            if (typeof timeStr === 'string') {
                // 尝试多种格式解析
                // 格式1: "2026-04-08 11:00:00" (SQLite local)
                // 格式2: "2026-04-08T11:00:00" (ISO without timezone)
                // 格式3: "2026-04-08T11:00:00+08:00" (ISO with timezone)
                if (timeStr.includes('T')) {
                    date = new Date(timeStr);
                } else {
                    // SQLite 格式，当作本地时间处理
                    date = new Date(timeStr.replace(' ', 'T'));
                }
            } else {
                date = new Date(timeStr);
            }
            
            // 检查日期是否有效
            if (isNaN(date.getTime())) {
                return timeStr;
            }
            
            const now = new Date();
            const diffMs = now.getTime() - date.getTime();
            const diffDays = Math.floor(diffMs / (1000 * 60 * 60 * 24));
            
            if (diffDays === 0) {
                return '今天';
            } else if (diffDays === 1) {
                return '昨天';
            } else if (diffDays > 0 && diffDays < 7) {
                return `${diffDays}天前`;
            } else if (diffDays < 0) {
                // 未来时间，显示日期
                return date.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' });
            } else {
                return date.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' });
            }
        },

        openAnnouncementDetail(ann) {
            this.announcementDetail.data = ann;
            this.announcementDetail.index = this.announcements.findIndex(a => a.id === ann.id);
            this.announcementDetail.show = true;
            // 增加浏览次数
            fetch(`/api/announcements/${ann.id}/view`, { method: 'POST' }).catch(() => {});
            // 🔥 标记为已读
            if (ann.is_new) {
                ann.is_new = false;
                fetch(`/api/user/announcements/${ann.id}/read`, { method: 'POST' }).catch(() => {});
            }
        },

        closeAnnouncementDetail() {
            this.announcementDetail.show = false;
            this.announcementDetail.data = null;
        },
        
        // 🔥 修复未闭合的 HTML 标签
        fixUnclosedHtmlTags(html) {
            // 自闭合标签不需要修复
            const selfClosing = new Set(['br', 'hr', 'img', 'input', 'meta', 'link', 'area', 'base', 'col', 'embed', 'param', 'source', 'track', 'wbr']);
            
            const openTags = [];
            const result = [];
            let pos = 0;
            
            // 正则匹配所有标签
            const tagPattern = /<(\/)?(\w+)([^>]*)>/gi;
            let match;
            
            while ((match = tagPattern.exec(html)) !== null) {
                // 添加标签前的文本
                result.push(html.substring(pos, match.index));
                pos = match.index + match[0].length;
                
                const isClosing = match[1] === '/';
                const tagName = match[2].toLowerCase();
                const attrs = match[3] || '';
                
                // 跳过自闭合标签
                if (selfClosing.has(tagName) || attrs.trim().endsWith('/')) {
                    result.push(match[0]);
                    continue;
                }
                
                if (isClosing) {
                    // 闭合标签
                    if (openTags.length > 0 && openTags[openTags.length - 1] === tagName) {
                        openTags.pop();
                        result.push(match[0]);
                    } else if (openTags.includes(tagName)) {
                        // 闭合所有中间的标签
                        while (openTags.length > 0 && openTags[openTags.length - 1] !== tagName) {
                            const unclosed = openTags.pop();
                            result.push(`</${unclosed}>`);
                        }
                        if (openTags.length > 0) {
                            openTags.pop();
                            result.push(match[0]);
                        }
                    } else {
                        result.push(match[0]);
                    }
                } else {
                    // 开标签
                    openTags.push(tagName);
                    result.push(match[0]);
                }
            }
            
            // 添加剩余文本
            result.push(html.substring(pos));
            
            // 闭合所有未闭合的标签
            while (openTags.length > 0) {
                const tag = openTags.pop();
                result.push(`</${tag}>`);
            }
            
            return result.join('');
        },
        
        // 🔥 获取公告纯文本预览（用于滚动条显示）
        getAnnouncementPreview(content) {
            if (!content) return '';
            // 如果是 HTML，提取纯文本
            if (content.includes('<')) {
                // 移除所有 HTML 标签
                let text = content.replace(/<[^>]*>/g, '');
                // 解码 HTML 实体
                text = text.replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&amp;/g, '&').replace(/&#039;/g, "'");
                return text.trim();
            }
            return content;
        },
        
        // 🔥 简易 Markdown 解析器
        parseMarkdown(text) {
            if (typeof text !== 'string' || !text) return '';

            // 🔥 检测是否为富文本 HTML（来自 Quill 编辑器）
            // Quill 生成的 HTML 包含特定标签如 <p>, <span>, <strong>, <em>, <u>, <s>, <a>, <h1-h3>
            const isRichHtml = text.includes('<p') || 
                               text.includes('<span') || 
                               text.includes('<strong') || 
                               text.includes('<em') || 
                               text.includes('<h1') || 
                               text.includes('<h2') || 
                               text.includes('<h3') || 
                               text.includes('ql-');
            
            // 如果是富文本 HTML，直接返回（已由 Quill 格式化）
            if (isRichHtml) {
                // 只需处理一些样式增强
                let html = text;
                // 确保链接有正确的样式
                html = html.replace(/<a([^>]*)>/gi, '<a$1 style="color:#3b82f6;text-decoration:underline" target="_blank">');
                // 🔥 修复未闭合的 HTML 标签
                html = this.fixUnclosedHtmlTags(html);
                return html;
            }
            
            // 🔥 以下是 Markdown 解析逻辑（兼容旧数据）
            if (!text) return '';
            
            // 先转义 HTML 特殊字符
            let html = text
                .replace(/&/g, '&amp;')
                .replace(/</g, '&lt;')
                .replace(/>/g, '&gt;')
                .replace(/"/g, '&quot;')
                .replace(/'/g, '&#039;');
            
            // 恢复允许的 HTML 标签
            html = html
                .replace(/&lt;b&gt;/gi, '<b>').replace(/&lt;\/b&gt;/gi, '</b>')
                .replace(/&lt;strong&gt;/gi, '<strong>').replace(/&lt;\/strong&gt;/gi, '</strong>')
                .replace(/&lt;i&gt;/gi, '<i>').replace(/&lt;\/i&gt;/gi, '</i>')
                .replace(/&lt;em&gt;/gi, '<em>').replace(/&lt;\/em&gt;/gi, '</em>')
                .replace(/&lt;u&gt;/gi, '<u>').replace(/&lt;\/u&gt;/gi, '</u>')
                .replace(/&lt;s&gt;/gi, '<s>').replace(/&lt;\/s&gt;/gi, '</s>')
                .replace(/&lt;br\s*\/?&gt;/gi, '<br>')
                .replace(/&lt;font([^&]*)&gt;/gi, '<font$1>').replace(/&lt;\/font&gt;/gi, '</font>')
                .replace(/&lt;a\s+([^&]*)&gt;/gi, '<a $1>').replace(/&lt;\/a&gt;/gi, '</a>')
                .replace(/&lt;code&gt;/gi, '<code>').replace(/&lt;\/code&gt;/gi, '</code>');
            
            // 🔥 先处理 Markdown 链接（必须在其他行内格式之前）
            html = html.replace(/\[([^\]]+)\]\(([^)]+)\)/g, '<a href="$2" style="color:#3b82f6;text-decoration:underline" target="_blank">$1</a>');
            
            // Markdown 解析（按行处理）
            const lines = html.split('\n');
            const result = [];
            let inList = false;
            let listType = '';
            
            for (let i = 0; i < lines.length; i++) {
                let line = lines[i];
                
                // 标题
                if (/^###\s+(.+)/.test(line)) {
                    line = line.replace(/^###\s+(.+)/, '<h3 style="font-size:0.95rem;font-weight:bold;margin:0.4rem 0">$1</h3>');
                } else if (/^##\s+(.+)/.test(line)) {
                    line = line.replace(/^##\s+(.+)/, '<h2 style="font-size:1rem;font-weight:bold;margin:0.4rem 0">$1</h2>');
                } else if (/^#\s+(.+)/.test(line)) {
                    line = line.replace(/^#\s+(.+)/, '<h1 style="font-size:1.1rem;font-weight:bold;margin:0.4rem 0">$1</h1>');
                }
                
                // 无序列表
                if (/^-\s+(.+)/.test(line)) {
                    if (!inList || listType !== 'ul') {
                        if (inList) result.push(`</${listType}>`);
                        result.push('<ul style="list-style:disc;margin-left:1rem;margin:0.2rem 0">');
                        inList = true;
                        listType = 'ul';
                    }
                    line = line.replace(/^-\s+(.+)/, '<li>$1</li>');
                }
                // 有序列表
                else if (/^\d+\.\s+(.+)/.test(line)) {
                    if (!inList || listType !== 'ol') {
                        if (inList) result.push(`</${listType}>`);
                        result.push('<ol style="list-style:decimal;margin-left:1rem;margin:0.2rem 0">');
                        inList = true;
                        listType = 'ol';
                    }
                    line = line.replace(/^\d+\.\s+(.+)/, '<li>$1</li>');
                }
                else {
                    if (inList) {
                        result.push(`</${listType}>`);
                        inList = false;
                        listType = '';
                    }
                }
                
                // 行内格式（链接已在前面处理）
                if (!/^<(h[1-6]|ul|ol|li)/.test(line)) {
                    // 先处理加粗 **文本** 或 __文本__
                    line = line.replace(/\*\*([^*]+?)\*\*/g, '<strong>$1</strong>');
                    line = line.replace(/__(.+?)__/g, '<strong>$1</strong>');
                    // 再处理斜体 *文本* 或 _文本_（确保不是 ** 或 __）
                    line = line.replace(/\*([^*\n]+)\*/g, '<em>$1</em>');
                    line = line.replace(/_([^_\n]+)_/g, '<em>$1</em>');
                    // 删除线
                    line = line.replace(/~~(.+?)~~/g, '<s>$1</s>');
                    // 行内代码
                    line = line.replace(/`([^`]+)`/g, '<code style="background:rgba(0,0,0,0.1);padding:0.1rem 0.3rem;border-radius:0.25rem;font-size:0.9em">$1</code>');
                }
                
                result.push(line);
            }
            
            if (inList) result.push(`</${listType}>`);
            
            html = result.join('\n');
            html = html.replace(/\n/g, '<br>');
            html = html.replace(/<br>\s*<(h[1-6]|ul|ol|li|\/ul|\/ol)/gi, '<$1');
            html = html.replace(/(<\/h[1-6]|<\/ul|<\/ol|<\/li)>\s*<br>/gi, '$1>');
            
            return html;
        },
        
        // 🔥 复制公告内容
        copyAnnouncementContent() {
            if (!this.announcementDetail.data) return;
            const title = this.announcementDetail.data.title || '';
            const content = this.announcementDetail.data.content || '';
            const text = title + '\n\n' + content;
            
            if (navigator.clipboard && navigator.clipboard.writeText) {
                navigator.clipboard.writeText(text).then(() => {
                    this.showToast('已复制到剪贴板', 'success');
                }).catch(() => {
                    this.fallbackCopy(text);
                });
            } else {
                this.fallbackCopy(text);
            }
        },
        
        // 降级复制方法
        fallbackCopy(text) {
            const textarea = document.createElement('textarea');
            textarea.value = text;
            textarea.style.position = 'fixed';
            textarea.style.left = '-9999px';
            document.body.appendChild(textarea);
            textarea.select();
            try {
                document.execCommand('copy');
                this.showToast('已复制到剪贴板', 'success');
            } catch (e) {
                this.showToast('复制失败', 'error');
            }
            document.body.removeChild(textarea);
        },
        
    })); // 结束 Alpine.data
}); // 结束 alpine:init 事件监听

// Load Alpine after body exists so result templates and marquee initialize together.
// Keep the bundled copy first; CDN addresses are only fallbacks for a missing
// deployment asset. This prevents a blocked CDN from leaving the page blank.
(function() {
    const alpineSources = [
        '/static/js/alpine.min.js?v=3.14.9-local',
        'https://cdnjs.cloudflare.com/ajax/libs/alpinejs/3.14.9/cdn.min.js',
        'https://unpkg.com/alpinejs@3.14.9/dist/cdn.min.js',
        'https://cdn.bootcdn.net/ajax/libs/alpinejs/3.14.9/cdn.min.js',
        'https://cdn.jsdelivr.net/npm/alpinejs@3.14.9/dist/cdn.min.js'
    ];

    const loadAlpine = () => {
        if (window.Alpine) return;
        let sourceIndex = 0;

        const tryNextSource = () => {
            if (window.Alpine) return;
            if (sourceIndex >= alpineSources.length) {
                document.documentElement.dataset.alpineLoadFailed = 'true';
                console.error('Alpine 本地资源与全部 CDN 备用源均加载失败');
                return;
            }

            const script = document.createElement('script');
            script.src = alpineSources[sourceIndex++];
            script.async = true;
            script.onload = () => {
                if (!window.Alpine) tryNextSource();
            };
            script.onerror = tryNextSource;
            document.head.appendChild(script);
        };

        tryNextSource();
    };

    if (document.readyState === 'loading') document.addEventListener('DOMContentLoaded', loadAlpine, {once: true});
    else loadAlpine();
})();
