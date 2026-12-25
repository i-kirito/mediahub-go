    // 用户信息备份面板
    // ==========================================
    let userBackupTempFilename = null;
    let userBackupPreviewData = null;
    let userBackupAllUsers = [];  // 所有用户数据
    let userBackupAllDiffs = [];  // 所有差异详情（用于点击查看）
    let userBackupDiffUsers = []; // 有差异的用户ID列表
    let userBackupShowOnlyDiff = false;  // 是否只显示有差异的用户

    function openUserBackupPanel() {
        const modal = document.getElementById('user-backup-panel-modal');
        const content = document.getElementById('user-backup-panel-content');
        modal.classList.remove('hidden'); modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
        userBackupRefreshList();
        userBackupLoadConfig();
        userBackupSetupUpload();
    }

    function closeUserBackupPanel() {
        const modal = document.getElementById('user-backup-panel-modal');
        const content = document.getElementById('user-backup-panel-content');
        modal.classList.add('opacity-0'); content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    async function userBackupLoadConfig() {
        try {
            const res = await fetch('/api/plugins/user_backup/config');
            const data = await res.json();

            if (data.status === 'success' && data.data) {
                // API 返回的是 values 字段
                const config = data.data.values || {};
                // 定时配置
                document.getElementById('user-backup-interval').value = config.backup_interval || 'disabled';
                document.getElementById('user-backup-time').value = config.backup_time || '03:00';
                document.getElementById('user-backup-keep').value = config.keep_count || 5;
                // WebDAV 配置
                document.getElementById('user-backup-webdav-enabled').checked = config.webdav_enabled === true;
                document.getElementById('user-backup-webdav-url').value = config.webdav_url || '';
                document.getElementById('user-backup-webdav-user').value = config.webdav_user || '';
                const pwdInput = document.getElementById('user-backup-webdav-password');
                pwdInput.value = '';
                pwdInput.placeholder = config.has_webdav_password ? '已加密保存（留空保留原值）' : '密码';
                document.getElementById('user-backup-webdav-path').value = config.webdav_path || '/backups/embypulse/';
            }
        } catch (e) {
            console.error('加载配置失败:', e);
        }
    }

    async function userBackupSaveSchedule() {
        const btn = document.getElementById('user-backup-schedule-btn');
        const originalHtml = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>';

        try {
            const pwdVal = document.getElementById('user-backup-webdav-password').value;
            const config = {
                backup_interval: document.getElementById('user-backup-interval').value,
                backup_time: document.getElementById('user-backup-time').value,
                keep_count: parseInt(document.getElementById('user-backup-keep').value, 10) || 5,
                webdav_enabled: document.getElementById('user-backup-webdav-enabled').checked,
                webdav_url: document.getElementById('user-backup-webdav-url').value,
                webdav_user: document.getElementById('user-backup-webdav-user').value,
                webdav_path: document.getElementById('user-backup-webdav-path').value,
            };
            if (pwdVal.trim() !== '') config.webdav_password = pwdVal;

            const res = await fetch('/api/plugins/user_backup/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(config)
            });
            const data = await res.json();

            if (res.ok && (data.status === 'success' || data.success)) {
                showToast('success', '保存成功', '定时备份设置已保存');
            } else {
                showToast('error', '保存失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '保存失败', e.message);
        } finally {
            btn.disabled = false;
            btn.innerHTML = originalHtml;
        }
    }

    async function userBackupRefreshList() {
        const listEl = document.getElementById('user-backup-list');
        const countEl = document.getElementById('user-backup-list-count');
        listEl.innerHTML = '<div class="text-center py-8 text-gray-400 text-[12px]"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载中...</div>';

        try {
            const res = await fetch('/api/plugins/user_backup/list');
            const data = await res.json();

            if (data.status === 'success') {
                const backups = data.data || [];
                countEl.textContent = `共 ${backups.length} 个备份`;

                if (backups.length === 0) {
                    listEl.innerHTML = '<div class="text-center py-8 text-gray-400 text-[12px]">暂无备份，点击"立即备份"创建</div>';
                    return;
                }

                listEl.innerHTML = backups.map(b => {
                    const sizeKB = Math.round(b.size / 1024);
                    const sizeText = sizeKB > 1024 ? `${Math.round(sizeKB / 1024)} MB` : `${sizeKB} KB`;
                    return `<div class="flex items-center justify-between p-3 rounded-lg bg-white dark:bg-gray-800/50 border border-gray-100 dark:border-white/5 hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
                        <div class="flex items-center gap-3">
                            <div class="w-9 h-9 rounded-lg bg-gradient-to-br from-blue-500 to-cyan-500 flex items-center justify-center shrink-0">
                                <i class="fa-solid fa-file-excel text-white text-[13px]"></i>
                            </div>
                            <div>
                                <div class="text-[13px] font-bold text-gray-800 dark:text-gray-200">${escapeHtml(b.filename)}</div>
                                <div class="text-[11px] text-gray-500">${escapeHtml(b.created_at || '')} · ${escapeHtml(sizeText)}</div>
                            </div>
                        </div>
                        <div class="flex items-center gap-2">
                            <button data-filename="${escapeHtml(b.filename)}" onclick="userBackupDownload(this.dataset.filename)" class="text-[11px] font-bold text-blue-500 hover:text-blue-600 px-2 py-1 rounded-lg hover:bg-blue-50 dark:hover:bg-blue-500/10 transition-colors"><i class="fa-solid fa-download"></i></button>
                            <button data-filename="${escapeHtml(b.filename)}" onclick="userBackupDelete(this.dataset.filename)" class="text-[11px] font-bold text-gray-500 hover:text-red-500 px-2 py-1 rounded-lg hover:bg-red-50 dark:hover:bg-red-500/10 transition-colors"><i class="fa-solid fa-trash"></i></button>
                        </div>
                    </div>`;
                }).join('');
            } else {
                listEl.innerHTML = `<div class="text-center py-8 text-red-500 text-[12px]">${escapeHtml(data.message) || '加载失败'}</div>`;
            }
        } catch (e) {
            listEl.innerHTML = `<div class="text-center py-8 text-red-500 text-[12px]">加载失败: ${escapeHtml(e.message)}</div>`;
        }
    }

    async function userBackupCreate() {
        const btn = document.getElementById('user-backup-create-btn');
        const originalHtml = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 备份中...';

        try {
            const res = await fetch('/api/plugins/user_backup/create', { method: 'POST' });
            const data = await res.json();

            if (data.status === 'success') {
                const result = data.data;
                let msg = `备份成功！\n文件: ${result.filename}\n大小: ${Math.round(result.size / 1024)} KB`;
                if (result.webdav_uploaded) {
                    msg += '\n✓ 已同步到 WebDAV';
                }
                showToast('success', '备份成功', msg);
                userBackupRefreshList();
            } else {
                showToast('error', '备份失败', data.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '备份失败', e.message);
        } finally {
            btn.disabled = false;
            btn.innerHTML = originalHtml;
        }
    }

    function userBackupDownload(filename) {
        window.open(`/api/plugins/user_backup/download/${encodeURIComponent(filename)}`, '_blank');
    }

    async function userBackupDelete(filename) {
        const confirmed = await showConfirm({ type: 'warning', title: '删除备份', message: `确定要删除备份文件 "${filename}" 吗？`, confirmText: '删除' }); if (!confirmed) return;

        try {
            const res = await fetch(`/api/plugins/user_backup/delete/${encodeURIComponent(filename)}`, { method: 'DELETE' });
            const data = await res.json();

            if (res.ok && (data.status === 'success' || data.success)) {
                showToast('success', '删除成功', '');
                userBackupRefreshList();
            } else {
                showToast('error', '删除失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '删除失败', e.message);
        }
    }

    // WebDAV 恢复相关函数
    function userBackupSwitchRestoreTab(tab) {
        const localTab = document.getElementById('user-backup-tab-local');
        const webdavTab = document.getElementById('user-backup-tab-webdav');
        const localZone = document.getElementById('user-backup-local-zone');
        const webdavZone = document.getElementById('user-backup-webdav-zone');

        if (tab === 'local') {
            localTab.classList.add('bg-amber-500', 'text-white');
            localTab.classList.remove('text-gray-500');
            webdavTab.classList.remove('bg-amber-500', 'text-white');
            webdavTab.classList.add('text-gray-500');
            localZone.classList.remove('hidden');
            webdavZone.classList.add('hidden');
        } else {
            webdavTab.classList.add('bg-amber-500', 'text-white');
            webdavTab.classList.remove('text-gray-500');
            localTab.classList.remove('bg-amber-500', 'text-white');
            localTab.classList.add('text-gray-500');
            webdavZone.classList.remove('hidden');
            localZone.classList.add('hidden');
            userBackupRefreshWebDAVList();
        }
    }

    async function userBackupRefreshWebDAVList() {
        const listEl = document.getElementById('user-backup-webdav-list');
        listEl.innerHTML = '<div class="text-center py-4 text-gray-400 text-[12px]"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载中...</div>';

        try {
            const res = await fetch('/api/plugins/user_backup/webdav_list');
            const data = await res.json();

            if (data.status === 'success') {
                const backups = data.data || [];

                if (backups.length === 0) {
                    listEl.innerHTML = '<div class="text-center py-4 text-gray-400 text-[12px]">WebDAV 上暂无备份文件</div>';
                    return;
                }

                listEl.innerHTML = backups.map(b => {
                    const sizeKB = Math.round(b.size / 1024);
                    const sizeText = sizeKB > 1024 ? `${Math.round(sizeKB / 1024)} MB` : `${sizeKB} KB`;
                    return `<div class="flex items-center justify-between p-3 rounded-lg bg-gray-50 dark:bg-gray-800/30 border border-gray-100 dark:border-white/5 hover:bg-amber-50 dark:hover:bg-amber-500/10 transition-colors cursor-pointer" data-filename="${escapeHtml(b.filename)}" onclick="userBackupDownloadFromWebDAV(this.dataset.filename)">
                        <div class="flex items-center gap-3">
                            <div class="w-9 h-9 rounded-lg bg-gradient-to-br from-purple-500 to-pink-500 flex items-center justify-center shrink-0">
                                <i class="fa-solid fa-cloud text-white text-[13px]"></i>
                            </div>
                            <div>
                                <div class="text-[13px] font-bold text-gray-800 dark:text-gray-200">${escapeHtml(b.filename)}</div>
                                <div class="text-[11px] text-gray-500">${escapeHtml(b.modified || '')} · ${escapeHtml(sizeText)}</div>
                            </div>
                        </div>
                        <button class="text-[11px] font-bold text-purple-500 hover:text-purple-600 px-2 py-1 rounded-lg">
                            <i class="fa-solid fa-download"></i>
                        </button>
                    </div>`;
                }).join('');
            } else {
                listEl.innerHTML = `<div class="text-center py-4 text-red-500 text-[12px]">${escapeHtml(data.message) || '加载失败'}</div>`;
            }
        } catch (e) {
            listEl.innerHTML = `<div class="text-center py-4 text-red-500 text-[12px]">加载失败: ${escapeHtml(e.message)}</div>`;
        }
    }

    async function userBackupDownloadFromWebDAV(filename) {
        showToast('info', '正在下载', `正在从 WebDAV 下载 ${filename}...`);

        try {
            const res = await fetch('/api/plugins/user_backup/webdav_download', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ filename })
            });
            const data = await res.json();

            if (data.status === 'success') {
                showToast('success', '下载成功', `文件已保存到本地: ${filename}`);
                // 切换到本地上传 Tab，触发文件解析流程
                userBackupSwitchRestoreTab('local');
                // 直接使用本地文件进行恢复预览
                const filepath = data.data.local_path;
                // 模拟上传文件流程
                userBackupProcessLocalFile(filepath, filename);
            } else {
                showToast('error', '下载失败', data.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '下载失败', e.message);
        }
    }

    async function userBackupProcessLocalFile(filepath, filename) {
        // 从本地路径读取文件并解析
        const previewArea = document.getElementById('user-backup-preview-area');
        const uploadZone = document.getElementById('user-backup-upload-zone');

        uploadZone.innerHTML = '<div class="text-center py-4"><i class="fa-solid fa-spinner fa-spin text-xl text-amber-400 mb-2"></i><p class="text-[12px] text-gray-500">正在解析文件...</p></div>';

        try {
            // 使用本地文件路径读取
            const res = await fetch(`/api/plugins/user_backup/download/${encodeURIComponent(filename)}`);
            const blob = await res.blob();

            // 上传解析
            const formData = new FormData();
            formData.append('file', blob, filename);

            const uploadRes = await fetch('/api/plugins/user_backup/upload', {
                method: 'POST',
                body: formData
            });
            const uploadData = await uploadRes.json();

            if (uploadRes.ok && (uploadData.status === 'success' || uploadData.success)) {
                userBackupTempFilename = uploadData.data.temp_filename;
                userBackupPreviewData = uploadData.data;
                userBackupAllUsers = uploadData.data.users || [];

                uploadZone.classList.add('hidden');
                previewArea.classList.remove('hidden');

                document.getElementById('user-backup-total-count').textContent = uploadData.data.user_count || 0;

                const fieldsSelect = document.getElementById('user-backup-fields-select');
                const restoreFields = uploadData.data.restore_fields || [];
                fieldsSelect.innerHTML = restoreFields.map(f => `
                    <label class="flex items-center gap-1.5 cursor-pointer bg-white dark:bg-gray-800/50 rounded-full px-3 py-1.5 border border-gray-100 dark:border-white/5 hover:bg-brand-50 dark:hover:bg-brand-500/10 transition-colors text-[11px]">
                        <input type="checkbox" data-field="${escapeHtml(f.key)}" checked class="w-3.5 h-3.5 rounded border-gray-300 text-brand-500 focus:ring-brand-500" onchange="userBackupLoadPreviewDiffList()">
                        <span class="text-gray-700 dark:text-gray-300">${escapeHtml(f.label)}</span>
                    </label>
                `).join('');

                userBackupRenderUserList();
                userBackupLoadPreviewDiffList();
                showToast('success', '解析成功', `已加载 ${uploadData.data.user_count} 个用户数据`);
            } else {
                showToast('error', '解析失败', uploadData.message || '未知错误');
                userBackupResetUploadZone();
            }
        } catch (e) {
            showToast('error', '处理失败', e.message);
            userBackupResetUploadZone();
        }
    }

    async function userBackupTestWebDAV() {
        const url = document.getElementById('user-backup-webdav-url').value;
        const user = document.getElementById('user-backup-webdav-user').value;
        const password = document.getElementById('user-backup-webdav-password').value;

        if (!url) {
            showToast('error', '请输入地址', '请先输入 WebDAV 地址');
            return;
        }

        try {
            const res = await fetch('/api/plugins/user_backup/webdav_test', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ url, user, password })
            });
            const data = await res.json();

            if (data.status === 'success') {
                showToast('success', '连接成功', 'WebDAV 连接测试成功');
            } else {
                showToast('error', '连接失败', data.message || '未知错误');
            }
        } catch (e) {
            showToast('error', '测试失败', e.message);
        }
    }

    async function userBackupSaveWebDAV() {
        const btn = document.getElementById('user-backup-webdav-save-btn');
        const originalHtml = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>';

        try {
            // 保存所有配置，保留定时备份设置
            const pwdVal = document.getElementById('user-backup-webdav-password').value;
            const config = {
                backup_interval: document.getElementById('user-backup-interval').value,
                backup_time: document.getElementById('user-backup-time').value,
                keep_count: parseInt(document.getElementById('user-backup-keep').value, 10) || 5,
                webdav_enabled: document.getElementById('user-backup-webdav-enabled').checked,
                webdav_url: document.getElementById('user-backup-webdav-url').value,
                webdav_user: document.getElementById('user-backup-webdav-user').value,
                webdav_path: document.getElementById('user-backup-webdav-path').value,
            };
            if (pwdVal.trim() !== '') config.webdav_password = pwdVal;

            const res = await fetch('/api/plugins/user_backup/config', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify(config)
            });
            const data = await res.json();

            if (res.ok && (data.status === 'success' || data.success)) {
                showToast('success', '保存成功', 'WebDAV 配置已保存');
                await userBackupLoadConfig();
            } else {
                showToast('error', '保存失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '保存失败', e.message);
        } finally {
            btn.disabled = false;
            btn.innerHTML = originalHtml;
        }
    }

    function userBackupIsAllowedFile(filename) {
        return /\.(json|csv|xlsx|zip|bak)$/i.test(String(filename || '').trim());
    }

    function userBackupSetupUpload() {
        const dropzone = document.getElementById('user-backup-upload-zone');
        const fileInput = document.getElementById('user-backup-file-input');

        if (!dropzone || !fileInput) return;

        dropzone.onclick = () => {
            const currentInput = document.getElementById('user-backup-file-input');
            if (currentInput) currentInput.click();
        };

        if (dropzone.dataset.uploadBound !== '1') {
            dropzone.dataset.uploadBound = '1';
            dropzone.addEventListener('dragover', (e) => {
                e.preventDefault();
                dropzone.classList.add('border-amber-400', 'bg-amber-50/50');
            });

            dropzone.addEventListener('dragleave', (e) => {
                e.preventDefault();
                dropzone.classList.remove('border-amber-400', 'bg-amber-50/50');
            });

            dropzone.addEventListener('drop', (e) => {
                e.preventDefault();
                dropzone.classList.remove('border-amber-400', 'bg-amber-50/50');
                const files = e.dataTransfer.files;
                if (files.length > 0 && userBackupIsAllowedFile(files[0].name)) {
                    userBackupUploadFile(files[0]);
                } else {
                    showToast('error', '文件格式错误', '仅支持 .json / .csv / .xlsx / .zip / .bak 格式的备份文件');
                }
            });
        }

        fileInput.onchange = (e) => {
            if (e.target.files.length > 0) {
                userBackupUploadFile(e.target.files[0]);
                e.target.value = '';
            }
        };
    }

    async function userBackupUploadFile(file) {
        const localZone = document.getElementById('user-backup-local-zone');
        const previewArea = document.getElementById('user-backup-preview-area');
        const uploadZone = document.getElementById('user-backup-upload-zone');

        uploadZone.innerHTML = '<div class="text-center py-4"><i class="fa-solid fa-spinner fa-spin text-xl text-amber-400 mb-2"></i><p class="text-[12px] text-gray-500">正在解析文件...</p></div>';

        try {
            const formData = new FormData();
            formData.append('file', file);

            const res = await fetch('/api/plugins/user_backup/upload', {
                method: 'POST',
                body: formData
            });
            const data = await res.json();

            if (data.status === 'success') {
                userBackupTempFilename = data.data.temp_filename;
                userBackupPreviewData = data.data;
                userBackupAllUsers = data.data.users || [];

                // 显示预览区域（隐藏整个 local-zone）
                localZone.classList.add('hidden');
                previewArea.classList.remove('hidden');

                // 更新统计
                document.getElementById('user-backup-total-count').textContent = data.data.user_count || 0;

                // 渲染字段选择（紧凑型标签）
                const fieldsSelect = document.getElementById('user-backup-fields-select');
                const restoreFields = data.data.restore_fields || [];
                fieldsSelect.innerHTML = restoreFields.map(f => `
                    <label class="flex items-center gap-1.5 cursor-pointer bg-white dark:bg-gray-800/50 rounded-full px-3 py-1.5 border border-gray-100 dark:border-white/5 hover:bg-brand-50 dark:hover:bg-brand-500/10 transition-colors text-[11px]">
                        <input type="checkbox" data-field="${escapeHtml(f.key)}" checked class="w-3.5 h-3.5 rounded border-gray-300 text-brand-500 focus:ring-brand-500" onchange="userBackupLoadPreviewDiffList()">
                        <span class="text-gray-700 dark:text-gray-300">${escapeHtml(f.label)}</span>
                    </label>
                `).join('');

                // 渲染用户选择（紧凑型）
                userBackupRenderUserList();

                // 加载预览差异（获取差异用户列表）
                userBackupLoadPreviewDiffList();

            } else {
                showToast('error', '解析失败', data.message || '未知错误');
                userBackupResetUploadZone();
            }
        } catch (e) {
            showToast('error', '上传失败', e.message);
            userBackupResetUploadZone();
        }
    }

    function userBackupResetUploadZone() {
        const localZone = document.getElementById('user-backup-local-zone');
        const webdavZone = document.getElementById('user-backup-webdav-zone');
        const previewArea = document.getElementById('user-backup-preview-area');
        const uploadZone = document.getElementById('user-backup-upload-zone');

        previewArea.classList.add('hidden');
        localZone.classList.remove('hidden');
        webdavZone.classList.add('hidden');
        uploadZone.classList.remove('hidden');
        uploadZone.innerHTML = `<input type="file" id="user-backup-file-input" accept=".json,.csv,.xlsx,.zip,.bak" class="hidden">
            <i class="fa-solid fa-cloud-arrow-up text-3xl text-amber-300 dark:text-amber-500/50 mb-2"></i>
            <p class="text-[12px] text-gray-500 dark:text-gray-400">拖拽备份文件（JSON / CSV / XLSX）到这里，或<span class="text-amber-500 font-bold">点击选择</span></p>`;
        userBackupSetupUpload();

        // 重置 Tab 切换
        userBackupSwitchRestoreTab('local');
    }

    function userBackupRenderUserList() {
        const usersSelect = document.getElementById('user-backup-users-select');
        const searchTerm = document.getElementById('user-backup-search').value.toLowerCase();

        let filteredUsers = userBackupAllUsers;

        // 搜索过滤
        if (searchTerm) {
            filteredUsers = filteredUsers.filter(u =>
                (u['用户名'] && u['用户名'].toLowerCase().includes(searchTerm)) ||
                (u['用户ID'] && u['用户ID'].toLowerCase().includes(searchTerm))
            );
        }

        // 只显示有差异的用户
        if (userBackupShowOnlyDiff) {
            filteredUsers = filteredUsers.filter(u => userBackupDiffUsers.includes(u['用户ID']));
        }

        usersSelect.innerHTML = filteredUsers.map(u => {
            const userId = String(u['用户ID'] || u.user_id || '');
            const userName = String(u['用户名'] || u.username || userId.substring(0, 8));

            const diffInfo = userBackupAllDiffs.find(d => d.user_id === userId);
            const isDeleted = diffInfo && diffInfo.is_deleted;
            const hasDiff = userBackupDiffUsers.includes(userId) && !isDeleted;

            const deletedBadge = isDeleted ? `<span class="text-[8px] px-1 py-0.5 rounded bg-red-100 dark:bg-red-500/20 text-red-600 font-bold ml-1">已删除</span>` : '';
            const diffBadge = hasDiff ? `<span data-diff-uid="${escapeHtml(userId)}" class="text-[8px] px-1 py-0.5 rounded bg-orange-100 dark:bg-orange-500/20 text-orange-600 font-bold ml-1 cursor-pointer hover:bg-orange-200" onclick="event.stopPropagation();event.preventDefault();userBackupShowDiffDetail(this.dataset.diffUid)">差异</span>` : '';

            const borderClass = isDeleted ? 'border-red-200 dark:border-red-500/30' : (hasDiff ? 'border-orange-200 dark:border-orange-500/30' : '');

            return `
                <div class="flex items-center gap-1.5 bg-white dark:bg-gray-800/50 rounded-lg px-2 py-1 border border-gray-100 dark:border-white/5 hover:bg-gray-50 dark:hover:bg-white/5 transition-colors ${borderClass}">
                    <label class="flex items-center gap-1.5 cursor-pointer flex-1 min-w-0">
                        <input type="checkbox" data-user-id="${escapeHtml(userId)}" ${hasDiff ? 'checked' : ''} class="w-3.5 h-3.5 rounded border-gray-300 text-brand-500 focus:ring-brand-500" onchange="userBackupUpdateSelectedCount()">
                        <span class="text-[11px] text-gray-700 dark:text-gray-300 truncate flex-1 ${isDeleted ? 'text-red-500' : ''}">${escapeHtml(userName)}</span>
                    </label>
                    ${deletedBadge}
                    ${diffBadge}
                </div>
            `;
        }).join('');

        // 更新显示信息
        document.getElementById('user-backup-users-info').textContent = `显示 ${filteredUsers.length} / ${userBackupAllUsers.length} 个用户`;
        userBackupUpdateSelectedCount();
    }

    async function userBackupLoadPreviewDiffList() {
        if (!userBackupTempFilename) return;

        // 获取选中的字段
        const selectedFields = Array.from(document.querySelectorAll('#user-backup-fields-select input:checked')).map(cb => cb.dataset.field);

        try {
            const res = await fetch('/api/plugins/user_backup/preview', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ filename: userBackupTempFilename, fields: selectedFields })
            });
            const data = await res.json();

            if (data.status === 'success') {
                const diffs = data.data.diffs || [];
                userBackupAllDiffs = diffs;  // 保存所有差异详情
                userBackupDiffUsers = diffs.map(d => d.user_id);

                // 更新统计
                document.getElementById('user-backup-diff-count').textContent = data.data.diff_count || 0;

                // 重新渲染用户列表
                userBackupRenderUserList();
            } else {
                console.error('预览差异失败:', data.message);
            }
        } catch (e) {
            console.error('预览差异失败:', e);
        }
    }

    function userBackupShowDiffDetail(userId) {
        const diff = userBackupAllDiffs.find(d => d.user_id === userId);
        if (!diff) return;

        const modal = document.getElementById('user-backup-diff-modal');
        const content = document.getElementById('user-backup-diff-content');
        const title = document.getElementById('user-backup-diff-title');
        const body = document.getElementById('user-backup-diff-body');

        // 已删除用户显示特殊标题
        if (diff.is_deleted) {
            title.innerHTML = `<i class="fa-solid fa-user-slash text-red-500 mr-2"></i>${escapeHtml(diff.name) || userId.substring(0, 8)} - <span class="text-red-500">已删除</span>`;
            body.innerHTML = `<div class="text-center py-6">
                <div class="text-red-500 text-lg mb-2"><i class="fa-solid fa-trash mr-2"></i>该用户已被删除</div>
                <div class="text-gray-500 text-[12px] mb-4">备份文件中存在此用户数据，但本地已无该用户</div>
                <div class="bg-red-50 dark:bg-red-500/10 rounded-lg p-3 border border-red-100 dark:border-red-500/20">
                    <div class="text-[12px] text-red-600">恢复时将重新创建该用户（覆盖模式）</div>
                </div>
            </div>`;
        } else {
            title.innerHTML = `<i class="fa-solid fa-user text-amber-500 mr-2"></i>${escapeHtml(diff.name) || userId.substring(0, 8)} - 差异详情`;

            if (diff.changes && diff.changes.length > 0) {
                body.innerHTML = `<div class="space-y-2">
                    <div class="text-[11px] text-gray-500 mb-3">以下字段与本地数据存在差异：</div>
                    ${diff.changes.map(c => `
                        <div class="bg-gray-50 dark:bg-gray-800/50 rounded-lg p-3 border border-gray-100 dark:border-white/5">
                            <div class="text-[13px] font-bold text-gray-800 dark:text-gray-200 mb-2">${escapeHtml(c.field_label)}</div>
                            <div class="flex items-center gap-3 text-[12px]">
                                <div class="flex-1">
                                    <div class="text-gray-400 mb-1">本地值</div>
                                    <div class="text-gray-700 dark:text-gray-300 font-medium bg-white dark:bg-black/20 rounded px-2 py-1">${escapeHtml(c.current_value)}</div>
                                </div>
                                <i class="fa-solid fa-arrow-right text-gray-300"></i>
                                <div class="flex-1">
                                    <div class="text-gray-400 mb-1">备份值</div>
                                    <div class="text-amber-600 dark:text-amber-400 font-medium bg-amber-50 dark:bg-amber-500/10 rounded px-2 py-1">${escapeHtml(c.backup_value)}</div>
                                </div>
                            </div>
                        </div>
                    `).join('')}
                </div>`;
            } else {
                body.innerHTML = '<div class="text-center text-gray-400 py-4">该用户数据与本地一致，无差异</div>';
            }
        }

        modal.classList.remove('hidden');
        modal.classList.add('flex');
        setTimeout(() => { modal.classList.remove('opacity-0'); content.classList.remove('scale-95'); }, 10);
    }

    function closeUserBackupDiffModal() {
        const modal = document.getElementById('user-backup-diff-modal');
        const content = document.getElementById('user-backup-diff-content');
        modal.classList.add('opacity-0');
        content.classList.add('scale-95');
        setTimeout(() => { modal.classList.add('hidden'); modal.classList.remove('flex'); }, 300);
    }

    function userBackupFilterUsers() {
        userBackupRenderUserList();
    }

    function userBackupToggleShowDiff() {
        userBackupShowOnlyDiff = !userBackupShowOnlyDiff;
        const btn = document.getElementById('user-backup-toggle-diff-btn');
        if (userBackupShowOnlyDiff) {
            btn.innerHTML = '<i class="fa-solid fa-filter mr-1"></i>显示全部';
            btn.classList.add('text-orange-500');
        } else {
            btn.innerHTML = '<i class="fa-solid fa-filter mr-1"></i>只显示有差异';
            btn.classList.remove('text-orange-500');
        }
        userBackupRenderUserList();
    }

    function userBackupSelectAllFields() {
        document.querySelectorAll('#user-backup-fields-select input[type="checkbox"]').forEach(cb => cb.checked = true);
        userBackupLoadPreviewDiffList();
    }

    function userBackupSelectNoneFields() {
        document.querySelectorAll('#user-backup-fields-select input[type="checkbox"]').forEach(cb => cb.checked = false);
        userBackupLoadPreviewDiffList();
    }

    function userBackupSelectAllUsers() {
        document.querySelectorAll('#user-backup-users-select input[type="checkbox"]').forEach(cb => cb.checked = true);
        userBackupUpdateSelectedCount();
    }

    function userBackupSelectNoneUsers() {
        document.querySelectorAll('#user-backup-users-select input[type="checkbox"]').forEach(cb => cb.checked = false);
        userBackupUpdateSelectedCount();
    }

    function userBackupSelectDiffUsers() {
        document.querySelectorAll('#user-backup-users-select input[type="checkbox"]').forEach(cb => {
            const userId = cb.dataset.userId;
            cb.checked = userBackupDiffUsers.includes(userId);
        });
        userBackupUpdateSelectedCount();
    }

    function userBackupUpdateSelectedCount() {
        const count = document.querySelectorAll('#user-backup-users-select input:checked').length;
        document.getElementById('user-backup-selected-count').textContent = count;
        document.getElementById('user-backup-restore-count').textContent = count;
    }

    function userBackupCancelUpload() {
        userBackupResetUploadZone();
        userBackupTempFilename = null;
        userBackupPreviewData = null;
        userBackupAllUsers = [];
        userBackupAllDiffs = [];
        userBackupDiffUsers = [];
        userBackupShowOnlyDiff = false;
    }

    async function userBackupExecuteRestore() {
        if (!userBackupTempFilename) {
            showToast('error', '请先上传文件', '请先上传备份文件');
            return;
        }

        // 获取恢复模式
        const mode = document.querySelector('input[name="user-backup-mode"]:checked').value;

        // 获取选中的字段
        const fields = Array.from(document.querySelectorAll('#user-backup-fields-select input:checked')).map(cb => cb.dataset.field);

        // 获取选中的用户
        const userIds = Array.from(document.querySelectorAll('#user-backup-users-select input:checked')).map(cb => cb.dataset.userId);

        if (fields.length === 0) {
            showToast('error', '请选择字段', '请至少选择一个要恢复的字段');
            return;
        }

        if (userIds.length === 0) {
            showToast('error', '请选择用户', '请至少选择一个要恢复的用户');
            return;
        }

        const modeText = mode === 'overwrite' ? '覆盖恢复（完全替换）' : '增量恢复（保留本地新增）';
        const confirmed = await showConfirm({type: 'danger', title: '执行恢复', message: `模式: ${modeText}\n用户: ${userIds.length} 个\n字段: ${fields.length} 个\n此操作将修改用户数据！`, confirmText: '恢复'});
        if (!confirmed) return;

        const btn = document.getElementById('user-backup-restore-btn');
        const originalHtml = btn.innerHTML;
        btn.disabled = true;
        btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 恢复中...';

        try {
            const normalizedMode = mode === 'increment' ? 'incremental' : mode;
            const res = await fetch('/api/plugins/user_backup/restore', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({
                    filename: userBackupTempFilename,
                    mode: normalizedMode,
                    confirm: true,
                    fields,
                    user_ids: userIds
                })
            });
            const data = await res.json();

            if (res.ok && (data.status === 'success' || data.success)) {
                showToast('success', data.dry_run ? '恢复演练完成' : '恢复成功', data.message || `成功恢复 ${data.data?.success_count ?? data.restored ?? 0} 个用户`);
                userBackupCancelUpload();
            } else {
                showToast('error', '恢复失败', data.message || data.msg || data.error || '未知错误');
            }
        } catch (e) {
            showToast('error', '恢复失败', e.message);
        } finally {
            btn.disabled = false;
            btn.innerHTML = originalHtml;
        }
    }

    document.addEventListener('keydown', e => {
        if (e.key !== 'Escape') return;
        const diffModal = document.getElementById('user-backup-diff-modal');
        if (diffModal && !diffModal.classList.contains('hidden')) {
            closeUserBackupDiffModal();
            return;
        }
        const panelModal = document.getElementById('user-backup-panel-modal');
        if (panelModal && !panelModal.classList.contains('hidden')) {
            closeUserBackupPanel();
        }
    });

    // ==========================================

window.PluginPanelLoader.register('user_backup', { open: window.openUserBackupPanel });
