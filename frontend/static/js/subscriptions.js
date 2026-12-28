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
    };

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

    function openModal(id) {
        const el = byId(id);
        if (el) el.classList.remove('hidden');
    }

    function closeModal(id) {
        const el = byId(id);
        if (el) el.classList.add('hidden');
    }

    function switchTab(tab) {
        state.activeTab = tab;
        const panels = ['contents', 'templates', 'popular', 'mp-import'];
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
            renderContentsTable();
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
                + '<button type="button" class="sc-btn sc-btn-tonal sc-btn-sm" data-sc-action="search" data-sc-id="' + escapeHTML(item.id) + '"><i class="fa-solid fa-magnifying-glass"></i><span>搜索</span></button>'
                + '<button type="button" class="sc-btn sc-btn-outlined sc-btn-sm" data-sc-action="edit" data-sc-id="' + escapeHTML(item.id) + '">编辑</button>'
                + '<button type="button" class="sc-btn sc-btn-danger sc-btn-sm" data-sc-action="delete" data-sc-id="' + escapeHTML(item.id) + '">删除</button>'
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
                return '<button type="button" data-sc-tmdb-pick="' + idx + '" class="w-full text-left px-3 py-2 rounded-xl hover:bg-black/5 dark:hover:bg-white/5 flex items-center justify-between gap-2">'
                    + '<span class="text-[12px] font-bold truncate">' + escapeHTML(m.title || m.name) + ' <span class="sc-muted">(' + escapeHTML(yr || '-') + ')</span></span>'
                    + '<span class="sc-chip sc-chip-primary shrink-0">' + (mt === 'tv' ? '剧集' : '电影') + ' #' + escapeHTML(m.tmdb_id || m.id) + '</span>'
                    + '</button>';
            }).join('');
            box._items = items.slice(0, 8);
        } catch (err) {
            box.innerHTML = '<div class="text-[12px] text-red-500 py-2">' + escapeHTML(err.message) + '</div>';
        }
    }

    async function runBatchContents(action) {
        const ids = Array.from(state.selectedContentIDs);
        if (ids.length === 0) return;
        if (action === 'delete' && typeof global.confirm === 'function' && !global.confirm('确认删除选中的 ' + ids.length + ' 条订阅吗？')) {
            return;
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
                ? '<button type="button" class="sc-btn sc-btn-primary sc-btn-sm" data-sc-transfer-slug="' + escapeHTML(slug) + '"><i class="fa-solid fa-cloud-arrow-up"></i><span>手动转存至 115</span></button>'
                : '<button type="button" class="sc-btn sc-btn-outlined sc-btn-sm" disabled title="该候选缺少资源标识，无法触发转存"><i class="fa-solid fa-ban"></i><span>缺少标识</span></button>';
            return '<div class="sc-surface-tonal p-3.5 space-y-2">'
                + '<div class="flex items-start justify-between gap-2">'
                + '<div class="font-bold text-[13px] break-all">' + escapeHTML(c.title) + '</div>'
                + '<div class="shrink-0">' + stateBadge + '</div></div>'
                + '<div class="flex flex-wrap items-center gap-1.5 text-[11px]">'
                + '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.provider || 'source') + '</span>'
                + (c.share_size ? '<span class="sc-chip sc-chip-neutral">' + escapeHTML(c.share_size) + '</span>' : '')
                + tags + '</div>'
                + (c.reject_reason ? '<div class="text-[11px] text-red-500">淘汰原因：' + escapeHTML(c.reject_reason) + '</div>' : '')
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
                + '<button type="button" class="sc-btn sc-btn-tonal sc-btn-sm" data-sc-tpl-action="sandbox" data-sc-id="' + escapeHTML(tpl.id) + '">沙盒</button>'
                + '<button type="button" class="sc-btn sc-btn-outlined sc-btn-sm" data-sc-tpl-action="edit" data-sc-id="' + escapeHTML(tpl.id) + '">编辑</button>'
                + '<button type="button" class="sc-btn sc-btn-danger sc-btn-sm" data-sc-tpl-action="delete" data-sc-id="' + escapeHTML(tpl.id) + '">删除</button>'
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
                        + (r.reject_reason ? '<div class="text-[11px] text-red-500">' + escapeHTML(r.reject_reason) + '</div>' : '')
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
                + '<div><label class="block text-[10px] sc-muted">最低评分</label><input type="number" step="0.1" min="0" max="10" data-sc-src-field="min_rating" class="sc-input !py-1 !text-[12px]" value="' + escapeHTML(sc.min_rating || 0) + '"></div>'
                + '<div><label class="block text-[10px] sc-muted">最早年份</label><input type="number" min="0" max="2100" data-sc-src-field="min_year" class="sc-input !py-1 !text-[12px]" value="' + escapeHTML(sc.min_year || 0) + '"></div>'
                + '<div><label class="block text-[10px] sc-muted">最大抓取</label><input type="number" min="1" max="50" data-sc-src-field="max_items" class="sc-input !py-1 !text-[12px]" value="' + escapeHTML(sc.max_items || 10) + '"></div>'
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
                + '<td class="text-right"><button type="button" class="sc-btn sc-btn-outlined sc-btn-sm" data-sc-pop-run-id="' + escapeHTML(run.id) + '">查看明细</button></td>'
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
                    + (run.error_message ? '<div class="w-full text-[11px] text-amber-600 dark:text-amber-400">来源告警：' + escapeHTML(run.error_message) + '</div>' : '');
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
            const tabBtn = ev.target.closest ? ev.target.closest('[data-sc-tab]') : null;
            if (tabBtn) { switchTab(tabBtn.getAttribute('data-sc-tab')); return; }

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
                    if (typeof global.confirm !== 'function' || global.confirm('确认删除订阅「' + (item ? item.title : id) + '」吗？')) {
                        apiFetch('/contents/' + id, { method: 'DELETE' })
                            .then(() => {
                                state.selectedContentIDs.delete(id);
                                const selectAll = byId('sc-select-all-contents');
                                if (selectAll) selectAll.checked = false;
                                syncBatchBar();
                                notify('success', '已删除', '');
                                loadContents();
                            })
                            .catch(err => notify('error', '删除失败', err.message));
                    }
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
                    if (typeof global.confirm !== 'function' || global.confirm('确认删除规则模板「' + (tpl ? tpl.name : id) + '」吗？')) {
                        apiFetch('/rule-templates/' + id, { method: 'DELETE' })
                            .then(() => { notify('success', '已删除模板', ''); loadTemplates(); })
                            .catch(err => notify('error', '删除失败', err.message));
                    }
                }
                return;
            }

            const popRunBtn = ev.target.closest ? ev.target.closest('[data-sc-pop-run-id]') : null;
            if (popRunBtn) {
                openPopularRunDetail(Number(popRunBtn.getAttribute('data-sc-pop-run-id')));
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
            if (t.id === 'sc-backup-file' || t.id === 'sc-mp-json-file') {
                const file = t.files && t.files[0];
                if (!file) return;
                const reader = new global.FileReader();
                reader.onload = () => {
                    const targetId = t.id === 'sc-backup-file' ? 'sc-backup-json-input' : 'sc-mp-raw-json';
                    if (byId(targetId)) byId(targetId).value = String(reader.result || '');
                };
                reader.readAsText(file);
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

        const contentForm = byId('sc-content-form');
        if (contentForm) {
            contentForm.addEventListener('submit', ev => {
                if (ev && typeof ev.preventDefault === 'function') ev.preventDefault();
                saveContentFromModal();
            });
        }

        const qInput = byId('sc-filter-q');
        if (qInput) {
            let timer = null;
            qInput.addEventListener('input', () => {
                clearTimeout(timer);
                timer = setTimeout(() => { state.page = 1; loadContents(); }, 250);
            });
        }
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
        switchTab,
        switchMPMode,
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
