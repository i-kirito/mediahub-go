(() => {
    'use strict';

    const API = '/api/plugins/cover_studio';
    const HISTORY_PAGE_STEP = 8;

    const NUMERIC_OVERRIDE_FIELDS = [
        'zh_font_size',
        'en_font_size',
        'zh_font_offset',
        'title_spacing',
        'en_line_spacing',
        'zh_letter_spacing',
        'en_letter_spacing',
    ];

    const state = {
        open: false,
        view: 'page', // 'page' | 'form'
        pageTab: 'style', // 'style' | 'libraries' | 'history' | 'maintain'
        formTab: 'basic-tab', // 'basic-tab' | 'style-tab' | 'title-tab' | 'more-tab' | 'motion-tab' | 'storage-tab'
        styleTarget: '', // '' = all libraries, otherwise library ID
        historyShown: HISTORY_PAGE_STEP,
        cleanArmed: '', // '' | 'images' | 'fonts'
        thumbRefreshToken: '',
        pageState: null,
        form: null,
        pollTimer: null,
        busy: false,
        initialized: false,
    };

    function $(id) {
        return document.getElementById(id);
    }

    function escapeHtml(val) {
        return String(val == null ? '' : val)
            .replace(/&/g, '&amp;')
            .replace(/</g, '&lt;')
            .replace(/>/g, '&gt;')
            .replace(/"/g, '&quot;')
            .replace(/'/g, '&#39;');
    }

    function withThumbRefresh(url) {
        if (!url || !state.thumbRefreshToken) return url || '';
        const sep = url.includes('?') ? '&' : '?';
        return `${url}${sep}rt=${encodeURIComponent(state.thumbRefreshToken)}`;
    }

    function getCsrfToken() {
        const meta = document.querySelector('meta[name="csrf-token"]');
        if (meta && meta.content) return meta.content;
        const m = String(document.cookie || '').match(/(?:^|;\s*)csrftoken=([^;]+)/);
        return m ? decodeURIComponent(m[1]) : '';
    }

    async function apiFetch(path, opts = {}) {
        const headers = Object.assign({ Accept: 'application/json' }, opts.headers || {});
        const method = (opts.method || 'GET').toUpperCase();
        if (method !== 'GET' && method !== 'HEAD') {
            const csrf = getCsrfToken();
            if (csrf) headers['X-CSRF-Token'] = csrf;
            if (opts.body !== undefined && !headers['Content-Type']) {
                headers['Content-Type'] = 'application/json';
            }
        }
        const res = await fetch(API + path, {
            credentials: 'same-origin',
            ...opts,
            method,
            headers,
        });
        let data = null;
        try {
            data = await res.json();
        } catch (_) {
            data = null;
        }
        if (!res.ok || !data || (data.status !== 'success' && data.success !== true)) {
            const msg = (data && (data.message || data.detail || data.error)) || `请求失败 (${res.status})`;
            throw new Error(msg);
        }
        return data.data;
    }

    function showToast(msg, isError = false) {
        const bar = $('mcg-toast');
        const txt = $('mcg-toast-text');
        if (!bar || !txt) return;
        txt.textContent = String(msg || '');
        bar.classList.toggle('mcg-toast-error', Boolean(isError));
        bar.classList.remove('hidden');
    }

    function hideToast() {
        const bar = $('mcg-toast');
        if (bar) bar.classList.add('hidden');
    }

    function styleLabel(index, variant) {
        const styles = (state.pageState && state.pageState.styles) || [];
        const entry = styles.find(s => Number(s.index) === Number(index)) || styles[0];
        const name = entry ? entry.name : '序幕';
        return `${name} · ${variant === 'animated' ? '动态' : '静态'}`;
    }

    function stopPoll() {
        if (state.pollTimer) {
            clearTimeout(state.pollTimer);
            state.pollTimer = null;
        }
    }

    function schedulePollIfRunning() {
        stopPoll();
        if (state.open && state.pageState && state.pageState.task && state.pageState.task.running) {
            state.pollTimer = setTimeout(() => {
                refreshPageState(false).catch(() => {});
            }, 2500);
        }
    }

    async function refreshPageState(resetCleanArm = true) {
        if (resetCleanArm) state.cleanArmed = '';
        const data = await apiFetch('/page-state');
        state.pageState = data;
        if (!state.form && data && data.settings) {
            state.form = JSON.parse(JSON.stringify(data.settings));
        }
        renderPage();
        schedulePollIfRunning();
        return data;
    }

    function setView(view) {
        state.view = view === 'form' ? 'form' : 'page';
        const pageEl = $('mcg-page-view');
        const formEl = $('mcg-form-view');
        const fabEl = $('mcg-settings-fab');
        const crumbEl = $('mcg-modal-crumb');
        if (pageEl) pageEl.classList.toggle('hidden', state.view !== 'page');
        if (formEl) formEl.classList.toggle('hidden', state.view !== 'form');
        if (fabEl) fabEl.classList.toggle('hidden', state.view !== 'page');
        if (crumbEl) crumbEl.textContent = state.view === 'form' ? '动态封面工坊 · 设置' : '动态封面工坊';
        const body = $('mcg-scroll-body');
        if (body) body.scrollTop = 0;
        if (state.view === 'form') {
            loadSettingsIntoForm().catch(err => showToast(err.message, true));
        }
    }

    function setPageTab(tab) {
        const allowed = ['style', 'libraries', 'history', 'maintain'];
        if (!allowed.includes(tab)) return;
        state.pageTab = tab;
        const modal = $('cover-studio-modal');
        if (!modal) return;
        modal.querySelectorAll('[data-mcg-tab]').forEach(btn => {
            const on = btn.dataset.mcgTab === tab;
            btn.classList.toggle('mcg-tab-on', on);
            btn.setAttribute('aria-selected', on ? 'true' : 'false');
        });
        modal.querySelectorAll('[data-mcg-panel]').forEach(pane => {
            pane.classList.toggle('mcg-panel-on', pane.dataset.mcgPanel === tab);
        });
    }

    function setFormTab(tab) {
        const allowed = ['basic-tab', 'style-tab', 'title-tab', 'more-tab', 'motion-tab', 'storage-tab'];
        if (!allowed.includes(tab)) return;
        state.formTab = tab;
        const modal = $('cover-studio-modal');
        if (!modal) return;
        modal.querySelectorAll('[data-mcg-form-tab]').forEach(btn => {
            const on = btn.dataset.mcgFormTab === tab;
            btn.classList.toggle('mcg-form-tab-on', on);
            btn.setAttribute('aria-selected', on ? 'true' : 'false');
        });
        modal.querySelectorAll('[data-mcg-form-pane]').forEach(pane => {
            pane.classList.toggle('mcg-form-pane-on', pane.dataset.mcgFormPane === tab);
        });
    }

    // ==================== Render View 1: 详情页 ====================

    function renderPage() {
        const ctx = state.pageState;
        if (!ctx) return;
        renderHero(ctx);
        renderStylePanel(ctx);
        renderLibrariesPanel(ctx);
        renderHistoryPanel(ctx);
        renderMaintainPanel(ctx);
    }

    function renderHero(ctx) {
        const task = ctx.task || {};
        const running = Boolean(task.running);

        const heroArt = $('mcg-hero-art');
        if (heroArt) {
            if (ctx.hero_image) {
                if (heroArt.getAttribute('src') !== ctx.hero_image) {
                    heroArt.src = ctx.hero_image;
                }
                heroArt.classList.remove('hidden');
            } else {
                heroArt.classList.add('hidden');
            }
        }

        const actionsEl = $('mcg-hero-actions');
        if (actionsEl) {
            if (running) {
                actionsEl.innerHTML =
                    '<button type="button" data-mcg-action="refresh" class="mcg-btn mcg-btn-gold"><i class="fa-solid fa-rotate-right"></i><span>刷新进度</span></button>' +
                    '<button type="button" data-mcg-action="stop-task" class="mcg-btn mcg-btn-glass"><i class="fa-regular fa-circle-stop"></i><span>停止</span></button>';
            } else {
                actionsEl.innerHTML =
                    '<button type="button" data-mcg-action="generate-all" class="mcg-btn mcg-btn-gold"><i class="fa-solid fa-play"></i><span>生成全部封面</span></button>' +
                    '<button type="button" data-mcg-action="refresh" class="mcg-btn mcg-btn-glass"><i class="fa-solid fa-rotate-right"></i><span>刷新</span></button>';
            }
        }

        let statusVal = '空闲';
        if (running) {
            const total = Math.max(1, Number(task.total || 1));
            const done = Math.min(total, Number(task.done || 0));
            statusVal = `生成中 ${done}/${total}`;
        } else if (!ctx.enabled) {
            statusVal = '未启用';
        }

        const libs = Array.isArray(ctx.libraries) ? ctx.libraries : [];
        const ownCount = libs.filter(l => l.own_style).length;
        const libsText = libs.length
            ? `${Number(ctx.library_active || 0)} / ${libs.length}${ownCount ? ` · ${ownCount} 个单独设置` : ''}`
            : '—';

        const stEl = $('mcg-stat-status');
        const styleEl = $('mcg-stat-style');
        const libsEl = $('mcg-stat-libs');
        const runEl = $('mcg-stat-lastrun');
        if (stEl) { stEl.textContent = statusVal; stEl.title = statusVal; }
        const stLabel = ctx.style_label || styleLabel(ctx.style_index || 1, ctx.style_variant || 'animated');
        if (styleEl) { styleEl.textContent = stLabel; styleEl.title = stLabel; }
        if (libsEl) { libsEl.textContent = libsText; libsEl.title = libsText; }
        const lastRunText = ctx.last_run_text || '尚未运行';
        if (runEl) { runEl.textContent = lastRunText; runEl.title = lastRunText; }

        const progEl = $('mcg-progress');
        const barEl = $('mcg-progress-bar');
        const noteEl = $('mcg-progress-note');
        if (running) {
            const total = Math.max(1, Number(task.total || 1));
            const done = Math.min(total, Number(task.done || 0));
            const pct = Math.max(4, Math.min(100, Math.floor((done * 100) / total)));
            if (progEl) progEl.classList.remove('hidden');
            if (barEl) barEl.style.width = `${pct}%`;
            if (noteEl) {
                const cur = task.current ? `正在处理：${task.current}` : '正在准备…';
                noteEl.textContent = `${cur}（生成在后台进行，可随时关闭此窗口）`;
                noteEl.classList.remove('hidden');
            }
        } else {
            if (progEl) progEl.classList.add('hidden');
            if (noteEl) {
                if (ctx.last_result) {
                    noteEl.textContent = ctx.last_result;
                    noteEl.classList.remove('hidden');
                } else {
                    noteEl.textContent = '';
                    noteEl.classList.add('hidden');
                }
            }
        }
    }

    function renderStylePanel(ctx) {
        const libs = Array.isArray(ctx.libraries) ? ctx.libraries : [];
        const target = libs.find(l => l.key === state.styleTarget) || null;
        if (state.styleTarget && !target) state.styleTarget = '';

        const variant = (target && target.own_style) ? target.own_variant : (ctx.style_variant || 'animated');
        const styleIndex = (target && target.own_style) ? Number(target.own_index) : Number(ctx.style_index || 1);
        const warnings = Array.isArray(ctx.warnings) ? ctx.warnings : [];

        const warnBox = $('mcg-warnings');
        const warnTxt = $('mcg-warnings-text');
        if (warnBox && warnTxt) {
            if (warnings.length) {
                warnTxt.textContent = warnings.join('；');
                warnBox.classList.remove('hidden');
            } else {
                warnBox.classList.add('hidden');
            }
        }

        const headingNote = $('mcg-style-heading-note');
        if (headingNote) {
            headingNote.textContent = '点击卡片即可切换，下次生成时生效。' + (ctx.local_preview ? '' : '预览图为示例素材。');
        }

        const stylePanel = $('mcg-panel-style');
        if (stylePanel) {
            stylePanel.querySelectorAll('[data-mcg-variant]').forEach(btn => {
                btn.classList.toggle('mcg-seg-on', btn.dataset.mcgVariant === variant);
            });
        }

        // Library target chips
        const targetsEl = $('mcg-targets');
        const targetBarEl = $('mcg-target-bar');
        if (targetsEl) {
            if (!libs.length) {
                targetsEl.classList.add('hidden');
                targetsEl.innerHTML = '';
            } else {
                targetsEl.classList.remove('hidden');
                let html = '<span class="mcg-targets-label">应用到</span>';
                html += `<button type="button" data-mcg-target="" class="mcg-target${!target ? ' mcg-target-on' : ''}">所有媒体库</button>`;
                for (const lib of libs) {
                    const on = target && target.key === lib.key;
                    const dot = lib.own_style ? '<span class="mcg-target-dot" title="已单独设置风格"></span>' : '';
                    html += `<button type="button" data-mcg-target="${escapeHtml(lib.key)}" title="${escapeHtml(lib.name)}" class="mcg-target${on ? ' mcg-target-on' : ''}"><span>${escapeHtml(lib.name)}</span>${dot}</button>`;
                }
                targetsEl.innerHTML = html;
            }
        }

        if (targetBarEl) {
            if (!target) {
                targetBarEl.classList.add('hidden');
                targetBarEl.innerHTML = '';
            } else {
                targetBarEl.classList.remove('hidden');
                let note = '';
                let actions = '';
                if (target.own_style) {
                    const lbl = styleLabel(target.own_index, target.own_variant);
                    note = `「${target.name}」单独使用「${lbl}」，不受默认风格影响。`;
                    actions += `<button type="button" data-mcg-action="clear-lib-style" data-mcg-lib="${escapeHtml(target.key)}" class="mcg-btn mcg-btn-quiet mcg-btn-sm">恢复跟随默认</button>`;
                } else {
                    const lbl = styleLabel(ctx.style_index || 1, ctx.style_variant || 'animated');
                    note = `「${target.name}」现在跟随默认风格「${lbl}」。点下面的卡片可以给它单独设置。`;
                }
                actions += `<button type="button" data-mcg-action="generate-one" data-mcg-lib="${escapeHtml(target.key)}" class="mcg-btn mcg-btn-gold mcg-btn-sm">生成这个媒体库</button>`;
                targetBarEl.innerHTML = `<div>${escapeHtml(note)}</div><div class="mcg-target-actions">${actions}</div>`;
            }
        }

        // Local preview bar
        const localBarEl = $('mcg-local-bar');
        const source = target || libs.find(l => l.active) || libs[0] || null;
        const local = ctx.local_preview || null;
        const running = Boolean(ctx.task && ctx.task.running);
        if (localBarEl) {
            if (!source || (running && !local)) {
                localBarEl.classList.add('hidden');
                localBarEl.innerHTML = '';
            } else {
                localBarEl.classList.remove('hidden');
                let note = '';
                let actions = '';
                if (local) {
                    note = `下面是你的媒体库「${local.library}」的真实效果（${local.time} 生成）。`;
                    if (!running) {
                        actions += '<button type="button" data-mcg-action="clear-preview" class="mcg-btn mcg-btn-quiet mcg-btn-sm">看示例图</button>';
                        actions += `<button type="button" data-mcg-action="generate-preview" data-mcg-lib="${escapeHtml(source.key)}" class="mcg-btn mcg-btn-gold mcg-btn-sm">用「${escapeHtml(source.name)}」重新生成</button>`;
                    }
                } else {
                    note = '想看看自己的片库用上这些风格的样子？只生成预览，不会改动媒体库封面。';
                    if (!running) {
                        actions += `<button type="button" data-mcg-action="generate-preview" data-mcg-lib="${escapeHtml(source.key)}" class="mcg-btn mcg-btn-gold mcg-btn-sm"><i class="fa-regular fa-images"></i><span>用「${escapeHtml(source.name)}」生成预览</span></button>`;
                    }
                }
                localBarEl.innerHTML = `<div>${escapeHtml(note)}</div><div class="mcg-target-actions">${actions}</div>`;
            }
        }

        // 8-card style gallery
        const galleryEl = $('mcg-style-gallery');
        if (galleryEl) {
            const styles = Array.isArray(ctx.styles) ? ctx.styles : [];
            galleryEl.innerHTML = styles.map(st => {
                const on = Number(st.index) === styleIndex;
                const desc = variant === 'animated' ? `动态：${st.motion}` : st.desc;
                const motionLayer = variant === 'animated'
                    ? `<img class="mcg-style-motion" src="${escapeHtml(st.preview_animated)}" alt="${escapeHtml(st.name)}" loading="lazy"><span class="mcg-gif-tag">GIF</span>`
                    : '';
                return `<button type="button" data-mcg-style-index="${Number(st.index)}" class="mcg-style${on ? ' mcg-style-on' : ''}">
                    <div class="mcg-style-media">
                        <img class="mcg-style-img" src="${escapeHtml(st.preview_static)}" alt="${escapeHtml(st.name)}" loading="lazy">
                        ${motionLayer}
                    </div>
                    <div class="mcg-style-tick"><i class="fa-solid fa-check"></i></div>
                    <div class="mcg-style-meta">
                        <div class="mcg-style-name"><span>${escapeHtml(st.name)}</span></div>
                        <div class="mcg-style-desc">${escapeHtml(desc)}</div>
                    </div>
                </button>`;
            }).join('');
        }
    }

    function renderLibrariesPanel(ctx) {
        const container = $('mcg-libs-container');
        if (!container) return;
        const libs = Array.isArray(ctx.libraries) ? ctx.libraries : [];
        if (!libs.length) {
            if (container.dataset) container.dataset.mcgRenderKey = 'empty';
            container.innerHTML = '<div class="mcg-empty"><i class="fa-regular fa-folder-open mcg-empty-icon"></i><div>还没有可用的媒体库。请在设置中选择媒体服务器并保存。</div></div>';
            return;
        }
        const items = libs.map(lib => ({
            lib,
            thumbSrc: withThumbRefresh(lib.thumb || ''),
        }));
        const renderKey = JSON.stringify(items.map(({ lib, thumbSrc }) => ({
            key: lib.key,
            name: lib.name,
            server: lib.server,
            active: Boolean(lib.active),
            own_style: Boolean(lib.own_style),
            own_index: lib.own_index || 0,
            own_variant: lib.own_variant || '',
            thumbSrc,
            status: lib.status || null,
        })));
        if (container.dataset && container.dataset.mcgRenderKey === renderKey && container.innerHTML) {
            return;
        }
        if (container.dataset) container.dataset.mcgRenderKey = renderKey;
        const rows = items.map(({ lib, thumbSrc }) => {
            const chips = [];
            if (lib.own_style) {
                chips.push(`<span class="mcg-chip mcg-chip-gold">${escapeHtml(styleLabel(lib.own_index, lib.own_variant))}</span>`);
            } else {
                chips.push('<span class="mcg-chip">跟随默认风格</span>');
            }
            const status = lib.status || null;
            if (status) {
                chips.push(`<span class="mcg-chip ${status.ok ? 'mcg-chip-ok' : 'mcg-chip-bad'}">${status.ok ? '成功' : '失败'}</span>`);
            }
            if (!lib.active) {
                chips.push('<span class="mcg-chip">未纳入批量更新</span>');
            }
            let note = `${lib.server || '媒体服务器'} · 尚未生成`;
            if (status && !status.ok && status.message) {
                note = status.message;
            } else if (status) {
                note = `${status.time || ''} · ${status.style || ''}`;
            }
            return `<div class="mcg-lib">
                <div class="mcg-lib-art-wrap">
                    <img class="mcg-lib-art" data-mcg-thumb="1" src="${escapeHtml(thumbSrc)}" alt="${escapeHtml(lib.name)}" loading="lazy">
                    <i class="fa-regular fa-image mcg-lib-art-placeholder hidden"></i>
                </div>
                <div class="mcg-lib-info">
                    <div class="mcg-lib-name" title="${escapeHtml(lib.name)}">${escapeHtml(lib.name)}</div>
                    <div class="mcg-lib-note" title="${escapeHtml((status && status.message) || note)}">${escapeHtml(note)}</div>
                    <div class="mcg-lib-chips">${chips.join('')}</div>
                </div>
                <div class="mcg-lib-actions">
                    <button type="button" data-mcg-action="generate-one" data-mcg-lib="${escapeHtml(lib.key)}" class="mcg-btn mcg-btn-quiet mcg-btn-sm">生成</button>
                    <button type="button" data-mcg-action="pick-lib-style" data-mcg-lib="${escapeHtml(lib.key)}" class="mcg-btn mcg-btn-quiet mcg-btn-sm">换风格</button>
                </div>
            </div>`;
        }).join('');
        container.innerHTML = `<div class="mcg-libs">${rows}</div>`;
        container.querySelectorAll('img[data-mcg-thumb]').forEach(img => {
            img.addEventListener('error', () => {
                img.classList.add('hidden');
                const ph = img.parentElement && img.parentElement.querySelector('.mcg-lib-art-placeholder');
                if (ph) ph.classList.remove('hidden');
            });
        });
    }

    function renderHistoryPanel(ctx) {
        const container = $('mcg-history-container');
        const noteEl = $('mcg-history-heading-note');
        const all = Array.isArray(ctx.history) ? ctx.history : [];
        const total = Number(ctx.history_total || all.length);
        const limit = Number(ctx.history_limit || 10);
        if (noteEl) {
            noteEl.textContent = `共 ${total} 张。每个媒体库最多保留 ${limit} 张，可在设置中调整。`;
        }
        if (!container) return;
        if (!all.length) {
            container.innerHTML = '<div class="mcg-empty"><i class="fa-regular fa-images mcg-empty-icon"></i><div>还没有生成记录。生成一次封面后会出现在这里。</div></div>';
            return;
        }
        const slice = all.slice(0, state.historyShown);
        const cards = slice.map(item => `
            <div class="mcg-cover">
                <img class="mcg-cover-img" src="${escapeHtml(item.src)}" alt="${escapeHtml(item.title)}" loading="lazy">
                <div class="mcg-cover-meta">
                    <div class="mcg-cover-text">
                        <div class="mcg-cover-name" title="${escapeHtml(item.title)}">${escapeHtml(item.title)}</div>
                        <div class="mcg-cover-sub">${escapeHtml(item.mtime)} · ${escapeHtml(item.size)}</div>
                    </div>
                    <button type="button" data-mcg-action="delete-history" data-mcg-history-id="${escapeHtml(item.id)}" class="mcg-icon-del" title="删除" aria-label="删除历史封面">
                        <i class="fa-regular fa-trash-can"></i>
                    </button>
                </div>
            </div>`).join('');
        let html = `<div class="mcg-history">${cards}</div>`;
        if (total > slice.length) {
            html += `<div class="mcg-more"><button type="button" data-mcg-action="history-more" class="mcg-btn mcg-btn-quiet">显示更多（还有 ${total - slice.length} 张）</button></div>`;
        }
        container.innerHTML = html;
    }

    function renderMaintainPanel(ctx) {
        const checksEl = $('mcg-checks-list');
        if (checksEl) {
            const checks = Array.isArray(ctx.checks) ? ctx.checks : [];
            checksEl.innerHTML = checks.map(ch => {
                const cls = ch.ok ? 'mcg-check-ok' : 'mcg-check-bad';
                const icon = ch.ok ? 'fa-regular fa-circle-check' : 'fa-solid fa-circle-exclamation';
                const note = ch.note ? `<div class="mcg-check-note">${escapeHtml(ch.note)}</div>` : '';
                return `<div class="mcg-check ${cls}">
                    <i class="${icon} mcg-check-icon"></i>
                    <div><div>${escapeHtml(ch.title)}</div>${note}</div>
                </div>`;
            }).join('');
        }

        const imgChip = $('mcg-cache-images-chip');
        const fontChip = $('mcg-cache-fonts-chip');
        if (imgChip) imgChip.textContent = ctx.cache_images || '0 B';
        if (fontChip) fontChip.textContent = ctx.cache_fonts || '0 B';

        const imgActions = $('mcg-clean-images-actions');
        if (imgActions) {
            if (state.cleanArmed === 'images') {
                imgActions.innerHTML =
                    '<button type="button" data-mcg-action="confirm-clean-images" class="mcg-btn mcg-btn-danger mcg-btn-sm"><i class="fa-solid fa-trash"></i><span>确认清理，不能恢复</span></button>' +
                    '<button type="button" data-mcg-action="cancel-clean" class="mcg-btn mcg-btn-quiet mcg-btn-sm">取消</button>';
            } else {
                imgActions.innerHTML =
                    '<button type="button" data-mcg-action="arm-clean-images" class="mcg-btn mcg-btn-danger mcg-btn-sm"><i class="fa-solid fa-trash"></i><span>清理</span></button>';
            }
        }

        const fontActions = $('mcg-clean-fonts-actions');
        if (fontActions) {
            if (state.cleanArmed === 'fonts') {
                fontActions.innerHTML =
                    '<button type="button" data-mcg-action="confirm-clean-fonts" class="mcg-btn mcg-btn-danger mcg-btn-sm"><i class="fa-solid fa-font"></i><span>确认清理，不能恢复</span></button>' +
                    '<button type="button" data-mcg-action="cancel-clean" class="mcg-btn mcg-btn-quiet mcg-btn-sm">取消</button>';
            } else {
                fontActions.innerHTML =
                    '<button type="button" data-mcg-action="arm-clean-fonts" class="mcg-btn mcg-btn-danger mcg-btn-sm"><i class="fa-solid fa-font"></i><span>清理</span></button>';
            }
        }
    }

    // ==================== Render View 2: 设置页 ====================

    async function loadSettingsIntoForm() {
        const settings = await apiFetch('/settings');
        state.form = JSON.parse(JSON.stringify(settings));
        renderFormView();
    }

    function setInputVal(id, val) {
        const el = $(id);
        if (!el) return;
        el.value = (val === null || val === undefined) ? '' : String(val);
    }

    function setCheckboxVal(id, checked) {
        const el = $(id);
        if (el) el.checked = Boolean(checked);
    }

    function renderFormView() {
        const f = state.form;
        const ctx = state.pageState || {};
        if (!f) return;

        // Tab 1: 基础
        setCheckboxVal('mcg-f-enabled', f.enabled);
        setCheckboxVal('mcg-f-transfer-monitor', f.transfer_monitor);
        setCheckboxVal('mcg-f-notify', f.notify);
        setCheckboxVal('mcg-f-update-now', f.update_now);
        setInputVal('mcg-f-delay', f.delay);
        setInputVal('mcg-f-cron', f.cron);
        setCheckboxVal('mcg-f-rotate-style', f.rotate_style);
        setInputVal('mcg-f-sort-by', f.sort_by || 'Random');

        // Servers chips
        const serversEl = $('mcg-f-servers');
        if (serversEl) {
            const items = Array.isArray(ctx.server_items) ? ctx.server_items : [];
            const selected = new Set(Array.isArray(f.selected_servers) ? f.selected_servers : []);
            if (!items.length) {
                serversEl.innerHTML = '<span class="mcg-check-chip-empty">暂无可用媒体服务器</span>';
            } else {
                serversEl.innerHTML = items.map(it => {
                    const checked = selected.has(it.value);
                    return `<label class="mcg-check-chip${checked ? ' mcg-check-chip-on' : ''}">
                        <input type="checkbox" class="mcg-check-chip-input" data-mcg-server-opt="${escapeHtml(it.value)}" ${checked ? 'checked' : ''}>
                        <span>${escapeHtml(it.title)}</span>
                    </label>`;
                }).join('');
            }
        }

        // Include libraries chips
        const incEl = $('mcg-f-include-libraries');
        if (incEl) {
            const libs = Array.isArray(ctx.libraries) ? ctx.libraries : [];
            const selected = new Set(Array.isArray(f.include_libraries) ? f.include_libraries : []);
            if (!libs.length) {
                incEl.innerHTML = '<span class="mcg-check-chip-empty">暂无可用媒体库</span>';
            } else {
                incEl.innerHTML = libs.map(lib => {
                    const checked = selected.has(lib.name) || selected.has(lib.id);
                    return `<label class="mcg-check-chip${checked ? ' mcg-check-chip-on' : ''}">
                        <input type="checkbox" class="mcg-check-chip-input" data-mcg-include-lib="${escapeHtml(lib.name)}" ${checked ? 'checked' : ''}>
                        <span>${escapeHtml(lib.name)}</span>
                    </label>`;
                }).join('');
            }
        }

        // Tab 2: 风格
        const formEl = $('mcg-form-view');
        const variant = f.cover_style_variant === 'static' ? 'static' : 'animated';
        if (formEl) {
            formEl.querySelectorAll('[data-mcg-form-variant]').forEach(btn => {
                btn.classList.toggle('mcg-btn-toggle-on', btn.dataset.mcgFormVariant === variant);
            });
            const upVal = f.use_primary === true ? 'true' : (f.use_primary === false ? 'false' : 'auto');
            formEl.querySelectorAll('[data-mcg-use-primary]').forEach(btn => {
                btn.classList.toggle('mcg-btn-toggle-on', btn.dataset.mcgUsePrimary === upVal);
            });
        }
        renderFormStylePicker();

        setInputVal('mcg-f-resolution', f.resolution || '720p');
        setInputVal('mcg-f-bg-color-mode', f.bg_color_mode || 'auto');
        setInputVal('mcg-f-color-ratio', f.color_ratio !== undefined ? f.color_ratio : 0.8);
        setInputVal('mcg-f-custom-bg-color', f.custom_bg_color || '');
        const customRow = $('mcg-custom-color-row');
        if (customRow) {
            customRow.classList.toggle('hidden', f.bg_color_mode !== 'custom');
        }
        const nativeColor = $('mcg-f-custom-bg-color-native');
        if (nativeColor && /^#[0-9a-fA-F]{6}$/.test(f.custom_bg_color || '')) {
            nativeColor.value = f.custom_bg_color;
        }

        // Tab 3: 标题
        setInputVal('mcg-f-title-config', f.title_config || '');

        // Tab 4: 字体排版
        populateFontSelects(ctx.font_items || []);
        renderTypographyPicker();
        setInputVal('mcg-f-zh-font-preset', f.zh_font_preset || 'auto');
        setInputVal('mcg-f-en-font-preset', f.en_font_preset || 'auto');
        setInputVal('mcg-f-zh-font-custom', f.zh_font_custom || '');
        setInputVal('mcg-f-en-font-custom', f.en_font_custom || '');
        setInputVal('mcg-f-title-scale', f.title_scale !== undefined ? f.title_scale : 1);
        setInputVal('mcg-f-zh-font-size', f.zh_font_size);
        setInputVal('mcg-f-en-font-size', f.en_font_size);
        setInputVal('mcg-f-zh-letter-spacing', f.zh_letter_spacing);
        setInputVal('mcg-f-en-letter-spacing', f.en_letter_spacing);
        setInputVal('mcg-f-title-spacing', f.title_spacing);
        setInputVal('mcg-f-en-line-spacing', f.en_line_spacing);
        setInputVal('mcg-f-zh-font-offset', f.zh_font_offset);
        setInputVal('mcg-f-blur-size', f.blur_size !== undefined ? f.blur_size : 50);

        // Tab 5: GIF 动图
        setInputVal('mcg-f-anim-res', f.animation_resolution || '400x225');
        setInputVal('mcg-f-anim-colors', f.animation_reduce_colors || 'medium');
        setInputVal('mcg-f-anim-count', f.animation_image_count !== undefined ? f.animation_image_count : 6);
        setInputVal('mcg-f-anim-duration', f.animation_duration !== undefined ? f.animation_duration : 12);
        setInputVal('mcg-f-anim-fps', f.animation_fps !== undefined ? f.animation_fps : 15);

        // Tab 6: 目录与历史
        setInputVal('mcg-f-covers-input', f.covers_input || '');
        setCheckboxVal('mcg-f-save-recent', f.save_recent_covers);
        setInputVal('mcg-f-history-limit', f.covers_history_limit_per_library !== undefined ? f.covers_history_limit_per_library : 10);
        setInputVal('mcg-f-page-history-limit', f.covers_page_history_limit !== undefined ? f.covers_page_history_limit : 50);
        setInputVal('mcg-f-covers-output', f.covers_output || '');
    }

    function renderFormStylePicker() {
        const picker = $('mcg-form-style-picker');
        const f = state.form;
        const styles = (state.pageState && state.pageState.styles) || [];
        if (!picker || !f) return;
        const variant = f.cover_style_variant === 'static' ? 'static' : 'animated';
        const selectedBase = f.cover_style_base || 'static_1';
        picker.innerHTML = styles.map(st => {
            const val = `static_${st.index}`;
            const on = selectedBase === val;
            const desc = variant === 'animated' ? `动态：${st.motion}` : st.desc;
            const motionLayer = variant === 'animated'
                ? `<img class="mcg-style-motion" src="${escapeHtml(st.preview_animated)}" alt="${escapeHtml(st.name)}" loading="lazy"><span class="mcg-gif-tag">GIF</span>`
                : '';
            return `<button type="button" data-mcg-form-style="${val}" class="mcg-style${on ? ' mcg-style-on' : ''}">
                <div class="mcg-style-media">
                    <img class="mcg-style-img" src="${escapeHtml(st.preview_static)}" alt="${escapeHtml(st.name)}" loading="lazy">
                    ${motionLayer}
                </div>
                <div class="mcg-style-tick"><i class="fa-solid fa-check"></i></div>
                <div class="mcg-style-meta">
                    <div class="mcg-style-name"><span>${escapeHtml(st.name)}</span></div>
                    <div class="mcg-style-desc">${escapeHtml(desc)}</div>
                </div>
            </button>`;
        }).join('');
    }

    function populateFontSelects(items) {
        const zhSel = $('mcg-f-zh-font-preset');
        const enSel = $('mcg-f-en-font-preset');
        if (!Array.isArray(items) || !items.length) return;
        const optsHtml = items.map(it => `<option value="${escapeHtml(it.value)}">${escapeHtml(it.title)}</option>`).join('');
        if (zhSel && zhSel.dataset.populated !== '1') {
            zhSel.innerHTML = optsHtml;
            zhSel.dataset.populated = '1';
        }
        if (enSel && enSel.dataset.populated !== '1') {
            enSel.innerHTML = optsHtml;
            enSel.dataset.populated = '1';
        }
    }

    function renderTypographyPicker() {
        const el = $('mcg-typography-picker');
        const f = state.form;
        const presets = (state.pageState && state.pageState.typography_presets) || [];
        if (!el || !f) return;
        el.innerHTML = presets.map(p => {
            const on = !f.zh_font_custom && !f.en_font_custom
                && f.zh_font_preset === p.zh_font_preset
                && f.en_font_preset === p.en_font_preset;
            const rec = p.recommended ? '<span class="mcg-rec">推荐</span>' : '';
            return `<button type="button" data-mcg-typo-preset="${escapeHtml(p.key)}" class="mcg-style${on ? ' mcg-style-on' : ''}">
                <img class="mcg-style-img" src="${API}/typography-previews/${encodeURIComponent(p.key)}" alt="${escapeHtml(p.name)}" loading="lazy">
                <div class="mcg-style-tick"><i class="fa-solid fa-check"></i></div>
                <div class="mcg-style-meta">
                    <div class="mcg-style-name"><span class="mcg-style-name-inline"><span>${escapeHtml(p.name)}</span>${rec}</span></div>
                    <div class="mcg-style-desc">${escapeHtml(p.desc)}</div>
                </div>
            </button>`;
        }).join('');
    }

    function applyTypographyPreset(key) {
        const presets = (state.pageState && state.pageState.typography_presets) || [];
        const p = presets.find(x => x.key === key);
        if (!state.form || !p) return;
        const f = collectFormFromDOM();
        f.zh_font_preset = p.zh_font_preset;
        f.en_font_preset = p.en_font_preset;
        f.zh_font_custom = '';
        f.en_font_custom = '';
        if (key === 'auto') {
            for (const field of NUMERIC_OVERRIDE_FIELDS) {
                f[field] = null;
            }
            f.title_scale = 1.0;
        }
        renderFormView();
    }

    function readNullableFloat(id) {
        const el = $(id);
        if (!el) return null;
        const raw = String(el.value || '').trim();
        if (raw === '') return null;
        const n = Number(raw);
        return Number.isFinite(n) ? n : null;
    }

    function readFloat(id, fallback) {
        const n = readNullableFloat(id);
        return n === null ? fallback : n;
    }

    function readInt(id, fallback) {
        const n = readNullableFloat(id);
        return n === null ? fallback : Math.round(n);
    }

    function collectFormFromDOM() {
        const f = state.form ? Object.assign({}, state.form) : {};
        f.enabled = Boolean($('mcg-f-enabled') && $('mcg-f-enabled').checked);
        f.transfer_monitor = Boolean($('mcg-f-transfer-monitor') && $('mcg-f-transfer-monitor').checked);
        f.notify = Boolean($('mcg-f-notify') && $('mcg-f-notify').checked);
        f.update_now = Boolean($('mcg-f-update-now') && $('mcg-f-update-now').checked);
        f.delay = readInt('mcg-f-delay', 60);
        f.cron = String(($('mcg-f-cron') && $('mcg-f-cron').value) || '').trim();
        f.rotate_style = Boolean($('mcg-f-rotate-style') && $('mcg-f-rotate-style').checked);
        f.sort_by = ($('mcg-f-sort-by') && $('mcg-f-sort-by').value) || 'Random';

        const serverInputs = document.querySelectorAll('#mcg-f-servers input[data-mcg-server-opt]');
        if (serverInputs.length > 0) {
            const servers = [];
            serverInputs.forEach(el => {
                if (el.checked) servers.push(el.dataset.mcgServerOpt);
            });
            f.selected_servers = servers;
        }

        const includeInputs = document.querySelectorAll('#mcg-f-include-libraries input[data-mcg-include-lib]');
        if (includeInputs.length > 0) {
            const includes = [];
            includeInputs.forEach(el => {
                if (el.checked) includes.push(el.dataset.mcgIncludeLib);
            });
            f.include_libraries = includes;
        }

        const variant = f.cover_style_variant === 'static' ? 'static' : 'animated';
        const base = f.cover_style_base || 'static_1';
        const idxMatch = String(base).match(/(\d+)$/);
        const idx = idxMatch ? Number(idxMatch[1]) : 1;
        f.cover_style_variant = variant;
        f.cover_style_base = `static_${idx}`;
        f.cover_style = `${variant}_${idx}`;

        f.resolution = ($('mcg-f-resolution') && $('mcg-f-resolution').value) || '720p';
        f.bg_color_mode = ($('mcg-f-bg-color-mode') && $('mcg-f-bg-color-mode').value) || 'auto';
        f.color_ratio = readFloat('mcg-f-color-ratio', 0.8);
        f.custom_bg_color = String(($('mcg-f-custom-bg-color') && $('mcg-f-custom-bg-color').value) || '').trim();

        f.title_config = String(($('mcg-f-title-config') && $('mcg-f-title-config').value) || '');

        f.zh_font_preset = ($('mcg-f-zh-font-preset') && $('mcg-f-zh-font-preset').value) || 'auto';
        f.en_font_preset = ($('mcg-f-en-font-preset') && $('mcg-f-en-font-preset').value) || 'auto';
        f.zh_font_custom = String(($('mcg-f-zh-font-custom') && $('mcg-f-zh-font-custom').value) || '').trim();
        f.en_font_custom = String(($('mcg-f-en-font-custom') && $('mcg-f-en-font-custom').value) || '').trim();

        f.title_scale = readFloat('mcg-f-title-scale', 1.0);
        f.zh_font_size = readNullableFloat('mcg-f-zh-font-size');
        f.en_font_size = readNullableFloat('mcg-f-en-font-size');
        f.zh_letter_spacing = readNullableFloat('mcg-f-zh-letter-spacing');
        f.en_letter_spacing = readNullableFloat('mcg-f-en-letter-spacing');
        f.title_spacing = readNullableFloat('mcg-f-title-spacing');
        f.en_line_spacing = readNullableFloat('mcg-f-en-line-spacing');
        f.zh_font_offset = readNullableFloat('mcg-f-zh-font-offset');
        f.blur_size = readFloat('mcg-f-blur-size', 50);

        f.animation_resolution = ($('mcg-f-anim-res') && $('mcg-f-anim-res').value) || '400x225';
        f.animation_reduce_colors = ($('mcg-f-anim-colors') && $('mcg-f-anim-colors').value) || 'medium';
        f.animation_image_count = readInt('mcg-f-anim-count', 6);
        f.animation_duration = readInt('mcg-f-anim-duration', 12);
        f.animation_fps = readInt('mcg-f-anim-fps', 15);

        f.covers_input = String(($('mcg-f-covers-input') && $('mcg-f-covers-input').value) || '').trim();
        f.save_recent_covers = Boolean($('mcg-f-save-recent') && $('mcg-f-save-recent').checked);
        f.covers_history_limit_per_library = readInt('mcg-f-history-limit', 10);
        f.covers_page_history_limit = readInt('mcg-f-page-history-limit', 50);
        f.covers_output = String(($('mcg-f-covers-output') && $('mcg-f-covers-output').value) || '').trim();

        state.form = f;
        return f;
    }

    async function saveSettings() {
        const payload = collectFormFromDOM();
        const saved = await apiFetch('/settings', {
            method: 'PUT',
            body: JSON.stringify(payload),
        });
        state.form = JSON.parse(JSON.stringify(saved));
        await refreshPageState(true);
        showToast('设置已保存');
    }

    // ==================== Actions ====================

    async function handleClick(e) {
        const target = e.target;
        if (!target || typeof target.closest !== 'function') return;

        // Details tabs
        const tabBtn = target.closest('[data-mcg-tab]');
        if (tabBtn) {
            setPageTab(tabBtn.dataset.mcgTab);
            return;
        }

        // Settings tabs
        const formTabBtn = target.closest('[data-mcg-form-tab]');
        if (formTabBtn) {
            setFormTab(formTabBtn.dataset.mcgFormTab);
            return;
        }

        // Details animated / static switch
        const varBtn = target.closest('[data-mcg-variant]');
        if (varBtn) {
            try {
                const data = await apiFetch('/set-variant', {
                    method: 'POST',
                    body: JSON.stringify({
                        variant: varBtn.dataset.mcgVariant,
                        library_id: state.styleTarget || '',
                    }),
                });
                state.pageState = data;
                if (data.settings) state.form = JSON.parse(JSON.stringify(data.settings));
                renderPage();
            } catch (err) {
                showToast(err.message, true);
            }
            return;
        }

        // Library target chip on Style tab
        const tgtBtn = target.closest('[data-mcg-target]');
        if (tgtBtn) {
            state.styleTarget = tgtBtn.dataset.mcgTarget || '';
            renderStylePanel(state.pageState);
            return;
        }

        // Details style card click
        const styleCard = target.closest('[data-mcg-style-index]');
        if (styleCard) {
            const index = Number(styleCard.dataset.mcgStyleIndex);
            try {
                const data = await apiFetch('/select-style', {
                    method: 'POST',
                    body: JSON.stringify({
                        index,
                        library_id: state.styleTarget || '',
                    }),
                });
                state.pageState = data;
                if (data.settings) state.form = JSON.parse(JSON.stringify(data.settings));
                renderPage();
                showToast(`已切换为「${styleLabel(index, (state.styleTarget ? ((data.libraries || []).find(l => l.key === state.styleTarget)?.own_variant || data.style_variant) : data.style_variant))}」`);
            } catch (err) {
                showToast(err.message, true);
            }
            return;
        }

        // Settings form variant toggle
        const formVarBtn = target.closest('[data-mcg-form-variant]');
        if (formVarBtn && state.form) {
            collectFormFromDOM();
            state.form.cover_style_variant = formVarBtn.dataset.mcgFormVariant;
            renderFormView();
            return;
        }

        // Settings form style card click
        const formStyleBtn = target.closest('[data-mcg-form-style]');
        if (formStyleBtn && state.form) {
            state.form.cover_style_base = formStyleBtn.dataset.mcgFormStyle;
            renderFormStylePicker();
            return;
        }

        // Settings form use_primary toggle
        const upBtn = target.closest('[data-mcg-use-primary]');
        if (upBtn && state.form) {
            collectFormFromDOM();
            const v = upBtn.dataset.mcgUsePrimary;
            state.form.use_primary = v === 'true' ? true : (v === 'false' ? false : 'auto');
            renderFormView();
            return;
        }

        // Settings typography preset card click
        const typoBtn = target.closest('[data-mcg-typo-preset]');
        if (typoBtn) {
            applyTypographyPreset(typoBtn.dataset.mcgTypoPreset);
            return;
        }

        // Named actions
        const actBtn = target.closest('[data-mcg-action]');
        if (!actBtn) return;
        const action = actBtn.dataset.mcgAction;
        try {
            if (action === 'refresh') {
                state.thumbRefreshToken = String(Date.now());
                await refreshPageState(true);
                showToast('状态已刷新');
            } else if (action === 'generate-all') {
                const res = await apiFetch('/generate-now', { method: 'POST', body: JSON.stringify({}) });
                if (res && res.state) state.pageState = res.state;
                renderPage();
                schedulePollIfRunning();
                showToast('已开始后台生成全部封面');
            } else if (action === 'generate-one') {
                const libId = actBtn.dataset.mcgLib || '';
                const res = await apiFetch('/generate-now', { method: 'POST', body: JSON.stringify({ library_id: libId }) });
                if (res && res.state) state.pageState = res.state;
                renderPage();
                schedulePollIfRunning();
                showToast('已开始生成该媒体库封面');
            } else if (action === 'stop-task') {
                const res = await apiFetch('/stop-task', { method: 'POST', body: JSON.stringify({}) });
                if (res && res.state) state.pageState = res.state;
                renderPage();
                schedulePollIfRunning();
                showToast('已发送停止信号');
            } else if (action === 'clear-lib-style') {
                const libId = actBtn.dataset.mcgLib || '';
                const data = await apiFetch('/clear-library-style', { method: 'POST', body: JSON.stringify({ library_id: libId }) });
                state.pageState = data;
                renderPage();
                showToast('已恢复跟随默认风格');
            } else if (action === 'pick-lib-style') {
                state.styleTarget = actBtn.dataset.mcgLib || '';
                setPageTab('style');
                renderStylePanel(state.pageState);
            } else if (action === 'generate-preview') {
                const libId = actBtn.dataset.mcgLib || '';
                actBtn.disabled = true;
                try {
                    showToast('正在用媒体库图片生成 8 款预览…');
                    const res = await apiFetch('/generate-preview', { method: 'POST', body: JSON.stringify({ library_id: libId }) });
                    if (res && res.state) state.pageState = res.state;
                    renderPage();
                    showToast('媒体库本地预览已生成');
                } finally {
                    actBtn.disabled = false;
                }
            } else if (action === 'clear-preview') {
                const data = await apiFetch('/clear-preview', { method: 'POST', body: JSON.stringify({}) });
                state.pageState = data;
                renderPage();
                showToast('已切换回示例图');
            } else if (action === 'history-more') {
                state.historyShown += HISTORY_PAGE_STEP;
                renderHistoryPanel(state.pageState);
            } else if (action === 'delete-history') {
                const id = actBtn.dataset.mcgHistoryId || '';
                await apiFetch(`/history/${encodeURIComponent(id)}`, { method: 'DELETE' });
                await refreshPageState(false);
                showToast('已删除该历史封面');
            } else if (action === 'arm-clean-images') {
                state.cleanArmed = 'images';
                renderMaintainPanel(state.pageState);
            } else if (action === 'confirm-clean-images') {
                await apiFetch('/clean-images', { method: 'POST', body: JSON.stringify({}) });
                state.cleanArmed = '';
                await refreshPageState(true);
                showToast('已清理封面与素材缓存');
            } else if (action === 'arm-clean-fonts') {
                state.cleanArmed = 'fonts';
                renderMaintainPanel(state.pageState);
            } else if (action === 'confirm-clean-fonts') {
                await apiFetch('/clean-fonts', { method: 'POST', body: JSON.stringify({}) });
                state.cleanArmed = '';
                await refreshPageState(true);
                showToast('已清理字体缓存');
            } else if (action === 'cancel-clean') {
                state.cleanArmed = '';
                renderMaintainPanel(state.pageState);
            }
        } catch (err) {
            showToast(err.message || '操作失败', true);
        }
    }

    function bindEventsOnce() {
        if (state.initialized) return;
        state.initialized = true;

        const modal = $('cover-studio-modal');
        if (!modal) return;

        modal.addEventListener('click', (e) => {
            if (e.target === modal) {
                closeModal();
                return;
            }
            handleClick(e);
        });

        const closeBtn = $('mcg-close-btn');
        if (closeBtn) closeBtn.addEventListener('click', closeModal);

        const toastClose = $('mcg-toast-close');
        if (toastClose) toastClose.addEventListener('click', hideToast);

        const fab = $('mcg-settings-fab');
        if (fab) fab.addEventListener('click', () => setView('form'));

        const backBtns = [$('mcg-back-to-page-btn'), $('mcg-footer-back-btn')];
        backBtns.forEach(btn => {
            if (btn) btn.addEventListener('click', () => setView('page'));
        });

        const saveBtns = [$('mcg-save-settings-btn'), $('mcg-footer-save-btn')];
        saveBtns.forEach(btn => {
            if (btn) btn.addEventListener('click', () => {
                saveSettings().catch(err => showToast(err.message, true));
            });
        });

        const bgModeSel = $('mcg-f-bg-color-mode');
        if (bgModeSel) {
            bgModeSel.addEventListener('change', () => {
                if (state.form) state.form.bg_color_mode = bgModeSel.value;
                const row = $('mcg-custom-color-row');
                if (row) row.classList.toggle('hidden', bgModeSel.value !== 'custom');
            });
        }

        const customColorText = $('mcg-f-custom-bg-color');
        const customColorNative = $('mcg-f-custom-bg-color-native');
        if (customColorNative && customColorText) {
            customColorNative.addEventListener('input', () => {
                customColorText.value = customColorNative.value.toUpperCase();
                if (state.form) state.form.custom_bg_color = customColorText.value;
            });
            customColorText.addEventListener('input', () => {
                if (state.form) state.form.custom_bg_color = customColorText.value;
                if (/^#[0-9a-fA-F]{6}$/.test(customColorText.value.trim())) {
                    customColorNative.value = customColorText.value.trim();
                }
            });
        }

        const titleFromLibsBtn = $('mcg-title-from-libs-btn');
        if (titleFromLibsBtn) {
            titleFromLibsBtn.addEventListener('click', () => {
                const yaml = (state.pageState && state.pageState.title_from_libraries) || '';
                setInputVal('mcg-f-title-config', yaml);
                if (state.form) state.form.title_config = yaml;
                showToast('已按当前媒体库生成标题模板');
            });
        }

        const titleExampleBtn = $('mcg-title-example-btn');
        if (titleExampleBtn) {
            titleExampleBtn.addEventListener('click', () => {
                const yaml = (state.pageState && state.pageState.title_example) || '';
                setInputVal('mcg-f-title-config', yaml);
                if (state.form) state.form.title_config = yaml;
                showToast('已填入示例标题配置');
            });
        }

        // Sync typography card active ring when user edits font dropdowns or custom font paths
        ['mcg-f-zh-font-preset', 'mcg-f-en-font-preset', 'mcg-f-zh-font-custom', 'mcg-f-en-font-custom'].forEach(id => {
            const el = $(id);
            if (!el) return;
            const ev = el.tagName === 'SELECT' ? 'change' : 'input';
            el.addEventListener(ev, () => {
                if (!state.form) return;
                state.form.zh_font_preset = ($('mcg-f-zh-font-preset') && $('mcg-f-zh-font-preset').value) || 'auto';
                state.form.en_font_preset = ($('mcg-f-en-font-preset') && $('mcg-f-en-font-preset').value) || 'auto';
                state.form.zh_font_custom = String(($('mcg-f-zh-font-custom') && $('mcg-f-zh-font-custom').value) || '').trim();
                state.form.en_font_custom = String(($('mcg-f-en-font-custom') && $('mcg-f-en-font-custom').value) || '').trim();
                renderTypographyPicker();
            });
        });

        // Toggle visual active class on server / include library checkboxes
        modal.addEventListener('change', (e) => {
            const inp = e.target;
            if (!inp || !inp.classList || !inp.classList.contains('mcg-check-chip-input')) return;
            const label = inp.closest('.mcg-check-chip');
            if (label) label.classList.toggle('mcg-check-chip-on', inp.checked);
        });

        document.addEventListener('keydown', (e) => {
            if (e.key === 'Escape' && state.open) {
                closeModal();
            }
        });
    }

    async function openModal() {
        bindEventsOnce();
        const modal = $('cover-studio-modal');
        if (!modal) return;
        state.open = true;
        state.historyShown = HISTORY_PAGE_STEP;
        state.cleanArmed = '';
        hideToast();
        modal.classList.remove('hidden');
        document.body.classList.add('overflow-hidden');
        setView('page');
        setPageTab(state.pageTab || 'style');
        try {
            await refreshPageState(true);
        } catch (err) {
            showToast(err.message || '加载状态失败', true);
        }
    }

    function closeModal() {
        stopPoll();
        state.open = false;
        const modal = $('cover-studio-modal');
        if (modal) modal.classList.add('hidden');
        document.body.classList.remove('overflow-hidden');
    }

    window.CoverStudioPanel = {
        open: openModal,
        close: closeModal,
        setView,
        setPageTab,
        setFormTab,
        refreshPageState,
        saveSettings,
        state,
    };

    if (window.PluginPanelLoader && typeof window.PluginPanelLoader.register === 'function') {
        window.PluginPanelLoader.register('cover_studio', {
            open: openModal,
        });
    }
})();
