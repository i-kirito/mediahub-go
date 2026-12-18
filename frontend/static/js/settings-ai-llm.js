// Unified AI LLM Settings (shared by Request AI Assistant & Gaps AI Import)
// Asset Version: ai-llm-v2-20261205
(function () {
    function _el(id) {
        return document.getElementById(id);
    }

    function _notify(msg, type) {
        if (typeof window.showSettingsToast === 'function') {
            window.showSettingsToast(msg, type || 'success');
        } else {
            alert(msg);
        }
    }

    function _renderAiLlmState(data) {
        if (!data || typeof data !== 'object') return;
        const nameEl = _el('ai_llm_name');
        const urlEl = _el('ai_llm_base_url');
        const modelEl = _el('ai_llm_model');
        const keyEl = _el('ai_llm_api_key');
        const keyHint = _el('ai-llm-key-hint');
        const badge = _el('ai-llm-status-badge');
        const chainEl = _el('ai-llm-candidates-info');

        if (nameEl) nameEl.value = data.name || '';
        if (urlEl) urlEl.value = data.base_url || '';
        if (modelEl) modelEl.value = data.model || '';
        if (keyEl) {
            keyEl.value = '';
            keyEl.placeholder = data.has_api_key
                ? `已配置 (${data.api_key_masked || '••••'})，留空保存则保留原密钥`
                : '请输入 OpenAI 兼容接口 API Key';
        }
        if (keyHint) {
            keyHint.textContent = data.has_api_key
                ? `当前已保存密钥：${data.api_key_masked || '••••'}（留空保存将保留原密钥不覆盖）`
                : '尚未保存主通道密钥，请填写 API Key 后保存';
        }
        if (badge) {
            if (data.has_api_key && data.base_url) {
                badge.textContent = data.env_override ? '环境变量覆盖中' : '主通道已就绪';
                badge.className = 'ml-auto text-[10px] font-bold px-2 py-0.5 rounded-full bg-emerald-50 text-emerald-600 dark:bg-emerald-500/10 dark:text-emerald-400';
            } else {
                badge.textContent = '待配置';
                badge.className = 'ml-auto text-[10px] font-bold px-2 py-0.5 rounded-full bg-amber-50 text-amber-600 dark:bg-amber-500/10 dark:text-amber-400';
            }
        }
        if (chainEl) {
            const cands = Array.isArray(data.active_candidates) ? data.active_candidates : [];
            if (cands.length) {
                chainEl.textContent = '生效链路：' + cands.map(c => `${c.name || 'ai'} (${c.model || ''})`).join(' → ');
            } else {
                chainEl.textContent = '生效链路：暂无可用 AI 模型（将回退为规则引擎）';
            }
        }
    }

    async function loadAiLlmSettings() {
        const card = _el('ai-llm-settings-card');
        if (!card) return;
        try {
            const res = await fetch('/api/settings/ai-llm', {
                headers: { Accept: 'application/json' },
                cache: 'no-store',
            });
            if (res.status === 401 || res.status === 403) {
                card.classList.add('hidden');
                return;
            }
            const body = await res.json();
            if (res.ok && body.status === 'success' && body.data) {
                _renderAiLlmState(body.data);
            }
        } catch (err) {
            console.warn('[AI-LLM] load failed:', err);
        }
    }

    async function saveAiLlmSettings() {
        const btn = _el('ai-llm-save-btn');
        const payload = {
            name: (_el('ai_llm_name')?.value || '').trim(),
            base_url: (_el('ai_llm_base_url')?.value || '').trim(),
            model: (_el('ai_llm_model')?.value || '').trim(),
            api_key: (_el('ai_llm_api_key')?.value || '').trim(),
        };
        if (!payload.base_url || !payload.model) {
            _notify('请填写 Base URL 和模型名称', 'error');
            return;
        }
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1.5"></i>保存中...';
        }
        try {
            const res = await fetch('/api/settings/ai-llm', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                body: JSON.stringify(payload),
            });
            const body = await res.json();
            if (!res.ok || body.status !== 'success') {
                throw new Error(body.detail || body.message || '保存失败');
            }
            _renderAiLlmState(body.data);
            _notify(body.message || 'AI LLM 配置已保存并立即生效', 'success');
        } catch (err) {
            _notify(err.message || '保存 AI LLM 配置失败', 'error');
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = '<i class="fa-solid fa-floppy-disk mr-1.5"></i>保存 AI 配置';
            }
        }
    }

    async function testAiLlmSettings() {
        const btn = _el('ai-llm-test-btn');
        const box = _el('ai-llm-test-result');
        const payload = {
            name: (_el('ai_llm_name')?.value || '').trim(),
            base_url: (_el('ai_llm_base_url')?.value || '').trim(),
            model: (_el('ai_llm_model')?.value || '').trim(),
            api_key: (_el('ai_llm_api_key')?.value || '').trim(),
        };
        if (btn) {
            btn.disabled = true;
            btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1.5"></i>测试中...';
        }
        if (box) {
            box.className = 'text-[12px] font-medium px-3 py-2 rounded-xl border bg-gray-50 text-gray-600 border-gray-100 dark:bg-white/5 dark:text-gray-300 dark:border-white/5';
            box.textContent = '正在向模型接口发送连通性测试请求...';
            box.classList.remove('hidden');
        }
        try {
            const res = await fetch('/api/settings/ai-llm/test', {
                method: 'POST',
                headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
                body: JSON.stringify(payload),
            });
            const body = await res.json();
            const d = body.data || {};
            if (res.ok && body.status === 'success' && d.ok) {
                if (box) {
                    box.className = 'text-[12px] font-medium px-3 py-2 rounded-xl border bg-emerald-50 text-emerald-600 border-emerald-100 dark:bg-emerald-500/10 dark:text-emerald-400 dark:border-emerald-500/20';
                    box.textContent = `✓ ${d.message || '连接成功'} · 模型: ${d.model || payload.model}`;
                }
                _notify(d.message || '模型连接测试成功', 'success');
            } else {
                const msg = body.detail || body.message || d.message || '连接测试失败';
                if (box) {
                    box.className = 'text-[12px] font-medium px-3 py-2 rounded-xl border bg-rose-50 text-rose-600 border-rose-100 dark:bg-rose-500/10 dark:text-rose-400 dark:border-rose-500/20';
                    box.textContent = `✕ ${msg}`;
                }
                _notify(msg, 'error');
            }
        } catch (err) {
            const msg = err.message || '连接测试异常';
            if (box) {
                box.className = 'text-[12px] font-medium px-3 py-2 rounded-xl border bg-rose-50 text-rose-600 border-rose-100 dark:bg-rose-500/10 dark:text-rose-400 dark:border-rose-500/20';
                box.textContent = `✕ ${msg}`;
            }
            _notify(msg, 'error');
        } finally {
            if (btn) {
                btn.disabled = false;
                btn.innerHTML = '<i class="fa-solid fa-plug-circle-check mr-1.5"></i>测试连接';
            }
        }
    }

    window.loadAiLlmSettings = loadAiLlmSettings;
    window.saveAiLlmSettings = saveAiLlmSettings;
    window.testAiLlmSettings = testAiLlmSettings;

    document.addEventListener('DOMContentLoaded', () => {
        loadAiLlmSettings();
    });
})();
