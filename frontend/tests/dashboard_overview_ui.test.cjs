const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

function loadWidgetsContext() {
  const embyLinksCode = fs.readFileSync(
    path.join(__dirname, '../static/js/emby-links.js'),
    'utf8'
  );
  const utilsCode = fs.readFileSync(
    path.join(__dirname, '../static/js/dashboard/utils.js'),
    'utf8'
  );
  const widgetsCode = fs.readFileSync(
    path.join(__dirname, '../static/js/dashboard/widgets.js'),
    'utf8'
  );

  const ctx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: () => null,
      createElement: () => ({ style: {}, dataset: {}, classList: { add() {}, remove() {}, toggle() {} }, appendChild() {} }),
      createTextNode: text => ({ text }),
      body: { appendChild() {} },
    },
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast() {},
    async fetch() {
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(embyLinksCode, ctx);
  vm.runInContext(utilsCode, ctx);
  vm.runInContext(widgetsCode, ctx);
  return ctx;
}

const ctx = loadWidgetsContext();

test('parseTorrentDisplay cleans bilingual dotted Chinese+English releases', () => {
  const res = ctx.parseTorrentDisplay(
    '流星幻剑.Meteor.Magic.Sword.S01.2021.1080p.WEB-DL.H264.AAC-ADWeb'
  );
  assert.equal(res.title, '流星幻剑');
  assert.deepEqual(Array.from(res.badges), ['S01', '1080p']);
  assert.equal(res.raw, '流星幻剑.Meteor.Magic.Sword.S01.2021.1080p.WEB-DL.H264.AAC-ADWeb');
});

test('parseTorrentDisplay unwraps bracketed CJK title releases', () => {
  const res = ctx.parseTorrentDisplay(
    '[我独自生活].Home.Alone.2013.S01.Complete.1080p.friDay.WEB-DL.H264.AAC-UBWEB'
  );
  assert.equal(res.title, '我独自生活');
  assert.deepEqual(Array.from(res.badges), ['S01', '1080p']);
});

test('parseTorrentDisplay handles pure English 4K series releases', () => {
  const res = ctx.parseTorrentDisplay(
    'Rivals.S01.2024.2160p.DSNP.WEB-DL.H265.HDR.DDP5.1.Atmos-ADWeb'
  );
  assert.equal(res.title, 'Rivals');
  assert.deepEqual(Array.from(res.badges), ['S01', '4K']);
});

test('parseTorrentDisplay handles double-dot season+resolution releases', () => {
  const res = ctx.parseTorrentDisplay(
    '女士的法则.Lady.of.Law.S01..2160p.WEB-DL.H265.60FPS.DDP2.0-ADWeb'
  );
  assert.equal(res.title, '女士的法则');
  assert.deepEqual(Array.from(res.badges), ['S01', '4K']);
});

test('parseTorrentDisplay handles pure movie releases with year and 4K', () => {
  const res = ctx.parseTorrentDisplay(
    'Oppenheimer.2023.2160p.BluRay.REMUX.TrueHD.7.1.Atmos-FGT'
  );
  assert.equal(res.title, 'Oppenheimer');
  assert.deepEqual(Array.from(res.badges), ['2023', '4K']);
});

test('parseTorrentDisplay handles episode SxxExx and HDR/DV movies', () => {
  const ep = ctx.parseTorrentDisplay('Severance.S02E01.2160p.ATVP.WEB-DL.DV.H265-NTb.mkv');
  assert.equal(ep.title, 'Severance');
  assert.deepEqual(Array.from(ep.badges), ['S02E01', '4K']);

  const dvMovie = ctx.parseTorrentDisplay('Dune.Part.Two.2024.2160p.WEB-DL.DoVi.HDR.H265');
  assert.equal(dvMovie.title, 'Dune Part Two');
  assert.deepEqual(Array.from(dvMovie.badges), ['4K', 'DV']);
});

test('parseTorrentDisplay preserves clean non-scene titles and CJK+Roman numerals', () => {
  const clean = ctx.parseTorrentDisplay('流浪地球 II');
  assert.equal(clean.title, '流浪地球 II');
  assert.deepEqual(Array.from(clean.badges), []);

  const plain = ctx.parseTorrentDisplay('三体 动画版');
  assert.equal(plain.title, '三体 动画版');
  assert.deepEqual(Array.from(plain.badges), []);
});

test('parseTorrentDisplay handles empty and whitespace inputs safely', () => {
  for (const input of ['', '   ', null, undefined]) {
    const res = ctx.parseTorrentDisplay(input);
    assert.equal(res.title, '未命名任务');
    assert.deepEqual(Array.from(res.badges), []);
    assert.equal(res.raw, '');
  }
});

test('fetchSubscriptionsOverview removes Dry-Run/RSS模拟 pill text and shows only RSS 运行中 or RSS 待开启', async () => {
  const elements = {};
  for (const id of [
    'subs-overview-list', 'subs-kpi-active', 'subs-kpi-total',
    'subs-kpi-split', 'subs-kpi-sites', 'subs-kpi-sites-tile', 'subs-pt-pill', 'subs-gap-pill',
  ]) {
    const classes = new Set();
    elements[id] = {
      id,
      textContent: '',
      innerHTML: '',
      className: '',
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) { if (force === undefined) { classes.has(c) ? classes.delete(c) : classes.add(c); } else if (force) classes.add(c); else classes.delete(c); },
      },
    };
  }

  const widgetsCode = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/widgets.js'), 'utf8');
  const utilsCode = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/utils.js'), 'utf8');
  const embyLinksCode = fs.readFileSync(path.join(__dirname, '../static/js/emby-links.js'), 'utf8');
  const detailsCode = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/details.js'), 'utf8');

  assert.doesNotMatch(detailsCode, /Dry-Run 模拟模式/);
  assert.doesNotMatch(widgetsCode, /naturalWidth === this\.naturalHeight/);
  assert.match(widgetsCode, /\/api\/proxy\/user_image\/[^"]+" onload="this\.style\.opacity='1'"/);

  let mockData = {
    active: 2, total: 3, movies: 1, tv: 2,
    pt_sites_enabled: 1, pt_sites_total: 2,
    pt_rss_enabled: true, pt_dry_run: true,
    gap_series_count: 12, gap_missing_episodes: 48, gap_autofill_enabled: true,
    subscriptions: [], pt_pushes: [],
  };
  const testCtx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: id => elements[id] || null,
      createElement: () => ({ style: {}, dataset: {}, classList: { add() {}, remove() {}, toggle() {} }, appendChild() {} }),
      createTextNode: text => ({ text }),
      body: { appendChild() {} },
    },
    getDashboardSignal: () => undefined,
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast() {},
    async fetch() {
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: mockData }) };
    },
  };
  testCtx.window = testCtx;
  vm.createContext(testCtx);
  vm.runInContext(embyLinksCode, testCtx);
  vm.runInContext(utilsCode, testCtx);
  vm.runInContext(widgetsCode, testCtx);

  await testCtx.fetchSubscriptionsOverview();
  assert.equal(elements['subs-pt-pill'].textContent, 'RSS 运行中');
  assert.equal(elements['subs-pt-pill'].className, 'dash-bento-pill is-emerald');
  assert.equal(elements['subs-gap-pill'].textContent, '缺集 12 部/48 集 · 自动补');
  assert.equal(elements['subs-gap-pill'].classList.contains('hidden'), false);

  mockData = { ...mockData, pt_rss_enabled: false, pt_dry_run: true, gap_series_count: 0, gap_missing_episodes: 0, gap_autofill_enabled: false };
  await testCtx.fetchSubscriptionsOverview();
  assert.equal(elements['subs-pt-pill'].textContent, 'RSS 待开启');
  assert.equal(elements['subs-pt-pill'].className, 'dash-bento-pill is-neutral');
  assert.equal(elements['subs-gap-pill'].classList.contains('hidden'), true);
});

function extractContainerBlock(cssText, queryHeader) {
  const start = cssText.indexOf(queryHeader);
  assert.notEqual(start, -1, `missing container query block: ${queryHeader}`);
  const openBrace = cssText.indexOf('{', start);
  assert.notEqual(openBrace, -1, `missing opening brace for: ${queryHeader}`);
  let depth = 0;
  for (let i = openBrace; i < cssText.length; i++) {
    if (cssText[i] === '{') depth++;
    else if (cssText[i] === '}') {
      depth--;
      if (depth === 0) return cssText.slice(openBrace + 1, i);
    }
  }
  assert.fail(`unclosed container query block: ${queryHeader}`);
}

test('dashboard.css bento responsive rules prevent bar overflow, ghost orange dot, and narrow-card slicing', () => {
  const css = fs.readFileSync(
    path.join(__dirname, '../static/css/dashboard.css'),
    'utf8'
  );
  const indexTpl = fs.readFileSync(
    path.join(__dirname, '../templates/index.html'),
    'utf8'
  );

  // 0. Ghost empty orange dot fix & paused-0 chip hiding & no duplicate pushes chip in index.html
  assert.match(css, /\.dash-bento-pill\.hidden,\s*\.dash-bento-pill:empty\s*\{\s*display:\s*none\s*!important;\s*\}/);
  assert.match(css, /#dl-chip-wrap-paused\.is-zero\s*\{\s*display:\s*none;\s*\}/);
  assert.equal(indexTpl.includes('dl-chip-wrap-pushes'), false, 'index.html must not render duplicate dl-chip-wrap-pushes');

  // 1. Inside @container dash-bento (max-height: 235px), neither .dash-dl-bar nor .dash-subs-kpis uses rigid height: 46px,
  //    and 3rd .dash-dl-task-row is NOT hidden until max-height: 205px.
  const block235 = extractContainerBlock(css, '@container dash-bento (max-height: 235px)');
  assert.match(block235, /\.dash-subs-kpis[\s\S]*\.dash-dl-bar\s*\{[^}]*height:\s*auto\s*;[^}]*min-height:\s*46px\s*;/);
  assert.doesNotMatch(block235, /(?:^|[;\s{])height:\s*46px\b/);
  assert.doesNotMatch(block235, /\.dash-dl-task-row:nth-child\(n\+3\)/, 'max-height: 235px must keep 3rd task row visible');

  const block205 = extractContainerBlock(css, '@container dash-bento (max-height: 205px)');
  assert.match(block205, /\.dash-bento-list\s*>\s*\.dash-dl-task-row:nth-child\(n\+3\)/);

  // 2. Narrow 1-col subscriptions cap .dash-subs-grid > :nth-child(n+3) in compact height.
  const narrowCompactMatch = css.match(
    /@container dash-bento \(max-width:\s*379px\)\s+and\s+\(max-height:\s*\d+px\)\s*\{\s*\.dash-subs-grid\s*>\s*:nth-child\(n\+3\)\s*\{\s*display:\s*none;\s*\}\s*\}/
  );
  assert.ok(narrowCompactMatch, 'expected @container dash-bento (max-width: 379px) and (max-height: ...) capping .dash-subs-grid > :nth-child(n+3)');

  // 3. @container dash-bento (max-width: 470px) sets flex-wrap: wrap and height: auto on .dash-dl-bar.
  const block470 = extractContainerBlock(css, '@container dash-bento (max-width: 470px)');
  assert.match(block470, /\.dash-dl-bar\s*\{[^}]*height:\s*auto\s*;/);
  assert.match(block470, /\.dash-dl-bar\s*\{[^}]*flex-wrap:\s*wrap\s*;/);
});

test('fetchSubscriptionsOverview renders TMDB via tmdb_poster and Douban/Bangumi via external_poster', async () => {
  const elements = {};
  for (const id of [
    'subs-overview-list', 'subs-kpi-active', 'subs-kpi-total',
    'subs-kpi-split', 'subs-kpi-sites', 'subs-kpi-sites-tile', 'subs-pt-pill', 'subs-gap-pill',
  ]) {
    const classes = new Set();
    elements[id] = {
      id,
      textContent: '',
      innerHTML: '',
      className: '',
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) { if (force === undefined) { classes.has(c) ? classes.delete(c) : classes.add(c); } else if (force) classes.add(c); else classes.delete(c); },
      },
    };
  }

  const doubanURL = 'https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg';
  const bgmURL = 'https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg';

  const mockData = {
    active: 4, total: 4, movies: 2, tv: 2,
    pt_sites_enabled: 1, pt_sites_total: 1,
    pt_rss_enabled: true, pt_dry_run: false,
    subscriptions: [
      { id: 1, title: '夜店小子', media_type: 'movie', year: 2026, poster_path: doubanURL },
      { id: 2, title: '罗摩衍那', media_type: 'tv', season: 1, year: 2026, total_episodes: 24, downloaded_episodes: 12, poster_path: bgmURL },
      { id: 3, title: 'TMDB电影', media_type: 'movie', year: 2025, poster_path: '/tmdbPoster99.jpg' },
      { id: 4, title: '异常HTTP', media_type: 'tv', season: 2, year: 2025, total_episodes: 10, downloaded_episodes: 0, poster_path: 'http://evil.example/bad.jpg' },
    ],
    pt_pushes: [],
  };

  const widgetsCode = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/widgets.js'), 'utf8');
  const utilsCode = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/utils.js'), 'utf8');
  const embyLinksCode = fs.readFileSync(path.join(__dirname, '../static/js/emby-links.js'), 'utf8');
  const detailsCode = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/details.js'), 'utf8');
  const indexTpl = fs.readFileSync(path.join(__dirname, '../templates/index.html'), 'utf8');

  const testCtx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: id => elements[id] || null,
      createElement: () => ({ style: {}, dataset: {}, classList: { add() {}, remove() {}, toggle() {} }, appendChild() {} }),
      createTextNode: text => ({ text }),
      body: { appendChild() {} },
    },
    getDashboardSignal: () => undefined,
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast() {},
    async fetch() {
      return { ok: true, status: 200, json: async () => ({ status: 'success', data: mockData }) };
    },
  };
  testCtx.window = testCtx;
  vm.createContext(testCtx);
  vm.runInContext(embyLinksCode, testCtx);
  vm.runInContext(utilsCode, testCtx);
  vm.runInContext(widgetsCode, testCtx);

  await testCtx.fetchSubscriptionsOverview();
  const html = elements['subs-overview-list'].innerHTML;

  assert.ok(html.includes(`src="/api/proxy/external_poster?url=${encodeURIComponent(doubanURL)}"`), 'expected Douban poster to use external_poster proxy');
  assert.ok(html.includes(`src="/api/proxy/external_poster?url=${encodeURIComponent(bgmURL)}"`), 'expected Bangumi poster to use external_poster proxy');
  assert.ok(html.includes('src="/api/proxy/tmdb_poster?path=%2FtmdbPoster99.jpg&amp;size=w185"'), 'expected TMDB poster to use tmdb_poster proxy with escaped ampersand');
  assert.equal(html.includes('evil.example'), false, 'expected non-https external poster dropped');
  assert.equal((html.match(/<img\b/g) || []).length, 3, 'expected exactly 3 img tags rendered');

  // Redundant 追更 badge removed; TV cards render clean metadata + episode pill & 2px progress hairline
  assert.equal(html.includes('dash-sub-badge'), false, 'must not render redundant dash-sub-badge');
  assert.equal(html.includes('>追更<'), false, 'must not render redundant 追更 badge text');
  assert.ok(html.includes('<div class="dash-sub-meta">电影 · 2026</div>'), 'movie card keeps clean metadata');
  assert.ok(html.includes('<div class="dash-sub-meta">剧集 S01 · 2026</div>'), 'TV card keeps clean metadata without episode overflow');
  assert.ok(html.includes('<span class="dash-sub-ep-pill font-mono is-progress">12/24</span>'), 'TV card with progress renders is-progress ep pill');
  assert.ok(html.includes('<span class="dash-sub-progress" aria-hidden="true"><i style="width:50%"></i></span>'), 'TV card with progress renders 2px progress hairline');
  assert.ok(html.includes('<span class="dash-sub-ep-pill font-mono">0/10</span>'), 'TV card with 0 downloaded renders neutral ep pill');
  assert.equal((html.match(/class="dash-sub-progress"/g) || []).length, 1, 'only TV cards with dlEps > 0 render progress hairline');

  // details.js must also route https:// to /api/proxy/external_poster
  assert.match(detailsCode, /\/api\/proxy\/external_poster\?url=/);
  // index.html bumps cache version for dashboard.css, widgets.js, and details.js
  assert.match(indexTpl, /dashboard\.css\?v=\{\{\s*asset_version\s*\}\}-b2x3-p2-calposter-dlnoflicker-upload115-nouploadpt-bento2/);
  assert.match(indexTpl, /widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261225-recentv7-20261229-extposter-calposter-dlnoflicker-upload115-nouploadpt-bento2/);
  assert.match(indexTpl, /details\.js\?v=\{\{\s*asset_version\s*\}\}-20261229-extposter-calposter-dlnoflicker-upload115-nouploadpt-bento2/);
});

test('applyDownloadsOverviewData skips pt_pushes fallback when tasks are empty and falls back to t115 or idle state', () => {
  const makeNode = tag => {
    const node = {
      tagName: String(tag || 'div').toUpperCase(),
      className: '',
      textContent: '',
      dataset: {},
      style: {},
      children: [],
      attributes: new Map(),
      classList: {
        _set: new Set(),
        contains(c) { return this._set.has(c); },
        toggle(c, force) { if (force === undefined ? !this._set.has(c) : Boolean(force)) this._set.add(c); else this._set.delete(c); },
      },
      setAttribute(k, v) { this.attributes.set(k, String(v)); },
      getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; },
      appendChild(ch) { ch.parentNode = this; this.children.push(ch); return ch; },
      insertBefore(ch, ref) {
        const idx = this.children.indexOf(ch);
        if (idx !== -1) this.children.splice(idx, 1);
        ch.parentNode = this;
        const rIdx = ref ? this.children.indexOf(ref) : -1;
        if (rIdx === -1) this.children.push(ch);
        else this.children.splice(rIdx, 0, ch);
        return ch;
      },
      removeChild(ch) {
        const idx = this.children.indexOf(ch);
        if (idx !== -1) this.children.splice(idx, 1);
        ch.parentNode = null;
      },
      remove() { if (this.parentNode) this.parentNode.removeChild(this); },
    };
    return node;
  };
  const byId = {
    'dl-overview-list': makeNode('div'),
    'dl-client-pill': makeNode('span'),
    'dl-speed-down': makeNode('span'),
    'dl-speed-up': makeNode('span'),
    'dl-chip-wrap-downloading': makeNode('span'),
    'dl-chip-downloading': makeNode('b'),
    'dl-chip-wrap-seeding': makeNode('span'),
    'dl-chip-seeding': makeNode('b'),
    'dl-chip-wrap-paused': makeNode('span'),
    'dl-chip-paused': makeNode('b'),
  };
  const testCtx = {
    console, URL, URLSearchParams,
    setTimeout: () => 0, clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: id => byId[id] || null,
      createElement: tag => makeNode(tag),
      createTextNode: text => ({ textContent: String(text) }),
      body: makeNode('body'),
    },
    autoFitPosterGrid() {}, autoFitLibraryHeight() {}, showToast() {},
    async fetch() { return { ok: true, status: 200, json: async () => ({ status: 'success', data: {} }) }; },
  };
  testCtx.window = testCtx;
  vm.createContext(testCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../static/js/emby-links.js'), 'utf8'), testCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../static/js/dashboard/utils.js'), 'utf8'), testCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../static/js/dashboard/widgets.js'), 'utf8'), testCtx);

  // When tasks is empty and only pt_pushes exists (no t115), render idle empty state, NOT pt_pushes
  testCtx.DashboardDownloadsOverview.applyData({
    configured_clients: 1, online_clients: 1, dl_speed: 0, up_speed: 0,
    downloading: 0, seeding: 0, paused: 0,
    tasks: [],
    pt_pushes: [{ id: 99, title: 'Should.Not.Render.In.Downloads', site_name: 'MTeam', status: 'pushed' }],
    transfers_115: { items: [] },
  });
  const listEl = byId['dl-overview-list'];
  assert.equal(listEl.children.length, 1);
  assert.equal(listEl.children[0].dataset.dlKey, 'empty:idle');

  // When t115 items exist while tasks is empty, render t115 directly (ignoring pt_pushes)
  testCtx.DashboardDownloadsOverview.applyData({
    configured_clients: 1, online_clients: 1, dl_speed: 0, up_speed: 0,
    downloading: 0, seeding: 0, paused: 0,
    tasks: [],
    pt_pushes: [{ id: 99, title: 'Should.Not.Render.In.Downloads', site_name: 'MTeam', status: 'pushed' }],
    transfers_115: { items: [{ id: 7, title: '115.Transfer.Item', status: 'completed' }] },
  });
  assert.equal(listEl.children.length, 1);
  assert.equal(listEl.children[0].dataset.dlKey, 't115:t115:7');
});

test('dashboard.css hides bento tab panels and preserves scrollable subpanel lists in compact heights', () => {
  const css = fs.readFileSync(
    path.join(__dirname, '../static/css/dashboard.css'),
    'utf8'
  );
  const indexTpl = fs.readFileSync(
    path.join(__dirname, '../templates/index.html'),
    'utf8'
  );

  // Explicit !important hidden override for flex/grid bento containers and [hidden] attribute
  const hiddenOverrideMatch = css.match(/\.dash-subs-kpis\.hidden[\s\S]*?\{([^}]*)\}/);
  assert.ok(hiddenOverrideMatch, 'expected .dash-subs-kpis.hidden override rule');
  const selectorBlock = hiddenOverrideMatch[0].slice(0, hiddenOverrideMatch[0].indexOf('{'));
  for (const sel of [
    '.dash-subs-kpis.hidden',
    '.dash-dl-bar.hidden',
    '.dash-bento-list.hidden',
    '.dash-subs-kpis[hidden]',
    '.dash-dl-bar[hidden]',
    '.dash-bento-list[hidden]',
    '.dash-bento-subpanel[hidden]',
  ]) {
    assert.ok(selectorBlock.includes(sel), `missing selector ${sel} in hidden override rule`);
  }
  assert.match(hiddenOverrideMatch[1], /display:\s*none\s*!important\s*;/);
  assert.match(css, /\.dash-bento-subpanel\.hidden\s*\{\s*display:\s*none\s*!important;\s*\}/);

  // Compact height container queries must not hide .dash-bento-list--scroll
  for (const queryHeader of [
    '@container dash-bento (max-width: 470px) and (max-height: 162px)',
    '@container dash-bento (max-width: 340px) and (max-height: 195px)',
    '@container dash-bento (max-height: 145px)',
  ]) {
    const block = extractContainerBlock(css, queryHeader);
    assert.match(block, /\.dash-bento-list:not\(\.dash-bento-list--scroll\)\s*\{\s*display:\s*none;\s*\}/);
    assert.doesNotMatch(block, /(^|[\s{;])\.dash-bento-list\s*\{\s*display:\s*none;\s*\}/);
  }

  // Cache-bust tokens bumped with -tabfix1
  assert.match(indexTpl, /dashboard\.css\?v=\{\{\s*asset_version\s*\}\}-b2x3-p2-calposter-dlnoflicker-upload115-nouploadpt-bento2-dashhist1-nocal1-tabfix1"/);
  assert.match(indexTpl, /widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261225-recentv7-20261229-extposter-calposter-dlnoflicker-upload115-nouploadpt-bento2-dashhist1-nocal1-tabfix1"/);
});

test('switchSubsCardView and switchDownloadsCardView sync both .hidden class and native hidden property', () => {
  const makeEl = (id, attrs = {}) => {
    const classes = new Set();
    const el = {
      id,
      hidden: false,
      innerHTML: '',
      textContent: '',
      className: '',
      style: {},
      dataset: {},
      children: [],
      attributes: new Map(Object.entries(attrs)),
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) {
          const on = force === undefined ? !classes.has(c) : Boolean(force);
          if (on) classes.add(c);
          else classes.delete(c);
        },
      },
      getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; },
      setAttribute(k, v) { this.attributes.set(k, String(v)); },
      appendChild(ch) { this.children.push(ch); return ch; },
    };
    return el;
  };

  const subsBtns = [
    makeEl('btn-subs-active', { 'data-subs-view': 'active' }),
    makeEl('btn-subs-history', { 'data-subs-view': 'history' }),
  ];
  const dlBtns = [
    makeEl('btn-dl-tasks', { 'data-dl-view': 'tasks' }),
    makeEl('btn-dl-u115', { 'data-dl-view': 'upload115' }),
  ];
  const byId = {
    'subs-kpis-bar': makeEl('subs-kpis-bar'),
    'subs-overview-list': makeEl('subs-overview-list'),
    'subs-history-panel': makeEl('subs-history-panel'),
    'dl-speed-bar': makeEl('dl-speed-bar'),
    'dl-overview-list': makeEl('dl-overview-list'),
    'dl-u115-panel': makeEl('dl-u115-panel'),
  };
  byId['subs-history-panel'].classList.add('hidden');
  byId['subs-history-panel'].hidden = true;
  byId['dl-u115-panel'].classList.add('hidden');
  byId['dl-u115-panel'].hidden = true;

  const testCtx = {
    console, URL, URLSearchParams,
    setTimeout: () => 0, clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: id => byId[id] || null,
      querySelectorAll: sel => {
        if (sel === '[data-subs-view]') return subsBtns;
        if (sel === '[data-dl-view]') return dlBtns;
        return [];
      },
      createElement: tag => makeEl(tag),
      createTextNode: text => ({ textContent: String(text) }),
      body: makeEl('body'),
    },
    autoFitPosterGrid() {}, autoFitLibraryHeight() {}, showToast() {},
    async fetch() { return { ok: true, status: 200, json: async () => ({ status: 'success', data: { items: [] } }) }; },
  };
  testCtx.window = testCtx;
  vm.createContext(testCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../static/js/emby-links.js'), 'utf8'), testCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../static/js/dashboard/utils.js'), 'utf8'), testCtx);
  vm.runInContext(fs.readFileSync(path.join(__dirname, '../static/js/dashboard/widgets.js'), 'utf8'), testCtx);

  // Subscriptions: active -> history -> active
  testCtx.switchSubsCardView('history');
  assert.equal(byId['subs-kpis-bar'].classList.contains('hidden'), true);
  assert.equal(byId['subs-kpis-bar'].hidden, true);
  assert.equal(byId['subs-overview-list'].classList.contains('hidden'), true);
  assert.equal(byId['subs-overview-list'].hidden, true);
  assert.equal(byId['subs-history-panel'].classList.contains('hidden'), false);
  assert.equal(byId['subs-history-panel'].hidden, false);

  testCtx.switchSubsCardView('active');
  assert.equal(byId['subs-kpis-bar'].classList.contains('hidden'), false);
  assert.equal(byId['subs-kpis-bar'].hidden, false);
  assert.equal(byId['subs-overview-list'].classList.contains('hidden'), false);
  assert.equal(byId['subs-overview-list'].hidden, false);
  assert.equal(byId['subs-history-panel'].classList.contains('hidden'), true);
  assert.equal(byId['subs-history-panel'].hidden, true);

  // Downloads: tasks -> upload115 -> tasks
  testCtx.switchDownloadsCardView('upload115');
  assert.equal(byId['dl-speed-bar'].classList.contains('hidden'), true);
  assert.equal(byId['dl-speed-bar'].hidden, true);
  assert.equal(byId['dl-overview-list'].classList.contains('hidden'), true);
  assert.equal(byId['dl-overview-list'].hidden, true);
  assert.equal(byId['dl-u115-panel'].classList.contains('hidden'), false);
  assert.equal(byId['dl-u115-panel'].hidden, false);

  testCtx.switchDownloadsCardView('tasks');
  assert.equal(byId['dl-speed-bar'].classList.contains('hidden'), false);
  assert.equal(byId['dl-speed-bar'].hidden, false);
  assert.equal(byId['dl-overview-list'].classList.contains('hidden'), false);
  assert.equal(byId['dl-overview-list'].hidden, false);
  assert.equal(byId['dl-u115-panel'].classList.contains('hidden'), true);
  assert.equal(byId['dl-u115-panel'].hidden, true);
});
