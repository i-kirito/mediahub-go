window.officialGapGroups = () => ({
    episodeGroupModal: {
        open: false,
        loading: false,
        saving: false,
        series: null,
        groups: [],
        source: 'auto',
        selectedId: '',
        preview: null,
        warning: '',
    },

    async _readGapGroupJson(response, label) {
        const contentType = String(response.headers?.get('content-type') || '').toLowerCase();
        let text = '';
        try {
            text = await response.text();
        } catch (_) {
            throw new Error(`${label}响应读取失败，请稍后重试`);
        }

        let payload = {};
        if (text.trim()) {
            try {
                payload = JSON.parse(text);
            } catch (_) {
                const looksLikeHtml = contentType.includes('text/html')
                    || /^\s*<!doctype\s+html/i.test(text)
                    || /^\s*<html[\s>]/i.test(text);
                const message = looksLikeHtml
                    ? `${label}返回了网页而不是数据；登录可能已失效，请刷新页面或重新登录`
                    : `${label}返回内容无法识别（HTTP ${response.status || '未知'}）`;
                const error = new Error(message);
                error.code = looksLikeHtml ? 'HTML_RESPONSE' : 'INVALID_JSON_RESPONSE';
                error.httpStatus = response.status;
                throw error;
            }
        }

        if (!response.ok) {
            const error = new Error(payload.message || `${label}请求失败（HTTP ${response.status}）`);
            error.code = 'HTTP_ERROR';
            error.httpStatus = response.status;
            throw error;
        }
        if (!payload || typeof payload !== 'object' || Array.isArray(payload)) {
            throw new Error(`${label}返回格式异常`);
        }
        return payload;
    },

    async openEpisodeGroupModal(series) {
        const initialSource = ['auto', 'standard', 'episode_group'].includes(series?.episode_setting_source)
            ? series.episode_setting_source
            : 'auto';
        this.episodeGroupModal = {
            open: true,
            loading: true,
            saving: false,
            series,
            source: initialSource,
            selectedId: series?.episode_group_id || '',
            groups: [],
            preview: null,
            warning: '',
        };
        try {
            const url = `/api/gaps/series/${encodeURIComponent(series.series_id)}/episode-groups?tmdb_id=${encodeURIComponent(series.tmdb_id)}&_t=${Date.now()}`;
            const response = await fetch(url, { cache: 'no-store' });
            const result = await this._readGapGroupJson(response, '剧集组列表');
            if (result.status !== 'success') {
                // “强制 TMDB 默认季集”不依赖剧集组目录。TMDB 目录暂时失败时，
                // 仍允许打开并保存默认集序偏好，避免把列表故障扩大成保存故障。
                this.episodeGroupModal.warning = result.message || 'TMDB 剧集组列表暂时不可用';
                return;
            }

            this.episodeGroupModal.groups = Array.isArray(result.data?.groups) ? result.data.groups : [];
            const current = result.data?.current || {};
            const currentSource = ['auto', 'standard', 'episode_group'].includes(current.episode_source)
                ? current.episode_source
                : this.episodeGroupModal.source;
            this.episodeGroupModal.source = currentSource;
            this.episodeGroupModal.selectedId = current.episode_group_id || this.episodeGroupModal.selectedId;
            if (this.episodeGroupModal.source === 'episode_group' && this.episodeGroupModal.selectedId) {
                await this.loadEpisodeGroupPreview(this.episodeGroupModal.selectedId);
            }
        } catch (error) {
            this.episodeGroupModal.warning = error?.message || '剧集组列表暂时不可用';
        } finally {
            this.episodeGroupModal.loading = false;
        }
    },

    closeEpisodeGroupModal() {
        if (!this.episodeGroupModal.saving) this.episodeGroupModal.open = false;
    },

    chooseEpisodeSource(source) {
        this.episodeGroupModal.source = source;
        if (source !== 'episode_group') this.episodeGroupModal.preview = null;
    },

    async chooseEpisodeGroup(groupId) {
        this.episodeGroupModal.source = 'episode_group';
        this.episodeGroupModal.selectedId = groupId;
        await this.loadEpisodeGroupPreview(groupId);
    },

    async loadEpisodeGroupPreview(groupId) {
        const modal = this.episodeGroupModal;
        modal.preview = null;
        try {
            const response = await fetch(`/api/gaps/episode-groups/${encodeURIComponent(groupId)}/preview?_t=${Date.now()}`, { cache: 'no-store' });
            const result = await this._readGapGroupJson(response, '剧集组预览');
            if (result.status !== 'success') throw new Error(result.message || '预览失败');
            if (this.episodeGroupModal === modal && modal.source === 'episode_group' && modal.selectedId === groupId) {
                modal.preview = result.data;
            }
        } catch (error) {
            this.showToast('error', '预览加载失败', error.message || '请稍后重试');
        }
    },

    async saveEpisodeGroup() {
        const modal = this.episodeGroupModal;
        if (!modal.series || modal.saving) return;
        if (modal.source === 'episode_group' && !modal.selectedId) {
            this.showToast('warning', '请选择剧集组');
            return;
        }
        modal.saving = true;
        try {
            const response = await fetch(`/api/gaps/series/${encodeURIComponent(modal.series.series_id)}/episode-group`, {
                method: 'POST',
                headers: {'Content-Type': 'application/json'},
                body: JSON.stringify({
                    tmdb_id: modal.series.tmdb_id,
                    series_name: modal.series.series_name,
                    episode_source: modal.source,
                    episode_group_id: modal.source === 'episode_group' ? modal.selectedId : '',
                }),
            });
            const result = await this._readGapGroupJson(response, '保存集序');
            if (result.status !== 'success') throw new Error(result.message || '保存失败');

            const current = result.data?.current || result.data || {};
            modal.series.episode_setting_source = current.episode_source || modal.source;
            modal.series.episode_group_id = current.episode_group_id || '';
            modal.series.episode_group_name = current.episode_group_name || '';
            modal.open = false;
            this.showToast('success', '集序配置已保存', '重新扫描后将按新集序检查缺集');
        } catch (error) {
            this.showToast('error', '保存失败', error.message || '请稍后重试');
        } finally {
            modal.saving = false;
        }
    },
});
