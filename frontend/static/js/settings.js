let allUsers = [];
let hiddenUsers = [];
let routesData = [];

// 自定义下拉菜单函数
function toggleCustomSelect(id) {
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

    // 设置父卡片的 z-index
    const parentCard = select.closest('.apple-card');
    if (parentCard) {
        parentCard.style.zIndex = isOpen ? '100' : '';
    }
}

function selectCustomOption(id, value, label) {
    // 支持下划线和连字符两种 id 格式
    let input = document.getElementById(id);
    let display = document.getElementById(id + '-display');
    let menu = document.getElementById(id + '-menu');
    let dropdown = document.getElementById(id + '-dropdown');

    // 如果找不到，尝试用连字符格式
    if (!display && id.includes('_')) {
        const hyphenId = id.replace(/_/g, '-');
        display = document.getElementById(hyphenId + '-display');
        menu = document.getElementById(hyphenId + '-menu');
        dropdown = document.getElementById(hyphenId + '-dropdown');
    }

    if (input) input.value = value;
    if (display) {
        display.textContent = label || '';
    }

    // 更新选中状态
    if (menu) {
        menu.querySelectorAll('.custom-select-option').forEach(opt => {
            opt.classList.toggle('active', opt.dataset.value === value);
        });
    }

    // 关闭下拉框
    if (dropdown) dropdown.classList.remove('open');
    if (menu) menu.style.display = 'none';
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

document.addEventListener('DOMContentLoaded', async () => {
    // 🔥 缓存优先：同步读取 localStorage 立即渲染
    const cachedSettings = ApiCache.getSync('/api/settings');
    if (cachedSettings && cachedSettings.status === 'success') {
        applySettings(cachedSettings.data);
    }
    const cachedUsers = ApiCache.getSync('/api/users/directory');
    if (cachedUsers && cachedUsers.status === 'success') {
        allUsers = cachedUsers.data;
        const menu = document.getElementById('user-selector-menu');
        if (menu && menu.children.length <= 1) {
            allUsers.forEach(u => {
                const opt = document.createElement('div');
                opt.className = 'custom-select-option';
                opt.dataset.value = u.UserId;
                const span = document.createElement('span');
                span.textContent = u.UserName || '';
                opt.appendChild(span);
                opt.onclick = function() { selectCustomOption('user-selector', u.UserId, u.UserName); };
                menu.appendChild(opt);
            });
        }
    }

    // 🔥 异步刷新（后台更新缓存）
    const [usersResult, settingsResult] = await Promise.allSettled([
        ApiCache.fetch('/api/users/directory').then(r => r.json()),
        ApiCache.fetch('/api/settings').then(r => r.json())
    ]);

    if (usersResult.status === 'fulfilled' && usersResult.value.status === 'success') {
        allUsers = usersResult.value.data;
        const menu = document.getElementById('user-selector-menu');
        if (menu && menu.children.length <= 1) {
            allUsers.forEach(u => {
                const opt = document.createElement('div');
                opt.className = 'custom-select-option';
                opt.dataset.value = u.UserId;
                const span = document.createElement('span');
                span.textContent = u.UserName || '';
                opt.appendChild(span);
                opt.onclick = function() { selectCustomOption('user-selector', u.UserId, u.UserName); };
                menu.appendChild(opt);
            });
        }
    }

    if (settingsResult.status === 'fulfilled' && settingsResult.value.status === 'success') {
        applySettings(settingsResult.value.data);
    } else if (settingsResult.status === 'rejected' || (settingsResult.status === 'fulfilled' && settingsResult.value.status !== 'success')) {
        document.querySelectorAll('.setting-section').forEach(el => el.style.opacity = '1');
    }
});

async function loadSettings() {
    try {
        const res = await ApiCache.fetch('/api/settings');
        const json = await res.json();
        if (json.status === 'success') {
            applySettings(json.data);
        }
    } catch (e) {
        console.error('[设置] 加载配置失败:', e);
        showSettingsToast('加载配置失败，请刷新页面重试', 'error');
    }
}

function applySettings(d) {
    const setValue = (id, val) => {
        const el = document.getElementById(id);
        if (el) el.value = val;
    };
    setValue('emby_host', d.emby_host || '');
    setValue('proxy_url', d.proxy_url || '');
    setValue('emby_public_url', d.emby_public_url || '');
    setValue('welcome_message', d.welcome_message || '');
    setValue('client_download_url', d.client_download_url || '');
    setValue('moviepilot_url', d.moviepilot_url || '');
    setValue('pulse_url', d.pulse_url || '');
    setValue('user_portal_url', d.user_portal_url || '');
    const regRedirectEl = document.getElementById('register_redirect_to_community');
    if (regRedirectEl) regRedirectEl.checked = d.register_redirect_to_community === 'true';

    const notifyUserLoginEl = document.getElementById('notify_user_login');
    if (notifyUserLoginEl) notifyUserLoginEl.checked = d.notify_user_login || false;
    const notifyItemDeletedEl = document.getElementById('notify_item_deleted');
    if (notifyItemDeletedEl) notifyItemDeletedEl.checked = d.notify_item_deleted || false;

    const srvType = d.server_type || 'emby';
    const srvRadio = document.querySelector(`input[name="server_type"][value="${srvType}"]`);
    if (srvRadio) srvRadio.checked = true;
    window.__settingsServerTypeLoaded = true;
    syncMediaServerAuthLabels(srvType);

    const mode = d.playback_data_mode || 'sqlite';
    const radio = document.querySelector(`input[name="playback_data_mode"][value="${mode}"]`);
    if (radio) radio.checked = true;

    hiddenUsers = d.hidden_users || [];
    if (document.getElementById('hidden-users-container')) renderHiddenUsers();
    if (document.getElementById('welcome-preview') && document.getElementById('welcome_message')) updateWelcomePreview();

    if (typeof initRoutes === 'function' && document.getElementById('emby_public_url') && document.getElementById('routes-container')) initRoutes();

    // 敏感字段处理（环境变量 + 配置文件）：先填充全部敏感字段，再刷新 Webhook 预览
    const sensitiveFields = [
        {key: 'emby_api_key', envKey: 'EMBY_API_KEY'},
        {key: 'tmdb_api_key', envKey: 'TMDB_API_KEY'},
        {key: 'moviepilot_token', envKey: 'MOVIEPILOT_TOKEN'},
        {key: 'webhook_token', envKey: 'EP_WEBHOOK_TOKEN'}
    ];

    sensitiveFields.forEach(field => {
        const inputEl = document.getElementById(field.key);
        const isReadonly = d[field.key + '_readonly'] === true;
        const value = d[field.key] || '';

        if (inputEl) {
            inputEl.value = value;
            if (field.key === 'webhook_token') {
                inputEl.type = 'password';
                const whIcon = document.getElementById('icon-webhook_token');
                if (whIcon) {
                    whIcon.classList.remove('fa-eye-slash');
                    whIcon.classList.add('fa-eye');
                }
            }

            const tipHost = (field.key === 'webhook_token' && document.getElementById('webhook-token-field'))
                || (typeof inputEl.closest === 'function' ? inputEl.closest('div') : inputEl.parentElement);

            if (isReadonly) {
                inputEl.disabled = true;
                inputEl.classList.add('cursor-not-allowed', 'opacity-60');
                inputEl.classList.remove('bg-gray-100', 'hover:bg-gray-200', 'dark:bg-[#2C2C2E]', 'dark:hover:bg-[#3A3A3C]');
                inputEl.classList.add('bg-gray-200', 'dark:bg-[#3A3A3C]');

                const eyeBtn = field.key === 'webhook_token'
                    ? document.getElementById('webhook_token_toggle_btn')
                    : (inputEl.parentElement && inputEl.parentElement.querySelector('button'));
                if (eyeBtn) {
                    eyeBtn.disabled = true;
                    eyeBtn.style.display = 'none';
                    eyeBtn.classList.add('hidden');
                }

                if (field.key === 'webhook_token') {
                    ['webhook-generate-btn', 'webhook-copy-token-btn'].forEach(btnId => {
                        const btn = document.getElementById(btnId);
                        if (btn) {
                            btn.disabled = true;
                            btn.style.display = 'none';
                            btn.classList.add('hidden');
                        }
                    });
                }

                if (tipHost && !tipHost.querySelector('.env-readonly-tip')) {
                    const tipEl = document.createElement('p');
                    tipEl.className = 'env-readonly-tip text-[11px] text-amber-500 dark:text-amber-400 mt-1.5 flex items-center gap-1.5';
                    tipEl.innerHTML = `<i class="fa-solid fa-lock text-[10px]"></i> 此字段由环境变量 <code class="px-1 py-0.5 bg-amber-100 dark:bg-amber-900/30 rounded text-amber-600 dark:text-amber-300 font-mono">${field.envKey}</code> 设置，无法在界面修改`;
                    tipHost.appendChild(tipEl);
                }
            } else {
                inputEl.disabled = false;
                inputEl.classList.remove('cursor-not-allowed', 'opacity-60', 'bg-gray-200', 'dark:bg-[#3A3A3C]');
                if (field.key !== 'webhook_token') {
                    inputEl.classList.add('bg-gray-100', 'hover:bg-gray-200', 'dark:bg-[#2C2C2E]', 'dark:hover:bg-[#3A3A3C]');
                }

                const eyeBtn = field.key === 'webhook_token'
                    ? document.getElementById('webhook_token_toggle_btn')
                    : (inputEl.parentElement && inputEl.parentElement.querySelector('button'));
                if (eyeBtn) {
                    eyeBtn.disabled = false;
                    eyeBtn.style.display = '';
                    eyeBtn.classList.remove('hidden');
                }

                if (field.key === 'webhook_token') {
                    ['webhook-generate-btn', 'webhook-copy-token-btn'].forEach(btnId => {
                        const btn = document.getElementById(btnId);
                        if (btn) {
                            btn.disabled = false;
                            btn.style.display = '';
                            btn.classList.remove('hidden');
                        }
                    });
                }

                const oldTip = tipHost && tipHost.querySelector('.env-readonly-tip');
                if (oldTip) oldTip.remove();
            }
        }
    });

    updateWebhookStatusBadge(d);
    const pendingTip = document.getElementById('webhook-token-pending-tip');
    if (pendingTip) pendingTip.classList.add('hidden');
    updateWebhookPreview(d);
}

function escapeHtml(unsafe) {
    return (unsafe || '').toString()
         .replace(/&/g, "&amp;")
         .replace(/</g, "&lt;")
         .replace(/>/g, "&gt;")
         .replace(/"/g, "&quot;")
         .replace(/'/g, "&#039;");
}

function initRoutes() {
    const rawStr = document.getElementById('emby_public_url').value;
    try {
        routesData = JSON.parse(rawStr);
        if (!Array.isArray(routesData)) throw new Error();
    } catch(e) {
        routesData = rawStr ? [{name: "极速主线路", url: rawStr, is_main: true}] : [{name: "极速主线路", url: "", is_main: true}];
    }
    renderRoutes();
}

function renderRoutes() {
    const container = document.getElementById('routes-container');

    if (routesData.length === 0) {
        routesData.push({name: "极速主线路", url: "", is_main: true});
    }

    let html = '';
    routesData.forEach((r, index) => {
        const isMain = index === 0;
        r.is_main = isMain;

        if(!r.name) r.name = isMain ? "极速主线路" : `备用节点 ${index}`;

        const trashBtnClass = isMain ? 'opacity-30 cursor-not-allowed' : 'hover:text-red-500 hover:bg-red-50 dark:hover:bg-red-500/10';

        const badgeHtml = isMain
            ? `<div class="px-2 py-1 rounded-md bg-indigo-50 text-indigo-600 dark:bg-indigo-500/20 dark:text-indigo-400 text-[10px] font-black shrink-0 border border-indigo-200/50 dark:border-transparent whitespace-nowrap flex items-center gap-1 shadow-sm"><i class="fa-solid fa-thumbtack"></i> 核心主线路</div>`
            : `<div class="px-2 py-1 rounded-md bg-gray-100 text-gray-500 dark:bg-white/10 dark:text-gray-400 text-[10px] font-bold shrink-0 border border-gray-200 dark:border-transparent whitespace-nowrap shadow-sm">备用节点</div>`;

        html += `
            <div class="flex flex-col gap-2 bg-gray-50 dark:bg-black/20 p-2.5 rounded-xl border border-gray-200/80 dark:border-white/5 transition-all focus-within:border-brand-500 focus-within:ring-1 focus-within:ring-brand-500 shadow-inner">

                <div class="flex items-center justify-between w-full">
                    ${badgeHtml}
                    <div class="flex items-center gap-1.5">
                        <span id="admin-ping-txt-mob-${index}" class="text-[10px] font-mono font-bold text-gray-400 w-12 text-right sm:hidden">未测</span>
                        <button type="button" onclick="pingRouteAdmin(${index})" class="w-7 h-7 rounded-lg text-gray-500 bg-white dark:bg-[#2C2C2E] border border-gray-200/80 dark:border-white/10 shadow-sm flex justify-center items-center hover:text-blue-500 hover:bg-blue-50 transition-colors" title="测试此线路延迟"><i class="fa-solid fa-satellite-dish text-[11px]"></i></button>
                        <button type="button" onclick="removeRoute(${index})" class="w-7 h-7 rounded-lg text-gray-400 bg-white dark:bg-[#2C2C2E] border border-gray-200/80 dark:border-white/10 shadow-sm flex justify-center items-center transition-colors ${trashBtnClass}" ${isMain ? 'disabled title="主线路不可删除"' : 'title="移除线路"'}><i class="fa-solid fa-trash text-[11px]"></i></button>
                    </div>
                </div>

                <div class="flex items-center gap-2 w-full mt-0.5">
                    <input type="text" placeholder="${isMain ? '线路显示名称 (如: 电信优化)' : '线路显示名称'}" value="${escapeHtml(r.name)}" oninput="updateRoute(${index}, 'name', this.value)" class="w-28 sm:w-1/3 px-3 py-2.5 rounded-lg border border-gray-200/50 dark:border-none bg-white dark:bg-[#2C2C2E] text-[12px] font-bold text-gray-800 dark:text-gray-200 shadow-sm outline-none focus:ring-1 focus:ring-brand-500 transition-shadow">
                    <input type="text" placeholder="https://..." value="${escapeHtml(r.url)}" oninput="updateRoute(${index}, 'url', this.value)" class="flex-1 min-w-0 px-3 py-2.5 rounded-lg border border-gray-200/50 dark:border-none bg-white dark:bg-[#2C2C2E] text-[12px] font-mono text-gray-600 dark:text-gray-400 shadow-sm outline-none focus:ring-1 focus:ring-brand-500 transition-shadow">
                    <span id="admin-ping-txt-${index}" class="hidden sm:block text-[11px] font-mono font-bold text-gray-400 truncate text-right w-14 shrink-0 pr-1">未测</span>
                </div>

                <div class="flex items-center gap-3 mt-1 flex-wrap">
                    <label class="flex items-center gap-1.5 cursor-pointer">
                        <input type="checkbox" ${r.show_to_users !== false ? 'checked' : ''} onchange="updateRoute(${index}, 'show_to_users', this.checked)" class="w-3.5 h-3.5 rounded text-brand-500 border-gray-300" title="勾选后该线路将对用户可见">
                        <span class="text-[10px] font-bold text-gray-500">允许用户访问</span>
                    </label>
                </div>
            </div>
        `;
    });
    container.innerHTML = html;
    syncHiddenInput();
}

function addRouteRow() {
    routesData.push({name: `备用节点 ${routesData.length}`, url: "", is_main: false, show_to_users: true});
    renderRoutes();
}

function removeRoute(index) {
    if(index === 0) return;
    routesData.splice(index, 1);
    renderRoutes();
}

function updateRoute(index, field, val) {
    routesData[index][field] = val;
    syncHiddenInput();
}

function syncHiddenInput() {
    if(routesData.length > 0) routesData[0].is_main = true;
    for(let i = 1; i < routesData.length; i++) routesData[i].is_main = false;
    document.getElementById('emby_public_url').value = JSON.stringify(routesData);
}

async function pingRouteAdmin(index) {
    const r = routesData[index];
    if(!r.url) return;
    const txt = document.getElementById(`admin-ping-txt-${index}`);
    const txtMob = document.getElementById(`admin-ping-txt-mob-${index}`);

    const setTxt = (msg, cls) => {
        if(txt) { txt.innerText = msg; txt.className = cls + " truncate text-right w-14 pr-1"; }
        if(txtMob) { txtMob.innerText = msg; txtMob.className = cls + " w-12 text-right sm:hidden"; }
    };

    setTxt("测速中", "text-[11px] font-mono font-bold text-blue-500 animate-pulse");

    try {
        const res = await fetch('/api/ping', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({url: r.url})
        });
        const json = await res.json();
        if (json.status === 'success') {
            const latency = json.latency;
            if(latency < 80) setTxt(`${latency}ms`, "text-[11px] font-mono font-bold text-green-500");
            else if(latency < 200) setTxt(`${latency}ms`, "text-[11px] font-mono font-bold text-amber-500");
            else setTxt(`${latency}ms`, "text-[11px] font-mono font-bold text-red-500");
        } else {
            setTxt("超时", "text-[11px] font-mono font-bold text-red-500");
        }
    } catch(e) {
        setTxt("超时", "text-[11px] font-mono font-bold text-red-500");
    }
}


function pingAllAdmin() {
    // 并发限制：每次最多 3 个请求
    let i = 0;
    const batch = () => {
        const end = Math.min(i + 3, routesData.length);
        for (; i < end; i++) pingRouteAdmin(i);
        if (i < routesData.length) setTimeout(batch, 200);
    };
    batch();
}

function renderHiddenUsers() {
    const container = document.getElementById('hidden-users-container');
    container.innerHTML = '';
    hiddenUsers.forEach(uid => {
        const user = allUsers.find(u => u.UserId === uid);
        const name = user ? user.UserName : uid;

        const tag = document.createElement('div');
        tag.className = 'flex items-center gap-2 px-3 py-1.5 bg-gray-100 dark:bg-[#2C2C2E] rounded-lg text-[11px] font-bold text-gray-700 dark:text-gray-300 border border-transparent dark:border-white/5 shadow-sm';
        tag.innerHTML = `
            <span>${escapeHtml(name)}</span>
            <button onclick="removeHiddenUser('${escapeHtml(uid)}')" class="text-gray-400 hover:text-red-500 focus:outline-none transition-colors">
                <i class="fa-solid fa-xmark"></i>
            </button>
        `;
        container.appendChild(tag);
    });
}

function addHiddenUser() {
    const uid = document.getElementById('user-selector').value;
    if (uid && !hiddenUsers.includes(uid)) {
        hiddenUsers.push(uid);
        renderHiddenUsers();
    }
    // 重置下拉框
    selectCustomOption('user-selector', '', '选择用户...');
}

function removeHiddenUser(uid) {
    hiddenUsers = hiddenUsers.filter(id => id !== uid);
    renderHiddenUsers();
}

function updateWebhookStatusBadge(d) {
    const badge = document.getElementById('webhook-status-badge');
    if (!badge) return;
    const isReadonly = Boolean(d && d.webhook_token_readonly === true);
    const isConfigured = Boolean(d && (d.webhook_token_configured === true || String(d.webhook_token || '').trim() !== ''));
    if (isReadonly) {
        badge.textContent = '环境变量只读';
        badge.className = 'dbwh-badge is-amber';
    } else if (isConfigured) {
        badge.textContent = '已配置';
        badge.className = 'dbwh-badge is-emerald';
    } else {
        badge.textContent = '未配置';
        badge.className = 'dbwh-badge is-neutral';
    }
}

function updateWebhookPreview(d) {
    const previewEl = document.getElementById('webhook-url-preview');
    const host = (typeof window !== 'undefined' && window.location && window.location.origin) ? window.location.origin : '';
    if (previewEl) {
        previewEl.textContent = `${host}/api/v1/webhook`;
    }
    const tokenInput = document.getElementById('webhook_token');
    const pendingTip = document.getElementById('webhook-token-pending-tip');
    if (pendingTip && tokenInput) {
        const val = String(tokenInput.value || '').trim();
        const isPending = !tokenInput.disabled && val !== '' && !val.startsWith('****');
        pendingTip.classList.toggle('hidden', !isPending);
    }
    if (d && typeof d === 'object') {
        updateWebhookStatusBadge(d);
    }
}

async function copyTextWithFallback(text) {
    if (typeof navigator !== 'undefined' && navigator.clipboard && typeof navigator.clipboard.writeText === 'function') {
        try {
            await navigator.clipboard.writeText(text);
            return;
        } catch (_) {
            // Fall through to execCommand fallback
        }
    }
    const ta = document.createElement('textarea');
    ta.value = text;
    ta.setAttribute('readonly', '');
    ta.style.position = 'fixed';
    ta.style.opacity = '0';
    ta.style.left = '-9999px';
    document.body.appendChild(ta);
    ta.select();
    let ok = false;
    try {
        ok = typeof document.execCommand === 'function' ? Boolean(document.execCommand('copy')) : false;
    } finally {
        ta.remove();
    }
    if (!ok) {
        throw new Error('clipboard unavailable');
    }
}

function generateWebhookToken() {
    const input = document.getElementById('webhook_token');
    if (!input || input.disabled) {
        showSettingsToast('Webhook Token 当前为环境变量只读状态，无法重新生成', 'error');
        return;
    }
    const alphabet = 'ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_';
    const bytes = new Uint8Array(24);
    crypto.getRandomValues(bytes);
    let token = '';
    for (let i = 0; i < bytes.length; i += 3) {
        const n = (bytes[i] << 16) | (bytes[i + 1] << 8) | bytes[i + 2];
        token += alphabet[(n >>> 18) & 63];
        token += alphabet[(n >>> 12) & 63];
        token += alphabet[(n >>> 6) & 63];
        token += alphabet[n & 63];
    }
    input.value = token;
    input.type = 'text';
    const icon = document.getElementById('icon-webhook_token');
    if (icon) {
        icon.classList.remove('fa-eye');
        icon.classList.add('fa-eye-slash');
    }
    const pendingTip = document.getElementById('webhook-token-pending-tip');
    if (pendingTip) pendingTip.classList.remove('hidden');
    updateWebhookPreview();
    showSettingsToast('已生成新 Token，请点击保存配置生效', 'success');
}

async function copyWebhookUrl() {
    const host = (typeof window !== 'undefined' && window.location && window.location.origin) ? window.location.origin : '';
    const url = `${host}/api/v1/webhook`;
    try {
        await copyTextWithFallback(url);
        showSettingsToast('Webhook 推送地址已复制', 'success');
    } catch (_) {
        showSettingsToast('复制失败，请手动复制推送地址', 'error');
    }
}

async function copyWebhookToken() {
    const input = document.getElementById('webhook_token');
    if (!input) return;
    if (input.disabled) {
        showSettingsToast('当前 Token 由环境变量 EP_WEBHOOK_TOKEN 控制，无法直接复制', 'info');
        return;
    }
    const val = String(input.value || '').trim();
    if (!val || val.startsWith('****')) {
        showSettingsToast('已保存的 Token 已脱敏隐藏，无法直接复制；如需更换请点击生成', 'info');
        return;
    }
    try {
        await copyTextWithFallback(val);
        showSettingsToast('Webhook Token 已复制', 'success');
    } catch (_) {
        showSettingsToast('复制失败，请手动复制 Token', 'error');
    }
}

// ==================== 🔥 欢迎语编辑 ====================

// URL 安全校验：阻止 javascript:/vbscript:/data: 等危险协议
function sanitizeUrl(url) {
    if (!url) return '#';
    const trimmed = url.trim().toLowerCase();
    if (/^(javascript|vbscript|data)\s*:/i.test(trimmed)) {
        return '#';
    }
    return url;
}

// 简易 Markdown 解析器（全局函数）
function parseMarkdown(text) {
    if (!text) return '';

    // 先转义 HTML 特殊字符（保留原始内容）
    let html = text
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#039;');

    // 恢复允许的 HTML 标签
    html = html
        .replace(/&lt;b&gt;/gi, '<b>').replace(/&lt;\/b&gt;/gi, '</b>')
        .replace(/&lt;strong&gt;/gi, '<strong>').replace(/&lt;\/strong&gt;/gi, '</strong>')
        .replace(/&lt;i&gt;/gi, '<i>').replace(/&lt;\/i&gt;/gi, '</i>')
        .replace(/&lt;em&gt;/gi, '<em>').replace(/&lt;\/em&gt;/gi, '</em>')
        .replace(/&lt;u&gt;/gi, '<u>').replace(/&lt;\/u&gt;/gi, '</u>')
        .replace(/&lt;s&gt;/gi, '<s>').replace(/&lt;\/s&gt;/gi, '</s>')
        .replace(/&lt;br\s*\/?&gt;/gi, '<br>')
        .replace(/&lt;font([^&]*)&gt;/gi, '<font$1>').replace(/&lt;\/font&gt;/gi, '</font>')
        .replace(/&lt;a\s+([^&]*)&gt;/gi, function(match, attrs) {
            // 清理 href 中的危险协议
            attrs = attrs.replace(/href\s*=\s*["']([^"']*?)["']/gi, function(m, url) {
                return 'href="' + sanitizeUrl(url) + '"';
            });
            return '<a ' + attrs + '>';
        }).replace(/&lt;\/a&gt;/gi, '</a>')
        .replace(/&lt;span([^&]*)&gt;/gi, '<span$1>').replace(/&lt;\/span&gt;/gi, '</span>')
        .replace(/&lt;div([^&]*)&gt;/gi, '<div$1>').replace(/&lt;\/div&gt;/gi, '</div>')
        .replace(/&lt;p&gt;/gi, '<p>').replace(/&lt;\/p&gt;/gi, '</p>')
        .replace(/&lt;code&gt;/gi, '<code>').replace(/&lt;\/code&gt;/gi, '</code>')
        .replace(/&lt;pre&gt;/gi, '<pre>').replace(/&lt;\/pre&gt;/gi, '</pre>')
        .replace(/&lt;ul&gt;/gi, '<ul>').replace(/&lt;\/ul&gt;/gi, '</ul>')
        .replace(/&lt;ol&gt;/gi, '<ol>').replace(/&lt;\/ol&gt;/gi, '</ol>')
        .replace(/&lt;li&gt;/gi, '<li>').replace(/&lt;\/li&gt;/gi, '</li>')
        .replace(/&lt;h([1-6])&gt;/gi, '<h$1>').replace(/&lt;\/h([1-6])&gt;/gi, '</h$1>');

    // Markdown 解析（按行处理）
    const lines = html.split('\n');
    const result = [];
    let inList = false;
    let listType = '';

    for (let i = 0; i < lines.length; i++) {
        let line = lines[i];

        // 标题 ### ## #
        if (/^###\s+(.+)/.test(line)) {
            line = line.replace(/^###\s+(.+)/, '<h3 class="text-base font-bold mt-2 mb-1">$1</h3>');
        } else if (/^##\s+(.+)/.test(line)) {
            line = line.replace(/^##\s+(.+)/, '<h2 class="text-lg font-bold mt-2 mb-1">$1</h2>');
        } else if (/^#\s+(.+)/.test(line)) {
            line = line.replace(/^#\s+(.+)/, '<h1 class="text-xl font-bold mt-2 mb-1">$1</h1>');
        }

        // 无序列表 - 开头
        if (/^-\s+(.+)/.test(line)) {
            if (!inList || listType !== 'ul') {
                if (inList) result.push(`</${listType}>`);
                result.push('<ul class="list-disc list-inside ml-2 my-1">');
                inList = true;
                listType = 'ul';
            }
            line = line.replace(/^-\s+(.+)/, '<li>$1</li>');
        }
        // 有序列表 1. 2. 3.
        else if (/^\d+\.\s+(.+)/.test(line)) {
            if (!inList || listType !== 'ol') {
                if (inList) result.push(`</${listType}>`);
                result.push('<ol class="list-decimal list-inside ml-2 my-1">');
                inList = true;
                listType = 'ol';
            }
            line = line.replace(/^\d+\.\s+(.+)/, '<li>$1</li>');
        }
        // 非列表行
        else {
            if (inList) {
                result.push(`</${listType}>`);
                inList = false;
                listType = '';
            }
        }

        // 行内格式（非标题行）
        if (!/^<(h[1-6]|ul|ol|li)/.test(line)) {
            // 加粗 **text**
            line = line.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
            // 斜体 *text* 或 _text_
            line = line.replace(/\*([^*]+)\*/g, '<em>$1</em>');
            line = line.replace(/_([^_]+)_/g, '<em>$1</em>');
            // 删除线 ~~text~~
            line = line.replace(/~~([^~]+)~~/g, '<s>$1</s>');
            // 行内代码 `code`
            line = line.replace(/`([^`]+)`/g, '<code class="bg-gray-200 dark:bg-gray-700 px-1 rounded text-sm">$1</code>');
            // 链接 [text](url)
            line = line.replace(/\[([^\]]+)\]\(([^)]+)\)/g, function(match, text, url) {
                return '<a href="' + sanitizeUrl(url) + '" class="text-blue-500 hover:underline" target="_blank">' + text + '</a>';
            });
        }

        result.push(line);
    }

    // 关闭未结束的列表
    if (inList) {
        result.push(`</${listType}>`);
    }

    // 合并结果，处理换行
    html = result.join('\n');

    // 将单独的换行转为 <br>（不在块级元素内的）
    html = html.replace(/\n/g, '<br>');

    // 清理多余的 br
    html = html.replace(/<br>\s*<(h[1-6]|ul|ol|li|\/ul|\/ol)/gi, '<$1');
    html = html.replace(/(<\/h[1-6]|<\/ul|<\/ol|<\/li|<\/div|<\/p)>\s*<br>/gi, '$1>');

    return html;
}

async function openWelcomeModal() {
    const modal = document.getElementById('welcome-modal');
    const hiddenTextarea = document.getElementById('welcome_message');

    try {
        await ensureQuillAssets();
    } catch (e) {
        showSettingsToast('编辑器加载失败，请检查网络后重试', 'error');
        return;
    }

    // 初始化 Quill 编辑器
    if (!initWelcomeQuill()) return;

    modal.classList.remove('hidden');
    modal.classList.add('flex');

    // 加载已有内容
    const content = hiddenTextarea.value || '';
    if (content) {
        welcomeQuill.root.innerHTML = content;
    } else {
        welcomeQuill.setText('');
    }
}

function closeWelcomeModal() {
    const modal = document.getElementById('welcome-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

function saveWelcomeMessage() {
    const hiddenTextarea = document.getElementById('welcome_message');

    // 从 Quill 编辑器获取 HTML 内容
    if (welcomeQuill) {
        hiddenTextarea.value = welcomeQuill.root.innerHTML;
    }

    // 更新预览
    updateWelcomePreview();

    closeWelcomeModal();
    showSettingsToast('欢迎语已保存，请点击顶部"保存配置"按钮生效', 'success');
}

function updateWelcomePreview() {
    const hiddenTextarea = document.getElementById('welcome_message');
    const previewDiv = document.getElementById('welcome-preview');
    let content = hiddenTextarea.value || '';

    if (!content.trim()) {
        previewDiv.innerHTML = '<span class="text-gray-400 italic">点击"编辑"设置欢迎语...</span>';
        return;
    }

    // 直接显示 HTML 内容（Quill 编辑器保存的是 HTML）
    previewDiv.innerHTML = content;
}

document.getElementById('webhook_token')?.addEventListener('input', () => updateWebhookPreview());

// 🔥 重命名为 showSettingsToast，避免被 layout.html 的全局 showToast 覆盖
function showSettingsToast(msg, type = 'success') {
    const toast = document.getElementById('settings-toast');
    const toastMsg = document.getElementById('settings-toast-msg');
    if (!toast || !toastMsg) return;
    toastMsg.textContent = msg;

    toast.className = toast.className.replace(/bg-white.*?border-\w+-300 text-\w+-600/g, '');
    toast.classList.remove(
        'border-green-200', 'text-green-600', 'dark:text-green-400',
        'border-red-200', 'text-red-600', 'dark:text-red-400',
        'border-sky-200', 'text-sky-600', 'dark:text-sky-400'
    );

    if (type === 'success') {
        toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-green-200', 'text-green-600', 'dark:border-white/10', 'dark:text-green-400');
    } else if (type === 'info') {
        toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-sky-200', 'text-sky-600', 'dark:border-white/10', 'dark:text-sky-400');
    } else {
        toast.classList.add('bg-white/95', 'dark:bg-[#2C2C2E]/95', 'border-red-200', 'text-red-600', 'dark:border-white/10', 'dark:text-red-400');
    }

    toast.classList.remove('-translate-y-20', 'opacity-0');
    toast.classList.add('translate-y-0', 'opacity-100');
    setTimeout(() => {
        toast.classList.remove('translate-y-0', 'opacity-100');
        toast.classList.add('-translate-y-20', 'opacity-0');
    }, 3000);
}

async function saveSettings() {
    // 🔒 安全：构建 data 时检查敏感字段是否禁用
    function getSensitiveValue(id) {
        const el = document.getElementById(id);
        if (!el) return '';
        // 如果输入框被禁用（环境变量控制），不发送值
        if (el.disabled) return '****';  // 发送脱敏标记，告诉后端不要更新
        return el.value;
    }

    const data = {
        server_type: document.querySelector('input[name="server_type"]:checked')?.value || 'emby',
        emby_host: document.getElementById('emby_host').value,
        emby_api_key: getSensitiveValue('emby_api_key'),
        tmdb_api_key: getSensitiveValue('tmdb_api_key'),
        proxy_url: document.getElementById('proxy_url').value,
        webhook_token: getSensitiveValue('webhook_token'),
        hidden_users: hiddenUsers,
        emby_public_url: document.getElementById('emby_public_url').value,
        welcome_message: document.getElementById('welcome_message').value,
        client_download_url: document.getElementById('client_download_url').value,
        moviepilot_url: document.getElementById('moviepilot_url').value,
        moviepilot_token: getSensitiveValue('moviepilot_token'),
        pulse_url: document.getElementById('pulse_url').value,
        user_portal_url: document.getElementById('user_portal_url').value,
        register_redirect_to_community: document.getElementById('register_redirect_to_community').checked ? 'true' : 'false',
        playback_data_mode: document.querySelector('input[name="playback_data_mode"]:checked')?.value || 'sqlite'
    };

    const notifyUserLoginEl = document.getElementById('notify_user_login');
    if (notifyUserLoginEl) data.notify_user_login = notifyUserLoginEl.checked;
    const notifyItemDeletedEl = document.getElementById('notify_item_deleted');
    if (notifyItemDeletedEl) data.notify_item_deleted = notifyItemDeletedEl.checked;

    const btnBtn = document.getElementById('top-save-btn');
    const textSpan = document.getElementById('save-btn-text');
    const icon = btnBtn.querySelector('i');

    icon.className = "fa-solid fa-spinner fa-spin";
    textSpan.textContent = "保存中...";
    btnBtn.disabled = true;

    try {
        const res = await fetch('/api/settings', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify(data)
        });
        const json = await res.json();

        if (json.status === 'success') {
            icon.className = "fa-solid fa-check";
            textSpan.textContent = "保存成功";
            btnBtn.classList.replace('bg-brand-500', 'bg-emerald-500');
            btnBtn.classList.replace('hover:bg-brand-600', 'hover:bg-emerald-600');
            showSettingsToast('设置保存成功', 'success');
            ApiCache.invalidate('/api/settings');
            ApiCache.invalidate('/api/auth/settings');
            syncMediaServerAuthLabels(data.server_type);
            const rawWebhookToken = String(data.webhook_token || '').trim();
            if (rawWebhookToken && !rawWebhookToken.startsWith('****')) {
                const pendingTip = document.getElementById('webhook-token-pending-tip');
                if (pendingTip) pendingTip.classList.add('hidden');
                const whInput = document.getElementById('webhook_token');
                if (whInput && !whInput.disabled) {
                    whInput.value = '****';
                    whInput.type = 'password';
                    const whIcon = document.getElementById('icon-webhook_token');
                    if (whIcon) {
                        whIcon.classList.remove('fa-eye-slash');
                        whIcon.classList.add('fa-eye');
                    }
                }
                updateWebhookStatusBadge({ webhook_token_configured: true, webhook_token_readonly: false });
                loadSettings();
            }
            // 浮动按钮反馈
            const fb = document.getElementById('floating-save-btn');
            if (fb) { fb.querySelector('i').className = 'fa-solid fa-check text-[15px]'; fb.classList.replace('bg-brand-500', 'bg-emerald-500'); fb.classList.replace('hover:bg-brand-600', 'hover:bg-emerald-600'); }

            setTimeout(() => {
                icon.className = "fa-solid fa-floppy-disk";
                textSpan.textContent = "保存配置";
                btnBtn.classList.replace('bg-emerald-500', 'bg-brand-500');
                btnBtn.classList.replace('hover:bg-emerald-600', 'hover:bg-brand-600');
                btnBtn.disabled = false;
                if (fb) { fb.querySelector('i').className = 'fa-solid fa-floppy-disk text-[15px]'; fb.classList.replace('bg-emerald-500', 'bg-brand-500'); fb.classList.replace('hover:bg-emerald-600', 'hover:bg-brand-600'); }
            }, 1500);
        } else {
            showSettingsToast(json.message || '保存失败，请检查配置', 'error');
            icon.className = "fa-solid fa-floppy-disk";
            textSpan.textContent = "保存配置";
            btnBtn.disabled = false;
            const fb = document.getElementById('floating-save-btn');
            if (fb) { fb.querySelector('i').className = 'fa-solid fa-floppy-disk text-[15px]'; fb.classList.remove('bg-emerald-500', 'hover:bg-emerald-600'); fb.classList.add('bg-brand-500', 'hover:bg-brand-600'); }
        }

    } catch(e) {
        showSettingsToast("网络请求失败", 'error');
        icon.className = "fa-solid fa-floppy-disk";
        textSpan.textContent = "保存配置";
        btnBtn.disabled = false;
        const fb = document.getElementById('floating-save-btn');
        if (fb) { fb.querySelector('i').className = 'fa-solid fa-floppy-disk text-[15px]'; fb.classList.remove('bg-emerald-500', 'hover:bg-emerald-600'); fb.classList.add('bg-brand-500', 'hover:bg-brand-600'); }
    }
}

function toggleShow(id) {
    const input = document.getElementById(id);
    if (!input || input.disabled) return;
    const icon = document.getElementById('icon-' + id);
    if (input.type === 'password') {
        input.type = 'text';
        if (icon) {
            icon.classList.remove('fa-eye');
            icon.classList.add('fa-eye-slash');
        }
    } else {
        input.type = 'password';
        if (icon) {
            icon.classList.remove('fa-eye-slash');
            icon.classList.add('fa-eye');
        }
    }
}

async function testMPConnection(btn) {
    const mpUrl = document.getElementById('moviepilot_url').value;
    const mpToken = document.getElementById('moviepilot_token').value;
    if (!mpUrl || !mpToken) { showSettingsToast('请先填写 MoviePilot 信息', 'error'); return; }

    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 测试中...';
    btn.disabled = true;

    try {
        const res = await fetch('/api/settings/test_mp', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ mp_url: mpUrl, mp_token: mpToken })
        });
        const data = await res.json();
        showSettingsToast(data.message, data.status === 'success' ? 'success' : 'error');
    } catch (e) {
        showSettingsToast('请求失败', 'error');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

async function runHealthCheck(btn) {
    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 全库体检中...';
    btn.disabled = true;

    try {
        openCheckModal();
        const listContainer = document.getElementById('check-items-list');
        const fixSection = document.getElementById('fix-section');
        const healthySection = document.getElementById('healthy-section');

        const items = [
            { id: 'playback', name: '播放活动引擎', keys: ['播放活动'] },
            { id: 'users', name: '用户数据中心', keys: ['用户元数据'] },
            { id: 'invites', name: '邀请码与权限', keys: ['邀请码'] },
            { id: 'calendar', name: '追剧日历缓存', keys: ['追剧日历'] },
            { id: 'requests', name: '求片心愿系统', keys: ['求片'] },
            { id: 'ignores', name: '洗版隔离组件', keys: ['盘点忽略'] },
            { id: 'gaps', name: '缺集扫描组件', keys: ['缺集记录'] }
        ];

        listContainer.innerHTML = items.map(item => `
            <div class="flex items-center justify-between p-3.5 bg-gray-50 dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5 shadow-sm">
                <span class="text-[12px] font-bold text-gray-700 dark:text-gray-300 flex items-center gap-2"><i class="fa-solid fa-database text-gray-400"></i> ${item.name}</span>
                <i class="fa-solid fa-circle-notch fa-spin text-indigo-500 text-sm" id="check-icon-${item.id}"></i>
            </div>
        `).join('');

        const checkRes = await fetch('/api/settings/fix_db', { method: 'POST' });
        const checkJson = await checkRes.json();
        const msg = checkJson.message || "";

        let anyFixed = false;

        setTimeout(() => {
            items.forEach(item => {
                const wasFixed = item.keys.some(k => msg.includes(k));
                if (wasFixed) anyFixed = true;

                document.getElementById(`check-icon-${item.id}`).outerHTML = wasFixed
                    ? '<span class="text-[10px] bg-orange-100 dark:bg-orange-500/20 text-orange-600 dark:text-orange-400 px-2 py-0.5 rounded font-black border border-orange-200 dark:border-orange-500/30 shadow-sm">已自动修复</span>'
                    : '<i class="fa-solid fa-circle-check text-emerald-500 text-lg shadow-sm rounded-full"></i>';
            });

            if (anyFixed) {
                fixSection.classList.remove('hidden');
                healthySection.classList.add('hidden');
            } else {
                fixSection.classList.add('hidden');
                healthySection.classList.remove('hidden');
            }
        }, 1200);

    } catch (e) {
        showSettingsToast('体检异常', 'error');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

function openCheckModal() {
    const m = document.getElementById('check-modal');
    const c = document.getElementById('modal-container');
    m.classList.remove('hidden'); m.classList.add('flex');
    setTimeout(() => { c.classList.remove('scale-95', 'opacity-0'); c.classList.add('scale-100', 'opacity-100'); }, 10);
}

function closeCheckModal() {
    const m = document.getElementById('check-modal');
    const c = document.getElementById('modal-container');
    c.classList.add('scale-95', 'opacity-0'); c.classList.remove('scale-100', 'opacity-100');
    setTimeout(() => { m.classList.add('hidden'); m.classList.remove('flex'); }, 300);
}

// ==================== 🔥 TMDB & 代理测试 ====================

async function testTmdbConnection(btn) {
    const apiKey = document.getElementById('tmdb_api_key').value;
    if (!apiKey) {
        showSettingsToast('请先填写 TMDB API Key', 'error');
        return;
    }

    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 测试中...';
    btn.disabled = true;

    try {
        const res = await fetch('/api/settings/test_tmdb', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ api_key: apiKey })
        });
        const data = await res.json();
        showSettingsToast(data.message, data.status === 'success' ? 'success' : 'error');
    } catch (e) {
        showSettingsToast('测试失败: 网络错误', 'error');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

async function testProxyConnection(btn) {
    const proxyUrl = document.getElementById('proxy_url').value;
    if (!proxyUrl) {
        showSettingsToast('请先填写代理地址', 'error');
        return;
    }

    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 测试中...';
    btn.disabled = true;

    try {
        const res = await fetch('/api/settings/test_proxy', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ proxy_url: proxyUrl })
        });
        const data = await res.json();
        showSettingsToast(data.message, data.status === 'success' ? 'success' : 'error');
    } catch (e) {
        showSettingsToast('测试失败: 网络错误', 'error');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

// ==================== 🔥 数据库管理中心 ====================

// 页面空闲时检测数据库状态，避免与核心设置请求争用首屏资源
document.addEventListener('DOMContentLoaded', function() {
    if ('requestIdleCallback' in window) {
        requestIdleCallback(() => loadDbStatus(false), { timeout: 1500 });
    } else {
        setTimeout(() => loadDbStatus(false), 350);
    }
});

function formatDbEntryHtml(primary, compat) {
    const exists = primary ? Boolean(primary.configured) : Boolean(compat && compat.exists);
    if (!exists) {
        return '<span class="dbwh-val-warn"><i class="fa-solid fa-circle-minus"></i> 未配置</span>';
    }
    const healthy = primary ? Boolean(primary.healthy) : Boolean(compat && compat.healthy);
    const sizeMB = (compat && typeof compat.size_mb === 'number')
        ? compat.size_mb
        : (primary && typeof primary.file_size_bytes === 'number' ? (primary.file_size_bytes / 1048576) : 0);
    const journalMode = String((primary && primary.journal_mode) || (compat && compat.journal_mode) || '').trim();
    const journalTag = journalMode ? ` <span class="dbwh-tag">${escapeHtml(journalMode.toUpperCase())}</span>` : '';
    if (healthy) {
        return `<span class="dbwh-val-ok"><i class="fa-solid fa-circle-check"></i> 正常</span><span class="dbwh-sep">·</span><span class="dbwh-num">${sizeMB.toFixed(2)} MB</span>${journalTag}`;
    }
    const errText = (primary && primary.error) || (compat && compat.error) || (primary && primary.quick_check) || (compat && compat.quick_check) || '异常';
    return `<span class="dbwh-val-err"><i class="fa-solid fa-circle-xmark"></i> ${escapeHtml(errText)}</span>`;
}

async function loadDbStatus(forceRefresh = false) {
    const isForce = forceRefresh === true;
    const refreshBtn = document.getElementById('db-status-refresh-btn');
    const refreshIcon = refreshBtn && refreshBtn.querySelector ? refreshBtn.querySelector('i') : null;
    if (refreshIcon) refreshIcon.classList.add('fa-spin');
    try {
        let res;
        if (isForce) {
            if (typeof ApiCache !== 'undefined' && ApiCache && typeof ApiCache.invalidate === 'function') {
                ApiCache.invalidate('/api/db/health');
            }
            res = await fetch('/api/db/health', { cache: 'no-store' });
        } else {
            res = await ApiCache.fetch('/api/db/health');
        }
        if (!res || !res.ok) {
            throw new Error(`HTTP ${res ? res.status : 'unknown'}`);
        }
        const data = await res.json();

        const systemDbEl = document.getElementById('db-status-system');
        if (systemDbEl) {
            systemDbEl.innerHTML = formatDbEntryHtml(data.mediahub || null, data.system_db || null);
        }

        const playbackDbEl = document.getElementById('db-status-playback');
        if (playbackDbEl) {
            playbackDbEl.innerHTML = formatDbEntryHtml(data.telemetry || null, data.telemetry_db || null);
        }

        const tablesEl = document.getElementById('db-status-tables');
        if (tablesEl) {
            const tc = data.table_check || null;
            const mhTables = Number(data.mediahub?.table_count ?? data.system_db?.table_count ?? 0);
            const telTables = Number(data.telemetry?.table_count ?? data.telemetry_db?.table_count ?? 0);
            const totalTables = (tc && typeof tc.total_tables === 'number') ? tc.total_tables : (mhTables + telTables);
            const missingCount = Array.isArray(tc?.missing_tables) ? tc.missing_tables.length : 0;
            const qcText = String(data.mediahub?.quick_check || data.system_db?.quick_check || 'ok').trim() || 'ok';
            const overallHealthy = typeof data.healthy === 'boolean' ? data.healthy : (tc ? Boolean(tc.healthy) : true);

            if (missingCount > 0) {
                tablesEl.innerHTML = `<span class="dbwh-val-warn"><i class="fa-solid fa-triangle-exclamation"></i> 缺 ${missingCount} 张表</span>`;
            } else if (overallHealthy) {
                tablesEl.innerHTML = `<span class="dbwh-val-ok"><i class="fa-solid fa-circle-check"></i> ${totalTables} 张表</span><span class="dbwh-sep">·</span><span class="dbwh-num">quick_check=${escapeHtml(qcText)}</span>`;
            } else {
                const errHint = data.mediahub?.error || data.telemetry?.error || qcText;
                tablesEl.innerHTML = `<span class="dbwh-val-err"><i class="fa-solid fa-circle-xmark"></i> 异常 (${escapeHtml(errHint)})</span>`;
            }
        }
        if (typeof window !== 'undefined' && window && window.SettingsTabs && window.SettingsTabs.state) {
            window.SettingsTabs.state.dbStatusLoaded = true;
        }
    } catch (e) {
        console.error('获取数据库状态失败', e);
        const errHtml = `<span class="dbwh-val-err"><i class="fa-solid fa-circle-xmark"></i> 检测失败</span>`;
        const systemDbEl = document.getElementById('db-status-system');
        if (systemDbEl) systemDbEl.innerHTML = errHtml;
        const playbackDbEl = document.getElementById('db-status-playback');
        if (playbackDbEl) playbackDbEl.innerHTML = errHtml;
        const tablesEl = document.getElementById('db-status-tables');
        if (tablesEl) tablesEl.innerHTML = errHtml;
    } finally {
        if (refreshIcon) refreshIcon.classList.remove('fa-spin');
    }
}

async function runDbCheck(btn) {
    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 检测中...';
    btn.disabled = true;

    try {
        // 显示扫描过程
        showDbScanProgress();

        const res = await fetch('/api/db/deep_check');
        const data = await res.json();

        // 更新扫描过程并显示结果
        updateDbScanProgress(data);
    } catch (e) {
        showSettingsToast('检测失败: ' + e.message, 'error');
        closeDbModal('db-scan-modal');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

function showDbScanProgress() {
    const modal = document.getElementById('db-scan-modal');
    const container = document.getElementById('db-scan-container');

    container.innerHTML = `
        <div class="space-y-4">
            <div class="scan-step" id="scan-step-0">
                <div class="flex items-center gap-3">
                    <div class="w-6 h-6 rounded-full bg-blue-100 dark:bg-blue-900/30 flex items-center justify-center">
                        <i class="fa-solid fa-spinner animate-spin text-blue-500 text-xs"></i>
                    </div>
                    <span class="text-gray-600 dark:text-gray-300">正在检查数据库文件...</span>
                </div>
            </div>
            <div class="scan-step" id="scan-step-1">
                <div class="flex items-center gap-3 opacity-50">
                    <div class="w-6 h-6 rounded-full bg-gray-100 dark:bg-gray-800 flex items-center justify-center">
                        <i class="fa-solid fa-circle text-gray-300 text-[6px]"></i>
                    </div>
                    <span class="text-gray-400">连接数据库</span>
                </div>
            </div>
            <div class="scan-step" id="scan-step-2">
                <div class="flex items-center gap-3 opacity-50">
                    <div class="w-6 h-6 rounded-full bg-gray-100 dark:bg-gray-800 flex items-center justify-center">
                        <i class="fa-solid fa-circle text-gray-300 text-[6px]"></i>
                    </div>
                    <span class="text-gray-400">扫描系统表结构</span>
                </div>
            </div>
            <div class="scan-step" id="scan-step-3">
                <div class="flex items-center gap-3 opacity-50">
                    <div class="w-6 h-6 rounded-full bg-gray-100 dark:bg-gray-800 flex items-center justify-center">
                        <i class="fa-solid fa-circle text-gray-300 text-[6px]"></i>
                    </div>
                    <span class="text-gray-400">检测表字段完整性</span>
                </div>
            </div>
        </div>
    `;

    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

function updateDbScanProgress(data) {
    const scanLog = data.system_db?.scan_log || [];

    scanLog.forEach((step, index) => {
        const stepEl = document.getElementById(`scan-step-${index}`);
        if (!stepEl) return;

        const iconContainer = stepEl.querySelector('.w-6');
        const textSpan = stepEl.querySelector('span');

        if (step.status === 'success') {
            stepEl.classList.remove('opacity-50');
            iconContainer.className = 'w-6 h-6 rounded-full bg-emerald-100 dark:bg-emerald-900/30 flex items-center justify-center';
            iconContainer.innerHTML = '<i class="fa-solid fa-check text-emerald-500 text-xs"></i>';
            textSpan.className = 'text-gray-700 dark:text-gray-200';
            textSpan.textContent = step.message;
        } else if (step.status === 'error') {
            stepEl.classList.remove('opacity-50');
            iconContainer.className = 'w-6 h-6 rounded-full bg-red-100 dark:bg-red-900/30 flex items-center justify-center';
            iconContainer.innerHTML = '<i class="fa-solid fa-xmark text-red-500 text-xs"></i>';
            textSpan.className = 'text-red-600 dark:text-red-400';
            textSpan.textContent = step.message;
        } else if (step.status === 'running') {
            stepEl.classList.remove('opacity-50');
            iconContainer.className = 'w-6 h-6 rounded-full bg-blue-100 dark:bg-blue-900/30 flex items-center justify-center';
            iconContainer.innerHTML = '<i class="fa-solid fa-spinner animate-spin text-blue-500 text-xs"></i>';
            textSpan.className = 'text-blue-600 dark:text-blue-400';
            textSpan.textContent = step.message;
        }
    });

    // 添加完成提示
    if (data.is_healthy) {
        const summary = data.summary || {};
        document.getElementById('db-scan-container').insertAdjacentHTML('beforeend', `
            <div class="mt-6 p-4 bg-emerald-50 dark:bg-emerald-900/20 rounded-xl border border-emerald-200 dark:border-emerald-800/30">
                <div class="flex items-center gap-2 text-emerald-600 dark:text-emerald-400 font-bold">
                    <i class="fa-solid fa-check-circle"></i>
                    <span>数据库健康</span>
                </div>
                <p class="text-[13px] text-emerald-600/70 dark:text-emerald-400/70 mt-1">
                    共 ${summary.total_tables || 0} 张表，全部完整
                </p>
            </div>
            <div class="mt-4 flex justify-end">
                <button onclick="closeDbModal('db-scan-modal')" class="px-4 py-2.5 bg-gray-100 dark:bg-[#2C2C2E] text-gray-700 dark:text-gray-300 rounded-xl text-[13px] font-bold hover:bg-gray-200 dark:hover:bg-[#3A3A3C] transition">
                    关闭
                </button>
            </div>
        `);
    } else {
        const summary = data.summary || {};
        const issues = Array.isArray(summary.issues) ? summary.issues.filter(Boolean) : [];
        const issuesHtml = issues.length > 0
            ? `<ul class="mt-2 space-y-1 text-[12px] text-amber-700 dark:text-amber-300 list-disc list-inside">${issues.map(item => `<li>${escapeHtml(item)}</li>`).join('')}</ul>`
            : '';
        document.getElementById('db-scan-container').insertAdjacentHTML('beforeend', `
            <div class="mt-6 p-4 bg-amber-50 dark:bg-amber-900/20 rounded-xl border border-amber-200 dark:border-amber-800/30">
                <div class="flex items-center gap-2 text-amber-600 dark:text-amber-400 font-bold">
                    <i class="fa-solid fa-triangle-exclamation"></i>
                    <span>发现问题</span>
                </div>
                <p class="text-[13px] text-amber-600/70 dark:text-amber-400/70 mt-1">
                    缺失 ${summary.missing_tables || 0} 张表，${summary.missing_columns || 0} 个字段
                </p>
                ${issuesHtml}
            </div>
            <div class="mt-4 flex gap-2">
                <button onclick="runDbRepairFromScan(this)" class="flex-1 px-4 py-2.5 bg-amber-500 hover:bg-amber-600 text-white rounded-xl text-[13px] font-bold transition-colors">
                    <i class="fa-solid fa-wrench mr-2"></i>一键修复
                </button>
                <button onclick="closeDbModal('db-scan-modal')" class="px-4 py-2.5 bg-gray-100 dark:bg-[#2C2C2E] text-gray-700 dark:text-gray-300 rounded-xl text-[13px] font-bold hover:bg-gray-200 dark:hover:bg-[#3A3A3C] transition">
                    关闭
                </button>
            </div>
        `);
    }
}

async function dbMaintenanceFetch(url, options) {
    const region = document.createElement('div');
    region.className = 'fixed left-1/2 top-24 -translate-x-1/2 z-[99999] rounded-2xl bg-white dark:bg-[#2C2C2E] border border-indigo-100 dark:border-white/10 shadow-xl px-5 py-3 text-sm text-indigo-600 dark:text-indigo-300';
    region.setAttribute('role', 'status');
    region.setAttribute('aria-live', 'polite');
    region.textContent = '正在准备数据库维护…';
    document.body.appendChild(region);
    let stopped = false;
    let timer;
    const poll = async () => {
        try {
            const response = await fetch('/api/db/maintenance/status', { cache: 'no-store' });
            const result = await response.json();
            if (!stopped && result.data?.stage) region.textContent = result.data.stage;
        } catch (_) { /* The operation response remains authoritative. */ }
        if (!stopped) timer = setTimeout(poll, 1200);
    };
    timer = setTimeout(poll, 600);
    try {
        return await fetch(url, options);
    } finally {
        stopped = true;
        clearTimeout(timer);
        region.remove();
    }
}

async function runDbRepairFromScan(el) {
    try {
        const btn = el || event.target;
        const originalHtml = btn.innerHTML;
        btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin mr-2"></i>修复中...';
        btn.disabled = true;

        const res = await dbMaintenanceFetch('/api/db/repair', { method: 'POST' });
        const data = await res.json();

        if (data.success) {
            // 更新扫描结果
            const container = document.getElementById('db-scan-container');
            container.insertAdjacentHTML('beforeend', `
                <div class="mt-4 p-3 bg-emerald-50 dark:bg-emerald-900/20 rounded-xl border border-emerald-200 dark:border-emerald-800/30">
                    <p class="text-emerald-600 dark:text-emerald-400 text-[13px] font-bold">
                        <i class="fa-solid fa-check-circle mr-2"></i>${escapeHtml(data.message || '修复完成')}
                    </p>
                    ${data.created_tables?.length ? `<p class="text-[11px] text-emerald-500 mt-1">已创建表: ${escapeHtml(data.created_tables.join(', '))}</p>` : ''}
                </div>
            `);

            // 刷新状态
            loadDbStatus();
        } else {
            showSettingsToast('修复失败: ' + (data.errors || []).join(', '), 'error');
        }
    } catch (e) {
        showSettingsToast('修复失败: ' + e.message, 'error');
    }
}

function showDbCheckModal(data) {
    const modal = document.getElementById('db-check-modal');
    const container = document.getElementById('db-check-container');

    let tableHtml = '';
    const tableDetails = data.table_details || {};
    const missingTables = data.missing_tables || [];
    const missingAlters = data.missing_alters || {};

    for (const [tableName, info] of Object.entries(tableDetails)) {
        const isMissing = missingTables.includes(tableName);
        const icon = isMissing
            ? '<span class="text-red-500">❌</span>'
            : '<span class="text-emerald-500">✅</span>';
        const rowClass = isMissing ? 'bg-red-50 dark:bg-red-900/10' : '';
        const rowCount = info.rows || 0;

        tableHtml += `
            <div class="flex items-center justify-between p-2.5 ${rowClass} rounded-lg text-[12px]">
                <span class="flex items-center gap-2">
                    ${icon}
                    <span class="font-mono text-gray-700 dark:text-gray-300">${escapeHtml(tableName)}</span>
                </span>
                <span class="text-gray-400">${rowCount} 行</span>
            </div>
        `;
    }

    let warningHtml = '';
    if (!data.is_healthy) {
        warningHtml = `
            <div class="bg-amber-50 dark:bg-amber-900/20 p-4 rounded-xl border border-amber-200 dark:border-amber-800/30 mb-4">
                <p class="text-[12px] text-amber-700 dark:text-amber-400 font-bold">
                    <i class="fa-solid fa-triangle-exclamation mr-2"></i>
                    检测到 ${missingTables.length} 张缺失表，${Object.keys(missingAlters).length} 个缺失字段
                </p>
            </div>
        `;
    }

    container.innerHTML = `
        ${warningHtml}
        <div class="max-h-[400px] overflow-y-auto space-y-1.5 mac-scrollbar">
            ${tableHtml}
        </div>
        <div class="mt-4 pt-4 border-t border-gray-100 dark:border-white/5 flex justify-end gap-3">
            <button onclick="closeDbModal('db-check-modal')" class="px-5 py-2.5 bg-gray-100 dark:bg-[#2C2C2E] text-gray-700 dark:text-gray-300 rounded-xl text-[12px] font-bold hover:bg-gray-200 dark:hover:bg-[#3A3A3C] transition">
                关闭
            </button>
            ${!data.is_healthy ? `
                <button onclick="runDbRepairFromModal()" class="px-5 py-2.5 bg-emerald-500 text-white rounded-xl text-[12px] font-bold hover:bg-emerald-600 transition">
                    <i class="fa-solid fa-wrench mr-1"></i> 立即修复
                </button>
            ` : ''}
        </div>
    `;

    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

async function runDbRepair(btn) {
    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 修复中...';
    btn.disabled = true;

    try {
        const res = await dbMaintenanceFetch('/api/db/repair', { method: 'POST' });
        const data = await res.json();

        if (data.success) {
            const msg = data.message || '修复完成';
            showSettingsToast(msg, 'success');
        } else {
            showSettingsToast('修复失败: ' + (data.errors || []).join(', '), 'error');
        }

        // 刷新状态
        loadDbStatus();
    } catch (e) {
        showSettingsToast('修复失败: ' + e.message, 'error');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

async function runDbRepairFromModal() {
    try {
        const res = await dbMaintenanceFetch('/api/db/repair', { method: 'POST' });
        const data = await res.json();

        if (data.success) {
            showSettingsToast(data.message || '修复完成', 'success');
            closeDbModal('db-check-modal');
            loadDbStatus();
        } else {
            showSettingsToast('修复失败', 'error');
        }
    } catch (e) {
        showSettingsToast('修复失败: ' + e.message, 'error');
    }
}

async function runDbBackup(btn) {
    const originalHtml = btn ? btn.innerHTML : '';
    if (btn) {
        btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 备份中...';
        btn.disabled = true;
    }

    try {
        const res = await fetch('/api/db/backup', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ db: 'all' })
        });
        const data = await res.json();

        if (res.ok && (data.success || data.status === 'success')) {
            const list = Array.isArray(data.items)
                ? data.items
                : (Array.isArray(data.backups) ? data.backups : []);
            const names = list.map(b => b && b.filename).filter(Boolean).join(', ');
            const totalMB = list.reduce((sum, b) => {
                if (!b) return sum;
                const mb = typeof b.size_mb === 'number' ? b.size_mb : (Number(b.size_bytes || 0) / 1048576);
                return sum + mb;
            }, 0);
            const summary = names ? `${names} (共 ${totalMB.toFixed(2)} MB)` : '已完成备份';
            showSettingsToast('备份成功: ' + summary, 'success');
        } else {
            showSettingsToast('备份失败: ' + (data.message || data.error || ('HTTP ' + res.status)), 'error');
        }
    } catch (e) {
        showSettingsToast('备份失败: ' + e.message, 'error');
    } finally {
        if (btn) {
            btn.innerHTML = originalHtml;
            btn.disabled = false;
        }
    }
}

function openMigrationModal() {
    const modal = document.getElementById('db-migration-modal');

    // 检查可迁移的数据
    fetch('/api/db/migration/check')
        .then(res => res.json())
        .then(data => {
            const container = document.getElementById('migration-tables');

            if (!data.old_db_exists) {
                container.innerHTML = `
                    <div class="bg-gray-50 dark:bg-[#2C2C2E] p-4 rounded-xl text-center">
                        <p class="text-gray-500 dark:text-gray-400 text-[13px]">
                            <i class="fa-solid fa-database mr-2"></i>
                            未检测到旧数据库，无需迁移
                        </p>
                    </div>
                `;
                return;
            }

            const tables = data.migratable_tables || {};
            if (Object.keys(tables).length === 0) {
                container.innerHTML = `
                    <div class="bg-emerald-50 dark:bg-emerald-900/20 p-4 rounded-xl text-center">
                        <p class="text-emerald-600 dark:text-emerald-400 text-[13px]">
                            <i class="fa-solid fa-check-circle mr-2"></i>
                            旧数据库中无系统表数据，无需迁移
                        </p>
                    </div>
                `;
                return;
            }

            let tableHtml = '';
            for (const [tableName, info] of Object.entries(tables)) {
                tableHtml += `
                    <label class="flex items-center justify-between p-3 bg-gray-50 dark:bg-[#2C2C2E] rounded-xl cursor-pointer hover:bg-gray-100 dark:hover:bg-[#3A3A3C] transition">
                        <div class="flex items-center gap-3">
                            <input type="checkbox" class="migration-table-check" value="${escapeHtml(tableName)}" checked>
                            <span class="font-mono text-[12px] text-gray-700 dark:text-gray-300">${escapeHtml(tableName)}</span>
                        </div>
                        <span class="text-[11px] text-gray-400">${info.rows} 行</span>
                    </label>
                `;
            }

            container.innerHTML = `
                <div class="bg-blue-50 dark:bg-blue-900/20 p-3 rounded-xl mb-4">
                    <p class="text-[12px] text-blue-700 dark:text-blue-400">
                        <i class="fa-solid fa-info-circle mr-1"></i>
                        检测到旧数据库中有 ${Object.keys(tables).length} 张系统表可迁移，共 ${data.total_rows} 条记录
                    </p>
                </div>
                <div class="space-y-2 max-h-[250px] overflow-y-auto mac-scrollbar">
                    ${tableHtml}
                </div>
            `;
        })
        .catch(e => {
            container.innerHTML = `<p class="text-red-500 text-[12px]">检测失败: ${escapeHtml(e.message)}</p>`;
        });

    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

async function confirmOverwriteMigration(el) {
    const accepted = await window.showConfirm({
        type: 'danger',
        title: '强制覆盖迁移',
        message: '目标数据库相关表会先被清空，再重新导入当前数据。请确认已准备好可用备份。',
        confirmText: '确认覆盖'
    });
    if (accepted) await runMigration('overwrite', el);
}

async function runMigration(mode, el) {
    const btn = el || event.target;
    const originalHtml = btn.innerHTML;
    btn.innerHTML = '<i class="fa-solid fa-spinner animate-spin"></i> 迁移中...';
    btn.disabled = true;

    try {
        // 获取选中的表
        const checkedBoxes = document.querySelectorAll('.migration-table-check:checked');
        const tables = Array.from(checkedBoxes).map(cb => cb.value).join(',');

        const res = await dbMaintenanceFetch(`/api/db/migrate?mode=${mode}${tables ? '&tables=' + tables : ''}`, { method: 'POST' });
        const data = await res.json();

        if (data.success) {
            const migrated = Object.keys(data.migrated_tables || {}).length;
            showSettingsToast(`迁移完成: ${data.total_rows} 条记录`, 'success');
            closeDbModal('db-migration-modal');
            loadDbStatus();
        } else {
            showSettingsToast('迁移失败: ' + (data.error || (data.errors || []).join(', ') || '请查看服务器日志'), 'error');
        }
    } catch (e) {
        showSettingsToast('迁移失败: ' + e.message, 'error');
    } finally {
        btn.innerHTML = originalHtml;
        btn.disabled = false;
    }
}

function closeDbModal(modalId) {
    const modal = document.getElementById(modalId);
    modal.classList.add('hidden');
    modal.classList.remove('flex');
}

// 点击模态框背景关闭
document.addEventListener('click', function(e) {
    if (e.target.classList.contains('fixed') && e.target.classList.contains('inset-0') && e.target.id && e.target.id.includes('modal')) {
        closeDbModal(e.target.id);
    }
});

// ==================== 🔥 备份管理 ====================

async function openBackupManager() {
    const modal = document.getElementById('db-backup-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    await loadBackupList();
}

function formatBackupTimeCN(raw) {
    if (!raw) return '--';
    const d = new Date(raw);
    if (Number.isNaN(d.getTime())) return String(raw);
    try {
        return new Intl.DateTimeFormat('zh-CN', {
            timeZone: 'Asia/Shanghai',
            year: 'numeric',
            month: '2-digit',
            day: '2-digit',
            hour: '2-digit',
            minute: '2-digit',
            second: '2-digit',
            hour12: false
        }).format(d);
    } catch (_) {
        return String(raw);
    }
}

async function loadBackupList() {
    const container = document.getElementById('backup-list-container');
    container.innerHTML = '<div class="flex items-center justify-center py-8"><i class="fa-solid fa-spinner animate-spin text-2xl text-gray-400"></i></div>';

    try {
        const res = await fetch('/api/db/backups');
        if (!res.ok) {
            throw new Error(`HTTP ${res.status}`);
        }
        const data = await res.json();

        const dirEl = document.getElementById('backup-dir-path');
        if (dirEl) dirEl.textContent = data.backup_dir || 'data/backups';

        const backups = Array.isArray(data.items)
            ? data.items
            : (Array.isArray(data.backups) ? data.backups : []);

        if (backups.length === 0) {
            container.innerHTML = `
                <div class="bg-gray-50 dark:bg-[#2C2C2E] p-8 rounded-2xl text-center">
                    <i class="fa-solid fa-folder-open text-4xl text-gray-300 dark:text-gray-600 mb-3"></i>
                    <p class="text-gray-500 dark:text-gray-400 text-[13px]">暂无备份文件</p>
                    <p class="text-gray-400 dark:text-gray-500 text-[11px] mt-1">点击"数据备份"按钮创建备份</p>
                </div>
            `;
            return;
        }

        let listHtml = '<div class="space-y-2 max-h-[350px] overflow-y-auto mac-scrollbar">';
        backups.forEach(backup => {
            const rawDb = String(backup.database || '').toLowerCase();
            const isTelemetry = rawDb === 'telemetry' || (!rawDb && String(backup.filename || '').startsWith('telemetry'));
            const targetDb = isTelemetry ? 'telemetry' : 'mediahub';
            const dbType = isTelemetry ? '遥测库' : '系统主库';
            const badgeClass = isTelemetry
                ? 'bg-emerald-50 text-emerald-600 dark:bg-emerald-900/20 dark:text-emerald-400 border-emerald-200 dark:border-emerald-800/30'
                : 'bg-indigo-50 text-indigo-600 dark:bg-indigo-900/20 dark:text-indigo-400 border-indigo-200 dark:border-indigo-800/30';
            const sizeMB = typeof backup.size_mb === 'number'
                ? backup.size_mb
                : (Number(backup.size_bytes || 0) / 1048576);
            const timeStr = formatBackupTimeCN(backup.modified_at || backup.created_at);

            listHtml += `
                <div class="flex items-center justify-between p-3.5 bg-gray-50 dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5 hover:bg-gray-100 dark:hover:bg-[#3A3A3C] transition">
                    <div class="flex items-center gap-3 min-w-0 flex-1">
                        <div class="w-9 h-9 rounded-lg bg-amber-50 dark:bg-amber-900/20 flex items-center justify-center text-amber-500 shrink-0">
                            <i class="fa-solid fa-database text-sm"></i>
                        </div>
                        <div class="min-w-0 flex-1">
                            <p class="text-[12px] font-bold text-gray-800 dark:text-gray-200 truncate font-mono">${escapeHtml(backup.filename)}</p>
                            <div class="flex items-center gap-2 mt-1">
                                <span class="px-1.5 py-0.5 rounded text-[10px] font-bold ${badgeClass} border">${dbType}</span>
                                <span class="text-[11px] text-gray-400 dbwh-num">${sizeMB.toFixed(2)} MB</span>
                                <span class="text-[11px] text-gray-400 dbwh-num">${escapeHtml(timeStr)}</span>
                            </div>
                        </div>
                    </div>
                    <div class="flex items-center gap-2 shrink-0 ml-3">
                        <button onclick="restoreBackup(this.dataset.filename, this.dataset.database)" data-filename="${escapeHtml(backup.filename)}" data-database="${escapeHtml(targetDb)}" class="px-3 py-1.5 bg-rose-50 text-rose-600 hover:bg-rose-100 dark:bg-rose-900/20 dark:text-rose-400 dark:hover:bg-rose-900/40 rounded-lg text-[11px] font-bold transition border border-rose-100 dark:border-rose-800/30">
                            <i class="fa-solid fa-rotate-left mr-1"></i> 恢复
                        </button>
                        <button onclick="deleteBackup(this.dataset.filename)" data-filename="${escapeHtml(backup.filename)}" class="w-8 h-8 rounded-lg text-gray-400 hover:text-red-500 hover:bg-red-50 dark:hover:bg-red-900/20 flex items-center justify-center transition">
                            <i class="fa-solid fa-trash text-[12px]"></i>
                        </button>
                    </div>
                </div>
            `;
        });
        listHtml += '</div>';

        container.innerHTML = listHtml;
    } catch (e) {
        container.innerHTML = `<p class="text-red-500 text-[12px] text-center py-4">加载失败: ${escapeHtml(e.message)}</p>`;
    }
}

async function deleteBackup(filename) {
    if (!await window.showConfirm({type:'danger',title:'删除数据库备份',message:`备份：${filename}\n删除后无法恢复。`,confirmText:'确认删除'})) return;

    try {
        const res = await fetch(`/api/db/backup/${encodeURIComponent(filename)}`, { method: 'DELETE' });
        const data = await res.json();

        if (data.success) {
            showSettingsToast('备份已删除', 'success');
            await loadBackupList();
        } else {
            showSettingsToast('删除失败: ' + (data.error || '未知错误'), 'error');
        }
    } catch (e) {
        showSettingsToast('删除失败: ' + e.message, 'error');
    }
}

let dbRestoreInProgress = false;
async function restoreBackup(filename, database) {
    if (dbRestoreInProgress) return;
    dbRestoreInProgress = true;
    const targetDb = (database === 'telemetry' || database === 'mediahub')
        ? database
        : (String(filename || '').startsWith('telemetry') ? 'telemetry' : 'mediahub');

    if (!await window.showConfirm({type:'danger',title:'恢复数据库备份',message:`备份：${filename} (${targetDb === 'telemetry' ? '遥测库' : '系统主库'})\n系统会校验完整性和表结构，并先备份当前数据；失败时停止或回退。恢复期间暂不可操作，成功后旧登录和 API Token 失效，需要重新登录并重建 Token。建议恢复后重启容器。`,confirmText:'确认恢复'})) {
        dbRestoreInProgress = false;
        return;
    }

    try {
        showSettingsToast('正在校验备份并恢复数据库，请勿重启容器或重复操作', 'info');
        const res = await fetch('/api/db/restore', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ filename: filename, db: targetDb, confirm: true })
        });
        const data = await res.json();

        if (data.dry_run === true) {
            showSettingsToast(data.message || 'Dry-Run 校验通过 (quick_check=ok)，未执行实际恢复', 'info');
        } else if (res.ok && (data.restored || data.success)) {
            showSettingsToast(data.message || '恢复成功，请重新登录', 'success');
            closeDbModal('db-backup-modal');
            setTimeout(() => window.location.assign('/login'), 2000);
        } else {
            showSettingsToast('恢复失败: ' + (data.message || data.error || ('HTTP ' + res.status)), 'error');
        }
    } catch (e) {
        showSettingsToast('恢复失败: ' + e.message, 'error');
    } finally {
        dbRestoreInProgress = false;
    }
}

// ==================== 🔥 Quill 富文本编辑器 ====================
let welcomeQuill = null;  // Quill 实例
let quillAssetsPromise = null;

function ensureQuillAssets() {
    if (typeof Quill !== 'undefined') return Promise.resolve();
    if (quillAssetsPromise) return quillAssetsPromise;

    quillAssetsPromise = new Promise((resolve, reject) => {
        if (!document.getElementById('quill-snow-css')) {
            const link = document.createElement('link');
            link.id = 'quill-snow-css';
            link.rel = 'stylesheet';
            link.href = '/static/vendor/quill/quill.snow.css?v=1.3.7';
            document.head.appendChild(link);
        }

        const existing = document.getElementById('quill-editor-js');
        if (existing) {
            existing.addEventListener('load', resolve, { once: true });
            existing.addEventListener('error', reject, { once: true });
            return;
        }

        const script = document.createElement('script');
        script.id = 'quill-editor-js';
        script.src = '/static/vendor/quill/quill.min.js?v=1.3.7';
        script.onload = resolve;
        script.onerror = reject;
        document.head.appendChild(script);
    }).catch(error => {
        quillAssetsPromise = null;
        throw error;
    });

    return quillAssetsPromise;
}

function initWelcomeQuill() {
    if (welcomeQuill) return true;  // 已初始化
    if (typeof Quill === 'undefined') { showSettingsToast('编辑器加载失败，请刷新页面重试', 'error'); return false; }
    try {
    // 注册自定义字号格式
    const SizeClass = Quill.import('attributors/class/size');
    SizeClass.whitelist = ['small', 'normal', 'large', 'huge'];
    Quill.register(SizeClass, true);

    welcomeQuill = new Quill('#welcome-editor', {
        theme: 'snow',
        placeholder: '欢迎加入 MediaHub！\n\n请遵守以下规则：\n1. 不要分享账号\n2. 不要下载资源\n\n有问题请联系管理员。',
        modules: {
            toolbar: [
                // 文字格式（内联）
                ['bold', 'italic', 'underline', 'strike'],
                // 字号（内联，可选中部分文字设置）
                [{ 'size': ['small', false, 'large', 'huge'] }],
                // 颜色（内联）
                [{ 'color': [] }, { 'background': [] }],
                // 标题（块级）
                [{ 'header': [1, 2, 3, false] }],
                // 对齐（块级）
                [{ 'align': [] }],
                // 链接
                ['link'],
                // 清除格式
                ['clean']
            ]
        }
    });
    } catch(e) { showSettingsToast('编辑器初始化失败: ' + e.message, 'error'); return false; }
    return true;
}

// ==================== 🔥 本地账号管理 ====================

let localUsers = [];
let currentLoginType = 'emby';  // 当前登录类型（emby 或 local）

function resolveMediaServerLabel(raw) {
    const v = String(raw || '').trim().toLowerCase();
    if (v === 'fbz' || v === 'fzb') return 'FBZ';
    if (v === 'jellyfin') return 'Jellyfin';
    return 'Emby';
}

function currentMediaServerLabel() {
    const checked = document.querySelector('input[name="server_type"]:checked');
    if (window.__settingsServerTypeLoaded && checked && checked.value) {
        return resolveMediaServerLabel(checked.value);
    }
    if (window.__authServerLabel) {
        return resolveMediaServerLabel(window.__authServerLabel);
    }
    if (checked && checked.value) {
        return resolveMediaServerLabel(checked.value);
    }
    return 'Emby';
}

function syncMediaServerAuthLabels(overrideRaw) {
    const label = overrideRaw ? resolveMediaServerLabel(overrideRaw) : currentMediaServerLabel();
    const labelEl = document.getElementById('disable-emby-auth-label');
    const tipEl = document.getElementById('disable-emby-auth-tooltip');
    const descEl = document.getElementById('disable-emby-auth-desc');
    if (labelEl) labelEl.textContent = `禁用 ${label} 登录`;
    if (tipEl) tipEl.textContent = `开启后只能使用本地账号登录，${label} 管理员账号将无法登录后台`;
    if (descEl) descEl.textContent = `仅允许本地账号登录，${label} 管理员账号将无法登录后台`;
}
window.syncMediaServerAuthLabels = syncMediaServerAuthLabels;

document.addEventListener('DOMContentLoaded', () => {
    document.querySelectorAll('input[name="server_type"]').forEach((radio) => {
        if (radio.dataset.authLabelBound === '1') return;
        radio.dataset.authLabelBound = '1';
        radio.addEventListener('change', () => {
            if (radio.checked) {
                window.__settingsServerTypeLoaded = true;
                syncMediaServerAuthLabels(radio.value);
            }
        });
    });
});

async function loadLocalAuthSettings() {
    try {
        const res = await ApiCache.fetch('/api/auth/settings');
        const data = await res.json();
        if (data.status === 'success') {
            const d = data.data || {};
            window.__authHasLocalAdmin = Boolean(d.has_local_admin);
            const serverRaw = d.server_label || data.server_label || d.server_type || data.server_type || '';
            if (serverRaw) {
                window.__authServerLabel = resolveMediaServerLabel(serverRaw);
                if (!window.__settingsServerTypeLoaded) {
                    syncMediaServerAuthLabels(window.__authServerLabel);
                }
            }
            document.getElementById('enable_local_auth').checked = d.enable_local_auth || false;
            document.getElementById('disable_emby_auth').checked = d.disable_emby_auth || false;
            updateLocalAuthUI(d.enable_local_auth, d.local_users_count > 0);
        }
    } catch (e) {
        console.error('加载认证设置失败', e);
        showSettingsToast('加载认证设置失败', 'error');
        const container = document.getElementById('local-users-container');
        if (container) container.innerHTML = '<div class="text-center py-4 text-red-400 text-[12px]">加载失败</div>';
    }
}

async function refreshLocalAuthAdminStatus() {
    try {
        ApiCache.invalidate('/api/auth/settings');
        const res = await ApiCache.fetch('/api/auth/settings');
        const data = await res.json();
        if (data.status === 'success') {
            const d = data.data || {};
            window.__authHasLocalAdmin = Boolean(d.has_local_admin);
        }
    } catch (e) {
        console.warn('刷新本地管理员状态失败', e);
    }
}

async function loadLocalUsers() {
    try {
        const res = await fetch('/api/auth/local-users');
        const data = await res.json();
        if (data.status === 'success') {
            localUsers = data.data || [];
            renderLocalUsers();
        }
    } catch (e) {
        console.error('加载本地用户失败', e);
        showSettingsToast('加载本地用户列表失败', 'error');
    }
}

function updateLocalAuthUI(enabled, hasUsers) {
    const addBtn = document.getElementById('add-local-user-btn');
    const container = document.getElementById('local-users-container');
    const disableEmbyRow = document.getElementById('disable-emby-auth-row');

    if (enabled) {
        addBtn.classList.remove('hidden');
        // 显示禁用 Emby 认证的开关（只有本地认证开启才显示）
        disableEmbyRow.classList.remove('hidden');
        loadLocalUsers();
    } else {
        addBtn.classList.add('hidden');
        disableEmbyRow.classList.add('hidden');
        // 本地认证关闭时，自动关闭禁用 Emby 认证
        document.getElementById('disable_emby_auth').checked = false;
        container.innerHTML = `
            <div class="text-center py-4 text-gray-400 text-[12px]">
                <i class="fa-solid fa-lock mr-1"></i> 本地认证已禁用
            </div>
        `;
    }
}

function renderLocalUsers() {
    const container = document.getElementById('local-users-container');

    if (localUsers.length === 0) {
        container.innerHTML = `
            <div class="text-center py-4 text-gray-400 text-[12px]">
                <i class="fa-solid fa-users mr-1"></i> 暂无本地账号
            </div>
        `;
        return;
    }

    let html = '';
    localUsers.forEach(user => {
        const roleBadge = user.role === 'admin'
            ? '<span class="px-1.5 py-0.5 rounded text-[10px] font-bold bg-indigo-50 text-indigo-600 dark:bg-indigo-900/20 dark:text-indigo-400">管理员</span>'
            : '<span class="px-1.5 py-0.5 rounded text-[10px] font-bold bg-gray-100 text-gray-500 dark:bg-gray-800 dark:text-gray-400">子账号</span>';
        const statusBadge = user.is_enabled
            ? '<span class="w-2 h-2 rounded-full bg-emerald-500"></span>'
            : '<span class="w-2 h-2 rounded-full bg-red-500"></span>';

        html += `
            <div class="flex items-center justify-between p-3 bg-gray-50 dark:bg-[#2C2C2E] rounded-xl border border-gray-100 dark:border-white/5">
                <div class="flex items-center gap-3 min-w-0 flex-1">
                    <div class="w-8 h-8 rounded-lg bg-gradient-to-br from-teal-400 to-emerald-500 flex items-center justify-center text-white text-[12px] font-bold shrink-0">
                        ${(user.username || 'U').charAt(0).toUpperCase()}
                    </div>
                    <div class="min-w-0 flex-1">
                        <div class="flex items-center gap-2">
                            <span class="text-[13px] font-bold text-gray-800 dark:text-gray-200 truncate">${escapeHtml(user.username)}</span>
                            ${roleBadge}
                            ${statusBadge}
                        </div>
                        <div class="text-[10px] text-gray-400 mt-0.5 truncate">${escapeHtml(user.remark || '无备注')}</div>
                    </div>
                </div>
                <div class="flex items-center gap-1 shrink-0 ml-2">
                    <button onclick="editLocalUser(${user.id})" class="w-7 h-7 rounded-lg text-gray-400 hover:text-blue-500 hover:bg-blue-50 dark:hover:bg-blue-900/20 flex items-center justify-center transition" title="编辑">
                        <i class="fa-solid fa-pen text-[11px]"></i>
                    </button>
                    <button onclick="changeLocalUserPassword(${user.id})" class="w-7 h-7 rounded-lg text-gray-400 hover:text-amber-500 hover:bg-amber-50 dark:hover:bg-amber-900/20 flex items-center justify-center transition" title="修改密码">
                        <i class="fa-solid fa-key text-[11px]"></i>
                    </button>
                    <button onclick="deleteLocalUser(${user.id}, this.dataset.username)" data-username="${escapeHtml(user.username)}" class="w-7 h-7 rounded-lg text-gray-400 hover:text-red-500 hover:bg-red-50 dark:hover:bg-red-900/20 flex items-center justify-center transition" title="删除">
                        <i class="fa-solid fa-trash text-[11px]"></i>
                    </button>
                </div>
            </div>
        `;
    });

    container.innerHTML = html;
}

async function toggleLocalAuth() {
    const enabled = document.getElementById('enable_local_auth').checked;
    const disableEmbyAuth = document.getElementById('disable_emby_auth').checked;

    // 如果要关闭本地认证，检查是否已禁用媒体服务器管理员登录
    if (!enabled && disableEmbyAuth) {
        showSettingsToast(`已禁用 ${currentMediaServerLabel()} 登录，本地认证必须保持开启！两种登录模式至少保留一种。`, 'error');
        document.getElementById('enable_local_auth').checked = true;  // 恢复开关状态
        return;
    }

    // 如果关闭本地认证，自动关闭禁用媒体服务器认证
    const payload = {
        enable_local_auth: enabled,
        disable_emby_auth: enabled ? disableEmbyAuth : false
    };

    try {
        const res = await fetch('/api/auth/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(payload)
        });
        const data = await res.json();

        if (data.status === 'success') {
            ApiCache.invalidate('/api/auth/settings');
            showSettingsToast(enabled ? '本地认证已启用' : '本地认证已禁用', 'success');
            updateLocalAuthUI(enabled, localUsers.length > 0);
        } else {
            showSettingsToast(data.message || '操作失败', 'error');
            document.getElementById('enable_local_auth').checked = !enabled;
        }
    } catch (e) {
        showSettingsToast('操作失败: ' + e.message, 'error');
        document.getElementById('enable_local_auth').checked = !enabled;
    }
}

async function toggleDisableEmbyAuth() {
    const enabled = document.getElementById('disable_emby_auth').checked;
    const localAuthEnabled = document.getElementById('enable_local_auth').checked;

    // 检查是否有本地管理员（含数据库账号及环境变量内置根管理员）
    const hasAdmin = localUsers.some(u => u.role === 'admin' && u.is_enabled) || Boolean(window.__authHasLocalAdmin);
    if (enabled && !hasAdmin) {
        showSettingsToast('请先创建本地管理员账号', 'error');
        document.getElementById('disable_emby_auth').checked = false;
        return;
    }

    try {
        const res = await fetch('/api/auth/settings', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                enable_local_auth: localAuthEnabled,
                disable_emby_auth: enabled
            })
        });
        const data = await res.json();

        if (data.status === 'success') {
            ApiCache.invalidate('/api/auth/settings');
            const label = currentMediaServerLabel();
            showSettingsToast(enabled ? `${label} 管理员登录已禁用` : `${label} 管理员登录已恢复`, 'success');
        } else {
            showSettingsToast(data.message || '操作失败', 'error');
            document.getElementById('disable_emby_auth').checked = !enabled;
        }
    } catch (e) {
        showSettingsToast('操作失败: ' + e.message, 'error');
        document.getElementById('disable_emby_auth').checked = !enabled;
    }
}

function openAddUserModal() {
    const modal = document.getElementById('local-user-modal');
    document.getElementById('local-user-modal-title').textContent = '添加本地账号';
    document.getElementById('local-user-id').value = '';
    document.getElementById('local-user-username').value = '';
    document.getElementById('local-user-username').readOnly = false;
    document.getElementById('local-user-password').value = '';
    document.getElementById('local-user-role').value = 'sub_admin';
    document.getElementById('local-user-remark').value = '';
    document.getElementById('local-user-enabled').checked = true;
    document.getElementById('local-user-password-group').classList.remove('hidden');
    document.getElementById('local-user-submit-btn').textContent = '创建账号';
    // 重置权限
    clearAllPermissions();
    onRoleChange();
    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

function onRoleChange() {
    const role = document.getElementById('local-user-role').value;
    const permSection = document.getElementById('permissions-section');
    const actionSection = document.getElementById('local-action-permissions');
    if (actionSection) actionSection.classList.toggle('hidden', role !== 'sub_admin');
    if (role === 'sub_admin') {
        permSection.classList.remove('hidden');
    } else {
        permSection.classList.add('hidden');
    }
}

function selectAllPermissions() {
    document.querySelectorAll('input[name="perm"]').forEach(cb => cb.checked = true);
}

function clearAllPermissions() {
    document.querySelectorAll('input[name="perm"]').forEach(cb => cb.checked = false);
}

function getSelectedPermissions() {
    return Array.from(document.querySelectorAll('input[name="perm"]:checked')).map(cb => cb.value);
}

function setPermissions(permissions) {
    clearAllPermissions();
    if (permissions && Array.isArray(permissions)) {
        const hasFullRefine = permissions.some(p => p === 'refine' || p === 'refine:edit' || p === 'refine:delete');
        permissions.forEach(p => {
            // Smoothly migrate legacy insight-only grants to read-only refine:view without escalating to write/delete.
            const target = (!hasFullRefine && (p === 'insight' || p === 'insight:view' || p === 'insight:edit' || p === 'insight:delete'))
                ? 'refine:view'
                : p;
            // Legacy "all" retains view/edit, never silently checks delete grants.
            document.querySelectorAll('input[name="perm"]').forEach(cb => {
                if (cb.value === target || (target === 'all' && !cb.value.endsWith(':delete'))) cb.checked = true;
            });
        });
    }
}

function editLocalUser(userId) {
    const user = localUsers.find(u => u.id === userId);
    if (!user) return;

    const modal = document.getElementById('local-user-modal');
    document.getElementById('local-user-modal-title').textContent = '编辑账号';
    document.getElementById('local-user-id').value = user.id;
    document.getElementById('local-user-username').value = user.username;
    document.getElementById('local-user-username').readOnly = true;
    document.getElementById('local-user-password').value = '';
    document.getElementById('local-user-role').value = user.role || 'sub_admin';
    document.getElementById('local-user-remark').value = user.remark || '';
    document.getElementById('local-user-enabled').checked = user.is_enabled;
    document.getElementById('local-user-password-group').classList.add('hidden');
    document.getElementById('local-user-submit-btn').textContent = '保存修改';
    // 设置权限
    setPermissions(user.permissions || []);
    onRoleChange();
    modal.classList.remove('hidden');
    modal.classList.add('flex');
}

async function saveLocalUser() {
    const id = document.getElementById('local-user-id').value;
    const username = document.getElementById('local-user-username').value.trim();
    const password = document.getElementById('local-user-password').value;
    const role = document.getElementById('local-user-role').value;
    const remark = document.getElementById('local-user-remark').value.trim();
    const is_enabled = document.getElementById('local-user-enabled').checked;
    const permissions = getSelectedPermissions();

    if (!username) {
        showSettingsToast('请输入用户名', 'error');
        return;
    }

    try {
        if (id) {
            // 编辑
            const res = await fetch(`/api/auth/local-users/${id}`, {
                method: 'PUT',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ role, remark, is_enabled, permissions })
            });
            const data = await res.json();
            if (data.status === 'success') {
                showSettingsToast('修改成功', 'success');
                closeLocalUserModal();
                loadLocalUsers();
                refreshLocalAuthAdminStatus();
            } else {
                showSettingsToast(data.message || '修改失败', 'error');
            }
        } else {
            // 创建
            if (!password || password.length < 8) {
                showSettingsToast('密码至少需要 8 个字符', 'error');
                return;
            }
            const res = await fetch('/api/auth/local-users', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ username, password, role, remark, permissions })
            });
            const data = await res.json();
            if (data.status === 'success') {
                showSettingsToast('创建成功', 'success');
                closeLocalUserModal();
                loadLocalUsers();
                refreshLocalAuthAdminStatus();
            } else {
                showSettingsToast(data.message || '创建失败', 'error');
            }
        }
    } catch (e) {
        showSettingsToast('操作失败: ' + e.message, 'error');
    }
}

async function changeLocalUserPassword(userId) {
    const newPassword = await window.showPrompt({type:'warning',title:'修改本地账号密码',message:'新密码至少需要 8 个字符。',inputLabel:'新密码',inputType:'password',autocomplete:'new-password',maxLength:128,confirmText:'修改密码'});
    if (!newPassword) return;

    if (newPassword.length < 8) {
        showSettingsToast('密码至少需要 8 个字符', 'error');
        return;
    }

    // PasswordChange requires old_password in the request model. Administrators
    // may reset a subaccount without knowing its old password, so send an empty
    // value; the backend already bypasses old-password verification for admins.
    fetch(`/api/auth/local-users/${userId}/password`, {
        method: 'PUT',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ old_password: '', new_password: newPassword })
    })
    .then(res => res.json())
    .then(data => {
        if (data.status === 'success') {
            showSettingsToast('密码修改成功', 'success');
        } else {
            showSettingsToast(data.message || '修改失败', 'error');
        }
    })
    .catch(e => showSettingsToast('操作失败: ' + e.message, 'error'));
}

async function deleteLocalUser(userId, username) {
    if (!await window.showConfirm({type:'danger',title:'删除本地账号',message:`账号：${username}\n删除后无法恢复。`,confirmText:'确认删除'})) return;

    fetch(`/api/auth/local-users/${userId}`, { method: 'DELETE' })
        .then(res => res.json())
        .then(data => {
            if (data.status === 'success') {
                showSettingsToast('账号已删除', 'success');
                loadLocalUsers();
                refreshLocalAuthAdminStatus();
            } else {
                showSettingsToast(data.message || '删除失败', 'error');
            }
        })
        .catch(e => showSettingsToast('操作失败: ' + e.message, 'error'));
}

function closeLocalUserModal() {
    const modal = document.getElementById('local-user-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    document.getElementById('local-user-username').readOnly = false;
}

// ==================== 🔥 两步验证 (TOTP) 管理 ====================

let totpEnabled = false;
let totpSecret = '';

async function loadTOTPStatus() {
    try {
        const res = await fetch('/api/auth/totp/status');
        const data = await res.json();
        if (data.status === 'success') {
            totpEnabled = data.data.enabled;
            updateTOTPUI();

            // 显示/隐藏 TOTP 设置区域（只有本地账号登录才显示）
            const user = document.querySelector('script[data-current-user]')?.dataset?.currentUser;
            // 如果是本地账号登录，显示 TOTP 设置
            const totpSection = document.getElementById('totp-section');
            if (data.data.available && currentLoginType === 'local') {
                totpSection.classList.remove('hidden');
            }
        }
    } catch (e) {
        console.error('加载 TOTP 状态失败', e);
        showSettingsToast('加载两步验证状态失败', 'error');
    }
}

function updateTOTPUI() {
    const statusText = document.getElementById('totp-status-text');
    const toggleBtn = document.getElementById('totp-toggle-btn');

    if (totpEnabled) {
        statusText.textContent = '已启用';
        statusText.className = 'text-[10px] text-emerald-500 mt-1 font-bold';
        toggleBtn.textContent = '禁用';
        toggleBtn.className = 'px-3 py-1.5 rounded-lg text-[11px] font-bold transition-all bg-red-50 text-red-600 hover:bg-red-100 dark:bg-red-900/20 dark:text-red-400 dark:hover:bg-red-900/40';
    } else {
        statusText.textContent = '未启用';
        statusText.className = 'text-[10px] text-gray-500 mt-1';
        toggleBtn.textContent = '绑定';
        toggleBtn.className = 'px-3 py-1.5 rounded-lg text-[11px] font-bold transition-all bg-gray-100 text-gray-600 hover:bg-gray-200 dark:bg-white/10 dark:text-gray-400 dark:hover:bg-white/20';
    }
}

function openTOTPModal() {
    const modal = document.getElementById('totp-modal');
    const setupStep = document.getElementById('totp-setup-step');
    const disableStep = document.getElementById('totp-disable-step');
    const loading = document.getElementById('totp-loading');
    const unavailable = document.getElementById('totp-unavailable');

    // 隐藏所有步骤
    setupStep.classList.add('hidden');
    disableStep.classList.add('hidden');
    loading.classList.add('hidden');
    unavailable.classList.add('hidden');

    modal.classList.remove('hidden');
    modal.classList.add('flex');

    if (totpEnabled) {
        // 已启用，显示禁用步骤
        disableStep.classList.remove('hidden');
        document.getElementById('totp-disable-code').value = '';
    } else {
        // 未启用，显示绑定步骤
        loading.classList.remove('hidden');

        // 获取 TOTP 密钥和二维码
        fetch('/api/auth/totp/setup')
            .then(res => res.json())
            .then(data => {
                if (data.status === 'success') {
                    loading.classList.add('hidden');
                    setupStep.classList.remove('hidden');

                    totpSecret = data.data.secret;
                    document.getElementById('totp-qr-img').src = data.data.qr_code;
                    document.getElementById('totp-secret-key').textContent = data.data.secret;
                    document.getElementById('totp-bind-code').value = '';
                } else if (data.message === '系统未安装 TOTP 支持') {
                    loading.classList.add('hidden');
                    unavailable.classList.remove('hidden');
                } else {
                    showSettingsToast(data.message || '生成密钥失败', 'error');
                    closeTOTPModal();
                }
            })
            .catch(e => {
                showSettingsToast('加载失败: ' + e.message, 'error');
                closeTOTPModal();
            });
    }
}

function closeTOTPModal() {
    const modal = document.getElementById('totp-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    totpSecret = '';
}

function copyTOTPSecret() {
    const secret = document.getElementById('totp-secret-key').textContent;
    navigator.clipboard.writeText(secret).then(() => {
        showSettingsToast('密钥已复制', 'success');
    }).catch(() => {
        showSettingsToast('复制失败', 'error');
    });
}

async function bindTOTP() {
    const code = document.getElementById('totp-bind-code').value.trim();
    if (code.length !== 6) {
        showSettingsToast('请输入 6 位验证码', 'error');
        return;
    }

    try {
        const res = await fetch('/api/auth/totp/enable', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ secret: totpSecret, code: code })
        });
        const data = await res.json();

        if (data.status === 'success') {
            showSettingsToast('两步验证已启用', 'success');
            totpEnabled = true;
            updateTOTPUI();
            closeTOTPModal();
        } else {
            showSettingsToast(data.message || '绑定失败', 'error');
        }
    } catch (e) {
        showSettingsToast('操作失败: ' + e.message, 'error');
    }
}

async function disableTOTP() {
    const code = document.getElementById('totp-disable-code').value.trim();
    if (code.length !== 6) {
        showSettingsToast('请输入 6 位验证码', 'error');
        return;
    }

    try {
        const res = await fetch('/api/auth/totp/disable', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ code: code })
        });
        const data = await res.json();

        if (data.status === 'success') {
            showSettingsToast('两步验证已禁用', 'success');
            totpEnabled = false;
            updateTOTPUI();
            closeTOTPModal();
        } else {
            showSettingsToast(data.message || '禁用失败', 'error');
        }
    } catch (e) {
        showSettingsToast('操作失败: ' + e.message, 'error');
    }
}

// 页面加载时初始化
document.addEventListener('DOMContentLoaded', function() {
    const loadSecuritySettings = async () => {
        await loadLocalAuthSettings();

        // 检查是否是本地账号登录，加载 TOTP 状态
        fetch('/api/me')
            .then(res => res.json())
            .then(data => {
                if (data.status === 'success' && data.data.auth_type === 'local') {
                    currentLoginType = 'local';
                    loadTOTPStatus();
                }
            })
            .catch(e => console.warn('[设置] 获取登录信息失败:', e));
    };

    if ('requestIdleCallback' in window) {
        requestIdleCallback(loadSecuritySettings, { timeout: 1600 });
    } else {
        setTimeout(loadSecuritySettings, 450);
    }
});

// ==================== 顶部 4 分类胶囊页签与深链锚点联动 ====================
(function () {
    const TABS = ['core', 'storage', 'integrations', 'system'];
    const STORAGE_KEY = 'mh_settings_active_tab';
    const HASH_MAP = {
        '#downloader-clients': 'storage',
        '#upload115-settings-card': 'storage',
        '#cloud115-upload': 'storage',
        '#cloud115-unified-card': 'storage',
        '#cloud115-routing': 'storage',
        '#cloud115-account': 'storage',
        '#db-webhook-center-card': 'system',
        '#local-auth-card': 'system',
        '#ranking-blacklist-card': 'system',
        '#moviepilot-card': 'integrations',
        '#tmdb-proxy-card': 'integrations',
        '#media-server-card': 'core',
        '#public-portal-card': 'core',
    };

    const state = {
        activeTab: 'core',
        dbStatusLoaded: false,
        bound: false,
    };

    function normalizeTab(tabName) {
        const v = String(tabName || '').trim().toLowerCase();
        return TABS.includes(v) ? v : 'core';
    }

    function resolveTabFromHash(rawHash) {
        const loc = typeof window !== 'undefined' && window && window.location ? window.location : null;
        const h = String(rawHash == null ? (loc && loc.hash ? loc.hash : '') : rawHash).trim().toLowerCase();
        if (!h) return null;
        return Object.prototype.hasOwnProperty.call(HASH_MAP, h) ? HASH_MAP[h] : null;
    }

    function readQueryTab() {
        try {
            const loc = typeof window !== 'undefined' && window && window.location ? window.location : null;
            const search = loc && loc.search ? String(loc.search) : '';
            if (!search) return null;
            let raw = '';
            if (typeof URLSearchParams === 'function') {
                raw = new URLSearchParams(search).get('tab') || '';
            } else {
                const match = search.match(/[?&]tab=([^&]+)/i);
                raw = match ? decodeURIComponent(match[1]) : '';
            }
            const v = String(raw || '').trim().toLowerCase();
            return TABS.includes(v) ? v : null;
        } catch (_) {
            return null;
        }
    }

    function readStoredTab() {
        try {
            const storage = typeof sessionStorage !== 'undefined'
                ? sessionStorage
                : (typeof window !== 'undefined' && window ? window.sessionStorage : null);
            if (!storage || typeof storage.getItem !== 'function') return null;
            const v = String(storage.getItem(STORAGE_KEY) || '').trim().toLowerCase();
            return TABS.includes(v) ? v : null;
        } catch (_) {
            return null;
        }
    }

    function writeStoredTab(tab) {
        try {
            const storage = typeof sessionStorage !== 'undefined'
                ? sessionStorage
                : (typeof window !== 'undefined' && window ? window.sessionStorage : null);
            if (storage && typeof storage.setItem === 'function') {
                storage.setItem(STORAGE_KEY, tab);
            }
        } catch (_) {}
    }

    function resolveTabFromLocation() {
        const fromQuery = readQueryTab();
        if (fromQuery) return fromQuery;
        const fromHash = resolveTabFromHash();
        if (fromHash) return fromHash;
        const fromStorage = readStoredTab();
        if (fromStorage) return fromStorage;
        return 'core';
    }

    function switchTab(tabName, opts) {
        const tab = normalizeTab(tabName);
        state.activeTab = tab;

        if (typeof document !== 'undefined' && document) {
            if (typeof document.querySelectorAll === 'function') {
                document.querySelectorAll('[data-st-tab]').forEach((btn) => {
                    const btnTab = (btn.dataset && btn.dataset.stTab)
                        || (typeof btn.getAttribute === 'function' ? btn.getAttribute('data-st-tab') : '');
                    const active = btnTab === tab;
                    if (btn.classList && typeof btn.classList.toggle === 'function') {
                        btn.classList.toggle('is-active', active);
                    }
                    if (typeof btn.setAttribute === 'function') {
                        btn.setAttribute('aria-selected', active ? 'true' : 'false');
                    }
                });
            }

            if (typeof document.getElementById === 'function') {
                TABS.forEach((name) => {
                    const panel = document.getElementById('st-panel-' + name);
                    if (panel && panel.classList && typeof panel.classList.toggle === 'function') {
                        panel.classList.toggle('hidden', name !== tab);
                    }
                });
            }
        }

        if (!(opts && opts.persist === false)) {
            writeStoredTab(tab);
        }

        if (tab === 'system' && !state.dbStatusLoaded && typeof loadDbStatus === 'function') {
            Promise.resolve(loadDbStatus()).catch(() => {});
        }

        return tab;
    }

    function bindEvents() {
        if (state.bound) return;
        state.bound = true;

        if (typeof document !== 'undefined' && document && typeof document.querySelectorAll === 'function') {
            document.querySelectorAll('[data-st-tab]').forEach((btn) => {
                if (typeof btn.addEventListener !== 'function') return;
                btn.addEventListener('click', () => {
                    const targetTab = (btn.dataset && btn.dataset.stTab)
                        || (typeof btn.getAttribute === 'function' ? btn.getAttribute('data-st-tab') : '');
                    if (targetTab) {
                        switchTab(targetTab);
                    }
                });
            });
        }

        if (typeof window !== 'undefined' && window && typeof window.addEventListener === 'function') {
            window.addEventListener('hashchange', () => {
                const targetTab = resolveTabFromHash();
                if (targetTab) {
                    switchTab(targetTab, { persist: false });
                }
            });
        }
    }

    function init() {
        bindEvents();
        switchTab(resolveTabFromLocation(), { persist: false });
    }

    const api = {
        state,
        tabs: TABS.slice(),
        switchTab,
        resolveTabFromHash,
        resolveTabFromLocation,
    };

    if (typeof window !== 'undefined' && window) {
        window.SettingsTabs = api;
    }

    if (typeof document !== 'undefined' && document) {
        if (document.readyState === 'loading' && typeof document.addEventListener === 'function') {
            document.addEventListener('DOMContentLoaded', init);
        } else {
            init();
        }
    }
})();
