const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const HISTORY_HTML_PATH = path.join(__dirname, '../templates/history.html');

function readHistoryHtml() {
  return fs.readFileSync(HISTORY_HTML_PATH, 'utf8');
}

function extractInlineScript(html) {
  const matches = [...html.matchAll(/<script>([\s\S]*?)<\/script>/gi)];
  assert.equal(matches.length, 1, 'Expected exactly one inline <script> block in history.html');
  return matches[0][1];
}

function createClassList(initial = []) {
  const set = new Set(initial);
  return {
    add(...tokens) { tokens.forEach(t => set.add(t)); },
    remove(...tokens) { tokens.forEach(t => set.delete(t)); },
    toggle(token, force) {
      if (force === undefined) {
        if (set.has(token)) { set.delete(token); return false; }
        set.add(token);
        return true;
      }
      if (force) set.add(token); else set.delete(token);
      return Boolean(force);
    },
    contains(token) { return set.has(token); },
    toArray() { return [...set]; },
  };
}

function buildHistorySandbox(options = {}) {
  const html = readHistoryHtml();
  const scriptCode = extractInlineScript(html);

  const storageMap = new Map(Object.entries(options.initialStorage || {}));
  const localStorage = {
    getItem(k) { return storageMap.has(k) ? storageMap.get(k) : null; },
    setItem(k, v) { storageMap.set(k, String(v)); },
    removeItem(k) { storageMap.delete(k); },
    clear() { storageMap.clear(); },
  };

  let viewportW = options.viewportWidth ?? 1440;
  let viewportH = options.viewportHeight ?? 1080;
  let scrollY = options.scrollY ?? 0;
  const staticTableTop = options.staticTableTop ?? 372;

  const menuOptions = ['auto', '20', '40', '60', '80', '100'].map(val => ({
    dataset: { value: val },
    classList: createClassList(val === 'auto' ? ['active'] : []),
  }));

  const scrollHost = { scrollTop: options.hostScrollTop ?? 0 };
  const tableEl = {
    dataset: { appDensity: options.density || 'comfortable' },
    getBoundingClientRect() {
      return { top: staticTableTop - scrollY - scrollHost.scrollTop };
    },
    closest(sel) {
      return sel === '.overflow-y-auto' ? scrollHost : null;
    },
    hasAttribute(attr) {
      return attr === 'data-app-table' ? Boolean(options.appTableEnhanced) : false;
    },
  };

  const elements = {
    'ep-zoom-shell': { get clientHeight() { return viewportH; } },
    'history-table': tableEl,
    'history-table-head': { offsetHeight: 38 },
    'history-pager-footer': { offsetHeight: 64 },
    'history-table-body': { innerHTML: '' },
    'history-mobile-list': { innerHTML: '' },
    'filter-user': { value: 'all' },
    'filter-keyword': { value: '', addEventListener() {} },
    'user-select-label': { textContent: '所有用户大盘', innerText: '所有用户大盘' },
    'user-options-list': { innerHTML: '' },
    'user-dropdown': { classList: createClassList(['hidden']), contains: () => false },
    'user-select-container': { contains: () => false },
    'user-search-input': { value: '', focus() {} },
    'session-group-btn': { classList: createClassList(), innerHTML: '' },
    'page-size-select': { value: 'auto' },
    'page-size-select-display': { textContent: '自适应 (20)' },
    'page-size-select-menu': {
      classList: createClassList(),
      querySelectorAll(sel) {
        return sel === '.custom-select-option' ? menuOptions : [];
      },
    },
    'total-count': { textContent: '0' },
    'current-page': { textContent: '1' },
    'total-pages': { textContent: '1' },
    'btn-first': { disabled: false },
    'btn-prev': { disabled: false },
    'btn-next': { disabled: false },
    'btn-last': { disabled: false },
    'page-numbers': { innerHTML: '' },
    'stat-today': { innerText: '-' },
    'stat-duration': { innerText: '-' },
    'stat-users': { innerText: '-' },
    'stat-total': { innerText: '-' },
  };

  const windowListeners = {};
  const docListeners = {};
  const fetchCalls = [];
  const totalSynthetic = options.totalRecords ?? 120;

  const ctx = {
    console: { log() {}, error() {}, warn() {} },
    URLSearchParams,
    Set,
    Map,
    Math,
    Number,
    String,
    Boolean,
    Array,
    Object,
    JSON,
    Date,
    encodeURIComponent,
    parseInt,
    parseFloat,
    setTimeout(fn) { return { fn }; },
    clearTimeout() {},
    localStorage,
    get innerWidth() { return viewportW; },
    set innerWidth(v) { viewportW = v; },
    get innerHeight() { return viewportH; },
    set innerHeight(v) { viewportH = v; },
    get scrollY() { return scrollY; },
    set scrollY(v) { scrollY = v; },
    get pageYOffset() { return scrollY; },
    location: { search: options.locationSearch || '' },
    addEventListener(type, fn) {
      (windowListeners[type] ||= []).push(fn);
    },
    document: {
      documentElement: { getAttribute: () => '1' },
      getElementById(id) { return elements[id] || null; },
      querySelector() { return null; },
      querySelectorAll() { return []; },
      addEventListener(type, fn) {
        (docListeners[type] ||= []).push(fn);
      },
    },
    async fetch(url) {
      fetchCalls.push(url);
      if (url.startsWith('/api/users/directory')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      if (url.startsWith('/api/history/stats')) {
        return { ok: true, json: async () => ({ status: 'success', data: {} }) };
      }
      const parsed = new URL(url, 'http://localhost');
      const page = Number(parsed.searchParams.get('page') || 1);
      const limit = Number(parsed.searchParams.get('limit') || 20);
      const totalPages = Math.max(1, Math.ceil(totalSynthetic / limit));
      const startIdx = (page - 1) * limit;
      const count = Math.max(0, Math.min(limit, totalSynthetic - startIdx));
      const rows = Array.from({ length: count }, (_, idx) => ({
        DateCreated: '2026-12-20 20:00:00',
        DateStr: '2026-12-20 20:00',
        UserId: `u-synth-${idx + 1}`,
        UserName: `SynthUser_${idx + 1}`,
        ItemId: `item-synth-${startIdx + idx + 1}`,
        ItemName: `Synthetic_Title_${startIdx + idx + 1}`,
        ItemType: 'Movie',
        PlayDuration: 1800,
        DurationStr: '30分钟',
        IP: '192.0.2.25',
        LocationStr: 'Synthetic Region',
        DeviceName: 'Synthetic Box',
        ClientName: 'Synthetic Player',
      }));
      return {
        ok: true,
        json: async () => ({
          status: 'success',
          data: rows,
          pagination: {
            page,
            limit,
            total: totalSynthetic,
            total_pages: totalPages,
          },
        }),
      };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(scriptCode, ctx);
  vm.runInNewContext(
    `globalThis.__testState = {
      get currentPage() { return currentPage; },
      set currentPage(v) { currentPage = v; },
      get pageSize() { return pageSize; },
      set pageSize(v) { pageSize = v; },
      get autoPageSize() { return autoPageSize; },
      set autoPageSize(v) { autoPageSize = v; },
      get totalCount() { return totalCount; },
      set totalCount(v) { totalCount = v; },
      get totalPages() { return totalPages; },
      set totalPages(v) { totalPages = v; },
      get historyInitialized() { return historyInitialized; },
      set historyInitialized(v) { historyInitialized = v; },
      setViewportSnapshot(w, h, desk) {
        _lastAutoViewportW = w;
        _lastAutoViewportH = h;
        _lastIsDesktop = desk;
      }
    };`,
    ctx
  );

  return {
    ctx,
    elements,
    menuOptions,
    fetchCalls,
    localStorage,
    scrollHost,
    setViewport(w, h) { viewportW = w; viewportH = h; },
    setScrollY(y) { scrollY = y; },
  };
}

test('history.html inline script passes node --check with zero syntax errors', () => {
  const scriptCode = extractInlineScript(readHistoryHtml());
  const tmpFile = path.join(os.tmpdir(), `history-inline-check-${process.pid}-${Date.now()}.js`);
  fs.writeFileSync(tmpFile, scriptCode, 'utf8');
  try {
    execFileSync(process.execPath, ['--check', tmpFile], { stdio: 'pipe' });
  } finally {
    fs.rmSync(tmpFile, { force: true });
  }
});

test('history.html DOM structure enforces table-fixed, data-app-table-page, full-width shell, and admin-table column compatibility', () => {
  const html = readHistoryHtml();

  // Outer container removes max-w-[1600px] and pb-32, using w-full + compact bottom padding
  assert.doesNotMatch(html, /max-w-\[1600px\]/);
  assert.doesNotMatch(html, /\bpb-32\b/);
  assert.match(html, /id="history-page-shell"[^>]*\bw-full\b/);

  // Table scroll container marks data-app-table-page to prevent 760px max-height lock
  assert.match(html, /id="history-table-wrap"[^>]*\bdata-app-table-page\b/);

  // Table declares table-fixed w-full AND explicit CSS table-layout: fixed
  assert.match(html, /<table[^>]*id="history-table"[^>]*\btable-fixed\b[^>]*\bw-full\b/);
  assert.match(html, /\.history-table\s*\{[^}]*table-layout:\s*fixed/s);

  // No <colgroup> so admin-table.js [data-app-column-hidden] releases hidden column width to media column
  assert.doesNotMatch(html, /<colgroup/i);
  assert.match(html, /<th class="history-col-time[^"]*">时间<\/th>/);
  assert.match(html, /<th class="history-col-user[^"]*">用户<\/th>/);
  assert.match(html, /<th class="history-col-media px-3 py-2\.5">媒体内容<\/th>/);
  assert.match(html, /<th class="history-col-duration[^"]*">时长<\/th>/);
  assert.match(html, /<th class="history-col-network[^"]*">网络信息<\/th>/);
  assert.match(html, /<th class="history-col-device[^"]*">播放设备<\/th>/);

  // Adaptive option is first item in #page-size-select-menu
  const menuMatch = html.match(/id="page-size-select-menu"[\s\S]*?<\/div>\s*<\/div>/);
  assert.ok(menuMatch, 'Expected #page-size-select-menu in history.html');
  assert.match(menuMatch[0], /data-value="auto"[^>]*><span>自适应<\/span>/);
});

test('computeHistoryAutoPageSize fits 800px / 1080px / 1440px viewports across densities within [8, 50]', () => {
  const { ctx } = buildHistorySandbox();

  const heights = [800, 1080, 1440];
  const densities = ['compact', 'comfortable', 'relaxed'];
  const matrix = {};

  for (const vh of heights) {
    matrix[vh] = {};
    for (const density of densities) {
      const size = ctx.computeHistoryAutoPageSize({
        viewportWidth: 1440,
        viewportHeight: vh,
        tableDocTop: 372,
        theadHeight: 38,
        pagerHeight: 64,
        bottomMargin: 24,
        density,
      });
      assert.equal(Number.isInteger(size), true);
      assert.ok(size >= 8 && size <= 50, `Expected [8, 50] for vh=${vh} density=${density}, got ${size}`);
      matrix[vh][density] = size;
    }
    // Denser rows always yield >= rows than looser density
    assert.ok(matrix[vh].compact >= matrix[vh].comfortable, `vh=${vh}: compact >= comfortable`);
    assert.ok(matrix[vh].comfortable >= matrix[vh].relaxed, `vh=${vh}: comfortable >= relaxed`);
  }

  // Taller viewports fit strictly more rows
  assert.ok(matrix[1080].compact > matrix[800].compact);
  assert.ok(matrix[1440].comfortable > matrix[1080].comfortable);
  assert.ok(matrix[1440].relaxed > matrix[1080].relaxed);

  // Verify clamp bounds [8, 50]
  assert.equal(ctx.computeHistoryAutoPageSize({ viewportWidth: 1440, viewportHeight: 520, tableDocTop: 372, density: 'relaxed' }), 8);
  assert.equal(ctx.computeHistoryAutoPageSize({ viewportWidth: 1440, viewportHeight: 4200, tableDocTop: 372, density: 'compact' }), 50);
});

test('scrolling down (window.scrollY = 600) + resize neither shrinks pageSize nor resets currentPage > 1 to 1', async () => {
  const sb = buildHistorySandbox({ viewportWidth: 1440, viewportHeight: 1080, staticTableTop: 372 });
  const { ctx } = sb;

  const initialAutoSize = ctx.computeHistoryAutoPageSize();
  ctx.__testState.autoPageSize = true;
  ctx.__testState.pageSize = initialAutoSize;
  ctx.__testState.historyInitialized = true;
  ctx.__testState.setViewportSnapshot(1440, 1080, true);

  await ctx.loadHistory(3);
  assert.equal(ctx.__testState.currentPage, 3);

  // Scroll page down by 600px (table getBoundingClientRect().top becomes 372 - 600 = -228)
  sb.setScrollY(600);
  const scrolledMetrics = ctx.measureHistoryViewportMetrics();
  assert.equal(scrolledMetrics.tableDocTop, 372, 'Static tableDocTop must remain invariant when scrolled');
  assert.equal(ctx.computeHistoryAutoPageSize(), initialAutoSize, 'Auto pageSize must not shrink after scrolling');

  // Trigger resize handler while scrolled at page 3 (even with force=true)
  ctx.handleHistoryAdaptiveResize({ force: true });
  assert.equal(ctx.__testState.pageSize, initialAutoSize);
  assert.equal(ctx.__testState.currentPage, 3, 'currentPage must stay at 3 after scrolled resize');

  // Resize viewport taller (1080 -> 1440) while still scrolled at window.scrollY = 600 on page 3
  const oldSize = ctx.__testState.pageSize;
  const expectedFirstIdx = (3 - 1) * oldSize;
  sb.setViewport(1440, 1440);
  ctx.handleHistoryAdaptiveResize({ force: false });

  const newSize = ctx.__testState.pageSize;
  assert.ok(newSize > oldSize, `Expected taller 1440p viewport to increase pageSize (${oldSize} -> ${newSize})`);
  const expectedPage = Math.floor(expectedFirstIdx / newSize) + 1;
  assert.equal(ctx.__testState.currentPage, expectedPage);
  assert.ok(ctx.__testState.currentPage > 1, 'Converted page from page 3 must preserve reading offset instead of resetting to 1');

  // Mobile (< 768px) address bar height jitter must be ignored without jumping page
  sb.setViewport(390, 780);
  ctx.__testState.setViewportSnapshot(390, 780, false);
  ctx.__testState.currentPage = 4;
  ctx.__testState.pageSize = 12;
  const callsBeforeMobileJitter = sb.fetchCalls.length;
  sb.setViewport(390, 712); // mobile URL bar expand/collapse
  ctx.handleHistoryAdaptiveResize({ force: false });
  assert.equal(sb.fetchCalls.length, callsBeforeMobileJitter, 'Mobile URL-bar height jitter must not reload');
  assert.equal(ctx.__testState.currentPage, 4);
});

test('manual switch to 40 and switch back to auto persist and restore via localStorage', async () => {
  const sb1 = buildHistorySandbox({ viewportWidth: 1440, viewportHeight: 1080 });

  // Switch manually to fixed 40
  sb1.ctx.changePageSize('40');
  assert.equal(sb1.ctx.__testState.autoPageSize, false);
  assert.equal(sb1.ctx.__testState.pageSize, 40);
  assert.equal(sb1.elements['page-size-select'].value, '40');
  assert.equal(sb1.elements['page-size-select-display'].textContent, '40');

  const savedFixedRaw = sb1.localStorage.getItem('embypulse.history-page-size.v1');
  assert.ok(savedFixedRaw);

  // Fresh reload restores fixed 40
  const sb2 = buildHistorySandbox({
    viewportWidth: 1440,
    viewportHeight: 1080,
    initialStorage: { 'embypulse.history-page-size.v1': savedFixedRaw },
  });
  sb2.ctx.restoreHistoryFilter();
  assert.equal(sb2.ctx.__testState.autoPageSize, false);
  assert.equal(sb2.ctx.__testState.pageSize, 40);
  assert.equal(sb2.elements['page-size-select-display'].textContent, '40');

  // Switch back to adaptive ('auto')
  sb2.ctx.changePageSize('auto');
  const expectedAuto = sb2.ctx.computeHistoryAutoPageSize();
  assert.equal(sb2.ctx.__testState.autoPageSize, true);
  assert.equal(sb2.ctx.__testState.pageSize, expectedAuto);
  assert.equal(sb2.elements['page-size-select'].value, 'auto');
  assert.equal(sb2.elements['page-size-select-display'].textContent, `自适应 (${expectedAuto})`);

  const savedAutoRaw = sb2.localStorage.getItem('embypulse.history-page-size.v1');
  const sb3 = buildHistorySandbox({
    viewportWidth: 1440,
    viewportHeight: 1440,
    initialStorage: { 'embypulse.history-page-size.v1': savedAutoRaw },
  });
  sb3.ctx.restoreHistoryFilter();
  const expectedAuto1440 = sb3.ctx.computeHistoryAutoPageSize();
  assert.equal(sb3.ctx.__testState.autoPageSize, true);
  assert.equal(sb3.ctx.__testState.pageSize, expectedAuto1440);
  assert.equal(sb3.elements['page-size-select-display'].textContent, `自适应 (${expectedAuto1440})`);
});

test('renderRows enforces min-w-0 + truncate + title on 300-char unspaced strings and escapes XSS payloads', () => {
  const sb = buildHistorySandbox({ viewportWidth: 1440, viewportHeight: 1080 });
  const longToken = 'S'.repeat(320);
  const xssRow = {
    DateCreated: '2026-12-20 21:30:00',
    DateStr: '2026-12-20 21:30',
    UserId: 'u-xss"><script>evil()</script>',
    UserName: `${longToken}_<img src=x onerror=alert(1)>`,
    ItemId: 'm-synth-1',
    ItemName: `${longToken}_"<script>alert(2)</script>`,
    ItemType: 'Movie',
    PlayDuration: 15,
    DurationStr: '15秒',
    IP: '192.0.2.99',
    LocationStr: `${longToken}_<b>Region</b>`,
    DeviceName: `${longToken}_"Device"`,
    ClientName: `${longToken}_<svg onload=alert(3)>`,
  };

  // Desktop table rendering
  sb.ctx.renderRows([xssRow]);
  const desktopHTML = sb.elements['history-table-body'].innerHTML;
  assert.match(desktopHTML, /min-w-0 flex-1 overflow-hidden/);
  assert.match(desktopHTML, /truncate" title="/);
  assert.doesNotMatch(desktopHTML, /<script>alert\(2\)<\/script>/);
  assert.doesNotMatch(desktopHTML, /<script>evil\(\)<\/script>/);
  assert.doesNotMatch(desktopHTML, /<img src=x onerror=alert\(1\)>/);
  assert.doesNotMatch(desktopHTML, /<svg onload=alert\(3\)>/);
  assert.match(desktopHTML, /&lt;script&gt;alert\(2\)&lt;\/script&gt;/);

  // Mobile card rendering (< 768px)
  sb.setViewport(390, 844);
  sb.ctx.renderRows([xssRow]);
  const mobileHTML = sb.elements['history-mobile-list'].innerHTML;
  assert.match(mobileHTML, /break-words/);
  assert.match(mobileHTML, /min-w-0/);
  assert.doesNotMatch(mobileHTML, /<script>alert\(2\)<\/script>/);
  assert.doesNotMatch(mobileHTML, /<svg onload=alert\(3\)>/);
});
