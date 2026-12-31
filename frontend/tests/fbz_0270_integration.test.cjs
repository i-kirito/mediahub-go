const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const HDHIVE_HTML = path.join(ROOT, 'templates/plugin_panels/hdhive.html');
const HDHIVE_JS = path.join(ROOT, 'static/js/plugin-panels/hdhive.js');
const HDHIVE_CSS = path.join(ROOT, 'static/css/plugin-panels/hdhive.css');
const REQUESTS_HTML = path.join(ROOT, 'templates/requests_admin.html');
const REQUESTS_JS = path.join(ROOT, 'static/js/requests-admin.js');

function createElementStub(id = '') {
  const classes = new Set();
  const childrenMap = new Map();
  const el = {
    id,
    value: '',
    checked: false,
    disabled: false,
    textContent: '',
    _innerHTML: '',
    dataset: {},
    style: {},
    isConnected: true,
    classList: {
      add(...names) { names.forEach(n => classes.add(n)); },
      remove(...names) { names.forEach(n => classes.delete(n)); },
      toggle(name, force) {
        if (force === undefined) {
          if (classes.has(name)) { classes.delete(name); return false; }
          classes.add(name); return true;
        }
        if (force) classes.add(name); else classes.delete(name);
        return Boolean(force);
      },
      contains(name) { return classes.has(name); },
    },
    get innerHTML() { return this._innerHTML; },
    set innerHTML(v) { this._innerHTML = String(v); },
    setAttribute() {},
    closest() { return null; },
    querySelector(sel) { return childrenMap.get(sel) || null; },
    querySelectorAll() { return []; },
    scrollIntoView() {},
    _setChild(sel, child) { childrenMap.set(sel, child); },
  };
  return el;
}

function loadHDHivePanelRuntime(fetchHandler) {
  const js = fs.readFileSync(HDHIVE_JS, 'utf8');
  const elements = new Map();
  const ensureEl = id => {
    if (!elements.has(id)) elements.set(id, createElementStub(id));
    return elements.get(id);
  };
  [
    'hdhive-panel-modal', 'hdhive-panel-content', 'hdhive-panel-notice',
    'hdhive-panel-loading', 'hdhive-panel-error', 'hdhive-summary-cards',
    'hdhive-primary-summary', 'hdhive-usage-summary', 'hdhive-cache-time',
    'hdhive-account-list', 'hdhive-add-account-btn', 'hdhive-account-subtitle',
    'hdhive-fbz-slots-section', 'hdhive-fbz-slot-list', 'hdhive-fbz-slot-label',
    'hdhive-fbz-slot-mode', 'hdhive-fbz-slot-notify', 'hdhive-fbz-slot-create-btn',
    'hdhive-fbz-checkin-all-btn', 'hdhive-unlock-limit-enabled', 'hdhive-unlock-points-limit',
    'hdhive-hide-over-limit', 'hdhive-allow-unknown-points', 'hdhive-rate-count',
    'hdhive-rate-window', 'hdhive-expiry-enabled', 'hdhive-expiry-interval',
    'hdhive-account-source', 'hdhive-direct-base-url', 'hdhive-direct-api-key',
    'hdhive-direct-access-token', 'hdhive-auto-checkin', 'hdhive-auto-checkin-mode',
    'hdhive-dry-run', 'hdhive-checkin-count', 'hdhive-checkin-list', 'hdhive-job-count',
    'hdhive-job-list', 'hdhive-search-query', 'hdhive-search-type', 'hdhive-search-btn',
    'hdhive-search-results', 'hdhive-routing-status', 'hdhive-routing-body',
    'hdhive-routing-action', 'hdhive-routing-auto-wake', 'hdhive-routing-prefer-series',
    'hdhive-routing-channels', 'hdhive-routing-save-btn', 'hdhive-dir-picker-modal',
    'hdhive-dir-picker-subtitle', 'hdhive-dir-picker-breadcrumbs', 'hdhive-dir-picker-list',
    'hdhive-dir-picker-selected', 'hdhive-settings-source-chip', 'hdhive-settings-points-chip',
    'hdhive-settings-routing-chip', 'hdhive-settings-auto-chip', 'hdhive-settings-rate-chip',
    'hdhive-settings-source-badge', 'hdhive-save-settings-btn',
    'hdhive-sub-enabled', 'hdhive-sub-priority', 'hdhive-sub-enabled-badge', 'hdhive-sub-save-btn',
  ].forEach(ensureEl);

  const fbzFieldEls = [ensureEl('hdhive-fbz-routing-card'), ensureEl('hdhive-settings-routing-chip')];
  const directFieldEls = [
    createElementStub('direct-auto-checkin-card'),
    createElementStub('direct-expiry-card'),
    ensureEl('hdhive-settings-auto-chip'),
    ensureEl('hdhive-settings-rate-chip'),
  ];

  const noticeEl = ensureEl('hdhive-panel-notice');
  noticeEl._setChild('[data-notice-icon]', createElementStub());
  noticeEl._setChild('[data-notice-title]', createElementStub());
  noticeEl._setChild('[data-notice-message]', createElementStub());

  const calls = [];
  const openedPopups = [];
  const slotCards = new Map();
  let nextIntervalId = 100;
  const clearedIntervals = [];
  const activeIntervals = new Map();

  const ctx = {
    console,
    URL,
    URLSearchParams,
    Date,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    Math,
    CSS: { escape: s => String(s) },
    setTimeout: () => 1,
    clearTimeout: () => {},
    setInterval(fn) {
      const id = ++nextIntervalId;
      activeIntervals.set(id, fn);
      return id;
    },
    clearInterval(id) {
      clearedIntervals.push(id);
      activeIntervals.delete(id);
    },
    requestAnimationFrame: fn => fn(),
    cancelAnimationFrame: () => {},
    Element: function Element() {},
    PluginPanelLoader: { register() {} },
    showConfirm: async () => true,
    showToast: () => {},
    open(url) {
      const popup = { opener: ctx, location: { href: url }, closed: false, close() { this.closed = true; } };
      openedPopups.push(popup);
      return popup;
    },
    location: { href: 'http://localhost/' },
    addEventListener() {},
    document: {
      documentElement: { clientHeight: 900 },
      body: createElementStub('body'),
      getElementById: id => elements.get(id) || null,
      querySelector(sel) {
        const m = sel.match(/^\[data-fbz-slot-id="(.+)"\]$/);
        if (m) return slotCards.get(m[1]) || null;
        return null;
      },
      querySelectorAll(sel) {
        if (sel === '[data-hdhive-fbz-field]') return fbzFieldEls;
        if (sel === '[data-hdhive-direct-field]') return directFieldEls;
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, options = {}) {
      calls.push({ url, method: (options.method || 'GET').toUpperCase(), body: options.body ? JSON.parse(options.body) : null });
      const res = await fetchHandler(url, options);
      return {
        ok: res.ok !== false,
        status: res.status || 200,
        async json() { return res.body ?? res; },
      };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(js, ctx);
  return { ctx, elements, calls, openedPopups, slotCards, ensureEl, clearedIntervals, activeIntervals, fbzFieldEls, directFieldEls };
}

test('FBZ v0.2.70 CSS & template audit: zero active backdrop-filter, balanced CSS classes, cache tags bumped', () => {
  const html = fs.readFileSync(HDHIVE_HTML, 'utf8');
  const css = fs.readFileSync(HDHIVE_CSS, 'utf8');
  const js = fs.readFileSync(HDHIVE_JS, 'utf8');
  const reqHtml = fs.readFileSync(REQUESTS_HTML, 'utf8');
  const pluginsHtml = fs.readFileSync(path.join(ROOT, 'templates/plugins.html'), 'utf8');
  const pluginCenterJs = fs.readFileSync(path.join(ROOT, 'static/js/plugin-center.js'), 'utf8');

  const cssWithoutComments = css.replace(/\/\*[\s\S]*?\*\//g, '');
  assert.doesNotMatch(cssWithoutComments, /(?:-webkit-)?backdrop-filter\s*:/i, 'hdhive.css must have zero active backdrop-filter');
  assert.doesNotMatch(js, /(?:-webkit-)?backdrop-filter\s*:/i, 'hdhive.js must have zero active backdrop-filter');
  assert.doesNotMatch(js, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i, 'hdhive.js must have zero backdrop-blur');
  assert.doesNotMatch(html, /(?:-webkit-)?backdrop-filter\s*:/i, 'hdhive.html must have zero inline backdrop-filter');
  assert.doesNotMatch(html.slice(html.indexOf('hdhive-dir-picker-modal')), /\bbackdrop-blur\b/i, 'dir picker modal must not use backdrop-blur');

  // Verify balanced braces in hdhive.css
  const openBraces = (cssWithoutComments.match(/\{/g) || []).length;
  const closeBraces = (cssWithoutComments.match(/\}/g) || []).length;
  assert.equal(openBraces, closeBraces, 'hdhive.css must have balanced braces');

  // Every new .hdhive-* class added in hdhive.html / hdhive.js is defined in hdhive.css
  for (const cls of [
    'hdhive-compact-btn', 'hdhive-slot-create-bar', 'hdhive-slot-mode-select',
    'hdhive-inline-check', 'hdhive-slot-card', 'hdhive-slot-badge',
    'hdhive-slot-grid', 'hdhive-slot-actions', 'hdhive-mini-btn',
    'hdhive-routing-channel', 'hdhive-dir-row', 'hdhive-dir-pill',
    'hdhive-dir-modal', 'hdhive-dir-modal-panel', 'hdhive-dir-modal-head',
    'hdhive-dir-breadcrumbs', 'hdhive-dir-crumb', 'hdhive-dir-list',
    'hdhive-dir-item', 'hdhive-dir-modal-foot', 'hdhive-pan-badge',
    'hdhive-preview-box', 'hdhive-preview-file',
    'hdhive-advanced-details', 'hdhive-advanced-summary', 'hdhive-advanced-chevron',
    'hdhive-advanced-body', 'hdhive-advanced-subcard',
    'hdhive-routing-more', 'hdhive-routing-more-summary',
  ]) {
    assert.match(cssWithoutComments, new RegExp(`\\.${cls}\\b`), `hdhive.css must define .${cls}`);
  }

  // PR #120 review regressions: chip hidden specificity & unclipped advanced details dropdown
  assert.match(
    cssWithoutComments,
    /\.hdhive-settings-chip\.hidden\s*\{[^}]*display:\s*none\s*!important;/s,
    'hdhive.css must define .hdhive-settings-chip.hidden { display: none !important; }'
  );
  const advDetailsMatch = cssWithoutComments.match(/\.hdhive-advanced-details\s*\{([^}]*)\}/s);
  assert.ok(advDetailsMatch, 'hdhive.css must define .hdhive-advanced-details');
  assert.doesNotMatch(
    advDetailsMatch[1],
    /\boverflow\s*:\s*hidden\b/i,
    '.hdhive-advanced-details must not use overflow: hidden so .hdhive-select-menu is not clipped'
  );
  assert.match(
    cssWithoutComments,
    /\.hdhive-advanced-summary\s*\{[^}]*border-radius:\s*17px\s*;/s,
    '.hdhive-advanced-summary must set border-radius: 17px'
  );
  assert.match(
    cssWithoutComments,
    /\.hdhive-advanced-details\[open\]\s*>\s*\.hdhive-advanced-summary\s*\{[^}]*border-radius:\s*17px\s+17px\s+0\s+0\s*;/s,
    '.hdhive-advanced-details[open] > .hdhive-advanced-summary must set border-radius: 17px 17px 0 0'
  );

  // Cache-busting versions bumped
  assert.match(reqHtml, /requests-admin\.js\?v=\{\{ asset_version \}\}-20261231-fbz0270/);
  assert.match(pluginsHtml, /plugin-center\.js\?v=\{\{ asset_version \}\}-cover-studio-v6-fbz0270-hdhive2/);
  assert.match(pluginCenterJs, /PLUGIN_ASSET_VERSION.*cover-studio-v6-fbz0270-hdhive2/);
});

test('Module A: FBZ multi-slot rendering, creation, checkin-all, single-slot checkin, staggered HH:MM patch, and OAuth URL protocol guard', async () => {
  const slots = [
    {
      id: 'slot-1',
      label: '主槽位',
      isPrimary: true,
      priority: 1,
      autoCheckinMode: 'gambler',
      checkinHour: 0,
      checkinMinute: 15,
      notifyCheckin: true,
      bound: true,
      lastNickname: 'Alice',
      lastUsername: 'alice',
      lastPoints: 500,
      isVip: true,
      checkedInToday: true,
      lastCheckinSummary: '赌狗 +15',
    },
  ];
  let authUrlToReturn = 'https://re0.me/oauth/authorize?slot=1';

  const { ctx, elements, calls, openedPopups, slotCards } = loadHDHivePanelRuntime((url, options) => {
    const method = (options.method || 'GET').toUpperCase();
    if (url.startsWith('/api/plugins/hdhive/dashboard')) {
      return {
        status: 'success',
        data: {
          account_source: 'fbz',
          fbz_slots_supported: true,
          fbz_slots: slots,
          accounts: [],
          checkins: [],
          unlock_jobs: [],
          settings: { account_source: 'fbz', dry_run: false },
        },
      };
    }
    if (url === '/api/plugins/hdhive/storage-routing') {
      return { status: 'success', config: { defaultDeliveryAction: 'save_inbox', channels: {} } };
    }
    if (url === '/api/plugins/hdhive/accounts') {
      return { status: 'success', items: [] };
    }
    if (url === '/api/plugins/hdhive/fbz-slots' && method === 'POST') {
      const body = JSON.parse(options.body);
      const created = { id: 'slot-2', label: body.label, autoCheckinMode: body.autoCheckinMode, notifyCheckin: body.notifyCheckin, bound: false };
      slots.push(created);
      return { status: 'success', item: created, items: slots };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/checkin-all' && method === 'POST') {
      return { status: 'success', checkedCount: 1, summary: '全槽位签到完成', items: slots };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1/checkin' && method === 'POST') {
      return { status: 'success', message: '赌狗签到成功', data: { points_earned: 20 } };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1' && method === 'PATCH') {
      return { status: 'success', items: slots };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1/auth/start' && method === 'POST') {
      return { status: 'success', sessionId: 'sess-1', authorizeUrl: authUrlToReturn };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1/auth/poll' && method === 'POST') {
      return { status: 'success', completed: true, bound: true, message: '绑定完成' };
    }
    return { status: 'success' };
  });

  await ctx.hdhiveLoadDashboard(false);
  assert.equal(elements.get('hdhive-fbz-slots-section').classList.contains('hidden'), false);
  const slotHtml = elements.get('hdhive-fbz-slot-list').innerHTML;
  assert.match(slotHtml, /主槽位/);
  assert.match(slotHtml, /VIP/);
  assert.match(slotHtml, /00:15/);
  assert.match(slotHtml, /赌狗签到/);

  // Create new slot
  elements.get('hdhive-fbz-slot-label').value = '小号 B';
  elements.get('hdhive-fbz-slot-mode').value = 'normal';
  elements.get('hdhive-fbz-slot-notify').checked = true;
  await ctx.hdhiveCreateFBZSlot();
  const createCall = calls.find(c => c.url === '/api/plugins/hdhive/fbz-slots' && c.method === 'POST');
  assert.deepEqual(createCall.body, { label: '小号 B', autoCheckinMode: 'normal', notifyCheckin: true });

  // Checkin all slots
  await ctx.hdhiveCheckinAllFBZSlots();
  assert.ok(calls.some(c => c.url === '/api/plugins/hdhive/fbz-slots/checkin-all' && c.method === 'POST'));

  // Single slot gambler checkin
  await ctx.hdhiveCheckinFBZSlot('slot-1', 'gambler');
  const singleCall = calls.find(c => c.url === '/api/plugins/hdhive/fbz-slots/slot-1/checkin');
  assert.deepEqual(singleCall.body, { mode: 'gambler', is_gambler: true });

  // Patch staggered HH:MM time + mode
  const mockCard = createElementStub('card-slot-1');
  const modeInput = createElementStub(); modeInput.value = 'gambler';
  const timeInput = createElementStub(); timeInput.value = '02:45';
  const prioInput = createElementStub(); prioInput.value = '5';
  const notifyChk = createElementStub(); notifyChk.checked = false;
  mockCard._setChild('[data-slot-field="autoCheckinMode"]', modeInput);
  mockCard._setChild('[data-slot-field="checkinTime"]', timeInput);
  mockCard._setChild('[data-slot-field="priority"]', prioInput);
  mockCard._setChild('[data-slot-field="notifyCheckin"]', notifyChk);
  slotCards.set('slot-1', mockCard);
  await ctx.hdhiveSaveFBZSlotConfig('slot-1');
  const patchCall = calls.find(c => c.url === '/api/plugins/hdhive/fbz-slots/slot-1' && c.method === 'PATCH');
  assert.deepEqual(patchCall.body, { autoCheckinMode: 'gambler', checkinHour: 2, checkinMinute: 45, priority: 5, notifyCheckin: false });

  // OAuth start allows https://
  await ctx.hdhiveStartFBZSlotAuth('slot-1');
  assert.equal(openedPopups[0].location.href, 'https://re0.me/oauth/authorize?slot=1');
  assert.equal(openedPopups[0].closed, false);

  // OAuth start MUST block javascript: URLs and close popup
  authUrlToReturn = 'javascript:alert(1)';
  await ctx.hdhiveStartFBZSlotAuth('slot-1');
  assert.equal(openedPopups[1].closed, true);
  assert.notEqual(openedPopups[1].location.href, 'javascript:alert(1)');
});

test('Module B: storage routing load, cloud dir picker breadcrumbs, and PUT save', async () => {
  const { ctx, elements, calls } = loadHDHivePanelRuntime((url, options) => {
    const method = (options.method || 'GET').toUpperCase();
    if (url === '/api/plugins/hdhive/storage-routing' && method === 'GET') {
      return {
        status: 'success',
        config: {
          defaultDeliveryAction: 'save_inbox',
          autoWakeOrganizer: true,
          preferSeriesDirForMissing: true,
          channels: {
            '115': {
              accountRefKind: 'v1',
              accountId: 'acc-115',
              accountProvider: 'cloud115',
              accountName: '主115',
              movieDirId: '',
              movieDirName: '',
            },
          },
        },
      };
    }
    if (url === '/api/plugins/hdhive/accounts') {
      return {
        status: 'success',
        items: [{ refKind: 'v1', id: 'acc-115', panType: '115', provider: 'cloud115', name: '主115', supportsTransfer: true, supportsEd2kOffline: true }],
      };
    }
    if (url.startsWith('/api/plugins/hdhive/account-dirs')) {
      const parsed = new URL(url, 'http://localhost');
      const pid = parsed.searchParams.get('parent_id') || '';
      if (!pid) return { status: 'success', items: [{ id: 'dir-inbox', name: '收件箱' }] };
      return { status: 'success', items: [{ id: 'dir-movies', name: '电影' }] };
    }
    if (url === '/api/plugins/hdhive/storage-routing' && method === 'PUT') {
      return { status: 'success', config: JSON.parse(options.body) };
    }
    return { status: 'success' };
  });

  await ctx.hdhiveLoadStorageRouting(false);
  const routingHtml = elements.get('hdhive-routing-channels').innerHTML;
  assert.match(routingHtml, /115 网盘/);
  assert.match(routingHtml, /离线下载（ED2K \/ 磁力）/);
  assert.match(routingHtml, /<details class="hdhive-routing-more">/);
  assert.doesNotMatch(routingHtml, /<details class="hdhive-routing-more"[^>]*\bopen\b/i);
  const foldedPart = routingHtml.slice(routingHtml.indexOf('<details class="hdhive-routing-more">'));
  assert.match(foldedPart, /更多未绑定网盘通道/);
  assert.match(foldedPart, /光鸭云盘/);
  assert.match(foldedPart, /123 云盘/);

  await ctx.hdhiveOpenDirPicker('115', 'movie');
  assert.equal(elements.get('hdhive-dir-picker-modal').classList.contains('hidden'), false);
  await ctx.hdhiveEnterDirPicker('dir-inbox', '收件箱');
  await ctx.hdhiveEnterDirPicker('dir-movies', '电影');
  assert.match(elements.get('hdhive-dir-picker-breadcrumbs').innerHTML, /收件箱/);
  assert.match(elements.get('hdhive-dir-picker-breadcrumbs').innerHTML, /电影/);

  ctx.hdhiveConfirmDirPicker();
  assert.equal(elements.get('hdhive-dir-picker-modal').classList.contains('hidden'), true);

  await ctx.hdhiveSaveStorageRouting();
  const putCall = calls.find(c => c.url === '/api/plugins/hdhive/storage-routing' && c.method === 'PUT');
  assert.ok(putCall);
  assert.equal(putCall.body.defaultDeliveryAction, 'save_inbox');
  assert.equal(putCall.body.channels['115'].movieDirId, 'dir-movies');
  assert.equal(putCall.body.channels['115'].movieDirName, '/收件箱/电影');
});

test('Module C: ED2K badge & 0-point file preview in hdhive.js and requests-admin.js', async () => {
  const { ctx, elements, calls, ensureEl } = loadHDHivePanelRuntime((url) => {
    if (url === '/api/plugins/hdhive/search') {
      return {
        status: 'success',
        items: [
          {
            slug: 'ed2k-item-1',
            title: 'Dune.2160p.ED2K',
            media_type: 'movie',
            tmdb_id: '693134',
            points_cost: 0,
            raw: { pan_type: 'ed2k', unlock_points: 0, effective_points: 0, unlock_points_known: true },
          },
        ],
      };
    }
    if (url === '/api/plugins/hdhive/preview-files') {
      return {
        status: 'success',
        matchedMissingCount: 1,
        files: [{ fileId: 'f1', name: 'Dune.2160p.mkv', size: 2147483648, episodes: ['S01E01'] }],
      };
    }
    return { status: 'success' };
  });

  elements.get('hdhive-search-query').value = '693134';
  await ctx.hdhiveSearchPreview();
  const resultsHtml = elements.get('hdhive-search-results').innerHTML;
  assert.match(resultsHtml, /ED2K/);
  assert.match(resultsHtml, /0 积分预览文件/);
  assert.match(resultsHtml, /解锁离线/);

  const previewBox = ensureEl('hdhive-preview-0');
  const previewBtn = createElementStub('btn-prev');
  previewBtn.dataset = { slug: 'ed2k-item-1', previewTarget: 'hdhive-preview-0' };
  await ctx.hdhivePreviewFiles(previewBtn);
  assert.ok(calls.some(c => c.url === '/api/plugins/hdhive/preview-files' && c.body.slug === 'ed2k-item-1'));
  assert.match(previewBox.innerHTML, /Dune\.2160p\.mkv/);
  assert.match(previewBox.innerHTML, /S01E01/);
  assert.match(previewBox.innerHTML, /2\.00 GB/);

  // Verify requests-admin.js + requests_admin.html expose ED2K & 0-point preview button
  const reqHtml = fs.readFileSync(REQUESTS_HTML, 'utf8');
  const reqJs = fs.readFileSync(REQUESTS_JS, 'utf8');
  assert.match(reqHtml, /previewHDHiveFiles\(res\)/);
  assert.match(reqHtml, /0 积分预览文件/);
  assert.match(reqJs, /\/api\/plugins\/hdhive\/preview-files/);
  assert.match(reqJs, /rawPan\.startsWith\('ed2k:'\)/);
  assert.match(reqJs, /if\s*\(\s*existing\s*&&\s*existing\.status\s*===\s*'loading'\s*\)\s*return;/);
});

test('PR #119 hardening: popup opener null, auth timer cleanup, routing error hides body, dir picker error preserves trail', async () => {
  let failDirParent = '';
  let failRouting = false;
  const { ctx, elements, calls, openedPopups, activeIntervals } = loadHDHivePanelRuntime((url, options) => {
    const method = (options.method || 'GET').toUpperCase();
    if (url.startsWith('/api/plugins/hdhive/dashboard')) {
      return {
        status: 'success',
        data: {
          account_source: 'fbz',
          fbz_slots_supported: true,
          fbz_slots: [{ id: 'slot-1', label: '主号', bound: false }],
          accounts: [],
          checkins: [],
          unlock_jobs: [],
          settings: { account_source: 'fbz', dry_run: false },
        },
      };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1/auth/start' && method === 'POST') {
      return { status: 'success', sessionId: 'sess-sec-1', authorizeUrl: 'https://re0.me/oauth?slot=1' };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1/auth/poll' && method === 'POST') {
      return { status: 'success', completed: true, bound: true, message: '绑定成功' };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1' && method === 'DELETE') {
      return { status: 'success', items: [] };
    }
    if (url === '/api/plugins/hdhive/storage-routing') {
      if (failRouting) {
        return { ok: false, status: 404, body: { status: 'error', message: 'not supported' } };
      }
      return {
        status: 'success',
        config: {
          defaultDeliveryAction: 'save_inbox',
          channels: {
            '115': { accountRefKind: 'v1', accountId: 'acc-115', accountProvider: 'cloud115', accountName: '主115' },
          },
        },
      };
    }
    if (url === '/api/plugins/hdhive/accounts') {
      return {
        status: 'success',
        items: [{ refKind: 'v1', id: 'acc-115', panType: '115', provider: 'cloud115', name: '主115', supportsTransfer: true }],
      };
    }
    if (url.startsWith('/api/plugins/hdhive/account-dirs')) {
      const parsed = new URL(url, 'http://localhost');
      const pid = parsed.searchParams.get('parent_id') || '';
      if (failDirParent && pid === failDirParent) {
        return { ok: false, status: 500, body: { status: 'error', message: 'dir load failed' } };
      }
      if (!pid) return { status: 'success', items: [{ id: 'dir-ok', name: '收件箱' }] };
      return { status: 'success', items: [{ id: 'dir-sub', name: '子目录' }] };
    }
    return { status: 'success' };
  });

  // 1. popup.opener is nulled and manual poll completion clears active interval
  await ctx.hdhiveStartFBZSlotAuth('slot-1');
  assert.equal(openedPopups[0].opener, null, 'popup.opener must be set to null before redirect');
  assert.equal(activeIntervals.size, 1, 'auth polling interval should be active');
  await ctx.hdhivePollFBZSlotAuth('slot-1', 'sess-sec-1');
  assert.equal(activeIntervals.size, 0, 'manual poll completion must clear polling interval');

  // 2. Deleting a slot also clears active auth polling interval
  await ctx.hdhiveStartFBZSlotAuth('slot-1');
  assert.equal(activeIntervals.size, 1);
  await ctx.hdhiveDeleteFBZSlot('slot-1');
  assert.equal(activeIntervals.size, 0, 'slot deletion must clear polling interval');

  // 3. hdhiveLoadStorageRouting error hides #hdhive-routing-body
  elements.get('hdhive-routing-body').classList.remove('hidden');
  failRouting = true;
  await ctx.hdhiveLoadStorageRouting(false);
  assert.equal(elements.get('hdhive-routing-body').classList.contains('hidden'), true, 'routing error must hide #hdhive-routing-body');
  assert.equal(elements.get('hdhive-routing-status').classList.contains('hidden'), false);

  // 4. Dir picker failed navigation does not pollute breadcrumbs / currentId
  failRouting = false;
  await ctx.hdhiveLoadStorageRouting(false);
  await ctx.hdhiveOpenDirPicker('115', 'movie');
  await ctx.hdhiveEnterDirPicker('dir-ok', '收件箱');
  failDirParent = 'dir-bad';
  await ctx.hdhiveEnterDirPicker('dir-bad', '失败目录');
  assert.doesNotMatch(elements.get('hdhive-dir-picker-breadcrumbs').innerHTML, /失败目录/);
  ctx.hdhiveConfirmDirPicker();
  await ctx.hdhiveSaveStorageRouting();
  const putCall = calls.filter(c => c.url === '/api/plugins/hdhive/storage-routing' && c.method === 'PUT').pop();
  assert.ok(putCall);
  assert.equal(putCall.body.channels['115'].movieDirId, 'dir-ok');
  assert.equal(putCall.body.channels['115'].movieDirName, '/收件箱');
});

test('HDHive settings simplify & Symedia removal: legacy symedia falls back to fbz, direct toggles exclusive cards, save strips symedia keys', async () => {
  const { ctx, elements, calls, fbzFieldEls, directFieldEls } = loadHDHivePanelRuntime((url, options) => {
    const method = (options.method || 'GET').toUpperCase();
    if (url.startsWith('/api/plugins/hdhive/dashboard')) {
      return {
        status: 'success',
        data: {
          account_source: 'fbz',
          accounts: [],
          checkins: [],
          unlock_jobs: [],
          settings: {
            account_source: 'symedia',
            unlock_limit_enabled: true,
            unlock_points_limit: 25,
            auto_checkin: true,
            unlock_rate_count: 2,
            unlock_rate_window_seconds: 180,
            dry_run: false,
          },
        },
      };
    }
    if (url === '/api/plugins/hdhive/storage-routing') {
      return { status: 'success', config: { defaultDeliveryAction: 'save_and_mount', channels: {} } };
    }
    if (url === '/api/plugins/hdhive/accounts') {
      return { status: 'success', items: [] };
    }
    if (url === '/api/plugins/hdhive/settings' && method === 'POST') {
      return { status: 'success', config: JSON.parse(options.body) };
    }
    return { status: 'success' };
  });

  await ctx.hdhiveLoadDashboard(false);
  await new Promise(r => setImmediate(r));
  // Legacy "symedia" falls back to "fbz"
  assert.equal(elements.get('hdhive-account-source').value, 'fbz');
  // In FBZ mode, FBZ fields are visible and direct-exclusive cards/chips are hidden
  assert.ok(fbzFieldEls.every(el => !el.classList.contains('hidden')), 'FBZ fields must be visible in fbz mode');
  assert.ok(directFieldEls.every(el => el.classList.contains('hidden')), 'Direct-only cards/chips must be hidden in fbz mode');
  assert.match(elements.get('hdhive-settings-source-chip').innerHTML, /FBZ 插件/);
  assert.match(elements.get('hdhive-settings-points-chip').innerHTML, /积分上限 25 分/);
  assert.match(elements.get('hdhive-settings-routing-chip').innerHTML, /转存并挂载/);

  // Saving in FBZ mode must never emit any symedia_* keys
  await ctx.hdhiveSaveSettings();
  const saveCall = calls.find(c => c.url === '/api/plugins/hdhive/settings' && c.method === 'POST');
  assert.ok(saveCall);
  assert.equal(saveCall.body.account_source, 'fbz');
  for (const key of Object.keys(saveCall.body)) {
    assert.ok(!key.toLowerCase().includes('symedia'), `save payload must not include ${key}`);
  }

  // Switching to direct mode shows direct-exclusive cards/chips and hides FBZ routing card/chip
  elements.get('hdhive-rate-window').value = '180';
  elements.get('hdhive-account-source').value = 'direct';
  ctx.hdhiveToggleSourceFields();
  assert.ok(directFieldEls.every(el => !el.classList.contains('hidden')), 'Direct-only cards/chips must be visible in direct mode');
  assert.ok(fbzFieldEls.every(el => el.classList.contains('hidden')), 'FBZ fields must be hidden in direct mode');
  assert.match(elements.get('hdhive-settings-source-chip').innerHTML, /直连 Open API/);
  assert.match(elements.get('hdhive-settings-auto-chip').innerHTML, /自动签到已开启/);
  assert.match(elements.get('hdhive-settings-rate-chip').innerHTML, /2 次\/3 分钟/);
});

test('HDHive embedded panel subscription-center source sync, zero backdrop-filter in hdhive.css, and closeHDHivePanel refresh callback', async () => {
  const hdhiveHtml = fs.readFileSync(path.join(ROOT, 'templates/plugin_panels/hdhive.html'), 'utf8');
  const hdhiveCss = fs.readFileSync(path.join(ROOT, 'static/css/plugin-panels/hdhive.css'), 'utf8');

  assert.match(hdhiveHtml, /id="hdhive-subcenter-card"/);
  assert.match(hdhiveHtml, /id="hdhive-sub-enabled"/);
  assert.match(hdhiveHtml, /id="hdhive-sub-priority"/);
  assert.match(hdhiveHtml, /id="hdhive-sub-save-btn"/);

  const activeBackdrop = [...hdhiveCss.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'hdhive.css must have zero active non-none backdrop-filter');

  let refreshArgs = [];
  const { ctx, elements, calls } = loadHDHivePanelRuntime((url, options) => {
    const method = (options.method || 'GET').toUpperCase();
    if (url === '/api/subscription-center/sources' && method === 'GET') {
      return { status: 'success', items: [{ key: 'hdhive', name: '影巢', enabled: false, priority: 35, legacy: true }] };
    }
    if (url === '/api/subscription-center/sources' && method === 'PUT') {
      return { status: 'success', items: [{ key: 'hdhive', name: '影巢', enabled: true, priority: 15, legacy: true }] };
    }
    return { status: 'success', data: {} };
  });

  ctx.SubscriptionCenter = {
    state: { rhDraftSelectedKeys: new Set(['sidhub']) },
    loadRHProviders(opts) {
      refreshArgs.push(opts);
      return Promise.resolve();
    },
  };

  await ctx.hdhiveLoadSubscriptionSource();
  assert.equal(elements.get('hdhive-sub-enabled').checked, false);
  assert.equal(elements.get('hdhive-sub-priority').value, '35');
  assert.equal(elements.get('hdhive-sub-enabled-badge').textContent, '已停用');

  elements.get('hdhive-sub-enabled').checked = true;
  elements.get('hdhive-sub-priority').value = '15';
  await ctx.hdhiveSaveSubscriptionSource();

  const putCall = calls.find(c => c.url === '/api/subscription-center/sources' && c.method === 'PUT');
  assert.deepEqual(putCall.body, { key: 'hdhive', enabled: true, priority: 15 });
  assert.equal(elements.get('hdhive-sub-enabled-badge').textContent, '已启用');
  assert.equal(ctx.SubscriptionCenter.state.rhDraftSelectedKeys.has('hdhive'), true);
  assert.equal(refreshArgs.length, 1);
  assert.equal(refreshArgs[0].preserveSelection, true);

  ctx.closeHDHivePanel();
  assert.equal(refreshArgs.length, 2);
  assert.equal(refreshArgs[1].preserveSelection, true);
});

test('PR #126 P2-1 regression: hdhiveLoadSubscriptionSource & hdhiveSaveSubscriptionSource lock controls and deduplicate concurrent saves', async () => {
  const makeDeferred = () => {
    let resolve;
    const promise = new Promise(res => { resolve = res; });
    return { promise, resolve };
  };

  let pendingGet = null;
  let pendingPut = null;
  let putCount = 0;

  const { ctx, elements } = loadHDHivePanelRuntime((url, options) => {
    const method = (options.method || 'GET').toUpperCase();
    if (url === '/api/subscription-center/sources' && method === 'GET') {
      pendingGet = makeDeferred();
      return pendingGet.promise;
    }
    if (url === '/api/subscription-center/sources' && method === 'PUT') {
      putCount += 1;
      pendingPut = makeDeferred();
      return pendingPut.promise;
    }
    return { status: 'success', data: {} };
  });

  const enabledEl = elements.get('hdhive-sub-enabled');
  const priorityEl = elements.get('hdhive-sub-priority');
  const saveBtn = elements.get('hdhive-sub-save-btn');

  // 1. Initial load disables all 3 controls and blocks premature save
  const loadPromise = ctx.hdhiveLoadSubscriptionSource();
  assert.equal(enabledEl.disabled, true);
  assert.equal(priorityEl.disabled, true);
  assert.equal(saveBtn.disabled, true);

  await ctx.hdhiveSaveSubscriptionSource();
  assert.equal(putCount, 0, 'save must be blocked while initial load is in flight');

  pendingGet.resolve({
    status: 'success',
    items: [{ key: 'hdhive', name: '影巢', enabled: true, priority: 25, legacy: true }],
  });
  await loadPromise;
  assert.equal(enabledEl.disabled, false);
  assert.equal(priorityEl.disabled, false);
  assert.equal(saveBtn.disabled, false);

  // 2. Concurrent saves send only ONE PUT and disable all 3 controls until completion
  enabledEl.checked = false;
  priorityEl.value = '40';
  const save1 = ctx.hdhiveSaveSubscriptionSource();
  const save2 = ctx.hdhiveSaveSubscriptionSource();

  assert.equal(putCount, 1, 'concurrent hdhiveSaveSubscriptionSource calls must emit only one PUT');
  assert.equal(enabledEl.disabled, true);
  assert.equal(priorityEl.disabled, true);
  assert.equal(saveBtn.disabled, true);

  pendingPut.resolve({
    status: 'success',
    items: [{ key: 'hdhive', name: '影巢', enabled: false, priority: 40, legacy: true }],
  });
  await Promise.all([save1, save2]);

  assert.equal(putCount, 1);
  assert.equal(enabledEl.disabled, false);
  assert.equal(priorityEl.disabled, false);
  assert.equal(saveBtn.disabled, false);
});
