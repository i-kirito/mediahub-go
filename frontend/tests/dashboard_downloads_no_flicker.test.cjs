const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const EMBY_LINKS_PATH = path.join(ROOT, 'static/js/emby-links.js');
const UTILS_PATH = path.join(ROOT, 'static/js/dashboard/utils.js');
const WIDGETS_PATH = path.join(ROOT, 'static/js/dashboard/widgets.js');
const DETAILS_PATH = path.join(ROOT, 'static/js/dashboard/details.js');
const DASHBOARD_CSS_PATH = path.join(ROOT, 'static/css/dashboard.css');
const INDEX_HTML_PATH = path.join(ROOT, 'templates/index.html');

function createMiniDOM() {
  const stats = {
    createdElements: 0,
    innerHTMLWrites: 0,
    textWrites: 0,
    classWrites: 0,
    styleWidthWrites: 0,
    inserts: 0,
    removes: 0,
    loadingInserted: 0,
  };

  class MiniClassList {
    constructor(el) {
      this._el = el;
    }
    _set() {
      return new Set(String(this._el._className || '').split(/\s+/).filter(Boolean));
    }
    _sync(set) {
      const next = Array.from(set).join(' ');
      if (this._el._className !== next) {
        this._el._className = next;
        stats.classWrites += 1;
      }
    }
    add(...tokens) {
      const s = this._set();
      tokens.forEach(t => { if (t) s.add(t); });
      this._sync(s);
    }
    remove(...tokens) {
      const s = this._set();
      tokens.forEach(t => s.delete(t));
      this._sync(s);
    }
    contains(t) {
      return this._set().has(t);
    }
    toggle(t, force) {
      const s = this._set();
      const shouldAdd = force === undefined ? !s.has(t) : Boolean(force);
      if (shouldAdd) s.add(t);
      else s.delete(t);
      this._sync(s);
      return shouldAdd;
    }
  }

  class MiniTextNode {
    constructor(text) {
      this.nodeType = 3;
      this.textContent = String(text);
      this.parentNode = null;
    }
    remove() {
      if (this.parentNode) this.parentNode.removeChild(this);
    }
  }

  class MiniElement {
    constructor(tagName, id = '') {
      this.nodeType = 1;
      this.tagName = String(tagName || 'div').toUpperCase();
      this.id = id;
      this._className = '';
      this._textContent = '';
      this._innerHTML = '';
      this.childNodes = [];
      this.parentNode = null;
      this.attributes = new Map();
      this.dataset = {};
      this.listeners = new Map();
      this.scrollTop = 0;
      this.scrollLeft = 0;
      this.tabIndex = 0;
      this._focused = false;
      const self = this;
      this.classList = new MiniClassList(this);
      this.style = new Proxy({}, {
        set(target, prop, value) {
          if (prop === 'width' && target[prop] !== value) {
            stats.styleWidthWrites += 1;
          }
          target[prop] = value;
          return true;
        },
        get(target, prop) {
          if (prop === 'setProperty') {
            return (k, v) => { target[k] = v; };
          }
          return target[prop] ?? '';
        },
      });
      if (id) this.attributes.set('id', id);
      void self;
    }
    get children() {
      return this.childNodes.filter(n => n.nodeType === 1);
    }
    get className() {
      return this._className;
    }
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
    get innerHTML() {
      return this._innerHTML;
    }
    set innerHTML(val) {
      const str = String(val == null ? '' : val);
      stats.innerHTMLWrites += 1;
      if (str.includes('detail-loading') || str.includes('fa-spinner')) {
        stats.loadingInserted += 1;
      }
      this._innerHTML = str;
      this._textContent = '';
      this.childNodes.forEach(c => { c.parentNode = null; });
      this.childNodes = [];
      // Reset scrollTop like a real browser when replacing all DOM content with a shorter skeleton/empty payload.
      this.scrollTop = 0;
    }
    appendChild(node) {
      if (!node) return node;
      if (node.parentNode) node.parentNode.removeChild(node);
      node.parentNode = this;
      this.childNodes.push(node);
      this._textContent = '';
      stats.inserts += 1;
      return node;
    }
    insertBefore(node, refNode) {
      if (!node) return node;
      if (node.parentNode) node.parentNode.removeChild(node);
      node.parentNode = this;
      if (!refNode) {
        this.childNodes.push(node);
      } else {
        const idx = this.childNodes.indexOf(refNode);
        if (idx === -1) this.childNodes.push(node);
        else this.childNodes.splice(idx, 0, node);
      }
      this._textContent = '';
      stats.inserts += 1;
      return node;
    }
    removeChild(node) {
      const idx = this.childNodes.indexOf(node);
      if (idx !== -1) {
        this.childNodes.splice(idx, 1);
        node.parentNode = null;
        stats.removes += 1;
      }
      return node;
    }
    replaceChildren(...nodes) {
      const prev = [...this.childNodes];
      prev.forEach(c => this.removeChild(c));
      this._innerHTML = '';
      this._textContent = '';
      nodes.forEach(n => this.appendChild(n));
    }
    remove() {
      if (this.parentNode) this.parentNode.removeChild(this);
    }
    setAttribute(name, val) {
      const str = String(val);
      this.attributes.set(name, str);
      if (name === 'data-dl-key') this.dataset.dlKey = str;
      if (name === 'data-dl-detail-root') this.dataset.dlDetailRoot = str;
    }
    getAttribute(name) {
      return this.attributes.has(name) ? this.attributes.get(name) : null;
    }
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    dispatchClick() {
      for (const fn of this.listeners.get('click') || []) {
        fn({ target: this, currentTarget: this, stopPropagation() {}, preventDefault() {} });
      }
    }
    getBoundingClientRect() {
      return { left: 100, top: 100, width: 400, height: 220, right: 500, bottom: 320 };
    }
    focus() {
      doc.activeElement = this;
    }
    querySelector(sel) {
      return this.querySelectorAll(sel)[0] || null;
    }
    querySelectorAll(sel) {
      const out = [];
      const matches = el => {
        if (sel === 'i') return el.tagName === 'I';
        if (sel.startsWith('.')) return el.classList.contains(sel.slice(1));
        if (sel === '[data-dl-detail-root="1"]') return el.dataset.dlDetailRoot === '1';
        if (sel === '[data-dl-key]') return Boolean(el.dataset.dlKey);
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

  // Dashboard Downloads Card elements
  const dlCard = makeEl('div', 'widget-downloads-card', 'apple-card widget-item dashboard-detail-card');
  dlCard.dataset.dashboardDetail = 'downloads';
  makeEl('span', 'dl-client-pill', 'dash-bento-pill is-neutral')._textContent = '检测中';
  makeEl('span', 'dl-speed-down')._textContent = '0 B/s';
  makeEl('span', 'dl-speed-up')._textContent = '0 B/s';
  makeEl('span', 'dl-chip-wrap-downloading', 'dash-status-chip is-sky is-zero');
  makeEl('b', 'dl-chip-downloading')._textContent = '0';
  makeEl('span', 'dl-chip-wrap-seeding', 'dash-status-chip is-emerald is-zero');
  makeEl('b', 'dl-chip-seeding')._textContent = '0';
  makeEl('span', 'dl-chip-wrap-paused', 'dash-status-chip is-amber is-zero');
  makeEl('b', 'dl-chip-paused')._textContent = '0';
  makeEl('span', 'dl-chip-wrap-pushes', 'dash-status-chip is-indigo is-zero');
  makeEl('b', 'dl-chip-pushes')._textContent = '0';
  makeEl('i', 'dl-refresh-icon', 'fa-solid fa-arrows-rotate');
  const dlList = makeEl('div', 'dl-overview-list', 'dash-bento-list');
  const initPlaceholder = new MiniElement('div');
  initPlaceholder._className = 'dash-bento-empty';
  const initSpinner = new MiniElement('i');
  initSpinner._className = 'fa-solid fa-spinner fa-spin';
  const initSpan = new MiniElement('span');
  initSpan._textContent = '正在加载下载状态...';
  initPlaceholder.childNodes.push(initSpinner, initSpan);
  initSpinner.parentNode = initPlaceholder;
  initSpan.parentNode = initPlaceholder;
  initPlaceholder.parentNode = dlList;
  dlList.childNodes.push(initPlaceholder);

  // Detail Modal elements
  makeEl('div', 'dashboard-detail-modal', 'dashboard-detail-modal');
  makeEl('section', 'dashboard-detail-panel', 'dashboard-detail-panel');
  makeEl('span', 'dashboard-detail-icon', 'dashboard-detail-icon');
  makeEl('h2', 'dashboard-detail-title');
  makeEl('p', 'dashboard-detail-subtitle');
  makeEl('span', 'dashboard-detail-kicker');
  makeEl('span', 'dashboard-detail-updated', 'dashboard-detail-updated');
  const detailRefreshBtn = makeEl('button', 'dashboard-detail-refresh', 'dashboard-detail-icon-btn');
  const detailRefreshIcon = new MiniElement('i');
  detailRefreshIcon._className = 'fa-solid fa-arrows-rotate';
  detailRefreshIcon.parentNode = detailRefreshBtn;
  detailRefreshBtn.childNodes.push(detailRefreshIcon);
  makeEl('div', 'dashboard-detail-periods', 'dashboard-detail-periods');
  makeEl('div', 'dashboard-detail-body', 'dashboard-detail-body');
  makeEl('footer', 'dashboard-detail-footer', 'dashboard-detail-footer');

  const bodyEl = new MiniElement('body');
  const doc = {
    readyState: 'complete',
    hidden: false,
    activeElement: null,
    body: bodyEl,
    getElementById: id => byId.get(id) || null,
    querySelectorAll: sel => (sel === '[data-dashboard-detail]' ? [dlCard] : []),
    createElement: tag => {
      stats.createdElements += 1;
      return new MiniElement(tag);
    },
    createTextNode: text => new MiniTextNode(text),
    addEventListener() {},
  };

  return { doc, byId, stats, dlCard, detailRefreshBtn, resetStats() {
    Object.keys(stats).forEach(k => { stats[k] = 0; });
  } };
}

function createStorage() {
  const store = new Map();
  return {
    getItem: k => (store.has(k) ? store.get(k) : null),
    setItem: (k, v) => { store.set(String(k), String(v)); },
    removeItem: k => { store.delete(String(k)); },
    clear: () => { store.clear(); },
  };
}

function loadDashboardEnv(fetchImpl, options = {}) {
  const dom = createMiniDOM();
  const intervals = [];
  const timeouts = [];
  const sessionStorage = options.sessionStorage || createStorage();

  const ctx = {
    console,
    URL,
    URLSearchParams,
    AbortController,
    Intl,
    Date,
    Math,
    Number,
    String,
    Array,
    Map,
    Set,
    JSON,
    Promise,
    Error,
    setTimeout(fn, ms) {
      const id = timeouts.length + 1;
      timeouts.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearTimeout(id) {
      const item = timeouts.find(t => t.id === id);
      if (item) item.cleared = true;
    },
    setInterval(fn, ms) {
      const id = intervals.length + 1;
      intervals.push({ id, fn, ms, cleared: false });
      return id;
    },
    clearInterval(id) {
      const item = intervals.find(t => t.id === id);
      if (item) item.cleared = true;
    },
    requestAnimationFrame: fn => fn(),
    localStorage: createStorage(),
    sessionStorage,
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    innerWidth: 1440,
    innerHeight: 900,
    document: dom.doc,
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast() {},
    fetch: fetchImpl,
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(fs.readFileSync(EMBY_LINKS_PATH, 'utf8'), ctx, { filename: 'emby-links.js' });
  vm.runInContext(fs.readFileSync(UTILS_PATH, 'utf8'), ctx, { filename: 'dashboard/utils.js' });
  vm.runInContext(fs.readFileSync(WIDGETS_PATH, 'utf8'), ctx, { filename: 'dashboard/widgets.js' });
  vm.runInContext(fs.readFileSync(DETAILS_PATH, 'utf8'), ctx, { filename: 'dashboard/details.js' });
  return { ctx, dom, intervals, timeouts, sessionStorage };
}

function makeSnapshot(overrides = {}) {
  return {
    dl_speed: 10 * 1024 * 1024,
    up_speed: 2 * 1024 * 1024,
    downloading: 1,
    seeding: 2,
    paused: 0,
    completed: 1,
    total: 4,
    configured_clients: 1,
    online_clients: 1,
    clients: [
      { id: 1, name: 'MainQB', type: 'qbittorrent', enabled: true, online: true, dl_speed: 10 * 1024 * 1024, up_speed: 2 * 1024 * 1024, task_count: 4 },
    ],
    tasks: [
      {
        id: 't1', hash: 'hash_aaa', client_id: 1, client_name: 'MainQB',
        name: 'Severance.S02E01.2160p.ATVP.WEB-DL.DV.H265-NTb',
        progress: 42.5, size: 4 * 1024 * 1024 * 1024,
        dl_speed: 10 * 1024 * 1024, up_speed: 512 * 1024, state: 'downloading', category: 'tv',
      },
      {
        id: 't2', hash: 'hash_bbb', client_id: 1, client_name: 'MainQB',
        name: 'Dune.Part.Two.2024.2160p.BluRay.REMUX',
        progress: 100, size: 40 * 1024 * 1024 * 1024,
        dl_speed: 0, up_speed: 1536 * 1024, state: 'seeding', category: 'movies',
      },
    ],
    pt_pushes: [
      { id: 101, title: 'Andor.S02E01.2160p.DSNP.WEB-DL', site_name: 'MockPT', status: 'pushed', dry_run: false, size_bytes: 3 * 1024 * 1024 * 1024, created_at: '2026-12-30T10:00:00Z' },
    ],
    transfers_115: {
      total: 1,
      recent_24h: 1,
      items: [
        { id: 'job-1', title: 'Andor S02', status: 'completed', dry_run: false, processed_items: 4, total_items: 4, created_at: '2026-12-30T09:30:00Z' },
      ],
    },
    updated_at: '2026-12-30T10:00:00Z',
    ...overrides,
  };
}

test('card: first load replaces initial placeholder, identical snapshot does 0 DOM mutations, changed snapshot updates in-place by key without loading flash', async () => {
  let payload = makeSnapshot();
  const env = loadDashboardEnv(async () => ({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: payload }),
  }));

  const listEl = env.dom.byId.get('dl-overview-list');
  assert.equal(listEl.children.length, 1);
  assert.equal(listEl.children[0].classList.contains('dash-bento-empty'), true);

  // 1. Initial load
  const res1 = await env.ctx.fetchDownloadsOverview(false);
  assert.equal(res1.changed, true);
  assert.equal(listEl.children.length, 2);
  const firstRowRef = listEl.children[0];
  const secondRowRef = listEl.children[1];
  const firstDotRef = firstRowRef.querySelector('.dash-dl-state-dot');
  const firstFillRef = firstRowRef.querySelector('.dash-dl-progress-fill');
  assert.equal(firstRowRef.dataset.dlKey, 'task:c:1::hash:hash_aaa');
  assert.equal(firstFillRef.style.width, '42.5%');
  assert.equal(env.dom.byId.get('dl-speed-down').textContent, '10.0 MB/s');

  // 2. Identical snapshot with a newer updated_at -> ZERO DOM writes/rebuilds
  env.dom.resetStats();
  payload = makeSnapshot({ updated_at: '2026-12-30T10:00:15Z' });
  const res2 = await env.ctx.fetchDownloadsOverview(false);
  assert.equal(res2.skipped, true);
  assert.equal(env.dom.stats.createdElements, 0);
  assert.equal(env.dom.stats.innerHTMLWrites, 0);
  assert.equal(env.dom.stats.textWrites, 0);
  assert.equal(env.dom.stats.classWrites, 0);
  assert.equal(env.dom.stats.styleWidthWrites, 0);
  assert.equal(env.dom.stats.inserts, 0);
  assert.equal(env.dom.stats.removes, 0);
  assert.equal(env.dom.stats.loadingInserted, 0);

  // 3. Manual refresh with updated progress/speed on existing task + 1 new task -> in-place update on existing rows, 0 loading flashes
  env.dom.resetStats();
  payload = makeSnapshot({
    dl_speed: 24 * 1024 * 1024,
    downloading: 2,
    tasks: [
      { ...makeSnapshot().tasks[0], progress: 68.4, dl_speed: 20 * 1024 * 1024 },
      makeSnapshot().tasks[1],
      {
        id: 't3', hash: 'hash_ccc', client_id: 1, client_name: 'MainQB',
        name: 'Oppenheimer.2023.2160p.BluRay',
        progress: 12.0, size: 15 * 1024 * 1024 * 1024,
        dl_speed: 4 * 1024 * 1024, up_speed: 0, state: 'downloading', category: 'movies',
      },
    ],
    updated_at: '2026-12-30T10:00:30Z',
  });
  await env.ctx.refreshDownloadsOverview();
  assert.equal(env.dom.stats.loadingInserted, 0);
  assert.equal(env.dom.stats.innerHTMLWrites, 0);
  assert.equal(listEl.children.length, 3);
  assert.equal(listEl.children[0], firstRowRef, 'existing task 1 row node must be reused in place');
  assert.equal(listEl.children[1], secondRowRef, 'existing task 2 row node must be reused in place');
  assert.equal(listEl.children[0].querySelector('.dash-dl-state-dot'), firstDotRef, 'state dot node must not be recreated');
  assert.equal(listEl.children[0].querySelector('.dash-dl-progress-fill'), firstFillRef, 'progress fill node must not be recreated');
  assert.equal(firstFillRef.style.width, '68.4%');
  assert.equal(env.dom.byId.get('dl-speed-down').textContent, '24.0 MB/s');
});

test('card: out-of-order slow response is aborted and discarded without regressing newer state', async () => {
  const resolvers = [];
  const signals = [];
  const env = loadDashboardEnv(async (_url, opts = {}) => {
    signals.push(opts.signal);
    return new Promise((resolve, reject) => {
      resolvers.push({ resolve, reject });
    });
  });

  // Launch slow request #1, then fast request #2
  const p1 = env.ctx.fetchDownloadsOverview(false);
  const p2 = env.ctx.fetchDownloadsOverview(true);

  assert.equal(signals[0].aborted, true, 'request #1 must be aborted when request #2 starts');
  assert.equal(signals[1].aborted, false, 'request #2 signal must remain active');

  // Resolve #2 first with fresh speed 30 MB/s
  resolvers[1].resolve({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot({ dl_speed: 30 * 1024 * 1024 }) }),
  });
  await p2;
  assert.equal(env.dom.byId.get('dl-speed-down').textContent, '30.0 MB/s');

  // Even if #1 ignores abort and resolves late with stale speed 1 MB/s, it must be discarded
  resolvers[0].resolve({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot({ dl_speed: 1 * 1024 * 1024 }) }),
  });
  const r1 = await p1;
  assert.equal(r1.stale, true);
  assert.equal(env.dom.byId.get('dl-speed-down').textContent, '30.0 MB/s', 'stale response must not overwrite newer UI');
});

test('card: transient error after initial render preserves existing DOM without flashing unavailable state', async () => {
  let failNext = false;
  const env = loadDashboardEnv(async () => {
    if (failNext) return { ok: false, status: 500, json: async () => ({}) };
    return { ok: true, status: 200, json: async () => ({ status: 'success', data: makeSnapshot() }) };
  });

  await env.ctx.fetchDownloadsOverview(false);
  const listEl = env.dom.byId.get('dl-overview-list');
  const firstRowRef = listEl.children[0];
  assert.equal(listEl.children.length, 2);

  env.dom.resetStats();
  failNext = true;
  // Bypass utils retry sleep by returning non-500 failure (400)
  env.ctx.fetch = async () => ({ ok: false, status: 400, json: async () => ({}) });
  await env.ctx.fetchDownloadsOverview(false);

  assert.equal(listEl.children.length, 2);
  assert.equal(listEl.children[0], firstRowRef);
  assert.equal(env.dom.stats.innerHTMLWrites, 0);
  assert.equal(env.dom.stats.loadingInserted, 0);
});

test('detail modal: no loading flash on background poll or manual refresh, keyed in-place updates preserve scrollTop and focus, stale responses discarded', async () => {
  let currentData = makeSnapshot();
  const pending = [];
  let manualQueueMode = false;

  const env = loadDashboardEnv(async (_url, opts = {}) => {
    if (manualQueueMode) {
      return new Promise((resolve, reject) => {
        pending.push({ resolve, reject, signal: opts.signal });
      });
    }
    return {
      ok: true,
      status: 200,
      json: async () => ({ status: 'success', data: currentData }),
    };
  });

  const body = env.dom.byId.get('dashboard-detail-body');

  // 1. First open with no cache -> shows initial loading once, then mounts persistent root
  env.ctx.openDashboardDetail('downloads', env.dom.dlCard);
  assert.equal(env.dom.stats.loadingInserted, 1, 'initial open with no cache may show initial loading once');
  await new Promise(r => setImmediate(r));

  const rootNode = body.querySelector('[data-dl-detail-root="1"]');
  assert.ok(rootNode, 'downloads detail root must be mounted');
  const initialTaskNodes = rootNode.querySelectorAll('.detail-dl-task');
  assert.equal(initialTaskNodes.length, 2);
  const task1Node = initialTaskNodes[0];
  const task1Bar = task1Node.querySelector('i');
  assert.equal(task1Bar.style.width, '42.5%');

  // Simulate user scrolling down to read PT push history & focusing the refresh button
  body.scrollTop = 260;
  body.scrollLeft = 12;
  env.dom.detailRefreshBtn.focus();

  // 2. Background 10s poll with identical snapshot (only updated_at changed) -> 0 DOM mutations, 0 loading flashes, 0px scrollTop drift
  env.dom.resetStats();
  currentData = makeSnapshot({ updated_at: '2026-12-30T10:00:10Z' });
  const dlPoll = env.intervals.find(item => !item.cleared && item.ms === 10000);
  assert.ok(dlPoll, 'expected 10s polling interval for downloads detail modal');
  dlPoll.fn();
  await new Promise(r => setImmediate(r));

  assert.equal(env.dom.stats.loadingInserted, 0, 'background poll must never flash detail-loading');
  assert.equal(env.dom.stats.innerHTMLWrites, 0, 'background poll must never rebuild body via innerHTML');
  assert.equal(env.dom.stats.createdElements, 0, 'identical snapshot must create 0 elements');
  assert.equal(body.scrollTop, 260, 'scrollTop must stay exact on identical poll');
  assert.equal(body.scrollLeft, 12, 'scrollLeft must stay exact on identical poll');
  assert.equal(env.dom.doc.activeElement, env.dom.detailRefreshBtn, 'focus must remain intact');

  // 3. Manual refresh click with changed task progress/speed & added PT push record -> keyed in-place update, 0 loading flashes, 0px scrollTop drift
  env.dom.resetStats();
  currentData = makeSnapshot({
    dl_speed: 48 * 1024 * 1024,
    tasks: [
      { ...makeSnapshot().tasks[0], progress: 81.2, dl_speed: 48 * 1024 * 1024 },
      makeSnapshot().tasks[1],
    ],
    pt_pushes: [
      { id: 102, title: 'The.Last.of.Us.S02E01.2160p', site_name: 'MockPT', status: 'pushed', dry_run: false, size_bytes: 5 * 1024 * 1024 * 1024, created_at: '2026-12-30T10:00:20Z' },
      ...makeSnapshot().pt_pushes,
    ],
    updated_at: '2026-12-30T10:00:20Z',
  });
  env.dom.detailRefreshBtn.dispatchClick();
  await new Promise(r => setImmediate(r));

  assert.equal(env.dom.stats.loadingInserted, 0, 'manual refresh must never flash detail-loading');
  assert.equal(env.dom.stats.innerHTMLWrites, 0, 'manual refresh must never rebuild body via innerHTML');
  assert.equal(body.querySelector('[data-dl-detail-root="1"]'), rootNode, 'root container must remain same DOM node');
  assert.equal(rootNode.querySelectorAll('.detail-dl-task')[0], task1Node, 'existing task node must be updated in place');
  assert.equal(task1Bar.style.width, '81.2%');
  assert.equal(body.scrollTop, 260, 'scrollTop must remain 260 with 0px jump');
  assert.equal(env.dom.doc.activeElement, env.dom.detailRefreshBtn, 'focus must remain intact');

  // 4. Out-of-order responses in detail modal: slow request #A aborted & discarded by newer request #B
  manualQueueMode = true;
  dlPoll.fn(); // request A (slow)
  env.dom.detailRefreshBtn.dispatchClick(); // request B (fast)
  assert.equal(pending.length, 2);
  assert.equal(pending[0].signal.aborted, true, 'older detail request must be aborted');
  assert.equal(pending[1].signal.aborted, false);

  pending[1].resolve({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot({ dl_speed: 64 * 1024 * 1024, tasks: [{ ...makeSnapshot().tasks[0], progress: 95.0 }] }) }),
  });
  await new Promise(r => setImmediate(r));
  assert.equal(task1Bar.style.width, '95%');

  pending[0].resolve({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot({ dl_speed: 2 * 1024 * 1024, tasks: [{ ...makeSnapshot().tasks[0], progress: 10.0 }] }) }),
  });
  await new Promise(r => setImmediate(r));
  assert.equal(task1Bar.style.width, '95%', 'late stale detail response must not overwrite newer progress');
});

test('detail modal: opening when card already has cached snapshot hydrates immediately with 0 loading flashes', async () => {
  const env = loadDashboardEnv(async () => ({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot() }),
  }));

  await env.ctx.fetchDownloadsOverview(false);
  env.dom.resetStats();

  env.ctx.openDashboardDetail('downloads', env.dom.dlCard);
  assert.equal(env.dom.stats.loadingInserted, 0, 'opening detail modal with cached snapshot must not flash loading skeleton');
  const body = env.dom.byId.get('dashboard-detail-body');
  assert.ok(body.querySelector('[data-dl-detail-root="1"]'), 'detail root should hydrate synchronously from last snapshot');
  await new Promise(r => setImmediate(r));
  assert.equal(env.dom.stats.loadingInserted, 0);
});

test('detail modal: reopening during 230ms close transition preserves initial body overflow and previousFocus', async () => {
  const env = loadDashboardEnv(async () => ({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot() }),
  }));

  const modal = env.dom.byId.get('dashboard-detail-modal');
  env.dom.doc.body.style.overflow = '';
  env.dom.dlCard.focus();
  assert.equal(env.dom.doc.activeElement, env.dom.dlCard);

  // 1. Open downloads detail modal and let focus move to the refresh button
  env.ctx.openDashboardDetail('downloads', env.dom.dlCard);
  await new Promise(r => setImmediate(r));
  const focusTimer = env.timeouts.find(t => !t.cleared && t.ms === 260);
  assert.ok(focusTimer, 'expected 260ms focus timer after open');
  focusTimer.fn();
  assert.equal(env.dom.doc.activeElement, env.dom.detailRefreshBtn);
  assert.equal(env.dom.doc.body.style.overflow, 'hidden');

  // 2. Start closing, then immediately reopen before the 230ms close timer fires
  env.ctx.closeDashboardDetail();
  const firstCloseTimer = env.timeouts.find(t => !t.cleared && t.ms === 230);
  assert.ok(firstCloseTimer, 'expected 230ms close timer');
  assert.equal(env.dom.doc.body.style.overflow, 'hidden');

  env.ctx.openDashboardDetail('downloads', env.dom.dlCard);
  assert.equal(firstCloseTimer.cleared, true, 'reopening must cancel pending close timer');
  await new Promise(r => setImmediate(r));
  assert.equal(env.dom.doc.body.style.overflow, 'hidden');

  // 3. Close again and run the close timer; overflow and focus must restore to initial pre-open values
  env.ctx.closeDashboardDetail();
  const secondCloseTimer = [...env.timeouts].reverse().find(t => !t.cleared && t.ms === 230);
  assert.ok(secondCloseTimer, 'expected second 230ms close timer');
  secondCloseTimer.fn();

  assert.equal(env.dom.doc.body.style.overflow, '', 'body overflow must restore to initial empty value, never hidden');
  assert.equal(env.dom.doc.activeElement, env.dom.dlCard, 'previousFocus must restore to originally focused element');
  assert.equal(modal.classList.contains('is-open'), false);
  assert.equal(modal.getAttribute('aria-hidden'), 'true');
});

test('detail modal: closing mid-refresh immediately clears fa-spin and keeps it off across abort rejection and cached reopen', async () => {
  const pending = [];
  let queueMode = false;
  const env = loadDashboardEnv(async (_url, opts = {}) => {
    if (queueMode) {
      return new Promise((resolve, reject) => {
        pending.push({ resolve, reject, signal: opts.signal });
      });
    }
    return {
      ok: true,
      status: 200,
      json: async () => ({ status: 'success', data: makeSnapshot() }),
    };
  });

  const refreshIcon = env.dom.detailRefreshBtn.querySelector('i');
  assert.ok(refreshIcon, 'expected refresh icon element');

  // 1. Prime cache and open downloads detail modal
  await env.ctx.fetchDownloadsOverview(false);
  env.ctx.openDashboardDetail('downloads', env.dom.dlCard);
  await new Promise(r => setImmediate(r));
  assert.equal(refreshIcon.classList.contains('fa-spin'), false);

  // 2. Trigger manual refresh and verify fa-spin is active while request is in flight
  queueMode = true;
  env.dom.detailRefreshBtn.dispatchClick();
  assert.equal(pending.length, 1);
  assert.equal(pending[0].signal.aborted, false);
  assert.equal(refreshIcon.classList.contains('fa-spin'), true, 'manual refresh must add fa-spin');

  // 3. Close modal before request finishes -> fa-spin must be cleared immediately
  env.ctx.closeDashboardDetail();
  assert.equal(pending[0].signal.aborted, true, 'close must abort in-flight request');
  assert.equal(refreshIcon.classList.contains('fa-spin'), false, 'close must clear fa-spin immediately');

  // 4. Aborted request rejects asynchronously -> fa-spin must remain cleared
  const abortErr = new Error('The operation was aborted');
  abortErr.name = 'AbortError';
  pending[0].reject(abortErr);
  await new Promise(r => setImmediate(r));
  assert.equal(refreshIcon.classList.contains('fa-spin'), false, 'fa-spin must stay cleared after aborted rejection');

  // 5. Complete close transition, then reopen from cache (silent refresh) -> fa-spin must stay cleared
  const closeTimer = [...env.timeouts].reverse().find(t => !t.cleared && t.ms === 230);
  assert.ok(closeTimer, 'expected 230ms close timer');
  closeTimer.fn();

  env.ctx.openDashboardDetail('downloads', env.dom.dlCard);
  assert.equal(pending.length, 2, 'cached reopen should trigger silent background refresh');
  assert.equal(refreshIcon.classList.contains('fa-spin'), false, 'cached reopen silent refresh must not spin icon');

  pending[1].resolve({
    ok: true,
    status: 200,
    json: async () => ({ status: 'success', data: makeSnapshot({ updated_at: '2026-12-30T10:05:00Z' }) }),
  });
  await new Promise(r => setImmediate(r));
  assert.equal(refreshIcon.classList.contains('fa-spin'), false, 'fa-spin must remain cleared after silent refresh resolves');
});

test('CSS & cache-busting audit: tabular-nums on dynamic counters, zero active backdrop-filter, cache suffixes bumped', () => {
  const css = fs.readFileSync(DASHBOARD_CSS_PATH, 'utf8');
  const indexHtml = fs.readFileSync(INDEX_HTML_PATH, 'utf8');
  const widgetsJs = fs.readFileSync(WIDGETS_PATH, 'utf8');
  const detailsJs = fs.readFileSync(DETAILS_PATH, 'utf8');

  // Zero active non-none backdrop-filter in dashboard.css
  const activeBackdrop = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, []);
  assert.doesNotMatch(widgetsJs, /\bbackdrop-blur\b/);
  assert.doesNotMatch(detailsJs, /\bbackdrop-blur\b/);

  // Tabular-nums coverage on dynamic numeric selectors
  for (const selectorPattern of [
    /\.dash-speed-val\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.dash-status-chip\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.dash-dl-speed-tag\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.dash-dl-size-tag\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.dash-dl-pct\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.dashboard-detail-updated\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-kpi-value\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-kpi-note\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-section-note\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-list-sub\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-dl-client-head\s+small\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-dl-client-speeds\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
    /\.detail-dl-task-meta\s*\{[^}]*font-variant-numeric:\s*tabular-nums/,
  ]) {
    assert.match(css, selectorPattern, `missing tabular-nums rule for ${selectorPattern}`);
  }

  // Cache-busting query suffixes bumped
  assert.match(indexHtml, /dashboard\.css\?v=\{\{\s*asset_version\s*\}\}-b2x3-p2-calposter-dlnoflicker/);
  assert.match(indexHtml, /widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261225-recentv7-20261229-extposter-calposter-dlnoflicker/);
  assert.match(indexHtml, /details\.js\?v=\{\{\s*asset_version\s*\}\}-20261229-extposter-calposter-dlnoflicker/);
});
