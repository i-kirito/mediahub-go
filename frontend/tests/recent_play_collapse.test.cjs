const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

function loadWidgetsContext(overrides = {}) {
  const utilsCode = fs.readFileSync(
    path.join(__dirname, '../static/js/dashboard/utils.js'),
    'utf8'
  );
  const widgetsCode = fs.readFileSync(
    path.join(__dirname, '../static/js/dashboard/widgets.js'),
    'utf8'
  );

  const storage = new Map();
  const localStorage = {
    getItem: key => (storage.has(key) ? storage.get(key) : null),
    setItem: (key, val) => storage.set(key, String(val)),
    removeItem: key => storage.delete(key),
    _map: storage,
  };

  const elements = overrides.elements || {};
  const fetchCalls = [];
  const ctx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage,
    location: { origin: 'https://hub.example.com', pathname: '/', search: '' },
    document: {
      hidden: false,
      getElementById: id => elements[id] || null,
      createElement: () => ({ style: {}, dataset: {}, classList: { add() {}, remove() {} }, appendChild() {} }),
      createTextNode: text => ({ text }),
      body: { appendChild() {} },
    },
    EmbyLinks: {
      base: 'https://fbz.example.com',
      serverId: 'srv-1',
      style: 'fbz',
      openItem() {},
      openLibrary() {},
    },
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast() {},
    async fetch(url) {
      fetchCalls.push(url);
      const payload = overrides.onFetch ? await overrides.onFetch(url) : { status: 'success', data: [] };
      return { ok: true, status: 200, json: async () => payload };
    },
    _fetchCalls: fetchCalls,
  };
  ctx.window = ctx;
  vm.runInNewContext(utilsCode, ctx);
  vm.runInNewContext(widgetsCode, ctx);
  return ctx;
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
  assert.match(html, /jumpToEmby\('ep-uuid-10'\)/);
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

  // Verify cache version upgrade (v4 ignored, v5 written) and limit=100 request URL.
  ctx.localStorage.setItem('ep_recent_play_cache_all', JSON.stringify({ html: '<div>stale-v4</div>', ts: Date.now(), version: 4 }));
  await ctx.fetchRecentActivity('all');
  await new Promise(resolve => setImmediate(resolve));

  assert.deepEqual(ctx._fetchCalls, ['/api/stats/recent?user_id=all&limit=100']);
  assert.doesNotMatch(recentContainer.innerHTML, /stale-v4/);
  assert.match(recentContainer.innerHTML, /2 集/);
  const savedCache = JSON.parse(ctx.localStorage.getItem('ep_recent_play_cache_all'));
  assert.equal(savedCache.version, 5);

  const indexTpl = fs.readFileSync(path.join(__dirname, '../templates/index.html'), 'utf8');
  assert.match(indexTpl, /dashboard\/widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261224-recentv5/);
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
