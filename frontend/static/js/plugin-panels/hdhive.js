(function () {
    'use strict';

    const state = {
        dashboard: null,
        activeTab: 'overview',
        pollTimer: null,
        refreshPolls: 0
    };
    let noticeTimer = null;

    const esc = value => String(value ?? '').replace(/[&<>'"]/g, char => ({
        '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;'
    })[char]);

    const accountCheckinOptions = [
        { value: 'off', label: '关闭自动签到', icon: 'fa-ban' },
        { value: 'normal', label: '普通签到', icon: 'fa-calendar-check' },
        { value: 'gambler', label: '赌狗模式', icon: 'fa-dice' }
    ];

    function customSelectMarkup(id, value, options, extraData = '') {
        const selected = options.find(option => String(option.value) === String(value)) || options[0];
        return `<div class="hdhive-select" data-hdhive-select data-select-id="${esc(id)}" ${extraData}>
            <input id="${esc(id)}" type="hidden" value="${esc(selected.value)}">
            <button type="button" class="hdhive-select-trigger" data-hdhive-select-trigger aria-haspopup="listbox" aria-expanded="false">
                <span data-hdhive-select-label>${esc(selected.label)}</span><i class="fa-solid fa-chevron-down hdhive-select-trigger-icon"></i>
            </button>
            <div class="hdhive-select-menu" role="listbox">${options.map(option => `
                <button type="button" class="hdhive-select-option ${String(option.value) === String(selected.value) ? 'active' : ''}" data-hdhive-select-option data-value="${esc(option.value)}" data-label="${esc(option.label)}" aria-selected="${String(option.value) === String(selected.value)}">
                    <i class="fa-solid ${esc(option.icon)}"></i><span>${esc(option.label)}</span>
                </button>`).join('')}
            </div>
        </div>`;
    }

    function closeCustomSelect(wrapper) {
        if (!wrapper) return;
        wrapper.classList.remove('open', 'open-up');
        wrapper.querySelector('[data-hdhive-select-trigger]')?.setAttribute('aria-expanded', 'false');
    }

    function closeAllCustomSelects(except = null) {
        document.querySelectorAll('#hdhive-panel-modal .hdhive-select.open').forEach(wrapper => {
            if (wrapper !== except) closeCustomSelect(wrapper);
        });
    }

    function setCustomSelectValue(id, value) {
        const input = document.getElementById(id);
        const wrapper = input?.closest('.hdhive-select');
        if (!input || !wrapper) return;
        const targetValue = String(value);
        const options = [...wrapper.querySelectorAll('[data-hdhive-select-option]')];
        const selected = options.find(option => option.dataset.value === targetValue) || options[0];
        if (!selected) return;
        input.value = selected.dataset.value;
        const label = wrapper.querySelector('[data-hdhive-select-label]');
        if (label) label.textContent = selected.dataset.label || selected.textContent.trim();
        options.forEach(option => {
            const active = option === selected;
            option.classList.toggle('active', active);
            option.setAttribute('aria-selected', String(active));
        });
    }

    function toggleCustomSelect(wrapper) {
        const willOpen = !wrapper.classList.contains('open');
        closeAllCustomSelects(wrapper);
        if (!willOpen) {
            closeCustomSelect(wrapper);
            return;
        }
        wrapper.classList.add('open');
        wrapper.querySelector('[data-hdhive-select-trigger]')?.setAttribute('aria-expanded', 'true');
        const triggerRect = wrapper.querySelector('[data-hdhive-select-trigger]')?.getBoundingClientRect();
        const menu = wrapper.querySelector('.hdhive-select-menu');
        if (triggerRect && menu) {
            const viewport = window.visualViewport;
            const viewportTop = viewport?.offsetTop || 0;
            const viewportBottom = viewportTop + (viewport?.height || window.innerHeight);
            const availableBelow = viewportBottom - triggerRect.bottom;
            const availableAbove = triggerRect.top - viewportTop;
            const needed = Math.min(menu.scrollHeight || 180, 220) + 16;
            wrapper.classList.toggle('open-up', availableBelow < needed && availableAbove > needed);
        }
    }

    let viewportSyncFrame = null;

    function syncHDHiveVisibleViewport() {
        if (viewportSyncFrame) cancelAnimationFrame(viewportSyncFrame);
        viewportSyncFrame = requestAnimationFrame(() => {
            viewportSyncFrame = null;
            const modal = document.getElementById('hdhive-panel-modal');
            if (!modal) return;
            const viewport = window.visualViewport;
            const height = Math.max(1, Math.floor(viewport?.height || document.documentElement.clientHeight || window.innerHeight));
            const top = Math.max(0, Math.floor(viewport?.offsetTop || 0));
            modal.style.setProperty('--hdhive-visible-height', `${height}px`);
            modal.style.setProperty('--hdhive-visible-top', `${top}px`);
        });
    }

    window.addEventListener('resize', syncHDHiveVisibleViewport, { passive: true });
    window.addEventListener('orientationchange', syncHDHiveVisibleViewport, { passive: true });
    window.visualViewport?.addEventListener('resize', syncHDHiveVisibleViewport, { passive: true });
    window.visualViewport?.addEventListener('scroll', syncHDHiveVisibleViewport, { passive: true });

    document.addEventListener('click', event => {
        const target = event.target;
        if (!(target instanceof Element)) return;
        const option = target.closest('#hdhive-panel-modal [data-hdhive-select-option]');
        if (option) {
            event.preventDefault();
            const wrapper = option.closest('.hdhive-select');
            const input = wrapper?.querySelector('input[type="hidden"]');
            if (!wrapper || !input) return;
            setCustomSelectValue(input.id, option.dataset.value);
            closeCustomSelect(wrapper);
            const accountId = Number(wrapper.dataset.accountId || 0);
            if (accountId) hdhiveSaveAccountOptions(accountId, input.value);
            return;
        }
        const trigger = target.closest('#hdhive-panel-modal [data-hdhive-select-trigger]');
        if (trigger) {
            event.preventDefault();
            toggleCustomSelect(trigger.closest('.hdhive-select'));
            return;
        }
        if (!target.closest('#hdhive-panel-modal .hdhive-select')) closeAllCustomSelects();
    });

    document.addEventListener('keydown', event => {
        if (event.key !== 'Escape') return;
        const openSelect = document.querySelector('#hdhive-panel-modal .hdhive-select.open');
        if (openSelect) {
            closeAllCustomSelects();
            return;
        }
        const modal = document.getElementById('hdhive-panel-modal');
        if (modal && !modal.classList.contains('hidden')) closeHDHivePanel();
    });

    function hdhiveHideNotice() {
        clearTimeout(noticeTimer);
        noticeTimer = null;
        document.getElementById('hdhive-panel-notice')?.classList.add('hidden');
    }

    function showPanelNotice(type, title, message) {
        const notice = document.getElementById('hdhive-panel-notice');
        if (!notice) return false;
        const normalizedType = ['success', 'error', 'warning'].includes(type) ? type : 'warning';
        notice.dataset.type = normalizedType;
        const icons = { success: 'fa-circle-check', error: 'fa-circle-xmark', warning: 'fa-triangle-exclamation' };
        const icon = notice.querySelector('[data-notice-icon]');
        if (icon) icon.className = `fa-solid ${icons[normalizedType]}`;
        notice.querySelector('[data-notice-title]').textContent = title || '操作提示';
        notice.querySelector('[data-notice-message]').textContent = message || '';
        notice.classList.remove('hidden');
        clearTimeout(noticeTimer);
        noticeTimer = setTimeout(hdhiveHideNotice, normalizedType === 'error' ? 8000 : 6000);
        return true;
    }

    function toast(type, title, message) {
        const modal = document.getElementById('hdhive-panel-modal');
        const panelVisible = modal && !modal.classList.contains('hidden');
        if (panelVisible && showPanelNotice(type, title, message)) return;
        if (typeof window.showToast === 'function') window.showToast(type, title, message);
    }

    function isOk(body) {
        return Boolean(body && (body.status === 'success' || body.success === true));
    }

    async function request(url, options = {}) {
        const response = await fetch(url, options);
        let body;
        try { body = await response.json(); } catch (_) { body = {}; }
        if (!response.ok || body.status === 'error' || body.success === false) {
            throw new Error(errorMessage(body) || `HTTP ${response.status}`);
        }
        return body;
    }

    function errorMessage(value) {
        if (typeof value === 'string') return value.trim();
        if (Array.isArray(value)) {
            return value.map(errorMessage).filter(Boolean).join('；');
        }
        if (value && typeof value === 'object') {
            for (const key of ['message', 'msg', 'detail', 'error']) {
                const text = errorMessage(value[key]);
                if (text) return text;
            }
        }
        return '';
    }

    function accountName(account) {
        return account.nickname || account.account_hint || `影巢账号 ${account.id}`;
    }

    function profileMeta(account) {
        const profileData = account?.snapshots?.profile?.data || {};
        return profileData.user_meta && typeof profileData.user_meta === 'object'
            ? profileData.user_meta
            : profileData;
    }

    function apiQuotaRemaining(account) {
        const profileData = account?.snapshots?.profile?.data || {};
        const quota = account?.snapshots?.quota?.data || {};
        const vip = account?.snapshots?.vip?.data || {};
        if (profileData.weekly_free_quota_unlimited || vip.unlimited) return '无限';
        const remaining = profileData.weekly_free_quota_remaining
            ?? vip.remaining
            ?? quota.remaining
            ?? quota.endpoint_remaining
            ?? quota.daily_remaining;
        return remaining ?? '-';
    }

    function formatAge(timestamp) {
        if (!timestamp) return '尚未更新';
        const seconds = Math.max(0, Math.floor(Date.now() / 1000 - Number(timestamp)));
        if (seconds < 60) return '刚刚更新';
        if (seconds < 3600) return `${Math.floor(seconds / 60)} 分钟前`;
        if (seconds < 86400) return `${Math.floor(seconds / 3600)} 小时前`;
        return `${Math.floor(seconds / 86400)} 天前`;
    }

    function formatExpiry(timestamp) {
        if (!timestamp) return '授权有效期未知';
        const seconds = Number(timestamp) - Date.now() / 1000;
        if (seconds <= 0) return '授权已到期';
        if (seconds < 86400) return `授权剩余 ${Math.max(1, Math.ceil(seconds / 3600))} 小时`;
        return `授权剩余 ${Math.ceil(seconds / 86400)} 天`;
    }

    function formatSymediaTime(value) {
        if (value == null || value === '') return '';
        const seconds = Number(value);
        const date = new Date(Number.isFinite(seconds) ? seconds * 1000 : value);
        return Number.isNaN(date.getTime()) ? '' : date.toLocaleString('zh-CN', { timeZone: 'Asia/Shanghai', hour12: false });
    }

    function formatNextCheckin(timestamp, enabled, authorized) {
        if (!enabled) return '已关闭自动签到';
        if (!authorized) return '等待重新授权';
        if (!timestamp) return '等待生成签到计划';
        const target = new Date(Number(timestamp) * 1000);
        if (Number.isNaN(target.getTime())) return '等待生成签到计划';
        const now = new Date();
        const timeText = target.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit', hour12: false });
        const dayKey = value => `${value.getFullYear()}-${value.getMonth()}-${value.getDate()}`;
        const tomorrow = new Date(now.getFullYear(), now.getMonth(), now.getDate() + 1);
        if (target.getTime() <= now.getTime()) return `今日 ${timeText} · 等待执行`;
        if (dayKey(target) === dayKey(now)) return `今天 ${timeText}`;
        if (dayKey(target) === dayKey(tomorrow)) return `明天 ${timeText}`;
        return target.toLocaleString('zh-CN', { month: 'numeric', day: 'numeric', hour: '2-digit', minute: '2-digit', hour12: false });
    }

    function statusBadge(status) {
        const map = {
            scheduled: ['等待签到', 'bg-blue-50 text-blue-600 dark:bg-blue-500/10 dark:text-blue-400'],
            running: ['执行中', 'bg-amber-50 text-amber-600 dark:bg-amber-500/10 dark:text-amber-400'],
            success: ['成功', 'bg-emerald-50 text-emerald-600 dark:bg-emerald-500/10 dark:text-emerald-400'],
            already: ['已签到', 'bg-gray-100 text-gray-500 dark:bg-white/5 dark:text-gray-400'],
            failed: ['失败', 'bg-red-50 text-red-600 dark:bg-red-500/10 dark:text-red-400'],
            queued: ['排队中', 'bg-blue-50 text-blue-600 dark:bg-blue-500/10 dark:text-blue-400'],
            waiting: ['限速等待', 'bg-amber-50 text-amber-600 dark:bg-amber-500/10 dark:text-amber-400'],
            blocked: ['已阻止', 'bg-purple-50 text-purple-600 dark:bg-purple-500/10 dark:text-purple-400']
        };
        const item = map[status] || [status || '未知', 'bg-gray-100 text-gray-500 dark:bg-white/5 dark:text-gray-400'];
        return `<span class="px-2 py-1 rounded-lg text-[9px] font-black ${item[1]}">${esc(item[0])}</span>`;
    }

    function cmsQuotaText(cms) {
        if (!cms) return '-';
        if (cms.weekly_free_quota_unlimited) return '无限';
        const remaining = cms.weekly_free_quota_remaining;
        const total = cms.weekly_free_quota;
        if (remaining == null) return total == null ? null : '每周 ' + total;
        return total == null ? '剩余 ' + remaining : remaining + ' / ' + total;
    }

    function cmsAccountName(cms) {
        return cms?.nickname || cms?.username || 'RE0 账号';
    }

    function hdhiveSourceLabel(data, account) {
        const raw = data?.account_source || account?.source || 'fbz';
        const source = raw === 'cms' ? 'fbz' : raw;
        if (source === 'symedia') return 'Symedia';
        if (source === 'direct' || source === 're0') return '本地直连';
        return 'FBZ 插件';
    }

    function hdhiveVIPText(account) {
        if (account.is_forever_vip === true) return '永久 VIP';
        if (account.is_vip === true) return 'VIP';
        if (account.is_vip === false || account.source === 'fbz' || account.source === 'cms') return '普通用户';
        return null;
    }

    function hdhiveAccountMetrics(account, includeLevel) {
        const metrics = [
            ['可用积分', account.points, 'text-amber-500'],
            ['累计签到', account.signin_days_total == null ? null : account.signin_days_total + ' 天', 'text-emerald-500'],
            ['每周免费额度', cmsQuotaText(account), 'text-blue-500']
        ];
        if (includeLevel) metrics.push(['账号等级', account.level, 'text-purple-500']);
        const legacySymedia = account.source === 'symedia' && !account.symedia_internal_enabled;
        const visible = metrics.filter(([, value]) => !legacySymedia || value != null);
        const rows = visible.map(([label, value, color]) => `
            <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3 text-center">
                <div class="text-[9px] text-gray-400">${label}</div>
                <div class="text-[13px] font-black ${color} truncate">${esc(value ?? '暂无数据')}</div>
            </div>`).join('');
        const note = legacySymedia && visible.length < metrics.length
            ? '<p class="mt-3 text-[11px] text-gray-500 dark:text-gray-400">由 Symedia 托管，Open API 暂未提供部分积分、签到或额度明细。</p>'
            : '';
        return '<div class="grid grid-cols-2 sm:grid-cols-4 gap-2 mt-4">' + rows + '</div>' + note;
    }

    function hdhiveTodayCheckin(account, successToday = 0) {
        if (account.checked_in_today === true || (account.source === 'direct' && successToday)) return '已签到';
        if (account.checked_in_today === false || account.source === 'fbz' || account.source === 'cms') return '尚未签到';
        return '暂无签到状态';
    }

    function renderSummary(data) {
        const accounts = data.account_source === 'direct' ? [] : (data.accounts || []);
        const primary = accounts.find(item => item.is_primary) || accounts[0];
        const cms = data.cms_account || null;
        const pending = (data.unlock_jobs || []).filter(item => ['queued', 'waiting', 'running'].includes(item.status)).length;
        const successToday = (data.checkins || []).filter(item => {
            const today = new Date().toLocaleDateString('sv-SE');
            return item.checkin_date === today && ['success', 'already'].includes(item.status);
        }).length;
        const cards = [
            ['fa-users', 'text-blue-500', '账号', cms ? 1 : accounts.length],
            ['fa-star', 'text-amber-500', '主账号', (cms || primary) ? 1 : 0],
            ['fa-calendar-check', 'text-emerald-500', '今日签到', cms ? hdhiveTodayCheckin(cms, successToday) : successToday],
            ['fa-list-check', 'text-purple-500', '等待任务', pending]
        ];
        document.getElementById('hdhive-summary-cards').innerHTML = cards.map(card => `
            <div class="bg-white dark:bg-[#2C2C2E] rounded-2xl border border-gray-100 dark:border-white/5 p-4">
                <div class="flex items-center justify-between"><span class="text-[10px] font-bold text-gray-400">${card[2]}</span><i class="fa-solid ${card[0]} ${card[1]}"></i></div>
                <div class="mt-2 text-2xl font-black text-gray-800 dark:text-gray-100">${card[3]}</div>
            </div>`).join('');

        const primaryEl = document.getElementById('hdhive-primary-summary');
        const usageEl = document.getElementById('hdhive-usage-summary');
        const cacheTimeEl = document.getElementById('hdhive-cache-time');

        if (cms) {
            const vipText = hdhiveVIPText(cms);
            const vipBadge = vipText && vipText !== '普通用户' ? '<span class="px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-500/20 text-amber-600 text-[8px] font-black shrink-0">' + vipText + '</span>' : '';
            const blockedBadge = cms.is_blocked ? '<span class="px-1.5 py-0.5 rounded bg-red-100 dark:bg-red-500/20 text-red-600 text-[8px] font-black shrink-0">已封禁</span>' : '';
            const username = cms.username ? `@${esc(cms.username)}` : hdhiveSourceLabel(data, cms);
            const expiry = cms.symedia_internal_enabled ? formatSymediaTime(cms.refresh_expires_at) : '';
            primaryEl.innerHTML = `
                <div class="flex items-center gap-3">
                    <div class="w-10 h-10 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-500 flex items-center justify-center font-black">${esc(String(cmsAccountName(cms)).slice(0, 1).toUpperCase())}</div>
                    <div class="min-w-0 flex-1">
                        <div class="flex items-center gap-2 min-w-0"><div class="text-[13px] font-black text-gray-800 dark:text-gray-100 truncate">${esc(cmsAccountName(cms))}</div>${vipBadge}${blockedBadge}</div>
                        <div class="text-[10px] text-gray-400 truncate">${username} · ${cms.authorized ? '已授权' : '未授权或需重新授权'}</div>
                    </div>
                </div>
                ${expiry ? `<p class="mt-2 text-[10px] text-gray-400">授权到期时间 ${esc(expiry)}（北京时间）</p>` : ''}
                ${hdhiveAccountMetrics(cms, false)}
                ${cms.symedia_internal_warning ? `<p class="mt-2 text-[11px] text-amber-600 dark:text-amber-400">${esc(cms.symedia_internal_warning)}</p>` : ''}`;
            cacheTimeEl.textContent = cms.fetched_at ? formatAge(cms.fetched_at) : hdhiveSourceLabel(data, cms) + ' 实时';
            usageEl.innerHTML = `<div class="grid grid-cols-3 gap-2 text-center">
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3"><div class="text-[9px] text-gray-400">账号等级</div><div class="text-[13px] font-black text-purple-500 truncate">${esc(cms.level ?? '暂无数据')}</div></div>
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3"><div class="text-[9px] text-gray-400">分享次数</div><div class="text-[13px] font-black text-blue-500">${esc(cms.share_num ?? '暂无数据')}</div></div>
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3"><div class="text-[9px] text-gray-400">会员权益</div><div class="text-[13px] font-black text-amber-500">${vipText ?? '暂无数据'}</div></div>
            </div>`;
            return;
        }

        if (!primary) {
            const hint = data.account_source === 'direct' ? '请在“设置”中填写原生影巢凭据' : '请在“账号”中检查影巢授权';
            primaryEl.innerHTML = '<div class="py-5 text-center"><i class="fa-solid fa-link-slash text-2xl opacity-30 block mb-2"></i>' + hint + '</div>';
            usageEl.textContent = '等待账号数据';
            cacheTimeEl.textContent = '';
            return;
        }
        const profile = primary.snapshots?.profile || { data: {} };
        const meta = profileMeta(primary);
        primaryEl.innerHTML = `
            <div class="flex items-center gap-3">
                <div class="w-10 h-10 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-500 flex items-center justify-center"><i class="fa-solid fa-user"></i></div>
                <div class="min-w-0"><div class="text-[13px] font-black text-gray-800 dark:text-gray-100 truncate">${esc(accountName(primary))}</div><div class="text-[10px] text-gray-400">${primary.authorized ? 'OAuth 已授权' : '需要重新授权'}</div></div>
            </div>
            <div class="grid grid-cols-3 gap-2 mt-4 text-center">
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2"><div class="text-[9px] text-gray-400">积分</div><div class="text-[13px] font-black text-amber-500">${esc(meta.points ?? '-')}</div></div>
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2"><div class="text-[9px] text-gray-400">累计签到</div><div class="text-[13px] font-black text-emerald-500">${esc(meta.signin_days_total ?? '-')}</div></div>
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2"><div class="text-[9px] text-gray-400">API 配额</div><div class="text-[13px] font-black text-blue-500">${esc(apiQuotaRemaining(primary))}</div></div>
            </div>
            <div class="mt-3 flex items-center gap-2 rounded-xl border border-emerald-100/80 dark:border-emerald-500/15 bg-emerald-50/50 dark:bg-emerald-500/5 px-3 py-2.5">
                <i class="fa-regular fa-clock text-emerald-500 text-[11px]"></i><span class="text-[9px] text-gray-400">下次自动签到</span><strong class="ml-auto text-[10px] text-emerald-600 dark:text-emerald-400">${esc(formatNextCheckin(primary.next_checkin_at, primary.checkin_enabled, primary.authorized))}</strong>
            </div>`;
        cacheTimeEl.textContent = formatAge(profile.fetched_at);

        const usage = primary.snapshots?.usage?.data || {};
        usageEl.innerHTML = `<div class="grid grid-cols-3 gap-2 text-center">
            <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3"><div class="text-[9px] text-gray-400">总调用</div><div class="text-lg font-black text-blue-500">${esc(usage.total_calls ?? 0)}</div></div>
            <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3"><div class="text-[9px] text-gray-400">成功</div><div class="text-lg font-black text-emerald-500">${esc(usage.success_calls ?? 0)}</div></div>
            <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-3"><div class="text-[9px] text-gray-400">失败</div><div class="text-lg font-black text-red-500">${esc(usage.failed_calls ?? 0)}</div></div>
        </div>`;
    }

    function renderCmsAccountCard(cms, data) {
        const sourceLabel = hdhiveSourceLabel({ account_source: cms.source }, cms);
        const username = cms.username ? `@${esc(cms.username)}` : esc(sourceLabel);
        const vipText = hdhiveVIPText(cms);
        const mode = data.settings?.checkin_mode === 'gambler' ? 'gambler' : 'normal';
        const canCheckin = cms.authorized && (cms.source === 'fbz' || cms.source === 'direct' || cms.symedia_checkin_available);
        const badges = [
            vipText ? '<span class="px-2 py-0.5 rounded-lg bg-amber-100 dark:bg-amber-500/20 text-amber-600 text-[9px] font-black">' + vipText + '</span>' : '',
            cms.authorized ? '<span class="px-2 py-0.5 rounded-lg bg-emerald-100 dark:bg-emerald-500/20 text-emerald-600 text-[9px] font-black">已授权</span>'
                : '<span class="px-2 py-0.5 rounded-lg bg-red-100 dark:bg-red-500/20 text-red-600 text-[9px] font-black">未授权或需重新授权</span>'
        ].join('');
        const detailRows = [
            ['分享次数', cms.share_num == null ? null : cms.share_num + ' 次'],
            ['今日签到', cms.source === 'symedia' && cms.checked_in_today == null ? null : hdhiveTodayCheckin(cms)],
            ['账号状态', cms.is_blocked === true ? '已封禁' : null],
            ['VIP 到期时间', cms.vip_expiration_date]
        ].filter(([, value]) => value != null).map(row => `<div class="flex items-center justify-between gap-3 rounded-xl bg-gray-50 dark:bg-black/20 px-3 py-2.5"><span class="text-[10px] font-bold text-gray-400">${row[0]}</span><span class="text-[11px] font-black text-gray-700 dark:text-gray-200">${esc(row[1])}</span></div>`).join('');
        return `<article class="lg:col-span-2 bg-white dark:bg-[#2C2C2E] rounded-2xl border hdhive-cms-card p-4 sm:p-5">
            <div class="flex flex-wrap items-start gap-3">
                <div class="w-12 h-12 rounded-2xl bg-gradient-to-br from-emerald-500 to-teal-500 text-white flex items-center justify-center text-[18px] font-black shrink-0 shadow-md shadow-emerald-500/20">${esc(String(cmsAccountName(cms)).slice(0, 1).toUpperCase())}</div>
                <div class="min-w-0 flex-1">
                    <div class="flex flex-wrap items-center gap-2"><h5 class="text-[14px] font-black text-gray-800 dark:text-gray-100 truncate">${esc(cmsAccountName(cms))}</h5><span class="px-2 py-0.5 rounded-lg bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 text-[9px] font-black">${esc(sourceLabel)} / RE0 账号</span>${badges}</div>
                    <p class="text-[10px] text-gray-400 mt-1 truncate">${username}</p>
                </div>
                ${canCheckin ? `<button data-hdhive-checkin-button="primary" onclick="hdhiveCheckinAccount('primary', '${mode}')" class="hdhive-secondary-btn"><i class="fa-solid fa-calendar-check mr-1"></i><span>立即签到</span></button>` : ''}
                <button onclick="hdhiveRefreshAll()" class="px-3 py-2 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 text-[11px] font-bold"><i class="fa-solid fa-rotate mr-1"></i>刷新账号信息</button>
            </div>
            ${hdhiveAccountMetrics(cms, true)}
            <div class="grid grid-cols-1 sm:grid-cols-2 gap-2 mt-3">${detailRows}</div>
            <p class="mt-3 text-[10px] text-gray-400 leading-relaxed"><i class="fa-solid fa-circle-info mr-1"></i>更新账号凭据请前往 ${cms.source === 'direct' ? '影巢资源中心 → 设置' : cms.source === 'symedia' ? 'Symedia → 插件 → HDHive 配置' : 'FBZ → 插件中心 → HDHive (RE:0)'}。</p>
        </article>`;
    }

    function renderAccounts(accounts, data = {}) {
        const list = document.getElementById('hdhive-account-list');
        const cms = data.cms_account || null;
        const cmsError = data.cms_account_error || '';
        const addBtn = document.getElementById('hdhive-add-account-btn');
        const subtitle = document.getElementById('hdhive-account-subtitle');
        const direct = data.account_source === 'direct';
        if (direct) accounts = [];
        if (addBtn) {
            addBtn.style.display = (cms && !direct) ? 'none' : '';
            addBtn.innerHTML = direct
                ? '<i class="fa-solid fa-key mr-1.5"></i>OAuth 授权 / 重新授权'
                : '<i class="fa-solid fa-user-plus mr-1.5"></i>添加账号';
        }
        if (subtitle) subtitle.textContent = direct ? '原生 RE0 凭据在“解锁设置”中配置，支持标准 OAuth 2.0 一键授权与自动续期。' : cms
            ? (data.account_source === 'symedia'
                ? '影巢（RE0）账号由 Symedia 统一授权与托管，此处直接复用，无需重复绑定。'
                : '影巢（RE0）账号由 FBZ 插件统一授权与托管，此处直接复用，无需重复绑定。')
            : '主账号用于搜索、解锁和转存，其他账号可以独立签到。';
        let html = '';
        if (cms) {
            html += renderCmsAccountCard(cms, data);
            const legacyAuthorized = accounts.filter(account => account.authorized);
            if (legacyAuthorized.length) {
                html += legacyAuthorized.map(account => renderLocalAccountCard(account)).join('');
            }
            list.innerHTML = html;
            return;
        }
        if (cmsError) {
            html += `<div class="lg:col-span-2 rounded-2xl border border-red-100 dark:border-red-500/20 hdhive-error-banner p-4 text-[11px] font-bold text-red-600 dark:text-red-400"><i class="fa-solid fa-triangle-exclamation mr-1.5"></i>${esc(hdhiveSourceLabel(data))}账号信息获取失败：${esc(cmsError)}</div>`;
        }
        if (direct) {
            list.innerHTML = html || '<p class="text-[11px] text-gray-500">请在“设置”中配置原生影巢凭据。</p>';
            return;
        }
        if (!accounts.length) {
            list.innerHTML = html + '<div class="lg:col-span-2 py-14 text-center text-gray-400 bg-white dark:bg-[#2C2C2E] rounded-2xl border border-dashed border-gray-200 dark:border-white/10"><i class="fa-solid fa-user-plus text-3xl opacity-30 block mb-3"></i><p class="text-[12px] font-bold">还没有绑定影巢账号</p></div>';
            return;
        }
        list.innerHTML = html + accounts.map(account => renderLocalAccountCard(account)).join('');
    }

    function renderLocalAccountCard(account) {
        const profile = account.snapshots?.profile;
        const meta = profileMeta(account);
        const checkinMode = !account.checkin_enabled ? 'off' : account.checkin_mode === 'gambler' ? 'gambler' : 'normal';
        return `<article class="bg-white dark:bg-[#2C2C2E] rounded-2xl border ${account.is_primary ? 'border-amber-300 dark:border-amber-500/30' : 'border-gray-100 dark:border-white/5'} p-4">
            <div class="flex items-start gap-3">
                <div class="w-10 h-10 rounded-xl ${account.authorized ? 'bg-emerald-50 dark:bg-emerald-500/10 text-emerald-500' : 'bg-red-50 dark:bg-red-500/10 text-red-500'} flex items-center justify-center shrink-0"><i class="fa-solid ${account.authorized ? 'fa-user-check' : 'fa-user-lock'}"></i></div>
                <div class="min-w-0 flex-1"><div class="flex items-center gap-2"><h5 class="text-[13px] font-black text-gray-800 dark:text-gray-100 truncate">${esc(accountName(account))}</h5>${account.is_primary ? '<span class="px-1.5 py-0.5 rounded bg-amber-100 dark:bg-amber-500/20 text-amber-600 text-[8px] font-black">主账号</span>' : ''}</div><p class="text-[10px] text-gray-400 mt-1">积分 ${esc(meta.points ?? '-')} · ${account.authorized ? formatExpiry(account.refresh_expires_at) : '授权失效'} · ${formatAge(profile?.fetched_at)}</p></div>
            </div>
            <div class="grid grid-cols-2 gap-2 mt-4">
                <div class="rounded-xl bg-gray-50 dark:bg-black/20 p-2.5"><span class="text-[9px] text-gray-400 block mb-1">自动签到</span>${customSelectMarkup(`hdhive-account-checkin-${account.id}`, checkinMode, accountCheckinOptions, `data-account-id="${Number(account.id)}"`)}</div>
                <button data-hdhive-checkin-button="${account.id}" onclick="hdhiveCheckinAccount(${account.id}, '${account.checkin_mode === 'gambler' ? 'gambler' : 'normal'}')" class="rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 text-[11px] font-bold min-h-11 disabled:opacity-50 disabled:cursor-wait"><i class="fa-solid fa-calendar-check mr-1"></i><span>立即签到</span></button>
                <div class="col-span-2 flex items-center gap-2 rounded-xl border border-emerald-100/80 dark:border-emerald-500/15 bg-emerald-50/50 dark:bg-emerald-500/5 px-3 py-2.5">
                    <i class="fa-regular fa-clock text-emerald-500 text-[11px]"></i><span class="text-[9px] text-gray-400">下次自动签到</span><strong class="ml-auto text-[10px] text-emerald-600 dark:text-emerald-400">${esc(formatNextCheckin(account.next_checkin_at, account.checkin_enabled, account.authorized))}</strong>
                </div>
            </div>
            <div class="flex flex-wrap gap-2 mt-3 pt-3 border-t border-gray-100 dark:border-white/5">
                ${account.is_primary ? '' : `<button onclick="hdhiveSetPrimary(${account.id})" class="px-3 py-2 rounded-lg bg-amber-50 dark:bg-amber-500/10 text-amber-600 text-[10px] font-bold"><i class="fa-solid fa-star mr-1"></i>设为主账号</button>`}
                <button onclick="hdhiveAuthorize(${account.id})" class="px-3 py-2 rounded-lg bg-blue-50 dark:bg-blue-500/10 text-blue-600 text-[10px] font-bold"><i class="fa-solid fa-rotate mr-1"></i>重新授权/换号</button>
                <button onclick="hdhiveDeleteAccount(${account.id})" class="ml-auto px-3 py-2 rounded-lg bg-red-50 dark:bg-red-500/10 text-red-500 text-[10px] font-bold"><i class="fa-solid fa-trash mr-1"></i>移除</button>
            </div>
        </article>`;
    }

    function fillSettings(settings) {
        document.getElementById('hdhive-unlock-limit-enabled').checked = !!settings.unlock_limit_enabled;
        document.getElementById('hdhive-unlock-points-limit').value = settings.unlock_points_limit ?? 10;
        document.getElementById('hdhive-hide-over-limit').checked = !!settings.hide_over_limit;
        document.getElementById('hdhive-allow-unknown-points').checked = !!settings.allow_unknown_points;
        document.getElementById('hdhive-rate-count').value = settings.unlock_rate_count ?? 3;
        setCustomSelectValue('hdhive-rate-window', String(settings.unlock_rate_window_seconds ?? 60));
        document.getElementById('hdhive-expiry-enabled').checked = !!settings.expiry_reminder_enabled;
        setCustomSelectValue('hdhive-expiry-interval', String(settings.expiry_reminder_interval_hours ?? 6));
        const sourceSelect = document.getElementById('hdhive-account-source');
        if (sourceSelect) sourceSelect.value = ['direct', 're0'].includes(settings.account_source) ? 'direct'
            : settings.account_source === 'symedia' ? 'symedia' : 'fbz';
        const directRelayUrl = document.getElementById('hdhive-direct-relay-url');
        if (directRelayUrl) directRelayUrl.value = settings.direct_relay_url || '';
        document.getElementById('hdhive-direct-base-url').value = settings.direct_base_url || 'https://re0.me';
        const directClientId = document.getElementById('hdhive-direct-client-id');
        if (directClientId) directClientId.value = settings.direct_client_id || '';
        const directProxy = document.getElementById('hdhive-direct-proxy');
        if (directProxy) directProxy.value = settings.direct_proxy || '';
        for (const [id, present, fallback] of [
            ['hdhive-direct-relay-token', settings.has_direct_relay_token, '中转网关开启 X-Relay-Token 时填写'],
            ['hdhive-direct-api-key', settings.has_direct_api_key, 'X-API-Key（使用中转时可留空）'],
            ['hdhive-direct-access-token', settings.has_direct_access_token, '可手动填或点击下方 OAuth 一键授权'],
            ['hdhive-direct-refresh-token', settings.has_direct_refresh_token, 'OAuth 授权后自动保存']
        ]) {
            const input = document.getElementById(id);
            if (!input) continue;
            input.value = '';
            input.placeholder = present ? '已配置（留空保持不变）' : fallback;
        }
        const symediaUrl = document.getElementById('hdhive-symedia-base-url');
        if (symediaUrl) symediaUrl.value = settings.symedia_base_url || 'http://127.0.0.1:8095';
        const symediaKey = document.getElementById('hdhive-symedia-api-key');
        if (symediaKey) {
            symediaKey.value = '';
            symediaKey.placeholder = settings.has_symedia_api_key ? '已配置（留空保持不变）' : 'Symedia → 系统 → 设置 → 常规设置 → API Token';
        }
        const symediaUsername = document.getElementById('hdhive-symedia-username');
        if (symediaUsername) symediaUsername.value = settings.symedia_username || '';
        const symediaPassword = document.getElementById('hdhive-symedia-password');
        if (symediaPassword) {
            symediaPassword.value = '';
            symediaPassword.placeholder = settings.has_symedia_password ? '已配置（留空保持不变）' : '可选';
        }
        hdhiveToggleSymediaFields();
        const autoCheckin = document.getElementById('hdhive-auto-checkin');
        if (autoCheckin) autoCheckin.checked = !!settings.auto_checkin;
        const autoCheckinMode = document.getElementById('hdhive-auto-checkin-mode');
        if (autoCheckinMode) autoCheckinMode.value = settings.checkin_mode === 'gambler' ? 'gambler' : 'normal';
        const dryRunInput = document.getElementById('hdhive-dry-run');
        if (dryRunInput) dryRunInput.checked = settings.dry_run !== false;
        updateSettingsChips(settings);
    }

    function formatRateWindow(seconds) {
        const value = Number(seconds || 60);
        if (value >= 300) return '5 分钟';
        if (value >= 180) return '3 分钟';
        return '分钟';
    }

    function updateSettingsChips(settings = {}) {
        const rawSource = document.getElementById('hdhive-account-source')?.value || settings.account_source || 'fbz';
        const source = rawSource === 'cms' ? 'fbz' : rawSource;
        const auto = document.getElementById('hdhive-auto-checkin')?.checked ?? !!settings.auto_checkin;
        const rateCount = Number(document.getElementById('hdhive-rate-count')?.value || settings.unlock_rate_count || 3);
        const rateWindow = Number(document.getElementById('hdhive-rate-window')?.value || settings.unlock_rate_window_seconds || 60);
        const sourceLabel = hdhiveSourceLabel({account_source: source});
        const sourceChip = document.getElementById('hdhive-settings-source-chip');
        if (sourceChip) sourceChip.innerHTML = `<i class="fa-solid fa-shuffle"></i>${sourceLabel}${source === 'symedia' ? ' 复用' : ''}`;
        const sourceBadge = document.getElementById('hdhive-settings-source-badge');
        if (sourceBadge) sourceBadge.textContent = sourceLabel;
        const autoChip = document.getElementById('hdhive-settings-auto-chip');
        if (autoChip) autoChip.innerHTML = `<i class="fa-regular fa-calendar-check"></i>${auto ? '自动签到已开启' : '自动签到未开启'}`;
        const rateChip = document.getElementById('hdhive-settings-rate-chip');
        if (rateChip) rateChip.innerHTML = `<i class="fa-solid fa-gauge-high"></i>${rateCount} 次/${formatRateWindow(rateWindow)}`;
    }

    function renderCheckins(items) {
        document.getElementById('hdhive-checkin-count').textContent = `最近 ${items.length} 条`;
        const list = document.getElementById('hdhive-checkin-list');
        if (!items.length) {
            list.innerHTML = '<div class="py-12 text-center text-gray-400 text-[12px]">暂无签到记录</div>';
            return;
        }
        list.innerHTML = items.map(item => `<div class="bg-white dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5 p-3 flex items-center gap-3">
            <div class="w-9 h-9 rounded-xl bg-emerald-50 dark:bg-emerald-500/10 text-emerald-500 flex items-center justify-center shrink-0"><i class="fa-solid ${item.mode === 'gambler' ? 'fa-dice' : 'fa-calendar-check'}"></i></div>
            <div class="min-w-0 flex-1"><div class="text-[12px] font-bold text-gray-800 dark:text-gray-200 truncate">${esc(item.account_name || item.nickname || item.account_hint || `账号 ${item.account_id}`)}</div><div class="text-[10px] text-gray-400 mt-0.5 truncate">${esc((item.source && formatSymediaTime(item.created_at)) || item.checkin_date)} · ${esc(item.trigger_type === 'manual' ? '手动' : item.trigger_type === 'auto' ? '自动' : item.source || '自动')} · ${esc(item.message || '等待执行')}</div></div>
            <div class="text-right shrink-0">${statusBadge(item.status)}<div class="mt-1 text-[10px] font-bold ${item.points_delta >= 0 ? 'text-emerald-500' : 'text-red-500'}">${item.points_delta ? `${item.points_delta > 0 ? '+' : ''}${item.points_delta} 分` : ''}</div></div>
        </div>`).join('');
    }

    function renderJobs(items) {
        document.getElementById('hdhive-job-count').textContent = `最近 ${items.length} 条`;
        const list = document.getElementById('hdhive-job-list');
        if (!items.length) {
            list.innerHTML = '<div class="py-12 text-center text-gray-400 text-[12px]">暂无解锁任务</div>';
            return;
        }
        list.innerHTML = items.map(item => {
            const result = item.result_data && typeof item.result_data === 'object' ? item.result_data : {};
            const title = item.title || result.title || result.resource_title || item.slug;
            const points = item.points_cost ?? result.points_cost ?? result.unlock_points;
            return `<div class="bg-white dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5 p-3 flex items-center gap-3">
            <div class="w-9 h-9 rounded-xl bg-purple-50 dark:bg-purple-500/10 text-purple-500 flex items-center justify-center shrink-0"><i class="fa-solid fa-key"></i></div>
            <div class="min-w-0 flex-1"><div class="text-[12px] font-bold text-gray-800 dark:text-gray-200 truncate">${esc(title)}</div><div class="text-[10px] text-gray-400 mt-0.5 truncate">#${item.id} · ${esc(item.origin)}${item.error_message ? ` · ${esc(item.error_message)}` : ''}</div></div>
            <div class="text-right shrink-0">${statusBadge(item.status)}<div class="mt-1 text-[9px] text-gray-400">${points == null ? '积分未知' : `${esc(points)} 积分`}</div></div>
        </div>`;
        }).join('');
    }

    function renderDashboard(body) {
        state.dashboard = body.data || {};
        document.getElementById('hdhive-panel-loading').classList.add('hidden');
        document.getElementById('hdhive-panel-error').classList.add('hidden');
        renderSummary(state.dashboard);
        renderAccounts(state.dashboard.accounts || [], state.dashboard);
        fillSettings(state.dashboard.settings || {});
        renderCheckins(state.dashboard.checkins || []);
        renderJobs(state.dashboard.unlock_jobs || []);
        hdhiveSwitchTab(state.activeTab);

        const hasPendingJobs = (state.dashboard.unlock_jobs || []).some(item => ['queued', 'waiting', 'running'].includes(item.status));
        const needsRefreshPoll = (state.dashboard.refreshing || []).length > 0
            || (state.dashboard.accounts || []).some(account => account.authorized && account.stale);
        if (hasPendingJobs) {
            clearTimeout(state.pollTimer);
            state.pollTimer = setTimeout(() => hdhiveLoadDashboard(false, true), 5000);
        } else if (needsRefreshPoll && state.refreshPolls < 4) {
            state.refreshPolls += 1;
            clearTimeout(state.pollTimer);
            state.pollTimer = setTimeout(() => hdhiveLoadDashboard(false, true), 1500);
        }
    }

    async function hdhiveLoadDashboard(showLoading = false, quiet = false) {
        if (showLoading || !state.dashboard) {
            document.getElementById('hdhive-panel-loading').classList.remove('hidden');
            document.querySelectorAll('[data-hdhive-section]').forEach(section => section.classList.add('hidden'));
        }
        try {
            const body = await request(`/api/plugins/hdhive/dashboard?refresh=${quiet ? '0' : '1'}`, { cache: 'no-store' });
            if (body.status !== 'success') throw new Error(errorMessage(body) || '加载失败');
            renderDashboard(body);
        } catch (error) {
            if (!quiet) {
                document.getElementById('hdhive-panel-loading').classList.add('hidden');
                const errorEl = document.getElementById('hdhive-panel-error');
                errorEl.classList.remove('hidden');
                errorEl.querySelector('[data-message]').textContent = error.message;
            }
        }
    }

    function openHDHivePanel() {
        const modal = document.getElementById('hdhive-panel-modal');
        const content = document.getElementById('hdhive-panel-content');
        if (!modal || !content) return;
        state.activeTab = window.AppRuntime?.uiState?.tab(
            'hdhive-panel',
            ['overview', 'accounts', 'settings', 'checkins', 'jobs', 'search'],
            state.activeTab
        ) || state.activeTab;
        syncHDHiveVisibleViewport();
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        document.body.classList.add('overflow-hidden', 'hdhive-panel-open');
        requestAnimationFrame(() => {
            modal.classList.remove('opacity-0');
            content.classList.remove('scale-95');
        });
        state.refreshPolls = 0;
        if (state.dashboard) renderDashboard({ data: state.dashboard });
        hdhiveLoadDashboard(!state.dashboard);
    }

    function closeHDHivePanel() {
        const modal = document.getElementById('hdhive-panel-modal');
        const content = document.getElementById('hdhive-panel-content');
        if (!modal || !content) return;
        clearTimeout(state.pollTimer);
        closeAllCustomSelects();
        modal.classList.add('opacity-0');
        content.classList.add('scale-95');
        setTimeout(() => {
            modal.classList.add('hidden');
            modal.classList.remove('flex');
            document.body.classList.remove('overflow-hidden', 'hdhive-panel-open');
        }, 200);
    }

    function hdhiveSwitchTab(tab) {
        state.activeTab = tab;
        window.AppRuntime?.uiState?.saveTab('hdhive-panel', tab);
        closeAllCustomSelects();
        document.querySelectorAll('[data-hdhive-section]').forEach(section => {
            section.classList.toggle('hidden', section.dataset.hdhiveSection !== tab);
        });
        document.querySelectorAll('[data-hdhive-tab]').forEach(button => {
            const active = button.dataset.hdhiveTab === tab;
            button.classList.toggle('bg-emerald-50', active);
            button.classList.toggle('dark:bg-emerald-500/10', active);
            button.classList.toggle('text-emerald-600', active);
            button.classList.toggle('dark:text-emerald-400', active);
            button.classList.toggle('text-gray-500', !active);
            if (active && !document.getElementById('hdhive-panel-modal')?.classList.contains('hidden')) {
                button.scrollIntoView({ behavior: 'smooth', block: 'nearest', inline: 'center' });
            }
        });
    }

    async function hdhiveAuthorize(accountId = null) {
        const popup = window.open('about:blank', '_blank', 'width=620,height=760');
        try {
            const suffix = accountId ? `?account_id=${encodeURIComponent(accountId)}` : '';
            const body = await request(`/api/plugins/hdhive/oauth/authorize${suffix}`);
            if (body.status !== 'success' || !body.data?.authorize_url) throw new Error(body.message || '授权初始化失败');
            if (popup) popup.location.href = body.data.authorize_url;
            else window.location.href = body.data.authorize_url;
            const timer = setInterval(() => {
                if (!popup || popup.closed) {
                    clearInterval(timer);
                    state.refreshPolls = 0;
                    setTimeout(() => hdhiveLoadDashboard(false), 500);
                }
            }, 800);
        } catch (error) {
            if (popup) popup.close();
            toast('error', '授权失败', error.message);
        }
    }

    async function hdhiveSetPrimary(accountId) {
        try {
            const body = await request(`/api/plugins/hdhive/accounts/${accountId}/primary`, { method: 'POST' });
            if (body.status !== 'success') throw new Error(body.message || '设置失败');
            toast('success', '主账号已更新', '后续搜索和转存将使用该账号');
            await hdhiveLoadDashboard(false);
        } catch (error) { toast('error', '设置失败', error.message); }
    }

    async function hdhiveSaveAccountOptions(accountId, mode) {
        try {
            const body = await request(`/api/plugins/hdhive/accounts/${accountId}/options`, {
                method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ checkin_enabled: mode !== 'off', checkin_mode: mode === 'gambler' ? 'gambler' : 'normal' })
            });
            if (body.status !== 'success') throw new Error(body.message || '保存失败');
            toast('success', '签到设置已保存', mode === 'off' ? '该账号已关闭自动签到' : '每天 00:00～00:30 随机签到');
            await hdhiveLoadDashboard(false, true);
        } catch (error) { toast('error', '保存失败', error.message); }
    }

    async function hdhiveCheckinAccount(accountId, mode) {
        const button = document.querySelector(`[data-hdhive-checkin-button="${accountId === 'primary' ? accountId : Number(accountId)}"]`);
        const label = button?.querySelector('span');
        if (button) button.disabled = true;
        if (label) label.textContent = '签到中…';
        try {
            const body = await request('/api/plugins/hdhive/checkin', {
                method: 'POST', headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ account_id: accountId, is_gambler: mode === 'gambler' })
            });
            if (body.status !== 'success') throw new Error(body.message || '签到失败');
            const points = Number(body.data?.points_earned || 0);
            const pointsText = points > 0 ? `+${points}` : String(points);
            toast('success', '签到完成', `${body.message || '签到请求已完成'} · 积分变化 ${pointsText}`);
            await hdhiveLoadDashboard(false);
        } catch (error) { toast('error', '签到失败', error.message); }
        finally {
            if (button?.isConnected) button.disabled = false;
            if (label?.isConnected) label.textContent = '立即签到';
        }
    }

    async function hdhiveDeleteAccount(accountId) {
        const confirmed = await window.showConfirm({ type: 'warning', title: '移除影巢账号', message: '将删除该账号的本地授权 Token，确定继续吗？', confirmText: '移除' });
        if (!confirmed) return;
        try {
            const body = await request(`/api/plugins/hdhive/accounts/${accountId}`, { method: 'DELETE' });
            if (body.status !== 'success') throw new Error(body.message || '移除失败');
            toast('success', '账号已移除', body.message);
            await hdhiveLoadDashboard(false);
        } catch (error) { toast('error', '移除失败', error.message); }
    }

    function hdhiveUseOfficialRate() {
        document.getElementById('hdhive-rate-count').value = '1';
        setCustomSelectValue('hdhive-rate-window', '180');
        updateSettingsChips();
    }

    async function hdhiveRunAutoCheckin() {
        const button = document.getElementById('hdhive-auto-checkin-run');
        if (!button || button.disabled) return;
        button.disabled = true;
        const original = button.innerHTML;
        button.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i>签到中';
        try {
            const body = await request('/api/plugins/hdhive/auto-checkin', {
                method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}'
            });
            if (body.status !== 'success') throw new Error(body.message || '自动签到失败');
            toast('success', '自动签到完成', body.message || `已处理 ${body.total || 0} 个账号`);
            await hdhiveLoadDashboard(false, true);
        } catch (error) {
            toast('error', '自动签到失败', error.message);
        } finally {
            button.disabled = false;
            button.innerHTML = original;
        }
    }

    function hdhiveToggleSymediaFields() {
        const rawSource = document.getElementById('hdhive-account-source')?.value || 'fbz';
        const source = rawSource === 'cms' ? 'fbz' : rawSource;
        const isSymedia = source === 'symedia';
        document.querySelectorAll('[data-hdhive-fbz-field]').forEach(field => field.classList.toggle('hidden', source !== 'fbz'));
        document.querySelectorAll('[data-hdhive-direct-field]').forEach(field => field.classList.toggle('hidden', source !== 'direct'));
        document.querySelectorAll('[data-hdhive-symedia-field]').forEach(field => field.classList.toggle('hidden', !isSymedia));
        const sourceField = document.getElementById('hdhive-account-source')?.closest('.hdhive-field');
        if (sourceField) sourceField.style.gridColumn = source === 'fbz' ? '1 / -1' : '';
        updateSettingsChips();
    }

    async function hdhiveSaveSettings() {
        const button = document.getElementById('hdhive-save-settings-btn');
        button.disabled = true;
        try {
            const payload = {
                unlock_limit_enabled: document.getElementById('hdhive-unlock-limit-enabled').checked,
                unlock_points_limit: Number(document.getElementById('hdhive-unlock-points-limit').value || 0),
                hide_over_limit: document.getElementById('hdhive-hide-over-limit').checked,
                allow_unknown_points: document.getElementById('hdhive-allow-unknown-points').checked,
                account_source: document.getElementById('hdhive-account-source').value,
                direct_relay_url: document.getElementById('hdhive-direct-relay-url')?.value.trim() || '',
                direct_relay_token: document.getElementById('hdhive-direct-relay-token')?.value || '',
                direct_base_url: document.getElementById('hdhive-direct-base-url').value.trim() || 'https://re0.me',
                direct_client_id: document.getElementById('hdhive-direct-client-id')?.value.trim() || '',
                direct_api_key: document.getElementById('hdhive-direct-api-key').value,
                direct_access_token: document.getElementById('hdhive-direct-access-token').value,
                direct_refresh_token: document.getElementById('hdhive-direct-refresh-token')?.value || '',
                direct_proxy: document.getElementById('hdhive-direct-proxy')?.value.trim() || '',
                symedia_base_url: document.getElementById('hdhive-symedia-base-url')?.value.trim() || 'http://127.0.0.1:8095',
                symedia_api_key: document.getElementById('hdhive-symedia-api-key')?.value || '',
                symedia_username: document.getElementById('hdhive-symedia-username')?.value.trim() || '',
                symedia_password: document.getElementById('hdhive-symedia-password')?.value || '',
                auto_checkin: !!document.getElementById('hdhive-auto-checkin')?.checked,
                checkin_mode: document.getElementById('hdhive-auto-checkin-mode')?.value === 'gambler' ? 'gambler' : 'normal',
                dry_run: !!document.getElementById('hdhive-dry-run')?.checked,
                unlock_rate_count: Number(document.getElementById('hdhive-rate-count').value || 3),
                unlock_rate_window_seconds: Number(document.getElementById('hdhive-rate-window').value || 60),
                expiry_reminder_enabled: document.getElementById('hdhive-expiry-enabled').checked,
                expiry_reminder_interval_hours: Number(document.getElementById('hdhive-expiry-interval').value || 6)
            };
            const body = await request('/api/plugins/hdhive/settings', {
                method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(payload)
            });
            if (body.status !== 'success') throw new Error(body.message || '保存失败');
            toast('success', '设置已保存', '新的积分保护和限速规则已生效');
            await hdhiveLoadDashboard(false, true);
        } catch (error) { toast('error', '保存失败', error.message); }
        finally { button.disabled = false; }
    }

    async function hdhiveRefreshAll() {
        const button = document.getElementById('hdhive-refresh-btn');
        button.disabled = true;
        button.querySelector('i')?.classList.add('fa-spin');
        try {
            const body = await request('/api/plugins/hdhive/dashboard/refresh', {
                method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}'
            });
            toast('success', '刷新已开始', body.message || '正在后台刷新账号数据');
            state.refreshPolls = 0;
            setTimeout(() => hdhiveLoadDashboard(false, true), 1000);
        } catch (error) { toast('error', '刷新失败', error.message); }
        finally {
            button.disabled = false;
            button.querySelector('i')?.classList.remove('fa-spin');
        }
    }

    document.addEventListener('input', event => {
        if (event.target?.closest?.('[data-hdhive-section="settings"]')) updateSettingsChips();
    });
    document.addEventListener('change', event => {
        if (event.target?.closest?.('[data-hdhive-section="settings"]')) updateSettingsChips();
    });

    async function hdhiveTestConnection(btn) {
        const orig = btn ? btn.innerHTML : '';
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>检测中…';
        }
        try {
            const body = await request('/api/plugins/hdhive/status', { cache: 'no-store' });
            const src = hdhiveSourceLabel(body);
            const msg = body.authorized
                ? `${src} 账号已授权就绪${body.dry_run ? '（当前 Dry-Run 演练模式）' : ''}`
                : (body.configured ? `${src} 已配置但尚未授权，请检查凭据或完成 OAuth 授权` : `${src} 尚未配置可用凭据`);
            toast(body.authorized ? 'success' : 'warning', '连通测试结果', msg);
        } catch (error) {
            toast('error', '连通测试失败', error.message);
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = orig;
            }
        }
    }

    async function hdhiveSearchPreview(overridePayload = null) {
        const resultsEl = document.getElementById('hdhive-search-results');
        const btn = document.getElementById('hdhive-search-btn');
        const rawQuery = (document.getElementById('hdhive-search-query')?.value || '').trim();
        const mediaType = (document.getElementById('hdhive-search-type')?.value || '').trim();
        const payload = overridePayload || (/^\d+$/.test(rawQuery)
            ? { tmdb_id: rawQuery, media_type: mediaType }
            : { query: rawQuery, media_type: mediaType });
        if (!payload.query && !payload.tmdb_id) {
            toast('warning', '请输入关键词', '请输入片名、剧名或 TMDB ID');
            return;
        }
        const orig = btn ? btn.innerHTML : '';
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>搜索中';
        }
        if (resultsEl) {
            resultsEl.innerHTML = '<div class="py-8 text-center text-[12px] text-gray-400"><i class="fa-solid fa-spinner fa-spin mr-1.5"></i>正在搜索影巢资源…</div>';
        }
        try {
            const body = await request('/api/plugins/hdhive/search', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(payload)
            });
            if (body.status === 'multiple_tmdb' && Array.isArray(body.tmdb_list)) {
                resultsEl.innerHTML = `<div class="text-[11px] font-bold text-gray-500 mb-2">匹配到多部作品，请选择一部精确搜索：</div>` +
                    body.tmdb_list.slice(0, 8).map(c => `
                    <button type="button" data-tmdb-id="${esc(c.id)}" data-media-type="${esc(c.type || '')}" onclick="hdhiveSearchPreview({tmdb_id:this.dataset.tmdbId,media_type:this.dataset.mediaType})" class="hdhive-candidate-btn w-full text-left bg-white dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5 p-3 flex items-center justify-between gap-3 transition-colors">
                        <div class="min-w-0">
                            <div class="text-[12px] font-bold text-gray-800 dark:text-gray-100 truncate">${esc(c.title || '未命名')} ${c.year ? `(${esc(c.year)})` : ''}</div>
                            <div class="text-[10px] text-gray-400 truncate mt-0.5">${esc(c.overview || `TMDB #${c.id}`)}</div>
                        </div>
                        <span class="px-2 py-0.5 rounded-lg bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 text-[10px] font-bold shrink-0">${esc(c.type === 'tv' ? '剧集' : '电影')}</span>
                    </button>`).join('');
                return;
            }
            const items = Array.isArray(body.items) ? body.items : [];
            if (!items.length) {
                resultsEl.innerHTML = `<div class="py-10 text-center text-[12px] text-gray-400">${esc(body.message || '未找到可用影巢资源')}</div>`;
                return;
            }
            resultsEl.innerHTML = items.slice(0, 20).map(item => {
                const raw = item.raw || {};
                const title = item.title || raw.title || item.slug || '未命名资源';
                const quality = item.quality || raw.video_resolution || '';
                const size = item.size || raw.share_size || '';
                const pointsKnown = raw.unlock_points_known !== false;
                const pts = pointsKnown ? (item.points_cost ?? raw.effective_points ?? raw.unlock_points ?? 0) : '';
                const ptsLabel = pointsKnown ? `${pts} 积分` : '未知积分';
                const meta = [quality, size, ptsLabel, item.source_group || raw.remark].filter(Boolean).join(' · ');
                const mediaTypeVal = item.media_type || raw.media_type || '';
                const tmdbIdVal = item.tmdb_id || raw.tmdb_id || '';
                const panTypeVal = raw.pan_type || raw.website || '';
                return `<div class="bg-white dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5 p-3 flex items-center justify-between gap-3">
                    <div class="min-w-0 flex-1">
                        <div class="text-[12px] font-bold text-gray-800 dark:text-gray-100 break-all">${esc(title)}</div>
                        <div class="text-[10px] text-gray-400 mt-0.5 truncate">${esc(meta)}</div>
                    </div>
                    <button type="button" data-slug="${esc(item.slug || '')}" data-title="${esc(title)}" data-media-type="${esc(mediaTypeVal)}" data-tmdb-id="${esc(tmdbIdVal)}" data-pan-type="${esc(panTypeVal)}" data-points="${pointsKnown ? esc(pts) : ''}" onclick="hdhiveTransferPreview(this)" class="hdhive-secondary-btn hdhive-transfer-btn shrink-0">
                        <i class="fa-solid fa-cloud-arrow-down"></i>解锁转存
                    </button>
                </div>`;
            }).join('');
        } catch (error) {
            if (resultsEl) resultsEl.innerHTML = `<div class="py-6 text-center text-[12px] text-red-500 font-bold">${esc(error.message)}</div>`;
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = orig;
            }
        }
    }

    async function hdhiveTransferPreview(btn) {
        const slug = btn?.dataset?.slug || '';
        const title = btn?.dataset?.title || '';
        if (!slug) return;
        const payload = { slug, title, require_transfer: true };
        const mediaType = (btn?.dataset?.mediaType || '').trim();
        const tmdbId = (btn?.dataset?.tmdbId || '').trim();
        const panType = (btn?.dataset?.panType || '').trim();
        const rawPoints = btn?.dataset?.points;
        if (mediaType) payload.media_type = mediaType;
        if (tmdbId) payload.tmdb_id = /^\d+$/.test(tmdbId) ? Number(tmdbId) : tmdbId;
        if (panType) payload.pan_type = panType;
        if (rawPoints !== undefined && rawPoints !== '' && Number.isFinite(Number(rawPoints))) {
            payload.expected_points = Number(rawPoints);
        }
        const orig = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>处理中';
        try {
            const body = await request('/api/plugins/hdhive/transfer', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(payload)
            });
            toast('success', body.dry_run ? '演练预览完成' : '转存已受理', body.message || '已完成解锁与转存处理');
            btn.innerHTML = '<i class="fa-solid fa-check"></i>已处理';
            await hdhiveLoadDashboard(false, true);
        } catch (error) {
            toast('error', '解锁转存失败', error.message);
            btn.disabled = false;
            btn.innerHTML = orig;
        }
    }

    Object.assign(window, {
        openHDHivePanel, closeHDHivePanel, hdhiveSwitchTab, hdhiveAuthorize,
        hdhiveSetPrimary, hdhiveSaveAccountOptions, hdhiveCheckinAccount,
        hdhiveDeleteAccount, hdhiveUseOfficialRate, hdhiveSaveSettings,
        hdhiveRefreshAll, hdhiveLoadDashboard, hdhiveHideNotice, hdhiveToggleSymediaFields,
        hdhiveRunAutoCheckin, hdhiveTestConnection, hdhiveSearchPreview, hdhiveTransferPreview
    });
})();

window.PluginPanelLoader.register('hdhive', { open: window.openHDHivePanel });
