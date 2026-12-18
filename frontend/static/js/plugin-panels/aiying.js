(() => {
    const panel = document.getElementById('aiying-panel');
    const config = panel.querySelector('[data-aiying-form="config"]');
    const login = panel.querySelector('[data-aiying-form="verify_code"]');
    const feedback = panel.querySelector('[data-aiying-feedback]');
    const results = panel.querySelector('[data-aiying-results]');

    async function request(action, payload) {
        const options = { credentials: 'same-origin' };
        if (payload !== undefined) {
            options.method = 'POST';
            options.headers = { 'Content-Type': 'application/json' };
            options.body = JSON.stringify(payload);
        }
        const response = await fetch('/api/plugins/aiying/' + action, options);
        const body = await response.json();
        if (!response.ok || body.status !== 'success') {
            const reasons = {
                disabled: '爱影插件未启用', unauthorized: '请先登录爱影',
                quota_exhausted: '搜索配额已用完', rate_limited: '爱影搜索限流中', timeout: '搜索超时'
            };
            throw new Error(reasons[body.code] || body.message || body.detail || body.error || '操作失败');
        }
        return body;
    }

    async function refreshStatus() {
        const { data } = await request('status');
        const state = {
            signed_out: '尚未登录', session_saved: '会话已保存，等待搜索验证',
            authorized: '已授权', unauthorized: '会话已失效'
        };
        const quota = data.quota || {};
        const parts = [
            data.enabled ? '已启用' : '已停用',
            state[data.authorization] || '状态未知',
            data.connected ? '连接中' : '',
            '今日已搜索 ' + (quota.queries_today || 0) + (data.daily_quota_limit ? ' / ' + data.daily_quota_limit : ' 次')
        ];
        if (quota.bot_remaining != null) parts.push('机器人剩余 ' + quota.bot_remaining + ' 次');
        if (quota.backoff_until) parts.push('退避至 ' + new Date(quota.backoff_until).toLocaleString());
        panel.querySelector('[data-aiying-status]').textContent = parts.filter(Boolean).join(' · ');
    }

    async function run(action) {
        const buttons = [...panel.querySelectorAll('button:not([data-aiying-close])')];
        if (buttons.some(button => button.disabled)) return;
        buttons.forEach(button => { button.disabled = true; });
        feedback.textContent = '处理中…';
        try {
            feedback.textContent = await action();
            await refreshStatus();
        } catch (error) {
            feedback.textContent = error.message;
            try { await refreshStatus(); } catch (_) { /* Preserve the operation error. */ }
        } finally {
            buttons.forEach(button => { button.disabled = false; });
        }
    }

    config.addEventListener('submit', event => {
        event.preventDefault();
        run(async () => {
            const values = Object.fromEntries(new FormData(config));
            for (const key of ['api_id', 'timeout_seconds', 'max_pages', 'min_interval_seconds', 'daily_quota_limit']) {
                values[key] = Number(values[key]);
            }
            values.enabled = config.elements.enabled.checked;
            values.allow_whole_season_for_partial = config.elements.allow_whole_season_for_partial.checked;
            await request('config', values);
            config.elements.api_hash.value = '';
            if (typeof window.loadPlugins === 'function') await window.loadPlugins();
            return '配置已保存';
        });
    });

    for (const action of ['import_telethon', 'verify_code', 'search']) {
        const form = panel.querySelector('[data-aiying-form="' + action + '"]');
        form.addEventListener('submit', event => {
            event.preventDefault();
            run(async () => {
                const values = Object.fromEntries(new FormData(form));
                if (action === 'search') {
                    results.replaceChildren();
                    values.limit = 20;
                }
                const response = await request(action, values);
                for (const key of ['session_string', 'path', 'code', 'password']) {
                    if (form.elements[key]) form.elements[key].value = '';
                }
                if (action !== 'search') return '会话已保存';
                for (const item of response.data || []) {
                    const row = document.createElement('li');
                    row.textContent = [item.title, item.resource_kind === 'ed2k' ? 'ED2K' : '115 分享', item.share_size, item.remark]
                        .filter(Boolean).join(' · ');
                    results.appendChild(row);
                }
                return results.childElementCount ? '找到 ' + results.childElementCount + ' 条资源' : '暂无匹配资源';
            });
        });
    }

    panel.querySelector('[data-aiying-send-code]').addEventListener('click', () => run(async () => {
        await request('send_code', { phone: login.elements.phone.value.trim() });
        login.elements.code.focus();
        return '验证码已发送';
    }));
    panel.querySelector('[data-aiying-logout]').addEventListener('click', () => run(async () => {
        await request('logout', {});
        login.reset();
        results.replaceChildren();
        return '本机会话已清除';
    }));
    panel.querySelector('[data-aiying-close]').addEventListener('click', () => panel.close());
    panel.addEventListener('close', () => {
        config.elements.api_hash.value = '';
        login.reset();
        panel.querySelector('[data-aiying-form="import_telethon"]').reset();
    });

    window.PluginPanelLoader.register('aiying', { open: async () => {
        feedback.textContent = '';
        results.replaceChildren();
        const { config: values } = await request('config');
        for (const field of config.elements) {
            if (field.type === 'checkbox') field.checked = Boolean(values[field.name]);
            else if (field.name) field.value = field.name === 'api_hash' ? '' : (values[field.name] ?? '');
        }
        await refreshStatus();
        if (!panel.open) panel.showModal();
    } });
})();
