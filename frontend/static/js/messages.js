/* Extracted from templates/messages.html; keep global scope for backward compatibility. */
let conversations = [];
let currentConversation = null;
let currentUserId = null;
let refreshInterval = null;
let currentMessages = [];
let lastMessageId = 0;
let messagePolling = false;
let blockedUsers = new Set();  // 屏蔽用户列表

// 失败头像URL缓存 - 避免重复请求
const failedAvatarUrls = new Set();
const DEFAULT_AVATAR_SVG = "data:image/svg+xml,%3Csvg xmlns=%27http://www.w3.org/2000/svg%27 viewBox=%270 0 24 24%27 fill=%27%236366f1%27%3E%3Cpath d=%27M12 12c2.21 0 4-1.79 4-4s-1.79-4-4-4-4 1.79-4 4 1.79 4 4 4zm0 2c-2.67 0-8 1.34-8 4v2h16v-2c0-2.66-5.33-4-8-4z%27/%3E%3C/svg%3E";

function safeInlineArg(value) {
    return encodeURIComponent(String(value == null ? '' : value));
}

// 获取头像HTML（带缓存）- 支持显示用户名首字
function getAvatarHtml(avatarUrl, userName = '') {
    const firstChar = escapeHtml(userName ? userName.charAt(0).toUpperCase() : '?');
    if (!avatarUrl || failedAvatarUrls.has(avatarUrl)) {
        return `<span class="w-full h-full flex items-center justify-center text-brand-500 font-bold uppercase text-[15px]">${firstChar}</span>`;
    }
    const safeUrl = escapeHtml(avatarUrl);
    return `<img src="${safeUrl}" data-avatar-url="${safeUrl}" loading="lazy" decoding="async" class="w-full h-full object-cover" onerror="handleAvatarError(this)">`;
}

// 处理头像加载失败
function handleAvatarError(img) {
    img.onerror = null;
    const url = img.dataset.avatarUrl || img.currentSrc || img.src;
    failedAvatarUrls.add(url);
    img.src = DEFAULT_AVATAR_SVG;
}

// 加载屏蔽用户列表
async function loadBlockedUsers() {
    try {
        const res = await fetch('/api/messages/notify_block');
        const data = await res.json();
        if (data.status === 'success') {
            blockedUsers = new Set(data.data.map(b => b.user_id));
        }
    } catch (e) {
        console.error('加载屏蔽列表失败:', e);
    }
}

// 切换屏蔽状态
async function toggleBlockNotify() {
    if (!currentUserId) return;
    const btn = document.getElementById('block-notify-btn');
    const isBlocked = blockedUsers.has(currentUserId);
    
    try {
        if (isBlocked) {
            await fetch(`/api/messages/notify_block/${currentUserId}`, { method: 'DELETE' });
            blockedUsers.delete(currentUserId);
            updateBlockButton();
            if (typeof showToast === 'function') {
                showToast('success', '已取消屏蔽', '该用户的消息通知已恢复');
            } else {
                msgToast('success', '已取消屏蔽该用户的消息通知');
            }
        } else {
            await fetch(`/api/messages/notify_block/${currentUserId}`, { method: 'POST' });
            blockedUsers.add(currentUserId);
            updateBlockButton();
            if (typeof showToast === 'function') {
                showToast('success', '已屏蔽通知', '该用户的消息不会再通知');
            } else {
                msgToast('success', '已屏蔽该用户的消息通知');
            }
        }
    } catch (e) {
        console.error('操作失败:', e);
        if (typeof showToast === 'function') {
            showToast('error', '操作失败', '请稍后重试');
        } else {
            msgToast('error', '操作失败');
        }
    }
}

// 更新屏蔽按钮状态
function updateBlockButton() {
    const btn = document.getElementById('block-notify-btn');
    if (!currentUserId) {
        btn.classList.add('hidden');
        return;
    }
    btn.classList.remove('hidden');
    
    const isBlocked = blockedUsers.has(currentUserId);
    if (isBlocked) {
        btn.innerHTML = '<i class="fa-solid fa-bell-slash text-sm text-red-500"></i>';
        btn.title = '取消屏蔽通知';
    } else {
        btn.innerHTML = '<i class="fa-solid fa-bell text-sm text-gray-500"></i>';
        btn.title = '屏蔽通知';
    }
}

// 禁言相关变量
let currentMuteStatus = null;  // 当前用户的禁言状态

// 检查用户禁言状态
async function checkMuteStatus() {
    if (!currentUserId) return;
    
    try {
        const res = await fetch(`/api/messages/mute/check/${currentUserId}`);
        const data = await res.json();
        if (data.status === 'success') {
            currentMuteStatus = data.is_muted ? data.mute_info : null;
            updateMuteUI();
        }
    } catch (e) {
        console.error('检查禁言状态失败:', e);
    }
}

// 更新禁言相关的 UI
function updateMuteUI() {
    const muteBtn = document.getElementById('mute-btn');
    const mutedBadge = document.getElementById('muted-badge');
    const mutedNotice = document.getElementById('muted-notice');
    const inputArea = document.getElementById('input-area');
    
    if (!currentUserId) {
        muteBtn.classList.add('hidden');
        mutedBadge.classList.add('hidden');
        mutedNotice.classList.add('hidden');
        return;
    }
    
    // 显示禁言按钮
    muteBtn.classList.remove('hidden');
    muteBtn.classList.add('flex');
    
    if (currentMuteStatus) {
        // 已禁言
        mutedBadge.classList.remove('hidden');
        mutedNotice.classList.remove('hidden');
        
        // 显示禁言原因
        let reasonText = '该用户已被禁言';
        if (currentMuteStatus.muted_reason) {
            reasonText += `，原因：${currentMuteStatus.muted_reason}`;
        }
        if (currentMuteStatus.muted_until) {
            reasonText += `，解禁时间：${formatDateTime(currentMuteStatus.muted_until)}`;
        } else {
            reasonText += '（永久）';
        }
        document.getElementById('muted-reason').textContent = reasonText;
        
        // 更新按钮为解禁
        muteBtn.innerHTML = '<i class="fa-solid fa-unlock text-sm"></i>';
        muteBtn.title = '解除禁言';
        muteBtn.classList.add('text-green-500');
        muteBtn.classList.remove('text-gray-500');
    } else {
        // 未禁言
        mutedBadge.classList.add('hidden');
        mutedNotice.classList.add('hidden');
        
        // 更新按钮为禁言
        muteBtn.innerHTML = '<i class="fa-solid fa-ban text-sm"></i>';
        muteBtn.title = '禁言用户';
        muteBtn.classList.remove('text-green-500');
        muteBtn.classList.add('text-gray-500');
    }
}

// 显示禁言用户弹窗 - 直接打开禁言设置浮窗并预选当前用户
async function showMuteUserModal() {
    if (!currentUserId) return;
    
    if (currentMuteStatus) {
        // 已禁言，询问是否解禁
        const confirmed = await msgConfirm({type: 'warning', title: '解除禁言', message: '确定要解除该用户的禁言吗？', confirmText: '确定'});
        if (confirmed) {
            unmuteCurrentUser();
        }
    } else {
        // 未禁言，直接打开禁言设置浮窗并预选当前用户
        const userName = currentConversation?.user_remark || currentConversation?.username || currentUserId;
        muteSelectedUsers = [{ id: currentUserId, name: userName }];
        muteSelectedDuration = 0;
        document.getElementById('mute-reason-input').value = '';
        document.getElementById('mute-user-search').value = '';
        document.getElementById('mute-user-results').classList.add('hidden');
        renderMuteSelectedUsers();
        
        // 重置时长选择
        document.querySelectorAll('.mute-duration-btn').forEach(btn => {
            btn.classList.remove('active', 'border-brand-500', 'bg-brand-500', 'text-white');
            btn.classList.add('border-gray-200', 'dark:border-white/10', 'bg-white', 'dark:bg-white/5');
            if (parseInt(btn.dataset.duration) === 0) {
                btn.classList.add('active', 'border-brand-500', 'bg-brand-500', 'text-white');
                btn.classList.remove('border-gray-200', 'dark:border-white/10', 'bg-white', 'dark:bg-white/5');
            }
        });
        
        document.getElementById('mute-user-modal').classList.remove('hidden');
        document.getElementById('mute-user-modal').classList.add('flex');
    }
}

// 禁言当前用户
async function muteCurrentUser(duration, reason) {
    if (!currentUserId) return;
    
    try {
        const res = await fetch('/api/messages/mute', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                user_id: currentUserId,
                duration: duration > 0 ? duration : null,
                reason: reason || null
            })
        });
        const data = await res.json();
        
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '禁言成功', data.message);
            } else {
                msgToast('success', '禁言成功');
            }
            checkMuteStatus();
        } else {
            if (typeof showToast === 'function') {
                showToast('error', '禁言失败', data.message);
            } else {
                msgToast('error', '禁言失败: ' + data.message);
            }
        }
    } catch (e) {
        console.error('禁言失败:', e);
        msgToast('error', '禁言失败');
    }
}

// 解禁当前用户
async function unmuteCurrentUser() {
    if (!currentUserId) return;
    
    try {
        const res = await fetch(`/api/messages/mute/${currentUserId}`, { method: 'DELETE' });
        const data = await res.json();
        
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '解禁成功', data.message);
            } else {
                msgToast('success', '解禁成功');
            }
            currentMuteStatus = null;
            updateMuteUI();
        } else {
            if (typeof showToast === 'function') {
                showToast('error', '解禁失败', data.message);
            } else {
                msgToast('error', '解禁失败: ' + data.message);
            }
        }
    } catch (e) {
        console.error('解禁失败:', e);
        msgToast('error', '解禁失败');
    }
}

// 格式化日期时间
function formatDateTime(dateStr) {
    if (!dateStr) return '-';
    const date = new Date(dateStr);
    return date.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' }) + ' ' + 
           date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
}

// 加载会话列表
async function loadConversations() {
    if (document.hidden) return;
    const container = document.getElementById('conversations');
    try {
        const data = await window.apiJson('/api/messages/conversations', { timeout: 10000, retries: 1, silent: true });
        if (data.status === 'success') {
            conversations = data.data || [];
            renderConversations();
            updateUnreadBadge();
        } else {
            throw new Error(data.message || '加载会话失败');
        }
    } catch (e) {
        console.error('加载会话失败:', e);
        if (!conversations.length) window.AppRuntime.showState(container, 'error', e.message || '会话列表加载失败', loadConversations);
    }
}

// 刷新当前聊天记录（静默刷新）
async function refreshCurrentChat() {
    if (document.hidden || !currentUserId || messagePolling) return;
    const pollingUserId = currentUserId;
    messagePolling = true;
    try {
        const data = await window.apiJson(`/api/messages/conversation/${encodeURIComponent(pollingUserId)}/updates?after_id=${encodeURIComponent(lastMessageId)}`, { timeout: 8000, retries: 0, silent: true });
        if (pollingUserId !== currentUserId) return;
        const updates = data.status === 'success' ? (data.data.messages || []) : [];
        if (updates.length > 0) {
            const knownIds = new Set(currentMessages.map(msg => Number(msg.id)));
            currentMessages.push(...updates.filter(msg => !knownIds.has(Number(msg.id))));
            currentMessages = currentMessages.slice(-200);
            lastMessageId = Number(data.data.last_id || lastMessageId);
            renderMessages(currentMessages);
            loadConversations();
        }
    } catch (e) {
        console.error('刷新聊天记录失败:', e);
    } finally {
        messagePolling = false;
    }
}

// 启动轮询
function startPolling() {
    stopPolling();
    refreshInterval = true;
    window.AppRuntime.every('messages.current-chat', async () => {
        if (!currentUserId) return false;
        await refreshCurrentChat();
        return true;
    }, 10000, { silent:true, maxBackoff:4 });
}

// 停止轮询
function stopPolling() {
    window.AppRuntime.stopPoll('messages.current-chat');
    refreshInterval = null;
}

// 渲染会话列表
function renderConversations(filter = '') {
    const container = document.getElementById('conversations');
    const filtered = filter 
        ? conversations.filter(c => (c.username || c.user_id).toLowerCase().includes(filter.toLowerCase()))
        : conversations;
    
    if (filtered.length === 0) {
        container.innerHTML = `
            <div class="flex items-center justify-center h-full text-gray-400 text-sm">
                <div class="text-center">
                    <i class="fa-solid fa-comments text-4xl mb-3 opacity-20"></i>
                    <p>${filter ? '未找到匹配的用户' : '暂无会话'}</p>
                </div>
            </div>`;
        return;
    }
    
    // 置顶用户排序
    filtered.sort((a, b) => {
        const aPinned = a.pinned ? 1 : 0;
        const bPinned = b.pinned ? 1 : 0;
        if (aPinned !== bPinned) return bPinned - aPinned;
        // 按最后消息时间排序
        return new Date(b.last_time || 0) - new Date(a.last_time || 0);
    });
    
    container.innerHTML = filtered.map(conv => {
        const displayName = conv.user_remark || conv.username || conv.user_id;
        const unreadBadge = conv.unread_admin > 0 
            ? `<span class="absolute -top-0.5 -right-0.5 w-5 h-5 bg-red-500 text-white text-[10px] font-bold rounded-full flex items-center justify-center">${conv.unread_admin > 9 ? '9+' : conv.unread_admin}</span>` 
            : '';
        const lastTime = conv.last_time ? formatTime(conv.last_time) : '';
        const lastMessage = conv.last_message ? (conv.last_message.length > 30 ? conv.last_message.substring(0, 30) + '...' : conv.last_message) : '暂无消息';
        const isActive = currentUserId === conv.user_id;
        const subName = conv.user_remark ? (conv.username || conv.user_id) : '';
        const isDeleted = conv.user_deleted;
        const isPinned = conv.pinned;
        const pinBadge = isPinned ? '<span class="text-[9px] font-bold bg-amber-100 text-amber-700 dark:bg-amber-500/20 dark:text-amber-400 px-1.5 py-0.5 rounded ml-1"><i class="fa-solid fa-thumbtack mr-0.5"></i>置顶</span>' : '';
        
        // 头像显示用户名首字母（与用户管理页面一致）
        const avatarDisplay = getAvatarHtml(conv.user_avatar, displayName);
        
        return `
            <div class="conversation-item flex items-center gap-3 p-4 cursor-pointer border-b border-gray-50 dark:border-white/5 ${isActive ? 'active' : ''} group relative"
                 onclick="openConversation(decodeURIComponent('${safeInlineArg(conv.user_id)}'))">
                <div class="relative shrink-0">
                    <div class="w-10 h-10 rounded-full bg-brand-50 dark:bg-[#2C2C2E] flex items-center justify-center text-brand-500 font-bold overflow-hidden shadow-sm border border-gray-100 dark:border-white/5 ${isDeleted ? 'opacity-50' : ''}">
                        ${avatarDisplay}
                    </div>
                    ${unreadBadge}
                </div>
                <div class="flex-1 min-w-0">
                    <div class="flex items-center justify-between">
                        <div class="flex items-center gap-1.5 truncate">
                            <span class="font-bold text-gray-900 dark:text-white truncate ${isDeleted ? 'line-through opacity-50' : ''}">${escapeHtml(displayName)}</span>
                            ${pinBadge}
                            ${isDeleted ? `<span class="px-1.5 py-0.5 bg-gray-200 dark:bg-gray-700 text-gray-500 dark:text-gray-400 text-[9px] rounded">已删除</span>` : ''}
                            ${subName ? `<span class="text-[11px] text-gray-400 truncate">(${escapeHtml(subName)})</span>` : ''}
                        </div>
                        <span class="text-[11px] text-gray-400 shrink-0 ml-2">${escapeHtml(lastTime)}</span>
                    </div>
                    <div class="text-[13px] text-gray-500 truncate mt-0.5">${escapeHtml(lastMessage)}</div>
                </div>
                <!-- 删除按钮 -->
                <button onclick="event.stopPropagation(); confirmDeleteConversation(decodeURIComponent('${safeInlineArg(conv.user_id)}'), decodeURIComponent('${safeInlineArg(displayName)}'))" 
                        class="absolute right-2 top-1/2 -translate-y-1/2 w-8 h-8 rounded-full bg-red-50 dark:bg-red-500/10 text-red-500 opacity-0 group-hover:opacity-100 transition-opacity flex items-center justify-center hover:bg-red-100 dark:hover:bg-red-500/20"
                        title="删除对话">
                    <i class="fa-solid fa-trash text-xs"></i>
                </button>
            </div>`;
    }).join('');
}

// 确认删除单个对话
async function confirmDeleteConversation(userId, userName) {
    const confirmed = await msgConfirm({type: 'danger', title: '删除对话', message: `确定要删除与 ${userName} 的对话吗？\n此操作不可恢复。`, confirmText: '删除'});
    if (confirmed) {
        deleteConversation(userId);
    }
}

// 删除单个对话
async function deleteConversation(userId) {
    try {
        const res = await fetch(`/api/messages/conversation/${userId}`, { method: 'DELETE' });
        const data = await res.json();
        if (data.status === 'success') {
            // 如果删除的是当前对话，清空聊天区域
            if (currentUserId === userId) {
                stopPolling();
                currentUserId = null;
                currentMessages = [];
                lastMessageId = 0;
                document.getElementById('chat-placeholder').classList.remove('hidden');
                document.getElementById('chat-container').classList.add('hidden');
            }
            // 重新加载会话列表
            loadConversations();
            if (typeof showToast === 'function') {
                showToast('success', '删除成功', '对话已删除');
            }
        } else {
            msgToast('error', '删除失败: ' + data.message);
        }
    } catch (e) {
        console.error('删除对话失败:', e);
        msgToast('error', '删除失败');
    }
}

// 确认清空所有对话
async function confirmClearAll() {
    if (conversations.length === 0) {
        msgToast('warning', '暂无对话可清空');
        return;
    }
    const confirmed = await msgConfirm({type: 'danger', title: '清空所有对话', message: `确定要清空所有对话吗？\n共有 ${conversations.length} 个对话将被删除。\n此操作不可恢复！`, confirmText: '清空'});
    if (confirmed) {
        clearAllConversations();
    }
}

// 清空所有对话
async function clearAllConversations() {
    try {
        const res = await fetch('/api/messages/conversations/all', { method: 'DELETE' });
        const data = await res.json();
        if (data.status === 'success') {
            // 清空当前对话
            currentUserId = null;
            stopPolling();
            currentMessages = [];
            lastMessageId = 0;
            document.getElementById('chat-placeholder').classList.remove('hidden');
            document.getElementById('chat-container').classList.add('hidden');
            // 重新加载会话列表
            loadConversations();
            if (typeof showToast === 'function') {
                showToast('success', '清空成功', '所有对话已清空');
            }
        } else {
            msgToast('error', '清空失败: ' + data.message);
        }
    } catch (e) {
        console.error('清空对话失败:', e);
        msgToast('error', '清空失败');
    }
}

// 打开会话
async function openConversation(userId) {
    stopPolling();
    currentUserId = userId;
    
    // 移动端显示聊天区域
    if (window.innerWidth < 768) {
        document.getElementById('conversation-list').classList.add('hidden');
        document.getElementById('chat-area').classList.remove('hidden');
        document.getElementById('chat-area').classList.add('flex');
    }
    
    document.getElementById('chat-placeholder').classList.add('hidden');
    document.getElementById('chat-container').classList.remove('hidden');
    document.getElementById('chat-container').classList.add('flex');
    
    // 更新会话列表选中状态
    renderConversations(document.getElementById('search-input').value);
    
    // 检查禁言状态
    await checkMuteStatus();
    
    try {
        const data = await window.apiJson(`/api/messages/conversation/${encodeURIComponent(userId)}`, { timeout: 10000, retries: 1, silent: true });
        if (data.status === 'success') {
            currentConversation = data.data.conversation;
            currentMessages = data.data.messages || [];
            lastMessageId = currentMessages.reduce((maxId, msg) => Math.max(maxId, Number(msg.id) || 0), 0);
            renderChatHeader(data.data.conversation);
            renderMessages(currentMessages);
            updateUnreadBadge();
            updateBlockButton();  // 更新屏蔽按钮状态
            startPolling();
        } else {
            throw new Error(data.message || '加载聊天记录失败');
        }
    } catch (e) {
        console.error('加载聊天记录失败:', e);
        window.AppRuntime.showState(document.getElementById('messages'), 'error', e.message || '聊天记录加载失败', () => openConversation(userId));
    }
}

// 渲染聊天头部
function renderChatHeader(conv) {
    currentConversation = conv;  // 先保存会话信息
    const displayName = conv.user_remark || conv.username || conv.user_id;
    const avatar = getAvatarHtml(conv.user_avatar, displayName);
    
    document.getElementById('chat-avatar').innerHTML = avatar;
    
    const subName = conv.user_remark ? (conv.username || conv.user_id) : '';
    document.getElementById('chat-username').innerHTML = escapeHtml(displayName) + (subName ? `<span class="text-[12px] text-gray-400 font-normal ml-1">(${escapeHtml(subName)})</span>` : '');
    document.getElementById('chat-status').textContent = `用户ID: ${conv.user_id}`;
}

// 渲染消息列表
function renderMessages(messages) {
    const container = document.getElementById('messages');
    
    if (!messages || messages.length === 0) {
        container.innerHTML = `
            <div class="flex items-center justify-center h-full text-gray-400 text-sm">
                <div class="text-center">
                    <i class="fa-regular fa-comment text-4xl mb-3 opacity-20"></i>
                    <p>发送第一条消息开始对话</p>
                </div>
            </div>`;
        return;
    }
    
    // 获取用户头像URL - 从当前会话或会话列表中查找
    let userAvatarUrl = currentConversation?.user_avatar || '';
    let userName = currentConversation?.user_remark || currentConversation?.username || currentUserId;
    if (!userAvatarUrl && currentUserId) {
        const conv = conversations.find(c => c.user_id === currentUserId);
        userAvatarUrl = conv?.user_avatar || '';
        userName = conv?.user_remark || conv?.username || currentUserId;
    }
    
    const userAvatar = getAvatarHtml(userAvatarUrl, userName);
    
    container.innerHTML = messages.map(msg => {
        const isAdmin = msg.sender_type === 'admin';
        const time = formatTime(msg.created_at);
        const bubbleClass = isAdmin ? 'chat-bubble-admin ml-auto' : 'chat-bubble-user';
        const alignClass = isAdmin ? 'justify-end' : 'justify-start';
        
        return `
            <div class="flex ${alignClass} items-end gap-2">
                ${!isAdmin ? `<div class="w-8 h-8 rounded-full bg-brand-50 dark:bg-brand-500/20 flex items-center justify-center shrink-0 overflow-hidden">
                    ${userAvatar}
                </div>` : ''}
                <div class="max-w-[75%]">
                    <div class="${bubbleClass} px-4 py-2.5 text-[14px] leading-relaxed break-words">
                        ${escapeHtml(msg.content)}
                    </div>
                    <div class="text-[10px] text-gray-400 mt-1 ${isAdmin ? 'text-right' : ''}">${time}${isAdmin ? ' · 我' : ''}</div>
                </div>
            </div>`;
    }).join('');
    
    // 滚动到底部
    container.scrollTop = container.scrollHeight;
}

// 发送消息
async function sendMessage() {
    const input = document.getElementById('message-input');
    const content = input.value.trim();
    if (!content || !currentUserId) return;
    
    input.value = '';
    input.style.height = 'auto';
    
    try {
        const res = await fetch('/api/messages/send', {
            method: 'POST',
            headers: {'Content-Type': 'application/json'},
            body: JSON.stringify({user_id: currentUserId, content: content})
        });
        const data = await res.json();
        if (data.status === 'success') {
            await refreshCurrentChat();
            // 更新会话列表
            loadConversations();
        } else {
            msgToast('error', '发送失败: ' + data.message);
        }
    } catch (e) {
        msgToast('error', '发送失败');
    }
}

// 返回列表（移动端）
function backToList() {
    stopPolling();  // 停止轮询
    currentUserId = null;
    document.getElementById('conversation-list').classList.remove('hidden');
    document.getElementById('chat-area').classList.add('hidden');
    document.getElementById('chat-area').classList.remove('flex');
}

// 更新未读徽章
async function updateUnreadBadge() {
    if (document.hidden) return;
    try {
        const res = await fetch('/api/messages/unread');
        const data = await res.json();
        if (data.status === 'success') {
            const badge = document.getElementById('unread-badge');
            const count = document.getElementById('unread-count');
            if (data.count > 0) {
                badge.classList.remove('hidden');
                count.textContent = data.count;
            } else {
                badge.classList.add('hidden');
            }
        }
    } catch (e) {}
}

// 表情相关
function toggleEmoji() {
    document.getElementById('emoji-picker').classList.toggle('show');
}

function insertEmoji(emoji) {
    const input = document.getElementById('message-input');
    input.value += emoji;
    input.focus();
    document.getElementById('emoji-picker').classList.remove('show');
}

// 点击其他地方关闭表情面板
document.addEventListener('click', (e) => {
    const picker = document.getElementById('emoji-picker');
    if (!e.target.closest('#emoji-picker') && !e.target.closest('button[onclick="toggleEmoji()"]')) {
        picker.classList.remove('show');
    }
});

// 键盘事件
function handleKeyDown(e) {
    if (e.key === 'Enter' && !e.shiftKey) {
        e.preventDefault();
        sendMessage();
    }
}

// 工具函数
function formatTime(timeStr) {
    if (!timeStr) return '';
    const date = new Date(timeStr);
    const now = new Date();
    const isToday = date.toDateString() === now.toDateString();
    
    if (isToday) {
        return date.toLocaleTimeString('zh-CN', {hour: '2-digit', minute: '2-digit'});
    } else {
        return date.toLocaleDateString('zh-CN', {month: '2-digit', day: '2-digit'});
    }
}

function escapeHtml(text) {
    const div = document.createElement('div');
    div.textContent = text == null ? '' : String(text);
    return div.innerHTML;
}

// 搜索
document.getElementById('search-input').addEventListener('input', (e) => {
    const query = e.target.value.trim();
    renderConversations(query);
    searchUsers(query);
});

// 搜索用户
let msgSearchTimeout = null;
async function searchUsers(query) {
    if (!query || query.length < 2) {
        document.getElementById('search-results').classList.add('hidden');
        return;
    }
    
    clearTimeout(msgSearchTimeout);
    msgSearchTimeout = setTimeout(async () => {
        try {
            const res = await fetch(`/api/users/directory?q=${encodeURIComponent(query)}`);
            const data = await res.json();
            if (data.status === 'success' && data.users && data.users.length > 0) {
                const resultsHtml = data.users.slice(0, 5).map(user => `
                    <div class="flex items-center gap-3 p-3 hover:bg-gray-50 dark:hover:bg-white/5 cursor-pointer transition-colors" onclick="startNewConversation(decodeURIComponent('${safeInlineArg(user.Id)}'), decodeURIComponent('${safeInlineArg(user.Name)}'))">
                        <div class="w-10 h-10 rounded-full bg-brand-50 dark:bg-brand-500/20 flex items-center justify-center text-brand-500 font-bold overflow-hidden shrink-0">
                            ${user.PrimaryImageTag ? `<img src="/api/proxy/user_image/${safeInlineArg(user.Id)}" loading="lazy" decoding="async" class="w-full h-full object-cover" onerror="this.onerror=null;this.src='${DEFAULT_AVATAR_SVG}';">` : `<i class="fa-solid fa-user text-sm"></i>`}
                        </div>
                        <div class="flex-1 min-w-0">
                            <div class="font-bold text-gray-900 dark:text-white text-sm truncate">${escapeHtml(user.Name)}</div>
                            <div class="text-[11px] text-gray-400 truncate">ID: ${escapeHtml(user.Id)}</div>
                        </div>
                        <i class="fa-solid fa-comment text-gray-300 dark:text-gray-600"></i>
                    </div>
                `).join('');
                document.getElementById('search-results').innerHTML = resultsHtml;
                document.getElementById('search-results').classList.remove('hidden');
            } else {
                document.getElementById('search-results').classList.add('hidden');
            }
        } catch (e) {
            document.getElementById('search-results').classList.add('hidden');
        }
    }, 300);
}

// 发起新对话
async function startNewConversation(userId, userName) {
    document.getElementById('search-results').classList.add('hidden');
    document.getElementById('search-input').value = '';
    
    // 直接打开对话（后端会自动创建会话）
    openConversation(userId);
}

// 点击其他地方关闭搜索结果
document.addEventListener('click', (e) => {
    if (!e.target.closest('#search-input') && !e.target.closest('#search-results')) {
        document.getElementById('search-results').classList.add('hidden');
    }
});

// 初始化
loadBlockedUsers();
loadConversations();
// 定时刷新
window.AppRuntime.every('messages.conversations', loadConversations, 60000, { silent:true, maxBackoff:4 });
window.AppRuntime.every('messages.unread', updateUnreadBadge, 60000, { silent:true, maxBackoff:4 });
document.addEventListener('visibilitychange', () => {
    if (document.hidden) {
        stopPolling();
    } else {
        loadConversations();
        if (currentUserId) {
            refreshCurrentChat().finally(startPolling);
        }
    }
});

// ==================== 用户列表弹窗 ====================

// 显示用户列表弹窗
async function showUserListModal() {
    const modal = document.getElementById('user-list-modal');
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    
    // 加载所有用户
    await loadAllUsers();
}

// 关闭用户列表弹窗
function closeUserListModal() {
    const modal = document.getElementById('user-list-modal');
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    document.getElementById('modal-search-input').value = '';
}

// 加载所有用户
async function loadAllUsers() {
    const container = document.getElementById('user-list-content');
    container.innerHTML = `
        <div class="flex items-center justify-center py-8 text-gray-400">
            <div class="text-center">
                <i class="fa-solid fa-spinner fa-spin text-2xl mb-2"></i>
                <p class="text-sm">加载中...</p>
            </div>
        </div>`;
    
    try {
        const res = await fetch('/api/users/directory');
        const data = await res.json();
        if (data.status === 'success') {
            renderUserList(data.users || []);
        } else {
            container.innerHTML = `
                <div class="flex items-center justify-center py-8 text-gray-400">
                    <p class="text-sm">加载失败</p>
                </div>`;
        }
    } catch (e) {
        container.innerHTML = `
            <div class="flex items-center justify-center py-8 text-gray-400">
                <p class="text-sm">加载失败</p>
            </div>`;
    }
}

// 渲染用户列表
function renderUserList(users) {
    const container = document.getElementById('user-list-content');
    
    if (!users || users.length === 0) {
        container.innerHTML = `
            <div class="flex items-center justify-center py-8 text-gray-400">
                <div class="text-center">
                    <i class="fa-solid fa-users-slash text-3xl mb-2 opacity-50"></i>
                    <p class="text-sm">暂无用户</p>
                </div>
            </div>`;
        return;
    }
    
    container.innerHTML = users.map(user => {
        const displayName = user.Remark || user.Name || user.Id;
        const subName = user.Remark ? (user.Name || user.Id) : '';
        return `
        <div class="flex items-center gap-3 p-3 hover:bg-gray-50 dark:hover:bg-white/5 rounded-xl cursor-pointer transition-colors" 
             onclick="selectUserAndChat(decodeURIComponent('${safeInlineArg(user.Id)}'), decodeURIComponent('${safeInlineArg(user.Remark || user.Name || user.Id)}'))">
            <div class="w-10 h-10 rounded-full bg-brand-50 dark:bg-brand-500/20 flex items-center justify-center text-brand-500 font-bold overflow-hidden shrink-0">
                ${user.PrimaryImageTag ? `<img src="/api/proxy/user_image/${safeInlineArg(user.Id)}" loading="lazy" decoding="async" class="w-full h-full object-cover" onerror="this.onerror=null;this.src='${DEFAULT_AVATAR_SVG}';">` : `<i class="fa-solid fa-user text-sm"></i>`}
            </div>
            <div class="flex-1 min-w-0">
                <div class="font-bold text-gray-900 dark:text-white text-sm truncate">${escapeHtml(displayName)}${subName ? `<span class="text-[11px] text-gray-400 font-normal ml-1">(${escapeHtml(subName)})</span>` : ''}</div>
                <div class="text-[11px] text-gray-400 truncate">ID: ${escapeHtml(user.Id)}</div>
            </div>
            <i class="fa-solid fa-comment text-gray-300 dark:text-gray-600"></i>
        </div>`;
    }).join('');
}

// 在弹窗中搜索用户
async function searchUsersInModal(query) {
    if (!query || query.length < 1) {
        await loadAllUsers();
        return;
    }
    
    const container = document.getElementById('user-list-content');
    container.innerHTML = `
        <div class="flex items-center justify-center py-8 text-gray-400">
            <div class="text-center">
                <i class="fa-solid fa-spinner fa-spin text-2xl mb-2"></i>
                <p class="text-sm">搜索中...</p>
            </div>
        </div>`;
    
    try {
        const res = await fetch(`/api/users/directory?q=${encodeURIComponent(query)}`);
        const data = await res.json();
        if (data.status === 'success') {
            renderUserList(data.users || []);
        }
    } catch (e) {
        console.error('搜索失败:', e);
    }
}

// 选择用户并发起对话
function selectUserAndChat(userId, userName) {
    closeUserListModal();
    openConversation(userId);
}

// 点击弹窗外部关闭
document.getElementById('user-list-modal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('user-list-modal')) {
        closeUserListModal();
    }
});

// ==================== 禁言管理 ====================
let muteList = [];
let muteSelectedIds = new Set();
let muteSelectedDuration = 0;
let muteSelectedUsers = [];

// 显示禁言管理浮窗
async function showMuteModal() {
    document.getElementById('mute-modal').classList.remove('hidden');
    document.getElementById('mute-modal').classList.add('flex');
    await loadMuteList();
}

// 关闭禁言管理浮窗
function closeMuteModal() {
    document.getElementById('mute-modal').classList.add('hidden');
    document.getElementById('mute-modal').classList.remove('flex');
    muteSelectedIds.clear();
    updateMuteBatchBar();
}

// 加载禁言列表
async function loadMuteList() {
    try {
        const res = await fetch('/api/messages/mutes');
        const data = await res.json();
        if (data.status === 'success') {
            muteList = data.data || [];
            renderMuteList();
        }
    } catch (e) {
        console.error('加载禁言列表失败:', e);
    }
}

// 渲染禁言列表
function renderMuteList() {
    const container = document.getElementById('mute-list');
    
    if (muteList.length === 0) {
        container.innerHTML = `
            <div class="flex items-center justify-center py-16 text-gray-400">
                <div class="text-center">
                    <i class="fa-solid fa-user-slash text-4xl mb-3 opacity-20"></i>
                    <p>暂无禁言用户</p>
                </div>
            </div>`;
        return;
    }
    
    container.innerHTML = muteList.map(mute => {
        const displayName = mute.user_remark || mute.username || mute.user_id;
        const avatar = getAvatarHtml(mute.user_avatar, displayName);
        
        const subName = mute.user_remark ? (mute.username || mute.user_id) : '';
        
        // 禁言时长标签
        let durationBadge = '';
        if (mute.muted_until) {
            const until = new Date(mute.muted_until);
            const now = new Date();
            if (until <= now) {
                durationBadge = `<span class="px-2 py-0.5 bg-gray-100 dark:bg-gray-700 text-gray-500 dark:text-gray-400 text-[10px] font-medium rounded-full">已过期</span>`;
            } else {
                const hours = Math.ceil((until - now) / (1000 * 60 * 60));
                if (hours < 24) {
                    durationBadge = `<span class="px-2 py-0.5 bg-orange-100 dark:bg-orange-500/20 text-orange-600 dark:text-orange-400 text-[10px] font-medium rounded-full">${hours}小时后解禁</span>`;
                } else {
                    const days = Math.ceil(hours / 24);
                    durationBadge = `<span class="px-2 py-0.5 bg-orange-100 dark:bg-orange-500/20 text-orange-600 dark:text-orange-400 text-[10px] font-medium rounded-full">${days}天后解禁</span>`;
                }
            }
        } else {
            durationBadge = `<span class="px-2 py-0.5 bg-red-100 dark:bg-red-500/20 text-red-600 dark:text-red-400 text-[10px] font-medium rounded-full">永久</span>`;
        }
        
        const mutedAt = mute.muted_at ? formatDateTime(mute.muted_at) : '-';
        const isSelected = muteSelectedIds.has(mute.user_id);
        
        return `
            <div class="flex items-center gap-4 px-4 py-3 hover:bg-gray-50 dark:hover:bg-white/[0.02] transition-colors rounded-xl">
                <input type="checkbox" class="mute-checkbox w-4 h-4 rounded border-gray-300 text-brand-500 focus:ring-brand-500" 
                    data-user-id="${escapeHtml(mute.user_id)}" ${isSelected ? 'checked' : ''} onchange="toggleMuteSelect(decodeURIComponent('${safeInlineArg(mute.user_id)}'))">
                <div class="flex items-center gap-3 flex-1 min-w-0">
                    <div class="w-9 h-9 rounded-full bg-brand-50 dark:bg-brand-500/20 flex items-center justify-center text-brand-500 font-bold overflow-hidden shrink-0">
                        ${avatar}
                    </div>
                    <div class="min-w-0 flex-1">
                        <div class="font-medium text-gray-900 dark:text-white text-sm truncate">${escapeHtml(displayName)}${subName ? `<span class="text-[11px] text-gray-400 font-normal ml-1">(${escapeHtml(subName)})</span>` : ''}</div>
                        <div class="text-[11px] text-gray-400 truncate">ID: ${escapeHtml(mute.user_id)}</div>
                    </div>
                </div>
                <div class="w-24">${durationBadge}</div>
                <div class="w-28 hidden lg:block text-xs text-gray-400 truncate">${escapeHtml(mute.muted_reason || '-')}</div>
                <div class="w-24 hidden md:block text-xs text-gray-400">${escapeHtml(mutedAt)}</div>
                <button onclick="unmuteUser(decodeURIComponent('${safeInlineArg(mute.user_id)}'))" class="w-8 h-8 rounded-lg bg-gray-100 dark:bg-white/10 hover:bg-green-100 dark:hover:bg-green-500/20 text-gray-500 hover:text-green-600 dark:hover:text-green-400 flex items-center justify-center transition-colors" title="解除禁言">
                    <i class="fa-solid fa-unlock text-sm"></i>
                </button>
            </div>`;
    }).join('');
}

// 切换选择
function toggleMuteSelect(userId) {
    if (muteSelectedIds.has(userId)) {
        muteSelectedIds.delete(userId);
    } else {
        muteSelectedIds.add(userId);
    }
    updateMuteBatchBar();
}

// 全选/取消全选
function toggleMuteSelectAll() {
    const selectAll = document.getElementById('mute-select-all').checked;
    muteSelectedIds.clear();
    if (selectAll) {
        muteList.forEach(m => muteSelectedIds.add(m.user_id));
    }
    document.querySelectorAll('.mute-checkbox').forEach(cb => cb.checked = selectAll);
    updateMuteBatchBar();
}

// 更新批量操作栏
function updateMuteBatchBar() {
    const bar = document.getElementById('mute-batch-bar');
    const count = document.getElementById('mute-selected-count');
    
    if (muteSelectedIds.size > 0) {
        bar.classList.remove('hidden');
        bar.classList.add('flex');
        count.textContent = `已选择 ${muteSelectedIds.size} 个`;
    } else {
        bar.classList.add('hidden');
        bar.classList.remove('flex');
    }
}

// 解除禁言
async function unmuteUser(userId) {
    const confirmed = await msgConfirm({type: 'warning', title: '解除禁言', message: '确定要解除该用户的禁言吗？', confirmText: '确定'});
    if (!confirmed) return;
    
    try {
        const res = await fetch(`/api/messages/mute/${userId}`, { method: 'DELETE' });
        const data = await res.json();
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '解禁成功', data.message);
            } else {
                msgToast('error', data.message);
            }
            loadMuteList();
        } else {
            if (typeof showToast === 'function') {
                showToast('error', '解禁失败', data.message);
            } else {
                msgToast('error', '解禁失败: ' + data.message);
            }
        }
    } catch (e) {
        console.error('解禁失败:', e);
    }
}

// 批量解禁
async function batchUnmute() {
    if (muteSelectedIds.size === 0) return;
    
    const confirmed = await msgConfirm({type: 'warning', title: '批量解除禁言', message: `确定要解除 ${muteSelectedIds.size} 个用户的禁言吗？`, confirmText: '确定'});
    if (!confirmed) return;
    
    try {
        const res = await fetch('/api/messages/unmute', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ user_ids: Array.from(muteSelectedIds) })
        });
        const data = await res.json();
        
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '解禁成功', data.message);
            } else {
                msgToast('error', data.message);
            }
            muteSelectedIds.clear();
            document.getElementById('mute-select-all').checked = false;
            loadMuteList();
            updateMuteBatchBar();
        } else {
            if (typeof showToast === 'function') {
                showToast('error', '解禁失败', data.message);
            } else {
                msgToast('error', '解禁失败: ' + data.message);
            }
        }
    } catch (e) {
        console.error('批量解禁失败:', e);
    }
}

// 关闭禁言用户浮窗
function closeMuteUserModal() {
    document.getElementById('mute-user-modal').classList.add('hidden');
    document.getElementById('mute-user-modal').classList.remove('flex');
}

// 显示禁言用户浮窗（从禁言管理浮窗的"禁言用户"按钮调用）
function showMuteUserModalFromList() {
    muteSelectedUsers = [];
    showMuteUserModalInner();
}

// 显示禁言用户浮窗（内部函数）
function showMuteUserModalInner() {
    muteSelectedDuration = 0;
    document.getElementById('mute-reason-input').value = '';
    document.getElementById('mute-user-search').value = '';
    document.getElementById('mute-user-results').classList.add('hidden');
    
    // 如果没有预选用户，清空
    if (!muteSelectedUsers || muteSelectedUsers.length === 0) {
        muteSelectedUsers = [];
    }
    renderMuteSelectedUsers();
    
    // 重置时长选择
    document.querySelectorAll('.mute-duration-btn').forEach(btn => {
        btn.classList.remove('active', 'border-brand-500', 'bg-brand-500', 'text-white');
        btn.classList.add('border-gray-200', 'dark:border-white/10', 'bg-white', 'dark:bg-white/5');
        if (parseInt(btn.dataset.duration) === 0) {
            btn.classList.add('active', 'border-brand-500', 'bg-brand-500', 'text-white');
            btn.classList.remove('border-gray-200', 'dark:border-white/10', 'bg-white', 'dark:bg-white/5');
        }
    });
    
    document.getElementById('mute-user-modal').classList.remove('hidden');
    document.getElementById('mute-user-modal').classList.add('flex');
}

// 搜索用户
let muteSearchTimeout = null;
async function searchMuteUsers(query) {
    clearTimeout(muteSearchTimeout);
    
    if (!query || query.length < 2) {
        document.getElementById('mute-user-results').classList.add('hidden');
        return;
    }
    
    muteSearchTimeout = setTimeout(async () => {
        try {
            const res = await fetch(`/api/users/directory?q=${encodeURIComponent(query)}`);
            const data = await res.json();
            if (data.status === 'success' && data.users && data.users.length > 0) {
                renderMuteUserResults(data.users);
            } else {
                document.getElementById('mute-user-results').classList.add('hidden');
            }
        } catch (e) {
            console.error('搜索用户失败:', e);
        }
    }, 300);
}

// 渲染用户搜索结果
function renderMuteUserResults(users) {
    const container = document.getElementById('mute-user-results');
    const selectedIds = new Set(muteSelectedUsers.map(u => u.id));
    
    container.innerHTML = users.slice(0, 8).map(user => {
        const isSelected = selectedIds.has(user.Id);
        return `
            <div class="flex items-center gap-3 p-2.5 hover:bg-gray-100 dark:hover:bg-white/5 cursor-pointer transition-colors rounded-lg ${isSelected ? 'bg-brand-50 dark:bg-brand-500/10' : ''}" 
                 onclick="toggleMuteUserSelect(decodeURIComponent('${safeInlineArg(user.Id)}'), decodeURIComponent('${safeInlineArg(user.Remark || user.Name || '')}'))">
                <div class="w-8 h-8 rounded-full bg-brand-50 dark:bg-brand-500/20 flex items-center justify-center text-brand-500 font-bold overflow-hidden shrink-0">
                    ${user.PrimaryImageTag ? `<img src="/api/proxy/user_image/${safeInlineArg(user.Id)}" loading="lazy" decoding="async" class="w-full h-full object-cover" onerror="this.onerror=null;this.src='${DEFAULT_AVATAR_SVG}';">` : `<i class="fa-solid fa-user text-xs"></i>`}
                </div>
                <div class="flex-1 min-w-0">
                    <div class="text-sm font-medium text-gray-900 dark:text-white truncate">${escapeHtml(user.Remark || user.Name)}</div>
                    <div class="text-[11px] text-gray-400">ID: ${escapeHtml(user.Id)}</div>
                </div>
                ${isSelected ? '<i class="fa-solid fa-check text-brand-500"></i>' : ''}
            </div>`;
    }).join('');
    
    container.classList.remove('hidden');
}

// 切换选择用户
function toggleMuteUserSelect(userId, userName) {
    const idx = muteSelectedUsers.findIndex(u => u.id === userId);
    if (idx >= 0) {
        muteSelectedUsers.splice(idx, 1);
    } else {
        muteSelectedUsers.push({ id: userId, name: userName });
    }
    renderMuteSelectedUsers();
    renderMuteUserResultsInPlace();
}

// 渲染已选择的用户
function renderMuteSelectedUsers() {
    const container = document.getElementById('mute-selected-users');
    
    if (muteSelectedUsers.length === 0) {
        container.innerHTML = '';
        return;
    }
    
    container.innerHTML = muteSelectedUsers.map(user => `
        <div class="flex items-center gap-1.5 px-2.5 py-1 bg-brand-50 dark:bg-brand-500/20 text-brand-600 dark:text-brand-400 rounded-full text-sm">
            <span>${escapeHtml(user.name || user.id)}</span>
            <button onclick="removeMuteUser(decodeURIComponent('${safeInlineArg(user.id)}'))" class="w-4 h-4 rounded-full hover:bg-brand-100 dark:hover:bg-brand-500/30 flex items-center justify-center">
                <i class="fa-solid fa-times text-[10px]"></i>
            </button>
        </div>
    `).join('');
}

// 移除已选择的用户
function removeMuteUser(userId) {
    muteSelectedUsers = muteSelectedUsers.filter(u => u.id !== userId);
    renderMuteSelectedUsers();
    renderMuteUserResultsInPlace();
}

// 更新搜索结果中的选中状态
function renderMuteUserResultsInPlace() {
    const selectedIds = new Set(muteSelectedUsers.map(u => u.id));
    document.querySelectorAll('#mute-user-results > div').forEach(item => {
        const userId = item.querySelector('.text-gray-400')?.textContent?.replace('ID: ', '');
        if (userId) {
            const checkIcon = item.querySelector('.fa-check');
            if (selectedIds.has(userId)) {
                item.classList.add('bg-brand-50', 'dark:bg-brand-500/10');
                if (!checkIcon) {
                    item.innerHTML += '<i class="fa-solid fa-check text-brand-500"></i>';
                }
            } else {
                item.classList.remove('bg-brand-50', 'dark:bg-brand-500/10');
                if (checkIcon) checkIcon.remove();
            }
        }
    });
}

// 选择禁言时长
function selectMuteDuration(hours) {
    muteSelectedDuration = hours;
    document.querySelectorAll('.mute-duration-btn').forEach(btn => {
        btn.classList.remove('active', 'border-brand-500', 'bg-brand-500', 'text-white');
        btn.classList.add('border-gray-200', 'dark:border-white/10', 'bg-white', 'dark:bg-white/5');
        if (parseInt(btn.dataset.duration) === hours) {
            btn.classList.add('active', 'border-brand-500', 'bg-brand-500', 'text-white');
            btn.classList.remove('border-gray-200', 'dark:border-white/10', 'bg-white', 'dark:bg-white/5');
        }
    });
}

// 提交禁言
async function submitMuteUsers() {
    if (muteSelectedUsers.length === 0) {
        if (typeof showToast === 'function') {
            showToast('error', '请选择用户', '至少选择一个用户');
        } else {
            msgToast('warning', '请选择用户');
        }
        return;
    }
    
    const reason = document.getElementById('mute-reason-input').value.trim();
    
    try {
        const res = await fetch('/api/messages/mute/batch', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                user_ids: muteSelectedUsers.map(u => u.id),
                duration: muteSelectedDuration > 0 ? muteSelectedDuration : null,
                reason: reason || null
            })
        });
        const data = await res.json();
        
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '禁言成功', data.message);
            } else {
                msgToast('error', data.message);
            }
            closeMuteUserModal();
            loadMuteList();
        } else {
            if (typeof showToast === 'function') {
                showToast('error', '禁言失败', data.message);
            } else {
                msgToast('error', '禁言失败: ' + data.message);
            }
        }
    } catch (e) {
        console.error('禁言失败:', e);
        if (typeof showToast === 'function') {
            showToast('error', '禁言失败', '请稍后重试');
        } else {
            msgToast('error', '禁言失败');
        }
    }
}

// 格式化日期时间
function formatDateTime(dateStr) {
    if (!dateStr) return '-';
    const date = new Date(dateStr);
    return date.toLocaleDateString('zh-CN', { month: '2-digit', day: '2-digit' }) + ' ' + 
           date.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
}

// 点击浮窗外部关闭
document.getElementById('mute-modal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('mute-modal')) {
        closeMuteModal();
    }
});

document.getElementById('mute-user-modal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('mute-user-modal')) {
        closeMuteUserModal();
    }
});

// ==================== 公告管理 ====================
let announcementList = [];

// 显示公告管理浮窗
async function showAnnouncementModal() {
    document.getElementById('announcement-modal').classList.remove('hidden');
    document.getElementById('announcement-modal').classList.add('flex');
    await loadAnnouncements();
}

// 关闭公告管理浮窗
function closeAnnouncementModal() {
    document.getElementById('announcement-modal').classList.add('hidden');
    document.getElementById('announcement-modal').classList.remove('flex');
}

// 加载公告列表
async function loadAnnouncements() {
    const container = document.getElementById('announcement-list');
    container.innerHTML = `
        <div class="flex items-center justify-center py-16 text-gray-400">
            <div class="text-center">
                <i class="fa-solid fa-spinner fa-spin text-2xl mb-2"></i>
                <p>加载中...</p>
            </div>
        </div>`;
    
    try {
        const res = await fetch('/api/announcements');
        const data = await res.json();
        if (data.status === 'success') {
            announcementList = data.data || [];
            renderAnnouncementList();
        }
    } catch (e) {
        console.error('加载公告列表失败:', e);
        container.innerHTML = `
            <div class="flex items-center justify-center py-16 text-gray-400">
                <p>加载失败</p>
            </div>`;
    }
}

// 渲染公告列表
function renderAnnouncementList() {
    const container = document.getElementById('announcement-list');
    
    if (announcementList.length === 0) {
        container.innerHTML = `
            <div class="flex items-center justify-center py-16 text-gray-400">
                <div class="text-center">
                    <i class="fa-solid fa-bullhorn text-4xl mb-3 opacity-20"></i>
                    <p>暂无公告</p>
                    <button onclick="showAnnouncementEditModal()" class="mt-3 text-amber-500 hover:text-amber-600 text-sm font-medium">
                        <i class="fa-solid fa-plus mr-1"></i> 发布第一条公告
                    </button>
                </div>
            </div>`;
        return;
    }
    
    container.innerHTML = announcementList.map(ann => {
        const annId = Number(ann.id) || 0;
        const isActive = ann.is_active === 1;
        const createdAt = ann.created_at ? new Date(ann.created_at).toLocaleString('zh-CN', { month: '2-digit', day: '2-digit', hour: '2-digit', minute: '2-digit' }) : '-';
        // 提取纯文本预览（移除 HTML 标签）
        const plainText = ann.content.replace(/<[^>]*>/g, '').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"').replace(/&amp;/g, '&');
        const contentPreview = plainText.length > 80 ? plainText.substring(0, 80) + '...' : plainText;
        
        return `
            <div class="group p-4 hover:bg-gray-50 dark:hover:bg-white/[0.02] transition-colors rounded-xl border border-gray-100 dark:border-white/5 mb-2">
                <div class="flex items-start justify-between gap-3">
                    <div class="flex-1 min-w-0">
                        <div class="flex items-center gap-2 mb-1">
                            ${ann.priority > 0 ? `<span class="px-1.5 py-0.5 bg-amber-100 dark:bg-amber-500/20 text-amber-600 dark:text-amber-400 text-[10px] font-bold rounded">置顶</span>` : ''}
                            <span class="px-1.5 py-0.5 ${isActive ? 'bg-green-100 dark:bg-green-500/20 text-green-600 dark:text-green-400' : 'bg-gray-100 dark:bg-gray-700 text-gray-500 dark:text-gray-400'} text-[10px] font-medium rounded">
                                ${isActive ? '已启用' : '已禁用'}
                            </span>
                            <span class="text-[11px] text-gray-400">${escapeHtml(createdAt)}</span>
                            <span class="text-[11px] text-gray-400"><i class="fa-solid fa-eye mr-0.5"></i>${Math.max(0, Number(ann.view_count) || 0)}</span>
                        </div>
                        <h4 class="font-bold text-gray-900 dark:text-white text-sm truncate">${escapeHtml(ann.title)}</h4>
                        <p class="text-[13px] text-gray-500 dark:text-gray-400 mt-1 line-clamp-2">${escapeHtml(contentPreview)}</p>
                    </div>
                    <div class="flex items-center gap-1 shrink-0 opacity-0 group-hover:opacity-100 transition-opacity">
                        <button onclick="editAnnouncement(${annId})" class="w-8 h-8 rounded-lg bg-gray-100 dark:bg-white/10 hover:bg-brand-100 dark:hover:bg-brand-500/20 text-gray-500 hover:text-brand-600 dark:hover:text-brand-400 flex items-center justify-center transition-colors" title="编辑">
                            <i class="fa-solid fa-pen text-xs"></i>
                        </button>
                        <button onclick="toggleAnnouncementStatus(${annId}, ${isActive ? 0 : 1})" class="w-8 h-8 rounded-lg bg-gray-100 dark:bg-white/10 hover:bg-green-100 dark:hover:bg-green-500/20 text-gray-500 hover:text-green-600 dark:hover:text-green-400 flex items-center justify-center transition-colors" title="${isActive ? '禁用' : '启用'}">
                            <i class="fa-solid ${isActive ? 'fa-toggle-on' : 'fa-toggle-off'} text-sm"></i>
                        </button>
                        <button onclick="deleteAnnouncement(${annId})" class="w-8 h-8 rounded-lg bg-gray-100 dark:bg-white/10 hover:bg-red-100 dark:hover:bg-red-500/20 text-gray-500 hover:text-red-600 dark:hover:text-red-400 flex items-center justify-center transition-colors" title="删除">
                            <i class="fa-solid fa-trash text-xs"></i>
                        </button>
                    </div>
                </div>
            </div>`;
    }).join('');
}

// ==================== 🔥 Quill 富文本编辑器 ====================
let announcementQuill = null;  // Quill 实例

function initAnnouncementQuill() {
    if (announcementQuill) return true;  // 已初始化
    if(typeof Quill==='undefined'){
        msgToast('error','富文本编辑器加载失败，请刷新页面重试');
        return false;
    }
    try {
        // 注册自定义字号格式
        const SizeClass = Quill.import('attributors/class/size');
        SizeClass.whitelist = ['small', 'normal', 'large', 'huge'];
        Quill.register(SizeClass, true);

        announcementQuill = new Quill('#announcement-editor', {
            theme: 'snow',
            placeholder: '请输入公告内容...',
            modules: {
                toolbar: [
                    ['bold', 'italic', 'underline', 'strike'],
                    [{ 'size': ['small', false, 'large', 'huge'] }],
                    [{ 'color': [] }, { 'background': [] }],
                    [{ 'header': [1, 2, 3, false] }],
                    [{ 'align': [] }],
                    ['link'],
                    ['clean']
                ]
            }
        });
        return true;
    } catch(e) {
        console.error('Quill 初始化失败:', e);
        msgToast('error','富文本编辑器初始化失败: ' + e.message);
        return false;
    }
}

// 显示公告编辑浮窗
function showAnnouncementEditModal(ann = null) {
    // 初始化 Quill 编辑器
    if(!initAnnouncementQuill()) return;
    
    document.getElementById('announcement-edit-id').value = ann ? ann.id : '';
    document.getElementById('announcement-title-input').value = ann ? ann.title : '';
    document.getElementById('announcement-content-input').value = ann ? ann.content : '';
    document.getElementById('announcement-priority-input').value = ann ? ann.priority : 0;
    document.getElementById('announcement-active-input').checked = ann ? ann.is_active === 1 : true;
    document.getElementById('announcement-edit-title').textContent = ann ? '编辑公告' : '发布公告';
    
    // 设置 Quill 编辑器内容
    const content = ann ? ann.content : '';
    if (content) {
        // 如果内容看起来像 HTML，直接用 HTML
        if (content.includes('<') && content.includes('>')) {
            announcementQuill.root.innerHTML = content;
        } else {
            // 否则作为纯文本处理（兼容旧数据）
            announcementQuill.setText(content);
        }
    } else {
        announcementQuill.setText('');
    }
    
    document.getElementById('announcement-edit-modal').classList.remove('hidden');
    document.getElementById('announcement-edit-modal').classList.add('flex');
}

// 关闭公告编辑浮窗
function closeAnnouncementEditModal() {
    document.getElementById('announcement-edit-modal').classList.add('hidden');
    document.getElementById('announcement-edit-modal').classList.remove('flex');
}

// 编辑公告
function editAnnouncement(id) {
    const ann = announcementList.find(a => a.id === id);
    if (ann) {
        showAnnouncementEditModal(ann);
    }
}

// 切换公告状态
async function toggleAnnouncementStatus(id, isActive) {
    try {
        const res = await fetch(`/api/announcements/${id}`, {
            method: 'PUT',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ is_active: isActive === 1 })
        });
        const data = await res.json();
        if (data.status === 'success') {
            loadAnnouncements();
        } else {
            msgToast('error', '操作失败: ' + data.message);
        }
    } catch (e) {
        msgToast('error', '操作失败');
    }
}

// 删除公告
async function deleteAnnouncement(id) {
    const confirmed = await msgConfirm({type: 'danger', title: '删除公告', message: '确定要删除这条公告吗？', confirmText: '删除'});
    if (!confirmed) return;
    
    try {
        const res = await fetch(`/api/announcements/${id}`, { method: 'DELETE' });
        const data = await res.json();
        if (data.status === 'success') {
            loadAnnouncements();
        } else {
            msgToast('error', '删除失败: ' + data.message);
        }
    } catch (e) {
        msgToast('error', '删除失败');
    }
}

// 保存公告
async function saveAnnouncement() {
    const id = document.getElementById('announcement-edit-id').value;
    const title = document.getElementById('announcement-title-input').value.trim();
    
    // 从 Quill 编辑器获取 HTML 内容
    const content = announcementQuill ? announcementQuill.root.innerHTML.trim() : '';
    
    const priority = parseInt(document.getElementById('announcement-priority-input').value) || 0;
    const isActive = document.getElementById('announcement-active-input').checked;
    
    if (!title) {
        msgToast('warning', '请输入公告标题');
        return;
    }
    // 检查内容是否为空（排除空段落）
    const textContent = announcementQuill ? announcementQuill.getText().trim() : '';
    if (!textContent) {
        msgToast('warning', '请输入公告内容');
        return;
    }
    
    try {
        const url = id ? `/api/announcements/${id}` : '/api/announcements';
        const method = id ? 'PUT' : 'POST';
        const body = { title, content, priority, is_active: isActive };
        
        const res = await fetch(url, {
            method,
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify(body)
        });
        const data = await res.json();
        
        if (data.status === 'success') {
            closeAnnouncementEditModal();
            loadAnnouncements();
        } else {
            msgToast('error', '保存失败: ' + data.message);
        }
    } catch (e) {
        msgToast('error', '保存失败');
    }
}

// 点击浮窗外部关闭
document.getElementById('announcement-modal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('announcement-modal')) {
        closeAnnouncementModal();
    }
});

document.getElementById('announcement-edit-modal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('announcement-edit-modal')) {
        closeAnnouncementEditModal();
    }
});

// ==================== 机器人通知配置 ====================
let msgBotConfig = { enabled: true, reply_via_bot: false, user_bot_configured: false };

async function showMsgBotConfigModal() {
    document.getElementById('msg-bot-config-modal').classList.remove('hidden');
    document.getElementById('msg-bot-config-modal').classList.add('flex');
    await loadMsgBotConfig();
}

function closeMsgBotConfigModal() {
    document.getElementById('msg-bot-config-modal').classList.add('hidden');
    document.getElementById('msg-bot-config-modal').classList.remove('flex');
}

async function loadMsgBotConfig() {
    try {
        const res = await fetch('/api/messages/bot_config');
        const data = await res.json();
        if (data.status === 'success') {
            msgBotConfig = data.data;
            document.getElementById('msg-bot-notify-enabled').checked = msgBotConfig.enabled;
            document.getElementById('msg-bot-reply-enabled').checked = msgBotConfig.reply_via_bot;
            
            // 如果统一机器人未配置，禁用回复选项
            if (!msgBotConfig.user_bot_configured) {
                document.getElementById('msg-bot-reply-enabled').disabled = true;
                document.getElementById('msg-bot-reply-enabled').closest('label').classList.add('opacity-50');
                document.getElementById('user-bot-not-configured-hint').classList.remove('hidden');
            } else {
                document.getElementById('msg-bot-reply-enabled').disabled = false;
                document.getElementById('msg-bot-reply-enabled').closest('label').classList.remove('opacity-50');
                document.getElementById('user-bot-not-configured-hint').classList.add('hidden');
            }
        }
    } catch (e) {
        console.error('加载机器人配置失败:', e);
    }
}

async function saveMsgBotConfig() {
    try {
        const enabled = document.getElementById('msg-bot-notify-enabled').checked;
        const reply_via_bot = document.getElementById('msg-bot-reply-enabled').checked;
        
        const res = await fetch('/api/messages/bot_config', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({ enabled, reply_via_bot })
        });
        const data = await res.json();
        
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '保存成功', '机器人通知配置已更新');
            } else {
                msgToast('success', '保存成功');
            }
            closeMsgBotConfigModal();
        } else {
            msgToast('error', '保存失败: ' + data.message);
        }
    } catch (e) {
        msgToast('error', '保存失败');
    }
}

// 🔥 DOM 事件绑定延迟到 DOMContentLoaded
document.addEventListener('DOMContentLoaded', function() {
    const msgBotConfigModal = document.getElementById('msg-bot-config-modal');
    if (msgBotConfigModal) {
        msgBotConfigModal.addEventListener('click', (e) => {
            if (e.target === msgBotConfigModal) {
                closeMsgBotConfigModal();
            }
        });
    }
});

// ==================== 群发消息功能 ====================
let broadcastUsers = [];
let selectedBroadcastUsers = new Set();

async function showBroadcastModal() {
    document.getElementById('broadcast-modal').classList.remove('hidden');
    document.getElementById('broadcast-modal').classList.add('flex');
    document.getElementById('broadcast-content').value = '';
    selectedBroadcastUsers.clear();
    updateBroadcastSelectedCount();
    await loadBroadcastUsers();
}

function closeBroadcastModal() {
    document.getElementById('broadcast-modal').classList.add('hidden');
    document.getElementById('broadcast-modal').classList.remove('flex');
}

async function loadBroadcastUsers() {
    const container = document.getElementById('broadcast-users-container');
    container.innerHTML = '<div class="p-3 text-center text-gray-400 text-sm"><i class="fa-solid fa-spinner fa-spin mr-2"></i>加载用户列表...</div>';
    
    try {
        const res = await fetch('/api/users/directory');
        const data = await res.json();
        
        if (data.status === 'success' && data.users) {
            broadcastUsers = data.users;
            renderBroadcastUsers();
        } else {
            container.innerHTML = '<div class="p-3 text-center text-gray-400 text-sm">加载失败</div>';
        }
    } catch (e) {
        console.error('加载用户列表失败:', e);
        container.innerHTML = '<div class="p-3 text-center text-red-400 text-sm">加载失败</div>';
    }
}

function renderBroadcastUsers() {
    const container = document.getElementById('broadcast-users-container');
    
    if (broadcastUsers.length === 0) {
        container.innerHTML = '<div class="p-4 text-center text-gray-400 text-sm"><i class="fa-solid fa-users-slash mr-2"></i>暂无用户</div>';
        return;
    }
    
    let html = '<div class="divide-y divide-gray-100 dark:divide-white/5">';
    broadcastUsers.forEach(user => {
        const displayName = user.Remark || user.Name || user.Id;
        const isSelected = selectedBroadcastUsers.has(user.Id);
        html += `
            <label class="flex items-center gap-3 p-3 hover:bg-green-50 dark:hover:bg-green-500/10 cursor-pointer transition-all group">
                <input type="checkbox" class="broadcast-user-checkbox w-5 h-5 text-green-500 rounded-lg border-gray-300 focus:ring-2 focus:ring-green-500 focus:ring-offset-0" 
                    data-user-id="${escapeHtml(user.Id)}" ${isSelected ? 'checked' : ''} onchange="toggleBroadcastUser(decodeURIComponent('${safeInlineArg(user.Id)}'))">
                <div class="flex-1 min-w-0">
                    <div class="font-medium text-gray-900 dark:text-white truncate group-hover:text-green-600 dark:group-hover:text-green-400 transition-colors">${escapeHtml(displayName)}</div>
                    <div class="text-xs text-gray-400 truncate">${escapeHtml(user.Id)}</div>
                </div>
                <i class="fa-solid fa-chevron-right text-gray-300 dark:text-gray-600 text-xs opacity-0 group-hover:opacity-100 transition-opacity"></i>
            </label>
        `;
    });
    html += '</div>';
    container.innerHTML = html;
}

function toggleBroadcastUser(userId) {
    if (selectedBroadcastUsers.has(userId)) {
        selectedBroadcastUsers.delete(userId);
    } else {
        selectedBroadcastUsers.add(userId);
    }
    updateBroadcastSelectedCount();
}

function selectAllBroadcastUsers() {
    broadcastUsers.forEach(user => selectedBroadcastUsers.add(user.Id));
    document.querySelectorAll('.broadcast-user-checkbox').forEach(cb => cb.checked = true);
    updateBroadcastSelectedCount();
}

function deselectAllBroadcastUsers() {
    selectedBroadcastUsers.clear();
    document.querySelectorAll('.broadcast-user-checkbox').forEach(cb => cb.checked = false);
    updateBroadcastSelectedCount();
}

function updateBroadcastSelectedCount() {
    const countEl = document.getElementById('broadcast-selected-count');
    const count = selectedBroadcastUsers.size;
    countEl.textContent = `${count} 人`;
    if (count > 0) {
        countEl.classList.remove('bg-green-100', 'dark:bg-green-500/20', 'text-green-600', 'dark:text-green-400');
        countEl.classList.add('bg-green-500', 'text-white');
    } else {
        countEl.classList.add('bg-green-100', 'dark:bg-green-500/20', 'text-green-600', 'dark:text-green-400');
        countEl.classList.remove('bg-green-500', 'text-white');
    }
}

async function sendBroadcast() {
    const content = document.getElementById('broadcast-content').value.trim();
    
    if (selectedBroadcastUsers.size === 0) {
        if (typeof showToast === 'function') {
            showToast('error', '请选择用户', '至少选择一个用户');
        } else {
            msgToast('warning', '请至少选择一个用户');
        }
        return;
    }
    
    if (!content) {
        if (typeof showToast === 'function') {
            showToast('error', '请输入内容', '消息内容不能为空');
        } else {
            msgToast('warning', '请输入消息内容');
        }
        return;
    }
    
    const btn = document.getElementById('broadcast-send-btn');
    btn.disabled = true;
    btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-2"></i>发送中...';
    
    try {
        const res = await fetch('/api/messages/broadcast', {
            method: 'POST',
            headers: { 'Content-Type': 'application/json' },
            body: JSON.stringify({
                user_ids: Array.from(selectedBroadcastUsers),
                content: content
            })
        });
        const data = await res.json();
        
        if (data.status === 'success') {
            if (typeof showToast === 'function') {
                showToast('success', '发送成功', data.message);
            } else {
                msgToast('success', data.message);
            }
            closeBroadcastModal();
            loadConversations();
        } else {
            if (typeof showToast === 'function') {
                showToast('error', '发送失败', data.message);
            } else {
                msgToast('error', '发送失败: ' + data.message);
            }
        }
    } catch (e) {
        console.error('群发失败:', e);
        if (typeof showToast === 'function') {
            showToast('error', '发送失败', '请稍后重试');
        } else {
            msgToast('error', '发送失败');
        }
    } finally {
        btn.disabled = false;
        btn.innerHTML = '<i class="fa-solid fa-paper-plane mr-2"></i>发送';
    }
}

// 点击浮窗外部关闭
document.getElementById('broadcast-modal').addEventListener('click', (e) => {
    if (e.target === document.getElementById('broadcast-modal')) {
        closeBroadcastModal();
    }
});

// ========== 🔔 Toast & Confirm 系统函数 ==========

// Toast 通知
function msgToast(type, message, duration = 3000) {
    let container = document.getElementById('msg-toast-container');
    if (!container) {
        container = document.createElement('div');
        container.id = 'msg-toast-container';
        container.className = 'msg-toast-container';
        document.body.appendChild(container);
    }
    
    const icons = { success: 'fa-circle-check', error: 'fa-circle-xmark', warning: 'fa-triangle-exclamation', info: 'fa-circle-info' };
    const toast = document.createElement('div');
    toast.className = `msg-toast-item ${type}`;
    const icon = document.createElement('i');
    icon.className = `fa-solid ${icons[type] || icons.info}`;
    const text = document.createElement('span');
    text.textContent = String(message || '');
    toast.append(icon, text);
    container.appendChild(toast);
    
    setTimeout(() => {
        toast.style.animation = 'toastOut 0.3s ease forwards';
        setTimeout(() => toast.remove(), 300);
    }, duration);
}

// Confirm 确认框
let msgConfirmResolve = null;
function msgConfirm(options) {
    return new Promise((resolve) => {
        msgConfirmResolve = resolve;
        const container = document.getElementById('msg-confirm-container');
        if (!container) return resolve(false);
        
        const safeType = options.type === 'danger' ? 'danger' : 'warning';
        const icon = safeType === 'danger' ? 'fa-circle-exclamation' : 'fa-triangle-exclamation';
        const btnClass = safeType === 'danger' ? 'danger' : 'primary';
        
        container.innerHTML = `
            <div class="msg-confirm-overlay" onclick="msgConfirmCancel()"></div>
            <div class="msg-confirm-modal">
                <div class="msg-confirm-icon ${safeType}"><i class="fa-solid ${icon}"></i></div>
                <div class="msg-confirm-title">${escapeHtml(options.title || '确认操作')}</div>
                <div class="msg-confirm-message">${escapeHtml(options.message || '')}</div>
                <div class="msg-confirm-buttons">
                    <button class="msg-confirm-btn cancel" onclick="msgConfirmCancel()">${escapeHtml(options.cancelText || '取消')}</button>
                    <button class="msg-confirm-btn ${btnClass}" onclick="msgConfirmOk()">${escapeHtml(options.confirmText || '确定')}</button>
                </div>
            </div>
        `;
    });
}
function msgConfirmOk() {
    const container = document.getElementById('msg-confirm-container');
    if (container) container.innerHTML = '';
    if (msgConfirmResolve) msgConfirmResolve(true);
}
function msgConfirmCancel() {
    const container = document.getElementById('msg-confirm-container');
    if (container) container.innerHTML = '';
    if (msgConfirmResolve) msgConfirmResolve(false);
}
