(function () {
  'use strict';

  const API = '/api/plugins/tg_channel_monitor';
  const PAGE_SIZE = 25;
  const state = { status: null, channels: [], records: [], tab: 'overview', timer: null, busy: false, sortOrder: 'desc', query: '', page: 1, _chSig: '' };
  const esc = value => String(value ?? '').replace(/[&<>'"]/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', "'": '&#39;', '"': '&quot;' }[ch]));
  const timeMillis = value => {
    if (value == null || String(value).trim() === '') return NaN;
    const number = Number(value);
    return Number.isFinite(number) ? (number > 1e12 ? number : number * 1000) : Date.parse(value);
  };
  const fmtTime = value => {
    const ms = timeMillis(value);
    if (!Number.isFinite(ms)) return '—';
    return new Date(ms).toLocaleString('zh-CN', { hour12: false });
  };
  const STATUS = {
    dry_run: ['dry-run', 'bg-sky-50 text-sky-600 border-sky-200 dark:bg-sky-500/10 dark:text-sky-300 dark:border-sky-500/20'],
    dry_run_matched: ['历史试跑', 'bg-sky-50 text-sky-600 border-sky-200 dark:bg-sky-500/10 dark:text-sky-300 dark:border-sky-500/20'],
    matched: ['命中', 'bg-teal-50 text-teal-700 border-teal-200 dark:bg-teal-500/10 dark:text-teal-300 dark:border-teal-500/20'],
    queued: ['处理中', 'bg-amber-50 text-amber-700 border-amber-200 dark:bg-amber-500/10 dark:text-amber-300 dark:border-amber-500/20'],
    throttled: ['限速等待', 'bg-amber-50 text-amber-700 border-amber-200 dark:bg-amber-500/10 dark:text-amber-300 dark:border-amber-500/20'],
    transfer_deferred: ['待下次巡检', 'bg-amber-50 text-amber-700 border-amber-200 dark:bg-amber-500/10 dark:text-amber-300 dark:border-amber-500/20'],
    transfer_pending: ['转存结果待核验', 'bg-amber-50 text-amber-700 border-amber-200 dark:bg-amber-500/10 dark:text-amber-300 dark:border-amber-500/20'],
    done: ['已入库', 'bg-emerald-50 text-emerald-700 border-emerald-200 dark:bg-emerald-500/10 dark:text-emerald-300 dark:border-emerald-500/20'],
    transferred: ['已转存', 'bg-emerald-50 text-emerald-700 border-emerald-200 dark:bg-emerald-500/10 dark:text-emerald-300 dark:border-emerald-500/20'],
    failed: ['失败', 'bg-rose-50 text-rose-700 border-rose-200 dark:bg-rose-500/10 dark:text-rose-300 dark:border-rose-500/20'],
    transfer_failed: ['转存失败', 'bg-rose-50 text-rose-700 border-rose-200 dark:bg-rose-500/10 dark:text-rose-300 dark:border-rose-500/20'],
    skip: ['跳过', 'bg-gray-100 text-gray-500 border-gray-200 dark:bg-white/5 dark:text-gray-400 dark:border-white/10'],
    observed: ['游标', 'bg-gray-100 text-gray-500 border-gray-200 dark:bg-white/5 dark:text-gray-400 dark:border-white/10']
  };
  const REASON = {
    no_match: '未命中缺口', not_matched: '未命中缺口', emby_exists: 'Emby 已有',
    dead_link: '链接失效', parse_failed: '解析失败', duplicate: '重复',
    transfer_failed: '转存失败', transfer_uncertain: '转存结果待核验',
    missing_s01: '库内缺少 S01', first_run: '首次巡检建立游标',
    new_tv_single_episode: '无库新剧仅整季入库（跳过单集）',
    new_tv_not_from_e01: '无库新剧需从 S01E01 起入库',
    wash_rejected: '不满足洗版条件', incomplete_season: '整季不完整',
    wash: '洗版', dual: '双版本补槽',
    dry_run_match: 'dry-run 命中', matched: '命中'
  };
  const MATCH_KIND = {
    gap: ['缺口', 'bg-teal-50 text-teal-600 dark:bg-teal-500/10 dark:text-teal-300'],
    request: ['求片', 'bg-indigo-50 text-indigo-600 dark:bg-indigo-500/10 dark:text-indigo-300'],
    new: ['新入库', 'bg-teal-50 text-teal-600 dark:bg-teal-500/10 dark:text-teal-300'],
    wash: ['洗版', 'bg-amber-50 text-amber-700 dark:bg-amber-500/10 dark:text-amber-300'],
    dual: ['双版本', 'bg-sky-50 text-sky-700 dark:bg-sky-500/10 dark:text-sky-300']
  };
  function matchKindBadge(kind) {
    if (!kind) return '';
    const meta = MATCH_KIND[kind] || [kind, 'bg-teal-50 text-teal-600 dark:bg-teal-500/10 dark:text-teal-300'];
    return `<span class="ml-1 rounded px-1 py-0.5 text-[9px] font-black ${meta[1]}">${esc(meta[0])}</span>`;
  }
  const fmtShortTime = value => {
    const ms = timeMillis(value);
    if (!Number.isFinite(ms)) return '—';
    const d = new Date(ms);
    const pad = v => String(v).padStart(2, '0');
    return `${pad(d.getMonth() + 1)}/${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
  };
  function sortRecordsDesc(list, order = 'desc') {
    const dir = order === 'asc' ? 1 : -1;
    return [...(Array.isArray(list) ? list : [])].sort((a, b) => {
      const ta = timeMillis(a?.updated_at ?? a?.created_at) || 0;
      const tb = timeMillis(b?.updated_at ?? b?.created_at) || 0;
      if (ta !== tb) return (ta - tb) * dir;
      const ia = Number(a?.id || 0), ib = Number(b?.id || 0);
      if (ia !== ib) return (ia - ib) * dir;
      return (Number(a?.message_id || 0) - Number(b?.message_id || 0)) * dir;
    });
  }

  async function api(path, options = {}) {
    const response = await fetch(API + path, {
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
    const box = document.getElementById('tgm-message');
    if (!box) return;
    if (!text) { box.classList.add('hidden'); box.innerHTML = ''; return; }
    const tone = type === 'error'
      ? 'bg-red-50 dark:bg-red-500/10 text-red-600 dark:text-red-300 border-red-200/60 dark:border-red-500/20'
      : type === 'success'
        ? 'bg-emerald-50 dark:bg-emerald-500/10 text-emerald-600 dark:text-emerald-300 border-emerald-200/60 dark:border-emerald-500/20'
        : 'bg-teal-50 dark:bg-teal-500/10 text-teal-700 dark:text-teal-300 border-teal-200/60 dark:border-teal-500/20';
    box.className = 'shrink-0 px-4 sm:px-6 pt-3';
    box.innerHTML = `<div class="rounded-xl border px-3 py-2 text-[11px] font-bold ${tone}">${esc(text)}</div>`;
    if (type !== 'error') setTimeout(() => message(''), 4000);
  }

  window.openTgChannelMonitorPanel = async function () {
    const modal = document.getElementById('tgm-panel-modal');
    if (!modal) return;
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    tgmTab(state.tab || 'overview');
    await tgmReload();
    if (state.timer) clearInterval(state.timer);
    state.timer = setInterval(() => {
      if (!modal.classList.contains('hidden') && !state.busy) tgmReload(true).catch(() => {});
    }, 5000);
  };

  window.closeTgChannelMonitorPanel = function () {
    const modal = document.getElementById('tgm-panel-modal');
    if (!modal) return;
    modal.classList.add('hidden');
    modal.classList.remove('flex');
    if (state.timer) { clearInterval(state.timer); state.timer = null; }
  };

  window.tgmTab = function (name) {
    state.tab = name;
    ['overview', 'channels', 'records'].forEach(tab => {
      const panel = document.getElementById('tgm-tab-' + tab);
      if (panel) panel.classList.toggle('hidden', tab !== name);
    });
    document.querySelectorAll('[data-tgm-tab]').forEach(button => {
      button.classList.toggle('tgm-tab-active', button.dataset.tgmTab === name);
    });
  };

  window.tgmReload = async function (quiet = false) {
    if (state.busy) return;
    state.busy = true;
    try {
      const [status, channels, records] = await Promise.all([
        api('/status'), api('/channels'), api('/records?limit=200')
      ]);
      state.status = status;
      state.channels = channels.items || [];
      state.records = sortRecordsDesc(records.items || []);
      tgmRenderStatus();
      tgmRenderSummary();
      tgmRenderLastScan();
      tgmRenderChannels();
      tgmRenderRecords();
      if (!quiet) message('');
    } catch (error) {
      if (!quiet) message(error.message, 'error');
    } finally {
      state.busy = false;
    }
  };

  function pill(ok, text) {
    return `<span class="inline-flex items-center gap-1 rounded-full px-2 py-0.5 text-[10px] font-black border ${ok
      ? 'bg-emerald-50 text-emerald-600 border-emerald-200/60 dark:bg-emerald-500/10 dark:text-emerald-300 dark:border-emerald-500/20'
      : 'bg-gray-100 text-gray-500 border-gray-200 dark:bg-white/5 dark:text-gray-400 dark:border-white/10'}">
      <i class="fa-solid ${ok ? 'fa-circle-check' : 'fa-circle-exclamation'}"></i>${esc(text)}</span>`;
  }

  function tgmRenderStatus() {
    const status = state.status || {};
    const box = document.getElementById('tgm-status-pills');
    if (!box) return;
    box.innerHTML = [
      pill(status.worker_running ?? status.worker_alive, (status.worker_running ?? status.worker_alive) ? '监控线程运行中' : '监控线程未启动'),
      pill(!status.dry_run, !status.dry_run ? '自动入库已开启' : 'dry-run 模式'),
      pill((status.summary?.channels_enabled || 0) > 0, `${status.summary?.channels_enabled || 0}/${status.summary?.channels || 0} 频道启用`),
      pill(!status.last_error, status.last_error || '最近巡检正常'),
    ].join('');
  }

  function tgmRenderSummary() {
    const box = document.getElementById('tgm-summary');
    if (!box) return;
    const summary = state.status?.summary || {};
    const by = summary.by_status || {};
    const card = (label, value, icon, color, statusFilter) => `
      <button type="button" onclick="tgmQuickFilter('', '${statusFilter}')" class="tgm-summary-card text-left rounded-2xl bg-white dark:bg-[#1C1C1E] border border-gray-200/80 dark:border-white/5 transition p-3.5 cursor-pointer">
        <div class="flex items-center justify-between text-[10px] text-gray-400"><span>${label}</span><i class="fa-solid ${icon} text-${color}-500"></i></div>
        <div class="text-xl font-black text-gray-800 dark:text-gray-100 mt-1">${esc(value)}</div>
      </button>`;
    box.innerHTML = [
      card('消息总数', summary.messages || 0, 'fa-comments', 'teal', ''),
      card('命中', (by.matched || 0) + (by.dry_run || 0), 'fa-crosshairs', 'teal', 'matched'),
      card('处理中', by.queued || 0, 'fa-hourglass-half', 'amber', 'queued'),
      card('已入库', by.done || 0, 'fa-circle-check', 'emerald', 'done'),
      card('跳过', (by.skip || 0) + (by.observed || 0), 'fa-forward', 'gray', 'skip'),
    ].join('');
  }

  function tgmRenderLastScan() {
    const meta = state.status?.last_scan || {};
    const ts = document.getElementById('tgm-last-scan');
    const body = document.getElementById('tgm-last-scan-body');
    if (!ts || !body) return;
    ts.textContent = meta.finished_at ? fmtTime(meta.finished_at) : '尚未巡检';
    const rows = Array.isArray(meta.channels) ? meta.channels : [];
    if (!rows.length) { body.textContent = '尚未执行巡检。'; return; }
    const chMap = new Map((state.channels || []).map(c => [c.name, c]));
    body.innerHTML = `<div class="text-[10px] text-gray-400 mb-1">${meta.dry_run ? 'dry-run（不转存）' : '自动入库（实际转存）'} · 点击频道可快速筛选记录</div>` + rows.map(row => {
      const ch = chMap.get(row.channel) || {};
      const cursor = row.cursor || ch.last_message_id || 0;
      const total = ch.scanned_total || 0;
      return `<button type="button" onclick="tgmQuickFilter('${esc(row.channel)}', undefined, true)" class="tgm-scan-row w-full text-left flex flex-wrap items-center justify-between gap-2 rounded-lg bg-gray-50 dark:bg-black/20 px-2.5 py-1.5 transition cursor-pointer">
        <span class="font-bold text-gray-700 dark:text-gray-200">@${esc(row.channel)} <span class="text-[10px] font-normal text-gray-400">游标 #${esc(cursor)}</span></span>
        <span class="text-gray-400">本轮 读取 ${esc(row.scanned || 0)} · 解析 ${esc(row.parsed || 0)} · 命中 ${esc(row.matched || 0)} <span class="hidden sm:inline">· 累计 ${esc(total)}</span></span>
        <span class="${row.ok ? 'text-emerald-500 font-bold' : 'text-rose-500 font-bold'}">${row.ok ? '正常' : esc(row.error || '失败')}</span>
      </button>`;
    }).join('');
  }

  function parseChannelName(raw) {
    let s = String(raw || '').trim();
    if (!s) return '';
    s = s.replace(/^https?:\/\/(?:t\.me|telegram\.me)\/(?:s\/)?/i, '');
    s = s.replace(/^@+/, '').split(/[/?#]/)[0].trim().toLowerCase();
    if (!/^[a-z0-9_]{4,64}$/.test(s)) return '';
    return s;
  }

  function getConfiguredChannelNames() {
    const raw = state.status?.settings?.channels || [];
    const out = [];
    raw.forEach(item => {
      const n = parseChannelName(item);
      if (n && !out.includes(n)) out.push(n);
    });
    return out;
  }

  async function saveConfiguredChannels(names) {
    if (!names.length) throw new Error('至少保留一个公开频道');
    const cfgRes = await api('/config');
    const schema = Array.isArray(cfgRes?.data?.schema) ? cfgRes.data.schema : [];
    const values = cfgRes?.data?.values || {};
    const payload = {};
    schema.forEach(field => {
      if (!field?.key) return;
      payload[field.key] = values[field.key] !== undefined ? values[field.key] : field.default;
    });
    payload.channels = names.map(n => `https://t.me/${n}`).join('\n');
    await api('/config', { method: 'POST', body: JSON.stringify(payload) });
  }

  window.tgmAddChannel = async function (presetName = '') {
    const input = document.getElementById('tgm-add-channel-input');
    const btn = document.getElementById('tgm-add-channel-btn');
    const rawText = presetName ? String(presetName) : String(input?.value || '').trim();
    if (!rawText) { message('请输入公开频道号（如 @Lsp115 或 https://t.me/Lsp115）', 'error'); return; }
    const tokens = rawText.split(/[\s,，;；\n]+/).filter(Boolean);
    const parsed = [];
    const invalid = [];
    tokens.forEach(tk => {
      const n = parseChannelName(tk);
      if (!n) invalid.push(tk);
      else if (!parsed.includes(n)) parsed.push(n);
    });
    if (invalid.length) {
      message(`频道号格式无效：${invalid.join(', ')}（仅支持公开频道用户名或 t.me 链接）`, 'error');
      return;
    }
    const current = getConfiguredChannelNames();
    const added = parsed.filter(n => !current.includes(n));
    if (!added.length) {
      message('该频道已在监控列表中', 'info');
      if (input && !presetName) input.value = '';
      return;
    }
    if (btn) { btn.disabled = true; btn.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i><span>保存中</span>'; }
    try {
      await saveConfiguredChannels([...current, ...added]);
      if (input && !presetName) input.value = '';
      message(`已添加频道：${added.map(n => '@' + n).join('、')}（下次巡检自动生效）`, 'success');
      await tgmReload(true);
    } catch (error) {
      message(error.message || '添加频道失败', 'error');
    } finally {
      if (btn) { btn.disabled = false; btn.innerHTML = '<i class="fa-solid fa-plus"></i><span>添加频道</span>'; }
    }
  };

  window.tgmRemoveChannel = async function (name) {
    const target = parseChannelName(name);
    const current = getConfiguredChannelNames();
    if (!current.includes(target)) return;
    if (current.length <= 1) {
      message('至少需要保留一个监控频道，请先添加其他频道后再移除', 'error');
      return;
    }
    const ok = typeof window.showConfirm === 'function'
      ? await window.showConfirm({ type: 'warning', title: '移除监控频道', message: `确认从监控列表移除频道 @${target}？（历史处理记录会保留，不再继续巡检该频道）`, confirmText: '移除' })
      : confirm(`确认从监控列表移除频道 @${target}？`);
    if (!ok) return;
    try {
      await saveConfiguredChannels(current.filter(n => n !== target));
      message(`已移除频道 @${target}`, 'success');
      await tgmReload(true);
    } catch (error) {
      message(error.message || '移除频道失败', 'error');
    }
  };

  function tgmRenderChannels() {
    const body = document.getElementById('tgm-channels-body');
    if (!body) return;
    const configured = getConfiguredChannelNames();
    const dbMap = new Map((state.channels || []).map(c => [parseChannelName(c.name), c]));
    const activeRows = configured.map(name => ({ name, active: true, data: dbMap.get(name) || null }));
    const inactiveRows = (state.channels || [])
      .map(c => ({ name: parseChannelName(c.name), active: false, data: c }))
      .filter(r => r.name && !configured.includes(r.name));
    const allRows = [...activeRows, ...inactiveRows];

    if (!allRows.length) {
      body.innerHTML = '<tr><td colspan="6" class="p-6 text-center text-gray-400">暂无频道，请在上方输入公开频道号添加</td></tr>';
      return;
    }
    body.innerHTML = allRows.map(({ name, active, data: row }) => {
      const statusHtml = !active
        ? '<span class="rounded-full bg-gray-100 dark:bg-white/5 px-2 py-0.5 text-[10px] font-bold text-gray-400">已移除</span>'
        : !row
          ? '<span class="text-sky-500 font-bold">待首次巡检</span>'
          : row.last_status === 'ok'
            ? '<span class="text-emerald-500 font-bold">正常</span>'
            : row.last_status === 'dry-run'
              ? '<span class="text-sky-500 font-bold">dry-run</span>'
              : `<span class="text-rose-500 font-bold">${esc(row.last_status || '未巡检')}</span>`;
      const actionHtml = active
        ? `<div class="inline-flex items-center gap-1.5">
            <button type="button" onclick="tgmQuickFilter('${esc(name)}', '')" class="tgm-btn-soft-teal rounded-lg border border-gray-200 dark:border-white/10 px-2 py-1 text-[10px] font-bold text-gray-600 dark:text-gray-300">记录</button>
            <button type="button" onclick="tgmRemoveChannel('${esc(name)}')" class="tgm-btn-rose rounded-lg border border-rose-200 dark:border-rose-500/30 px-2 py-1 text-[10px] font-bold text-rose-600 dark:text-rose-300 hover:bg-rose-100 dark:hover:bg-rose-500/20" ${configured.length <= 1 ? 'title="至少保留一个频道"' : ''}><i class="fa-solid fa-trash-can mr-1"></i>移除</button>
          </div>`
        : `<button type="button" onclick="tgmAddChannel('${esc(name)}')" class="tgm-btn-soft-teal rounded-lg border border-teal-200 dark:border-teal-500/30 bg-teal-50 dark:bg-teal-500/10 px-2 py-1 text-[10px] font-bold text-teal-700 dark:text-teal-300"><i class="fa-solid fa-rotate-left mr-1"></i>恢复监控</button>`;
      return `<tr class="border-t border-gray-50 dark:border-white/5 ${active ? '' : 'opacity-60'}">
        <td class="p-3 font-bold text-gray-700 dark:text-gray-200 whitespace-nowrap">
          <a href="https://t.me/s/${esc(name)}" target="_blank" rel="noopener" class="tgm-link hover:underline">@${esc(name)}</a>
        </td>
        <td class="p-3 text-gray-500 whitespace-nowrap">
          ${row ? `<div>观察 #${esc(row.last_seen_message_id || row.last_message_id || 0)}</div><div class="text-[10px] text-gray-400">已处理 #${esc(row.last_message_id || 0)}</div>` : '<span class="text-gray-400">—</span>'}
        </td>
        <td class="p-3 text-gray-500 whitespace-nowrap">${row ? fmtTime(row.last_scan_at) : '—'}</td>
        <td class="p-3">${statusHtml}${row?.last_error ? `<div class="text-[10px] text-rose-400 mt-0.5">${esc(row.last_error)}</div>` : ''}</td>
        <td class="p-3 text-gray-500 whitespace-nowrap">${row ? `${esc(row.scanned_total || 0)} / ${esc(row.parsed_total || 0)} / ${esc(row.matched_total || 0)}` : '0 / 0 / 0'}</td>
        <td class="p-3 text-right whitespace-nowrap">${actionHtml}</td>
      </tr>`;
    }).join('');
  }

  function tgmSyncChannelOptions() {
    const sel = document.getElementById('tgm-channel-filter');
    if (!sel) return;
    const counts = new Map();
    state.channels.forEach(c => { if (c && c.name) counts.set(c.name, 0); });
    state.records.forEach(r => { if (r && r.channel) counts.set(r.channel, (counts.get(r.channel) || 0) + 1); });
    const names = Array.from(counts.keys());
    const sig = state.records.length + '|' + names.map(n => `${n}:${counts.get(n)}`).join(',');
    if (sig === state._chSig || document.activeElement === sel) return;
    state._chSig = sig;
    const prev = sel.value || '';
    sel.innerHTML = `<option value="">全部频道 (${state.records.length})</option>` + names.map(name =>
      `<option value="${esc(name)}">@${esc(name)} (${counts.get(name) || 0})</option>`
    ).join('');
    if (prev && counts.has(prev)) sel.value = prev;
  }

  window.tgmSearchChange = function (val) {
    state.query = String(val || '').trim().toLowerCase();
    state.page = 1;
    tgmRenderRecords();
  };

  window.tgmToggleSort = function () {
    state.sortOrder = state.sortOrder === 'desc' ? 'asc' : 'desc';
    state.page = 1;
    const btn = document.getElementById('tgm-sort-btn');
    if (btn) {
      btn.innerHTML = state.sortOrder === 'desc'
        ? '<i class="fa-solid fa-arrow-down-wide-short"></i><span>最新优先</span>'
        : '<i class="fa-solid fa-arrow-up-short-wide"></i><span>最早优先</span>';
    }
    tgmRenderRecords();
  };

  window.tgmResetFilters = function () {
    const chSel = document.getElementById('tgm-channel-filter');
    const stSel = document.getElementById('tgm-filter');
    const qInput = document.getElementById('tgm-search-input');
    if (chSel) chSel.value = '';
    if (stSel) stSel.value = '';
    if (qInput) qInput.value = '';
    state.query = '';
    state.page = 1;
    tgmRenderRecords();
  };

  window.tgmFilterChange = function () {
    state.page = 1;
    tgmRenderRecords();
  };

  window.tgmQuickFilter = function (channel, status, keepTab = false) {
    const chSel = document.getElementById('tgm-channel-filter');
    const stSel = document.getElementById('tgm-filter');
    if (chSel && channel !== undefined) chSel.value = channel;
    if (stSel && status !== undefined) stSel.value = status;
    state.page = 1;
    if (!keepTab) tgmTab('records');
    tgmRenderRecords();
  };

  window.tgmSetPage = function (nextPage) {
    state.page = Math.max(1, Number(nextPage) || 1);
    tgmRenderRecords();
  };

  function tgmRenderRecords() {
    tgmSyncChannelOptions();
    const body = document.getElementById('tgm-records-body');
    if (!body) return;
    const channelFilter = document.getElementById('tgm-channel-filter')?.value || '';
    const filter = document.getElementById('tgm-filter')?.value || '';
    const q = state.query || '';
    const resetBtn = document.getElementById('tgm-reset-btn');
    if (resetBtn) resetBtn.classList.toggle('hidden', !(channelFilter || filter || q));

    // 渲染命中与记录页的频道胶囊与状态胶囊
    const chPills = document.getElementById('tgm-rec-channel-pills');
    if (chPills) {
      const chCounts = new Map();
      state.channels.forEach(c => { if (c && c.name) chCounts.set(c.name, 0); });
      state.records.forEach(r => { if (r && r.channel) chCounts.set(r.channel, (chCounts.get(r.channel) || 0) + 1); });
      const pillCls = active => active
        ? 'bg-teal-600 text-white border-teal-600'
        : 'bg-gray-100 dark:bg-white/5 text-gray-600 dark:text-gray-300 border-transparent hover:bg-gray-200/70 dark:hover:bg-white/10';
      chPills.innerHTML = [
        `<button type="button" onclick="tgmQuickFilter('', undefined, true)" class="rounded-lg border px-2.5 py-1 text-[11px] font-bold transition ${pillCls(!channelFilter)}">全部频道 (${state.records.length})</button>`,
        ...Array.from(chCounts.entries()).map(([name, cnt]) =>
          `<button type="button" onclick="tgmQuickFilter('${esc(name)}', undefined, true)" class="rounded-lg border px-2.5 py-1 text-[11px] font-bold transition ${pillCls(channelFilter === name)}">@${esc(name)} (${cnt})</button>`
        )
      ].join('');
    }
    const stPills = document.getElementById('tgm-rec-status-pills');
    if (stPills) {
      const baseByCh = channelFilter ? state.records.filter(r => r.channel === channelFilter) : state.records;
      const matchSt = (rowStatus, st) => {
        if (!st) return true;
        if (st === 'matched') return rowStatus === 'matched' || rowStatus === 'dry_run' || rowStatus === 'dry_run_matched';
        if (st === 'done') return rowStatus === 'done' || rowStatus === 'transferred';
        if (st === 'failed') return rowStatus === 'failed' || rowStatus === 'transfer_failed' || rowStatus === 'transfer_pending';
        if (st === 'queued') return rowStatus === 'queued' || rowStatus === 'throttled' || rowStatus === 'transfer_deferred';
        return rowStatus === st;
      };
      const cntOf = st => baseByCh.filter(r => matchSt(r.status, st)).length;
      const defs = [['', '全部'], ['matched', '命中'], ['queued', '处理中'], ['done', '已入库'], ['failed', '失败'], ['skip', '跳过'], ['observed', '游标']];
      const pillCls = active => active
        ? 'bg-teal-600 text-white border-teal-600'
        : 'bg-gray-100 dark:bg-white/5 text-gray-600 dark:text-gray-300 border-transparent hover:bg-gray-200/70 dark:hover:bg-white/10';
      stPills.innerHTML = defs.map(([val, label]) => {
        const c = cntOf(val);
        if (val === 'observed' && c === 0 && filter !== 'observed') return '';
        return `<button type="button" onclick="tgmQuickFilter(undefined, '${val}', true)" class="rounded-lg border px-2.5 py-1 text-[11px] font-bold transition ${pillCls(filter === val)}">${label} <span class="opacity-75">${c}</span></button>`;
      }).join('');
    }

    const filtered = state.records.filter(row => {
      if (channelFilter && row.channel !== channelFilter) return false;
      if (filter) {
        if (filter === 'matched') {
          if (row.status !== 'matched' && row.status !== 'dry_run' && row.status !== 'dry_run_matched') return false;
        } else if (filter === 'done') {
          if (row.status !== 'done' && row.status !== 'transferred') return false;
        } else if (filter === 'failed') {
          if (row.status !== 'failed' && row.status !== 'transfer_failed' && row.status !== 'transfer_pending') return false;
        } else if (filter === 'queued') {
          if (row.status !== 'queued' && row.status !== 'throttled' && row.status !== 'transfer_deferred') return false;
        } else if (row.status !== filter) {
          return false;
        }
      }
      if (q) {
        const kindLabel = (MATCH_KIND[row.match_kind] || [row.match_kind || ''])[0];
        const hay = `${row.channel || ''} #${row.message_id || ''} ${row.title || ''} ${row.tmdb_id || ''} ${row.target_label || ''} ${row.reason || ''} ${row.match_kind || ''} ${kindLabel} ${REASON[row.reason_code] || ''}`.toLowerCase();
        if (!hay.includes(q)) return false;
      }
      return true;
    });
    const rows = sortRecordsDesc(filtered, state.sortOrder);
    const counter = document.getElementById('tgm-filter-count');
    if (counter) counter.textContent = (channelFilter || filter) ? `已筛选 ${rows.length} / ${state.records.length} 条` : `共 ${state.records.length} 条`;
    const ovBody = document.getElementById('tgm-overview-records-body');
    const ovCount = document.getElementById('tgm-overview-records-count');
    if (ovCount) ovCount.textContent = (channelFilter || filter) ? `命中筛选 ${rows.length} 条` : `共 ${rows.length} 条`;
    if (ovBody) {
      const topRows = rows.slice(0, 12);
      if (!topRows.length) {
        ovBody.innerHTML = '<div class="py-4 text-center text-[11px] text-gray-400">当前筛选条件下暂无记录</div>';
      } else {
        ovBody.innerHTML = topRows.map(row => {
          const badge = STATUS[row.status] || [row.status || '—', 'bg-gray-100 text-gray-500 border-gray-200'];
          const reasonCode = row.reason_code || row.detail?.reason_code || '';
          const reasonRaw = row.reason || row.detail?.reason || row.detail?.error || '';
          const reason = REASON[reasonCode] || reasonRaw || '';
          const ts = fmtShortTime(row.updated_at || row.created_at);
          return `<div class="flex flex-wrap items-center justify-between gap-2 rounded-xl bg-gray-50/80 dark:bg-black/20 px-3 py-2 text-[11px]">
            <div class="flex items-center gap-2 min-w-0 flex-1">
              <a href="https://t.me/${esc(row.channel)}/${esc(row.message_id)}" target="_blank" rel="noopener" class="font-bold text-teal-600 dark:text-teal-400 hover:underline shrink-0">@${esc(row.channel)} #${esc(row.message_id)}</a>
              <span class="font-bold text-gray-700 dark:text-gray-200 truncate">${esc(row.title || '—')}${matchKindBadge(row.match_kind)}</span>
            </div>
            <div class="flex items-center gap-2 shrink-0">
              <span class="text-[10px] text-gray-400 max-w-[180px] truncate hidden sm:inline" title="${esc(reasonRaw || reason)}">${esc(reason)}</span>
              <span class="inline-flex rounded-full border px-2 py-0.5 text-[10px] font-black ${badge[1]}">${esc(badge[0])}</span>
              <span class="text-[10px] text-gray-400 tabular-nums tgm-time-col text-right">${esc(ts)}</span>
            </div>
          </div>`;
        }).join('');
      }
    }
    const pager = document.getElementById('tgm-records-pagination');
    if (!rows.length) {
      body.innerHTML = '<tr><td colspan="5" class="p-6 text-center text-gray-400">暂无命中或处理记录</td></tr>';
      if (pager) { pager.classList.add('hidden'); pager.innerHTML = ''; }
      return;
    }
    const totalPages = Math.max(1, Math.ceil(rows.length / PAGE_SIZE));
    if (state.page > totalPages) state.page = totalPages;
    const startIdx = (state.page - 1) * PAGE_SIZE;
    const pageRows = rows.slice(startIdx, startIdx + PAGE_SIZE);
    if (pager) {
      if (totalPages > 1) {
        pager.classList.remove('hidden');
        pager.innerHTML = `<span>第 ${state.page} / ${totalPages} 页 · 共 ${rows.length} 条</span>
          <div class="inline-flex items-center gap-1.5">
            <button type="button" onclick="tgmSetPage(${state.page - 1})" ${state.page <= 1 ? 'disabled' : ''} class="px-2.5 py-1 rounded-lg border border-gray-200 dark:border-white/10 disabled:opacity-40 font-bold">上一页</button>
            <button type="button" onclick="tgmSetPage(${state.page + 1})" ${state.page >= totalPages ? 'disabled' : ''} class="px-2.5 py-1 rounded-lg border border-gray-200 dark:border-white/10 disabled:opacity-40 font-bold">下一页</button>
          </div>`;
      } else {
        pager.classList.add('hidden');
        pager.innerHTML = '';
      }
    }
    body.innerHTML = pageRows.map(row => {
      const badge = STATUS[row.status] || [row.status || '—', 'bg-gray-100 text-gray-500 border-gray-200'];
      const reasonCode = row.reason_code || row.detail?.reason_code || '';
      const reasonRaw = row.reason || row.detail?.reason || row.detail?.error || '';
      const reason = REASON[reasonCode] || reasonRaw || '';
      const kind = matchKindBadge(row.match_kind);
      const retryKey = row.dedupe_key ?? row.id;
      const canRetry = retryKey != null && (((row.status === 'failed' || row.status === 'transfer_failed' || row.status === 'throttled' || row.status === 'transfer_deferred') && reasonCode !== 'transfer_uncertain')
        || reasonCode === 'dry_run_match'
        || row.status === 'dry_run_matched'
        || row.status === 'dry_run');
      return `<tr class="border-t border-gray-50 dark:border-white/5 tgm-row-top">
        <td class="p-3 whitespace-nowrap">
          <a href="https://t.me/${esc(row.channel)}/${esc(row.message_id)}" target="_blank" rel="noopener" class="font-bold text-teal-600 dark:text-teal-400 hover:underline">@${esc(row.channel)}</a>
          <div class="text-[10px] text-gray-400">#${esc(row.message_id)} · ${esc(row.link_type || '')}</div>
          <div class="text-[10px] text-gray-400 tabular-nums">${esc(fmtShortTime(row.updated_at || row.created_at))}</div>
        </td>
        <td class="p-3 tgm-col-title">
          <div class="font-bold text-gray-700 dark:text-gray-200">${esc(row.title || '—')}${kind}</div>
          <div class="text-[10px] text-gray-400">${esc(row.target_label || '')}</div>
          <div class="text-[10px] text-gray-400">TMDB ${esc(row.tmdb_id || '—')} · ${esc((row.seasons || (row.season ? [row.season] : [])).map(s => 'S' + String(s).padStart(2, '0')).join(','))}</div>
        </td>
        <td class="p-3 text-center whitespace-nowrap"><span class="inline-flex rounded-full border px-2 py-0.5 text-[10px] font-black ${badge[1]}">${esc(badge[0])}</span></td>
        <td class="p-3 tgm-col-reason text-gray-500 dark:text-gray-400">
          <div class="font-bold ${reasonCode === 'missing_s01' ? 'text-rose-500' : ''}">${esc(reason)}</div>
          ${reasonRaw && reasonRaw !== reason ? `<div class="text-[10px] text-gray-400 mt-0.5">${esc(reasonRaw)}</div>` : ''}
        </td>
        <td class="p-3 text-right whitespace-nowrap">
          ${canRetry ? `<button type="button" data-record-key="${esc(retryKey)}" onclick="tgmRetry(this.dataset.recordKey)" class="tgm-btn-soft-teal rounded-lg border border-teal-200 px-2 py-1 text-[10px] font-bold text-teal-600 dark:border-teal-500/30 dark:text-teal-300"><i class="fa-solid fa-rotate-right mr-1"></i>重试</button>` : '<span class="text-[10px] text-gray-300">—</span>'}
        </td>
      </tr>`;
    }).join('');
  }

  window.tgmRenderRecords = tgmRenderRecords;

  window.tgmScan = async function () {
    const button = document.getElementById('tgm-scan-btn');
    if (button) { button.disabled = true; button.innerHTML = '<i class="fa-solid fa-spinner fa-spin"></i><span>巡检中</span>'; }
    try {
      const result = await api('/scan', { method: 'POST', body: JSON.stringify({}) });
      if (!(result.status === 'success' || result.success === true)) {
        throw new Error(result.message || result.msg || result.error || '巡检失败');
      }
      message((result.message || '已开始巡检') + (result.dry_run ? '（dry-run，不转存）' : ''), 'success');
      setTimeout(() => tgmReload(true).catch(() => {}), 2500);
      setTimeout(() => tgmReload(true).catch(() => {}), 9000);
    } catch (error) {
      message(error.message, 'error');
    } finally {
      if (button) { button.disabled = false; button.innerHTML = '<i class="fa-solid fa-satellite-dish"></i><span>立即巡检</span>'; }
    }
  };

  window.tgmRetry = async function (id) {
    const ok = typeof window.showConfirm === 'function'
      ? await window.showConfirm({ type: 'warning', title: '重试转存', message: '确认重新发起该条记录的转存？', confirmText: '重试' })
      : confirm('确认重新发起该条记录的转存？');
    if (!ok) return;
    try {
      const result = await api(`/records/${encodeURIComponent(id)}/retry`, { method: 'POST', body: '{}' });
      const status = result.record?.status;
      message(STATUS[status]?.[0] || '已处理重试请求', status === 'transfer_failed' ? 'error' : 'success');
      await tgmReload(true);
    } catch (error) {
      message(error.message, 'error');
    }
  };

  document.addEventListener('keydown', e => {
    if (e.key !== 'Escape') return;
    const logModal = document.getElementById('tgm-log-modal');
    if (logModal && !logModal.classList.contains('hidden')) {
      tgmCloseLogs();
      return;
    }
    const panelModal = document.getElementById('tgm-panel-modal');
    if (panelModal && !panelModal.classList.contains('hidden')) {
      closeTgChannelMonitorPanel();
    }
  });

  window.tgmOpenLogs = async function () {
    const modal = document.getElementById('tgm-log-modal');
    if (!modal) return;
    modal.classList.remove('hidden');
    modal.classList.add('flex');
    await tgmLoadLogs();
  };

  window.tgmCloseLogs = function () {
    const modal = document.getElementById('tgm-log-modal');
    if (!modal) return;
    modal.classList.add('hidden');
    modal.classList.remove('flex');
  };

  window.tgmLoadLogs = async function () {
    const body = document.getElementById('tgm-log-body');
    if (!body) return;
    body.textContent = '加载中…';
    try {
      const data = await api('/logs?limit=120');
      const rows = data.items || [];
      body.textContent = rows.length ? rows.map(row => `[${row.created_at || ''}] ${row.level || 'info'} ${row.message || ''}`).join('\n') : '暂无日志';
    } catch (error) {
      body.textContent = error.message;
    }
  };

  window.PluginPanelLoader.register('tg_channel_monitor', { open: window.openTgChannelMonitorPanel });
})();
