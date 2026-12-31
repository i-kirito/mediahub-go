const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');

function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function createMiniDOM() {
  class MiniClassList {
    constructor(el) { this._el = el; }
    _set() { return new Set(String(this._el._className || '').split(/\s+/).filter(Boolean)); }
    _sync(set) { this._el._className = Array.from(set).join(' '); }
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

  class MiniElement {
    constructor(tagName, id = '', cls = '') {
      this.tagName = String(tagName || 'div').toUpperCase();
      this.id = id;
      this._className = cls;
      this._textContent = '';
      this._innerHTML = '';
      this.value = '';
      this.type = 'text';
      this.checked = false;
      this.disabled = false;
      this.children = [];
      this.parentElement = null;
      this.attributes = new Map();
      this.dataset = {};
      this.listeners = new Map();
      this.style = {};
      this.classList = new MiniClassList(this);
      if (id) this.attributes.set('id', id);
    }
    get className() { return this._className; }
    set className(val) { this._className = String(val == null ? '' : val); }
    get textContent() { return this._textContent; }
    set textContent(val) { this._textContent = String(val == null ? '' : val); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(val) { this._innerHTML = String(val == null ? '' : val); }
    setAttribute(k, v) { this.attributes.set(k, String(v)); }
    getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; }
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    dispatch(type, evt = {}) {
      for (const fn of this.listeners.get(type) || []) {
        fn(Object.assign({ target: this, preventDefault() {} }, evt));
      }
    }
    appendChild(child) {
      child.parentElement = this;
      this.children.push(child);
      return child;
    }
    querySelector() { return null; }
    querySelectorAll() { return []; }
    closest() { return null; }
  }

  const byId = new Map();
  const makeEl = (tag, id = '', cls = '') => {
    const el = new MiniElement(tag, id, cls);
    if (id) byId.set(id, el);
    return el;
  };
  return { MiniElement, byId, makeEl };
}

function createMemoryStorage(initial = {}) {
  const store = new Map(Object.entries(initial));
  return {
    getItem(k) { return store.has(k) ? store.get(k) : null; },
    setItem(k, v) { store.set(k, String(v)); },
    removeItem(k) { store.delete(k); },
    _raw: store,
  };
}

function createIntegratedSettingsVM({ search = '', hash = '', storedTab = null } = {}) {
  const dom = createMiniDOM();
  const winListeners = new Map();
  const docEl = dom.makeEl('html');
  const body = dom.makeEl('body');

  // Top 4-tab nav buttons & panels
  const tabButtons = ['core', 'storage', 'integrations', 'system'].map((name) => {
    const btn = dom.makeEl('button', `tab-btn-${name}`, name === 'core' ? 'st-tab-btn is-active' : 'st-tab-btn');
    btn.dataset.stTab = name;
    btn.setAttribute('data-st-tab', name);
    btn.setAttribute('aria-selected', name === 'core' ? 'true' : 'false');
    return btn;
  });
  const panels = {};
  for (const name of ['core', 'storage', 'integrations', 'system']) {
    panels[name] = dom.makeEl('section', `st-panel-${name}`, name === 'core' ? 'st-panel' : 'st-panel hidden');
    panels[name].dataset.stPanel = name;
  }

  // Downloader card & inner tabs
  const dlCard = dom.makeEl('div', 'downloader-clients', 'apple-card st-card dl-card');
  const dlScrollCalls = [];
  dlCard.scrollIntoView = (opts) => dlScrollCalls.push(opts);
  const dlAddBtn = dom.makeEl('button', 'settings-downloaders-add-btn');
  dom.makeEl('span', 'settings-downloaders-count');
  dom.makeEl('div', 'settings-downloaders-list');
  const dlTabClients = dom.makeEl('button', 'dl-tab-clients', 's115-tab is-active');
  dlTabClients.dataset.dlTab = 'clients';
  const dlTabUpload = dom.makeEl('button', 'dl-tab-upload', 's115-tab');
  dlTabUpload.dataset.dlTab = 'upload';
  const dlPanelClients = dom.makeEl('section', 'dl-panel-clients', 's115-panel');
  dlPanelClients.dataset.dlPanel = 'clients';
  const dlPanelUpload = dom.makeEl('section', 'upload115-settings-card', 's115-panel hidden');
  dlPanelUpload.dataset.dlPanel = 'upload';
  const gotoRoutingBtn = dom.makeEl('button', 'u115-goto-routing-btn');
  dom.makeEl('form', 'upload115-config-form');

  // Cloud115 unified card & inner tabs
  const cloud115Card = dom.makeEl('div', 'cloud115-unified-card', 'apple-card st-card s115-unified-card');
  const cloud115ScrollCalls = [];
  cloud115Card.scrollIntoView = (opts) => cloud115ScrollCalls.push(opts);
  const s115TabRouting = dom.makeEl('button', 's115-tab-routing', 's115-tab is-active');
  s115TabRouting.dataset.s115Tab = 'routing';
  const s115TabAccount = dom.makeEl('button', 's115-tab-account', 's115-tab');
  s115TabAccount.dataset.s115Tab = 'account';
  const s115PanelRouting = dom.makeEl('section', 's115-panel-routing', 's115-panel');
  s115PanelRouting.dataset.s115Panel = 'routing';
  const s115PanelAccount = dom.makeEl('section', 'cloud115-account', 's115-panel hidden');
  s115PanelAccount.dataset.s115Panel = 'account';
  dom.makeEl('div', 's115-routing-channels');
  dom.makeEl('div', 's115-routing-status', 'hidden');
  dom.makeEl('div', 's115-routing-body');

  // DB status indicators
  dom.makeEl('span', 'db-status-system');
  dom.makeEl('span', 'db-status-playback');
  dom.makeEl('span', 'db-status-tables');

  const sessionStorage = createMemoryStorage(storedTab ? { mh_settings_active_tab: storedTab } : {});
  const fetchUrls = [];

  const doc = {
    readyState: 'complete',
    cookie: '',
    documentElement: docEl,
    body,
    getElementById: (id) => dom.byId.get(id) || null,
    createElement: (tag) => new dom.MiniElement(tag),
    querySelector: () => null,
    querySelectorAll: (sel) => {
      if (sel === '[data-st-tab]') return tabButtons;
      if (sel === '[data-dl-tab]') return [dlTabClients, dlTabUpload];
      if (sel === '[data-dl-panel]') return [dlPanelClients, dlPanelUpload];
      if (sel === '[data-s115-tab]') return [s115TabRouting, s115TabAccount];
      if (sel === '[data-s115-panel]') return [s115PanelRouting, s115PanelAccount];
      return [];
    },
    addEventListener: () => {},
  };

  const apiHandler = async (url) => {
    fetchUrls.push(url);
    if (url === '/api/db/health') {
      const payload = {
        status: 'success',
        healthy: true,
        mediahub: { configured: true, healthy: true, quick_check: 'ok', journal_mode: 'wal', file_size_bytes: 1048576, table_count: 14 },
        telemetry: { configured: true, healthy: true, quick_check: 'ok', journal_mode: 'wal', file_size_bytes: 524288, table_count: 5 },
        table_check: { healthy: true, total_tables: 19, missing_tables: [] },
      };
      return { ok: true, status: 200, text: async () => JSON.stringify(payload), json: async () => payload };
    }
    const payload = { status: 'success', clients: [], data: {}, config: { channels: {} }, items: [] };
    return { ok: true, status: 200, text: async () => JSON.stringify(payload), json: async () => payload };
  };

  const ctx = {
    console, URL, URLSearchParams, Date, Math, Number, String, Boolean, JSON, Promise, Error, Set, Array, Object,
    Intl, Uint8Array, encodeURIComponent, decodeURIComponent,
    setTimeout(fn) { return setTimeout(fn, 999999).unref(); },
    clearTimeout,
    requestAnimationFrame: (fn) => fn(),
    location: { origin: 'https://hub.example.com', search, hash },
    sessionStorage,
    document: doc,
    addEventListener(type, fn) {
      if (!winListeners.has(type)) winListeners.set(type, []);
      winListeners.get(type).push(fn);
    },
    dispatchWindowEvent(type) {
      for (const fn of winListeners.get(type) || []) fn({});
    },
    ApiCache: {
      getSync: () => null,
      invalidate: () => {},
      fetch: apiHandler,
    },
    fetch: apiHandler,
    showSettingsToast: () => {},
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;
  vm.createContext(ctx);
  vm.runInContext(read('static/js/settings.js'), ctx, { filename: 'settings.js' });
  vm.runInContext(read('static/js/settings-downloaders.js'), ctx, { filename: 'settings-downloaders.js' });
  vm.runInContext(read('static/js/settings-upload115.js'), ctx, { filename: 'settings-upload115.js' });
  vm.runInContext(read('static/js/settings-cloud115.js'), ctx, { filename: 'settings-cloud115.js' });

  return {
    ctx,
    dom,
    tabButtons,
    panels,
    dlAddBtn,
    dlPanelClients,
    dlPanelUpload,
    s115PanelRouting,
    s115PanelAccount,
    gotoRoutingBtn,
    dlScrollCalls,
    cloud115ScrollCalls,
    sessionStorage,
    fetchUrls,
  };
}

test('Static audit: settings.html & settings.css Bento 4-tab layout, @container scoping, zero jitter & zero active backdrop-filter', () => {
  const html = read('templates/settings.html');
  const css = read('static/css/settings.css');

  // 1. Asset references & cache-busting suffixes
  assert.match(html, /requests-admin\.css\?v=\{\{\s*asset_version\s*\}\}-20261223-full/);
  assert.match(html, /settings\.css\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified-dbwh1-bento-v3/);
  assert.match(html, /settings\.js\?v=\{\{\s*asset_version\s*\}\}-dbwh1-bento-v3/);
  assert.match(html, /settings-downloaders\.js\?v=\{\{\s*asset_version\s*\}\}-dl-u115-bento-v2/);
  assert.match(html, /settings-upload115\.js\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified-dl-u115-bento-v2/);
  assert.match(html, /settings-cloud115\.js\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified-dl-u115-bento-v2/);

  // 2. Top 4 tabs & panels in exact order: core -> storage -> integrations -> system
  const tabCoreIdx = html.indexOf('data-st-tab="core"');
  const tabStorageIdx = html.indexOf('data-st-tab="storage"');
  const tabIntIdx = html.indexOf('data-st-tab="integrations"');
  const tabSysIdx = html.indexOf('data-st-tab="system"');
  assert.ok(tabCoreIdx > 0 && tabStorageIdx > tabCoreIdx && tabIntIdx > tabStorageIdx && tabSysIdx > tabIntIdx, '4 tabs must exist in order core -> storage -> integrations -> system');

  const panelCoreIdx = html.indexOf('id="st-panel-core"');
  const panelStorageIdx = html.indexOf('id="st-panel-storage"');
  const panelIntIdx = html.indexOf('id="st-panel-integrations"');
  const panelSysIdx = html.indexOf('id="st-panel-system"');
  assert.ok(panelCoreIdx > 0 && panelStorageIdx > panelCoreIdx && panelIntIdx > panelStorageIdx && panelSysIdx > panelIntIdx, '4 panels must exist in order core -> storage -> integrations -> system');

  // Preserve compatibility slice ordering for existing tests
  const dlIdx = html.indexOf('id="downloader-clients"');
  const c115Idx = html.indexOf('id="cloud115-unified-card"');
  const dbIdx = html.indexOf('数据库管理中心');
  const localIdx = html.indexOf('本地账号管理');
  assert.ok(dlIdx > panelStorageIdx && c115Idx > dlIdx && dbIdx > c115Idx && localIdx > dbIdx, 'card DOM ordering must preserve backward-compatible slice order');

  // 3. Zero jitter sources & zero emoji
  assert.equal(html.includes('grid-flow-row-dense'), false, 'settings.html must not contain grid-flow-row-dense');
  assert.equal(css.includes('grid-flow-row-dense'), false, 'settings.css must not contain grid-flow-row-dense');
  assert.equal(css.includes('content-visibility: auto'), false, 'settings.css must not contain content-visibility: auto');
  assert.equal(css.includes('contain-intrinsic-size'), false, 'settings.css must not contain contain-intrinsic-size');
  assert.doesNotMatch(css, /\.apple-card:hover\s*\{[^}]*translateY\(/, 'settings.css must not bounce .apple-card on hover');
  assert.equal(/\p{Extended_Pictographic}/u.test(html), false, 'settings.html must contain zero emoji');
  assert.equal(/\p{Extended_Pictographic}/u.test(css), false, 'settings.css must contain zero emoji');

  // 4. @container scoping: #st-root has NO container-type; .st-header-shell and .st-stage-shell declare inline-size
  assert.doesNotMatch(css, /(?:#st-root|\.st-page)[^{]*\{[^}]*container-type\s*:/, '#st-root / .st-page must NOT set container-type');
  assert.match(css, /\.st-header-shell\s*\{[^}]*container-type:\s*inline-size;[^}]*container-name:\s*st-hd;/s);
  assert.match(css, /\.st-stage-shell\s*\{[^}]*container-type:\s*inline-size;[^}]*container-name:\s*st-stage;/s);

  // Verify modals, #floating-save-btn, and #settings-toast are strictly OUTSIDE .st-stage-shell
  const stageStart = html.indexOf('<div class="st-stage-shell">');
  const stageEnd = html.indexOf('</div><!-- /.st-stage-shell -->');
  assert.ok(stageStart > 0 && stageEnd > stageStart, 'must locate .st-stage-shell boundaries');
  const stageHtml = html.slice(stageStart, stageEnd);
  const fixedOutsideIds = [
    'floating-save-btn',
    'settings-toast',
    'check-modal',
    'db-scan-modal',
    'db-check-modal',
    'db-migration-modal',
    'db-backup-modal',
    'welcome-modal',
    'local-user-modal',
    'totp-modal',
    'audit-modal',
    'pwa-modal',
    'downloader-client-modal',
    's115-dir-picker-modal',
  ];
  for (const id of fixedOutsideIds) {
    assert.equal(stageHtml.includes(`id="${id}"`), false, `#${id} must NOT be inside .st-stage-shell`);
    assert.equal(html.includes(`id="${id}"`), true, `#${id} must exist in settings.html`);
  }

  // 5. Zero active backdrop-filter & balanced braces in settings.css
  const activeBackdrop = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'settings.css must have zero active backdrop-filter');
  const openBraces = (css.match(/\{/g) || []).length;
  const closeBraces = (css.match(/\}/g) || []).length;
  assert.equal(openBraces, closeBraces, `settings.css braces must balance (${openBraces} vs ${closeBraces})`);

  // 6. All critical card IDs, 121+ DOM IDs, and 3 core form names intact
  const allIds = new Set([...html.matchAll(/\bid="([^"]+)"/g)].map(m => m[1]));
  assert.ok(allIds.size >= 200, `expected >=200 DOM IDs in settings.html, got ${allIds.size}`);
  for (const requiredId of [
    'st-root', 'top-save-btn', 'save-btn-text',
    'media-server-card', 'emby_host', 'emby_api_key',
    'public-portal-card', 'emby_public_url', 'routes-container', 'client_download_url', 'pulse_url', 'user_portal_url', 'register_redirect_to_community', 'welcome-preview',
    'downloader-clients', 'settings-downloaders-count', 'settings-downloaders-add-btn', 'settings-downloaders-list', 'upload115-settings-card', 'u115-goto-routing-btn',
    'cloud115-unified-card', 's115-routing-body', 'cloud115-account', 's115-account-form',
    'moviepilot-card', 'moviepilot_url', 'moviepilot_token',
    'tmdb-proxy-card', 'tmdb_api_key', 'proxy_url',
    'db-webhook-center-card', 'db-status-system', 'db-status-playback', 'db-status-tables', 'webhook_token', 'webhook-url-preview',
    'local-auth-card', 'enable_local_auth', 'disable_emby_auth', 'local-users-container', 'totp-section',
  ]) {
    assert.ok(allIds.has(requiredId), `missing required DOM id #${requiredId}`);
  }
  for (const requiredName of ['emby_public_url', 'playback_data_mode', 'server_type']) {
    assert.match(html, new RegExp(`\\bname="${requiredName}"`), `missing required form name="${requiredName}"`);
  }
});

test('SettingsTabs behavior: default tab, switchTab UI + sessionStorage persistence, lazy loadDbStatus, and invalid fallback', async () => {
  const env = createIntegratedSettingsVM();

  // Default landing must remain on 'core' even after downloaders & cloud115 scripts initialize
  assert.equal(env.ctx.SettingsTabs.state.activeTab, 'core');
  assert.equal(env.panels.core.classList.contains('hidden'), false);
  assert.equal(env.panels.storage.classList.contains('hidden'), true);
  assert.equal(env.panels.integrations.classList.contains('hidden'), true);
  assert.equal(env.panels.system.classList.contains('hidden'), true);
  assert.equal(env.tabButtons[0].classList.contains('is-active'), true);
  assert.equal(env.tabButtons[0].getAttribute('aria-selected'), 'true');
  assert.equal(env.sessionStorage.getItem('mh_settings_active_tab'), null, 'initial non-persisted switch must not write sessionStorage');

  // Switch to integrations -> updates active states and persists
  env.ctx.SettingsTabs.switchTab('integrations');
  assert.equal(env.ctx.SettingsTabs.state.activeTab, 'integrations');
  assert.equal(env.panels.integrations.classList.contains('hidden'), false);
  assert.equal(env.panels.core.classList.contains('hidden'), true);
  assert.equal(env.tabButtons[2].classList.contains('is-active'), true);
  assert.equal(env.tabButtons[2].getAttribute('aria-selected'), 'true');
  assert.equal(env.tabButtons[0].classList.contains('is-active'), false);
  assert.equal(env.tabButtons[0].getAttribute('aria-selected'), 'false');
  assert.equal(env.sessionStorage.getItem('mh_settings_active_tab'), 'integrations');

  // Invalid tab name falls back to 'core'
  env.ctx.SettingsTabs.switchTab('nonexistent-tab', { persist: false });
  assert.equal(env.ctx.SettingsTabs.state.activeTab, 'core');
  assert.equal(env.sessionStorage.getItem('mh_settings_active_tab'), 'integrations', 'persist:false must not overwrite sessionStorage');

  // Switching to 'system' triggers loadDbStatus once, then skips redundant call once loaded
  const dbBefore = env.fetchUrls.filter(u => u === '/api/db/health').length;
  env.ctx.SettingsTabs.switchTab('system');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  const dbAfter1 = env.fetchUrls.filter(u => u === '/api/db/health').length;
  assert.equal(dbAfter1, dbBefore + 1, 'switching to system tab must trigger loadDbStatus once');
  assert.equal(env.ctx.SettingsTabs.state.dbStatusLoaded, true);

  env.ctx.SettingsTabs.switchTab('core');
  env.ctx.SettingsTabs.switchTab('system');
  await new Promise(r => setImmediate(r));
  const dbAfter2 = env.fetchUrls.filter(u => u === '/api/db/health').length;
  assert.equal(dbAfter2, dbAfter1, 're-entering system tab after load must not duplicate /api/db/health request');
});

test('SettingsTabs location priority (?tab > #hash > sessionStorage > core) and all hash mappings', () => {
  const env = createIntegratedSettingsVM({ search: '?tab=integrations', hash: '#db-webhook-center-card', storedTab: 'storage' });
  assert.equal(env.ctx.SettingsTabs.state.activeTab, 'integrations', '?tab= must take precedence over #hash and sessionStorage');

  const envHash = createIntegratedSettingsVM({ hash: '#local-auth-card', storedTab: 'integrations' });
  assert.equal(envHash.ctx.SettingsTabs.state.activeTab, 'system', '#hash must take precedence over sessionStorage');

  const envStored = createIntegratedSettingsVM({ storedTab: 'storage' });
  assert.equal(envStored.ctx.SettingsTabs.state.activeTab, 'storage', 'sessionStorage must restore last active tab');

  const resolve = env.ctx.SettingsTabs.resolveTabFromHash;
  const expectedMap = {
    '#downloader-clients': 'storage',
    '#upload115-settings-card': 'storage',
    '#cloud115-upload': 'storage',
    '#cloud115-unified-card': 'storage',
    '#cloud115-routing': 'storage',
    '#cloud115-account': 'storage',
    '#db-webhook-center-card': 'system',
    '#local-auth-card': 'system',
    '#ranking-blacklist-card': null,
    '#moviepilot-card': 'integrations',
    '#tmdb-proxy-card': 'integrations',
    '#media-server-card': 'core',
    '#public-portal-card': 'core',
    '#unknown-anchor': null,
    '': null,
  };
  for (const [hash, expected] of Object.entries(expectedMap)) {
    assert.equal(resolve(hash), expected, `resolveTabFromHash(${hash}) must return ${expected}`);
  }
});

test('Cross-component coordination: #upload115-settings-card, #cloud115-account, #db-webhook-center-card, and #u115-goto-routing-btn', async () => {
  // 1. #upload115-settings-card activates outer 'storage' + inner 'upload'
  const envUpload = createIntegratedSettingsVM({ hash: '#upload115-settings-card' });
  await new Promise(r => setImmediate(r));
  assert.equal(envUpload.ctx.SettingsTabs.state.activeTab, 'storage');
  assert.equal(envUpload.panels.storage.classList.contains('hidden'), false);
  assert.equal(envUpload.ctx.SettingsDownloaders.state.activeTab, 'upload');
  assert.equal(envUpload.dlPanelUpload.classList.contains('hidden'), false);
  assert.equal(envUpload.dlAddBtn.classList.contains('hidden'), true);

  // 2. #cloud115-account activates outer 'storage' + inner 'account'
  const envAccount = createIntegratedSettingsVM({ hash: '#cloud115-account' });
  await new Promise(r => setImmediate(r));
  assert.equal(envAccount.ctx.SettingsTabs.state.activeTab, 'storage');
  assert.equal(envAccount.panels.storage.classList.contains('hidden'), false);
  assert.equal(envAccount.ctx.SettingsCloud115.state.activeTab, 'account');
  assert.equal(envAccount.s115PanelAccount.classList.contains('hidden'), false);

  // 3. hashchange to #db-webhook-center-card activates outer 'system'
  envAccount.ctx.location.hash = '#db-webhook-center-card';
  envAccount.ctx.dispatchWindowEvent('hashchange');
  assert.equal(envAccount.ctx.SettingsTabs.state.activeTab, 'system');
  assert.equal(envAccount.panels.system.classList.contains('hidden'), false);
  assert.equal(envAccount.panels.storage.classList.contains('hidden'), true);

  // 4. Clicking #u115-goto-routing-btn switches outer 'storage' + inner 'routing' + scrolls #cloud115-unified-card
  envAccount.gotoRoutingBtn.dispatch('click');
  assert.equal(envAccount.ctx.SettingsTabs.state.activeTab, 'storage');
  assert.equal(envAccount.panels.storage.classList.contains('hidden'), false);
  assert.equal(envAccount.ctx.SettingsCloud115.state.activeTab, 'routing');
  assert.equal(envAccount.s115PanelRouting.classList.contains('hidden'), false);
  assert.ok(envAccount.cloud115ScrollCalls.length >= 1, '#u115-goto-routing-btn must scroll #cloud115-unified-card into view');
});

test('Regression: ranking blacklist removed, #st-panel-system flattened, equal-width equal-height alignment enforced', async () => {
  const html = read('templates/settings.html');
  const css = read('static/css/settings.css');
  const js = read('static/js/settings.js');

  // 1. Zero residual ranking-blacklist tokens across HTML / CSS / JS
  const forbiddenTokens = [
    'ranking-blacklist-card',
    'user-selector',
    'hidden-users-container',
    'addHiddenUser',
    'removeHiddenUser',
    'renderHiddenUsers',
    'st-col-stack',
    'st-blacklist-row',
    'st-blacklist-tags',
  ];
  for (const token of forbiddenTokens) {
    assert.equal(html.includes(token), false, `settings.html must not contain ${token}`);
    assert.equal(css.includes(token), false, `settings.css must not contain ${token}`);
    assert.equal(js.includes(token), false, `settings.js must not contain ${token}`);
  }

  // 2. settings.js omits hidden_users in saveSettings(), stops requesting /api/users/directory, preserves custom select helpers
  assert.equal(js.includes('/api/users/directory'), false, 'settings.js must not request /api/users/directory');
  assert.equal(js.includes('hidden_users'), false, 'settings.js must not reference or submit hidden_users');
  assert.match(js, /function\s+toggleCustomSelect\s*\(/, 'settings.js must preserve toggleCustomSelect');
  assert.match(js, /function\s+selectCustomOption\s*\(/, 'settings.js must preserve selectCustomOption');
  assert.match(html, /id="local-user-role-dropdown"/, 'settings.html must preserve #local-user-role-dropdown');

  // Dynamic check: saveSettings() payload omits hidden_users
  const dom = createMiniDOM();
  const fieldIds = [
    'emby_host', 'emby_api_key', 'tmdb_api_key', 'proxy_url', 'webhook_token',
    'emby_public_url', 'welcome_message', 'client_download_url', 'moviepilot_url',
    'moviepilot_token', 'pulse_url', 'user_portal_url',
  ];
  for (const id of fieldIds) dom.makeEl('input', id);
  dom.makeEl('input', 'register_redirect_to_community');
  const topSaveBtn = dom.makeEl('button', 'top-save-btn');
  const saveIcon = dom.makeEl('i', '', 'fa-solid fa-floppy-disk');
  topSaveBtn.appendChild(saveIcon);
  topSaveBtn.querySelector = (sel) => (sel === 'i' ? saveIcon : null);
  dom.makeEl('span', 'save-btn-text');
  const toast = dom.makeEl('div', 'settings-toast');
  toast.appendChild(dom.makeEl('span', 'settings-toast-msg'));

  let postedBody = null;
  const requestedUrls = [];
  const docListeners = new Map();
  const doc = {
    readyState: 'loading',
    documentElement: dom.makeEl('html'),
    body: dom.makeEl('body'),
    getElementById: (id) => dom.byId.get(id) || null,
    createElement: (tag) => new dom.MiniElement(tag),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener: (type, fn) => {
      if (!docListeners.has(type)) docListeners.set(type, []);
      docListeners.get(type).push(fn);
    },
  };
  const fetchMock = async (url, opts = {}) => {
    requestedUrls.push(url);
    if (url === '/api/settings' && opts.method === 'POST') {
      postedBody = JSON.parse(opts.body);
    }
    return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
  };
  const saveCtx = {
    console, URL, URLSearchParams, Date, Math, Number, String, Boolean, JSON, Promise, Error, Set, Array, Object,
    Intl, Uint8Array, encodeURIComponent, decodeURIComponent,
    setTimeout(fn) { return setTimeout(fn, 999999).unref(); },
    clearTimeout,
    location: { origin: 'https://hub.example.com', search: '', hash: '' },
    sessionStorage: createMemoryStorage(),
    document: doc,
    addEventListener: () => {},
    ApiCache: { getSync: () => null, invalidate: () => {}, fetch: fetchMock },
    fetch: fetchMock,
    syncMediaServerAuthLabels: () => {},
  };
  saveCtx.window = saveCtx;
  saveCtx.globalThis = saveCtx;
  vm.createContext(saveCtx);
  vm.runInContext(js, saveCtx, { filename: 'settings.js' });

  for (const fn of docListeners.get('DOMContentLoaded') || []) {
    await fn();
  }
  assert.equal(requestedUrls.includes('/api/users/directory'), false, 'DOMContentLoaded must not fetch /api/users/directory');

  await saveCtx.saveSettings();
  assert.ok(postedBody && typeof postedBody === 'object', 'saveSettings() must POST payload to /api/settings');
  assert.equal(Object.prototype.hasOwnProperty.call(postedBody, 'hidden_users'), false, 'saveSettings() payload must omit hidden_users');

  // 3. #st-panel-system directly contains #db-webhook-center-card and #local-auth-card without .st-col-stack
  const sysStart = html.indexOf('<section id="st-panel-system"');
  const sysEnd = html.indexOf('</section>', sysStart);
  assert.ok(sysStart > 0 && sysEnd > sysStart, 'must locate #st-panel-system section');
  const sysHtml = html.slice(sysStart, sysEnd);
  assert.equal(sysHtml.includes('st-col-stack'), false, '#st-panel-system must not contain .st-col-stack');
  const dbCardPos = sysHtml.indexOf('id="db-webhook-center-card"');
  const localCardPos = sysHtml.indexOf('id="local-auth-card"');
  assert.ok(dbCardPos > 0 && localCardPos > dbCardPos, '#st-panel-system must contain #db-webhook-center-card followed by #local-auth-card');
  const directCardIds = [...sysHtml.matchAll(/<div id="([^"]+)" class="apple-card st-card/g)].map(m => m[1]);
  assert.deepEqual(directCardIds, ['db-webhook-center-card', 'local-auth-card'], '#st-panel-system must have exactly 2 cards');

  // 4. CSS adaptive header inline layout & unified 780px equal-width equal-height alignment assertions
  assert.doesNotMatch(css, /\b5fr\b|\b7fr\b|\b1\.15fr\b/, 'settings.css must not use unequal 5fr/7fr/1.15fr column ratios');
  assert.match(css, /\.st-header-top\s*\{[^}]*flex-direction:\s*row;[^}]*flex-wrap:\s*wrap;[^}]*justify-content:\s*space-between;/s, '.st-header-top must use adaptive row wrap with space-between');
  assert.match(css, /\.st-header-brand\s*\{[^}]*flex:\s*1\s+1\s+260px;/s, '.st-header-brand must allow adaptive shrink/grow from 260px');
  assert.match(css, /\.st-header-actions\s*\{[^}]*flex:\s*0\s+0\s+auto;[^}]*margin-left:\s*auto;/s, '.st-header-actions must right-align inline');
  assert.doesNotMatch(css, /\.st-header-top\s*\{[^}]*flex-direction:\s*column;/s, '.st-header-top must not force column layout');
  assert.match(css, /@container\s+st-hd\s+\(max-width:\s*560px\)\s*\{[\s\S]*?\.st-header-actions\s*\{[^}]*width:\s*100%;[^}]*margin-left:\s*0;/s);
  assert.match(css, /\.st-page\s+\.apple-card,\s*\.st-card\s*\{[^}]*display:\s*flex;[^}]*flex-direction:\s*column;[^}]*height:\s*100%;/s);
  assert.match(css, /\.st-stack\s*>\s*\.st-card\s*\{[^}]*height:\s*auto;/s);
  assert.match(css, /\.st-card-body\s*\{[^}]*flex:\s*1;/s);
  assert.match(css, /\.st-grid-core,\s*\.st-grid-two\s*\{[^}]*align-items:\s*stretch;/s);
  assert.match(css, /@container\s+st-stage\s+\(min-width:\s*780px\)\s*\{[\s\S]*?\.st-grid-core,\s*\.st-grid-two\s*\{[^}]*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\);[^}]*align-items:\s*stretch;/s);
  assert.match(css, /@container\s+st-stage\s+\(min-width:\s*780px\)\s*\{[\s\S]*?#settings-downloaders-list\s*\{[^}]*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\);[^}]*align-items:\s*stretch;/s);
  assert.match(css, /#settings-downloaders-list\s*>\s*div\s*\{[^}]*height:\s*100%;/s);
  assert.match(css, /\.s115-channels-grid\s*\{[^}]*align-items:\s*stretch;/s);
  assert.match(css, /\.s115-account-grid\s*\{[^}]*align-items:\s*stretch;/s);
  assert.match(css, /@container\s+st-stage\s+\(min-width:\s*780px\)\s*\{[\s\S]*?\.s115-channels-grid,\s*\.s115-account-grid\s*\{[^}]*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\);[^}]*align-items:\s*stretch;/s);
  assert.match(css, /\.s115-channel-card,\s*\.s115-subcard\s*\{[^}]*height:\s*100%;/s);
  assert.match(css, /@container\s+st-stage\s+\(min-width:\s*780px\)\s*\{[\s\S]*?#downloader-clients\s+\.dl-upload-fields-grid\s*\{[^}]*grid-template-columns:\s*repeat\(2,\s*minmax\(0,\s*1fr\)\);[^}]*align-items:\s*end;/s);
  assert.match(css, /@container\s+st-stage\s+\(min-width:\s*720px\)\s+and\s+\(max-width:\s*779px\)\s*\{[^}]*\.st-portal-grid\s*\{[^}]*repeat\(2,\s*minmax\(0,\s*1fr\)\)/s);
  assert.match(css, /@container\s+st-stage\s+\(min-width:\s*1120px\)\s*\{[^}]*\.st-portal-grid\s*\{[^}]*repeat\(2,\s*minmax\(0,\s*1fr\)\)/s);
});
