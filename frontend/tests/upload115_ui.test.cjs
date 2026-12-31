const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');

function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function createRichMiniDOM() {
  const stats = {
    createdElements: 0,
    innerHTMLWrites: 0,
    textWrites: 0,
    classWrites: 0,
    styleWidthWrites: 0,
    loadingInserted: 0,
  };

  class MiniClassList {
    constructor(el) { this._el = el; }
    _set() { return new Set(String(this._el._className || '').split(/\s+/).filter(Boolean)); }
    _sync(set) {
      const next = Array.from(set).join(' ');
      if (this._el._className !== next) {
        this._el._className = next;
        stats.classWrites += 1;
      }
    }
    add(...tokens) { const s = this._set(); tokens.forEach(t => { if (t) s.add(t); }); this._sync(s); }
    remove(...tokens) { const s = this._set(); tokens.forEach(t => s.delete(t)); this._sync(s); }
    contains(t) { return this._set().has(t); }
    toggle(t, force) {
      const s = this._set();
      const on = force === undefined ? !s.has(t) : Boolean(force);
      if (on) s.add(t); else s.delete(t);
      this._sync(s);
      return on;
    }
  }

  class MiniTextNode {
    constructor(text) { this.nodeType = 3; this.textContent = String(text); this.parentNode = null; }
    remove() { if (this.parentNode) this.parentNode.removeChild(this); }
  }

  class MiniElement {
    constructor(tagName, id = '') {
      this.nodeType = 1;
      this.tagName = String(tagName || 'div').toUpperCase();
      this.id = id;
      this._className = '';
      this._textContent = '';
      this._innerHTML = '';
      this.value = '';
      this.checked = false;
      this.disabled = false;
      this.childNodes = [];
      this.parentNode = null;
      this.attributes = new Map();
      this.dataset = {};
      this.listeners = new Map();
      this.scrollTop = 0;
      this.scrollLeft = 0;
      this.classList = new MiniClassList(this);
      this.style = new Proxy({}, {
        set(target, prop, val) {
          if (prop === 'width' && target[prop] !== val) stats.styleWidthWrites += 1;
          target[prop] = val;
          return true;
        },
        get(target, prop) {
          if (prop === 'setProperty') return (k, v) => { target[k] = v; };
          return target[prop] ?? '';
        },
      });
      if (id) this.attributes.set('id', id);
    }
    get children() { return this.childNodes.filter(n => n.nodeType === 1); }
    get className() { return this._className; }
    set className(val) {
      const next = String(val == null ? '' : val);
      if (this._className !== next) {
        this._className = next;
        stats.classWrites += 1;
      }
    }
    get textContent() {
      if (this.childNodes.length === 0) return this._textContent;
      return this.childNodes.map(n => n.textContent || '').join('');
    }
    set textContent(val) {
      const next = String(val == null ? '' : val);
      this.childNodes.forEach(c => { c.parentNode = null; });
      this.childNodes = [];
      if (this._textContent !== next) {
        this._textContent = next;
        stats.textWrites += 1;
      }
    }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(val) {
      const str = String(val == null ? '' : val);
      stats.innerHTMLWrites += 1;
      if (str.includes('detail-loading') || str.includes('fa-spinner')) stats.loadingInserted += 1;
      this._innerHTML = str;
      this._textContent = '';
      this.childNodes.forEach(c => { c.parentNode = null; });
      this.childNodes = [];
      this.scrollTop = 0;
    }
    appendChild(node) {
      if (!node) return node;
      if (node.parentNode) node.parentNode.removeChild(node);
      node.parentNode = this;
      this.childNodes.push(node);
      this._textContent = '';
      return node;
    }
    insertBefore(node, ref) {
      if (!node) return node;
      if (node.parentNode) node.parentNode.removeChild(node);
      node.parentNode = this;
      if (!ref) this.childNodes.push(node);
      else {
        const idx = this.childNodes.indexOf(ref);
        if (idx === -1) this.childNodes.push(node);
        else this.childNodes.splice(idx, 0, node);
      }
      this._textContent = '';
      return node;
    }
    removeChild(node) {
      const idx = this.childNodes.indexOf(node);
      if (idx !== -1) {
        this.childNodes.splice(idx, 1);
        node.parentNode = null;
      }
      return node;
    }
    replaceChildren(...nodes) {
      for (const ch of [...this.childNodes]) this.removeChild(ch);
      this._innerHTML = '';
      this._textContent = '';
      nodes.forEach(n => this.appendChild(n));
    }
    remove() { if (this.parentNode) this.parentNode.removeChild(this); }
    setAttribute(name, val) {
      const s = String(val);
      this.attributes.set(name, s);
      if (name.startsWith('data-')) {
        const camel = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
        this.dataset[camel] = s;
      }
    }
    getAttribute(name) { return this.attributes.has(name) ? this.attributes.get(name) : null; }
    hasAttribute(name) { return this.attributes.has(name); }
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    dispatch(type, extra = {}) {
      const ev = Object.assign({
        target: this,
        currentTarget: this,
        preventDefault() {},
        stopPropagation() {},
      }, extra);
      for (const fn of this.listeners.get(type) || []) fn(ev);
    }
    getBoundingClientRect() { return { left: 100, top: 100, width: 400, height: 220, right: 500, bottom: 320 }; }
    focus() {}
    querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
    querySelectorAll(sel) {
      const out = [];
      const matches = el => {
        if (sel === 'i') return el.tagName === 'I';
        if (sel.startsWith('.')) return el.classList.contains(sel.slice(1));
        const tagClassMatch = sel.match(/^([a-z0-9]+)\.([a-z0-9_-]+)$/i);
        if (tagClassMatch) {
          return el.tagName === tagClassMatch[1].toUpperCase() && el.classList.contains(tagClassMatch[2]);
        }
        const attrMatch = sel.match(/^\[([a-z0-9_-]+)(?:="([^"]*)")?\]$/i);
        if (attrMatch) {
          const name = attrMatch[1];
          let val = el.getAttribute(name);
          if (val === null && name.startsWith('data-')) {
            const camel = name.slice(5).replace(/-([a-z])/g, (_, c) => c.toUpperCase());
            if (el.dataset[camel] !== undefined) val = String(el.dataset[camel]);
          }
          return attrMatch[2] === undefined ? val !== null : val === attrMatch[2];
        }
        return false;
      };
      const walk = node => {
        for (const ch of node.children) {
          if (matches(ch)) out.push(ch);
          walk(ch);
        }
      };
      walk(this);
      return out;
    }
  }

  const byId = new Map();
  const makeEl = (tag, id = '', cls = '') => {
    const el = new MiniElement(tag, id);
    if (cls) el._className = cls;
    if (id) byId.set(id, el);
    return el;
  };

  return { MiniElement, MiniTextNode, byId, makeEl, stats, resetStats() { Object.keys(stats).forEach(k => { stats[k] = 0; }); } };
}

test('Dashboard downloads detail modal: renders upload history directly without PT pushes tab, updates in-place without flicker, preserves scrollTop, retries failed job with CSRF', async () => {
  const dom = createRichMiniDOM();
  const dlCard = dom.makeEl('div', 'widget-downloads-card', 'apple-card widget-item dashboard-detail-card');
  dlCard.dataset.dashboardDetail = 'downloads';
  dom.makeEl('span', 'dl-client-pill', 'dash-bento-pill is-neutral');
  dom.makeEl('span', 'dl-speed-down');
  dom.makeEl('span', 'dl-speed-up');
  dom.makeEl('span', 'dl-chip-wrap-downloading');
  dom.makeEl('b', 'dl-chip-downloading');
  dom.makeEl('span', 'dl-chip-wrap-seeding');
  dom.makeEl('b', 'dl-chip-seeding');
  dom.makeEl('span', 'dl-chip-wrap-paused');
  dom.makeEl('b', 'dl-chip-paused');
  dom.makeEl('span', 'dl-chip-wrap-pushes');
  dom.makeEl('b', 'dl-chip-pushes');
  dom.makeEl('i', 'dl-refresh-icon');
  dom.makeEl('div', 'dl-overview-list');
  dom.makeEl('div', 'dashboard-detail-modal', 'dashboard-detail-modal');
  dom.makeEl('section', 'dashboard-detail-panel', 'dashboard-detail-panel');
  dom.makeEl('span', 'dashboard-detail-icon');
  dom.makeEl('h2', 'dashboard-detail-title');
  dom.makeEl('p', 'dashboard-detail-subtitle');
  dom.makeEl('span', 'dashboard-detail-kicker');
  dom.makeEl('span', 'dashboard-detail-updated');
  const refreshBtn = dom.makeEl('button', 'dashboard-detail-refresh');
  refreshBtn.appendChild(new dom.MiniElement('i'));
  dom.makeEl('div', 'dashboard-detail-periods');
  const detailBody = dom.makeEl('div', 'dashboard-detail-body');
  const detailFooter = dom.makeEl('footer', 'dashboard-detail-footer');

  const doc = {
    readyState: 'complete',
    hidden: false,
    cookie: 'ep_csrf=csrf-dash-u115',
    activeElement: null,
    body: new dom.MiniElement('body'),
    getElementById: id => dom.byId.get(id) || null,
    querySelectorAll: sel => (sel === '[data-dashboard-detail]' ? [dlCard] : []),
    createElement: tag => { dom.stats.createdElements += 1; return new dom.MiniElement(tag); },
    createTextNode: text => new dom.MiniTextNode(text),
    addEventListener() {},
  };

  let progressPct = 45.2;
  let speedBps = 12 * 1024 * 1024;
  const fetchCalls = [];
  const makeDownloadsPayload = () => ({
    dl_speed: 5 * 1024 * 1024,
    up_speed: 1 * 1024 * 1024,
    downloading: 1,
    seeding: 1,
    paused: 0,
    completed: 1,
    total: 2,
    configured_clients: 1,
    online_clients: 1,
    clients: [{ id: 1, name: 'MainQB', type: 'qbittorrent', enabled: true, online: true, dl_speed: 5 * 1024 * 1024, up_speed: 1 * 1024 * 1024, task_count: 2 }],
    tasks: [{ id: 't1', hash: 'abc', client_id: 1, client_name: 'MainQB', name: 'Dune.Part.Two.2024.2160p', progress: 50, size: 10e9, dl_speed: 5e6, up_speed: 0, state: 'downloading', category: 'movie' }],
    pt_pushes: [{ id: 201, title: 'Andor.S02E01.2160p', site_name: 'MTeam', status: 'pushed', dry_run: false, size_bytes: 3e9, created_at: '2026-12-30T11:00:00Z' }],
    transfers_115: { total: 0, recent_24h: 0, items: [] },
    upload_115: {
      enabled: true,
      active_count: 1,
      queued_count: 1,
      speed_bps: speedBps,
      total: 4,
      recent_24h: 4,
      active_jobs: [
        { id: 11, title: 'Severance.S02E01.2160p.WEB-DL', media_type: 'tv', status: 'uploading', upload_mode: 'multipart', progress_percent: progressPct, uploaded_bytes: 2e9, total_bytes: 4.5e9, speed_bps: speedBps, eta_seconds: 180, file_count: 2, completed_files: 1, current_file: 'S02E01.mkv', target_path: '/115转存/剧集/Severance', duration_ms: 0, created_at: '2026-12-30T11:10:00Z' },
      ],
      recent_jobs: [
        { id: 11, title: 'Severance.S02E01.2160p.WEB-DL', media_type: 'tv', status: 'uploading', upload_mode: 'multipart', progress_percent: progressPct, uploaded_bytes: 2e9, total_bytes: 4.5e9, speed_bps: speedBps, eta_seconds: 180, file_count: 2, completed_files: 1, current_file: 'S02E01.mkv', target_path: '/115转存/剧集/Severance', duration_ms: 0, created_at: '2026-12-30T11:10:00Z' },
        { id: 10, title: 'Oppenheimer.2023.2160p.REMUX', media_type: 'movie', status: 'completed', upload_mode: 'rapid', progress_percent: 100, uploaded_bytes: 40e9, total_bytes: 40e9, speed_bps: 0, file_count: 1, completed_files: 1, target_path: '/115转存/电影', duration_ms: 1400, created_at: '2026-12-30T10:30:00Z', finished_at: '2026-12-30T10:30:02Z' },
        { id: 9, title: 'Bad.Upload.2025.1080p', media_type: 'movie', status: 'failed', upload_mode: 'multipart', progress_percent: 12, uploaded_bytes: 500e6, total_bytes: 4e9, speed_bps: 0, file_count: 1, completed_files: 0, error_message: 'OSS timeout UID=secret123; CID=bad456', duration_ms: 42000, created_at: '2026-12-30T10:00:00Z' },
        { id: 8, title: 'Pending.Show.S01E02.1080p', media_type: 'tv', status: 'queued', upload_mode: '', progress_percent: 0, total_bytes: 2e9, file_count: 1, completed_files: 0, created_at: '2026-12-30T11:12:00Z' },
      ],
    },
    updated_at: '2026-12-30T11:15:00Z',
  });

  const intervals = [];
  const ctx = {
    console, URL, URLSearchParams, AbortController, Intl, Date, Math, Number, String, Array, Map, Set, JSON, Promise, Error,
    setTimeout(fn) { return setTimeout(fn, 999999).unref(); },
    clearTimeout,
    setInterval(fn, ms) { const id = intervals.length + 1; intervals.push({ id, fn, ms, cleared: false }); return id; },
    clearInterval(id) { const it = intervals.find(x => x.id === id); if (it) it.cleared = true; },
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    innerWidth: 1440, innerHeight: 900,
    document: doc,
    showToast() {},
    async fetch(url, opts = {}) {
      fetchCalls.push({ url, method: opts.method || 'GET', headers: opts.headers || {} });
      if (url.includes('/api/dashboard/downloads')) {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: makeDownloadsPayload() }) };
      }
      if (url.includes('/api/upload115/history')) {
        const p = makeDownloadsPayload().upload_115;
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: { items: p.recent_jobs, total: p.total, limit: 20, offset: 0, active_summary: { active_count: 1, queued_count: 1, active_jobs: p.active_jobs } },
          }),
        };
      }
      if (url.includes('/api/upload115/jobs/9/retry') && opts.method === 'POST') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { id: 9, status: 'queued' } }) };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(read('static/js/emby-links.js'), ctx);
  vm.runInContext(read('static/js/dashboard/utils.js'), ctx);
  vm.runInContext(read('static/js/dashboard/widgets.js'), ctx);
  vm.runInContext(read('static/js/dashboard/details.js'), ctx);

  // 1. Open modal -> renders 近期上传历史 directly without PT pushes tab, bottom links preserved
  ctx.openDashboardDetail('downloads', dlCard);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(ctx.DashboardDetailDownloads.getHistoryTab, undefined);
  assert.equal(ctx.DashboardDetailDownloads.setHistoryTab, undefined);
  assert.equal(typeof ctx.DashboardDetailDownloads.retryUploadJob, 'function');
  assert.equal(typeof ctx.DashboardDetailDownloads.redactUploadErrorText, 'function');
  assert.match(detailFooter.innerHTML, /订阅与 PT/);
  assert.match(detailFooter.innerHTML, /下载器配置/);

  const root = detailBody.querySelector('[data-dl-detail-root="1"]');
  assert.ok(root);
  assert.equal(root.querySelector('[data-dl-history-tab="pt"]'), null, 'PT pushes tab button must be removed');
  assert.equal(root.querySelector('[data-dl-history-tab="upload115"]'), null, 'upload history seg tab button must be removed');
  assert.equal(root.querySelector('[data-dl-history-panel="pt"]'), null, 'PT pushes panel must be removed');
  assert.equal(root.querySelector('.detail-dl-seg-tabs'), null, 'seg tabs container must be removed');
  assert.doesNotMatch(root.textContent, /近期 PT 推种/, 'modal must not mention removed PT pushes tab');

  const sectionTitles = root.querySelectorAll('h3.detail-section-title').map(el => el.textContent);
  assert.ok(sectionTitles.includes('115 上传队列'), 'must render standard h3.detail-section-title for 115 上传队列');
  const uploadPanel = root.querySelector('[data-dl-history-panel="upload115"]');
  assert.ok(uploadPanel, 'upload history panel must be mounted directly');
  assert.ok(root.querySelector('[data-dl-u115-status="1"]'), '115 upload queue must render status filter select');
  assert.ok(root.querySelector('[data-dl-u115-scan="1"]'), '115 upload queue must render scan button');
  assert.ok(root.querySelector('[data-dl-u115-refresh="1"]'), '115 upload queue must render refresh button');
  assert.match(root._dlDetailRefs.kpiClients.noteEl.textContent, /115 直传近 24h 4 条/);
  assert.doesNotMatch(root._dlDetailRefs.kpiClients.noteEl.textContent, /近期推种/);

  const uploadRows = root.querySelectorAll('.detail-dl-upload-row');
  assert.equal(uploadRows.length, 4);
  const activeRowRef = uploadRows[0];
  assert.match(activeRowRef.textContent, /剧集/);
  assert.match(activeRowRef.textContent, /上传中 45\.2% · 12\.0 MB\/s/);
  assert.match(uploadRows[1].textContent, /电影/);
  assert.match(uploadRows[1].textContent, /秒传完成/);
  assert.match(uploadRows[1].textContent, /耗时 1\.4s/);
  assert.match(uploadRows[2].textContent, /失败/);
  assert.doesNotMatch(uploadRows[2].textContent, /secret123|bad456/, 'error message must redact cookie values');
  assert.match(uploadRows[3].textContent, /排队中/);

  // 2. Progress poll updates row 1 IN PLACE with 0 loading flashes, 0 innerHTML writes, and exact scrollTop preservation
  detailBody.scrollTop = 260;
  dom.resetStats();
  progressPct = 78.6;
  speedBps = 22 * 1024 * 1024;
  const dlPoll = intervals.find(i => !i.cleared && i.ms === 10000);
  dlPoll.fn();
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(dom.stats.loadingInserted, 0);
  assert.equal(dom.stats.innerHTMLWrites, 0);
  assert.equal(root.querySelectorAll('.detail-dl-upload-row')[0], activeRowRef, 'upload row DOM node must be reused in place');
  assert.match(activeRowRef.textContent, /上传中 78\.6% · 22\.0 MB\/s/);
  assert.equal(detailBody.scrollTop, 260, 'scrollTop must stay exact on progress refresh');

  // 3. Retry button on failed job POSTs /api/upload115/jobs/9/retry with X-CSRF-Token
  const retryBtn = uploadRows[2].querySelector('.detail-dl-retry-btn');
  assert.ok(retryBtn, 'failed row must render retry button');
  retryBtn.dispatch('click');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  const retryCall = fetchCalls.find(c => c.url.includes('/api/upload115/jobs/9/retry'));
  assert.ok(retryCall, 'retry click must POST retry endpoint');
  assert.equal(retryCall.method, 'POST');
  assert.equal(retryCall.headers['X-CSRF-Token'], 'csrf-dash-u115');
});

test('Dashboard Push History & 115 Upload Queue: card sub-views, detail modal status filter & refresh, 已入库跳过/网盘优先 tags, and Subscriptions removal + deep-link redirect', async () => {
  // 1. Subscriptions Center template & CSS no longer contain Push History or 115 Upload Queue panel
  const subsHtml = read('templates/subscriptions.html');
  const subsCss = read('static/css/subscriptions.css');
  assert.doesNotMatch(subsHtml, /id="sc-pt-history-table-wrap"/, 'subscriptions.html must remove push history table');
  assert.doesNotMatch(subsHtml, /id="sc-u115-queue-table-wrap"/, 'subscriptions.html must remove 115 upload queue table');
  assert.doesNotMatch(subsHtml, /id="sc-u115-live-bar"/, 'subscriptions.html must remove 115 live bar');
  assert.doesNotMatch(subsHtml, /data-sc-pt-hist-view=/, 'subscriptions.html must remove push history / 115 queue sub-tabs');
  assert.doesNotMatch(subsCss, /\.sc-u115-/, 'subscriptions.css must clean removed .sc-u115-* rules');

  // 2. Subscriptions Center legacy deep links redirect cleanly to Dashboard /
  const redirects = [];
  const subsCtx = {
    URLSearchParams, console,
    location: { search: '?tab=history', hash: '', replace(u) { redirects.push(u); } },
    document: { readyState: 'complete', hidden: false, getElementById: () => null, querySelectorAll: () => [], addEventListener() {} },
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }),
  };
  subsCtx.window = subsCtx;
  vm.runInNewContext(read('static/js/subscriptions.js'), subsCtx);
  const sc = subsCtx.SubscriptionCenter;
  assert.equal(sc.resolveLegacyDashboardRedirect('?tab=history', ''), '/?detail=subscriptions#push-history');
  assert.equal(sc.resolveLegacyDashboardRedirect('', '#history'), '/?detail=subscriptions#push-history');
  assert.equal(sc.resolveLegacyDashboardRedirect('?tab=upload115', ''), '/?detail=downloads#upload115');
  assert.equal(sc.resolveLegacyDashboardRedirect('', '#upload115'), '/?detail=downloads#upload115');
  assert.equal(sc.resolveLegacyDashboardRedirect('?tab=pt', ''), '');
  await sc.init();
  assert.deepEqual(redirects, ['/?detail=subscriptions#push-history'], 'visiting /subscriptions?tab=history must redirect to Dashboard /');

  // 3. Dashboard cards & detail modals render Push History (with status filter, refresh, 已入库跳过 / 网盘优先) & 115 Upload Queue (progress, retry, cancel, scan, refresh)
  const dom = createRichMiniDOM();
  const subsCard = dom.makeEl('div', 'widget-subscriptions', 'apple-card widget-item dashboard-detail-card');
  subsCard.dataset.dashboardDetail = 'subscriptions';
  const dlCard = dom.makeEl('div', 'widget-downloads', 'apple-card widget-item dashboard-detail-card');
  dlCard.dataset.dashboardDetail = 'downloads';
  dom.makeEl('div', 'subs-kpis-bar', 'dash-subs-kpis');
  dom.makeEl('div', 'subs-overview-list', 'dash-bento-list');
  const subsHistPanel = dom.makeEl('div', 'subs-history-panel', 'dash-bento-subpanel hidden');
  const subsHistSelect = dom.makeEl('select', 'dash-subs-hist-status');
  const subsHistList = dom.makeEl('div', 'subs-history-list');
  dom.makeEl('i', 'dash-subs-hist-refresh-icon');

  dom.makeEl('div', 'dl-speed-bar', 'dash-dl-bar');
  dom.makeEl('div', 'dl-overview-list', 'dash-bento-list');
  const dlU115Panel = dom.makeEl('div', 'dl-u115-panel', 'dash-bento-subpanel hidden');
  const dlU115Select = dom.makeEl('select', 'dash-dl-u115-status');
  const dlU115Badge = dom.makeEl('span', 'dl-u115-tab-badge', 'dash-bento-seg-badge hidden');
  const dlU115Summary = dom.makeEl('span', 'dash-dl-u115-live-summary');
  const dlU115List = dom.makeEl('div', 'dl-u115-list');
  dom.makeEl('button', 'dash-dl-u115-scan');
  dom.makeEl('i', 'dash-dl-u115-refresh-icon');

  const subsViewActive = dom.makeEl('button', '', 'dash-bento-seg-btn is-active');
  subsViewActive.setAttribute('data-subs-view', 'active');
  const subsViewHist = dom.makeEl('button', '', 'dash-bento-seg-btn');
  subsViewHist.setAttribute('data-subs-view', 'history');
  const dlViewTasks = dom.makeEl('button', '', 'dash-bento-seg-btn is-active');
  dlViewTasks.setAttribute('data-dl-view', 'tasks');
  const dlViewUpload = dom.makeEl('button', '', 'dash-bento-seg-btn');
  dlViewUpload.setAttribute('data-dl-view', 'upload115');

  dom.makeEl('div', 'dashboard-detail-modal', 'dashboard-detail-modal');
  dom.makeEl('section', 'dashboard-detail-panel', 'dashboard-detail-panel');
  dom.makeEl('span', 'dashboard-detail-icon');
  dom.makeEl('h2', 'dashboard-detail-title');
  dom.makeEl('p', 'dashboard-detail-subtitle');
  dom.makeEl('span', 'dashboard-detail-kicker');
  dom.makeEl('span', 'dashboard-detail-updated');
  const detailRefresh = dom.makeEl('button', 'dashboard-detail-refresh');
  detailRefresh.appendChild(new dom.MiniElement('i'));
  dom.makeEl('div', 'dashboard-detail-periods');
  const detailBody = dom.makeEl('div', 'dashboard-detail-body');
  dom.makeEl('footer', 'dashboard-detail-footer');

  const calls = [];
  const ptHistoryFixtures = [
    {
      id: 401, site_name: 'MTeam', torrent_title: 'Andor.S02E01.2160p', season: 2, episode: 1,
      size_bytes: 4e9, rule_score: 95, target_save_path: '/media/待上传/',
      status: 'skipped_in_library', dry_run: false, message: '媒体库已存在 S02E01', created_at: '2026-12-31T10:00:00Z',
    },
    {
      id: 402, site_name: 'HDHome', torrent_title: 'Dune.Part.Two.2024.2160p', season: 0, episode: 0,
      size_bytes: 12e9, rule_score: 98, target_save_path: '/115转存/电影',
      status: 'skipped_cloud', dry_run: false, message: '已由 115 网盘优先转存', created_at: '2026-12-31T09:50:00Z',
    },
    {
      id: 403, site_name: 'MTeam', torrent_title: 'Severance.S02E02.2160p', season: 2, episode: 2,
      size_bytes: 5e9, rule_score: 92, target_save_path: '/media/待上传/',
      status: 'pushed', dry_run: false, message: '推送成功', created_at: '2026-12-31T09:40:00Z',
      upload_job: { id: 88, status: 'failed', error_message: 'Upload err UID=secret999' },
    },
  ];
  const upload115Fixtures = [
    {
      id: 87, source_type: 'qb', media_type: 'tv', title: 'Severance.S02E01.2160p',
      status: 'uploading', upload_mode: 'multipart', progress_percent: 66.5,
      uploaded_bytes: 2.66e9, total_bytes: 4e9, speed_bps: 20 * 1024 * 1024, eta_seconds: 65,
      file_count: 2, completed_files: 1, current_file: 'S02E01.mkv', created_at: '2026-12-31T10:05:00Z',
    },
    {
      id: 88, source_type: 'standalone', media_type: 'movie', title: 'Failed.Movie.2025.2160p',
      status: 'failed', upload_mode: 'multipart', progress_percent: 10,
      total_bytes: 6e9, file_count: 1, completed_files: 0, error_message: 'OSS err Cookie=UID=leak888; SEID=tok777',
      created_at: '2026-12-31T09:30:00Z',
    },
  ];

  const doc = {
    readyState: 'complete',
    hidden: false,
    cookie: 'ep_csrf=csrf-dash-hist',
    activeElement: null,
    body: new dom.MiniElement('body'),
    getElementById: id => dom.byId.get(id) || null,
    querySelectorAll: sel => {
      if (sel === '[data-dashboard-detail]') return [subsCard, dlCard];
      if (sel === '[data-subs-view]') return [subsViewActive, subsViewHist];
      if (sel === '[data-dl-view]') return [dlViewTasks, dlViewUpload];
      return [];
    },
    createElement: tag => new dom.MiniElement(tag),
    createTextNode: text => new dom.MiniTextNode(text),
    addEventListener() {},
  };

  const dashCtx = {
    console, URL, URLSearchParams, AbortController, Intl, Date, Math, Number, String, Array, Map, Set, JSON, Promise, Error,
    setTimeout: fn => setTimeout(fn, 999999).unref(),
    clearTimeout,
    setInterval: () => 1,
    clearInterval() {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '', hash: '' },
    innerWidth: 1440, innerHeight: 900,
    document: doc,
    showToast() {},
    async fetch(url, opts = {}) {
      calls.push({ url, method: opts.method || 'GET', headers: opts.headers || {} });
      if (url.includes('/api/dashboard/subscriptions')) {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: { active: 2, total: 3, movies: 1, tv: 2, pt_sites_enabled: 2, pt_sites_total: 2, pt_rss_enabled: true, subscriptions: [], pt_pushes: [] },
          }),
        };
      }
      if (url.includes('/api/subscription-center/pt/history')) {
        const u = new URL(url, 'https://hub.example.com');
        const st = u.searchParams.get('status') || '';
        const filtered = st ? ptHistoryFixtures.filter(i => i.status === st) : ptHistoryFixtures;
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { items: filtered, total: filtered.length } }) };
      }
      if (url.includes('/api/upload115/history')) {
        const u = new URL(url, 'https://hub.example.com');
        const st = u.searchParams.get('status') || '';
        const filtered = st ? upload115Fixtures.filter(i => i.status === st) : upload115Fixtures;
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: {
              items: filtered,
              total: filtered.length,
              active_summary: { active_count: 1, queued_count: 0, speed_bps: 20 * 1024 * 1024, active_jobs: [upload115Fixtures[0]] },
            },
          }),
        };
      }
      if (url.includes('/api/upload115/scan') && opts.method === 'POST') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { message: '扫描完成' } }) };
      }
      if (url.includes('/api/upload115/jobs/88/retry') && opts.method === 'POST') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { id: 88, status: 'queued' } }) };
      }
      if (url.includes('/api/upload115/jobs/87/cancel') && opts.method === 'POST') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { id: 87, status: 'skipped' } }) };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  dashCtx.window = dashCtx;
  vm.createContext(dashCtx);
  vm.runInContext(read('static/js/emby-links.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/utils.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/widgets.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/details.js'), dashCtx);

  // Switch Subscriptions Bento card to Push History sub-view -> renders 已入库跳过 & 网盘优先 badges
  dashCtx.switchSubsCardView('history');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(subsHistPanel.classList.contains('hidden'), false);
  assert.match(subsHistList.innerHTML, /已入库跳过/);
  assert.match(subsHistList.innerHTML, /网盘优先/);
  assert.match(subsHistList.innerHTML, /已推送/);

  // Filter Subscriptions card Push History by skipped_cloud & refresh
  subsHistSelect.value = 'skipped_cloud';
  await dashCtx.refreshDashboardPushHistory();
  assert.ok(calls.some(c => c.url.includes('/api/subscription-center/pt/history') && c.url.includes('status=skipped_cloud')));
  assert.match(subsHistList.innerHTML, /网盘优先/);
  assert.doesNotMatch(subsHistList.innerHTML, /已入库跳过/);

  // Open Subscriptions detail modal -> displays full 推送历史 with status filter, refresh, 已入库跳过 & 网盘优先 tags and redacted inline error
  dashCtx.openDashboardDetail('subscriptions', subsCard);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.match(detailBody.innerHTML, /id="detail-subs-push-status"/);
  assert.match(detailBody.innerHTML, /id="detail-subs-push-refresh"/);
  assert.match(detailBody.innerHTML, /已入库跳过/);
  assert.match(detailBody.innerHTML, /网盘优先/);
  assert.doesNotMatch(detailBody.innerHTML, /secret999/, 'inline upload error in subscriptions detail modal must be redacted');

  // Switch Downloads Bento card to 115 上传队列 sub-view -> shows live progress, badge, redacted error, retry/cancel & scan with CSRF
  dashCtx.switchDownloadsCardView('upload115');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(dlU115Panel.classList.contains('hidden'), false);
  assert.equal(dlU115Badge.textContent, '1');
  assert.match(dlU115Summary.textContent, /上传中 1 · 20\.0 MB\/s/);
  assert.match(dlU115List.innerHTML, /上传中 66\.5% · 20\.0 MB\/s/);
  assert.match(dlU115List.innerHTML, /data-dash-u115-retry="88"/);
  assert.match(dlU115List.innerHTML, /data-dash-u115-cancel="87"/);
  assert.doesNotMatch(dlU115List.innerHTML, /leak888|tok777/, 'card 115 queue error must redact cookie secrets');

  // Status filter, retry, cancel & scan on Downloads card 115 queue
  dlU115Select.value = 'failed';
  await dashCtx.refreshDashboardUpload115Queue();
  assert.ok(calls.some(c => c.url.includes('/api/upload115/history') && c.url.includes('status=failed')));
  await dashCtx.retryDashboardCardUpload115Job(88);
  await dashCtx.cancelDashboardCardUpload115Job(87);
  await dashCtx.triggerDashboardUpload115Scan();
  assert.equal(calls.find(c => c.url.includes('/api/upload115/jobs/88/retry')).headers['X-CSRF-Token'], 'csrf-dash-hist');
  assert.equal(calls.find(c => c.url.includes('/api/upload115/jobs/87/cancel')).headers['X-CSRF-Token'], 'csrf-dash-hist');
  assert.equal(calls.find(c => c.url.includes('/api/upload115/scan')).headers['X-CSRF-Token'], 'csrf-dash-hist');

  // Deep link resolver on Dashboard
  assert.deepEqual({ ...dashCtx.resolveDashboardDeepLink('?detail=subscriptions', '#push-history') }, { kind: 'subscriptions', subView: 'history' });
  assert.deepEqual({ ...dashCtx.resolveDashboardDeepLink('?detail=downloads', '#upload115') }, { kind: 'downloads', subView: 'upload115' });
  assert.equal(dashCtx.resolveDashboardDeepLink('', ''), null);
});

test('Settings page 115 local upload card: config read/write, validation, scan trigger, CSRF, and strict secret redaction', async () => {
  const dom = createRichMiniDOM();
  dom.makeEl('div', 'upload115-settings-card');
  const form = dom.makeEl('form', 'upload115-config-form');
  const statusPill = dom.makeEl('span', 'u115-status-pill');
  const enabledCb = dom.makeEl('input', 'u115-enabled');
  const enabledLabel = dom.makeEl('span', 'u115-enabled-label');
  const cookieState = dom.makeEl('strong', 'u115-cookie-state');
  const dirState = dom.makeEl('strong', 'u115-dir-state');
  const queueState = dom.makeEl('strong', 'u115-queue-state');
  const historyState = dom.makeEl('strong', 'u115-history-state');
  const lastScanMeta = dom.makeEl('div', 'u115-last-scan-meta');
  const lastScanErr = dom.makeEl('div', 'u115-last-scan-error', 'u115-cfg-scan-err hidden');
  const watchDir = dom.makeEl('input', 'u115-watch-dir');
  const movieCid = dom.makeEl('input', 'u115-movie-cid');
  const tvCid = dom.makeEl('input', 'u115-tv-cid');
  const maxConc = dom.makeEl('input', 'u115-max-concurrency');
  const delaySec = dom.makeEl('input', 'u115-upload-delay');
  const speedLimit = dom.makeEl('input', 'u115-speed-limit');
  const settleSec = dom.makeEl('input', 'u115-settle-seconds');
  const pollInterval = dom.makeEl('input', 'u115-poll-interval');
  const maxRetries = dom.makeEl('input', 'u115-max-retries');
  const scanStandalone = dom.makeEl('input', 'u115-scan-standalone');
  const delTorrent = dom.makeEl('input', 'u115-delete-torrent');
  const delLocal = dom.makeEl('input', 'u115-delete-local');
  const scanResult = dom.makeEl('div', 'u115-scan-result', 'u115-cfg-scan-result hidden');
  const saveBtn = dom.makeEl('button', 'u115-save-btn');
  const scanBtn = dom.makeEl('button', 'u115-scan-btn');
  const refreshBtn = dom.makeEl('button', 'u115-refresh-btn');

  const toasts = [];
  const calls = [];
  let serverCfg = {
    enabled: false,
    has_115_cookie: true,
    watch_dir: '/media/待上传/',
    movie_target_cid: '3557633629712549451',
    tv_target_cid: '3557633689993086216',
    max_concurrency: 1,
    upload_delay_seconds: 3,
    speed_limit_kbps: 0,
    scan_standalone_files: true,
    settle_seconds: 60,
    delete_torrent_after_upload: true,
    delete_local_after_upload: true,
    max_retries: 3,
    poll_interval_seconds: 30,
  };

  const ctx = {
    console, Date, Math, Number, String, JSON, Promise, Error,
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=csrf-settings-u115',
      getElementById: id => dom.byId.get(id) || null,
      addEventListener() {},
    },
    showSettingsToast(msg, level) { toasts.push({ msg, level }); },
    async fetch(url, opts = {}) {
      const method = opts.method || 'GET';
      const body = opts.body ? JSON.parse(opts.body) : null;
      calls.push({ url, method, headers: opts.headers || {}, body });
      if (url === '/api/upload115/config' && method === 'GET') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: serverCfg }) };
      }
      if (url === '/api/upload115/config' && method === 'PUT') {
        serverCfg = Object.assign({}, serverCfg, body);
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: serverCfg, message: '115 本地上传引擎配置已保存' }) };
      }
      if (url === '/api/upload115/status' && method === 'GET') {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: {
              enabled: serverCfg.enabled,
              running: serverCfg.enabled,
              has_115_cookie: true,
              watch_dir: serverCfg.watch_dir,
              watch_dir_exists: true,
              last_scan_at: '2026-12-30T11:30:00Z',
              last_scan_error: 'transient error UID=secret_uid_val; OSSAccessKeyId=AKIASECRET99',
              total_jobs: 12,
              completed_jobs: 10,
              failed_jobs: 1,
              active_summary: { active_count: 1, queued_count: 2, speed_bps: 15 * 1024 * 1024 },
            },
          }),
        };
      }
      if (url === '/api/upload115/scan' && method === 'POST') {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: { scanned_qb: 3, enqueued_qb: 1, scanned_standalone: 2, enqueued_standalone: 1 },
          }),
        };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(read('static/js/settings-upload115.js'), ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // 1. Loaded config & runtime status rendered with strict redaction
  assert.equal(watchDir.value, '/media/待上传/');
  assert.equal(movieCid.value, '3557633629712549451');
  assert.equal(tvCid.value, '3557633689993086216');
  assert.equal(enabledLabel.textContent, '已停用');
  assert.match(cookieState.textContent, /已就绪（已脱敏）/);
  assert.equal(dirState.textContent, '目录可访问');
  assert.match(queueState.textContent, /进行中 1 · 排队 2 · 15\.0 MB\/s/);
  assert.match(historyState.textContent, /完成 10 \/ 共 12 · 失败 1/);
  assert.equal(lastScanErr.classList.contains('hidden'), false);
  assert.doesNotMatch(lastScanErr.textContent, /secret_uid_val|AKIASECRET99/, 'runtime error must redact cookie & OSS AK');

  // 2. Validation rejects invalid watch_dir before network call
  watchDir.value = 'relative/bad/path';
  await ctx.SettingsUpload115.saveConfig();
  assert.equal(calls.some(c => c.method === 'PUT'), false);
  assert.equal(toasts[toasts.length - 1].level, 'error');

  // 3. Valid form submission PUTs /api/upload115/config with CSRF token
  watchDir.value = '/media/待上传/';
  enabledCb.checked = true;
  maxConc.value = '2';
  delaySec.value = '5';
  speedLimit.value = '4096';
  scanStandalone.checked = true;
  delTorrent.checked = false;
  delLocal.checked = true;

  await ctx.SettingsUpload115.saveConfig();
  const putCall = calls.find(c => c.url === '/api/upload115/config' && c.method === 'PUT');
  assert.ok(putCall);
  assert.equal(putCall.headers['X-CSRF-Token'], 'csrf-settings-u115');
  assert.equal(putCall.body.enabled, true);
  assert.equal(putCall.body.max_concurrency, 2);
  assert.equal(putCall.body.upload_delay_seconds, 5);
  assert.equal(putCall.body.speed_limit_kbps, 4096);
  assert.equal(putCall.body.delete_torrent_after_upload, false);
  assert.equal(putCall.body.delete_local_after_upload, true);
  assert.equal(statusPill.textContent, '上传中 · 1 项');

  // 4. Trigger scan POSTs /api/upload115/scan with CSRF and displays summary
  await ctx.SettingsUpload115.triggerScan();
  const scanCall = calls.find(c => c.url === '/api/upload115/scan' && c.method === 'POST');
  assert.ok(scanCall);
  assert.equal(scanCall.headers['X-CSRF-Token'], 'csrf-settings-u115');
  assert.equal(scanResult.classList.contains('hidden'), false);
  assert.match(scanResult.textContent, /qB 发现 3（入队 1），独立文件发现 2（入队 1）/);

  void form; void saveBtn; void scanBtn; void refreshBtn; void lastScanMeta; void settleSec; void pollInterval; void maxRetries;
});

test('Static assets audit: zero active backdrop-filter across dashboard/subscriptions/settings CSS, cache suffixes bumped, tabular-nums enabled', () => {
  for (const cssRel of ['static/css/dashboard.css', 'static/css/subscriptions.css', 'static/css/settings.css']) {
    const css = read(cssRel);
    const activeBackdrop = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
      .map(m => m[1].trim().toLowerCase())
      .filter(v => v !== 'none');
    assert.deepEqual(activeBackdrop, [], `${cssRel} must have zero active non-none backdrop-filter`);
  }

  const indexHtml = read('templates/index.html');
  assert.match(indexHtml, /dashboard\.css\?v=\{\{\s*asset_version\s*\}\}-b2x3-p2-calposter-dlnoflicker-upload115-nouploadpt-bento2-dashhist1/);
  assert.match(indexHtml, /widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261225-recentv7-20261229-extposter-calposter-dlnoflicker-upload115-nouploadpt-bento2-dashhist1/);
  assert.match(indexHtml, /details\.js\?v=\{\{\s*asset_version\s*\}\}-20261229-extposter-calposter-dlnoflicker-upload115-nouploadpt-bento2-cloudfirst1-dashhist1/);
  assert.equal(indexHtml.includes('dl-chip-wrap-pushes'), false, 'index.html must not contain duplicate dl-chip-wrap-pushes chip');
  assert.match(indexHtml, /id="subs-history-panel"/);
  assert.match(indexHtml, /id="dl-u115-panel"/);

  const subsHtml = read('templates/subscriptions.html');
  assert.match(subsHtml, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1-washcond1-nopop1-cloudfirst1-dashhist1/);
  assert.match(subsHtml, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1-washcond1-nopop1-cloudfirst1-dashhist1/);

  const settingsHtml = read('templates/settings.html');
  assert.match(settingsHtml, /settings\.css\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified/);
  assert.match(settingsHtml, /settings-downloaders\.js\?v=\{\{\s*asset_version\s*\}\}-dl-u115/);
  assert.match(settingsHtml, /settings-upload115\.js\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified-dl-u115-bento-v2-dashhist1/);
  assert.match(settingsHtml, /settings-cloud115\.js\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified-dl-u115/);
  assert.match(settingsHtml, /id="downloader-clients"/);
  assert.match(settingsHtml, /id="cloud115-unified-card"/);
  assert.match(settingsHtml, /id="upload115-settings-card"/);
  assert.match(settingsHtml, /id="s115-dir-picker-modal"/);
  assert.match(settingsHtml, /id="u115-view-queue-link"[^>]*href="\/\?detail=downloads#upload115"|href="\/\?detail=downloads#upload115"[^>]*id="u115-view-queue-link"/);

  // Tabular-nums coverage on dynamic numeric selectors
  assert.match(read('static/css/dashboard.css'), /\.detail-dl-upload-pill\s*\{[^}]*font-variant-numeric:\s*tabular-nums/);
  assert.match(read('static/css/dashboard.css'), /\.dash-bento-seg-badge\s*\{[^}]*font-variant-numeric:\s*tabular-nums/);
  assert.match(read('static/css/dashboard.css'), /\.dash-subpanel-meta\s*\{[^}]*font-variant-numeric:\s*tabular-nums/);
  assert.match(read('static/css/settings.css'), /\.u115-cfg-num\s*\{[^}]*font-variant-numeric:\s*tabular-nums/);

  // Settings cards must not use uncompiled Tailwind classes and must place #upload115-settings-card inside #downloader-clients
  const dlStart = settingsHtml.indexOf('id="downloader-clients"');
  const cardStart = settingsHtml.indexOf('id="cloud115-unified-card"');
  const nextCard = settingsHtml.indexOf('数据库管理中心', cardStart);
  assert.ok(dlStart > 0 && cardStart > dlStart && nextCard > cardStart, 'must locate #downloader-clients and #cloud115-unified-card blocks');
  const dlHtml = settingsHtml.slice(dlStart, cardStart);
  const cardHtml = settingsHtml.slice(cardStart, nextCard);
  const forbiddenClasses = [
    'hover:bg-sky-100',
    'dark:bg-sky-500/15',
    'dark:hover:bg-sky-500/25',
    'border-sky-200/70',
    'dark:border-sky-400/20',
    'text-[10.5px]',
    'xl:col-span-3',
  ];
  for (const cls of forbiddenClasses) {
    assert.equal(dlHtml.includes(cls), false, `#downloader-clients must not contain uncompiled class ${cls}`);
    assert.equal(cardHtml.includes(cls), false, `#cloud115-unified-card must not contain uncompiled class ${cls}`);
  }
  assert.match(dlHtml, /data-dl-tab="clients"/);
  assert.match(dlHtml, /data-dl-tab="upload"/);
  assert.match(dlHtml, /id="upload115-settings-card"/);
  assert.match(dlHtml, /id="u115-unified-dirs-banner"/);
  assert.match(dlHtml, /id="u115-goto-routing-btn"/);
  assert.match(dlHtml, /<details id="u115-advanced-cid-details"/);
  assert.doesNotMatch(dlHtml, /<details id="u115-advanced-cid-details"[^>]*\bopen\b/i, 'advanced CID details must be collapsed by default');
  assert.match(dlHtml, /id="u115-custom-cid-toggle"/);
  assert.match(dlHtml, /id="u115-scan-btn"[^>]*class="[^"]*u115-cfg-btn-scan/);
  assert.match(dlHtml, /class="[^"]*u115-cfg-toggle-desc/);
  assert.match(dlHtml, /id="u115-max-concurrency"[^>]*max="3"/);
  assert.match(dlHtml, /id="u115-upload-delay"[^>]*max="300"/);
  assert.match(dlHtml, /id="u115-max-retries"[^>]*max="10"/);

  assert.match(cardHtml, /115 网盘与默认存储路由/);
  assert.match(cardHtml, /data-s115-tab="routing"/);
  assert.match(cardHtml, /data-s115-tab="account"/);
  assert.doesNotMatch(cardHtml, /data-s115-tab="upload"/);
  assert.doesNotMatch(cardHtml, /id="upload115-settings-card"/);

  const settingsCss = read('static/css/settings.css');
  assert.match(settingsCss, /\.u115-cfg-btn-scan\s*\{/);
  assert.match(settingsCss, /html\.dark\s+\.u115-cfg-btn-scan\s*\{/);
  assert.match(settingsCss, /\.u115-cfg-toggle-desc\s*\{[^}]*font-size:\s*10\.5px/);
  assert.match(settingsCss, /\.s115-unified-card\s*\{/);
  assert.match(settingsCss, /\.s115-dir-modal\s*\{/);
  assert.match(settingsCss, /\.dl-card\s+\.dl-tabs\s*\{/);
  assert.match(settingsCss, /#downloader-clients\s+\.s115-upload-summary-grid\s*\{[^}]*repeat\(2,\s*minmax\(0,\s*1fr\)\)/);
  assert.match(settingsCss, /#downloader-clients\s+\.s115-upload-toggles-grid\s*\{[^}]*flex-direction:\s*column/);
});

test('Downloader & 115 settings cards: dual tabs, hash routing, add-btn visibility, goto-routing scrollIntoView, switchTab delegation, FBZ routing sync, account secret clear & custom override', async () => {
  const dom = createRichMiniDOM();
  const dlCard = dom.makeEl('div', 'downloader-clients', 'apple-card dl-card');
  const dlAddBtn = dom.makeEl('button', 'settings-downloaders-add-btn');
  dom.makeEl('span', 'settings-downloaders-count');
  dom.makeEl('div', 'settings-downloaders-list');
  const tabDlClients = dom.makeEl('button', 'tab-dl-clients', 's115-tab is-active');
  tabDlClients.dataset.dlTab = 'clients';
  const tabDlUpload = dom.makeEl('button', 'tab-dl-upload', 's115-tab');
  tabDlUpload.dataset.dlTab = 'upload';
  const panelDlClients = dom.makeEl('section', 'panel-dl-clients', 's115-panel');
  panelDlClients.dataset.dlPanel = 'clients';
  const panelUpload = dom.makeEl('section', 'upload115-settings-card', 's115-panel hidden');
  panelUpload.dataset.dlPanel = 'upload';

  const cloud115Card = dom.makeEl('div', 'cloud115-unified-card');
  const cloud115ScrollCalls = [];
  cloud115Card.scrollIntoView = (opts) => { cloud115ScrollCalls.push(opts); };
  const tabRouting = dom.makeEl('button', 'tab-routing', 's115-tab is-active');
  tabRouting.dataset.s115Tab = 'routing';
  const tabAccount = dom.makeEl('button', 'tab-account', 's115-tab');
  tabAccount.dataset.s115Tab = 'account';

  const panelRouting = dom.makeEl('section', 'panel-routing', 's115-panel');
  panelRouting.dataset.s115Panel = 'routing';
  const panelAccount = dom.makeEl('section', 'cloud115-account', 's115-panel hidden');
  panelAccount.dataset.s115Panel = 'account';

  dom.makeEl('div', 's115-routing-status', 's115-routing-notice hidden');
  dom.makeEl('div', 's115-routing-body');
  const routingAction = dom.makeEl('select', 's115-routing-action');
  routingAction.value = 'save_inbox';
  const routingWake = dom.makeEl('input', 's115-routing-auto-wake');
  const routingPrefer = dom.makeEl('input', 's115-routing-prefer-series');
  const routingChannels = dom.makeEl('div', 's115-routing-channels');
  dom.makeEl('button', 's115-routing-refresh-btn');
  dom.makeEl('button', 's115-routing-save-btn');
  const dirModal = dom.makeEl('div', 's115-dir-picker-modal', 's115-dir-modal hidden');
  dom.makeEl('p', 's115-dir-picker-subtitle');
  const dirCrumbs = dom.makeEl('div', 's115-dir-picker-breadcrumbs');
  dom.makeEl('div', 's115-dir-picker-list');
  dom.makeEl('span', 's115-dir-picker-selected');
  dom.makeEl('button', 's115-dir-picker-close');
  dom.makeEl('button', 's115-dir-picker-cancel');
  dom.makeEl('button', 's115-dir-picker-confirm');

  const statusPills = dom.makeEl('div', 's115-account-status-pills');
  const probeResult = dom.makeEl('div', 's115-probe-result', 's115-probe-result hidden');
  dom.makeEl('form', 's115-account-form');
  const cookieInput = dom.makeEl('input', 's115-cookie');
  const cookieMaskBadge = dom.makeEl('span', 's115-cookie-mask-badge');
  const clearCookieBtn = dom.makeEl('button', 's115-clear-cookie-btn', 's115-clear-btn hidden');
  const relayCookieInput = dom.makeEl('input', 's115-relay-cookie');
  dom.makeEl('span', 's115-relay-mask-badge');
  dom.makeEl('button', 's115-clear-relay-cookie-btn', 's115-clear-btn hidden');
  dom.makeEl('input', 's115-auto-offline');
  dom.makeEl('input', 's115-notify-enabled');
  dom.makeEl('input', 's115-dry-run');
  dom.makeEl('input', 's115-relay-enabled');
  dom.makeEl('input', 's115-relay-temp-dir');
  dom.makeEl('input', 's115-relay-timeout');
  dom.makeEl('input', 's115-folders');
  dom.makeEl('input', 's115-offline-folders');
  dom.makeEl('button', 's115-account-save-btn');
  dom.makeEl('button', 's115-test-primary-btn');
  dom.makeEl('button', 's115-test-relay-btn');
  dom.makeEl('button', 's115-test-all-btn');

  // Upload115 elements (now inside #downloader-clients Tab 2)
  dom.makeEl('form', 'upload115-config-form');
  dom.makeEl('span', 'u115-status-pill');
  dom.makeEl('input', 'u115-enabled');
  dom.makeEl('span', 'u115-enabled-label');
  dom.makeEl('strong', 'u115-cookie-state');
  dom.makeEl('strong', 'u115-dir-state');
  dom.makeEl('strong', 'u115-queue-state');
  dom.makeEl('strong', 'u115-history-state');
  dom.makeEl('div', 'u115-last-scan-meta');
  dom.makeEl('div', 'u115-last-scan-error', 'u115-cfg-scan-err hidden');
  const unifiedDirsText = dom.makeEl('div', 'u115-unified-dirs-text');
  const dirsModeBadge = dom.makeEl('span', 'u115-dirs-mode-badge');
  const gotoRoutingBtn = dom.makeEl('button', 'u115-goto-routing-btn');
  dom.makeEl('details', 'u115-advanced-cid-details');
  const customCidToggle = dom.makeEl('input', 'u115-custom-cid-toggle');
  const movieCidInput = dom.makeEl('input', 'u115-movie-cid');
  const tvCidInput = dom.makeEl('input', 'u115-tv-cid');
  const watchDirInput = dom.makeEl('input', 'u115-watch-dir');
  dom.makeEl('input', 'u115-max-concurrency');
  dom.makeEl('input', 'u115-upload-delay');
  dom.makeEl('input', 'u115-speed-limit');
  dom.makeEl('input', 'u115-settle-seconds');
  dom.makeEl('input', 'u115-poll-interval');
  dom.makeEl('input', 'u115-max-retries');
  dom.makeEl('input', 'u115-scan-standalone');
  dom.makeEl('input', 'u115-delete-torrent');
  dom.makeEl('input', 'u115-delete-local');
  dom.makeEl('div', 'u115-scan-result', 'u115-cfg-scan-result hidden');
  dom.makeEl('button', 'u115-save-btn');
  dom.makeEl('button', 'u115-scan-btn');
  dom.makeEl('button', 'u115-refresh-btn');

  const calls = [];
  let unifiedMovieCID = '3557633629712549451';
  let unifiedMovieName = '/115转存/电影';
  let unifiedTVCID = '3557633689993086216';
  let unifiedTVName = '/115转存/剧集';

  const docEl = dom.makeEl('html');
  const ctx = {
    console, URL, URLSearchParams, Date, Math, Number, String, JSON, Promise, Error, Set, Array, Object,
    setTimeout(fn) { return setTimeout(fn, 999999).unref(); },
    clearTimeout,
    requestAnimationFrame: fn => fn(),
    location: { hash: '#upload115-settings-card' },
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=csrf-unified-115',
      documentElement: docEl,
      body: new dom.MiniElement('body'),
      getElementById: id => dom.byId.get(id) || null,
      querySelectorAll: sel => {
        if (sel === '[data-dl-tab]') return [tabDlClients, tabDlUpload];
        if (sel === '[data-dl-panel]') return [panelDlClients, panelUpload];
        if (sel === '[data-s115-tab]') return [tabRouting, tabAccount];
        if (sel === '[data-s115-panel]') return [panelRouting, panelAccount];
        return [];
      },
      addEventListener() {},
    },
    addEventListener() {},
    showSettingsToast() {},
    async fetch(url, opts = {}) {
      const method = (opts.method || 'GET').toUpperCase();
      const body = opts.body ? JSON.parse(opts.body) : null;
      calls.push({ url, method, headers: opts.headers || {}, body });
      if (url.startsWith('/api/download-center/clients')) {
        const resPayload = { status: 'success', clients: [] };
        return { ok: true, status: 200, text: async () => JSON.stringify(resPayload), json: async () => resPayload };
      }
      if (url === '/api/plugins/hdhive/storage-routing' && method === 'GET') {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            config: {
              defaultDeliveryAction: 'save_inbox',
              autoWakeOrganizer: true,
              preferSeriesDirForMissing: true,
              channels: {
                '115': {
                  accountRefKind: 'v1', accountId: 'acc-115', accountProvider: 'cloud115', accountName: '主115',
                  movieDirId: unifiedMovieCID, movieDirName: unifiedMovieName,
                  tvDirId: unifiedTVCID, tvDirName: unifiedTVName,
                },
              },
            },
          }),
        };
      }
      if (url === '/api/plugins/hdhive/storage-routing' && method === 'PUT') {
        const ch = (body.channels && body.channels['115']) || {};
        if (ch.movieDirId) unifiedMovieCID = ch.movieDirId;
        if (ch.movieDirName) unifiedMovieName = ch.movieDirName;
        return { ok: true, status: 200, json: async () => ({ status: 'success', config: body }) };
      }
      if (url === '/api/plugins/hdhive/fbz/accounts') {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            items: [{ refKind: 'v1', id: 'acc-115', panType: '115', provider: 'cloud115', name: '主115', supportsTransfer: true, supportsEd2kOffline: true }],
          }),
        };
      }
      if (url.startsWith('/api/plugins/hdhive/fbz/cloud-dirs')) {
        const u = new URL(url, 'http://localhost');
        const pid = u.searchParams.get('parent_id') || '';
        if (!pid) return { ok: true, status: 200, json: async () => ({ status: 'success', items: [{ id: 'dir-new-inbox', name: '新收件箱' }] }) };
        return { ok: true, status: 200, json: async () => ({ status: 'success', items: [{ id: '88888888', name: '新电影' }] }) };
      }
      if (url === '/api/plugins/cloud115/config' && method === 'GET') {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: { values: { has_cookie: true, cookie: 'UI****99', has_relay_offline_cookie: false, auto_offline: true, notify_enabled: true, dry_run: false, relay_offline_enabled: true, relay_offline_temp_dir: '/临时离线中转', relay_offline_poll_timeout_sec: 90 } },
          }),
        };
      }
      if (url === '/api/plugins/cloud115/config' && method === 'PUT') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { values: { has_cookie: !body.clear_cookie, cookie: body.clear_cookie ? '' : 'UI****99', dry_run: body.dry_run } } }) };
      }
      if (url === '/api/plugins/cloud115/status') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', has_cookie: true, configured: true, dry_run: false, relay_offline_configured: false, relay_offline_active: false }) };
      }
      if (url === '/api/plugins/cloud115/test' && method === 'POST') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', primary: { ok: true, message: '主账号连通正常' } }) };
      }
      if (url === '/api/upload115/config' && method === 'GET') {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: {
              enabled: false, has_115_cookie: true, watch_dir: '/media/待上传/',
              movie_target_cid: unifiedMovieCID, tv_target_cid: unifiedTVCID,
              unified_movie_cid: unifiedMovieCID, unified_movie_dir_name: unifiedMovieName,
              unified_tv_cid: unifiedTVCID, unified_tv_dir_name: unifiedTVName,
              inherits_unified_dirs: true,
              max_concurrency: 1, upload_delay_seconds: 3, speed_limit_kbps: 0,
              scan_standalone_files: true, settle_seconds: 60,
              delete_torrent_after_upload: true, delete_local_after_upload: true,
              max_retries: 3, poll_interval_seconds: 30,
            },
          }),
        };
      }
      if (url === '/api/upload115/config' && method === 'PUT') {
        const movie = body.use_unified_dirs ? unifiedMovieCID : body.movie_target_cid;
        const tv = body.use_unified_dirs ? unifiedTVCID : body.tv_target_cid;
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: {
              enabled: body.enabled, has_115_cookie: true, watch_dir: body.watch_dir,
              movie_target_cid: movie, tv_target_cid: tv,
              unified_movie_cid: unifiedMovieCID, unified_movie_dir_name: unifiedMovieName,
              unified_tv_cid: unifiedTVCID, unified_tv_dir_name: unifiedTVName,
              inherits_unified_dirs: body.use_unified_dirs === true,
              max_concurrency: body.max_concurrency, upload_delay_seconds: body.upload_delay_seconds,
              speed_limit_kbps: body.speed_limit_kbps, scan_standalone_files: body.scan_standalone_files,
              settle_seconds: body.settle_seconds, delete_torrent_after_upload: body.delete_torrent_after_upload,
              delete_local_after_upload: body.delete_local_after_upload, max_retries: body.max_retries,
              poll_interval_seconds: body.poll_interval_seconds,
            },
          }),
        };
      }
      if (url === '/api/upload115/status') {
        return { ok: true, status: 200, json: async () => ({ status: 'success', data: { enabled: false, running: false, has_115_cookie: true, watch_dir: '/media/待上传/', watch_dir_exists: true, active_summary: {} } }) };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(read('static/js/settings-downloaders.js'), ctx);
  vm.runInContext(read('static/js/settings-upload115.js'), ctx);
  vm.runInContext(read('static/js/settings-cloud115.js'), ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // 1. Hash #upload115-settings-card activates SettingsDownloaders 'upload' tab and hides add button
  assert.equal(ctx.SettingsDownloaders.state.activeTab, 'upload');
  assert.equal(panelUpload.classList.contains('hidden'), false);
  assert.equal(panelDlClients.classList.contains('hidden'), true);
  assert.equal(dlAddBtn.classList.contains('hidden'), true, 'add downloader button must hide on upload tab');
  assert.equal(ctx.SettingsDownloaders.resolveTabFromHash('#cloud115-upload'), 'upload');
  assert.equal(ctx.SettingsDownloaders.resolveTabFromHash('#downloader-clients'), 'clients');
  assert.equal(ctx.SettingsCloud115.resolveTabFromHash('#upload115-settings-card'), '', 'SettingsCloud115 must not intercept #upload115-settings-card');
  assert.equal(ctx.SettingsCloud115.resolveTabFromHash('#cloud115-upload'), '', 'SettingsCloud115 must not intercept #cloud115-upload');
  assert.equal(ctx.SettingsCloud115.state.activeTab, 'routing');
  assert.match(unifiedDirsText.textContent, /\/115转存\/电影 \(3557633629712549451\)/);
  assert.equal(customCidToggle.checked, false);
  assert.equal(movieCidInput.disabled, true);
  assert.equal(dirsModeBadge.textContent, '自动继承');

  // Switching back to 'clients' restores add button; SettingsCloud115.switchTab('upload') delegates back to SettingsDownloaders
  ctx.SettingsDownloaders.switchTab('clients');
  assert.equal(ctx.SettingsDownloaders.state.activeTab, 'clients');
  assert.equal(dlAddBtn.classList.contains('hidden'), false, 'add downloader button must reappear on clients tab');
  assert.equal(panelUpload.classList.contains('hidden'), true);
  assert.equal(panelDlClients.classList.contains('hidden'), false);

  ctx.SettingsCloud115.switchTab('upload');
  await new Promise(r => setImmediate(r));
  assert.equal(ctx.SettingsDownloaders.state.activeTab, 'upload', 'SettingsCloud115.switchTab(upload) must delegate to SettingsDownloaders');
  assert.equal(dlAddBtn.classList.contains('hidden'), true);
  assert.equal(panelUpload.classList.contains('hidden'), false);

  // 2. Saving upload tab in inherit mode sends use_unified_dirs: true without requiring manual CID input
  watchDirInput.value = '/media/待上传/';
  movieCidInput.value = '';
  tvCidInput.value = '';
  await ctx.SettingsUpload115.saveConfig();
  const inheritPut = calls.find(c => c.url === '/api/upload115/config' && c.method === 'PUT');
  assert.ok(inheritPut);
  assert.equal(inheritPut.body.use_unified_dirs, true);
  assert.equal(inheritPut.body.movie_target_cid, undefined);

  // 3. Clicking "去修改目录" switches SettingsCloud115 to 'routing' and scrolls #cloud115-unified-card into view
  ctx.SettingsCloud115.switchTab('account');
  assert.equal(ctx.SettingsCloud115.state.activeTab, 'account');
  gotoRoutingBtn.dispatch('click');
  assert.equal(ctx.SettingsCloud115.state.activeTab, 'routing');
  assert.equal(panelRouting.classList.contains('hidden'), false);
  assert.equal(cloud115ScrollCalls.length, 1, 'goto-routing click must scroll #cloud115-unified-card into view');
  assert.equal(cloud115ScrollCalls[0].behavior, 'smooth');
  assert.equal(cloud115ScrollCalls[0].block, 'center');
  assert.match(routingChannels.innerHTML, /115 网盘/);
  assert.match(routingChannels.innerHTML, /离线下载（ED2K \/ 磁力）/);

  // 4. Visual dir picker selects new movie dir & saving storage routing immediately refreshes upload115 summary
  await ctx.SettingsCloud115.openDirPicker('115', 'movie');
  assert.equal(dirModal.classList.contains('hidden'), false);
  await ctx.SettingsCloud115.enterDirPicker('dir-new-inbox', '新收件箱');
  await ctx.SettingsCloud115.enterDirPicker('88888888', '新电影');
  assert.match(dirCrumbs.innerHTML, /新电影/);
  ctx.SettingsCloud115.confirmDirPicker();
  assert.equal(dirModal.classList.contains('hidden'), true);

  const uploadConfigCallsBefore = calls.filter(c => c.url === '/api/upload115/config' && c.method === 'GET').length;
  await ctx.SettingsCloud115.saveRouting();
  const routingPut = calls.find(c => c.url === '/api/plugins/hdhive/storage-routing' && c.method === 'PUT');
  assert.ok(routingPut);
  assert.equal(routingPut.headers['X-CSRF-Token'], 'csrf-unified-115');
  assert.equal(routingPut.body.channels['115'].movieDirId, '88888888');
  const uploadConfigCallsAfter = calls.filter(c => c.url === '/api/upload115/config' && c.method === 'GET').length;
  assert.ok(uploadConfigCallsAfter > uploadConfigCallsBefore, 'saveRouting() must trigger SettingsUpload115.loadAll()');
  assert.match(unifiedDirsText.textContent, /\/新收件箱\/新电影 \(88888888\)/, 'upload115 summary must immediately reflect saved unified routing');

  // 5. Tab 2 account test + secret clear + PUT /api/plugins/cloud115/config
  ctx.SettingsCloud115.switchTab('account');
  assert.equal(panelAccount.classList.contains('hidden'), false);
  assert.match(statusPills.innerHTML, /主号凭据已配置/);
  assert.match(cookieMaskBadge.textContent, /UI\*\*\*\*99/);
  assert.equal(clearCookieBtn.classList.contains('hidden'), false);

  await ctx.SettingsCloud115.testConnectivity('primary');
  assert.match(probeResult.innerHTML, /主账号连通正常/);

  ctx.SettingsCloud115.toggleSecretClear('cookie');
  assert.equal(cookieInput.disabled, true);
  await ctx.SettingsCloud115.saveAccount();
  const acctPut = calls.find(c => c.url === '/api/plugins/cloud115/config' && c.method === 'PUT');
  assert.ok(acctPut);
  assert.equal(acctPut.headers['X-CSRF-Token'], 'csrf-unified-115');
  assert.equal(acctPut.body.clear_cookie, true);

  // 6. Custom override mode in upload tab sends use_unified_dirs: false with numeric CIDs
  customCidToggle.checked = true;
  customCidToggle.dispatch('change');
  assert.equal(movieCidInput.disabled, false);
  movieCidInput.value = '999000111';
  tvCidInput.value = '999000222';
  await ctx.SettingsUpload115.saveConfig();
  const customPut = calls.filter(c => c.url === '/api/upload115/config' && c.method === 'PUT').pop();
  assert.equal(customPut.body.use_unified_dirs, false);
  assert.equal(customPut.body.movie_target_cid, '999000111');
  assert.equal(customPut.body.tv_target_cid, '999000222');

  void dlCard; void routingWake; void routingPrefer; void relayCookieInput;
});

test('Regression: settings-upload115 validatePayload aligns with backend bounds', () => {
  const dom = createRichMiniDOM();
  const ctx = {
    console, Date, Math, Number, String, JSON, Promise, Error,
    document: {
      readyState: 'complete',
      cookie: '',
      getElementById: id => dom.byId.get(id) || null,
      addEventListener() {},
    },
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }),
  };
  ctx.window = ctx;
  vm.runInNewContext(read('static/js/settings-upload115.js'), ctx);

  const valid = {
    watch_dir: '/media/待上传/',
    movie_target_cid: '3557633629712549451',
    tv_target_cid: '3557633689993086216',
    max_concurrency: 3,
    upload_delay_seconds: 300,
    speed_limit_kbps: 0,
    settle_seconds: 60,
    poll_interval_seconds: 30,
    max_retries: 10,
  };
  const validate = ctx.SettingsUpload115.validatePayload;
  assert.equal(validate(valid), '');

  assert.notEqual(validate(Object.assign({}, valid, { watch_dir: '/' })), '');
  assert.notEqual(validate(Object.assign({}, valid, { watch_dir: '///' })), '');
  assert.notEqual(validate(Object.assign({}, valid, { watch_dir: '/a/..' })), '');
  assert.notEqual(validate(Object.assign({}, valid, { movie_target_cid: '' })), '');
  assert.notEqual(validate(Object.assign({}, valid, { tv_target_cid: '' })), '');
  assert.notEqual(validate(Object.assign({}, valid, { max_concurrency: 4 })), '');
  assert.notEqual(validate(Object.assign({}, valid, { upload_delay_seconds: 301 })), '');
  assert.notEqual(validate(Object.assign({}, valid, { max_retries: 11 })), '');
});

test('Regression: settings-upload115 deep link targets Dashboard / and Dashboard upload115 retry/cancel buttons recover after API error', async () => {
  // 1. settings-upload115 deep link points to Dashboard / (never /subscriptions)
  const sDom = createRichMiniDOM();
  sDom.makeEl('div', 'upload115-settings-card');
  const queueLink = sDom.makeEl('a', 'u115-view-queue-link');
  const sCtx = {
    console, Date, Math, Number, String, JSON, Promise, Error,
    location: { href: '/settings' },
    document: {
      readyState: 'complete',
      cookie: '',
      getElementById: id => sDom.byId.get(id) || null,
      addEventListener() {},
    },
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }),
  };
  sCtx.window = sCtx;
  vm.runInNewContext(read('static/js/settings-upload115.js'), sCtx);
  assert.equal(sCtx.SettingsUpload115.DASHBOARD_UPLOAD_QUEUE_URL, '/?detail=downloads#upload115');
  assert.equal(sCtx.SettingsUpload115.getUploadQueueUrl(), '/?detail=downloads#upload115');
  assert.equal(queueLink.getAttribute('href'), '/?detail=downloads#upload115');
  assert.doesNotMatch(sCtx.SettingsUpload115.getUploadQueueUrl(), /\/subscriptions/);

  // 2. Dashboard downloads detail modal retry & cancel buttons recover on API 500 error
  const dom = createRichMiniDOM();
  const baseDoc = {
    readyState: 'complete',
    hidden: false,
    cookie: 'ep_csrf=csrf-reg-test',
    body: new dom.MiniElement('body'),
    getElementById: id => dom.byId.get(id) || null,
    querySelectorAll: () => [],
    createElement: tag => new dom.MiniElement(tag),
    createTextNode: text => new dom.MiniTextNode(text),
    addEventListener() {},
  };
  const dashCtx = {
    console, URL, URLSearchParams, AbortController, Intl, Date, Math, Number, String, Array, Map, Set, JSON, Promise, Error,
    setTimeout: fn => setTimeout(fn, 999999).unref(), clearTimeout,
    setInterval: () => 1, clearInterval() {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '', hash: '' },
    innerWidth: 1440, innerHeight: 900,
    document: baseDoc,
    showToast() {},
    async fetch(url) {
      if (url.includes('/retry') || url.includes('/cancel')) {
        return { ok: false, status: 500, json: async () => ({ status: 'error', message: 'server busy' }) };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  dashCtx.window = dashCtx;
  vm.createContext(dashCtx);
  vm.runInContext(read('static/js/emby-links.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/utils.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/widgets.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/details.js'), dashCtx);

  const retryBtn = dom.makeEl('button', '', 'detail-dl-retry-btn');
  retryBtn.textContent = '重试';
  await dashCtx.DashboardDetailDownloads.retryUploadJob(501, retryBtn);
  assert.equal(retryBtn.disabled, false, 'retry button must be re-enabled after API error');
  assert.equal(retryBtn.textContent, '重试', 'retry button label must restore after API error');

  const cancelBtn = dom.makeEl('button', '', 'detail-dl-cancel-btn');
  cancelBtn.textContent = '取消';
  await dashCtx.DashboardDetailDownloads.cancelUploadJob(501, cancelBtn);
  assert.equal(cancelBtn.disabled, false, 'cancel button must be re-enabled after API error');
  assert.equal(cancelBtn.textContent, '取消', 'cancel button label must restore after API error');
});

test('Regression: idle 10s poll and pt_pushes-only changes skip /api/upload115/history while upload_115 summary updates historyNote and fetches history', async () => {
  const dom = createRichMiniDOM();
  const dlCard = dom.makeEl('div', 'widget-downloads-card', 'apple-card widget-item dashboard-detail-card');
  dlCard.dataset.dashboardDetail = 'downloads';
  dom.makeEl('span', 'dl-client-pill', 'dash-bento-pill is-neutral');
  dom.makeEl('span', 'dl-speed-down');
  dom.makeEl('span', 'dl-speed-up');
  dom.makeEl('span', 'dl-chip-wrap-downloading');
  dom.makeEl('b', 'dl-chip-downloading');
  dom.makeEl('span', 'dl-chip-wrap-seeding');
  dom.makeEl('b', 'dl-chip-seeding');
  dom.makeEl('span', 'dl-chip-wrap-paused');
  dom.makeEl('b', 'dl-chip-paused');
  dom.makeEl('span', 'dl-chip-wrap-pushes');
  dom.makeEl('b', 'dl-chip-pushes');
  dom.makeEl('i', 'dl-refresh-icon');
  dom.makeEl('div', 'dl-overview-list');
  dom.makeEl('div', 'dashboard-detail-modal', 'dashboard-detail-modal');
  dom.makeEl('section', 'dashboard-detail-panel', 'dashboard-detail-panel');
  dom.makeEl('span', 'dashboard-detail-icon');
  dom.makeEl('h2', 'dashboard-detail-title');
  dom.makeEl('p', 'dashboard-detail-subtitle');
  dom.makeEl('span', 'dashboard-detail-kicker');
  dom.makeEl('span', 'dashboard-detail-updated');
  const refreshBtn = dom.makeEl('button', 'dashboard-detail-refresh');
  refreshBtn.appendChild(new dom.MiniElement('i'));
  dom.makeEl('div', 'dashboard-detail-periods');
  const detailBody = dom.makeEl('div', 'dashboard-detail-body');
  dom.makeEl('footer', 'dashboard-detail-footer');

  const doc = {
    readyState: 'complete',
    hidden: false,
    cookie: '',
    activeElement: null,
    body: new dom.MiniElement('body'),
    getElementById: id => dom.byId.get(id) || null,
    querySelectorAll: sel => (sel === '[data-dashboard-detail]' ? [dlCard] : []),
    createElement: tag => new dom.MiniElement(tag),
    createTextNode: text => new dom.MiniTextNode(text),
    addEventListener() {},
  };

  let ptPushes = [
    { id: 1, title: 'Push.One.2160p', site_name: 'MTeam', status: 'pushed', dry_run: false, size_bytes: 2e9, created_at: '2026-12-30T10:00:00Z' },
  ];
  let upload115State = {
    enabled: true, active_count: 0, queued_count: 0, speed_bps: 0, total: 1, recent_24h: 1, active_jobs: [],
    recent_jobs: [
      { id: 10, title: 'Done.Movie.2025', media_type: 'movie', status: 'completed', upload_mode: 'rapid', progress_percent: 100, total_bytes: 5e9, file_count: 1, completed_files: 1, duration_ms: 1200, created_at: '2026-12-30T09:00:00Z' },
    ],
  };

  let historyFetchCount = 0;
  const intervals = [];
  const ctx = {
    console, URL, URLSearchParams, AbortController, Intl, Date, Math, Number, String, Array, Map, Set, JSON, Promise, Error,
    setTimeout: fn => setTimeout(fn, 999999).unref(),
    clearTimeout,
    setInterval(fn, ms) { const id = intervals.length + 1; intervals.push({ id, fn, ms, cleared: false }); return id; },
    clearInterval(id) { const it = intervals.find(x => x.id === id); if (it) it.cleared = true; },
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    innerWidth: 1440, innerHeight: 900,
    document: doc,
    showToast() {},
    async fetch(url) {
      if (url.includes('/api/dashboard/downloads')) {
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: {
              dl_speed: 0, up_speed: 0, downloading: 0, seeding: 0, paused: 0, completed: 0, total: 0,
              configured_clients: 1, online_clients: 1,
              clients: [{ id: 1, name: 'QB', type: 'qbittorrent', enabled: true, online: true, dl_speed: 0, up_speed: 0, task_count: 0 }],
              tasks: [],
              pt_pushes: ptPushes,
              transfers_115: { total: 0, recent_24h: 0, items: [] },
              upload_115: upload115State,
              updated_at: '2026-12-30T11:15:00Z',
            },
          }),
        };
      }
      if (url.includes('/api/upload115/history')) {
        historyFetchCount += 1;
        return {
          ok: true, status: 200,
          json: async () => ({
            status: 'success',
            data: {
              items: upload115State.recent_jobs,
              total: upload115State.total,
              active_summary: {
                active_count: upload115State.active_count,
                queued_count: upload115State.queued_count,
                active_jobs: upload115State.active_jobs,
              },
            },
          }),
        };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(read('static/js/emby-links.js'), ctx);
  vm.runInContext(read('static/js/dashboard/utils.js'), ctx);
  vm.runInContext(read('static/js/dashboard/widgets.js'), ctx);
  vm.runInContext(read('static/js/dashboard/details.js'), ctx);

  ctx.openDashboardDetail('downloads', dlCard);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(historyFetchCount, 1, 'initial open should fetch /api/upload115/history once');

  const root = detailBody.querySelector('[data-dl-detail-root="1"]');
  const historyNote = root._dlDetailRefs.historyNote;
  assert.equal(historyNote.textContent, '共 1 条');

  // 1. Idle 10s poll with no changes must NOT re-fetch /api/upload115/history
  const dlPoll = intervals.find(i => !i.cleared && i.ms === 10000);
  dlPoll.fn();
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(historyFetchCount, 1, 'idle 10s poll must not repeat /api/upload115/history request');

  // 2. New PT push arrives while upload_115 stays unchanged -> must NOT refresh modal or re-fetch /api/upload115/history
  ptPushes = [
    ...ptPushes,
    { id: 2, title: 'Push.Two.2160p', site_name: 'HDHome', status: 'pushed', dry_run: false, size_bytes: 3e9, created_at: '2026-12-30T10:05:00Z' },
  ];
  dlPoll.fn();
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(historyFetchCount, 1, 'pt_pushes-only change must not re-fetch /api/upload115/history');
  assert.equal(historyNote.textContent, '共 1 条');

  // 3. upload_115 summary changes -> updates historyNote and fetches /api/upload115/history
  const newActiveJob = {
    id: 12, title: 'New.Show.S01E01.2160p', media_type: 'tv', status: 'uploading', upload_mode: 'multipart',
    progress_percent: 25.0, uploaded_bytes: 1e9, total_bytes: 4e9, speed_bps: 15 * 1024 * 1024,
    eta_seconds: 200, file_count: 1, completed_files: 0, created_at: '2026-12-30T11:16:00Z',
  };
  upload115State = {
    enabled: true, active_count: 1, queued_count: 0, speed_bps: 15 * 1024 * 1024, total: 2, recent_24h: 2,
    active_jobs: [newActiveJob],
    recent_jobs: [newActiveJob, ...upload115State.recent_jobs],
  };
  dlPoll.fn();
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(historyFetchCount, 2, 'upload_115 summary change must fetch /api/upload115/history');
  assert.equal(historyNote.textContent, '上传中 1 · 共 2 条');
  assert.match(root._dlDetailRefs.kpiClients.noteEl.textContent, /115 直传近 24h 2 条/);
});

test('Regression: all 3 secret redaction helpers redact Authorization: Bearer and standalone Bearer tokens', () => {
  const dom = createRichMiniDOM();
  const baseDoc = {
    readyState: 'complete',
    hidden: false,
    cookie: '',
    body: new dom.MiniElement('body'),
    getElementById: () => null,
    querySelectorAll: () => [],
    createElement: tag => new dom.MiniElement(tag),
    createTextNode: text => new dom.MiniTextNode(text),
    addEventListener() {},
  };

  // 1. settings-upload115.js
  const settingsCtx = {
    console, Date, Math, Number, String, JSON, Promise, Error,
    document: baseDoc,
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }),
  };
  settingsCtx.window = settingsCtx;
  vm.runInNewContext(read('static/js/settings-upload115.js'), settingsCtx);

  // 2. subscriptions.js
  const subsCtx = {
    URLSearchParams, AbortController, console, setTimeout, clearTimeout,
    document: baseDoc,
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }),
  };
  subsCtx.window = subsCtx;
  vm.runInNewContext(read('static/js/subscriptions.js'), subsCtx);

  // 3. dashboard/details.js
  const dashCtx = {
    console, URL, URLSearchParams, AbortController, Intl, Date, Math, Number, String, Array, Map, Set, JSON, Promise, Error,
    setTimeout: fn => setTimeout(fn, 999999).unref(), clearTimeout,
    setInterval: () => 1, clearInterval() {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    sessionStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    innerWidth: 1440, innerHeight: 900,
    document: baseDoc,
    fetch: async () => ({ ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }),
  };
  dashCtx.window = dashCtx;
  vm.createContext(dashCtx);
  vm.runInContext(read('static/js/emby-links.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/utils.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/widgets.js'), dashCtx);
  vm.runInContext(read('static/js/dashboard/details.js'), dashCtx);

  const redactors = [
    ['settings-upload115', settingsCtx.SettingsUpload115.redactSecrets],
    ['dashboard/widgets', dashCtx.DashboardDownloadsOverview.redactUploadSecrets],
    ['dashboard/details', dashCtx.DashboardDetailDownloads.redactUploadErrorText],
  ];

  for (const [name, fn] of redactors) {
    const out1 = fn('HTTP 401 Authorization: Bearer secretTok123 failed');
    assert.doesNotMatch(out1, /secretTok123/, `${name} must redact Authorization: Bearer token`);
    assert.match(out1, /\*\*\*/, `${name} must replace token with ***`);

    const out2 = fn('Upstream rejected Bearer secretTok456, retrying');
    assert.doesNotMatch(out2, /secretTok456/, `${name} must redact standalone Bearer token`);
    assert.match(out2, /Bearer \*\*\*/, `${name} must keep Bearer prefix with ***`);
  }
});
