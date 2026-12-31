let users = [];
let userTemplateOptions = [];
let usersServerManaged = false;
let usersTotal = 0;
let usersTotalPages = 1;
let usersStats = {};
let usersLoadSeq = 0;
let usersLoadController = null;
let userSearchTimer = null;
const USERS_BINDING_OVERVIEW_URL = '/api/manage/115-binding/overview';
let allLibraries = [];
let allRoutes = [];  // 全部线路列表
let selectedDuration = 30;
let currentAvatarUrl = "";
let currentAvatarFile = null;

// 用户标签相关
let allTags = [];  // 全局标签列表
const TAG_COLOR_CLASSES = {
    'red': {'bg': 'bg-red-100', 'text': 'text-red-700', 'dark_bg': 'dark:bg-red-500/20', 'dark_text': 'dark:text-red-400'},
    'orange': {'bg': 'bg-orange-100', 'text': 'text-orange-700', 'dark_bg': 'dark:bg-orange-500/20', 'dark_text': 'dark:text-orange-400'},
    'yellow': {'bg': 'bg-yellow-100', 'text': 'text-yellow-700', 'dark_bg': 'dark:bg-yellow-500/20', 'dark_text': 'dark:text-yellow-400'},
    'green': {'bg': 'bg-green-100', 'text': 'text-green-700', 'dark_bg': 'dark:bg-green-500/20', 'dark_text': 'dark:text-green-400'},
    'blue': {'bg': 'bg-blue-100', 'text': 'text-blue-700', 'dark_bg': 'dark:bg-blue-500/20', 'dark_text': 'dark:text-blue-400'},
    'purple': {'bg': 'bg-purple-100', 'text': 'text-purple-700', 'dark_bg': 'dark:bg-purple-500/20', 'dark_text': 'dark:text-purple-400'},
    'pink': {'bg': 'bg-pink-100', 'text': 'text-pink-700', 'dark_bg': 'dark:bg-pink-500/20', 'dark_text': 'dark:text-pink-400'},
    'gray': {'bg': 'bg-gray-100', 'text': 'text-gray-700', 'dark_bg': 'dark:bg-gray-500/20', 'dark_text': 'dark:text-gray-400'},
};

// ==================== 通知设置浮窗 ====================
let notifySettings = {
    user_register: { enabled: false, channels: [] },
    user_login: { enabled: false, channels: [] },
    user_delete: { enabled: false, channels: [] }
};

function openNotifySettingModal() {
    const modal = document.getElementById('notify-setting-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    loadNotifySettings();
}

function closeNotifySettingModal() {
    const modal = document.getElementById('notify-setting-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

async function loadNotifySettings() {
    try {
        const res = await fetch('/api/notify/rules');
        const json = await res.json();
        if (json.status === 'success') {
            const data = json.data;
            ['user_register', 'user_login', 'user_delete'].forEach(type => {
                if (data[type]) {
                    notifySettings[type] = {
                        enabled: data[type].enabled,
                        channels: data[type].channels || []
                    };
                }
            });
            renderNotifySettings();
        }
    } catch(e) {
        console.error('加载通知设置失败', e);
    }
}

function renderNotifySettings() {
    ['user_register', 'user_login', 'user_delete'].forEach(type => {
        const enabledEl = document.getElementById(`notify-${type.replace('_', '-')}-enabled`);
        if (enabledEl) {
            enabledEl.checked = notifySettings[type].enabled;
            enabledEl.onchange = function() {
                notifySettings[type].enabled = this.checked;
            };
        }
        document.querySelectorAll(`.notify-channel[data-type="${type}"]`).forEach(el => {
            el.checked = notifySettings[type].channels.includes(el.dataset.channel);
            el.onchange = function() {
                const channel = this.dataset.channel;
                if (this.checked) {
                    if (!notifySettings[type].channels.includes(channel)) {
                        notifySettings[type].channels.push(channel);
                    }
                } else {
                    notifySettings[type].channels = notifySettings[type].channels.filter(c => c !== channel);
                }
            };
        });
    });
}

async function saveNotifySettingModal() {
    const rules = {};
    ['user_register', 'user_login', 'user_delete'].forEach(type => {
        const names = { user_register: '用户注册通知', user_login: '用户登录通知', user_delete: '用户删除通知' };
        rules[type] = {
            notify_type: type,
            notify_name: names[type],
            enabled: notifySettings[type].enabled ? 1 : 0,
            channels: notifySettings[type].channels
        };
    });

    try {
        const res = await fetch('/api/notify/rules', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({rules})
        });
        const json = await res.json();
        if (json.status === 'success') {
            closeNotifySettingModal();
            showToast('success', '保存成功', '通知设置已更新');
        } else {
            showToast('error', '保存失败', json.message || '未知错误');
        }
    } catch(e) {
        showToast('error', '保存失败', '网络异常');
    }
}
// ==================== 通知设置结束 ====================

// 预览上传的文件头像
function previewFileAvatar() {
    const fileInput = document.getElementById('edit-avatar-file');
    const preview = document.getElementById('edit-avatar-preview');

    if (fileInput.files && fileInput.files[0]) {
        currentAvatarFile = fileInput.files[0];
        currentAvatarUrl = "";

        const reader = new FileReader();
        reader.onload = function(e) {
            preview.src = e.target.result;
        };
        reader.readAsDataURL(currentAvatarFile);
    }
}

// 随机生成头像
function generateRandomAvatar() {
    const preview = document.getElementById('edit-avatar-preview');
    const seeds = ['Felix', 'Zoe', 'Jack', 'Abby', 'Leo', 'Sasha', 'Sam', 'Max', 'Luna', 'Milo'];
    const randomSeed = seeds[Math.floor(Math.random() * seeds.length)] + Date.now();
    const styles = ['micah', 'bottts', 'avataaars', 'notionists', 'fun-emoji', 'lorelei', 'open-peeps', 'adventurer'];
    const randomStyle = styles[Math.floor(Math.random() * styles.length)];

    currentAvatarUrl = `https://api.dicebear.com/9.x/${randomStyle}/png?seed=${randomSeed}`;
    currentAvatarFile = null;
    preview.src = currentAvatarUrl;
}

// 设置预设头像
function setAvatarPreset(style) {
    const preview = document.getElementById('edit-avatar-preview');
    const username = document.getElementById('edit-username').value || 'user';

    currentAvatarUrl = `https://api.dicebear.com/9.x/${style}/png?seed=${username}`;
    currentAvatarFile = null;
    preview.src = currentAvatarUrl;
}
let currentExcludedSubFolders = [];
let selectedUsers = new Set();
let currentFilter = 'all';
let currentPage = 1;
let lastUsersRenderSignature = '';
let lastRenderedPageUsers = [];
let lastRenderedFilteredTotal = 0;
let lastRenderedTotalPages = 1;
const savedUsersPageSize = localStorage.getItem('users_page_size');
let pageSize = [20, 40, 60, 80, 100].includes(Number(savedUsersPageSize)) ? Number(savedUsersPageSize) : 20;
localStorage.setItem('users_page_size', String(pageSize));
let currentSort = localStorage.getItem('users_sort') || 'default';
let invitesList = [];
let selectedInvites = new Set();

let currentApplyTemplate = null;

window.__epUsersShouldRenderForBindingOverview = function() {
    return true;
};

document.addEventListener('DOMContentLoaded', function() {
    const initialSearch = new URLSearchParams(window.location.search).get('search');
    const initialSearchInput = document.getElementById('search-input');
    if (initialSearch && initialSearchInput) initialSearchInput.value = initialSearch.slice(0, 80);
    // 初始化每页数量选择器
    const pageSizeSelect = document.getElementById('page-size-select');
    if (pageSizeSelect) {
        const pageSizeValue = pageSize.toString();
        pageSizeSelect.value = pageSizeValue;
        const pageSizeDisplay = document.getElementById('page-size-select-display');
        if (pageSizeDisplay) pageSizeDisplay.textContent = pageSizeValue;
        document.querySelectorAll('#page-size-select-menu .custom-select-option').forEach(item => {
            item.classList.toggle('active', item.dataset.value === pageSizeValue);
        });
    }
    // 初始化排序下拉框显示
    const sortDisplay = document.getElementById('sort-display');
    const sortLabels = {
        'default': '智能推荐 (管理员>VIP>备注)',
        'name': '按名称 A-Z',
        'login': '最近登录时间',
        'expire_asc': '到期时间 (先到期优先)',
        'route': '线路 (有限制优先)',
        'stream': '并发限制 (少优先)'
    };
    if (sortDisplay && sortLabels[currentSort]) {
        sortDisplay.textContent = sortLabels[currentSort];
        // 更新选中状态
        document.querySelectorAll('.sort-menu-item').forEach(item => {
            if (item.dataset.value === currentSort) {
                item.classList.add('active');
            } else {
                item.classList.remove('active');
            }
        });
    }
    initUsersStickyHeaderObserver();
    // 用户列表属于首屏关键数据；表单选项和默认模板放到浏览器空闲阶段加载。
    const usersReady = loadUsers();
    // 115 绑定统计来自媒体服务器，和用户列表并行拉取。
    const bindingReady = loadBindingOverview();
    const loadSupportingData = async () => {
        const [, , , templateResult] = await Promise.allSettled([
            loadLibraries(),
            loadRoutes(),
            loadTags(),
            ApiCache.fetch('/api/manage/template/default').then(r => r.json())
        ]);
        await usersReady;
        await bindingReady;
        if (templateResult.status === 'fulfilled') applyDefaultTemplate(templateResult.value);
        // 路由名称可能在用户首屏之后返回；只更新线路徽章，避免整表闪烁。
        if (users.length) refreshUserRouteBadges();
    };
    if ('requestIdleCallback' in window) {
        requestIdleCallback(loadSupportingData, { timeout: 1200 });
    } else {
        setTimeout(loadSupportingData, 250);
    }
});

// 切换每页数量
function changePageSize(size) {
    pageSize = [20, 40, 60, 80, 100].includes(Number(size)) ? Number(size) : 20;
    localStorage.setItem('users_page_size', String(pageSize));
    currentPage = 1;
    loadUsers();
}

// 切换排序方式
function changeSort(sort) {
    currentSort = sort;
    localStorage.setItem('users_sort', sort);
    currentPage = 1;
    loadUsers();
}

function queueUserSearch() {
    currentPage = 1;
    clearTimeout(userSearchTimer);
    userSearchTimer = setTimeout(() => loadUsers(), 280);
}

function findTemplateUser(userId) {
    return users.find(u => u.Id === userId) || userTemplateOptions.find(u => u.Id === userId);
}

// 打开默认模板设置模态框
function openDefaultTemplateModal() {
    const modal = document.getElementById('default-template-modal');

    // 使用 populateTemplates 填充自定义下拉菜单
    populateTemplates('modal-default-template-select');

    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

// 关闭默认模板设置模态框
function closeDefaultTemplateModal() {
    const modal = document.getElementById('default-template-modal');
    modal.classList.remove('flex');
    modal.classList.add('hidden');
}

// 从模态框保存默认模板
async function saveDefaultTemplateFromModal() {
    const templateId = document.getElementById('modal-default-template-select').value;
    const selectedUser = findTemplateUser(templateId);
    const templateName = templateId ? (selectedUser ? selectedUser.Name : '未知') : '全库权限';

    try {
        const resp = await fetch('/api/manage/template/default', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({template_user_id: templateId})
        });
        const json = await resp.json();
        if (json.status === 'success') {
            currentDefaultTemplateId = templateId;
            // 更新按钮角标
            const badge = document.getElementById('default-template-badge');
            if (templateId && selectedUser) {
                badge.textContent = selectedUser.Name;
                badge.classList.remove('hidden');
            } else {
                badge.classList.add('hidden');
            }
            closeDefaultTemplateModal();
        } else {
            usersToast('error', json.message || '保存失败');
        }
    } catch(e) {
        usersToast('error', '保存失败');
    }
}

function openInviteModal() {
    const modal = document.getElementById('invite-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    document.getElementById('invite-form-step').classList.remove('hidden');
    document.getElementById('invite-result-step').classList.add('hidden');
    selectedCodeType = 'register';
    selectCodeType('register');
    populateTemplates('invite-template');
    loadInviteRoutes();
}

let inviteRoutesData = [];

async function loadInviteRoutes() {
    const container = document.getElementById('invite-routes-container');
    try {
        const res = await fetch('/api/routes');
        const json = await res.json();
        if (json.status === 'success') {
            inviteRoutesData = json.data || [];
            if (inviteRoutesData.length === 0) {
                container.innerHTML = '<span class="text-[11px] text-gray-400">暂无可用线路</span>';
                return;
            }
            container.innerHTML = inviteRoutesData.map((r, i) => `
                <label class="flex items-center gap-1.5 px-2 py-1 rounded-lg border border-gray-200 dark:border-white/10 cursor-pointer hover:bg-gray-100 dark:hover:bg-[#2C2C2E] text-[11px] select-route-item" data-index="${i}">
                    <input type="checkbox" value="${r.name}" class="w-3 h-3 rounded text-brand-500" onchange="toggleInviteRoute(this, ${i})">
                    <span class="text-gray-700 dark:text-gray-300">${r.name || '线路' + (i+1)}</span>
                </label>
            `).join('');
        } else {
            container.innerHTML = '<span class="text-[11px] text-gray-400">加载失败</span>';
        }
    } catch(e) {
        container.innerHTML = '<span class="text-[11px] text-gray-400">加载失败</span>';
    }
}

function toggleInviteRoute(checkbox, index) {
    const label = checkbox.closest('.select-route-item');
    if (checkbox.checked) {
        label.classList.add('bg-brand-50', 'dark:bg-brand-500/10', 'border-brand-300', 'dark:border-brand-500/30');
    } else {
        label.classList.remove('bg-brand-50', 'dark:bg-brand-500/10', 'border-brand-300', 'dark:border-brand-500/30');
    }
    updateInviteRoutesInput();
}

function updateInviteRoutesInput() {
    const checked = document.querySelectorAll('#invite-routes-container input:checked');
    const routeNames = Array.from(checked).map(cb => cb.value);
    document.getElementById('invite-routes').value = routeNames.join(',');
}

function setRouteMode(mode) {
    document.getElementById('invite-route-mode').value = mode;
    const allowBtn = document.getElementById('route-mode-allow');
    const blockBtn = document.getElementById('route-mode-block');
    const desc = document.getElementById('route-mode-desc');

    if (mode === 'allow') {
        allowBtn.className = 'px-2 py-1 text-[10px] font-bold rounded-lg transition-all border bg-emerald-50 dark:bg-emerald-500/10 border-emerald-300 dark:border-emerald-500/30 text-emerald-600 dark:text-emerald-400';
        blockBtn.className = 'px-2 py-1 text-[10px] font-bold rounded-lg transition-all border border-gray-200 dark:border-white/10 text-gray-500';
        desc.textContent = '选择该用户专属可见的线路，即使线路在设置中被屏蔽也能看到';
    } else {
        blockBtn.className = 'px-2 py-1 text-[10px] font-bold rounded-lg transition-all border bg-emerald-50 dark:bg-emerald-500/10 border-emerald-300 dark:border-emerald-500/30 text-emerald-600 dark:text-emerald-400';
        allowBtn.className = 'px-2 py-1 text-[10px] font-bold rounded-lg transition-all border border-gray-200 dark:border-white/10 text-gray-500';
        desc.textContent = '选择要额外屏蔽的线路，被屏蔽的线路对该注册用户不可见';
    }
}

// 注册码 - 切换求片权限次数输入框
function toggleInviteReqFreeCount() {
    const box = document.getElementById('invite-req-free-count-box');
    const radio = document.querySelector('input[name="invite-req-free"][value="1"]');
    if (radio.checked) {
        box.classList.remove('hidden');
    } else {
        box.classList.add('hidden');
    }
}

function closeInviteModal() {
    const modal = document.getElementById('invite-modal');
    modal.classList.remove('flex');
    modal.classList.add('hidden');
}

async function openInviteManageModal() {
    const modal = document.getElementById('invite-manage-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    await loadInvites();
}

function closeInviteManageModal() {
    const modal = document.getElementById('invite-manage-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    selectedInvites.clear();
}

// 邀请码统计数据缓存
let invitesStats = {all: {total: 0, used: 0, unused: 0}, register: {total: 0, used: 0, unused: 0}, renew: {total: 0, used: 0, unused: 0}};

async function loadInvites() {
    try {
        const res = await fetch('/api/manage/invites');
        const json = await res.json();
        if (json.status === 'success') {
            invitesList = json.data;
            if (json.stats) invitesStats = json.stats;
            updateInviteStats();
            updateInviteDaysFilter();
            renderInvites();
        }
    } catch(err) {
        console.error('加载注册码失败:', err);
        usersToast('error', '注册码列表加载失败，请稍后重试');
    }
}

function updateInviteStats() {
    const type = document.getElementById('invite-filter-type')?.value || 'all';
    const stats = invitesStats[type] || {total: 0, used: 0, unused: 0};
    document.getElementById('invite-stat-total').textContent = stats.total;
    document.getElementById('invite-stat-used').textContent = stats.used;
    document.getElementById('invite-stat-unused').textContent = stats.unused;
    const rate = stats.total > 0 ? ((stats.used / stats.total) * 100).toFixed(1) : '0';
    document.getElementById('invite-stat-rate').textContent = rate + '%';
}

function updateInviteDaysFilter() {
    // 收集所有不同的天数
    const daysSet = new Set();
    invitesList.forEach(inv => {
        const days = inv.days == -1 ? '永久' : inv.days;
        daysSet.add(inv.days);
    });
    const menu = document.getElementById('invite-days-filter-menu');
    let html = '<div class="custom-select-option active" data-value="all" onclick="selectCustomOption(\'invite-days-filter\', \'all\', \'天数\'); renderInvites()"><span>全部</span></div>';
    const sortedDays = Array.from(daysSet).sort((a, b) => {
        if (a == -1) return 1;
        if (b == -1) return -1;
        return a - b;
    });
    sortedDays.forEach(d => {
        const label = d == -1 ? '永久' : d + '天';
        html += `<div class="custom-select-option" data-value="${d}" onclick="selectCustomOption('invite-days-filter', '${d}', '${label}'); renderInvites()"><span>${label}</span></div>`;
    });
    menu.innerHTML = html;
}

function renderInvites() {
    const container = document.getElementById('invite-list-tbody');
    // 多条件筛选
    const filterType = document.getElementById('invite-filter-type')?.value || 'all';
    const statusFilter = document.getElementById('invite-status-filter')?.value || 'all';
    const daysFilter = document.getElementById('invite-days-filter')?.value || 'all';
    const searchText = document.getElementById('invite-search-input')?.value?.toLowerCase() || '';

    let filtered = invitesList;
    // 类型筛选
    if (filterType !== 'all') {
        filtered = filtered.filter(i => (i.type || 'register') === filterType);
    }
    // 状态筛选
    if (statusFilter === 'used') {
        filtered = filtered.filter(i => (i.used_count > 0 || i.used_by || i.is_used || i.used_at));
    } else if (statusFilter === 'unused') {
        filtered = filtered.filter(i => !(i.used_count > 0 || i.used_by || i.is_used || i.used_at));
    }
    // 天数筛选
    if (daysFilter !== 'all') {
        filtered = filtered.filter(i => String(i.days) === daysFilter);
    }
    // 搜索筛选
    if (searchText) {
        filtered = filtered.filter(i =>
            (i.code && i.code.toLowerCase().includes(searchText)) ||
            (i.used_by && i.used_by.toLowerCase().includes(searchText))
        );
    }

    if (filtered.length === 0) {
        container.innerHTML = '<tr><td colspan="6" class="text-center py-10 text-gray-500">无记录</td></tr>';
        updateInviteBatchBtn();
        return;
    }

    let html = '';
    filtered.forEach(inv => {
        const isChecked = selectedInvites.has(inv.code) ? 'checked' : '';
        const isUsed = inv.used_count > 0 || inv.used_by || inv.is_used || inv.used_at;
        const codeType = inv.type || 'register';
        const typeBadge = codeType === 'renew'
            ? '<span class="px-1.5 py-0.5 text-[9px] font-bold rounded bg-amber-50 text-amber-600 dark:bg-amber-500/10 dark:text-amber-400">续费</span>'
            : '<span class="px-1.5 py-0.5 text-[9px] font-bold rounded bg-emerald-50 text-emerald-600 dark:bg-emerald-500/10 dark:text-emerald-400">注册</span>';

        let statusBadge = '';
        if (isUsed) {
            const userText = inv.used_by ? `<span class="text-[11px] font-bold text-gray-400 ml-1.5 truncate max-w-[100px] inline-block align-bottom"><i class="fa-solid fa-user-check text-[10px] mr-0.5"></i>${inv.used_by}</span>` : '';
            statusBadge = `<div class="flex items-center"><span class="px-2 py-1 text-[11px] font-bold rounded bg-gray-100 text-gray-500 dark:bg-gray-800 dark:text-gray-400">已用</span>${userText}</div>`;
        } else {
            statusBadge = `<span class="px-2 py-1 text-[11px] font-bold rounded bg-green-50 text-green-600 dark:bg-green-900/30 dark:text-green-400">空闲</span>`;
        }

        const daysText = inv.days == -1 ? '永久' : `${inv.days} 天`;
        const dateStr = inv.created_at ? new Date(inv.created_at).toLocaleString('zh-CN', {month:'numeric', day:'numeric', hour:'2-digit', minute:'2-digit'}) : '未知';
        // 使用后端返回的邀请链接，或回退到当前域名
        const link = inv.invite_link || (window.location.origin + '/invite/' + inv.code);

        // 求片权限标签
        let reqBadge = '';
        const reqFree = inv.req_free || 0;
        const reqFreeCount = inv.req_free_count;
        if (reqFree === 1) {
            if (reqFreeCount === -1 || reqFreeCount === null) {
                reqBadge = '<span class="ml-1.5 px-1.5 py-0.5 text-[9px] font-bold rounded bg-green-50 text-green-600 dark:bg-green-500/10 dark:text-green-400" title="免费求片无限次"><i class="fa-solid fa-gift mr-0.5"></i>免费∞</span>';
            } else if (reqFreeCount > 0) {
                reqBadge = `<span class="ml-1.5 px-1.5 py-0.5 text-[9px] font-bold rounded bg-green-50 text-green-600 dark:bg-green-500/10 dark:text-green-400" title="免费求片剩余${reqFreeCount}次"><i class="fa-solid fa-gift mr-0.5"></i>${reqFreeCount}次</span>`;
            }
        }

        html += `
            <tr class="border-b border-gray-50 dark:border-white/5 hover:bg-gray-50/50 dark:hover:bg-white/5 transition-colors">
                <td class="px-5 py-3 text-center whitespace-nowrap">
                    <input type="checkbox" value="${inv.code}" onchange="toggleSelectInvite('${inv.code}', this.checked)" class="invite-checkbox w-4 h-4 text-brand-500 rounded cursor-pointer" ${isChecked}>
                </td>
                <td class="px-4 py-3 whitespace-nowrap">${typeBadge}</td>
                <td class="px-4 py-3 whitespace-nowrap">
                    <div class="flex flex-col gap-1">
                        <div class="flex items-center gap-2">
                            <span class="font-mono text-[12px] font-bold text-gray-900 dark:text-white">${inv.code}</span>
                            <button onclick="copyToClipboard('${inv.code}')" class="px-1.5 py-0.5 text-[9px] text-brand-500 bg-brand-50 dark:bg-brand-500/10 rounded hover:bg-brand-100 dark:hover:bg-brand-500/20 transition"><i class="fa-regular fa-copy"></i> 复制码</button>
                        </div>
                        ${codeType === 'register' ? `<div class="flex items-center gap-1.5 text-[10px] text-gray-400">
                            <i class="fa-solid fa-link text-[8px]"></i>
                            <span class="truncate max-w-[180px]">${link}</span>
                            <button onclick="copyToClipboard('${link}')" class="px-1 py-0.5 text-[9px] text-gray-400 bg-gray-100 dark:bg-gray-700 rounded hover:bg-gray-200 dark:hover:bg-gray-600 transition"><i class="fa-regular fa-copy"></i> 链接</button>
                        </div>` : ''}
                    </div>
                </td>
                <td class="px-4 py-3 text-[12px] whitespace-nowrap">${daysText}${reqBadge}</td>
                <td class="px-4 py-3 whitespace-nowrap">${statusBadge}</td>
                <td class="px-4 py-3 text-[11px] text-gray-500 font-mono whitespace-nowrap">${dateStr}</td>
            </tr>`;
    });
    container.innerHTML = html;
    updateInviteBatchBtn();
}

function toggleSelectInvite(code, isChecked) {
    if (isChecked) selectedInvites.add(code);
    else selectedInvites.delete(code);
    updateInviteBatchBtn();
}

function toggleSelectAllInvites(checkbox) {
    document.querySelectorAll('.invite-checkbox').forEach(b => {
        b.checked = checkbox.checked;
        if (checkbox.checked) selectedInvites.add(b.value);
        else selectedInvites.delete(b.value);
    });
    updateInviteBatchBtn();
}

function updateInviteBatchBtn() {
    const btn = document.getElementById('btn-batch-del-invite');
    if (selectedInvites.size > 0) {
        btn.classList.remove('opacity-50', 'cursor-not-allowed');
        btn.disabled = false;
        btn.innerHTML = `<i class="fa-solid fa-trash mr-1"></i>删除已选 (${selectedInvites.size})`;
    } else {
        btn.classList.add('opacity-50', 'cursor-not-allowed');
        btn.disabled = true;
        btn.innerHTML = `<i class="fa-solid fa-trash mr-1"></i>批量删除`;
    }
}

async function batchDeleteInvites() {
    if (selectedInvites.size === 0) return;
    const confirmed = await showConfirmDialog({
        title: '批量删除确认',
        message: `确定要删除 ${selectedInvites.size} 个邀请码吗？此操作不可恢复！`,
        confirmText: '确认删除',
        type: 'danger'
    });
    if (!confirmed) return;
    try {
        const res = await fetch('/api/manage/invites/batch', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({ codes: Array.from(selectedInvites), action: 'delete' })
        });
        const json = await res.json();
        if (json.status === 'success') {
            selectedInvites.clear();
            loadInvites();
        } else {
            usersToast('error', '删除失败');
        }
    } catch(e) { usersToast('error', '删除失败，请检查网络后重试'); }
}

async function loadLibraries() {
    try {
        const response = await ApiCache.fetch('/api/manage/libraries');
        const json = await response.json();
        if (json.status === 'success') allLibraries = json.data;
    } catch (err) {}
}

async function loadRoutes() {
    try {
        const response = await ApiCache.fetch('/api/routes');
        const json = await response.json();
        if (json.status === 'success') allRoutes = json.data || [];
    } catch (err) {}
}

// 渲染线路徽章（M3 微胶囊 + 严格 HTML 属性/文本转义）
function renderRouteBadge(allowRoutes, blockRoutes) {
    const allowList = allowRoutes ? String(allowRoutes).split(',').map(r => r.trim()).filter(Boolean) : [];
    const blockList = blockRoutes ? String(blockRoutes).split(',').map(r => r.trim()).filter(Boolean) : [];

    if (allowList.length === 0 && blockList.length === 0) {
        return '<span class="u-pill u-pill--neutral" title="使用系统全局默认线路">默认</span>';
    }

    const resolveRouteLabel = (rawName) => {
        const route = allRoutes.find(r => r && r.name === rawName);
        const fullName = String((route && route.name) ? route.name : rawName);
        const chars = Array.from(fullName);
        const shortName = chars.length > 8 ? chars.slice(0, 8).join('') + '…' : fullName;
        return { fullName, shortName };
    };

    let html = '<div class="u-route-list">';

    if (allowList.length > 0) {
        allowList.slice(0, 2).forEach(r => {
            const { fullName, shortName } = resolveRouteLabel(r);
            html += `<span class="u-route-pill u-route-pill--allow" title="专属允许线路: ${escapeHtml(fullName)}"><span>${escapeHtml(shortName)}</span></span>`;
        });
        if (allowList.length > 2) {
            const restTitle = allowList.slice(2).map(r => resolveRouteLabel(r).fullName).join(', ');
            html += `<span class="u-route-pill u-route-pill--more u-tabular" title="${escapeHtml(restTitle)}">+${allowList.length - 2}</span>`;
        }
    }

    if (blockList.length > 0) {
        blockList.slice(0, 2).forEach(r => {
            const { fullName, shortName } = resolveRouteLabel(r);
            html += `<span class="u-route-pill u-route-pill--block" title="已屏蔽线路: ${escapeHtml(fullName)}"><i class="fa-solid fa-ban text-[9px]"></i><span>${escapeHtml(shortName)}</span></span>`;
        });
        if (blockList.length > 2) {
            const restTitle = blockList.slice(2).map(r => resolveRouteLabel(r).fullName).join(', ');
            html += `<span class="u-route-pill u-route-pill--more u-tabular" title="${escapeHtml(restTitle)}">+${blockList.length - 2}</span>`;
        }
    }

    html += '</div>';
    return html;
}

function refreshUserRouteBadges() {
    if (!users.length) return;
    users.forEach(user => {
        const html = renderRouteBadge(user.AllowRoutes, user.BlockRoutes);
        document.querySelectorAll('[data-user-route-cell]').forEach(cell => {
            if (cell.dataset.userRouteCell === String(user.Id)) {
                cell.innerHTML = html;
            }
        });
    });
    lastUsersRenderSignature = buildUsersRenderSignature(
        lastRenderedPageUsers,
        lastRenderedFilteredTotal,
        lastRenderedTotalPages
    );
}

function buildUsersRenderSignature(pageUsers, filteredTotal, totalPages) {
    const bindingReady = is115BindingOverviewReady();
    const bindingState = bindingReady
        ? pageUsers.map(user => {
            const row = getUser115BindingRow(user);
            return row
                ? [
                    user.Id,
                    row.bound === true,
                    row.binding_mode || '',
                    row.account_status || '',
                    row.require_personal_115 === true,
                    row['115_user_name'] || '',
                    row.personal_account_name || '',
                    row.assigned_account_name || ''
                ]
                : [user.Id, null];
        })
        : ['pending', bindingOverviewError];
    return JSON.stringify({
        filter: currentFilter,
        sort: currentSort,
        page: currentPage,
        total: filteredTotal,
        totalPages,
        selected: [...selectedUsers].sort(),
        routes: allRoutes.map(route => route.name || route.id || ''),
        tags: allTags.map(tag => [tag.name, tag.color]),
        binding: bindingState,
        users: pageUsers.map(user => [
            user.Id,
            user.Name,
            user.IsVIP,
            user.IsAdmin,
            user.IsDisabled,
            user.StatusCat,
            user.ExpireDate,
            user.MaxConcurrent,
            user.AllowRoutes,
            user.BlockRoutes,
            user.PrimaryImageTag,
            user.LastLoginDate,
            user.Pinned,
            user.pinned,
            user.TgUserId,
            user.req_free,
            user.req_free_count,
            user.tags,
            user.remark,
            user.Remark,
            user.EnableAllFolders,
            user.EnabledFolders,
            user.LibraryTemplate || user.library_template
        ])
    });
}

function _preprocessUsers(list) {
    const today = new Date(); today.setHours(0,0,0,0);
    list.forEach(u => {
        let diffDays = Infinity;
        if (u.ExpireDate && normalizeUserDateOnly(u.ExpireDate)) {
            diffDays = (new Date(u.ExpireDate) - today) / 86400000;
        }
        const isExpired = Number.isFinite(diffDays) && diffDays < 0;
        if (u.IsDisabled) {
            if (u.AdminDisabled) {
                u.StatusCat = 'admin_disabled';
            } else if (isExpired) {
                u.StatusCat = 'expired_disabled';
            } else {
                // A permanent or still-valid account may be disabled by the 115 gate.
                u.StatusCat = 'disabled';
            }
        } else if (isExpired) {
            u.StatusCat = 'expired';
        } else if (diffDays <= 7) {
            u.StatusCat = 'expiring';
        } else {
            u.StatusCat = 'normal';
        }
        u.DiffDays = diffDays;
    });
}



function applyUsersPayload(json, localUnboundFilter) {
    if (!json || json.status !== 'success' || !Array.isArray(json.data)) return false;
    users = json.data;
    if (Array.isArray(json.template_options)) userTemplateOptions = json.template_options;
    usersServerManaged = localUnboundFilter ? false : json.server_managed === true;
    usersTotal = Number.isFinite(Number(json.total)) ? Number(json.total) : users.length;
    usersTotalPages = Math.max(1, Number(json.total_pages) || 1);
    usersStats = json.stats || {};
    if (!localUnboundFilter) {
        currentPage = Math.max(1, Number(json.page) || currentPage);
    }
    _preprocessUsers(users);
    renderUsers();
    return true;
}

async function loadUsers(forceRefresh = false) {
    const requestSeq = ++usersLoadSeq;
    const localUnboundFilter = currentFilter === 'unbound115';
    usersLoadController?.abort();
    const controller = new AbortController();
    usersLoadController = controller;
    const pagination = document.getElementById('pagination-bar');
    pagination?.setAttribute('aria-busy', 'true');
    const params = new URLSearchParams({
        page: String(localUnboundFilter ? 1 : currentPage),
        page_size: String(localUnboundFilter ? 100 : pageSize),
        include_templates: String(userTemplateOptions.length === 0 || forceRefresh),
        filter: localUnboundFilter ? 'all' : currentFilter,
        sort: currentSort
    });
    const searchInput = document.getElementById('search-input');
    const search = searchInput ? searchInput.value.trim() : '';
    if (search) params.set('search', search);
    if (currentTagFilters.size) params.set('tags', [...currentTagFilters].join(','));
    if (forceRefresh) params.set('refresh', 'true');
    const requestUrl = '/api/manage/users?' + params.toString();
    const readPage = async query => {
        const payload = await window.apiJson('/api/manage/users?' + query.toString(), {
            timeout: 15000, retries: 1, silent: true, signal: controller.signal
        });
        if (payload.status !== 'success' || !Array.isArray(payload.data)) {
            throw new Error(payload.message || '用户列表加载失败');
        }
        return payload;
    };
    try {
        if (!localUnboundFilter && !forceRefresh && typeof ApiCache !== 'undefined' && ApiCache.getSync) {
            const cached = ApiCache.getSync(requestUrl);
            if (requestSeq === usersLoadSeq) applyUsersPayload(cached, false);
        }
        if (typeof ApiCache !== 'undefined' && ApiCache.invalidate) ApiCache.invalidate('/api/manage/users');
        let json = await readPage(params);
        if (requestSeq !== usersLoadSeq) return null;
        if (localUnboundFilter && json.server_managed === true) {
            // 1.3.81+ caps each server page at 100. Only publish the 115 filter
            // once every page is complete; a partial list must never look empty.
            const total = Number(json.total);
            const pages = Number(json.total_pages);
            if (!Number.isSafeInteger(total) || total < 0 || !Number.isSafeInteger(pages) || pages < 1 || pages > 1000) {
                throw new Error('用户分页信息异常，请刷新重试');
            }
            const combined = [...json.data];
            params.delete('refresh');
            params.set('include_templates', 'false');
            for (let page = 2; page <= pages; page++) {
                if (controller.signal.aborted || requestSeq !== usersLoadSeq) return null;
                params.set('page', String(page));
                const next = await readPage(params);
                if (Number(next.total) !== total || Number(next.total_pages) !== pages || Number(next.page) !== page) {
                    throw new Error('用户列表在查询期间发生变化，请刷新重试');
                }
                combined.push(...next.data);
            }
            const ids = new Set(combined.map(user => String(user.Id || '')));
            if (combined.length !== total || ids.size !== total || ids.has('')) {
                throw new Error('用户列表不完整，请刷新重试');
            }
            json = {...json, data: combined};
        }
        if (controller.signal.aborted || requestSeq !== usersLoadSeq) return null;
        if (!applyUsersPayload(json, localUnboundFilter)) throw new Error(json?.message || '用户列表加载失败');
        return json;
    } catch (err) {
        if (controller.signal.aborted || requestSeq !== usersLoadSeq) return null;
        console.error('加载用户列表失败:', err);
        if (requestSeq === usersLoadSeq && typeof renderUsersLoadError === 'function') renderUsersLoadError(err.message || '用户列表加载失败');
        return null;
    } finally {
        if (requestSeq === usersLoadSeq) pagination?.setAttribute('aria-busy', 'false');
    }
}


function renderUsersLoadError(message) {
    const desktop = document.getElementById('user-list-body-desktop');
    const mobile = document.getElementById('user-list-body-mobile');
    lastUsersRenderSignature = '';
    if (desktop) desktop.dataset.renderError = '1';
    if (desktop) desktop.innerHTML = '<tr><td colspan="8" class="px-6 py-16 text-center"><i class="fa-solid fa-triangle-exclamation text-3xl text-red-400 mb-3 block"></i><p class="text-[13px] font-bold text-gray-600 dark:text-gray-300" data-users-error></p><button type="button" data-users-retry class="mt-4 px-5 py-2.5 rounded-xl bg-brand-500 text-white text-[12px] font-bold">重新加载</button></td></tr>';
    if (mobile) mobile.innerHTML = '<div class="apple-card text-center py-12"><i class="fa-solid fa-triangle-exclamation text-3xl text-red-400 mb-3 block"></i><p class="text-[13px] font-bold text-gray-600 dark:text-gray-300" data-users-error></p><button type="button" data-users-retry class="mt-4 px-5 py-2.5 rounded-xl bg-brand-500 text-white text-[12px] font-bold">重新加载</button></div>';
    document.querySelectorAll('[data-users-error]').forEach(el => { el.textContent = message; });
    document.querySelectorAll('[data-users-retry]').forEach(button => button.addEventListener('click', () => {
        loadUsers(true);
        loadBindingOverview();
    }, { once: true }));
}

// 加载标签列表
async function loadTags() {
    try {
        const res = await ApiCache.fetch('/api/manage/tags');
        const json = await res.json();
        if (json.status === 'success') {
            allTags = json.data || [];
            renderTagFilter();
        }
    } catch (err) {
        console.error('加载标签失败:', err);
    }
}

// 渲染标签筛选器
function renderTagFilter() {
    const container = document.getElementById('tag-filter-list');
    const section = document.getElementById('tag-filter-section');
    if (!container) return;

    // 没有标签时隐藏区域
    if (allTags.length === 0) {
        section.classList.add('hidden');
        container.innerHTML = '<span class="text-[11px] text-gray-400">暂无标签</span>';
        syncUsersStickyOffset();
        return;
    }

    section.classList.remove('hidden');

    container.innerHTML = allTags.map(tag => {
        const color = tag.color || 'blue';
        const colorClass = TAG_COLOR_CLASSES[color] || TAG_COLOR_CLASSES['blue'];
        const isActive = currentTagFilters.has(tag.name);
        const tagArgument = escapeJsArg(tag.name || '');
        return `<button type="button" onclick="filterByTag(${tagArgument})" class="text-[10px] font-bold bg-white dark:bg-gray-800 ${colorClass.text} px-2.5 py-1 rounded-full border border-gray-200 dark:border-gray-700 transition-all ${isActive ? 'ring-2 ring-offset-1 ring-brand-500' : 'opacity-80 hover:opacity-100'}">${escapeHtml(tag.name)}</button>`;
    }).join('');
    syncUsersStickyOffset();
}

let currentTagFilters = new Set();  // 当前标签筛选（多选）

// 按标签筛选（支持多选）
function filterByTag(tagName) {
    const clean = String(tagName || '').trim();
    if (!clean) {
        clearAllTagFilters();
        return;
    }
    if (currentTagFilters.has(clean)) {
        currentTagFilters.delete(clean);  // 取消选中
    } else {
        currentTagFilters.add(clean);  // 添加选中
    }
    renderTagFilter();
    currentPage = 1;
    loadUsers();
}

// 清除所有标签筛选
function clearAllTagFilters() {
    currentTagFilters.clear();
    renderTagFilter();
    currentPage = 1;
    loadUsers();
}

// 强制刷新用户列表（同步 Emby）
async function refreshUsers() {
    const btn = document.getElementById('refresh-btn');
    const btnMobile = document.getElementById('refresh-btn-mobile');
    const icon = document.getElementById('refresh-icon');
    const iconMobile = document.getElementById('refresh-icon-mobile');

    // 添加旋转动画
    if (icon) icon.classList.add('fa-spin');
    if (iconMobile) iconMobile.classList.add('fa-spin');
    if (btn) btn.disabled = true;
    if (btnMobile) btnMobile.disabled = true;

    try {
        const [json] = await Promise.all([loadUsers(true), loadBindingOverview()]);
        if (json && json.status === 'success') {
            ApiCache.invalidate('/api/manage/users');
            loadTags();  // 加载标签
            showToast('success', '同步成功', '共 ' + (usersStats.total ?? usersTotal) + ' 位用户');
        } else {
            showToast('error', '同步失败', '请检查网络连接');
        }
    } catch (err) {
        showToast('error', '同步失败', '网络错误');
    } finally {
        // 移除旋转动画
        setTimeout(() => {
            if (icon) icon.classList.remove('fa-spin');
            if (iconMobile) iconMobile.classList.remove('fa-spin');
            if (btn) btn.disabled = false;
            if (btnMobile) btnMobile.disabled = false;
        }, 300);
    }
}

// 显示顶部气泡通知（与全局 Toast 统一为 type/title/message 参数）
function showToast(type = 'info', title = '提示', message = '') {
    // 移除已有的 toast
    const existingToast = document.getElementById('toast-notification');
    if (existingToast) existingToast.remove();

    const toast = document.createElement('div');
    toast.id = 'toast-notification';

    const normalizedType = ['success', 'error', 'warning', 'info'].includes(type) ? type : 'info';
    const bgColor = normalizedType === 'success' ? 'bg-green-500' : normalizedType === 'error' ? 'bg-red-500' : normalizedType === 'warning' ? 'bg-amber-500' : 'bg-blue-500';
    const icon = normalizedType === 'success' ? 'fa-check' : normalizedType === 'error' ? 'fa-xmark' : normalizedType === 'warning' ? 'fa-triangle-exclamation' : 'fa-circle-info';
    toast.className = `fixed top-4 left-1/2 -translate-x-1/2 z-[200] ${bgColor} text-white px-4 py-2.5 rounded-xl text-[13px] font-bold shadow-lg flex items-center gap-2 transition-all duration-300`;
    toast.innerHTML = `<i class="fa-solid ${icon}"></i><span></span>`;
    toast.querySelector('span').textContent = message ? `${title}：${message}` : String(title || '提示');
    document.body.appendChild(toast);

    setTimeout(() => {
        toast.style.opacity = '0';
        setTimeout(() => toast.remove(), 300);
    }, 2000);
}

function syncUserFilterHighlight() {
    document.querySelectorAll('[data-user-filter]').forEach(el => {
        el.classList.toggle('is-active', el.dataset.userFilter === currentFilter);
    });
}

function resetUsersFilterState() {
    const input = document.getElementById('search-input');
    if (input) input.value = '';
    currentTagFilters.clear();
    renderTagFilter();
    setFilter('all');
}

function setFilter(filter) {
    currentFilter = filter;
    syncUserFilterHighlight();
    selectedUsers.clear();
    currentPage = 1;
    loadUsers();
    updateStickyBar();
}

// XSS 防护：严格 HTML 文本与属性转义（同时转义 & < > " '，兼容浏览器与无 DOM 校验环境）
function escapeHtml(text) {
    if (text === null || text === undefined) return '';
    return String(text)
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
}

// XSS 防护：用于双引号 HTML 事件属性（如 onclick="..."）中的安全 JS 字符串字面量转义
function escapeJsArg(value) {
    const literal = JSON.stringify(String(value ?? ''))
        .replace(/\u2028/g, '\\u2028')
        .replace(/\u2029/g, '\\u2029');
    return escapeHtml(literal);
}

// 6 组 M3 柔和低饱和动态头像色板（按用户名稳定 FNV-1a 哈希分配）
const USER_AVATAR_TONES = ['indigo', 'violet', 'cyan', 'emerald', 'amber', 'rose'];

function getUserAvatarTone(seed) {
    const str = String(seed || '').trim();
    if (!str) return USER_AVATAR_TONES[0];
    let hash = 2166136261;
    for (let i = 0; i < str.length; i++) {
        hash ^= str.charCodeAt(i);
        hash = Math.imul(hash, 16777619);
    }
    return USER_AVATAR_TONES[(hash >>> 0) % USER_AVATAR_TONES.length];
}

function getUserAvatarInitial(name) {
    const trimmed = String(name || '').trim();
    if (!trimmed) return '?';
    const chars = Array.from(trimmed);
    return chars[0] || '?';
}

// 动态同步吸顶表头 top 偏移量（精确紧贴顶部导航栏 + 吸顶检索/标签栏正下方）
function syncUsersStickyOffset() {
    if (typeof document === 'undefined') return;
    const pageEl = document.querySelector('.users-page');
    if (!pageEl) return;
    const headerEl = document.querySelector('#ep-zoom-shell > div > header') || document.querySelector('header');
    const toolbarEl = document.querySelector('.users-toolbar-shell');
    const headerH = headerEl && headerEl.offsetHeight ? headerEl.offsetHeight : 72;
    const toolbarH = toolbarEl && toolbarEl.offsetHeight ? toolbarEl.offsetHeight : 64;
    const computedTop = (toolbarEl && typeof getComputedStyle === 'function')
        ? parseFloat(getComputedStyle(toolbarEl).top)
        : NaN;
    const toolbarTop = Number.isFinite(computedTop) ? computedTop : headerH;
    pageEl.style.setProperty('--users-sticky-thead-top', `${Math.round(toolbarTop + toolbarH)}px`);
}

function initUsersStickyHeaderObserver() {
    syncUsersStickyOffset();
    if (typeof window !== 'undefined') {
        window.addEventListener('resize', syncUsersStickyOffset, { passive: true });
    }
    if (typeof ResizeObserver !== 'undefined') {
        const ro = new ResizeObserver(() => syncUsersStickyOffset());
        const headerEl = document.querySelector('#ep-zoom-shell > div > header') || document.querySelector('header');
        const toolbarEl = document.querySelector('.users-toolbar-shell');
        if (headerEl) ro.observe(headerEl);
        if (toolbarEl) ro.observe(toolbarEl);
    }
}

// 115 绑定状态以媒体服务器（FBZ 个人 115 + 管理员指定 115）为准，
// 本页自己拉 /api/manage/115-binding/overview，不再依赖门户注入的 UI 脚本。
let bindingOverviewRows = null;
let bindingOverviewError = '';

function normalizeBindingUserID(raw) {
    return String(raw == null ? '' : raw).trim().toLowerCase().replace(/-/g, '');
}

function bindingRowUserID(row) {
    return String((row && (row.user_id ?? row.emby_id ?? row.UserId)) ?? '').trim();
}

function getUser115BindingRow(user) {
    const rawId = typeof user === 'string'
        ? user.trim()
        : String((user && (user.Id ?? user.id ?? user.user_id ?? user.emby_id)) ?? '').trim();
    const normId = normalizeBindingUserID(rawId);
    if (!normId) return null;
    if (Array.isArray(bindingOverviewRows)) {
        const matched = bindingOverviewRows.find(item => normalizeBindingUserID(bindingRowUserID(item)) === normId);
        if (matched) return matched;
    }
    const extMap = (typeof window !== 'undefined' && window.__ep115BindingOverviewMap && typeof window.__ep115BindingOverviewMap === 'object')
        ? window.__ep115BindingOverviewMap
        : null;
    if (extMap) {
        if (extMap[rawId]) return extMap[rawId];
        if (extMap[normId]) return extMap[normId];
        for (const key of Object.keys(extMap)) {
            if (normalizeBindingUserID(key) === normId) return extMap[key];
        }
    }
    return null;
}

function is115BindingOverviewReady() {
    if (Array.isArray(bindingOverviewRows)) {
        return true;
    }
    if (typeof window.__ep115BindingOverviewReady === 'function'
        && window.__ep115BindingOverviewReady() === true) {
        return true;
    }
    return false;
}

function isUserUnbound115(user) {
    const id = String((user && (user.Id ?? user.id)) ?? '').trim();
    if (!id) return false;
    if (Array.isArray(bindingOverviewRows)) {
        const row = getUser115BindingRow(user);
        return !!row && row.bound !== true;
    }
    if (typeof window.__ep115IsUnboundUser === 'function' && is115BindingOverviewReady()) {
        const remote = window.__ep115IsUnboundUser(id);
        if (remote === true || remote === false) return remote === true;
    }
    const row = getUser115BindingRow(user);
    return !!row && row.bound !== true;
}

function renderUser115BindingBadge(user) {
    if (!is115BindingOverviewReady()) return '';
    const row = getUser115BindingRow(user);
    if (!row) return '';
    const mode = String(row.binding_mode || '').trim().toLowerCase();
    const accountStatus = String(row.account_status || '').trim().toLowerCase();
    const uid = String(row['115_user_name'] || '').trim();
    const personalName = String(row.personal_account_name || '').trim();
    const assignedName = String(row.assigned_account_name || '').trim();

    if (row.bound === true) {
        if (mode === 'both') {
            const parts = [];
            if (personalName) parts.push('个人: ' + personalName);
            else if (uid) parts.push('个人 UID: ' + uid);
            if (assignedName) parts.push('指定: ' + assignedName);
            const tip = parts.length ? ('115 双绑 (' + parts.join(' / ') + ')') : '已同时绑定个人 115 与管理员指定 115';
            return `<span class="u-badge u-badge--emerald rounded-full" data-user-115-badge="both" title="${escapeHtml(tip)}"><i class="fa-solid fa-cloud"></i><span>115 双绑</span></span>`;
        }
        if (mode === 'personal') {
            const detail = [personalName, uid ? ('UID ' + uid) : ''].filter(Boolean).join(' · ');
            const tip = detail ? ('个人 115: ' + detail) : '已绑定个人 115 账号';
            return `<span class="u-badge u-badge--emerald rounded-full" data-user-115-badge="personal" title="${escapeHtml(tip)}"><i class="fa-solid fa-cloud"></i><span>115 个人</span></span>`;
        }
        if (mode === 'assigned') {
            const detail = assignedName || uid;
            const tip = detail ? ('管理员指定 115: ' + detail) : '已由管理员指定 115 播放账号';
            return `<span class="u-badge u-badge--sky rounded-full" data-user-115-badge="assigned" title="${escapeHtml(tip)}"><i class="fa-solid fa-cloud"></i><span>115 指定</span></span>`;
        }
        const tip = uid ? ('已绑定 115: ' + uid) : '已绑定 115 账号';
        return `<span class="u-badge u-badge--emerald rounded-full" data-user-115-badge="bound" title="${escapeHtml(tip)}"><i class="fa-solid fa-cloud"></i><span>115 已绑</span></span>`;
    }

    if (accountStatus === 'expired') {
        return '<span class="u-badge u-badge--rose rounded-full" data-user-115-badge="expired" title="授权已过期，需重新绑定"><i class="fa-solid fa-cloud"></i><span>115 失效</span></span>';
    }
    if (accountStatus === 'pending') {
        return '<span class="u-badge u-badge--amber rounded-full" data-user-115-badge="pending" title="已发起个人 115 绑定，等待扫码完成"><i class="fa-solid fa-cloud"></i><span>115 待扫码</span></span>';
    }
    if (row.require_personal_115 === true) {
        return '<span class="u-badge u-badge--amber rounded-full" data-user-115-badge="required" title="FBZ 已要求绑定个人 115，尚未绑定"><i class="fa-solid fa-cloud"></i><span>未绑 115</span></span>';
    }
    if (currentFilter === 'unbound115') {
        return '<span class="u-badge u-badge--neutral rounded-full" data-user-115-badge="unbound" title="尚未绑定 115 账号"><i class="fa-solid fa-cloud"></i><span>未绑 115</span></span>';
    }
    return '';
}

async function loadBindingOverview() {
    try {
        const res = await fetch(USERS_BINDING_OVERVIEW_URL, { credentials: 'same-origin', cache: 'no-store' });
        if (!res.ok) throw new Error('HTTP ' + res.status);
        const payload = await res.json();
        const rows = Array.isArray(payload) ? payload : (payload && (payload.data || payload.rows));
        if (!Array.isArray(rows)) throw new Error('invalid binding overview');
        bindingOverviewRows = rows;
        bindingOverviewError = '';
    } catch (err) {
        bindingOverviewRows = null;
        bindingOverviewError = String((err && err.message) || err || '');
    }
    updateUnbound115Stat();
    if (typeof renderUsers === 'function') {
        try { renderUsers(); } catch (_) {}
    }
}

function hasFullLibraryAccess(user) {
    return !!user && user.EnableAllFolders === true;
}

// 开服模板分类：VIP 就是全部库（all_vip）、仅常规库（normal）、仅成人库（adult）、混合自定义（custom）
function getUserLibraryTemplate(user) {
    if (!user) return 'normal';
    const raw = String(user.LibraryTemplate || user.library_template || '').trim().toLowerCase();
    if (raw === 'all_vip' || raw === 'normal' || raw === 'adult' || raw === 'custom') {
        return raw;
    }
    return hasFullLibraryAccess(user) ? 'all_vip' : 'normal';
}

function renderLibraryTemplateBadge(user) {
    const tpl = getUserLibraryTemplate(user);
    if (tpl === 'all_vip') {
        return '<span class="u-badge u-badge--violet rounded-full" title="开服模板：全部媒体库（VIP）"><i class="fa-solid fa-crown"></i><span>VIP全库</span></span>';
    }
    if (tpl === 'adult') {
        return '<span class="u-badge u-badge--pink rounded-full" title="开服模板：涩涩专享媒体库"><i class="fa-solid fa-fire"></i><span>涩涩库</span></span>';
    }
    if (tpl === 'normal') {
        return '<span class="u-badge u-badge--emerald rounded-full" title="开服模板：正经媒体库"><i class="fa-solid fa-film"></i><span>正经库</span></span>';
    }
    return '<span class="u-badge u-badge--amber rounded-full" title="自定义部分媒体库"><i class="fa-solid fa-sliders"></i><span>自定义</span></span>';
}

function renderUserStatusBadge(statusCat) {
    if (statusCat === 'admin_disabled') {
        return '<span data-user-status-badge data-status-category="admin_disabled" class="u-status-pill u-status-pill--rose rounded-full px-2.5 py-1 text-xs font-medium inline-flex items-center gap-1.5" title="管理员手动禁用"><span class="u-status-dot" aria-hidden="true"></span><span>已封禁</span></span>';
    }
    if (statusCat === 'disabled') {
        return '<span data-user-status-badge data-status-category="disabled" class="u-status-pill u-status-pill--rose rounded-full px-2.5 py-1 text-xs font-medium inline-flex items-center gap-1.5" title="账号已被系统禁用，非到期状态"><span class="u-status-dot" aria-hidden="true"></span><span>已禁用</span></span>';
    }
    if (statusCat === 'expired_disabled') {
        return '<span data-user-status-badge data-status-category="expired_disabled" class="u-status-pill u-status-pill--slate rounded-full px-2.5 py-1 text-xs font-medium inline-flex items-center gap-1.5" title="账号到期自动禁用"><span class="u-status-dot" aria-hidden="true"></span><span>已过期</span></span>';
    }
    if (statusCat === 'expired') {
        return '<span data-user-status-badge data-status-category="expired" class="u-status-pill u-status-pill--slate rounded-full px-2.5 py-1 text-xs font-medium inline-flex items-center gap-1.5" title="账号已超过有效期"><span class="u-status-dot" aria-hidden="true"></span><span>已过期</span></span>';
    }
    if (statusCat === 'expiring') {
        return '<span data-user-status-badge data-status-category="expiring" class="u-status-pill u-status-pill--amber rounded-full px-2.5 py-1 text-xs font-medium inline-flex items-center gap-1.5" title="账号将在 7 天内到期"><span class="u-status-dot" aria-hidden="true"></span><span>将到期</span></span>';
    }
    return '<span data-user-status-badge data-status-category="normal" class="u-status-pill u-status-pill--emerald rounded-full px-2.5 py-1 text-xs font-medium inline-flex items-center gap-1.5" title="账号状态正常"><span class="u-status-dot" aria-hidden="true"></span><span>活跃</span></span>';
}

function parseUserMaxConcurrent(rawVal) {
    if (rawVal === null || rawVal === undefined || rawVal === '') return 0;
    const n = Number.parseInt(rawVal, 10);
    return Number.isFinite(n) && n > 0 ? n : 0;
}

function renderUserConcurrentPill(user) {
    if (user && user.IsVIP) {
        return '<span class="u-pill u-pill--violet rounded-full" title="VIP 账号不限并发"><span class="u-pill-sym" aria-hidden="true">∞</span><span>无限</span></span>';
    }
    const maxConc = parseUserMaxConcurrent(user ? user.MaxConcurrent : 0);
    if (maxConc > 0) {
        return `<span class="u-pill u-pill--indigo u-tabular tabular-nums rounded-full" title="专属并发限制 ${maxConc} 台设备"><i class="fa-solid fa-tv u-pill-icon" aria-hidden="true"></i><span>${maxConc} 台</span></span>`;
    }
    return '<span class="u-pill u-pill--neutral rounded-full" title="未单独限制，跟随全局默认并发策略">默认</span>';
}

function normalizeUserDateOnly(rawDate) {
    const trimmed = String(rawDate || '').trim();
    if (!trimmed) return '';
    if (trimmed.startsWith('0001-01-01')) return '';
    const leadingMatch = /^(\d{4}-\d{2}-\d{2})(?:[T\s].*)?$/.exec(trimmed);
    if (leadingMatch) {
        const year = Number.parseInt(leadingMatch[1].slice(0, 4), 10);
        return year > 1900 ? leadingMatch[1] : '';
    }
    const dt = new Date(trimmed);
    if (!Number.isNaN(dt.getTime())) {
        if (dt.getUTCFullYear() <= 1900 || dt.getFullYear() <= 1900) return '';
        const pad = n => String(n).padStart(2, '0');
        return `${dt.getFullYear()}-${pad(dt.getMonth() + 1)}-${pad(dt.getDate())}`;
    }
    return trimmed;
}

function renderUserExpireDisplay(user) {
    const rawExpire = String((user && user.ExpireDate) || '').trim();
    const shortExpire = normalizeUserDateOnly(rawExpire);
    if (!shortExpire) {
        return '<span class="u-pill u-pill--permanent rounded-full" title="账号永久有效"><span class="u-pill-sym" aria-hidden="true">∞</span><span>永久有效</span></span>';
    }
    const safeShort = escapeHtml(shortExpire);
    const safeFull = escapeHtml(rawExpire);
    const cat = user ? user.StatusCat : '';
    let toneCls = 'u-date';
    if (cat === 'expired' || cat === 'expired_disabled') {
        toneCls = 'u-date u-date--expired';
    } else if (cat === 'expiring') {
        toneCls = 'u-date u-date--expiring';
    }
    return `<span class="${toneCls} tabular-nums" title="有效期至 ${safeFull}">${safeShort}</span>`;
}

function formatUserLoginParts(rawLogin) {
    if (!rawLogin) return null;
    const dt = new Date(rawLogin);
    if (Number.isNaN(dt.getTime()) || dt.getUTCFullYear() <= 1900) return null;
    const pad = n => String(n).padStart(2, '0');
    const y = dt.getFullYear();
    const m = pad(dt.getMonth() + 1);
    const d = pad(dt.getDate());
    const hh = pad(dt.getHours());
    const mm = pad(dt.getMinutes());
    const ss = pad(dt.getSeconds());
    return {
        shortText: `${y}-${m}-${d}`,
        fullText: `${y}-${m}-${d} ${hh}:${mm}:${ss}`
    };
}

function renderUserLoginDisplay(rawLogin) {
    const parts = formatUserLoginParts(rawLogin);
    if (!parts) {
        return '<span class="u-pill u-pill--muted rounded-full">从未</span>';
    }
    return `<span class="u-login-date tabular-nums" title="最后登录: ${escapeHtml(parts.fullText)}">${escapeHtml(parts.shortText)}</span>`;
}

function hasFreeRequest(user) {
    if (!user) return false;
    if (typeof user.req_free === 'boolean') return user.req_free;
    return Number(user.req_free) === 1;
}

function cachedBindingOverviewRows() {
    if (typeof ApiCache === 'undefined' || !ApiCache.getSync) return null;
    const payload = ApiCache.getSync(USERS_BINDING_OVERVIEW_URL);
    if (payload && Array.isArray(payload.data)) return payload.data;
    if (payload && Array.isArray(payload.rows)) return payload.rows;
    return Array.isArray(payload) ? payload : null;
}

function exactUnbound115Count() {
    if (typeof window.__ep115BindingOverviewUnboundCount === 'function') {
        const count = Number(window.__ep115BindingOverviewUnboundCount());
        if (Number.isInteger(count) && count >= 0) return count;
    }
    if (Array.isArray(bindingOverviewRows)) {
        return bindingOverviewRows.filter(row => row && row.bound !== true).length;
    }
    const overviewRows = cachedBindingOverviewRows();
    if (overviewRows) {
        return overviewRows.filter(row => row && row.bound !== true).length;
    }
    return null;
}

function updateUnbound115Stat() {
    const stat = document.getElementById('stat-unbound115');
    if (!stat) return;
    if (!is115BindingOverviewReady()) {
        stat.innerText = '--';
        const error = bindingOverviewError || (typeof window.__ep115BindingOverviewError === 'function'
            ? window.__ep115BindingOverviewError()
            : '');
        stat.title = error ? '115 绑定状态读取失败，请刷新后重试' : '正在读取 115 绑定状态';
        return;
    }

    const count = exactUnbound115Count();
    if (count !== null) {
        stat.innerText = count;
        stat.title = '只显示尚未绑定 115 的用户';
        return;
    }

    stat.innerText = '--';
    stat.title = '正在读取完整的 115 绑定概览';
}

function renderUsers() {
    const desktopBody = document.getElementById('user-list-body-desktop');
    const mobileBody = document.getElementById('user-list-body-mobile');
    const searchQ = document.getElementById('search-input').value.toLowerCase();
    const sortOpt = currentSort;

    const summary = usersServerManaged ? usersStats : {
        total: users.length,
        tpl_all_vip: users.filter(u => getUserLibraryTemplate(u) === 'all_vip').length,
        tpl_normal: users.filter(u => getUserLibraryTemplate(u) === 'normal').length,
        tpl_adult: users.filter(u => getUserLibraryTemplate(u) === 'adult').length,
        free_request: users.filter(hasFreeRequest).length,
        tg: users.filter(u => u.TgUserId).length,
        active: users.filter(u => u.StatusCat === 'normal' || u.StatusCat === 'expiring').length,
        expiring: users.filter(u => u.StatusCat === 'expiring').length,
        error: users.filter(u => u.StatusCat === 'admin_disabled' || u.StatusCat === 'disabled' || u.StatusCat === 'expired_disabled' || u.StatusCat === 'expired').length
    };
    const setStatText = (id, val) => { const el = document.getElementById(id); if (el) el.innerText = val; };
    setStatText('stat-total', summary.total ?? 0);
    setStatText('stat-tpl-all-vip', summary.tpl_all_vip ?? summary.full_access ?? 0);
    setStatText('stat-tpl-normal', summary.tpl_normal ?? 0);
    setStatText('stat-tpl-adult', summary.tpl_adult ?? 0);
    setStatText('stat-free-request', summary.free_request ?? 0);
    setStatText('stat-tg', summary.tg ?? 0);
    setStatText('stat-active', summary.active ?? 0);
    setStatText('stat-expiring', summary.expiring ?? 0);
    setStatText('stat-error', summary.error ?? 0);
    updateUnbound115Stat();

    let filtered = users.slice();
    if (!usersServerManaged) {
        filtered = users.filter(u => {
        const matchName = u.Name.toLowerCase().includes(searchQ);
        const remarkVal = u.remark || u.Remark || "";
        const matchRemark = remarkVal.toLowerCase().includes(searchQ);
        const tgId = u.TgUserId || "";
        const matchTgId = tgId.includes(searchQ);

        if (searchQ && !(matchName || matchRemark || matchTgId)) return false;
        const tpl = getUserLibraryTemplate(u);
        if ((currentFilter === 'tpl_all_vip' || currentFilter === 'full_access' || currentFilter === 'vip') && tpl !== 'all_vip') return false;
        if (currentFilter === 'tpl_normal' && tpl !== 'normal') return false;
        if (currentFilter === 'tpl_adult' && tpl !== 'adult') return false;
        if (currentFilter === 'partial_access' && tpl === 'all_vip') return false;
        if (currentFilter === 'free_request' && !hasFreeRequest(u)) return false;
        if (currentFilter === 'tg' && !u.TgUserId) return false;
        if (currentFilter === 'active' && !(u.StatusCat === 'normal' || u.StatusCat === 'expiring')) return false;
        if (currentFilter === 'expiring' && u.StatusCat !== 'expiring') return false;
        if (currentFilter === 'unbound115' && !isUserUnbound115(u)) return false;
        // 标签筛选（支持多选，或关系）
        if (currentTagFilters.size > 0) {
            const userTags = (u.tags || '').split(',').filter(t => t.trim());
            // 用户包含任意一个选中标签即可
            const hasMatch = [...currentTagFilters].some(tag => userTags.includes(tag));
            if (!hasMatch) return false;
        }
        if (currentFilter === 'error' && !(u.StatusCat === 'admin_disabled' || u.StatusCat === 'disabled' || u.StatusCat === 'expired_disabled' || u.StatusCat === 'expired')) return false;
        return true;
        });

        if (sortOpt === 'default') {
        filtered.sort((a, b) => {
            // 置顶用户优先
            const aPinned = a.Pinned || a.pinned ? 1 : 0;
            const bPinned = b.Pinned || b.pinned ? 1 : 0;
            if (aPinned !== bPinned) return bPinned - aPinned;
            if (a.IsAdmin !== b.IsAdmin) return a.IsAdmin ? -1 : 1;
            const aVip = a.IsVIP || getUserLibraryTemplate(a) === 'all_vip';
            const bVip = b.IsVIP || getUserLibraryTemplate(b) === 'all_vip';
            if (aVip !== bVip) return aVip ? -1 : 1;
            const aHasRemark = (a.remark || a.Remark) ? 1 : 0;
            const bHasRemark = (b.remark || b.Remark) ? 1 : 0;
            if (aHasRemark !== bHasRemark) return bHasRemark - aHasRemark;
            return a.Name.localeCompare(b.Name);
        });
    } else if (sortOpt === 'name') {
        filtered.sort((a, b) => {
            // 置顶优先
            const aPinned = a.Pinned || a.pinned ? 1 : 0;
            const bPinned = b.Pinned || b.pinned ? 1 : 0;
            if (aPinned !== bPinned) return bPinned - aPinned;
            return a.Name.localeCompare(b.Name);
        });
    } else if (sortOpt === 'login') {
        filtered.sort((a, b) => {
            // 置顶优先
            const aPinned = a.Pinned || a.pinned ? 1 : 0;
            const bPinned = b.Pinned || b.pinned ? 1 : 0;
            if (aPinned !== bPinned) return bPinned - aPinned;
            return new Date(b.LastLoginDate||0) - new Date(a.LastLoginDate||0);
        });
    } else if (sortOpt === 'expire_asc') {
        filtered.sort((a, b) => {
            // 置顶优先
            const aPinned = a.Pinned || a.pinned ? 1 : 0;
            const bPinned = b.Pinned || b.pinned ? 1 : 0;
            if (aPinned !== bPinned) return bPinned - aPinned;
            return new Date(a.ExpireDate||'2099-12-31') - new Date(b.ExpireDate||'2099-12-31');
        });
    } else if (sortOpt === 'route') {
        // 线路排序：有限制优先，无限制在后
        filtered.sort((a, b) => {
            const aPinned = a.Pinned || a.pinned ? 1 : 0;
            const bPinned = b.Pinned || b.pinned ? 1 : 0;
            if (aPinned !== bPinned) return bPinned - aPinned;
            const aHasRoute = (a.AllowRoutes || a.BlockRoutes) ? 1 : 0;
            const bHasRoute = (b.AllowRoutes || b.BlockRoutes) ? 1 : 0;
            if (aHasRoute !== bHasRoute) return bHasRoute - aHasRoute;
            // 都有限制时，按允许线路数排序
            const aAllow = (a.AllowRoutes || '').split(',').filter(r => r.trim()).length;
            const bAllow = (b.AllowRoutes || '').split(',').filter(r => r.trim()).length;
            return aAllow - bAllow;
        });
    } else if (sortOpt === 'stream') {
        // 并发限制排序：VIP无限排最前，有限制的按数量倒序，未配置排最后
        filtered.sort((a, b) => {
            const aPinned = a.Pinned || a.pinned ? 1 : 0;
            const bPinned = b.Pinned || b.pinned ? 1 : 0;
            if (aPinned !== bPinned) return bPinned - aPinned;

            // VIP 用户排最前（无限）
            const aVIP = a.IsVIP ? 1 : 0;
            const bVIP = b.IsVIP ? 1 : 0;
            if (aVIP !== bVIP) return bVIP - aVIP;

            const aNum = parseUserMaxConcurrent(a.MaxConcurrent);
            const bNum = parseUserMaxConcurrent(b.MaxConcurrent);

            // 未单独配置 (<= 0 / null / undefined / "") 排最后
            const aNotSet = aNum <= 0;
            const bNotSet = bNum <= 0;
            if (aNotSet && bNotSet) return 0;
            if (aNotSet) return 1;
            if (bNotSet) return -1;

            // 都有限制时，按数量倒序（限制多的排前面）
            return bNum - aNum;
        });
        }
    }

    // 服务端分页；旧接口响应仍按当前每页数量切片。
    let totalPages;
    let pageUsers;
    let filteredTotal;
    if (usersServerManaged) {
        totalPages = usersTotalPages;
        filteredTotal = usersTotal;
        pageUsers = filtered;
    } else {
        const effectivePageSize = pageSize;
        totalPages = Math.max(1, Math.ceil(filtered.length / effectivePageSize));
        if (currentPage > totalPages) currentPage = totalPages;
        const pageStart = (currentPage - 1) * effectivePageSize;
        pageUsers = filtered.slice(pageStart, pageStart + effectivePageSize);
        filteredTotal = filtered.length;
    }
    renderPagination(filteredTotal, totalPages);

    let desktopHtml = "";
    let mobileHtml = "";

    pageUsers.forEach(u => {
        const rawId = String(u.Id ?? '');
        const safeIdAttr = escapeHtml(rawId);
        const safeIdJs = escapeJsArg(rawId);
        const rawName = String(u.Name ?? '');
        const safeName = escapeHtml(rawName);
        const avatarTone = getUserAvatarTone(rawName || rawId);
        const avatarInitial = escapeHtml(getUserAvatarInitial(rawName));
        const avatarUrl = '/api/user/image/' + encodeURIComponent(rawId) + '?v=' + encodeURIComponent(String(u.PrimaryImageTag || Date.now()));
        const avatarTag = u.PrimaryImageTag
            ? `<div class="u-avatar u-avatar--${avatarTone} ring-1 ring-inset"><img src="${escapeHtml(avatarUrl)}" alt="" loading="lazy" decoding="async" class="u-avatar-img" onerror="this.onerror=null;this.style.display='none';if(this.nextElementSibling)this.nextElementSibling.style.display='flex';"><span class="u-avatar-fallback" style="display:none;">${avatarInitial}</span></div>`
            : `<div class="u-avatar u-avatar--${avatarTone} ring-1 ring-inset">${avatarInitial}</div>`;

        const badge = renderUserStatusBadge(u.StatusCat);
        const isSelected = selectedUsers.has(rawId) || selectedUsers.has(u.Id);
        const isChecked = isSelected ? 'checked' : '';
        const selectedCls = isSelected ? ' is-selected' : '';
        const isPinned = Boolean(u.Pinned || u.pinned);

        const adminBadge = u.IsAdmin
            ? '<span class="u-badge u-badge--admin rounded-full" title="系统管理员"><i class="fa-solid fa-shield-halved"></i><span>ADMIN</span></span>'
            : '';
        const pinBadge = isPinned
            ? '<span class="u-badge u-badge--pin rounded-full" title="已置顶用户"><i class="fa-solid fa-thumbtack"></i><span>置顶</span></span>'
            : '';
        const vipBadge = (u.IsVIP && getUserLibraryTemplate(u) !== 'all_vip')
            ? '<span class="u-badge u-badge--violet rounded-full" title="VIP 账号"><i class="fa-solid fa-crown"></i><span>VIP</span></span>'
            : '';
        const accessBadge = renderLibraryTemplateBadge(u);
        const bindingBadge = renderUser115BindingBadge(u);

        // 求片权限胶囊
        let reqBadge = '';
        const reqFree = Number(u.req_free) === 1 || u.req_free === true;
        const rawReqCount = u.req_free_count;
        const reqFreeCount = (rawReqCount === null || rawReqCount === undefined || rawReqCount === '')
            ? null
            : Number.parseInt(rawReqCount, 10);
        if (reqFree) {
            if (reqFreeCount === -1 || reqFreeCount === null) {
                reqBadge = '<span class="u-badge u-badge--teal rounded-full" title="免费求片无限次"><i class="fa-solid fa-gift"></i><span>免费∞</span></span>';
            } else if (Number.isFinite(reqFreeCount) && reqFreeCount > 0) {
                reqBadge = `<span class="u-badge u-badge--teal u-tabular rounded-full" title="免费求片剩余 ${reqFreeCount} 次"><i class="fa-solid fa-gift"></i><span>免费${reqFreeCount}次</span></span>`;
            } else {
                reqBadge = '<span class="u-badge u-badge--neutral rounded-full" title="免费求片次数已用完"><i class="fa-solid fa-gift"></i><span>已用完</span></span>';
            }
        }

        // 自定义用户标签胶囊
        let userTagsHtml = '';
        const userTags = String(u.tags || '').split(',').map(t => t.trim()).filter(Boolean);
        if (userTags.length > 0) {
            userTagsHtml = userTags.map(tagName => {
                const tagInfo = allTags.find(t => t && t.name === tagName);
                const color = tagInfo?.color || 'blue';
                const colorClass = TAG_COLOR_CLASSES[color] || TAG_COLOR_CLASSES['blue'];
                const safeTag = escapeHtml(tagName);
                return `<span class="u-badge rounded-full ${colorClass.bg} ${colorClass.text} ${colorClass.dark_bg} ${colorClass.dark_text}" title="标签: ${safeTag}">${safeTag}</span>`;
            }).join('');
        }

        // 第 2 行紧凑副信息（仅当存在 TG ID 或备注时渲染，消除第 1 行重复 TG 徽章）
        const rawTgId = String(u.TgUserId ?? '').trim();
        const rawRemark = String(u.remark || u.Remark || '').trim();
        const safeTgId = escapeHtml(rawTgId);
        const safeTgIdJs = escapeJsArg(rawTgId);
        const safeRemark = escapeHtml(rawRemark);
        const tgChipHtml = rawTgId
            ? `<button type="button" class="u-tg-chip" onclick="event.stopPropagation(); copyTgId(${safeTgIdJs})" title="点击复制 TG ID: ${safeTgId}"><i class="fa-brands fa-telegram"></i><span class="font-mono u-tabular">${safeTgId}</span></button>`
            : '';
        const remarkChipHtml = rawRemark
            ? `<span class="u-user-remark truncate" title="${safeRemark}">${safeRemark}</span>`
            : '';
        const secondaryRowHtml = (tgChipHtml || remarkChipHtml)
            ? `<div class="u-user-secondary">${tgChipHtml}${remarkChipHtml}</div>`
            : '';

        const concurrentPill = renderUserConcurrentPill(u);
        const expireDisplay = renderUserExpireDisplay(u);
        const loginDisplay = renderUserLoginDisplay(u.LastLoginDate);
        const routeBadgesHtml = renderRouteBadge(u.AllowRoutes, u.BlockRoutes);

        desktopHtml += `
            <tr class="users-row${selectedCls}" data-user-id="${safeIdAttr}">
                <td class="text-center whitespace-nowrap">
                    <input type="checkbox" value="${safeIdAttr}" onchange="toggleSelectUser(${safeIdJs}, this.checked)" class="user-checkbox w-4 h-4 rounded text-brand-500 cursor-pointer" ${isChecked} aria-label="选择用户 ${safeName}">
                </td>
                <td>
                    <div class="u-user-cell">
                        ${avatarTag}
                        <div class="u-user-meta">
                            <div class="u-user-primary">
                                <span class="u-user-name truncate" title="${safeName}">${safeName}</span>
                                ${adminBadge}${pinBadge}${vipBadge}${accessBadge}${reqBadge}${bindingBadge}${userTagsHtml}
                            </div>
                            ${secondaryRowHtml}
                        </div>
                    </div>
                </td>
                <td class="whitespace-nowrap">${concurrentPill}</td>
                <td class="whitespace-nowrap">${badge}</td>
                <td class="whitespace-nowrap">${expireDisplay}</td>
                <td class="whitespace-nowrap" data-user-route-cell="${safeIdAttr}">${routeBadgesHtml}</td>
                <td class="whitespace-nowrap">${loginDisplay}</td>
                <td class="text-right whitespace-nowrap">
                    <div class="u-action-group inline-flex items-center justify-end gap-1.5">
                        <button type="button" onclick="togglePinUser(${safeIdJs}, ${isPinned ? 'false' : 'true'})" class="u-act-pin w-8 h-8 rounded-full${isPinned ? ' is-pinned' : ''}" title="${isPinned ? '取消置顶' : '置顶用户'}" aria-label="${isPinned ? '取消置顶' : '置顶用户'}">
                            <i class="fa-solid fa-thumbtack"></i>
                        </button>
                        <button type="button" onclick="openEditUserModal(${safeIdJs})" class="u-act-btn u-act-btn--config rounded-full px-3 py-1.5">
                            <i class="fa-solid fa-sliders"></i><span>配置</span>
                        </button>
                        <button type="button" onclick="deleteUser(${safeIdJs})" class="u-act-btn u-act-btn--delete rounded-full px-3 py-1.5 bg-rose-50 text-rose-600 hover:bg-rose-100 dark:text-rose-400 dark:hover:bg-rose-500/20">
                            <span>注销</span>
                        </button>
                    </div>
                </td>
            </tr>`;

        mobileHtml += `
            <div class="user-mobile-card apple-card p-4 !rounded-2xl flex items-start gap-3${selectedCls}" data-user-id="${safeIdAttr}">
                <input type="checkbox" value="${safeIdAttr}" onchange="toggleSelectUser(${safeIdJs}, this.checked)" class="user-checkbox mt-2.5 w-4 h-4 rounded text-brand-500 cursor-pointer shrink-0" ${isChecked} aria-label="选择用户 ${safeName}">
                <div class="flex-1 min-w-0">
                    <div class="flex justify-between items-start gap-2.5">
                        <div class="u-user-cell flex-1 min-w-0">
                            ${avatarTag}
                            <div class="u-user-meta">
                                <div class="u-user-primary">
                                    <span class="u-user-name truncate" title="${safeName}">${safeName}</span>
                                    ${adminBadge}${pinBadge}${vipBadge}${accessBadge}${reqBadge}${bindingBadge}${userTagsHtml}
                                </div>
                                ${secondaryRowHtml}
                            </div>
                        </div>
                        <div class="shrink-0">${badge}</div>
                    </div>
                    <div class="u-mob-meta-row">
                        ${concurrentPill}
                        ${expireDisplay}
                        ${loginDisplay}
                    </div>
                    <div class="mt-2 flex flex-wrap gap-1" data-user-route-cell="${safeIdAttr}">${routeBadgesHtml}</div>
                    <div class="u-mob-actions">
                        <button type="button" onclick="togglePinUser(${safeIdJs}, ${isPinned ? 'false' : 'true'})" class="u-act-btn u-act-btn--pin-mob rounded-full${isPinned ? ' is-pinned' : ''}">
                            <i class="fa-solid fa-thumbtack"></i><span>${isPinned ? '取消置顶' : '置顶'}</span>
                        </button>
                        <button type="button" onclick="openEditUserModal(${safeIdJs})" class="u-act-btn u-act-btn--config rounded-full">
                            <i class="fa-solid fa-sliders"></i><span>配置</span>
                        </button>
                        <button type="button" onclick="deleteUser(${safeIdJs})" class="u-act-btn u-act-btn--delete rounded-full bg-rose-50 text-rose-600 hover:bg-rose-100 dark:text-rose-400 dark:hover:bg-rose-500/20">
                            <span>注销</span>
                        </button>
                    </div>
                </div>
            </div>`;
    });

    const emptyMessage = currentFilter === 'unbound115' && !is115BindingOverviewReady()
        ? '正在读取 115 绑定状态...'
        : '无符合条件的用户';
    const hasActiveCondition = currentFilter !== 'all' || Boolean(searchQ) || currentTagFilters.size > 0;
    const emptyResetBtn = hasActiveCondition
        ? `<button type="button" onclick="resetUsersFilterState()" class="mt-3 ra-act-btn ra-act-btn--slate"><i class="fa-solid fa-rotate-left text-[10px]"></i>显示全部用户</button>`
        : '';
    const emptyInner = `<div class="py-12 flex flex-col items-center justify-center text-gray-400"><i class="fa-solid fa-users-slash text-2xl opacity-45 mb-2.5"></i><p class="text-[13px] font-bold text-gray-500 dark:text-gray-400">${emptyMessage}</p>${emptyResetBtn}</div>`;
    const renderSignature = buildUsersRenderSignature(pageUsers, filteredTotal, totalPages);
    if (renderSignature !== lastUsersRenderSignature || desktopBody.dataset.renderError === '1') {
        desktopBody.innerHTML = desktopHtml || `<tr><td colspan="8" class="px-6 text-center">${emptyInner}</td></tr>`;
        mobileBody.innerHTML = mobileHtml || `<div class="apple-card text-center">${emptyInner}</div>`;
        lastUsersRenderSignature = renderSignature;
        lastRenderedPageUsers = pageUsers;
        lastRenderedFilteredTotal = filteredTotal;
        lastRenderedTotalPages = totalPages;
        delete desktopBody.dataset.renderError;
    }

    const allBoxD = document.getElementById('selectAll-desktop');
    const allBoxM = document.getElementById('selectAll-mobile');
    const renderedIds = pageUsers.map(u => String(u.Id ?? ''));
    const selectedOnPage = renderedIds.filter(id => selectedUsers.has(id)).length;
    const allSelected = renderedIds.length > 0 && selectedOnPage === renderedIds.length;
    const someSelected = selectedOnPage > 0 && !allSelected;

    if (allBoxD) {
        allBoxD.checked = allSelected;
        allBoxD.indeterminate = someSelected;
    }
    if (allBoxM) {
        allBoxM.checked = allSelected;
        allBoxM.indeterminate = someSelected;
    }

    syncUsersStickyOffset();
    updateStickyBar();
}

function goToPage(p) {
    if (p < 1 || p > window._totalPages) return;
    currentPage = p;
    if (usersServerManaged) loadUsers();
    else renderUsers();
    const scroller = typeof document !== 'undefined' ? document.querySelector('main')?.parentElement : null;
    if (scroller && typeof scroller.scrollTo === 'function') {
        scroller.scrollTo({ top: 0, behavior: 'smooth' });
    }
    if (typeof window !== 'undefined' && typeof window.scrollTo === 'function') {
        window.scrollTo({ top: 0, behavior: 'smooth' });
    }
}

function renderPagination(total, pages) {
    window._totalPages = pages;
    const bar = document.getElementById('pagination-bar');
    if (!bar) return;
    // 始终保留分页和每页数量，避免旧“全部”偏好导致无法切回分页。
    bar.style.display = 'flex';
    document.getElementById('page-total-count').textContent = total;
    document.getElementById('page-current').textContent = currentPage;
    document.getElementById('page-total-pages').textContent = pages;

    // 前进/后退按钮状态
    const firstBtn = document.getElementById('page-first-btn');
    const prevBtn = document.getElementById('page-prev-btn');
    const nextBtn = document.getElementById('page-next-btn');
    const lastBtn = document.getElementById('page-last-btn');
    if (firstBtn) firstBtn.disabled = currentPage === 1;
    if (prevBtn) prevBtn.disabled = currentPage === 1;
    if (lastBtn) lastBtn.disabled = currentPage === pages;
    if (nextBtn) nextBtn.disabled = currentPage === pages;
    [firstBtn, prevBtn].forEach(b => {
        if (b) b.style.opacity = currentPage === 1 ? '0.38' : '1';
    });
    [lastBtn, nextBtn].forEach(b => {
        if (b) b.style.opacity = currentPage === pages ? '0.38' : '1';
    });

    // 胶囊页码按钮（最多显示 7 个）
    const numDiv = document.getElementById('page-numbers');
    if (!numDiv) return;
    let html = '';
    const radius = window.matchMedia?.('(max-width: 640px)').matches ? 1 : 3;
    let start = Math.max(1, currentPage - radius);
    let end = Math.min(pages, currentPage + radius);
    if (end - start < radius * 2) { if (start === 1) end = Math.min(pages, radius * 2 + 1); else start = Math.max(1, pages - radius * 2); }
    for (let i = start; i <= end; i++) {
        const active = i === currentPage;
        html += `<button type="button" onclick="goToPage(${i})" aria-current="${active ? 'page' : 'false'}" class="u-page-btn rounded-full${active ? ' is-active' : ''}">${i}</button>`;
    }
    numDiv.innerHTML = html;
}

function syncSelectedUserRows() {
    document.querySelectorAll('.user-checkbox').forEach(cb => {
        const checked = selectedUsers.has(cb.value);
        cb.checked = checked;
        const row = cb.closest('tr.users-row, .user-mobile-card');
        if (row) row.classList.toggle('is-selected', checked);
    });
    const renderedIds = lastRenderedPageUsers.map(u => String(u.Id ?? ''));
    const selectedOnPage = renderedIds.filter(id => selectedUsers.has(id)).length;
    const allSelected = renderedIds.length > 0 && selectedOnPage === renderedIds.length;
    const someSelected = selectedOnPage > 0 && !allSelected;
    const allBoxD = document.getElementById('selectAll-desktop');
    const allBoxM = document.getElementById('selectAll-mobile');
    if (allBoxD) {
        allBoxD.checked = allSelected;
        allBoxD.indeterminate = someSelected;
    }
    if (allBoxM) {
        allBoxM.checked = allSelected;
        allBoxM.indeterminate = someSelected;
    }
    lastUsersRenderSignature = buildUsersRenderSignature(
        lastRenderedPageUsers,
        lastRenderedFilteredTotal,
        lastRenderedTotalPages
    );
}

function toggleSelectUser(uid, isChecked) {
    const key = String(uid ?? '');
    if (!key) return;
    if (isChecked) selectedUsers.add(key);
    else selectedUsers.delete(key);
    syncSelectedUserRows();
    updateStickyBar();
}

function toggleSelectAll(checkbox) {
    const shouldCheck = Boolean(checkbox && checkbox.checked);
    document.querySelectorAll('.user-checkbox').forEach(b => {
        if (shouldCheck) selectedUsers.add(b.value);
        else selectedUsers.delete(b.value);
    });
    syncSelectedUserRows();
    updateStickyBar();
}

function updateStickyBar() {
    const bar = document.getElementById('batch-action-bar');
    const countSpan = document.getElementById('batch-count');
    if (selectedUsers.size > 0) {
        countSpan.innerText = selectedUsers.size;
        bar.classList.remove('translate-y-32', 'opacity-0');
        bar.classList.add('translate-y-0', 'opacity-100');
    } else {
        bar.classList.remove('translate-y-0', 'opacity-100');
        bar.classList.add('translate-y-32', 'opacity-0');
    }
}

// 复制 TG ID 到剪贴板
function copyTgId(tgId) {
    navigator.clipboard.writeText(tgId).then(() => {
        showToast('success', '复制成功', 'TG ID: ' + tgId);
    }).catch(() => {
        // 降级方案
        const textarea = document.createElement('textarea');
        textarea.value = tgId;
        document.body.appendChild(textarea);
        textarea.select();
        document.execCommand('copy');
        document.body.removeChild(textarea);
        showToast('success', '复制成功', 'TG ID: ' + tgId);
    });
}

// ==========================================
// 审计日志弹窗
// ==========================================
let auditCurrentPage = 1;
let auditTotalPages = 1;

function openAuditLogsModal() {
    const modal = document.getElementById('audit-logs-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');

    // 设置默认日期范围
    const end = new Date();
    const start = new Date();
    start.setDate(start.getDate() - 30);
    document.getElementById('audit-filter-start').value = start.toISOString().split('T')[0];
    document.getElementById('audit-filter-end').value = end.toISOString().split('T')[0];

    auditCurrentPage = 1;
    loadAuditLogsList();
}

function closeAuditLogsModal() {
    const modal = document.getElementById('audit-logs-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

async function loadAuditLogsList() {
    const listEl = document.getElementById('audit-logs-list');
    const countEl = document.getElementById('audit-logs-count');

    listEl.innerHTML = '<div class="text-center py-8 text-gray-400 text-[12px]"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载中...</div>';

    const action = document.getElementById('audit-filter-action').value;
    const start = document.getElementById('audit-filter-start').value;
    const end = document.getElementById('audit-filter-end').value;

    try {
        const params = new URLSearchParams({ page: auditCurrentPage, limit: 20 });
        if (action) params.append('action', action);
        if (start) params.append('start_date', start);
        if (end) params.append('end_date', end);

        const res = await fetch(`/api/manage/audit_logs?${params}`);
        const data = await res.json();

        if (data.status === 'success') {
            const logs = data.data.logs || [];
            const totalCount = data.data.total_count || 0;
            auditTotalPages = data.data.total_pages || 1;

            countEl.textContent = `共 ${totalCount} 条`;

            if (logs.length === 0) {
                listEl.innerHTML = '<div class="text-center py-8 text-gray-400 text-[12px]">暂无审计日志</div>';
                return;
            }

            listEl.innerHTML = logs.map(log => {
                const time = formatAuditTime(log.created_at);
                const actionColor = getAuditActionColor(log.action);
                return `
                    <div class="bg-gray-50 dark:bg-gray-800/50 rounded-xl p-4 border border-gray-100 dark:border-white/5">
                        <div class="flex items-start justify-between gap-3">
                            <div class="flex-1">
                                <div class="flex items-center gap-2 mb-1">
                                    <span class="text-[13px] font-bold ${actionColor}">${log.action}</span>
                                    ${log.target_count > 1 ? `<span class="text-[10px] px-1.5 py-0.5 rounded bg-gray-200 dark:bg-gray-700 text-gray-500">×${log.target_count}</span>` : ''}
                                </div>
                                <div class="text-[12px] text-gray-600 dark:text-gray-400">
                                    <span class="font-bold text-gray-800 dark:text-gray-200">${escapeHtml(log.admin_name)}</span>
                                    ${log.target_user_name ? `<span class="mx-1">→</span><span>${escapeHtml(log.target_user_name)}</span>` : ''}
                                </div>
                                ${log.details ? `<div class="text-[11px] text-gray-400 mt-1 truncate">${escapeHtml(log.details)}</div>` : ''}
                            </div>
                            <div class="text-right shrink-0">
                                <div class="text-[11px] text-gray-500">${time}</div>
                                ${log.ip_address ? `<div class="text-[10px] text-gray-400">${log.ip_address}</div>` : ''}
                            </div>
                        </div>
                    </div>
                `;
            }).join('');

            // 更新分页
            document.getElementById('audit-page-info').textContent = `${auditCurrentPage}/${auditTotalPages}`;
            document.getElementById('audit-prev-btn').disabled = auditCurrentPage <= 1;
            document.getElementById('audit-next-btn').disabled = auditCurrentPage >= auditTotalPages;
        } else {
            listEl.innerHTML = `<div class="text-center py-8 text-red-500 text-[12px]">${data.message || '加载失败'}</div>`;
        }
    } catch (e) {
        listEl.innerHTML = `<div class="text-center py-8 text-red-500 text-[12px]">加载失败: ${e.message}</div>`;
    }
}

function getAuditActionColor(action) {
    if (action.includes('删除')) return 'text-red-500';
    if (action.includes('启用')) return 'text-green-500';
    if (action.includes('禁用')) return 'text-orange-500';
    if (action.includes('续期')) return 'text-blue-500';
    return 'text-gray-600 dark:text-gray-300';
}

function formatAuditTime(timeStr) {
    try {
        const dt = new Date(timeStr);
        const now = new Date();
        const diff = now - dt;

        if (diff < 60000) return '刚刚';
        if (diff < 3600000) return `${Math.floor(diff / 60000)} 分钟前`;
        if (diff < 86400000) return `${Math.floor(diff / 3600000)} 小时前`;
        if (diff < 604800000) return `${Math.floor(diff / 86400000)} 天前`;

        return dt.toLocaleDateString() + ' ' + dt.toLocaleTimeString().substring(0, 5);
    } catch {
        return timeStr;
    }
}

function auditPrevPage() {
    if (auditCurrentPage > 1) {
        auditCurrentPage--;
        loadAuditLogsList();
    }
}

function auditNextPage() {
    if (auditCurrentPage < auditTotalPages) {
        auditCurrentPage++;
        loadAuditLogsList();
    }
}

function resetAuditFilters() {
    document.getElementById('audit-filter-action').value = '';
    const end = new Date();
    const start = new Date();
    start.setDate(start.getDate() - 30);
    document.getElementById('audit-filter-start').value = start.toISOString().split('T')[0];
    document.getElementById('audit-filter-end').value = end.toISOString().split('T')[0];
    auditCurrentPage = 1;
    loadAuditLogsList();
}

// ==========================================
// 删除用户密码验证
// ==========================================
let pendingDeleteUserId = null;
let pendingBatchDelete = false;
let adminUsersList = [];

async function loadAdminUsersList() {
    try {
        const res = await fetch('/api/manage/user/admin_list');
        const json = await res.json();
        if (json.status === 'success') {
            adminUsersList = json.data || [];
            // 填充自定义下拉菜单
            const menu = document.getElementById('delete-admin-select-menu');
            const display = document.getElementById('delete-admin-select-display');
            const input = document.getElementById('delete-admin-select');

            if (menu && adminUsersList.length > 0) {
                menu.innerHTML = adminUsersList.map((name, idx) =>
                    `<div class="custom-select-option ${idx === 0 ? 'active' : ''}" data-value="${name}" onclick="selectCustomOption('delete-admin-select', '${name}', '${name}')">
                        <i class="fa-solid fa-user-shield custom-select-option-icon text-gray-400"></i>
                        <span>${name}</span>
                    </div>`
                ).join('');
                if (display) display.textContent = adminUsersList[0];
                if (input) input.value = adminUsersList[0];
            }
        }
    } catch (e) {
        console.error('加载管理员列表失败:', e);
    }
}

function openDeletePasswordModal(isBatch = false, uid = null) {
    pendingDeleteUserId = uid;
    pendingBatchDelete = isBatch;

    const modal = document.getElementById('delete-password-modal');
    const title = document.getElementById('delete-password-title');
    const desc = document.getElementById('delete-password-desc');
    const hint = document.getElementById('delete-password-hint');
    const adminSelect = document.getElementById('delete-admin-select');
    const adminSelectDropdown = document.getElementById('delete-admin-select-dropdown');
    const passwordInput = document.getElementById('delete-password-input');

    // 确保显示账号选择框和密码输入框
    if (adminSelectDropdown) adminSelectDropdown.classList.remove('hidden');
    passwordInput.parentElement.classList.remove('hidden');
    hint.classList.remove('hidden');

    if (isBatch) {
        title.textContent = '批量删除验证';
        desc.textContent = `批量删除 ${selectedUsers.size} 个用户需要验证管理员账号和密码。`;
        hint.textContent = '批量删除每次都需要验证';
    } else {
        title.textContent = '安全验证';
        desc.textContent = '删除用户需要验证管理员账号和密码。';
        hint.textContent = '验证成功后 30 分钟内可免密删除单个用户';
    }

    passwordInput.value = '';
    modal.classList.remove('hidden');
    modal.classList.add('flex');

    // 加载管理员列表
    loadAdminUsersList();

    // 聚焦密码输入框
    setTimeout(() => passwordInput.focus(), 100);
}

// ==================== 置顶用户功能 ====================
async function togglePinUser(userId, pin) {
    try {
        const res = await fetch('/api/manage/user/pin', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({user_id: userId, pinned: pin})
        });
        const json = await res.json();
        if (json.status === 'success') {
            await loadUsers();
        } else {
            usersToast('error', json.message || '操作失败');
        }
    } catch (e) {
        usersToast('error', '操作失败: ' + e.message);
    }
}

function closeDeletePasswordModal() {
    const modal = document.getElementById('delete-password-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    pendingDeleteUserId = null;
    pendingBatchDelete = false;
}

async function submitDeletePassword() {
    const username = document.getElementById('delete-admin-select').value;
    const password = document.getElementById('delete-password-input').value;

    if (!username) {
        usersToast('warning', '请选择管理员账号');
        return;
    }
    if (!password) {
        usersToast('warning', '请输入密码');
        return;
    }

    const btn = document.getElementById('delete-password-submit-btn');
    const originalHtml = btn.innerHTML;
    btn.disabled = true;
    btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 验证中...';

    try {
        if (pendingBatchDelete) {
            // 批量删除：直接带账号密码执行
            const res = await fetch('/api/manage/users/batch', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    user_ids: Array.from(selectedUsers),
                    action: 'delete',
                    username: username,
                    password: password
                })
            });

            if (res.status === 402) {
                void 0;
                closeDeletePasswordModal();
                return;
            }

            const json = await res.json();
            if (json.status === 'success') {
                selectedUsers.clear();
                loadUsers();
                closeDeletePasswordModal();
            } else {
                usersToast('error', json.message || '删除失败');
                document.getElementById('delete-password-input').value = '';
            }
        } else {
            // 单个删除：先验证密码
            const verifyRes = await fetch('/api/manage/user/verify_password', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({ username: username, password: password })
            });
            const verifyJson = await verifyRes.json();

            if (verifyJson.status === 'success') {
                // 验证成功，执行删除
                const delRes = await fetch('/api/manage/user/' + pendingDeleteUserId, { method: 'DELETE' });
                const delJson = await delRes.json();

                if (delJson.status === 'success') {
                    selectedUsers.delete(pendingDeleteUserId);
                    loadUsers();
                    closeDeletePasswordModal();
                } else if (delJson.need_password) {
                    // 需要再次验证（可能验证过期）
                    usersToast('warning', '验证已过期，请重新输入密码');
                    document.getElementById('delete-password-input').value = '';
                } else {
                    usersToast('error', delJson.message || '删除失败');
                }
            } else {
                usersToast('error', verifyJson.message || '账号或密码错误');
                document.getElementById('delete-password-input').value = '';
            }
        }
    } catch (e) {
        usersToast('error', '操作失败: ' + e.message);
    } finally {
        btn.disabled = false;
        btn.innerHTML = originalHtml;
    }
}

async function deleteUser(uid) {
    const confirmed = await showConfirmDialog({
        title: '注销用户确认',
        message: '物理删除，该操作不可恢复，确认注销？',
        confirmText: '确认注销',
        type: 'danger'
    });
    if (!confirmed) return;

    // 先打开弹窗（显示检查状态），后台检查验证
    pendingDeleteUserId = uid;
    pendingBatchDelete = false;

    const modal = document.getElementById('delete-password-modal');
    const title = document.getElementById('delete-password-title');
    const desc = document.getElementById('delete-password-desc');
    const hint = document.getElementById('delete-password-hint');
    const adminSelect = document.getElementById('delete-admin-select');
    const passwordInput = document.getElementById('delete-password-input');

    // 显示检查验证状态
    title.textContent = '检查验证状态...';
    desc.textContent = '正在检查是否已验证...';
    adminSelect.parentElement.classList.add('hidden');
    passwordInput.parentElement.classList.add('hidden');
    hint.classList.add('hidden');

    modal.classList.remove('hidden');
    modal.classList.add('flex');

    try {
        const checkRes = await fetch('/api/manage/user/check_delete_verified', { method: 'POST' });
        const checkJson = await checkRes.json();

        if (checkJson.status === 'success' && checkJson.verified) {
            // 已验证，直接删除
            modal.classList.add('hidden');
            modal.classList.remove('flex');

            const res = await fetch("/api/manage/user/" + uid, { method: 'DELETE' });
            const json = await res.json();
            if (json.status === 'success') {
                selectedUsers.delete(uid);
                loadUsers();
            } else if (json.need_password) {
                // 验证过期，需要重新验证
                openDeletePasswordModal(false, uid);
            } else {
                usersToast('error', json.message || '删除失败');
            }
        } else {
            // 未验证，显示密码输入
            title.textContent = '安全验证';
            desc.textContent = '删除用户需要验证管理员账号和密码。';
            hint.textContent = '验证成功后 30 分钟内可免密删除单个用户';
            hint.classList.remove('hidden');
            adminSelect.parentElement.classList.remove('hidden');
            passwordInput.parentElement.classList.remove('hidden');
            passwordInput.value = '';

            // 加载管理员列表
            loadAdminUsersList();
            setTimeout(() => passwordInput.focus(), 100);
        }
    } catch (e) {
        // 检查失败，直接显示密码输入
        title.textContent = '安全验证';
        desc.textContent = '删除用户需要验证管理员账号和密码。';
        hint.textContent = '验证成功后 30 分钟内可免密删除单个用户';
        hint.classList.remove('hidden');
        adminSelect.parentElement.classList.remove('hidden');
        passwordInput.parentElement.classList.remove('hidden');
        passwordInput.value = '';

        loadAdminUsersList();
        setTimeout(() => passwordInput.focus(), 100);
    }
}

async function batchAction(actionName) {
    if (selectedUsers.size === 0) return;

    if (actionName === 'delete') {
        if (!await previewBatchOperation({ user_ids: Array.from(selectedUsers), action: 'delete' })) return;
        // 批量删除需要密码验证
        openDeletePasswordModal(true);
        return;
    }

    try {
        if (!await previewBatchOperation({ user_ids: Array.from(selectedUsers), action: actionName })) return;
        const res = await fetch('/api/manage/users/batch', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({ user_ids: Array.from(selectedUsers), action: actionName })
        });

        // 处理批量操作的 402 响应
        if (res.status === 402) {
            void 0;
            return;
        }

        if ((await res.json()).status === 'success') {
            selectedUsers.clear();
            loadUsers();
        }
    } catch(e) { usersToast('error', '批量操作失败，请稍后重试'); }
}

function openBatchRenewModal() {
    document.getElementById('renew-count-text').innerText = selectedUsers.size;
    const modal = document.getElementById('batch-renew-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

function closeBatchRenewModal() {
    const modal = document.getElementById('batch-renew-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

async function submitBatchRenew(val) {
    if (selectedUsers.size === 0) return;
    let finalValue = val;
    if (val === 'date') {
        finalValue = document.getElementById('batch-date-picker').value;
        if (!finalValue) { usersToast('warning', '请选择日期'); return; }
    }
    try {
        const payload = { user_ids: Array.from(selectedUsers), action: 'renew', value: finalValue };
        if (!await previewBatchOperation(payload)) return;
        const res = await fetch('/api/manage/users/batch', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify(payload)
        });

        // 核心拦截代码
        if (res.status === 402) {
            closeBatchRenewModal();
            void 0;
            return;
        }

        if ((await res.json()).status === 'success') {
            closeBatchRenewModal();
            selectedUsers.clear();
            loadUsers();
        }
    } catch(e) { usersToast('error', '批量续期失败，请稍后重试'); }
}

function submitBatchRenewFromCustom() {
    const days = document.getElementById('batch-custom-days').value;
    if (!days || parseInt(days) <= 0) {
        usersToast('warning', '请输入有效的续期天数');
        return;
    }
    submitBatchRenew('+' + parseInt(days));
}

function populateTemplates(selectId, excludeUserId = null) {
    const isNewUser = selectId === 'new-template';
    const isInvite = selectId === 'invite-template';
    const isEditUser = selectId === 'edit-template-select';
    const isDefaultTemplate = selectId === 'modal-default-template-select';
    const isBatchTemplate = selectId === 'batch-template-select';

    // 检查是否是自定义下拉菜单
    const isCustomSelect = isEditUser || isInvite || isDefaultTemplate || isNewUser || isBatchTemplate;

    if (isCustomSelect) {
        // 自定义下拉菜单
        const menu = document.getElementById(selectId + '-menu');
        const display = document.getElementById(selectId + '-display');
        const input = document.getElementById(selectId);

        if (!menu || !input) return;

        const defaultLabel = isDefaultTemplate ? '不使用默认模板 (全库权限)' : '默认模板 (全库)';
        let selectedValue = '';
        let selectedLabel = defaultLabel;
        const templateUsers = userTemplateOptions.length ? userTemplateOptions : users;
        const selected = templateUsers.find(user => user.Id !== excludeUserId && user.Id === currentDefaultTemplateId);
        if ((isNewUser || isInvite || isDefaultTemplate) && selected) {
            selectedValue = selected.Id;
            selectedLabel = selected.Name;
        }
        menu.innerHTML = '<div class="p-2 sticky top-0 bg-white dark:bg-[#2C2C2E] z-10"><input type="search" aria-label="搜索用户模板" placeholder="搜索用户名或 ID" class="w-full rounded-lg border border-gray-200 dark:border-white/10 bg-gray-50 dark:bg-black/20 px-3 py-2 text-xs"></div><div data-template-options></div>';
        menu._templateDefaultLabel = defaultLabel;
        input.value = selectedValue;
        if (display) display.textContent = selectedLabel;
        const search = menu.querySelector('input');
        search.addEventListener('input', () => renderTemplateOptions(selectId, search.value, excludeUserId));
        renderTemplateOptions(selectId, '', excludeUserId);
    } else {
        // 原生 select
        const sel = document.getElementById(selectId);
        if (!sel) return;
        sel.innerHTML = '<option value="">默认模板 (全库)</option>';
        const templateUsers = userTemplateOptions.length ? userTemplateOptions : users;
        templateUsers.forEach(user => {
            if (excludeUserId && user.Id === excludeUserId) return;
            const option = document.createElement('option');
            option.value = user.Id;
            option.textContent = user.Name;
            if (isNewUser && user.Id === currentDefaultTemplateId) {
                option.selected = true;
            }
            if (isInvite && user.Id === currentDefaultTemplateId) {
                option.selected = true;
            }
            sel.appendChild(option);
        });
    }

    if (selectId === 'new-template') toggleNewTemplateOpts();
}

function renderTemplateOptions(selectId, query = '', excludeUserId = null) {
    const menu = document.getElementById(selectId + '-menu');
    const host = menu?.querySelector('[data-template-options]');
    if (!host) return;
    host.replaceChildren();
    const input = document.getElementById(selectId);
    const addOption = (value, label) => {
        const option = document.createElement('div');
        option.className = 'custom-select-option' + (input.value === value ? ' active' : '');
        option.dataset.value = value;
        option.textContent = label;
        option.addEventListener('click', () => selectCustomOption(selectId, value, label));
        host.appendChild(option);
    };
    addOption('', menu._templateDefaultLabel);
    const search = query.trim().toLocaleLowerCase();
    const candidates = (userTemplateOptions.length ? userTemplateOptions : users).filter(user =>
        user.Id !== excludeUserId && (!search || `${user.Name} ${user.Id}`.toLocaleLowerCase().includes(search)));
    const visible = candidates.slice(0, 100);
    const selected = candidates.find(user => user.Id === input.value);
    if (!search && selected && !visible.includes(selected)) visible.splice(99, 1, selected);
    visible.forEach(user => addOption(user.Id, user.Name));
    if (candidates.length > 100 || !candidates.length) {
        const hint = document.createElement('p');
        hint.className = 'px-3 py-2 text-[11px] text-gray-400';
        hint.textContent = candidates.length ? '仅显示前 100 位，请搜索定位其他用户' : '没有匹配的用户模板';
        host.appendChild(hint);
    }
}

// 加载默认模板并更新按钮角标
async function loadDefaultTemplate() {
    try {
        const resp = await ApiCache.fetch('/api/manage/template/default');
        const json = await resp.json();
        applyDefaultTemplate(json);
    } catch(e) { console.error('加载默认模板失败', e); }
}

function applyDefaultTemplate(json) {
    try {
        if (json && json.status === 'success') {
            const templateId = json.data.template_user_id || '';
            currentDefaultTemplateId = templateId;
            const badge = document.getElementById('default-template-badge');
            if (templateId) {
                const selectedUser = findTemplateUser(templateId);
                if (selectedUser) {
                    badge.textContent = selectedUser.Name;
                    badge.classList.remove('hidden');
                }
            } else {
                badge.classList.add('hidden');
            }
        }
    } catch(e) { console.error('应用默认模板失败', e); }
}

function toggleNewTemplateOpts() {
    const val = document.getElementById('new-template').value;
    const opts = document.getElementById('new-template-opts');
    if (val) opts.classList.remove('hidden');
    else opts.classList.add('hidden');
}

// 新建用户 - 切换线路模式
function toggleNewRouteMode() {
    const isAllowMode = document.getElementById('new-route-mode-allow').checked;
    const desc = document.getElementById('new-route-mode-desc');
    if (isAllowMode) {
        desc.textContent = '专属允许模式：用户只能看到被勾选的线路，可跨越全局屏蔽设置';
    } else {
        desc.textContent = '屏蔽模式：用户看到所有未屏蔽的线路，可额外屏蔽指定线路';
    }
    renderNewRoutesList();
}

// 新建用户 - 切换求片权限次数输入框
function toggleNewReqFreeCount() {
    const box = document.getElementById('new-req-free-count-box');
    const radio = document.querySelector('input[name="new-req-free"][value="1"]');
    if (radio.checked) {
        box.classList.remove('hidden');
    } else {
        box.classList.add('hidden');
    }
}

// 新建用户 - 渲染线路列表
function renderNewRoutesList() {
    const container = document.getElementById('new-routes-list');
    const isAllowMode = document.getElementById('new-route-mode-allow').checked;
    const availableRoutes = allRoutes.filter(r => r.show_to_users !== false);

    if (availableRoutes.length === 0) {
        container.innerHTML = '<span class="text-[10px] text-gray-400">暂无可用线路</span>';
        return;
    }

    container.innerHTML = availableRoutes.map(r => {
        return `
            <label class="flex items-center gap-1.5 p-1.5 rounded border border-gray-100 dark:border-white/5 cursor-pointer hover:bg-gray-50 dark:hover:bg-white/5 text-[11px]">
                <input type="checkbox" value="${r.name}" class="new-route-checkbox w-3 h-3 rounded" onchange="updateNewRoutes()">
                <span class="text-gray-600 dark:text-gray-300">${r.name}</span>
            </label>
        `;
    }).join('');
}

// 新建用户 - 更新线路值
function updateNewRoutes() {
    const isAllowMode = document.getElementById('new-route-mode-allow').checked;
    const checked = document.querySelectorAll('#new-routes-list .new-route-checkbox:checked');
    const routeNames = Array.from(checked).map(cb => cb.value);

    if (isAllowMode) {
        document.getElementById('new-allow-routes').value = routeNames.join(',');
        document.getElementById('new-block-routes').value = '';
    } else {
        document.getElementById('new-allow-routes').value = '';
        document.getElementById('new-block-routes').value = routeNames.join(',');
    }
}

function selectDuration(days) {
    selectedDuration = parseInt(days);
    const buttons = document.querySelectorAll('.dur-btn');
    buttons.forEach(b => b.className = "dur-btn px-2 py-2.5 border border-gray-200 dark:border-white/10 rounded-xl text-xs hover:bg-emerald-50 dark:hover:bg-emerald-500/10 transition-all font-medium");
    const target = Array.from(buttons).find(btn => btn.getAttribute('onclick').includes("(" + days + ")"));
    if (target) target.className = "dur-btn px-2 py-2.5 border border-emerald-500 bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 font-bold rounded-xl text-xs shadow-sm transition-all";
}

function setCustomDuration() {
    const val = document.getElementById('custom-duration').value;
    if (val && parseInt(val) > 0) {
        selectedDuration = parseInt(val);
        document.querySelectorAll('.dur-btn').forEach(b => b.className = "dur-btn px-2 py-2.5 border border-gray-200 dark:border-white/10 rounded-xl text-xs hover:bg-emerald-50 dark:hover:bg-emerald-500/10 transition-all font-medium");
    } else {
        selectDuration(30);
    }
}

let selectedCodeType = 'register';
let generatedCodes = [];  // 保存生成的码列表
function selectCodeType(type) {
    selectedCodeType = type;
    document.querySelectorAll('.code-type-btn').forEach(b => {
        b.className = 'code-type-btn px-3 py-2.5 border border-gray-200 dark:border-white/10 rounded-xl text-xs hover:bg-gray-50 dark:hover:bg-white/5 transition-all font-medium';
    });
    const btn = document.getElementById('code-type-' + type);
    if (type === 'register') {
        btn.className = 'code-type-btn px-3 py-2.5 border border-emerald-500 bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-400 font-bold rounded-xl text-xs shadow-sm transition-all';
        document.getElementById('duration-label').textContent = '账号有效期';
        // 注册码显示所有选项
        document.getElementById('invite-template-section').style.display = '';
        document.getElementById('invite-routes-section').style.display = '';
        document.getElementById('invite-req-free-section').style.display = '';
    } else {
        btn.className = 'code-type-btn px-3 py-2.5 border border-amber-500 bg-amber-50 dark:bg-amber-500/10 text-amber-600 dark:text-amber-400 font-bold rounded-xl text-xs shadow-sm transition-all';
        document.getElementById('duration-label').textContent = '续费天数';
        // 续费码隐藏权限继承源、线路权限、求片权限
        document.getElementById('invite-template-section').style.display = 'none';
        document.getElementById('invite-routes-section').style.display = 'none';
        document.getElementById('invite-req-free-section').style.display = 'none';
    }
}

let currentDefaultTemplateId = '';  // 全局存储默认模板ID
let generatedInviteLinks = [];  // 邀请链接列表
let generatedPortalUrl = '';  // 用户社区URL

async function generateInvite(e) {
    const count = parseInt(document.getElementById('invite-count').value) || 1;
    const selectedTemplateId = document.getElementById('invite-template').value;
    // 如果没选模板，使用默认模板ID
    const templateId = selectedTemplateId || currentDefaultTemplateId || null;
    const selectedRoutes = document.getElementById('invite-routes').value; // 选中的线路
    const routeMode = document.getElementById('invite-route-mode').value; // 允许或屏蔽模式
    const reqFree = parseInt(document.querySelector('input[name="invite-req-free"]:checked').value) || 0;
    const reqFreeCount = parseInt(document.getElementById('invite-req-free-count').value) || -1;
    const submitBtn = e.target;
    submitBtn.disabled = true;
    submitBtn.innerHTML = '生成中...';
    try {
        const response = await fetch('/api/manage/invite/gen', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({ days: selectedDuration, count: count, template_user_id: templateId, type: selectedCodeType, routes: selectedRoutes, route_mode: routeMode, req_free: reqFree, req_free_count: reqFreeCount })
        });
        const json = await response.json();
        if (json.status === 'success') {
            generatedCodes = json.codes;  // 保存生成的码
            const container = document.getElementById('invite-links-container');
            container.innerHTML = "";
            const isRenew = selectedCodeType === 'renew';
            // 续费码隐藏"复制全部链接"按钮
            document.getElementById('btn-copy-all-links').style.display = isRenew ? 'none' : 'block';
            // 保存链接供批量复制使用
            generatedInviteLinks = json.links || [];
            generatedPortalUrl = json.portal_url || '';
            json.codes.forEach((c, idx) => {
                if (isRenew) {
                    container.innerHTML += `
                    <div class="flex items-center gap-2 bg-white dark:bg-[#2C2C2E] p-2.5 rounded-xl border border-gray-100 dark:border-white/5 shadow-sm">
                        <span class="text-[10px] font-bold text-amber-500 bg-amber-50 dark:bg-amber-500/10 px-1.5 py-0.5 rounded shrink-0">续费码</span>
                        <span class="flex-1 truncate font-mono text-[12px] font-bold select-all">${c}</span>
                        <button onclick="copyToClipboard('${c}')" class="text-emerald-500 font-bold px-2 py-1 text-[10px] border-l border-gray-100 dark:border-white/10 hover:text-emerald-600"><i class="fa-regular fa-copy mr-0.5"></i>复制码</button>
                    </div>`;
                } else {
                    // 优先使用后端返回的链接（配置了公网入口URL时），否则使用当前域名
                    const link = (json.links && json.links[idx]) || (json.portal_url ? json.portal_url.replace(/\/+$/, '') + '/invite/' + encodeURIComponent(c) : window.location.origin + '/invite/' + c);
                    container.innerHTML += `
                    <div class="bg-white dark:bg-[#2C2C2E] p-2.5 rounded-xl border border-gray-100 dark:border-white/5 shadow-sm">
                        <div class="flex items-center gap-2 mb-1.5">
                            <span class="text-[10px] font-bold text-emerald-500 bg-emerald-50 dark:bg-emerald-500/10 px-1.5 py-0.5 rounded shrink-0">注册码</span>
                            <span class="font-mono text-[13px] font-bold select-all text-gray-900 dark:text-white">${c}</span>
                            <button onclick="copyToClipboard('${c}')" class="text-brand-500 font-bold px-2 py-0.5 text-[10px] rounded bg-brand-50 dark:bg-brand-500/10 hover:bg-brand-100 dark:hover:bg-brand-500/20 ml-auto"><i class="fa-regular fa-copy mr-0.5"></i>复制码</button>
                        </div>
                        <div class="flex items-center gap-2 text-[11px] text-gray-500 dark:text-gray-400">
                            <span class="shrink-0"><i class="fa-solid fa-link text-[9px]"></i></span>
                            <span class="truncate select-all">${link}</span>
                            <button onclick="copyToClipboard('${link}')" class="text-gray-400 font-bold px-2 py-0.5 text-[10px] rounded bg-gray-100 dark:bg-gray-700 hover:bg-gray-200 dark:hover:bg-gray-600 shrink-0"><i class="fa-regular fa-copy mr-0.5"></i>复制链接</button>
                        </div>
                    </div>`;
                }
            });
            document.getElementById('invite-form-step').classList.add('hidden');
            document.getElementById('invite-result-step').classList.remove('hidden');
        }
    } catch (e) {
        usersToast('error', e.message || '生成注册链接失败，请稍后重试');
    } finally {
        submitBtn.disabled = false;
        submitBtn.textContent = "生成链接";
    }
}

function copyAllInvites(type) {
    // type: 'code' 或 'link'
    if (generatedCodes.length === 0) return;
    let allContent = "";
    generatedCodes.forEach((c, idx) => {
        if (type === 'code') {
            allContent += c + "\n";
        } else {
            // 复制链接（仅注册码有链接）
            if (selectedCodeType === 'register') {
                // 优先使用后端返回的链接
                const link = (generatedInviteLinks && generatedInviteLinks[idx]) || (generatedPortalUrl ? generatedPortalUrl.replace(/\/+$/, '') + '/invite/' + encodeURIComponent(c) : window.location.origin + '/invite/' + c);
                allContent += link + "\n";
            } else {
                // 续费码没有链接，复制码
                allContent += c + "\n";
            }
        }
    });
    copyToClipboard(allContent.trim());
}

function copyToClipboard(text) {
    // 兼容处理：http 链接在某些浏览器下需要使用备用方案
    if (navigator.clipboard && window.isSecureContext) {
        navigator.clipboard.writeText(text).then(() => usersToast('success', '已复制')).catch(() => {
            fallbackCopy(text);
        });
    } else {
        fallbackCopy(text);
    }
}

function fallbackCopy(text) {
    // 备用复制方案
    const textarea = document.createElement('textarea');
    textarea.value = text;
    textarea.style.position = 'fixed';
    textarea.style.left = '-9999px';
    document.body.appendChild(textarea);
    textarea.select();
    try {
        document.execCommand('copy');
        usersToast('success', '已复制');
    } catch (e) {
        usersToast('error', '复制失败，请手动复制');
    }
    document.body.removeChild(textarea);
}

async function previewBatchOperation(payload) {
    const response = await fetch('/api/manage/users/batch/preview', {method:'POST', headers:{'Content-Type':'application/json'}, body:JSON.stringify(payload)});
    if (response.status === 402) { void 0; return false; }
    const json = await response.json();
    if (json.status !== 'success') { usersToast('error', json.message || '批量预览失败'); return false; }
    const d = json.data;
    return showConfirmDialog({
        title: `${d.action}预览`,
        message: `将影响 ${d.count} 个账号：${d.names.join('、') || '无可操作账号'}${d.warnings.length ? `\n\n注意：${d.warnings.join('；')}` : ''}`,
        confirmText: '确认执行', type: d.warnings.length ? 'danger' : 'info'
    });
}

function switchEditTab(tabName) {
    ['basic', 'library', 'policy', 'routes', 'tags', 'lifecycle'].forEach(t => {
        const tabEl = document.getElementById(`edit-tab-${t}`);
        const btnEl = document.getElementById(`tab-btn-${t}`);
        if (tabEl && btnEl) {
            tabEl.style.display = (t === tabName) ? 'block' : 'none';
            btnEl.className = (t === tabName)
                ? "pb-3 text-[13px] font-bold text-brand-500 border-b-2 border-brand-500 transition-all"
                : "pb-3 text-[13px] font-medium text-gray-500 border-b-2 border-transparent hover:text-gray-700 dark:text-gray-300 transition-all";
        }
    });
    if (tabName === 'lifecycle') loadUserLifecycle();
}

async function loadUserLifecycle() {
    const uid = document.getElementById('edit-userid').value;
    const container = document.getElementById('user-lifecycle-list');
    if (!uid || !container) return;
    container.innerHTML = '<div class="py-10 text-center text-xs text-gray-400"><i class="fa-solid fa-spinner fa-spin mr-1"></i>加载时间线…</div>';
    try {
        const json = await (await fetch(`/api/manage/user/${encodeURIComponent(uid)}/lifecycle`)).json();
        if (json.status !== 'success') throw new Error(json.message || '加载失败');
        const icons = {created:'fa-user-plus', active:'fa-bolt', expiry:'fa-calendar-day', request:'fa-clapperboard', points:'fa-coins', audit:'fa-user-shield'};
        container.innerHTML = json.data.events.map(item => `<div class="flex gap-3 rounded-xl bg-white dark:bg-[#2C2C2E] border border-gray-100 dark:border-white/5 p-3"><div class="w-9 h-9 rounded-xl bg-indigo-50 dark:bg-indigo-500/10 text-indigo-500 flex items-center justify-center shrink-0"><i class="fa-solid ${icons[item.type] || 'fa-circle'}"></i></div><div class="min-w-0"><div class="font-bold text-[13px] text-gray-800 dark:text-gray-100">${escapeHtml(item.title)}</div><div class="text-[11px] text-gray-500 mt-0.5">${escapeHtml(item.detail)}</div><div class="text-[10px] text-gray-400 font-mono mt-1">${escapeHtml(item.time)}</div></div></div>`).join('') || '<div class="py-10 text-center text-xs text-gray-400">暂无生命周期记录</div>';
    } catch (e) { container.innerHTML = `<div class="py-10 text-center text-xs text-rose-500">${escapeHtml(e.message)}</div>`; }
}

// 切换永久有效状态（编辑用户）
function toggleEditPermanent() {
    const isPermanent = document.getElementById('edit-is-permanent').checked;
    const expireInput = document.getElementById('edit-expire');
    const permanentDiv = document.getElementById('edit-expire-permanent');

    if (isPermanent) {
        // 设为永久有效
        expireInput.classList.add('hidden');
        permanentDiv.classList.remove('hidden');
        expireInput.value = '';
    } else {
        // 恢复日期选择
        expireInput.classList.remove('hidden');
        permanentDiv.classList.add('hidden');
    }
}

// 切换永久有效状态（新建用户）
function toggleNewPermanent() {
    const isPermanent = document.getElementById('new-is-permanent').checked;
    const expireInput = document.getElementById('new-expire');
    const permanentDiv = document.getElementById('new-expire-permanent');

    if (isPermanent) {
        // 设为永久有效
        expireInput.classList.add('hidden');
        permanentDiv.classList.remove('hidden');
        expireInput.value = '';
    } else {
        // 恢复日期选择
        expireInput.classList.remove('hidden');
        permanentDiv.classList.add('hidden');
    }
}

// 检查并更新永久有效开关状态（编辑用户）
function updatePermanentExpireButton() {
    const expireInput = document.getElementById('edit-expire');
    const permanentDiv = document.getElementById('edit-expire-permanent');
    const checkbox = document.getElementById('edit-is-permanent');

    if (!expireInput || !checkbox) return;

    // 如果没有到期日期，显示为永久有效
    if (expireInput.value === '' && !expireInput.dataset.hasDate) {
        checkbox.checked = true;
        expireInput.classList.add('hidden');
        permanentDiv.classList.remove('hidden');
    } else {
        checkbox.checked = false;
        expireInput.classList.remove('hidden');
        permanentDiv.classList.add('hidden');
    }
}

// 切换线路模式（允许/屏蔽）
function toggleRouteModeEdit() {
    const isAllowMode = document.getElementById('edit-route-mode-allow').checked;
    const desc = document.getElementById('edit-route-mode-desc');
    if (isAllowMode) {
        desc.textContent = '专属允许模式：用户只能看到被勾选的线路，可跨越全局屏蔽设置';
    } else {
        desc.textContent = '屏蔽模式：用户看到所有未屏蔽的线路，可额外屏蔽指定线路';
    }
    // 切换模式时不清空值，由 renderEditRoutesList 根据当前值重新渲染
    const currentAllow = document.getElementById('edit-allow-routes').value;
    const currentBlock = document.getElementById('edit-block-routes').value;
    renderEditRoutesList(currentAllow, currentBlock);
}

// 自定义下拉菜单
function toggleCustomSelect(id) {
    // 尝试多种容器 ID 格式
    let select = document.getElementById(id + '-select');
    if (!select) select = document.getElementById(id + '-dropdown');
    const menu = document.getElementById(id + '-menu');
    if (!select || !menu) return;

    // 关闭其他下拉菜单
    document.querySelectorAll('.custom-select.open').forEach(s => {
        if (s !== select) {
            s.classList.remove('open');
            const m = s.querySelector('.custom-select-menu');
            if (m) m.style.display = 'none';
            // 恢复父卡片的 z-index
            const parentCard = s.closest('.apple-card');
            if (parentCard) parentCard.style.zIndex = '';
        }
    });

    const isOpen = select.classList.toggle('open');
    menu.style.display = isOpen ? 'block' : 'none';

    // 设置父卡片的 z-index（排除列表主容器 .users-table-card，避免提升后覆盖吸顶工具栏/顶栏/批量操作栏）
    const parentCard = select.closest('.apple-card:not(.users-table-card)');
    if (parentCard) {
        parentCard.style.zIndex = isOpen ? '100' : '';
    }
}

function selectCustomOption(id, value, label) {
    const input = document.getElementById(id);
    const display = document.getElementById(id + '-display');
    const menu = document.getElementById(id + '-menu');
    const dropdown = document.getElementById(id + '-dropdown') || document.getElementById(id + '-select');

    if (input) input.value = value;
    // 修复：颜色选择使用 innerHTML，其他使用 textContent
    if (display) {
        if (label && label.includes('<')) {
            display.innerHTML = label;
        } else {
            display.textContent = label;
        }
    }

    // 更新选中状态
    if (menu) {
        menu.querySelectorAll('.custom-select-option').forEach(opt => {
            opt.classList.toggle('active', opt.dataset.value === value);
        });
    }

    // 关闭下拉框并清理父卡片 z-index
    if (dropdown) dropdown.classList.remove('open');
    const parentCard = dropdown ? dropdown.closest('.apple-card') : null;
    if (parentCard) parentCard.style.zIndex = '';
    if (menu) menu.style.display = 'none';
}

// 点击统计卡片筛选
function clickInviteStatFilter(status) {
    const currentStatus = document.getElementById('invite-status-filter')?.value;
    // 如果已选中该状态，则切换为全部
    const newStatus = currentStatus === status ? 'all' : status;

    // 更新下拉框显示
    const labels = {all: '状态', used: '已使用', unused: '未使用'};
    selectCustomOption('invite-status-filter', newStatus, labels[newStatus]);

    // 刷新列表
    renderInvites();
}

// 点击外部关闭下拉菜单
document.addEventListener('click', (e) => {
    const targetSelect = e.target && typeof e.target.closest === 'function'
        ? e.target.closest('.custom-select')
        : null;
    if (!targetSelect) {
        document.querySelectorAll('.custom-select.open').forEach(s => {
            s.classList.remove('open');
            const m = s.querySelector('.custom-select-menu');
            if (m) m.style.display = 'none';
            // 恢复父卡片的 z-index
            const parentCard = s.closest('.apple-card');
            if (parentCard) parentCard.style.zIndex = '';
        });
    }
});

// 切换求片免费次数输入框显示
function toggleReqFreeCountWrapper() {
    const wrapper = document.getElementById('edit-req-count-wrapper');
    const selectedValue = document.querySelector('input[name="edit-req-free"]:checked')?.value;
    wrapper.classList.toggle('hidden', selectedValue !== '1');
}

// 渲染编辑用户的线路选择列表
function renderEditRoutesList(userAllowRoutes, userBlockRoutes) {
    const container = document.getElementById('edit-routes-list');
    const allowRoutes = userAllowRoutes ? userAllowRoutes.split(',').filter(r => r.trim()) : [];
    const blockRoutes = userBlockRoutes ? userBlockRoutes.split(',').filter(r => r.trim()) : [];
    const isAllowMode = document.getElementById('edit-route-mode-allow').checked;

    // 加载系统线路
    const availableRoutes = allRoutes.filter(r => r.show_to_users !== false);

    if (availableRoutes.length === 0) {
        container.innerHTML = '<span class="text-[11px] text-gray-400">暂无可用线路，请在设置中添加</span>';
        return;
    }

    container.innerHTML = availableRoutes.map(r => {
        const isChecked = isAllowMode
            ? allowRoutes.includes(r.name)
            : blockRoutes.includes(r.name);
        return `
            <label class="flex items-center gap-2 p-2 rounded-lg border cursor-pointer transition-all ${isChecked ? 'bg-brand-50 dark:bg-brand-500/10 border-brand-300 dark:border-brand-500/30' : 'bg-white dark:bg-[#2C2C2E] border-gray-100 dark:border-white/5 hover:bg-gray-50 dark:hover:bg-white/5'}">
                <input type="checkbox" value="${r.name}" class="route-checkbox w-4 h-4 rounded text-brand-500" ${isChecked ? 'checked' : ''} onchange="updateEditRoutes()">
                <span class="text-[12px] font-medium text-gray-700 dark:text-gray-300">${r.name}</span>
            </label>
        `;
    }).join('');
}

// 更新编辑表单中的线路值
function updateEditRoutes() {
    const isAllowMode = document.getElementById('edit-route-mode-allow').checked;
    const checked = document.querySelectorAll('#edit-routes-list .route-checkbox:checked');
    const routeNames = Array.from(checked).map(cb => cb.value);

    if (isAllowMode) {
        document.getElementById('edit-allow-routes').value = routeNames.join(',');
        document.getElementById('edit-block-routes').value = '';
    } else {
        document.getElementById('edit-allow-routes').value = '';
        document.getElementById('edit-block-routes').value = routeNames.join(',');
    }
}

async function openEditUserModal(uid) {
    const user = users.find(u => u.Id === uid);
    if (!user) return;
    switchEditTab('basic');

    currentApplyTemplate = null;

    document.getElementById('edit-userid').value = uid;
    document.getElementById('edit-username').value = user.Name;
    document.getElementById('edit-disabled').value = String(user.IsDisabled);
    // 更新自定义下拉菜单显示
    selectCustomOption('edit-disabled', String(user.IsDisabled), user.IsDisabled ? '禁止访问' : '活跃正常');
    // 设置到期日期，并标记是否有日期（用于判断永久有效）
    const expireDate = normalizeUserDateOnly(user.ExpireDate);
    document.getElementById('edit-expire').value = expireDate;
    document.getElementById('edit-expire').dataset.hasDate = expireDate ? 'true' : '';
    document.getElementById('edit-password').value = '';

    const preview = document.getElementById('edit-avatar-preview');
    if (user.PrimaryImageTag) {
        preview.src = "/api/user/image/" + uid + "?t=" + Date.now();
    } else {
        preview.src = "https://api.dicebear.com/9.x/notionists/png?seed=" + user.Name;
    }

    const modal = document.getElementById('edit-user-modal');
    modal.classList.remove('hidden');
    setTimeout(() => { modal.classList.add('flex'); }, 10);

    try {
        const res = await fetch("/api/manage/user/" + uid);
        const json = await res.json();
        if (json.status === 'success') {
            user.EnableAllFolders = json.data.EnableAllFolders;
            user.EnabledFolders = json.data.EnabledFolders;
            currentExcludedSubFolders = json.data.ExcludedSubFolders || [];
            document.getElementById('edit-enable-downloading').checked = json.data.EnableDownloading !== false;
            document.getElementById('edit-enable-video-transcode').checked = json.data.EnableVideoTranscoding !== false;
            document.getElementById('edit-enable-audio-transcode').checked = json.data.EnableAudioTranscoding !== false;
            const ratingValue = json.data.MaxParentalRating !== null && json.data.MaxParentalRating !== undefined ? json.data.MaxParentalRating : 0;
            document.getElementById('edit-max-parental-rating').value = ratingValue;
            // 更新分级控制下拉菜单显示
            const ratingLabels = {
                '0': '不限制 (允许观看所有)',
                '1': 'TV-Y/APPROVED/G/E/EC/TV-G',
                '3': 'TV-Y7',
                '4': 'TV-Y7-FV',
                '5': 'PG/TV-PG',
                '7': 'PG-13/T',
                '8': 'TV-14',
                '9': 'R/M/TV-MA',
                '10': 'NC-17',
                '15': 'AO/RP/UR/X/XXX'
            };
            selectCustomOption('edit-max-parental-rating', String(ratingValue), ratingLabels[String(ratingValue)] || '不限制');
            document.getElementById('edit-block-unrated').checked = Array.isArray(json.data.BlockUnratedItems)
                ? json.data.BlockUnratedItems.length > 0
                : json.data.BlockUnratedItems === true;
            document.getElementById('edit-blocked-tags').value = json.data.BlockedTags || "";
            document.getElementById('edit-max-concurrent').value = (json.data.MaxConcurrent !== null && json.data.MaxConcurrent !== undefined) ? json.data.MaxConcurrent : "";
            document.getElementById('edit-is-vip').checked = json.data.IsVIP === true;
            document.getElementById('edit-remark').value = json.data.Remark || json.data.remark || "";
        }
    } catch(err) { usersToast('error', '用户详情加载失败，部分配置可能未显示'); }
    renderLibraryCheckboxes(user);
    populateTemplates('edit-template-select', uid);

    // 更新永久有效按钮状态
    updatePermanentExpireButton();

    // 加载用户求片权限
    const reqFree = user.req_free || 0;
    const reqFreeCount = user.req_free_count !== undefined ? user.req_free_count : -1;
    document.querySelectorAll('input[name="edit-req-free"]').forEach(radio => {
        radio.checked = parseInt(radio.value) === reqFree;
    });
    document.getElementById('edit-req-free-count').value = reqFreeCount;
    toggleReqFreeCountWrapper();

    // 加载用户的线路设置
    const userAllowRoutes = user.AllowRoutes || '';
    const userBlockRoutes = user.BlockRoutes || '';
    // 判断模式：如果有 allow_routes 且没有 block_routes，则为专属允许模式
    const isAllowMode = userAllowRoutes && !userBlockRoutes;
    document.getElementById('edit-route-mode-allow').checked = isAllowMode;
    document.getElementById('edit-allow-routes').value = userAllowRoutes;
    document.getElementById('edit-block-routes').value = userBlockRoutes;
    toggleRouteModeEdit();
    renderEditRoutesList(userAllowRoutes, userBlockRoutes);

    // 加载用户标签
    currentUserTags = (user.tags || '').split(',').filter(t => t.trim());
    renderEditUserTags();
}

function renderLibraryCheckboxes(user) {
    const container = document.getElementById('edit-library-list');
    container.innerHTML = "";
    if (allLibraries.length === 0) {
        container.innerHTML = '<div class="p-4 text-center text-gray-400 text-xs italic col-span-2">未获取到数据</div>';
    } else {
        allLibraries.forEach(lib => {
            const isChecked = user.EnabledFolders.includes(lib.Id) ? 'checked' : '';
            container.innerHTML += `
                <label class="flex items-center gap-3 p-2.5 bg-gray-50 dark:bg-[#2C2C2E] border border-gray-100 dark:border-white/5 rounded-xl cursor-pointer hover:shadow-sm transition-all">
                    <input type="checkbox" value="${lib.Id}" class="lib-checkbox w-4 h-4 text-brand-500 rounded cursor-pointer" ${isChecked}>
                    <span class="text-[12px] font-bold text-gray-700 dark:text-gray-300 truncate">${lib.Name}</span>
                </label>`;
        });
    }
    document.getElementById('edit-enable-all').checked = user.EnableAllFolders;
    toggleLibraryCheckboxes();
}

function toggleLibraryCheckboxes() {
    const isAll = document.getElementById('edit-enable-all').checked;
    const list = document.getElementById('edit-library-list');
    document.querySelectorAll('.lib-checkbox').forEach(b => b.disabled = isAll);
    list.style.opacity = isAll ? '0.3' : '1';
    list.style.pointerEvents = isAll ? 'none' : 'auto';
}

async function clearSubFolders() {
    const confirmed = await usersConfirm({type: 'warning', title: '重置限制', message: '确认重置限制吗？', confirmText: '确定'});
    if (confirmed) {
        currentExcludedSubFolders = [];
        usersToast('success', '已重置');
    }
}

async function applyEditTemplate() {
    const tid = document.getElementById('edit-template-select').value;
    if (!tid) return;
    try {
        const res = await fetch("/api/manage/user/" + tid);
        const json = await res.json();
        if (json.status === 'success') {
            const tData = json.data;
            if (document.getElementById('apply-opt-lib').checked) {
                document.getElementById('edit-enable-all').checked = tData.EnableAllFolders;
                document.querySelectorAll('.lib-checkbox').forEach(b => b.checked = tData.EnabledFolders.includes(b.value));
                currentExcludedSubFolders = tData.ExcludedSubFolders || [];
                toggleLibraryCheckboxes();
            }
            if (document.getElementById('apply-opt-pol').checked) {
                document.getElementById('edit-enable-downloading').checked = tData.EnableDownloading !== false;
                document.getElementById('edit-enable-video-transcode').checked = tData.EnableVideoTranscoding !== false;
                document.getElementById('edit-enable-audio-transcode').checked = tData.EnableAudioTranscoding !== false;
                document.getElementById('edit-max-concurrent').value = (tData.MaxConcurrent !== null && tData.MaxConcurrent !== undefined) ? tData.MaxConcurrent : "";
            }
            if (document.getElementById('apply-opt-par').checked) {
                const tRatingValue = tData.MaxParentalRating !== null && tData.MaxParentalRating !== undefined ? tData.MaxParentalRating : 0;
                document.getElementById('edit-max-parental-rating').value = tRatingValue;
                const ratingLabels = {
                    '0': '不限制 (允许观看所有)',
                    '1': 'TV-Y/APPROVED/G/E/EC/TV-G',
                    '3': 'TV-Y7',
                    '4': 'TV-Y7-FV',
                    '5': 'PG/TV-PG',
                    '7': 'PG-13/T',
                    '8': 'TV-14',
                    '9': 'R/M/TV-MA',
                    '10': 'NC-17',
                    '15': 'AO/RP/UR/X/XXX'
                };
                selectCustomOption('edit-max-parental-rating', String(tRatingValue), ratingLabels[String(tRatingValue)] || '不限制');
                document.getElementById('edit-block-unrated').checked = Array.isArray(tData.BlockUnratedItems)
                    ? tData.BlockUnratedItems.length > 0
                    : tData.BlockUnratedItems === true;
                document.getElementById('edit-blocked-tags').value = tData.BlockedTags || "";
            }

            currentApplyTemplate = {
                id: tid,
                lib: document.getElementById('apply-opt-lib').checked,
                pol: document.getElementById('apply-opt-pol').checked,
                par: document.getElementById('apply-opt-par').checked
            };

            usersToast('success', '已获得模板参数！请点击底部保存生效');
        }
    } catch(err) { usersToast('error', '模板参数读取失败，请重试'); }
}

function parseEditInteger(value, fallback = null) {
    const parsed = Number.parseInt(value, 10);
    return Number.isNaN(parsed) ? fallback : parsed;
}

function getEditLibraryPayload() {
    const enableAllFolders = document.getElementById('edit-enable-all').checked;
    const enabledFolders = enableAllFolders
        ? []
        : Array.from(document.querySelectorAll('.lib-checkbox:checked'), checkbox => checkbox.value);
    return {
        user_id: document.getElementById('edit-userid').value,
        enable_all_folders: enableAllFolders,
        enabled_folders: enabledFolders,
        excluded_sub_folders: currentExcludedSubFolders
    };
}

async function parseConfigResponse(response, fallbackMessage) {
    let json;
    try {
        json = await response.json();
    } catch (err) {
        throw new Error(fallbackMessage);
    }
    if (!response.ok || json.status !== 'success') {
        throw new Error(json.message || fallbackMessage);
    }
    return json;
}

async function persistEditLibraryPermission(showFeedback = true) {
    const response = await fetch('/api/manage/user/library', {
        method: 'POST',
        headers: {'Content-Type': 'application/json'},
        body: JSON.stringify(getEditLibraryPayload())
    });
    const json = await parseConfigResponse(response, '媒体库权限保存失败');
    if (showFeedback) {
        ApiCache.invalidate('/api/manage/users');
        usersToast('success', json.message || '媒体库权限已保存');
    }
    return json;
}

async function submitEditUser() {
    const saveBtn = document.getElementById('save-user-btn');
    const labelSpan = document.getElementById('save-user-text');
    const uid = document.getElementById('edit-userid').value;

    saveBtn.disabled = true;
    labelSpan.textContent = "保存中...";

    if (currentAvatarUrl || currentAvatarFile) {
        const formData = new FormData();
        formData.append('user_id', uid);
        if (currentAvatarFile) formData.append('file', currentAvatarFile);
        else formData.append('url', currentAvatarUrl);
        try {
            const avatarResponse = await fetch('/api/manage/user/image', { method: 'POST', body: formData });
            await parseConfigResponse(avatarResponse, '头像保存失败');
        } catch (err) {
            usersToast('error', err.message || '头像保存失败');
            saveBtn.disabled = false;
            labelSpan.textContent = "保存配置";
            return;
        }
    }

    try {
        const isPermanent = document.getElementById('edit-is-permanent').checked;
        let expireDate = document.getElementById('edit-expire').value;
        if (isPermanent) {
            expireDate = '';
        }

        const payload = {
            user_id: uid,
            is_disabled: (document.getElementById('edit-disabled').value === "true"),
            expire_date: expireDate,
            password: document.getElementById('edit-password').value || null,
            // Media libraries are persisted through their dedicated endpoint.
            enable_all_folders: null,
            enabled_folders: null,
            excluded_sub_folders: null,
            enable_downloading: document.getElementById('edit-enable-downloading').checked,
            enable_video_transcoding: document.getElementById('edit-enable-video-transcode').checked,
            enable_audio_transcoding: document.getElementById('edit-enable-audio-transcode').checked,
            max_parental_rating: parseEditInteger(document.getElementById('edit-max-parental-rating').value, 0),
            block_unrated_items: parseEditInteger(document.getElementById('edit-max-parental-rating').value, 0) === 0 ? false : document.getElementById('edit-block-unrated').checked,
            blocked_tags: document.getElementById('edit-blocked-tags').value.trim(),
            max_concurrent: parseEditInteger(document.getElementById('edit-max-concurrent').value),
            is_vip: document.getElementById('edit-is-vip').checked,
            remark: document.getElementById('edit-remark').value.trim(),
            allow_routes: document.getElementById('edit-allow-routes').value,
            block_routes: document.getElementById('edit-block-routes').value,
            req_free: parseEditInteger(document.querySelector('input[name="edit-req-free"]:checked')?.value, 0),
            req_free_count: parseEditInteger(document.getElementById('edit-req-free-count').value, -1),
            apply_template_id: currentApplyTemplate ? currentApplyTemplate.id : null,
            copy_library: currentApplyTemplate ? currentApplyTemplate.lib : false,
            copy_policy: currentApplyTemplate ? currentApplyTemplate.pol : true,
            copy_parental: currentApplyTemplate ? currentApplyTemplate.par : true,
            tags: currentUserTags.join(',')
        };

        const response = await fetch('/api/manage/user/update', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify(payload)
        });
        const json = await parseConfigResponse(response, '用户配置保存失败');
        await persistEditLibraryPermission(false);
        ApiCache.invalidate('/api/manage/users');
        await loadUsers(true);
        usersToast('success', json.message || '配置已保存');
        closeEditUserModal();
    } catch (err) {
        usersToast('error', '保存失败: ' + (err.message || '网络异常'));
    } finally {
        saveBtn.disabled = false;
        labelSpan.textContent = "保存配置";
    }
}

// 单独保存媒体库权限
async function saveLibraryPermission() {
    const saveBtn = document.getElementById('save-library-btn');
    saveBtn.disabled = true;
    saveBtn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i>保存中...';

    try {
        await persistEditLibraryPermission(true);
    } catch (err) {
        usersToast('error', '保存失败: ' + (err.message || '网络异常'));
    } finally {
        saveBtn.disabled = false;
        saveBtn.innerHTML = '<i class="fa-solid fa-save mr-1"></i>保存媒体库权限';
    }
}

function openNewUserModal() {
    const modal = document.getElementById('new-user-modal');
    modal.classList.remove('hidden');
    document.getElementById('new-username').value = "";
    document.getElementById('new-password').value = "";
    document.getElementById('new-expire').value = "";
    document.getElementById('new-expire').classList.remove('hidden');
    document.getElementById('new-expire-permanent').classList.add('hidden');
    document.getElementById('new-is-permanent').checked = false;
    document.getElementById('new-max-concurrent').value = "";
    document.getElementById('new-is-vip').checked = false;
    document.getElementById('new-remark').value = "";
    // 初始化线路设置
    document.getElementById('new-route-mode-allow').checked = false;
    document.getElementById('new-allow-routes').value = '';
    document.getElementById('new-block-routes').value = '';
    toggleNewRouteMode();
    renderNewRoutesList();
    populateTemplates('new-template');
    setTimeout(() => { modal.classList.add('flex'); }, 10);
}

function closeEditUserModal() {
    document.getElementById('edit-user-modal').classList.remove('flex');
    document.getElementById('edit-user-modal').classList.add('hidden');
}

function closeNewUserModal() {
    document.getElementById('new-user-modal').classList.remove('flex');
    document.getElementById('new-user-modal').classList.add('hidden');
}

async function submitNewUser() {
    const btn = document.getElementById('new-user-btn');
    const name = document.getElementById('new-username').value;
    if (!name) { usersToast('warning', '请填写用户名'); return; }
    btn.disabled = true;
    btn.textContent = "处理中...";

    // 判断是否永久有效
    const isPermanent = document.getElementById('new-is-permanent').checked;
    let expireDate = document.getElementById('new-expire').value || null;
    if (isPermanent) {
        expireDate = null;  // 永久有效
    }

    try {
        const res = await fetch('/api/manage/user/new', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({
                name: name,
                password: document.getElementById('new-password').value,
                expire_date: expireDate,
                template_user_id: document.getElementById('new-template').value || null,
                copy_library: document.getElementById('new-opt-lib').checked,
                copy_policy: document.getElementById('new-opt-pol').checked,
                copy_parental: document.getElementById('new-opt-par').checked,
                max_concurrent: document.getElementById('new-max-concurrent').value ? parseInt(document.getElementById('new-max-concurrent').value) : null,
                is_vip: document.getElementById('new-is-vip').checked,
                remark: document.getElementById('new-remark').value.trim(),
                allow_routes: document.getElementById('new-allow-routes').value,
                block_routes: document.getElementById('new-block-routes').value,
                req_free: parseInt(document.querySelector('input[name="new-req-free"]:checked').value) || 0,
                req_free_count: parseInt(document.getElementById('new-req-free-count').value) || -1
            })
        });

        if ((await res.json()).status === 'success') {
            closeNewUserModal();
            loadUsers();
        }
    } catch(e) { usersToast('error', '创建用户失败，请检查网络后重试'); }
    btn.disabled = false;
    btn.textContent = "立即创建";
}

function openBatchTemplateModal() {
    document.getElementById('batch-template-count').innerText = selectedUsers.size;
    populateTemplates('batch-template-select');
    const modal = document.getElementById('batch-template-modal');
    modal.classList.remove('hidden');
    setTimeout(() => modal.classList.add('flex'), 10);
}

function closeBatchTemplateModal() {
    document.getElementById('batch-template-modal').classList.remove('flex');
    document.getElementById('batch-template-modal').classList.add('hidden');
}

async function submitBatchTemplate() {
    if (selectedUsers.size === 0) return;
    const tid = document.getElementById('batch-template-select').value;
    if (!tid) return usersToast('warning', '请选择模板');
    const cLib = document.getElementById('batch-opt-lib').checked;
    const cPol = document.getElementById('batch-opt-pol').checked;
    const cPar = document.getElementById('batch-opt-par').checked;

    if (!cLib && !cPol && !cPar) { usersToast('warning', '请至少勾选一项'); return; }
    const btn = document.getElementById('batch-template-btn');
    btn.disabled = true;
    btn.innerHTML = '执行中...';

    try {
        const payload = {
            user_ids: Array.from(selectedUsers), action: 'apply_template', value: tid,
            copy_library: cLib, copy_policy: cPol, copy_parental: cPar
        };
        if (!await previewBatchOperation(payload)) return;
        const res = await fetch('/api/manage/users/batch', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify(payload)
        });

        // 核心拦截代码
        if (res.status === 402) {
            closeBatchTemplateModal();
            void 0;
            return;
        }

        const json = await res.json();
        if (json.status === 'success') {
            const processedCount = selectedUsers.size;
            closeBatchTemplateModal();
            selectedUsers.clear();
            loadUsers();
            usersToast('success', `成功套用给 ${processedCount} 个用户！`);
        } else {
            usersToast('error', '失败: ' + json.message);
        }
    } catch(e) {
        usersToast('error', '网络异常');
    } finally {
        btn.disabled = false;
        btn.innerHTML = '执行套用';
    }
}

// 批量设置线路相关函数
function openBatchRoutesModal() {
    document.getElementById('batch-routes-count').innerText = selectedUsers.size;

    // 渲染线路列表
    renderBatchRoutesList();

    const modal = document.getElementById('batch-routes-modal');
    modal.classList.remove('hidden');
    setTimeout(() => modal.classList.add('flex'), 10);
}

function closeBatchRoutesModal() {
    const modal = document.getElementById('batch-routes-modal');
    modal.classList.remove('flex');
    modal.classList.add('hidden');
}

function toggleBatchRouteMode() {
    const isAllowMode = document.getElementById('batch-route-mode-allow').checked;
    const desc = document.getElementById('batch-route-mode-desc');
    if (isAllowMode) {
        desc.textContent = '专属允许模式：用户只能看到被勾选的线路，可跨越全局屏蔽设置';
    } else {
        desc.textContent = '屏蔽模式：用户看到所有未屏蔽的线路，可额外屏蔽指定线路';
    }
    renderBatchRoutesList();
}

function renderBatchRoutesList() {
    const container = document.getElementById('batch-routes-list');
    const isAllowMode = document.getElementById('batch-route-mode-allow').checked;

    // 加载系统线路（只显示允许用户访问的）
    const availableRoutes = allRoutes.filter(r => r.show_to_users !== false);

    if (availableRoutes.length === 0) {
        container.innerHTML = '<span class="text-[11px] text-gray-400">暂无可用线路，请在设置中添加</span>';
        return;
    }

    container.innerHTML = availableRoutes.map(r => {
        return `
            <label class="flex items-center gap-2 p-2 rounded-lg border border-gray-100 dark:border-white/5 cursor-pointer hover:bg-gray-50 dark:hover:bg-white/5 bg-white dark:bg-[#2C2C2E] transition-all">
                <input type="checkbox" value="${r.name}" class="batch-route-checkbox w-4 h-4 rounded text-brand-500">
                <span class="text-[12px] font-medium text-gray-700 dark:text-gray-300">${r.name}</span>
            </label>
        `;
    }).join('');
}

async function submitBatchRoutes() {
    if (selectedUsers.size === 0) return;

    const isAllowMode = document.getElementById('batch-route-mode-allow').checked;
    const checked = document.querySelectorAll('#batch-routes-list .batch-route-checkbox:checked');
    const routeNames = Array.from(checked).map(cb => cb.value);

    const allowRoutes = isAllowMode ? routeNames.join(',') : '';
    const blockRoutes = isAllowMode ? '' : routeNames.join(',');

    const btn = document.getElementById('batch-routes-btn');
    btn.disabled = true;
    btn.textContent = '处理中...';

    try {
        const payload = {user_ids: Array.from(selectedUsers), action: 'set_routes', allow_routes: allowRoutes, block_routes: blockRoutes};
        if (!await previewBatchOperation(payload)) return;
        const res = await fetch('/api/manage/users/batch', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify(payload)
        });

        // 处理 402 响应
        if (res.status === 402) {
            closeBatchRoutesModal();
            void 0;
            return;
        }

        const json = await res.json();
        if (json.status === 'success') {
            const successCount = selectedUsers.size;
            closeBatchRoutesModal();
            selectedUsers.clear();
            loadUsers();
            showConfirmToast('success', `成功设置 ${successCount} 个用户的线路权限`);
        } else {
            showConfirmToast('error', json.message);
        }
    } catch(e) {
        usersToast('error', '网络异常');
    } finally {
        btn.disabled = false;
        btn.textContent = '确认设置';
    }
}

// ==================== 批量求片权限 ====================
function openBatchReqFreeModal() {
    document.getElementById('batch-req-free-count').innerText = selectedUsers.size;
    const modal = document.getElementById('batch-req-free-modal');
    modal.classList.remove('hidden');
    setTimeout(() => modal.classList.add('flex'), 10);
}

function closeBatchReqFreeModal() {
    const modal = document.getElementById('batch-req-free-modal');
    modal.classList.remove('flex');
    modal.classList.add('hidden');
}

function toggleBatchReqFreeCount() {
    const reqFree = document.querySelector('input[name="batch-req-free"]:checked').value;
    const countWrapper = document.getElementById('batch-req-free-count-wrapper');
    if (reqFree === '1') {
        countWrapper.classList.remove('hidden');
    } else {
        countWrapper.classList.add('hidden');
    }
}

async function submitBatchReqFree() {
    if (selectedUsers.size === 0) return;

    const reqFree = parseInt(document.querySelector('input[name="batch-req-free"]:checked').value);
    const reqFreeCount = parseInt(document.getElementById('batch-req-free-count-input').value) || -1;

    const btn = document.getElementById('batch-req-free-btn');
    btn.disabled = true;
    btn.textContent = '处理中...';

    try {
        const payload = {user_ids: Array.from(selectedUsers), action: 'set_req_free', req_free: reqFree, req_free_count: reqFreeCount};
        if (!await previewBatchOperation(payload)) return;
        const res = await fetch('/api/manage/users/batch', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify(payload)
        });

        const json = await res.json();
        if (json.status === 'success') {
            const successCount = selectedUsers.size;
            closeBatchReqFreeModal();
            selectedUsers.clear();
            loadUsers();
            const modeText = reqFree === 1 ? `免费求片 (${reqFreeCount === -1 ? '无限' : reqFreeCount + '次'})` : '跟随全局';
            showConfirmToast('success', `成功设置 ${successCount} 个用户的求片权限: ${modeText}`);
        } else {
            showConfirmToast('error', json.message);
        }
    } catch(e) {
        usersToast('error', '网络异常');
    } finally {
        btn.disabled = false;
        btn.textContent = '确认设置';
    }
}

// ==================== 美化确认弹窗 ====================
function showConfirmDialog(options) {
    return new Promise((resolve) => {
        const { title, message, confirmText = '确认', cancelText = '取消', type = 'warning' } = options;

        const colors = {
            warning: { icon: 'fa-triangle-exclamation', color: 'text-amber-500', bg: 'bg-amber-500' },
            danger: { icon: 'fa-trash', color: 'text-red-500', bg: 'bg-red-500' },
            success: { icon: 'fa-check-circle', color: 'text-green-500', bg: 'bg-green-500' },
            info: { icon: 'fa-info-circle', color: 'text-blue-500', bg: 'bg-blue-500' }
        };
        const style = colors[type] || colors.warning;

        const modal = document.createElement('div');
        modal.id = 'confirm-dialog-overlay';
        modal.className = 'fixed inset-0 bg-black/50 backdrop-blur-sm z-[200] flex items-center justify-center p-4';
        modal.innerHTML = `
            <div class="bg-white dark:bg-gray-800 rounded-2xl shadow-2xl w-full max-w-sm overflow-hidden transform transition-all">
                <div class="p-6 text-center">
                    <div class="w-14 h-14 rounded-full ${style.bg}/10 flex items-center justify-center mx-auto mb-4">
                        <i class="fa-solid ${style.icon} ${style.color} text-2xl"></i>
                    </div>
                    <h3 class="text-lg font-bold text-gray-900 dark:text-white mb-2">${title}</h3>
                    <p class="text-sm text-gray-500 dark:text-gray-400">${message}</p>
                </div>
                <div class="flex border-t border-gray-100 dark:border-white/5">
                    <button id="confirm-cancel" class="flex-1 py-3.5 text-sm font-medium text-gray-600 dark:text-gray-400 hover:bg-gray-50 dark:hover:bg-white/5 transition-colors border-r border-gray-100 dark:border-white/5">
                        ${cancelText}
                    </button>
                    <button id="confirm-ok" class="flex-1 py-3.5 text-sm font-bold ${style.color} hover:bg-gray-50 dark:hover:bg-white/5 transition-colors">
                        ${confirmText}
                    </button>
                </div>
            </div>
        `;

        document.body.appendChild(modal);

        const cleanup = () => modal.remove();

        modal.querySelector('#confirm-cancel').onclick = () => { cleanup(); resolve(false); };
        modal.querySelector('#confirm-ok').onclick = () => { cleanup(); resolve(true); };
        modal.onclick = (e) => { if (e.target === modal) { cleanup(); resolve(false); } };
    });
}

// 美化 Toast 提示
function showConfirmToast(type, message) {
    const colors = {
        success: { icon: 'fa-check-circle', color: 'text-green-500', bg: 'bg-green-50 dark:bg-green-500/10' },
        error: { icon: 'fa-times-circle', color: 'text-red-500', bg: 'bg-red-50 dark:bg-red-500/10' },
        warning: { icon: 'fa-triangle-exclamation', color: 'text-amber-500', bg: 'bg-amber-50 dark:bg-amber-500/10' }
    };
    const style = colors[type] || colors.success;

    const toast = document.createElement('div');
    toast.className = `fixed top-4 right-4 z-[300] ${style.bg} border border-gray-200 dark:border-white/10 rounded-xl px-4 py-3 shadow-lg flex items-center gap-3 transform translate-x-full transition-transform duration-300`;
    toast.innerHTML = `
        <i class="fa-solid ${style.icon} ${style.color}"></i>
        <span class="text-sm font-medium text-gray-700 dark:text-gray-300"></span>
    `;
    toast.querySelector('span').textContent = String(message || '');

    document.body.appendChild(toast);
    requestAnimationFrame(() => toast.classList.remove('translate-x-full'));
    setTimeout(() => {
        toast.classList.add('translate-x-full');
        setTimeout(() => toast.remove(), 300);
    }, 3000);
}

// 排序下拉框控制
function toggleSortDropdown() {
    // 同时切换桌面端和手机端的下拉框
    const dropdownDesktop = document.getElementById('sort-dropdown');
    const dropdownMobile = document.getElementById('sort-dropdown-mobile');
    if (dropdownDesktop) dropdownDesktop.classList.toggle('open');
    if (dropdownMobile) dropdownMobile.classList.toggle('open');
}

function selectSort(value, label) {
    currentSort = value;
    localStorage.setItem('users_sort', value);

    // 同时更新桌面端和手机端的显示文本
    const displayDesktop = document.getElementById('sort-display');
    const displayMobile = document.getElementById('sort-display-mobile');
    if (displayDesktop) displayDesktop.textContent = label;
    if (displayMobile) displayMobile.textContent = label;

    // 更新选中状态（桌面端和手机端）
    document.querySelectorAll('.sort-menu-item').forEach(item => {
        if (item.dataset.value === value) {
            item.classList.add('active');
        } else {
            item.classList.remove('active');
        }
    });

    // 关闭两个下拉框
    const dropdownDesktop = document.getElementById('sort-dropdown');
    const dropdownMobile = document.getElementById('sort-dropdown-mobile');
    if (dropdownDesktop) dropdownDesktop.classList.remove('open');
    if (dropdownMobile) dropdownMobile.classList.remove('open');

    currentPage = 1;
    if (usersServerManaged) loadUsers();
    else renderUsers();
}

// 确认对话框
let confirmDialogResolve = null;

function showConfirmDialog(options) {
    return new Promise((resolve) => {
        confirmDialogResolve = resolve;

        const overlay = document.getElementById('confirm-dialog-overlay');
        const icon = document.getElementById('confirm-dialog-icon');
        const title = document.getElementById('confirm-dialog-title');
        const message = document.getElementById('confirm-dialog-message');
        const confirmBtn = document.getElementById('confirm-dialog-confirm-btn');
        const cancelBtn = document.getElementById('confirm-dialog-cancel-btn');

        // 设置类型
        icon.className = 'confirm-dialog-icon ' + (options.type || 'warning');
        icon.innerHTML = options.type === 'danger'
            ? '<i class="fa-solid fa-trash"></i>'
            : '<i class="fa-solid fa-triangle-exclamation"></i>';

        title.textContent = options.title || '确认操作';
        message.textContent = options.message || '确定要执行此操作吗？';
        confirmBtn.textContent = options.confirmText || '确认';
        cancelBtn.textContent = options.cancelText || '取消';

        // 设置按钮样式
        if (options.type === 'danger') {
            confirmBtn.className = 'flex-1 py-3 bg-red-500 hover:bg-red-600 text-white rounded-xl font-bold text-[14px] transition active:scale-[0.98]';
        } else {
            confirmBtn.className = 'flex-1 py-3 bg-amber-500 hover:bg-amber-600 text-white rounded-xl font-bold text-[14px] transition active:scale-[0.98]';
        }

        overlay.classList.add('show');
    });
}

function confirmDialogOk() {
    const overlay = document.getElementById('confirm-dialog-overlay');
    overlay.classList.remove('show');
    if (confirmDialogResolve) {
        confirmDialogResolve(true);
        confirmDialogResolve = null;
    }
}

function confirmDialogCancel() {
    const overlay = document.getElementById('confirm-dialog-overlay');
    overlay.classList.remove('show');
    if (confirmDialogResolve) {
        confirmDialogResolve(false);
        confirmDialogResolve = null;
    }
}

// 点击外部关闭排序下拉框
document.addEventListener('click', (e) => {
    const sortDropdown = document.getElementById('sort-dropdown');
    if (sortDropdown && !sortDropdown.contains(e.target)) {
        sortDropdown.classList.remove('open');
    }
});

// 用户标签相关函数
let currentUserTags = [];  // 当前编辑用户的标签

function renderEditUserTags() {
    const selectedContainer = document.getElementById('edit-user-tags-selected');
    const availableContainer = document.getElementById('edit-user-tags-available');

    // 渲染已选标签
    if (currentUserTags.length === 0) {
        selectedContainer.innerHTML = '<span class="text-[11px] text-gray-400">暂无标签</span>';
    } else {
        selectedContainer.innerHTML = currentUserTags.map(tagName => {
            const tagInfo = allTags.find(t => t.name === tagName);
            const color = tagInfo?.color || 'blue';
            const colorClass = TAG_COLOR_CLASSES[color] || TAG_COLOR_CLASSES['blue'];
            const safeTagJs = escapeJsArg(tagName);
            return `<span class="text-[10px] font-bold ${colorClass.bg} ${colorClass.text} ${colorClass.dark_bg} ${colorClass.dark_text} px-2 py-1 rounded-full flex items-center gap-1">
                ${escapeHtml(tagName)}
                <button type="button" onclick="removeTagFromUser(${safeTagJs})" class="hover:opacity-70"><i class="fa-solid fa-times text-[8px]"></i></button>
            </span>`;
        }).join('');
    }

    // 渲染可选标签（排除已选），支持删除
    const availableTags = allTags.filter(t => !currentUserTags.includes(t.name));
    if (availableTags.length === 0) {
        availableContainer.innerHTML = '<span class="text-[11px] text-gray-400">暂无可选标签</span>';
    } else {
        availableContainer.innerHTML = availableTags.map(tag => {
            const color = tag.color || 'blue';
            const colorClass = TAG_COLOR_CLASSES[color] || TAG_COLOR_CLASSES['blue'];
            const safeTagJs = escapeJsArg(tag.name);
            return `<span class="text-[10px] font-bold ${colorClass.bg} ${colorClass.text} ${colorClass.dark_bg} ${colorClass.dark_text} px-2 py-1 rounded-full flex items-center gap-1">
                <span class="cursor-pointer" onclick="addTagToUser(${safeTagJs})">${escapeHtml(tag.name)}</span>
                <button type="button" onclick="deleteTagFromSystem(${safeTagJs})" class="hover:opacity-70 ml-0.5" title="删除标签"><i class="fa-solid fa-times text-[8px]"></i></button>
            </span>`;
        }).join('');
    }
}

function addTagToUser(tagName) {
    if (!currentUserTags.includes(tagName)) {
        currentUserTags.push(tagName);
        renderEditUserTags();
    }
}

function removeTagFromUser(tagName) {
    currentUserTags = currentUserTags.filter(t => t !== tagName);
    renderEditUserTags();
}

async function deleteTagFromSystem(tagName) {
    const confirmed = await usersConfirm({
        type: 'danger',
        title: '删除标签',
        message: `确定要删除标签「${tagName}」吗？<br><span class="text-gray-500 text-[11px]">删除后所有用户的该标签都会被移除</span>`,
        confirmText: '删除',
        cancelText: '取消'
    });

    if (!confirmed) return;

    try {
        const res = await fetch(`/api/manage/tags/name/${encodeURIComponent(tagName)}`, {
            method: 'DELETE'
        });
        const json = await res.json();

        if (json.status === 'success') {
            // 从全局标签列表中移除
            allTags = allTags.filter(t => t.name !== tagName);
            // 从当前用户标签中移除
            currentUserTags = currentUserTags.filter(t => t !== tagName);
            // 重新渲染
            renderEditUserTags();
            renderTagFilter();
            usersToast('success', json.message || '标签已删除');
        } else {
            usersToast('error', json.message || '删除失败');
        }
    } catch (err) {
        usersToast('error', '删除失败: ' + err);
    }
}

async function addNewTagToUser() {
    const input = document.getElementById('edit-new-tag-input');
    const colorSelect = document.getElementById('edit-new-tag-color');
    const tagName = input.value.trim();

    if (!tagName) return;

    // 检查标签是否已存在
    const existingTag = allTags.find(t => t.name === tagName);

    if (existingTag) {
        // 已存在，直接添加
        addTagToUser(tagName);
    } else {
        // 创建新标签
        try {
            const res = await fetch('/api/manage/tags', {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({name: tagName, color: colorSelect.value})
            });
            const json = await res.json();
            if (json.status === 'success') {
                allTags.push(json.data);
                addTagToUser(tagName);
                renderTagFilter();  // 更新筛选器
            } else {
                usersToast('error', json.message || '创建标签失败');
            }
        } catch (err) {
            usersToast('error', '创建标签失败: ' + err);
        }
    }

    input.value = '';
}

// ========== Toast & Confirm 系统函数 ==========

// Toast 通知
function usersToast(type, message, duration = 3000) {
    let container = document.getElementById('users-toast-container');
    if (!container) {
        container = document.createElement('div');
        container.id = 'users-toast-container';
        container.className = 'users-toast-container';
        document.body.appendChild(container);
    }

    const normalizedType = ['success', 'error', 'warning', 'info'].includes(type) ? type : 'info';
    const icons = { success: 'fa-circle-check', error: 'fa-circle-xmark', warning: 'fa-triangle-exclamation', info: 'fa-circle-info' };
    const toast = document.createElement('div');
    toast.className = `users-toast-item ${normalizedType}`;
    toast.innerHTML = `<i class="fa-solid ${icons[normalizedType]}"></i><span></span>`;
    toast.querySelector('span').textContent = String(message || '');
    container.appendChild(toast);

    setTimeout(() => {
        toast.style.animation = 'toastOut 0.3s ease forwards';
        setTimeout(() => toast.remove(), 300);
    }, duration);
}

// Confirm 确认框
let usersConfirmResolve = null;
function usersConfirm(options) {
    return new Promise((resolve) => {
        usersConfirmResolve = resolve;
        const container = document.getElementById('users-confirm-container');
        if (!container) return resolve(false);

        const icon = options.type === 'danger' ? 'fa-circle-exclamation' : 'fa-triangle-exclamation';
        const btnClass = options.type === 'danger' ? 'danger' : 'primary';

        container.innerHTML = `
            <div class="users-confirm-overlay" onclick="usersConfirmCancel()"></div>
            <div class="users-confirm-modal">
                <div class="users-confirm-icon ${options.type || 'warning'}"><i class="fa-solid ${icon}"></i></div>
                <div class="users-confirm-title">${options.title || '确认操作'}</div>
                <div class="users-confirm-message">${options.message || ''}</div>
                <div class="users-confirm-buttons">
                    <button class="users-confirm-btn cancel" onclick="usersConfirmCancel()">${options.cancelText || '取消'}</button>
                    <button class="users-confirm-btn ${btnClass}" onclick="usersConfirmOk()">${options.confirmText || '确定'}</button>
                </div>
            </div>
        `;
    });
}
function usersConfirmOk() {
    const container = document.getElementById('users-confirm-container');
    if (container) container.innerHTML = '';
    if (usersConfirmResolve) usersConfirmResolve(true);
}
function usersConfirmCancel() {
    const container = document.getElementById('users-confirm-container');
    if (container) container.innerHTML = '';
    if (usersConfirmResolve) usersConfirmResolve(false);
}
