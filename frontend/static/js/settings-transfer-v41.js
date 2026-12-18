(() => {
    if (window.__epTransferSettingsV41Loaded) return;
    window.__epTransferSettingsV41Loaded = true;

    const API_PATH = '/api/system/transfer-settings';

    function setText(id, value) {
        const element = document.getElementById(id);
        if (element) element.textContent = value;
    }

    function setTexts(ids, value) {
        ids.forEach((id) => setText(id, value));
    }

    function notify(message, type) {
        if (typeof showSettingsToast === 'function') {
            showSettingsToast(message, type);
            return;
        }
        if (typeof showToast === 'function') {
            try {
                showToast(type, message, '');
                return;
            } catch (_error) {
                try {
                    showToast(type, message);
                    return;
                } catch (_ignored) {}
            }
        }
        console[type === 'error' ? 'error' : 'log'](message);
    }

    async function readJson(response) {
        let payload = {};
        try {
            payload = await response.json();
        } catch (_error) {
            throw new Error(`请求失败（HTTP ${response.status}）`);
        }
        if (!response.ok || payload.status !== 'success') {
            throw new Error(payload.message || `请求失败（HTTP ${response.status}）`);
        }
        return payload;
    }

    async function loadTransferSettingsV41() {
        try {
            const response = await fetch(`${API_PATH}?_t=${Date.now()}`, {
                cache: 'no-store',
            });
            const payload = await readJson(response);
            const cloud115 = payload.data?.cloud115 || {};
            const clouddrive = payload.data?.clouddrive || {};
            const urlInput = document.getElementById('clouddrive_url');
            const tokenInput = document.getElementById('clouddrive_token');
            const cloudStatus = cloud115.plugin_configured
                ? `官方插件已接管 · ${Number(cloud115.folder_count || 0)} 个目录`
                : (cloud115.configured ? '沿用旧配置回退' : '尚未配置');
            const cloudFolder = (
                `默认目录：${String(cloud115.folder_name || '根目录')} ` +
                `(${String(cloud115.folder_id || '0')})`
            );
            const driveStatus = clouddrive.url && clouddrive.token_configured
                ? '地址与 Token 均已设置'
                : '配置尚未完整';

            setTexts(
                [
                    'settings-cloud115-status',
                    'refineModalCloud115Status',
                    'refinePageCloud115Status',
                ],
                cloudStatus,
            );
            setTexts(
                [
                    'settings-cloud115-folder',
                    'refineModalCloud115Folder',
                    'refinePageCloud115Folder',
                ],
                cloudFolder,
            );
            setText(
                'settings-clouddrive-token-status',
                `当前：${clouddrive.token_configured ? '已设置' : '未设置'}`,
            );
            setTexts(
                ['refineModalCloudDriveStatus', 'refinePageCloudDriveStatus'],
                driveStatus,
            );
            if (urlInput) urlInput.value = clouddrive.url || '';
            if (tokenInput) tokenInput.value = '';
        } catch (error) {
            console.error('[设置] 媒体转存配置读取失败:', error);
            setTexts(
                [
                    'settings-cloud115-status',
                    'refineModalCloud115Status',
                    'refinePageCloud115Status',
                ],
                '读取失败',
            );
            setText('settings-clouddrive-token-status', '当前：读取失败');
            setTexts(
                ['refineModalCloudDriveStatus', 'refinePageCloudDriveStatus'],
                '读取失败',
            );
        }
    }

    async function saveTransferSettingsV41(button) {
        const originalHtml = button?.innerHTML || '';
        if (button) {
            button.disabled = true;
            button.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 保存中...';
        }
        try {
            const response = await fetch(API_PATH, {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    clouddrive_url: document.getElementById('clouddrive_url')?.value || '',
                    clouddrive_token: document.getElementById('clouddrive_token')?.value || '',
                }),
            });
            const payload = await readJson(response);
            await loadTransferSettingsV41();
            notify(payload.message || '媒体转存设置已保存', 'success');
        } catch (error) {
            notify(error.message || '媒体转存设置保存失败', 'error');
        } finally {
            if (button) {
                button.disabled = false;
                button.innerHTML = originalHtml;
            }
        }
    }

    async function testCloudDriveConnectionV41(button) {
        const originalHtml = button?.innerHTML || '';
        if (button) {
            button.disabled = true;
            button.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i> 测试中...';
        }
        try {
            const response = await fetch(`${API_PATH}/test`, {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    clouddrive_url: document.getElementById('clouddrive_url')?.value || '',
                    clouddrive_token: document.getElementById('clouddrive_token')?.value || '',
                }),
            });
            const payload = await readJson(response);
            notify(payload.message || 'CloudDrive2 连接正常', 'success');
        } catch (error) {
            notify(error.message || 'CloudDrive2 测试失败', 'error');
        } finally {
            if (button) {
                button.disabled = false;
                button.innerHTML = originalHtml;
            }
        }
    }

    window.loadTransferSettingsV41 = loadTransferSettingsV41;
    window.saveTransferSettingsV41 = saveTransferSettingsV41;
    window.testCloudDriveConnectionV41 = testCloudDriveConnectionV41;
    if (document.readyState === 'loading') {
        document.addEventListener('DOMContentLoaded', loadTransferSettingsV41);
    } else {
        void loadTransferSettingsV41();
    }
})();
