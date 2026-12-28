(function (global) {
    'use strict';

    const API_BASE = '/api/subscription-center';
    const POPULAR_SOURCES_META = [
        { key: 'tmdb_trending_movie', label: 'TMDB 本周热门电影', group: 'TMDB' },
        { key: 'tmdb_trending_tv', label: 'TMDB 本周热门剧集', group: 'TMDB' },
        { key: 'tmdb_popular_movie', label: 'TMDB 流行电影', group: 'TMDB' },
        { key: 'tmdb_popular_tv', label: 'TMDB 流行剧集', group: 'TMDB' },
        { key: 'tmdb_on_the_air_tv', label: 'TMDB 正在热播剧集', group: 'TMDB' },
        { key: 'douban_movie', label: '豆瓣热门电影', group: '豆瓣' },
        { key: 'douban_tv', label: '豆瓣热门剧集', group: '豆瓣' },
        { key: 'douban_animation', label: '豆瓣热门动画', group: '豆瓣' },
        { key: 'bangumi_calendar', label: 'Bangumi 当季放送表', group: 'Bangumi' },
    ];

    const state = {
        activeTab: 'contents',
        page: 1,
        pageSize: 20,
        total: 0,
        contents: [],
        selectedContentIDs: new Set(),
        templates: [],
        popularConfig: null,
        popularRuns: [],
        mpMode: 'json',
        mpPreviewItems: [],
        mpSelectedKeys: new Set(),
        activeSearchSubID: 0,
        transferringSlug: '',
        editingContent: null,
        ptLoaded: false,
        ptConfig: null,
        ptClients: [],
        ptSites: [],
        ptAllSubscriptions: [],
        ptSnapshots: [],
        ptSearchCandidates: [],
        ptHistory: [],
        ptMPMode: 'json',
        rhLoaded: false,
        rhProviders: [],
        rhCandidates: [],
        rhSnapshots: [],
        rhActiveSnapshot: null,
        autoLoaded: false,
        autoSubTab: 'tg-tasks',
        autoTGConfig: null,
        autoTasks: [],
        autoTaskHistory: [],
        autoKeywordRules: [],
        autoKeywordHistory: [],
        autoWeComConfig: null,
        autoWeComHistory: [],
        openModalStack: [],
    };

    const MODAL_IDS = [
        'sc-content-modal',
        'sc-backup-import-modal',
        'sc-template-modal',
        'sc-pop-run-modal',
        'sc-search-drawer',
        'sc-pt-site-modal',
        'sc-pt-mp-import-modal',
        'sc-rh-provider-modal',
        'sc-pt-test-modal',
        'sc-auto-task-modal',
        'sc-auto-kw-modal',
    ];

    function escapeHTML(val) {
        return String(val == null ? '' : val)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    function splitCSV(val) {
        return String(val || '')
            .split(/[,，\n]/)
            .map(s => s.trim())
            .filter(Boolean);
    }

    function parseSandboxLines(text) {
        return String(text || '')
            .split(/\r?\n/)
            .map(line => line.trim())
            .filter(Boolean)
            .map(line => {
                const parts = line.split('|');
                const title = (parts[0] || '').trim();
                const sizeGB = parts.length > 1 ? parseFloat(parts[1]) : 0;
                return {
                    title,
                    filename: title,
                    size_gb: Number.isFinite(sizeGB) && sizeGB > 0 ? sizeGB : 0,
                };
            });
    }

    function notify(type, title, msg) {
        if (typeof global.showToast === 'function') {
            global.showToast(type, title, msg || '');
        }
    }

    async function apiFetch(path, options) {
        const opts = Object.assign({ headers: {} }, options || {});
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

    function byId(id) {
        return global.document ? global.document.getElementById(id) : null;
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

    function isConfirmDialogOpen() {
        const doc = global.document;
        if (!doc) return false;
        if (doc.documentElement && doc.documentElement.classList && doc.documentElement.classList.contains('app-confirm-open')) {
            return true;
        }
        if (typeof doc.querySelector === 'function' && doc.querySelector('.app-confirm-root')) {
            return true;
        }
        return false;
    }

    function openModal(id) {
        const el = byId(id);
        if (!el) return;
        el.classList.remove('hidden');
        state.openModalStack = state.openModalStack.filter(item => item !== id);
        state.openModalStack.push(id);
    }

    function closeModal(id) {
        const el = byId(id);
        if (el) el.classList.add('hidden');
        state.openModalStack = state.openModalStack.filter(item => item !== id);
    }

    function closeTopModal() {
        if (isConfirmDialogOpen()) return false;
        for (let i = state.openModalStack.length - 1; i >= 0; i--) {
            const id = state.openModalStack[i];
            const el = byId(id);
            if (el && !el.classList.contains('hidden')) {
                closeModal(id);
                return true;
            }
        }
        for (let i = MODAL_IDS.length - 1; i >= 0; i--) {
            const id = MODAL_IDS[i];
            const el = byId(id);
            if (el && !el.classList.contains('hidden')) {
                closeModal(id);
                return true;
            }
        }
        return false;
    }

    function syncKPIActiveState() {
        const doc = global.document;
        if (!doc || typeof doc.querySelectorAll !== 'function') return;
        const q = byId('sc-filter-q') ? byId('sc-filter-q').value.trim() : '';
        const mt = byId('sc-filter-media-type') ? byId('sc-filter-media-type').value : '';
        const status = byId('sc-filter-status') ? byId('sc-filter-status').value : '';
        const src = byId('sc-filter-source') ? byId('sc-filter-source').value : '';
        const isAll = !q && !mt && !status && !src;
        doc.querySelectorAll('[data-sc-kpi]').forEach(btn => {
            const kind = btn.getAttribute('data-sc-kpi');
            let active = false;
            if (kind === 'all') active = isAll;
            else if (kind === 'active') active = status === 'active';
            else if (kind === 'movie') active = mt === 'movie';
            else if (kind === 'tv') active = mt === 'tv';
            btn.classList.toggle('is-active', active);
        });
    }

    function applyKPIFilter(kind) {
        const qEl = byId('sc-filter-q');
        const mtEl = byId('sc-filter-media-type');
        const stEl = byId('sc-filter-status');
        const srcEl = byId('sc-filter-source');
        if (kind === 'all') {
            if (qEl) qEl.value = '';
            if (mtEl) mtEl.value = '';
            if (stEl) stEl.value = '';
            if (srcEl) srcEl.value = '';
        } else if (kind === 'active') {
            if (stEl) stEl.value = stEl.value === 'active' ? '' : 'active';
        } else if (kind === 'movie') {
            if (mtEl) mtEl.value = mtEl.value === 'movie' ? '' : 'movie';
        } else if (kind === 'tv') {
            if (mtEl) mtEl.value = mtEl.value === 'tv' ? '' : 'tv';
        }
        state.page = 1;
        syncKPIActiveState();
        return loadContents();
    }

    function switchTab(tab) {
        state.activeTab = tab;
        const panels = ['contents', 'templates', 'popular', 'mp-import', 'pt', 'providers', 'automation'];
        panels.forEach(name => {
            const p = byId('sc-panel-' + name);
            if (p) p.classList.toggle('hidden', name !== tab);
        });
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-tab]').forEach(btn => {
                const active = btn.getAttribute('data-sc-tab') === tab;
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-selected', active ? 'true' : 'false');
            });
        }
        if (tab === 'popular' && !state.popularConfig) {
            loadPopularTab();
        }
        if (tab === 'pt') {
            populatePTSearchSubscriptions();
            if (!state.ptLoaded) {
                loadPTTab();
            } else {
                loadPTSubscriptionOptions();
            }
        }
        if (tab === 'providers') {
            populateRHSearchSubscriptions();
            if (!state.rhLoaded) {
                loadProvidersTab();
            } else {
                loadPTSubscriptionOptions();
            }
        }
        if (tab === 'automation' && !state.autoLoaded) {
            loadAutomationTab();
        }
    }

    function populateTemplateSelects() {
        const selectIds = [
            'sc-f-template-id',
            'sc-batch-template-select',
            'sc-sandbox-template',
            'sc-pop-movie-tpl',
            'sc-pop-tv-tpl',
            'sc-mp-target-template',
        ];
        selectIds.forEach(id => {
            const el = byId(id);
            if (!el) return;
            const prev = el.value;
            const placeholder = id === 'sc-sandbox-template' ? '不使用模板（仅测自定义正则）' : '使用默认规则模板';
            let html = '<option value="">' + escapeHTML(placeholder) + '</option>';
            state.templates.forEach(tpl => {
                const tag = tpl.is_default ? ' [默认]' : '';
                html += '<option value="' + escapeHTML(tpl.id) + '">' + escapeHTML(tpl.name + tag) + '</option>';
            });
            el.innerHTML = html;
            if (prev) el.value = prev;
            if (id === 'sc-sandbox-template' && !el.value && state.templates.length > 0) {
                el.value = String(state.templates[0].id);
            }
        });
    }

    // ==================== Tab 1: Content Subscriptions ====================

    async function loadContents() {
        const q = byId('sc-filter-q') ? byId('sc-filter-q').value.trim() : '';
        const mt = byId('sc-filter-media-type') ? byId('sc-filter-media-type').value : '';
        const status = byId('sc-filter-status') ? byId('sc-filter-status').value : '';
        const src = byId('sc-filter-source') ? byId('sc-filter-source').value : '';
        const params = new URLSearchParams();
        params.set('page', String(state.page));
        params.set('page_size', String(state.pageSize));
        if (q) params.set('q', q);
        if (mt) params.set('media_type', mt);
        if (status) params.set('status', status);
        if (src) params.set('source_tag', src);

        try {
            const res = await apiFetch('/contents?' + params.toString());
            const data = res.data || res;
            state.contents = Array.isArray(data.items) ? data.items : [];
            state.total = Number(data.total || 0);
            renderContentStats(data.stats || {});
            syncKPIActiveState();
            renderContentsTable();
            populatePTSearchSubscriptions();
        } catch (err) {
            notify('error', '加载订阅失败', err.message);
        }
    }

    function renderContentStats(stats) {
        const set = (id, val) => {
            const el = byId(id);
            if (el) el.textContent = String(val || 0);
        };
        set('sc-stat-total', stats.total);
        set('sc-stat-active', stats.active);
        set('sc-stat-movies', stats.movies);
        set('sc-stat-tv', stats.tv_shows);
    }

    function syncBatchBar() {
        const bar = byId('sc-batch-bar');
        const cnt = byId('sc-batch-count');
        if (cnt) cnt.textContent = String(state.selectedContentIDs.size);
        if (bar) bar.classList.toggle('hidden', state.selectedContentIDs.size === 0);
    }

    function renderContentsTable() {
        const tbody = byId('sc-contents-tbody');
        if (!tbody) return;
        const pageInfo = byId('sc-contents-page-info');
        if (pageInfo) {
            const totalPages = Math.max(1, Math.ceil(state.total / state.pageSize));
            pageInfo.textContent = '共 ' + state.total + ' 条 · 第 ' + state.page + ' / ' + totalPages + ' 页';
        }
        if (state.contents.length === 0) {
            tbody.innerHTML = '<tr><td colspan="6" class="text-center py-10 sc-muted">暂无匹配的订阅记录，点击右上角「添加订阅」开始追更</td></tr>';
            syncBatchBar();
            return;
        }
        tbody.innerHTML = state.contents.map(item => {
            const checked = state.selectedContentIDs.has(item.id) ? 'checked' : '';
            const mtChip = item.media_type === 'tv'
                ? '<span class="sc-chip sc-chip-primary">剧集' + (item.season > 0 ? ' S' + escapeHTML(item.season) : '') + '</span>'
                : '<span class="sc-chip sc-chip-neutral">电影</span>';
            const srcMap = { manual: '手动', popular: '榜单', mp_import: 'MP导入' };
            const srcChip = '<span class="sc-chip sc-chip-neutral">' + escapeHTML(srcMap[item.source_tag] || item.source_tag) + '</span>';
            const statusChip = item.status === 'completed'
                ? '<span class="sc-chip sc-chip-success">已完成</span>'
                : (item.enabled && item.status === 'active'
                    ? '<span class="sc-chip sc-chip-success">追更中</span>'
                    : '<span class="sc-chip sc-chip-warning">已暂停</span>');
            const metaLine = [
                item.year > 0 ? String(item.year) : '',
                item.tmdb_id > 0 ? 'TMDB:' + item.tmdb_id : '',
                item.original_title && item.original_title !== item.title ? item.original_title : '',
            ].filter(Boolean).join(' · ');
            return '<tr>'
                + '<td><input type="checkbox" data-sc-select-id="' + escapeHTML(item.id) + '" ' + checked + '></td>'
                + '<td><div class="font-bold text-[14px]">' + escapeHTML(item.title) + '</div>'
                + (metaLine ? '<div class="text-[11px] sc-muted mt-0.5">' + escapeHTML(metaLine) + '</div>' : '') + '</td>'
                + '<td><div class="flex flex-wrap gap-1">' + mtChip + srcChip + '</div></td>'
                + '<td><div class="text-[12px] font-bold">' + escapeHTML(item.rule_template_name || '默认规则模板') + '</div>'
                + '<div class="text-[11px] sc-muted font-mono mt-0.5">' + escapeHTML(item.effective_save_dir || (item.media_type === 'tv' ? '/115转存/剧集' : '/115转存/电影')) + '</div></td>'
                + '<td><div class="flex items-center gap-1.5">' + statusChip + '<span class="text-[11px] sc-muted">命中 ' + escapeHTML(item.match_count || 0) + '</span></div></td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-action="search" data-sc-id="' + escapeHTML(item.id) + '"><i class="fa-solid fa-magnifying-glass"></i><span>搜索</span></button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-action="edit" data-sc-id="' + escapeHTML(item.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-action="delete" data-sc-id="' + escapeHTML(item.id) + '">删除</button>'
                + '</div></td></tr>';
        }).join('');
        syncBatchBar();
    }

    function openContentModal(item) {
        state.editingContent = item || null;
        const titleEl = byId('sc-content-modal-title');
        if (titleEl) titleEl.textContent = item ? '编辑内容订阅' : '添加内容订阅';
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        setVal('sc-f-id', item ? item.id : '');
        setVal('sc-f-title', item ? item.title : '');
        setVal('sc-f-original-title', item ? item.original_title : '');
        setVal('sc-f-media-type', item ? item.media_type : 'movie');
        setVal('sc-f-tmdb-id', item ? item.tmdb_id : 0);
        setVal('sc-f-year', item ? item.year : 0);
        setVal('sc-f-season', item ? item.season : 0);
        setVal('sc-f-template-id', item && item.rule_template_id ? item.rule_template_id : '');
        setVal('sc-f-status', item ? item.status : 'active');
        setVal('sc-f-save-dir', item ? item.save_dir_override : '');
        setVal('sc-f-include-regex', item ? item.include_regex : '');
        setVal('sc-f-exclude-regex', item ? item.exclude_regex : '');
        setVal('sc-f-poster-path', item ? item.poster_path : '');
        setVal('sc-f-overview', item ? item.overview : '');
        const en = byId('sc-f-enabled');
        if (en) en.checked = item ? !!item.enabled : true;
        const tmdbRes = byId('sc-tmdb-search-results');
        if (tmdbRes) { tmdbRes.innerHTML = ''; tmdbRes.classList.add('hidden'); }
        openModal('sc-content-modal');
    }

    async function saveContentFromModal() {
        const id = Number(byId('sc-f-id') ? byId('sc-f-id').value : 0);
        const tplRaw = byId('sc-f-template-id') ? byId('sc-f-template-id').value : '';
        const editing = (id > 0 && state.editingContent && state.editingContent.id === id) ? state.editingContent : null;
        const payload = {
            title: byId('sc-f-title').value.trim(),
            original_title: byId('sc-f-original-title').value.trim(),
            media_type: byId('sc-f-media-type').value,
            tmdb_id: Number(byId('sc-f-tmdb-id').value || 0),
            year: Number(byId('sc-f-year').value || 0),
            season: Number(byId('sc-f-season').value || 0),
            rule_template_id: tplRaw ? Number(tplRaw) : null,
            status: byId('sc-f-status').value,
            save_dir_override: byId('sc-f-save-dir').value.trim(),
            include_regex: byId('sc-f-include-regex').value.trim(),
            exclude_regex: byId('sc-f-exclude-regex').value.trim(),
            poster_path: byId('sc-f-poster-path').value.trim(),
            overview: byId('sc-f-overview').value.trim(),
            enabled: byId('sc-f-enabled').checked,
        };
        if (editing) {
            if (editing.imdb_id) payload.imdb_id = editing.imdb_id;
            if (typeof editing.start_episode === 'number') payload.start_episode = editing.start_episode;
            if (typeof editing.total_episodes === 'number') payload.total_episodes = editing.total_episodes;
            if (Array.isArray(editing.downloaded_episodes)) payload.downloaded_episodes = editing.downloaded_episodes.slice();
            if (editing.rule_config && typeof editing.rule_config === 'object') payload.rule_config = editing.rule_config;
        }
        try {
            if (id > 0) {
                await apiFetch('/contents/' + id, { method: 'PUT', body: payload });
                notify('success', '更新成功', '订阅已保存');
            } else {
                await apiFetch('/contents', { method: 'POST', body: payload });
                notify('success', '创建成功', '订阅已添加');
            }
            state.editingContent = null;
            closeModal('sc-content-modal');
            await loadContents();
        } catch (err) {
            notify('error', '保存订阅失败', err.message);
        }
    }

    async function searchTMDBForModal() {
        const input = byId('sc-tmdb-search-input');
        const box = byId('sc-tmdb-search-results');
        if (!input || !box) return;
        const query = input.value.trim();
        if (!query) return;
        box.classList.remove('hidden');
        box.innerHTML = '<div class="text-[12px] sc-muted py-2">正在检索 TMDB...</div>';
        try {
            const res = await global.fetch('/api/requests/search?query=' + encodeURIComponent(query));
            let data = {};
            try {
                data = await res.json();
            } catch (_) {}
            if (!res.ok || data.status === 'error') {
                throw new Error(data.message || data.error || ('TMDB 搜索失败 HTTP ' + res.status));
            }
            const items = Array.isArray(data.data) ? data.data : (Array.isArray(data.results) ? data.results : []);
            if (items.length === 0) {
                box.innerHTML = '<div class="text-[12px] sc-muted py-2">未找到匹配的 TMDB 条目</div>';
                return;
            }
            box.innerHTML = items.slice(0, 8).map((m, idx) => {
                const mt = (m.media_type === 'tv' || m.type === 'tv') ? 'tv' : 'movie';
                const yr = m.year || (m.release_date || m.first_air_date || '').slice(0, 4);
                return '<button type="button" data-sc-tmdb-pick="' + idx + '" class="sc-tmdb-pick-btn">'
                    + '<span class="text-xs font-bold truncate">' + escapeHTML(m.title || m.name) + ' <span class="sc-muted">(' + escapeHTML(yr || '-') + ')</span></span>'
                    + '<span class="sc-chip sc-chip-primary shrink-0">' + (mt === 'tv' ? '剧集' : '电影') + ' #' + escapeHTML(m.tmdb_id || m.id) + '</span>'
                    + '</button>';
            }).join('');
            box._items = items.slice(0, 8);
        } catch (err) {
            box.innerHTML = '<div class="text-xs sc-danger-text py-2">' + escapeHTML(err.message) + '</div>';
        }
    }

    async function runBatchContents(action) {
        const ids = Array.from(state.selectedContentIDs);
        if (ids.length === 0) return;
        if (action === 'delete') {
            const ok = await confirmAction({
                type: 'danger',
                title: '批量删除订阅',
                message: '确认删除选中的 ' + ids.length + ' 条订阅吗？',
                confirmText: '确认删除',
            });
            if (!ok) return;
        }
        const body = { action, ids };
        if (action === 'apply_template') {
            const raw = byId('sc-batch-template-select') ? byId('sc-batch-template-select').value : '';
            body.rule_template_id = raw ? Number(raw) : null;
        }
        try {
            const res = await apiFetch('/contents/batch', { method: 'POST', body });
            state.selectedContentIDs.clear();
            notify('success', '批量操作完成', '已处理 ' + ((res.data && res.data.affected) || ids.length) + ' 条订阅');
            await loadContents();
        } catch (err) {
            notify('error', '批量操作失败', err.message);
        }
    }

    async function exportBackupJSON() {
        try {
            const res = await apiFetch('/contents/backup/export');
            const payload = res.data || res;
            const jsonText = JSON.stringify(payload, null, 2);
            if (global.Blob && global.URL && global.URL.createObjectURL && global.document) {
                const blob = new global.Blob([jsonText], { type: 'application/json;charset=utf-8' });
                const url = global.URL.createObjectURL(blob);
                const a = global.document.createElement('a');
                a.href = url;
                a.download = 'mediahub-subscriptions-backup.json';
                global.document.body.appendChild(a);
                a.click();
                a.remove();
                global.URL.revokeObjectURL(url);
            }
            notify('success', '导出成功', '已导出不含密钥的订阅 JSON 备份');
        } catch (err) {
            notify('error', '导出失败', err.message);
        }
    }

    async function importBackupJSON() {
        const raw = byId('sc-backup-json-input') ? byId('sc-backup-json-input').value.trim() : '';
        const mode = byId('sc-backup-mode') ? byId('sc-backup-mode').value : 'skip_existing';
        if (!raw) {
            notify('warning', '缺少数据', '请粘贴或选择 JSON 备份内容');
            return;
        }
        let parsed;
        try {
            parsed = JSON.parse(raw);
        } catch (err) {
            notify('error', 'JSON 格式无效', err.message);
            return;
        }
        const body = Array.isArray(parsed)
            ? { mode, subscriptions: parsed }
            : { mode, backup: parsed, subscriptions: parsed.subscriptions || parsed.items || [] };
        try {
            const res = await apiFetch('/contents/backup/import', { method: 'POST', body });
            const d = res.data || {};
            closeModal('sc-backup-import-modal');
            notify('success', '备份导入完成', '新增 ' + (d.added || 0) + ' / 更新 ' + (d.updated || 0) + ' / 跳过 ' + (d.skipped || 0));
            await loadContents();
        } catch (err) {
            notify('error', '备份导入失败', err.message);
        }
    }

    async function openSearchDrawer(subID, autoTransfer, candidateSlug, triggerBtn) {
        if (autoTransfer && state.transferringSlug) {
            return;
        }
        state.activeSearchSubID = subID;
        const sub = state.contents.find(c => c.id === subID);
        const titleEl = byId('sc-drawer-title');
        const subEl = byId('sc-drawer-subtitle');
        const bodyEl = byId('sc-drawer-body');
        if (titleEl) titleEl.textContent = '候选搜索 · ' + (sub ? sub.title : ('#' + subID));
        if (subEl) subEl.textContent = autoTransfer ? '正在提交 115 转存...' : '正在并发检索可用资源源并执行规则过滤打分...';
        if (bodyEl && !autoTransfer) {
            bodyEl.innerHTML = '<div class="py-10 text-center sc-muted">正在搜索候选资源...</div>';
        }
        if (autoTransfer) {
            state.transferringSlug = candidateSlug || '__auto__';
            if (triggerBtn) {
                triggerBtn.disabled = true;
                triggerBtn.textContent = '转存中...';
            }
        }
        openModal('sc-search-drawer');
        try {
            const reqBody = { auto_transfer: !!autoTransfer };
            if (candidateSlug) reqBody.candidate_slug = candidateSlug;
            const res = await apiFetch('/contents/' + subID + '/search', { method: 'POST', body: reqBody });
            const d = res.data || {};
            if (subEl) {
                subEl.textContent = '目标目录: ' + (d.save_dir || '-') + ' · 命中 ' + (d.matched_count || 0) + ' / 共 ' + (d.total_candidates || 0) + ' 条';
            }
            if (d.transfer) {
                notify(d.transfer.success ? 'success' : 'error', d.transfer.success ? '115 转存已提交' : '115 转存未成功', d.transfer.message || d.transfer.error || '');
            }
            renderSearchCandidates(d);
            await loadContents();
        } catch (err) {
            if (bodyEl) bodyEl.innerHTML = '<div class="sc-chip sc-chip-danger">' + escapeHTML(err.message) + '</div>';
            notify('error', '搜索失败', err.message);
        } finally {
            if (autoTransfer) {
                state.transferringSlug = '';
                if (triggerBtn) {
                    triggerBtn.disabled = false;
                }
            }
        }
    }

    function renderSearchCandidates(data) {
        const bodyEl = byId('sc-drawer-body');
        if (!bodyEl) return;
        const cands = Array.isArray(data.candidates) ? data.candidates : [];
        let html = '';
        if (data.transfer) {
            const cls = data.transfer.success ? 'sc-chip-success' : 'sc-chip-danger';
            html += '<div class="sc-surface-tonal p-3 space-y-1"><span class="sc-chip ' + cls + '">'
                + (data.transfer.success ? '转存已提交' : '转存失败') + '</span>'
                + '<div class="text-[12px] font-bold mt-1">' + escapeHTML(data.transfer.message || data.transfer.error || '') + '</div>'
                + '<div class="text-[11px] sc-muted font-mono">目标目录: ' + escapeHTML(data.transfer.target_path || '') + '</div></div>';
        }
        if (cands.length === 0) {
            html += '<div class="py-10 text-center sc-muted text-[13px]">未检索到候选资源（可在插件中心配置 HDHive / 好好看 / TG 频道源）</div>';
            bodyEl.innerHTML = html;
            return;
        }
        html += cands.map(c => {
            const tags = (c.matched_tags || []).map(t => '<span class="sc-chip sc-chip-primary">' + escapeHTML(t) + '</span>').join(' ');
            const stateBadge = c.matched
                ? '<span class="sc-chip sc-chip-success">命中 · 评分 ' + escapeHTML(c.score) + '</span>'
                : '<span class="sc-chip sc-chip-danger">淘汰</span>';
            const slug = String(c.slug || '').trim();
            const transferBtnHtml = slug
                ? '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-transfer-slug="' + escapeHTML(slug) + '"><i class="fa-solid fa-cloud-arrow-up"></i><span>手动转存至 115</span></button>'
                : '<button type="button" class="ra-act-btn ra-act-btn--slate" disabled title="该候选缺少资源标识，无法触发转存"><i class="fa-solid fa-ban"></i><span>缺少标识</span></button>';
            return '<div class="sc-surface-tonal space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div class="font-bold text-[13px] break-all">' + escapeHTML(c.title) + '</div>'
                + '<div class="shrink-0">' + stateBadge + '</div></div>'
                + '<div class="flex flex-wrap items-center gap-1.5 text-[11px]">'
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.provider || 'source') + '</span>'
                + (c.share_size ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.share_size) + '</span>' : '')
                + tags + '</div>'
                + (c.reject_reason ? '<div class="text-[11px] sc-danger-text">淘汰原因：' + escapeHTML(c.reject_reason) + '</div>' : '')
                + '<div class="flex justify-end">'
                + transferBtnHtml + '</div></div>';
        }).join('');
        bodyEl.innerHTML = html;
    }

    // ==================== Tab 2: Rule Templates & Sandbox ====================

    async function loadTemplates() {
        try {
            const res = await apiFetch('/rule-templates');
            state.templates = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            populateTemplateSelects();
            renderTemplatesList();
        } catch (err) {
            notify('error', '加载规则模板失败', err.message);
        }
    }

    function renderTemplatesList() {
        const container = byId('sc-templates-list');
        if (!container) return;
        if (state.templates.length === 0) {
            container.innerHTML = '<div class="py-8 text-center sc-muted text-[13px]">暂无规则模板</div>';
            return;
        }
        container.innerHTML = state.templates.map(tpl => {
            const cfg = tpl.rule_config || {};
            const resTags = (cfg.resolutions || []).map(r => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(r) + '</span>').join(' ');
            const isoOn = cfg.allow_single_iso !== false;
            const discOn = cfg.block_disc_fragments !== false;
            return '<div class="sc-surface-tonal p-3.5 space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div><div class="font-bold text-[14px] flex flex-wrap items-center gap-1.5">'
                + '<span>' + escapeHTML(tpl.name) + '</span>'
                + (tpl.is_default ? '<span class="sc-chip sc-chip-primary">默认模板</span>' : '')
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(tpl.media_type) + '</span>'
                + '</div><p class="text-[12px] sc-muted mt-1">' + escapeHTML(tpl.description || '') + '</p></div>'
                + '<div class="flex gap-1.5 shrink-0">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-tpl-action="sandbox" data-sc-id="' + escapeHTML(tpl.id) + '">沙盒</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-tpl-action="edit" data-sc-id="' + escapeHTML(tpl.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-tpl-action="delete" data-sc-id="' + escapeHTML(tpl.id) + '">删除</button>'
                + '</div></div>'
                + '<div class="flex flex-wrap gap-1.5">'
                + (isoOn ? '<span class="sc-chip sc-chip-success">放行单文件 ISO</span>' : '<span class="sc-chip sc-chip-warning">禁止 ISO</span>')
                + (discOn ? '<span class="sc-chip sc-chip-success">防原盘目录碎片</span>' : '')
                + resTags + '</div></div>';
        }).join('');
    }

    function openTemplateModal(tpl) {
        const titleEl = byId('sc-tpl-modal-title');
        if (titleEl) titleEl.textContent = tpl ? '编辑规则模板' : '新建规则模板';
        const cfg = (tpl && tpl.rule_config) || {};
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        setVal('sc-tpl-id', tpl ? tpl.id : '');
        setVal('sc-tpl-name', tpl ? tpl.name : '');
        setVal('sc-tpl-media-type', tpl ? tpl.media_type : 'all');
        setVal('sc-tpl-desc', tpl ? tpl.description : '');
        setVal('sc-tpl-resolutions', (cfg.resolutions || []).join(', '));
        setVal('sc-tpl-hdr-pref', (cfg.hdr_preferred || []).join(', '));
        setVal('sc-tpl-hdr-excl', (cfg.hdr_excluded || []).join(', '));
        setVal('sc-tpl-codec-pref', (cfg.codecs_preferred || []).join(', '));
        setVal('sc-tpl-codec-excl', (cfg.codecs_excluded || []).join(', '));
        setVal('sc-tpl-must-inc', (cfg.must_include || []).join(', '));
        setVal('sc-tpl-must-exc', tpl ? (cfg.must_exclude || []).join(', ') : '/BDMV/, /VIDEO_TS/, .m2ts, .vob, 澳门新葡京, 博彩, 性感荷官');
        setVal('sc-tpl-inc-re', tpl ? (tpl.include_regex || cfg.include_regex || '') : '');
        setVal('sc-tpl-exc-re', tpl ? (tpl.exclude_regex || cfg.exclude_regex || '') : '');
        setVal('sc-tpl-min-gb', cfg.min_size_gb || 0);
        setVal('sc-tpl-max-gb', cfg.max_size_gb || 0);
        if (byId('sc-tpl-allow-iso')) byId('sc-tpl-allow-iso').checked = cfg.allow_single_iso !== false;
        if (byId('sc-tpl-block-disc')) byId('sc-tpl-block-disc').checked = cfg.block_disc_fragments !== false;
        if (byId('sc-tpl-is-default')) byId('sc-tpl-is-default').checked = !!(tpl && tpl.is_default);
        openModal('sc-template-modal');
    }

    async function saveTemplateFromModal() {
        const id = Number(byId('sc-tpl-id') ? byId('sc-tpl-id').value : 0);
        const payload = {
            name: byId('sc-tpl-name').value.trim(),
            media_type: byId('sc-tpl-media-type').value,
            description: byId('sc-tpl-desc').value.trim(),
            is_default: byId('sc-tpl-is-default').checked,
            include_regex: byId('sc-tpl-inc-re').value.trim(),
            exclude_regex: byId('sc-tpl-exc-re').value.trim(),
            rule_config: {
                resolutions: splitCSV(byId('sc-tpl-resolutions').value),
                hdr_preferred: splitCSV(byId('sc-tpl-hdr-pref').value),
                hdr_excluded: splitCSV(byId('sc-tpl-hdr-excl').value),
                codecs_preferred: splitCSV(byId('sc-tpl-codec-pref').value),
                codecs_excluded: splitCSV(byId('sc-tpl-codec-excl').value),
                must_include: splitCSV(byId('sc-tpl-must-inc').value),
                must_exclude: splitCSV(byId('sc-tpl-must-exc').value),
                min_size_gb: Number(byId('sc-tpl-min-gb').value || 0),
                max_size_gb: Number(byId('sc-tpl-max-gb').value || 0),
                allow_single_iso: byId('sc-tpl-allow-iso').checked,
                block_disc_fragments: byId('sc-tpl-block-disc').checked,
            },
        };
        try {
            if (id > 0) {
                await apiFetch('/rule-templates/' + id, { method: 'PUT', body: payload });
                notify('success', '更新成功', '规则模板已保存');
            } else {
                await apiFetch('/rule-templates', { method: 'POST', body: payload });
                notify('success', '创建成功', '规则模板已创建');
            }
            closeModal('sc-template-modal');
            await loadTemplates();
        } catch (err) {
            notify('error', '保存规则模板失败', err.message);
        }
    }

    async function runRuleSandbox(compileOnly) {
        const tplRaw = byId('sc-sandbox-template') ? byId('sc-sandbox-template').value : '';
        const body = {
            template_id: tplRaw ? Number(tplRaw) : null,
            include_regex: byId('sc-sandbox-include-regex') ? byId('sc-sandbox-include-regex').value.trim() : '',
            exclude_regex: byId('sc-sandbox-exclude-regex') ? byId('sc-sandbox-exclude-regex').value.trim() : '',
        };
        const summaryEl = byId('sc-sandbox-summary');
        const resultsEl = byId('sc-sandbox-results');
        try {
            if (compileOnly) {
                await apiFetch('/rule-templates/compile', { method: 'POST', body });
                if (summaryEl) summaryEl.textContent = '规则编译校验通过';
                notify('success', '编译成功', '规则配置与正则表达式语法合法');
                return;
            }
            body.samples = parseSandboxLines(byId('sc-sandbox-samples') ? byId('sc-sandbox-samples').value : '');
            const res = await apiFetch('/rule-templates/test', { method: 'POST', body });
            const d = res.data || {};
            if (summaryEl) summaryEl.textContent = '命中 ' + (d.matched_count || 0) + ' / ' + (d.total || 0);
            if (resultsEl) {
                resultsEl.innerHTML = (d.results || []).map(r => {
                    const badge = r.matched
                        ? '<span class="sc-chip sc-chip-success">命中 · 评分 ' + escapeHTML(r.score) + '</span>'
                        : '<span class="sc-chip sc-chip-danger">拦截</span>';
                    const tags = (r.matched_tags || []).map(t => '<span class="sc-chip sc-chip-primary">' + escapeHTML(t) + '</span>').join(' ');
                    return '<div class="sc-surface-tonal p-3 space-y-1.5">'
                        + '<div class="flex items-start justify-between gap-2">'
                        + '<span class="font-mono text-[12px] font-bold break-all">' + escapeHTML(r.title) + '</span>'
                        + '<span class="shrink-0">' + badge + '</span></div>'
                        + (tags ? '<div class="flex flex-wrap gap-1">' + tags + '</div>' : '')
                        + (r.reject_reason ? '<div class="text-[11px] sc-danger-text">' + escapeHTML(r.reject_reason) + '</div>' : '')
                        + '</div>';
                }).join('');
            }
        } catch (err) {
            if (summaryEl) summaryEl.textContent = '校验失败: ' + err.message;
            notify('error', '规则校验失败', err.message);
        }
    }

    // ==================== Tab 3: Popular Auto-Subscription ====================

    async function loadPopularTab() {
        try {
            const [cfgRes, runsRes] = await Promise.all([
                apiFetch('/popular/config'),
                apiFetch('/popular/runs?limit=20'),
            ]);
            state.popularConfig = cfgRes.data || {};
            state.popularRuns = Array.isArray(runsRes.data) ? runsRes.data : [];
            renderPopularConfig();
            renderPopularRuns();
        } catch (err) {
            notify('error', '加载榜单配置失败', err.message);
        }
    }

    function renderPopularConfig() {
        const cfg = state.popularConfig || {};
        if (byId('sc-pop-enabled')) byId('sc-pop-enabled').checked = !!cfg.enabled;
        if (byId('sc-pop-dry-default')) byId('sc-pop-dry-default').checked = cfg.dry_run_default !== false;
        if (byId('sc-pop-skip-lib')) byId('sc-pop-skip-lib').checked = cfg.skip_in_library !== false;
        if (byId('sc-pop-skip-exist')) byId('sc-pop-skip-exist').checked = cfg.skip_existing_subscription !== false;
        if (byId('sc-pop-cron')) byId('sc-pop-cron').value = cfg.cron_expr || '0 */6 * * *';
        if (byId('sc-pop-interval')) byId('sc-pop-interval').value = String(cfg.interval_minutes || 360);
        if (byId('sc-pop-max-add')) byId('sc-pop-max-add').value = String(cfg.max_add_per_run || 10);
        if (byId('sc-pop-movie-tpl')) byId('sc-pop-movie-tpl').value = cfg.default_movie_template_id ? String(cfg.default_movie_template_id) : '';
        if (byId('sc-pop-tv-tpl')) byId('sc-pop-tv-tpl').value = cfg.default_tv_template_id ? String(cfg.default_tv_template_id) : '';

        const grid = byId('sc-pop-sources-grid');
        if (!grid) return;
        const sources = cfg.sources || {};
        grid.innerHTML = POPULAR_SOURCES_META.map(meta => {
            const sc = sources[meta.key] || { enabled: false, min_rating: 7.0, min_year: 2020, max_items: 10 };
            return '<div class="sc-surface-tonal p-3 space-y-2" data-sc-source-card="' + escapeHTML(meta.key) + '">'
                + '<label class="flex items-center justify-between gap-2 cursor-pointer">'
                + '<span class="text-[13px] font-bold">' + escapeHTML(meta.label) + ' <span class="sc-chip sc-chip-neutral ml-1">' + escapeHTML(meta.group) + '</span></span>'
                + '<input type="checkbox" data-sc-src-field="enabled" ' + (sc.enabled ? 'checked' : '') + '></label>'
                + '<div class="grid grid-cols-3 gap-2">'
                + '<div><label class="block text-[10px] sc-muted mb-1">最低评分</label><input type="number" step="0.1" min="0" max="10" data-sc-src-field="min_rating" class="sc-input sc-input--sm" value="' + escapeHTML(sc.min_rating || 0) + '"></div>'
                + '<div><label class="block text-[10px] sc-muted mb-1">最早年份</label><input type="number" min="0" max="2100" data-sc-src-field="min_year" class="sc-input sc-input--sm" value="' + escapeHTML(sc.min_year || 0) + '"></div>'
                + '<div><label class="block text-[10px] sc-muted mb-1">最大抓取</label><input type="number" min="1" max="50" data-sc-src-field="max_items" class="sc-input sc-input--sm" value="' + escapeHTML(sc.max_items || 10) + '"></div>'
                + '</div></div>';
        }).join('');
    }

    function collectPopularConfig() {
        const sources = {};
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-source-card]').forEach(card => {
                const key = card.getAttribute('data-sc-source-card');
                sources[key] = {
                    enabled: !!card.querySelector('[data-sc-src-field="enabled"]').checked,
                    min_rating: Number(card.querySelector('[data-sc-src-field="min_rating"]').value || 0),
                    min_year: Number(card.querySelector('[data-sc-src-field="min_year"]').value || 0),
                    max_items: Number(card.querySelector('[data-sc-src-field="max_items"]').value || 10),
                };
            });
        }
        const mTpl = byId('sc-pop-movie-tpl') ? byId('sc-pop-movie-tpl').value : '';
        const tTpl = byId('sc-pop-tv-tpl') ? byId('sc-pop-tv-tpl').value : '';
        return {
            enabled: byId('sc-pop-enabled') ? byId('sc-pop-enabled').checked : false,
            dry_run_default: byId('sc-pop-dry-default') ? byId('sc-pop-dry-default').checked : true,
            skip_in_library: byId('sc-pop-skip-lib') ? byId('sc-pop-skip-lib').checked : true,
            skip_existing_subscription: byId('sc-pop-skip-exist') ? byId('sc-pop-skip-exist').checked : true,
            cron_expr: byId('sc-pop-cron') ? byId('sc-pop-cron').value.trim() : '0 */6 * * *',
            interval_minutes: Number(byId('sc-pop-interval') ? byId('sc-pop-interval').value : 360),
            max_add_per_run: Number(byId('sc-pop-max-add') ? byId('sc-pop-max-add').value : 10),
            default_movie_template_id: mTpl ? Number(mTpl) : null,
            default_tv_template_id: tTpl ? Number(tTpl) : null,
            sources,
        };
    }

    async function savePopularConfig() {
        try {
            const res = await apiFetch('/popular/config', { method: 'PUT', body: collectPopularConfig() });
            state.popularConfig = res.data;
            notify('success', '保存成功', '榜单自动订阅配置已更新');
        } catch (err) {
            notify('error', '保存配置失败', err.message);
        }
    }

    async function triggerPopularRun(dryRun) {
        try {
            const res = await apiFetch('/popular/run', { method: 'POST', body: { dry_run: !!dryRun } });
            const run = res.data || {};
            notify('success', dryRun ? 'Dry-Run 完成' : '榜单自动订阅执行完成', '抓取 ' + (run.fetched_count || 0) + ' · 新增 ' + (run.added_count || 0) + ' · 预演命中 ' + (run.would_add_count || 0));
            await loadPopularTab();
            if (!dryRun) await loadContents();
            if (run.id) await openPopularRunDetail(run.id);
        } catch (err) {
            notify('error', '执行失败', err.message);
        }
    }

    function renderPopularRuns() {
        const tbody = byId('sc-pop-runs-tbody');
        if (!tbody) return;
        if (state.popularRuns.length === 0) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-8 sc-muted">暂无运行记录</td></tr>';
            return;
        }
        tbody.innerHTML = state.popularRuns.map(run => {
            const statusCls = run.status === 'completed' ? 'sc-chip-success' : (run.status === 'partial' ? 'sc-chip-warning' : 'sc-chip-danger');
            return '<tr>'
                + '<td><div class="font-bold">#' + escapeHTML(run.id) + '</div><div class="text-[11px] sc-muted">' + escapeHTML((run.started_at || '').slice(0, 19).replace('T', ' ')) + '</div></td>'
                + '<td><span class="sc-chip ' + (run.dry_run ? 'sc-chip-neutral' : 'sc-chip-primary') + '">' + (run.dry_run ? 'Dry-Run' : '真实入库') + '</span></td>'
                + '<td><span class="sc-chip ' + statusCls + '">' + escapeHTML(run.status) + '</span></td>'
                + '<td class="text-[12px]">抓取 ' + escapeHTML(run.fetched_count) + ' · 新增 ' + escapeHTML(run.added_count) + ' · 预演 ' + escapeHTML(run.would_add_count) + ' · 库跳过 ' + escapeHTML(run.skipped_library_count) + ' · 已订 ' + escapeHTML(run.skipped_existing_count) + '</td>'
                + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pop-run-id="' + escapeHTML(run.id) + '">查看明细</button></td>'
                + '</tr>';
        }).join('');
    }

    async function openPopularRunDetail(runID) {
        try {
            const res = await apiFetch('/popular/runs/' + runID);
            const run = res.data || {};
            if (byId('sc-pop-run-modal-title')) byId('sc-pop-run-modal-title').textContent = '运行 #' + run.id + ' 判定明细';
            if (byId('sc-pop-run-modal-meta')) {
                byId('sc-pop-run-modal-meta').innerHTML = '<span class="sc-chip sc-chip-neutral">模式: ' + (run.dry_run ? 'Dry-Run' : '真实入库') + '</span>'
                    + '<span class="sc-chip sc-chip-primary">抓取: ' + escapeHTML(run.fetched_count) + '</span>'
                    + '<span class="sc-chip sc-chip-success">新增/预演: ' + escapeHTML((run.added_count || 0) + (run.would_add_count || 0)) + '</span>'
                    + (run.error_message ? '<div class="w-full text-[11px] sc-warn-text">来源告警：' + escapeHTML(run.error_message) + '</div>' : '');
            }
            const tbody = byId('sc-pop-run-items-tbody');
            if (tbody) {
                const items = Array.isArray(run.items) ? run.items : [];
                if (items.length === 0) {
                    tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">本轮无逐条明细</td></tr>';
                } else {
                    tbody.innerHTML = items.map(it => {
                        const decCls = (it.decision === 'added' || it.decision === 'would_add') ? 'sc-chip-success' : (it.decision === 'failed' ? 'sc-chip-danger' : 'sc-chip-neutral');
                        return '<tr>'
                            + '<td class="text-[11px] font-mono">' + escapeHTML(it.source) + '</td>'
                            + '<td><div class="font-bold">' + escapeHTML(it.title) + '</div><div class="text-[11px] sc-muted">' + escapeHTML(it.year || '-') + ' · ★' + escapeHTML(it.rating || '-') + '</div></td>'
                            + '<td><span class="sc-chip ' + decCls + '">' + escapeHTML(it.decision) + '</span></td>'
                            + '<td class="text-[12px] sc-muted">' + escapeHTML(it.reason || '') + '</td></tr>';
                    }).join('');
                }
            }
            openModal('sc-pop-run-modal');
        } catch (err) {
            notify('error', '读取明细失败', err.message);
        }
    }

    // ==================== Tab 4: MoviePilot Import ====================

    function switchMPMode(mode) {
        state.mpMode = mode;
        const jsonBox = byId('sc-mp-mode-json');
        const apiBox = byId('sc-mp-mode-api');
        if (jsonBox) jsonBox.classList.toggle('hidden', mode !== 'json');
        if (apiBox) apiBox.classList.toggle('hidden', mode !== 'api');
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-mp-mode]').forEach(btn => {
                btn.classList.toggle('is-active', btn.getAttribute('data-sc-mp-mode') === mode);
            });
        }
    }

    async function previewMPImport(mode) {
        const body = { mode };
        if (mode === 'json') {
            body.raw_json = byId('sc-mp-raw-json') ? byId('sc-mp-raw-json').value.trim() : '';
        } else {
            body.base_url = byId('sc-mp-base-url') ? byId('sc-mp-base-url').value.trim() : '';
            body.token = byId('sc-mp-token') ? byId('sc-mp-token').value.trim() : '';
        }
        try {
            const res = await apiFetch('/mp-import/preview', { method: 'POST', body });
            const d = res.data || {};
            state.mpPreviewItems = Array.isArray(d.items) ? d.items : [];
            state.mpSelectedKeys = new Set(
                state.mpPreviewItems.filter(it => !it.already_in_mediahub).map(it => it.key)
            );
            renderMPPreview(d);
            notify('success', '预览完成', '共解析 ' + state.mpPreviewItems.length + ' 条订阅');
        } catch (err) {
            notify('error', '预览失败', err.message);
        }
    }

    function renderMPPreview(data) {
        const section = byId('sc-mp-preview-section');
        if (section) section.classList.remove('hidden');
        const statsEl = byId('sc-mp-preview-stats');
        if (statsEl) {
            statsEl.innerHTML = '<span class="sc-chip sc-chip-primary">共 ' + escapeHTML(data.total || 0) + ' 条</span>'
                + '<span class="sc-chip sc-chip-warning">已在订阅: ' + escapeHTML(data.already_in_mediahub_count || 0) + '</span>'
                + '<span class="sc-chip sc-chip-success">已在媒体库: ' + escapeHTML(data.already_in_library_count || 0) + '</span>';
        }
        const tbody = byId('sc-mp-preview-tbody');
        if (!tbody) return;
        if (state.mpPreviewItems.length === 0) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">未解析到可导入的订阅条目</td></tr>';
            return;
        }
        tbody.innerHTML = state.mpPreviewItems.map(it => {
            const checked = state.mpSelectedKeys.has(it.key) ? 'checked' : '';
            const badges = [];
            if (it.already_in_mediahub) badges.push('<span class="sc-chip sc-chip-warning">已在订阅中</span>');
            if (it.already_in_library) badges.push('<span class="sc-chip sc-chip-success">已在媒体库</span>');
            if (badges.length === 0) badges.push('<span class="sc-chip sc-chip-primary">可新导入</span>');
            return '<tr>'
                + '<td><input type="checkbox" data-sc-mp-key="' + escapeHTML(it.key) + '" ' + checked + '></td>'
                + '<td><div class="font-bold">' + escapeHTML(it.title) + '</div><div class="text-[11px] sc-muted">'
                + escapeHTML((it.year || '-') + (it.tmdb_id ? ' · TMDB:' + it.tmdb_id : '') + (it.season > 0 ? ' · S' + it.season : '')) + '</div></td>'
                + '<td><span class="sc-chip sc-chip-neutral">' + (it.media_type === 'tv' ? '剧集' : '电影') + '</span></td>'
                + '<td><div class="flex flex-wrap gap-1">' + badges.join('') + '</div></td>'
                + '<td class="text-[11px] font-mono sc-muted">' + escapeHTML([it.include_regex, it.exclude_regex].filter(Boolean).join(' / ') || '-') + '</td>'
                + '</tr>';
        }).join('');
    }

    async function executeMPImport() {
        const chosen = state.mpPreviewItems.filter(it => state.mpSelectedKeys.has(it.key));
        if (chosen.length === 0) {
            notify('warning', '未选择条目', '请至少勾选一条待导入订阅');
            return;
        }
        const tplRaw = byId('sc-mp-target-template') ? byId('sc-mp-target-template').value : '';
        const enabled = byId('sc-mp-import-enabled') ? byId('sc-mp-import-enabled').checked : true;
        try {
            const res = await apiFetch('/mp-import/execute', {
                method: 'POST',
                body: {
                    items: chosen,
                    rule_template_id: tplRaw ? Number(tplRaw) : null,
                    enabled,
                },
            });
            const d = res.data || {};
            const box = byId('sc-mp-execute-result');
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '导入完成：<strong>新增 ' + escapeHTML(d.added || 0) + '</strong> · 跳过 ' + escapeHTML(d.skipped || 0) + ' · 失败 ' + escapeHTML(d.failed || 0);
            }
            notify('success', 'MP 订阅导入完成', '新增 ' + (d.added || 0) + ' / 跳过 ' + (d.skipped || 0));
            await loadContents();
        } catch (err) {
            notify('error', '导入失败', err.message);
        }
    }

    // ==================== Event Wiring ====================

    function bindEvents() {
        const doc = global.document;
        if (!doc) return;

        doc.addEventListener('click', ev => {
            if (ev.target && ev.target.classList && (ev.target.classList.contains('sc-modal-root') || ev.target.classList.contains('sc-drawer-root')) && ev.target.id) {
                closeModal(ev.target.id);
                return;
            }

            const tabBtn = ev.target.closest ? ev.target.closest('[data-sc-tab]') : null;
            if (tabBtn) { switchTab(tabBtn.getAttribute('data-sc-tab')); return; }

            const kpiBtn = ev.target.closest ? ev.target.closest('[data-sc-kpi]') : null;
            if (kpiBtn) { applyKPIFilter(kpiBtn.getAttribute('data-sc-kpi')); return; }

            const mpModeBtn = ev.target.closest ? ev.target.closest('[data-sc-mp-mode]') : null;
            if (mpModeBtn) { switchMPMode(mpModeBtn.getAttribute('data-sc-mp-mode')); return; }

            const closeBtn = ev.target.closest ? ev.target.closest('[data-sc-close-modal]') : null;
            if (closeBtn) { closeModal(closeBtn.getAttribute('data-sc-close-modal')); return; }

            const batchBtn = ev.target.closest ? ev.target.closest('[data-sc-batch]') : null;
            if (batchBtn) { runBatchContents(batchBtn.getAttribute('data-sc-batch')); return; }

            const rowAction = ev.target.closest ? ev.target.closest('[data-sc-action]') : null;
            if (rowAction) {
                const action = rowAction.getAttribute('data-sc-action');
                const id = Number(rowAction.getAttribute('data-sc-id'));
                const item = state.contents.find(c => c.id === id);
                if (action === 'edit' && item) openContentModal(item);
                if (action === 'search') openSearchDrawer(id, false, '');
                if (action === 'delete') {
                    confirmAction({
                        type: 'danger',
                        title: '删除订阅',
                        message: '确认删除订阅「' + (item ? item.title : id) + '」吗？',
                        confirmText: '确认删除',
                    }).then(ok => {
                        if (!ok) return;
                        return apiFetch('/contents/' + id, { method: 'DELETE' })
                            .then(() => {
                                state.selectedContentIDs.delete(id);
                                const selectAll = byId('sc-select-all-contents');
                                if (selectAll) selectAll.checked = false;
                                syncBatchBar();
                                notify('success', '已删除', '');
                                loadContents();
                            });
                    }).catch(err => notify('error', '删除失败', err.message));
                }
                return;
            }

            const transferBtn = ev.target.closest ? ev.target.closest('[data-sc-transfer-slug]') : null;
            if (transferBtn && !transferBtn.disabled && state.activeSearchSubID > 0) {
                const slug = String(transferBtn.getAttribute('data-sc-transfer-slug') || '').trim();
                if (slug) {
                    openSearchDrawer(state.activeSearchSubID, true, slug, transferBtn);
                }
                return;
            }

            const tplAction = ev.target.closest ? ev.target.closest('[data-sc-tpl-action]') : null;
            if (tplAction) {
                const action = tplAction.getAttribute('data-sc-tpl-action');
                const id = Number(tplAction.getAttribute('data-sc-id'));
                const tpl = state.templates.find(t => t.id === id);
                if (action === 'edit' && tpl) openTemplateModal(tpl);
                if (action === 'sandbox') {
                    if (byId('sc-sandbox-template')) byId('sc-sandbox-template').value = String(id);
                    runRuleSandbox(false);
                }
                if (action === 'delete') {
                    confirmAction({
                        type: 'danger',
                        title: '删除规则模板',
                        message: '确认删除规则模板「' + (tpl ? tpl.name : id) + '」吗？',
                        confirmText: '确认删除',
                    }).then(ok => {
                        if (!ok) return;
                        return apiFetch('/rule-templates/' + id, { method: 'DELETE' })
                            .then(() => { notify('success', '已删除模板', ''); loadTemplates(); });
                    }).catch(err => notify('error', '删除失败', err.message));
                }
                return;
            }

            const popRunBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-run-id]') : null;
            if (popRunBtn) {
                openPopularRunDetail(Number(popRunBtn.getAttribute('data-sc-pop-run-id')));
                return;
            }

            const ptMPModeBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-mp-mode]') : null;
            if (ptMPModeBtn) {
                switchPTMPMode(ptMPModeBtn.getAttribute('data-sc-pt-mp-mode'));
                return;
            }

            const ptSiteAct = ev.target.closest ? ev.target.closest('[data-sc-pt-site-action]') : null;
            if (ptSiteAct) {
                const action = ptSiteAct.getAttribute('data-sc-pt-site-action');
                const id = Number(ptSiteAct.getAttribute('data-sc-id'));
                const site = state.ptSites.find(s => s.id === id);
                if (action === 'edit' && site) openPTSiteModal(site);
                if (action === 'test' && site) testPTSite(site);
                if (action === 'toggle' && site) togglePTSiteEnabled(site);
                if (action === 'delete' && site) {
                    confirmAction({
                        type: 'danger',
                        title: '删除 PT 站点',
                        message: '确认删除 PT 站点「' + site.name + '」吗？',
                        confirmText: '确认删除',
                    }).then(ok => {
                        if (!ok) return;
                        return apiFetch('/pt/sites/' + id, { method: 'DELETE' })
                            .then(() => { notify('success', 'PT 站点已删除', ''); loadPTSites(); });
                    }).catch(err => notify('error', '删除站点失败', err.message));
                }
                return;
            }

            const ptPushBtn = ev.target.closest ? ev.target.closest('[data-sc-pt-push-idx]') : null;
            if (ptPushBtn) {
                const idx = Number(ptPushBtn.getAttribute('data-sc-pt-push-idx'));
                const dry = ptPushBtn.getAttribute('data-sc-pt-push-dry') === 'true';
                pushPTSearchCandidate(idx, dry);
                return;
            }

            const rhProvAct = ev.target.closest ? ev.target.closest('[data-sc-rh-action]') : null;
            if (rhProvAct) {
                const action = rhProvAct.getAttribute('data-sc-rh-action');
                const key = rhProvAct.getAttribute('data-sc-rh-key') || '';
                const prov = state.rhProviders.find(p => p.provider_key === key);
                if (action === 'config' && prov) openRHProviderModal(prov);
                if (action === 'toggle' && prov) toggleRHProviderEnabled(prov);
                if (action === 'ping' && prov) pingRHProvider(prov);
                if (action === 'checkin' && prov) checkinRHProvider(prov);
                return;
            }

            const rhUnlockBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-unlock-idx]') : null;
            if (rhUnlockBtn) {
                unlockRHCandidate(Number(rhUnlockBtn.getAttribute('data-sc-rh-unlock-idx')));
                return;
            }

            const rhTransferBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-transfer-idx]') : null;
            if (rhTransferBtn) {
                const idx = Number(rhTransferBtn.getAttribute('data-sc-rh-transfer-idx'));
                const dry = rhTransferBtn.getAttribute('data-sc-rh-transfer-dry') === 'true';
                transferRHCandidate(idx, dry);
                return;
            }

            const rhSnapBtn = ev.target.closest ? ev.target.closest('[data-sc-rh-snapshot-id]') : null;
            if (rhSnapBtn) {
                viewRHSnapshotDetail(Number(rhSnapBtn.getAttribute('data-sc-rh-snapshot-id')));
                return;
            }

            const autoSubBtn = ev.target.closest ? ev.target.closest('[data-sc-auto-sub]') : null;
            if (autoSubBtn) {
                switchAutoSubTab(autoSubBtn.getAttribute('data-sc-auto-sub'));
                return;
            }

            const autoTaskBtn = ev.target.closest ? ev.target.closest('[data-sc-auto-task-action]') : null;
            if (autoTaskBtn) {
                const action = autoTaskBtn.getAttribute('data-sc-auto-task-action');
                const id = Number(autoTaskBtn.getAttribute('data-sc-auto-id'));
                const task = state.autoTasks.find(t => t.id === id);
                if (action === 'edit' && task) openAutoTaskModal(task);
                if (action === 'run') runAutoScheduledTask(id);
                if (action === 'delete') deleteAutoScheduledTask(id);
                return;
            }

            const autoKwBtn = ev.target.closest ? ev.target.closest('[data-sc-auto-kw-action]') : null;
            if (autoKwBtn) {
                const action = autoKwBtn.getAttribute('data-sc-auto-kw-action');
                const id = Number(autoKwBtn.getAttribute('data-sc-auto-id'));
                const rule = state.autoKeywordRules.find(r => r.id === id);
                if (action === 'edit' && rule) openAutoKeywordModal(rule);
                if (action === 'rearm') rearmAutoKeywordRule(id);
                if (action === 'delete') deleteAutoKeywordRule(id);
                return;
            }

            const autoPickBtn = ev.target.closest ? ev.target.closest('[data-sc-auto-pick-target]') : null;
            if (autoPickBtn) {
                const kind = autoPickBtn.getAttribute('data-sc-auto-pick-target');
                const peerId = String(autoPickBtn.getAttribute('data-peer-id') || '').trim();
                const accessHash = String(autoPickBtn.getAttribute('data-access-hash') || '0').trim() || '0';
                const username = autoPickBtn.getAttribute('data-username') || '';
                const name = autoPickBtn.getAttribute('data-name') || '';
                const targetType = autoPickBtn.getAttribute('data-target-type') || 'bot';
                if (kind === 'task') {
                    openAutoTaskModal({
                        target_peer_id: peerId,
                        target_access_hash: accessHash,
                        target_username: username,
                        target_name: name,
                        target_type: targetType,
                    });
                } else if (kind === 'kw') {
                    openAutoKeywordModal({
                        target_peer_id: peerId,
                        target_access_hash: accessHash,
                        target_username: username,
                        target_name: name,
                        target_type: targetType === 'channel' ? 'group' : targetType,
                    });
                }
                return;
            }

            const tmdbPick = ev.target.closest ? ev.target.closest('[data-sc-tmdb-pick]') : null;
            if (tmdbPick) {
                const box = byId('sc-tmdb-search-results');
                const idx = Number(tmdbPick.getAttribute('data-sc-tmdb-pick'));
                const picked = box && box._items ? box._items[idx] : null;
                if (picked) {
                    const mt = (picked.media_type === 'tv' || picked.type === 'tv') ? 'tv' : 'movie';
                    byId('sc-f-title').value = picked.title || picked.name || '';
                    byId('sc-f-original-title').value = picked.original_title || picked.original_name || '';
                    byId('sc-f-media-type').value = mt;
                    byId('sc-f-tmdb-id').value = String(picked.tmdb_id || picked.id || 0);
                    byId('sc-f-year').value = String(picked.year || (picked.release_date || picked.first_air_date || '').slice(0, 4) || 0);
                    byId('sc-f-season').value = mt === 'tv' ? '1' : '0';
                    byId('sc-f-poster-path').value = picked.poster_path || '';
                    byId('sc-f-overview').value = picked.overview || '';
                    box.classList.add('hidden');
                }
            }
        });

        doc.addEventListener('change', ev => {
            const t = ev.target;
            if (!t) return;
            if (t.id === 'sc-select-all-contents') {
                if (t.checked) state.contents.forEach(c => state.selectedContentIDs.add(c.id));
                else state.selectedContentIDs.clear();
                renderContentsTable();
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-select-id')) {
                const id = Number(t.getAttribute('data-sc-select-id'));
                if (t.checked) state.selectedContentIDs.add(id);
                else state.selectedContentIDs.delete(id);
                syncBatchBar();
                return;
            }
            if (t.id === 'sc-mp-select-all') {
                if (t.checked) state.mpPreviewItems.forEach(it => state.mpSelectedKeys.add(it.key));
                else state.mpSelectedKeys.clear();
                renderMPPreview({
                    total: state.mpPreviewItems.length,
                    already_in_mediahub_count: state.mpPreviewItems.filter(i => i.already_in_mediahub).length,
                    already_in_library_count: state.mpPreviewItems.filter(i => i.already_in_library).length,
                });
                return;
            }
            if (t.hasAttribute && t.hasAttribute('data-sc-mp-key')) {
                const k = t.getAttribute('data-sc-mp-key');
                if (t.checked) state.mpSelectedKeys.add(k);
                else state.mpSelectedKeys.delete(k);
                return;
            }
            if (t.id === 'sc-filter-media-type' || t.id === 'sc-filter-status' || t.id === 'sc-filter-source') {
                state.page = 1;
                loadContents();
                return;
            }
            if (t.id === 'sc-backup-file' || t.id === 'sc-mp-json-file' || t.id === 'sc-pt-mp-json-file') {
                const file = t.files && t.files[0];
                if (!file) return;
                const reader = new global.FileReader();
                reader.onload = () => {
                    const targetId = t.id === 'sc-backup-file'
                        ? 'sc-backup-json-input'
                        : (t.id === 'sc-pt-mp-json-file' ? 'sc-pt-mp-raw-json' : 'sc-mp-raw-json');
                    if (byId(targetId)) byId(targetId).value = String(reader.result || '');
                };
                reader.readAsText(file);
            }
            if (t.id === 'sc-pt-hist-status' || t.id === 'sc-pt-hist-dryrun') {
                loadPTHistory();
                return;
            }
            if (t.id === 'sc-pt-search-sub') {
                const subId = Number(t.value || 0);
                const pool = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
                const sub = pool.find(c => c.id === subId);
                if (sub && byId('sc-pt-search-keyword') && !byId('sc-pt-search-keyword').value.trim()) {
                    byId('sc-pt-search-keyword').value = sub.title || '';
                }
                return;
            }
            if (t.id === 'sc-rh-search-sub') {
                const subId = Number(t.value || 0);
                const pool = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
                const sub = pool.find(c => c.id === subId);
                if (sub && byId('sc-rh-search-keyword') && !byId('sc-rh-search-keyword').value.trim()) {
                    byId('sc-rh-search-keyword').value = sub.title || '';
                }
                return;
            }
            if (t.id === 'sc-auto-wecom-mode') {
                syncWeComOverwriteWarning();
                return;
            }
        });

        const onClick = (id, fn) => { const el = byId(id); if (el) el.addEventListener('click', fn); };
        onClick('sc-btn-refresh-contents', loadContents);
        onClick('sc-btn-add-content', () => openContentModal(null));
        onClick('sc-btn-save-content', saveContentFromModal);
        onClick('sc-btn-tmdb-search', searchTMDBForModal);
        onClick('sc-btn-export-backup', exportBackupJSON);
        onClick('sc-btn-open-import', () => openModal('sc-backup-import-modal'));
        onClick('sc-btn-confirm-import', importBackupJSON);
        onClick('sc-page-prev', () => { if (state.page > 1) { state.page--; loadContents(); } });
        onClick('sc-page-next', () => { if (state.page * state.pageSize < state.total) { state.page++; loadContents(); } });
        onClick('sc-btn-add-template', () => openTemplateModal(null));
        onClick('sc-btn-save-template', saveTemplateFromModal);
        onClick('sc-btn-sandbox-compile', () => runRuleSandbox(true));
        onClick('sc-btn-sandbox-run', () => runRuleSandbox(false));
        onClick('sc-btn-popular-save', savePopularConfig);
        onClick('sc-btn-popular-dryrun', () => triggerPopularRun(true));
        onClick('sc-btn-popular-run', () => triggerPopularRun(false));
        onClick('sc-btn-popular-refresh-runs', loadPopularTab);
        onClick('sc-btn-mp-preview-json', () => previewMPImport('json'));
        onClick('sc-btn-mp-preview-api', () => previewMPImport('api'));
        onClick('sc-btn-mp-select-new', () => {
            state.mpSelectedKeys = new Set(state.mpPreviewItems.filter(it => !it.already_in_mediahub).map(it => it.key));
            renderMPPreview({
                total: state.mpPreviewItems.length,
                already_in_mediahub_count: state.mpPreviewItems.filter(i => i.already_in_mediahub).length,
                already_in_library_count: state.mpPreviewItems.filter(i => i.already_in_library).length,
            });
        });
        onClick('sc-btn-mp-execute', executeMPImport);
        onClick('sc-btn-pt-save-config', savePTConfig);
        onClick('sc-btn-pt-rss-dryrun', () => runPTRSS(true));
        onClick('sc-btn-pt-rss-run', () => runPTRSS(false));
        onClick('sc-btn-pt-refresh-sites', loadPTSites);
        onClick('sc-btn-pt-add-site', () => openPTSiteModal(null));
        onClick('sc-btn-pt-save-site', savePTSiteFromModal);
        onClick('sc-btn-pt-open-mp-import', () => {
            const box = byId('sc-pt-mp-import-result');
            if (box) box.classList.add('hidden');
            openModal('sc-pt-mp-import-modal');
        });
        onClick('sc-btn-pt-mp-import-run', importMPSites);
        onClick('sc-btn-pt-sync-snapshot', syncPTSnapshot);
        onClick('sc-btn-pt-search', runPTSearch);
        onClick('sc-btn-pt-refresh-history', loadPTHistory);
        onClick('sc-btn-rh-refresh', loadRHProviders);
        onClick('sc-btn-rh-save-provider', saveRHProviderFromModal);
        onClick('sc-btn-rh-search', runRHSearch);
        onClick('sc-btn-rh-check115', check115ForCurrentResults);
        onClick('sc-btn-rh-refresh-snapshots', loadRHSnapshots);
        onClick('sc-btn-auto-save-tg-config', () => saveAutoTGConfig(false, false));
        onClick('sc-btn-auto-clear-tasks-stop', () => saveAutoTGConfig(true, false));
        onClick('sc-btn-auto-clear-kw-stop', () => saveAutoTGConfig(false, true));
        onClick('sc-btn-auto-discover-tasks', () => discoverAutoTargets('tasks'));
        onClick('sc-btn-auto-discover-kw', () => discoverAutoTargets('keywords'));
        onClick('sc-btn-auto-add-task', () => openAutoTaskModal(null));
        onClick('sc-btn-auto-save-task', saveAutoTaskFromModal);
        onClick('sc-btn-auto-refresh-task-hist', loadAutoTaskHistory);
        onClick('sc-btn-auto-add-kw', () => openAutoKeywordModal(null));
        onClick('sc-btn-auto-save-kw', saveAutoKeywordFromModal);
        onClick('sc-btn-auto-refresh-kw-hist', loadAutoKeywordHistory);
        onClick('sc-btn-auto-wecom-detect', detectAutoWeComIP);
        onClick('sc-btn-auto-wecom-run', runAutoWeComIP);
        onClick('sc-btn-auto-wecom-save', saveAutoWeComConfig);
        onClick('sc-btn-auto-wecom-cc-test', testAutoCookieCloud);
        onClick('sc-btn-auto-wecom-refresh-hist', loadAutoWeComHistory);

        const contentForm = byId('sc-content-form');
        if (contentForm) {
            contentForm.addEventListener('submit', ev => {
                if (ev && typeof ev.preventDefault === 'function') ev.preventDefault();
                saveContentFromModal();
            });
        }

        doc.addEventListener('keydown', ev => {
            if (!ev || ev.key !== 'Escape') return;
            if (ev.defaultPrevented || isConfirmDialogOpen()) return;
            if (closeTopModal() && typeof ev.preventDefault === 'function') {
                ev.preventDefault();
            }
        });

        const qInput = byId('sc-filter-q');
        if (qInput) {
            let timer = null;
            qInput.addEventListener('input', () => {
                clearTimeout(timer);
                timer = setTimeout(() => { state.page = 1; loadContents(); }, 250);
            });
        }
    }

    // ==================== Tab 5: PT Subscription Engine & Sites ====================

    function formatBytesHuman(bytes) {
        const n = Number(bytes || 0);
        if (!Number.isFinite(n) || n <= 0) return '-';
        const units = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
        let v = n;
        let idx = 0;
        while (v >= 1024 && idx < units.length - 1) {
            v /= 1024;
            idx++;
        }
        return v.toFixed(v >= 100 ? 0 : (v >= 10 ? 1 : 2)) + ' ' + units[idx];
    }

    function populatePTSearchSubscriptions() {
        const sel = byId('sc-pt-search-sub');
        if (!sel) return;
        const prev = sel.value;
        const list = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
        let html = '<option value="">不绑定订阅（按默认高质量模板评分）</option>';
        list.forEach(sub => {
            const seasonTag = sub.media_type === 'tv' && sub.season > 0 ? (' S' + String(sub.season).padStart(2, '0')) : '';
            html += '<option value="' + escapeHTML(sub.id) + '">' + escapeHTML(sub.title + seasonTag + (sub.year ? ' (' + sub.year + ')' : '')) + '</option>';
        });
        sel.innerHTML = html;
        if (prev) sel.value = prev;
    }

    async function loadPTSubscriptionOptions() {
        const pageSize = 100;
        const maxPages = 20;
        const collected = [];
        const seenIDs = new Set();
        try {
            for (let page = 1; page <= maxPages; page++) {
                const params = new URLSearchParams();
                params.set('page', String(page));
                params.set('page_size', String(pageSize));
                const res = await apiFetch('/contents?' + params.toString());
                const data = res.data || res;
                const items = Array.isArray(data.items) ? data.items : [];
                const total = Number(data.total || 0);
                items.forEach(it => {
                    if (it && !seenIDs.has(it.id)) {
                        seenIDs.add(it.id);
                        collected.push(it);
                    }
                });
                if (items.length < pageSize || (total > 0 && collected.length >= total)) {
                    break;
                }
            }
            if (collected.length > 0 || state.contents.length === 0) {
                state.ptAllSubscriptions = collected;
            }
            populatePTSearchSubscriptions();
            populateRHSearchSubscriptions();
        } catch (_) {
            populatePTSearchSubscriptions();
            populateRHSearchSubscriptions();
        }
    }

    async function loadPTTab() {
        state.ptLoaded = true;
        await Promise.all([
            loadPTConfig(),
            loadPTSites(),
            loadPTSubscriptionOptions(),
            loadPTSnapshots(),
            loadPTHistory(),
        ]);
    }

    async function loadPTConfig() {
        try {
            const res = await apiFetch('/pt/config');
            const cfg = res.data || {};
            state.ptConfig = cfg;
            state.ptClients = Array.isArray(cfg.download_clients) ? cfg.download_clients : [];
            renderPTConfig(cfg);
        } catch (err) {
            notify('error', '加载 PT 引擎配置失败', err.message);
        }
    }

    function renderPTConfig(cfg) {
        const setChecked = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        setChecked('sc-pt-rss-enabled', cfg.rss_enabled);
        setChecked('sc-pt-dry-default', cfg.dry_run_default !== false);
        setChecked('sc-pt-prefer-free', cfg.prefer_free_only);
        setChecked('sc-pt-skip-lib', cfg.skip_in_library !== false);
        setVal('sc-pt-rss-interval', cfg.rss_interval_minutes || 15);
        setVal('sc-pt-save-path', cfg.default_save_path || '/media/待上传/');
        setVal('sc-pt-category', cfg.default_category || '115');
        setVal('sc-pt-max-push', cfg.max_push_per_tick || 10);

        const sel = byId('sc-pt-default-client');
        if (sel) {
            let html = '<option value="">自动选择默认 qBittorrent</option>';
            state.ptClients.forEach(c => {
                const tag = c.is_default ? ' [默认]' : '';
                html += '<option value="' + escapeHTML(c.id) + '">' + escapeHTML(c.name + ' (' + c.client_type + ')' + tag) + '</option>';
            });
            sel.innerHTML = html;
            sel.value = cfg.default_client_id ? String(cfg.default_client_id) : '';
        }
    }

    async function savePTConfig() {
        const clientRaw = byId('sc-pt-default-client') ? byId('sc-pt-default-client').value : '';
        const payload = {
            rss_enabled: Boolean(byId('sc-pt-rss-enabled') && byId('sc-pt-rss-enabled').checked),
            rss_interval_minutes: Number((byId('sc-pt-rss-interval') && byId('sc-pt-rss-interval').value) || 15),
            dry_run_default: Boolean(byId('sc-pt-dry-default') && byId('sc-pt-dry-default').checked),
            default_client_id: clientRaw ? Number(clientRaw) : null,
            default_save_path: (byId('sc-pt-save-path') && byId('sc-pt-save-path').value.trim()) || '/media/待上传/',
            default_category: (byId('sc-pt-category') && byId('sc-pt-category').value.trim()) || '115',
            prefer_free_only: Boolean(byId('sc-pt-prefer-free') && byId('sc-pt-prefer-free').checked),
            max_push_per_tick: Number((byId('sc-pt-max-push') && byId('sc-pt-max-push').value) || 10),
            skip_in_library: Boolean(byId('sc-pt-skip-lib') && byId('sc-pt-skip-lib').checked),
        };
        try {
            const res = await apiFetch('/pt/config', { method: 'PUT', body: payload });
            state.ptConfig = res.data || payload;
            renderPTConfig(state.ptConfig);
            notify('success', 'PT 引擎配置已保存', '');
        } catch (err) {
            notify('error', '保存配置失败', err.message);
        }
    }

    async function runPTRSS(dryRun) {
        const box = byId('sc-pt-rss-result');
        if (box) {
            box.classList.remove('hidden');
            box.innerHTML = '<div class="sc-muted">正在拉取站点 RSS 并匹配内容订阅...</div>';
        }
        try {
            const res = await apiFetch('/pt/rss/run', {
                method: 'POST',
                body: { dry_run: Boolean(dryRun) },
            });
            const d = res.data || {};
            if (box) {
                const modeChip = d.dry_run
                    ? '<span class="sc-chip sc-chip-warning">演练 Dry-Run</span>'
                    : '<span class="sc-chip sc-chip-primary">真实推送</span>';
                const matchesHTML = (d.matches || []).slice(0, 10).map(m => (
                    '<div class="flex flex-wrap items-center justify-between gap-2 py-1 sc-divider-top">'
                    + '<div class="min-w-0 truncate"><b>' + escapeHTML(m.site_name) + '</b> · ' + escapeHTML(m.torrent_title) + '</div>'
                    + '<div class="flex items-center gap-1.5">' + renderPTStatusBadge(m.status, m.dry_run) + '<span class="sc-muted">' + escapeHTML(m.message || '') + '</span></div>'
                    + '</div>'
                )).join('');
                box.innerHTML = '<div class="flex flex-wrap items-center gap-2">'
                    + modeChip
                    + '<span class="sc-chip sc-chip-neutral">轮询站点 ' + escapeHTML(d.sites_polled || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">解析种子 ' + escapeHTML(d.fetched_total || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-primary">命中订阅 ' + escapeHTML(d.matched_total || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-success">已推送 ' + escapeHTML(d.pushed_count || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-warning">演练命中 ' + escapeHTML(d.would_push_count || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">防重跳过 ' + escapeHTML(d.skipped_duplicate || 0) + '</span>'
                    + (d.failed_count ? '<span class="sc-chip sc-chip-danger">失败 ' + escapeHTML(d.failed_count) + '</span>' : '')
                    + '</div>' + matchesHTML;
            }
            notify('success', dryRun ? 'RSS 试运行完成' : 'RSS 执行完成', '命中 ' + (d.matched_total || 0) + ' 条');
            loadPTSites();
            loadPTHistory();
        } catch (err) {
            if (box) box.innerHTML = '<div class="sc-danger-text font-bold">' + escapeHTML(err.message) + '</div>';
            notify('error', 'RSS 执行失败', err.message);
        }
    }

    async function loadPTSites() {
        try {
            const res = await apiFetch('/pt/sites');
            state.ptSites = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderPTSitesTable();
            renderPTSearchSiteChips();
        } catch (err) {
            notify('error', '加载 PT 站点失败', err.message);
        }
    }

    function renderPTSitesTable() {
        const tbody = byId('sc-pt-sites-tbody');
        if (!tbody) return;
        if (!state.ptSites.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-8 sc-muted">暂无 PT 站点，可点击「新增站点」或「从 MP 导入站点」</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptSites.map(site => {
            const credBadges = [
                site.has_rss_url ? '<span class="sc-chip sc-chip-success" title="' + escapeHTML(site.rss_url_masked || '') + '">RSS 已配置</span>' : '<span class="sc-chip sc-chip-neutral">无 RSS</span>',
                site.has_cookie ? '<span class="sc-chip sc-chip-primary">Cookie 已配置</span>' : '',
                site.has_api_key ? '<span class="sc-chip sc-chip-primary">API Key 已配置</span>' : '',
            ].filter(Boolean).join(' ');
            const rssStatus = site.last_rss_status === 'ok'
                ? '<span class="sc-chip sc-chip-success">成功 · ' + escapeHTML(site.last_rss_count || 0) + ' 条</span>'
                : (site.last_rss_status === 'error'
                    ? '<span class="sc-chip sc-chip-danger" title="' + escapeHTML(site.last_rss_error || '') + '">失败</span><div class="text-[11px] sc-danger-text mt-1 sc-truncate-220">' + escapeHTML(site.last_rss_error || '') + '</div>'
                    : '<span class="sc-chip sc-chip-neutral">未运行</span>');
            return '<tr>'
                + '<td><div class="font-black">' + escapeHTML(site.name) + '</div>'
                + '<div class="text-[11px] sc-muted font-mono">' + escapeHTML(site.domain) + ' · ' + escapeHTML(site.adapter_type) + '</div></td>'
                + '<td><div class="flex flex-wrap gap-1">' + credBadges + '</div>'
                + (site.rss_url_masked ? '<div class="text-[11px] sc-muted font-mono sc-truncate-260 mt-1">' + escapeHTML(site.rss_url_masked) + '</div>' : '')
                + '</td>'
                + '<td><div class="flex flex-wrap gap-1">'
                + (site.enabled ? '<span class="sc-chip sc-chip-success">已启用</span>' : '<span class="sc-chip sc-chip-neutral">已停用</span>')
                + (site.rss_enabled ? '<span class="sc-chip sc-chip-neutral">RSS</span>' : '')
                + (site.search_enabled ? '<span class="sc-chip sc-chip-neutral">搜索</span>' : '')
                + (site.proxy_enabled ? '<span class="sc-chip sc-chip-warning">代理</span>' : '')
                + '<span class="sc-chip sc-chip-neutral">P' + escapeHTML(site.priority || 100) + '</span>'
                + '</div></td>'
                + '<td>' + rssStatus + '</td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pt-site-action="test" data-sc-id="' + escapeHTML(site.id) + '">测试</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pt-site-action="edit" data-sc-id="' + escapeHTML(site.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-pt-site-action="toggle" data-sc-id="' + escapeHTML(site.id) + '">' + (site.enabled ? '停用' : '启用') + '</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-pt-site-action="delete" data-sc-id="' + escapeHTML(site.id) + '">删除</button>'
                + '</div></td>'
                + '</tr>';
        }).join('');
    }

    function renderPTSearchSiteChips() {
        const box = byId('sc-pt-search-site-chips');
        if (!box) return;
        const searchable = state.ptSites.filter(s => s.enabled && s.search_enabled);
        if (!searchable.length) {
            box.innerHTML = '<span class="sc-muted">暂无启用搜索的 PT 站点</span>';
            return;
        }
        box.innerHTML = searchable.map(s => (
            '<label class="sc-site-chip-check">'
            + '<input type="checkbox" data-sc-pt-search-site="' + escapeHTML(s.id) + '" checked> '
            + '<span>' + escapeHTML(s.name) + '</span>'
            + '</label>'
        )).join('');
    }

    function openPTSiteModal(site) {
        const isEdit = Boolean(site && site.id);
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setText('sc-pt-site-modal-title', isEdit ? ('编辑 PT 站点 · ' + site.name) : '新增 PT 站点');
        setVal('sc-pt-f-id', isEdit ? site.id : '');
        setVal('sc-pt-f-name', isEdit ? site.name : '');
        setVal('sc-pt-f-adapter', isEdit ? site.adapter_type : 'nexusphp');
        setVal('sc-pt-f-site-url', isEdit ? site.site_url : '');
        setVal('sc-pt-f-domain', isEdit ? site.domain : '');
        // NEVER backfill plaintext credentials into inputs!
        setVal('sc-pt-f-rss-url', '');
        setVal('sc-pt-f-cookie', '');
        setVal('sc-pt-f-api-key', '');
        setText('sc-pt-f-rss-hint', isEdit && site.has_rss_url ? ('当前已配置（脱敏）：' + (site.rss_url_masked || '已加密')) : '当前未配置');
        setText('sc-pt-f-cookie-hint', isEdit && site.has_cookie ? ('当前已配置（脱敏）：' + (site.cookie_masked || '****')) : '当前未配置');
        setText('sc-pt-f-apikey-hint', isEdit && site.has_api_key ? ('当前已配置（脱敏）：' + (site.api_key_masked || '****')) : '当前未配置');
        setVal('sc-pt-f-ua', isEdit ? (site.user_agent || '') : '');
        setVal('sc-pt-f-priority', isEdit ? (site.priority || 100) : 100);
        setChk('sc-pt-f-enabled', isEdit ? site.enabled : true);
        setChk('sc-pt-f-rss-enabled', isEdit ? site.rss_enabled : true);
        setChk('sc-pt-f-search-enabled', isEdit ? site.search_enabled : true);
        setChk('sc-pt-f-proxy-enabled', isEdit ? site.proxy_enabled : false);
        openModal('sc-pt-site-modal');
    }

    async function savePTSiteFromModal() {
        const id = Number((byId('sc-pt-f-id') && byId('sc-pt-f-id').value) || 0);
        const payload = {
            name: (byId('sc-pt-f-name') && byId('sc-pt-f-name').value.trim()) || '',
            adapter_type: (byId('sc-pt-f-adapter') && byId('sc-pt-f-adapter').value) || 'nexusphp',
            site_url: (byId('sc-pt-f-site-url') && byId('sc-pt-f-site-url').value.trim()) || '',
            domain: (byId('sc-pt-f-domain') && byId('sc-pt-f-domain').value.trim()) || '',
            rss_url: (byId('sc-pt-f-rss-url') && byId('sc-pt-f-rss-url').value.trim()) || '',
            cookie: (byId('sc-pt-f-cookie') && byId('sc-pt-f-cookie').value.trim()) || '',
            api_key: (byId('sc-pt-f-api-key') && byId('sc-pt-f-api-key').value.trim()) || '',
            user_agent: (byId('sc-pt-f-ua') && byId('sc-pt-f-ua').value.trim()) || '',
            priority: Number((byId('sc-pt-f-priority') && byId('sc-pt-f-priority').value) || 100),
            enabled: Boolean(byId('sc-pt-f-enabled') && byId('sc-pt-f-enabled').checked),
            rss_enabled: Boolean(byId('sc-pt-f-rss-enabled') && byId('sc-pt-f-rss-enabled').checked),
            search_enabled: Boolean(byId('sc-pt-f-search-enabled') && byId('sc-pt-f-search-enabled').checked),
            proxy_enabled: Boolean(byId('sc-pt-f-proxy-enabled') && byId('sc-pt-f-proxy-enabled').checked),
        };
        try {
            if (id > 0) {
                await apiFetch('/pt/sites/' + id, { method: 'PUT', body: payload });
                notify('success', 'PT 站点已更新', '');
            } else {
                await apiFetch('/pt/sites', { method: 'POST', body: payload });
                notify('success', 'PT 站点已创建', '');
            }
            closeModal('sc-pt-site-modal');
            loadPTSites();
        } catch (err) {
            notify('error', '保存站点失败', err.message);
        }
    }

    async function togglePTSiteEnabled(site) {
        try {
            await apiFetch('/pt/sites/' + site.id, {
                method: 'PUT',
                body: { enabled: !site.enabled },
            });
            notify('success', site.enabled ? '已停用站点' : '已启用站点', site.name);
            loadPTSites();
        } catch (err) {
            notify('error', '切换站点状态失败', err.message);
        }
    }

    async function testPTSite(site) {
        const title = byId('sc-pt-test-modal-title');
        const body = byId('sc-pt-test-modal-body');
        if (title) title.textContent = '站点测试 · ' + site.name;
        if (body) body.innerHTML = '<div class="sc-muted">正在测试连通性与解析...</div>';
        openModal('sc-pt-test-modal');
        try {
            const res = await apiFetch('/pt/sites/' + site.id + '/test', { method: 'POST' });
            const d = res.data || {};
            const samplesHTML = (d.samples || []).map(sp => (
                '<div class="sc-surface-tonal p-2.5">'
                + '<div class="font-bold text-[12px]">' + escapeHTML(sp.title) + '</div>'
                + '<div class="text-[11px] sc-muted mt-0.5">'
                + (sp.discount ? '<span class="sc-chip sc-chip-success mr-1">' + escapeHTML(sp.discount) + '</span>' : '')
                + escapeHTML(formatBytesHuman(sp.size_bytes))
                + (sp.season > 0 ? (' · S' + String(sp.season).padStart(2, '0') + (sp.episode > 0 ? 'E' + String(sp.episode).padStart(2, '0') : '')) : '')
                + '</div></div>'
            )).join('');
            if (body) {
                body.innerHTML = '<div class="flex flex-wrap items-center gap-2">'
                    + (d.ok ? '<span class="sc-chip sc-chip-success">测试通过</span>' : '<span class="sc-chip sc-chip-danger">测试失败</span>')
                    + '<span class="sc-chip sc-chip-neutral">模式: ' + escapeHTML(d.mode || '-') + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">条目: ' + escapeHTML(d.item_count || 0) + '</span>'
                    + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(d.latency_ms || 0) + ' ms</span>'
                    + '</div>'
                    + '<div class="text-xs ' + (d.ok ? 'sc-muted' : 'sc-danger-text font-bold') + '">' + escapeHTML(d.message || '') + '</div>'
                    + (samplesHTML ? '<div class="space-y-2">' + samplesHTML + '</div>' : '');
            }
            loadPTSites();
        } catch (err) {
            if (body) body.innerHTML = '<div class="sc-danger-text font-bold">' + escapeHTML(err.message) + '</div>';
        }
    }

    function switchPTMPMode(mode) {
        state.ptMPMode = mode === 'api' ? 'api' : 'json';
        if (byId('sc-pt-mp-mode-json')) byId('sc-pt-mp-mode-json').classList.toggle('hidden', state.ptMPMode !== 'json');
        if (byId('sc-pt-mp-mode-api')) byId('sc-pt-mp-mode-api').classList.toggle('hidden', state.ptMPMode !== 'api');
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-pt-mp-mode]').forEach(btn => {
                btn.classList.toggle('is-active', btn.getAttribute('data-sc-pt-mp-mode') === state.ptMPMode);
            });
        }
    }

    async function importMPSites() {
        const payload = state.ptMPMode === 'api'
            ? {
                mode: 'api',
                base_url: (byId('sc-pt-mp-base-url') && byId('sc-pt-mp-base-url').value.trim()) || '',
                token: (byId('sc-pt-mp-token') && byId('sc-pt-mp-token').value.trim()) || '',
            }
            : {
                mode: 'json',
                raw_json: (byId('sc-pt-mp-raw-json') && byId('sc-pt-mp-raw-json').value) || '',
            };
        try {
            const res = await apiFetch('/pt/import-mp-sites', { method: 'POST', body: payload });
            const d = res.data || {};
            const box = byId('sc-pt-mp-import-result');
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '<div class="font-bold">导入完成：新增 ' + escapeHTML(d.added || 0)
                    + ' · 更新 ' + escapeHTML(d.updated || 0)
                    + ' · 跳过 ' + escapeHTML(d.skipped || 0) + '</div>';
            }
            if (byId('sc-pt-mp-token')) byId('sc-pt-mp-token').value = '';
            notify('success', 'MP PT 站点导入完成', '新增 ' + (d.added || 0) + '，更新 ' + (d.updated || 0));
            loadPTSites();
        } catch (err) {
            notify('error', '导入 PT 站点失败', err.message);
        }
    }

    async function loadPTSnapshots() {
        try {
            const res = await apiFetch('/pt/mp-snapshot');
            const d = res.data || {};
            state.ptSnapshots = Array.isArray(d.items) ? d.items : [];
            renderPTSnapshots(d);
        } catch (_) {}
    }

    async function syncPTSnapshot() {
        const payload = {
            base_url: (byId('sc-pt-snap-base-url') && byId('sc-pt-snap-base-url').value.trim()) || '',
            token: (byId('sc-pt-snap-token') && byId('sc-pt-snap-token').value.trim()) || '',
        };
        try {
            const res = await apiFetch('/pt/mp-snapshot/sync', { method: 'POST', body: payload });
            const d = res.data || {};
            state.ptSnapshots = Array.isArray(d.items) ? d.items : [];
            if (byId('sc-pt-snap-token')) byId('sc-pt-snap-token').value = '';
            renderPTSnapshots(d);
            notify('success', 'MP 站点快照已同步', '共 ' + state.ptSnapshots.length + ' 个站点');
        } catch (err) {
            notify('error', '同步 MP 快照失败', err.message);
        }
    }

    function renderPTSnapshots(data) {
        const meta = byId('sc-pt-snapshot-meta');
        if (meta) {
            meta.textContent = state.ptSnapshots.length
                ? (state.ptSnapshots.length + ' 站点 · ' + (data.synced_at ? data.synced_at.slice(0, 19).replace('T', ' ') : '已缓存'))
                : '未同步';
        }
        const tbody = byId('sc-pt-snapshot-tbody');
        if (!tbody) return;
        if (!state.ptSnapshots.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-6 sc-muted">暂无快照数据</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptSnapshots.map(sn => {
            const ratioTxt = sn.ratio_infinite ? '∞' : Number(sn.ratio || 0).toFixed(2);
            return '<tr>'
                + '<td><div class="font-bold">' + escapeHTML(sn.name) + '</div><div class="text-[11px] sc-muted font-mono">' + escapeHTML(sn.domain) + '</div></td>'
                + '<td>' + escapeHTML(sn.username || '-') + '<div class="text-[11px] sc-muted">' + escapeHTML(sn.user_level || '') + '</div></td>'
                + '<td><div class="font-mono text-[12px]">↑ ' + escapeHTML(formatBytesHuman(sn.upload_bytes)) + ' / ↓ ' + escapeHTML(formatBytesHuman(sn.download_bytes)) + '</div>'
                + '<div class="text-[11px] sc-muted">分享率 ' + escapeHTML(ratioTxt) + '</div></td>'
                + '<td><div>魔力 ' + escapeHTML(Math.round(sn.bonus || 0)) + '</div><div class="text-[11px] sc-muted">做种 ' + escapeHTML(sn.seeding || 0) + ' (' + escapeHTML(formatBytesHuman(sn.seeding_size_bytes)) + ')</div></td>'
                + '<td class="text-[11px] sc-muted">' + escapeHTML((sn.synced_at || '').slice(0, 19).replace('T', ' ')) + '</td>'
                + '</tr>';
        }).join('');
    }

    async function runPTSearch() {
        const subID = Number((byId('sc-pt-search-sub') && byId('sc-pt-search-sub').value) || 0);
        const keyword = (byId('sc-pt-search-keyword') && byId('sc-pt-search-keyword').value.trim()) || '';
        const freeOnly = Boolean(byId('sc-pt-search-free-only') && byId('sc-pt-search-free-only').checked);
        let siteIDs;
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const checkboxes = Array.from(global.document.querySelectorAll('[data-sc-pt-search-site]'));
            if (checkboxes.length > 0) {
                siteIDs = [];
                checkboxes.forEach(cb => {
                    if (cb.checked) siteIDs.push(Number(cb.getAttribute('data-sc-pt-search-site')));
                });
            }
        }
        const tbody = byId('sc-pt-search-tbody');
        if (tbody) tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">正在并发跨站搜种中...</td></tr>';
        try {
            const res = await apiFetch('/pt/search', {
                method: 'POST',
                body: {
                    keyword,
                    subscription_id: subID || undefined,
                    site_ids: siteIDs,
                    free_only: freeOnly,
                },
            });
            const d = res.data || {};
            state.ptSearchCandidates = Array.isArray(d.candidates) ? d.candidates : [];
            renderPTSearchResults(d);
        } catch (err) {
            if (tbody) tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-danger-text font-bold">' + escapeHTML(err.message) + '</td></tr>';
            notify('error', '跨站搜种失败', err.message);
        }
    }

    function renderPTSearchResults(data) {
        const statusBox = byId('sc-pt-search-status');
        if (statusBox) {
            const list = Array.isArray(data.site_statuses) ? data.site_statuses : [];
            statusBox.classList.toggle('hidden', list.length === 0);
            statusBox.innerHTML = list.map(st => (
                st.error
                    ? '<span class="sc-chip sc-chip-danger" title="' + escapeHTML(st.error) + '">' + escapeHTML(st.site_name) + ': ' + escapeHTML(st.error) + '</span>'
                    : '<span class="sc-chip sc-chip-success">' + escapeHTML(st.site_name) + ': ' + escapeHTML(st.count || 0) + ' 条</span>'
            )).join('');
        }
        const tbody = byId('sc-pt-search-tbody');
        if (!tbody) return;
        if (!state.ptSearchCandidates.length) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">未检索到匹配的 PT 种子</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptSearchCandidates.map((c, idx) => {
            const promo = c.is_2x_free
                ? '<span class="sc-chip sc-chip-success">2xFree</span>'
                : (c.is_free ? '<span class="sc-chip sc-chip-success">Free</span>' : (c.discount ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.discount) + '</span>' : ''));
            const evalHTML = c.rule_matched
                ? '<span class="sc-chip sc-chip-primary">评分 ' + escapeHTML(c.rule_score || 0) + '</span> '
                    + (c.matched_tags || []).slice(0, 4).map(t => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(t) + '</span>').join(' ')
                : '<span class="sc-chip sc-chip-danger">规则淘汰</span><div class="text-[11px] sc-danger-text mt-1">' + escapeHTML(c.reject_reason || '') + '</div>';
            return '<tr>'
                + '<td><div class="flex items-center gap-1.5"><span class="sc-chip sc-chip-neutral">' + escapeHTML(c.site_name) + '</span>'
                + '<span class="font-bold">' + escapeHTML(c.title) + '</span></div>'
                + (c.subtitle ? '<div class="text-[11px] sc-muted mt-1">' + escapeHTML(c.subtitle) + '</div>' : '')
                + '</td>'
                + '<td><div class="flex flex-wrap items-center gap-1">' + promo + '<span class="font-mono text-[12px]">' + escapeHTML(formatBytesHuman(c.size_bytes)) + '</span></div>'
                + '<div class="text-[11px] sc-muted mt-0.5">做种 ' + escapeHTML(c.seeders || 0) + ' · 吸血 ' + escapeHTML(c.leechers || 0) + '</div></td>'
                + '<td>' + evalHTML + '</td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-pt-push-idx="' + idx + '" data-sc-pt-push-dry="true">演练</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-pt-push-idx="' + idx + '" data-sc-pt-push-dry="false">推送 qB</button>'
                + '</div></td>'
                + '</tr>';
        }).join('');
    }

    async function pushPTSearchCandidate(idx, dryRun) {
        const c = state.ptSearchCandidates[idx];
        if (!c) return;
        const payload = {
            site_id: c.site_id,
            subscription_id: c.matched_subscription_id || undefined,
            torrent_id: c.torrent_id || '',
            title: c.title,
            download_url: c.download_url || '',
            magnet_url: c.magnet_url || '',
            guid: c.guid || '',
            info_hash: c.info_hash || '',
            size_bytes: c.size_bytes || 0,
            season: c.season || 0,
            episode: c.episode || 0,
            rule_score: c.rule_score || 0,
            dry_run: Boolean(dryRun),
        };
        try {
            const res = await apiFetch('/pt/push', { method: 'POST', body: payload });
            const d = res.data || {};
            const ok = d.status === 'pushed' || d.status === 'would_push';
            notify(ok ? 'success' : 'warning', d.status === 'pushed' ? '已推送至 qBittorrent' : (d.status === 'would_push' ? 'Dry-Run 演练成功' : '推送未执行'), d.message || '');
            loadPTHistory();
        } catch (err) {
            notify('error', '推送失败', err.message);
        }
    }

    function renderPTStatusBadge(status, dryRun) {
        switch (status) {
            case 'would_push':
                return '<span class="sc-chip sc-chip-warning">演练 would_push</span>';
            case 'pushed':
                return '<span class="sc-chip sc-chip-success">已推送 pushed</span>';
            case 'skipped_duplicate':
                return '<span class="sc-chip sc-chip-neutral">已跳过 duplicate</span>';
            case 'skipped_in_library':
                return '<span class="sc-chip sc-chip-primary">已入库跳过</span>';
            case 'failed':
                return '<span class="sc-chip sc-chip-danger">失败 failed</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral">' + escapeHTML(status || (dryRun ? 'dry_run' : '-')) + '</span>';
        }
    }

    async function loadPTHistory() {
        const status = byId('sc-pt-hist-status') ? byId('sc-pt-hist-status').value : '';
        const dryRun = byId('sc-pt-hist-dryrun') ? byId('sc-pt-hist-dryrun').value : '';
        const params = new URLSearchParams();
        params.set('page', '1');
        params.set('page_size', '50');
        if (status) params.set('status', status);
        if (dryRun) params.set('dry_run', dryRun);
        try {
            const res = await apiFetch('/pt/history?' + params.toString());
            const d = res.data || res;
            state.ptHistory = Array.isArray(d.items) ? d.items : [];
            renderPTHistoryTable();
        } catch (err) {
            notify('error', '加载推送历史失败', err.message);
        }
    }

    function renderPTHistoryTable() {
        const tbody = byId('sc-pt-history-tbody');
        if (!tbody) return;
        if (!state.ptHistory.length) {
            tbody.innerHTML = '<tr><td colspan="4" class="text-center py-8 sc-muted">暂无推送或演练记录</td></tr>';
            return;
        }
        tbody.innerHTML = state.ptHistory.map(h => {
            const epTxt = h.season > 0 ? ('S' + String(h.season).padStart(2, '0') + (h.episode > 0 ? 'E' + String(h.episode).padStart(2, '0') : '')) : '';
            return '<tr>'
                + '<td><div class="text-[12px] font-mono">' + escapeHTML((h.created_at || '').slice(0, 19).replace('T', ' ')) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(h.site_name || '-') + '</div></td>'
                + '<td><div class="font-bold text-[12px]">' + escapeHTML(h.torrent_title) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML([epTxt, formatBytesHuman(h.size_bytes), h.rule_score ? ('评分 ' + h.rule_score) : ''].filter(Boolean).join(' · ')) + '</div></td>'
                + '<td>' + renderPTStatusBadge(h.status, h.dry_run) + '</td>'
                + '<td><div class="text-[11px] font-mono sc-muted">' + escapeHTML(h.target_save_path || '-') + '</div>'
                + '<div class="text-[12px] mt-0.5">' + escapeHTML(h.message || '') + '</div></td>'
                + '</tr>';
        }).join('');
    }

    // ==================== Tab 6: Resource Providers (SubX Phase 1B) ====================

    function populateRHSearchSubscriptions() {
        const sel = byId('sc-rh-search-sub');
        if (!sel) return;
        const prev = sel.value;
        const list = state.ptAllSubscriptions.length ? state.ptAllSubscriptions : state.contents;
        let html = '<option value="">不绑定订阅（按默认 Phase 1A 规则门控）</option>';
        list.forEach(sub => {
            const seasonTag = sub.media_type === 'tv' && sub.season > 0 ? (' S' + String(sub.season).padStart(2, '0')) : '';
            const tmdbTag = sub.tmdb_id > 0 ? (' · TMDB:' + sub.tmdb_id) : '';
            html += '<option value="' + escapeHTML(sub.id) + '">' + escapeHTML(sub.title + seasonTag + (sub.year ? ' (' + sub.year + ')' : '') + tmdbTag) + '</option>';
        });
        sel.innerHTML = html;
        if (prev) sel.value = prev;
    }

    async function loadProvidersTab() {
        state.rhLoaded = true;
        await Promise.all([
            loadRHProviders(),
            loadPTSubscriptionOptions(),
            loadRHSnapshots(),
        ]);
    }

    async function loadRHProviders() {
        try {
            const res = await apiFetch('/providers');
            state.rhProviders = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderRHProviders();
            renderRHProviderChips();
        } catch (err) {
            notify('error', '加载资源站列表失败', err.message);
        }
    }

    function renderRHStatusBadge(status) {
        switch (status) {
            case 'ok':
            case 'already_checked':
                return '<span class="sc-chip sc-chip-success">' + escapeHTML(status === 'already_checked' ? '已签到' : '正常') + '</span>';
            case 'blocked':
                return '<span class="sc-chip sc-chip-danger">CF/验证拦截</span>';
            case 'auth_required':
                return '<span class="sc-chip sc-chip-warning">需凭据/Cookie</span>';
            case 'region_blocked':
                return '<span class="sc-chip sc-chip-warning">地区受限</span>';
            case 'uncertain':
                return '<span class="sc-chip sc-chip-warning">结果未知</span>';
            case 'error':
                return '<span class="sc-chip sc-chip-danger">异常</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral">未检测</span>';
        }
    }

    function renderRHProviders() {
        const grid = byId('sc-rh-providers-grid');
        if (!grid) return;
        if (!state.rhProviders.length) {
            grid.innerHTML = '<div class="col-span-full py-8 text-center sc-muted">暂无资源站配置</div>';
            return;
        }
        grid.innerHTML = state.rhProviders.map(p => {
            const caps = p.capabilities || {};
            const creds = [];
            if (p.has_cookie) creds.push('Cookie ' + escapeHTML(p.cookie_masked || '****'));
            if (p.has_password) creds.push('密码已配');
            if (p.has_api_id || p.has_api_key) creds.push('Dev API 已配');
            if (p.has_app_token) creds.push('Token 已配');
            const credHTML = creds.length
                ? creds.map(c => '<span class="sc-chip sc-chip-neutral">' + c + '</span>').join(' ')
                : '<span class="text-[11px] sc-muted">未配置私有凭据</span>';
            const checkinBtn = caps.checkin
                ? '<button type="button" class="ra-act-btn ra-act-btn--emerald" data-sc-rh-action="checkin" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-calendar-check"></i><span>签到</span></button>'
                : '';
            return '<div class="sc-rh-provider-card ' + (p.enabled ? 'is-enabled' : '') + '">'
                + '<div class="space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div class="min-w-0">'
                + '<div class="font-extrabold text-[14px] truncate">' + escapeHTML(p.display_name || p.provider_key) + '</div>'
                + '<div class="text-[11px] font-mono sc-muted truncate">' + escapeHTML(p.base_url || '-') + '</div>'
                + '</div>'
                + '<button type="button" class="ra-act-btn ' + (p.enabled ? 'ra-act-btn--solid-blue' : 'ra-act-btn--slate') + ' shrink-0" data-sc-rh-action="toggle" data-sc-rh-key="' + escapeHTML(p.provider_key) + '">'
                + (p.enabled ? '已启用' : '已停用') + '</button>'
                + '</div>'
                + '<div class="flex flex-wrap items-center gap-1.5">'
                + renderRHStatusBadge(p.last_status)
                + (p.max_credit > 0 ? '<span class="sc-chip sc-chip-primary">上限 ' + escapeHTML(p.max_credit) + ' 积分</span>' : '')
                + (caps.requires_tmdb ? '<span class="sc-chip sc-chip-neutral">TMDB索引</span>' : '')
                + '</div>'
                + '<div class="flex flex-wrap gap-1">' + credHTML + '</div>'
                + (p.last_error ? '<div class="text-[11px] sc-danger-text line-clamp-2" title="' + escapeHTML(p.last_error) + '">' + escapeHTML(p.last_error) + '</div>' : '')
                + '</div>'
                + '<div class="flex flex-wrap items-center gap-1.5 pt-2 sc-divider-top">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-rh-action="config" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-sliders"></i><span>配置</span></button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-rh-action="ping" data-sc-rh-key="' + escapeHTML(p.provider_key) + '"><i class="fa-solid fa-plug"></i><span>测试连通</span></button>'
                + checkinBtn
                + '</div>'
                + '</div>';
        }).join('');
    }

    function renderRHProviderChips() {
        const box = byId('sc-rh-search-provider-chips');
        if (!box) return;
        if (!state.rhProviders.length) {
            box.innerHTML = '';
            return;
        }
        box.innerHTML = state.rhProviders.map(p => (
            '<label class="sc-site-chip-check">'
            + '<input type="checkbox" data-sc-rh-search-provider="' + escapeHTML(p.provider_key) + '" ' + (p.enabled ? 'checked' : '') + '> '
            + '<span>' + escapeHTML(p.display_name || p.provider_key) + '</span>'
            + '</label>'
        )).join('');
    }

    function openRHProviderModal(prov) {
        if (!prov) return;
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setText('sc-rh-modal-title', '配置资源站 · ' + (prov.display_name || prov.provider_key));
        setVal('sc-rh-f-key', prov.provider_key);
        setVal('sc-rh-f-base-url', prov.base_url || '');
        setVal('sc-rh-f-mirrors', Array.isArray(prov.mirror_urls) ? prov.mirror_urls.join('\n') : '');
        setVal('sc-rh-f-proxy-url', prov.proxy_url || '');
        setVal('sc-rh-f-username', prov.username || '');
        setVal('sc-rh-f-priority', prov.priority != null ? prov.priority : 100);
        setVal('sc-rh-f-max-credit', prov.max_credit != null ? prov.max_credit : 0);
        setChk('sc-rh-f-enabled', prov.enabled);

        // NEVER backfill plaintext credentials; reset inputs and clear checkboxes
        ['sc-rh-f-cookie', 'sc-rh-f-password', 'sc-rh-f-api-id', 'sc-rh-f-api-key', 'sc-rh-f-app-token'].forEach(id => setVal(id, ''));
        ['sc-rh-f-clear-cookie', 'sc-rh-f-clear-password', 'sc-rh-f-clear-api-id', 'sc-rh-f-clear-api-key', 'sc-rh-f-clear-app-token'].forEach(id => setChk(id, false));

        setText('sc-rh-f-cookie-hint', prov.has_cookie ? ('当前已配置（脱敏）：' + (prov.cookie_masked || '****')) : '当前未配置');
        setText('sc-rh-f-password-hint', prov.has_password ? ('当前已配置（脱敏）：' + (prov.password_masked || '****')) : '当前未配置');
        setText('sc-rh-f-api-id-hint', prov.has_api_id ? ('当前已配置（脱敏）：' + (prov.api_id_masked || '****')) : '当前未配置');
        setText('sc-rh-f-api-key-hint', prov.has_api_key ? ('当前已配置（脱敏）：' + (prov.api_key_masked || '****')) : '当前未配置');
        setText('sc-rh-f-app-token-hint', prov.has_app_token ? ('当前已配置（脱敏）：' + (prov.app_token_masked || '****')) : '当前未配置');
        openModal('sc-rh-provider-modal');
    }

    async function saveRHProviderFromModal() {
        const key = (byId('sc-rh-f-key') && byId('sc-rh-f-key').value.trim()) || '';
        if (!key) return;
        const payload = {
            enabled: Boolean(byId('sc-rh-f-enabled') && byId('sc-rh-f-enabled').checked),
            base_url: (byId('sc-rh-f-base-url') && byId('sc-rh-f-base-url').value.trim()) || '',
            mirror_urls: splitCSV(byId('sc-rh-f-mirrors') ? byId('sc-rh-f-mirrors').value : ''),
            proxy_url: (byId('sc-rh-f-proxy-url') && byId('sc-rh-f-proxy-url').value.trim()) || '',
            username: (byId('sc-rh-f-username') && byId('sc-rh-f-username').value.trim()) || '',
            priority: Number((byId('sc-rh-f-priority') && byId('sc-rh-f-priority').value) || 100),
            max_credit: Number((byId('sc-rh-f-max-credit') && byId('sc-rh-f-max-credit').value) || 0),
            cookie: (byId('sc-rh-f-cookie') && byId('sc-rh-f-cookie').value.trim()) || '',
            clear_cookie: Boolean(byId('sc-rh-f-clear-cookie') && byId('sc-rh-f-clear-cookie').checked),
            password: (byId('sc-rh-f-password') && byId('sc-rh-f-password').value.trim()) || '',
            clear_password: Boolean(byId('sc-rh-f-clear-password') && byId('sc-rh-f-clear-password').checked),
            api_id: (byId('sc-rh-f-api-id') && byId('sc-rh-f-api-id').value.trim()) || '',
            clear_api_id: Boolean(byId('sc-rh-f-clear-api-id') && byId('sc-rh-f-clear-api-id').checked),
            api_key: (byId('sc-rh-f-api-key') && byId('sc-rh-f-api-key').value.trim()) || '',
            clear_api_key: Boolean(byId('sc-rh-f-clear-api-key') && byId('sc-rh-f-clear-api-key').checked),
            app_token: (byId('sc-rh-f-app-token') && byId('sc-rh-f-app-token').value.trim()) || '',
            clear_app_token: Boolean(byId('sc-rh-f-clear-app-token') && byId('sc-rh-f-clear-app-token').checked),
        };
        try {
            await apiFetch('/providers/' + encodeURIComponent(key), { method: 'PUT', body: payload });
            notify('success', '资源站配置已保存', key);
            closeModal('sc-rh-provider-modal');
            loadRHProviders();
        } catch (err) {
            notify('error', '保存资源站配置失败', err.message);
        }
    }

    async function toggleRHProviderEnabled(prov) {
        try {
            await apiFetch('/providers/' + encodeURIComponent(prov.provider_key), {
                method: 'PUT',
                body: { enabled: !prov.enabled },
            });
            notify('success', prov.enabled ? '已停用资源站' : '已启用资源站', prov.display_name || prov.provider_key);
            loadRHProviders();
        } catch (err) {
            notify('error', '切换资源站状态失败', err.message);
        }
    }

    async function pingRHProvider(prov) {
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(prov.provider_key) + '/ping', { method: 'POST' });
            const d = res.data || {};
            notify(d.ok ? 'success' : 'warning', (prov.display_name || prov.provider_key) + ' 连通测试', d.message || (d.ok ? '连通正常' : '连通失败'));
            loadRHProviders();
        } catch (err) {
            notify('error', '测试连通失败', err.message);
            loadRHProviders();
        }
    }

    async function checkinRHProvider(prov) {
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(prov.provider_key) + '/checkin', { method: 'POST' });
            const d = res.data || {};
            notify(d.ok ? 'success' : 'warning', (prov.display_name || prov.provider_key) + ' 签到结果', d.message || d.status);
            loadRHProviders();
        } catch (err) {
            notify('error', '签到失败', err.message);
            loadRHProviders();
        }
    }

    async function runRHSearch() {
        const subID = Number((byId('sc-rh-search-sub') && byId('sc-rh-search-sub').value) || 0);
        const keyword = (byId('sc-rh-search-keyword') && byId('sc-rh-search-keyword').value.trim()) || '';
        const verify115 = Boolean(byId('sc-rh-search-verify115') && byId('sc-rh-search-verify115').checked);
        const expandLinks = Boolean(byId('sc-rh-search-expand') && byId('sc-rh-search-expand').checked);

        let providers = [];
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            const cbs = Array.from(global.document.querySelectorAll('[data-sc-rh-search-provider]'));
            cbs.forEach(cb => {
                if (cb.checked) providers.push(cb.getAttribute('data-sc-rh-search-provider'));
            });
        }
        const listBox = byId('sc-rh-results-list');
        if (listBox) listBox.innerHTML = '<div class="py-8 text-center sc-muted">正在并发检索资源站并套用 Phase 1A 规则门控...</div>';

        try {
            const res = await apiFetch('/providers/search', {
                method: 'POST',
                body: {
                    keyword,
                    subscription_id: subID || undefined,
                    providers: providers.length ? providers : undefined,
                    verify_115: verify115,
                    expand_external_links: expandLinks,
                    save_snapshot: true,
                },
            });
            const d = res.data || {};
            state.rhCandidates = Array.isArray(d.candidates) ? d.candidates : [];
            renderRHSearchResults(d);
            loadRHSnapshots();
        } catch (err) {
            if (listBox) listBox.innerHTML = '<div class="py-6 text-center sc-danger-text font-bold">' + escapeHTML(err.message) + '</div>';
            notify('error', '资源站检索失败', err.message);
        }
    }

    function render115StatusBadge(status, msg) {
        if (!status) return '';
        const title = msg ? (' title="' + escapeHTML(msg) + '"') : '';
        switch (status) {
            case 'valid':
                return '<span class="sc-chip sc-chip-success"' + title + '>115 有效</span>';
            case 'invalid':
                return '<span class="sc-chip sc-chip-danger"' + title + '>115 失效</span>';
            case 'unknown':
                return '<span class="sc-chip sc-chip-warning"' + title + '>115 未知</span>';
            case 'unsupported':
                return '<span class="sc-chip sc-chip-neutral"' + title + '>非115分享</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral"' + title + '>' + escapeHTML(status) + '</span>';
        }
    }

    function renderRHSearchResults(data) {
        const stBox = byId('sc-rh-search-status');
        if (stBox && data && Array.isArray(data.provider_statuses)) {
            stBox.classList.toggle('hidden', data.provider_statuses.length === 0);
            stBox.innerHTML = data.provider_statuses.map(st => {
                const cls = st.status === 'ok' ? 'sc-chip-success' : (st.status === 'blocked' ? 'sc-chip-danger' : 'sc-chip-warning');
                const label = st.status === 'ok' ? (st.count + ' 条') : (st.message || st.status);
                return '<span class="sc-chip ' + cls + '" title="' + escapeHTML(st.message || '') + '">' + escapeHTML(st.provider + ': ' + label) + '</span>';
            }).join('');
        }
        const box = byId('sc-rh-results-list');
        if (!box) return;
        if (!state.rhCandidates.length) {
            box.innerHTML = '<div class="py-8 text-center sc-muted text-[13px]">未检索到匹配候选资源</div>';
            return;
        }
        box.innerHTML = state.rhCandidates.map((c, idx) => {
            const ruleBadge = c.rule_matched
                ? '<span class="sc-chip sc-chip-success">规则通过</span>'
                : '<span class="sc-chip sc-chip-danger" title="' + escapeHTML(c.rule_reject || '') + '">规则拦截: ' + escapeHTML(c.rule_reject || '未命中') + '</span>';
            const linkBadge = c.locked
                ? '<span class="sc-chip sc-chip-warning">需解锁 (' + escapeHTML(c.credit_cost || 0) + ' 积分)</span>'
                : '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.link_type || 'other') + '</span>';
            const tagsHTML = (c.score_tags || []).slice(0, 5).map(t => '<span class="sc-chip sc-chip-neutral">' + escapeHTML(t) + '</span>').join(' ');
            const actionBtn = c.locked
                ? '<button type="button" class="ra-act-btn ra-act-btn--amber" data-sc-rh-unlock-idx="' + idx + '"><i class="fa-solid fa-unlock-keyhole"></i><span>解锁 (' + escapeHTML(c.credit_cost || 0) + ' 积分)</span></button>'
                : (c.transferable
                    ? '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-rh-transfer-idx="' + idx + '" data-sc-rh-transfer-dry="true">演练</button>'
                      + '<button type="button" class="ra-act-btn ra-act-btn--solid-blue" data-sc-rh-transfer-idx="' + idx + '" data-sc-rh-transfer-dry="false"><i class="fa-solid fa-cloud-arrow-up"></i><span>115 转存</span></button>'
                    : '<button type="button" class="ra-act-btn ra-act-btn--slate" disabled title="非 115/magnet/ed2k 链接不支持直接转存">不可转存</button>');
            const metaLine = [
                c.subgroup ? ('字幕组: ' + c.subgroup) : '',
                c.size_text || (c.size_gb > 0 ? (c.size_gb.toFixed(2) + ' GB') : ''),
                c.published_at || '',
            ].filter(Boolean).join(' · ');
            return '<div class="sc-rh-result-card">'
                + '<div class="flex flex-col lg:flex-row lg:items-center justify-between gap-3">'
                + '<div class="min-w-0 space-y-1.5">'
                + '<div class="flex flex-wrap items-center gap-1.5">'
                + '<span class="sc-chip sc-chip-primary">评分 ' + escapeHTML(c.score || 0) + '</span>'
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.provider) + '</span>'
                + linkBadge
                + ruleBadge
                + render115StatusBadge(c.check_115_status, c.check_115_message)
                + '</div>'
                + '<div class="font-bold text-[14px] break-all">' + escapeHTML(c.title) + '</div>'
                + (metaLine ? '<div class="text-[11px] sc-muted">' + escapeHTML(metaLine) + '</div>' : '')
                + (tagsHTML ? '<div class="flex flex-wrap gap-1">' + tagsHTML + '</div>' : '')
                + '</div>'
                + '<div class="flex flex-wrap items-center gap-1.5 shrink-0">' + actionBtn + '</div>'
                + '</div>'
                + '</div>';
        }).join('');
    }

    async function check115ForCurrentResults() {
        const urls = [];
        const seen = new Set();
        state.rhCandidates.forEach(c => {
            const u = c.share_url || c.url || '';
            if (u && !seen.has(u)) {
                seen.add(u);
                urls.push(u);
            }
        });
        if (!urls.length) {
            notify('warning', '无可验活链接', '请先执行多站搜索');
            return;
        }
        try {
            const res = await apiFetch('/providers/check-115', { method: 'POST', body: { urls } });
            const list = (res.data && Array.isArray(res.data.results)) ? res.data.results : (Array.isArray(res.results) ? res.results : []);
            const map = {};
            list.forEach(item => { map[item.url] = item; });
            state.rhCandidates.forEach(c => {
                const u = c.share_url || c.url || '';
                if (u && map[u]) {
                    c.check_115_status = map[u].status;
                    c.check_115_message = map[u].message || '';
                }
            });
            renderRHSearchResults(null);
            const validCount = list.filter(i => i.status === 'valid').length;
            notify('success', '批量 115 验活完成', '有效 ' + validCount + ' / ' + list.length);
        } catch (err) {
            notify('error', '批量验活失败', err.message);
        }
    }

    async function unlockRHCandidate(idx) {
        const c = state.rhCandidates[idx];
        if (!c || !c.locked) return;
        const meta = c.unlock_meta || {};
        try {
            const res = await apiFetch('/providers/' + encodeURIComponent(c.provider) + '/unlock', {
                method: 'POST',
                body: {
                    link_id: meta.link_id || '',
                    detail_url: meta.detail_url || c.detail_url || '',
                    post_id: meta.post_id || '',
                    resource_index: Number(meta.resource_index || 0),
                    url_index: Number(meta.url_index || 0),
                    role_index: Number(meta.role_index || 0),
                    expected_cost: Number(c.credit_cost || meta.cost || meta.points || 0),
                    meta,
                },
            });
            const d = res.data || {};
            if (d.ok && (d.share_url || d.url)) {
                c.locked = false;
                c.url = d.share_url || d.url;
                c.share_url = d.share_url || d.url;
                c.passcode = d.passcode || '';
                c.link_type = c.url.indexOf('magnet:') === 0 ? 'magnet' : (c.url.indexOf('ed2k:') === 0 ? 'ed2k' : '115');
                c.transferable = true;
                renderRHSearchResults(null);
                notify('success', '资源解锁成功', d.message || '现在可直接触发 115 转存');
            } else {
                notify('warning', '解锁未完成', d.message || d.status || '');
            }
        } catch (err) {
            notify('error', '资源解锁失败', err.message);
        }
    }

    async function transferRHCandidate(idx, dryRun) {
        const c = state.rhCandidates[idx];
        if (!c) return;
        const subID = Number((byId('sc-rh-search-sub') && byId('sc-rh-search-sub').value) || 0);
        try {
            const res = await apiFetch('/providers/transfer', {
                method: 'POST',
                body: {
                    subscription_id: subID || undefined,
                    title: c.title,
                    dry_run: Boolean(dryRun),
                    candidate: c,
                },
            });
            const d = res.data || {};
            notify('success', dryRun ? '转存演练完成' : '已提交 115 转存', d.message || d.target_path || '');
        } catch (err) {
            notify('error', '115 转存失败', err.message);
        }
    }

    async function loadRHSnapshots() {
        try {
            const res = await apiFetch('/providers/snapshots?limit=20');
            state.rhSnapshots = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderRHSnapshots();
        } catch (_) {}
    }

    function renderRHSnapshots() {
        const tbody = byId('sc-rh-snapshots-tbody');
        if (!tbody) return;
        if (!state.rhSnapshots.length) {
            tbody.innerHTML = '<tr><td colspan="3" class="text-center py-6 sc-muted">暂无择优决策快照</td></tr>';
            return;
        }
        tbody.innerHTML = state.rhSnapshots.map(sn => (
            '<tr>'
            + '<td><div class="font-bold text-[12px]">#' + escapeHTML(sn.id) + (sn.subscription_id > 0 ? (' · 订阅 #' + escapeHTML(sn.subscription_id)) : '') + '</div>'
            + '<div class="text-[11px] font-mono sc-muted">' + escapeHTML((sn.created_at || '').slice(0, 19).replace('T', ' ')) + '</div></td>'
            + '<td><span class="sc-chip ' + (sn.status === 'ok' ? 'sc-chip-success' : 'sc-chip-neutral') + '">' + escapeHTML(sn.status || 'ok') + '</span>'
            + '<div class="text-[11px] sc-muted mt-1">' + escapeHTML(sn.message || '') + '</div></td>'
            + '<td class="text-right"><button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-rh-snapshot-id="' + escapeHTML(sn.id) + '">明细</button></td>'
            + '</tr>'
        )).join('');
        if (!state.rhActiveSnapshot && state.rhSnapshots.length > 0) {
            renderRHSnapshotDetail(state.rhSnapshots[0]);
        }
    }

    async function viewRHSnapshotDetail(id) {
        const local = state.rhSnapshots.find(s => s.id === id);
        if (local && Array.isArray(local.decisions)) {
            renderRHSnapshotDetail(local);
            return;
        }
        try {
            const res = await apiFetch('/providers/snapshots/' + id);
            if (res.data) renderRHSnapshotDetail(res.data);
        } catch (err) {
            notify('error', '加载快照明细失败', err.message);
        }
    }

    function renderRHSnapshotDetail(snap) {
        state.rhActiveSnapshot = snap;
        const box = byId('sc-rh-snapshot-detail');
        if (!box) return;
        const decisions = Array.isArray(snap.decisions) ? snap.decisions : [];
        if (!decisions.length) {
            box.innerHTML = '<div class="text-[12px] font-bold">快照 #' + escapeHTML(snap.id) + '</div><div class="text-[12px] sc-muted">本次检索无候选判定记录</div>';
            return;
        }
        box.innerHTML = '<div class="flex flex-wrap items-center justify-between gap-2 pb-2 sc-divider-bottom">'
            + '<div class="font-bold text-[13px]">快照 #' + escapeHTML(snap.id) + ' · ' + escapeHTML(snap.message || '') + '</div>'
            + '<span class="sc-chip sc-chip-neutral">共 ' + decisions.length + ' 条判定</span>'
            + '</div>'
            + '<div class="space-y-1 max-h-72 overflow-y-auto">'
            + decisions.map(d => (
                '<div class="sc-snap-row">'
                + '<div class="min-w-0 flex-1">'
                + '<span class="sc-chip ' + (d.outcome === 'selected' ? 'sc-chip-success' : 'sc-chip-neutral') + ' mr-1.5">' + escapeHTML(d.outcome) + '</span>'
                + '<span class="sc-chip sc-chip-primary mr-1.5">评分 ' + escapeHTML(d.score || 0) + '</span>'
                + '<span class="font-bold">' + escapeHTML(d.title) + '</span>'
                + '<span class="text-[11px] sc-muted ml-1.5">(' + escapeHTML(d.source) + ')</span>'
                + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(d.reason || '') + '</div>'
                + '</div>'
            )).join('')
            + '</div>';
    }

    // ==================== Tab 7: Automation (SubX Phase 2) ====================

    function switchAutoSubTab(sub) {
        state.autoSubTab = sub;
        ['tg-tasks', 'tg-keywords', 'wecom-ip'].forEach(name => {
            const p = byId('sc-auto-sub-' + name);
            if (p) p.classList.toggle('hidden', name !== sub);
        });
        const tgCard = byId('sc-auto-tg-config-card');
        if (tgCard) tgCard.classList.toggle('hidden', sub === 'wecom-ip');
        if (global.document && typeof global.document.querySelectorAll === 'function') {
            global.document.querySelectorAll('[data-sc-auto-sub]').forEach(btn => {
                const active = btn.getAttribute('data-sc-auto-sub') === sub;
                btn.classList.toggle('is-active', active);
                btn.setAttribute('aria-selected', active ? 'true' : 'false');
            });
        }
    }

    async function loadAutomationTab() {
        state.autoLoaded = true;
        await Promise.all([
            loadAutoTGConfig(),
            loadAutoTasks(),
            loadAutoTaskHistory(),
            loadAutoKeywordRules(),
            loadAutoKeywordHistory(),
            loadAutoWeComConfig(),
            loadAutoWeComHistory(),
        ]);
    }

    async function loadAutoTGConfig() {
        try {
            const res = await apiFetch('/automation/tg-tasks/config');
            state.autoTGConfig = res.data || {};
            renderAutoTGConfig(state.autoTGConfig);
        } catch (err) {
            notify('error', '加载 TG 自动化配置失败', err.message);
        }
    }

    function renderAutoTGConfig(cfg) {
        if (!cfg) return;
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setChk('sc-auto-tg-tasks-enabled', cfg.tasks_enabled);
        setChk('sc-auto-tg-kw-enabled', cfg.keywords_enabled);

        // NEVER backfill plaintext credentials or proxy URL with userinfo
        ['sc-auto-tg-api-id', 'sc-auto-tg-api-hash', 'sc-auto-tg-session', 'sc-auto-tg-proxy'].forEach(id => setVal(id, ''));
        ['sc-auto-tg-clear-api-id', 'sc-auto-tg-clear-api-hash', 'sc-auto-tg-clear-session', 'sc-auto-tg-clear-proxy'].forEach(id => setChk(id, false));

        setText('sc-auto-tg-api-id-hint', cfg.has_api_id ? ('已配置（脱敏）：' + (cfg.api_id_masked || '****')) : '未配置');
        setText('sc-auto-tg-api-hash-hint', cfg.has_api_hash ? ('已配置（脱敏）：' + (cfg.api_hash_masked || '****')) : '未配置');
        setText('sc-auto-tg-session-hint', cfg.has_session_string ? ('已配置（脱敏）：' + (cfg.session_string_masked || '****')) : '未配置');
        setText('sc-auto-tg-proxy-hint', cfg.has_proxy_url ? ('已配置（脱敏）：' + (cfg.proxy_url_masked || '****')) : '未配置（留空沿用全局代理设置）');

        const tasksBanner = byId('sc-auto-tasks-stop-banner');
        if (tasksBanner) {
            const stopped = Boolean(cfg.tasks_stop_state);
            tasksBanner.classList.toggle('hidden', !stopped);
            if (stopped) {
                setText('sc-auto-tasks-stop-text', '[' + cfg.tasks_stop_state + '] ' + (cfg.tasks_stop_message || '已触发安全停机'));
            }
        }
        const kwBanner = byId('sc-auto-kw-stop-banner');
        if (kwBanner) {
            const stopped = Boolean(cfg.keywords_stop_state);
            kwBanner.classList.toggle('hidden', !stopped);
            if (stopped) {
                setText('sc-auto-kw-stop-text', '[' + cfg.keywords_stop_state + '] ' + (cfg.keywords_stop_message || '已触发安全停机'));
            }
        }
    }

    async function saveAutoTGConfig(clearTasksStop, clearKeywordsStop) {
        const val = id => (byId(id) && byId(id).value ? byId(id).value.trim() : '');
        const chk = id => Boolean(byId(id) && byId(id).checked);
        const payload = {
            tasks_enabled: chk('sc-auto-tg-tasks-enabled'),
            keywords_enabled: chk('sc-auto-tg-kw-enabled'),
            clear_tasks_stop: Boolean(clearTasksStop),
            clear_keywords_stop: Boolean(clearKeywordsStop),
            api_id: val('sc-auto-tg-api-id'),
            clear_api_id: chk('sc-auto-tg-clear-api-id'),
            api_hash: val('sc-auto-tg-api-hash'),
            clear_api_hash: chk('sc-auto-tg-clear-api-hash'),
            session_string: val('sc-auto-tg-session'),
            clear_session_string: chk('sc-auto-tg-clear-session'),
            proxy_url: val('sc-auto-tg-proxy'),
            clear_proxy_url: chk('sc-auto-tg-clear-proxy'),
        };
        try {
            const res = await apiFetch('/automation/tg-tasks/config', { method: 'PUT', body: payload });
            state.autoTGConfig = res.data || {};
            renderAutoTGConfig(state.autoTGConfig);
            notify('success', 'TG 自动化配置已保存', res.message || '');
        } catch (err) {
            notify('error', '保存 TG 配置失败', err.message);
        }
    }

    async function discoverAutoTargets(mode) {
        const endpoint = mode === 'keywords' ? '/automation/tg-keywords/discover' : '/automation/tg-tasks/discover';
        const boxId = mode === 'keywords' ? 'sc-auto-kw-discovered' : 'sc-auto-tasks-discovered';
        const listId = mode === 'keywords' ? 'sc-auto-kw-discovered-list' : 'sc-auto-tasks-discovered-list';
        const pickKind = mode === 'keywords' ? 'kw' : 'task';
        try {
            const res = await apiFetch(endpoint, { method: 'POST', body: {} });
            const items = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            const box = byId(boxId);
            const list = byId(listId);
            if (box) box.classList.remove('hidden');
            if (list) {
                if (!items.length) {
                    list.innerHTML = '<span class="text-xs sc-muted">未发现可发送目标</span>';
                } else {
                    list.innerHTML = items.map(d => (
                        '<button type="button" class="ra-act-btn ra-act-btn--slate"'
                        + ' data-sc-auto-pick-target="' + escapeHTML(pickKind) + '"'
                        + ' data-peer-id="' + escapeHTML(d.target_peer_id != null ? String(d.target_peer_id) : '') + '"'
                        + ' data-access-hash="' + escapeHTML(d.target_access_hash != null && String(d.target_access_hash) !== '' ? String(d.target_access_hash) : '0') + '"'
                        + ' data-username="' + escapeHTML(d.target_username || '') + '"'
                        + ' data-name="' + escapeHTML(d.target_name || '') + '"'
                        + ' data-target-type="' + escapeHTML(d.target_type || 'bot') + '">'
                        + '[' + escapeHTML(d.target_type) + '] ' + escapeHTML(d.target_name || d.target_username || d.target_peer_id)
                        + '</button>'
                    )).join('');
                }
            }
            notify('success', '目标发现完成', '共发现 ' + items.length + ' 个目标');
        } catch (err) {
            notify('error', '发现目标失败', err.message);
        }
    }

    async function loadAutoTasks() {
        try {
            const res = await apiFetch('/automation/tg-tasks/tasks');
            state.autoTasks = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderAutoTasksTable();
        } catch (err) {
            notify('error', '加载定时任务失败', err.message);
        }
    }

    function renderAutoStatusChip(status) {
        switch (status) {
            case 'success':
            case 'unchanged':
                return '<span class="sc-chip sc-chip-success">' + escapeHTML(status) + '</span>';
            case 'changed':
            case 'armed':
            case 'queued':
                return '<span class="sc-chip sc-chip-primary">' + escapeHTML(status) + '</span>';
            case 'skipped':
            case 'disarmed':
                return '<span class="sc-chip sc-chip-warning">' + escapeHTML(status) + '</span>';
            case 'failed':
                return '<span class="sc-chip sc-chip-danger">' + escapeHTML(status) + '</span>';
            default:
                return '<span class="sc-chip sc-chip-neutral">' + escapeHTML(status || '待执行') + '</span>';
        }
    }

    function renderAutoTasksTable() {
        const tbody = byId('sc-auto-tasks-tbody');
        if (!tbody) return;
        if (!state.autoTasks.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-8 sc-muted">暂无定时任务</td></tr>';
            return;
        }
        tbody.innerHTML = state.autoTasks.map(t => {
            const sched = t.schedule_type === 'daily'
                ? ('每日 ' + escapeHTML(t.daily_time || '--:--'))
                : ('每 ' + escapeHTML(t.interval_value) + ' ' + escapeHTML(t.interval_unit));
            return '<tr>'
                + '<td><div class="font-bold text-[13px]">' + escapeHTML(t.name) + '</div>'
                + '<div class="text-[11px] font-mono sc-muted sc-truncate-msg">' + escapeHTML(t.message) + '</div></td>'
                + '<td><span class="sc-chip sc-chip-neutral mr-1">' + escapeHTML(t.target_type) + '</span>'
                + '<span class="text-xs font-bold">' + escapeHTML(t.target_name || t.target_username || t.target_peer_id) + '</span></td>'
                + '<td><div class="text-xs font-bold">' + sched + '</div>'
                + '<div class="text-[11px] sc-muted">' + (t.enabled ? '已启用' : '已停用') + '</div></td>'
                + '<td>' + renderAutoStatusChip(t.last_status)
                + '<div class="text-[11px] sc-muted mt-0.5">' + escapeHTML(t.last_message || '') + '</div></td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-auto-task-action="run" data-sc-auto-id="' + escapeHTML(t.id) + '">运行</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-auto-task-action="edit" data-sc-auto-id="' + escapeHTML(t.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-auto-task-action="delete" data-sc-auto-id="' + escapeHTML(t.id) + '">删除</button>'
                + '</div></td></tr>';
        }).join('');
    }

    function openAutoTaskModal(task) {
        const t = task || {};
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        if (byId('sc-auto-task-modal-title')) {
            byId('sc-auto-task-modal-title').textContent = t.id ? ('编辑定时任务 #' + t.id) : '新建 TG 定时任务';
        }
        setVal('sc-auto-task-id', t.id || '');
        setVal('sc-auto-task-name', t.name || '');
        setVal('sc-auto-task-target-type', t.target_type || 'bot');
        setVal('sc-auto-task-peer-id', t.target_peer_id != null && String(t.target_peer_id) !== '' ? String(t.target_peer_id) : '');
        setVal('sc-auto-task-access-hash', t.target_access_hash != null && String(t.target_access_hash) !== '' ? String(t.target_access_hash) : '0');
        setVal('sc-auto-task-username', t.target_username || '');
        setVal('sc-auto-task-target-name', t.target_name || '');
        setVal('sc-auto-task-message', t.message || '');
        setVal('sc-auto-task-schedule-type', t.schedule_type || 'daily');
        setVal('sc-auto-task-daily-time', t.daily_time || '08:30');
        setVal('sc-auto-task-interval-value', t.interval_value || 60);
        setVal('sc-auto-task-interval-unit', t.interval_unit || 'minutes');
        setChk('sc-auto-task-enabled', Boolean(t.enabled));
        openModal('sc-auto-task-modal');
    }

    function normalizeSignedInt64String(raw, fieldLabel) {
        const s = String(raw == null ? '' : raw).trim();
        if (s === '') return '0';
        if (!/^-?[0-9]+$/.test(s)) {
            throw new Error(fieldLabel + ' 须为有效的 64 位整数');
        }
        return s;
    }

    async function saveAutoTaskFromModal() {
        const id = Number((byId('sc-auto-task-id') && byId('sc-auto-task-id').value) || 0);
        const val = idKey => (byId(idKey) && byId(idKey).value ? byId(idKey).value.trim() : '');
        let peerIDStr = '0';
        let accessHashStr = '0';
        try {
            peerIDStr = normalizeSignedInt64String(val('sc-auto-task-peer-id'), '目标 Peer ID');
            accessHashStr = normalizeSignedInt64String(val('sc-auto-task-access-hash'), 'Access Hash');
        } catch (err) {
            notify('error', '参数格式无效', err.message);
            return;
        }
        const payload = {
            name: val('sc-auto-task-name'),
            target_type: val('sc-auto-task-target-type') || 'bot',
            target_peer_id: peerIDStr,
            target_access_hash: accessHashStr,
            target_username: val('sc-auto-task-username'),
            target_name: val('sc-auto-task-target-name'),
            message: val('sc-auto-task-message'),
            schedule_type: val('sc-auto-task-schedule-type') || 'daily',
            daily_time: val('sc-auto-task-daily-time'),
            interval_value: Number(val('sc-auto-task-interval-value') || 60),
            interval_unit: val('sc-auto-task-interval-unit') || 'minutes',
            enabled: Boolean(byId('sc-auto-task-enabled') && byId('sc-auto-task-enabled').checked),
        };
        try {
            if (id > 0) {
                await apiFetch('/automation/tg-tasks/tasks/' + id, { method: 'PUT', body: payload });
            } else {
                await apiFetch('/automation/tg-tasks/tasks', { method: 'POST', body: payload });
            }
            closeModal('sc-auto-task-modal');
            notify('success', '定时任务已保存', '');
            await loadAutoTasks();
        } catch (err) {
            notify('error', '保存定时任务失败', err.message);
        }
    }

    async function runAutoScheduledTask(id) {
        try {
            const res = await apiFetch('/automation/tg-tasks/tasks/' + id + '/run', { method: 'POST', body: {} });
            notify('success', '任务执行完成', res.message || '');
            await Promise.all([loadAutoTasks(), loadAutoTaskHistory(), loadAutoTGConfig()]);
        } catch (err) {
            notify('error', '任务执行失败', err.message);
            await Promise.all([loadAutoTasks(), loadAutoTaskHistory(), loadAutoTGConfig()]);
        }
    }

    async function deleteAutoScheduledTask(id) {
        const ok = await confirmAction({
            type: 'danger',
            title: '删除定时任务',
            message: '确认删除定时任务 #' + id + ' 吗？',
            confirmText: '确认删除',
        });
        if (!ok) return;
        try {
            await apiFetch('/automation/tg-tasks/tasks/' + id, { method: 'DELETE' });
            notify('success', '定时任务已删除', '');
            await loadAutoTasks();
        } catch (err) {
            notify('error', '删除定时任务失败', err.message);
        }
    }

    async function loadAutoTaskHistory() {
        try {
            const res = await apiFetch('/automation/tg-tasks/history?limit=50');
            state.autoTaskHistory = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            const tbody = byId('sc-auto-tasks-history-tbody');
            if (!tbody) return;
            if (!state.autoTaskHistory.length) {
                tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">暂无执行历史</td></tr>';
                return;
            }
            tbody.innerHTML = state.autoTaskHistory.map(h => (
                '<tr>'
                + '<td class="text-xs font-mono">' + escapeHTML((h.created_at || '').slice(0, 19).replace('T', ' ')) + '</td>'
                + '<td><div class="font-bold text-xs">' + escapeHTML(h.task_name) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(h.target_name || h.target_username || '-') + '</div></td>'
                + '<td><span class="sc-chip sc-chip-neutral">' + escapeHTML(h.trigger_mode) + '</span></td>'
                + '<td>' + renderAutoStatusChip(h.status) + ' <span class="text-xs ml-1">' + escapeHTML(h.message || '') + '</span></td>'
                + '</tr>'
            )).join('');
        } catch (_) {}
    }

    async function loadAutoKeywordRules() {
        try {
            const res = await apiFetch('/automation/tg-keywords/rules');
            state.autoKeywordRules = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            renderAutoKeywordRulesTable();
        } catch (err) {
            notify('error', '加载关键词规则失败', err.message);
        }
    }

    function renderAutoKeywordRulesTable() {
        const tbody = byId('sc-auto-kw-tbody');
        if (!tbody) return;
        if (!state.autoKeywordRules.length) {
            tbody.innerHTML = '<tr><td colspan="5" class="text-center py-8 sc-muted">暂无关键词规则</td></tr>';
            return;
        }
        tbody.innerHTML = state.autoKeywordRules.map(r => {
            const isNumeric = r.match_type === 'numeric_gte';
            const armedPill = isNumeric
                ? (r.threshold_armed
                    ? '<span class="sc-chip sc-chip-success">Armed 已武装</span>'
                    : '<span class="sc-chip sc-chip-warning">Disarmed 已解除</span>')
                : '<span class="sc-chip sc-chip-neutral">冷却 ' + escapeHTML(r.cooldown_seconds) + 's</span>';
            const obsText = isNumeric && r.last_observed_value != null
                ? ('最近观测: ' + escapeHTML(r.last_observed_value) + ' / 阈值 ' + escapeHTML(r.numeric_threshold))
                : (r.enabled ? '已启用' : '已停用');
            const rearmBtn = isNumeric
                ? '<button type="button" class="ra-act-btn ra-act-btn--violet" data-sc-auto-kw-action="rearm" data-sc-auto-id="' + escapeHTML(r.id) + '">重武装</button>'
                : '';
            return '<tr>'
                + '<td><div class="font-bold text-[13px]">#' + escapeHTML(r.priority) + ' · ' + escapeHTML(r.name) + '</div>'
                + '<div class="text-[11px] font-mono sc-muted sc-truncate-msg">回复: ' + escapeHTML(r.response_text) + '</div></td>'
                + '<td><span class="sc-chip sc-chip-neutral mr-1">' + escapeHTML(r.target_type) + '</span>'
                + '<span class="text-xs font-bold">' + escapeHTML(r.target_name || r.target_username || r.target_peer_id) + '</span></td>'
                + '<td><span class="sc-chip sc-chip-primary mr-1">' + escapeHTML(r.match_type) + '</span>'
                + '<span class="font-mono text-xs">' + escapeHTML(r.keyword) + '</span></td>'
                + '<td>' + armedPill + '<div class="text-[11px] sc-muted mt-0.5">' + obsText + '</div></td>'
                + '<td class="text-right"><div class="inline-flex flex-wrap justify-end gap-1.5">'
                + rearmBtn
                + '<button type="button" class="ra-act-btn ra-act-btn--slate" data-sc-auto-kw-action="edit" data-sc-auto-id="' + escapeHTML(r.id) + '">编辑</button>'
                + '<button type="button" class="ra-act-btn ra-act-btn--rose" data-action-tone="danger" data-sc-auto-kw-action="delete" data-sc-auto-id="' + escapeHTML(r.id) + '">删除</button>'
                + '</div></td></tr>';
        }).join('');
    }

    function openAutoKeywordModal(rule) {
        const r = rule || {};
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        if (byId('sc-auto-kw-modal-title')) {
            byId('sc-auto-kw-modal-title').textContent = r.id ? ('编辑关键词规则 #' + r.id) : '新建 TG 关键词 / 阈值规则';
        }
        setVal('sc-auto-kw-id', r.id || '');
        setVal('sc-auto-kw-name', r.name || '');
        setVal('sc-auto-kw-target-type', r.target_type === 'bot' ? 'bot' : 'group');
        setVal('sc-auto-kw-peer-id', r.target_peer_id != null && String(r.target_peer_id) !== '' ? String(r.target_peer_id) : '');
        setVal('sc-auto-kw-access-hash', r.target_access_hash != null && String(r.target_access_hash) !== '' ? String(r.target_access_hash) : '0');
        setVal('sc-auto-kw-username', r.target_username || '');
        setVal('sc-auto-kw-target-name', r.target_name || '');
        setVal('sc-auto-kw-match-type', r.match_type || 'contains');
        setVal('sc-auto-kw-keyword', r.keyword || '');
        setVal('sc-auto-kw-response', r.response_text || '');
        setVal('sc-auto-kw-cooldown', r.cooldown_seconds != null ? r.cooldown_seconds : 30);
        setVal('sc-auto-kw-threshold', r.numeric_threshold != null ? r.numeric_threshold : 100);
        setVal('sc-auto-kw-priority', r.priority || 100);
        setChk('sc-auto-kw-repeat', Boolean(r.numeric_repeat));
        setChk('sc-auto-kw-enabled', Boolean(r.enabled));
        openModal('sc-auto-kw-modal');
    }

    async function saveAutoKeywordFromModal() {
        const id = Number((byId('sc-auto-kw-id') && byId('sc-auto-kw-id').value) || 0);
        const val = idKey => (byId(idKey) && byId(idKey).value ? byId(idKey).value.trim() : '');
        let peerIDStr = '0';
        let accessHashStr = '0';
        try {
            peerIDStr = normalizeSignedInt64String(val('sc-auto-kw-peer-id'), '目标 Peer ID');
            accessHashStr = normalizeSignedInt64String(val('sc-auto-kw-access-hash'), 'Access Hash');
        } catch (err) {
            notify('error', '参数格式无效', err.message);
            return;
        }
        const payload = {
            name: val('sc-auto-kw-name'),
            target_type: val('sc-auto-kw-target-type') || 'group',
            target_peer_id: peerIDStr,
            target_access_hash: accessHashStr,
            target_username: val('sc-auto-kw-username'),
            target_name: val('sc-auto-kw-target-name'),
            match_type: val('sc-auto-kw-match-type') || 'contains',
            keyword: val('sc-auto-kw-keyword'),
            response_text: val('sc-auto-kw-response'),
            cooldown_seconds: Number(val('sc-auto-kw-cooldown') || 0),
            numeric_threshold: Number(val('sc-auto-kw-threshold') || 0),
            priority: Number(val('sc-auto-kw-priority') || 100),
            numeric_repeat: Boolean(byId('sc-auto-kw-repeat') && byId('sc-auto-kw-repeat').checked),
            enabled: Boolean(byId('sc-auto-kw-enabled') && byId('sc-auto-kw-enabled').checked),
        };
        try {
            if (id > 0) {
                await apiFetch('/automation/tg-keywords/rules/' + id, { method: 'PUT', body: payload });
            } else {
                await apiFetch('/automation/tg-keywords/rules', { method: 'POST', body: payload });
            }
            closeModal('sc-auto-kw-modal');
            notify('success', '关键词规则已保存', '');
            await loadAutoKeywordRules();
        } catch (err) {
            notify('error', '保存关键词规则失败', err.message);
        }
    }

    async function rearmAutoKeywordRule(id) {
        try {
            const res = await apiFetch('/automation/tg-keywords/rules/' + id + '/rearm', { method: 'POST', body: {} });
            notify('success', '阈值规则已重武装', res.message || '');
            await loadAutoKeywordRules();
        } catch (err) {
            notify('error', '重武装失败', err.message);
        }
    }

    async function deleteAutoKeywordRule(id) {
        const ok = await confirmAction({
            type: 'danger',
            title: '删除关键词规则',
            message: '确认删除关键词规则 #' + id + ' 吗？',
            confirmText: '确认删除',
        });
        if (!ok) return;
        try {
            await apiFetch('/automation/tg-keywords/rules/' + id, { method: 'DELETE' });
            notify('success', '关键词规则已删除', '');
            await loadAutoKeywordRules();
        } catch (err) {
            notify('error', '删除关键词规则失败', err.message);
        }
    }

    async function loadAutoKeywordHistory() {
        try {
            const res = await apiFetch('/automation/tg-keywords/history?limit=50');
            state.autoKeywordHistory = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            const tbody = byId('sc-auto-kw-history-tbody');
            if (!tbody) return;
            if (!state.autoKeywordHistory.length) {
                tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">暂无触发记录</td></tr>';
                return;
            }
            tbody.innerHTML = state.autoKeywordHistory.map(h => (
                '<tr>'
                + '<td class="text-xs font-mono">' + escapeHTML((h.received_at || '').slice(0, 19).replace('T', ' ')) + '</td>'
                + '<td><div class="font-bold text-xs">' + escapeHTML(h.rule_name) + '</div>'
                + '<div class="text-[11px] sc-muted">' + escapeHTML(h.target_name || h.target_username || h.target_peer_id) + '</div></td>'
                + '<td><span class="font-mono text-xs">' + escapeHTML(h.matched_value || h.keyword) + '</span>'
                + '<div class="text-[11px] sc-muted">msg #' + escapeHTML(h.source_message_id) + '</div></td>'
                + '<td>' + renderAutoStatusChip(h.status) + ' <span class="text-xs ml-1">' + escapeHTML(h.message || '') + '</span></td>'
                + '</tr>'
            )).join('');
        } catch (_) {}
    }

    function syncWeComOverwriteWarning() {
        const modeEl = byId('sc-auto-wecom-mode');
        const box = byId('sc-auto-wecom-overwrite-box');
        if (!modeEl || !box) return;
        box.classList.toggle('hidden', modeEl.value !== 'overwrite');
    }

    async function loadAutoWeComConfig() {
        try {
            const res = await apiFetch('/automation/wecom-ip/config');
            state.autoWeComConfig = res.data || {};
            renderAutoWeComConfig(state.autoWeComConfig);
        } catch (err) {
            notify('error', '加载企微动态 IP 配置失败', err.message);
        }
    }

    function renderAutoWeComConfig(cfg) {
        if (!cfg) return;
        const setChk = (id, v) => { const el = byId(id); if (el) el.checked = Boolean(v); };
        const setVal = (id, v) => { const el = byId(id); if (el) el.value = v == null ? '' : String(v); };
        const setText = (id, v) => { const el = byId(id); if (el) el.textContent = v || ''; };

        setText('sc-auto-wecom-current-ip', cfg.last_detected_ip || '-');
        setText('sc-auto-wecom-prev-ip', cfg.previous_ip || '-');
        setText('sc-auto-wecom-last-status', cfg.last_error ? ('失败: ' + cfg.last_error) : (cfg.last_status || '未检测'));

        setChk('sc-auto-wecom-enabled', cfg.enabled);
        setChk('sc-auto-wecom-alert', cfg.alert_on_change !== false);
        setVal('sc-auto-wecom-cron', cfg.cron_expr || '*/10 * * * *');
        setVal('sc-auto-wecom-mode', cfg.mode || 'rotate');
        setVal('sc-auto-wecom-planned-ips', Array.isArray(cfg.planned_ips) ? cfg.planned_ips.join(';') : '');
        setVal('sc-auto-wecom-cc-url', cfg.cookiecloud_url || '');
        setChk('sc-auto-wecom-confirm-overwrite', false);

        // NEVER backfill encrypted secrets
        ['sc-auto-wecom-webhook', 'sc-auto-wecom-cc-uuid', 'sc-auto-wecom-cc-pass'].forEach(id => setVal(id, ''));
        ['sc-auto-wecom-clear-webhook', 'sc-auto-wecom-clear-cc-uuid', 'sc-auto-wecom-clear-cc-pass'].forEach(id => setChk(id, false));

        setText('sc-auto-wecom-webhook-hint', cfg.has_webhook_url ? ('已配置（脱敏）：' + (cfg.webhook_url_masked || '****')) : '未配置');
        setText('sc-auto-wecom-cc-uuid-hint', cfg.has_cookiecloud_uuid ? ('已配置（脱敏）：' + (cfg.cookiecloud_uuid_masked || '****')) : '未配置');
        setText('sc-auto-wecom-cc-pass-hint', cfg.has_cookiecloud_password ? ('已配置（脱敏）：' + (cfg.cookiecloud_password_masked || '****')) : '未配置');
        syncWeComOverwriteWarning();
    }

    async function saveAutoWeComConfig() {
        const val = id => (byId(id) && byId(id).value ? byId(id).value.trim() : '');
        const chk = id => Boolean(byId(id) && byId(id).checked);
        const rawPlanned = val('sc-auto-wecom-planned-ips');
        const planned = rawPlanned ? rawPlanned.split(/[;；,，\s]+/).map(s => s.trim()).filter(Boolean) : [];
        const payload = {
            enabled: chk('sc-auto-wecom-enabled'),
            alert_on_change: chk('sc-auto-wecom-alert'),
            cron_expr: val('sc-auto-wecom-cron') || '*/10 * * * *',
            mode: val('sc-auto-wecom-mode') || 'rotate',
            confirm_overwrite: chk('sc-auto-wecom-confirm-overwrite'),
            planned_ips: planned,
            cookiecloud_url: val('sc-auto-wecom-cc-url'),
            cookiecloud_uuid: val('sc-auto-wecom-cc-uuid'),
            clear_cookiecloud_uuid: chk('sc-auto-wecom-clear-cc-uuid'),
            cookiecloud_password: val('sc-auto-wecom-cc-pass'),
            clear_cookiecloud_password: chk('sc-auto-wecom-clear-cc-pass'),
            webhook_url: val('sc-auto-wecom-webhook'),
            clear_webhook_url: chk('sc-auto-wecom-clear-webhook'),
        };
        try {
            const res = await apiFetch('/automation/wecom-ip/config', { method: 'PUT', body: payload });
            state.autoWeComConfig = res.data || {};
            renderAutoWeComConfig(state.autoWeComConfig);
            notify('success', '企微动态 IP 配置已保存', res.message || '');
        } catch (err) {
            notify('error', '保存企微 IP 配置失败', err.message);
        }
    }

    function renderWeComVotes(det) {
        const box = byId('sc-auto-wecom-votes');
        const pills = byId('sc-auto-wecom-votes-pills');
        if (!box || !pills || !det) return;
        box.classList.remove('hidden');
        const html = [];
        if (det.consensus_ip) {
            const count = (det.votes && det.votes[det.consensus_ip]) || 0;
            html.push('<span class="sc-auto-vote-pill is-winner"><i class="fa-solid fa-circle-check"></i>共识: ' + escapeHTML(det.consensus_ip) + ' (' + escapeHTML(count) + ' 票)</span>');
        }
        const sources = Array.isArray(det.sources) ? det.sources : [];
        sources.forEach(s => {
            if (s.ip) {
                html.push('<span class="sc-auto-vote-pill">' + escapeHTML(s.source) + ' → ' + escapeHTML(s.ip) + '</span>');
            } else {
                html.push('<span class="sc-auto-vote-pill is-error">' + escapeHTML(s.source) + ': ' + escapeHTML(s.error || '失败') + '</span>');
            }
        });
        pills.innerHTML = html.join('');
    }

    async function detectAutoWeComIP() {
        try {
            const res = await apiFetch('/automation/wecom-ip/detect', { method: 'POST', body: {} });
            renderWeComVotes(res.data);
            notify('success', '4 源公网 IP 探测成功', res.message || '');
        } catch (err) {
            notify('error', '公网 IP 探测未达成共识', err.message);
        }
    }

    async function runAutoWeComIP() {
        try {
            const res = await apiFetch('/automation/wecom-ip/run', { method: 'POST', body: {} });
            renderWeComVotes(res.data);
            notify('success', 'IP 检查执行完成', res.message || '');
            await Promise.all([loadAutoWeComConfig(), loadAutoWeComHistory()]);
        } catch (err) {
            notify('error', 'IP 检查失败', err.message);
            await Promise.all([loadAutoWeComConfig(), loadAutoWeComHistory()]);
        }
    }

    async function testAutoCookieCloud() {
        const box = byId('sc-auto-wecom-cc-summary');
        try {
            const res = await apiFetch('/automation/wecom-ip/cookiecloud/test', { method: 'POST', body: {} });
            const d = res.data || {};
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '<span class="sc-chip ' + (d.ok ? 'sc-chip-success' : 'sc-chip-warning') + ' mr-2">'
                    + escapeHTML(d.cookie_count || 0) + ' 条有效 Cookie</span>'
                    + '<span>' + escapeHTML(d.message || '') + (d.latest_expiry ? ('（最晚到期 ' + escapeHTML(d.latest_expiry) + '）') : '') + '</span>';
            }
            notify('success', 'CookieCloud 摘要校验完成', d.message || '');
        } catch (err) {
            if (box) {
                box.classList.remove('hidden');
                box.innerHTML = '<span class="sc-chip sc-chip-danger">' + escapeHTML(err.message) + '</span>';
            }
            notify('error', 'CookieCloud 校验失败', err.message);
        }
    }

    async function loadAutoWeComHistory() {
        try {
            const res = await apiFetch('/automation/wecom-ip/history?limit=50');
            state.autoWeComHistory = Array.isArray(res.data) ? res.data : (Array.isArray(res.items) ? res.items : []);
            const tbody = byId('sc-auto-wecom-history-tbody');
            if (!tbody) return;
            if (!state.autoWeComHistory.length) {
                tbody.innerHTML = '<tr><td colspan="4" class="text-center py-6 sc-muted">暂无探测历史</td></tr>';
                return;
            }
            tbody.innerHTML = state.autoWeComHistory.map(h => {
                const votesText = h.votes ? Object.entries(h.votes).map(([k, v]) => k + ':' + v).join(', ') : '';
                return '<tr>'
                    + '<td class="text-xs font-mono">' + escapeHTML((h.created_at || '').slice(0, 19).replace('T', ' ')) + '</td>'
                    + '<td class="font-mono text-xs font-bold">' + escapeHTML(h.detected_ip || '-')
                    + (h.previous_ip ? ('<div class="text-[11px] sc-muted">旧: ' + escapeHTML(h.previous_ip) + '</div>') : '') + '</td>'
                    + '<td><span class="sc-chip sc-chip-neutral mr-1">' + escapeHTML(h.mode) + '</span>'
                    + '<span class="font-mono text-[11px]">' + escapeHTML(Array.isArray(h.planned_ips) ? h.planned_ips.join(';') : '') + '</span></td>'
                    + '<td>' + renderAutoStatusChip(h.status) + ' <span class="text-[11px] sc-muted ml-1">' + escapeHTML(votesText) + '</span>'
                    + '<div class="text-[11px] sc-muted mt-0.5">' + escapeHTML(h.message || '') + '</div></td>'
                    + '</tr>';
            }).join('');
        } catch (_) {}
    }

    async function init() {
        bindEvents();
        await loadTemplates();
        await loadContents();
    }

    global.SubscriptionCenter = {
        state,
        escapeHTML,
        splitCSV,
        parseSandboxLines,
        confirmAction,
        openModal,
        closeModal,
        closeTopModal,
        applyKPIFilter,
        switchTab,
        switchMPMode,
        switchPTMPMode,
        loadTemplates,
        loadContents,
        openContentModal,
        saveContentFromModal,
        openTemplateModal,
        renderSearchCandidates,
        searchTMDBForModal,
        runRuleSandbox,
        loadPopularTab,
        previewMPImport,
        executeMPImport,
        openSearchDrawer,
        loadPTTab,
        loadPTConfig,
        savePTConfig,
        loadPTSites,
        loadPTSubscriptionOptions,
        openPTSiteModal,
        runPTRSS,
        runPTSearch,
        pushPTSearchCandidate,
        loadPTHistory,
        importMPSites,
        syncPTSnapshot,
        loadProvidersTab,
        loadRHProviders,
        openRHProviderModal,
        saveRHProviderFromModal,
        toggleRHProviderEnabled,
        pingRHProvider,
        checkinRHProvider,
        runRHSearch,
        check115ForCurrentResults,
        unlockRHCandidate,
        transferRHCandidate,
        loadRHSnapshots,
        viewRHSnapshotDetail,
        switchAutoSubTab,
        loadAutomationTab,
        loadAutoTGConfig,
        saveAutoTGConfig,
        discoverAutoTargets,
        loadAutoTasks,
        openAutoTaskModal,
        saveAutoTaskFromModal,
        runAutoScheduledTask,
        deleteAutoScheduledTask,
        loadAutoKeywordRules,
        openAutoKeywordModal,
        saveAutoKeywordFromModal,
        rearmAutoKeywordRule,
        deleteAutoKeywordRule,
        loadAutoWeComConfig,
        saveAutoWeComConfig,
        detectAutoWeComIP,
        runAutoWeComIP,
        testAutoCookieCloud,
        formatBytesHuman,
        init,
    };

    if (global.document && typeof global.document.addEventListener === 'function') {
        if (global.document.readyState === 'loading') {
            global.document.addEventListener('DOMContentLoaded', init);
        } else if (byId('sc-root')) {
            init();
        }
    }
})(typeof window !== 'undefined' ? window : globalThis);
