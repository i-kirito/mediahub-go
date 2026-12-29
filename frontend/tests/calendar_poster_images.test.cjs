const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const UTILS_PATH = path.join(ROOT, 'static/js/dashboard/utils.js');
const WIDGETS_PATH = path.join(ROOT, 'static/js/dashboard/widgets.js');
const DETAILS_PATH = path.join(ROOT, 'static/js/dashboard/details.js');
const EMBY_LINKS_PATH = path.join(ROOT, 'static/js/emby-links.js');
const DASHBOARD_CSS_PATH = path.join(ROOT, 'static/css/dashboard.css');
const INDEX_HTML_PATH = path.join(ROOT, 'templates/index.html');
const CALENDAR_HTML_PATH = path.join(ROOT, 'templates/calendar.html');
const TAILWIND_CSS_PATH = path.join(ROOT, 'static/css/tailwind.min.css');

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add(...names) { for (const n of names) set.add(n); },
    remove(...names) { for (const n of names) set.delete(n); },
    toggle(name, force) {
      if (force === undefined) {
        if (set.has(name)) { set.delete(name); return false; }
        set.add(name); return true;
      }
      if (force) set.add(name);
      else set.delete(name);
      return Boolean(force);
    },
    contains(name) { return set.has(name); },
    toString() { return [...set].join(' '); },
  };
}

function makeEl(id, extra = {}) {
  return {
    id,
    innerHTML: '',
    textContent: '',
    className: '',
    src: '',
    style: { setProperty() {}, removeProperty() {} },
    dataset: {},
    classList: makeClassList(),
    setAttribute() {},
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 200, height: 120 }),
    focus() {},
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener() {},
    ...extra,
  };
}

function createDashboardContext({ fetchImpl, elements = {} }) {
  const embyLinksCode = fs.readFileSync(EMBY_LINKS_PATH, 'utf8');
  const utilsCode = fs.readFileSync(UTILS_PATH, 'utf8');
  const widgetsCode = fs.readFileSync(WIDGETS_PATH, 'utf8');
  const detailsCode = fs.readFileSync(DETAILS_PATH, 'utf8');

  const ctx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    setInterval: () => 0,
    clearInterval: () => {},
    requestAnimationFrame: fn => fn(),
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    sessionStorage: { getItem: () => '[]', setItem() {} },
    location: { origin: 'https://hub.example.invalid', hostname: 'hub.example.invalid', pathname: '/', search: '' },
    innerWidth: 1440,
    innerHeight: 900,
    document: {
      readyState: 'complete',
      hidden: false,
      activeElement: null,
      body: { style: { overflow: '' }, appendChild() {} },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
      createElement: () => makeEl('tmp'),
      createTextNode: text => ({ text }),
    },
    autoFitPosterGrid() {},
    autoFitLibraryHeight() {},
    showToast() {},
    fetch: fetchImpl,
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(embyLinksCode, ctx, { filename: 'emby-links.js' });
  vm.runInContext(utilsCode, ctx, { filename: 'dashboard/utils.js' });
  vm.runInContext(widgetsCode, ctx, { filename: 'dashboard/widgets.js' });
  vm.runInContext(detailsCode, ctx, { filename: 'dashboard/details.js' });
  return ctx;
}

function createCalendarPageContext() {
  const html = fs.readFileSync(CALENDAR_HTML_PATH, 'utf8');
  const scriptMatch = html.match(/<script\b[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(scriptMatch, 'calendar.html must contain an inline script');
  const elements = {
    'calendar-server-subtitle': makeEl('calendar-server-subtitle'),
    'calendar-grid': makeEl('calendar-grid'),
    'mobile-day-nav': makeEl('mobile-day-nav'),
    'detail-modal': makeEl('detail-modal', { classList: makeClassList(['hidden', 'opacity-0']) }),
    'modal-container': makeEl('modal-container', { classList: makeClassList(['scale-95']) }),
    'm-title': makeEl('m-title'),
    'm-episode-label': makeEl('m-episode-label'),
    'm-poster': makeEl('m-poster'),
    'm-date-val': makeEl('m-date-val'),
    'm-description': makeEl('m-description'),
    'm-progress-badge': makeEl('m-progress-badge', { classList: makeClassList(['hidden']) }),
    'm-episodes-section': makeEl('m-episodes-section', { classList: makeClassList(['hidden']) }),
    'm-status-badge': makeEl('m-status-badge'),
    'm-actions': makeEl('m-actions'),
  };
  const ctx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    document: {
      hidden: false,
      addEventListener() {},
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    EmbyLinks: { base: 'https://media.example.invalid', serverLabel: 'DemoServer', openItem() {} },
    showToast() {},
    innerWidth: 1440,
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(scriptMatch[1], ctx, { filename: 'calendar.html#inline' });
  return { ctx, elements };
}

test('resolveDashboardPosterUrl and resolveCalendarPosterSources pass through internal proxy/static paths and normalize TMDB/external URLs', () => {
  const ctx = createDashboardContext({ fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({}) }) });

  // 1. Internal /api/proxy/ and /static/ MUST pass through untouched (never wrapped in tmdb_poster)
  const fbzProxy = '/api/proxy/image/11111111-2222-3333-4444-555555555555/primary';
  assert.equal(ctx.resolveDashboardPosterUrl(fbzProxy, 'w185'), fbzProxy);
  assert.equal(ctx.resolveDashboardPosterUrl('/static/img/custom-cover.png', 'w185'), '/static/img/custom-cover.png');
  assert.equal(ctx.resolveDashboardPosterUrl('/Items/uuid-abc/Images/Primary?api_key=leak', 'w185'), '/api/proxy/image/uuid-abc/primary');

  // 2. TMDB relative path and full image.tmdb.org URL route through /api/proxy/tmdb_poster
  assert.equal(ctx.resolveDashboardPosterUrl('/synthPoster01.jpg', 'w185'), '/api/proxy/tmdb_poster?path=%2FsynthPoster01.jpg&size=w185');
  assert.equal(
    ctx.resolveDashboardPosterUrl('https://image.tmdb.org/t/p/w500/synthPoster02.jpg', 'w342'),
    '/api/proxy/tmdb_poster?path=%2FsynthPoster02.jpg&size=w342'
  );

  // 3. External URLs: Bangumi http:// upgraded to https://; Douban https:// proxied; untrusted dropped
  assert.equal(
    ctx.resolveDashboardPosterUrl('http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg', 'w185'),
    '/api/proxy/external_poster?url=' + encodeURIComponent('https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg')
  );
  assert.equal(
    ctx.resolveDashboardPosterUrl('https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg', 'w185'),
    '/api/proxy/external_poster?url=' + encodeURIComponent('https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg')
  );
  assert.equal(ctx.resolveDashboardPosterUrl('http://evil.example/bad.jpg', 'w185'), '');
  assert.equal(ctx.resolveDashboardPosterUrl('/api/proxy/../secret', 'w185'), '');

  // 4. In-library FBZ show with empty poster_path resolves to /api/proxy/image/<uuid>/primary
  const inLibFbz = ctx.resolveCalendarPosterSources({
    series_id: '11111111-2222-3333-4444-555555555555',
    series_name: 'Synthetic Show A',
    status: 'ready',
    in_library: true,
    poster_path: '',
  });
  assert.equal(inLibFbz.hasPoster, true);
  assert.equal(inLibFbz.primary, fbzProxy);
  assert.equal(inLibFbz.fallback, '');

  // 5. In-library Emby show with TMDB poster_path keeps bidirectional fallback
  const inLibEmby = ctx.resolveCalendarPosterSources({
    series_id: '42001',
    series_name: 'Synthetic Show B',
    status: 'ready',
    in_library: true,
    poster_path: '/synthPosterB2.jpg',
  });
  assert.equal(inLibEmby.hasPoster, true);
  assert.equal(inLibEmby.primary, '/api/proxy/image/42001/primary');
  assert.equal(inLibEmby.fallback, '/api/proxy/tmdb_poster?path=%2FsynthPosterB2.jpg&size=w185');

  // 6. Un-ingested missing/upcoming show prefers TMDB poster_path with optional series_id fallback
  const uningested = ctx.resolveCalendarPosterSources({
    series_name: 'Synthetic Show C',
    status: 'missing',
    in_library: false,
    poster_path: '/synthPosterC3.jpg',
    series_id: '42003',
  });
  assert.equal(uningested.hasPoster, true);
  assert.equal(uningested.primary, '/api/proxy/tmdb_poster?path=%2FsynthPosterC3.jpg&size=w185');
  assert.equal(uningested.fallback, '/api/proxy/image/42003/primary');

  // 7. Truly missing poster falls back to /static/img/logo-app-2.png
  const emptyShow = ctx.resolveCalendarPosterSources({
    series_name: 'Synthetic Show Empty',
    status: 'upcoming',
    poster_path: '',
  });
  assert.equal(emptyShow.hasPoster, false);
  assert.equal(emptyShow.primary, '/static/img/logo-app-2.png');

  // 8. One-shot error handler tries fallback once, then guards onerror=null and falls back to placeholder
  const fakeImg = {
    src: inLibEmby.primary,
    dataset: { fallbackPoster: inLibEmby.fallback },
    style: {},
    onerror: () => {},
  };
  ctx.handleDashboardCalendarPosterError(fakeImg);
  assert.equal(fakeImg.src, inLibEmby.fallback);
  assert.equal(fakeImg.dataset.fallbackTried, '1');
  assert.notEqual(fakeImg.onerror, null);

  ctx.handleDashboardCalendarPosterError(fakeImg);
  assert.equal(fakeImg.src, '/static/img/logo-app-2.png');
  assert.equal(fakeImg.onerror, null);
  assert.equal(fakeImg.style.objectFit, 'contain');
  assert.equal(fakeImg.style.padding, '8px');
});

test('dashboard calendar detail modal (details.js) renders real proxy posters instead of placeholder logo', async () => {
  const modalEls = {};
  for (const id of [
    'dashboard-detail-modal', 'dashboard-detail-panel', 'dashboard-detail-body',
    'dashboard-detail-refresh', 'dashboard-detail-periods', 'dashboard-detail-footer',
    'dashboard-detail-icon', 'dashboard-detail-title', 'dashboard-detail-subtitle',
    'dashboard-detail-kicker', 'dashboard-detail-updated',
  ]) {
    modalEls[id] = makeEl(id);
  }

  const fbzUUID = '11111111-2222-3333-4444-555555555555';
  const calendarPayload = {
    status: 'success',
    date_range: '12/14 - 12/20',
    days: [
      {
        date: '2026-12-16',
        weekday_cn: '周三',
        is_today: true,
        items: [
          {
            series_id: fbzUUID,
            series_name: 'Synthetic Show A',
            season: 1,
            episode: 4,
            status: 'ready',
            in_library: true,
            poster_path: '',
            poster_url: `/api/proxy/image/${fbzUUID}/primary`,
          },
          {
            series_id: '',
            series_name: 'Synthetic Show B',
            season: 1,
            episode: 5,
            status: 'missing',
            in_library: false,
            poster_path: '/synthPosterB5.jpg',
          },
          {
            series_id: '',
            series_name: 'Synthetic Show C',
            season: 1,
            episode: 6,
            status: 'upcoming',
            in_library: false,
            poster_path: 'http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg',
          },
          {
            series_id: '',
            series_name: 'Synthetic Show D',
            season: 1,
            episode: 7,
            status: 'upcoming',
            in_library: false,
            poster_path: '',
          },
        ],
      },
    ],
  };

  const ctx = createDashboardContext({
    elements: modalEls,
    fetchImpl: async url => {
      assert.match(String(url), /^\/api\/calendar\/weekly\?/);
      return { ok: true, status: 200, json: async () => calendarPayload };
    },
  });

  ctx.openDashboardDetail('calendar', makeEl('card'));
  await new Promise(resolve => setImmediate(resolve));

  const bodyHtml = modalEls['dashboard-detail-body'].innerHTML;
  assert.match(bodyHtml, new RegExp(`src="/api/proxy/image/${fbzUUID}/primary"`), 'FBZ in-library show must render media-server proxy poster');
  assert.match(bodyHtml, /src="\/api\/proxy\/tmdb_poster\?path=%2FsynthPosterB5\.jpg&amp;size=w185"/, 'TMDB missing show must route through tmdb_poster proxy');
  assert.match(bodyHtml, /src="\/api\/proxy\/external_poster\?url=https%3A%2F%2Flain\.bgm\.tv%2F/, 'Bangumi http URL must upgrade to https via external_poster proxy');
  assert.doesNotMatch(bodyHtml, /https:\/\/image\.tmdb\.org/, 'must never emit direct image.tmdb.org URLs');
  assert.doesNotMatch(bodyHtml, /tmdb_poster\?path=%2Fapi%2Fproxy/, 'must never wrap /api/proxy/ inside tmdb_poster');
  // Only the truly posterless Synthetic Show D uses placeholder logo
  const placeholderMatches = bodyHtml.match(/<img src="\/static\/img\/logo-app-2\.png"/g) || [];
  assert.equal(placeholderMatches.length, 1, 'only genuinely posterless item should start on placeholder logo');
});

test('dashboard today calendar card (widgets.js) and subscriptions card preserve /api/proxy/ paths and render un-ingested TMDB posters', async () => {
  const todayContainer = makeEl('calendar-today-container');
  const renderedImgs = [];
  todayContainer.querySelectorAll = () => renderedImgs;

  const subsEls = {
    'calendar-today-container': todayContainer,
    'subs-overview-list': makeEl('subs-overview-list'),
    'subs-kpi-active': makeEl('subs-kpi-active'),
    'subs-kpi-total': makeEl('subs-kpi-total'),
    'subs-kpi-split': makeEl('subs-kpi-split'),
    'subs-kpi-sites': makeEl('subs-kpi-sites'),
    'subs-kpi-sites-tile': makeEl('subs-kpi-sites-tile'),
    'subs-pt-pill': makeEl('subs-pt-pill'),
    'subs-gap-pill': makeEl('subs-gap-pill'),
  };

  const fbzUUID = 'aaaaaaaa-bbbb-cccc-dddd-eeeeeeeeeeee';
  const ctx = createDashboardContext({
    elements: subsEls,
    fetchImpl: async url => {
      if (String(url).startsWith('/api/calendar/weekly')) {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            status: 'success',
            days: [{
              date: '2026-12-16',
              is_today: true,
              items: [
                { series_id: fbzUUID, series_name: 'Synthetic Show A', season: 1, episode: 2, status: 'ready', in_library: true, poster_url: `/api/proxy/image/${fbzUUID}/primary`, poster_path: '/synthPosterA2.jpg' },
                { series_id: '', series_name: 'Synthetic Show B', season: 1, episode: 3, status: 'today', in_library: false, poster_path: '/synthPosterB3.jpg' },
                { series_id: '', series_name: 'Synthetic Show Empty', season: 1, episode: 4, status: 'today', in_library: false, poster_path: '' },
              ],
            }],
          }),
        };
      }
      return {
        ok: true,
        status: 200,
        json: async () => ({
          status: 'success',
          data: {
            active: 3, total: 3, movies: 1, tv: 2,
            pt_sites_enabled: 1, pt_sites_total: 1, pt_rss_enabled: true,
            subscriptions: [
              { id: 1, title: 'Synthetic Sub FBZ', media_type: 'tv', season: 1, poster_path: `/api/proxy/image/${fbzUUID}/primary` },
              { id: 2, title: 'Synthetic Sub Static', media_type: 'movie', year: 2026, poster_path: '/static/img/custom-poster.png' },
              { id: 3, title: 'Synthetic Sub BGM', media_type: 'tv', season: 1, poster_path: 'http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg' },
            ],
            pt_pushes: [],
          },
        }),
      };
    },
  });

  await ctx.fetchTodayCalendar();
  const todayHtml = todayContainer.innerHTML;
  assert.match(todayHtml, new RegExp(`data-calendar-src="/api/proxy/image/${fbzUUID}/primary\\?w=240&amp;q=70"`));
  assert.match(todayHtml, /data-calendar-tmdb="\/api\/proxy\/tmdb_poster\?path=%2FsynthPosterA2\.jpg&amp;size=w185"/);
  assert.match(todayHtml, /data-calendar-src="\/api\/proxy\/tmdb_poster\?path=%2FsynthPosterB3\.jpg&amp;size=w185"/);
  assert.doesNotMatch(todayHtml, /https:\/\/image\.tmdb\.org/);

  await ctx.fetchSubscriptionsOverview();
  const subsHtml = subsEls['subs-overview-list'].innerHTML;
  assert.match(subsHtml, new RegExp(`src="/api/proxy/image/${fbzUUID}/primary"`), 'FBZ proxy poster must pass through untouched');
  assert.match(subsHtml, /src="\/static\/img\/custom-poster\.png"/, 'static asset path must pass through untouched');
  assert.match(subsHtml, /src="\/api\/proxy\/external_poster\?url=https%3A%2F%2Flain\.bgm\.tv%2F/, 'Bangumi http URL must upgrade to https');
  assert.doesNotMatch(subsHtml, /tmdb_poster\?path=%2Fapi%2Fproxy/, 'must never wrap /api/proxy/ into tmdb_poster');
  assert.doesNotMatch(subsHtml, /tmdb_poster\?path=%2Fstatic%2F/, 'must never wrap /static/ into tmdb_poster');
});

test('full calendar page (calendar.html) resolves FBZ/Emby, TMDB w342, external URLs, and passthrough proxy paths consistently', () => {
  const { ctx } = createCalendarPageContext();
  const fbzUUID = '11111111-2222-3333-4444-555555555555';

  // Passthrough /api/proxy/ and /static/
  const passProxy = ctx.resolveCalendarPoster({ poster_path: `/api/proxy/image/${fbzUUID}/primary`, status: 'upcoming' });
  assert.equal(passProxy.primary, `/api/proxy/image/${fbzUUID}/primary`);
  assert.equal(passProxy.hasPoster, true);

  const passStatic = ctx.resolveCalendarPoster({ poster_path: '/static/img/demo.png', status: 'upcoming' });
  assert.equal(passStatic.primary, '/static/img/demo.png');
  assert.equal(passStatic.hasPoster, true);

  // In-library FBZ UUID show with TMDB fallback
  const fbzReady = ctx.resolveCalendarPoster({
    series_id: fbzUUID,
    status: 'ready',
    in_library: true,
    poster_path: '/synthPoster01.jpg',
  });
  assert.equal(fbzReady.primary, `/api/proxy/image/${fbzUUID}/primary`);
  assert.equal(fbzReady.fallback, '/api/proxy/tmdb_poster?path=%2FsynthPoster01.jpg&size=w342');
  assert.equal(fbzReady.hasPoster, true);

  // Un-ingested TMDB show routes through /api/proxy/tmdb_poster (never direct image.tmdb.org)
  const tmdbMissing = ctx.resolveCalendarPoster({
    status: 'missing',
    poster_path: '/synthPoster02.jpg',
  });
  assert.equal(tmdbMissing.primary, '/api/proxy/tmdb_poster?path=%2FsynthPoster02.jpg&size=w342');
  assert.equal(tmdbMissing.hasPoster, true);

  // External Bangumi http:// upgraded to https:// via external_poster
  const bgm = ctx.resolveCalendarPoster({
    status: 'upcoming',
    poster_path: 'http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg',
  });
  assert.equal(bgm.primary, '/api/proxy/external_poster?url=' + encodeURIComponent('https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg'));

  // Truly missing falls back to /static/img/logo-app-2.png
  const empty = ctx.resolveCalendarPoster({ status: 'upcoming', poster_path: '' });
  assert.equal(empty.primary, '/static/img/logo-app-2.png');
  assert.equal(empty.hasPoster, false);

  // Un-ingested show with backend w185 poster_url + poster_path + series_id keeps w342 primary and series_id fallback
  const w342WithFallback = ctx.resolveCalendarPoster({
    status: 'missing',
    in_library: false,
    poster_path: '/synthPoster01.jpg',
    poster_url: '/api/proxy/tmdb_poster?path=%2FsynthPoster01.jpg&size=w185',
    series_id: '42001',
  });
  assert.equal(w342WithFallback.primary, '/api/proxy/tmdb_poster?path=%2FsynthPoster01.jpg&size=w342');
  assert.equal(w342WithFallback.fallback, '/api/proxy/image/42001/primary');
  assert.equal(w342WithFallback.hasPoster, true);

  // In-library show with stale TMDB poster_url prioritizes media-server proxy image over TMDB
  const inLibPriority = ctx.resolveCalendarPoster({
    series_id: fbzUUID,
    status: 'ready',
    in_library: true,
    poster_url: '/api/proxy/tmdb_poster?path=%2FsynthPoster01.jpg&size=w185',
    poster_path: '/synthPoster01.jpg',
  });
  assert.equal(inLibPriority.primary, `/api/proxy/image/${fbzUUID}/primary`);
  assert.equal(inLibPriority.fallback, '/api/proxy/tmdb_poster?path=%2FsynthPoster01.jpg&size=w342');
  assert.equal(inLibPriority.hasPoster, true);

  // mergeCalendarDayItems: un-ingested (TMDB poster_url) merged with in-library (UUID series_id + proxy poster_url)
  const mergedItems = ctx.mergeCalendarDayItems([
    {
      series_name: 'Merge Priority Show',
      tmdb_id: '88001',
      series_id: '42001',
      season: 1,
      episode: 5,
      air_date: '2026-12-16',
      status: 'upcoming',
      in_library: false,
      poster_path: '/synthMerge01.jpg',
      poster_url: '/api/proxy/tmdb_poster?path=%2FsynthMerge01.jpg&size=w185',
    },
    {
      series_name: 'Merge Priority Show',
      series_id: fbzUUID,
      season: 1,
      episode: 5,
      air_date: '2026-12-16',
      status: 'ready',
      in_library: true,
      poster_url: `/api/proxy/image/${fbzUUID}/primary`,
    },
  ]);
  assert.equal(mergedItems.length, 1);
  assert.equal(mergedItems[0].series_id, fbzUUID);
  assert.equal(mergedItems[0].poster_url, `/api/proxy/image/${fbzUUID}/primary`);
  const mergedPoster = ctx.resolveCalendarPoster(mergedItems[0]);
  assert.equal(mergedPoster.primary, `/api/proxy/image/${fbzUUID}/primary`);
  assert.equal(mergedPoster.fallback, '/api/proxy/tmdb_poster?path=%2FsynthMerge01.jpg&size=w342');
});

test('all frontend poster resolvers (utils.js, details.js fallback, widgets.js fallback, calendar.html) reject traversal/non-allowlisted paths and accept valid encoded proxy URLs', async () => {
  const { ctx: calCtx } = createCalendarPageContext();
  const dashCtx = createDashboardContext({ fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({}) }) });

  const badUrls = [
    '/api/proxy/image/../primary',
    '/api/proxy/image/./primary',
    '/api/proxy/image/0/primary',
    '/api/proxy/image/foo..bar/primary',
    '/api/proxy/image/%2e%2e/primary',
    '/api/proxy/image/valid-id/primary?evil=1',
    '/api/proxy/clear_cache',
    '/Items/../Images/Primary',
    '/Items/./Images/Primary',
    '/Items/0/Images/Primary',
    '/Items/foo..bar/Images/Primary',
    'https://emby.local/Items/../Images/Primary',
    'https://emby.local/Items/0/Images/Primary',
    '/api/proxy/external_poster?url=http://evil.example/x.jpg',
    '/api/proxy/tmdb_poster?path=%2Fa.jpg&size=w185',
    '/static/img/../secret.png',
    '/static/img/%2e%2e/secret.png',
    '/static/js/app.js',
  ];

  const validTmdbEncoded = '/api/proxy/tmdb_poster?path=%2FsynthValid01.jpg&size=w185';
  const validBgmEncoded = '/api/proxy/external_poster?url=' + encodeURIComponent('http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg');
  const expectedBgmUpgraded = '/api/proxy/external_poster?url=' + encodeURIComponent('https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg');

  for (const bad of badUrls) {
    assert.equal(dashCtx.resolveDashboardPosterUrl(bad, 'w185'), '', `utils.js must reject ${bad}`);
    assert.equal(calCtx.resolveCalendarPosterPathToUrl(bad, 'w342'), '', `calendar.html must reject ${bad}`);
    assert.equal(dashCtx.resolveWidgetPosterFallback(bad, 'w185'), '', `widgets.js fallback must reject ${bad}`);
  }

  // Valid encoded proxy URLs pass and normalize size / upgrade http->https
  assert.equal(dashCtx.resolveDashboardPosterUrl(validTmdbEncoded, 'w185'), '/api/proxy/tmdb_poster?path=%2FsynthValid01.jpg&size=w185');
  assert.equal(calCtx.resolveCalendarPosterPathToUrl(validTmdbEncoded, 'w342'), '/api/proxy/tmdb_poster?path=%2FsynthValid01.jpg&size=w342');
  assert.equal(dashCtx.resolveWidgetPosterFallback(validTmdbEncoded, 'w185'), '/api/proxy/tmdb_poster?path=%2FsynthValid01.jpg&size=w185');

  assert.equal(dashCtx.resolveDashboardPosterUrl(validBgmEncoded, 'w185'), expectedBgmUpgraded);
  assert.equal(calCtx.resolveCalendarPosterPathToUrl(validBgmEncoded, 'w342'), expectedBgmUpgraded);
  assert.equal(dashCtx.resolveWidgetPosterFallback(validBgmEncoded, 'w185'), expectedBgmUpgraded);

  // Reject unsafe series_id values (., .., 0, foo..bar) across utils.js and calendar.html
  for (const badId of ['..', '.', '0', 'foo..bar']) {
    const dashRes = dashCtx.resolveCalendarPosterSources({ series_id: badId, status: 'ready', in_library: true, poster_path: '' });
    assert.equal(dashRes.hasPoster, false, `utils.js must reject series_id=${badId}`);
    const calRes = calCtx.resolveCalendarPoster({ series_id: badId, status: 'ready', in_library: true, poster_path: '' });
    assert.equal(calRes.hasPoster, false, `calendar.html must reject series_id=${badId}`);
  }

  // Verify details.js fallback path (when window.resolveDashboardPosterUrl / resolveCalendarPosterSources are absent)
  const detailsCode = fs.readFileSync(DETAILS_PATH, 'utf8');
  const modalEls = {};
  for (const id of [
    'dashboard-detail-modal', 'dashboard-detail-panel', 'dashboard-detail-body',
    'dashboard-detail-refresh', 'dashboard-detail-periods', 'dashboard-detail-footer',
    'dashboard-detail-icon', 'dashboard-detail-title', 'dashboard-detail-subtitle',
    'dashboard-detail-kicker', 'dashboard-detail-updated',
  ]) {
    modalEls[id] = makeEl(id);
  }
  const detailFallbackCtx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    setInterval: () => 0,
    clearInterval: () => {},
    requestAnimationFrame: fn => fn(),
    document: {
      readyState: 'complete',
      hidden: false,
      activeElement: null,
      body: { style: { overflow: '' }, appendChild() {} },
      getElementById: id => modalEls[id] || null,
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
      createElement: () => makeEl('tmp'),
    },
    escapeHtml: s => String(s == null ? '' : s).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch])),
    fetchJSON: async () => ({
      status: 'success',
      date_range: '12/14 - 12/20',
      days: [{
        date: '2026-12-16',
        weekday_cn: '周三',
        is_today: true,
        items: [
          { series_id: '..', series_name: 'Bad ID Show', season: 1, episode: 1, status: 'ready', in_library: true, poster_url: '/api/proxy/clear_cache', poster_path: '/Items/../Images/Primary' },
          { series_id: '42001', series_name: 'InLib Priority Show', season: 1, episode: 2, status: 'ready', in_library: true, poster_url: validTmdbEncoded, poster_path: '/synthValid01.jpg' },
          { series_id: '', series_name: 'Bgm Encoded Show', season: 1, episode: 3, status: 'upcoming', in_library: false, poster_url: validBgmEncoded },
        ],
      }],
    }),
  };
  detailFallbackCtx.window = detailFallbackCtx;
  vm.createContext(detailFallbackCtx);
  vm.runInContext(detailsCode, detailFallbackCtx, { filename: 'dashboard/details.js' });
  detailFallbackCtx.openDashboardDetail('calendar', makeEl('card'));
  await new Promise(resolve => setImmediate(resolve));
  const detailHtml = modalEls['dashboard-detail-body'].innerHTML;
  assert.doesNotMatch(detailHtml, /clear_cache/, 'details.js fallback must reject /api/proxy/clear_cache');
  assert.doesNotMatch(detailHtml, /\/api\/proxy\/image\/\.\./, 'details.js fallback must reject .. series_id');
  assert.match(detailHtml, /src="\/api\/proxy\/image\/42001\/primary"/, 'details.js fallback must prioritize in-library series_id proxy');
  assert.match(detailHtml, /src="\/api\/proxy\/external_poster\?url=https%3A%2F%2Flain\.bgm\.tv%2F/, 'details.js fallback must allow upgraded Bangumi external_poster');

  // Verify widgets.js fallback paths (without window.resolveDashboardPosterUrl / resolveCalendarPosterSources)
  const widgetsCode = fs.readFileSync(WIDGETS_PATH, 'utf8');
  const widgetCalEl = makeEl('calendar-today-container');
  const widgetSubsEl = makeEl('subs-overview-list');
  const widgetFallbackCtx = {
    console,
    URL,
    URLSearchParams,
    setTimeout: () => 0,
    clearTimeout: () => {},
    document: {
      hidden: false,
      getElementById: id => ({
        'calendar-today-container': widgetCalEl,
        'subs-overview-list': widgetSubsEl,
        'subs-kpi-active': makeEl('subs-kpi-active'),
        'subs-kpi-total': makeEl('subs-kpi-total'),
        'subs-kpi-split': makeEl('subs-kpi-split'),
        'subs-kpi-sites': makeEl('subs-kpi-sites'),
        'subs-kpi-sites-tile': makeEl('subs-kpi-sites-tile'),
        'subs-pt-pill': makeEl('subs-pt-pill'),
        'subs-gap-pill': makeEl('subs-gap-pill'),
      }[id] || null),
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    getDashboardSignal: () => ({ aborted: false }),
    escapeHtml: s => String(s == null ? '' : s).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch])),
    fetchJSON: async url => {
      if (String(url).startsWith('/api/calendar/weekly')) {
        return {
          status: 'success',
          days: [{
            date: '2026-12-16',
            is_today: true,
            items: [
              { series_id: '..', emby_id: '.', series_name: 'Unsafe Fallback Ep', season: 1, episode: 1, status: 'ready' },
              { series_id: '0', emby_id: '42009', series_name: 'Safe Fallback Ep', season: 1, episode: 2, status: 'ready' },
            ],
          }],
        };
      }
      return {
        status: 'success',
        data: {
          active: 3, total: 3, movies: 1, tv: 2,
          subscriptions: [
            { id: 1, title: 'Evil Proxy Sub', media_type: 'tv', season: 1, poster_path: '/api/proxy/clear_cache' },
            { id: 2, title: 'Evil Ext Sub', media_type: 'tv', season: 1, poster_path: 'https://evil.example/a.jpg' },
            { id: 3, title: 'Valid Bgm Sub', media_type: 'tv', season: 1, poster_path: 'http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg' },
          ],
          pt_pushes: [],
        },
      };
    },
  };
  widgetFallbackCtx.window = widgetFallbackCtx;
  vm.createContext(widgetFallbackCtx);
  vm.runInContext(widgetsCode, widgetFallbackCtx, { filename: 'dashboard/widgets.js' });
  await widgetFallbackCtx.fetchTodayCalendar();
  assert.doesNotMatch(widgetCalEl.innerHTML, /\/api\/proxy\/image\/\.\./, 'widgets.js calendar fallback must reject ..');
  assert.match(widgetCalEl.innerHTML, /data-calendar-src="\/api\/proxy\/image\/42009\/primary\?w=240&amp;q=70"/, 'widgets.js calendar fallback must skip 0 and pick safe emby_id');
  await widgetFallbackCtx.fetchSubscriptionsOverview();
  assert.doesNotMatch(widgetSubsEl.innerHTML, /clear_cache/, 'widgets.js subs fallback must reject /api/proxy/clear_cache');
  assert.doesNotMatch(widgetSubsEl.innerHTML, /evil\.example/, 'widgets.js subs fallback must reject untrusted https host');
  assert.match(widgetSubsEl.innerHTML, /src="\/api\/proxy\/external_poster\?url=https%3A%2F%2Flain\.bgm\.tv%2F/, 'widgets.js subs fallback must allow upgraded Bangumi URL');
});

test('CSS audit: CSS MISSING 0, zero active backdrop-filter across dashboard.css, index.html & calendar.html, and cache-busting bumped', () => {
  const dashCss = fs.readFileSync(DASHBOARD_CSS_PATH, 'utf8');
  const indexHtml = fs.readFileSync(INDEX_HTML_PATH, 'utf8');
  const calHtml = fs.readFileSync(CALENDAR_HTML_PATH, 'utf8');
  const detailsJs = fs.readFileSync(DETAILS_PATH, 'utf8');
  const widgetsJs = fs.readFileSync(WIDGETS_PATH, 'utf8');
  const twCss = fs.readFileSync(TAILWIND_CSS_PATH, 'utf8');

  // 1. Zero active backdrop-filter in dashboard.css and calendar.html
  for (const [name, css] of [['dashboard.css', dashCss], ['calendar.html', calHtml]]) {
    const active = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
      .map(m => m[1].trim().toLowerCase())
      .filter(v => v !== 'none');
    assert.deepEqual(active, [], `${name} must have zero active backdrop-filter, found: ${active.join(', ')}`);
  }
  assert.doesNotMatch(indexHtml, /\bbackdrop-blur\b/, 'index.html must not contain backdrop-blur');
  assert.doesNotMatch(calHtml, /\bbackdrop-blur\b/, 'calendar.html must not contain backdrop-blur');
  assert.doesNotMatch(widgetsJs, /\bbackdrop-blur\b/, 'widgets.js must not contain backdrop-blur');

  // 2. CSS MISSING 0 for all detail-calendar-* classes emitted by details.js
  const detailClasses = new Set();
  for (const m of detailsJs.matchAll(/class="([^"]*detail-calendar[^"]*)"/g)) {
    const cleaned = m[1].replace(/\$\{[^}]+\}/g, ' ');
    for (const tok of cleaned.split(/\s+/)) {
      if (tok && !/[?{}$()]/.test(tok) && !tok.startsWith('fa-')) detailClasses.add(tok);
    }
  }
  const missing = [];
  for (const cls of detailClasses) {
    const twEsc = cls.replace(/([:/\[\]\.%#,()])/g, '\\$1');
    if (!dashCss.includes('.' + cls) && !twCss.includes('.' + twEsc)) missing.push(cls);
  }
  assert.deepEqual(missing, [], `CSS MISSING classes in dashboard calendar detail modal: ${missing.join(', ')}`);

  // 3. Cache-busting query strings bumped in index.html
  assert.match(indexHtml, /dashboard\.css\?v=\{\{\s*asset_version\s*\}\}-b2x3-p2-calposter/);
  assert.match(indexHtml, /utils\.js\?v=\{\{\s*asset_version\s*\}\}-authfix-20261218-calposter/);
  assert.match(indexHtml, /widgets\.js\?v=\{\{\s*asset_version\s*\}\}-20261225-recentv7-20261229-extposter-calposter/);
  assert.match(indexHtml, /details\.js\?v=\{\{\s*asset_version\s*\}\}-20261229-extposter-calposter/);
});
