const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const HDHIVE_JS = path.join(ROOT, 'static/js/plugin-panels/hdhive.js');
const PLUGINS_HTML = path.join(ROOT, 'templates/plugins.html');
const PLUGIN_CENTER_JS = path.join(ROOT, 'static/js/plugin-center.js');
const SUBSCRIPTIONS_HTML = path.join(ROOT, 'templates/subscriptions.html');
const SUBSCRIPTIONS_JS = path.join(ROOT, 'static/js/subscriptions.js');

function createElementStub(id = '') {
  const classes = new Set();
  const childrenMap = new Map();
  return {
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
}

function loadHDHiveRuntime(fetchHandler) {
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
    'hdhive-search-results', 'hdhive-routing-status', 'hdhive-routing-mode-badge',
    'hdhive-routing-summary', 'hdhive-settings-source-chip', 'hdhive-settings-points-chip',
    'hdhive-settings-routing-chip', 'hdhive-settings-auto-chip', 'hdhive-settings-rate-chip',
    'hdhive-settings-source-badge', 'hdhive-save-settings-btn',
  ].forEach(ensureEl);

  const noticeEl = ensureEl('hdhive-panel-notice');
  noticeEl._setChild('[data-notice-icon]', createElementStub());
  noticeEl._setChild('[data-notice-title]', createElementStub());
  noticeEl._setChild('[data-notice-message]', createElementStub());

  const calls = [];
  const slotCards = new Map();

  const ctx = {
    console,
    URL,
    URLSearchParams,
    Date,
    Intl,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    Math,
    Set,
    CSS: { escape: s => String(s) },
    setTimeout: () => 1,
    clearTimeout: () => {},
    setInterval: () => 1,
    clearInterval: () => {},
    requestAnimationFrame: fn => fn(),
    cancelAnimationFrame: () => {},
    Element: function Element() {},
    PluginPanelLoader: { register() {} },
    showConfirm: async () => true,
    showToast: () => {},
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
      querySelectorAll() { return []; },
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
  return { ctx, elements, calls, slotCards };
}

function getBeijingToday() {
  const parts = new Intl.DateTimeFormat('en-CA', {
    timeZone: 'Asia/Shanghai',
    year: 'numeric',
    month: '2-digit',
    day: '2-digit',
  }).formatToParts(new Date());
  const get = t => parts.find(p => p.type === t)?.value;
  return `${get('year')}-${get('month')}-${get('day')}`;
}

test('renderSummary counts bound FBZ slots accurately and displays 已签 X/Y, 已签到, and 尚未签到', async () => {
  const today = getBeijingToday();
  let dashData;
  const { ctx, elements } = loadHDHiveRuntime((url) => {
    if (url.startsWith('/api/plugins/hdhive/dashboard')) {
      return { status: 'success', data: dashData };
    }
    return { status: 'success', config: { defaultDeliveryAction: 'save_inbox', channels: {} } };
  });

  // 1. Multiple bound slots (2 bound + 1 unbound): top account count = 2, today checkin = 已签 1/2
  dashData = {
    account_source: 'fbz',
    fbz_slots_supported: true,
    cms_account: { authorized: true, source: 'fbz', nickname: 'ikirito', checked_in_today: false },
    fbz_slots: [
      { id: 'slot-1', label: '主号', isPrimary: true, bound: true, checkedInToday: true },
      { id: 'slot-2', label: '小号', isPrimary: false, bound: true, checkedInToday: false },
      { id: 'slot-3', label: '未绑定', isPrimary: false, bound: false, checkedInToday: false },
    ],
    accounts: [],
    checkins: [],
    unlock_jobs: [],
    settings: { account_source: 'fbz' },
  };
  await ctx.hdhiveLoadDashboard(false);
  let summaryHtml = elements.get('hdhive-summary-cards').innerHTML;
  assert.match(summaryHtml, /账号[\s\S]*?>2<\/div>/);
  assert.match(summaryHtml, /今日签到[\s\S]*?>已签 1\/2<\/div>/);

  // 2. Synced today record for slot-2 lifts count to 已签 2/2
  dashData.checkins = [
    { id: 1, account_id: 'slot-2', checkin_date: today, status: 'already', trigger_type: 'fbz_sync' },
  ];
  await ctx.hdhiveLoadDashboard(false, true);
  summaryHtml = elements.get('hdhive-summary-cards').innerHTML;
  assert.match(summaryHtml, /今日签到[\s\S]*?>已签 2\/2<\/div>/);

  // 3. Single bound slot: unchecked -> 尚未签到, checked -> 已签到
  dashData.fbz_slots = [
    { id: 'slot-1', label: '主号', isPrimary: true, bound: true, checkedInToday: false },
  ];
  dashData.checkins = [];
  await ctx.hdhiveLoadDashboard(false, true);
  summaryHtml = elements.get('hdhive-summary-cards').innerHTML;
  assert.match(summaryHtml, /账号[\s\S]*?>1<\/div>/);
  assert.match(summaryHtml, /今日签到[\s\S]*?>尚未签到<\/div>/);

  dashData.fbz_slots[0].checkedInToday = true;
  await ctx.hdhiveLoadDashboard(false, true);
  summaryHtml = elements.get('hdhive-summary-cards').innerHTML;
  assert.match(summaryHtml, /今日签到[\s\S]*?>已签到<\/div>/);
});

test('renderCheckins formats fbz_sync as FBZ 同步, supports already badge, and formats timestamps in Asia/Shanghai', async () => {
  const { ctx, elements } = loadHDHiveRuntime((url) => {
    if (url.startsWith('/api/plugins/hdhive/dashboard')) {
      return {
        status: 'success',
        data: {
          account_source: 'fbz',
          fbz_slots_supported: true,
          fbz_slots: [],
          accounts: [],
          checkins: [
            {
              id: 101,
              account_id: 'slot-1',
              account_name: '默认主号 (ikirito)',
              checkin_date: '2026-12-31',
              trigger_type: 'fbz_sync',
              mode: 'gambler',
              points_delta: 12,
              status: 'already',
              message: '今日已签到',
              created_at: '2026-12-30T16:05:00Z', // 2026-12-31 00:05 Asia/Shanghai
            },
            {
              id: 102,
              account_id: 'slot-2',
              account_name: '副号 (bob)',
              checkin_date: '2026-12-31',
              trigger_type: 'fbz_sync',
              mode: 'gambler',
              points_delta: -5,
              status: 'success',
              message: '赌狗签到 -5',
              created_at: '2026-12-31T00:05:00Z', // 2026-12-31 08:05 Asia/Shanghai
            },
          ],
          unlock_jobs: [],
          settings: { account_source: 'fbz' },
        },
      };
    }
    return { status: 'success', config: { defaultDeliveryAction: 'save_inbox', channels: {} } };
  });

  await ctx.hdhiveLoadDashboard(false);
  const html = elements.get('hdhive-checkin-list').innerHTML;
  assert.match(html, /FBZ 同步/);
  assert.doesNotMatch(html, /fbz_sync/);
  assert.match(html, /已签到/);
  assert.match(html, /2026-12-31 00:05/);
  assert.match(html, /2026-12-31 08:05/);
  assert.match(html, /\+12 分/);
  assert.match(html, /-5 分/);
  assert.match(html, /默认主号 \(ikirito\)/);
});

test('renderCmsAccountCard defaults primary checkin button to primary FBZ slot gambler mode and renders synced strategy row', async () => {
  let slotConfig = {
    id: 'slot-1',
    label: '默认主号',
    isPrimary: true,
    bound: true,
    autoCheckinMode: 'gambler',
    checkinHour: 8,
    checkinMinute: 5,
    checkedInToday: true,
  };
  const { ctx, elements } = loadHDHiveRuntime((url) => {
    if (url.startsWith('/api/plugins/hdhive/dashboard')) {
      return {
        status: 'success',
        data: {
          account_source: 'fbz',
          fbz_slots_supported: true,
          cms_account: {
            authorized: true,
            source: 'fbz',
            nickname: 'ikirito',
            username: 'ikirito',
            checked_in_today: false,
          },
          fbz_slots: [slotConfig],
          accounts: [],
          checkins: [],
          unlock_jobs: [],
          settings: { account_source: 'fbz', checkin_mode: 'normal' },
        },
      };
    }
    return { status: 'success', config: { defaultDeliveryAction: 'save_inbox', channels: {} } };
  });

  await ctx.hdhiveLoadDashboard(false);
  let accountHtml = elements.get('hdhive-account-list').innerHTML;
  assert.match(accountHtml, /onclick="hdhiveCheckinAccount\('primary', 'gambler'\)"/);
  assert.match(accountHtml, /立即赌狗签到/);
  assert.match(accountHtml, /赌狗模式 · 08:05（与 FBZ 同步）/);

  // Normal mode
  slotConfig = { ...slotConfig, autoCheckinMode: 'normal', checkinHour: 0, checkinMinute: 15 };
  await ctx.hdhiveLoadDashboard(false, true);
  accountHtml = elements.get('hdhive-account-list').innerHTML;
  assert.match(accountHtml, /onclick="hdhiveCheckinAccount\('primary', 'normal'\)"/);
  assert.match(accountHtml, /立即签到/);
  assert.match(accountHtml, /普通签到 · 00:15（与 FBZ 同步）/);

  // Off mode
  slotConfig = { ...slotConfig, autoCheckinMode: 'off' };
  await ctx.hdhiveLoadDashboard(false, true);
  accountHtml = elements.get('hdhive-account-list').innerHTML;
  assert.match(accountHtml, /已关闭（与 FBZ 同步）/);
});

test('hdhiveSaveFBZSlotConfig and hdhiveCheckinAllFBZSlots refresh dashboard via hdhiveLoadDashboard(false, true)', async () => {
  const slots = [
    {
      id: 'slot-1',
      label: '主号',
      isPrimary: true,
      bound: true,
      autoCheckinMode: 'gambler',
      checkinHour: 8,
      checkinMinute: 5,
      notifyCheckin: true,
      checkedInToday: false,
    },
  ];
  const { ctx, calls, slotCards } = loadHDHiveRuntime((url, options) => {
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
          settings: { account_source: 'fbz' },
        },
      };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1' && method === 'PATCH') {
      return { status: 'success', items: slots };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/checkin-all' && method === 'POST') {
      return { status: 'success', checkedCount: 1, summary: '完成', items: slots };
    }
    if (url === '/api/plugins/hdhive/fbz-slots/slot-1/checkin' && method === 'POST') {
      return { status: 'success', message: '完成', data: { points_earned: 10 } };
    }
    return { status: 'success', config: { defaultDeliveryAction: 'save_inbox', channels: {} } };
  });

  await ctx.hdhiveLoadDashboard(false);
  const countQuietDashboardCalls = () => calls.filter(c => c.url === '/api/plugins/hdhive/dashboard?refresh=0').length;
  assert.equal(countQuietDashboardCalls(), 0);

  // 1. hdhiveSaveFBZSlotConfig triggers hdhiveLoadDashboard(false, true)
  const card = createElementStub('slot-card');
  const modeEl = createElementStub(); modeEl.value = 'gambler';
  const timeEl = createElementStub(); timeEl.value = '08:05';
  const prioEl = createElementStub(); prioEl.value = '1';
  const notifyEl = createElementStub(); notifyEl.checked = true;
  card._setChild('[data-slot-field="autoCheckinMode"]', modeEl);
  card._setChild('[data-slot-field="checkinTime"]', timeEl);
  card._setChild('[data-slot-field="priority"]', prioEl);
  card._setChild('[data-slot-field="notifyCheckin"]', notifyEl);
  slotCards.set('slot-1', card);
  await ctx.hdhiveSaveFBZSlotConfig('slot-1');
  assert.equal(countQuietDashboardCalls(), 1, 'hdhiveSaveFBZSlotConfig must call hdhiveLoadDashboard(false, true)');

  // 2. hdhiveCheckinAllFBZSlots triggers hdhiveLoadDashboard(false, true)
  await ctx.hdhiveCheckinAllFBZSlots();
  assert.equal(countQuietDashboardCalls(), 2, 'hdhiveCheckinAllFBZSlots must call hdhiveLoadDashboard(false, true)');

  // 3. hdhiveCheckinFBZSlot triggers hdhiveLoadDashboard(false, true)
  await ctx.hdhiveCheckinFBZSlot('slot-1', 'gambler');
  assert.equal(countQuietDashboardCalls(), 3, 'hdhiveCheckinFBZSlot must call hdhiveLoadDashboard(false, true)');
});

test('Cache-busting query tokens bumped and zero backdrop-filter or emoji in hdhive.js', () => {
  const hdhiveJs = fs.readFileSync(HDHIVE_JS, 'utf8');
  const pluginsHtml = fs.readFileSync(PLUGINS_HTML, 'utf8');
  const pluginCenterJs = fs.readFileSync(PLUGIN_CENTER_JS, 'utf8');
  const subsHtml = fs.readFileSync(SUBSCRIPTIONS_HTML, 'utf8');
  const subsJs = fs.readFileSync(SUBSCRIPTIONS_JS, 'utf8');

  assert.match(pluginsHtml, /plugin-center\.js\?v=\{\{ asset_version \}\}-cover-studio-v6-fbz0270-hdhive3-checkinsync1/);
  assert.match(pluginCenterJs, /PLUGIN_ASSET_VERSION.*cover-studio-v6-fbz0270-hdhive3-checkinsync1/);
  assert.match(subsHtml, /subscriptions\.js\?v=\{\{ asset_version \}\}-bento-v16-[^"]*checkinsync1/);
  assert.match(subsJs, /bento-v16-checkinsync1/);

  assert.doesNotMatch(hdhiveJs, /(?:-webkit-)?backdrop-filter\s*:/i);
  assert.doesNotMatch(hdhiveJs, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i);
  assert.doesNotMatch(hdhiveJs, /\p{Extended_Pictographic}/u, 'hdhive.js must not contain emoji characters');
});
