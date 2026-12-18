(function () {
    'use strict';

    const version = document.body && document.body.dataset.appVersion;
    const modal = document.getElementById('ep-update-guide');
    if (!version || !modal) return;

    const seenKey = 'ep_seen_version';
    const laterKey = `ep_update_later_${version}`;
    const notesContainer = modal.querySelector('[data-update-notes]');
    const scrollContainer = modal.querySelector('.ep-update-scroll');
    const loadingState = modal.querySelector('[data-update-loading]');
    const errorState = modal.querySelector('[data-update-error]');
    const emptyState = modal.querySelector('[data-update-empty]');
    const releaseSelect = modal.querySelector('[data-update-release-select]');
    const dateLabel = modal.querySelector('[data-update-date]');
    let releases = [];
    let loadingPromise = null;
    const cloudStatus = modal.querySelector('[data-update-cloud-status]');
    const cloudCheckBtn = modal.querySelector('[data-update-cloud-check]');

    const tones = {
        '新增': { icon: 'fa-circle-plus', panel: 'bg-blue-50/70 dark:bg-blue-500/10', color: 'text-blue-500' },
        '优化': { icon: 'fa-gauge-high', panel: 'bg-emerald-50/70 dark:bg-emerald-500/10', color: 'text-emerald-500' },
        '修复': { icon: 'fa-screwdriver-wrench', panel: 'bg-amber-50/70 dark:bg-amber-500/10', color: 'text-amber-500' },
        '安全': { icon: 'fa-shield-halved', panel: 'bg-purple-50/70 dark:bg-purple-500/10', color: 'text-purple-500' },
        '重构': { icon: 'fa-code-branch', panel: 'bg-indigo-50/70 dark:bg-indigo-500/10', color: 'text-indigo-500' }
    };
    const categoryOrder = ['新增', '优化', '修复', '安全', '重构'];
    const fallbackTone = { icon: 'fa-circle-info', panel: 'bg-gray-50 dark:bg-white/5', color: 'text-gray-500' };

    function showState(target) {
        [loadingState, errorState, emptyState, notesContainer].forEach(element => {
            if (element) element.classList.toggle('hidden', element !== target);
        });
    }

    function close(markSeen) {
        modal.classList.add('hidden');
        modal.classList.remove('flex');
        // Any dismissal counts as "seen" for this version: previously the X / ESC /
        // backdrop path only set a session flag, so the changelog re-opened on every
        // new session and covered the dashboard.
        localStorage.setItem(seenKey, version);
        if (!markSeen) sessionStorage.setItem(laterKey, '1');
    }

    // CHANGELOG.md 条目形如 "**修复 · 标题** 说明文字"，这里统一解析为 {category,title,description}，
    // 同时兼容后端直接返回对象数组的情况。
    function normalizeReleaseItem(raw) {
        if (raw && typeof raw === 'object') {
            return {
                category: raw.category || '更新',
                title: raw.title || '',
                description: raw.description || ''
            };
        }
        let text = String(raw == null ? '' : raw).trim();
        let title = text;
        let description = '';
        const bold = text.match(/^\*\*([^*]+)\*\*\s*(.*)$/);
        if (bold) {
            title = bold[1].trim();
            description = bold[2].trim();
        }
        let category = '更新';
        const sep = title.search(/\s*[·•]\s*/);
        if (sep > 0) {
            const prefix = title.slice(0, sep).trim();
            const rest = title.slice(sep).replace(/^\s*[·•]\s*/, '').trim();
            if (prefix && rest) {
                category = prefix;
                title = rest;
            }
        }
        return { category: category, title: title, description: description };
    }

    function releaseVersionLabel(value) {
        const text = String(value || '');
        return text.charAt(0) === 'v' ? text : 'v' + text;
    }

    function renderRelease(selectedVersion) {
        const release = releases.find(item => item.version === selectedVersion) || releases[0];
        if (!release) {
            modal.querySelectorAll('[data-update-version]').forEach(element => { element.textContent = version; });
            dateLabel.textContent = '当前版本暂无更新记录';
            showState(emptyState);
            return;
        }

        modal.querySelectorAll('[data-update-version]').forEach(element => { element.textContent = releaseVersionLabel(release.version); });
        const normalizedItems = (Array.isArray(release.items) ? release.items : []).map(normalizeReleaseItem);
        dateLabel.textContent = `${release.date || '版本更新'} · ${normalizedItems.length} 项变更`;
        notesContainer.replaceChildren();
        if (scrollContainer) scrollContainer.scrollTop = 0;
        const groupedItems = new Map();
        normalizedItems.forEach(item => {
            const category = item.category || '更新';
            if (!groupedItems.has(category)) groupedItems.set(category, []);
            groupedItems.get(category).push(item);
        });
        const orderedCategories = [
            ...categoryOrder.filter(category => groupedItems.has(category)),
            ...Array.from(groupedItems.keys()).filter(category => !categoryOrder.includes(category))
        ];

        orderedCategories.forEach(category => {
            const tone = tones[category] || fallbackTone;
            const items = groupedItems.get(category);
            const section = document.createElement('section');
            section.className = `overflow-hidden rounded-2xl border border-gray-100 dark:border-white/5 ${tone.panel}`;

            const sectionHeader = document.createElement('div');
            sectionHeader.className = 'flex items-center gap-2 px-3.5 py-2.5 border-b border-black/5 dark:border-white/5';
            const sectionIcon = document.createElement('i');
            sectionIcon.className = `fa-solid ${tone.icon} ${tone.color} w-4 text-center shrink-0`;
            const sectionTitle = document.createElement('p');
            sectionTitle.className = 'text-[12px] font-black text-gray-800 dark:text-gray-100';
            sectionTitle.textContent = category;
            const sectionCount = document.createElement('span');
            sectionCount.className = 'ml-auto text-[10px] font-bold text-gray-400';
            sectionCount.textContent = `${items.length} 项`;
            sectionHeader.append(sectionIcon, sectionTitle, sectionCount);

            const list = document.createElement('div');
            list.className = 'divide-y divide-black/5 dark:divide-white/5';
            items.forEach(item => {
                const row = document.createElement('div');
                row.className = 'px-3.5 py-3 bg-white/45 dark:bg-black/10';
                const heading = document.createElement('p');
                heading.className = 'text-[13px] font-black text-gray-800 dark:text-gray-100';
                heading.textContent = item.title || category;
                const description = document.createElement('p');
                description.className = 'mt-0.5 text-[11px] leading-relaxed text-gray-500 dark:text-gray-400 break-words';
                description.textContent = item.description || '版本内部优化';
                row.append(heading, description);
                list.appendChild(row);
            });

            section.append(sectionHeader, list);
            notesContainer.appendChild(section);
        });
        showState(notesContainer);
    }

    function fillReleaseSelect(preferredVersion) {
        releaseSelect.replaceChildren();
        releases.forEach(release => {
            const option = document.createElement('option');
            option.value = release.version;
            option.textContent = `${releaseVersionLabel(release.version)}${release.date ? ` · ${release.date}` : ''}`;
            releaseSelect.appendChild(option);
        });
        const preferred = releases.find(item => item.version === preferredVersion) || releases[0];
        releaseSelect.disabled = releases.length < 2;
        if (preferred) releaseSelect.value = preferred.version;
        renderRelease(preferred && preferred.version);
    }

    async function loadReleaseNotes(force = false) {
        if (releases.length && !force) return releases;
        if (loadingPromise && !force) return loadingPromise;
        showState(loadingState);
        loadingPromise = (async () => {
            try {
                const body = await window.apiJson(`/api/release-notes?v=${encodeURIComponent(version)}&compact=1`, {
                    timeout: 8000,
                    retries: 1,
                    cache: 'no-store'
                });
                releases = Array.isArray(body.releases) ? body.releases : [];
                const preferredVersion = body.current_version || (body.current && body.current.version) || version;
                fillReleaseSelect(preferredVersion);
                return releases;
            } catch (error) {
                console.error('[更新日志] 加载失败', error);
                showState(errorState);
                throw error;
            } finally {
                loadingPromise = null;
            }
        })();
        return loadingPromise;
    }

    function setCloudStatus(kind, html) {
        if (!cloudStatus) return;
        cloudStatus.classList.remove('hidden');
        cloudStatus.className = 'rounded-xl border px-3 py-2.5 text-[11px] font-bold leading-relaxed ' + (kind === 'error'
            ? 'border-red-200 dark:border-red-500/20 bg-red-50/70 dark:bg-red-500/10 text-red-600 dark:text-red-400'
            : kind === 'update'
                ? 'border-emerald-200 dark:border-emerald-500/20 bg-emerald-50/70 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400'
                : 'border-gray-200 dark:border-white/10 bg-gray-50 dark:bg-white/5 text-gray-500 dark:text-gray-400');
        cloudStatus.innerHTML = html;
    }

    function escapeCloudText(value) {
        return String(value == null ? '' : value).replace(/[&<>"']/g, ch => ({
            '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;'
        }[ch]));
    }

    async function checkCloudVersion(force = false) {
        if (!cloudCheckBtn || cloudCheckBtn.disabled) return;
        cloudCheckBtn.disabled = true;
        const original = cloudCheckBtn.innerHTML;
        cloudCheckBtn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i>检查中';
        setCloudStatus('loading', '<i class="fa-solid fa-spinner fa-spin mr-1"></i>正在检查云端版本…');
        try {
            const body = await window.apiJson(`/api/system/version_check${force ? '?refresh=1' : ''}`, {
                timeout: 15000,
                retries: 0,
                cache: 'no-store'
            });
            if (!body || body.status !== 'success') {
                setCloudStatus('error', `<i class="fa-solid fa-triangle-exclamation mr-1"></i>${escapeCloudText(body && body.message ? body.message : '云端版本检查失败')}`);
                return;
            }
            const current = escapeCloudText(body.current_version || version);
            const latest = escapeCloudText(body.latest_version || '—');
            const releaseUrl = escapeCloudText(body.release_url || '');
            const link = releaseUrl ? ` <a href="${releaseUrl}" target="_blank" rel="noopener noreferrer" class="underline font-black">查看发布页</a>` : '';
            if (body.update_available) {
                const release = body.release || {};
                const remoteVersion = release.version || body.latest_version;
                if (remoteVersion && !releases.some(item => item.version === remoteVersion)) {
                    releases.unshift({
                        version: remoteVersion,
                        date: release.date || '',
                        summary: release.summary || '',
                        items: Array.isArray(release.items) ? release.items : [],
                        source: 'cloud'
                    });
                    fillReleaseSelect(remoteVersion);
                }
                setCloudStatus('update', `<i class="fa-solid fa-circle-arrow-up mr-1"></i>发现新版本 <b>${escapeCloudText(remoteVersion)}</b>（当前 ${current}）${link}`);
            } else {
                setCloudStatus('ok', `<i class="fa-solid fa-circle-check mr-1"></i>已是最新版本 ${latest}${link}`);
            }
        } catch (error) {
            console.error('[云端版本] 检查失败', error);
            setCloudStatus('error', `<i class="fa-solid fa-triangle-exclamation mr-1"></i>${escapeCloudText(error && error.message ? error.message : '云端版本检查失败')}`);
        } finally {
            cloudCheckBtn.disabled = false;
            cloudCheckBtn.innerHTML = original;
        }
    }

    function open() {
        modal.classList.remove('hidden');
        modal.classList.add('flex');
        loadReleaseNotes().catch(() => {});
    }

    window.openUpdateGuide = open;
    releaseSelect.addEventListener('change', () => renderRelease(releaseSelect.value));
    modal.querySelector('[data-update-retry]')?.addEventListener('click', () => loadReleaseNotes(true).catch(() => {}));
    modal.querySelector('[data-update-ack]')?.addEventListener('click', () => close(true));
    modal.querySelector('[data-update-later]')?.addEventListener('click', () => close(false));
    modal.querySelector('[data-update-close]')?.addEventListener('click', () => close(false));
    cloudCheckBtn?.addEventListener('click', () => checkCloudVersion(true).catch(() => {}));
    modal.addEventListener('click', event => {
        if (event.target === modal) close(false);
    });

    if (localStorage.getItem(seenKey) !== version && sessionStorage.getItem(laterKey) !== '1') {
        window.setTimeout(open, 700);
    }
})();
