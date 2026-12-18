/* Gaps admin quick import: user-center 115 input, durable status, verified marks + AI assistant. */
window.gapsQuickImport = function () {
    return {
        quickImport: {open: false, mode: 'standard', busy: false, submitting: false, shareUrl: '', seasons: [], selectedSeasons: [], seasonsLoading: false, seasonsLoaded: false, seasonsError: '', tmdbLoadedFor: 0, scope: 'season', season: 1, episode: '', snapshot: null, jobId: 0, status: '', message: '', error: '', handled: false},
        aiImport: {busy: false, previewing: false, submitting: false, hint: '', skipExisting: true, plan: null, jobId: 0, status: '', message: '', error: '', stages: [], handled: false},
        _quickPollTimer: null,
        _aiPollTimer: null,

        async openQuickImport() {
            if (this.quickImport.busy || this.aiImport.busy) {
                this.showSourceModal = false;
                this.quickImport.open = true;
                return;
            }
            const p = this.pendingSearch || {};
            const series = p.series || {};
            const movie = p.mediaType === 'movie';
            const target = movie ? (p.movieTarget || {}) : {};
            const snapshot = {
                mediaType: movie ? 'movie' : 'tv',
                tmdbId: Number(target.tmdbId || series.tmdb_id || 0),
                seriesId: String(target.id || series.series_id || ''),
                seriesName: String(target.title || series.series_name || series.name || ''),
                libraryName: String(series.library_name || target.library_name || ''),
                season: movie ? 0 : Number(p.season),
                episodes: Array.isArray(p.episodes) ? p.episodes.map(Number) : [],
                batchId: this.movieBatch?.active ? this.movieBatch.franchiseId : '',
                batchIndex: this.movieBatch?.index,
            };
            if (!Number.isInteger(snapshot.tmdbId) || snapshot.tmdbId < 1 || !snapshot.seriesName) {
                this.showToast('error', '无法快速入库', '当前条目缺少有效的 TMDB 编号，请先核对条目信息');
                return;
            }
            clearTimeout(this._quickPollTimer);
            clearTimeout(this._aiPollTimer);
            this.quickImport = {open: true, mode: 'standard', busy: false, submitting: false, shareUrl: '', seasons: [], selectedSeasons: [], seasonsLoading: false, seasonsLoaded: false, seasonsError: '', tmdbLoadedFor: 0, scope: !movie && p.type === 'single' && snapshot.episodes.length === 1 ? 'episode' : (movie ? 'movie' : 'season'), season: snapshot.season, episode: snapshot.episodes[0] || '', snapshot, jobId: 0, status: '', message: '', error: '', handled: false};
            this.aiImport = {busy: false, previewing: false, submitting: false, hint: '', skipExisting: true, plan: null, jobId: 0, status: '', message: '', error: '', stages: [], handled: false};
            this.showSourceModal = false;
            this.$nextTick?.(() => document.getElementById('gaps-quick-import-share')?.focus());
            if (!movie) await this.loadQuickImportSeasons(this.quickImport);
        },

        setQuickImportMode(mode) {
            if (this.quickImport.busy || this.aiImport.busy) return;
            if (!['standard', 'ai'].includes(mode)) return;
            this.quickImport.mode = mode;
            this.$nextTick?.(() => {
                const id = mode === 'ai' ? 'gaps-ai-import-share' : 'gaps-quick-import-share';
                document.getElementById(id)?.focus();
            });
        },

        async loadQuickImportSeasons(q = this.quickImport) {
            if (!q.snapshot || q.snapshot.mediaType !== 'tv' || q.seasonsLoading || q.busy) return;
            q.seasonsLoading = true; q.seasonsLoaded = false; q.seasonsError = '';
            q.seasons = []; q.selectedSeasons = []; q.tmdbLoadedFor = 0;
            const tmdbId = q.snapshot.tmdbId;
            try {
                const data = await this.quickImportApi('/api/gaps/quick-import/tmdb/' + encodeURIComponent(tmdbId) + '/seasons');
                if (Number(data?.tmdb_id) !== tmdbId || !Array.isArray(data.seasons) || !data.seasons.length) throw new Error('未取得当前剧集的 TMDB 季列表，请核对条目');
                const seen = new Set();
                for (const row of data.seasons) {
                    if (!Number.isInteger(row.season_number) || row.season_number < 1 || row.season_number > 99 || seen.has(row.season_number)) throw new Error('TMDB 季列表格式异常，请刷新后重试');
                    seen.add(row.season_number);
                }
                q.seasons = data.seasons.map(row => ({...row, selectable: row.selectable === true && Number.isInteger(row.episode_count) && row.episode_count > 0}));
                q.tmdbLoadedFor = tmdbId; q.seasonsLoaded = true;
            } catch (error) {
                q.seasonsError = error.message || 'TMDB 季列表读取失败，暂不能提交';
            } finally {
                q.seasonsLoading = false;
            }
        },

        setQuickImportScope(scope) {
            const q = this.quickImport;
            if (q.busy || q.status === 'uncertain' || !['season', 'episode'].includes(scope) || q.scope === scope) return;
            q.scope = scope; q.selectedSeasons = []; q.episode = ''; q.error = '';
        },

        toggleQuickImportSeason(number) {
            const q = this.quickImport;
            if (q.busy || q.status === 'uncertain' || !q.seasonsLoaded || q.seasonsLoading) return;
            const row = q.seasons.find(s => s.season_number === number);
            if (!row?.selectable) return;
            if (q.scope === 'episode') {
                if (number !== q.snapshot?.season) q.episode = '';
                q.selectedSeasons = q.selectedSeasons.includes(number) ? [] : [number];
            } else {
                q.selectedSeasons = q.selectedSeasons.includes(number) ? q.selectedSeasons.filter(n => n !== number) : [...q.selectedSeasons, number].sort((a,b) => a-b);
            }
            q.error = '';
        },

        quickImportSeasonSummary() {
            const selected = this.quickImport.selectedSeasons || [];
            return selected.length ? selected.map(n => 'S' + String(n).padStart(2, '0')).join('、') : '尚未选择，请对照分享手动勾选';
        },

        quickImportEpisodeMax(q = this.quickImport) {
            return q.seasons.find(s => s.season_number === q.selectedSeasons?.[0])?.episode_count || 0;
        },

        quickImportSelectionValid(q = this.quickImport) {
            if (q.snapshot?.mediaType === 'movie') return true;
            if (!q.seasonsLoaded || q.seasonsLoading || q.seasonsError || q.tmdbLoadedFor !== q.snapshot?.tmdbId || !q.selectedSeasons?.length) return false;
            if (q.selectedSeasons.some(n => !q.seasons.some(row => row.season_number === n && row.selectable))) return false;
            if (q.scope === 'episode') return q.selectedSeasons.length === 1 && Number.isInteger(Number(q.episode)) && Number(q.episode) >= 1 && Number(q.episode) <= this.quickImportEpisodeMax(q);
            return q.scope === 'season';
        },

        quickImportCanSubmit() {
            const q = this.quickImport;
            return Boolean(q.snapshot && !q.busy && !q.submitting && q.status !== 'uncertain' && q.shareUrl.trim() && this.quickImportSelectionValid(q));
        },

        async closeQuickImport() {
            const q = this.quickImport;
            const a = this.aiImport;
            if (q.submitting || a.submitting) return;
            q.open = false;
            if (this.movieBatch?.active && this.movieBatch.source === 'quick') {
                await this.cancelMovieBatch(false);
            }
            if (q.busy || a.busy) {
                this.showToast('info', '后台继续处理', '任务会继续执行；完成后自动更新 Emby 入库与缺集标记');
            }
        },

        async quickImportApi(path, options = {}, timeoutMs = 45000) {
            const controller = new AbortController();
            const timer = setTimeout(() => controller.abort(), timeoutMs);
            try {
                const response = await fetch(path, {...options, credentials: 'same-origin', cache: 'no-store', signal: controller.signal});
                if (response.status === 401 || response.status === 403 || response.redirected) throw new Error('登录已过期或没有管理权限，请刷新页面重新登录');
                if (!(response.headers.get('content-type') || '').includes('application/json')) throw new Error('服务器未返回有效数据，请稍后重试查询');
                const body = await response.json();
                if (!response.ok || body.status !== 'success') {
                    const detail = body.detail;
                    throw new Error(body.message || (typeof detail === 'string' ? detail : '参数校验失败，请核对分享、影片和季集信息'));
                }
                return body.data;
            } catch (error) {
                if (error.name === 'AbortError') throw new Error('请求超时；请稍后重试或检查任务状态');
                throw error;
            } finally {
                clearTimeout(timer);
            }
        },

        async submitQuickImport() {
            const q = this.quickImport;
            if (q.busy || q.submitting || q.status === 'uncertain' || !q.snapshot) return;
            const p = q.snapshot;
            const movie = p.mediaType === 'movie';
            const seasons = movie ? [] : [...q.selectedSeasons].sort((a,b) => a-b);
            const season = movie ? 0 : seasons[0];
            const episode = Number(q.episode);
            if (!q.shareUrl.trim()) { q.error = '请填写 115 分享链接'; return; }
            if (!this.quickImportSelectionValid(q)) {
                q.error = q.seasonsError || (q.seasonsLoading ? 'TMDB 季列表仍在读取，请稍候' : '请从 TMDB 列表选择与分享一致的季；单集还需填写该季有效集数'); return;
            }
            q.submitting = true; q.busy = true; q.error = ''; q.message = '正在提交转存任务…';
            try {
                const data = await this.quickImportApi('/api/gaps/quick-import', {
                    method: 'POST', headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({share_url: q.shareUrl.trim(), media_type: p.mediaType, tmdb_id: p.tmdbId, series_id: p.seriesId, title: p.seriesName,
                        season, seasons, quick_scope: movie ? 'movie' : q.scope, episodes: !movie && q.scope === 'episode' ? [episode] : []}),
                });
                q.jobId = data.job_id;
                await this.applyQuickImportResult(q, data);
            } catch (error) {
                q.error = error.message || '提交失败，请核对后重试'; q.busy = false;
            } finally {
                q.submitting = false;
            }
        },

        async applyQuickImportResult(q, data) {
            if (!data || Number(data.job_id) !== Number(q.jobId)) return;
            q.status = data.status; q.message = data.message || ''; q.error = '';
            if (data.status === 'waiting_library') {
                q.busy = false;
                if (q.handled) return;
                const coverage = data._gap_import_coverage;
                if (!coverage || coverage.version !== 1 || !Array.isArray(coverage.seasons) || coverage.seasons.length === 0) {
                    q.error = '任务已完成，但未取得覆盖范围；请刷新核对待入库标记';
                    await this.loadTransferMarks(); return;
                }
                if (Number(coverage.tmdb_id) !== q.snapshot.tmdbId || (q.snapshot.mediaType === 'tv' && JSON.stringify(coverage.seasons.map(s => Number(s.season_number)).sort((a,b) => a-b)) !== JSON.stringify([...q.selectedSeasons].sort((a,b) => a-b)))) {
                    q.error = '返回的季范围与手动选择不一致，请核验任务；不会自动扩大待入库标记'; return;
                }
                q.handled = true;
                this.rememberTransferMark(q.snapshot, {status: 'transferred', resource_key: 'gaps-quick:' + q.jobId, _gap_import_coverage: coverage});
                await this.loadTransferMarks();
                q.open = false;
                this.showToast('success', '转存成功，等待入库', q.snapshot.seriesName + (q.snapshot.mediaType === 'tv' ? ' · ' + coverage.seasons.map(s => 'S' + String(s.season_number).padStart(2, '0')).join('、') : ''), 6000);
                if (q.snapshot.batchId && this.movieBatch?.active && this.movieBatch.source === 'quick' && this.movieBatch.franchiseId === q.snapshot.batchId && this.movieBatch.index === q.snapshot.batchIndex) {
                    await this.completeMovieBatchItem();
                }
            } else if (data.status === 'failed' || data.status === 'uncertain') {
                q.busy = false; q.error = q.message || '转存尚未确认，请核对任务状态';
                if (!q.open) this.showToast('warning', '快速入库未完成', q.error, 7000);
            } else if (data.status === 'queued' || data.status === 'processing') {
                q.busy = true;
                clearTimeout(this._quickPollTimer);
                this._quickPollTimer = setTimeout(() => this.pollQuickImport(q), 2000);
            } else {
                q.busy = false; q.error = '任务状态未知，请刷新核对；不会自动重复转存';
            }
        },

        async pollQuickImport(q = this.quickImport) {
            if (!q.jobId || q.handled) return;
            try {
                const data = await this.quickImportApi('/api/gaps/quick-import/' + encodeURIComponent(q.jobId));
                await this.applyQuickImportResult(q, data);
            } catch (error) {
                q.error = '状态查询暂时失败：' + (error.message || '网络异常') + '。后台任务不受影响。';
                clearTimeout(this._quickPollTimer);
                this._quickPollTimer = setTimeout(() => this.pollQuickImport(q), 5000);
            }
        },

        /* ==================== AI ASSISTANT METHODS ==================== */

        toggleAiMappingAction(idx) {
            const plan = this.aiImport.plan;
            if (!plan || !Array.isArray(plan.mappings) || plan.title_match === false) return;
            const row = plan.mappings.find(m => m.index === idx);
            if (!row) return;
            if (row.action === 'import') {
                row.action = 'skip';
                row.reason = '手动跳过';
            } else if (this.quickImport.snapshot?.mediaType === 'movie' || (row.season >= 0 && row.episode >= 1)) {
                row.action = 'import';
                row.reason = '手动启用';
            }
            plan.import_count = plan.mappings.filter(m => m.action === 'import').length;
            plan.skip_count = plan.mappings.length - plan.import_count;
        },

        async previewAiImport() {
            const q = this.quickImport;
            const a = this.aiImport;
            if (!q.snapshot || !q.shareUrl.trim() || a.previewing || a.busy) return;
            a.previewing = true; a.error = ''; a.message = 'AI 正在读取 115 分享并对照 TMDB 匹配季集…'; a.plan = null;
            try {
                const p = q.snapshot;
                const data = await this.quickImportApi('/api/gaps/quick-import/ai/preview', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify({
                        share_url: q.shareUrl.trim(),
                        media_type: p.mediaType,
                        tmdb_id: p.tmdbId,
                        series_id: p.seriesId,
                        title: p.seriesName,
                        library_name: p.libraryName || '',
                        hint: a.hint.trim(),
                        skip_existing: Boolean(a.skipExisting),
                    }),
                }, 120000);
                a.plan = data;
                a.message = '';
            } catch (error) {
                a.error = error.message || 'AI 解析预览失败';
                a.message = '';
            } finally {
                a.previewing = false;
            }
        },

        async executeAiImport() {
            const q = this.quickImport;
            const a = this.aiImport;
            if (!q.snapshot || !q.shareUrl.trim() || a.busy || a.submitting) return;
            const p = q.snapshot;
            a.submitting = true; a.busy = true; a.error = ''; a.handled = false; a.status = 'queued';
            a.message = '正在启动 AI 整理入库流水线…';
            try {
                const body = {
                    share_url: q.shareUrl.trim(),
                    media_type: p.mediaType,
                    tmdb_id: p.tmdbId,
                    series_id: p.seriesId,
                    title: p.seriesName,
                    library_name: p.libraryName || '',
                    hint: a.hint.trim(),
                    skip_existing: Boolean(a.skipExisting),
                };
                if (a.plan && Array.isArray(a.plan.mappings) && a.plan.mappings.length) {
                    body.mappings = a.plan.mappings.map(m => ({
                        index: m.index,
                        path: m.path,
                        action: m.action,
                        season: Number(m.season || 0),
                        episode: Number(m.episode || 0),
                        target_name: m.target_name || '',
                        reason: m.reason || '',
                    }));
                }
                const data = await this.quickImportApi('/api/gaps/quick-import/ai/execute', {
                    method: 'POST',
                    headers: {'Content-Type': 'application/json'},
                    body: JSON.stringify(body),
                }, 60000);
                a.jobId = data.job_id;
                await this.applyAiImportResult(data);
            } catch (error) {
                a.error = error.message || '启动 AI 整理任务失败';
                a.busy = false;
                a.status = 'failed';
            } finally {
                a.submitting = false;
            }
        },

        async applyAiImportResult(data) {
            const a = this.aiImport;
            if (!data || Number(data.job_id) !== Number(a.jobId)) return;
            a.status = data.status;
            a.message = data.message || '';
            if (Array.isArray(data.stages)) a.stages = data.stages;

            if (data.status === 'completed') {
                a.busy = false;
                a.error = '';
                if (a.handled) return;
                a.handled = true;
                this.showToast('success', 'AI 整理入库完成', a.message || (this.quickImport.snapshot?.seriesName || ''), 7000);
                try {
                    if (typeof this.loadTransferMarks === 'function') await this.loadTransferMarks();
                    if (typeof this.loadResults === 'function') await this.loadResults();
                    else if (typeof this.loadGaps === 'function') await this.loadGaps();
                } catch (_) {}
            } else if (data.status === 'failed') {
                a.busy = false;
                a.error = data.message || 'AI 整理入库失败';
                if (!this.quickImport.open) this.showToast('warning', 'AI 整理入库失败', a.error, 7000);
            } else {
                a.busy = true;
                clearTimeout(this._aiPollTimer);
                this._aiPollTimer = setTimeout(() => this.pollAiImport(), 2000);
            }
        },

        async pollAiImport() {
            const a = this.aiImport;
            if (!a.jobId || a.handled) return;
            try {
                const data = await this.quickImportApi('/api/gaps/quick-import/ai/jobs/' + encodeURIComponent(a.jobId), {}, 30000);
                await this.applyAiImportResult(data);
            } catch (error) {
                a.error = '状态轮询暂时失败：' + (error.message || '网络异常') + '，后台任务继续运行。';
                clearTimeout(this._aiPollTimer);
                this._aiPollTimer = setTimeout(() => this.pollAiImport(), 4000);
            }
        },
    };
};
