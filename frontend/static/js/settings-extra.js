// 🔥 PWA 设置相关函数
let pwaIcons = [];
let selectedPwaIcon = 'default';

function openPwaModal() {
    const modal = document.getElementById('pwa-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    loadPwaIcons();
}

function closePwaModal() {
    const modal = document.getElementById('pwa-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

async function loadPwaIcons() {
    try {
        const res = await fetch('/api/pwa/config');
        const json = await res.json();
        if (json.status === 'success') {
            pwaIcons = json.icons;
            selectedPwaIcon = json.config.default_icon || 'default';
            document.getElementById('pwa-app-name-input').value = json.config.app_name || '';
            renderPwaIcons();
        }
    } catch (e) {
        console.error('加载 PWA 图标失败', e);
        showSettingsToast('加载 PWA 图标失败', 'error');
    }
}

async function saveAppName() {
    const appName = document.getElementById('pwa-app-name-input').value;
    const btn = document.getElementById('pwa-name-btn');
    btn.disabled = true;
    btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>';

    try {
        const res = await fetch('/api/pwa/set_app_name', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                app_name: appName,
                app_short_name: appName.split(' - ')[0] || appName
            })
        });
        const json = await res.json();

        if (json.status === 'success') {
            showSettingsToast('应用名称已保存', 'success');
        } else {
            showSettingsToast(json.detail || '保存失败', 'error');
        }
    } catch (e) {
        showSettingsToast('保存失败', 'error');
    }

    btn.disabled = false;
    btn.innerHTML = '保存';
}

function renderPwaIcons() {
    const grid = document.getElementById('pwa-icons-grid');
    grid.innerHTML = '';

    pwaIcons.forEach(icon => {
        const div = document.createElement('div');
        div.className = `relative p-3 rounded-xl border-2 cursor-pointer transition-all ${selectedPwaIcon === icon.id ? 'border-pink-500 bg-pink-50 dark:bg-pink-500/10' : 'border-gray-200 dark:border-white/10 bg-white dark:bg-white/5 hover:border-pink-300'}`;
        div.onclick = () => setDefaultIcon(icon.id);

        const isCustom = icon.id.startsWith('custom_icon_');

        const safeUrl = escapeHtml(icon.url);
        const safeName = escapeHtml(icon.name);
        const safeId = escapeHtml(icon.id);
        div.innerHTML = `
            <img src="${safeUrl}" loading="lazy" decoding="async" class="w-full aspect-square rounded-lg object-cover shadow-md mb-2">
            <div class="text-xs font-bold text-gray-800 dark:text-white truncate">${safeName}</div>
            ${selectedPwaIcon === icon.id ? '<div class="absolute top-2 right-2 w-5 h-5 bg-pink-500 rounded-full flex items-center justify-center"><i class="fa-solid fa-check text-white text-xs"></i></div>' : ''}
            ${isCustom ? `<button onclick="event.stopPropagation(); deletePwaIcon(this.dataset.iconId)" data-icon-id="${safeId}" class="absolute top-2 left-2 w-5 h-5 bg-red-500 rounded-full flex items-center justify-center hover:bg-red-600"><i class="fa-solid fa-trash text-white text-xs"></i></button>` : ''}
        `;
        grid.appendChild(div);
    });
}

async function setDefaultIcon(iconId) {
    try {
        const res = await fetch('/api/pwa/set_default_icon', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ icon_id: iconId })
        });
        const json = await res.json();

        if (json.status === 'success') {
            selectedPwaIcon = iconId;
            renderPwaIcons();
            showSettingsToast('已设置默认图标', 'success');
        } else {
            showSettingsToast(json.detail || '设置失败', 'error');
        }
    } catch (e) {
        showSettingsToast('设置失败', 'error');
    }
}

// ==================== 🔒 审计日志 ====================
let auditActions = {};

async function openAuditModal() {
    document.getElementById('audit-modal').classList.remove('hidden');
    document.getElementById('audit-modal').classList.add('flex');
    await loadAuditActions();
    await loadAuditLogs();
}

function closeAuditModal() {
    document.getElementById('audit-modal').classList.add('hidden');
    document.getElementById('audit-modal').classList.remove('flex');
}

async function loadAuditActions() {
    try {
        const res = await fetch('/api/audit/actions');
        const data = await res.json();
        if (data.status === 'success') {
            auditActions = data.data;
            const select = document.getElementById('audit-action');
            let optsHtml = '<option value="">全部操作</option>';
            for (const [key, name] of Object.entries(auditActions)) {
                optsHtml += `<option value="${escapeHtml(key)}">${escapeHtml(name)}</option>`;
            }
            select.innerHTML = optsHtml;
        }
    } catch (e) {
        console.error('加载操作类型失败:', e);
        showSettingsToast('加载审计操作类型失败', 'error');
    }
}

async function loadAuditLogs() {
    const days = document.getElementById('audit-days').value;
    const action = document.getElementById('audit-action').value;
    const user = document.getElementById('audit-user').value.trim();

    const params = new URLSearchParams({ days, limit: 100 });
    if (action) params.append('action', action);
    if (user) params.append('user_id', user);

    const container = document.getElementById('audit-logs-container');
    container.innerHTML = '<div class="text-center text-gray-400 py-8"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载中...</div>';

    try {
        const res = await fetch(`/api/audit/logs?${params}`);
        const data = await res.json();

        if (data.status === 'success' && data.data.length > 0) {
            container.innerHTML = `<div class="space-y-2">
                ${data.data.map(log => {
                    // 解析详情
                    let details = log.details || {};
                    let page = details.page || log.resource_type || '';
                    let changedFields = details.changed_fields || details.changed_sensitive_fields || [];
                    let otherChanges = details.other_changes || [];

                    // 构建详情显示
                    let detailHtml = '';
                    if (page) {
                        detailHtml += `<span class="text-xs px-2 py-0.5 rounded bg-blue-100 dark:bg-blue-500/20 text-blue-600 dark:text-blue-400">${escapeHtml(page)}</span> `;
                    }
                    if (changedFields.length > 0) {
                        detailHtml += `<span class="text-xs text-orange-500">修改: ${escapeHtml(changedFields.join(', '))}</span> `;
                    }
                    if (otherChanges.length > 0) {
                        detailHtml += `<span class="text-xs text-gray-500">${escapeHtml(otherChanges.join(', '))}</span>`;
                    }

                    return `
                    <div class="flex items-center gap-3 p-3 rounded-xl bg-gray-50 dark:bg-white/5 hover:bg-gray-100 dark:hover:bg-white/10 transition cursor-pointer" onclick='showAuditDetail(${JSON.stringify(log).replace(/'/g, "&#39;")})'>
                        <div class="w-8 h-8 rounded-lg ${log.status === 'success' ? 'bg-green-100 dark:bg-green-500/20 text-green-600' : 'bg-red-100 dark:bg-red-500/20 text-red-600'} flex items-center justify-center shrink-0">
                            <i class="fa-solid ${log.status === 'success' ? 'fa-check' : 'fa-times'} text-sm"></i>
                        </div>
                        <div class="flex-1 min-w-0">
                            <div class="flex items-center gap-2 flex-wrap">
                                <span class="text-sm font-medium text-gray-800 dark:text-gray-200">${escapeHtml(auditActions[log.action] || log.action)}</span>
                                ${log.user_name ? `<span class="text-xs text-gray-500">by ${escapeHtml(log.user_name)}</span>` : ''}
                                ${detailHtml}
                            </div>
                            <div class="text-xs text-gray-400 mt-0.5">
                                ${escapeHtml(log.datetime || '-')} · ${escapeHtml(log.ip_address || '-')}
                            </div>
                        </div>
                        <i class="fa-solid fa-chevron-right text-gray-400 text-xs"></i>
                    </div>`;
                }).join('')}
            </div>`;
        } else {
            container.innerHTML = '<div class="text-center text-gray-400 py-8"><i class="fa-solid fa-inbox mr-2"></i>暂无记录</div>';
        }
    } catch (e) {
        container.innerHTML = '<div class="text-center text-red-400 py-8"><i class="fa-solid fa-exclamation-circle mr-2"></i>加载失败</div>';
    }
}

function showAuditDetail(log) {
    let msg = `操作: ${auditActions[log.action] || log.action}\n`;
    msg += `时间: ${log.datetime}\n`;
    msg += `用户: ${log.user_name || '-'}\n`;
    msg += `IP: ${log.ip_address || '-'}\n`;
    msg += `状态: ${log.status === 'success' ? '成功' : '失败'}\n`;
    if (log.details) {
        msg += `\n详细信息:\n${JSON.stringify(log.details, null, 2)}`;
    }
    window.showConfirm({type:'info',title:'审计日志详情',message:msg,confirmText:'关闭',hideCancel:true});
}

async function uploadPwaIcons() {
    const fileInput = document.getElementById('pwa-icon-file');
    const files = fileInput.files;
    if (!files || files.length === 0) {
        showSettingsToast('请选择图片文件', 'error');
        return;
    }

    const btn = document.getElementById('pwa-upload-btn');
    btn.disabled = true;
    btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i>';

    let successCount = 0;
    let failCount = 0;

    for (let i = 0; i < files.length; i++) {
        const file = files[i];
        try {
            const formData = new FormData();
            formData.append('file', file);

            const res = await fetch('/api/pwa/upload_icon', {
                method: 'POST',
                body: formData
            });
            const json = await res.json();

            if (json.status === 'success') {
                pwaIcons.push(json.icon);
                successCount++;
            } else {
                failCount++;
            }
        } catch (e) {
            failCount++;
        }
    }

    renderPwaIcons();

    if (successCount > 0 && failCount === 0) {
        showSettingsToast(`成功上传 ${successCount} 个图标`, 'success');
    } else if (successCount > 0 && failCount > 0) {
        showSettingsToast(`上传完成：成功 ${successCount} 个，失败 ${failCount} 个`, 'warning');
    } else {
        showSettingsToast('上传失败', 'error');
    }

    fileInput.value = ''; // 清空文件选择
    btn.disabled = false;
    btn.innerHTML = '上传';
}

async function deletePwaIcon(iconId) {
    if (!await window.showConfirm({type:'danger',title:'删除 PWA 图标',message:'删除后客户端将无法继续使用这个图标资源。',confirmText:'确认删除'})) return;

    try {
        const res = await fetch(`/api/pwa/delete_icon/${iconId}`, {
            method: 'DELETE'
        });
        const json = await res.json();

        if (json.status === 'success') {
            pwaIcons = pwaIcons.filter(i => i.id !== iconId);
            if (selectedPwaIcon === iconId) {
                selectedPwaIcon = 'default';
            }
            renderPwaIcons();
            showSettingsToast('图标已删除', 'success');
        } else {
            showSettingsToast(json.detail || '删除失败', 'error');
        }
    } catch (e) {
        showSettingsToast('删除失败', 'error');
    }
}

// ========== 浮动保存按钮 ==========
const floatingBtn = document.getElementById('floating-save-btn');
const topBtn = document.getElementById('top-save-btn');
if (floatingBtn && topBtn) {
    const observer = new IntersectionObserver((entries) => {
        entries.forEach(entry => {
            if (entry.isIntersecting) {
                floatingBtn.classList.remove('opacity-100', 'translate-y-0', 'pointer-events-auto');
                floatingBtn.classList.add('opacity-0', 'translate-y-4', 'pointer-events-none');
            } else {
                floatingBtn.classList.remove('opacity-0', 'translate-y-4', 'pointer-events-none');
                floatingBtn.classList.add('opacity-100', 'translate-y-0', 'pointer-events-auto');
            }
        });
    }, { threshold: 0 });
    observer.observe(topBtn);
}
