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
