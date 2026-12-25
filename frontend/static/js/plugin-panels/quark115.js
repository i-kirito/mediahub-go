(function () {
  'use strict';

  const state = { status: null, files: [], series: [], selected: '', jobs: [], timer: null, qr: { token: '', timer: null, objectUrl: '', gen: 0 } };

  const esc = value => String(value ?? '').replace(/[&<>'"]/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[ch]));
  const fmt = bytes => {
    let size = Number(bytes || 0);
    const units = ['B', 'KB', 'MB', 'GB', 'TB'];
    for (const unit of units) {
      if (size < 1024 || unit === 'TB') return unit === 'B' ? `${Math.round(size)}B` : `${size.toFixed(1)}${unit}`;
      size /= 1024;
    }
    return `${size.toFixed(1)}TB`;
  };

  async function api(path, options = {}) {
    const response = await fetch(`/api/plugins/quark115${path}`, {
      credentials: 'same-origin',
      headers: { 'Accept': 'application/json', 'Content-Type': 'application/json' },
      ...options,
    });
    const data = await response.json().catch(() => ({}));
    if (!response.ok || data.status === 'error' || data.success === false) {
      throw new Error(data.message || data.msg || data.detail || data.error || `HTTP ${response.status}`);
    }
    return data;
  }

  function message(text, type = 'info') {
    const box = document.getElementById('q115-message');
    if (!box) return;
    if (!text) { box.classList.add('hidden'); box.innerHTML = ''; return; }
    const tone = type === 'error'
      ? 'bg-red-50 dark:bg-red-500/10 text-red-600 dark:text-red-300 border-red-200/60 dark:border-red-500/20'
      : type === 'success'
        ? 'bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-300 border-emerald-200/60 dark:border-emerald-500/20'
        : 'bg-sky-50 dark:bg-sky-500/10 text-sky-600 dark:text-sky-300 border-sky-200/60 dark:border-sky-500/20';
    box.className = `shrink-0 px-4 sm:px-6 pt-3`;
    box.innerHTML = `<div class="rounded-xl border px-3 py-2 text-[11px] font-bold ${tone}">${esc(text)}</div>`;
  }

  window.openQuark115Panel = async function () {
    const modal = document.getElementById('quark115-panel-modal');
    if (!modal) return;
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    if (state.timer) clearInterval(state.timer);
    state.timer = setInterval(() => {
      if (!modal.classList.contains('hidden')) q115LoadJobs().catch(() => {});
    }, 4000);
    q115Reload();
  };

  window.closeQuark115Panel = function () {
    const modal = document.getElementById('quark115-panel-modal');
    if (!modal) return;
    q115QrStop();
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    if (state.timer) { clearInterval(state.timer); state.timer = null; }
  };

  window.q115Reload = async function () {
    // 历史任务列表独立优先加载，不被慢接口 /status 或 /series 阻塞
    const jobsP = q115LoadJobs().catch(err => message(err.message, 'error'));
    const statusP = api('/status').then(status => {
      state.status = status;
      q115RenderStatus();
    }).catch(err => message(err.message, 'error'));
    const seriesP = api('/series').then(series => {
      state.series = series.items || [];
      q115RenderSeries();
      q115SelectSeries();
    }).catch(err => message(err.message, 'error'));
    await Promise.allSettled([jobsP, statusP, seriesP]);
  };

  function q115RenderStatus() {
    const box = document.getElementById('q115-status-pills');
    const status = state.status || {};
    const quark = status.quark || {};
    const pills = [
      { ok: status.cookie_configured, text: status.cookie_configured ? (quark.ok ? (quark.nickname || '夸克已登录') : 'Cookie 待验证') : '未配置 Cookie' },
      { ok: status.cloud_ok, text: status.cloud_ok ? '115 挂载正常' : '115 挂载缺失' },
      { ok: status.worker_alive, text: status.worker_alive ? '队列运行中' : '队列未启动' },
    ];
    box.innerHTML = pills.map(pill => `
      <span class="inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[10px] font-black border ${pill.ok ? 'bg-emerald-50 text-emerald-600 border-emerald-200/60 dark:bg-emerald-500/10 dark:text-emerald-300 dark:border-emerald-500/20' : 'bg-gray-100 text-gray-500 border-gray-200 dark:bg-white/5 dark:text-gray-400 dark:border-white/10'}">
        <i class="fa-solid ${pill.ok ? 'fa-circle-check' : 'fa-circle-exclamation'}"></i>${esc(pill.text)}
      </span>`).join('');
  }

  window.q115Parse = async function () {
    const input = document.getElementById('q115-share');
    const share = (input.value || '').trim();
    if (!share) { message('请先粘贴夸克分享链接', 'error'); return; }
    const button = document.getElementById('q115-parse-btn');
    button.disabled = true;
    button.innerHTML = '<i class="fa-solid fa-spinner fa-spin mr-1"></i>解析中';
    message('');
    try {
      const data = await api('/parse', { method: 'POST', body: JSON.stringify({ share }) });
      state.files = data.files || [];
      document.getElementById('q115-share-meta').textContent = `${data.title || '夸克分享'} · ${state.files.length} 个视频`;
      q115RenderFiles();
      message(`解析完成：${state.files.length} 个视频文件`, 'success');
    } catch (error) {
      message(error.message, 'error');
    } finally {
      button.disabled = false;
      button.innerHTML = '<i class="fa-solid fa-magnifying-glass mr-1"></i>解析';
    }
  };

  function q115RenderFiles() {
    const box = document.getElementById('q115-files-box');
    const body = document.getElementById('q115-files-body');
    box.classList.toggle('hidden', !state.files.length);
    document.getElementById('q115-files-count').textContent = state.files.length ? `共 ${state.files.length} 个` : '';
    body.innerHTML = state.files.map((file, index) => `
      <tr class="border-t border-gray-50 dark:border-white/5">
        <td class="p-2 align-middle"><input type="checkbox" data-q115-file="${index}" checked class="w-3.5 h-3.5 q115-checkbox"></td>
        <td class="p-2">
          <div class="font-bold text-gray-700 dark:text-gray-200 break-all">${esc(file.name)}</div>
          <div class="text-[10px] text-gray-400 break-all">${esc(file.path)}</div>
        </td>
        <td class="p-2 text-gray-500 whitespace-nowrap">${esc(file.size_text || fmt(file.size))}</td>
        <td class="p-2"><input type="number" min="0" max="99" data-q115-season="${index}" value="${file.season || ''}" class="w-14 rounded-lg bg-gray-100 dark:bg-black/30 border border-transparent px-1.5 py-1 text-[11px]"></td>
        <td class="p-2"><input type="number" min="0" max="9999" data-q115-episode="${index}" value="${file.episode || ''}" class="w-16 rounded-lg bg-gray-100 dark:bg-black/30 border border-transparent px-1.5 py-1 text-[11px]"></td>
      </tr>`).join('');
  }

  window.q115ToggleAll = function (checked) {
    document.querySelectorAll('[data-q115-file]').forEach(input => { input.checked = checked; });
  };

  window.q115RenderSeries = function () {
    const select = document.getElementById('q115-series');
    const query = (document.getElementById('q115-series-search').value || '').trim().toLowerCase();
    const current = state.selected || select.value;
    const options = state.series.filter(item => !query || item.name.toLowerCase().includes(query));
    select.innerHTML = '<option value="">选择缺失剧集…</option>' + options.map(item =>
      `<option value="${esc(item.series_id)}">${esc(item.name)}（缺 ${item.gap_count}）</option>`).join('');
    if (current && options.some(item => item.series_id === current)) select.value = current;
  };

  window.q115SelectSeries = function () {
    const select = document.getElementById('q115-series');
    state.selected = select.value;
    const series = state.series.find(item => item.series_id === state.selected);
    const info = document.getElementById('q115-series-info');
    const gaps = document.getElementById('q115-gaps');
    if (!series) {
      info.textContent = '';
      gaps.innerHTML = '';
      return;
    }
    info.innerHTML = `<i class="fa-solid fa-circle-info mr-1 text-sky-400"></i>${esc(series.name)} · ${esc(series.library || '')} ${series.year ? '· ' + esc(series.year) : ''} · 缺口 ${series.gap_count} 集`;
    gaps.innerHTML = (series.gaps || []).slice(0, 200).map(gap =>
      `<span class="rounded-md bg-amber-50 dark:bg-amber-500/10 text-amber-600 dark:text-amber-300 px-1.5 py-0.5 text-[10px] font-bold">S${String(gap.s).padStart(2, '0')}E${String(gap.e).padStart(3, '0')}</span>`).join('');
  };

  window.q115AutoMatch = function () {
    const series = state.series.find(item => item.series_id === state.selected);
    if (!series) { message('请先选择目标剧集', 'error'); return; }
    const selectedRows = Array.from(document.querySelectorAll('[data-q115-file]'))
      .map(input => ({ input, index: Number(input.dataset.q115File) }))
      .filter(row => row.input.checked);
    if (!selectedRows.length) { message('请先勾选文件', 'error'); return; }
    const pool = (series.gaps || []).slice();
    const used = new Set();
    let missing = 0;
    for (const row of selectedRows) {
      const seasonInput = document.querySelector(`[data-q115-season="${row.index}"]`);
      const episodeInput = document.querySelector(`[data-q115-episode="${row.index}"]`);
      let season = Number(seasonInput.value || 0);
      let episode = Number(episodeInput.value || 0);
      if (season > 0 && episode > 0) {
        used.add(`${season}:${episode}`);
        continue;
      }
      const gap = pool.find(item => !used.has(`${item.s}:${item.e}`));
      if (!gap) { missing++; continue; }
      used.add(`${gap.s}:${gap.e}`);
      seasonInput.value = gap.s;
      episodeInput.value = gap.e;
    }
    message(missing ? `已自动匹配，仍有 ${missing} 个文件没有可用缺口` : '已按缺口自动匹配', missing ? 'info' : 'success');
  };

  window.q115CreateJob = async function () {
    if (!state.selected) { message('请先选择目标剧集', 'error'); return; }
    const share = (document.getElementById('q115-share').value || '').trim();
    if (!share) { message('请先粘贴夸克分享链接', 'error'); return; }
    const items = [];
    for (const input of document.querySelectorAll('[data-q115-file]')) {
      if (!input.checked) continue;
      const index = Number(input.dataset.q115File);
      const file = state.files[index];
      const season = Number(document.querySelector(`[data-q115-season="${index}"]`).value || 0);
      const episode = Number(document.querySelector(`[data-q115-episode="${index}"]`).value || 0);
      if (!file || season <= 0 || episode <= 0) { message('存在未填写季/集的文件', 'error'); return; }
      items.push({ fid: file.fid, fid_token: file.fid_token, name: file.name, size: file.size, season, episode });
    }
    if (!items.length) { message('请先勾选文件', 'error'); return; }
    const button = document.getElementById('q115-create-btn');
    button.disabled = true;
    try {
      const data = await api('/jobs', {
        method: 'POST',
        body: JSON.stringify({ share_url: share, series_id: state.selected, items }),
      });
      message(`任务已创建：${data.id.slice(0, 8)}`, 'success');
      await q115LoadJobs();
    } catch (error) {
      message(error.message, 'error');
    } finally {
      button.disabled = false;
    }
  };

  window.q115LoadJobs = async function () {
    const data = await api('/jobs');
    state.jobs = data.items || [];
    q115RenderJobs();
  };

  function statusTone(status) {
    return ({
      done: 'text-emerald-600 dark:text-emerald-300',
      partial: 'text-amber-600 dark:text-amber-300',
      failed: 'text-red-600 dark:text-red-300',
      running: 'text-sky-600 dark:text-sky-300',
      queued: 'text-gray-500',
      canceled: 'text-gray-400',
    })[status] || 'text-gray-500';
  }

  function q115RenderJobs() {
    const box = document.getElementById('q115-jobs');
    if (!state.jobs.length) {
      box.innerHTML = '<p class="text-[11px] text-gray-400 py-3 text-center">暂无任务</p>';
      return;
    }
    box.innerHTML = state.jobs.map(job => {
      const total = job.total || 0;
      const finished = (job.done || 0) + (job.failed || 0);
      const percent = total ? Math.round(finished * 100 / total) : 0;
      const running = job.status === 'running';
      const cancel = running || job.status === 'queued'
        ? `<button type="button" data-job-id="${esc(job.id)}" onclick="q115Cancel(this.dataset.jobId)" class="text-[10px] text-red-500 font-bold">取消</button>` : '';
      const retry = job.status === 'partial' || job.status === 'failed' || job.status === 'canceled'
        ? `<button type="button" data-job-id="${esc(job.id)}" onclick="q115Retry(this.dataset.jobId)" class="text-[10px] text-sky-500 font-bold">重试</button>` : '';
      return `<div class="rounded-xl border border-gray-100 dark:border-white/5 p-3">
        <div class="flex items-center gap-2">
          <span class="text-[11px] font-black text-gray-800 dark:text-gray-100 truncate">${esc(job.series_name)}</span>
          <span class="text-[10px] font-bold ${statusTone(job.status)}">${esc(job.status)}</span>
          <span class="ml-auto text-[10px] text-gray-400">${job.done || 0}/${job.failed || 0}/${total}</span>
          ${cancel}${retry}
        </div>
        <div class="mt-2 h-1.5 rounded-full bg-gray-100 dark:bg-white/10 overflow-hidden"><div class="h-full rounded-full ${job.status === 'failed' ? 'bg-red-400' : job.status === 'partial' ? 'bg-amber-400' : 'bg-sky-500'}" style="width:${percent}%"></div></div>
        ${job.error ? `<div class="mt-1 text-[10px] text-red-500 break-all">${esc(job.error)}</div>` : ''}
      </div>`;
    }).join('');
  }

  window.q115Cancel = async function (jobId) {
    try { await api(`/jobs/${jobId}/cancel`, { method: 'POST' }); await q115LoadJobs(); }
    catch (error) { message(error.message, 'error'); }
  };

  window.q115Retry = async function (jobId) {
    try {
      const data = await api(`/jobs/${jobId}/retry`, { method: 'POST' });
      message(`已重置 ${data.reset} 个失败项`, 'success');
      await q115LoadJobs();
    } catch (error) { message(error.message, 'error'); }
  };

  function q115QrStop() {
    state.qr.gen += 1;
    if (state.qr.timer) { clearInterval(state.qr.timer); state.qr.timer = null; }
    if (state.qr.objectUrl) {
      URL.revokeObjectURL(state.qr.objectUrl);
      state.qr.objectUrl = '';
    }
    state.qr.token = '';
  }

  function q115QrStatus(text, tone = 'muted') {
    const box = document.getElementById('q115-qr-status');
    if (!box) return;
    box.className = `text-[12px] font-bold text-center ${tone === 'error' ? 'text-red-500' : tone === 'success' ? 'text-emerald-500' : tone === 'active' ? 'text-sky-500' : 'text-gray-500 dark:text-gray-400'}`;
    box.textContent = text;
  }

  window.q115QrOpen = function () {
    const modal = document.getElementById('q115-qr-modal');
    if (!modal) return;
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    q115QrStart();
  };

  window.q115QrClose = function () {
    q115QrStop();
    const modal = document.getElementById('q115-qr-modal');
    if (!modal) return;
    modal.classList.add('hidden');
    modal.classList.remove('flex');
  };

  window.q115QrStart = async function () {
    q115QrStop();
    const runGen = state.qr.gen;
    const imageBox = document.getElementById('q115-qr-image-box');
    const refresh = document.getElementById('q115-qr-refresh');
    imageBox.innerHTML = '<i class="fa-solid fa-spinner fa-spin text-sky-500 text-2xl"></i>';
    refresh.classList.add('hidden');
    q115QrStatus('正在获取二维码…');
    try {
      const data = await api('/qr', { method: 'POST' });
      if (runGen !== state.qr.gen) return;
      state.qr.token = data.token;
      const response = await fetch(`/api/plugins/quark115/qr/${encodeURIComponent(data.token)}/image`, { credentials: 'same-origin' });
      if (runGen !== state.qr.gen) return;
      if (!response.ok) throw new Error(`二维码加载失败 HTTP ${response.status}`);
      const blob = await response.blob();
      if (runGen !== state.qr.gen) return;
      const objectUrl = URL.createObjectURL(blob);
      state.qr.objectUrl = objectUrl;
      imageBox.innerHTML = `<img alt="夸克登录二维码" class="w-full h-full object-contain" src="${objectUrl}">`;
      q115QrStatus('等待扫码', 'active');
      state.qr.timer = setInterval(q115QrPoll, 2000);
    } catch (error) {
      if (runGen !== state.qr.gen) return;
      imageBox.innerHTML = '<i class="fa-solid fa-triangle-exclamation text-amber-500 text-2xl"></i>';
      q115QrStatus(error.message, 'error');
      refresh.classList.remove('hidden');
    }
  };

  async function q115QrPoll() {
    const token = state.qr.token;
    const runGen = state.qr.gen;
    if (!token) return;
    try {
      const data = await api(`/qr/${encodeURIComponent(token)}`);
      if (runGen !== state.qr.gen) return;
      if (data.status === 'confirmed') {
        q115QrStop();
        q115QrStatus(`登录成功：${data.nickname || '夸克账号'}`, 'success');
        message(`夸克扫码登录成功：${data.nickname || '已授权'}`, 'success');
        await q115Reload();
        setTimeout(q115QrClose, 1200);
        return;
      }
      if (data.status === 'scanned') {
        q115QrStatus('已扫码，请在手机上确认', 'active');
      }
    } catch (error) {
      if (runGen !== state.qr.gen) return;
      q115QrStop();
      q115QrStatus(error.message, 'error');
      document.getElementById('q115-qr-refresh')?.classList.remove('hidden');
    }
  }

  document.addEventListener('keydown', e => {
    if (e.key !== 'Escape') return;
    const qrModal = document.getElementById('q115-qr-modal');
    if (qrModal && !qrModal.classList.contains('hidden')) {
      q115QrClose();
      return;
    }
    const panelModal = document.getElementById('quark115-panel-modal');
    if (panelModal && !panelModal.classList.contains('hidden')) {
      closeQuark115Panel();
    }
  });
  window.addEventListener('pagehide', () => {
    q115QrStop();
    if (state.timer) { clearInterval(state.timer); state.timer = null; }
  });

  window.PluginPanelLoader.register('quark115', { open: window.openQuark115Panel });
})();
