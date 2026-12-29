(function (global) {
    'use strict';

    const API_BASE = '/api/subscription-center/pt';
    const DEFAULT_POLICY = {
        min_upgrade_delta: 1,
        skip_exists: true,
        wait_next_hit: true,
        same_release_fallback: true,
        movie_dual_version: true,
        reject_sub_1080p: true,
        protect_remux: true,
        strict_no_downgrade: true,
        strict_wash_policy: true,
        allow_single_iso: false,
        history_limit: 300,
        prior_season_gate: true,
        pending_fallback_rounds: 3,
        pending_max_candidates: 4,
        pending_max_item_keys: 64,
        label: 'RSS择优洗版',
    };

    const ACTION_META = {
        first_download: { label: '首次下载', tone: 'emerald' },
        download: { label: '已下载', tone: 'emerald' },
        upgrade: { label: '洗版升级', tone: 'indigo' },
        subscribe: { label: '已添加订阅', tone: 'sky' },
        deferred: { label: '挂起等待', tone: 'amber' },
        skip_exists: { label: '库内已有', tone: 'slate' },
        skip_lower: { label: '低于基线', tone: 'slate' },
        skip_policy: { label: '策略拦截', tone: 'rose' },
        skip_prior_season: { label: '缺第1季拦截', tone: 'amber' },
        skip_duplicate: { label: '重复跳过', tone: 'slate' },
        hit_grouped: { label: '同轮次优', tone: 'slate' },
        hit: { label: '命中', tone: 'slate' },
        download_failed: { label: '下载失败', tone: 'rose' },
    };

    const state = {
        mounted: false,
        loading: false,
        tasks: [],
        sites: [],
        clients: [],
        lastRunResult: null,
        editingTaskId: 0,
        recordsTaskId: 0,
        recordsTaskName: '',
        records: [],
        recordsFilter: 'all', // all | pending
        recordsQuery: '',
        historyTaskId: 0,
        historyTaskName: '',
        historyItems: [],
        historyTotal: 0,
        historyActionFilter: '',
        runningTaskId: 0,
    };

    function byId(id) {
        return global.document ? global.document.getElementById(id) : null;
    }

    function escapeHTML(val) {
        return String(val == null ? '' : val)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    function notify(type, title, msg) {
        if (typeof global.showToast === 'function') {
            global.showToast(type, title, msg || '');
        }
    }

    async function confirmAction(options) {
        const opts = Object.assign({
            type: 'danger',
            title: '确认操作',
            message: '',
            confirmText: '确认删除',
            cancelText: '取消',
        }, options || {});
        if (typeof global.showConfirm === 'function') {
            return Boolean(await global.showConfirm(opts));
        }
        if (typeof global.confirm === 'function') {
            return Boolean(global.confirm(opts.message || opts.title));
        }
        return true;
    }

    function readCSRFCookie() {
        try {
            const cookie = global.document && global.document.cookie ? String(global.document.cookie) : '';
            const match = cookie.match(/(?:^|;\s*)ep_csrf=([^;]+)/);
            return match ? decodeURIComponent(match[1]) : '';
        } catch (_) {
            return '';
        }
    }

    async function apiFetch(path, options) {
        const opts = Object.assign({ headers: {} }, options || {});
        opts.headers = Object.assign({}, opts.headers);
        const method = String(opts.method || 'GET').toUpperCase();
        if (method !== 'GET' && method !== 'HEAD') {
            const csrf = readCSRFCookie();
            if (csrf && !opts.headers['X-CSRF-Token']) {
                opts.headers['X-CSRF-Token'] = csrf;
            }
        }
        if (opts.body && typeof opts.body !== 'string') {
            opts.headers['Content-Type'] = 'application/json';
            opts.body = JSON.stringify(opts.body);
        }
        const res = await global.fetch(API_BASE + path, opts);
        let payload = {};
        try {
            payload = await res.json();
        } catch (_) {}
        if (!res.ok || payload.status === 'error') {
            throw new Error(payload.message || payload.error || ('请求失败 HTTP ' + res.status));
        }
        return payload;
    }

    function formatTime(raw) {
        const s = String(raw || '').trim();
        if (!s) return '尚未运行';
        if (s.includes('T')) {
            const d = new Date(s);
            if (!Number.isNaN(d.getTime())) {
                const pad = n => String(n).padStart(2, '0');
                return (
                    d.getFullYear() + '-' + pad(d.getMonth() + 1) + '-' + pad(d.getDate()) +
                    ' ' + pad(d.getHours()) + ':' + pad(d.getMinutes())
                );
            }
        }
        return s.slice(0, 16);
    }

    function actionMeta(act) {
        return ACTION_META[String(act || '').trim()] || { label: act || '未知', tone: 'slate' };
    }

    function buildShellHTML() {
        return (
            '<div class="apple-card sc-card sc-crss-card space-y-4">' +
                '<div class="sc-card-head">' +
                    '<div class="sc-card-title-wrap">' +
                        '<span class="sc-card-icon sc-card-icon--indigo"><i class="fa-solid fa-wand-magic-sparkles" aria-hidden="true"></i></span>' +
                        '<div class="min-w-0">' +
                            '<div class="sc-card-title-row">' +
                                '<h3 class="sc-card-title">自定义与择优洗版 RSS 任务</h3>' +
                                '<span id="sc-crss-summary-total" class="sc-chip sc-chip-neutral">0 个任务</span>' +
                                '<span id="sc-crss-summary-enabled" class="sc-chip sc-crss-chip-emerald">启用 0</span>' +
                                '<span id="sc-crss-summary-pending" class="sc-chip sc-crss-chip-amber">挂起等待 0</span>' +
                            '</div>' +
                            '<p class="sc-card-sub">原生迁移 MoviePilot RSS择优洗版 v1.2.0 与自定义订阅 v2.1：统一画质评分、1080p+4K 双槽、首下等待池与 5 段 Cron 调度（RSS 地址加密存储且绝不回显明文）</p>' +
                        '</div>' +
                    '</div>' +
                    '<div class="sc-card-actions">' +
                        '<button type="button" id="sc-crss-btn-refresh" class="ra-head-btn ra-btn-sm">' +
                            '<i class="fa-solid fa-rotate text-xs" aria-hidden="true"></i><span>刷新</span>' +
                        '</button>' +
                        '<button type="button" id="sc-crss-btn-add" class="ra-head-btn ra-head-btn--primary ra-btn-sm">' +
                            '<i class="fa-solid fa-plus text-xs" aria-hidden="true"></i><span>新建 RSS 任务</span>' +
                        '</button>' +
                    '</div>' +
                '</div>' +
                '<div id="sc-crss-run-banner" class="hidden sc-crss-run-banner"></div>' +
                '<div id="sc-crss-task-list" class="sc-crss-grid">' +
                    '<div class="sc-crss-empty sc-muted">正在加载自定义 RSS 任务...</div>' +
                '</div>' +
            '</div>'
        );
    }

    function buildModalsHTML() {
        return (
            '<!-- Custom RSS Task Edit Modal -->' +
            '<div id="sc-crss-edit-modal" class="sc-modal-root hidden" data-app-modal role="dialog" aria-modal="true" aria-labelledby="sc-crss-edit-title">' +
                '<div class="ra-modal-backdrop" data-crss-close="sc-crss-edit-modal"></div>' +
                '<div class="ra-modal-panel sc-modal-panel sc-crss-modal-wide" data-app-modal-surface>' +
                    '<header class="ra-modal-head">' +
                        '<h3 id="sc-crss-edit-title" class="sc-modal-title">新建 RSS 任务</h3>' +
                        '<button type="button" class="ra-modal-close" data-crss-close="sc-crss-edit-modal" data-modal-close aria-label="关闭窗口">' +
                            '<i class="fa-solid fa-xmark text-xs" aria-hidden="true"></i>' +
                        '</button>' +
                    '</header>' +
                    '<div class="sc-modal-body space-y-4">' +
                        '<input type="hidden" id="sc-crss-f-id" value="">' +
                        '<div class="sc-form-grid-3">' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-name">任务名称 *</label>' +
                                '<input id="sc-crss-f-name" type="text" class="sc-input" placeholder="如：RSS择优洗版（观众）">' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-mode">运行模式</label>' +
                                '<select id="sc-crss-f-mode" class="sc-select">' +
                                    '<option value="quality_wash">择优洗版 (RssQualitySubscribe v1.2.0)</option>' +
                                    '<option value="custom_subscribe">自定义订阅 (RssSubscribe v2.1)</option>' +
                                '</select>' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-cron">5 段 Cron（Asia/Shanghai）</label>' +
                                '<input id="sc-crss-f-cron" type="text" class="sc-input font-mono" value="*/30 * * * *" placeholder="*/30 * * * *">' +
                            '</div>' +
                        '</div>' +
                        '<div class="sc-crss-secret-box">' +
                            '<div class="sc-crss-secret-head">' +
                                '<label class="sc-field-label" for="sc-crss-f-urls">RSS 订阅地址（每行一个，含 passkey/rsskey，AES-256-GCM 加密落库）</label>' +
                                '<label id="sc-crss-f-clear-urls-wrap" class="sc-check-inline hidden">' +
                                    '<input id="sc-crss-f-clear-urls" type="checkbox"><span>清空已存地址</span>' +
                                '</label>' +
                            '</div>' +
                            '<textarea id="sc-crss-f-urls" rows="3" class="sc-textarea font-mono text-xs" autocomplete="off" spellcheck="false" placeholder="https://example.org/torrentrss.php?passkey=...（编辑时留空表示保持原有加密地址不变）"></textarea>' +
                            '<div id="sc-crss-f-urls-hint" class="sc-crss-secret-hint sc-muted"></div>' +
                        '</div>' +
                        '<div class="sc-form-grid-3">' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-include">包含正则（可选）</label>' +
                                '<input id="sc-crss-f-include" type="text" class="sc-input font-mono" placeholder="支持正则，不区分大小写">' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-exclude">排除正则（可选）</label>' +
                                '<input id="sc-crss-f-exclude" type="text" class="sc-input font-mono" placeholder="支持正则，不区分大小写">' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-size">种子大小 GB（可选）</label>' +
                                '<input id="sc-crss-f-size" type="text" class="sc-input font-mono" placeholder="如 5 或 5-50">' +
                            '</div>' +
                        '</div>' +
                        '<div class="sc-form-grid-4">' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-site">复用站点凭据（可选）</label>' +
                                '<select id="sc-crss-f-site" class="sc-select"><option value="">按域名自动匹配</option></select>' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-client">目标下载器（可选）</label>' +
                                '<select id="sc-crss-f-client" class="sc-select"><option value="">使用引擎默认下载器</option></select>' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-save-path">保存路径（留空走默认）</label>' +
                                '<input id="sc-crss-f-save-path" type="text" class="sc-input font-mono" placeholder="/media/待上传/">' +
                            '</div>' +
                            '<div>' +
                                '<label class="sc-field-label" for="sc-crss-f-category">qB 分类（留空走默认）</label>' +
                                '<input id="sc-crss-f-category" type="text" class="sc-input" placeholder="115">' +
                            '</div>' +
                        '</div>' +
                        '<div class="sc-crss-switch-row">' +
                            '<label class="sc-check-inline"><input id="sc-crss-f-enabled" type="checkbox"><span>启用定时调度</span></label>' +
                            '<label class="sc-check-inline"><input id="sc-crss-f-use-filter" type="checkbox" checked><span>套用默认订阅过滤规则</span></label>' +
                            '<label class="sc-check-inline"><input id="sc-crss-f-use-proxy" type="checkbox"><span>走全局代理</span></label>' +
                            '<label class="sc-check-inline"><input id="sc-crss-f-notify" type="checkbox" checked><span>推送命中/下载通知</span></label>' +
                        '</div>' +
                        '<div id="sc-crss-subscribe-section" class="hidden sc-crss-mode-panel">' +
                            '<div class="sc-crss-panel-title">自定义订阅专属配置（RssSubscribe v2.1）</div>' +
                            '<div class="sc-form-grid-2">' +
                                '<div>' +
                                    '<label class="sc-field-label" for="sc-crss-f-action">命中后执行动作</label>' +
                                    '<select id="sc-crss-f-action" class="sc-select">' +
                                        '<option value="download">直接推送下载 (download)</option>' +
                                        '<option value="subscribe">自动添加内容订阅 (subscribe)</option>' +
                                    '</select>' +
                                '</div>' +
                                '<div class="sc-crss-mode-note sc-muted">自动跳过媒体库已有电影/完整集数，并按历史条目去重防重下。</div>' +
                            '</div>' +
                        '</div>' +
                        '<div id="sc-crss-wash-section" class="sc-crss-mode-panel space-y-3">' +
                            '<div class="sc-crss-panel-title">择优洗版策略开关（RssQualitySubscribe v1.2.0）</div>' +
                            '<div class="sc-crss-policy-grid">' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-skip-exists" type="checkbox" checked><span>媒体库已存在跳过首下</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-wait-next" type="checkbox" checked><span>首下挂起等待下次命中</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-same-fallback" type="checkbox" checked><span>同一发布第 3 轮兜底下载</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-dual-ver" type="checkbox" checked><span>电影 1080p+4K 双版本共存</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-reject-sub1080" type="checkbox" checked><span>拒绝低于 1080p / DVDRip</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-protect-remux" type="checkbox" checked><span>REMUX 防反洗保护</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-no-downgrade" type="checkbox" checked><span>严格防降级洗版</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-strict-wash" type="checkbox" checked><span>硬门槛（拒枪版/3D/原盘/广告）</span></label>' +
                                '<label class="sc-check-inline"><input id="sc-crss-p-prior-season" type="checkbox" checked><span>剧集第 1 季锚点保护</span></label>' +
                            '</div>' +
                            '<div class="sc-form-grid-3">' +
                                '<div>' +
                                    '<label class="sc-field-label" for="sc-crss-p-delta">最小洗版提升分 (delta)</label>' +
                                    '<input id="sc-crss-p-delta" type="number" min="1" max="500" class="sc-input" value="1">' +
                                '</div>' +
                                '<div>' +
                                    '<label class="sc-field-label" for="sc-crss-p-hist-limit">历史保留条数（最低 30）</label>' +
                                    '<input id="sc-crss-p-hist-limit" type="number" min="30" max="2000" class="sc-input" value="300">' +
                                '</div>' +
                                '<div>' +
                                    '<label class="sc-field-label" for="sc-crss-p-label">通知标签名称</label>' +
                                    '<input id="sc-crss-p-label" type="text" class="sc-input" value="RSS择优洗版">' +
                                '</div>' +
                            '</div>' +
                        '</div>' +
                    '</div>' +
                    '<footer class="ra-modal-foot sc-modal-foot" data-modal-actions>' +
                        '<button type="button" class="ra-head-btn ra-btn-sm" data-crss-close="sc-crss-edit-modal">取消</button>' +
                        '<button type="button" id="sc-crss-btn-save" class="ra-head-btn ra-head-btn--primary ra-btn-sm">保存任务</button>' +
                    '</footer>' +
                '</div>' +
            '</div>' +

            '<!-- Records & Pending Pool Modal -->' +
            '<div id="sc-crss-records-modal" class="sc-modal-root hidden" data-app-modal role="dialog" aria-modal="true" aria-labelledby="sc-crss-records-title">' +
                '<div class="ra-modal-backdrop" data-crss-close="sc-crss-records-modal"></div>' +
                '<div class="ra-modal-panel sc-modal-panel sc-crss-modal-wide" data-app-modal-surface>' +
                    '<header class="ra-modal-head">' +
                        '<div class="min-w-0">' +
                            '<h3 id="sc-crss-records-title" class="sc-modal-title">记录池与质量基线</h3>' +
                            '<p id="sc-crss-records-sub" class="sc-modal-sub">区分展示挂起等待中的候选池与已建立的画质基线</p>' +
                        '</div>' +
                        '<button type="button" class="ra-modal-close" data-crss-close="sc-crss-records-modal" data-modal-close aria-label="关闭窗口">' +
                            '<i class="fa-solid fa-xmark text-xs" aria-hidden="true"></i>' +
                        '</button>' +
                    '</header>' +
                    '<div class="sc-modal-body space-y-3">' +
                        '<div class="sc-crss-modal-bar">' +
                            '<div class="sc-sub-seg" role="tablist" aria-label="记录筛选">' +
                                '<button type="button" class="sc-tab-btn is-active" data-crss-rec-filter="all">全部记录</button>' +
                                '<button type="button" class="sc-tab-btn" data-crss-rec-filter="pending">仅挂起等待中</button>' +
                            '</div>' +
                            '<input id="sc-crss-rec-search" type="search" class="sc-input sc-input--sm sc-crss-search-inline" placeholder="搜索标题 / media_key / 种子名...">' +
                            '<button type="button" id="sc-crss-btn-toggle-import" class="ra-act-btn ra-act-btn--violet">' +
                                '<i class="fa-solid fa-file-import" aria-hidden="true"></i><span>导入 MP 状态</span>' +
                            '</button>' +
                        '</div>' +
                        '<div id="sc-crss-import-box" class="hidden sc-crss-import-box space-y-2">' +
                            '<div class="text-xs font-bold">粘贴 MoviePilot plugindata 状态 JSON（支持 {"records":{...},"history":[...]}，幂等导入）</div>' +
                            '<textarea id="sc-crss-import-json" rows="4" class="sc-textarea font-mono text-xs" placeholder=\'{"records":{...},"history":[...]}\'></textarea>' +
                            '<div class="flex items-center justify-end gap-2">' +
                                '<button type="button" id="sc-crss-btn-import-run" class="ra-act-btn ra-act-btn--solid-blue">执行幂等导入</button>' +
                            '</div>' +
                        '</div>' +
                        '<div id="sc-crss-records-body" class="space-y-3"></div>' +
                    '</div>' +
                    '<footer class="ra-modal-foot sc-modal-foot" data-modal-actions>' +
                        '<button type="button" class="ra-head-btn ra-btn-sm" data-crss-close="sc-crss-records-modal">关闭</button>' +
                    '</footer>' +
                '</div>' +
            '</div>' +

            '<!-- Run History Modal -->' +
            '<div id="sc-crss-history-modal" class="sc-modal-root hidden" data-app-modal role="dialog" aria-modal="true" aria-labelledby="sc-crss-history-title">' +
                '<div class="ra-modal-backdrop" data-crss-close="sc-crss-history-modal"></div>' +
                '<div class="ra-modal-panel sc-modal-panel sc-crss-modal-wide" data-app-modal-surface>' +
                    '<header class="ra-modal-head">' +
                        '<div class="min-w-0">' +
                            '<h3 id="sc-crss-history-title" class="sc-modal-title">任务运行历史</h3>' +
                            '<p id="sc-crss-history-sub" class="sc-modal-sub">查看动作标签、画质评分、决策说明与单条清理</p>' +
                        '</div>' +
                        '<button type="button" class="ra-modal-close" data-crss-close="sc-crss-history-modal" data-modal-close aria-label="关闭窗口">' +
                            '<i class="fa-solid fa-xmark text-xs" aria-hidden="true"></i>' +
                        '</button>' +
                    '</header>' +
                    '<div class="sc-modal-body space-y-3">' +
                        '<div class="sc-crss-modal-bar">' +
                            '<select id="sc-crss-hist-action" class="sc-select sc-select--inline" aria-label="按动作筛选">' +
                                '<option value="">全部动作</option>' +
                                '<option value="first_download">首次下载</option>' +
                                '<option value="upgrade">洗版升级</option>' +
                                '<option value="download">直接下载</option>' +
                                '<option value="subscribe">添加订阅</option>' +
                                '<option value="deferred">挂起等待</option>' +
                                '<option value="skip_policy">策略拦截</option>' +
                                '<option value="skip_exists">库内已有</option>' +
                                '<option value="skip_lower">低于基线</option>' +
                                '<option value="skip_prior_season">缺第1季拦截</option>' +
                            '</select>' +
                            '<span id="sc-crss-hist-count" class="sc-chip sc-chip-neutral">共 0 条</span>' +
                        '</div>' +
                        '<div id="sc-crss-history-body" class="space-y-2"></div>' +
                    '</div>' +
                    '<footer class="ra-modal-foot sc-modal-foot" data-modal-actions>' +
                        '<button type="button" class="ra-head-btn ra-btn-sm" data-crss-close="sc-crss-history-modal">关闭</button>' +
                    '</footer>' +
                '</div>' +
            '</div>'
        );
    }

    function openModal(id) {
        const el = byId(id);
        if (!el) return;
        el.classList.remove('hidden');
    }

    function closeModal(id) {
        const el = byId(id);
        if (!el) return;
        el.classList.add('hidden');
    }

    function syncModeVisibility() {
        const modeEl = byId('sc-crss-f-mode');
        const mode = modeEl ? modeEl.value : 'quality_wash';
        const washSec = byId('sc-crss-wash-section');
        const subSec = byId('sc-crss-subscribe-section');
        if (washSec) washSec.classList.toggle('hidden', mode !== 'quality_wash');
        if (subSec) subSec.classList.toggle('hidden', mode !== 'custom_subscribe');
    }

    function populateDropdowns() {
        const siteSel = byId('sc-crss-f-site');
        if (siteSel) {
            const cur = siteSel.value;
            let html = '<option value="">按域名自动匹配</option>';
            state.sites.forEach(s => {
                html += '<option value="' + escapeHTML(s.id) + '">' + escapeHTML(s.name + ' (' + s.domain + ')') + '</option>';
            });
            siteSel.innerHTML = html;
            if (cur) siteSel.value = cur;
        }
        const clientSel = byId('sc-crss-f-client');
        if (clientSel) {
            const cur = clientSel.value;
            let html = '<option value="">使用引擎默认下载器</option>';
            state.clients.forEach(c => {
                html += '<option value="' + escapeHTML(c.id) + '">' + escapeHTML(c.name + (c.is_default ? ' (默认)' : '')) + '</option>';
            });
            clientSel.innerHTML = html;
            if (cur) clientSel.value = cur;
        }
    }

    function renderSummary() {
        const total = state.tasks.length;
        let enabled = 0;
        let pending = 0;
        state.tasks.forEach(t => {
            if (t.enabled) enabled++;
            pending += Number(t.pending_count || 0);
        });
        const totalEl = byId('sc-crss-summary-total');
        const enEl = byId('sc-crss-summary-enabled');
        const pendEl = byId('sc-crss-summary-pending');
        if (totalEl) totalEl.textContent = total + ' 个任务';
        if (enEl) enEl.textContent = '启用 ' + enabled;
        if (pendEl) pendEl.textContent = '挂起等待 ' + pending;
    }

    function findClientName(clientId) {
        if (!clientId) return '默认下载器';
        const hit = state.clients.find(c => Number(c.id) === Number(clientId));
        return hit ? hit.name : ('下载器 #' + clientId);
    }

    function renderTaskList() {
        renderSummary();
        const container = byId('sc-crss-task-list');
        if (!container) return;
        if (!state.tasks.length) {
            container.innerHTML =
                '<div class="sc-crss-empty sc-muted">' +
                    '<div class="sc-crss-empty-title">暂无自定义或择优洗版 RSS 任务</div>' +
                    '<div class="sc-crss-empty-sub">点击右上角「新建 RSS 任务」添加 MoviePilot 风格的择优洗版或自定义订阅任务</div>' +
                '</div>';
            return;
        }

        const cards = state.tasks.map(t => {
            const isWash = t.mode !== 'custom_subscribe';
            const modeLabel = isWash ? '择优洗版' : '自定义订阅';
            const modeCls = isWash ? 'sc-crss-pill-indigo' : 'sc-crss-pill-emerald';
            const statusDotCls = t.enabled ? 'sc-crss-dot is-on' : 'sc-crss-dot is-off';
            const statusText = t.enabled ? '已启用' : '已停用';
            const domains = Array.isArray(t.rss_domains) && t.rss_domains.length ? t.rss_domains.join(', ') : (t.has_rss_urls ? '已加密配置' : '未配置源');
            const targetDest = (t.mode === 'custom_subscribe' && t.action === 'subscribe')
                ? '动作：自动添加订阅'
                : (findClientName(t.client_id) + ' · ' + (t.save_path || '默认路径') + ' · ' + (t.category || '默认分类'));
            const lastSummary = t.last_run_at
                ? ('上次：' + formatTime(t.last_run_at) + ' · 下载/订阅 ' + Number(t.last_downloaded_count || 0) + ' · 跳过 ' + Number(t.last_skipped_count || 0) + ' · 媒体组 ' + Number(t.last_media_groups || 0))
                : '尚未执行过轮询';
            const running = Number(state.runningTaskId) === Number(t.id);
            const pendingCount = Number(t.pending_count || 0);
            const recordCount = Number(t.record_count || 0);
            const historyCount = Number(t.history_count || 0);

            return (
                '<article class="sc-crss-task-card" data-crss-task-id="' + escapeHTML(t.id) + '">' +
                    '<div class="sc-crss-task-head">' +
                        '<div class="sc-crss-task-title-wrap">' +
                            '<span class="' + statusDotCls + '" title="' + statusText + '"></span>' +
                            '<h4 class="sc-crss-task-name">' + escapeHTML(t.name) + '</h4>' +
                            '<span class="sc-crss-pill ' + modeCls + '">' + modeLabel + '</span>' +
                            '<span class="sc-crss-pill sc-crss-pill-slate font-mono">' + escapeHTML(t.cron_expr || '*/30 * * * *') + '</span>' +
                        '</div>' +
                        '<span class="sc-crss-status-label">' + statusText + '</span>' +
                    '</div>' +
                    '<div class="sc-crss-task-meta">' +
                        '<div class="sc-crss-meta-item"><i class="fa-solid fa-rss" aria-hidden="true"></i><span>' + Number(t.rss_url_count || 0) + ' 个订阅源 · ' + escapeHTML(domains) + '</span></div>' +
                        '<div class="sc-crss-meta-item"><i class="fa-solid fa-paper-plane" aria-hidden="true"></i><span>' + escapeHTML(targetDest) + '</span></div>' +
                        '<div class="sc-crss-meta-item"><i class="fa-solid fa-clock" aria-hidden="true"></i><span>' + escapeHTML(lastSummary) + '</span></div>' +
                        (t.last_status === 'error' && t.last_message
                            ? '<div class="sc-crss-meta-err">' + escapeHTML(t.last_message) + '</div>'
                            : '') +
                    '</div>' +
                    '<div class="sc-crss-task-foot">' +
                        '<div class="sc-crss-counters">' +
                            '<span class="sc-chip sc-chip-neutral">基线 ' + recordCount + '</span>' +
                            (pendingCount > 0 ? '<span class="sc-chip sc-crss-chip-amber">挂起 ' + pendingCount + '</span>' : '') +
                            '<span class="sc-chip sc-chip-neutral">历史 ' + historyCount + '</span>' +
                        '</div>' +
                        '<div class="sc-crss-actions">' +
                            '<button type="button" class="ra-act-btn ra-act-btn--slate" data-crss-act="dry_run" data-crss-id="' + escapeHTML(t.id) + '"' + (running ? ' disabled' : '') + '>演练</button>' +
                            '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-crss-act="run" data-crss-id="' + escapeHTML(t.id) + '"' + (running ? ' disabled' : '') + '>' + (running ? '执行中...' : '立即运行') + '</button>' +
                            '<button type="button" class="ra-act-btn ra-act-btn--violet" data-crss-act="records" data-crss-id="' + escapeHTML(t.id) + '">记录池</button>' +
                            '<button type="button" class="ra-act-btn ra-act-btn--slate" data-crss-act="history" data-crss-id="' + escapeHTML(t.id) + '">历史</button>' +
                            '<button type="button" class="ra-act-btn ra-act-btn--slate" data-crss-act="edit" data-crss-id="' + escapeHTML(t.id) + '">编辑</button>' +
                            '<button type="button" class="ra-act-btn ' + (t.enabled ? 'ra-act-btn--slate' : 'ra-act-btn--emerald') + '" data-crss-act="toggle" data-crss-id="' + escapeHTML(t.id) + '">' + (t.enabled ? '停用' : '启用') + '</button>' +
                            '<button type="button" class="ra-act-btn ra-act-btn--rose" data-crss-act="delete" data-crss-id="' + escapeHTML(t.id) + '">删除</button>' +
                        '</div>' +
                    '</div>' +
                '</article>'
            );
        });

        container.innerHTML = cards.join('');
    }

    function renderRunBanner() {
        const el = byId('sc-crss-run-banner');
        if (!el) return;
        const r = state.lastRunResult;
        if (!r) {
            el.classList.add('hidden');
            el.innerHTML = '';
            return;
        }
        el.classList.remove('hidden');
        const tag = r.dry_run ? '演练结果' : '执行结果';
        const decisions = Array.isArray(r.decisions) ? r.decisions : [];
        const rowsHTML = decisions.length
            ? decisions.slice(0, 12).map(d => {
                const am = actionMeta(d.action);
                return (
                    '<div class="sc-crss-decision-row">' +
                        '<span class="sc-crss-pill sc-crss-pill-' + am.tone + '">' + escapeHTML(am.label) + '</span>' +
                        '<span class="sc-crss-decision-title">' + escapeHTML(d.title || d.torrent_title || '-') + '</span>' +
                        (d.upgrade_priority ? '<span class="sc-crss-pill sc-crss-pill-slate font-mono">Q' + Number(d.upgrade_priority) + '</span>' : '') +
                        '<span class="sc-crss-decision-msg sc-muted">' + escapeHTML(d.message || '') + '</span>' +
                    '</div>'
                );
            }).join('')
            : '<div class="text-xs sc-muted">本轮无新增命中条目</div>';

        const errHTML = Array.isArray(r.feed_errors) && r.feed_errors.length
            ? '<div class="sc-crss-meta-err">源错误：' + escapeHTML(r.feed_errors.join(' | ')) + '</div>'
            : '';

        el.innerHTML =
            '<div class="sc-crss-run-head">' +
                '<div class="sc-crss-run-title">' +
                    '<span class="sc-crss-pill ' + (r.dry_run ? 'sc-crss-pill-amber' : 'sc-crss-pill-indigo') + '">' + tag + '</span>' +
                    '<span>' + escapeHTML(r.task_name || ('任务 #' + r.task_id)) + '</span>' +
                    '<span class="text-xs sc-muted">抓取 ' + Number(r.items_fetched || 0) + ' · 媒体组 ' + Number(r.media_groups || 0) + ' · 下载 ' + Number(r.downloaded_count || 0) + ' · 订阅 ' + Number(r.subscribed_count || 0) + ' · 挂起 ' + Number(r.deferred_count || 0) + ' · 跳过 ' + Number(r.skipped_count || 0) + '</span>' +
                '</div>' +
                '<button type="button" id="sc-crss-btn-dismiss-banner" class="sc-mini-btn">收起</button>' +
            '</div>' +
            errHTML +
            '<div class="sc-crss-decision-list">' + rowsHTML + '</div>';
    }

    function openEditModal(task) {
        populateDropdowns();
        const isEdit = Boolean(task && task.id);
        state.editingTaskId = isEdit ? Number(task.id) : 0;

        const titleEl = byId('sc-crss-edit-title');
        if (titleEl) titleEl.textContent = isEdit ? ('编辑 RSS 任务：' + task.name) : '新建 RSS 任务';

        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };

        const pol = Object.assign({}, DEFAULT_POLICY, (task && task.policy) || {});

        setVal('sc-crss-f-id', isEdit ? task.id : '');
        setVal('sc-crss-f-name', isEdit ? task.name : '');
        setVal('sc-crss-f-mode', isEdit ? (task.mode || 'quality_wash') : 'quality_wash');
        setVal('sc-crss-f-cron', isEdit ? (task.cron_expr || '*/30 * * * *') : '*/30 * * * *');
        // Never prefill plaintext RSS URLs; keep textarea blank on edit and show masked summary below.
        setVal('sc-crss-f-urls', '');
        setChk('sc-crss-f-clear-urls', false);
        const clearWrap = byId('sc-crss-f-clear-urls-wrap');
        if (clearWrap) clearWrap.classList.toggle('hidden', !isEdit || !task.has_rss_urls);
        const hintEl = byId('sc-crss-f-urls-hint');
        if (hintEl) {
            if (isEdit && task.has_rss_urls) {
                hintEl.textContent = '已加密保存 ' + Number(task.rss_url_count || 0) + ' 个源（脱敏预览：' + (task.rss_urls_masked || '****').replace(/\n/g, ' ; ') + '），留空不修改';
            } else {
                hintEl.textContent = '每行一个 RSS 地址（支持 RSS 2.0 / Atom）；passkey/rsskey 将使用 AES-256-GCM 加密存储';
            }
        }

        setVal('sc-crss-f-include', isEdit ? (task.include_regex || '') : '');
        setVal('sc-crss-f-exclude', isEdit ? (task.exclude_regex || '') : '');
        setVal('sc-crss-f-size', isEdit ? (task.size_range || '') : '');
        setVal('sc-crss-f-site', isEdit && task.site_id ? task.site_id : '');
        setVal('sc-crss-f-client', isEdit && task.client_id ? task.client_id : '');
        setVal('sc-crss-f-save-path', isEdit ? (task.save_path || '') : '');
        setVal('sc-crss-f-category', isEdit ? (task.category || '') : '');

        setChk('sc-crss-f-enabled', isEdit ? Boolean(task.enabled) : false);
        setChk('sc-crss-f-use-filter', isEdit ? Boolean(task.use_filter) : true);
        setChk('sc-crss-f-use-proxy', isEdit ? Boolean(task.use_proxy) : false);
        setChk('sc-crss-f-notify', isEdit ? Boolean(task.notify_enabled) : true);
        setVal('sc-crss-f-action', isEdit ? (task.action || 'download') : 'download');

        setChk('sc-crss-p-skip-exists', pol.skip_exists);
        setChk('sc-crss-p-wait-next', pol.wait_next_hit);
        setChk('sc-crss-p-same-fallback', pol.same_release_fallback);
        setChk('sc-crss-p-dual-ver', pol.movie_dual_version);
        setChk('sc-crss-p-reject-sub1080', pol.reject_sub_1080p);
        setChk('sc-crss-p-protect-remux', pol.protect_remux);
        setChk('sc-crss-p-no-downgrade', pol.strict_no_downgrade);
        setChk('sc-crss-p-strict-wash', pol.strict_wash_policy);
        setChk('sc-crss-p-prior-season', pol.prior_season_gate);
        setVal('sc-crss-p-delta', pol.min_upgrade_delta || 1);
        setVal('sc-crss-p-hist-limit', pol.history_limit || 300);
        setVal('sc-crss-p-label', pol.label || 'RSS择优洗版');

        syncModeVisibility();
        openModal('sc-crss-edit-modal');
    }

    function collectEditPayload() {
        const val = id => { const el = byId(id); return el ? String(el.value || '').trim() : ''; };
        const chk = id => { const el = byId(id); return Boolean(el && el.checked); };
        const num = (id, def) => { const n = parseInt(val(id), 10); return Number.isFinite(n) ? n : def; };

        const mode = val('sc-crss-f-mode') || 'quality_wash';
        const siteRaw = val('sc-crss-f-site');
        const clientRaw = val('sc-crss-f-client');
        const existingTask = state.editingTaskId > 0
            ? state.tasks.find(t => Number(t.id) === Number(state.editingTaskId))
            : null;
        const basePolicy = Object.assign({}, DEFAULT_POLICY, (existingTask && existingTask.policy) || {});
        const payload = {
            name: val('sc-crss-f-name'),
            mode,
            enabled: chk('sc-crss-f-enabled'),
            cron_expr: val('sc-crss-f-cron') || '*/30 * * * *',
            include_regex: val('sc-crss-f-include'),
            exclude_regex: val('sc-crss-f-exclude'),
            size_range: val('sc-crss-f-size'),
            site_id: siteRaw ? parseInt(siteRaw, 10) : null,
            client_id: clientRaw ? parseInt(clientRaw, 10) : null,
            save_path: val('sc-crss-f-save-path'),
            category: val('sc-crss-f-category'),
            use_proxy: chk('sc-crss-f-use-proxy'),
            notify_enabled: chk('sc-crss-f-notify'),
            use_filter: chk('sc-crss-f-use-filter'),
            action: mode === 'custom_subscribe' ? (val('sc-crss-f-action') || 'download') : 'download',
            policy: Object.assign({}, basePolicy, {
                min_upgrade_delta: Math.max(1, num('sc-crss-p-delta', basePolicy.min_upgrade_delta || 1)),
                skip_exists: chk('sc-crss-p-skip-exists'),
                wait_next_hit: chk('sc-crss-p-wait-next'),
                same_release_fallback: chk('sc-crss-p-same-fallback'),
                movie_dual_version: chk('sc-crss-p-dual-ver'),
                reject_sub_1080p: chk('sc-crss-p-reject-sub1080'),
                protect_remux: chk('sc-crss-p-protect-remux'),
                strict_no_downgrade: chk('sc-crss-p-no-downgrade'),
                strict_wash_policy: chk('sc-crss-p-strict-wash'),
                prior_season_gate: chk('sc-crss-p-prior-season'),
                history_limit: Math.max(30, num('sc-crss-p-hist-limit', basePolicy.history_limit || 300)),
                label: val('sc-crss-p-label') || basePolicy.label || 'RSS择优洗版',
            }),
        };
        const urlsRaw = val('sc-crss-f-urls');
        if (chk('sc-crss-f-clear-urls')) {
            payload.clear_rss_urls = true;
        } else if (urlsRaw) {
            payload.rss_urls = urlsRaw;
        }
        return payload;
    }

    async function saveTask() {
        const payload = collectEditPayload();
        if (!payload.name) {
            notify('warning', '请填写任务名称', '');
            return;
        }
        try {
            if (state.editingTaskId > 0) {
                await apiFetch('/rss-tasks/' + state.editingTaskId, { method: 'PUT', body: payload });
                notify('success', '保存成功', '自定义 RSS 任务已更新');
            } else {
                await apiFetch('/rss-tasks', { method: 'POST', body: payload });
                notify('success', '创建成功', '自定义 RSS 任务已创建');
            }
            closeModal('sc-crss-edit-modal');
            await loadTasks();
        } catch (err) {
            notify('error', '保存失败', err.message || String(err));
        }
    }

    async function runTask(taskId, dryRun) {
        state.runningTaskId = taskId;
        renderTaskList();
        try {
            const resp = await apiFetch('/rss-tasks/' + taskId + '/run', {
                method: 'POST',
                body: { dry_run: Boolean(dryRun), trigger_mode: 'manual' },
            });
            state.lastRunResult = resp.data || null;
            renderRunBanner();
            notify('success', dryRun ? '演练完成' : '执行完成', '已生成逐条判定结果');
            await loadTasks();
        } catch (err) {
            notify('error', dryRun ? '演练失败' : '执行失败', err.message || String(err));
        } finally {
            state.runningTaskId = 0;
            renderTaskList();
        }
    }

    async function toggleTaskEnabled(task) {
        if (!task) return;
        try {
            await apiFetch('/rss-tasks/' + task.id, {
                method: 'PUT',
                body: { name: task.name, mode: task.mode, enabled: !task.enabled },
            });
            notify('success', task.enabled ? '已停用任务' : '已启用任务', task.name);
            await loadTasks();
        } catch (err) {
            notify('error', '切换状态失败', err.message || String(err));
        }
    }

    async function deleteTask(task) {
        if (!task) return;
        const confirmed = await confirmAction({
            type: 'danger',
            title: '删除自定义 RSS 任务',
            message: '确认删除任务「' + task.name + '」及其全部基线记录与历史？',
            confirmText: '确认删除',
            cancelText: '取消',
        });
        if (!confirmed) {
            return;
        }
        try {
            await apiFetch('/rss-tasks/' + task.id, { method: 'DELETE' });
            notify('success', '删除成功', task.name);
            await loadTasks();
        } catch (err) {
            notify('error', '删除失败', err.message || String(err));
        }
    }

    async function openRecordsModal(task) {
        state.recordsTaskId = task.id;
        state.recordsTaskName = task.name;
        state.recordsFilter = 'all';
        state.recordsQuery = '';
        const titleEl = byId('sc-crss-records-title');
        const subEl = byId('sc-crss-records-sub');
        const searchEl = byId('sc-crss-rec-search');
        const impBox = byId('sc-crss-import-box');
        if (titleEl) titleEl.textContent = '记录池与基线 · ' + task.name;
        if (subEl) subEl.textContent = '挂起等待池与已建立画质基线分开展示，支持搜索、单条清理与 MP 状态导入';
        if (searchEl) searchEl.value = '';
        if (impBox) impBox.classList.add('hidden');
        syncRecordsFilterButtons();
        openModal('sc-crss-records-modal');
        await loadRecords();
    }

    function syncRecordsFilterButtons() {
        if (!global.document || typeof global.document.querySelectorAll !== 'function') return;
        global.document.querySelectorAll('[data-crss-rec-filter]').forEach(btn => {
            const active = btn.getAttribute('data-crss-rec-filter') === state.recordsFilter;
            btn.classList.toggle('is-active', active);
        });
    }

    async function loadRecords() {
        const body = byId('sc-crss-records-body');
        if (!body || !state.recordsTaskId) return;
        body.innerHTML = '<div class="sc-crss-empty sc-muted">加载记录池中...</div>';
        try {
            const qs = new global.URLSearchParams();
            if (state.recordsFilter === 'pending') qs.set('pending_only', 'true');
            if (state.recordsQuery) qs.set('q', state.recordsQuery);
            const resp = await apiFetch('/rss-tasks/' + state.recordsTaskId + '/records' + (qs.toString() ? '?' + qs.toString() : ''));
            state.records = Array.isArray(resp.data) ? resp.data : (Array.isArray(resp.items) ? resp.items : []);
            renderRecords();
        } catch (err) {
            body.innerHTML = '<div class="sc-crss-meta-err">加载失败：' + escapeHTML(err.message || String(err)) + '</div>';
        }
    }

    function renderRecords() {
        const body = byId('sc-crss-records-body');
        if (!body) return;
        if (!state.records.length) {
            body.innerHTML = '<div class="sc-crss-empty sc-muted">暂无匹配的媒体质量记录</div>';
            return;
        }
        const pendingList = state.records.filter(r => r.pending && Array.isArray(r.pending.candidates) && r.pending.candidates.length > 0);
        const baselineList = state.records.filter(r => !(r.pending && Array.isArray(r.pending.candidates) && r.pending.candidates.length > 0));

        const renderRow = (r, isPending) => {
            const am = actionMeta(r.last_action);
            const pendingCands = isPending ? r.pending.candidates : [];
            const topCand = pendingCands.length ? pendingCands[0] : null;
            const pendingLine = isPending
                ? '<div class="sc-crss-rec-pending">' +
                      '<span class="sc-crss-pill sc-crss-pill-amber">' + (r.pending.state === 'ready' ? '等待重试下载' : '等待择优') + '</span>' +
                      '<span>候选 ' + pendingCands.length + ' · 重复轮次 ' + Number(r.pending.missed || 0) + '</span>' +
                      (topCand ? '<span class="font-mono">' + escapeHTML(topCand.torrent_title || '') + ' (Q' + Number(topCand.upgrade_priority || 0) + ')</span>' : '') +
                  '</div>'
                : '';
            return (
                '<div class="sc-crss-rec-row">' +
                    '<div class="sc-crss-rec-main">' +
                        '<div class="sc-crss-rec-top">' +
                            '<span class="sc-crss-rec-title">' + escapeHTML(r.title || r.media_key) + '</span>' +
                            (r.slot ? '<span class="sc-crss-pill sc-crss-pill-indigo">' + escapeHTML(r.slot.toUpperCase()) + '</span>' : '') +
                            '<span class="sc-crss-pill sc-crss-pill-' + am.tone + '">' + escapeHTML(am.label) + '</span>' +
                            '<span class="sc-crss-pill sc-crss-pill-slate font-mono">Q' + Number(r.best_upgrade_priority >= 0 ? r.best_upgrade_priority : 0) + '</span>' +
                        '</div>' +
                        '<div class="sc-crss-rec-sub sc-muted">' +
                            '<span class="font-mono">' + escapeHTML(r.media_key) + '</span>' +
                            (r.short_quality ? ' · <span>' + escapeHTML(r.short_quality) + '</span>' : '') +
                            ' · <span>命中 ' + Number(r.hit_count || 0) + ' / 下载 ' + Number(r.download_count || 0) + '</span>' +
                            ' · <span>' + escapeHTML(formatTime(r.updated_at)) + '</span>' +
                        '</div>' +
                        (r.best_torrent_title ? '<div class="sc-crss-rec-torrent font-mono">' + escapeHTML(r.best_torrent_title) + '</div>' : '') +
                        pendingLine +
                    '</div>' +
                    '<button type="button" class="ra-act-btn ra-act-btn--rose" data-crss-del-rec="' + escapeHTML(r.media_key) + '">删除</button>' +
                '</div>'
            );
        };

        let html = '';
        if (pendingList.length) {
            html +=
                '<div class="sc-crss-rec-section">' +
                    '<div class="sc-crss-section-head">挂起等待中（' + pendingList.length + '）</div>' +
                    pendingList.map(r => renderRow(r, true)).join('') +
                '</div>';
        }
        if (baselineList.length && state.recordsFilter !== 'pending') {
            html +=
                '<div class="sc-crss-rec-section">' +
                    '<div class="sc-crss-section-head">基线记录（' + baselineList.length + '）</div>' +
                    baselineList.map(r => renderRow(r, false)).join('') +
                '</div>';
        }
        body.innerHTML = html || '<div class="sc-crss-empty sc-muted">暂无匹配的媒体质量记录</div>';
    }

    async function deleteRecord(mediaKey) {
        if (!state.recordsTaskId || !mediaKey) return;
        try {
            await apiFetch('/rss-tasks/' + state.recordsTaskId + '/records?key=' + encodeURIComponent(mediaKey), { method: 'DELETE' });
            notify('success', '已删除记录', mediaKey);
            await loadRecords();
            await loadTasks();
        } catch (err) {
            notify('error', '删除记录失败', err.message || String(err));
        }
    }

    async function importMPState() {
        const input = byId('sc-crss-import-json');
        const raw = input ? String(input.value || '').trim() : '';
        if (!raw) {
            notify('warning', '请先粘贴 MP 状态 JSON', '');
            return;
        }
        let parsed;
        try {
            parsed = JSON.parse(raw);
        } catch (_) {
            notify('error', 'JSON 格式无效', '请检查粘贴内容');
            return;
        }
        try {
            const resp = await apiFetch('/rss-tasks/' + state.recordsTaskId + '/import-mp-state', {
                method: 'POST',
                body: parsed,
            });
            const d = resp.data || {};
            notify(
                'success',
                '导入完成',
                '记录导入 ' + Number(d.records_imported || 0) + '（跳过 ' + Number(d.records_skipped || 0) + '），历史导入 ' + Number(d.history_imported || 0)
            );
            if (input) input.value = '';
            const box = byId('sc-crss-import-box');
            if (box) box.classList.add('hidden');
            await loadRecords();
            await loadTasks();
        } catch (err) {
            notify('error', '导入失败', err.message || String(err));
        }
    }

    async function openHistoryModal(task) {
        state.historyTaskId = task.id;
        state.historyTaskName = task.name;
        state.historyActionFilter = '';
        const titleEl = byId('sc-crss-history-title');
        const sel = byId('sc-crss-hist-action');
        if (titleEl) titleEl.textContent = '运行历史 · ' + task.name;
        if (sel) sel.value = '';
        openModal('sc-crss-history-modal');
        await loadHistory();
    }

    async function loadHistory() {
        const body = byId('sc-crss-history-body');
        if (!body || !state.historyTaskId) return;
        body.innerHTML = '<div class="sc-crss-empty sc-muted">加载运行历史中...</div>';
        try {
            const qs = new global.URLSearchParams({ page: '1', page_size: '80' });
            if (state.historyActionFilter) qs.set('action', state.historyActionFilter);
            const resp = await apiFetch('/rss-tasks/' + state.historyTaskId + '/history?' + qs.toString());
            const d = resp.data || {};
            state.historyItems = Array.isArray(d.items) ? d.items : (Array.isArray(resp.items) ? resp.items : []);
            state.historyTotal = Number(d.total != null ? d.total : state.historyItems.length);
            const cnt = byId('sc-crss-hist-count');
            if (cnt) cnt.textContent = '共 ' + state.historyTotal + ' 条';
            renderHistory();
        } catch (err) {
            body.innerHTML = '<div class="sc-crss-meta-err">加载失败：' + escapeHTML(err.message || String(err)) + '</div>';
        }
    }

    function renderHistory() {
        const body = byId('sc-crss-history-body');
        if (!body) return;
        if (!state.historyItems.length) {
            body.innerHTML = '<div class="sc-crss-empty sc-muted">暂无运行历史记录</div>';
            return;
        }
        body.innerHTML = state.historyItems.map(h => {
            const am = actionMeta(h.action);
            return (
                '<div class="sc-crss-hist-row">' +
                    '<div class="sc-crss-hist-main">' +
                        '<div class="sc-crss-rec-top">' +
                            '<span class="sc-crss-pill sc-crss-pill-' + am.tone + '">' + escapeHTML(am.label) + '</span>' +
                            (h.dry_run ? '<span class="sc-crss-pill sc-crss-pill-amber">演练</span>' : '') +
                            '<span class="sc-crss-rec-title">' + escapeHTML(h.title || h.torrent_title || '-') + '</span>' +
                            (h.priority ? '<span class="sc-crss-pill sc-crss-pill-slate font-mono">P' + Number(h.priority) + '</span>' : '') +
                        '</div>' +
                        (h.torrent_title ? '<div class="sc-crss-rec-torrent font-mono">' + escapeHTML(h.torrent_title) + '</div>' : '') +
                        '<div class="sc-crss-rec-sub sc-muted">' +
                            '<span>' + escapeHTML(formatTime(h.created_at)) + '</span>' +
                            (h.message ? ' · <span>' + escapeHTML(h.message) + '</span>' : '') +
                        '</div>' +
                    '</div>' +
                    '<button type="button" class="ra-act-btn ra-act-btn--rose" data-crss-del-hist="' + escapeHTML(h.id) + '">删除</button>' +
                '</div>'
            );
        }).join('');
    }

    async function deleteHistoryRow(hid) {
        if (!state.historyTaskId || !hid) return;
        try {
            await apiFetch('/rss-tasks/' + state.historyTaskId + '/history/' + hid, { method: 'DELETE' });
            notify('success', '已删除历史记录', '');
            await loadHistory();
            await loadTasks();
        } catch (err) {
            notify('error', '删除历史失败', err.message || String(err));
        }
    }

    async function loadTasks() {
        if (typeof global !== 'undefined' && global.__EP_NAV_IS_ADMIN === false) return;
        state.loading = true;
        try {
            const [tasksResp, cfgResp, sitesResp] = await Promise.all([
                apiFetch('/rss-tasks'),
                apiFetch('/config').catch(() => ({ data: {} })),
                apiFetch('/sites').catch(() => ({ data: [] })),
            ]);
            state.tasks = Array.isArray(tasksResp.data) ? tasksResp.data : (Array.isArray(tasksResp.items) ? tasksResp.items : []);
            state.clients = (cfgResp.data && Array.isArray(cfgResp.data.download_clients)) ? cfgResp.data.download_clients : [];
            state.sites = Array.isArray(sitesResp.data) ? sitesResp.data : [];
            renderTaskList();
        } catch (err) {
            const container = byId('sc-crss-task-list');
            if (container) {
                container.innerHTML = '<div class="sc-crss-meta-err">加载自定义 RSS 任务失败：' + escapeHTML(err.message || String(err)) + '</div>';
            }
        } finally {
            state.loading = false;
        }
    }

    function bindEvents(root, modalHost) {
        const handleClick = e => {
            const target = e && e.target && typeof e.target.closest === 'function' ? e.target : null;
            if (!target) return;

            const closeBtn = target.closest('[data-crss-close]');
            if (closeBtn) {
                closeModal(closeBtn.getAttribute('data-crss-close'));
                return;
            }
            if (target.closest('#sc-crss-btn-refresh')) {
                loadTasks();
                return;
            }
            if (target.closest('#sc-crss-btn-add')) {
                openEditModal(null);
                return;
            }
            if (target.closest('#sc-crss-btn-save')) {
                saveTask();
                return;
            }
            if (target.closest('#sc-crss-btn-dismiss-banner')) {
                state.lastRunResult = null;
                renderRunBanner();
                return;
            }
            if (target.closest('#sc-crss-btn-toggle-import')) {
                const box = byId('sc-crss-import-box');
                if (box) box.classList.toggle('hidden');
                return;
            }
            if (target.closest('#sc-crss-btn-import-run')) {
                importMPState();
                return;
            }

            const recFilterBtn = target.closest('[data-crss-rec-filter]');
            if (recFilterBtn) {
                state.recordsFilter = recFilterBtn.getAttribute('data-crss-rec-filter') || 'all';
                syncRecordsFilterButtons();
                loadRecords();
                return;
            }

            const delRecBtn = target.closest('[data-crss-del-rec]');
            if (delRecBtn) {
                deleteRecord(delRecBtn.getAttribute('data-crss-del-rec'));
                return;
            }

            const delHistBtn = target.closest('[data-crss-del-hist]');
            if (delHistBtn) {
                deleteHistoryRow(delHistBtn.getAttribute('data-crss-del-hist'));
                return;
            }

            const actBtn = target.closest('[data-crss-act]');
            if (actBtn) {
                const act = actBtn.getAttribute('data-crss-act');
                const id = parseInt(actBtn.getAttribute('data-crss-id'), 10);
                const task = state.tasks.find(t => Number(t.id) === id);
                if (!task) return;
                if (act === 'dry_run') runTask(id, true);
                else if (act === 'run') runTask(id, false);
                else if (act === 'records') openRecordsModal(task);
                else if (act === 'history') openHistoryModal(task);
                else if (act === 'edit') openEditModal(task);
                else if (act === 'toggle') toggleTaskEnabled(task);
                else if (act === 'delete') deleteTask(task);
            }
        };

        root.addEventListener('click', handleClick);
        if (modalHost && modalHost !== root) {
            modalHost.addEventListener('click', handleClick);
        }

        const modeSel = byId('sc-crss-f-mode');
        if (modeSel) {
            modeSel.addEventListener('change', syncModeVisibility);
        }
        const recSearch = byId('sc-crss-rec-search');
        if (recSearch) {
            let timer = null;
            recSearch.addEventListener('input', () => {
                state.recordsQuery = String(recSearch.value || '').trim();
                clearTimeout(timer);
                timer = setTimeout(loadRecords, 220);
            });
        }
        const histSel = byId('sc-crss-hist-action');
        if (histSel) {
            histSel.addEventListener('change', () => {
                state.historyActionFilter = String(histSel.value || '');
                loadHistory();
            });
        }
        if (global.document && typeof global.document.addEventListener === 'function') {
            global.document.addEventListener('keydown', ev => {
                if (ev && ev.key === 'Escape') {
                    closeModal('sc-crss-edit-modal');
                    closeModal('sc-crss-records-modal');
                    closeModal('sc-crss-history-modal');
                }
            });
        }
    }

    function init() {
        if (typeof global !== 'undefined' && global.__EP_NAV_IS_ADMIN === false) return;
        if (state.mounted) return;
        const root = byId('sc-pt-custom-rss-root');
        if (!root) return;
        state.mounted = true;
        root.innerHTML = buildShellHTML();

        let modalHost = root;
        const hostContainer = byId('ep-zoom-shell') || (global.document && global.document.body);
        if (global.document && hostContainer && typeof hostContainer.appendChild === 'function' && typeof global.document.createElement === 'function') {
            const wrap = global.document.createElement('div');
            wrap.id = 'sc-pt-custom-rss-modals';
            wrap.innerHTML = buildModalsHTML();
            hostContainer.appendChild(wrap);
            modalHost = wrap;
        } else {
            root.innerHTML += buildModalsHTML();
        }

        bindEvents(root, modalHost);
        loadTasks();
    }

    global.PTCustomRSS = {
        state,
        init,
        loadTasks,
        openEditModal,
        collectEditPayload,
        saveTask,
        runTask,
        deleteTask,
        openRecordsModal,
        openHistoryModal,
        syncModeVisibility,
        escapeHTML,
    };

    if (global.document) {
        if (global.document.readyState === 'loading') {
            global.document.addEventListener('DOMContentLoaded', init);
        } else {
            init();
        }
    }
})(typeof window !== 'undefined' ? window : globalThis);
