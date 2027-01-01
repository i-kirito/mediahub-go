const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

test('Standalone /gaps navigation restored across layout, mobile nav, and dashboard', () => {
  const layout = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');
  const mobileNav = fs.readFileSync(path.join(__dirname, '../static/js/layout-mobile-nav.js'), 'utf8');
  const indexHtml = fs.readFileSync(path.join(__dirname, '../templates/index.html'), 'utf8');
  const detailsJs = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/details.js'), 'utf8');

  assert.match(layout, /'gaps': 'a\[href="\/gaps"\]'/);
  assert.match(layout, /href="\/gaps"[^>]*active_page == 'gaps'/);
  assert.match(layout, /<a href="\/gaps"[^>]*>[\s\S]*缺失管理/);
  assert.doesNotMatch(layout, /href="\/subscriptions\?tab=gaps"/);
  assert.doesNotMatch(layout, /nav_permission_class_any\('subscriptions',\s*'gaps'\)/);
  assert.doesNotMatch(layout, /p === 'gaps'[\s\S]{0,80}effectivePermissions\.push\('subscriptions'\)/);

  assert.match(mobileNav, /gaps:\{i:'fa-puzzle-piece',t:'缺失',u:'\/gaps'\}/);
  assert.doesNotMatch(mobileNav, /\/subscriptions\?tab=gaps/);

  assert.match(indexHtml, /id="subs-gap-pill" href="\/gaps"/);
  assert.doesNotMatch(indexHtml, /\/subscriptions\?tab=gaps/);
  assert.doesNotMatch(detailsJs, /\/subscriptions\?tab=gaps/);
  assert.match(detailsJs, /\['\/gaps', 'fa-puzzle-piece', '缺失管理'\]/);

  // Verify safeNotificationUrl rewrites /subscriptions?tab=gaps -> /gaps while blocking open redirects.
  const fnMatch = layout.match(/function safeNotificationUrl\(value\) \{[\s\S]*?\n        \}/);
  assert.ok(fnMatch, 'safeNotificationUrl must exist in layout.html');
  const ctx = {
    URL,
    window: { location: { origin: 'https://hub.example.com' } },
  };
  vm.runInNewContext(fnMatch[0], ctx);
  assert.equal(ctx.safeNotificationUrl('/subscriptions?tab=gaps&search=Demo&legacy=1'), '/gaps?search=Demo');
  assert.equal(ctx.safeNotificationUrl('/subscriptions?tab=gaps'), '/gaps');
  assert.equal(ctx.safeNotificationUrl('/subscriptions?tab=requests&status=0'), '/requests_admin?status=0');
  assert.equal(ctx.safeNotificationUrl('/gaps?search=Demo'), '/gaps?search=Demo');
  assert.equal(ctx.safeNotificationUrl('//evil.example/gaps'), '');
  assert.equal(ctx.safeNotificationUrl('https://evil.example/gaps'), '');
});

test('gaps.html and gaps-bento.css enforce FBZ data source switcher and zero active backdrop-filter', () => {
  const gapsHtml = fs.readFileSync(path.join(__dirname, '../templates/gaps.html'), 'utf8');
  const quickImportModal = fs.readFileSync(path.join(__dirname, '../templates/gaps_quick_import_modal.html'), 'utf8');
  const gapsCss = fs.readFileSync(path.join(__dirname, '../static/css/gaps-bento.css'), 'utf8');

  assert.match(gapsHtml, /id="gaps-source-badge"/);
  assert.match(gapsHtml, /id="gaps-source-btn-fbz"/);
  assert.match(gapsHtml, /id="gaps-source-btn-self"/);
  assert.match(gapsHtml, /switchGapDataSource\('fbz_native'\)/);
  assert.match(gapsHtml, /switchGapDataSource\('self_scan'\)/);
  assert.match(gapsHtml, /refreshGapCache\(\)/);

  // Zero active backdrop-filter / backdrop-blur across gaps template & CSS.
  assert.doesNotMatch(gapsHtml, /\bbackdrop-blur(?:-sm|-md|-lg|-xl|-2xl|-3xl)?\b/);
  assert.doesNotMatch(quickImportModal, /\bbackdrop-blur(?:-sm|-md|-lg|-xl|-2xl|-3xl)?\b/);
  const backdropDecls = [...gapsCss.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;]+);/g)]
    .map(m => m[1].trim())
    .filter(v => v.toLowerCase() !== 'none');
  assert.deepEqual(backdropDecls, [], `expected zero active backdrop-filter in gaps-bento.css, found: ${backdropDecls.join(', ')}`);
});

test('gaps.html ignoreItemScope classifies record/perfect ignores and startScan locks without double refresh', () => {
  const gapsHtml = fs.readFileSync(path.join(__dirname, '../templates/gaps.html'), 'utf8');

  const fnMatch = gapsHtml.match(/ignoreItemScope\(item\) \{[\s\S]*?\n        \},/);
  assert.ok(fnMatch, 'ignoreItemScope must exist in gaps.html');
  const ctx = {};
  vm.runInNewContext(`const helpers = { ${fnMatch[0]} }; ignoreItemScope = helpers.ignoreItemScope;`, ctx);

  assert.equal(ctx.ignoreItemScope({ type: 'record', season_number: -1, episode_number: -1, target: '全剧集' }), 'series');
  assert.equal(ctx.ignoreItemScope({ type: 'record', season_number: 2, episode_number: 0, target: 'S02 整季' }), 'season');
  assert.equal(ctx.ignoreItemScope({ type: 'record', season_number: 1, episode_number: 2, target: 'S01E02' }), 'episode');
  assert.equal(ctx.ignoreItemScope({ type: 'perfect', id: 'S9', target: '已完结/无缺集' }), 'series');
  assert.equal(ctx.ignoreItemScope({ type: 'record', target: '全剧集' }), 'series');
  assert.equal(ctx.ignoreItemScope({ type: 'record', target: 'S03 整季' }), 'season');
  assert.equal(ctx.ignoreItemScope({ type: 'record', target: 'S01E05' }), 'episode');
  assert.equal(ctx.ignoreItemScope({ type: 'series' }), 'series');
  assert.equal(ctx.ignoreItemScope({ type: 'season' }), 'season');
  assert.equal(ctx.ignoreItemScope({ type: 'episode' }), 'episode');

  assert.match(gapsHtml, /this\.ignoreItemScope\(i\) === this\.ignoreFilter/);
  assert.match(gapsHtml, /x-if="ignoreItemScope\(item\) === 'series'"/);
  assert.match(gapsHtml, /x-if="ignoreItemScope\(item\) === 'season'"/);
  assert.match(gapsHtml, /x-if="ignoreItemScope\(item\) === 'episode'"/);

  // Batch unignore/delete send items only (without redundant ids) and include type.
  assert.doesNotMatch(gapsHtml, /JSON\.stringify\(\{\s*items:\s*payloadItems,\s*ids\s*\}\)/);
  assert.match(gapsHtml, /body:\s*JSON\.stringify\(\{\s*id:\s*item\.id,\s*type:\s*item\.type \|\| 'record',\s*target:\s*item\.target\s*\}\)/);

  // startScan prevents re-entry and avoids triggering checkStatus(true) after fbz_native scan.
  const scanMatch = gapsHtml.match(/async startScan\(\) \{[\s\S]*?\n        \},/);
  assert.ok(scanMatch, 'startScan must exist in gaps.html');
  assert.match(scanMatch[0], /if \(this\.isScanning\) return;/);
  assert.match(scanMatch[0], /await this\.checkStatus\(false\);/);
  assert.doesNotMatch(scanMatch[0], /await this\.checkStatus\(true\);/);
});

test('layout.html and layout-mobile-nav.js hide AdminOnly subscriptions/plugins for non-admin with ["all"]', () => {
  const layout = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');
  const mobileNav = fs.readFileSync(path.join(__dirname, '../static/js/layout-mobile-nav.js'), 'utf8');

  const navScriptMatch = layout.match(/const PERM_NAV_MAP = \{[\s\S]*?hideNavItems\(\);/);
  assert.ok(navScriptMatch, 'layout nav permission script must exist');
  assert.doesNotMatch(navScriptMatch[0], /if \(isAdmin \|\| userPermissions\.includes\('all'\)\)/);
  assert.match(navScriptMatch[0], /ADMIN_ONLY_PERMS/);

  const runMobileNav = (isAdmin, permissions) => {
    const container = { innerHTML: '', classList: { remove() {} } };
    const ctx = {
      document: { getElementById: () => container },
      localStorage: { getItem: () => JSON.stringify(['subscriptions', 'gaps', 'requests_admin']) },
      location: { pathname: '/' },
      window: { __EP_NAV_IS_ADMIN: isAdmin, __EP_NAV_PERMISSIONS: permissions },
    };
    vm.runInNewContext(mobileNav, ctx);
    return container.innerHTML;
  };

  const subAllHtml = runMobileNav(false, ['all']);
  assert.doesNotMatch(subAllHtml, /href="\/subscriptions"/);
  assert.match(subAllHtml, /href="\/gaps"/);
  assert.match(subAllHtml, /href="\/requests_admin"/);

  const subSubsHtml = runMobileNav(false, ['subscriptions', 'gaps']);
  assert.doesNotMatch(subSubsHtml, /href="\/subscriptions"/);
  assert.match(subSubsHtml, /href="\/gaps"/);

  const adminHtml = runMobileNav(true, []);
  assert.match(adminHtml, /href="\/subscriptions"/);
  assert.match(adminHtml, /href="\/gaps"/);
  assert.match(adminHtml, /href="\/requests_admin"/);
});

test('gaps.html and gaps-bento.css support FBZ v0.2.76 series_state filter and completion badges', () => {
  const gapsHtml = fs.readFileSync(path.join(__dirname, '../templates/gaps.html'), 'utf8');
  const gapsCss = fs.readFileSync(path.join(__dirname, '../static/css/gaps-bento.css'), 'utf8');

  // Toolbar segmented control & card badge markup
  assert.match(gapsHtml, /aria-label="剧集完结状态"/);
  assert.match(gapsHtml, /:id="'gaps-series-state-' \+ st\.key"/);
  assert.match(gapsHtml, /selectSeriesState\(st\.key\)/);
  assert.match(gapsHtml, /gaps-series-state-badge/);
  assert.match(gapsHtml, /gaps-series-state-badge--ended/);
  assert.match(gapsHtml, /gaps-series-state-badge--ongoing/);

  // Light/dark CSS definitions with zero active backdrop-filter
  assert.match(gapsCss, /\.gaps-state-seg\s*\{/);
  assert.match(gapsCss, /\.gaps-series-state-badge--ended\s*\{/);
  assert.match(gapsCss, /html\.dark\s+\.gaps-series-state-badge--ended\s*\{/);
  assert.match(gapsCss, /\.gaps-series-state-badge--ongoing\s*\{/);
  assert.match(gapsCss, /html\.dark\s+\.gaps-series-state-badge--ongoing\s*\{/);

  // Execute extracted normalization, filtering, and badge helpers in a VM sandbox
  const normMatch = gapsHtml.match(/normalizeSeriesState\(raw\) \{[\s\S]*?\n        \},/);
  const stateOfMatch = gapsHtml.match(/seriesStateOf\(series\) \{[\s\S]*?\n        \},/);
  const labelMatch = gapsHtml.match(/seriesStateLabel\(series\) \{[\s\S]*?\n        \},/);
  const statsMatch = gapsHtml.match(/get seriesStateStats\(\) \{[\s\S]*?\n        \},/);
  const gapsMatch = gapsHtml.match(/get seriesStateGaps\(\) \{[\s\S]*?\n        \},/);
  assert.ok(normMatch && stateOfMatch && labelMatch && statsMatch && gapsMatch, 'series state helpers must exist in gaps.html');

  const ctx = {};
  vm.runInNewContext(`
    const vmState = {
      activeSeriesState: 'all',
      mediaTypeGaps: [
        { series_id: 's1', series_name: '完结剧', series_status: 'Ended', series_state: 'ended', media_kind: 'tv', gaps: [{ episode: 1 }] },
        { series_id: 's2', series_name: '连载剧', series_status: 'Returning Series', media_kind: 'tv', gaps: [{ episode: 2 }] },
        { series_id: 's3', series_name: '旧缓存剧', media_kind: 'tv', gaps: [{ episode: 3 }] },
        { series_id: 'm1', series_name: '电影系列', media_kind: 'movie', missing_movies: [{ id: 1 }], gaps: [{ id: 1 }] },
      ],
      isMovieFranchise(item) { return item && item.media_kind === 'movie'; },
      ${normMatch[0]}
      ${stateOfMatch[0]}
      ${labelMatch[0]}
      ${statsMatch[0]}
      ${gapsMatch[0]}
    };
    globalThis.vmState = vmState;
  `, ctx);

  const st = ctx.vmState;
  for (const ended of ['Ended', 'canceled', 'cancelled', '已完结', ' 完结 ']) {
    assert.equal(st.normalizeSeriesState(ended), 'ended');
  }
  for (const ongoing of ['Returning Series', 'continuing', 'returning', 'In Production', 'planned', 'pilot', '连载中', '播出中', '更新中']) {
    assert.equal(st.normalizeSeriesState(ongoing), 'ongoing');
  }
  assert.equal(st.normalizeSeriesState(''), '');
  assert.equal(st.normalizeSeriesState('unknown'), '');

  // Badge labels (empty for unknown/legacy and movie franchises)
  assert.equal(st.seriesStateLabel(st.mediaTypeGaps[0]), '已完结');
  assert.equal(st.seriesStateLabel(st.mediaTypeGaps[1]), '连载中');
  assert.equal(st.seriesStateLabel(st.mediaTypeGaps[2]), '');
  assert.equal(st.seriesStateLabel(st.mediaTypeGaps[3]), '');

  // Counts: 3 TV series total, 1 ended, 1 ongoing
  assert.deepEqual(JSON.parse(JSON.stringify(st.seriesStateStats)), [
    { key: 'all', label: '全部剧集', seriesCount: 3 },
    { key: 'ended', label: '已完结', seriesCount: 1 },
    { key: 'ongoing', label: '连载中', seriesCount: 1 },
  ]);

  // Filtering behavior
  st.activeSeriesState = 'all';
  assert.equal(st.seriesStateGaps.length, 4);
  st.activeSeriesState = 'ended';
  assert.deepEqual(Array.from(st.seriesStateGaps.map(x => x.series_id)), ['s1']);
  st.activeSeriesState = 'ongoing';
  assert.deepEqual(Array.from(st.seriesStateGaps.map(x => x.series_id)), ['s2']);
});
