// MediaHub Requests & Feedback AI Assistant (Alpine.js component)
// Asset Version: request-ai-v1.1.2-snapshot-20261207
(function () {
    function _toast(message, type) {
        window.dispatchEvent(new CustomEvent('show-toast', {
            detail: { message: String(message || ''), type: type || 'success' },
        }));
    }

    document.addEventListener('alpine:init', () => {
        Alpine.data('requestAiApp', (options = {}) => ({
            canUseAi: Boolean(options.canApproveRequests),
            isAdmin: Boolean(options.isAdmin),
            // 拥有 requests_approve 的子管理员与主管理员一样可以批准/驳回删除审核单。
            canApproveRequests: Boolean(options.canApproveRequests || options.isAdmin),

            // Drawer state
            open: false,
            activeTab: 'diagnosis', // diagnosis | transfer | fix | delete
            ticketType: 'request',
            ticketItem: null,
            originalTicketTmdbId: 0,
            drawerSessionSeq: 0,
            restoringState: false,
            restoredFromHistory: false,
            userInteractedWithPlan: false,

            // Analysis state
            analyzing: false,
            analyzeError: '',
            analysis: null,

            // One-Click & Transfer state (Auto-Discover / 115 / HDHive / re0 -> Frozen Preview -> Plan-Locked Execute -> Completeness Verify)
            transferForm: {
                tmdb_id: 0,
                season: 0,
                media_type: 'tv',
                title: '',
                share_url: '',
                receive_code: '',
                hdhive_slug: '',
                library_name: '',
                hint: '',
                skip_existing: true,
                auto_fix_emby_tmdb: true,
                record_ticket_event: true,
            },
            tmdbLookupLoading: false,
            tmdbLookupError: '',
            tmdbLookupInfo: null,
            tmdbLookupTimer: null,
            tmdbLookupSeq: 0,

            hdhiveSearching: false,
            hdhiveResults: [],
            hdhiveError: '',
            hdhiveNotice: '',
            previewLoading: false,
            previewError: '',
            previewPlan: null,
            snapshotState: null,
            previewOverrides: {}, // { index: 'import' | 'skip' }
            previewFilter: 'all', // all | import | special | skip
            executing: false,
            job: null,
            jobPollTimer: null,

            // Fix TMDB / Emby state
            fixForm: {
                new_tmdb_id: 0,
                new_media_type: 'tv',
                new_season: 0,
                new_title: '',
                emby_item_id: '',
                update_ticket: true,
                update_emby: true,
                refresh_emby: true,
                reason: '',
            },
            fixLookupLoading: false,
            fixLookupTimer: null,
            fixLookupSeq: 0,
            fixSaving: false,
            fixResult: null,

            // Delete approval state
            deleteDraft: {
                reason: '',
                selectedTargets: [],
            },
            deleteCandidatePool: [],
            deleteSubmitting: false,

            // Approvals list & global review modal
            approvalsModalOpen: false,
            approvalsLoading: false,
            approvalsFilter: 'pending',
            approvals: [],
            pendingApprovalsCount: 0,
            approvalChecked: {}, // { approval_id: { target_id: bool } }
            approvalNotes: {}, // { approval_id: string }
            approvalBusy: {}, // { approval_id: bool }

            init() {
                if (!this.canUseAi) return;
                this.refreshPendingCount();

                window.addEventListener('open-request-ai', (ev) => {
                    const detail = ev.detail || {};
                    this.openDrawer(detail.ticket_type || 'request', detail.item || null);
                });
                window.addEventListener('open-request-ai-approvals', () => {
                    this.openApprovalsModal();
                });
            },

            async refreshPendingCount() {
                if (!this.canUseAi) return;
                try {
                    const res = await fetch('/api/manage/requests/ai/approvals?status=pending&limit=50', {
                        headers: { Accept: 'application/json' },
                        cache: 'no-store',
                    });
                    if (!res.ok) return;
                    const body = await res.json();
                    if (body.status === 'success' && body.data) {
                        this.pendingApprovalsCount = Number(body.data.pending_count || 0);
                        window.dispatchEvent(new CustomEvent('request-ai-pending-count', {
                            detail: { count: this.pendingApprovalsCount },
                        }));
                    }
                } catch (_) {
                    // ignore background badge refresh errors
                }
            },

            currentTicketKey() {
                if (this.ticketType === 'feedback') {
                    return `feedback:${Number(this.ticketItem?.id || 0)}`;
                }
                return `request:${Number(this.ticketItem?.tmdb_id || 0)}:${Number(this.ticketItem?.season || 0)}`;
            },

            isActiveJobStatus(status) {
                return ['queued', 'running', 'processing', 'recovering'].includes(String(status || '').toLowerCase());
            },

            isTerminalJobStatus(status) {
                return ['completed', 'partial', 'failed'].includes(String(status || '').toLowerCase());
            },

            jobStatusLabel(status) {
                return {
                    queued: '排队中',
                    running: '执行中',
                    processing: '执行中',
                    recovering: '核验恢复中',
                    completed: '已完成',
                    partial: '部分完成',
                    failed: '执行失败',
                }[String(status || '').toLowerCase()] || String(status || '');
            },

            formatStageDuration(ms) {
                const n = Number(ms);
                if (!Number.isFinite(n) || n <= 0) return '';
                if (n < 1000) return `${Math.round(n)}ms`;
                if (n < 60000) return `${(n / 1000).toFixed(1)}s`;
                if (n >= 3600000) {
                    const hours = Math.floor(n / 3600000);
                    const mins = Math.floor((n % 3600000) / 60000);
                    return `${hours}h ${mins}m`;
                }
                const mins = Math.floor(n / 60000);
                const secs = Math.round((n % 60000) / 1000);
                return `${mins}m ${secs}s`;
            },

            jobVerification() {
                return this.job?.result?.verification || this.job?.verification || null;
            },

            jobCompleteness() {
                return this.job?.result?.completeness || this.job?.completeness_after || null;
            },

            snapshotStatus() {
                return String(this.snapshotState?.snapshot_status || 'pending').toLowerCase();
            },

            snapshotLocked() {
                return ['completed', 'verified', 'stale'].includes(this.snapshotStatus());
            },

            snapshotCompleted() {
                return ['completed', 'verified'].includes(this.snapshotStatus());
            },

            snapshotStatusLabel() {
                const s = this.snapshotState || {};
                if (s.status_label) return s.status_label;
                return {
                    completed: '已完成入库并验收',
                    verified: '已确认入库（存在性已核验）',
                    stale: '快照已过期，需重新生成预览',
                    pending: '待执行预览快照',
                }[this.snapshotStatus()] || '待执行预览快照';
            },

            snapshotCountText() {
                const s = this.snapshotState;
                if (!s) return '';
                const total = Number(s.emby_expected_total || 0);
                const existing = Number(s.emby_existing_total || 0);
                const expected = Number(s.expected_count || 0);
                const matched = Number(s.existing_count || 0);
                const totalText = total > 0 ? `${existing}/${total} 集` : `${existing} 集`;
                if (s.snapshot_status === 'completed') {
                    return `已入库 ${totalText}，本次 ${matched}/${expected} 项已验收`;
                }
                if (s.snapshot_status === 'verified') {
                    return `已入库 ${totalText}，快照 ${matched}/${expected || matched} 项均已存在`;
                }
                return `快照缺口：缺失 ${Number(s.missing_count || 0)} 项，错配 ${Number(s.mismatched_count || 0)} 项`;
            },

            snapshotMainLabel() {
                if (this.executing) return '后台执行中…';
                if (this.snapshotStatus() === 'completed') return '已完成入库并验收';
                if (this.snapshotStatus() === 'verified') return '已确认入库，无需执行';
                if (this.snapshotStatus() === 'stale') return '快照已过期，请重新生成';
                return this.executing ? '后台执行中…' : '确认一键补全并验收';
            },

            async reverifySnapshot() {
                if (!this.ticketItem || this.restoringState) return;
                const seq = this.drawerSessionSeq;
                const params = new URLSearchParams({
                    ticket_type: this.ticketType,
                    tmdb_id: String(this.ticketType === 'request' ? Number(this.ticketItem?.tmdb_id || 0) : 0),
                    season: String(this.ticketType === 'request' ? Number(this.ticketItem?.season || 0) : 0),
                    feedback_id: String(this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0),
                });
                _toast('正在重新核验 Emby 存在性…', 'info');
                try {
                    const res = await fetch(`/api/manage/requests/ai/ticket-state?${params.toString()}`, {
                        headers: { Accept: 'application/json' },
                        cache: 'no-store',
                    });
                    const body = await res.json();
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    if (!res.ok || body.status !== 'success' || !body.data) {
                        throw new Error(body.detail || body.message || '重新核验失败');
                    }
                    this.snapshotState = body.data.snapshot || null;
                    if (body.data.job) this.job = body.data.job;
                    _toast('Emby 存在性核验已刷新', 'success');
                } catch (err) {
                    _toast(err.message || '重新核验失败', 'error');
                }
            },

            openDrawer(ticketType, item) {
                if (!this.canUseAi || !item) return;
                const sessionSeq = ++this.drawerSessionSeq;
                clearTimeout(this.jobPollTimer);
                clearTimeout(this.tmdbLookupTimer);
                clearTimeout(this.fixLookupTimer);
                this.ticketType = ticketType === 'feedback' ? 'feedback' : 'request';
                this.ticketItem = item;
                this.originalTicketTmdbId = Number(item.tmdb_id || 0);
                this.open = true;
                this.activeTab = 'diagnosis';
                this.restoringState = false;
                this.restoredFromHistory = false;
                this.userInteractedWithPlan = false;
                this.executing = false;
                this.analysis = null;
                this.analyzeError = '';
                this.tmdbLookupLoading = false;
                this.tmdbLookupError = '';
                this.tmdbLookupInfo = null;
                this.hdhiveResults = [];
                this.hdhiveError = '';
                this.hdhiveNotice = '';
                this.previewLoading = false;
                this.previewPlan = null;
                this.snapshotState = null;
                this.previewError = '';
                this.previewOverrides = {};
                this.previewFilter = 'all';
                this.job = null;
                this.fixResult = null;
                this.deleteCandidatePool = [];
                this.deleteDraft = { reason: '', selectedTargets: [] };

                this.transferForm = {
                    tmdb_id: Number(item.tmdb_id || 0),
                    season: Number(item.season || 0),
                    media_type: item.media_type === 'movie' ? 'movie' : 'tv',
                    title: String(item.title || item.item_name || '').trim(),
                    share_url: '',
                    receive_code: '',
                    hdhive_slug: '',
                    library_name: '',
                    hint: '',
                    skip_existing: true,
                    auto_fix_emby_tmdb: true,
                    record_ticket_event: true,
                };
                this.fixForm = {
                    new_tmdb_id: Number(item.tmdb_id || 0),
                    new_media_type: item.media_type === 'movie' ? 'movie' : 'tv',
                    new_season: Number(item.season || 0),
                    new_title: String(item.title || item.item_name || '').trim(),
                    emby_item_id: '',
                    update_ticket: this.ticketType === 'request',
                    update_emby: true,
                    refresh_emby: true,
                    reason: '',
                };

                this.runAnalyze(sessionSeq);
                this.restoreTicketState(sessionSeq);
            },

            closeDrawer() {
                this.drawerSessionSeq += 1;
                this.open = false;
                this.executing = false;
                this.restoringState = false;
                clearTimeout(this.jobPollTimer);
                clearTimeout(this.tmdbLookupTimer);
                clearTimeout(this.fixLookupTimer);
            },

            async restoreTicketState(sessionSeq) {
                const seq = sessionSeq ?? this.drawerSessionSeq;
                const expectedKey = this.currentTicketKey();
                const params = new URLSearchParams({
                    ticket_type: this.ticketType,
                    tmdb_id: String(this.ticketType === 'request' ? Number(this.ticketItem?.tmdb_id || 0) : 0),
                    season: String(this.ticketType === 'request' ? Number(this.ticketItem?.season || 0) : 0),
                    feedback_id: String(this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0),
                });
                this.restoringState = true;
                try {
                    const res = await fetch(`/api/manage/requests/ai/ticket-state?${params.toString()}`, {
                        headers: { Accept: 'application/json' },
                        cache: 'no-store',
                    });
                    const body = await res.json();
                    if (
                        seq !== this.drawerSessionSeq
                        || !this.open
                        || this.currentTicketKey() !== expectedKey
                        || this.userInteractedWithPlan
                    ) {
                        return;
                    }
                    if (!res.ok || body.status !== 'success' || !body.data) {
                        return;
                    }
                    const data = body.data;
                    this.snapshotState = data.snapshot || null;
                    if (data.plan) {
                        this._applyPreviewResponse(data.plan);
                        if (data.plan.resolved_share_url && !this.transferForm.share_url) {
                            this.transferForm.share_url = data.plan.resolved_share_url;
                        }
                        if (data.plan.receive_code && !this.transferForm.receive_code) {
                            this.transferForm.receive_code = data.plan.receive_code;
                        }
                        this.restoredFromHistory = true;
                    }
                    if (data.job) {
                        this.job = data.job;
                        this.restoredFromHistory = true;
                        if (data.has_active_job || this.isActiveJobStatus(data.job.status)) {
                            this.executing = true;
                            this.pollJob(data.job.job_id, seq);
                        } else {
                            this.executing = false;
                        }
                    }
                } catch (_) {
                    // ignore background state restore failures so drawer remains usable
                } finally {
                    if (seq === this.drawerSessionSeq) {
                        this.restoringState = false;
                    }
                }
            },

            clearLastJobResult() {
                if (this.job && this.isActiveJobStatus(this.job.status)) {
                    return;
                }
                this.userInteractedWithPlan = true;
                clearTimeout(this.jobPollTimer);
                this.job = null;
                this.previewPlan = null;
                this.snapshotState = null;
                this.previewOverrides = {};
                this.previewError = '';
                this.restoredFromHistory = false;
                this.executing = false;
            },

            resetAndRegeneratePreview() {
                if (this.job && this.isActiveJobStatus(this.job.status)) {
                    return;
                }
                this.clearLastJobResult();
                return this.generateOneClickPreview();
            },

            scheduleTmdbLookup(immediate = false) {
                clearTimeout(this.tmdbLookupTimer);
                const idVal = Number(this.transferForm.tmdb_id || 0);
                if (!Number.isInteger(idVal) || idVal <= 0) {
                    this.tmdbLookupInfo = null;
                    this.tmdbLookupError = '';
                    this.tmdbLookupLoading = false;
                    return;
                }
                const run = () => this.lookupTransferTmdb();
                if (immediate) {
                    run();
                } else {
                    this.tmdbLookupTimer = setTimeout(run, 380);
                }
            },

            async lookupTransferTmdb() {
                const tmdbId = Number(this.transferForm.tmdb_id || 0);
                const mediaType = this.transferForm.media_type === 'movie' ? 'movie' : 'tv';
                if (!Number.isInteger(tmdbId) || tmdbId <= 0) return;

                const seq = ++this.tmdbLookupSeq;
                this.tmdbLookupLoading = true;
                this.tmdbLookupError = '';
                try {
                    const url = `/api/manage/requests/ai/tmdb-lookup?tmdb_id=${encodeURIComponent(tmdbId)}&media_type=${encodeURIComponent(mediaType)}`;
                    const res = await fetch(url, {
                        headers: { Accept: 'application/json' },
                        cache: 'no-store',
                    });
                    const body = await res.json();
                    if (seq !== this.tmdbLookupSeq) return;
                    if (!res.ok || body.status !== 'success' || !body.data) {
                        throw new Error(body.detail || body.message || '未找到对应 TMDB 条目');
                    }
                    this.tmdbLookupInfo = body.data;
                    if (body.data.title) {
                        this.transferForm.title = body.data.title;
                    }
                } catch (err) {
                    if (seq !== this.tmdbLookupSeq) return;
                    this.tmdbLookupInfo = null;
                    this.tmdbLookupError = err.message || 'TMDB 片名反查失败';
                } finally {
                    if (seq === this.tmdbLookupSeq) {
                        this.tmdbLookupLoading = false;
                    }
                }
            },

            scheduleFixTmdbLookup(immediate = false) {
                clearTimeout(this.fixLookupTimer);
                const idVal = Number(this.fixForm.new_tmdb_id || 0);
                if (!Number.isInteger(idVal) || idVal <= 0) return;
                const run = async () => {
                    const seq = ++this.fixLookupSeq;
                    this.fixLookupLoading = true;
                    try {
                        const mt = this.fixForm.new_media_type === 'movie' ? 'movie' : 'tv';
                        const res = await fetch(`/api/manage/requests/ai/tmdb-lookup?tmdb_id=${encodeURIComponent(idVal)}&media_type=${encodeURIComponent(mt)}`, {
                            headers: { Accept: 'application/json' },
                            cache: 'no-store',
                        });
                        const body = await res.json();
                        if (seq !== this.fixLookupSeq) return;
                        if (res.ok && body.status === 'success' && body.data?.title) {
                            this.fixForm.new_title = body.data.title;
                        }
                    } catch (_) {
                        // ignore optional fix lookup failures
                    } finally {
                        if (seq === this.fixLookupSeq) this.fixLookupLoading = false;
                    }
                };
                if (immediate) run();
                else this.fixLookupTimer = setTimeout(run, 380);
            },

            async runAnalyze(sessionSeq) {
                const seq = sessionSeq ?? this.drawerSessionSeq;
                this.analyzing = true;
                this.analyzeError = '';
                try {
                    const payload = {
                        ticket_type: this.ticketType,
                        tmdb_id: this.ticketType === 'request' ? Number(this.ticketItem?.tmdb_id || 0) : 0,
                        season: this.ticketType === 'request' ? Number(this.ticketItem?.season || 0) : 0,
                        feedback_id: this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0,
                        query_hint: '',
                    };
                    const res = await fetch('/api/manage/requests/ai/analyze', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify(payload),
                    });
                    const body = await res.json();
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || 'AI 诊断失败');
                    }
                    const data = body.data;
                    this.analysis = data;
                    this.pendingApprovalsCount = Number(data.total_pending_approvals || 0);
                    window.dispatchEvent(new CustomEvent('request-ai-pending-count', {
                        detail: { count: this.pendingApprovalsCount },
                    }));

                    const resolvedTmdb = Number(data.ticket?.tmdb_id || data.tmdb_detail?.id || data.tmdb_candidates?.[0]?.tmdb_id || 0);
                    const resolvedMt = data.ticket?.media_type || data.tmdb_candidates?.[0]?.media_type || 'tv';
                    if (data.ticket?.tmdb_id) {
                        this.originalTicketTmdbId = Number(data.ticket.tmdb_id);
                    }
                    if (!this.previewPlan) {
                        this.transferForm.tmdb_id = resolvedTmdb;
                        this.transferForm.media_type = resolvedMt === 'movie' ? 'movie' : 'tv';
                        this.transferForm.title = data.tmdb_detail?.title || data.ticket?.title || this.transferForm.title;
                    }
                    if (data.tmdb_detail?.id) {
                        const seasons = Array.isArray(data.tmdb_detail.seasons) ? data.tmdb_detail.seasons : [];
                        const regTotal = this.transferForm.media_type === 'movie'
                            ? 1
                            : seasons.filter(s => Number(s.season_number || 0) > 0).reduce((acc, s) => acc + Number(s.episode_count || 0), 0);
                        const spTotal = this.transferForm.media_type === 'movie'
                            ? 0
                            : seasons.filter(s => Number(s.season_number || 0) === 0).reduce((acc, s) => acc + Number(s.episode_count || 0), 0);
                        this.tmdbLookupInfo = {
                            tmdb_id: Number(data.tmdb_detail.id),
                            media_type: this.transferForm.media_type,
                            title: data.tmdb_detail.title || this.transferForm.title,
                            original_title: data.tmdb_detail.original_title || '',
                            year: data.tmdb_detail.year || '',
                            regular_episode_total: regTotal,
                            specials_episode_total: spTotal,
                            seasons,
                        };
                    }
                    if (data.suggested_library && !this.transferForm.library_name) {
                        this.transferForm.library_name = data.suggested_library;
                    }
                    if (!this.transferForm.share_url && data.existing_links?.length) {
                        const firstLink = data.existing_links[0];
                        this.transferForm.share_url = firstLink.url || '';
                        this.transferForm.receive_code = firstLink.receive_code || '';
                    }

                    // Pre-fill fix form from AI suggested_fix
                    const sf = data.diagnosis?.suggested_fix || {};
                    const allEmby = [...(data.emby_matches?.exact || []), ...(data.emby_matches?.by_name || [])];
                    this.fixForm.new_tmdb_id = Number(sf.tmdb_id || resolvedTmdb || 0);
                    this.fixForm.new_media_type = sf.media_type === 'movie' ? 'movie' : (resolvedMt === 'movie' ? 'movie' : 'tv');
                    this.fixForm.new_season = this.fixForm.new_media_type === 'movie' ? 0 : Number(sf.season || data.ticket?.season || 0);
                    this.fixForm.new_title = data.tmdb_detail?.title || this.fixForm.new_title;
                    this.fixForm.emby_item_id = sf.emby_item_id || (allEmby[0]?.emby_item_id || '');
                    this.fixForm.reason = sf.reason || '';

                    this._buildDeleteCandidatePool(data);
                    this._initApprovalChecks(data.pending_approvals || []);
                } catch (err) {
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    this.analyzeError = err.message || 'AI 诊断请求失败';
                } finally {
                    if (seq === this.drawerSessionSeq) {
                        this.analyzing = false;
                    }
                }
            },

            _buildDeleteCandidatePool(data) {
                const pool = [];
                const seen = new Set();
                const addCand = (obj, prechecked) => {
                    const key = `${obj.kind}:${obj.emby_item_id || ''}:${obj.cloud115_path || ''}`;
                    if (seen.has(key)) return;
                    seen.add(key);
                    const id = 'cand_' + (pool.length + 1);
                    const item = { ...obj, _uid: id, checked: Boolean(prechecked) };
                    pool.push(item);
                };

                for (const c of (data.diagnosis?.delete_candidates || [])) {
                    addCand({
                        kind: c.kind === 'cloud115' ? 'cloud115' : 'emby',
                        label: c.label || c.emby_name || c.cloud115_path || '疑似问题项',
                        emby_item_id: c.emby_item_id || '',
                        emby_name: c.emby_name || '',
                        emby_type: c.emby_type || '',
                        emby_path: c.emby_path || '',
                        cloud115_fid: '',
                        cloud115_cid: '',
                        cloud115_path: c.cloud115_path || '',
                        size_bytes: 0,
                        reason: c.reason || 'AI 诊断建议人工复核删除',
                    }, true);
                    if (c.kind === 'emby' && c.cloud115_path) {
                        addCand({
                            kind: 'cloud115',
                            label: `关联 115 目录/文件: ${c.cloud115_path.split('/').pop() || c.cloud115_path}`,
                            emby_item_id: c.emby_item_id || '',
                            emby_name: c.emby_name || '',
                            emby_type: '',
                            emby_path: c.emby_path || '',
                            cloud115_fid: '',
                            cloud115_cid: '',
                            cloud115_path: c.cloud115_path,
                            size_bytes: 0,
                            reason: c.reason || '对应 115 错误/重复文件',
                        }, false);
                    }
                }

                const allEmby = [...(data.emby_matches?.exact || []), ...(data.emby_matches?.by_name || [])];
                for (const it of allEmby) {
                    addCand({
                        kind: 'emby',
                        label: `Emby ${it.type || 'Item'}: ${it.name} (ID: ${it.emby_item_id})`,
                        emby_item_id: it.emby_item_id || '',
                        emby_name: it.name || '',
                        emby_type: it.type || '',
                        emby_path: it.path || '',
                        cloud115_fid: '',
                        cloud115_cid: '',
                        cloud115_path: it.cloud115_path || '',
                        size_bytes: 0,
                        reason: '人工复核删除 Emby 条目',
                    }, false);
                    if (it.cloud115_path) {
                        addCand({
                            kind: 'cloud115',
                            label: `115 对应路径: ${it.cloud115_path.split('/').pop() || it.cloud115_path}`,
                            emby_item_id: it.emby_item_id || '',
                            emby_name: it.name || '',
                            emby_type: '',
                            emby_path: it.path || '',
                            cloud115_fid: '',
                            cloud115_cid: '',
                            cloud115_path: it.cloud115_path,
                            size_bytes: 0,
                            reason: '人工复核删除 115 对应文件/目录',
                        }, false);
                    }
                }
                this.deleteCandidatePool = pool;
                this.deleteDraft.reason = data.diagnosis?.summary || '错刮削或重复资源清理';
            },

            useExistingLink(link) {
                this.transferForm.share_url = link.url || '';
                this.transferForm.receive_code = link.receive_code || '';
                this.transferForm.hdhive_slug = '';
                this.generateOneClickPreview();
            },

            pickTmdbCandidate(cand) {
                if (!cand) return;
                this.fixForm.new_tmdb_id = Number(cand.tmdb_id || 0);
                this.fixForm.new_media_type = cand.media_type === 'movie' ? 'movie' : 'tv';
                if (this.fixForm.new_media_type === 'movie') this.fixForm.new_season = 0;
                this.fixForm.new_title = cand.title || this.fixForm.new_title;
                this.transferForm.tmdb_id = Number(cand.tmdb_id || 0);
                this.transferForm.media_type = this.fixForm.new_media_type;
                this.transferForm.title = cand.title || this.transferForm.title;
                this.scheduleTmdbLookup(true);
                this.activeTab = 'fix';
            },

            async searchHdhive() {
                this.hdhiveSearching = true;
                this.hdhiveError = '';
                this.hdhiveNotice = '';
                this.hdhiveResults = [];
                try {
                    const res = await fetch('/api/manage/requests/ai/hdhive-search', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            ticket_type: this.ticketType,
                            tmdb_id: Number(this.transferForm.tmdb_id || 0),
                            season: Number(this.transferForm.season || 0),
                            feedback_id: this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0,
                            keyword: this.transferForm.title || this.analysis?.diagnosis?.hdhive_query || '',
                            media_type: this.transferForm.media_type,
                            year: String(this.tmdbLookupInfo?.year || this.analysis?.tmdb_detail?.year || this.ticketItem?.year || ''),
                        }),
                    });
                    const body = await res.json();
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || '影巢检索失败');
                    }
                    this.hdhiveResults = body.data?.items || body.results || [];
                    if (!this.hdhiveResults.length) {
                        this.hdhiveError = '未在影巢找到该作品的 115 资源';
                    }
                } catch (err) {
                    this.hdhiveError = err.message || '影巢检索失败';
                } finally {
                    this.hdhiveSearching = false;
                }
            },

            async selectHdhiveCandidate(item) {
                if (item.provider === 'aiying') {
                    if (this.hdhiveSearching) return;
                    this.hdhiveSearching = true;
                    this.hdhiveError = '';
                    this.hdhiveNotice = '';
                    try {
                        const res = await fetch('/api/manage/requests/ai/one-click/execute', {
                            method: 'POST',
                            headers: { 'Content-Type': 'application/json' },
                            body: JSON.stringify({
                                slug: item.slug,
                                tmdb_id: Number(this.transferForm.tmdb_id || 0),
                                season: Number(this.transferForm.season || 0),
                                mark_request_pending: true,
                            })
                        });
                        const body = await res.json();
                        if (res.ok && body.status === 'success') {
                            this.hdhiveNotice = body.message || (body.dry_run ? '模拟执行，未提交 115' : '已提交 115');
                            _toast(this.hdhiveNotice, body.dry_run ? 'info' : 'success');
                        } else {
                            this.hdhiveError = body.message || body.detail || '请核对 115 提交结果';
                            _toast(this.hdhiveError, 'error');
                        }
                    } catch (_) {
                        this.hdhiveError = '提交结果待核验，请先检查 115，避免重复提交';
                        _toast(this.hdhiveError, 'error');
                    } finally {
                        this.hdhiveSearching = false;
                    }
                    return;
                }
                this.transferForm.share_url = item.resource_url || '';
                this.transferForm.hdhive_slug = item.slug || '';
                this.transferForm.receive_code = '';
                this.generateOneClickPreview();
            },

            _applyPreviewResponse(plan) {
                this.previewPlan = plan;
                if (plan.title) this.transferForm.title = plan.title;
                if (plan.tmdb_id) this.transferForm.tmdb_id = Number(plan.tmdb_id);
                if (plan.media_type) this.transferForm.media_type = plan.media_type;
                if (plan.library_name && !this.transferForm.library_name) {
                    this.transferForm.library_name = plan.library_name;
                }
                const ov = {};
                for (const m of (plan.mappings || [])) {
                    ov[m.index] = m.action;
                }
                this.previewOverrides = ov;
                // On large shares (> 50 files), default filter to 'import' if any files will be imported
                this.previewFilter = (Number(plan.total_videos || 0) > 50 && Number(plan.import_count || 0) > 0)
                    ? 'import'
                    : 'all';

                if (plan.delete_review_approval) {
                    const ap = plan.delete_review_approval;
                    this.refreshPendingCount();
                    if (this.analysis) {
                        const existing = this.analysis.pending_approvals || [];
                        if (!existing.some(x => x.approval_id === ap.approval_id)) {
                            this.analysis.pending_approvals = [ap, ...existing];
                            this._initApprovalChecks([ap]);
                        }
                    }
                }
            },

            async generateOneClickPreview() {
                const seq = this.drawerSessionSeq;
                this.userInteractedWithPlan = true;
                this.restoredFromHistory = false;
                this.previewLoading = true;
                this.previewError = '';
                this.previewPlan = null;
                this.snapshotState = null;
                this.previewOverrides = {};
                this.job = null;
                this.executing = false;
                clearTimeout(this.jobPollTimer);
                try {
                    const res = await fetch('/api/manage/requests/ai/one-click/preview', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            ticket_type: this.ticketType,
                            tmdb_id: Number(this.transferForm.tmdb_id || 0),
                            ticket_tmdb_id: Number(this.originalTicketTmdbId || 0),
                            season: Number(this.transferForm.season || 0),
                            feedback_id: this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0,
                            media_type: this.transferForm.media_type || '',
                            title: this.transferForm.title || '',
                            share_url: String(this.transferForm.share_url || '').trim(),
                            receive_code: String(this.transferForm.receive_code || '').trim(),
                            hdhive_slug: String(this.transferForm.hdhive_slug || '').trim(),
                            library_name: String(this.transferForm.library_name || '').trim(),
                            hint: String(this.transferForm.hint || '').trim(),
                            skip_existing: Boolean(this.transferForm.skip_existing),
                            auto_fix_emby_tmdb: Boolean(this.transferForm.auto_fix_emby_tmdb),
                            record_ticket_event: Boolean(this.transferForm.record_ticket_event),
                            auto_create_delete_review: true,
                        }),
                    });
                    const body = await res.json();
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || '一键生成完整入库预览失败');
                    }
                    this._applyPreviewResponse(body.data);
                } catch (err) {
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    this.previewError = err.message || '一键生成完整入库预览失败';
                } finally {
                    if (seq === this.drawerSessionSeq) {
                        this.previewLoading = false;
                    }
                }
            },

            async generatePreview() {
                if (!this.transferForm.tmdb_id) {
                    _toast('请先确认目标作品 TMDB ID', 'error');
                    return;
                }
                if (!this.transferForm.share_url && !this.transferForm.hdhive_slug) {
                    return this.generateOneClickPreview();
                }
                const seq = this.drawerSessionSeq;
                this.userInteractedWithPlan = true;
                this.restoredFromHistory = false;
                this.previewLoading = true;
                this.previewError = '';
                this.previewPlan = null;
                this.snapshotState = null;
                this.previewOverrides = {};
                this.job = null;
                this.executing = false;
                clearTimeout(this.jobPollTimer);
                try {
                    const res = await fetch('/api/manage/requests/ai/transfer/preview', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            ticket_type: this.ticketType,
                            tmdb_id: Number(this.transferForm.tmdb_id),
                            ticket_tmdb_id: Number(this.originalTicketTmdbId || 0),
                            season: Number(this.transferForm.season || 0),
                            feedback_id: this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0,
                            media_type: this.transferForm.media_type,
                            title: this.transferForm.title || '',
                            share_url: this.transferForm.share_url,
                            receive_code: this.transferForm.receive_code,
                            hdhive_slug: this.transferForm.hdhive_slug,
                            library_name: this.transferForm.library_name,
                            hint: this.transferForm.hint,
                            skip_existing: Boolean(this.transferForm.skip_existing),
                            auto_fix_emby_tmdb: Boolean(this.transferForm.auto_fix_emby_tmdb),
                            record_ticket_event: Boolean(this.transferForm.record_ticket_event),
                        }),
                    });
                    const body = await res.json();
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || '生成 Emby 入库预览失败');
                    }
                    this._applyPreviewResponse(body.data);
                } catch (err) {
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    this.previewError = err.message || '生成预览失败';
                } finally {
                    if (seq === this.drawerSessionSeq) {
                        this.previewLoading = false;
                    }
                }
            },

            togglePreviewMapping(idx) {
                const cur = this.previewOverrides[idx] || 'skip';
                this.previewOverrides[idx] = cur === 'import' ? 'skip' : 'import';
            },

            previewSelectedImportCount() {
                if (!this.previewPlan?.mappings) return 0;
                return this.previewPlan.mappings.filter(m => (this.previewOverrides[m.index] || m.action) === 'import').length;
            },

            previewSpecialCount() {
                if (!this.previewPlan?.mappings) return 0;
                return this.previewPlan.mappings.filter(m => m.is_special || (this.previewPlan.media_type === 'tv' && Number(m.season) === 0 && Number(m.episode) > 0)).length;
            },

            kpiRegularStats() {
                const cb = this.previewPlan?.completeness_before || null;
                const before = Number(cb?.before_regular_count || 0);
                const after = Number(cb?.expected_after_regular_count || 0);
                const total = Number(cb?.tmdb_regular_total || 0);
                let pct = 0;
                if (total > 0) {
                    pct = Math.max(0, Math.min(100, Math.round((after / total) * 100)));
                } else if (after > 0) {
                    pct = 100;
                }
                let tone = 'neutral';
                if (total > 0 && after >= total) {
                    tone = 'full';
                } else if (after > before) {
                    tone = 'adding';
                } else if (total > 0 && after < total) {
                    tone = 'gap';
                }
                return { before, after, total, pct, tone };
            },

            kpiSpecialStats() {
                const cb = this.previewPlan?.completeness_before || null;
                const before = Number(cb?.before_specials_count || 0);
                const after = Number(cb?.expected_after_specials_count || 0);
                const total = Number(cb?.tmdb_specials_total || 0);
                let pct = 0;
                if (total > 0) {
                    pct = Math.max(0, Math.min(100, Math.round((after / total) * 100)));
                } else if (after > 0) {
                    pct = 100;
                }
                let tone = 'neutral';
                if (total > 0 && after >= total) {
                    tone = 'full';
                } else if (after > before) {
                    tone = 'adding';
                } else if (total > 0 && after < total) {
                    tone = 'gap';
                }
                return { before, after, total, pct, tone };
            },

            filteredPreviewMappings() {
                const list = this.previewPlan?.mappings || [];
                if (this.previewFilter === 'import') {
                    return list.filter(m => (this.previewOverrides[m.index] || m.action) === 'import');
                }
                if (this.previewFilter === 'special') {
                    return list.filter(m => m.is_special || (this.previewPlan?.media_type === 'tv' && Number(m.season) === 0 && Number(m.episode) > 0));
                }
                if (this.previewFilter === 'skip') {
                    return list.filter(m => (this.previewOverrides[m.index] || m.action) !== 'import');
                }
                return list;
            },

            canExecutePreview() {
                if (!this.previewPlan || this.previewPlan.title_match === false) return false;
                if (this.snapshotLocked()) return false;
                if (this.job && this.isActiveJobStatus(this.job.status)) return false;
                return this.previewSelectedImportCount() > 0 || Boolean(this.previewPlan.planned_emby_tmdb_fix?.needed);
            },

            async executeLockedPlan() {
                if (!this.previewPlan?.plan_id) return;
                if (this.snapshotLocked()) {
                    _toast(this.snapshotStatusLabel(), 'error');
                    return;
                }
                if (this.previewPlan.title_match === false) {
                    _toast('分享内容与目标作品不匹配，禁止执行', 'error');
                    return;
                }
                const overrides = (this.previewPlan.mappings || []).map(m => ({
                    index: m.index,
                    action: this.previewOverrides[m.index] || m.action,
                }));
                const hasFixOnly = Boolean(this.previewPlan.planned_emby_tmdb_fix?.needed);
                if (!overrides.some(o => o.action === 'import') && !hasFixOnly) {
                    _toast('请至少勾选一条待入库文件', 'error');
                    return;
                }
                const seq = this.drawerSessionSeq;
                this.userInteractedWithPlan = true;
                this.restoredFromHistory = false;
                this.executing = true;
                try {
                    const res = await fetch('/api/manage/requests/ai/one-click/execute', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            plan_id: this.previewPlan.plan_id,
                            plan_hash: this.previewPlan.plan_hash,
                            overrides,
                            auto_fix_emby_tmdb: Boolean(this.transferForm.auto_fix_emby_tmdb),
                            record_ticket_event: Boolean(this.transferForm.record_ticket_event),
                        }),
                    });
                    const body = await res.json();
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    if (!res.ok || body.status !== 'success') {
                        const detail = body.detail;
                        const msg = (detail && typeof detail === 'object')
                            ? (detail.message || detail.code || '')
                            : (detail || '');
                        throw new Error(msg || body.message || '提交一键补全执行失败');
                    }
                    this.job = body.data;
                    _toast('已按冻结快照启动一键补全并自动验收（执行期零次调用 AI）', 'success');
                    if (this.isActiveJobStatus(this.job?.status)) {
                        this.executing = true;
                        this.pollJob(this.job.job_id, seq);
                    } else {
                        this.executing = false;
                    }
                } catch (err) {
                    if (seq === this.drawerSessionSeq) {
                        this.executing = false;
                        _toast(err.message || '提交执行失败', 'error');
                    }
                }
            },

            async pollJob(jobId, sessionSeq) {
                const seq = sessionSeq ?? this.drawerSessionSeq;
                clearTimeout(this.jobPollTimer);
                if (!jobId || !this.open || seq !== this.drawerSessionSeq) return;
                try {
                    const res = await fetch(`/api/manage/requests/ai/jobs/${jobId}`, {
                        headers: { Accept: 'application/json' },
                        cache: 'no-store',
                    });
                    const body = await res.json();
                    if (seq !== this.drawerSessionSeq || !this.open) return;
                    if (res.ok && body.status === 'success' && body.data) {
                        this.job = body.data;
                        if (this.isTerminalJobStatus(this.job.status)) {
                            this.executing = false;
                            window.dispatchEvent(new CustomEvent('request-auto-reload'));
                            return;
                        }
                        this.executing = this.isActiveJobStatus(this.job.status);
                    }
                } catch (_) {
                    // keep polling on transient errors
                }
                if (seq === this.drawerSessionSeq && this.open) {
                    this.jobPollTimer = setTimeout(() => this.pollJob(jobId, seq), 3000);
                }
            },

            async applyFix() {
                if (!this.fixForm.new_tmdb_id) {
                    _toast('请填写有效的目标 TMDB ID', 'error');
                    return;
                }
                this.fixSaving = true;
                this.fixResult = null;
                try {
                    const res = await fetch('/api/manage/requests/ai/fix/apply', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            ticket_type: this.ticketType,
                            tmdb_id: this.ticketType === 'request' ? Number(this.ticketItem?.tmdb_id || 0) : 0,
                            season: this.ticketType === 'request' ? Number(this.ticketItem?.season || 0) : 0,
                            feedback_id: this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0,
                            new_tmdb_id: Number(this.fixForm.new_tmdb_id),
                            new_media_type: this.fixForm.new_media_type,
                            new_season: this.fixForm.new_media_type === 'movie' ? 0 : Number(this.fixForm.new_season || 0),
                            new_title: this.fixForm.new_title,
                            update_ticket: Boolean(this.fixForm.update_ticket),
                            emby_item_id: String(this.fixForm.emby_item_id || '').trim(),
                            update_emby: Boolean(this.fixForm.update_emby),
                            refresh_emby: Boolean(this.fixForm.refresh_emby),
                            reason: this.fixForm.reason,
                        }),
                    });
                    const body = await res.json();
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || '修正失败');
                    }
                    this.fixResult = body.data;
                    _toast(body.message || '修正已应用并触发 Emby 刷新', 'success');
                    window.dispatchEvent(new CustomEvent('request-auto-reload'));
                } catch (err) {
                    _toast(err.message || '修正失败', 'error');
                } finally {
                    this.fixSaving = false;
                }
            },

            async submitDeleteApproval() {
                const chosen = this.deleteCandidatePool.filter(c => c.checked);
                if (!chosen.length) {
                    _toast('请至少勾选一项要提交审核的 Emby 条目或 115 文件', 'error');
                    return;
                }
                const reason = (this.deleteDraft.reason || '').trim() || '错刮削或重复条目清理';
                this.deleteSubmitting = true;
                try {
                    const targets = chosen.map((c, idx) => ({
                        target_id: `t${idx + 1}`,
                        kind: c.kind,
                        label: c.label,
                        emby_item_id: c.emby_item_id || '',
                        emby_name: c.emby_name || '',
                        emby_type: c.emby_type || '',
                        emby_path: c.emby_path || '',
                        cloud115_fid: c.cloud115_fid || '',
                        cloud115_cid: c.cloud115_cid || '',
                        cloud115_path: c.cloud115_path || '',
                        size_bytes: Number(c.size_bytes || 0),
                        reason: c.reason || reason,
                    }));
                    const res = await fetch('/api/manage/requests/ai/approvals', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            ticket_type: this.ticketType,
                            tmdb_id: Number(this.transferForm.tmdb_id || this.ticketItem?.tmdb_id || 0),
                            season: Number(this.transferForm.season || this.ticketItem?.season || 0),
                            feedback_id: this.ticketType === 'feedback' ? Number(this.ticketItem?.id || 0) : 0,
                            title: this.transferForm.title || this.ticketItem?.title || this.ticketItem?.item_name || '工单清理',
                            reason,
                            targets,
                        }),
                    });
                    const body = await res.json();
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || '提交删除审核单失败');
                    }
                    _toast(body.message || '已提交删除待审核变更单，等待主管理员审批', 'success');
                    await this.refreshPendingCount();
                    if (this.analysis) {
                        const ap = body.data;
                        this.analysis.pending_approvals = [ap, ...(this.analysis.pending_approvals || [])];
                        this._initApprovalChecks([ap]);
                    }
                } catch (err) {
                    _toast(err.message || '提交失败', 'error');
                } finally {
                    this.deleteSubmitting = false;
                }
            },

            _initApprovalChecks(list) {
                for (const ap of (list || [])) {
                    if (!this.approvalChecked[ap.approval_id]) {
                        const map = {};
                        for (const t of (ap.targets || [])) {
                            map[t.target_id] = true;
                        }
                        this.approvalChecked[ap.approval_id] = map;
                    }
                    if (this.approvalNotes[ap.approval_id] === undefined) {
                        this.approvalNotes[ap.approval_id] = '';
                    }
                }
            },

            async openApprovalsModal() {
                if (!this.canUseAi) return;
                this.approvalsModalOpen = true;
                await this.loadApprovals();
            },

            async loadApprovals() {
                this.approvalsLoading = true;
                try {
                    const res = await fetch(`/api/manage/requests/ai/approvals?status=${encodeURIComponent(this.approvalsFilter)}&limit=100`, {
                        headers: { Accept: 'application/json' },
                        cache: 'no-store',
                    });
                    const body = await res.json();
                    if (res.ok && body.status === 'success' && body.data) {
                        this.approvals = body.data.items || [];
                        this.pendingApprovalsCount = Number(body.data.pending_count || 0);
                        window.dispatchEvent(new CustomEvent('request-ai-pending-count', {
                            detail: { count: this.pendingApprovalsCount },
                        }));
                        this._initApprovalChecks(this.approvals);
                    }
                } catch (err) {
                    _toast('加载审核列表失败', 'error');
                } finally {
                    this.approvalsLoading = false;
                }
            },

            async approveDelete(ap) {
                if (!this.canApproveRequests) {
                    _toast('无工单审核权限', 'error');
                    return;
                }
                const checkedMap = this.approvalChecked[ap.approval_id] || {};
                const selectedIds = (ap.targets || [])
                    .filter(t => checkedMap[t.target_id])
                    .map(t => t.target_id);
                if (!selectedIds.length) {
                    _toast('请至少勾选一项要删除的目标', 'error');
                    return;
                }
                const ok = window.confirm(`确认批准并执行删除审核单 #${ap.approval_id} 中勾选的 ${selectedIds.length} 项？\n（Emby 条目将从库移除，115 文件将移入回收站）`);
                if (!ok) return;

                this.approvalBusy[ap.approval_id] = true;
                try {
                    const selectedTargets = (ap.targets || []).filter(t => selectedIds.includes(t.target_id));
                    const res = await fetch(`/api/manage/requests/ai/approvals/${ap.approval_id}/approve`, {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({
                            delete_emby: selectedTargets.some(t => t.kind === 'emby'),
                            delete_115: selectedTargets.some(t => t.kind === 'cloud115'),
                            target_ids: selectedIds,
                            note: this.approvalNotes[ap.approval_id] || '',
                            dry_run: false,
                        }),
                    });
                    const body = await res.json();
                    if (!res.ok) {
                        throw new Error(body.detail || body.message || '执行删除失败');
                    }
                    _toast(body.message || '删除审核单已执行', body.status === 'success' ? 'success' : 'error');
                    await this.refreshPendingCount();
                    if (this.approvalsModalOpen) await this.loadApprovals();
                    if (this.open && this.analysis) await this.runAnalyze();
                } catch (err) {
                    _toast(err.message || '执行失败', 'error');
                } finally {
                    this.approvalBusy[ap.approval_id] = false;
                }
            },

            async rejectDelete(ap) {
                if (!this.canApproveRequests) {
                    _toast('无工单审核权限', 'error');
                    return;
                }
                this.approvalBusy[ap.approval_id] = true;
                try {
                    const res = await fetch(`/api/manage/requests/ai/approvals/${ap.approval_id}/reject`, {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({ note: this.approvalNotes[ap.approval_id] || '' }),
                    });
                    const body = await res.json();
                    if (!res.ok || body.status !== 'success') {
                        throw new Error(body.detail || body.message || '驳回失败');
                    }
                    _toast('已驳回该删除审核单', 'success');
                    await this.refreshPendingCount();
                    if (this.approvalsModalOpen) await this.loadApprovals();
                    if (this.open && this.analysis) await this.runAnalyze();
                } catch (err) {
                    _toast(err.message || '驳回失败', 'error');
                } finally {
                    this.approvalBusy[ap.approval_id] = false;
                }
            },

            sourceKindLabel(kind) {
                return { cloud115: '115 分享', hdhive: '影巢 HDHive', re0: 're0.me' }[kind] || kind || '115';
            },

            discoveryLabel(kind) {
                return {
                    manual_input: '手动粘贴链接',
                    ticket_submission_link: '自动寻源·工单 115 投稿',
                    ticket_hdhive_link: '自动寻源·工单关联影巢',
                    hdhive_auto_search: '自动寻源·影巢最佳 115',
                }[kind] || kind || '115 寻源';
            },

            approvalStatusLabel(status) {
                return {
                    pending: '待主管理员审核',
                    executing: '执行中',
                    approved: '已批准执行',
                    partial: '部分执行成功',
                    failed: '执行失败',
                    rejected: '已驳回',
                }[status] || status;
            },
        }));
    });
})();
