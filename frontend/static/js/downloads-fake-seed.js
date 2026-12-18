(function installFakeSeedDetector(root) {
    'use strict';

    // The detector is layered on top of the vendor Alpine component. It never
    // changes task state; the endpoint is intentionally read-only.
    const originalFactory = root.downloadCenter;
    const PATCH_MARKER = '__epFakeSeedDetector';
    const API_PATH = '/api/download-center/fake-seeds';

    if (typeof originalFactory !== 'function' || originalFactory[PATCH_MARKER]) return;

    const toText = value => value == null ? '' : String(value);
    const firstDefined = (item, keys, fallback = undefined) => {
        for (const key of keys) {
            if (item && item[key] !== undefined && item[key] !== null) return item[key];
        }
        return fallback;
    };

    function asNumber(value, fallback = 0) {
        const number = Number(value);
        return Number.isFinite(number) ? number : fallback;
    }

    function normaliseRow(item, index) {
        const row = item && typeof item === 'object' ? item : {};
        const id = firstDefined(row, ['task_id', 'hash', 'id'], `fake-seed-${index}`);
        const clientId = firstDefined(row, ['client_id', 'clientId']);
        const fileCount = firstDefined(row, ['file_count', 'files_count', 'filesCount']);
        const missingFileCount = firstDefined(row, ['missing_file_count', 'missingFileCount']);
        const hasFiles = firstDefined(row, ['has_files', 'hasFiles', 'file_exists', 'fileExists']);
        const reasonCode = toText(firstDefined(row, ['reason_code', 'reasonCode'], ''));
        const fallbackReason = {
            all_files_missing: '文件全部缺失',
            partial_files_missing: '部分文件缺失',
            qb_missing_files_state: '下载器报告文件缺失',
            healthy: '真实文件完整',
            stale_inactive: '连续 7 天无下载进展',
            stale_timeout: '添加超过 30 天仍未完成',
            empty_dir: '本地空文件夹',
        }[reasonCode] || '做种状态但未发现文件';
        return {
            ...row,
            row_id: `${clientId == null ? '' : clientId}|${id}|${reasonCode || 'item'}`,
            task_id: toText(id),
            client_id: clientId,
            client_name: toText(firstDefined(row, ['client_name', 'clientName', 'downloader'], '')),
            name: toText(firstDefined(row, ['name', 'title', 'task_name'], '未命名任务')),
            status: toText(firstDefined(row, ['status', 'state'], 'seeding')).toLowerCase(),
            save_path: toText(firstDefined(row, ['content_path', 'save_path', 'savePath', 'path'], '')),
            reason_code: reasonCode,
            reason: toText(firstDefined(row, ['reason', 'message', 'detail'], fallbackReason)),
            file_count: fileCount == null ? null : asNumber(fileCount, 0),
            missing_file_count: missingFileCount == null ? null : asNumber(missingFileCount, 0),
            has_files: hasFiles == null ? reasonCode === 'healthy' : Boolean(hasFiles),
            delete_files: Boolean(firstDefined(row, ['delete_files', 'deleteFiles'], false)),
            progress: asNumber(firstDefined(row, ['progress'], 0), 0),
            size: asNumber(firstDefined(row, ['size', 'total_size', 'totalSize'], 0)),
            missing_bytes: asNumber(firstDefined(row, ['missing_bytes', 'missingBytes'], 0)),
            confidence: toText(firstDefined(row, ['confidence'], 'confirmed')),
        };
    }

    function extractData(payload) {
        // ``manager.api`` normally unwraps ``data``. Accept both shapes so the
        // bridge also works with older test doubles and direct fetch adapters.
        if (payload && payload.data && typeof payload.data === 'object' && !Array.isArray(payload.data)) {
            return payload.data;
        }
        return payload && typeof payload === 'object' ? payload : {};
    }

    function extractRows(data) {
        for (const key of ['results', 'fake_seeds', 'fakeSeeds', 'findings', 'items', 'tasks']) {
            if (Array.isArray(data[key])) return data[key];
        }
        return [];
    }

    function defaultSummary(rows, supplied, healthyRows = [], staleRows = [], emptyDirRows = []) {
        const summary = supplied && typeof supplied === 'object' ? supplied : {};
        const checked = asNumber(firstDefined(summary, ['scanned_tasks', 'checked', 'checked_count', 'checkedCount'], 0));
        const totalTasks = asNumber(firstDefined(summary, ['total_tasks', 'totalTasks'], 0));
        const allMissing = rows.filter(row =>
            ['all_files_missing', 'qb_missing_files_state'].includes(row.reason_code)
        ).length;
        const partialMissing = rows.filter(row => row.reason_code === 'partial_files_missing').length;
        const suspicious = asNumber(firstDefined(summary, ['confirmed_fake_seeds', 'suspicious', 'fake_seeds', 'fakeSeeds', 'count'], rows.length));
        const stale = asNumber(firstDefined(summary, ['stale_tasks', 'staleTasks'], staleRows.length));
        const emptyDirs = asNumber(firstDefined(summary, ['empty_dirs', 'emptyDirs'], emptyDirRows.length));
        const emptyDirsWritable = firstDefined(summary, ['empty_dirs_writable', 'emptyDirsWritable'], true);
        const unverified = asNumber(firstDefined(summary, ['unverified_tasks', 'unverified'], 0));
        const candidates = asNumber(firstDefined(summary, ['candidate_tasks', 'candidateTasks'], checked));
        const suppliedAllMissing = firstDefined(summary, ['all_missing', 'all_missing_tasks', 'allMissing']);
        const suppliedPartialMissing = firstDefined(summary, ['partial_missing', 'partial_missing_tasks', 'partialMissing']);
        const suppliedHealthy = firstDefined(summary, ['healthy', 'healthy_tasks', 'complete_tasks', 'completeTasks']);
        return {
            ...summary,
            total_tasks: totalTasks,
            checked: checked || asNumber(firstDefined(summary, ['total_checked', 'totalChecked'], rows.length)),
            suspicious,
            stale_tasks: stale,
            empty_dirs: emptyDirs,
            empty_dirs_writable: Boolean(emptyDirsWritable),
            actionable_tasks: suspicious + stale + emptyDirs,
            unverified,
            candidates,
            all_missing: suppliedAllMissing == null ? allMissing : asNumber(suppliedAllMissing),
            partial_missing: suppliedPartialMissing == null ? partialMissing : asNumber(suppliedPartialMissing),
            healthy: suppliedHealthy == null
                ? (healthyRows.length || Math.max(0, candidates - suspicious - unverified))
                : asNumber(suppliedHealthy),
        };
    }

    function formatSize(value) {
        const number = asNumber(value, 0);
        if (!number) return '0 B';
        const units = ['B', 'KB', 'MB', 'GB', 'TB'];
        const index = Math.min(Math.floor(Math.log(number) / Math.log(1024)), units.length - 1);
        return `${(number / (1024 ** index)).toFixed(index > 1 ? 2 : 0)} ${units[index]}`;
    }

    function patchedFactory(...args) {
        const manager = originalFactory.apply(this, args);
        if (!manager || manager[PATCH_MARKER]) return manager;

        manager.fakeSeed = {
            open: false,
            loading: false,
            loaded: false,
            error: '',
            errors: [],
            results: [],
            healthyItems: [],
            staleItems: [],
            emptyDirs: [],
            filter: 'actionable',
            summary: {
                total_tasks: 0,
                checked: 0,
                suspicious: 0,
                stale_tasks: 0,
                empty_dirs: 0,
                empty_dirs_writable: true,
                actionable_tasks: 0,
                unverified: 0,
                candidates: 0,
                all_missing: 0,
                partial_missing: 0,
                healthy: 0,
            },
            checkedAt: '',
        };

        manager.cleanupHistory = {expectedRunId:null, submitError:"", historyError:"", confirmOpen:false, progress:{phase:'idle',checked:0,total:0,matched:0,deleted:0}, running: false, message: '', tab: 'check', loading: false, error: '', items: [], total: 0, offset: 0};
        manager.cleanupResultTone = function(item) {
            if (['已提交种子及文件删除', '已移除种子任务，保留下载文件', '已删除本地空文件夹'].includes(item.result)) return 'submitted';
            if (/失败|不确定|只读/.test(item.result || '')) return 'failed';
            return 'pending';
        };
        manager.cleanupResultLabel = function(item) {
            if (item.result === '已移除种子任务，保留下载文件') return '仅删除种子';
            if (item.result === '已提交种子及文件删除') return '已删种子及文件';
            if (item.result === '已删除本地空文件夹') return '已删空目录';
            return {submitted:'已提交删除', failed:'需检查', pending:'待确认'}[this.cleanupResultTone(item)];
        };
        manager.runCleanupNow = function() {
            if (this.cleanupHistory.running || this.cleanupHistory.loading) return;
            this.cleanupHistory.confirmOpen = true;
            this.$nextTick(() => this.$refs.cleanupCancel?.focus());
        };
        manager.cancelCleanup = function() {
            this.cleanupHistory.confirmOpen = false;
            this.$nextTick(() => this.$refs.cleanupRun?.focus());
        };
        manager.cleanupPhaseLabel = function() {
            return {connecting:'连接中',checking:'检查中',deleting:'清理中',done:'已完成',partial:'部分失败',error:'执行失败',skipped:'已跳过',interrupted:'已中断',not_found:'未提交',idle:'尚未执行',submitting:'提交中'}[this.cleanupHistory.progress.phase] || '状态待确认';
        };
        manager.pollCleanup = async function() {
            clearTimeout(this._cleanupTimer);
            const state = this.cleanupHistory;
            const expected = state.expectedRunId || '';
            try {
                const data = extractData(await this.api('/api/download-center/cleanup-status'+(expected?'?run_id='+encodeURIComponent(expected):'')));
                if ((state.expectedRunId || '') !== expected) return;
                if (expected && data.run_id !== expected) throw new Error('执行记录不匹配');
                state.progress = data;
                state.running = !!data.running;
                state.error = state.submitError || data.error || '';
                state.message = data.phase==='done' ? '本轮检查完成' : '';
                if (data.running && this.fakeSeed.open) this._cleanupTimer=setTimeout(()=>this.pollCleanup(),1000);
                else if (['done','partial','error','skipped','interrupted'].includes(data.phase)) {
                    await this.loadCleanupHistory(0, false);
                    if (data.run_id && this._cleanupRefreshedRun !== data.run_id) {
                        this._cleanupRefreshedRun = data.run_id;
                        await this.checkFakeSeeds(true);
                    }
                }
            } catch (error) {
                state.error = state.submitError || '进度读取失败，后台可能仍在执行。请刷新状态，勿重复提交。';
            }
        };
        manager.cleanupRunId = function() {
            if (typeof crypto.randomUUID === 'function') return crypto.randomUUID();
            const bytes=crypto.getRandomValues(new Uint8Array(16));
            bytes[6]=(bytes[6]&15)|64;
            bytes[8]=(bytes[8]&63)|128;
            const hex=Array.from(bytes,b=>b.toString(16).padStart(2,'0')).join('');
            return [hex.slice(0,8),hex.slice(8,12),hex.slice(12,16),hex.slice(16,20),hex.slice(20)].join('-');
        };
        manager.executeCleanup = async function() {
            const state = this.cleanupHistory;
            if (state.running) return;
            state.confirmOpen = false;
            state.running = true;
            state.message = '';
            state.error = '';
            state.submitError = '';
            try { state.expectedRunId=this.cleanupRunId(); }
            catch (_) { state.running=false; state.error='无法创建执行编号，请使用支持 Web Crypto 的浏览器'; return; }
            state.progress = {run_id:state.expectedRunId,phase:'submitting',checked:0,total:0,matched:0,deleted:0,failed:0,uncertain:0};
            try {
                const response=extractData(await this.api('/api/download-center/cleanup-run',{method:'POST',headers:{'Content-Type':'application/json'},body:JSON.stringify({run_id:state.expectedRunId})}));
                if (response.run_id !== state.expectedRunId) throw new Error('执行记录不匹配');
                await this.pollCleanup();
            } catch (error) {
                state.submitError=error?.message || '提交失败，请检查本次执行状态';
                state.error=state.submitError;
                state.running=false;
                await this.pollCleanup();
            }
        };
        manager.loadCleanupHistory = async function(offset=0, switchTab=true) {
            const state=this.cleanupHistory;
            if (switchTab) state.tab='history';
            if (state.loading) return;
            state.loading=true;
            state.historyError='';
            try {
                const data=extractData(await this.api('/api/download-center/cleanup-history?limit=50&offset='+offset));
                state.items=data.items||[];
                state.total=data.total||0;
                state.offset=offset;
            } catch(error) { state.historyError=error?.message||'清理历史读取失败'; }
            finally { state.loading=false; }
        };
        manager.fakeSeedRows = function fakeSeedRows() {
            return Array.isArray(this.fakeSeed?.results) ? this.fakeSeed.results : [];
        };
        manager.fakeSeedFilteredRows = function fakeSeedFilteredRows() {
            const missing = this.fakeSeedRows();
            const stale = Array.isArray(this.fakeSeed?.staleItems) ? this.fakeSeed.staleItems : [];
            const emptyDirs = Array.isArray(this.fakeSeed?.emptyDirs) ? this.fakeSeed.emptyDirs : [];
            const healthy = Array.isArray(this.fakeSeed?.healthyItems) ? this.fakeSeed.healthyItems : [];
            const mode = this.fakeSeed?.filter || 'actionable';
            if (mode === 'missing') return missing;
            if (mode === 'stale') return stale;
            if (mode === 'empty') return emptyDirs;
            if (mode === 'healthy') return healthy;
            return [...missing, ...stale, ...emptyDirs];
        };
        manager.setFakeSeedFilter = function setFakeSeedFilter(mode) {
            this.fakeSeed.filter = this.fakeSeed.filter === mode ? 'actionable' : mode;
        };
        manager.fakeSeedRowTone = function fakeSeedRowTone(row) {
            if (!row) return 'missing';
            if (row.reason_code === 'healthy') return 'healthy';
            if (row.reason_code === 'empty_dir') return 'empty';
            if (row.reason_code === 'stale_inactive' || row.reason_code === 'stale_timeout') return 'stale';
            return 'missing';
        };
        manager.fakeSeedActionBadge = function fakeSeedActionBadge(row) {
            const tone = this.fakeSeedRowTone(row);
            if (tone === 'healthy') return '文件完整 · 保留';
            if (tone === 'empty') return row.writable === false ? '空目录 · 只读挂载' : '空目录 · 删除目录';
            if (tone === 'stale') return '删种子及文件';
            return '已整理 · 仅删种子';
        };
        manager.fakeSeedEmptyMessage = function fakeSeedEmptyMessage() {
            const mode = this.fakeSeed?.filter || 'actionable';
            if (mode === 'missing') return '所有「已整理」任务的文件均完整存在';
            if (mode === 'stale') return '当前没有连续 7 天无进展或超 30 天未完成的任务';
            if (mode === 'empty') return '本地下载目录干净，未发现残留空文件夹';
            if (mode === 'healthy') return '暂无可展示的文件完整任务';
            return '全部状态健康：未发现缺文件、超时停滞或残留空文件夹';
        };
        manager.fakeSeedSize = formatSize;
        manager.fakeSeedStatus = function fakeSeedStatus(status) {
            const labels = {
                seeding: '做种中',
                completed: '已完成',
                checking: '校验中',
                paused: '已暂停',
                stalled: '已停滞',
                error: '异常',
            };
            return labels[String(status || '').toLowerCase()] || '做种状态';
        };
        manager.openFakeSeed = function openFakeSeed() {
            this.fakeSeed.open = true;
            this.fakeSeed.error = '';
            document.body.classList.add('download-fake-seed-open', 'download-overlay-open');
            this.checkFakeSeeds();
            this.pollCleanup();
            if (!this.cleanupHistory.items.length && !this.cleanupHistory.loading) {
                this.loadCleanupHistory(0, false);
            }
        };
        manager.closeFakeSeed = function closeFakeSeed() {
            this.fakeSeed.open = false;
            document.body.classList.remove('download-fake-seed-open');
            if (!this.traffic?.open && !this.clientModal?.open && !this.addModal?.open
                && !this.detail?.open && !this.confirm?.open && !this.moreActionsOpen) {
                document.body.classList.remove('download-overlay-open');
            }
        };
        manager.checkFakeSeeds = async function checkFakeSeeds(force = false) {
            if (this.fakeSeed.loading) return;
            const requestId = (this._fakeSeedRequestId || 0) + 1;
            this._fakeSeedRequestId = requestId;
            this.fakeSeed.loading = true;
            this.fakeSeed.error = '';
            try {
                const suffix = force ? '?force=true' : '';
                const payload = await this.api(`${API_PATH}${suffix}`);
                if (requestId !== this._fakeSeedRequestId) return;
                const data = extractData(payload);
                const rows = extractRows(data).map(normaliseRow);
                const healthyRows = (Array.isArray(data.healthy_items) ? data.healthy_items : []).map(normaliseRow);
                const staleRows = (Array.isArray(data.stale_items) ? data.stale_items : []).map(normaliseRow);
                const emptyDirRows = (Array.isArray(data.empty_dirs) ? data.empty_dirs : []).map(normaliseRow);
                this.fakeSeed.results = rows;
                this.fakeSeed.healthyItems = healthyRows;
                this.fakeSeed.staleItems = staleRows;
                this.fakeSeed.emptyDirs = emptyDirRows;
                this.fakeSeed.errors = Array.isArray(data.errors) ? data.errors : [];
                this.fakeSeed.summary = defaultSummary(rows, data.summary, healthyRows, staleRows, emptyDirRows);
                this.fakeSeed.checkedAt = toText(firstDefined(data, ['checked_at', 'checkedAt', 'generated_at', 'generatedAt'], new Date().toISOString()));
                this.fakeSeed.loaded = true;
            } catch (error) {
                if (requestId !== this._fakeSeedRequestId) return;
                this.fakeSeed.error = error?.message || '已整理文件核验暂时不可用';
                // Keep a successful result visible when a later poll fails.
                if (!this.fakeSeed.loaded) {
                    this.fakeSeed.results = [];
                    this.fakeSeed.healthyItems = [];
                    this.fakeSeed.staleItems = [];
                    this.fakeSeed.emptyDirs = [];
                }
            } finally {
                if (requestId === this._fakeSeedRequestId) this.fakeSeed.loading = false;
            }
        };
        manager[PATCH_MARKER] = true;
        return manager;
    }

    patchedFactory[PATCH_MARKER] = true;
    patchedFactory.__epOriginalFactory = originalFactory;
    patchedFactory.API_PATH = API_PATH;
    patchedFactory.normaliseRow = normaliseRow;
    patchedFactory.extractData = extractData;
    root.downloadCenter = patchedFactory;
})(typeof window === 'undefined' ? globalThis : window);
