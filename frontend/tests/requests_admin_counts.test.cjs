const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const templatePath = path.join(__dirname, '../templates/requests_admin.html');
const scriptPath = path.join(__dirname, '../static/js/requests-admin.js');

function loadAdminAppRuntime({ search = '', apiResponses = {} } = {}) {
  const code = fs.readFileSync(scriptPath, 'utf8');
  const listeners = new Map();
  const alpineFactories = new Map();
  const calls = [];

  const ctx = {
    console,
    URL,
    URLSearchParams,
    AbortController,
    AbortSignal,
    CustomEvent: class CustomEvent {
      constructor(type, init = {}) {
        this.type = type;
        this.detail = init.detail;
      }
    },
    setTimeout: () => 0,
    clearTimeout: () => {},
    requestAnimationFrame: () => 0,
    innerWidth: 1440,
    innerHeight: 900,
    location: {
      protocol: 'http:',
      hostname: 'localhost',
      port: '10307',
      pathname: '/requests_admin',
      search,
    },
    history: { replaceState() {} },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener() {},
    dispatchEvent() {},
    document: {
      visibilityState: 'visible',
      documentElement: { getAttribute: () => '1' },
      body: {
        classList: { add() {}, remove() {}, toggle() {} },
        appendChild() {},
      },
      addEventListener(type, fn) {
        if (!listeners.has(`doc:${type}`)) listeners.set(`doc:${type}`, []);
        listeners.get(`doc:${type}`).push(fn);
      },
      removeEventListener() {},
      getElementById: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    Alpine: {
      data(name, factory) {
        alpineFactories.set(name, factory);
      },
    },
    AppRuntime: {
      every() {},
      stopPoll() {},
    },
    ApiCache: {
      invalidate() {},
      async fetch(url) {
        calls.push({ kind: 'ApiCache.fetch', url });
        return { ok: true, json: async () => ({ status: 'success', data: {} }) };
      },
    },
    async fetch(url, options) {
      calls.push({ kind: 'fetch', url, options });
      if (typeof apiResponses === 'function') {
        const res = apiResponses(url, options);
        if (res && typeof res.status === 'number' && typeof res.json === 'function') return res;
        if (res) return { ok: true, status: 200, json: async () => res };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
    async apiJson(url) {
      calls.push({ kind: 'apiJson', url });
      if (typeof apiResponses === 'function') return apiResponses(url);
      return apiResponses[url] || { status: 'success', total: 0, counts: {}, data: [] };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(code, ctx);

  for (const fn of listeners.get('doc:alpine:init') || []) fn();
  const factory = alpineFactories.get('adminApp');
  assert.equal(typeof factory, 'function', 'adminApp Alpine factory must register');

  const app = factory({ isAdmin: true, canApproveRequests: true, canManageRequests: true });
  app.$nextTick = fn => fn();
  app.$watch = () => {};
  return { app, calls };
}

test('requests_admin.html binds KPI subtitle and filter pills to requestCounts.new and requestCounts.update', () => {
  const tpl = fs.readFileSync(templatePath, 'utf8');

  assert.match(
    tpl,
    /x-text="'求片 ' \+ \(requestCounts\.new \|\| 0\) \+ ' · 追新 ' \+ \(requestCounts\.update \|\| 0\)"/,
    'KPI card 1 subtitle must bind requestCounts.new and requestCounts.update'
  );
  assert.match(
    tpl,
    /@click="setRequestFilter\('new'\)"[\s\S]*?<span>求片<\/span>[\s\S]*?x-text="requestCounts\.new \|\| 0"/,
    '求片 filter pill must bind requestCounts.new'
  );
  assert.match(
    tpl,
    /@click="setRequestFilter\('update'\)"[\s\S]*?<span>追新<\/span>[\s\S]*?x-text="requestCounts\.update \|\| 0"/,
    '追新 filter pill must bind requestCounts.update'
  );
  assert.match(
    tpl,
    /src="\/static\/js\/requests-admin\.js\?v=\{\{ asset_version \}\}-20261231-fbz0270-unified1"/,
    'requests-admin.js cache-busting query must be updated'
  );
});

test('adminApp renders non-zero 求片/追新 KPI subtitle and filter pill counts when 待审批 is 0', async () => {
  const countsPayload = {
    all: 376,
    new: 320,
    update: 56,
    overdue: 13,
    '0': 0,
    '1': 13,
    '2': 353,
    '3': 8,
    '4': 0,
    '7': 0,
    '8': 2,
  };
  const { app, calls } = loadAdminAppRuntime({
    apiResponses(url) {
      const parsed = new URL(url, 'http://localhost');
      const statusFilter = parsed.searchParams.get('status_filter');
      if (statusFilter === 'update') {
        return {
          status: 'success',
          total: 56,
          counts: countsPayload,
          data: [{ tmdb_id: 2001, season: 1, title: '测试剧集A', request_type: 'update', status: 2 }],
        };
      }
      if (statusFilter === 'new') {
        return {
          status: 'success',
          total: 320,
          counts: countsPayload,
          data: [{ tmdb_id: 2002, season: 0, title: '测试电影B', request_type: 'new', status: 2 }],
        };
      }
      return {
        status: 'success',
        total: 376,
        counts: countsPayload,
        data: [
          { tmdb_id: 2001, season: 1, title: '测试剧集A', request_type: 'update', status: 2 },
          { tmdb_id: 2002, season: 0, title: '测试电影B', request_type: 'new', status: 2 },
        ],
      };
    },
  });

  // Initial default counts object includes status '8' alongside all/new/update.
  assert.equal(app.requestCounts['8'], 0);

  await app.loadData();

  const requestCounts = app.requestCounts;
  const kpiTotal = requestCounts.all || 0;
  const kpiSubtitle = '求片 ' + (requestCounts.new || 0) + ' · 追新 ' + (requestCounts.update || 0);
  const newPillCount = requestCounts.new || 0;
  const updatePillCount = requestCounts.update || 0;

  assert.equal(kpiTotal, 376);
  assert.equal(kpiSubtitle, '求片 320 · 追新 56');
  assert.equal(newPillCount, 320);
  assert.equal(updatePillCount, 56);
  assert.equal(requestCounts['0'], 0);
  assert.equal(requestCounts['8'], 2);

  // Clicking 追新 and 求片 pills preserves counts and fetches matching totals.
  app.setRequestFilter('update');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(app.filterStatus, 'update');
  assert.equal(app.requestTotal, 56);
  assert.equal(app.requestCounts.update, 56);
  assert.equal(app.requestCounts.new, 320);

  app.setRequestFilter('new');
  await new Promise(resolve => setImmediate(resolve));
  assert.equal(app.filterStatus, 'new');
  assert.equal(app.requestTotal, 320);
  assert.equal(app.requestCounts.new, 320);
  assert.equal(app.requestCounts.update, 56);

  const reqUrls = calls.filter(c => c.kind === 'apiJson').map(c => c.url);
  assert.ok(reqUrls.some(u => u.includes('status_filter=update')), 'must request status_filter=update');
  assert.ok(reqUrls.some(u => u.includes('status_filter=new')), 'must request status_filter=new');
});

test('adminApp init parses numeric and type URL filter params with strict-equality compatible types', () => {
  const { app: appNum } = loadAdminAppRuntime({ search: '?filter=8' });
  appNum.init();
  assert.strictEqual(appNum.filterStatus, 8);

  const { app: appUpdate } = loadAdminAppRuntime({ search: '?filter=update' });
  appUpdate.init();
  assert.strictEqual(appUpdate.filterStatus, 'update');
});

test('multi-source modal preserves HDHive provider for 115/magnet/ed2k/123 and submits HDHive 115 unlock', async () => {
  const posted = [];
  const { app } = loadAdminAppRuntime({
    apiResponses(url, options) {
      if (url === '/api/manage/requests/resources/search') {
        return {
          status: 'success',
          provider_counts: { hdhive: 3, hhkan: 1 },
          provider_reasons: {},
          data: [
            {
              provider: 'hdhive',
              slug: 'hdhive-115-slug',
              title: '搏击俱乐部 4K Remux',
              pan_type: '115',
              pan_label: '115网盘',
              share_size: '58.2 GB',
              unlock_points: 5,
              is_unlocked: false,
              validate_status: 'valid',
              sharer: { username: 'cinema_master' },
              video_resolution: ['2160p'],
              source: ['REMUX'],
            },
            {
              provider: 'hdhive',
              slug: 'hdhive-mag-slug',
              title: '搏击俱乐部 Magnet',
              pan_type: 'magnet',
              pan_label: '磁力链接',
              share_size: null,
              unlock_points: 0,
              is_unlocked: false,
              validate_status: 'valid',
            },
            {
              provider: 'hdhive',
              slug: 'hdhive-123-slug',
              title: '搏击俱乐部 123',
              pan_type: '123',
              pan_label: '123云盘',
              share_size: '12 GB',
              unlock_points: 0,
              is_unlocked: true,
              validate_status: 'valid',
            },
            {
              provider: 'hhkan',
              slug: 'hhkan:1:0',
              magnet_id: 'mid-1',
              title: '搏击俱乐部 好好看磁力',
              pan_type: 'magnet',
              resource_kind: 'magnet',
              share_size: '8.5 GB',
              is_unlocked: true,
            },
          ],
        };
      }
      if (url === '/api/gaps/download_hdhive') {
        posted.push(JSON.parse(options.body));
        return {
          status: 'success',
          provider: 'hdhive',
          pan_type: '115',
          transferred: true,
          data: { status: 'transferred' },
          message: '影巢资源已解锁并转存至 115',
        };
      }
      return { status: 'success', data: [] };
    },
  });
  app.loadData = async () => {};

  const item = { tmdb_id: 550, season: 0, title: '搏击俱乐部', media_type: 'movie', status: 0 };
  await app.openHDHiveSearch(item);

  assert.equal(app.hdhiveModal.results.length, 4);

  const hd115 = app.hdhiveModal.results[0];
  assert.equal(hd115.provider, 'hdhive');
  assert.equal(hd115.source_badge, '影巢');
  assert.equal(hd115.pan_type, '115');
  assert.equal(hd115.pan_label, '115网盘');
  assert.equal(hd115.hdhive_info.uploader, 'cinema_master');

  // HDHive magnet item MUST keep provider='hdhive' and source_badge='影巢' (never mislabeled as 好好看).
  const hdMag = app.hdhiveModal.results[1];
  assert.equal(hdMag.provider, 'hdhive');
  assert.equal(hdMag.source_badge, '影巢');
  assert.equal(hdMag.pan_type, 'magnet');
  assert.equal(hdMag.ui_size, '未知大小');

  // HDHive 123pan item preserves pan_type='123' and pan_label='123云盘'.
  const hd123 = app.hdhiveModal.results[2];
  assert.equal(hd123.provider, 'hdhive');
  assert.equal(hd123.pan_type, '123');
  assert.equal(hd123.pan_label, '123云盘');

  // HHKan item keeps source_badge='好好看'.
  const hhItem = app.hdhiveModal.results[3];
  assert.equal(hhItem.provider, 'hhkan');
  assert.equal(hhItem.source_badge, '好好看');

  // Submit selected HDHive 115 item and verify payload + success state.
  app.hdhiveModal.selectedItems = [0];
  await app.unlockAndTransferHDHive();

  assert.equal(posted.length, 1);
  assert.equal(posted[0].source, 'hdhive');
  assert.equal(posted[0].slug, 'hdhive-115-slug');
  assert.equal(posted[0].pan_type, '115');
  assert.equal(posted[0].tmdb_id, 550);
  assert.equal(posted[0].media_type, 'movie');
  assert.equal(app.hdhiveResourceState(hd115).status, 'success');
});
