    // ==========================================
    // 智能合集面板
    // ==========================================
    function openSmartCollectionsPanel() {
        const modal = document.getElementById('smart-collections-panel-modal');
        const content = document.getElementById('smart-collections-panel-content');
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
        smartCollectionsRefreshList();
    }
    function closeSmartCollectionsPanel() {
        const modal = document.getElementById('smart-collections-panel-modal');
        const content = document.getElementById('smart-collections-panel-content');
        modal.classList.add('opacity-0'); content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    async function smartCollectionsRefreshList() {
        try {
            const [collectionsRes, logsRes] = await Promise.all([
                fetch('/api/plugins/smart_collections/collections'),
                fetch('/api/plugins/smart_collections/logs?limit=10')
            ]);

            const collectionsData = await collectionsRes.json();
            const logsData = await logsRes.json();

            // 渲染合集列表
            const listEl = document.getElementById('smart-collections-list');
            const countEl = document.getElementById('smart-collections-count');

            if (collectionsRes.ok && (collectionsData.status === 'success' || collectionsData.success)) {
                const collections = collectionsData.data || [];
                countEl.textContent = `共 ${collections.length} 个`;

                if (collections.length === 0) {
                    listEl.innerHTML = '<div class="text-center py-8 text-gray-400 text-[12px]">暂无合集，点击"新建合集"创建</div>';
                } else {
                    listEl.innerHTML = collections.map(c => {
                        const sourceLabels = {
                            'tmdb_movie_trending': '📈 电影热播',
                            'tmdb_movie_top_rated': '⭐ 电影高分',
                            'tmdb_tv_trending': '📈 剧集热播',
                            'tmdb_tv_top_rated': '⭐ 剧集高分',
                            'tmdb_anime_trending': '📈 动漫热播',
                            'tmdb_anime_top_rated': '⭐ 动漫高分',
                            'emby_continuing': '📺 正在热播',
                            'emby_recent_added': '🆕 最近添加',
                            'custom': '📝 自定义'
                        };
                        const statusClass = c.is_enabled ? 'bg-green-100 dark:bg-green-500/20 text-green-600' : 'bg-gray-100 dark:bg-gray-700 text-gray-500';
                        const statusText = c.is_enabled ? '已启用' : '已禁用';
                        const safeIcon = /^fa-[a-z0-9-]+$/.test(c.icon || '') ? c.icon : 'fa-layer-group';

                        return `<div class="flex items-center justify-between p-3 border-b border-gray-100 dark:border-white/5 last:border-0 hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
                            <div class="flex items-center gap-3">
                                <div class="w-9 h-9 rounded-lg bg-gradient-to-br from-purple-500 to-pink-500 flex items-center justify-center shrink-0">
                                    <i class="fa-solid ${safeIcon} text-white text-[13px]"></i>
                                </div>
                                <div>
                                    <div class="text-[13px] font-bold text-gray-800 dark:text-gray-200">${escapeHtml(c.name)}</div>
                                    <div class="text-[11px] text-gray-500 flex items-center gap-2">
                                        <span>${escapeHtml(sourceLabels[c.source_type] || c.source_type || '')}</span>
                                        <span>·</span>
                                        <span>${Number(c.item_count || 0)} 个项目</span>
                                        <span>·</span>
                                        <span>评分 ≥ ${escapeHtml(String(c.min_rating ?? 0))}</span>
                                    </div>
                                </div>
                            </div>
                            <div class="flex items-center gap-2">
                                <span class="text-[10px] px-2 py-1 rounded-full ${statusClass}">${statusText}</span>
                                <button onclick="smartCollectionSync(${Number(c.id)})" class="text-[11px] font-bold text-brand-500 hover:text-brand-600 px-2 py-1 rounded-lg hover:bg-brand-50 dark:hover:bg-brand-500/10 transition-colors"><i class="fa-solid fa-sync"></i></button>
                                <button onclick="smartCollectionEdit(${Number(c.id)})" class="text-[11px] font-bold text-gray-500 hover:text-brand-500 px-2 py-1 rounded-lg hover:bg-gray-100 dark:hover:bg-white/5 transition-colors"><i class="fa-solid fa-pen"></i></button>
                                <button data-id="${Number(c.id)}" data-name="${escapeHtml(c.name)}" onclick="smartCollectionDelete(+this.dataset.id, this.dataset.name)" class="text-[11px] font-bold text-gray-500 hover:text-red-500 px-2 py-1 rounded-lg hover:bg-red-50 dark:hover:bg-red-500/10 transition-colors"><i class="fa-solid fa-trash"></i></button>
                            </div>
                        </div>`;
                    }).join('');
                }
            }

            // 渲染日志
            const logsEl = document.getElementById('smart-collections-logs');
            if (logsRes.ok && (logsData.status === 'success' || logsData.success) && logsData.data && logsData.data.length > 0) {
                logsEl.innerHTML = logsData.data.map(log => {
                    const statusClass = log.status === 'success' ? 'text-green-500' : (log.status === 'error' ? 'text-red-500' : 'text-amber-500');
                    const icon = log.status === 'success' ? '✓' : (log.status === 'error' ? '✗' : '⚠');
                    return `<div class="flex items-center justify-between p-2 border-b border-gray-100 dark:border-white/5 last:border-0">
                        <div class="flex items-center gap-2">
                            <span class="${statusClass}">${icon}</span>
                            <div>
                                <div class="text-[11px] text-gray-700 dark:text-gray-300">${escapeHtml(log.collection_name || '系统')} - ${escapeHtml(log.action)}</div>
                                <div class="text-[10px] text-gray-400">${escapeHtml(log.message)}</div>
                            </div>
                        </div>
                        <div class="text-[10px] text-gray-400">${escapeHtml(log.created_at || '')}</div>
                    </div>`;
                }).join('');

                // 更新上次同步时间
                const lastLog = logsData.data.find(l => l.action === 'sync' && l.status === 'success');
                if (lastLog) {
                    document.getElementById('smart-collections-sync-info').textContent = `上次同步: ${lastLog.created_at}`;
                }
            } else {
                logsEl.innerHTML = '<div class="text-center py-6 text-gray-400 text-[12px]">暂无日志</div>';
            }
        } catch (e) {
            console.error('加载智能合集失败:', e);
        }
    }

    function smartCollectionsCreateNew() {
        document.getElementById('smart-collection-edit-title').textContent = '新建合集';
        document.getElementById('smart-collection-id').value = '';
        document.getElementById('smart-collection-name').value = '';
        document.getElementById('smart-collection-source-type').value = 'tmdb_movie_trending';
        document.getElementById('smart-collection-min-rating').value = '7.0';
        document.getElementById('smart-collection-update-mode').value = 'incremental';
        document.getElementById('smart-collection-enabled').checked = true;
        document.getElementById('smart-collection-custom-items').classList.add('hidden');

        const modal = document.getElementById('smart-collection-edit-modal');
        const content = document.getElementById('smart-collection-edit-content');
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
    }

    async function smartCollectionEdit(collectionId) {
        try {
            const res = await fetch(`/api/plugins/smart_collections/collection/${collectionId}`);
            const data = await res.json();

            if (data.status !== 'success') {
                showToast('error', '获取失败', '请稍后重试');
                return;
            }

            const c = data.data;
            document.getElementById('smart-collection-edit-title').textContent = '编辑合集';
            document.getElementById('smart-collection-id').value = c.id;
            document.getElementById('smart-collection-name').value = c.name;
            document.getElementById('smart-collection-source-type').value = c.source_type;
            document.getElementById('smart-collection-min-rating').value = c.min_rating;
            document.getElementById('smart-collection-update-mode').value = c.update_mode;
            document.getElementById('smart-collection-enabled').checked = c.is_enabled;

            if (c.source_type === 'custom') {
                document.getElementById('smart-collection-custom-items').classList.remove('hidden');
                document.getElementById('smart-collection-item-ids').value = (c.items || []).map(i => i.item_id).join(', ');
            } else {
                document.getElementById('smart-collection-custom-items').classList.add('hidden');
            }

            const modal = document.getElementById('smart-collection-edit-modal');
            const content = document.getElementById('smart-collection-edit-content');
            modal.classList.remove('hidden'); modal.classList.add('flex');
            setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
        } catch (e) {
            console.error('获取合集详情失败:', e);
        }
    }

    function closeSmartCollectionEdit() {
        const modal = document.getElementById('smart-collection-edit-modal');
        const content = document.getElementById('smart-collection-edit-content');
        modal.classList.add('opacity-0'); content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    function smartCollectionSourceChange() {
        const sourceType = document.getElementById('smart-collection-source-type').value;
        const customItems = document.getElementById('smart-collection-custom-items');
        if (sourceType === 'custom') {
            customItems.classList.remove('hidden');
        } else {
            customItems.classList.add('hidden');
        }
    }

    async function smartCollectionSave() {
        const id = document.getElementById('smart-collection-id').value;
        const name = document.getElementById('smart-collection-name').value.trim();
        const sourceType = document.getElementById('smart-collection-source-type').value;
        const minRatingInput = document.getElementById('smart-collection-min-rating').value;
        const minRating = minRatingInput !== '' ? parseFloat(minRatingInput) : 7.0;
        const updateMode = document.getElementById('smart-collection-update-mode').value;
        const isEnabled = document.getElementById('smart-collection-enabled').checked;
        const itemIds = sourceType === 'custom' ? document.getElementById('smart-collection-item-ids').value.trim() : '';

        if (!name) {
            showToast('warning', '提示', '请输入合集名称');
            return;
        }

        const data = {
            name,
            source_type: sourceType,
            min_rating: minRating,
            update_mode: updateMode,
            is_enabled: isEnabled,
            source_config: sourceType === 'custom' ? { item_ids: itemIds.split(',').map(id => id.trim()).filter(id => id) } : {}
        };

        try {
            const url = id ? `/api/plugins/smart_collections/collection/${id}` : '/api/plugins/smart_collections/collection';
            const method = id ? 'PUT' : 'POST';

            const res = await fetch(url, {
                method,
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(data)
            });

            const result = await res.json();
            if (result.status === 'success') {
                closeSmartCollectionEdit();
                smartCollectionsRefreshList();
            } else {
                showToast('error', '保存失败', result.message || '请稍后重试');
            }
        } catch (e) {
            console.error('保存合集失败:', e);
            showToast('error', '网络异常', '请稍后重试');
        }
    }

    async function smartCollectionDelete(collectionId, name) {
        const confirmed = await showConfirm({type: 'danger', title: '删除合集', message: `确定要删除合集"${name}"吗？`, confirmText: '删除'}); if (!confirmed) return;

        try {
            const res = await fetch(`/api/plugins/smart_collections/collection/${collectionId}`, { method: 'DELETE' });
            const result = await res.json();

            if (result.status === 'success') {
                smartCollectionsRefreshList();
            } else {
                showToast('error', '删除失败', result.message || '请稍后重试');
            }
        } catch (e) {
            console.error('删除合集失败:', e);
        }
    }

    async function smartCollectionSync(collectionId) {
        try {
            const res = await fetch(`/api/plugins/smart_collections/collection/${collectionId}/sync`, { method: 'POST' });
            const result = await res.json();

            if (res.ok && (result.status === 'success' || result.success)) {
                smartCollectionsRefreshList();
            } else {
                showToast('error', '同步失败', result.message || result.msg || result.error || '智能合集已归档停用');
            }
        } catch (e) {
            console.error('同步合集失败:', e);
        }
    }

    async function smartCollectionsSyncAll() {
        const btn = document.getElementById('smart-collections-sync-btn');
        const originalHtml = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 同步中...';

        try {
            const res = await fetch('/api/plugins/smart_collections/sync_all', { method: 'POST' });
            const result = await res.json();

            if (res.ok && (result.status === 'success' || result.success)) {
                btn.innerHTML = '<i class="fa-solid fa-check"></i> 同步完成';
                setTimeout(() => {
                    btn.innerHTML = originalHtml;
                    btn.disabled = false;
                }, 2000);
                smartCollectionsRefreshList();
            } else {
                showToast('error', '同步失败', result.message || result.msg || result.error || '智能合集已归档停用');
                btn.innerHTML = originalHtml;
                btn.disabled = false;
            }
        } catch (e) {
            console.error('同步全部失败:', e);
            btn.innerHTML = originalHtml;
            btn.disabled = false;
        }
    }

    // ==========================================

window.PluginPanelLoader.register('smart_collections', { open: window.openSmartCollectionsPanel });
