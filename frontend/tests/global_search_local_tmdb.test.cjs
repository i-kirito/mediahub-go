'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const JS_PATH = path.join(__dirname, '../static/js/global-search-local.js');
const CSS_PATH = path.join(__dirname, '../static/css/layout-extra.css');
const TEMPLATE_PATH = path.join(__dirname, '../templates/layout.html');

const GSL = require(JS_PATH);

function makeResponse(status, body) {
  return {
    ok: status >= 200 && status < 300,
    status,
    async json() {
      return body;
    },
    async text() {
      return JSON.stringify(body);
    },
  };
}

function createMiniDOMContainer() {
  const listeners = new Map();
  return {
    innerHTML: '',
    _gsLocalBound: false,
    addEventListener(type, fn) {
      listeners.set(type, fn);
    },
    listeners,
  };
}

test('isUnreleasedItem classifies future dates, empty dates, backend flags, and released dates accurately', () => {
  const today = '2026-12-31';
  assert.equal(GSL.isUnreleasedItem({ release_date: '2027-01-01' }, today), true);
  assert.equal(GSL.isUnreleasedItem({ release_date: '2029-12-21' }, today), true);
  assert.equal(GSL.isUnreleasedItem({ first_air_date: '2028-06-01' }, today), true);
  assert.equal(GSL.isUnreleasedItem({ release_date: '' }, today), true);
  assert.equal(GSL.isUnreleasedItem({}, today), true);
  assert.equal(GSL.isUnreleasedItem({ release_date: '2028' }, today), true);
  assert.equal(GSL.isUnreleasedItem({ release_date: '2024-01-01', is_unreleased: true }, today), true);

  assert.equal(GSL.isUnreleasedItem({ release_date: '2026-12-31' }, today), false);
  assert.equal(GSL.isUnreleasedItem({ release_date: '2024-03-01' }, today), false);
  assert.equal(GSL.isUnreleasedItem({ release_date: '2026' }, today), false);
});

test('dedupeTMDBAgainstLocal deduplicates by (media_type, tmdb_id), in_library flag, and title+year fallback while keeping unreleased items', () => {
  const today = '2026-12-31';
  const localItems = [
    { item_id: 'l-1', name: '沙丘', type: 'Movie', media_type: 'Movie', tmdb_id: 438631, year: '2021' },
    { item_id: 'l-2', name: '本地无TMDB片', type: 'Movie', media_type: 'Movie', tmdb_id: 0, year: '2023' },
  ];
  const tmdbItems = [
    // Duplicate of local movie by (movie, 438631) -> excluded
    { tmdb_id: 438631, media_type: 'movie', title: '沙丘', release_date: '2021-09-15' },
    // Same TMDB ID 438631 but TV series -> KEPT!
    { tmdb_id: 438631, media_type: 'tv', title: '沙丘衍生剧', release_date: '2027-05-01' },
    // Backend says already in library -> excluded
    { tmdb_id: 50001, media_type: 'movie', title: '沙丘2', release_date: '2024-03-01', in_library: true },
    // Matches local item without tmdb_id by normalized title + year -> excluded
    { tmdb_id: 50002, media_type: 'movie', title: '本地无TMDB片', release_date: '2023-08-08' },
    // Unreleased movie with empty release date -> KEPT as unreleased
    { tmdb_id: 50003, media_type: 'movie', title: '沙丘：救世主', release_date: '' },
    // Released movie not in library -> KEPT as not_in_library
    { tmdb_id: 50004, media_type: 'movie', title: '沙丘（1984）', release_date: '1984-12-14' },
    // Duplicate entry inside TMDB response -> excluded
    { tmdb_id: 50003, media_type: 'movie', title: '沙丘：救世主', release_date: '' },
    // Person entry -> excluded
    { tmdb_id: 50005, media_type: 'person', title: '维伦纽瓦' },
  ];

  const out = GSL.dedupeTMDBAgainstLocal(localItems, tmdbItems, today);
  assert.equal(out.length, 3);
  assert.deepEqual(
    out.map((x) => [x.media_type, x.tmdb_id, x.is_unreleased, x.availability_status]),
    [
      ['tv', 438631, true, 'unreleased'],
      ['movie', 50003, true, 'unreleased'],
      ['movie', 50004, false, 'not_in_library'],
    ]
  );
});

test('buildSubscriptionPayload aligns strictly with MediaHub POST /api/subscription-center/contents contract', () => {
  const unreleasedMovie = GSL.buildSubscriptionPayload({
    tmdb_id: 216527,
    media_type: 'movie',
    title: '阿凡达4',
    original_title: 'Avatar 4',
    release_date: '2029-12-21',
    poster_path: '/avatar4.jpg',
    overview: '未上映电影',
  });
  assert.deepEqual(unreleasedMovie, {
    title: '阿凡达4',
    original_title: 'Avatar 4',
    media_type: 'movie',
    tmdb_id: 216527,
    year: 2029,
    season: 0,
    poster_path: '/avatar4.jpg',
    overview: '未上映电影',
    source_tag: 'manual',
    status: 'active',
    enabled: true,
  });

  const emptyDateTV = GSL.buildSubscriptionPayload({
    tmdb_id: 777101,
    media_type: 'tv',
    title: '三体：黑暗森林',
    release_date: '',
  }, 2);
  assert.equal(emptyDateTV.year, 0);
  assert.equal(emptyDateTV.season, 2);
  assert.equal(emptyDateTV.media_type, 'tv');
  assert.equal(emptyDateTV.status, 'active');
  assert.equal(emptyDateTV.enabled, true);

  const defaultSeasonTV = GSL.buildSubscriptionPayload({
    tmdb_id: 777102,
    media_type: 'tv',
    title: '未定档剧集',
  });
  assert.equal(defaultSeasonTV.season, 1);
});

test('createController (admin): parallel local + TMDB + subscription dedup, inline subscribe to MediaHub subscription-center (never MoviePilot)', async () => {
  const apiCalls = [];
  const toasts = [];
  const container = createMiniDOMContainer();
  const loadingClasses = new Set(['hidden']);
  const loadingEl = {
    classList: {
      toggle(cls, force) {
        if (force) loadingClasses.add(cls);
        else loadingClasses.delete(cls);
      },
    },
  };

  let createdPayloads = [];
  const mockFetch = async (url, init = {}) => {
    const method = (init.method || 'GET').toUpperCase();
    apiCalls.push({ url, method, body: init.body || null });

    if (url.startsWith('/api/library/search?')) {
      return makeResponse(200, {
        status: 'success',
        data: [
          {
            item_id: 'emby-dune-1',
            name: '沙丘',
            type: 'Movie',
            media_type: 'Movie',
            tmdb_id: 438631,
            year: '2021',
            poster: '/api/proxy/image/emby-dune-1/primary',
            overview: '本地已入库',
          },
        ],
      });
    }
    if (url.startsWith('/api/requests/search?')) {
      return makeResponse(200, {
        status: 'success',
        data: [
          { tmdb_id: 438631, media_type: 'movie', title: '沙丘', release_date: '2021-09-15' },
          { tmdb_id: 9001, media_type: 'movie', title: '沙丘：救世主', release_date: '2027-12-18', poster_path: '/messiah.jpg', is_unreleased: true },
          { tmdb_id: 9002, media_type: 'tv', title: '沙丘：预言', release_date: '2024-11-17', poster_path: '/prophecy.jpg', is_unreleased: false },
          { tmdb_id: 9003, media_type: 'movie', title: '已订阅的旧片', release_date: '2020-01-01', is_unreleased: false },
        ],
      });
    }
    if (url.startsWith('/api/subscription-center/contents?') && method === 'GET') {
      return makeResponse(200, {
        status: 'success',
        total: 1,
        items: [
          { id: 10, media_type: 'movie', tmdb_id: 9003, season: 0, title: '已订阅的旧片', year: 2020 },
        ],
      });
    }
    if (url === '/api/subscription-center/contents' && method === 'POST') {
      const parsed = JSON.parse(init.body);
      createdPayloads.push(parsed);
      return makeResponse(201, {
        status: 'success',
        data: { id: 99, ...parsed },
      });
    }
    throw new Error(`unexpected fetch: ${method} ${url}`);
  };

  const ctrl = GSL.createController({
    fetch: mockFetch,
    canSubscribe: true,
    container,
    loadingEl,
    getTodayStr: () => '2026-12-31',
    notify: (kind, title, message) => toasts.push({ kind, title, message }),
  });

  await ctrl.search('沙丘');

  // Verify zero MoviePilot calls anywhere
  assert.equal(apiCalls.some((c) => /moviepilot|\/mp\//i.test(c.url)), false);
  assert.ok(apiCalls.some((c) => c.url.startsWith('/api/library/search?')));
  assert.ok(apiCalls.some((c) => c.url.startsWith('/api/requests/search?')));
  assert.ok(apiCalls.some((c) => c.url.startsWith('/api/subscription-center/contents?')));

  // Local group rendered with 沙丘; TMDB group excludes duplicate movie:438631 and keeps 9001, 9002, 9003
  assert.match(container.innerHTML, /data-gs-section="local"/);
  assert.match(container.innerHTML, /data-gs-section="tmdb"/);
  assert.doesNotMatch(container.innerHTML, /data-gs-tmdb-card="movie:438631"/);
  assert.match(container.innerHTML, /data-gs-tmdb-card="movie:9001"/);
  assert.match(container.innerHTML, /data-gs-status-badge="unreleased">未上映</);
  assert.match(container.innerHTML, /data-gs-status-badge="not_in_library">未入库</);
  assert.match(container.innerHTML, /data-gs-subscribed-badge="1">已订阅</);
  assert.match(container.innerHTML, /data-gs-season-select="tv:9002"/);

  // Simulate clicking subscribe on unreleased movie:9001
  const btnClasses = new Set();
  const createdBadges = [];
  const fakeBtn = {
    disabled: false,
    innerHTML: '',
    attrs: { 'data-gs-sub-btn': 'movie:9001', 'data-gs-season': '0' },
    getAttribute(k) { return this.attrs[k] || ''; },
    setAttribute(k, v) { this.attrs[k] = v; },
    removeAttribute(k) { delete this.attrs[k]; },
    classList: {
      add(c) { btnClasses.add(c); },
      remove(c) { btnClasses.delete(c); },
    },
    closest() {
      return {
        ownerDocument: {
          createElement() {
            return {
              className: '',
              textContent: '',
              attrs: {},
              setAttribute(k, v) { this.attrs[k] = v; },
            };
          },
        },
        querySelector(sel) {
          if (sel === '[data-gs-sub-btn]') return fakeBtn;
          if (sel === '[data-gs-badges]') {
            return {
              querySelector() { return null; },
              appendChild(el) { createdBadges.push(el); },
            };
          }
          return null;
        },
      };
    },
  };

  await ctrl.handleSubscribeClick(fakeBtn);

  assert.equal(createdPayloads.length, 1);
  assert.equal(createdPayloads[0].tmdb_id, 9001);
  assert.equal(createdPayloads[0].media_type, 'movie');
  assert.equal(createdPayloads[0].year, 2027);
  assert.equal(fakeBtn.disabled, true);
  assert.equal(btnClasses.has('is-subscribed'), true);
  assert.match(fakeBtn.innerHTML, /已订阅/);
  assert.equal(createdBadges.length, 1);
  assert.equal(createdBadges[0].textContent, '已订阅');
  assert.equal(toasts[0].kind, 'success');
});

test('createController (non-admin): strictly forbids subscription-center API calls and hides subscribe write button', async () => {
  const apiCalls = [];
  const container = createMiniDOMContainer();
  const mockFetch = async (url, init = {}) => {
    apiCalls.push({ url, method: (init.method || 'GET').toUpperCase() });
    if (url.startsWith('/api/library/search?')) {
      return makeResponse(200, { status: 'success', data: [] });
    }
    if (url.startsWith('/api/requests/search?')) {
      return makeResponse(200, {
        status: 'success',
        data: [
          { tmdb_id: 9101, media_type: 'movie', title: '未上映新片', release_date: '2028-02-01', is_unreleased: true },
        ],
      });
    }
    throw new Error(`non-admin should never call ${url}`);
  };

  const ctrl = GSL.createController({
    fetch: mockFetch,
    canSubscribe: false,
    container,
    getTodayStr: () => '2026-12-31',
  });

  await ctrl.search('新片');

  assert.equal(apiCalls.some((c) => c.url.includes('/api/subscription-center')), false);
  assert.doesNotMatch(container.innerHTML, /data-gs-sub-btn=/);
  assert.match(container.innerHTML, /data-gs-status-badge="unreleased">未上映</);
  assert.doesNotMatch(container.innerHTML, /href="\/request"/);
  assert.match(container.innerHTML, /仅管理员可订阅/);
});

test('createController handles TV season switching, 409 duplicate, and TMDB failure gracefully', async () => {
  const container = createMiniDOMContainer();
  const toasts = [];
  let postCount = 0;

  const mockFetch = async (url, init = {}) => {
    const method = (init.method || 'GET').toUpperCase();
    if (url.startsWith('/api/library/search?')) {
      return makeResponse(200, { status: 'success', data: [] });
    }
    if (url.startsWith('/api/requests/search?')) {
      if (url.includes('fail')) {
        return makeResponse(503, { status: 'error', message: 'tmdb offline' });
      }
      return makeResponse(200, {
        status: 'success',
        data: [
          { tmdb_id: 8001, media_type: 'tv', title: '三体', release_date: '', is_unreleased: true },
        ],
      });
    }
    if (url.startsWith('/api/subscription-center/contents?') && method === 'GET') {
      return makeResponse(200, {
        status: 'success',
        total: 1,
        items: [{ id: 1, media_type: 'tv', tmdb_id: 8001, season: 1, title: '三体' }],
      });
    }
    if (url === '/api/subscription-center/contents' && method === 'POST') {
      postCount += 1;
      return makeResponse(409, { status: 'error', error: 'duplicate', message: '已存在' });
    }
    throw new Error(`unexpected ${method} ${url}`);
  };

  const ctrl = GSL.createController({
    fetch: mockFetch,
    canSubscribe: true,
    container,
    getTodayStr: () => '2026-12-31',
    notify: (kind, title, message) => toasts.push({ kind, title, message }),
  });

  await ctrl.search('三体');
  assert.match(container.innerHTML, /已订阅 S1/);
  assert.match(container.innerHTML, /disabled aria-disabled="true"/);

  // Switch season selector from S1 -> S2 unlocks subscribe button
  const btnClasses = new Set(['is-subscribed']);
  const fakeBtn = {
    disabled: true,
    innerHTML: '已订阅',
    attrs: { 'data-gs-sub-btn': 'tv:8001', 'data-gs-season': '1' },
    getAttribute(k) { return this.attrs[k] || ''; },
    setAttribute(k, v) { this.attrs[k] = v; },
    removeAttribute(k) { delete this.attrs[k]; },
    classList: {
      add(c) { btnClasses.add(c); },
      remove(c) { btnClasses.delete(c); },
    },
    closest() { return fakeCard; },
  };
  const fakeSelect = {
    value: '2',
    options: [{ value: '1', textContent: '第 1 季 (已订)' }, { value: '2', textContent: '第 2 季' }],
    getAttribute(k) { return k === 'data-gs-season-select' ? 'tv:8001' : ''; },
    closest() { return fakeCard; },
  };
  const fakeBadge = { textContent: '已订阅 S1' };
  const fakeCard = {
    ownerDocument: { createElement() { return fakeBadge; } },
    querySelector(sel) {
      if (sel === '[data-gs-sub-btn]') return fakeBtn;
      if (sel === '[data-gs-season-select]') return fakeSelect;
      if (sel === '[data-gs-badges]') return { querySelector() { return fakeBadge; }, appendChild() {} };
      return null;
    },
  };

  ctrl.handleSeasonChange(fakeSelect);
  assert.equal(fakeBtn.disabled, false);
  assert.equal(btnClasses.has('is-subscribed'), false);
  assert.equal(fakeBtn.attrs['data-gs-season'], '2');

  // 409 duplicate cleanly updates UI to subscribed
  await ctrl.handleSubscribeClick(fakeBtn);
  assert.equal(postCount, 1);
  assert.equal(fakeBtn.disabled, true);
  assert.equal(btnClasses.has('is-subscribed'), true);
  assert.equal(fakeBadge.textContent, '已订阅 S1/S2');
  assert.equal(toasts[0].kind, 'info');

  // TMDB failure still renders gracefully without throwing
  await ctrl.search('fail');
  assert.match(container.innerHTML, /TMDB 暂不可用/);
});

test('Episode local results never map to tv and never hide un-ingested TV shows in dedupeTMDBAgainstLocal', () => {
  assert.equal(GSL.normalizeMediaType('Episode'), '');
  assert.equal(GSL.normalizeMediaType('episode'), '');
  assert.equal(GSL.normalizeMediaType('Series'), 'tv');
  assert.equal(GSL.normalizeMediaType('Movie'), 'movie');

  const localItems = [
    { item_id: 'ep-1', name: '未入库剧集', type: 'Episode', media_type: 'Episode', tmdb_id: 77777, year: '2025' },
  ];
  const tmdbItems = [
    { tmdb_id: 77777, media_type: 'tv', title: '未入库剧集', release_date: '2025-05-01' },
  ];
  const out = GSL.dedupeTMDBAgainstLocal(localItems, tmdbItems, '2026-12-31');
  assert.equal(out.length, 1);
  assert.equal(out[0].tmdb_id, 77777);
  assert.equal(out[0].media_type, 'tv');
});

test('loadSubscriptions preserves existing cache on non-2xx and does not cache failed/partial results; subscribe after failed load still retries full load', async () => {
  const container = createMiniDOMContainer();
  let subFetchCalls = 0;
  let subMode = 'ok-initial'; // ok-initial | fail-page1 | fail-page2 | recover

  const mockFetch = async (url, init = {}) => {
    const method = (init.method || 'GET').toUpperCase();
    if (url.startsWith('/api/library/search?')) {
      return makeResponse(200, { status: 'success', data: [] });
    }
    if (url.startsWith('/api/requests/search?')) {
      return makeResponse(200, {
        status: 'success',
        data: [
          { tmdb_id: 6001, media_type: 'movie', title: '既有订阅片', release_date: '2025-01-01' },
          { tmdb_id: 6002, media_type: 'movie', title: '新订阅未上映片', release_date: '2028-01-01', is_unreleased: true },
        ],
      });
    }
    if (url.startsWith('/api/subscription-center/contents?') && method === 'GET') {
      subFetchCalls += 1;
      if (subMode === 'ok-initial') {
        return makeResponse(200, {
          status: 'success',
          total: 1,
          items: [{ id: 1, media_type: 'movie', tmdb_id: 6001, season: 0, title: '既有订阅片', year: 2025 }],
        });
      }
      if (subMode === 'fail-page1') {
        return makeResponse(500, { status: 'error', message: 'db busy' });
      }
      if (subMode === 'fail-page2') {
        if (url.includes('page=1')) {
          const fakePage1 = Array.from({ length: 200 }, (_, i) => ({
            id: i + 100,
            media_type: 'movie',
            tmdb_id: 10000 + i,
            season: 0,
            title: `P1-${i}`,
          }));
          return makeResponse(200, { status: 'success', total: 250, items: fakePage1 });
        }
        return makeResponse(502, { status: 'error', message: 'upstream error' });
      }
      return makeResponse(200, {
        status: 'success',
        total: 2,
        items: [
          { id: 1, media_type: 'movie', tmdb_id: 6001, season: 0, title: '既有订阅片', year: 2025 },
          { id: 2, media_type: 'movie', tmdb_id: 6002, season: 0, title: '新订阅未上映片', year: 2028 },
        ],
      });
    }
    if (url === '/api/subscription-center/contents' && method === 'POST') {
      const body = JSON.parse(init.body);
      return makeResponse(201, { status: 'success', data: { id: 2, ...body } });
    }
    throw new Error(`unexpected ${method} ${url}`);
  };

  // Case A: Existing valid cache preserved when forced reload encounters HTTP 500 or partial page 2 failure
  const ctrlA = GSL.createController({ fetch: mockFetch, canSubscribe: true, container, getTodayStr: () => '2026-12-31' });
  await ctrlA.loadSubscriptions(true);
  assert.equal(ctrlA.getState().subCacheItems.length, 1);

  subMode = 'fail-page1';
  await ctrlA.loadSubscriptions(true);
  assert.equal(ctrlA.getState().subCacheItems.length, 1, 'HTTP 500 must preserve existing subCacheItems');

  subMode = 'fail-page2';
  await ctrlA.loadSubscriptions(true);
  assert.equal(ctrlA.getState().subCacheItems.length, 1, 'partial page 2 failure must not overwrite subCacheItems');

  // Case B: Initial loadSubscriptions fails (subCacheFetchedAt stays 0); subscribing one item must NOT suppress next search reload
  subFetchCalls = 0;
  subMode = 'fail-page1';
  const ctrlB = GSL.createController({ fetch: mockFetch, canSubscribe: true, container, getTodayStr: () => '2026-12-31' });
  await ctrlB.search('片');
  assert.equal(subFetchCalls, 1);
  assert.equal(ctrlB.getState().subCacheItems.length, 0);

  // Subscribe movie:6002 while subCacheFetchedAt === 0
  const fakeBtn = {
    disabled: false,
    innerHTML: '',
    attrs: { 'data-gs-sub-btn': 'movie:6002', 'data-gs-season': '0' },
    getAttribute(k) { return this.attrs[k] || ''; },
    setAttribute(k, v) { this.attrs[k] = v; },
    removeAttribute(k) { delete this.attrs[k]; },
    classList: { add() {}, remove() {} },
    closest() { return null; },
  };
  await ctrlB.handleSubscribeClick(fakeBtn);
  assert.equal(ctrlB.getState().subCacheItems.length, 1);

  // Next search MUST retry GET /api/subscription-center/contents instead of treating 1-item local push as a fresh 30s cache!
  subMode = 'recover';
  await ctrlB.search('片');
  assert.equal(subFetchCalls, 2, 'must retry loading full subscription list when initial fetch had failed');
  assert.equal(ctrlB.getState().subCacheItems.length, 2);
});

test('Static template, CSS completeness (MISSING 0), cache-busting, zero backdrop-filter, and zero MoviePilot refs', () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const html = fs.readFileSync(TEMPLATE_PATH, 'utf8');

  // 1. Zero active backdrop-filter in layout-extra.css
  assert.doesNotMatch(css, /backdrop-filter/i, 'layout-extra.css must have zero backdrop-filter');

  // 2. Cache-busting query strings bumped in layout.html
  assert.match(html, /\/static\/css\/layout-extra\.css\?v=\{\{\s*asset_version\s*\}\}-sidebar-narrow-local-tmdb-v1/);
  assert.match(html, /\/static\/js\/global-search-local\.js\?v=\{\{\s*asset_version\s*\}\}-20261231-local-tmdb-v2/);

  // 3. Strict admin gate & debounce/visibility guards in layout.html
  assert.match(html, /const subscriptionCenterAvailable = \{\{\s*'true' if is_admin else 'false'\s*\}\};/);
  assert.match(html, /function switchSearchMode\(mode\)[\s\S]*?clearTimeout\(searchTimeout\);\s*searchTimeout = null;[\s\S]*?searchLoading\.classList\.add\('hidden'\);/);
  assert.match(html, /function closeGlobalSearch\(\)[\s\S]*?clearTimeout\(searchTimeout\);\s*searchTimeout = null;/);
  assert.match(html, /if \(currentSearchMode !== 'admin' \|\| searchModal\.classList\.contains\('hidden'\)\)/);
  assert.match(html, /if \(currentSearchMode !== 'local' \|\| searchModal\.classList\.contains\('hidden'\)\)/);

  // 4. Zero MoviePilot write references in global-search-local.js
  assert.doesNotMatch(js, /moviepilot|\/api\/mp\//i, 'global-search-local.js must never call MoviePilot');

  // 5. CSS class audit: every ep-gs-* class referenced in global-search-local.js exists in layout-extra.css
  const classMatches = new Set();
  for (const m of js.matchAll(/\b(ep-gs-[a-z0-9-]+)\b/g)) {
    classMatches.add(m[1]);
  }
  const missing = [];
  for (const cls of classMatches) {
    const re = new RegExp(`\\.${cls}(?:[^a-zA-Z0-9_-]|$)`);
    if (!re.test(css)) missing.push(cls);
  }
  assert.deepEqual(missing, [], `Missing CSS rules in layout-extra.css: ${missing.join(', ')}`);
});
