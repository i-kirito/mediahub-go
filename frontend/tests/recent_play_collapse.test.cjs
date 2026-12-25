const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

function loadWidgetsContext(overrides = {}) {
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

  const storage = new Map();
  const localStorage = overrides.localStorage || {
    getItem: key => (storage.has(key) ? storage.get(key) : null),
    setItem: (key, val) => storage.set(key, String(val)),
    removeItem: key => storage.delete(key),
    _map: storage,
  };

  const elements = overrides.elements || {};
  const fetchCalls = [];
  const openedUrls = [];
  const toasts = [];
  const linkStyle = overrides.linkStyle || 'fbz';
  const baseUrl = overrides.baseUrl !== undefined
    ? overrides.baseUrl
    : (linkStyle === 'fbz' ? 'https://fbz.example.com' : 'https://emby.example.com');
  const serverId = overrides.serverId !== undefined ? overrides.serverId : 'srv-1';

  const ctx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage,
    location: { origin: 'https://hub.example.com', hostname: 'hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: id => elements[id] || null,
      createElement: () => ({ style: {}, dataset: {}, classList: { add() {}, remove() {} }, appendChild() {} }),
      createTextNode: text => ({ text }),
      body: { appendChild() {} },
    },
    open: (url, target, features) => {
      openedUrls.push({ url, target, features });
    },
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast: (...args) => {
      toasts.push(args);
    },
    async fetch(url) {
      fetchCalls.push(url);
      const payload = overrides.onFetch ? await overrides.onFetch(url) : { status: 'success', data: [] };
      return { ok: true, status: 200, json: async () => payload };
    },
    _fetchCalls: fetchCalls,
    _openedUrls: openedUrls,
    _toasts: toasts,
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(embyLinksCode, ctx);
  vm.runInContext(utilsCode, ctx);
  vm.runInContext(widgetsCode, ctx);
  ctx.EmbyLinks.configure(baseUrl, serverId, linkStyle);
  ctx.setEmbyConfig(ctx.EmbyLinks.base, ctx.EmbyLinks.serverId);
  return ctx;
}

function decodeHtmlEntities(str) {
  return String(str)
    .replace(/&quot;/g, '"')
    .replace(/&#39;/g, "'")
    .replace(/&lt;/g, '<')
    .replace(/&gt;/g, '>')
    .replace(/&amp;/g, '&');
}

function clickRenderedCard(ctx, html, index = 0) {
  const cards = [...html.matchAll(/<div\s+([^>]*class="poster-card[^"]*"[^>]*)>/g)];
  assert.ok(cards[index], `expected poster-card at index ${index}`);
  const attrs = cards[index][1];
  const getAttr = name => {
    const m = attrs.match(new RegExp(`${name}="([^"]*)"`));
    return m ? decodeHtmlEntities(m[1]) : undefined;
  };
  const onclick = getAttr('onclick');
  if (!onclick) return { clicked: false, attrs };
  const dataset = {
    jumpId: getAttr('data-jump-id') || '',
    jumpType: getAttr('data-jump-type') || '',
    jumpUrl: getAttr('data-jump-url') || '',
  };
  const handler = vm.runInContext(`(function () { ${onclick} })`, ctx);
  handler.call({ dataset });
  return { clicked: true, attrs, dataset };
}

test('1. in-range duplicate episode (E10, E09, E09, E08) collapses into 1 card with 3 episodes and newest ItemId E10', () => {
  const ctx = loadWidgetsContext();
  const rows = [
    {
      ItemId: 'ep-uuid-10',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E10',
      DisplayName: 'Demo Show - S01E10',
      ItemType: 'Episode',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-uuid-09',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E09',
      DisplayName: 'Demo Show - S01E09',
      ItemType: 'Episode',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-uuid-09',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E09',
      DisplayName: 'Demo Show - S01E09',
      ItemType: 'Episode',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-uuid-08',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E08',
      DisplayName: 'Demo Show - S01E08',
      ItemType: 'Episode',
      UserName: 'alice',
    },
  ];

  const collapsed = ctx.collapseRecentConsecutive(rows);
  assert.equal(collapsed.length, 1);
  assert.equal(collapsed[0].ItemId, 'ep-uuid-10');
  assert.equal(collapsed[0]._recentDistinctEpisodeCount, 3);
  assert.equal(collapsed[0]._recentRepeatCount, 4);
  assert.equal(ctx.recentDisplayName(collapsed[0]), 'Demo Show · S01E08-E10');

  const html = ctx.buildRecentHtml(rows);
  assert.match(html, /3 集/);
  assert.match(html, /Demo Show · S01E08-E10/);
  assert.match(html, /data-jump-id="series-uuid-1"/);
  assert.match(html, /data-jump-type="Series"/);
  assert.match(html, /onclick="jumpToEmby\(this\.dataset\.jumpId, this\.dataset\.jumpType, this\.dataset\.jumpUrl\)"/);
  const clickRes = clickRenderedCard(ctx, html);
  assert.equal(clickRes.clicked, true);
  assert.equal(ctx._openedUrls.length, 1);
  assert.equal(ctx._openedUrls[0].url, 'https://fbz.example.com/tv/series-uuid-1');
});

test('2. multi-user interleaved playback keeps newest position per group and merges across gaps', () => {
  const ctx = loadWidgetsContext();
  const rows = [
    { ItemId: 'ep-uuid-10', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E10', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'movie-uuid-x', ItemName: 'MovieX', DisplayName: 'MovieX', ItemType: 'Movie', UserName: 'bob' },
    { ItemId: 'ep-uuid-09', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E09', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-08', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E08', ItemType: 'Episode', UserName: 'alice' },
  ];

  const collapsed = ctx.collapseRecentConsecutive(rows);
  assert.equal(collapsed.length, 2);

  assert.equal(collapsed[0].UserName, 'alice');
  assert.equal(collapsed[0].ItemId, 'ep-uuid-10');
  assert.equal(collapsed[0]._recentDistinctEpisodeCount, 3);
  assert.equal(ctx.recentDisplayName(collapsed[0]), 'Demo Show · S01E08-E10');

  assert.equal(collapsed[1].UserName, 'bob');
  assert.equal(collapsed[1].ItemId, 'movie-uuid-x');
  assert.equal(collapsed[1]._recentDistinctEpisodeCount, 0);
  assert.equal(collapsed[1]._recentRepeatCount, 1);
  assert.equal(ctx.recentDisplayName(collapsed[1]), 'MovieX');
});

test('3. skipped episodes, 3-digit episodes, and cross-season viewing merge with tuple min/max titles', () => {
  const ctx = loadWidgetsContext();

  const skipped = ctx.collapseRecentConsecutive([
    { ItemId: 'ep-uuid-08', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E08', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-10', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E10', ItemType: 'Episode', UserName: 'alice' },
  ]);
  assert.equal(skipped.length, 1);
  assert.equal(skipped[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(skipped[0]), 'Demo Show · S01E08-E10');

  const threeDigits = ctx.collapseRecentConsecutive([
    { ItemId: 'ep-uuid-105', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E105', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-08', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E08', ItemType: 'Episode', UserName: 'alice' },
  ]);
  assert.equal(threeDigits.length, 1);
  assert.equal(ctx.recentDisplayName(threeDigits[0]), 'Demo Show · S01E08-E105');

  const crossSeason = ctx.collapseRecentConsecutive([
    { ItemId: 'ep-uuid-s2e1', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S02E01', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-s1e12', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E12', ItemType: 'Episode', UserName: 'alice' },
  ]);
  assert.equal(crossSeason.length, 1);
  assert.equal(crossSeason[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(crossSeason[0]), 'Demo Show · S01E12-S02E01');
});

test('4. Season 0 specials preserve season === 0 without falsy drop', () => {
  const ctx = loadWidgetsContext();
  const specials = ctx.collapseRecentConsecutive([
    {
      ItemId: 'ep-uuid-sp2',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ParentIndexNumber: 0,
      IndexNumber: 2,
      ItemName: 'Special 2',
      ItemType: 'Episode',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-uuid-sp1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S00E01',
      ItemType: 'Episode',
      UserName: 'alice',
    },
  ]);

  assert.equal(specials.length, 1);
  assert.equal(specials[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(specials[0]), 'Demo Show · S00E01-E02');
});

test('5. different users watching the same episode keep separate cards', () => {
  const ctx = loadWidgetsContext();
  const collapsed = ctx.collapseRecentConsecutive([
    { ItemId: 'ep-uuid-09', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E09', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-09', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E09', ItemType: 'Episode', UserName: 'bob' },
  ]);

  assert.equal(collapsed.length, 2);
  assert.equal(collapsed[0].UserName, 'alice');
  assert.equal(collapsed[1].UserName, 'bob');
});

test('6. single episode replayed 3 times renders ×3 badge and keeps original single-episode title', () => {
  const ctx = loadWidgetsContext();
  const rows = [
    { ItemId: 'ep-uuid-09', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E09 - Episode Nine', DisplayName: 'Demo Show - S01E09 - Episode Nine', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-09', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E09 - Episode Nine', DisplayName: 'Demo Show - S01E09 - Episode Nine', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-09', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E09 - Episode Nine', DisplayName: 'Demo Show - S01E09 - Episode Nine', ItemType: 'Episode', UserName: 'alice' },
  ];

  const collapsed = ctx.collapseRecentConsecutive(rows);
  assert.equal(collapsed.length, 1);
  assert.equal(collapsed[0]._recentDistinctEpisodeCount, 1);
  assert.equal(collapsed[0]._recentRepeatCount, 3);
  assert.equal(ctx.recentDisplayName(collapsed[0]), 'Demo Show - S01E09 - Episode Nine');

  const html = ctx.buildRecentHtml(rows);
  assert.match(html, /×3/);
  assert.doesNotMatch(html, /集<\/span>/);
  assert.match(html, /Demo Show - S01E09 - Episode Nine/);
});

test('7. interleaved same movie deduplicates to ×2 while distinct movies stay separate', () => {
  const ctx = loadWidgetsContext();
  const rows = [
    { ItemId: 'movie-uuid-x', ItemName: 'MovieX', DisplayName: 'MovieX', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'ep-uuid-01', SeriesId: 'series-uuid-1', SeriesName: 'Demo Show', ItemName: 'Demo Show - S01E01', ItemType: 'Episode', UserName: 'bob' },
    { ItemId: 'movie-uuid-y', ItemName: 'MovieY', DisplayName: 'MovieY', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'movie-uuid-x', ItemName: 'MovieX', DisplayName: 'MovieX', ItemType: 'Movie', UserName: 'alice' },
  ];

  const collapsed = ctx.collapseRecentConsecutive(rows);
  assert.equal(collapsed.length, 3);
  assert.equal(collapsed[0].UserName, 'alice');
  assert.equal(collapsed[0].ItemId, 'movie-uuid-x');
  assert.equal(collapsed[0]._recentRepeatCount, 2);
  assert.equal(collapsed[0]._recentDistinctEpisodeCount, 0);

  assert.equal(collapsed[1].UserName, 'bob');
  assert.equal(collapsed[1].ItemId, 'ep-uuid-01');

  assert.equal(collapsed[2].UserName, 'alice');
  assert.equal(collapsed[2].ItemId, 'movie-uuid-y');
  assert.equal(collapsed[2]._recentRepeatCount, 1);

  const html = ctx.buildRecentHtml(rows);
  assert.match(html, /×2/);
});

test('8. collapsed output survives JSON.stringify / JSON.parse round-trip and handles unnumbered episodes & fallback keys', async () => {
  const recentContainer = { innerHTML: '' };
  const ctx = loadWidgetsContext({
    elements: { 'recent-container': recentContainer },
    onFetch: async () => ({
      status: 'success',
      data: [
        { ItemId: 'ep-uuid-a', PosterItemId: 'series-uuid-2', SeriesName: 'Demo Show', ItemName: '特别篇 上', ItemType: 'Episode', UserName: 'alice' },
        { ItemId: 'ep-uuid-b', PosterItemId: 'series-uuid-2', SeriesName: 'Demo Show', ItemName: '特别篇 下', ItemType: 'Episode', UserName: 'alice' },
      ],
    }),
  });

  // Verify recentSeriesKey 3-tier priority.
  assert.equal(
    ctx.recentSeriesKey({ ItemId: 'ep-1', SeriesId: 'series-uuid-1', PosterItemId: 'other-id', ItemType: 'Episode', ItemName: 'Demo Show - S01E01' }),
    'id:series-uuid-1'
  );
  assert.equal(
    ctx.recentSeriesKey({ ItemId: 'ep-1', PosterItemId: 'series-uuid-2', ItemType: 'Episode', ItemName: '无后缀标题' }),
    'id:series-uuid-2'
  );
  assert.equal(
    ctx.recentSeriesKey({ ItemId: 'ep-1', PosterItemId: 'ep-1', ItemType: 'Episode', ItemName: 'Demo Show - S01E01' }),
    'name:demo show'
  );
  assert.equal(
    ctx.recentSeriesKey({ ItemId: 'mov-1', PosterItemId: 'poster-1', ItemType: 'Movie', ItemName: 'MovieX' }),
    ''
  );

  // Unnumbered distinct episodes fall back to series title without NaN/undefined, and JSON round-trip loses nothing.
  const unnumbered = [
    { ItemId: 'ep-uuid-a', PosterItemId: 'series-uuid-2', SeriesName: 'Demo Show', ItemName: '特别篇 上', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-a', PosterItemId: 'series-uuid-2', SeriesName: 'Demo Show', ItemName: '特别篇 上', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-uuid-b', PosterItemId: 'series-uuid-2', SeriesName: 'Demo Show', ItemName: '特别篇 下', ItemType: 'Episode', UserName: 'alice' },
  ];
  const collapsed = ctx.collapseRecentConsecutive(unnumbered);
  assert.equal(collapsed.length, 1);
  assert.equal(collapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(collapsed[0]._recentRepeatCount, 3);

  const serialized = JSON.stringify(collapsed);
  const parsed = JSON.parse(serialized);
  assert.equal(parsed.length, collapsed.length);
  assert.deepEqual(Object.keys(parsed[0]).sort(), Object.keys(collapsed[0]).sort());
  for (const [k, val] of Object.entries(collapsed[0])) {
    assert.notEqual(typeof val, 'function', `unexpected function field ${k}`);
    assert.ok(val === null || typeof val !== 'object', `unexpected nested object/Set/Map field ${k}`);
    assert.equal(parsed[0][k], val, `round-trip mismatch for field ${k}`);
  }
  const display = ctx.recentDisplayName(parsed[0]);
  assert.equal(display, 'Demo Show');
  assert.doesNotMatch(display, /NaN|undefined/);

  // Verify cache version upgrade (v6 ignored, v7 written) and limit=100 request URL.
  ctx.localStorage.setItem('ep_recent_play_cache_all', JSON.stringify({ html: '<div>stale-v6</div>', ts: Date.now(), version: 6 }));
  await ctx.fetchRecentActivity('all');
  await new Promise(resolve => setImmediate(resolve));

  assert.deepEqual(ctx._fetchCalls, ['/api/stats/recent?user_id=all&limit=100']);
  assert.doesNotMatch(recentContainer.innerHTML, /stale-v6/);
  assert.match(recentContainer.innerHTML, /2 集/);
  const savedCache = JSON.parse(ctx.localStorage.getItem('ep_recent_play_cache_all'));
  assert.equal(savedCache.version, 7);

  const indexTpl = fs.readFileSync(path.join(__dirname, '../templates/index.html'), 'utf8');
  assert.match(indexTpl, /dashboard\/widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261225-recentv7/);
  const layoutTpl = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');
  assert.match(layoutTpl, /static\/js\/emby-links\.js\?v=20261225-fbzfromurl/);
});

test('9. Chinese episode markers extract series titles, bridge across wash-replaced records, and do not misclassify movies', () => {
  const ctx = loadWidgetsContext();

  // Unmapped Chinese episode titles without SeriesId/SeriesName collapse into 1 card with series title.
  const cytRows = [
    { ItemId: 'old-ep-95', ItemName: '沧元图 - 第95集', DisplayName: '沧元图 - 第95集', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'old-ep-94', ItemName: '沧元图 - 第94集', DisplayName: '沧元图 - 第94集', ItemType: 'Episode', UserName: 'alice' },
  ];
  const cytCollapsed = ctx.collapseRecentConsecutive(cytRows);
  assert.equal(cytCollapsed.length, 1);
  assert.equal(cytCollapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(cytCollapsed[0]), '沧元图');

  // Variety/anime rows misclassified as Movie by backend still collapse when Chinese episode markers are present.
  const varietyRows = [
    { ItemId: 'old-var-3', ItemName: '快乐再出发 - 第3期', DisplayName: '快乐再出发 - 第3期', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'old-var-2', ItemName: '快乐再出发 · 第2期', DisplayName: '快乐再出发 · 第2期', ItemType: 'Movie', UserName: 'alice' },
  ];
  const varietyCollapsed = ctx.collapseRecentConsecutive(varietyRows);
  assert.equal(varietyCollapsed.length, 1);
  assert.equal(varietyCollapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(varietyCollapsed[0]), '快乐再出发');

  // Bridge new record with SeriesId/SeriesName and older wash-replaced record without SeriesId/SeriesName (both orders).
  const bridgedNewFirst = ctx.collapseRecentConsecutive([
    { ItemId: 'new-ep-95', SeriesId: 'series-cyt', SeriesName: '沧元图', ItemName: '沧元图 - 第95集', DisplayName: '沧元图 - 第95集', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'old-ep-94', ItemName: '沧元图 - 第94集', DisplayName: '沧元图 - 第94集', ItemType: 'Movie', UserName: 'alice' },
  ]);
  assert.equal(bridgedNewFirst.length, 1);
  assert.equal(bridgedNewFirst[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(bridgedNewFirst[0]), '沧元图');

  const bridgedOldFirst = ctx.collapseRecentConsecutive([
    { ItemId: 'old-ep-95', ItemName: '沧元图 - 第95集', DisplayName: '沧元图 - 第95集', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'new-ep-94', SeriesId: 'series-cyt', SeriesName: '沧元图', ItemName: '沧元图 - 第94集', DisplayName: '沧元图 - 第94集', ItemType: 'Episode', UserName: 'alice' },
  ]);
  assert.equal(bridgedOldFirst.length, 1);
  assert.equal(bridgedOldFirst[0].SeriesId, 'series-cyt');
  assert.equal(bridgedOldFirst[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(bridgedOldFirst[0]), '沧元图');

  // Movies containing "第" must never be misclassified as series or merged together, nor audio items.
  const movies = [
    { ItemId: 'mov-1', ItemName: '第一滴血', DisplayName: '第一滴血', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'mov-2', ItemName: '第九区', DisplayName: '第九区', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'mov-3', ItemName: '第36个故事', DisplayName: '第36个故事', ItemType: 'Movie', UserName: 'alice' },
    { ItemId: 'aud-1', ItemName: '有声书 - 第1集', DisplayName: '有声书 - 第1集', ItemType: 'Audio', UserName: 'alice' },
    { ItemId: 'aud-2', ItemName: '有声书 - 第2集', DisplayName: '有声书 - 第2集', ItemType: 'Audio', UserName: 'alice' },
  ];
  for (const row of movies) {
    assert.equal(ctx.recentIsSeriesEntry(row), false, `expected non-series for ${row.ItemName}`);
  }
  const movieCollapsed = ctx.collapseRecentConsecutive(movies);
  assert.equal(movieCollapsed.length, 5);
});

test('10. series-mapped legacy rows (ItemId === SeriesId) and legacy S5, Ep6 / s01 e07 formats deduplicate episodes without ×N collision', () => {
  const ctx = loadWidgetsContext();

  // Legacy "S5, Ep6" format with ItemId === SeriesId merges as 2 distinct episodes, not ×2.
  const legacyEpRows = [
    {
      ItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S5, Ep6 - Title A',
      DisplayName: 'Demo Show - S5, Ep6 - Title A',
      ItemType: 'Episode',
      UserName: 'alice',
    },
    {
      ItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S5, Ep5 - Title B',
      DisplayName: 'Demo Show - S5, Ep5 - Title B',
      ItemType: 'Episode',
      UserName: 'alice',
    },
  ];
  const legacyEpCollapsed = ctx.collapseRecentConsecutive(legacyEpRows);
  assert.equal(legacyEpCollapsed.length, 1);
  assert.equal(legacyEpCollapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(legacyEpCollapsed[0]), 'Demo Show · S05E05-E06');
  const legacyEpHtml = ctx.buildRecentHtml(legacyEpRows);
  assert.match(legacyEpHtml, /2 集/);
  assert.doesNotMatch(legacyEpHtml, /×2/);

  // Legacy lowercase spaced "s01 e07" / "s01 e06" format without SeriesName extracts title and episode range.
  const spacedRows = [
    { ItemId: 'ep-s1e7', ItemName: 'Space Show — s01 e07 - Finale', DisplayName: 'Space Show — s01 e07 - Finale', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'ep-s1e6', ItemName: 'Space Show – s01 e06 - Penultimate', DisplayName: 'Space Show – s01 e06 - Penultimate', ItemType: 'Episode', UserName: 'alice' },
  ];
  const spacedCollapsed = ctx.collapseRecentConsecutive(spacedRows);
  assert.equal(spacedCollapsed.length, 1);
  assert.equal(spacedCollapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(spacedCollapsed[0]), 'Space Show · S01E06-E07');

  // ItemId === SeriesId with Chinese episode numbers: distinct episodes -> 2 集, replayed same episode -> ×2.
  const cnDistinctRows = [
    { ItemId: 'series-uuid-2', SeriesId: 'series-uuid-2', SeriesName: '沧元图', ItemName: '沧元图 - 第95集', DisplayName: '沧元图 - 第95集', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'series-uuid-2', SeriesId: 'series-uuid-2', SeriesName: '沧元图', ItemName: '沧元图 - 第94集', DisplayName: '沧元图 - 第94集', ItemType: 'Episode', UserName: 'alice' },
  ];
  const cnDistinctCollapsed = ctx.collapseRecentConsecutive(cnDistinctRows);
  assert.equal(cnDistinctCollapsed.length, 1);
  assert.equal(cnDistinctCollapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(cnDistinctCollapsed[0]), '沧元图');
  const cnDistinctHtml = ctx.buildRecentHtml(cnDistinctRows);
  assert.match(cnDistinctHtml, /2 集/);
  assert.doesNotMatch(cnDistinctHtml, /×2/);

  const cnReplayRows = [
    { ItemId: 'series-uuid-2', SeriesId: 'series-uuid-2', SeriesName: '沧元图', ItemName: '沧元图 - 第95集', DisplayName: '沧元图 - 第95集', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'series-uuid-2', SeriesId: 'series-uuid-2', SeriesName: '沧元图', ItemName: '沧元图 - 第95集', DisplayName: '沧元图 - 第95集', ItemType: 'Episode', UserName: 'alice' },
  ];
  const cnReplayCollapsed = ctx.collapseRecentConsecutive(cnReplayRows);
  assert.equal(cnReplayCollapsed.length, 1);
  assert.equal(cnReplayCollapsed[0]._recentDistinctEpisodeCount, 1);
  assert.equal(cnReplayCollapsed[0]._recentRepeatCount, 2);
  assert.equal(ctx.recentDisplayName(cnReplayCollapsed[0]), '沧元图 - 第95集');
  const cnReplayHtml = ctx.buildRecentHtml(cnReplayRows);
  assert.match(cnReplayHtml, /×2/);
  assert.doesNotMatch(cnReplayHtml, /2 集/);

  // ItemId === SeriesId with unnumbered specials falls back to normalized title token -> 2 集.
  const specialRows = [
    { ItemId: 'series-uuid-3', SeriesId: 'series-uuid-3', SeriesName: 'Demo Show', ItemName: 'Demo Show - 特别篇 上', DisplayName: 'Demo Show - 特别篇 上', ItemType: 'Episode', UserName: 'alice' },
    { ItemId: 'series-uuid-3', SeriesId: 'series-uuid-3', SeriesName: 'Demo Show', ItemName: 'Demo Show - 特别篇 下', DisplayName: 'Demo Show - 特别篇 下', ItemType: 'Episode', UserName: 'alice' },
  ];
  const specialCollapsed = ctx.collapseRecentConsecutive(specialRows);
  assert.equal(specialCollapsed.length, 1);
  assert.equal(specialCollapsed[0]._recentDistinctEpisodeCount, 2);
  assert.equal(ctx.recentDisplayName(specialCollapsed[0]), 'Demo Show');
  const specialHtml = ctx.buildRecentHtml(specialRows);
  assert.match(specialHtml, /2 集/);
  assert.doesNotMatch(specialHtml, /×2/);
});

test('11. FBZ native episode cards open /tv/{seriesId} with or without ItemUrl, and episode-only UUIDs use /api/library/open', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });

  // Without ItemUrl: uses SeriesId and type Series -> /tv/{seriesId}.
  const rowsNoUrl = [
    {
      ItemId: 'ep-uuid-10',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E10',
      DisplayName: 'Demo Show - S01E10',
      ItemType: 'Episode',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-uuid-09',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E09',
      DisplayName: 'Demo Show - S01E09',
      ItemType: 'Episode',
      UserName: 'alice',
    },
  ];
  const htmlNoUrl = ctx.buildRecentHtml(rowsNoUrl);
  clickRenderedCard(ctx, htmlNoUrl);
  assert.equal(ctx._openedUrls[0].url, 'https://fbz.example.com/tv/series-uuid-1');
  assert.doesNotMatch(ctx._openedUrls[0].url, /\/movie\/ep-uuid-10/);

  // With ItemUrl (different host): rewrites host while keeping /tv/{seriesId}.
  const rowsWithUrl = [
    {
      ItemId: 'ep-uuid-10',
      PosterItemId: 'series-uuid-1',
      SeriesId: 'series-uuid-1',
      SeriesName: 'Demo Show',
      ItemName: 'Demo Show - S01E10',
      DisplayName: 'Demo Show - S01E10',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.other.example/tv/series-uuid-1',
      UserName: 'alice',
    },
  ];
  const htmlWithUrl = ctx.buildRecentHtml(rowsWithUrl);
  clickRenderedCard(ctx, htmlWithUrl);
  assert.equal(ctx._openedUrls[1].url, 'https://fbz.example.com/tv/series-uuid-1');

  // Episode UUID only (no SeriesId, no distinct PosterItemId, no ItemUrl): falls back to /api/library/open/{epId}.
  const epOnlyRows = [
    {
      ItemId: 'ep-uuid-only',
      ItemName: 'Demo Show - S01E01',
      DisplayName: 'Demo Show - S01E01',
      ItemType: 'Episode',
      UserName: 'alice',
    },
  ];
  const htmlEpOnly = ctx.buildRecentHtml(epOnlyRows);
  clickRenderedCard(ctx, htmlEpOnly);
  assert.equal(
    ctx._openedUrls[2].url,
    '/api/library/open/ep-uuid-only?name=Demo+Show&media_type=Episode&server_id=srv-1'
  );
});

test('12. EmbyLinks.fromUrl preserves FBZ route types, rewrites host, and rejects dangerous schemes', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });

  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/tv/series-uuid-1'),
    'https://fbz.example.com/tv/series-uuid-1'
  );
  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/collection/col-uuid-1'),
    'https://fbz.example.com/collection/col-uuid-1'
  );
  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/album/album-uuid-1'),
    'https://fbz.example.com/album/album-uuid-1'
  );
  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/book/book-uuid-1'),
    'https://fbz.example.com/book/book-uuid-1'
  );
  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/library/lib-uuid-1'),
    'https://fbz.example.com/library/lib-uuid-1'
  );
  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/movie/mov-uuid-1'),
    'https://fbz.example.com/movie/mov-uuid-1'
  );
  assert.equal(
    ctx.EmbyLinks.fromUrl('https://fbz.other.example/unknown/path', 'series-uuid-2', 'Series'),
    'https://fbz.example.com/tv/series-uuid-2'
  );
  assert.equal(ctx.EmbyLinks.fromUrl('javascript:alert(1)'), '#');
  assert.equal(ctx.EmbyLinks.fromUrl('javascript:alert(1)', 'series-uuid-2', 'Series'), '#');
  assert.equal(ctx.EmbyLinks.item('album-1', '', 'MusicAlbum'), 'https://fbz.example.com/album/album-1');
  assert.equal(ctx.EmbyLinks.item('book-1', '', 'AudioBook'), 'https://fbz.example.com/book/book-1');
});

test('13. cross-wash bridged card uses backfilled SeriesId/ItemUrl instead of unmapped legacy numeric ItemId', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const rows = [
    {
      ItemId: '2188663',
      ItemName: '沧元图 - 第95集',
      DisplayName: '沧元图 - 第95集',
      ItemType: 'Movie',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-cyt-94',
      SeriesId: 'series-cyt',
      SeriesName: '沧元图',
      ItemName: '沧元图 - 第94集',
      DisplayName: '沧元图 - 第94集',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.example.com/tv/series-cyt',
      UserName: 'alice',
    },
  ];

  const html = ctx.buildRecentHtml(rows);
  const res = clickRenderedCard(ctx, html);
  assert.equal(res.clicked, true);
  assert.equal(ctx._openedUrls.length, 1);
  assert.equal(ctx._openedUrls[0].url, 'https://fbz.example.com/tv/series-cyt');
});

test('14. unmapped legacy numeric rows degrade cleanly in FBZ mode while staying clickable in Emby mode', () => {
  const fbzCtx = loadWidgetsContext({ linkStyle: 'fbz' });
  const numericRows = [
    {
      ItemId: '9999999',
      ItemName: 'Legacy Movie',
      DisplayName: 'Legacy Movie',
      ItemType: 'Movie',
      UserName: 'alice',
    },
    {
      ItemId: '8888888',
      ItemName: '沧元图 - 第90集',
      DisplayName: '沧元图 - 第90集',
      ItemType: 'Episode',
      UserName: 'alice',
    },
  ];

  assert.equal(fbzCtx.recentJumpTarget(numericRows[0]), null);
  assert.equal(fbzCtx.recentJumpTarget(numericRows[1]), null);

  const fbzHtml = fbzCtx.buildRecentHtml(numericRows);
  assert.match(fbzHtml, /class="poster-card cursor-default"/);
  assert.doesNotMatch(fbzHtml, /onclick=/);
  assert.equal(clickRenderedCard(fbzCtx, fbzHtml, 0).clicked, false);
  assert.equal(clickRenderedCard(fbzCtx, fbzHtml, 1).clicked, false);
  assert.equal(fbzCtx._openedUrls.length, 0);

  // In Emby mode, legacy numeric IDs remain directly clickable via Emby hash router.
  const embyCtx = loadWidgetsContext({ linkStyle: 'emby' });
  const embyHtml = embyCtx.buildRecentHtml([numericRows[0]]);
  const embyRes = clickRenderedCard(embyCtx, embyHtml, 0);
  assert.equal(embyRes.clicked, true);
  assert.equal(embyCtx._openedUrls.length, 1);
  assert.equal(embyCtx._openedUrls[0].url, 'https://emby.example.com/web/index.html#!/item?id=9999999&serverId=srv-1');
});

test('15. inline onclick uses dataset only so quotes and backslashes in ItemId cannot break JS syntax, and storage errors do not crash fetchRecentActivity', async () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const trickyRows = [
    {
      ItemId: "ep-'1\\x",
      ItemName: 'Tricky Movie',
      DisplayName: 'Tricky Movie',
      ItemType: 'Movie',
      UserName: 'alice',
    },
  ];
  const html = ctx.buildRecentHtml(trickyRows);
  assert.match(html, /onclick="jumpToEmby\(this\.dataset\.jumpId, this\.dataset\.jumpType, this\.dataset\.jumpUrl\)"/);
  assert.doesNotMatch(html, /jumpToEmby\('/);
  const res = clickRenderedCard(ctx, html);
  assert.equal(res.clicked, true);
  assert.equal(ctx._openedUrls.length, 1);
  assert.equal(ctx._openedUrls[0].url, "https://fbz.example.com/movie/ep-'1%5Cx");

  // Unconfigured baseUrl displays dynamic serverLabel in toast warning.
  const emptyCtx = loadWidgetsContext({ linkStyle: 'fbz', baseUrl: '' });
  emptyCtx.jumpToEmby('mov-1');
  assert.equal(emptyCtx._toasts.length, 1);
  assert.equal(emptyCtx._toasts[0][0], 'warning');
  assert.match(emptyCtx._toasts[0][1], /FBZ/);

  // localStorage.setItem throwing QuotaExceededError must not turn container into error state.
  const recentContainer = { innerHTML: '' };
  const quotaCtx = loadWidgetsContext({
    elements: { 'recent-container': recentContainer },
    localStorage: {
      getItem: () => null,
      setItem: () => { throw new Error('QuotaExceededError'); },
      removeItem: () => {},
    },
    onFetch: async () => ({
      status: 'success',
      data: [{ ItemId: 'mov-uuid-1', ItemName: 'Quota Safe', ItemType: 'Movie', UserName: 'alice' }],
    }),
  });
  await quotaCtx.fetchRecentActivity('all');
  await new Promise(resolve => setImmediate(resolve));
  assert.match(recentContainer.innerHTML, /Quota Safe/);
  assert.doesNotMatch(recentContainer.innerHTML, /加载失败/);
});

test('16. real backend episode-level ItemUrl (tv/ep or misclassified movie/ep) falls back to /api/library/open instead of 404', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const rows = [
    {
      ItemId: 'ep-uuid-only',
      ItemName: 'Demo Show - S01E01',
      DisplayName: 'Demo Show - S01E01',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.example.com/tv/ep-uuid-only',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-uuid-cn',
      ItemName: '沧元图 - 第95集',
      DisplayName: '沧元图 - 第95集',
      ItemType: 'Movie',
      ItemUrl: 'https://fbz.example.com/movie/ep-uuid-cn',
      UserName: 'bob',
    },
  ];

  const html = ctx.buildRecentHtml(rows);
  const res0 = clickRenderedCard(ctx, html, 0);
  assert.equal(res0.clicked, true);
  assert.equal(
    ctx._openedUrls[0].url,
    '/api/library/open/ep-uuid-only?name=Demo+Show&media_type=Episode&server_id=srv-1'
  );

  const res1 = clickRenderedCard(ctx, html, 1);
  assert.equal(res1.clicked, true);
  assert.equal(
    ctx._openedUrls[1].url,
    `/api/library/open/ep-uuid-cn?name=${encodeURIComponent('沧元图')}&media_type=Episode&server_id=srv-1`
  );
});

test('17. cross-wash bridged card replaces stale episode ItemUrl with backfilled SeriesId/ItemUrl', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const rows = [
    {
      ItemId: 'ep-stale-95',
      SeriesId: '',
      ItemName: '沧元图 - 第95集',
      DisplayName: '沧元图 - 第95集',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.example.com/tv/ep-stale-95',
      UserName: 'alice',
    },
    {
      ItemId: 'ep-live-94',
      SeriesId: 'series-cyt',
      SeriesName: '沧元图',
      ItemName: '沧元图 - 第94集',
      DisplayName: '沧元图 - 第94集',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.example.com/tv/series-cyt',
      UserName: 'alice',
    },
  ];

  const html = ctx.buildRecentHtml(rows);
  const res = clickRenderedCard(ctx, html, 0);
  assert.equal(res.clicked, true);
  assert.equal(ctx._openedUrls.length, 1);
  assert.equal(ctx._openedUrls[0].url, 'https://fbz.example.com/tv/series-cyt');
  assert.doesNotMatch(ctx._openedUrls[0].url, /ep-stale-95/);

  // Also verify when earlier row only backfills SeriesId without ItemUrl: stale episode ItemUrl is still rejected.
  const rowsNoBackfillUrl = [
    {
      ItemId: 'ep-stale-96',
      SeriesId: '',
      ItemName: '凡人修仙传 - 第10集',
      DisplayName: '凡人修仙传 - 第10集',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.example.com/tv/ep-stale-96',
      UserName: 'bob',
    },
    {
      ItemId: 'ep-live-95',
      SeriesId: 'series-frxxz',
      SeriesName: '凡人修仙传',
      ItemName: '凡人修仙传 - 第9集',
      DisplayName: '凡人修仙传 - 第9集',
      ItemType: 'Episode',
      UserName: 'bob',
    },
  ];
  const html2 = ctx.buildRecentHtml(rowsNoBackfillUrl);
  const res2 = clickRenderedCard(ctx, html2, 0);
  assert.equal(res2.clicked, true);
  assert.equal(ctx._openedUrls.length, 2);
  assert.equal(ctx._openedUrls[1].url, 'https://fbz.example.com/tv/series-frxxz');
});

test('18. Season entries use distinct PosterItemId for /tv/{posterId} and fall back to /api/library/open with media_type=Season', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const rows = [
    {
      ItemId: 'season-uuid-1',
      PosterItemId: 'series-uuid-s1',
      ItemName: 'Demo Show - Season 1',
      DisplayName: 'Demo Show - Season 1',
      ItemType: 'Season',
      ItemUrl: 'https://fbz.example.com/tv/season-uuid-1',
      UserName: 'alice',
    },
    {
      ItemId: 'season-uuid-only',
      ItemName: 'Orphan Show',
      DisplayName: 'Orphan Show',
      ItemType: 'Season',
      ItemUrl: 'https://fbz.example.com/tv/season-uuid-only',
      UserName: 'bob',
    },
  ];

  const html = ctx.buildRecentHtml(rows);
  const res0 = clickRenderedCard(ctx, html, 0);
  assert.equal(res0.clicked, true);
  assert.equal(ctx._openedUrls[0].url, 'https://fbz.example.com/tv/series-uuid-s1');

  const res1 = clickRenderedCard(ctx, html, 1);
  assert.equal(res1.clicked, true);
  assert.equal(
    ctx._openedUrls[1].url,
    '/api/library/open/season-uuid-only?name=Orphan+Show&media_type=Season&server_id=srv-1'
  );
});

test('19. episode titles with asterisk (*) and special characters open /api/library/open via jumpToEmby', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const rows = [
    {
      ItemId: 'ep-uuid-lucky',
      ItemName: 'Lucky*Star - S01E01',
      DisplayName: 'Lucky*Star - S01E01',
      ItemType: 'Episode',
      ItemUrl: 'https://fbz.example.com/tv/ep-uuid-lucky',
      UserName: 'alice',
    },
    {
      ItemId: "ep-uuid-(jojo)'!*1",
      ItemName: "JoJo's Bizarre Adventure! (2012) *Part 1* - S01E01",
      DisplayName: "JoJo's Bizarre Adventure! (2012) *Part 1* - S01E01",
      ItemType: 'Episode',
      UserName: 'bob',
    },
  ];

  const html = ctx.buildRecentHtml(rows);
  const res0 = clickRenderedCard(ctx, html, 0);
  assert.equal(res0.clicked, true);
  assert.equal(
    ctx._openedUrls[0].url,
    '/api/library/open/ep-uuid-lucky?name=Lucky*Star&media_type=Episode&server_id=srv-1'
  );

  const res1 = clickRenderedCard(ctx, html, 1);
  assert.equal(res1.clicked, true);
  assert.equal(
    ctx._openedUrls[1].url,
    "/api/library/open/ep-uuid-(jojo)'!*1?name=JoJo%27s+Bizarre+Adventure%21+%282012%29+*Part+1*&media_type=Episode&server_id=srv-1"
  );

  // Path traversal segments in /api/library/open/ must still be rejected.
  const openedBefore = ctx._openedUrls.length;
  ctx.jumpToEmby('', 'Episode', '/api/library/open/..?name=bad');
  ctx.jumpToEmby('', 'Episode', '/api/library/open/.?name=bad');
  assert.equal(ctx._openedUrls.length, openedBefore);
});

test('20. unmapped legacy numeric IDs with dangerous or numeric ItemUrl degrade to null and cursor-default in FBZ mode', () => {
  const ctx = loadWidgetsContext({ linkStyle: 'fbz' });
  const rows = [
    {
      ItemId: '9999999',
      ItemName: 'Legacy Dangerous',
      DisplayName: 'Legacy Dangerous',
      ItemType: 'Movie',
      ItemUrl: 'javascript:alert(1)',
      UserName: 'alice',
    },
    {
      ItemId: '9999999',
      ItemName: 'Legacy Numeric URL',
      DisplayName: 'Legacy Numeric URL',
      ItemType: 'Movie',
      ItemUrl: 'https://fbz.example.com/movie/9999999',
      UserName: 'bob',
    },
  ];

  assert.equal(ctx.recentJumpTarget(rows[0]), null);
  assert.equal(ctx.recentJumpTarget(rows[1]), null);

  const html = ctx.buildRecentHtml(rows);
  assert.match(html, /class="poster-card cursor-default"/);
  assert.doesNotMatch(html, /onclick=/);
  assert.equal(clickRenderedCard(ctx, html, 0).clicked, false);
  assert.equal(clickRenderedCard(ctx, html, 1).clicked, false);
  assert.equal(ctx._openedUrls.length, 0);
});
