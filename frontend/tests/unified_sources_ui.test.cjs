const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const requestsHtmlPath = path.join(ROOT, 'templates/requests_admin.html');
const requestsJsPath = path.join(ROOT, 'static/js/requests-admin.js');
const refineHtmlPath = path.join(ROOT, 'templates/refine_items.html');
const gapsHtmlPath = path.join(ROOT, 'templates/gaps.html');
const gapsJsPath = path.join(ROOT, 'static/js/gaps.js');
const tailwindCssPath = path.join(ROOT, 'static/css/tailwind.min.css');

function loadRequestsAdminApp({ apiResponses } = {}) {
  const code = fs.readFileSync(requestsJsPath, 'utf8');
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
    location: { protocol: 'http:', hostname: 'localhost', port: '10307', pathname: '/requests_admin', search: '' },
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
      body: { classList: { add() {}, remove() {}, toggle() {} }, appendChild() {} },
      addEventListener(type, fn) {
        if (!listeners.has(`doc:${type}`)) listeners.set(`doc:${type}`, []);
        listeners.get(`doc:${type}`).push(fn);
      },
      removeEventListener() {},
      getElementById: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    Alpine: { data(name, factory) { alpineFactories.set(name, factory); } },
    AppRuntime: { every() {}, stopPoll() {} },
    ApiCache: { invalidate() {}, async fetch() { return { ok: true, json: async () => ({ status: 'success', data: {} }) }; } },
    async fetch(url, options) {
      calls.push({ url, options });
      if (typeof apiResponses === 'function') {
        const res = apiResponses(url, options);
        if (res) return { ok: true, status: 200, json: async () => res };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) };
    },
    async apiJson() { return { status: 'success', total: 0, counts: {}, data: [] }; },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(code, ctx);
  for (const fn of listeners.get('doc:alpine:init') || []) fn();
  const app = alpineFactories.get('adminApp')({ isAdmin: true, canApproveRequests: true, canManageRequests: true });
  app.$nextTick = fn => fn();
  app.$watch = () => {};
  app.loadData = async () => {};
  return { app, calls };
}

function loadGapsJsManager({ fetchImpl } = {}) {
  const code = fs.readFileSync(gapsJsPath, 'utf8');
  const listeners = new Map();
  const alpineFactories = new Map();
  const calls = [];

  const ctx = {
    console,
    ColorThief: class ColorThief { getColor() { return [0, 0, 0]; } },
    setTimeout: () => 0,
    clearTimeout: () => {},
    localStorage: { getItem: () => null, setItem() {} },
    document: {
      hidden: false,
      documentElement: { classList: { contains: () => false } },
      getElementById: () => null,
      addEventListener(type, fn) {
        if (!listeners.has(`doc:${type}`)) listeners.set(`doc:${type}`, []);
        listeners.get(`doc:${type}`).push(fn);
      },
    },
    Alpine: { data(name, factory) { alpineFactories.set(name, factory); } },
    AppRuntime: { every() { return () => {}; } },
    async fetch(url, options) {
      calls.push({ url, options });
      if (typeof fetchImpl === 'function') {
        const res = await fetchImpl(url, options);
        if (res && typeof res.json === 'function') return res;
        if (res) return { ok: true, status: 200, json: async () => res };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(code, ctx);
  for (const fn of listeners.get('doc:alpine:init') || []) fn();
  const mgr = alpineFactories.get('gapManager')();
  mgr.$watch = () => {};
  return { mgr, calls };
}

test('requests_admin dynamically renders enabled subscription-center tabs and submits resourcehub site sources', async () => {
  const html = fs.readFileSync(requestsHtmlPath, 'utf8');
  const js = fs.readFileSync(requestsJsPath, 'utf8');

  assert.doesNotMatch(html, /四大来源/, 'requests_admin.html must not hardcode 四大来源');
  assert.doesNotMatch(html, /正在并发检索影巢、爱影、好好看、TG 频道资源/);
  assert.match(html, /订阅中心暂未开启任何资源源/);
  assert.match(html, /已开启的订阅源均未检索到匹配资源/);
  assert.match(html, /正在并发检索订阅中心已开启的资源源/);
  assert.doesNotMatch(js, /providers:\s*\[\s*'hdhive',\s*'aiying',\s*'hhkan',\s*'tg_monitor'\s*\]/);

  const postedDownloads = [];
  let searchBody = null;
  const { app } = loadRequestsAdminApp({
    apiResponses(url, options) {
      if (url === '/api/manage/requests/resources/search') {
        searchBody = JSON.parse(options.body);
        return {
          status: 'success',
          attempted_providers: ['hdhive', 'sidhub', 'mikan', 'custom_future'],
          provider_labels: { hdhive: '影巢', sidhub: 'SidHub', mikan: '蜜柑计划', custom_future: '未来新站' },
          provider_counts: { hdhive: 0, sidhub: 1, mikan: 1, custom_future: 0 },
          provider_reasons: { hdhive: 'no_match', custom_future: 'blocked' },
          data: [
            {
              provider: 'sidhub',
              provider_label: 'SidHub',
              slug: 'sidhub:100',
              title: '三体 4K HDR',
              pan_type: '115',
              share_url: 'https://115.com/s/test115',
              passcode: '1234',
              locked: true,
              unlock_points: 2,
              unlock_meta: { item_id: '100' },
              detail_url: 'https://sidhub.example/item/100',
              share_size: '40 GB',
            },
            {
              provider: 'mikan',
              provider_label: '蜜柑计划',
              slug: 'mikan:200',
              title: '三体 1080p',
              pan_type: 'magnet',
              magnet: 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567',
              detail_url: 'https://mikan.example/200',
              share_size: '12 GB',
            },
          ],
        };
      }
      if (url === '/api/gaps/download_hdhive') {
        postedDownloads.push(JSON.parse(options.body));
        return { status: 'success', provider: 'sidhub', provider_label: 'SidHub', transferred: true, message: 'SidHub 资源已提交 115' };
      }
      return { status: 'success', data: [] };
    },
  });

  await app.openHDHiveSearch({ tmdb_id: 108545, season: 1, title: '三体', media_type: 'tv', status: 0 });
  assert.equal(searchBody.mode, 'all');
  assert.equal(searchBody.providers, undefined, 'must not hardcode 4 providers in search request');

  const tabs = app.hdhiveProviderTabs();
  assert.deepEqual(Array.from(tabs, t => t.key), ['hdhive', 'sidhub', 'mikan', 'custom_future']);
  assert.deepEqual(Array.from(tabs, t => t.label), ['影巢', 'SidHub', '蜜柑计划', '未来新站']);
  assert.equal(tabs.some(t => t.key === 'aiying'), false, 'disabled aiying must not appear');
  assert.equal(tabs[3].shortReason, '站点拦截');

  app.hdhiveModal.selectedItems = [0];
  await app.unlockAndTransferHDHive();
  assert.equal(postedDownloads.length, 1);
  assert.equal(postedDownloads[0].source, 'sidhub');
  assert.equal(postedDownloads[0].locked, true);
  assert.deepEqual(JSON.parse(JSON.stringify(postedDownloads[0].unlock_meta)), { item_id: '100' });
  assert.equal(postedDownloads[0].detail_url, 'https://sidhub.example/item/100');
  assert.equal(app.hdhiveResourceState(app.hdhiveModal.results[0]).status, 'success');
});

test('refine_items.html uses dynamic multi-source tabs, removes 四源搜片, and forwards unlock metadata', () => {
  const html = fs.readFileSync(refineHtmlPath, 'utf8');

  assert.doesNotMatch(html, /四源搜片/, 'refine_items.html must not contain 四源搜片');
  assert.doesNotMatch(html, /四源搜索/, 'refine_items.html must not contain 四源搜索');
  assert.doesNotMatch(html, /四源并发/, 'refine_items.html must not contain 四源并发');
  assert.doesNotMatch(html, /四源均未找到/, 'refine_items.html must not contain 四源均未找到');
  assert.doesNotMatch(html, /const provKeys = \['hdhive', 'aiying', 'hhkan', 'tg_monitor'\]/, 'refine_items.html must not hardcode 4 provider tabs');
  assert.match(html, /多源搜片/);
  assert.match(html, /_attemptedProviders/);
  assert.match(html, /_providerLabels/);
  assert.match(html, /unlock_meta:\s*d\.unlockMeta/);
  assert.match(html, /detail_url:\s*d\.detailUrl/);
  assert.match(html, /locked:\s*Boolean\(d\.locked\)/);
});

test('gaps.html and gaps.js support dynamic multi-source search, keep modal open on 0 results, and forward full transfer payload', async () => {
  const gapsHtml = fs.readFileSync(gapsHtmlPath, 'utf8');
  assert.match(gapsHtml, /订阅中心多源搜索/);
  assert.match(gapsHtml, /selectResolverSource\('mp'\)/, 'MoviePilot search button must be preserved');
  assert.match(gapsHtml, /resolverProviderTabs\(\)/);
  assert.match(gapsHtml, /filteredResolverResults\(\)/);
  assert.match(gapsHtml, /订阅中心暂未开启任何资源源/);
  assert.match(gapsHtml, /已开启的订阅源均未检索到匹配资源/);
  assert.match(gapsHtml, /sendToUnifiedSource/);

  // Runtime test on gaps.js: 0 results MUST keep resolver modal open with dynamic provider tabs.
  const { mgr: zeroMgr } = loadGapsJsManager({
    fetchImpl(url) {
      if (url === '/api/gaps/search_hdhive') {
        return {
          status: 'success',
          attempted_providers: ['sidhub', 'mikan'],
          provider_labels: { sidhub: 'SidHub', mikan: '蜜柑计划' },
          provider_counts: { sidhub: 0, mikan: 0 },
          provider_reasons: { sidhub: 'no_match', mikan: 'timeout' },
          data: [],
        };
      }
      return { status: 'success', data: [] };
    },
  });
  zeroMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], type: 'single' };
  await zeroMgr.doHDHiveSearch();
  assert.equal(zeroMgr.resolver.open, true, 'gaps.js must NOT force-close resolver modal on 0 results');
  const zeroTabs = zeroMgr.resolverProviderTabs();
  assert.deepEqual(Array.from(zeroTabs, t => t.key), ['sidhub', 'mikan']);
  assert.equal(zeroTabs[0].shortReason, '无匹配');
  assert.equal(zeroTabs[1].shortReason, '超时');

  // Runtime test on gaps.js: multi-source submit forwards source/share_url/magnet/locked/unlock_meta/detail_url/pan_type/tmdb_id/season.
  const gapDownloads = [];
  const { mgr: hitMgr } = loadGapsJsManager({
    fetchImpl(url, options) {
      if (url === '/api/gaps/search_hdhive') {
        return {
          status: 'success',
          attempted_providers: ['mikan'],
          provider_labels: { mikan: '蜜柑计划' },
          provider_counts: { mikan: 1 },
          provider_reasons: {},
          data: [
            {
              provider: 'mikan',
              provider_label: '蜜柑计划',
              slug: 'mikan:ep1',
              title: '三体 S01E01',
              magnet: 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567',
              pan_type: 'magnet',
              locked: false,
              detail_url: 'https://mikan.example/ep1',
            },
          ],
        };
      }
      if (url === '/api/gaps/download_hdhive') {
        gapDownloads.push(JSON.parse(options.body));
        return { status: 'success', provider: 'mikan', message: '已提交 115 离线' };
      }
      return { status: 'success', data: [] };
    },
  });
  hitMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], type: 'single' };
  await hitMgr.doHDHiveSearch();
  await hitMgr.sendToHDHive();
  assert.equal(gapDownloads.length, 1);
  assert.equal(gapDownloads[0].source, 'mikan');
  assert.equal(gapDownloads[0].magnet, 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567');
  assert.equal(gapDownloads[0].detail_url, 'https://mikan.example/ep1');
  assert.equal(gapDownloads[0].tmdb_id, 108545);
  assert.equal(gapDownloads[0].season, 1);
});

test('Zero active backdrop-filter and all introduced Tailwind utility classes exist in tailwind.min.css', () => {
  const files = [requestsHtmlPath, requestsJsPath, refineHtmlPath, gapsHtmlPath, gapsJsPath];
  for (const fp of files) {
    const src = fs.readFileSync(fp, 'utf8');
    assert.doesNotMatch(src, /\bbackdrop-blur(?:-sm|-md|-lg|-xl|-2xl|-3xl)?\b/, `${path.basename(fp)} must not use backdrop-blur`);
    assert.doesNotMatch(src, /backdrop-filter\s*:\s*(?!none\b)/i, `${path.basename(fp)} must not add active backdrop-filter`);
  }

  const tw = fs.readFileSync(tailwindCssPath, 'utf8');
  const introducedClasses = [
    'bg-gray-100', 'text-gray-700', 'text-gray-500', 'text-gray-400',
    'rounded-lg', 'rounded-xl', 'px-2.5', 'py-1', 'gap-1.5', 'gap-2',
    'flex-wrap', 'opacity-60', 'opacity-75', 'font-mono', 'font-bold', 'text-xs',
  ];
  for (const cls of introducedClasses) {
    const escaped = cls.replace(/[.:/[\]]/g, '\\$&');
    assert.ok(tw.includes('.' + escaped), `Tailwind utility .${cls} must exist in tailwind.min.css`);
  }
});

function loadGapsHtmlManager({ fetchImpl } = {}) {
  const html = fs.readFileSync(gapsHtmlPath, 'utf8');
  const scriptMatch = html.match(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(scriptMatch, 'gaps.html must contain inline script');
  const listeners = new Map();
  const alpineFactories = new Map();
  const ctx = {
    console,
    ColorThief: class ColorThief { getColor() { return [0, 0, 0]; } },
    officialGapGroups: () => ({}),
    gapsQuickImport: () => ({}),
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    navigator: { clipboard: { writeText: async () => {} } },
    document: {
      hidden: false,
      documentElement: { classList: { contains: () => false } },
      body: { classList: { add() {}, remove() {}, toggle() {} } },
      getElementById: () => null,
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener(type, fn) {
        if (!listeners.has(`doc:${type}`)) listeners.set(`doc:${type}`, []);
        listeners.get(`doc:${type}`).push(fn);
      },
    },
    Alpine: { data(name, factory) { alpineFactories.set(name, factory); } },
    AppRuntime: { every() { return () => {}; } },
    async fetch(url, options) {
      if (typeof fetchImpl === 'function') {
        const res = await fetchImpl(url, options);
        if (res && typeof res.json === 'function') return res;
        if (res) return { ok: true, status: 200, json: async () => res };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(scriptMatch[1], ctx);
  for (const fn of listeners.get('doc:alpine:init') || []) fn();
  const mgr = alpineFactories.get('gapManager')();
  mgr.$watch = () => {};
  return mgr;
}

function loadRefineHtmlRuntime() {
  const html = fs.readFileSync(refineHtmlPath, 'utf8');
  const scripts = [...html.matchAll(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/gi)].map(m => m[1]);
  assert.ok(scripts.length >= 2, 'refine_items.html must contain inline scripts');
  const elements = new Map();
  const getEl = (id) => {
    if (!elements.has(id)) {
      elements.set(id, {
        id,
        innerHTML: '',
        textContent: '',
        className: '',
        value: 'quality',
        disabled: false,
        dataset: {},
        classList: { add() {}, remove() {}, toggle() {} },
      });
    }
    return elements.get(id);
  };
  const ctx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    localStorage: { getItem: () => null, setItem() {} },
    escapeHtml(str) {
      return String(str ?? '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
    },
    showToast() {},
    document: {
      addEventListener() {},
      getElementById: (id) => getEl(id),
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    addEventListener() {},
    innerWidth: 1440,
    innerHeight: 900,
    location: { search: '' },
    ScanManager: { init() {} },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(scripts[1], ctx);
  return { ctx, getEl };
}

test('gaps.html, gaps.js, and requests-admin.js classify magnet vs ed2k without cross-contamination', async () => {
  const sampleItems = [
    {
      provider: 'hhkan',
      provider_label: '好好看',
      slug: 'hhkan:ed2k-1',
      title: '三体 S01E01 ED2K',
      magnet: 'ed2k://|file|Three.Body.S01E01.mkv|1000|0123456789ABCDEF0123456789ABCDEF|/',
    },
    {
      provider: 'mikan',
      provider_label: '蜜柑计划',
      slug: 'mikan:ed2k-2',
      title: '三体 S01E02 ED2K',
      pan_type: 'ed2k',
      magnet: 'ed2k://|file|Three.Body.S01E02.mkv|1000|ABCDEF0123456789ABCDEF0123456789|/',
    },
    {
      provider: 'mikan',
      provider_label: '蜜柑计划',
      slug: 'mikan:mag-1',
      title: '三体 S01E03 Magnet',
      magnet: 'magnet:?xt=urn:btih:0123456789abcdef0123456789abcdef01234567',
    },
  ];

  // 1. gaps.html
  const htmlMgr = loadGapsHtmlManager({
    fetchImpl(url) {
      if (url === '/api/gaps/search_hdhive') {
        return {
          status: 'success',
          attempted_providers: ['hhkan', 'mikan'],
          provider_labels: { hhkan: '好好看', mikan: '蜜柑计划' },
          provider_counts: { hhkan: 1, mikan: 2 },
          provider_reasons: {},
          data: sampleItems,
        };
      }
      return { status: 'success', data: [] };
    },
  });
  htmlMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], targets: [], type: 'single', mediaType: 'tv' };
  await htmlMgr.doHDHiveSearch();
  assert.equal(htmlMgr.resolver.results[0].pan_type, 'ed2k');
  assert.equal(htmlMgr.resolver.results[0].is_ed2k, true);
  assert.equal(htmlMgr.resolver.results[1].pan_type, 'ed2k');
  assert.equal(htmlMgr.resolver.results[2].pan_type, 'magnet');
  assert.equal(htmlMgr.resolver.results[2].is_ed2k, false);

  // 2. gaps.js
  const { mgr: jsMgr } = loadGapsJsManager({
    fetchImpl(url) {
      if (url === '/api/gaps/search_hdhive') {
        return {
          status: 'success',
          attempted_providers: ['hhkan', 'mikan'],
          provider_labels: { hhkan: '好好看', mikan: '蜜柑计划' },
          provider_counts: { hhkan: 1, mikan: 2 },
          provider_reasons: {},
          data: sampleItems,
        };
      }
      return { status: 'success', data: [] };
    },
  });
  jsMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], type: 'single' };
  await jsMgr.doHDHiveSearch();
  assert.equal(jsMgr.resolver.results[0].pan_type, 'ed2k');
  assert.equal(jsMgr.resolver.results[1].pan_type, 'ed2k');
  assert.equal(jsMgr.resolver.results[2].pan_type, 'magnet');

  // 3. requests-admin.js
  const { app } = loadRequestsAdminApp({
    apiResponses(url) {
      if (url === '/api/manage/requests/resources/search') {
        return {
          status: 'success',
          attempted_providers: ['hhkan', 'mikan'],
          provider_labels: { hhkan: '好好看', mikan: '蜜柑计划' },
          provider_counts: { hhkan: 1, mikan: 2 },
          provider_reasons: {},
          data: sampleItems,
        };
      }
      return { status: 'success', data: [] };
    },
  });
  await app.openHDHiveSearch({ tmdb_id: 108545, season: 1, title: '三体', media_type: 'tv', status: 0 });
  assert.equal(app.hdhiveModal.results[0].pan_type, 'ed2k');
  assert.equal(app.hdhiveModal.results[1].pan_type, 'ed2k');
  assert.equal(app.hdhiveModal.results[2].pan_type, 'magnet');
});

test('refine_items.html escapes prov.label/pm.label, uses dataset provider filter, and blocks javascript: URLs', () => {
  const { ctx, getEl } = loadRefineHtmlRuntime();
  vm.runInContext(`
    _attemptedProviders = ["bad'key"];
    _providerLabels = { "bad'key": '<img src=x onerror=alert(1)>' };
    _allResults = [
      {
        provider: "bad'key",
        provider_label: '<img src=x onerror=alert(1)>',
        pan_type: '<svg onload=alert(2)>',
        title: '三体 4K',
        page_url: 'javascript:alert(3)',
        detail_url: 'javascript:alert(4)',
      },
      {
        provider: 'sidhub',
        provider_label: 'SidHub',
        pan_type: '115',
        title: '三体 4K Safe',
        page_url: 'https://sidhub.example/item/1',
        detail_url: 'https://sidhub.example/item/1',
      }
    ];
    renderSearchResults();
  `, ctx);

  const rendered = getEl('searchResults').innerHTML;
  assert.doesNotMatch(rendered, /<img src=x onerror=alert\(1\)>/, 'prov.label must be HTML-escaped');
  assert.doesNotMatch(rendered, /<svg onload=alert\(2\)>/, 'pm.label must be HTML-escaped');
  assert.match(rendered, /&lt;img src=x onerror=alert\(1\)&gt;/);
  assert.match(rendered, /data-provider="bad&#39;key"\s+onclick="setProviderFilter\(this\.dataset\.provider\)"/);
  assert.doesNotMatch(rendered, /javascript:alert/i, 'javascript: URLs must be blocked');
  assert.match(rendered, /href="https:\/\/sidhub\.example\/item\/1"[^>]*rel="noopener noreferrer"/);
  assert.equal(ctx.window._resultData[0].detailUrl, '');
  assert.equal(ctx.window._resultData[0].pageUrl, '');
});

test('gaps.js records resolver.searchError on API error, non-OK HTTP status, and network exception', async () => {
  // 1. status !== 'success'
  const { mgr: errMgr } = loadGapsJsManager({
    fetchImpl() {
      return { status: 'error', message: '后端服务繁忙' };
    },
  });
  errMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], type: 'single' };
  await errMgr.doHDHiveSearch();
  assert.equal(errMgr.resolver.searchError, '后端服务繁忙');

  // 2. Non-OK HTTP status (e.g. 502) in both gaps.js and gaps.html
  const { mgr: httpErrJsMgr } = loadGapsJsManager({
    async fetchImpl() {
      return { ok: false, status: 503, json: async () => { throw new Error('invalid json'); } };
    },
  });
  httpErrJsMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], type: 'single' };
  await httpErrJsMgr.doHDHiveSearch();
  assert.match(httpErrJsMgr.resolver.searchError, /HTTP 503/);

  const htmlMgr = loadGapsHtmlManager({
    async fetchImpl() {
      return { ok: false, status: 502, json: async () => { throw new Error('invalid json'); } };
    },
  });
  htmlMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], targets: [], type: 'single', mediaType: 'tv' };
  await htmlMgr.doHDHiveSearch();
  assert.match(htmlMgr.resolver.searchError, /HTTP 502/);

  // 3. Network throw
  const { mgr: netMgr } = loadGapsJsManager({
    fetchImpl() {
      throw new Error('ECONNRESET');
    },
  });
  netMgr.pendingSearch = { series: { series_id: 's1', series_name: '三体', tmdb_id: 108545 }, season: 1, episodes: [1], type: 'single' };
  await netMgr.doHDHiveSearch();
  assert.match(netMgr.resolver.searchError, /ECONNRESET/);

  // 4. gaps.html template prioritizes resolver.searchError over "订阅中心暂未开启任何资源源"
  const gapsHtml = fs.readFileSync(gapsHtmlPath, 'utf8');
  assert.match(gapsHtml, /x-text="resolver\.searchError\s*\?\s*resolver\.searchError/);
});
