/* ep-request-admin-hdhive-timeout-v590 */
// ep-request-page-size-9-v260
// ========== 工单大厅通知设置相关函数 ==========
function formatDownloadSpeed(bytes) {
    let value = Number(bytes) || 0;
    if (!value) return '';
    const units = ['B/s', 'KB/s', 'MB/s', 'GB/s'];
    let index = 0;
    while (value >= 1024 && index < units.length - 1) { value /= 1024; index++; }
    return value.toFixed(index > 1 ? 1 : 0) + ' ' + units[index];
}

async function openRequestNotifyModal() {
    const modal = document.getElementById('request-notify-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');

    // 加载通知规则配置
    try {
        const res = await fetch('/api/notify/rules');
        const data = await res.json();
        if (data.status === 'success') {
            const rules = data.data || {};

            // 设置新求片通知 (enabled 可能是整数 1 或布尔 true)
            const requestNew = rules.request_new || {};
            document.getElementById('notify-request-new-enabled').checked = requestNew.enabled == 1 || requestNew.enabled === true;
            document.querySelectorAll('.notify-channel[data-type="request_new"]').forEach(cb => {
                const channel = cb.dataset.channel;
                cb.checked = (requestNew.channels || []).includes(channel);
            });

            // 设置新追新通知
            const requestUpdate = rules.request_update || {};
            document.getElementById('notify-request-update-enabled').checked = requestUpdate.enabled == 1 || requestUpdate.enabled === true;
            document.querySelectorAll('.notify-channel[data-type="request_update"]').forEach(cb => {
                const channel = cb.dataset.channel;
                cb.checked = (requestUpdate.channels || []).includes(channel);
            });

            // 设置状态变更通知
            const requestStatus = rules.request_status || {};
            document.getElementById('notify-request-status-enabled').checked = requestStatus.enabled == 1 || requestStatus.enabled === true;
            document.querySelectorAll('.notify-channel[data-type="request_status"]').forEach(cb => {
                const channel = cb.dataset.channel;
                cb.checked = (requestStatus.channels || []).includes(channel);
            });

            // 设置用户报错通知
            const feedbackNew = rules.feedback_new || {};
            document.getElementById('notify-feedback-new-enabled').checked = feedbackNew.enabled == 1 || feedbackNew.enabled === true;
            document.querySelectorAll('.notify-channel[data-type="feedback_new"]').forEach(cb => {
                const channel = cb.dataset.channel;
                cb.checked = (feedbackNew.channels || []).includes(channel);
            });
        }
    } catch (e) {
        console.error('加载通知配置失败:', e);
    }
}

function closeRequestNotifyModal() {
    const modal = document.getElementById('request-notify-modal');
    modal.classList.remove('flex');
    modal.classList.add('hidden');
}

async function saveRequestNotifyModal(trigger) {
    const btn = trigger?.closest?.('button')
        || (typeof event !== 'undefined' && event?.target?.closest?.('button'))
        || null;
    if (btn) {
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin text-xs"></i><span>保存中...</span>';
    }

    try {
        // 收集通知规则
        const rules = {};

        // 新求片通知
        rules.request_new = {
            enabled: document.getElementById('notify-request-new-enabled').checked,
            channels: Array.from(document.querySelectorAll('.notify-channel[data-type="request_new"]:checked')).map(cb => cb.dataset.channel)
        };

        // 新追新通知
        rules.request_update = {
            enabled: document.getElementById('notify-request-update-enabled').checked,
            channels: Array.from(document.querySelectorAll('.notify-channel[data-type="request_update"]:checked')).map(cb => cb.dataset.channel)
        };

        // 状态变更通知
        rules.request_status = {
            enabled: document.getElementById('notify-request-status-enabled').checked,
            channels: Array.from(document.querySelectorAll('.notify-channel[data-type="request_status"]:checked')).map(cb => cb.dataset.channel)
        };

        // 用户报错通知
        rules.feedback_new = {
            enabled: document.getElementById('notify-feedback-new-enabled').checked,
            channels: Array.from(document.querySelectorAll('.notify-channel[data-type="feedback_new"]:checked')).map(cb => cb.dataset.channel)
        };

        const res = await fetch('/api/notify/rules', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ rules: rules })
        });

        const data = await res.json();
        if (data.status === 'success') {
            closeRequestNotifyModal();
            showNotifyToast('保存成功', 'success');
        } else {
            showNotifyToast('保存失败', 'error');
        }
    } catch (e) {
        showNotifyToast('网络请求失败', 'error');
    } finally {
        if (btn) {
            btn.disabled = false;
            btn.innerHTML = '<i class="fa-solid fa-floppy-disk text-xs"></i><span>保存通知设置</span>';
        }
    }
}

// 🔥 独立 toast 提示函数 - 重命名避免与 Alpine 方法冲突
function showNotifyToast(message, type = 'success') {
    // 移除已有的 toast
    const existingToast = document.getElementById('custom-toast');
    if (existingToast) existingToast.remove();

    const toast = document.createElement('div');
    toast.id = 'custom-toast';
    const bgColor = type === 'success' ? 'bg-emerald-500' : 'bg-red-500';
    const icon = type === 'success' ? 'fa-check' : 'fa-xmark';
    toast.className = `fixed top-4 left-1/2 -translate-x-1/2 z-[200] ${bgColor} text-white px-4 py-2 rounded-xl text-[13px] font-bold shadow-lg flex items-center gap-2`;
    toast.innerHTML = `<i class="fa-solid ${icon}"></i><span></span>`;
    toast.querySelector('span').textContent = String(message || '');
    document.body.appendChild(toast);

    setTimeout(() => {
        toast.style.opacity = '0';
        toast.style.transition = 'opacity 0.3s';
        setTimeout(() => toast.remove(), 300);
    }, 2500);
}

// ========== 自动接单设置 ==========
let requestAutoSnapshot = null;
let requestAutoJobsTimer = null;
let requestAutoJobsLoading = false;
let requestAutoJobsSignature = '';
const requestAutoJobOpenState = new Map();

function requestAutoElement(id) {
    return document.getElementById(id);
}

function requestAutoList(value) {
    return String(value || '')
        .split(/[,，\n]/)
        .map(item => item.trim())
        .filter(Boolean)
        .slice(0, 40);
}

function updateRequestAutoIndicator(payload) {
    const settings = payload?.data || {};
    const indicator = requestAutoElement('request-auto-indicator');
    const label = requestAutoElement('request-auto-label');
    if (indicator && label) {
        indicator.className = `ra-live-dot ${settings.enabled ? 'is-on' : ''}`;
        label.textContent = settings.enabled ? (settings.auto_approve ? '自动接单 · 自动审批' : '自动接单已开启') : '自动接单';
    }
    window.dispatchEvent(new CustomEvent('request-auto-settings-changed', {
        detail: { enabled: Boolean(settings.enabled), auto_approve: Boolean(settings.auto_approve) }
    }));
}

function renderRequestAutoCapabilities(payload) {
    const target = requestAutoElement('request-auto-capabilities');
    if (!target) return;
    const capabilities = payload?.capabilities || {};
    const stats = payload?.stats || {};
    const items = [
        ['fa-cloud', '影巢', capabilities.hdhive ? '已就绪' : '未授权', capabilities.hdhive],
        ['fa-magnifying-glass', '爱影', capabilities.aiying ? '已就绪' : '未授权', capabilities.aiying],
        ['fa-film', '好好看', capabilities.hhkan ? '已就绪' : '未启用', capabilities.hhkan],
        ['fa-paper-plane', 'TG监控', capabilities.tg_monitor ? '已就绪' : '未启用', capabilities.tg_monitor],
        ['fa-robot', 'MoviePilot', capabilities.moviepilot ? '已就绪' : '未配置', capabilities.moviepilot],
        ['fa-list-check', '活动任务', String(Number(stats.active || 0)), true],
        ['fa-user-gear', '待人工', String(Number(stats.manual_required || 0)), Number(stats.manual_required || 0) === 0],
    ];
    target.replaceChildren(...items.map(([icon, title, value, healthy]) => {
        const card = document.createElement('div');
        card.className = 'rounded-xl border border-gray-200 dark:border-white/10 bg-gray-50 dark:bg-[#2C2C2E] px-3 py-2.5 min-w-0';
        const heading = document.createElement('div');
        heading.className = 'flex items-center gap-1.5 text-[10px] font-bold text-gray-500 dark:text-gray-400';
        const iconNode = document.createElement('i');
        iconNode.className = `fa-solid ${icon}`;
        const titleNode = document.createElement('span');
        titleNode.textContent = title;
        heading.append(iconNode, titleNode);
        const valueNode = document.createElement('p');
        valueNode.className = `mt-1 text-[12px] font-black truncate ${healthy ? 'text-emerald-600 dark:text-emerald-400' : 'text-amber-600 dark:text-amber-400'}`;
        valueNode.textContent = value;
        card.append(heading, valueNode);
        return card;
    }));
}

function requestAutoStatusMeta(status) {
    return ({
        queued: ['排队中', 'text-sky-600 dark:text-sky-400 bg-sky-50 dark:bg-sky-500/10'],
        processing: ['处理中', 'text-indigo-600 dark:text-indigo-300 bg-indigo-50 dark:bg-indigo-500/10'],
        mp_subscribed: ['等待 MP 入库', 'text-emerald-600 dark:text-emerald-400 bg-emerald-50 dark:bg-emerald-500/10'],
        hdhive_queued: ['影巢处理中', 'text-purple-600 dark:text-purple-300 bg-purple-50 dark:bg-purple-500/10'],
        subscription_managed: ['订阅中心巡检', 'text-purple-600 dark:text-purple-300 bg-purple-50 dark:bg-purple-500/10'],
        waiting_library: ['等待入库', 'text-emerald-600 dark:text-emerald-400 bg-emerald-50 dark:bg-emerald-500/10'],
        manual_required: ['已转人工', 'text-amber-600 dark:text-amber-400 bg-amber-50 dark:bg-amber-500/10'],
        completed: ['已完成', 'text-gray-600 dark:text-gray-300 bg-gray-100 dark:bg-white/10'],
        cancelled: ['已取消', 'text-gray-500 dark:text-gray-400 bg-gray-100 dark:bg-white/10'],
        failed: ['失败', 'text-red-600 dark:text-red-400 bg-red-50 dark:bg-red-500/10'],
    })[status] || [status || '未知', 'text-gray-500 dark:text-gray-400 bg-gray-100 dark:bg-white/10'];
}

function requestAutoAnalysisRow(item, filtered = false) {
    const row = document.createElement('div');
    row.className = 'rounded-lg border border-gray-100 dark:border-white/5 bg-white dark:bg-[#1C1C1E] px-3 py-2';
    const heading = document.createElement('div');
    heading.className = 'flex items-start justify-between gap-2';
    const title = document.createElement('span');
    title.className = 'text-[11px] font-bold text-gray-800 dark:text-gray-200 break-all';
    title.textContent = item?.title || '未知资源';
    const score = document.createElement('span');
    score.className = filtered ? 'text-[10px] font-bold text-rose-500 shrink-0' : 'text-[10px] font-black text-indigo-500 shrink-0';
    score.textContent = filtered ? '已过滤' : `${Number(item?.score || 0)} 分`;
    heading.append(title, score);
    const reason = document.createElement('p');
    reason.className = 'mt-1 text-[10px] leading-4 text-gray-500 dark:text-gray-400';
    const parts = [...(item?.features || []), ...(item?.reasons || [])];
    if (item?.points !== null && item?.points !== undefined && item?.points !== '') parts.push(`${item.points} 积分`);
    if (item?.size) parts.push(item.size);
    reason.textContent = parts.join(' · ') || (filtered ? '未通过安全筛选' : '基础评分');
    row.append(heading, reason);
    return row;
}

function renderRequestAutoJobs(jobs) {
    const target = requestAutoElement('request-auto-jobs');
    if (!target) return;
    const previousScrollTop = target.scrollTop;
    target.querySelectorAll('details[data-job-id]').forEach(node => {
        requestAutoJobOpenState.set(String(node.dataset.jobId), node.open);
    });
    target.replaceChildren();
    if (!Array.isArray(jobs) || !jobs.length) {
        requestAutoJobOpenState.clear();
        const empty = document.createElement('div');
        empty.className = 'px-4 py-8 text-center text-[12px] text-gray-400';
        empty.textContent = '暂无自动接单任务';
        target.append(empty);
        return;
    }
    const visibleJobIds = new Set(jobs.map(job => String(job.id)));
    for (const jobId of requestAutoJobOpenState.keys()) {
        if (!visibleJobIds.has(jobId)) requestAutoJobOpenState.delete(jobId);
    }
    jobs.forEach(job => {
        const diagnostics = job?.details?.hdhive_diagnostics || {};
        const candidates = Array.isArray(diagnostics.candidates) ? diagnostics.candidates : [];
        const filtered = Array.isArray(diagnostics.filtered) ? diagnostics.filtered : [];
        const wrapper = document.createElement('details');
        wrapper.className = 'group px-4 py-3';
        const jobId = String(job.id);
        wrapper.dataset.jobId = jobId;
        wrapper.open = requestAutoJobOpenState.has(jobId)
            ? requestAutoJobOpenState.get(jobId)
            : ['queued', 'processing', 'hdhive_queued'].includes(job.status);
        wrapper.addEventListener('toggle', () => {
            requestAutoJobOpenState.set(jobId, wrapper.open);
        });
        const summary = document.createElement('summary');
        summary.className = 'list-none cursor-pointer flex items-start gap-3';
        const icon = document.createElement('div');
        icon.className = 'w-9 h-9 rounded-xl bg-indigo-50 dark:bg-indigo-500/10 text-indigo-500 flex items-center justify-center shrink-0';
        icon.innerHTML = '<i class="fa-solid fa-gears"></i>';
        const content = document.createElement('div');
        content.className = 'min-w-0 flex-1';
        const top = document.createElement('div');
        top.className = 'flex items-start justify-between gap-2';
        const title = document.createElement('p');
        title.className = 'text-[12px] font-black text-gray-900 dark:text-white truncate';
        title.textContent = `${job.title || `TMDB ${job.tmdb_id}`}${job.media_type === 'tv' && Number(job.season) ? ` S${job.season}` : ''}`;
        const meta = requestAutoStatusMeta(job.status);
        const badge = document.createElement('span');
        badge.className = `px-2 py-1 rounded-lg text-[9px] font-black shrink-0 ${meta[1]}`;
        badge.textContent = meta[0];
        top.append(title, badge);
        const stage = document.createElement('p');
        stage.className = 'mt-1 text-[10px] text-gray-500 dark:text-gray-400 truncate';
        stage.textContent = job.details?.current_stage || job.error_message || `${job.provider || '系统'} · 尝试 ${Number(job.attempts || 0)} 次`;
        content.append(top, stage);
        const chevron = document.createElement('i');
        chevron.className = 'fa-solid fa-chevron-down text-[10px] text-gray-400 mt-2 transition-transform group-open:rotate-180';
        summary.append(icon, content, chevron);
        wrapper.append(summary);

        const detail = document.createElement('div');
        detail.className = 'mt-3 ml-12 space-y-2';
        if (job.selected_title) {
            const selected = document.createElement('p');
            selected.className = 'rounded-lg bg-emerald-50 dark:bg-emerald-500/10 px-3 py-2 text-[10px] text-emerald-700 dark:text-emerald-300';
            selected.textContent = `已选：${job.selected_title}${job.selected_score !== null ? ` · ${job.selected_score} 分` : ''}`;
            detail.append(selected);
        }
        if (job.details?.confirmation === 'timeout_unconfirmed') {
            const warning = document.createElement('p');
            warning.className = 'rounded-lg bg-amber-50 dark:bg-amber-500/10 px-3 py-2 text-[10px] text-amber-700 dark:text-amber-300';
            warning.textContent = 'MP 响应超时：请求可能已被接收，系统已停止重试和影巢回退，避免重复订阅。';
            detail.append(warning);
        }
        if (candidates.length) {
            const label = document.createElement('p');
            label.className = 'text-[10px] font-black text-gray-600 dark:text-gray-300';
            label.textContent = `候选资源 ${diagnostics.candidate_count || candidates.length} 个（最低 ${diagnostics.minimum_score || 0} 分）`;
            detail.append(label, ...candidates.map(item => requestAutoAnalysisRow(item, false)));
        }
        if (filtered.length) {
            const label = document.createElement('p');
            label.className = 'pt-1 text-[10px] font-black text-rose-500';
            label.textContent = `过滤资源 ${diagnostics.filtered_count || filtered.length} 个`;
            detail.append(label, ...filtered.map(item => requestAutoAnalysisRow(item, true)));
        }
        if (!candidates.length && !filtered.length && job.error_message) {
            const error = document.createElement('p');
            error.className = 'rounded-lg bg-rose-50 dark:bg-rose-500/10 px-3 py-2 text-[10px] text-rose-600 dark:text-rose-300 break-words';
            error.textContent = job.error_message;
            detail.append(error);
        }
        wrapper.append(detail);
        target.append(wrapper);
    });
    target.scrollTop = previousScrollTop;
}

async function loadRequestAutoJobs(showError = false) {
    if (requestAutoJobsLoading) return;
    requestAutoJobsLoading = true;
    const icon = requestAutoElement('request-auto-jobs-refresh-icon');
    if (icon) icon.classList.add('animate-spin');
    try {
        const payload = await window.apiJson('/api/manage/requests/auto/jobs?limit=50', { timeout: 10000, retries: 1, silent: true });
        const jobs = payload.data || [];
        const signature = JSON.stringify(jobs);
        if (signature !== requestAutoJobsSignature) {
            renderRequestAutoJobs(jobs);
            requestAutoJobsSignature = signature;
        }
        if (requestAutoSnapshot && payload.stats) {
            requestAutoSnapshot.stats = payload.stats;
            renderRequestAutoCapabilities(requestAutoSnapshot);
        }
    } catch (error) {
        if (showError) showNotifyToast(error.message || '自动接单队列加载失败', 'error');
        const target = requestAutoElement('request-auto-jobs');
        if (target) target.textContent = '队列加载失败，请点击右上角重试';
        requestAutoJobsSignature = '';
    } finally {
        if (icon) icon.classList.remove('animate-spin');
        requestAutoJobsLoading = false;
    }
}

function populateRequestAutoSettings(payload) {
    const data = payload?.data || {};
    requestAutoElement('request-auto-enabled').checked = Boolean(data.enabled);
    const approveEl = requestAutoElement('request-auto-approve');
    if (approveEl) approveEl.checked = Boolean(data.auto_approve);
    requestAutoElement('request-auto-provider-mode').value = data.provider_mode || 'hdhive_first';
    requestAutoElement('request-auto-quality-profile').value = data.quality_profile || 'compatibility';
    requestAutoElement('request-auto-movies').checked = data.auto_movies !== false;
    requestAutoElement('request-auto-tv').checked = data.auto_tv !== false;
    requestAutoElement('request-auto-updates').checked = Boolean(data.auto_updates);
    requestAutoElement('request-auto-video-tags').value = (data.blocked_video_tags || []).join(', ');
    requestAutoElement('request-auto-audio-tags').value = (data.blocked_audio_tags || []).join(', ');
    requestAutoElement('request-auto-keywords').value = (data.blocked_keywords || []).join(', ');
    requestAutoElement('request-auto-min-score').value = Number(data.minimum_score ?? 60);
    requestAutoElement('request-auto-movie-size').value = Number(data.max_movie_size_gb ?? 80);
    requestAutoElement('request-auto-tv-size').value = Number(data.max_tv_size_gb ?? 250);
    requestAutoElement('request-auto-retries').value = Number(data.max_retries ?? 2);
    requestAutoElement('request-auto-allow-unknown-season').checked = Boolean(data.allow_unknown_season);
    renderRequestAutoCapabilities(payload);
}

async function loadRequestAutoSummary(populate = false) {
    try {
        const response = await fetch('/api/manage/requests/auto/settings', { cache: 'no-store' });
        const payload = await response.json();
        if (!response.ok || payload.status !== 'success') throw new Error(payload.message || '加载失败');
        requestAutoSnapshot = payload;
        updateRequestAutoIndicator(payload);
        if (populate) populateRequestAutoSettings(payload);
        return payload;
    } catch (error) {
        console.error('加载自动接单设置失败:', error);
        if (populate) showNotifyToast(error.message || '自动接单设置加载失败', 'error');
        return null;
    }
}

async function openRequestAutoModal() {
    const modal = requestAutoElement('request-auto-modal');
    if (!modal) return;
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    await Promise.all([loadRequestAutoSummary(true), loadRequestAutoJobs(false)]);
    window.clearInterval(requestAutoJobsTimer);
    requestAutoJobsTimer = window.setInterval(() => {
        if (!modal.classList.contains('hidden') && document.visibilityState === 'visible') {
            loadRequestAutoJobs(false);
        }
    }, 5000);
}

function closeRequestAutoModal() {
    const modal = requestAutoElement('request-auto-modal');
    if (!modal) return;
    modal.classList.remove('flex');
    modal.classList.add('hidden');
    window.clearInterval(requestAutoJobsTimer);
    requestAutoJobsTimer = null;
}

function collectRequestAutoSettings() {
    const enabledEl = requestAutoElement('request-auto-enabled');
    const approveEl = requestAutoElement('request-auto-approve');
    const autoApprove = approveEl ? approveEl.checked : false;
    const enabled = (enabledEl ? enabledEl.checked : false) || autoApprove;
    return {
        enabled,
        auto_approve: autoApprove,
        provider_mode: requestAutoElement('request-auto-provider-mode').value,
        auto_movies: requestAutoElement('request-auto-movies').checked,
        auto_tv: requestAutoElement('request-auto-tv').checked,
        auto_updates: requestAutoElement('request-auto-updates').checked,
        quality_profile: requestAutoElement('request-auto-quality-profile').value,
        minimum_score: Number(requestAutoElement('request-auto-min-score').value || 60),
        blocked_video_tags: requestAutoList(requestAutoElement('request-auto-video-tags').value),
        blocked_audio_tags: requestAutoList(requestAutoElement('request-auto-audio-tags').value),
        blocked_keywords: requestAutoList(requestAutoElement('request-auto-keywords').value),
        max_movie_size_gb: Number(requestAutoElement('request-auto-movie-size').value || 0),
        max_tv_size_gb: Number(requestAutoElement('request-auto-tv-size').value || 0),
        allow_unknown_season: requestAutoElement('request-auto-allow-unknown-season').checked,
        max_retries: Number(requestAutoElement('request-auto-retries').value || 0),
    };
}

async function saveRequestAutoSettings(button) {
    const original = button.innerHTML;
    button.disabled = true;
    button.innerHTML = '<i class="fa-solid fa-spinner animate-spin mr-1.5"></i>保存中...';
    try {
        const response = await fetch('/api/manage/requests/auto/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(collectRequestAutoSettings()),
        });
        const payload = await response.json();
        if (!response.ok || payload.status !== 'success') throw new Error(payload.message || '保存失败');
        requestAutoSnapshot = payload;
        updateRequestAutoIndicator(payload);
        populateRequestAutoSettings(payload);
        showNotifyToast(payload.message || '自动接单设置已保存');
        window.dispatchEvent(new CustomEvent('request-auto-reload'));
    } catch (error) {
        showNotifyToast(error.message || '自动接单设置保存失败', 'error');
    } finally {
        button.disabled = false;
        button.innerHTML = original;
    }
}

async function enqueuePendingAutoRequests(button) {
    const original = button.innerHTML;
    button.disabled = true;
    button.innerHTML = '<i class="fa-solid fa-spinner animate-spin mr-1.5"></i>加入中...';
    try {
        const response = await fetch('/api/manage/requests/auto/enqueue-pending', { method: 'POST' });
        const payload = await response.json();
        if (!response.ok || payload.status !== 'success') throw new Error(payload.message || '操作失败');
        showNotifyToast(payload.message || '待处理工单已加入队列');
        await loadRequestAutoSummary(true);
        window.dispatchEvent(new CustomEvent('request-auto-reload'));
    } catch (error) {
        showNotifyToast(error.message || '加入自动接单队列失败', 'error');
    } finally {
        button.disabled = false;
        button.innerHTML = original;
    }
}

document.addEventListener('keydown', event => {
    if (event.key === 'Escape') closeRequestAutoModal();
});

// ========== 以下为 Alpine.js 组件代码 ==========
    // 封面统一交给同源代理；保留上游批量接口返回的本地 API 地址。
    function getPosterUrl(item) {
        const posterPath = String(item?.poster_path || '').trim();
        if (posterPath.startsWith('/api/')) return posterPath;

        const mediaType = item?.media_type === 'movie' || item?.media_type === 'tv'
            ? item.media_type
            : '';
        const tmdbId = Number(item?.tmdb_id);
        if (!mediaType || !Number.isSafeInteger(tmdbId) || tmdbId <= 0) {
            return '/static/img/logo-app.png';
        }

        const isTmdbUrl = /^https?:\/\/image\.tmdb\.org\/t\/p\//i.test(posterPath);
        const isTmdbPath = posterPath === '' || (
            posterPath.startsWith('/') && !posterPath.startsWith('//')
        );
        if (isTmdbUrl) return posterPath;
        if (!isTmdbPath) return '/static/img/logo-app.png';

        return `/api/manage/requests/poster/${mediaType}/${tmdbId}`;
    }

    function fbzRequestStatusLabel(entry) {
        const labels = {
            pending: '待批准', approved: '已批准', processing: '处理中',
            waiting_library: '待入库', no_resource: '暂无资源', manual_required: '需人工处理',
            fulfilled: '已入库', rejected: '已拒绝', cancelled: '已取消'
        };
        return labels[entry.local_status] || labels[entry.fbz_status] || labels[entry.status] || '已同步';
    }

    document.addEventListener('alpine:init', () => {
        const root = '/api/manage/requests/fbz-sync';
        const timeLabel = value => value ? new Date(value).toLocaleString('zh-CN') : '—';
        Alpine.data('fbzRequestSync', () => ({
            snapshot: null,
            busy: false,
            message: '',
            init() {
                this.refresh();
            },
            statusState() {
                if (!this.snapshot) return 'loading';
                if (this.snapshot.running) return 'running';
                return this.snapshot.webhook_ready === false ? 'disabled' : 'enabled';
            },
            statusBadgeText() {
                const st = this.statusState();
                if (st === 'loading') return '读取中';
                if (st === 'running') return '检验中';
                return st === 'enabled' ? '内置自动' : '未连接';
            },
            async api(path, payload) {
                const options = payload === undefined ? { cache: 'no-store' } : {
                    method: 'POST', headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify(payload)
                };
                const response = await fetch(root + path, options);
                const data = await response.json();
                if (!response.ok) throw new Error(data.message || 'FBZ 联动检验失败');
                return data;
            },
            async refresh() {
                try {
                    this.snapshot = await this.api('/status');
                } catch (error) {
                    this.message = error.message;
                }
            },
            summary() {
                if (!this.snapshot) return '正在读取联动状态...';
                const parts = ['已同步 ' + (this.snapshot.total || 0) + ' 条', '自动接入审批'];
                if (this.snapshot.last_run_at) parts.push('最近联动 ' + timeLabel(this.snapshot.last_run_at));
                return parts.join(' · ');
            },
            describeRun(run) {
                const tail = run.error || (run.limit ? '资源配额或限流' : '');
                return '检验通过：已同步 ' + run.synced + ' 条，转存 ' + run.transferred +
                    ' 次，完成 ' + run.fulfilled + ' 条，异常 ' + run.errors + ' 条' + (tail ? ' · ' + tail : '');
            },
            async run(dryRun = false) {
                this.busy = true;
                try {
                    const run = await this.api('/run', { dry_run: dryRun });
                    this.message = this.describeRun(run);
                    if (!run.dry_run) {
                        ApiCache.invalidate('/api/manage/requests');
                        this.$dispatch('fbz-sync-updated');
                    }
                } catch (error) {
                    this.message = error.message;
                } finally {
                    await this.refresh();
                    this.busy = false;
                }
            }
        }));

        Alpine.data('fbzOrganizer', () => ({
            snapshot: null,
            organizerSettings: { enabled: false, mapping_id: '', debounce_seconds: 30, min_interval_seconds: 60 },
            mappings: [],
            organizerBusy: false,
            organizerMessage: '',
            statusTimer: null,
            async organizerAPI(path, payload) {
                const options = payload === undefined ? { cache: 'no-store' } : {
                    method: 'POST', headers: { 'Content-Type': 'application/json' },
                    body: JSON.stringify(payload)
                };
                const response = await fetch('/api/manage/requests/fbz-organizer' + path, options);
                const data = await response.json().catch(() => ({}));
                if (!response.ok) throw new Error(data.message || 'FBZ 整理请求失败');
                return data;
            },
            async refreshOrganizerStatus() {
                if (this.organizerBusy) return;
                const previous = this.snapshot;
                try {
                    const current = await this.organizerAPI('/config');
                    if (this.organizerBusy || this.snapshot !== previous) return;
                    if (!this.snapshot) this.organizerSettings = { ...current.config };
                    this.snapshot = current;
                } catch (error) {
                    this.organizerMessage = error.message;
                }
            },
            toggleOrganizer(open) {
                clearInterval(this.statusTimer);
                if (!open) return;
                this.refreshOrganizerStatus();
                this.refreshMappings();
                this.statusTimer = setInterval(() => this.refreshOrganizerStatus(), 5000);
            },
            destroy() {
                clearInterval(this.statusTimer);
            },
            async refreshMappings() {
                try {
                    const data = await this.organizerAPI('/mappings');
                    this.mappings = data.items;
                    this.organizerMessage = '';
                } catch (error) {
                    this.organizerMessage = error.message;
                }
            },
            async saveOrganizer() {
                this.organizerBusy = true;
                try {
                    this.snapshot = await this.organizerAPI('/config', this.organizerSettings);
                    this.organizerSettings = { ...this.snapshot.config };
                    this.organizerMessage = '整理配置已保存';
                } catch (error) {
                    this.organizerMessage = error.message;
                } finally {
                    this.organizerBusy = false;
                }
            },
            async scanOrganizer() {
                this.organizerBusy = true;
                try {
                    const result = await this.organizerAPI('/scan', {});
                    this.organizerMessage = '已提交整理任务 ' + result.job_id;
                } catch (error) {
                    this.organizerMessage = error.message;
                } finally {
                    this.organizerBusy = false;
                    await this.refreshOrganizerStatus();
                }
            },
            organizerTime(value) {
                return timeLabel(value);
            }
        }));
    });

    document.addEventListener('alpine:init', () => {
        Alpine.data('adminApp', (options = {}) => {
            const perms = Array.isArray(options.userPermissions) ? options.userPermissions : [];
            const isAdmin = Boolean(options.isAdmin);
            const canApprove = Boolean(
                options.canApproveRequests ||
                isAdmin ||
                perms.includes('all') ||
                perms.includes('*') ||
                perms.includes('requests_approve')
            );
            const canManage = Boolean(options.canManageRequests || canApprove || perms.includes('requests_admin'));
            return {
            canApproveRequests: canApprove,
            isAdmin: isAdmin,
            // 工单大厅的操作权限：requests_admin / requests_approve 子管理员与主管理员一致，
            // 可执行审批、影巢搜索/转存、追新搜索、自动接单与通知设置等工单操作。
            canManageRequests: canManage,
            viewMode: 'request',
            requests: [],
            feedbacks: [],
            isLoading: true,
            isRefreshing: false,
            loadError: '',
            backgroundError: '',
            lastSuccessfulRefreshAt: '',
            filterStatus: 'all',
            feedFilter: 'all',
            searchQuery: '',
            feedSearchQuery: '',
            isOperating: false,
            toast: { show: false, message: '', type: 'success' },
            _toastTimer: null,
            autoApproveEnabled: false,
            autoApproveBusy: false,
            _autoSettingsHandler: null,
            selectionMode: false,
            selectedKeys: [],
            selectedFeedbacks: [],

            // 🔥 分页相关变量（默认按全屏视口自动计算 cols × rows 铺满，多余项放到下一页）
            autoPageSize: true,
            pageSize: 9,
            _resizePageTimer: null,
            _resizeHandler: null,
            currentPage: 1,
            requestTotal: 0,
            requestCounts: { all: 0, new: 0, update: 0, overdue: 0, '0': 0, '1': 0, '2': 0, '3': 0, '4': 0, '7': 0, '8': 0 },
            requestLoadSeq: 0,
            requestInFlight: false,
            requestAbort: null,
            _requestListCache: {},
            _destroyed: false,
            _visibilityHandler: null,
            _showToastHandler: null,
            _autoReloadHandler: null,
            libraryItemIds: {},
            searchTimer: null,
            quickApprovalBusy: {},
            embyRefreshBusy: {},

            // 🔥 排序选项
            sortBy: 'status_asc',
            sortOptions: [
                { value: 'time_desc', label: '最新优先' },
                { value: 'time_asc', label: '最早优先' },
                { value: 'status_asc', label: '未处理优先' },
                { value: 'hot_desc', label: '热度最高' },
            ],

            rejectModal: { open: false, items: [], reasonType: '未找到可用资源', customReason: '' },
            predefinedReasons: ['影片未上映', '剧集未开播', '未找到可用资源', '质量太差等待洗版', '其他原因...'],

            // 多源资源搜索弹窗状态（动态同步订阅中心已开启的所有资源源）
            hdhiveModal: { open: false, isLoading: false, isSubmitting: false, targetItem: null, targetTitle: '', targetTmdbId: null, targetSeason: 0, targetMediaType: 'tv', providerFilter: 'all', attemptedProviders: [], providerLabels: {}, providerCounts: {}, providerReasons: {}, results: [], selectedItems: [], pendingSlug: null },
            folderModal: { open: false, folders: [], pendingSlug: null },
            hdhiveLinkAttempts: {},
            hdhiveLinkJobs: {},
            hdhiveResourceStates: {},
            hdhiveFilePreviews: {},
            hdhivePollTimer: null,
            hdhivePollSeq: 0,
            hdhiveSearchAbort: null,
            timelineModal: { open: false, loading: false, item: null, events: [] },

            // 🔔 Confirm 确认框状态
            confirmData: { open: false, type: 'warning', title: '', message: '', onConfirm: null, confirmText: '确定', cancelText: '取消' },

            init() {
                const urlParams = new URLSearchParams(window.location.search);
                if (urlParams.get('tab') === 'feedback') {
                    this.viewMode = 'feedback';
                }
                if (urlParams.get('search')) {
                    this.searchQuery = urlParams.get('search').slice(0, 80);
                }
                const initFilter = String(urlParams.get('filter') || '').trim();
                if (['all', 'new', 'update', 'overdue', '0', '1', '2', '3', '4', '7', '8'].includes(initFilter)) {
                    this.filterStatus = /^\d+$/.test(initFilter) ? Number(initFilter) : initFilter;
                }
                this._lastAutoViewportW = window.innerWidth || 0;
                this._lastAutoViewportH = window.innerHeight || 0;
                this.pageSize = this.computeAutoPageSize();
                const scheduleAutoPageSize = (force) => {
                    if (!this.autoPageSize) return;
                    const vw = window.innerWidth || 0;
                    const vh = window.innerHeight || 0;
                    if (!force && vw === this._lastAutoViewportW && Math.abs(vh - this._lastAutoViewportH) < 80) return;
                    clearTimeout(this._resizePageTimer);
                    this._resizePageTimer = setTimeout(() => {
                        this._lastAutoViewportW = window.innerWidth || 0;
                        this._lastAutoViewportH = window.innerHeight || 0;
                        const next = this.computeAutoPageSize();
                        if (next !== this.pageSize) {
                            const firstIdx = Math.max(0, (this.currentPage - 1) * this.pageSize);
                            this.pageSize = next;
                            this.currentPage = Math.max(1, Math.floor(firstIdx / next) + 1);
                            if (this.viewMode === 'request') this.loadData({ preferCache: true });
                        }
                    }, force ? 120 : 240);
                };
                this._resizeHandler = () => scheduleAutoPageSize(false);
                this._zoomHandler = () => scheduleAutoPageSize(true);
                window.addEventListener('resize', this._resizeHandler);
                window.addEventListener('ep-zoom-change', this._zoomHandler);
                this.$nextTick(() => {
                    const shell = document.querySelector('.ra-page-shell');
                    if (shell && typeof ResizeObserver === 'function') {
                        let lastW = shell.clientWidth;
                        this._pageShellObserver = new ResizeObserver(() => {
                            const curW = shell.clientWidth;
                            if (Math.abs(curW - lastW) >= 24) {
                                lastW = curW;
                                scheduleAutoPageSize(true);
                            }
                        });
                        this._pageShellObserver.observe(shell);
                    }
                });
                // 首屏只请求当前标签的数据，避免求片与报错接口同时争用资源。
                if (this.viewMode === 'request') this.loadData();
                else this.loadFeedback();
                window.AppRuntime.every('requests-admin.current-view', async () => {
                    if(this.viewMode === 'request') return await this.loadData({ background: true });
                    return await this.loadFeedback();
                }, 30000, { silent:true, maxBackoff:4 });

                // 页面从后台恢复时立即刷新当前标签，后台标签不再空转轮询。
                this._visibilityHandler = () => {
                    if (document.visibilityState !== 'visible') return;
                    if (this.viewMode === 'request') this.loadData({ background: true });
                    else this.loadFeedback();
                };
                document.addEventListener('visibilitychange', this._visibilityHandler);

                // 监听全局 toast 事件
                this._showToastHandler = (e) => {
                    const { message, type } = e.detail;
                    this.showToast(message, type);
                };
                window.addEventListener('show-toast', this._showToastHandler);
                this._autoReloadHandler = () => this.loadData({ background: true });
                window.addEventListener('request-auto-reload', this._autoReloadHandler);
                this._autoSettingsHandler = (e) => {
                    this.autoApproveEnabled = Boolean(e?.detail?.enabled && e?.detail?.auto_approve);
                };
                window.addEventListener('request-auto-settings-changed', this._autoSettingsHandler);
                loadRequestAutoSummary(false);

                // 搜索输入防抖，避免每次按键都请求数据库。
                this.$watch('searchQuery', () => {
                    this.currentPage = 1;
                    clearTimeout(this.searchTimer);
                    this.searchTimer = setTimeout(() => this.loadData(), 300);
                });

                // 🔥 设置用户前台链接
                this.setupUserPortalLink();
            },

            destroy() {
                this._destroyed = true;
                if (this.requestAbort) this.requestAbort.abort();
                if (this.hdhiveSearchAbort) this.hdhiveSearchAbort.abort();
                clearTimeout(this.hdhivePollTimer);
                clearTimeout(this.searchTimer);
                window.AppRuntime?.stopPoll('requests-admin.current-view');
                if (this._visibilityHandler) document.removeEventListener('visibilitychange', this._visibilityHandler);
                if (this._resizeHandler) window.removeEventListener('resize', this._resizeHandler);
                clearTimeout(this._resizePageTimer);
                if (this._showToastHandler) window.removeEventListener('show-toast', this._showToastHandler);
                if (this._autoReloadHandler) window.removeEventListener('request-auto-reload', this._autoReloadHandler);
                if (this._autoSettingsHandler) window.removeEventListener('request-auto-settings-changed', this._autoSettingsHandler);
                clearTimeout(this._toastTimer);
                document.body.classList.remove('selection-mode');
            },

            // 🔥 设置用户前台链接
            async setupUserPortalLink() {
                const link = document.getElementById('user-portal-link');
                if (!link) return;

                try {
                    // 公开只读设置子集：没有 settings 权限的子账号也能读取用户门户地址
                    const res = await ApiCache.fetch('/api/settings/public');
                    const result = await res.json();
                    const data = result.data || result;  // 兼容两种返回格式

                    // 优先级1: 用户社区公网域名
                    if (data.user_portal_url) {
                        link.href = data.user_portal_url;
                        return;
                    }

                    // 优先级2: 判断当前访问地址
                    const hostname = window.location.hostname;
                    const isPrivateIP = /^(localhost|127\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.|::1|\[::1\])/i.test(hostname);

                    if (isPrivateIP) {
                        // 内网IP: 跳转到 10308 端口
                        link.href = `${window.location.protocol}//${hostname}:10308`;
                    } else {
                        // 公网地址: 跳转到当前地址的 /request
                        link.href = `${window.location.protocol}//${hostname}:${window.location.port || (window.location.protocol === 'https:' ? '443' : '80')}/request`;
                    }
                } catch (e) {
                    // 失败时使用默认逻辑
                    const hostname = window.location.hostname;
                    const isPrivateIP = /^(localhost|127\.|10\.|172\.(1[6-9]|2[0-9]|3[01])\.|192\.168\.|::1|\[::1\])/i.test(hostname);
                    if (isPrivateIP) {
                        link.href = `${window.location.protocol}//${hostname}:10308`;
                    } else {
                        link.href = `${window.location.protocol}//${hostname}:${window.location.port || (window.location.protocol === 'https:' ? '443' : '80')}/request`;
                    }
                }
            },

            setSelectionMode(enabled) {
                this.selectionMode = Boolean(enabled);
                document.body.classList.toggle('selection-mode', this.selectionMode);
                if (!this.selectionMode) this.selectedKeys = [];
            },

            switchView(mode) {
                this.setSelectionMode(false);
                this.viewMode = mode;
                this.currentPage = 1; // 🔥 切换视图时重置分页
                window.history.replaceState({}, '', '/requests_admin');
                if(mode === 'request') this.loadData();
                else this.loadFeedback();
            },

            get filteredRequests() {
                return this.requests;
            },

            // 🔥 分页计算属性
            get totalPages() {
                return Math.ceil(this.requestTotal / this.pageSize) || 1;
            },

            get paginatedRequests() {
                return this.requests;
            },

            // 🔥 分页方法
            prevPage() {
                if (this.currentPage > 1) this.goToPage(this.currentPage - 1);
            },

            nextPage() {
                if (this.currentPage < this.totalPages) this.goToPage(this.currentPage + 1);
            },

            _requestCacheKey() {
                return `${this.filterStatus}|${this.currentPage}|${this.pageSize}|${this.sortBy}|${String(this.searchQuery || '').trim()}`;
            },

            _invalidateRequestListCache() {
                this._requestListCache = {};
            },

            _scheduleSecondaryEnrich(loadSeq) {
                const run = () => {
                    if (loadSeq !== this.requestLoadSeq || this._destroyed) return;
                    this.loadPosters(loadSeq);
                    this.loadLibraryLinks(loadSeq);
                    this.loadHDHiveLinks(loadSeq);
                    this.loadAutoStatus(loadSeq);
                };
                if (typeof requestAnimationFrame === 'function') {
                    requestAnimationFrame(() => run());
                } else {
                    setTimeout(run, 0);
                }
            },

            goToPage(p) {
                const nextPage = Math.max(1, Math.min(this.totalPages, Number(p) || 1));
                if (nextPage === this.currentPage) return;
                this.currentPage = nextPage;
                this.selectedKeys = [];
                this.loadData({ preferCache: true });
            },

            computeAutoPageSize() {
                const z = typeof window.epGetPageZoom === 'function'
                    ? window.epGetPageZoom()
                    : (parseFloat(document.documentElement.getAttribute('data-ep-zoom') || '1') || 1);
                const grid = document.querySelector('.ra-cards-grid');
                const zoomShell = document.getElementById('ep-zoom-shell');
                const gridW = (grid && grid.clientWidth > 0)
                    ? grid.clientWidth
                    : Math.max(320, Math.round((window.innerWidth || 1440) / z) - 280);
                const cols = gridW >= 2000 ? 5 : gridW >= 1580 ? 4 : gridW >= 1180 ? 3 : gridW >= 780 ? 2 : 1;
                const vh = (zoomShell && zoomShell.clientHeight > 0)
                    ? zoomShell.clientHeight
                    : Math.round((window.innerHeight || 900) / z);
                const scrollHost = grid ? grid.closest('.overflow-y-auto') : null;
                const scrollTop = scrollHost ? scrollHost.scrollTop : (window.scrollY || window.pageYOffset || 0);
                const rawDocTop = grid ? Math.round(grid.getBoundingClientRect().top / z + scrollTop) : 0;
                const headerBudget = (rawDocTop >= 220 && rawDocTop <= 560) ? rawDocTop : 360;
                const availH = Math.max(260, vh - headerBudget - 72);
                const rowH = 218;
                const rows = cols === 1 ? 6 : Math.max(2, Math.min(8, Math.floor((availH + 16) / rowH)));
                return cols * rows;
            },

            changePageSize(size) {
                if (size === 'auto') {
                    this.autoPageSize = true;
                    const next = this.computeAutoPageSize();
                    if (this.pageSize === next) return;
                    this.pageSize = next;
                } else {
                    this.autoPageSize = false;
                    if (this.pageSize === size) return;
                    this.pageSize = size;
                }
                this.currentPage = 1;
                this.selectedKeys = [];
                this.loadData({ preferCache: true });
            },

            setRequestFilter(filter) {
                if (this.filterStatus === filter) return;
                this.filterStatus = filter;
                this.currentPage = 1;
                this.selectedKeys = [];
                this.loadData({ preferCache: true });
            },

            // 🔥 获取页码数组（最多显示5个）
            getPageNumbers() {
                const maxVisible = 5;
                let start = Math.max(1, this.currentPage - Math.floor(maxVisible / 2));
                let end = Math.min(this.totalPages, start + maxVisible - 1);

                // 调整起始位置
                if (end - start < maxVisible - 1) {
                    start = Math.max(1, end - maxVisible + 1);
                }

                const pages = [];
                for (let i = start; i <= end; i++) {
                    pages.push(i);
                }
                return pages;
            },

            get filteredFeedbacks() {
                let result = this.feedbacks;
                if (this.feedFilter !== 'all') {
                    result = result.filter(f => f.status === this.feedFilter);
                }
                if (this.feedSearchQuery && this.feedSearchQuery.trim()) {
                    const query = this.feedSearchQuery.toLowerCase().trim();
                    result = result.filter(f => {
                        const itemMatch = f.item_name && f.item_name.toLowerCase().includes(query);
                        const userMatch = f.username && f.username.toLowerCase().includes(query);
                        const issueMatch = f.issue_type && f.issue_type.toLowerCase().includes(query);
                        const descMatch = f.description && f.description.toLowerCase().includes(query);
                        return itemMatch || userMatch || issueMatch || descMatch;
                    });
                }
                return result;
            },

            showToast(msg, type = 'success') {
                const text = String(msg == null ? '' : msg).trim();
                if (!text) return;
                clearTimeout(this._toastTimer);
                const resolvedType = ['success', 'info', 'error'].includes(type) ? type : 'success';
                this.toast = { show: true, message: text, type: resolvedType };
                this._toastTimer = setTimeout(() => {
                    this.toast.show = false;
                }, 3200);
            },

            async toggleAutoApprove() {
                if (!this.isAdmin || this.autoApproveBusy) return;
                const next = !this.autoApproveEnabled;
                this.autoApproveBusy = true;
                try {
                    const payload = { auto_approve: next };
                    if (next) payload.enabled = true;
                    const res = await fetch('/api/manage/requests/auto/settings', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify(payload),
                    });
                    const data = await res.json();
                    if (!res.ok || data.status !== 'success') {
                        throw new Error(data.message || '自动审批设置保存失败');
                    }
                    this.autoApproveEnabled = Boolean(data?.data?.enabled && data?.data?.auto_approve);
                    requestAutoSnapshot = data;
                    updateRequestAutoIndicator(data);
                    this.showToast(
                        next
                            ? (data.enqueued > 0 ? data.message : '已开启待审批自动审批（新工单将自动接单）')
                            : '已关闭待审批自动审批',
                        next ? 'success' : 'info'
                    );
                    if (next) {
                        this._invalidateRequestListCache();
                        ApiCache.invalidate('/api/manage/requests');
                        await this.loadData({ force: true });
                    }
                } catch (error) {
                    this.showToast(error?.message || '切换自动审批失败', 'error');
                } finally {
                    this.autoApproveBusy = false;
                }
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

            formatLocalTime(dateString) {
                if (!dateString) return '';
                let raw = String(dateString).trim();
                if (!raw) return '';
                if (/^\d{4}-\d{2}-\d{2} \d{2}:\d{2}/.test(raw)) {
                    raw = raw.replace(' ', 'T');
                }
                // Truncate sub-millisecond nanoseconds (Go RFC3339Nano) to 3 digits
                raw = raw.replace(/(\.\d{3})\d+/, '$1');
                if (!/(?:Z|[+-]\d{2}:?\d{2})$/i.test(raw)) {
                    raw += 'Z';
                }
                const date = new Date(raw);
                if (Number.isNaN(date.getTime())) return String(dateString).slice(0, 16);
                const month = (date.getMonth() + 1).toString().padStart(2, '0');
                const day = date.getDate().toString().padStart(2, '0');
                const hours = date.getHours().toString().padStart(2, '0');
                const minutes = date.getMinutes().toString().padStart(2, '0');
                return `${month}-${day} ${hours}:${minutes}`;
            },

            displayRequester(item) {
                const name = String(item?.requested_by_name || item?.username || '').trim();
                if (name) return name;
                const raw = String(item?.requested_by || '').trim();
                return raw || '未知用户';
            },

            formatRequestTitle(item) {
                const base = String(item?.title || '').trim();
                if (!base) return '未命名求片';
                if (item?.quick_scope === 'episode' && item?.quick_episodes?.length) {
                    return base + ' E' + item.quick_episodes.join('-');
                }
                const season = Number(item?.season || 0);
                if (item?.quick_seasons?.length > 1) {
                    const cleaned = base.replace(/\s*(?:第\s*\d+\s*季|S\d+)\s*$/i, '');
                    if (season > 0) return `${cleaned} S${season}`;
                    return `${cleaned} S${item.quick_seasons[0]}–S${item.quick_seasons[item.quick_seasons.length - 1]}`;
                }
                if (item?.media_type === 'tv' && season > 0 && !/(?:第\s*\d+\s*季|\bS0?\d+\b)/i.test(base)) {
                    return `${base} S${season}`;
                }
                return base;
            },

            quickSeasonsBadge(item) {
                if (!(item?.quick_seasons?.length > 1)) return '';
                const first = item.quick_seasons[0];
                const last = item.quick_seasons[item.quick_seasons.length - 1];
                return `含 S${first}–S${last}`;
            },

            requestLibraryKey(item) {
                return `${item?.media_type || ''}:${Number(item?.tmdb_id || 0)}`;
            },

            tmdbRequestUrl(item) {
                const tmdbId = Number(item?.tmdb_id);
                if (!Number.isSafeInteger(tmdbId) || tmdbId <= 0) return '#';
                return `https://www.themoviedb.org/${item?.media_type === 'movie' ? 'movie' : 'tv'}/${tmdbId}`;
            },

            requestEmbyLink(item) {
                const embyId = String(this.libraryItemIds[this.requestLibraryKey(item)] || '').trim();
                const mediaType = String(item?.media_type || '').trim();
                if (
                    /^[A-Za-z0-9_-]{1,128}$/.test(embyId)
                    && window.EmbyLinks
                    && typeof window.EmbyLinks.item === 'function'
                    && window.EmbyLinks.base
                ) return window.EmbyLinks.item(embyId, window.EmbyLinks.serverId, mediaType);
                const title = String(item?.title || '').trim();
                const tmdbId = Number(item?.tmdb_id);
                const rawSeriesId = String(item?.series_id || '').trim();
                const openId = /^[A-Za-z0-9_-]{1,128}$/.test(rawSeriesId) ? rawSeriesId : 'resolve';
                if (!window.EmbyLinks || !window.EmbyLinks.base) return '';
                if ((openId !== 'resolve' || title || (Number.isSafeInteger(tmdbId) && tmdbId > 0)) && typeof window.EmbyLinks.openPath === 'function') {
                    return window.EmbyLinks.openPath(openId, {
                        name: title,
                        tmdb_id: Number.isSafeInteger(tmdbId) && tmdbId > 0 ? String(tmdbId) : '',
                        media_type: mediaType,
                    });
                }
                if (!title) return '';
                if (typeof window.EmbyLinks.search === 'function') {
                    return window.EmbyLinks.search(title);
                }
                const query = new URLSearchParams({ query: title }).toString();
                return window.EmbyLinks.base + '/web/index.html#!/search?' + query;
            },

            requestTmdbLink(item) {
                const tmdbId = String(item?.tmdb_id || '').trim();
                if (!/^\d{1,12}$/.test(tmdbId)) return '';
                const kind = String(item?.media_type || '').toLowerCase() === 'tv' ? 'tv' : 'movie';
                return 'https://www.themoviedb.org/' + kind + '/' + tmdbId;
            },

            requestPosterUsesLibrary(item) {
                return Boolean(this.requestEmbyLink(item));
            },

            requestPosterLink(item) {
                return this.requestEmbyLink(item) || this.tmdbRequestUrl(item);
            },

            async loadLibraryLinks(loadSeq) {
                const linkable = this.requests.filter(item =>
                    (item?.media_type === 'movie' || item?.media_type === 'tv') &&
                    Number.isSafeInteger(Number(item?.tmdb_id)) && Number(item.tmdb_id) > 0 &&
                    !this.libraryItemIds[this.requestLibraryKey(item)],
                );
                if (!linkable.length) return;
                const items = linkable.map(item => ({
                    tmdb_id: Number(item.tmdb_id),
                    media_type: item.media_type,
                    title: String(item.title || '').slice(0, 200),
                }));
                try {
                    const res = await ApiCache.fetch('/api/manage/requests/library-links?items=' + encodeURIComponent(JSON.stringify(items)));
                    const data = await res.json();
                    if (loadSeq === this.requestLoadSeq && data.status === 'success' && data.data && typeof data.data === 'object') {
                        const next = { ...this.libraryItemIds };
                        let changed = false;
                        linkable.forEach(item => {
                            const key = this.requestLibraryKey(item);
                            const resolved = String(data.data[key] || '').trim();
                            if (resolved && next[key] !== resolved) {
                                next[key] = resolved;
                                changed = true;
                            }
                        });
                        if (changed) this.libraryItemIds = next;
                    }
                } catch (e) {
                    // TMDB remains the safe fallback when Emby is temporarily unavailable.
                    console.warn('加载已入库链接失败:', e);
                }
            },

            async loadAutoStatus(loadSeq) {
                clearTimeout(this.autoStatusPollTimer);
                const automatic = this.requests.filter(item =>
                    Number(item?.status) === 1 &&
                    (!item.fbz_requests?.length || item.auto_job?.status === 'mp_subscribed') &&
                    Number(item?.tmdb_id) > 0 &&
                    ['movie', 'tv'].includes(String(item?.media_type || '').toLowerCase()),
                );
                if (!automatic.length) return;
                const pollSeq = (Number(this.autoStatusPollSeq) || 0) + 1;
                this.autoStatusPollSeq = pollSeq;
                automatic.forEach(item => {
                    if (!item.auto_status) {
                        item.auto_status = {
                            mp: { status: 'loading', label: 'MP 自动同步中', detail: '' },
                            hdhive: { status: 'queued', label: '影巢错峰队列中', detail: '1 小时缓存' },
                        };
                    }
                });
                let hasQueued = false;
                try {
                    const response = await fetch('/api/manage/requests/auto-status', {
                        method: 'POST',
                        headers: {
                            'Content-Type': 'application/json',
                            'Accept': 'application/json',
                        },
                        cache: 'no-store',
                        body: JSON.stringify({
                            items: automatic.map(item => ({
                                tmdb_id: Number(item.tmdb_id),
                                season: Number(item.season || 0),
                                media_type: String(item.media_type || ''),
                                title: String(item.title || '').slice(0, 200),
                                episodes: item.episodes ?? [],
                            })),
                        }),
                    });
                    const body = await response.json();
                    if (!response.ok || body.status !== 'success') {
                        throw new Error(body.message || body.detail || '自动下载状态同步失败');
                    }
                    if (pollSeq !== this.autoStatusPollSeq || loadSeq !== this.requestLoadSeq) return;
                    const byKey = body.data || {};
                    this.requests.forEach(item => {
                        const key = `${item.media_type}:${Number(item.tmdb_id || 0)}:${Number(item.season || 0)}`;
                        if (byKey[key]) {
                            item.auto_status = byKey[key];
                            if (byKey[key]?.hdhive?.status === 'queued') hasQueued = true;
                        }
                    });
                } catch (error) {
                    if (pollSeq !== this.autoStatusPollSeq || loadSeq !== this.requestLoadSeq) return;
                    automatic.forEach(item => {
                        if (!item.auto_status || item.auto_status?.mp?.status === 'loading') {
                            item.auto_status = {
                                mp: { status: 'error', label: 'MP 状态读取失败', detail: '稍后自动重试' },
                                hdhive: { status: 'error', label: '影巢检查失败', detail: '稍后自动重试' },
                            };
                        }
                    });
                } finally {
                    if (pollSeq === this.autoStatusPollSeq && loadSeq === this.requestLoadSeq) {
                        // When staggered HDHive probes are queued, check in-memory cache every 20s;
                        // once all items are cached, poll gently every 5 minutes (HDHive itself caches 1h).
                        this.autoStatusPollTimer = setTimeout(
                            () => this.loadAutoStatus(loadSeq),
                            hasQueued ? 20000 : 300000,
                        );
                    }
                }
            },

            autoStatusText(item, provider) {
                const state = item?.auto_status?.[provider] || {};
                return String(state.detail || '').trim()
                    ? `${state.label || '状态未知'} · ${state.detail}`
                    : (state.label || '状态待同步');
            },

            autoStatusTone(state) {
                const status = String(state?.status || '').toLowerCase();
                if (['error', 'invalid'].includes(status)) return 'text-rose-600 dark:text-rose-400';
                if (['completed', 'available'].includes(status)) return 'text-emerald-600 dark:text-emerald-400';
                if (['running', 'loading', 'queued'].includes(status)) return 'text-sky-600 dark:text-sky-400';
                if (['season_mismatch', 'unverified'].includes(status)) return 'text-amber-600 dark:text-amber-400';
                return 'text-gray-500 dark:text-gray-400';
            },

            async refreshEmbyItem(item) {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                const tmdbId = Number(item?.tmdb_id);
                const season = Number(item?.season || 0);
                if (!Number.isSafeInteger(tmdbId) || tmdbId <= 0) return;
                const key = `${tmdbId}_${season}`;
                if (this.embyRefreshBusy[key]) return;
                this.embyRefreshBusy[key] = true;
                try {
                    const response = await fetch(
                        `/api/manage/requests/${encodeURIComponent(tmdbId)}/${encodeURIComponent(season)}/refresh-emby`,
                        {
                            method: 'POST',
                            headers: {
                                'Content-Type': 'application/json',
                                'Accept': 'application/json',
                            },
                            cache: 'no-store',
                            body: JSON.stringify({
                                media_type: String(item?.media_type || '').toLowerCase(),
                            }),
                        },
                    );
                    const srvLabel = (window.EmbyLinks && window.EmbyLinks.serverLabel) || '媒体库';
                    const body = await response.json();
                    if (!response.ok || body.status !== 'success') {
                        throw new Error(body.message || `${srvLabel} 刷新失败`);
                    }
                    const data = body.data || {};
                    let message = body.message || `已刷新 ${srvLabel} 条目`;
                    if (!data.complete && data.found && Number(data.expected_count) > 0) {
                        const missing = Array.isArray(data.missing_episodes) && data.missing_episodes.length
                            ? `，缺 E${data.missing_episodes.slice(0, 8).join('/E')}${data.missing_count > 8 ? '…' : ''}`
                            : '';
                        message = `已刷新，当前 ${Number(data.present_count || 0)}/${Number(data.expected_count || 0)} 集${missing}`;
                    }
                    this.showToast(message, data.complete ? 'success' : 'info');
                    await this.loadData({ force: true });
                } catch (error) {
                    const srvLabel = (window.EmbyLinks && window.EmbyLinks.serverLabel) || '媒体库';
                    this.showToast(error?.message || `${srvLabel} 刷新失败`, 'error');
                } finally {
                    this.embyRefreshBusy[key] = false;
                }
            },

            _captureRequestAnchor() {
                const rows = Array.from(document.querySelectorAll('.pulse-list-row[data-request-key]'));
                if (!rows.length) return null;
                const visibleIndex = Math.max(0, rows.findIndex(row => row.getBoundingClientRect().bottom > 8));
                const anchor = rows[visibleIndex] || rows[0];
                return {
                    key: anchor?.dataset?.requestKey || '',
                    index: visibleIndex,
                    top: anchor ? anchor.getBoundingClientRect().top : 0,
                };
            },

            _restoreRequestAnchor(anchor) {
                if (!anchor || !this.$nextTick) return;
                this.$nextTick(() => {
                    const rows = Array.from(document.querySelectorAll('.pulse-list-row[data-request-key]'));
                    if (!rows.length) return;
                    let target = rows.find(row => row.dataset.requestKey === anchor.key);
                    if (!target) target = rows[Math.min(anchor.index, rows.length - 1)];
                    if (!target) return;
                    const delta = target.getBoundingClientRect().top - anchor.top;
                    if (Math.abs(delta) > 1) window.scrollBy(0, delta);
                });
            },

            _mergeRequestRows(nextRows) {
                const previous = new Map(this.requests.map(row => [this.requestRowKey(row), row]));
                this.requests = (Array.isArray(nextRows) ? nextRows : []).map(row => {
                    const key = this.requestRowKey(row);
                    const existing = previous.get(key);
                    if (!existing || !row || typeof row !== 'object') return row && typeof row === 'object' ? { ...row } : row;
                    Object.assign(existing, row);
                    return existing;
                });
            },

            async loadData(options = {}) {
                const background = options.background === true;
                const preferCache = options.preferCache === true;
                if (this._destroyed) return false;

                const cacheKey = this._requestCacheKey();
                if (options.force === true) this._invalidateRequestListCache();
                if (preferCache && !background) {
                    const hit = this._requestListCache[cacheKey];
                    if (hit && (Date.now() - hit.at) < 30000) {
                        this.requestTotal = hit.total;
                        this.requestCounts = { ...hit.counts };
                        this._mergeRequestRows(hit.rows);
                        this.isLoading = false;
                        this.loadError = '';
                        const seq = ++this.requestLoadSeq;
                        this._scheduleSecondaryEnrich(seq);
                        return this.loadData({ background: true });
                    }
                }

                if (this.requestInFlight && background) return false;
                if (this.requestInFlight && this.requestAbort) this.requestAbort.abort();

                const loadSeq = ++this.requestLoadSeq;
                const controller = new AbortController();
                this.requestAbort = controller;
                this.requestInFlight = true;
                const hadData = this.requests.length > 0;
                const anchor = background ? this._captureRequestAnchor() : null;
                if (!background) {
                    this.isRefreshing = true;
                    this.loadError = '';
                }
                if (!background && !hadData) this.isLoading = true;
                this.backgroundError = '';
                let applied = false;
                let needsPageReload = false;
                try {
                    const params = new URLSearchParams({
                        page: String(this.currentPage),
                        page_size: String(this.pageSize),
                        status_filter: String(this.filterStatus),
                        search: this.searchQuery.trim(),
                        sort: this.sortBy,
                    });
                    const data = await window.apiJson('/api/manage/requests?' + params.toString(), {
                        timeout: 12000,
                        retries: background ? 0 : 1,
                        silent: true,
                        cache: 'no-store',
                        signal: controller.signal,
                    });
                    if (loadSeq !== this.requestLoadSeq || this._destroyed) return false;
                    if (data.status === 'success') {
                        this.requestTotal = Number(data.total || 0);
                        this.requestCounts = {
                            all: 0, new: 0, update: 0, overdue: 0,
                            '0': 0, '1': 0, '2': 0, '3': 0, '4': 0, '7': 0, '8': 0,
                            ...(data.counts || {}),
                        };
                        const maxPage = Math.ceil(this.requestTotal / this.pageSize) || 1;
                        if (this.currentPage > maxPage) {
                            this.currentPage = maxPage;
                            needsPageReload = true;
                        } else {
                            this._mergeRequestRows(data.data);
                            const currentKeys = this.requests.map(r => this.requestRowKey(r));
                            this.selectedKeys = this.selectedKeys.filter(k => currentKeys.includes(k));
                            this.lastSuccessfulRefreshAt = new Date().toLocaleTimeString('zh-CN', { hour12: false });
                            this._requestListCache[cacheKey] = {
                                at: Date.now(),
                                total: this.requestTotal,
                                counts: { ...this.requestCounts },
                                rows: Array.isArray(data.data) ? data.data : [],
                            };
                            applied = true;
                            this._scheduleSecondaryEnrich(loadSeq);
                        }
                    } else {
                        throw new Error(data.message || '工单数据加载失败');
                    }
                } catch (e) {
                    if (loadSeq === this.requestLoadSeq && !this._destroyed && e?.name !== 'AbortError') {
                        console.error(e);
                        const message = e.message || '工单数据加载失败';
                        if (hadData) this.backgroundError = message;
                        else this.loadError = message;
                    }
                }
                finally {
                    if (loadSeq === this.requestLoadSeq) {
                        this.requestInFlight = false;
                        this.requestAbort = null;
                        this.isLoading = false;
                        this.isRefreshing = false;
                    }
                }
                if (applied && background) this._restoreRequestAnchor(anchor);
                if (needsPageReload && !this._destroyed) return this.loadData({ background: true });
                return applied;
            },

            async loadPosters(loadSeq) {
                const needPoster = this.requests.filter(r => !r.poster_path && r.tmdb_id);
                if (!needPoster.length) return;
                const ids = [...new Set(needPoster.map(r => r.tmdb_id))];
                try {
                    const res = await ApiCache.fetch('/api/manage/requests/posters?tmdb_ids=' + ids.join(','));
                    const data = await res.json();
                    if (loadSeq === this.requestLoadSeq && data.status === 'success' && data.data) {
                        this.requests.forEach(r => {
                            if (!r.poster_path && data.data[r.tmdb_id]) {
                                r.poster_path = data.data[r.tmdb_id];
                            }
                        });
                    }
                } catch (e) { console.error('封面加载失败', e); }
            },

            async loadFeedback() {
                try {
                    const res = await fetch('/api/manage/feedback');
                    const data = await res.json();
                    if (data.status === 'success') {
                        this.feedbacks = data.data;
                        const currentFeeds = this.feedbacks.map(f => f.id);
                        this.selectedFeedbacks = this.selectedFeedbacks.filter(id => currentFeeds.includes(id));
                    }
                } catch (e) { console.error('加载报错数据失败:', e); }
            },

            async feedAction(id, action) {
                this.isOperating = true;
                try {
                    const res = await fetch('/api/manage/feedback/action', {
                        method: 'POST', headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({ id: id, action: action })
                    });
                    const data = await res.json();
                    this.showToast(data.message, data.status === 'success' ? 'success' : 'error');
                    if (res.ok && data.status === 'success' && action === 'delete') {
                        this.feedbacks = this.feedbacks.filter(f => f.id !== id);
                        this.selectedFeedbacks = this.selectedFeedbacks.filter(fid => fid !== id);
                    }
                    await this.loadFeedback();
                } catch(e) { this.showToast('操作失败', 'error'); }
                finally { this.isOperating = false; }
            },

            async batchFeedAction(action) {
                if (action === 'delete') {
                    const confirmed = await this.showConfirm({ type: 'danger', title: '批量删除', message: '确认批量删除选中的报错记录吗？', confirmText: '确定删除' });
                    if (!confirmed) return;
                }
                this.isOperating = true;
                try {
                    const res = await fetch('/api/manage/feedback/batch', {
                        method: 'POST', headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({ items: this.selectedFeedbacks, action: action })
                    });
                    const data = await res.json();
                    this.showToast(data.message, data.status === 'success' ? 'success' : 'error');
                    if (res.ok && data.status === 'success') {
                        if (action === 'delete') {
                            const removed = new Set(this.selectedFeedbacks);
                            this.feedbacks = this.feedbacks.filter(f => !removed.has(f.id));
                        }
                        this.selectedFeedbacks = [];
                    }
                    await this.loadFeedback();
                } catch(e) { this.showToast('批量操作失败', 'error'); }
                finally { this.isOperating = false; }
            },

            toggleSelectAll() {
                // 🔥 只全选当前页的数据
                const currentPageKeys = this.paginatedRequests.map(i => this.requestRowKey(i));
                const allCurrentSelected = currentPageKeys.every(k => this.selectedKeys.includes(k)) && currentPageKeys.length > 0;
                if (allCurrentSelected) {
                    // 取消当前页的选择
                    this.selectedKeys = this.selectedKeys.filter(k => !currentPageKeys.includes(k));
                    if (this.selectedKeys.length === 0) this.setSelectionMode(false);
                } else {
                    // 添加当前页的选择（保留其他页已选的）
                    const newKeys = currentPageKeys.filter(k => !this.selectedKeys.includes(k));
                    this.selectedKeys = [...this.selectedKeys, ...newKeys];
                    if (this.selectedKeys.length > 0 && !this.selectionMode) this.setSelectionMode(true);
                }
            },

            toggleSelectAllFeeds() {
                if (this.selectedFeedbacks.length === this.filteredFeedbacks.length) { this.selectedFeedbacks = []; }
                else { this.selectedFeedbacks = this.filteredFeedbacks.map(f => f.id); }
            },

            _getKeysAsObjects() {
                return this.selectedKeys.map(k => {
                    const quick = String(k).match(/^quick:\d+:(\d+):(\d+)$/);
                    const parts = quick || String(k).match(/^(\d+)_(\d+)$/);
                    return { tmdb_id: parseInt(parts?.[1] || 0), season: parseInt(parts?.[2] || 0) };
                });
            },

            async batchAction(action) {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                if (action === 'delete') {
                    const confirmed = await this.showConfirm({ type: 'danger', title: '物理删除确认', message: '确认物理删除选中的求片项目吗？\n不可恢复！', confirmText: '确定删除' });
                    if (!confirmed) return;
                }

                // 乐观更新：批量修改本地status，并记录原值以便失败时立即回滚
                const statusMap = { approve: 1, manual: 4, reject: 3, finish: 2, hdhive_done: 7 };
                const newStatus = statusMap[action];
                const rollbackItems = [];
                if (newStatus !== undefined) {
                    this.selectedKeys.forEach(k => {
                        const item = this.requests.find(r => this.requestRowKey(r) === k);
                        if (item) {
                            rollbackItems.push({ item, status: item.status });
                            item.status = newStatus;
                        }
                    });
                }

                const targetObjects = this._getKeysAsObjects();
                this.isOperating = true;
                try {
                    const res = await fetch('/api/manage/requests/batch', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({ items: targetObjects, action: action })
                    });
                    const data = await res.json();
                    this.showToast(data.message, data.status === 'success' ? 'success' : 'error');
                    if (res.ok && data.status === 'success') {
                        if (action === 'delete') {
                            const deletedSet = new Set(targetObjects.map(it => `${Number(it.tmdb_id)}_${Number(it.season || 0)}`));
                            const beforeLen = this.requests.length;
                            this.requests = this.requests.filter(r => !deletedSet.has(`${Number(r.tmdb_id)}_${Number(r.season || 0)}`));
                            const removedCount = Math.max(0, beforeLen - this.requests.length);
                            if (removedCount > 0) this.requestTotal = Math.max(0, this.requestTotal - removedCount);
                        }
                        this.setSelectionMode(false);
                    } else {
                        rollbackItems.forEach(entry => { entry.item.status = entry.status; });
                    }
                    this._invalidateRequestListCache();
                    ApiCache.invalidate('/api/manage/requests');
                    await this.loadData({ force: true });
                } catch (e) {
                    rollbackItems.forEach(entry => { entry.item.status = entry.status; });
                    this.showToast('批量操作失败', 'error');
                    await this.loadData({ force: true });
                } finally { this.isOperating = false; }
            },

            async doAction(id, season, action, rejectReason = undefined) {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                // 乐观更新：先本地修改status，并记录原值以便接口失败时立即回滚
                const statusMap = { approve: 1, manual: 4, reject: 3, finish: 2, hdhive_done: 7 };
                const newStatus = statusMap[action];
                let targetItem = null;
                let prevStatus = undefined;
                if (newStatus !== undefined) {
                    targetItem = this.requests.find(r => r.tmdb_id === id && r.season === season && !r.quick_submission_id) || null;
                    if (targetItem) {
                        prevStatus = targetItem.status;
                        targetItem.status = newStatus;
                    }
                }
                this.isOperating = true;
                try {
                    const res = await fetch('/api/manage/requests/batch', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({ items: [{tmdb_id: Number(id), season: Number(season || 0)}], action, reject_reason: rejectReason })
                    });
                    const data = await res.json();
                    this.showToast(data.message, data.status === 'success' ? 'success' : 'error');
                    if (res.ok && data.status === 'success') {
                        if (action === 'delete') {
                            const targetTmdb = Number(id);
                            const targetSeason = Number(season || 0);
                            const beforeLen = this.requests.length;
                            this.requests = this.requests.filter(r => !(Number(r.tmdb_id) === targetTmdb && Number(r.season || 0) === targetSeason));
                            const removedCount = Math.max(0, beforeLen - this.requests.length);
                            if (removedCount > 0) this.requestTotal = Math.max(0, this.requestTotal - removedCount);
                            this.selectedKeys = this.selectedKeys.filter(k => !String(k).endsWith(`${targetTmdb}_${targetSeason}`) && !String(k).endsWith(`:${targetTmdb}:${targetSeason}`));
                        }
                    } else if (targetItem && prevStatus !== undefined) {
                        targetItem.status = prevStatus;
                    }
                    this._invalidateRequestListCache();
                    ApiCache.invalidate('/api/manage/requests');
                    await this.loadData({ force: true });
                } catch (e) {
                    if (targetItem && prevStatus !== undefined) targetItem.status = prevStatus;
                    this.showToast('网络请求失败', 'error');
                    await this.loadData({ force: true });
                } finally { this.isOperating = false; }
            },

            quickApprovalDisabled(item) {
                return Boolean(this.quickApprovalBusy[this.requestRowKey(item)]) ||
                    ['queued','processing','uncertain','conflict','waiting_library'].includes(item.quick_approval?.status) ||
                    ['queued','processing','hdhive_queued','mp_subscribed','subscription_managed','waiting_library'].includes(item.auto_job?.status);
            },

            requestRowKey(item) {
                if (item?.quick_submission_id) {
                    return 'quick:' + item.quick_submission_id + ':' + item.tmdb_id + ':' + item.season;
                }
                return item?.tmdb_id + '_' + item?.season;
            },

            quickApprovalLabel(item) {
                if (this.quickApprovalBusy[this.requestRowKey(item)]) return '正在提交…';
                const stateLabel = {queued:'已加入审核队列',processing:'正在核对并转存',uncertain:'转存结果待核验',conflict:'工单状态待核验',waiting_library:'已转存待入库',completed:'已入库'}[item.quick_approval?.status];
                if (stateLabel) return stateLabel;
                if (item.quick_approval?.status === 'failed') return '审核失败，重新提交';
                return item.quick_scope === 'episode' ? '审核单集并转存' : '通过审核并转存';
            },

            quickApprovalMessage(approval) {
                if (approval?.status === 'waiting_library') return '115 已转存，等待入库';
                if (approval?.status === 'failed') return '上次审核未转存：' + (approval?.message || '请核对分享文件');
                return approval?.message || '人工审核转存';
            },

            quickSubmissionState(submission) {
                const status = Number(submission?.status);
                if (submission?.quick_approval?.status === 'failed') return '上次审核未转存';
                if (status === 7 || submission?.quick_approval?.status === 'waiting_library') return '已转存，等待入库';
                if (status === 2 || submission?.quick_approval?.status === 'completed') return '已入库';
                if (['queued','processing','uncertain','conflict'].includes(submission?.quick_approval?.status)) return '转存处理中';
                return '待审批';
            },

            async monitorQuickApproval(item, initial) {
                const terminal = new Set(['waiting_library', 'completed', 'failed', 'uncertain', 'conflict']);
                let approval = initial || item.quick_approval;
                const deadline = Date.now() + 120000;
                let consecutiveErrors = 0;
                while (Date.now() < deadline) {
                    if (approval && terminal.has(approval.status)) break;
                    await new Promise(resolve => setTimeout(resolve, 1500));
                    try {
                        const params = new URLSearchParams({event_id: String(item.quick_submission_id)});
                        const state = await window.apiJson(
                            '/api/manage/requests/' + encodeURIComponent(item.tmdb_id) + '/' + encodeURIComponent(item.season || 0) + '/quick-approval-status?' + params.toString(),
                            {timeout:10000, retries:1, silent:true}
                        );
                        if (state.status !== 'success' || !state.quick_approval) throw new Error(state.message || '审核状态读取失败');
                        approval = state.quick_approval;
                        item.quick_approval = approval;
                        consecutiveErrors = 0;
                    } catch (error) {
                        consecutiveErrors += 1;
                        if (consecutiveErrors >= 3) {
                            this.showToast('状态查询暂时失败，后台仍会继续处理；稍后刷新即可', 'error');
                            break;
                        }
                    }
                }
                await this.loadData({ force: true });
                if (!approval) return;
                if (approval.status === 'waiting_library' || approval.status === 'completed') {
                    this.showToast(approval.message || '审核完成，已进入待入库流程', 'success');
                } else if (approval.status === 'failed') {
                    this.showToast('审核未转存：' + (approval.message || '请核对分享文件'), 'error');
                } else if (approval.status === 'uncertain' || approval.status === 'conflict') {
                    this.showToast(approval.message || '审核结果需人工核验，请勿重复提交', 'error');
                } else {
                    this.showToast('后台仍在处理，可保持页面打开或稍后刷新查看结果', 'success');
                }
            },

            async approveQuickImport(item) {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                if (this.quickApprovalDisabled(item)) return;
                const key = this.requestRowKey(item);
                const episodeReview = item.quick_scope === 'episode';
                const confirmed = await this.showConfirm({type:'warning', title: episodeReview ? '审核单集并转存' : '通过审核并转存',
                    message:'将使用《' + (item.title || '当前工单') + '》中保存的用户 115 分享。' + (episodeReview ? '这里只核对并转存所选单集文件。' : '转存前核对文件季集范围。') + '确认落地后更新为待入库。',
                    confirmText: episodeReview ? '确认审核单集' : '确认审核并转存'});
                if (!confirmed) return;
                this.quickApprovalBusy[key] = true;
                try {
                    const result = await window.apiJson('/api/manage/requests/' + encodeURIComponent(item.tmdb_id) + '/' + encodeURIComponent(item.season || 0) + '/quick-import-approve', {
                        method:'POST', headers:{'Content-Type':'application/json'},
                        body:JSON.stringify({event_id:item.quick_submission_id}), timeout:15000, retries:0
                    });
                    if (result.status !== 'success') throw new Error(result.detail || result.message || '审核提交失败');
                    item.quick_approval = {status:result.approval_status || 'queued', message:result.message || '审核已提交，正在核对分享文件'};
                    this.showToast('审核已提交，正在核对分享文件', 'success');
                    this.quickApprovalBusy[key] = false;
                    await this.monitorQuickApproval(item, item.quick_approval);
                } catch (error) { this.showToast(error.message || '提交失败，请刷新工单核对状态', 'error'); }
                finally { this.quickApprovalBusy[key] = false; }
            },

            formatWait(seconds) {
                const value = Math.max(0, Number(seconds) || 0);
                if (value < 60) return '刚刚';
                if (value < 3600) return `${Math.floor(value / 60)}分钟`;
                if (value < 86400) return `${Math.floor(value / 3600)}小时`;
                const days = Math.floor(value / 86400);
                const hours = Math.floor((value % 86400) / 3600);
                return hours ? `${days}天${hours}小时` : `${days}天`;
            },

            autoJobLabel(job) {
                const labels = {
                    queued: '自动接单排队中',
                    processing: '自动匹配资源中',
                    hdhive_queued: '影巢解锁转存中',
                    subscription_managed: '已交由订阅中心巡检',
                    waiting_library: '等待媒体入库',
                    mp_subscribed: 'MoviePilot 已订阅',
                    manual_required: '需要人工处理',
                    completed: '自动接单已完成',
                    cancelled: '自动接单已停止',
                    failed: '自动接单失败',
                };
                return labels[job?.status] || '自动接单处理中';
            },

            autoJobIsActive(job) {
                return ['queued', 'processing', 'mp_subscribed', 'hdhive_queued', 'waiting_library', 'manual_required'].includes(job?.status);
            },

            autoJobDescription(job) {
                if (!job) return '';
                const providerMap = {
                    moviepilot: 'MoviePilot',
                    hdhive: '影巢',
                    aiying: '爱影',
                    hhkan: '好好看',
                    tg_monitor: 'TG 频道',
                };
                const provider = providerMap[job.provider] || '自动调度';
                if (job.selected_title) {
                    const score = job.selected_score !== null && job.selected_score !== undefined ? ` · ${job.selected_score}分` : '';
                    return `${provider} · ${job.selected_title}${score}`;
                }
                if (job.status === 'manual_required') return `自动调度 · 已转人工`;
                if (job.status === 'cancelled') return `自动调度 · 管理员已接管`;
                if (job.status === 'completed') return `${provider} · 已完成入库`;
                return `${provider} · ${this.autoJobLabel(job)}`;
            },

            async retryAutoRequest(item) {
                if (!this.canManageRequests) {
                    this.showToast('无工单管理权限', 'error');
                    return;
                }
                this.isOperating = true;
                try {
                    const response = await fetch(`/api/manage/requests/${encodeURIComponent(item.tmdb_id)}/${encodeURIComponent(item.season || 0)}/auto-retry`, { method: 'POST' });
                    const data = await response.json();
                    if (!response.ok || data.status !== 'success') throw new Error(data.message || '重试失败');
                    this.showToast(data.message || '已重新加入自动接单队列', 'success');
                    await this.loadData({ force: true });
                    loadRequestAutoSummary(false);
                } catch (error) {
                    this.showToast(error.message || '自动接单重试失败', 'error');
                } finally {
                    this.isOperating = false;
                }
            },

            async openTimeline(item) {
                this.timelineModal = { open: true, loading: true, item: item, events: [] };
                try {
                    const res = await fetch(`/api/manage/requests/${encodeURIComponent(item.tmdb_id)}/${encodeURIComponent(item.season || 0)}/events`);
                    const data = await res.json();
                    if (!res.ok || data.status !== 'success') throw new Error(data.message || '加载失败');
                    this.timelineModal.events = data.data || [];
                } catch (error) {
                    this.showToast(error.message || '工单时间线加载失败', 'error');
                } finally {
                    this.timelineModal.loading = false;
                }
            },

            closeTimeline() {
                this.timelineModal.open = false;
            },

            timelineEventIcon(type) {
                const icons = {
                    submitted: 'fa-paper-plane', update_submitted: 'fa-rotate', approve: 'fa-robot',
                    request_joined: 'fa-users', auto_queued: 'fa-list-check',
                    auto_mp_subscribed: 'fa-robot', auto_resource_selected: 'fa-wand-magic-sparkles',
                    auto_manual_required: 'fa-user-gear',
                    manual: 'fa-hand', reject: 'fa-circle-xmark', finish: 'fa-circle-check',
                    hdhive_done: 'fa-cloud-arrow-down', download_started: 'fa-download',
                    auto_finish: 'fa-wand-magic-sparkles', delete: 'fa-trash-can',
                    sla_overdue: 'fa-clock'
                };
                return icons[type] || 'fa-circle-info';
            },

            timelineEventTone(type) {
                if (type === 'reject' || type === 'delete') return 'bg-red-50 text-red-500 border-red-100 dark:bg-red-500/10 dark:border-red-500/20';
                if (type === 'manual' || type === 'auto_manual_required') return 'bg-purple-50 text-purple-500 border-purple-100 dark:bg-purple-500/10 dark:border-purple-500/20';
                if (type === 'finish' || type === 'auto_finish') return 'bg-emerald-50 text-emerald-500 border-emerald-100 dark:bg-emerald-500/10 dark:border-emerald-500/20';
                if (type === 'approve' || type === 'download_started' || type === 'auto_mp_subscribed') return 'bg-amber-50 text-amber-500 border-amber-100 dark:bg-amber-500/10 dark:border-amber-500/20';
                if (type === 'auto_queued' || type === 'auto_resource_selected') return 'bg-indigo-50 text-indigo-500 border-indigo-100 dark:bg-indigo-500/10 dark:border-indigo-500/20';
                return 'bg-brand-50 text-brand-500 border-brand-100 dark:bg-brand-500/10 dark:border-brand-500/20';
            },

            timelineSourceLabel(source) {
                const srvLabel = (window.EmbyLinks && window.EmbyLinks.serverLabel) || 'Emby';
                const labels = {
                    user_web: '用户社区', user_tg_bot: 'TG 机器人', web_admin: '网页后台',
                    admin_tg_bot: 'TG 机器人', emby_webhook: `${srvLabel} Webhook`,
                    library_periodic_sync: '媒体库同步', auto_dispatcher: '自动接单', legacy: '历史数据'
                };
                return labels[source] || '系统';
            },

            // 🔔 确认删除相关方法
            async confirmDelete(tmdb_id, season) {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                const confirmed = await this.showConfirm({ type: 'danger', title: '物理删除确认', message: '物理删除将无法恢复，确定吗？', confirmText: '确定删除' });
                if (confirmed) this.doAction(tmdb_id, season, 'delete');
            },
            async confirmFeedDelete(id) {
                const confirmed = await this.showConfirm({ type: 'warning', title: '删除工单', message: '确定删除此工单记录吗？', confirmText: '确定删除' });
                if (confirmed) this.feedAction(id, 'delete');
            },
            async confirmBatchDelete() {
                return this.batchAction('delete');
            },

            openRejectModal(items) {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                this.rejectModal.items = items;
                this.rejectModal.reasonType = '未找到可用资源';
                this.rejectModal.customReason = '';
                this.rejectModal.open = true;
            },

            openBatchRejectModal() {
                this.openRejectModal(this._getKeysAsObjects());
            },

            async submitReject() {
                if (!this.canApproveRequests) {
                    this.showToast('没有工单审核与处理权限', 'error');
                    return;
                }
                let finalReason = this.rejectModal.reasonType === '其他原因...' ? this.rejectModal.customReason.trim() : this.rejectModal.reasonType;
                if (!finalReason) return this.showToast('请输入具体拒绝原因', 'error');

                this.isOperating = true;
                try {
                    const res = await fetch('/api/manage/requests/batch', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({ items: this.rejectModal.items, action: 'reject', reject_reason: finalReason })
                    });
                    const data = await res.json();
                    this.showToast(data.message, data.status === 'success' ? 'success' : 'error');
                    this.rejectModal.open = false;
                    if (data.status === 'success') this.setSelectionMode(false);
                    this._invalidateRequestListCache();
                    ApiCache.invalidate('/api/manage/requests');
                    this.loadData({ force: true });
                } finally { this.isOperating = false; }
            },

            normalizeHDHiveMediaType(item) {
                return String(item?.media_type || item?._raw?.media_type || 'tv').toLowerCase() === 'movie'
                    ? 'movie'
                    : 'tv';
            },

            safeHDHiveMediaUrl(candidate, mediaSlug = '', mediaType = 'tv') {
                const rawCandidate = String(candidate || '').trim();
                const rawSlug = String(mediaSlug || '').trim();
                let target = rawCandidate;
                if (!target && rawSlug) {
                    const cleanSlug = rawSlug.replace(/^\/+|\/+$/g, '');
                    target = cleanSlug.includes('/')
                        ? `https://re0.me/${cleanSlug}`
                        : `https://re0.me/${mediaType}/${cleanSlug}`;
                }
                if (!target) return '';
                if (!/^https?:\/\//i.test(target)) {
                    target = `https://re0.me/${target.replace(/^\/+/, '')}`;
                }
                try {
                    const parsed = new URL(target);
                    const pathMatch = parsed.pathname.match(/^\/(tv|movie)\/([A-Za-z0-9._~-]{3,256})\/?$/);
                    if (
                        parsed.protocol !== 'https:' ||
                        !['re0.me', 'www.re0.me', 'hdhive.com', 'www.hdhive.com'].includes(parsed.hostname.toLowerCase()) ||
                        parsed.username ||
                        parsed.password ||
                        (parsed.port && parsed.port !== '443') ||
                        !pathMatch ||
                        pathMatch[1] !== mediaType
                    ) {
                        return '';
                    }
                    return `https://re0.me/${pathMatch[1]}/${pathMatch[2]}`;
                } catch (_) {
                    return '';
                }
            },

            unwrapHDHiveResults(data) {
                if (Array.isArray(data?.data)) return data.data;
                if (Array.isArray(data?.data?.results)) return data.data.results;
                return [];
            },

            async openHDHivePage(item) {
                const mediaType = this.normalizeHDHiveMediaType(item);
                const direct = { ...(item?._raw || {}), ...(item || {}) };
                let mediaUrl = this.safeHDHiveMediaUrl(
                    direct.hdhive_media_url || direct.media_url,
                    direct.hdhive_media_slug || direct.media_slug,
                    mediaType
                );
                let popup = null;

                try {
                    if (!mediaUrl) {
                        popup = window.open('about:blank', '_blank');
                        if (popup) popup.opener = null;
                        await this.resolveAndPersistHDHiveLink(item, mediaType);
                        mediaUrl = this.safeHDHiveMediaUrl(
                            item.hdhive_media_url,
                            item.hdhive_media_slug,
                            mediaType
                        );
                    }

                    if (!mediaUrl) throw new Error('未找到影巢详情页');
                    if (popup) popup.location.replace(mediaUrl);
                    else window.open(mediaUrl, '_blank', 'noopener,noreferrer');
                } catch (error) {
                    if (popup) popup.close();
                    this.showToast(error?.message || '影巢详情页打开失败', 'error');
                }
            },

            async resolveAndPersistHDHiveLink(item, mediaType = 'tv', options = {}) {
                if (!item || Number(item.tmdb_id || 0) <= 0) return '';
                const key = `${item.tmdb_id}_${item.season || 0}`;
                if (this.hdhiveLinkJobs[key]) return this.hdhiveLinkJobs[key];

                const task = (async () => {
                    const params = new URLSearchParams({
                        keyword: String(item.title || ''),
                        tmdb_id: String(item.tmdb_id || 0),
                        media_type: mediaType
                    });
                    const response = await fetch(`/api/refiner/search/hdhive?${params.toString()}`, {
                        headers: { 'Accept': 'application/json' }
                    });
                    const data = await response.json();
                    if (!response.ok || data.status !== 'success') {
                        throw new Error(data.message || '影巢搜索失败');
                    }
                    const matched = this.unwrapHDHiveResults(data).find(resource =>
                        resource?.media_url || resource?.media_slug
                    );
                    if (!matched) return '';

                    item.hdhive_media_url = matched.media_url || '';
                    item.hdhive_media_slug = matched.media_slug || '';
                    await this.persistHDHiveLink(item, mediaType);
                    return item.hdhive_media_url || item.hdhive_media_slug || '';
                })();

                this.hdhiveLinkJobs[key] = task;
                try {
                    return await task;
                } catch (error) {
                    if (!options.silent) throw error;
                    return '';
                } finally {
                    delete this.hdhiveLinkJobs[key];
                }
            },

            async persistHDHiveLink(item, mediaType = 'tv') {
                const response = await fetch('/api/manage/requests/hdhive-links', {
                    method: 'POST',
                    headers: {
                        'Content-Type': 'application/json',
                        'Accept': 'application/json'
                    },
                    body: JSON.stringify({
                        tmdb_id: Number(item.tmdb_id || 0),
                        season: Number(item.season || 0),
                        media_type: mediaType,
                        media_url: item.hdhive_media_url || '',
                        media_slug: item.hdhive_media_slug || ''
                    })
                });
                const data = await response.json();
                if (!response.ok || data.status !== 'success') {
                    throw new Error(data.message || data.detail || '影巢链接保存失败');
                }
                const saved = data.data || {};
                item.hdhive_media_url = saved.media_url || item.hdhive_media_url || '';
                item.hdhive_media_slug = saved.media_slug || item.hdhive_media_slug || '';
            },

            async loadHDHiveLinks(loadSeq) {
                try {
                    const response = await fetch('/api/manage/requests/hdhive-links', {
                        headers: { 'Accept': 'application/json' },
                        cache: 'no-store'
                    });
                    const data = await response.json();
                    if (
                        !response.ok ||
                        data.status !== 'success' ||
                        loadSeq !== this.requestLoadSeq
                    ) {
                        return;
                    }

                    const links = Array.isArray(data.data) ? data.data : [];
                    const byKey = new Map(
                        links.map(link => [
                            `${link.tmdb_id}_${Number(link.season || 0)}`,
                            link
                        ])
                    );
                    this.requests.forEach(item => {
                        const saved = byKey.get(
                            `${item.tmdb_id}_${Number(item.season || 0)}`
                        );
                        if (saved) {
                            item.hdhive_media_url = saved.media_url || '';
                            item.hdhive_media_slug = saved.media_slug || '';
                        }
                    });

                    const pending = this.requests.filter(item => {
                        const key = `${item.tmdb_id}_${item.season || 0}`;
                        return Number(item.tmdb_id || 0) > 0 &&
                            !item.hdhive_media_url &&
                            !item.hdhive_media_slug &&
                            !this.hdhiveLinkAttempts[key];
                    }).slice(0, 4);
                    pending.forEach(item => {
                        this.hdhiveLinkAttempts[`${item.tmdb_id}_${item.season || 0}`] = true;
                    });
                    Promise.allSettled(pending.map(item =>
                        this.resolveAndPersistHDHiveLink(
                            item,
                            this.normalizeHDHiveMediaType(item),
                            { silent: true }
                        )
                    ));
                } catch (error) {
                    console.warn('[HDHive] persistent links unavailable', error);
                }
            },

            // 多源资源搜索相关方法（影巢 / 爱影 / 好好看 / TG 并发搜索）
            async openHDHiveSearch(item) {
                if (!this.canManageRequests) {
                    this.showToast('无工单管理权限', 'error');
                    return;
                }

                clearTimeout(this.hdhivePollTimer);
                try {
                    await fetch(`/api/manage/requests/${encodeURIComponent(item.tmdb_id)}/${encodeURIComponent(item.season || 0)}/auto-cancel`, { method: 'POST' });
                } catch (error) {
                    console.warn('停止自动接单失败，将继续打开人工选源:', error);
                }
                const mediaType = this.normalizeHDHiveMediaType(item);
                const isMovie = mediaType === 'movie';
                const targetSeason = isMovie ? 0 : (item.season || 0);
                // 若工单仍处于待审批/手动接单，清掉内存中可能残留的旧 success 锁态，允许重新提交转存
                if ([0, 4].includes(Number(item.status))) {
                    const keyPrefix = `${item.tmdb_id}_${targetSeason}_`;
                    Object.keys(this.hdhiveResourceStates).forEach(k => {
                        if (k.startsWith(keyPrefix) && this.hdhiveResourceStates[k]?.status === 'success') {
                            delete this.hdhiveResourceStates[k];
                        }
                    });
                }
                this.hdhiveModal = {
                    open: true,
                    isLoading: true,
                    isSubmitting: false,
                    targetItem: item,
                    targetTitle: item.title,
                    targetTmdbId: item.tmdb_id,
                    targetSeason: targetSeason,
                    targetMediaType: mediaType,
                    providerFilter: 'all',
                    attemptedProviders: [],
                    providerLabels: {},
                    providerCounts: {},
                    providerReasons: {},
                    results: [],
                    selectedItems: [],
                    pendingSlug: null
                };
                await this._runMultiSourceSearch(item, this.hdhiveModal);
            },

            async reloadResourceSearch() {
                const modal = this.hdhiveModal;
                if (!modal.open || modal.isLoading || modal.isSubmitting || !modal.targetItem) return;
                modal.isLoading = true;
                modal.results = [];
                modal.selectedItems = [];
                modal.attemptedProviders = [];
                modal.providerLabels = {};
                modal.providerCounts = {};
                modal.providerReasons = {};
                await this._runMultiSourceSearch(modal.targetItem, modal);
            },

            _parseEpisodeList(raw) {
                if (Array.isArray(raw)) {
                    return Array.from(new Set(raw.map(Number).filter(n => Number.isInteger(n) && n > 0)));
                }
                const text = String(raw || '').trim();
                if (!text) return [];
                const out = [];
                for (const part of text.split(/[,，\s]+/)) {
                    const m = part.match(/^(\d+)\s*[-~～]\s*(\d+)$/);
                    if (m) {
                        const a = Number(m[1]), b = Number(m[2]);
                        if (a > 0 && b >= a && (b - a) <= 200) {
                            for (let n = a; n <= b; n++) out.push(n);
                        }
                    } else {
                        const n = Number(part);
                        if (Number.isInteger(n) && n > 0) out.push(n);
                    }
                }
                return Array.from(new Set(out));
            },

            async _runMultiSourceSearch(item, modal) {
                if (this.hdhiveSearchAbort) {
                    try { this.hdhiveSearchAbort.abort(); } catch (_) {}
                }
                const controller = new AbortController();
                this.hdhiveSearchAbort = controller;
                const mediaType = modal.targetMediaType || this.normalizeHDHiveMediaType(item);
                try {
                    const res = await fetch('/api/manage/requests/resources/search', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        signal: controller.signal,
                        body: JSON.stringify({
                            mode: 'all',
                            title: item.title || '',
                            tmdb_id: Number(item.tmdb_id || 0),
                            media_type: mediaType,
                            season: modal.targetSeason,
                            episodes: this._parseEpisodeList(item.episodes),
                            limit: 20
                        })
                    });
                    const data = await res.json();
                    if (this.hdhiveModal !== modal || !modal.open) return;

                    if (!res.ok || data.status !== 'success') {
                        this.showToast(data.message || '搜索失败', 'error');
                        modal.isLoading = false;
                        return;
                    }

                    const resources = this.unwrapHDHiveResults(data);
                    modal.attemptedProviders = Array.isArray(data.attempted_providers) ? data.attempted_providers : [];
                    modal.providerLabels = data.provider_labels && typeof data.provider_labels === 'object' ? data.provider_labels : {};
                    modal.providerCounts = data.provider_counts && typeof data.provider_counts === 'object' ? data.provider_counts : {};
                    modal.providerReasons = data.provider_reasons && typeof data.provider_reasons === 'object' ? data.provider_reasons : {};

                    modal.results = resources.map((r, index) => {
                        const provider = String(r.provider || r.matched_provider || 'hdhive').trim().toLowerCase();
                        const provStyle = this._providerStyleMeta(provider, r.provider_label || modal.providerLabels[provider]);
                        const rawWebsite = r && typeof r.website === 'object' && r.website
                            ? (r.website.slug || r.website.code || r.website.name || '')
                            : (r?.website || '');
                        const rawPan = String(r.pan_type || r.panType || rawWebsite || r.drive_type || r.cloud_type || '').trim().toLowerCase();
                        const customPanLabel = String(r.pan_label || r.panLabel || '').trim();
                        const isQuark = rawPan === 'quark' || rawPan.includes('夸克') || rawPan.includes('quark');
                        const isEd2k = rawPan === 'ed2k' || rawPan.startsWith('ed2k:') || rawPan.includes('电驴') || r.resource_kind === 'ed2k' || String(r.magnet || '').trim().toLowerCase().startsWith('ed2k:');
                        const isMagnetPan = (rawPan === 'magnet' || rawPan.startsWith('magnet:') || r.resource_kind === 'magnet' || Boolean(r.magnet && !r.share_url)) && !isEd2k;
                        const is123 = rawPan === '123' || rawPan === '123pan' || rawPan.includes('123');
                        const isGuangYa = rawPan === 'guangya' || rawPan.includes('光鸭');
                        const isHHKan = provider === 'hhkan';
                        const isAiying = provider === 'aiying';
                        const isTG = provider === 'tg_monitor';

                        let panType = '115';
                        let panLabel = customPanLabel || '115网盘';
                        let panTag = '115';
                        let panToneClass = 'text-emerald-600 dark:text-emerald-400';
                        let panIconClass = 'fa-cloud';
                        let sourceBadge = provStyle.label;
                        let sourceBadgeClass = provStyle.badgeClass;

                        if (isAiying) {
                            panType = isEd2k ? 'ed2k' : '115';
                            panLabel = isEd2k ? '爱影 ED2K' : '爱影 115';
                            panTag = isEd2k ? 'ED2K' : '115';
                            panToneClass = 'text-violet-600 dark:text-violet-400';
                        } else if (isHHKan) {
                            panType = isEd2k ? 'ed2k' : 'magnet';
                            panLabel = isEd2k ? 'ED2K → 115 离线' : '磁力 → 115 离线';
                            panTag = isEd2k ? 'ED2K' : '磁力';
                            panToneClass = 'text-amber-600 dark:text-amber-400';
                            panIconClass = 'fa-magnet';
                        } else if (isTG) {
                            panType = isQuark ? 'quark' : '115';
                            panLabel = isQuark ? 'TG 夸克分享' : 'TG 115分享';
                            panTag = isQuark ? '夸克' : '115';
                            panToneClass = 'text-sky-600 dark:text-sky-400';
                            panIconClass = 'fa-paper-plane';
                        } else if (isQuark) {
                            panType = 'quark';
                            panLabel = customPanLabel || '夸克网盘';
                            panTag = '夸克';
                            panToneClass = 'text-sky-600 dark:text-sky-400';
                        } else if (isMagnetPan || isEd2k) {
                            panType = isEd2k ? 'ed2k' : 'magnet';
                            panLabel = customPanLabel || (isEd2k ? 'ED2K 离线' : '磁力离线');
                            panTag = isEd2k ? 'ED2K' : '磁力';
                            panToneClass = 'text-amber-600 dark:text-amber-400';
                            panIconClass = 'fa-magnet';
                        } else if (is123) {
                            panType = '123';
                            panLabel = customPanLabel || '123云盘';
                            panTag = '123';
                            panToneClass = 'text-indigo-600 dark:text-indigo-400';
                        } else if (isGuangYa) {
                            panType = 'guangya';
                            panLabel = customPanLabel || '光鸭云盘';
                            panTag = '光鸭';
                            panToneClass = 'text-indigo-600 dark:text-indigo-400';
                        } else if (rawPan && rawPan !== '115' && !rawPan.includes('115')) {
                            panType = rawPan;
                            panLabel = customPanLabel || rawPan;
                            panTag = customPanLabel || rawPan;
                            panToneClass = 'text-slate-600 dark:text-slate-300';
                        }

                        const uploaderObj = (r.user && typeof r.user === 'object') ? r.user : ((r.sharer && typeof r.sharer === 'object') ? r.sharer : null);
                        const uploaderName = uploaderObj
                            ? (uploaderObj.username || uploaderObj.name || uploaderObj.nickname || '')
                            : (r.channel ? '@' + String(r.channel).replace(/^@/, '') : '');

                        const labels = [];
                        if (r.fallback_used) labels.push('自动兜底');
                        if (r.is_official) labels.push('官方');
                        if (provider === 'hdhive') {
                            if (r.validate_status === 'valid') labels.push('有效');
                            if (r.is_unlocked) labels.push('已解锁');
                            else if (r.unlock_points === 0 || r.unlock_points === null || r.unlock_points === undefined) labels.push('免费');
                            else labels.push(`${r.unlock_points}积分`);
                        } else if (r.locked) {
                            if (Number(r.unlock_points || 0) > 0) labels.push(`${r.unlock_points}积分`);
                            else labels.push('需解锁');
                        } else if (isTG && r.passcode) {
                            labels.push('含提取码');
                        } else if (r.check_115_status === 'valid') {
                            labels.push('有效');
                        }
                        if (Array.isArray(r.video_resolution)) labels.push(...r.video_resolution);
                        if (Array.isArray(r.source)) labels.push(...r.source);
                        const dedupedLabels = Array.from(new Set(labels.map(v => String(v || '').trim()).filter(Boolean)));

                        return {
                            index: index,
                            ui_title: r.title || '未知资源',
                            ui_size: r.share_size || r.shareSize || '未知大小',
                            ui_site: sourceBadge,
                            provider: provider,
                            provider_label: sourceBadge,
                            source_badge: sourceBadge,
                            source_badge_class: sourceBadgeClass,
                            pan_type: panType,
                            pan_label: panLabel,
                            pan_tone_class: panToneClass,
                            pan_icon_class: panIconClass,
                            ui_seeders: r.unlock_points || 0,
                            match_score: r.is_unlocked ? 100 : (r.unlock_points === 0 || r.unlock_points === null ? 90 : 80),
                            hdhive_info: {
                                resolution: r.video_resolution || [],
                                source: r.source || [],
                                subtitle_lang: r.subtitle_language || [],
                                subtitle_type: r.subtitle_type || [],
                                remark: r.remark || '',
                                is_official: r.is_official,
                                validate_status: r.validate_status,
                                unlocked_count: r.unlocked_users_count || r.unlockedUsersCount || 0,
                                uploader: uploaderName,
                                is_unlocked: r.is_unlocked,
                                unlock_points: r.unlock_points
                            },
                            ui_labels: dedupedLabels,
                            slug: r.slug,
                            magnet: r.magnet || '',
                            magnet_id: r.magnet_id || '',
                            idx: r.idx,
                            j: r.j,
                            share_url: r.share_url || '',
                            passcode: r.passcode || '',
                            locked: Boolean(r.locked),
                            unlock_meta: r.unlock_meta && typeof r.unlock_meta === 'object' ? r.unlock_meta : null,
                            detail_url: r.detail_url || '',
                            check_115_status: r.check_115_status || '',
                            is_pack: false,
                            extracted_tags: [panTag],
                            is_hdhive: provider === 'hdhive',
                            media_url: r.media_url || '',
                            media_slug: r.media_slug || ''
                        };
                    });

                    const mediaPage = resources.find(r => (r.provider === 'hdhive' || !r.provider) && (r.media_url || r.media_slug));
                    if (mediaPage) {
                        item.hdhive_media_url = mediaPage.media_url || '';
                        item.hdhive_media_slug = mediaPage.media_slug || '';
                        // Async non-blocking persist so results render immediately
                        this.persistHDHiveLink(item, mediaType).catch(error => {
                            console.warn('[HDHive] link persistence failed', error);
                        });
                    }

                    if (this.hdhiveModal !== modal || !modal.open) return;
                    const visible = this.filteredHDHiveResults();
                    if (visible.length > 0) {
                        this.hdhiveModal.selectedItems = [visible[0].index];
                    }
                    this.refreshHDHiveResourceStates();
                } catch (e) {
                    if (e?.name === 'AbortError') return;
                    if (this.hdhiveModal !== modal || !modal.open) return;
                    this.showToast('搜索请求失败', 'error');
                } finally {
                    if (this.hdhiveSearchAbort === controller) this.hdhiveSearchAbort = null;
                    if (this.hdhiveModal === modal) modal.isLoading = false;
                }
            },

            _providerStyleMeta(providerKey, customLabel = '') {
                const key = String(providerKey || '').trim().toLowerCase();
                const map = {
                    hdhive:     { label: '影巢',     badgeClass: 'ra-source-badge ra-source-badge--hdhive', activeClass: 'ra-act-btn--solid-emerald' },
                    aiying:     { label: '爱影',     badgeClass: 'ra-source-badge ra-source-badge--aiying', activeClass: 'ra-act-btn--solid-indigo' },
                    hhkan:      { label: '好好看',   badgeClass: 'ra-source-badge ra-source-badge--hhkan',  activeClass: 'ra-act-btn--solid-amber' },
                    tg_monitor: { label: 'TG',       badgeClass: 'ra-source-badge ra-source-badge--tg',     activeClass: 'ra-act-btn--solid-blue' },
                    sidhub:     { label: 'SidHub',   badgeClass: 'ra-source-badge ra-source-badge--hdhive', activeClass: 'ra-act-btn--solid-emerald' },
                    mikan:      { label: '蜜柑计划', badgeClass: 'ra-source-badge ra-source-badge--hhkan',  activeClass: 'ra-act-btn--solid-amber' },
                    dian115:    { label: '点115',    badgeClass: 'ra-source-badge ra-source-badge--tg',     activeClass: 'ra-act-btn--solid-blue' },
                    guanying:   { label: '观影',     badgeClass: 'ra-source-badge ra-source-badge--aiying', activeClass: 'ra-act-btn--solid-indigo' },
                    wn4k:       { label: '万能4K',   badgeClass: 'ra-source-badge ra-source-badge--hdhive', activeClass: 'ra-act-btn--solid-emerald' },
                    framehdr:   { label: 'FrameHDR', badgeClass: 'ra-source-badge ra-source-badge--aiying', activeClass: 'ra-act-btn--solid-indigo' },
                    quanyibao:  { label: '全易宝',   badgeClass: 'ra-source-badge ra-source-badge--hhkan',  activeClass: 'ra-act-btn--solid-amber' },
                    juying:     { label: '聚影',     badgeClass: 'ra-source-badge ra-source-badge--tg',     activeClass: 'ra-act-btn--solid-blue' },
                    gimy:       { label: '剧迷',     badgeClass: 'ra-source-badge ra-source-badge--aiying', activeClass: 'ra-act-btn--solid-indigo' },
                };
                const base = map[key] || {
                    label: key || '未知来源',
                    badgeClass: 'ra-source-badge bg-gray-100 dark:bg-white/10 text-gray-700 dark:text-gray-200',
                    activeClass: 'ra-act-btn--solid-indigo',
                };
                const label = String(customLabel || '').trim() || base.label;
                return { ...base, key, label };
            },

            hdhiveProviderTabs() {
                const reasonText = {
                    disabled: '未启用',
                    unauthorized: '未授权',
                    auth_required: '未授权',
                    blocked: '站点拦截',
                    region_blocked: '地区受限',
                    rate_limited: '限流',
                    quota_exhausted: '额度耗尽',
                    monthly_quota_exhausted: '月度额度耗尽',
                    points_exceeded: '超积分',
                    insufficient_points: '积分不足',
                    no_match: '无匹配',
                    timeout: '超时',
                    search_failed: '检索异常',
                    error: '检索异常',
                    skipped: '已跳过',
                };
                const counts = this.hdhiveModal.providerCounts || {};
                const reasons = this.hdhiveModal.providerReasons || {};
                const labels = this.hdhiveModal.providerLabels || {};
                const attempted = Array.isArray(this.hdhiveModal.attemptedProviders) ? this.hdhiveModal.attemptedProviders : [];
                const orderedKeys = [];
                const seen = new Set();
                const pushKey = (k) => {
                    const key = String(k || '').trim().toLowerCase();
                    if (!key || seen.has(key)) return;
                    seen.add(key);
                    orderedKeys.push(key);
                };
                if (attempted.length > 0) {
                    attempted.forEach(pushKey);
                } else {
                    Object.keys(labels).forEach(pushKey);
                    Object.keys(counts).forEach(pushKey);
                    Object.keys(reasons).forEach(pushKey);
                    (this.hdhiveModal.results || []).forEach(r => pushKey(r?.provider));
                }
                return orderedKeys.map(key => {
                    const meta = this._providerStyleMeta(key, labels[key]);
                    const count = typeof counts[key] === 'number'
                        ? counts[key]
                        : (this.hdhiveModal.results || []).filter(r => r.provider === key).length;
                    const shortReason = reasonText[reasons[key]] || '';
                    return {
                        key,
                        label: meta.label,
                        activeClass: meta.activeClass,
                        count,
                        shortReason,
                        hint: shortReason ? `${meta.label}：${shortReason}` : `${meta.label}：找到 ${count} 条资源`,
                    };
                });
            },

            setHDHiveProviderFilter(providerKey) {
                this.hdhiveModal.providerFilter = providerKey || 'all';
                const visible = this.filteredHDHiveResults();
                const current = this.hdhiveModal.selectedItems[0];
                if (!visible.some(r => r.index === current)) {
                    this.hdhiveModal.selectedItems = visible.length > 0 ? [visible[0].index] : [];
                }
            },

            filteredHDHiveResults() {
                const f = this.hdhiveModal.providerFilter || 'all';
                if (f === 'all') return this.hdhiveModal.results || [];
                return (this.hdhiveModal.results || []).filter(r => r.provider === f);
            },

            closeHDHiveModal() {
                if (this.hdhiveSearchAbort) {
                    try { this.hdhiveSearchAbort.abort(); } catch (_) {}
                    this.hdhiveSearchAbort = null;
                }
                this.hdhiveModal.open = false;
                this.folderModal.open = false;
                clearTimeout(this.hdhivePollTimer);
            },

            toggleHDHiveSelection(index) {
                if (!this.hdhiveModal.isSubmitting) this.hdhiveModal.selectedItems = [index];
            },

            hdhiveResourceKey(resource, modal = this.hdhiveModal) {
                return `${modal.targetTmdbId}_${modal.targetSeason || 0}_${resource?.slug || ''}`;
            },

            hdhiveResourceState(resource) {
                return this.hdhiveResourceStates[this.hdhiveResourceKey(resource)] || null;
            },

            hdhiveFilePreview(resource) {
                return this.hdhiveFilePreviews[this.hdhiveResourceKey(resource)] || null;
            },

            formatHDHiveFileSize(bytes) {
                const n = Number(bytes || 0);
                if (!Number.isFinite(n) || n <= 0) return '';
                const units = ['B', 'KB', 'MB', 'GB', 'TB'];
                let v = n;
                let i = 0;
                while (v >= 1024 && i < units.length - 1) {
                    v /= 1024;
                    i += 1;
                }
                return `${v >= 100 || i === 0 ? Math.round(v) : v.toFixed(2)} ${units[i]}`;
            },

            async previewHDHiveFiles(resource, refresh = false) {
                if (!resource || !resource.slug) return;
                const key = this.hdhiveResourceKey(resource);
                const existing = this.hdhiveFilePreviews[key];
                if (existing && existing.status === 'loading') return;
                if (existing && !refresh && existing.status === 'ready') {
                    this.hdhiveFilePreviews[key] = { ...existing, open: !existing.open };
                    return;
                }
                this.hdhiveFilePreviews[key] = { status: 'loading', open: true, files: [], matchedMissingCount: 0, message: '' };
                try {
                    const epNums = this._parseEpisodeList(this.hdhiveModal.targetItem?.episodes);
                    const season = Number(this.hdhiveModal.targetSeason || 0);
                    const missingEpisodes = season > 0 && epNums.length > 0
                        ? epNums.map(ep => `S${String(season).padStart(2, '0')}E${String(ep).padStart(2, '0')}`)
                        : [];
                    const response = await fetch('/api/plugins/hdhive/preview-files', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                        body: JSON.stringify({ slug: resource.slug, refresh: !!refresh, missing_episodes: missingEpisodes })
                    });
                    const body = await response.json().catch(() => ({}));
                    if (!response.ok || body.status === 'error' || body.success === false) {
                        throw new Error(body.message || `HTTP ${response.status}`);
                    }
                    const files = Array.isArray(body.files) ? body.files : (Array.isArray(body.data?.files) ? body.data.files : []);
                    const matched = Number(body.matchedMissingCount ?? body.data?.matchedMissingCount ?? 0);
                    this.hdhiveFilePreviews[key] = {
                        status: 'ready',
                        open: true,
                        files,
                        matchedMissingCount: matched,
                        message: body.message || ''
                    };
                } catch (error) {
                    this.hdhiveFilePreviews[key] = {
                        status: 'error',
                        open: true,
                        files: [],
                        matchedMissingCount: 0,
                        message: error?.message || '预览文件列表失败'
                    };
                }
            },

            hdhiveResourceLocked(resource) {
                const state = this.hdhiveResourceState(resource)?.status;
                return Boolean(state && !['error', 'folder'].includes(state));
            },

            hdhiveSubmitDisabled() {
                const resource = this.hdhiveModal.results[this.hdhiveModal.selectedItems[0]];
                return !resource || this.hdhiveModal.isSubmitting || this.hdhiveResourceLocked(resource);
            },

            hdhiveSubmitLabel() {
                const resource = this.hdhiveModal.results[this.hdhiveModal.selectedItems[0]];
                if (!resource) return '请选择资源';
                const state = this.hdhiveResourceState(resource)?.status;
                if (state) {
                    return {submitting:'正在提交',queued:'已加入队列',waiting:'等待处理',running:'正在处理转存',
                        success:'已提交转存',uncertain:'结果待核验',error:'重新提交',folder:'选择转存文件夹'}[state] || '立即转存';
                }
                if (resource.provider === 'hhkan') return '提交 115 离线下载';
                if (resource.provider === 'tg_monitor') return resource.pan_type === 'quark' ? '提交夸克转存 115' : '一键转存至 115';
                if (resource.provider === 'aiying') return '提交爱影转存';
                if (resource.provider && resource.provider !== 'hdhive') {
                    if (resource.locked) return '一键解锁并转存';
                    if (resource.pan_type === 'ed2k' || resource.pan_type === 'magnet') return '提交 115 离线下载';
                    return resource.pan_type === 'quark' ? '提交夸克转存 115' : '一键转存至 115';
                }
                if (resource.pan_type === 'ed2k' || resource.pan_type === 'magnet') return '一键解锁并 115 离线';
                return resource.pan_type === 'quark' ? '一键解锁并夸克转存' : '一键解锁并转存';
            },

            hdhiveStateTone(state) {
                if (state?.status === 'success') return 'text-emerald-700 dark:text-emerald-400';
                if (state?.status === 'error') return 'text-rose-600 dark:text-rose-400';
                if (['uncertain','folder'].includes(state?.status)) return 'text-amber-700 dark:text-amber-400';
                return 'text-blue-600 dark:text-blue-400';
            },

            hdhiveStateIcon(state) {
                if (['submitting','running'].includes(state?.status)) return 'fa-spinner fa-spin';
                if (state?.status === 'success') return 'fa-circle-check';
                if (state?.status === 'error') return 'fa-circle-exclamation';
                if (['uncertain','folder'].includes(state?.status)) return 'fa-circle-info';
                return 'fa-clock';
            },

            async refreshHDHiveResourceStates() {
                clearTimeout(this.hdhivePollTimer);
                const pollSeq = ++this.hdhivePollSeq;
                const modal = this.hdhiveModal;
                if (!modal.open) return;
                const pending = modal.results.map(resource => this.hdhiveResourceKey(resource, modal))
                    .filter(key => this.hdhiveResourceStates[key]?.jobId &&
                        ['queued','waiting','running'].includes(this.hdhiveResourceStates[key].status));
                await Promise.all(pending.map(async key => {
                    const state = this.hdhiveResourceStates[key];
                    try {
                        const response = await fetch(`/api/plugins/hdhive/unlock/jobs/${encodeURIComponent(state.jobId)}`, {
                            headers:{'Accept':'application/json'}, cache:'no-store', signal:AbortSignal.timeout(10000)
                        });
                        const body = await response.json();
                        if (!response.ok || body.status !== 'success' || !body.data) throw new Error('状态暂时无法更新');
                        const job = body.data;
                        const status = String(job.status || '').toLowerCase();
                        const messages = {queued:'已加入影巢解锁队列',waiting:'排队等待处理',running:'正在解锁并转存',
                            success:'转存完成，等待媒体入库',failed:job.error_message || '解锁转存失败，请检查后重试'};
                        if (!messages[status]) throw new Error('任务状态待核验');
                        if (this.hdhiveResourceStates[key] !== state) return;
                        this.hdhiveResourceStates[key] = {...state, status:status === 'failed' ? 'error' : status, message:messages[status]};
                        if (status === 'success') this.loadData({ force: true });
                    } catch (error) {
                        if (this.hdhiveResourceStates[key] === state) {
                            this.hdhiveResourceStates[key] = {...state, message:'已提交，状态暂时无法更新；请勿重复提交'};
                        }
                    }
                }));
                if (this.hdhiveModal !== modal || !modal.open || this.hdhivePollSeq !== pollSeq) return;
                if (pending.some(key => ['queued','waiting','running'].includes(this.hdhiveResourceStates[key]?.status))) {
                    this.hdhivePollTimer = setTimeout(() => this.refreshHDHiveResourceStates(), 5000);
                }
            },

            async unlockAndTransferHDHive() {
                if (this.hdhiveSubmitDisabled()) return;
                const resource = this.hdhiveModal.results[this.hdhiveModal.selectedItems[0]];
                await this.submitHDHiveResource(resource, this.hdhiveModal);
            },

            async submitHDHiveResource(resource, modal, folderCid = null) {
                if (!this.canManageRequests || !resource || modal.isSubmitting) return;
                const key = this.hdhiveResourceKey(resource, modal);
                const previous = this.hdhiveResourceStates[key];
                if (previous && !['error','folder'].includes(previous.status)) return;
                if (!resource.slug) {
                    this.hdhiveResourceStates[key] = {status:'error', message:'资源信息不完整，请重新搜索'};
                    return;
                }
                modal.isSubmitting = true;
                this.hdhiveResourceStates[key] = {status:'submitting', message:'正在提交解锁转存请求…'};
                try {
                    const payload = {
                        slug: resource.slug,
                        source: resource.provider,
                        pan_type: resource.pan_type || resource.resource_kind || '',
                        magnet: resource.magnet || '',
                        magnet_id: resource.magnet_id || '',
                        idx: resource.idx,
                        j: resource.j,
                        share_url: resource.share_url || '',
                        passcode: resource.passcode || '',
                        locked: Boolean(resource.locked),
                        unlock_points: Number(resource.hdhive_info?.unlock_points || 0),
                        unlock_meta: resource.unlock_meta || null,
                        detail_url: resource.detail_url || '',
                        series_name: modal.targetTitle || '',
                        title: resource.ui_title || resource.title || modal.targetTitle || '',
                        media_type: modal.targetMediaType || 'tv',
                        tmdb_id: modal.targetTmdbId,
                        season: modal.targetSeason,
                        mark_request_pending: true
                    };
                    if (folderCid !== null) Object.assign(payload, {folder_id:String(folderCid), folder_cid:folderCid});
                    const response = await fetch('/api/gaps/download_hdhive', {
                        method:'POST', headers:{'Content-Type':'application/json'},
                        body:JSON.stringify(payload), signal:AbortSignal.timeout(120000)
                    });
                    const body = await response.json();
                    const data = body.data && typeof body.data === 'object' ? body.data : {};
                    if (resource.provider && resource.provider !== 'hdhive') {
                        const ok = response.ok && body.status === 'success';
                        const liveOK = ok && !body.dry_run;
                        this.hdhiveResourceStates[key] = {
                            status: ok ? (body.dry_run ? 'uncertain' : 'success') : 'error',
                            message: body.message || (ok ? '已提交转存，等待媒体入库' : '提交失败，请检查后重试')
                        };
                        if (liveOK) {
                            this._markLocalRequestWaiting(modal.targetTmdbId, modal.targetSeason);
                            this._invalidateRequestListCache();
                            ApiCache.invalidate('/api/manage/requests');
                            await this.loadData({ force: true });
                        }
                        return;
                    }
                    if (body.status === 'need_folder') {
                        this.hdhiveResourceStates[key] = {status:'folder', message:'请选择转存文件夹'};
                        if (this.hdhiveModal === modal && modal.open) this.showFolderSelect(body.folders || data.folders, resource.slug, resource, modal);
                        return;
                    }
                    const status = String(data._official_hdhive_job_status || data.official_job_status || data.status || body.status || '').toLowerCase();
                    const rawJobId = data._official_hdhive_job_id || data.official_job_id || data.job_id || data.data?.job_id || body.job_id;
                    const jobId = Number.isSafeInteger(Number(rawJobId)) && Number(rawJobId) > 0 ? Number(rawJobId) : null;
                    if (!response.ok || body.status === 'error' || ['error','failed'].includes(status)) {
                        this.hdhiveResourceStates[key] = {status:'error', message:body.message || data.message || '解锁转存失败，请检查后重试'};
                    } else if (['queued','waiting','running','processing'].includes(status) || (jobId && !['transferred','already_owned'].includes(status))) {
                        const state = status === 'processing' ? 'running' : (['queued','waiting','running'].includes(status) ? status : 'queued');
                        const message = {queued:'已加入影巢解锁队列',waiting:'排队等待处理',running:'正在解锁并转存'}[state];
                        this.hdhiveResourceStates[key] = {status:state, message:jobId ? message : message + '；请稍后查看工单状态', jobId};
                        if (this.hdhiveModal === modal && modal.open) this.refreshHDHiveResourceStates();
                    } else if (['transferred','already_owned','success','ok'].includes(status)) {
                        this.hdhiveResourceStates[key] = {status:'success', message:'转存完成，等待媒体入库'};
                        this._markLocalRequestWaiting(modal.targetTmdbId, modal.targetSeason);
                        this._invalidateRequestListCache();
                        ApiCache.invalidate('/api/manage/requests');
                        await this.loadData({ force: true });
                    } else {
                        this.hdhiveResourceStates[key] = {status:'uncertain', message:'请求已提交，结果待核验；请勿重复提交'};
                    }
                } catch (error) {
                    const timedOut = error?.name === 'TimeoutError' || error?.name === 'AbortError' || /aborted|timeout/i.test(String(error?.message || ''));
                    this.hdhiveResourceStates[key] = timedOut
                        ? {status:'running', message:'后端仍在核验 115 文件清单；请保持页面打开，勿重复提交'}
                        : {status:'uncertain', message:'提交结果暂时无法确认，请检查工单状态，勿重复提交'};
                } finally {
                    modal.isSubmitting = false;
                }
            },

            _markLocalRequestWaiting(tmdbId, season) {
                const tid = Number(tmdbId || 0);
                const ssn = Number(season || 0);
                if (tid <= 0) return;
                this.requests.forEach(item => {
                    if (Number(item?.tmdb_id) === tid && Number(item?.season || 0) === ssn && [0, 1, 4].includes(Number(item?.status))) {
                        item.status = 7;
                    }
                });
            },

            showFolderSelect(folders, slug, resource = {}, modal = this.hdhiveModal) {
                this.folderModal = {open:true, folders:folders || [], pendingSlug:slug, resource, owner:modal};
            },

            async selectFolderAndTransfer(folderCid) {
                const folder = this.folderModal;
                if (!folder.pendingSlug || !folder.owner || folder.owner !== this.hdhiveModal) return;
                folder.open = false;
                await this.submitHDHiveResource(folder.resource, folder.owner, folderCid);
                folder.pendingSlug = null;
            },

            // 🔥 追新：搜索单集功能
            episodeModal: { open: false, isLoading: false, targetItem: null, results: [], selectedItems: [] },

            async openEpisodeSearch(item) {
                if (!this.canManageRequests) {
                    this.showToast('无工单管理权限', 'error');
                    return;
                }
                // 解析集数
                const episodes = item.episodes ? item.episodes.split(',').map(e => parseInt(e)).filter(e => !isNaN(e)) : [];
                if (episodes.length === 0) {
                    this.showToast('无效的集数信息', 'error');
                    return;
                }

                this.episodeModal = {
                    open: true,
                    isLoading: true,
                    targetItem: item,
                    results: [],
                    selectedItems: []
                };

                try {
                    const res = await fetch('/api/manage/requests/search_episodes', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({
                            tmdb_id: item.tmdb_id,
                            season: item.season,
                            episodes: episodes
                        })
                    });
                    const data = await res.json();

                    if (data.status === 'success' && data.results && data.results.length > 0) {
                        this.episodeModal.results = data.results.map((r, index) => ({
                            index: index,
                            title: r.ui_title || r.title || r.name || '未知资源',
                            size: r.ui_size ? (typeof r.ui_size === 'number' ? (r.ui_size / 1024 / 1024 / 1024).toFixed(2) + ' GB' : r.ui_size) : '未知大小',
                            seeders: r.ui_seeders || r.seeders || 0,
                            episodes: r.ui_extracted_episodes || r.ui_matched_episodes || [],
                            site: r.ui_site || r.site || 'MP',
                            resolution: r.ui_resolution || '',
                            labels: r.ui_labels || [],
                            desc: r.ui_desc || '',
                            resource: r.ui_resource || '',
                            chinese_audio: r.ui_chinese_audio || false,
                            enclosure: r.enclosure || (r.org_payload ? r.org_payload.enclosure : ''),
                            description: r.ui_desc || r.description || '',
                            match_score: r.match_score || 0,
                            is_pack: r.is_pack || false,
                            org_payload: r.org_payload || r
                        }));

                        if (this.episodeModal.results.length > 0) {
                            this.episodeModal.selectedItems = [0];
                        }
                    } else {
                        this.showToast(data.message || '未找到单集资源', 'error');
                        this.episodeModal.open = false;
                    }
                } catch (e) {
                    this.showToast('搜索失败: ' + e.message, 'error');
                    this.episodeModal.open = false;
                }

                this.episodeModal.isLoading = false;
            },

            closeEpisodeModal() {
                this.episodeModal.open = false;
            },

            toggleEpisodeSelection(index) {
                const idx = this.episodeModal.selectedItems.indexOf(index);
                if (idx > -1) {
                    this.episodeModal.selectedItems.splice(idx, 1);
                } else {
                    this.episodeModal.selectedItems.push(index);
                }
            },

            async downloadSelectedEpisodes() {
                if (!this.canManageRequests) {
                    this.showToast('无工单管理权限', 'error');
                    return;
                }
                if (this.episodeModal.selectedItems.length === 0) return;

                const selectedItem = this.episodeModal.results[this.episodeModal.selectedItems[0]];
                const item = this.episodeModal.targetItem;

                this.episodeModal.isLoading = true;

                try {
                    const res = await fetch('/api/manage/requests/download_episodes', {
                        method: 'POST',
                        headers: { 'Content-Type': 'application/json' },
                        body: JSON.stringify({
                            series_id: item.series_id || '',
                            series_name: item.title ? item.title.split(' 第')[0] : '',
                            tmdb_id: item.tmdb_id,
                            season: item.season,
                            episodes: item.episodes ? item.episodes.split(',').map(e => parseInt(e)) : [],
                            torrent_info: selectedItem.org_payload || selectedItem
                        })
                    });
                    const data = await res.json();

                    if (data.status === 'success') {
                        this.showToast('✅ 已推送下载，等待入库...', 'success');
                        this.closeEpisodeModal();
                        ApiCache.invalidate('/api/manage/requests');
                        this.loadData();
                    } else {
                        this.showToast(data.message || '下载失败', 'error');
                    }
                } catch (e) {
                    this.showToast('下载失败: ' + e.message, 'error');
                }

                this.episodeModal.isLoading = false;
            }
            };
        });
    });
