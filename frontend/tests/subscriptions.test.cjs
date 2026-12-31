const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

function makeElement(id, initial) {
  const classes = new Set((initial && initial.classes) || []);
  return {
    id,
    value: (initial && initial.value) || '',
    checked: Boolean(initial && initial.checked),
    textContent: '',
    innerHTML: '',
    classList: {
      add(c) { classes.add(c); },
      remove(c) { classes.delete(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (classes.has(c)) classes.delete(c);
          else classes.add(c);
        } else if (force) {
          classes.add(c);
        } else {
          classes.delete(c);
        }
      },
      contains(c) { return classes.has(c); },
    },
    addEventListener() {},
    setAttribute() {},
    getAttribute() { return ''; },
    hasAttribute() { return false; },
  };
}

test('SubscriptionCenter JS escapes XSS, renders contents, rule templates, and MP import', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-root', 'sc-stat-total', 'sc-stat-active', 'sc-stat-movies', 'sc-stat-tv',
    'sc-contents-grid-wrap', 'sc-contents-grid', 'sc-contents-table-wrap',
    'sc-contents-tbody', 'sc-contents-page-info', 'sc-contents-count-pill',
    'sc-select-all-contents', 'sc-select-all-grid', 'sc-batch-bar', 'sc-batch-count',
    'sc-templates-count', 'sc-templates-list',
    'sc-f-template-id', 'sc-batch-template-select', 'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-mp-target-template', 'sc-mp-raw-json', 'sc-mp-preview-section', 'sc-mp-preview-stats',
    'sc-mp-preview-tbody', 'sc-mp-import-enabled', 'sc-mp-execute-result',
    'sc-search-drawer', 'sc-drawer-title', 'sc-drawer-subtitle', 'sc-drawer-body',
    'sc-panel-pt', 'sc-pt-rss-enabled', 'sc-pt-prefer-free', 'sc-pt-skip-lib',
    'sc-pt-rss-interval', 'sc-pt-default-client', 'sc-pt-save-path', 'sc-pt-category', 'sc-pt-max-push',
    'sc-pt-rss-result', 'sc-pt-sites-grid', 'sc-pt-sites-summary', 'sc-pt-site-stats-banner',
    'sc-pt-site-modal-edit-actions', 'sc-btn-pt-modal-toggle', 'sc-pt-search-site-chips', 'sc-pt-search-sub',
    'sc-pt-search-keyword', 'sc-pt-search-free-only', 'sc-pt-search-status', 'sc-pt-search-tbody',
    'sc-pt-history-tbody', 'sc-pt-hist-status',
    'sc-pt-snapshot-meta', 'sc-pt-snapshot-tbody',
    'sc-pt-site-modal', 'sc-pt-site-modal-title', 'sc-pt-f-id', 'sc-pt-f-name', 'sc-pt-f-adapter',
    'sc-pt-f-site-url', 'sc-pt-f-domain', 'sc-pt-f-rss-url', 'sc-pt-f-cookie', 'sc-pt-f-api-key',
    'sc-pt-f-rss-hint', 'sc-pt-f-cookie-hint', 'sc-pt-f-apikey-hint', 'sc-pt-f-ua', 'sc-pt-f-priority',
    'sc-pt-f-enabled', 'sc-pt-f-rss-enabled', 'sc-pt-f-search-enabled', 'sc-pt-f-proxy-enabled',
    'sc-pt-mp-raw-json', 'sc-pt-mp-import-result',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-mp-raw-json'].value = '[{"name":"沙丘2","year":"2024","type":"电影","tmdbid":693134}]';
  elements['sc-mp-import-enabled'].checked = true;

  const calls = [];
  const toasts = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      calls.push({ url, method: (opts && opts.method) || 'GET', body: opts && opts.body });
      if (url.endsWith('/rule-templates')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              id: 1,
              name: '默认高质量 (4K/1080p 放行单文件ISO/防BDMV碎片)',
              is_default: true,
              media_type: 'all',
              rule_config: { resolutions: ['2160p', '1080p'], allow_single_iso: true, block_disc_fragments: true },
            }],
          }),
        };
      }
      if (url.includes('/contents?')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              total: 1,
              stats: { total: 1, active: 1, movies: 1, tv_shows: 0 },
              items: [{
                id: 7,
                title: 'Dune <script>alert(1)</script>',
                media_type: 'movie',
                tmdb_id: 693134,
                year: 2024,
                poster_path: '/dune2Poster.jpg',
                source_tag: 'manual',
                enabled: true,
                status: 'active',
                effective_save_dir: '/115转存/电影',
                match_count: 3,
              }],
            },
          }),
        };
      }
      if (url.endsWith('/rule-templates/test')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              total: 2,
              matched_count: 1,
              results: [
                { title: 'Movie.2024.2160p.UHD.BluRay.DIY.BDMV.iso', matched: true, score: 82, matched_tags: ['SingleISO', '2160p'] },
                { title: 'Movie/BDMV/STREAM/00001.m2ts', matched: false, score: 0, matched_tags: [], reject_reason: '命中多文件原盘目录碎片屏蔽规则 (/BDMV/)' },
              ],
            },
          }),
        };
      }
      if (url.endsWith('/mp-import/preview')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              source: 'json',
              total: 1,
              already_in_mediahub_count: 0,
              already_in_library_count: 0,
              items: [{ key: 'movie:693134:0:沙丘2:2024', title: '沙丘2', media_type: 'movie', tmdb_id: 693134, year: 2024, already_in_mediahub: false, already_in_library: false }],
            },
          }),
        };
      }
      if (url.endsWith('/mp-import/execute')) {
        return {
          ok: true,
          json: async () => ({ status: 'success', data: { added: 1, skipped: 0, failed: 0 } }),
        };
      }
      if (url.endsWith('/pt/config')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              rss_enabled: false,
              rss_interval_minutes: 15,
              dry_run_default: false,
              default_save_path: '/media/待上传/',
              default_category: '115',
              prefer_free_only: false,
              max_push_per_tick: 10,
              skip_in_library: true,
              download_clients: [{ id: 1, name: '115-qB', client_type: 'qbittorrent', is_default: true }],
            },
          }),
        };
      }
      if (url.endsWith('/pt/sites')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              id: 3,
              name: 'M-Team',
              domain: 'm-team.cc',
              site_url: 'https://kp.m-team.cc',
              adapter_type: 'mteam_v2',
              has_rss_url: true,
              has_cookie: false,
              has_api_key: true,
              rss_url_masked: 'https://rss.m-team.cc/feed?passkey=****',
              api_key_masked: 'mt****99',
              enabled: true,
              rss_enabled: true,
              search_enabled: true,
              priority: 10,
              last_rss_status: 'ok',
              last_rss_count: 25,
            }],
          }),
        };
      }
      if (url.endsWith('/pt/mp-snapshot')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              synced_at: '2026-12-28T10:00:00Z',
              total: 1,
              items: [{ name: 'M-Team', domain: 'm-team.cc', username: 'u1', user_level: 'PU', upload_bytes: 1099511627776, download_bytes: 10737418240, ratio: 102.4, bonus: 5000, seeding: 20, seeding_size_bytes: 53687091200, synced_at: '2026-12-28T10:00:00Z' }],
            },
          }),
        };
      }
      if (url.includes('/pt/history?')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              total: 1,
              items: [{ id: 9, site_name: 'M-Team', torrent_title: 'Dune.2024.2160p.iso', size_bytes: 68000000000, rule_score: 82, target_save_path: '/media/待上传/', dry_run: true, status: 'would_push', message: 'Dry-Run 演练命中', created_at: '2026-12-28T10:05:00Z' }],
            },
          }),
        };
      }
      if (url.endsWith('/pt/search')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              site_statuses: [{ site_id: 3, site_name: 'M-Team', count: 1 }],
              candidates: [{ site_id: 3, site_name: 'M-Team', torrent_id: '9988', title: 'Dune.2024.2160p.REMUX.mkv', size_bytes: 64000000000, seeders: 99, leechers: 2, is_free: true, is_2x_free: true, rule_matched: true, rule_score: 90, matched_tags: ['2160p', 'REMUX'] }],
            },
          }),
        };
      }
      if (url.endsWith('/pt/push')) {
        return {
          ok: true,
          json: async () => ({ status: 'success', data: { status: 'pushed', message: '已推送至 115-qB' } }),
        };
      }
      if (url.endsWith('/pt/rss/run')) {
        return {
          ok: true,
          json: async () => ({ status: 'success', data: { dry_run: false, sites_polled: 1, fetched_total: 10, matched_total: 1, would_push_count: 0, pushed_count: 1, skipped_duplicate: 0, matches: [] } }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(jsSource, ctx);
  // Allow auto-init promises to settle
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  assert.ok(sc, 'SubscriptionCenter must be exported on window');
  assert.equal(sc.escapeHTML('<img onerror="x">'), '&lt;img onerror=&quot;x&quot;&gt;');
  assert.deepEqual(Array.from(sc.splitCSV('2160p, 1080p，4K')), ['2160p', '1080p', '4K']);
  assert.equal(sc.parseSandboxLines, undefined, 'parseSandboxLines must be removed');
  assert.equal(sc.runRuleSandbox, undefined, 'runRuleSandbox must be removed');

  // Rule templates card renders only Edit and Delete actions (no sandbox button)
  assert.match(elements['sc-templates-list'].innerHTML, /data-sc-tpl-action="edit"/);
  assert.match(elements['sc-templates-list'].innerHTML, /data-sc-tpl-action="delete"/);
  assert.doesNotMatch(elements['sc-templates-list'].innerHTML, /data-sc-tpl-action="sandbox"/);
  assert.doesNotMatch(elements['sc-templates-list'].innerHTML, /沙盒试跑/);

  // XSS must be escaped in contents table and poster wall grid
  assert.equal(elements['sc-stat-total'].textContent, '1');
  assert.doesNotMatch(elements['sc-contents-tbody'].innerHTML, /<script>/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /&lt;script&gt;/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /\/115转存\/电影/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /\/api\/proxy\/tmdb_poster\?path=%2Fdune2Poster\.jpg&amp;size=w185/);
  assert.doesNotMatch(elements['sc-contents-grid'].innerHTML, /<script>/);
  assert.match(elements['sc-contents-grid'].innerHTML, /\/api\/proxy\/tmdb_poster\?path=%2Fdune2Poster\.jpg&amp;size=w185/);
  assert.equal(sc.state.pageSize, 36);
  assert.equal(sc.state.viewMode, 'grid');
  assert.equal(elements['sc-contents-grid-wrap'].classList.contains('hidden'), false);
  assert.equal(elements['sc-contents-table-wrap'].classList.contains('hidden'), true);

  // MP Import preview + execute
  await sc.previewMPImport('json');
  assert.match(elements['sc-mp-preview-tbody'].innerHTML, /沙丘2/);
  await sc.executeMPImport();
  assert.match(elements['sc-mp-execute-result'].innerHTML, /新增 1/);
  assert.ok(calls.some(c => c.url.endsWith('/mp-import/execute') && c.method === 'POST'));

  // PT tab: config, sites (redacted credentials, empty edit inputs), real RSS run, search, push, history
  await sc.loadPTTab();
  assert.equal(elements['sc-pt-save-path'].value, '/media/待上传/');
  assert.equal(elements['sc-pt-category'].value, '115');
  assert.equal(elements['sc-pt-rss-enabled'].checked, false);
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /M-Team/);
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /pt-mp-card/);
  assert.match(elements['sc-pt-history-tbody'].innerHTML, /演练 would_push/);
  assert.match(elements['sc-pt-snapshot-tbody'].innerHTML, /tester01|u1/);

  // Editing site MUST keep credential inputs blank (never backfill plaintext) and show redacted badges in stats banner
  sc.openPTSiteModal(sc.state.ptSites[0]);
  assert.match(elements['sc-pt-site-stats-banner'].innerHTML, /API Key 已配置/);
  assert.equal(elements['sc-pt-f-rss-url'].value, '');
  assert.equal(elements['sc-pt-f-cookie'].value, '');
  assert.equal(elements['sc-pt-f-api-key'].value, '');

  // Real RSS run + cross-site search (no dry-run button) + push
  await sc.runPTRSS(false);
  assert.match(elements['sc-pt-rss-result'].innerHTML, /已推送 1/);
  elements['sc-pt-search-keyword'].value = 'Dune';
  await sc.runPTSearch();
  assert.match(elements['sc-pt-search-tbody'].innerHTML, /2xFree/);
  assert.match(elements['sc-pt-search-tbody'].innerHTML, /推送到 qB/);
  assert.doesNotMatch(elements['sc-pt-search-tbody'].innerHTML, /data-sc-pt-push-dry="true"/);
  await sc.pushPTSearchCandidate(0, false);
  assert.ok(calls.some(c => c.url.endsWith('/pt/push') && c.method === 'POST'));
});

test('P2-1 regression: editing an imported TV subscription in modal preserves episode progress fields', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const formIds = [
    'sc-content-modal', 'sc-content-modal-title', 'sc-tmdb-search-results',
    'sc-f-id', 'sc-f-title', 'sc-f-original-title', 'sc-f-media-type',
    'sc-f-tmdb-id', 'sc-f-year', 'sc-f-season', 'sc-f-template-id',
    'sc-f-status', 'sc-f-save-dir', 'sc-f-include-regex', 'sc-f-exclude-regex',
    'sc-f-poster-path', 'sc-f-overview', 'sc-f-enabled',
  ];
  const elements = {};
  formIds.forEach(id => { elements[id] = makeElement(id); });

  let capturedPut = null;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      if (opts && opts.method === 'PUT' && url.endsWith('/contents/42')) {
        capturedPut = JSON.parse(opts.body);
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.openContentModal({
    id: 42,
    title: '三体',
    original_title: 'Three-Body',
    media_type: 'tv',
    tmdb_id: 136283,
    imdb_id: 'tt20242042',
    year: 2023,
    season: 1,
    start_episode: 4,
    total_episodes: 30,
    downloaded_episodes: [1, 2, 3, 4],
    rule_config: { resolutions: ['2160p'], must_include: ['REMUX'], min_size_gb: 15 },
    status: 'active',
    enabled: true,
  });
  elements['sc-f-title'].value = '三体（更新标题）';
  await sc.saveContentFromModal();

  assert.ok(capturedPut, 'expected PUT /contents/42 to be called');
  assert.equal(capturedPut.title, '三体（更新标题）');
  assert.equal(capturedPut.imdb_id, 'tt20242042');
  assert.equal(capturedPut.start_episode, 4);
  assert.equal(capturedPut.total_episodes, 30);
  assert.deepEqual(capturedPut.downloaded_episodes, [1, 2, 3, 4]);
  assert.deepEqual(capturedPut.rule_config, { resolutions: ['2160p'], must_include: ['REMUX'], min_size_gb: 15 });
});

test('P1-2/P1-4/P2 regression: empty slug disables transfer button, template modal falls back to rule_config regex, TMDB error handled, no LAN IP placeholder', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const tplHtml = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  assert.doesNotMatch(tplHtml, /192\.168\./, 'template must not hardcode private LAN IP literals');

  const ids = [
    'sc-drawer-body', 'sc-template-modal', 'sc-tpl-modal-title', 'sc-tpl-id', 'sc-tpl-name',
    'sc-tpl-media-type', 'sc-tpl-desc', 'sc-tpl-resolutions', 'sc-tpl-hdr-pref', 'sc-tpl-hdr-excl',
    'sc-tpl-codec-pref', 'sc-tpl-codec-excl', 'sc-tpl-must-inc', 'sc-tpl-must-exc',
    'sc-tpl-inc-re', 'sc-tpl-exc-re', 'sc-tpl-min-gb', 'sc-tpl-max-gb',
    'sc-tpl-allow-iso', 'sc-tpl-block-disc', 'sc-tpl-is-default',
    'sc-tmdb-search-input', 'sc-tmdb-search-results',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-tmdb-search-input'].value = 'Dune';

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch() {
      return { ok: false, status: 502, json: async () => ({ status: 'error', message: 'TMDB 上游超时' }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;

  // 1. Empty slug candidate renders disabled button without data-sc-transfer-slug
  sc.renderSearchCandidates({
    candidates: [
      { provider: 'hdhive', slug: '', title: 'Missing.Slug.2024.2160p.mkv', matched: true, score: 70, matched_tags: ['2160p'] },
      { provider: 'hdhive', slug: 'valid-slug-1', title: 'Valid.Slug.2024.2160p.mkv', matched: true, score: 80, matched_tags: ['2160p'] },
    ],
  });
  const drawerHTML = elements['sc-drawer-body'].innerHTML;
  assert.match(drawerHTML, /disabled title="该候选缺少资源标识，无法触发转存"/);
  assert.match(drawerHTML, /data-sc-transfer-slug="valid-slug-1"/);
  assert.doesNotMatch(drawerHTML, /data-sc-transfer-slug=""/);

  // 2. openTemplateModal falls back to rule_config.include_regex / exclude_regex when top-level strings are empty
  sc.openTemplateModal({
    id: 9,
    name: 'Legacy Config Regex Tpl',
    media_type: 'tv',
    include_regex: '',
    exclude_regex: '',
    rule_config: { include_regex: '(?i)1080p', exclude_regex: '(?i)CAM' },
  });
  assert.equal(elements['sc-tpl-inc-re'].value, '(?i)1080p');
  assert.equal(elements['sc-tpl-exc-re'].value, '(?i)CAM');

  // 3. searchTMDBForModal surfaces HTTP/API error clearly instead of showing empty result
  await sc.searchTMDBForModal();
  assert.match(elements['sc-tmdb-search-results'].innerHTML, /TMDB 上游超时/);
});

test('Codex P2 regression: PT search subscription selector loads all pages beyond page 1 and blocks empty site selection with warning toast', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-pt-search-sub', 'sc-pt-search-keyword', 'sc-pt-search-free-only',
    'sc-pt-search-media-type', 'sc-pt-search-status', 'sc-pt-search-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-pt-search-keyword'].value = 'Dune';

  const uncheckedCheckbox = {
    checked: false,
    getAttribute(attr) { return attr === 'data-sc-pt-search-site' ? '3' : ''; },
  };
  let capturedSearchBody = null;
  const toasts = [];

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-pt-search-site]') return [uncheckedCheckbox];
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      if (url.includes('/contents?page=1&page_size=100')) {
        const items = Array.from({ length: 100 }, (_, i) => ({
          id: i + 1,
          title: 'SubPage1-' + (i + 1),
          media_type: 'movie',
          year: 2024,
        }));
        return { ok: true, json: async () => ({ status: 'success', data: { total: 105, items } }) };
      }
      if (url.includes('/contents?page=2&page_size=100')) {
        const items = Array.from({ length: 5 }, (_, i) => ({
          id: 101 + i,
          title: 'SubPage2-' + (101 + i),
          media_type: 'tv',
          season: 2,
          year: 2025,
        }));
        return { ok: true, json: async () => ({ status: 'success', data: { total: 105, items } }) };
      }
      if (url.endsWith('/pt/search')) {
        capturedSearchBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { site_statuses: [], candidates: [] } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  await sc.loadPTSubscriptionOptions();
  assert.equal(sc.state.ptAllSubscriptions.length, 105);
  assert.match(elements['sc-pt-search-sub'].innerHTML, /SubPage1-1/);
  assert.match(elements['sc-pt-search-sub'].innerHTML, /SubPage2-105 S02/);

  await sc.runPTSearch();
  assert.equal(capturedSearchBody, null, 'empty site selection must not call /pt/search');
  assert.ok(toasts.some(t => t.type === 'warning' && String(t.msg).includes('请至少选择一个 PT 站点')));
});

test('Subscription Center template, CSS and layout sidebar entry exist with 5 tabs and zero retired automation surface', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const layout = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');

  const expectedTabs = ['contents', 'templates', 'popular', 'pt', 'providers'];
  const actualTabs = [...tpl.matchAll(/data-sc-tab="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(actualTabs, expectedTabs, 'Subscription Center must render exactly the 5 active tabs');
  assert.doesNotMatch(tpl, /id="sc-panel-mp-import"/, 'standalone mp-import panel must be merged into sc-panel-templates');

  // Merged 规则与导入 panel must contain adaptive rule templates card & MP import without rule sandbox or literal backticks
  const tplStart = tpl.indexOf('id="sc-panel-templates"');
  const popStart = tpl.indexOf('id="sc-panel-popular"');
  const mergedPanel = tpl.slice(tplStart, popStart);
  assert.match(mergedPanel, /id="sc-templates-card"/);
  assert.match(mergedPanel, /规则模板库/);
  assert.match(mergedPanel, /id="sc-templates-count"/);
  assert.match(mergedPanel, /id="sc-mp-mode-json"/);
  assert.match(mergedPanel, /id="sc-mp-preview-section"/);
  assert.doesNotMatch(mergedPanel, /`/, 'merged Rules & Import panel must not contain literal backticks');

  // PT 资源搜索与下载 must be the FIRST card inside #sc-panel-pt
  const ptStart = tpl.indexOf('id="sc-panel-pt"');
  const provStart = tpl.indexOf('id="sc-panel-providers"');
  const ptPanel = tpl.slice(ptStart, provStart);
  const searchCardIdx = ptPanel.indexOf('id="sc-pt-search-card"');
  const sitesCardIdx = ptPanel.indexOf('PT 站点管理');
  const engineCardIdx = ptPanel.indexOf('原生 PT 订阅引擎');
  assert.ok(searchCardIdx !== -1 && sitesCardIdx !== -1 && engineCardIdx !== -1);
  assert.ok(searchCardIdx < sitesCardIdx && sitesCardIdx < engineCardIdx, 'PT search card must appear first in #sc-panel-pt');

  assert.doesNotMatch(tpl, /data-sc-tab="automation"/);
  assert.doesNotMatch(tpl, /<span>自动化<\/span>/);
  const retiredPanel = 'panel-' + 'automation';
  const retiredModals = ['sc-auto-task-modal', 'sc-auto-kw-modal', 'modal-' + 'tg-task', 'modal-' + 'tg-kw'];
  const retiredApi = 'subscription-center/' + 'automation';
  assert.equal(tpl.includes(retiredPanel), false, 'retired automation panel must be absent from template');
  assert.equal(js.includes(retiredPanel), false, 'retired automation panel must be absent from JS');
  for (const id of retiredModals) {
    assert.equal(tpl.includes(id), false, `retired modal ${id} must be absent from template`);
    assert.equal(js.includes(id), false, `retired modal ${id} must be absent from JS`);
  }
  assert.equal(tpl.includes(retiredApi), false, 'retired automation API must be absent from template');
  assert.equal(js.includes(retiredApi), false, 'retired automation API must be absent from JS');
  assert.doesNotMatch(js, /['"`]\/automation\//);

  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v15/);
  assert.doesNotMatch(tpl, /\/api\/download-center/);
  assert.match(css, /var\(--ra-card\)/);
  assert.match(css, /var\(--ra-subtle\)/);
  assert.match(css, /\.sc-rh-provider-card/);
  assert.doesNotMatch(css, /\.sc-auto-stop-banner/);
  assert.doesNotMatch(css, /\.sc-auto-vote-pill/);
  assert.match(css, /\.sc-modal-backdrop\.hidden/);
  assert.match(css, /\.sc-drawer-backdrop\.hidden[\s\S]*display:\s*none\s*!important/);
  assert.match(css, /html\.dark\s+/);
  assert.doesNotMatch(css, /--sc-/);
  assert.doesNotMatch(css, /#FAF8FF|#395BA9/i);
  assert.doesNotMatch(css, /(^|\n)\s*\.dark\s*[\s{]/);
  assert.match(layout, /href="\/subscriptions"/);
});

function extractDefinedCssClasses(cssText) {
  const cleaned = cssText.replace(/\/\*[\s\S]*?\*\//g, '');
  const defined = new Set();
  let i = 0;
  const n = cleaned.length;
  const stack = [];
  let buf = '';
  const selectorChunks = [];
  while (i < n) {
    const ch = cleaned[i];
    if (ch === '\\') {
      buf += ch;
      i++;
      if (i < n) { buf += cleaned[i]; i++; }
      continue;
    }
    if (ch === '"' || ch === "'") {
      const q = ch;
      buf += ch;
      i++;
      while (i < n) {
        const c = cleaned[i];
        buf += c;
        i++;
        if (c === '\\') { if (i < n) { buf += cleaned[i]; i++; } continue; }
        if (c === q) break;
      }
      continue;
    }
    if (ch === '{') {
      const header = buf.trim();
      const inRule = stack.length > 0 && stack[stack.length - 1] === 'rule';
      if (!inRule) {
        if (/^@(media|supports|container|layer|document|scope|starting-style)\b/i.test(header)) stack.push('at');
        else if (header.startsWith('@')) stack.push('rule');
        else { selectorChunks.push(header); stack.push('rule'); }
      } else {
        stack.push('rule');
      }
      buf = '';
      i++;
      continue;
    }
    if (ch === '}') { stack.pop(); buf = ''; i++; continue; }
    if (ch === ';' && !(stack.length > 0 && stack[stack.length - 1] === 'rule')) { buf = ''; i++; continue; }
    buf += ch;
    i++;
  }
  for (const sel of selectorChunks) {
    let noAttr = '';
    let inAttr = false;
    for (let j = 0; j < sel.length; j++) {
      const c = sel[j];
      if (c === '\\') { noAttr += c + (sel[j + 1] || ''); j++; continue; }
      if (c === '[') { inAttr = true; continue; }
      if (c === ']') { inAttr = false; continue; }
      if (!inAttr) noAttr += c;
    }
    const re = /\.((?:\\[0-9a-fA-F]{1,6}\s?|\\.|[a-zA-Z0-9_-])+)/g;
    let m;
    while ((m = re.exec(noAttr)) !== null) {
      const raw = m[1]
        .replace(/\\([0-9a-fA-F]{1,6})\s?/g, (_, hex) => String.fromCodePoint(parseInt(hex, 16)))
        .replace(/\\(.)/g, '$1');
      defined.add(raw);
    }
  }
  return defined;
}

function extractUsedHtmlJsClasses(content, isJs) {
  const used = new Set();
  const re = /\bclass\s*=\s*(?:"([^"]*)"|'([^']*)')/g;
  let m;
  while ((m = re.exec(content)) !== null) {
    let val = m[1] !== undefined ? m[1] : m[2];
    if (isJs) {
      val = val.replace(/'\s*\+[\s\S]*?\+\s*'/g, ' ').replace(/"\s*\+[\s\S]*?\+\s*"/g, ' ');
    }
    for (const token of val.split(/\s+/)) {
      const t = token.trim();
      if (!t) continue;
      if (t.startsWith('fa-') || t === 'fa' || t === 'fas' || t === 'far' || t === 'fab') continue;
      if (t.includes('{{') || t.includes('}}') || t.includes('${') || t.includes('+') || t.includes("'") || t.includes('"')) continue;
      used.add(t);
    }
  }
  return used;
}

test('Apple Bento rewrite regression: CSS load order, zero missing CSS classes, and native MediaHub modal contracts on all 9 dialogs', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const subCss = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // 1. requests-admin.css MUST be loaded BEFORE subscriptions.css
  const raIdx = tpl.indexOf('/static/css/requests-admin.css?v={{ asset_version }}-20261223-full');
  const subIdx = tpl.indexOf('/static/css/subscriptions.css?v={{ asset_version }}-bento-v15');
  assert.ok(raIdx !== -1, 'requests-admin.css link must exist');
  assert.ok(subIdx !== -1, 'subscriptions.css bento-v15 link must exist');
  assert.ok(raIdx < subIdx, 'requests-admin.css must be loaded before subscriptions.css');

  // 2. Zero missing Tailwind/CSS classes across subscriptions.html and subscriptions.js
  const cssSources = [
    '../static/css/tailwind.min.css',
    '../static/css/requests-admin.css',
    '../static/css/admin-ux.css',
    '../static/css/subscriptions.css',
  ];
  const defined = new Set();
  for (const rel of cssSources) {
    const content = fs.readFileSync(path.join(__dirname, rel), 'utf8');
    for (const cls of extractDefinedCssClasses(content)) defined.add(cls);
  }
  const used = new Set([
    ...extractUsedHtmlJsClasses(tpl, false),
    ...extractUsedHtmlJsClasses(js, true),
  ]);
  const missing = [...used].filter(c => !defined.has(c)).sort();
  assert.deepEqual(missing, [], 'Expected zero missing CSS classes, found: ' + missing.join(', '));

  // 3. Strict .hidden { display: none !important; } rule present
  assert.match(subCss, /\.sc-modal-root\.hidden[\s\S]*?display:\s*none\s*!important/);

  // 4. All 9 dialogs (Phase 1A/1B) have [data-app-modal], [data-app-modal-surface], [data-modal-actions], .ra-modal-backdrop, .ra-modal-panel, .ra-modal-head, .ra-modal-close, .ra-modal-foot
  const modalIds = [
    'sc-content-modal',
    'sc-backup-import-modal',
    'sc-template-modal',
    'sc-pop-run-modal',
    'sc-search-drawer',
    'sc-pt-site-modal',
    'sc-pt-mp-import-modal',
    'sc-rh-provider-modal',
    'sc-pt-test-modal',
  ];
  for (let i = 0; i < modalIds.length; i++) {
    const id = modalIds[i];
    const start = tpl.indexOf(`id="${id}"`);
    assert.ok(start !== -1, `Missing dialog #${id}`);
    const nextStart = i + 1 < modalIds.length ? tpl.indexOf(`id="${modalIds[i + 1]}"`) : tpl.indexOf('{% endblock %}', start);
    const block = tpl.slice(start, nextStart);
    assert.match(block, /\bdata-app-modal\b/, `#${id} must carry data-app-modal`);
    assert.match(block, /\bdata-app-modal-surface\b/, `#${id} must carry data-app-modal-surface`);
    assert.match(block, /\bdata-modal-actions\b/, `#${id} must carry data-modal-actions`);
    assert.match(block, /\bra-modal-backdrop\b/, `#${id} must use .ra-modal-backdrop`);
    assert.match(block, /\bra-modal-panel\b/, `#${id} must use .ra-modal-panel`);
    assert.match(block, /\bra-modal-head\b/, `#${id} must use .ra-modal-head`);
    assert.match(block, /\bra-modal-close\b/, `#${id} must use .ra-modal-close`);
    assert.match(block, /\bra-modal-foot\b/, `#${id} must use .ra-modal-foot`);
    assert.match(block, new RegExp(`data-sc-close-modal="${id}"`), `#${id} must wire close backdrop/button`);
  }

  // 5. All tables wrapped with data-app-table-scroll & root container does not trap fixed modals
  const tableCount = (tpl.match(/<table\b/g) || []).length;
  const scrollWrapCount = (tpl.match(/\bdata-app-table-scroll\b/g) || []).length;
  assert.ok(tableCount >= 8 && scrollWrapCount >= tableCount, 'Every table must be wrapped in [data-app-table-scroll]');
  assert.doesNotMatch(subCss, /\.sc-page\s*\{[^}]*container-type/, '#sc-root/.sc-page must never set container-type');

  // 6. No raw global.confirm() calls outside confirmAction
  const confirmMatches = js.match(/global\.confirm/g) || [];
  assert.equal(confirmMatches.length, 2, 'global.confirm should only appear inside confirmAction helper');
});

test('Apple Bento UX regression: confirmAction uses window.showConfirm (with confirm fallback), backdrop & Escape close modals cleanly, KPI filters work', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const listeners = {};
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-content-modal': makeElement('sc-content-modal', { classes: ['sc-modal-root', 'hidden'] }),
    'sc-search-drawer': makeElement('sc-search-drawer', { classes: ['sc-drawer-root', 'hidden'] }),
    'sc-filter-q': makeElement('sc-filter-q'),
    'sc-filter-media-type': makeElement('sc-filter-media-type'),
    'sc-filter-status': makeElement('sc-filter-status'),
    'sc-filter-source': makeElement('sc-filter-source'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
    'sc-batch-bar': makeElement('sc-batch-bar', { classes: ['hidden'] }),
    'sc-batch-count': makeElement('sc-batch-count'),
  };
  const docElemClasses = new Set();
  const showConfirmCalls = [];
  let confirmFallbackCalls = 0;
  let lastFetchUrl = '';

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    async showConfirm(opts) {
      showConfirmCalls.push(opts);
      return true;
    },
    confirm() {
      confirmFallbackCalls++;
      return true;
    },
    document: {
      readyState: 'complete',
      documentElement: {
        classList: {
          add(c) { docElemClasses.add(c); },
          remove(c) { docElemClasses.delete(c); },
          contains(c) { return docElemClasses.has(c); },
        },
      },
      getElementById: id => elements[id] || null,
      querySelector: sel => (sel === '.app-confirm-root' && docElemClasses.has('app-confirm-open') ? {} : null),
      querySelectorAll: () => [],
      addEventListener(type, fn) {
        listeners[type] = listeners[type] || [];
        listeners[type].push(fn);
      },
    },
    async fetch(url) {
      lastFetchUrl = url;
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;

  // 1. confirmAction delegates to window.showConfirm with danger options
  const res1 = await sc.confirmAction({ type: 'danger', title: '删除订阅', message: '确认删除？', confirmText: '确认删除' });
  assert.equal(res1, true);
  assert.equal(showConfirmCalls.length, 1);
  assert.equal(showConfirmCalls[0].type, 'danger');
  assert.equal(confirmFallbackCalls, 0);

  // 2. confirmAction falls back to global.confirm when showConfirm is unavailable
  delete ctx.showConfirm;
  const res2 = await sc.confirmAction({ title: '删除模板', message: '确认删除模板？' });
  assert.equal(res2, true);
  assert.equal(confirmFallbackCalls, 1);

  // 3. Open modal + Escape respects app-confirm-open, then closes topmost modal when confirm is dismissed
  sc.openModal('sc-content-modal');
  sc.openModal('sc-search-drawer');
  assert.equal(elements['sc-content-modal'].classList.contains('hidden'), false);
  assert.equal(elements['sc-search-drawer'].classList.contains('hidden'), false);

  // While window.showConfirm is open, Escape must NOT close sc-search-drawer
  docElemClasses.add('app-confirm-open');
  (listeners.keydown || []).forEach(fn => fn({ key: 'Escape', defaultPrevented: false, preventDefault() {} }));
  assert.equal(elements['sc-search-drawer'].classList.contains('hidden'), false);

  // Once confirm closes, Escape closes topmost modal (sc-search-drawer) first, keeping sc-content-modal open
  docElemClasses.delete('app-confirm-open');
  let prevented = false;
  (listeners.keydown || []).forEach(fn => fn({ key: 'Escape', defaultPrevented: false, preventDefault() { prevented = true; } }));
  assert.equal(prevented, true);
  assert.equal(elements['sc-search-drawer'].classList.contains('hidden'), true);
  assert.equal(elements['sc-content-modal'].classList.contains('hidden'), false);

  // 4. Backdrop click closes sc-content-modal
  const backdropTarget = {
    closest(sel) {
      if (sel === '[data-sc-close-modal]') {
        return { getAttribute: () => 'sc-content-modal' };
      }
      return null;
    },
  };
  (listeners.click || []).forEach(fn => fn({ target: backdropTarget }));
  assert.equal(elements['sc-content-modal'].classList.contains('hidden'), true);

  // 5. KPI filter toggles media_type / status and resets cleanly (default status starts as 'active')
  assert.equal(elements['sc-filter-status'].value, 'active');
  await sc.applyKPIFilter('all');
  assert.equal(elements['sc-filter-status'].value, '');
  await sc.applyKPIFilter('movie');
  assert.equal(elements['sc-filter-media-type'].value, 'movie');
  assert.match(lastFetchUrl, /media_type=movie/);
  await sc.applyKPIFilter('active');
  assert.equal(elements['sc-filter-status'].value, 'active');
  assert.match(lastFetchUrl, /status=active/);
  await sc.applyKPIFilter('all');
  assert.equal(elements['sc-filter-media-type'].value, '');
  assert.equal(elements['sc-filter-status'].value, '');
});

test('Phase 1B 资源站 tab: provider cards, masked modal + explicit clear, search/115-check/unlock/transfer, snapshots', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-panel-providers', 'sc-rh-providers-grid', 'sc-rh-search-sub', 'sc-rh-search-keyword',
    'sc-rh-search-verify115', 'sc-rh-search-expand', 'sc-rh-search-provider-chips',
    'sc-rh-search-status', 'sc-rh-results-list', 'sc-rh-snapshots-tbody', 'sc-rh-snapshot-detail',
    'sc-rh-provider-modal', 'sc-rh-modal-title', 'sc-rh-f-key', 'sc-rh-f-base-url', 'sc-rh-f-mirrors',
    'sc-rh-f-proxy-url', 'sc-rh-f-username', 'sc-rh-f-priority', 'sc-rh-f-max-credit', 'sc-rh-f-enabled',
    'sc-rh-f-cookie', 'sc-rh-f-password', 'sc-rh-f-api-id', 'sc-rh-f-api-key', 'sc-rh-f-app-token',
    'sc-rh-f-clear-cookie', 'sc-rh-f-clear-password', 'sc-rh-f-clear-api-id', 'sc-rh-f-clear-api-key', 'sc-rh-f-clear-app-token',
    'sc-rh-f-cookie-hint', 'sc-rh-f-password-hint', 'sc-rh-f-api-id-hint', 'sc-rh-f-api-key-hint', 'sc-rh-f-app-token-hint',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-rh-search-keyword'].value = 'Dune 2';

  let putBody = null;
  let transferBody = null;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      if (url.endsWith('/sources')) {
        return { ok: true, json: async () => ({ status: 'success', items: [
          { key: 'aiying', name: '爱影', enabled: true, priority: 10, legacy: true },
          { key: 'framehdr', name: '帧影 (FrameHDR)', enabled: true, priority: 40, max_credit: 20 },
        ] }) };
      }
      if (url.endsWith('/providers') && (!opts || !opts.method || opts.method === 'GET')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              provider_key: 'framehdr',
              display_name: '帧影 (FrameHDR)',
              enabled: true,
              base_url: 'https://framehdr.com/',
              mirror_urls: [],
              priority: 40,
              max_credit: 20,
              has_cookie: true,
              cookie_masked: 'si****99',
              capabilities: { search: true, ping: true, checkin: true, unlock: true },
              last_status: 'ok',
            }],
          }),
        };
      }
      if (url.includes('/contents?page=1&page_size=100')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { total: 1, items: [{ id: 12, title: '沙丘2', media_type: 'movie', tmdb_id: 693134, year: 2024 }] },
          }),
        };
      }
      if (url.endsWith('/providers/framehdr') && opts && opts.method === 'PUT') {
        putBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: {} }) };
      }
      if (url.endsWith('/providers/search')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              provider_statuses: [{ provider: 'framehdr', status: 'ok', count: 2 }],
              candidates: [
                {
                  id: 'c1',
                  provider: 'framehdr',
                  title: 'Dune 2 4K REMUX <img src=x>',
                  link_type: '115',
                  share_url: 'https://115.com/s/swok1?password=abcd',
                  transferable: true,
                  locked: false,
                  score: 140,
                  score_tags: ['4K/2160P', 'REMUX'],
                  rule_matched: true,
                },
                {
                  id: 'c2',
                  provider: 'framehdr',
                  title: 'Dune 2 Locked',
                  link_type: 'locked',
                  transferable: false,
                  locked: true,
                  credit_cost: 10,
                  unlock_meta: { link_id: '202', detail_url: 'https://framehdr.com/detail.php?id=1' },
                  score: 80,
                  rule_matched: true,
                },
              ],
            },
          }),
        };
      }
      if (url.endsWith('/providers/check-115')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { results: [{ url: 'https://115.com/s/swok1?password=abcd', status: 'valid', message: '链接有效' }] },
          }),
        };
      }
      if (url.endsWith('/providers/framehdr/unlock')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { ok: true, share_url: 'https://115.com/s/swunlocked?password=uk11', passcode: 'uk11' },
          }),
        };
      }
      if (url.endsWith('/providers/transfer')) {
        transferBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { success: true, target_path: '/115转存/电影' } }) };
      }
      if (url.includes('/providers/snapshots')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              id: 5,
              subscription_id: 12,
              status: 'ok',
              message: '命中 2 条',
              created_at: '2026-12-28T12:00:00Z',
              decisions: [
                { title: 'Dune 2 4K REMUX', source: 'framehdr', outcome: 'selected', reason: '择优命中', score: 140 },
                { title: 'Bad/BDMV/00001.m2ts', source: 'mikan', outcome: 'skipped', reason: '命中原盘碎片规则', score: 0 },
              ],
            }],
          }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  await sc.loadProvidersTab();

  // Provider card + subscription selector + snapshot viewer rendered
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /帧影/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /data-sc-rh-action="ping"/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /签到/);
  assert.match(elements['sc-rh-search-sub'].innerHTML, /沙丘2.*TMDB:693134/);
  assert.match(elements['sc-rh-snapshots-tbody'].innerHTML, /#5/);
  assert.match(elements['sc-rh-snapshot-detail'].innerHTML, /选中/);
  assert.match(elements['sc-rh-snapshot-detail'].innerHTML, /淘汰/);

  // Masked config modal leaves credential inputs blank & submits explicit clear_cookie
  sc.openRHProviderModal(sc.state.rhProviders[0]);
  assert.equal(elements['sc-rh-f-cookie'].value, '');
  assert.match(elements['sc-rh-f-cookie-hint'].textContent, /si\*\*\*\*99/);
  elements['sc-rh-f-clear-cookie'].checked = true;
  await sc.saveRHProviderFromModal();
  assert.equal(putBody.clear_cookie, true);

  // Search renders escaped title, score, rule-gate badge, locked unlock button, and real 115 transfer only (no dry-run button)
  await sc.runRHSearch();
  assert.doesNotMatch(elements['sc-rh-results-list'].innerHTML, /<img src=x>/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /评分 140/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /规则通过/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /解锁 \(10 积分\)/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /转存 115/);
  assert.doesNotMatch(elements['sc-rh-results-list'].innerHTML, /data-sc-rh-transfer-dry="true"/);

  // Batch 115 check updates badge to valid
  await sc.check115ForCurrentResults();
  assert.match(elements['sc-rh-results-list'].innerHTML, /115 有效/);

  // Unlock updates locked candidate in place to transferable 115 link
  await sc.unlockRHCandidate(1);
  assert.equal(sc.state.rhCandidates[1].locked, false);
  assert.equal(sc.state.rhCandidates[1].share_url, 'https://115.com/s/swunlocked?password=uk11');

  // Transfer sends real dry_run: false candidate to /providers/transfer
  await sc.transferRHCandidate(0, false);
  assert.ok(transferBody && transferBody.dry_run === false);
  assert.equal(transferBody.candidate.share_url, 'https://115.com/s/swok1?password=abcd');
});

test('Subscription Center 5-tab switching regression: all 5 tabs toggle cleanly, mp-import aliases to templates, and no retired automation exports remain', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const tabs = ['contents', 'templates', 'popular', 'pt', 'providers'];
  const elements = { 'sc-root': makeElement('sc-root') };
  tabs.forEach(t => {
    elements['sc-panel-' + t] = makeElement('sc-panel-' + t, { classes: t === 'contents' ? [] : ['hidden'] });
  });

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch() {
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  assert.equal(sc.loadAutomationTab, undefined);
  assert.equal(sc.saveAutoTGConfig, undefined);
  assert.equal(sc.saveAutoWeComConfig, undefined);
  assert.equal(sc.switchAutoSubTab, undefined);

  for (const tab of tabs) {
    sc.switchTab(tab);
    assert.equal(sc.state.activeTab, tab);
    for (const other of tabs) {
      assert.equal(elements['sc-panel-' + other].classList.contains('hidden'), other !== tab);
    }
  }

  // Legacy 'mp-import' alias MUST resolve to merged 'templates' tab
  sc.switchTab('mp-import');
  assert.equal(sc.state.activeTab, 'templates');
  assert.equal(elements['sc-panel-templates'].classList.contains('hidden'), false);
  assert.equal(elements['sc-panel-contents'].classList.contains('hidden'), true);
});

test('MP-Style UX overhaul: full-bleed poster cards, card-click modal with quick actions, and single-site PT search with filter/sort index fidelity', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const listeners = {};
  const ids = [
    'sc-root', 'sc-panel-contents', 'sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-providers',
    'sc-contents-grid', 'sc-contents-tbody', 'sc-contents-page-info', 'sc-contents-count-pill',
    'sc-batch-bar', 'sc-batch-count', 'sc-select-all-contents', 'sc-select-all-grid',
    'sc-content-modal', 'sc-content-modal-title', 'sc-content-edit-summary', 'sc-tmdb-search-box',
    'sc-tmdb-search-results', 'sc-content-modal-edit-actions',
    'sc-btn-modal-delete-content', 'sc-btn-modal-search-content', 'sc-btn-modal-pt-search',
    'sc-f-id', 'sc-f-title', 'sc-f-original-title', 'sc-f-media-type', 'sc-f-tmdb-id', 'sc-f-year',
    'sc-f-season', 'sc-f-start-episode', 'sc-f-total-episodes', 'sc-f-template-id', 'sc-f-status',
    'sc-f-save-dir', 'sc-f-include-regex', 'sc-f-exclude-regex', 'sc-f-poster-path', 'sc-f-overview', 'sc-f-enabled',
    'sc-templates-count', 'sc-templates-list',
    'sc-pt-search-card', 'sc-pt-search-site-select', 'sc-pt-search-media-type', 'sc-pt-search-sub',
    'sc-pt-search-keyword', 'sc-pt-search-free-only', 'sc-pt-site-selected-count',
    'sc-pt-search-site-chips', 'sc-pt-search-status', 'sc-pt-result-controls',
    'sc-pt-res-matched-only', 'sc-pt-res-free-only', 'sc-pt-res-filter', 'sc-pt-res-sort', 'sc-pt-res-count',
    'sc-pt-push-client', 'sc-pt-push-save-path', 'sc-pt-push-category',
    'sc-pt-search-tbody', 'sc-pt-sites-tbody', 'sc-pt-history-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-content-modal'].classList.add('hidden');
  elements['sc-content-edit-summary'].classList.add('hidden');
  elements['sc-content-modal-edit-actions'].classList.add('hidden');
  elements['sc-panel-pt'].classList.add('hidden');

  const siteCbs = [
    { checked: true, getAttribute: a => (a === 'data-sc-pt-search-site' ? '11' : ''), closest: () => null },
    { checked: true, getAttribute: a => (a === 'data-sc-pt-search-site' ? '22' : ''), closest: () => null },
  ];

  let capturedSearchReq = null;
  let capturedPushReq = null;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-pt-search-site]') return siteCbs;
        return [];
      },
      addEventListener(type, fn) {
        listeners[type] = listeners[type] || [];
        listeners[type].push(fn);
      },
    },
    async fetch(url, opts) {
      if (url.endsWith('/pt/search')) {
        capturedSearchReq = JSON.parse(opts.body);
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              site_statuses: [
                { site_id: 11, site_name: 'M-Team', count: 2 },
                { site_id: 22, site_name: 'HDHome', count: 1 },
              ],
              candidates: [
                { site_id: 11, site_name: 'M-Team', torrent_id: 't0', title: 'Alpha.1080p.WEB.mkv', size_bytes: 5000000000, seeders: 10, leechers: 1, is_free: false, rule_matched: false, rule_score: 20, reject_reason: '分辨率低' },
                { site_id: 11, site_name: 'M-Team', torrent_id: 't1', title: 'Beta.2160p.REMUX.mkv', size_bytes: 60000000000, seeders: 250, leechers: 3, is_free: true, rule_matched: true, rule_score: 95, matched_tags: ['2160p', 'REMUX'] },
                { site_id: 22, site_name: 'HDHome', torrent_id: 't2', title: 'Gamma.2160p.BluRay.mkv', size_bytes: 40000000000, seeders: 80, leechers: 2, is_free: true, rule_matched: true, rule_score: 85, matched_tags: ['2160p'] },
              ],
            },
          }),
        };
      }
      if (url.endsWith('/pt/push')) {
        capturedPushReq = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { status: 'pushed', message: 'ok' } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;

  // 1. MP-style poster card DOM (no .sc-poster-body / .sc-poster-actions, has data-sc-card-id, ep text, progress bar, conditional status pill)
  sc.state.contents = [
    { id: 101, title: '三体', media_type: 'tv', year: 2023, season: 1, start_episode: 1, total_episodes: 30, downloaded_episodes: [1, 2, 3, 4, 5, 6], poster_path: '/santi01.jpg', enabled: true, status: 'active', match_count: 6, source_tag: 'mp_import' },
    { id: 102, title: '沙丘2', media_type: 'movie', year: 2024, poster_path: '/dune02.jpg', enabled: false, status: 'paused', match_count: 1, source_tag: 'manual' },
  ];
  sc.state.total = 2;
  sc.renderContentsGrid();
  const gridHTML = elements['sc-contents-grid'].innerHTML;
  assert.doesNotMatch(gridHTML, /sc-poster-body/);
  assert.doesNotMatch(gridHTML, /sc-poster-actions/);
  assert.match(gridHTML, /data-sc-card-id="101"/);
  assert.match(gridHTML, /class="sc-poster-ep-text">S01 · 6\/30<\/span>/);
  assert.match(gridHTML, /class="sc-poster-ep-pct">20%<\/span>/);
  assert.match(gridHTML, /class="sc-poster-status is-chasing">缺 24 集<\/span>/);
  assert.match(gridHTML, /class="sc-poster-progress" role="progressbar"[^>]*aria-valuemax="30" aria-valuenow="6"><span class="sc-poster-progress-bar" style="width:20%"><\/span><\/div>/);
  assert.match(gridHTML, /class="sc-poster-ep-text">电影 · 2024<\/span>/);
  assert.match(gridHTML, /class="sc-poster-status is-paused">已暂停<\/span>/);
  assert.doesNotMatch(gridHTML, /sc-poster-status is-active/, 'active cards must omit top-right status pill');

  // 2. Clicking card opens modal in edit mode with summary banner, hidden TMDB search, visible edit actions
  const cardTarget = {
    closest(sel) {
      if (sel === '[data-sc-card-id]') return { getAttribute: () => '101' };
      return null;
    },
  };
  (listeners.click || []).forEach(fn => fn({ target: cardTarget }));
  assert.equal(elements['sc-content-modal'].classList.contains('hidden'), false);
  assert.equal(elements['sc-tmdb-search-box'].classList.contains('hidden'), true);
  assert.equal(elements['sc-content-edit-summary'].classList.contains('hidden'), false);
  assert.equal(elements['sc-content-modal-edit-actions'].classList.contains('hidden'), false);
  assert.match(elements['sc-content-edit-summary'].innerHTML, /已入库 6\/30 集/);
  assert.equal(elements['sc-f-start-episode'].value, '1');
  assert.equal(elements['sc-f-total-episodes'].value, '30');

  // Opening add modal restores TMDB search and hides edit-only sections
  sc.openContentModal(null);
  assert.equal(elements['sc-tmdb-search-box'].classList.contains('hidden'), false);
  assert.equal(elements['sc-content-edit-summary'].classList.contains('hidden'), true);
  assert.equal(elements['sc-content-modal-edit-actions'].classList.contains('hidden'), true);

  // 3. Single-site PT search sends site_ids: [22] and media_type: 'tv'
  sc.state.ptSites = [
    { id: 11, name: 'M-Team', domain: 'm-team.cc', adapter_type: 'mteam_v2', enabled: true, search_enabled: true },
    { id: 22, name: 'HDHome', domain: 'hdhome.org', adapter_type: 'nexusphp', enabled: true, search_enabled: true },
  ];
  elements['sc-pt-search-keyword'].value = 'Dune';
  elements['sc-pt-search-media-type'].value = 'tv';
  await sc.selectOnlyPTSite(22, { autoSearch: true });
  assert.ok(capturedSearchReq, 'single-site search must hit /pt/search');
  assert.deepEqual(Array.from(capturedSearchReq.site_ids), [22]);
  assert.equal(capturedSearchReq.media_type, 'tv');
  assert.equal(elements['sc-pt-search-site-select'].value, 'site:22');

  // 4. Client-side filter + sort preserves original candidate index when pushing to qB with override fields
  elements['sc-pt-res-matched-only'].checked = true;
  elements['sc-pt-res-sort'].value = 'size_asc';
  sc.renderPTSearchResults(null);
  assert.equal(elements['sc-pt-res-count'].textContent, '显示 2 / 3 条');
  // Sorted size_asc: Gamma (origIdx=2, 40GB) comes BEFORE Beta (origIdx=1, 60GB)
  const pushIdxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(pushIdxs, [2, 1]);
  assert.match(elements['sc-pt-search-tbody'].innerHTML, /推送到 qB/);

  elements['sc-pt-push-client'].value = '5';
  elements['sc-pt-push-save-path'].value = '/media/custom/';
  elements['sc-pt-push-category'].value = 'tv-4k';
  await sc.pushPTSearchCandidate(2, false);
  assert.ok(capturedPushReq);
  assert.equal(capturedPushReq.torrent_id, 't2');
  assert.equal(capturedPushReq.client_id, 5);
  assert.equal(capturedPushReq.save_path, '/media/custom/');
  assert.equal(capturedPushReq.category, 'tv-4k');
  assert.match(elements['sc-pt-search-tbody'].innerHTML, /已推送/);
});

test('Poster Wall view toggle persistence, poster_path normalization, and complete Dry-Run UI removal across Tabs 3/5/6', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // Dry-Run controls removed from template
  assert.doesNotMatch(tpl, /id="sc-pop-dry-default"/);
  assert.doesNotMatch(tpl, /id="sc-btn-popular-dryrun"/);
  assert.doesNotMatch(tpl, /id="sc-pt-dry-default"/);
  assert.doesNotMatch(tpl, /id="sc-btn-pt-rss-dryrun"/);
  assert.doesNotMatch(tpl, /id="sc-pt-hist-dryrun"/);
  assert.doesNotMatch(tpl, /<option value="would_push">/);
  assert.doesNotMatch(tpl.replace(/sc-rh-f-hhkan-dry-run/g, ''), /Dry-Run/i);

  const storage = {};
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-contents-grid-wrap': makeElement('sc-contents-grid-wrap'),
    'sc-contents-table-wrap': makeElement('sc-contents-table-wrap', { classes: ['hidden'] }),
    'sc-contents-grid': makeElement('sc-contents-grid'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
    'sc-contents-count-pill': makeElement('sc-contents-count-pill'),
  };
  let popularRunBody = null;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    localStorage: {
      getItem: k => (Object.prototype.hasOwnProperty.call(storage, k) ? storage[k] : null),
      setItem: (k, v) => { storage[k] = String(v); },
    },
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      if (url.endsWith('/popular/run')) {
        popularRunBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { id: 0, fetched_count: 1, added_count: 1 } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  // Default view mode is grid; toggling persists to localStorage
  assert.equal(sc.state.viewMode, 'grid');
  sc.setViewMode('table');
  assert.equal(sc.state.viewMode, 'table');
  assert.equal(storage.mh_subs_view_mode_v1, 'table');
  assert.equal(elements['sc-contents-grid-wrap'].classList.contains('hidden'), true);
  assert.equal(elements['sc-contents-table-wrap'].classList.contains('hidden'), false);
  sc.setViewMode('grid');
  assert.equal(storage.mh_subs_view_mode_v1, 'grid');

  // normalizePosterPath validates safe paths & rejects unsafe paths
  assert.equal(sc.normalizePosterPath('/AbCd_1234.JPG'), '/AbCd_1234.jpg');
  assert.equal(sc.normalizePosterPath('AbCd_1234.png'), '/AbCd_1234.png');
  assert.equal(sc.normalizePosterPath('https://image.tmdb.org/t/p/w500/kyeqWdyUXW608qlYkRqosgbbJyK.jpg'), '/kyeqWdyUXW608qlYkRqosgbbJyK.jpg');
  assert.equal(sc.normalizePosterPath('https://evil.example/t/p/w500/AbCd1234.jpg'), '');
  assert.equal(sc.normalizePosterPath('/../secret.jpg'), '');
  assert.equal(sc.normalizePosterPath('/bad.svg'), '');

  // Popular config & run always default dry_run to false
  const popCfg = sc.collectPopularConfig();
  assert.equal(popCfg.dry_run_default, false);
  await sc.triggerPopularRun();
  assert.ok(popularRunBody && popularRunBody.dry_run === false);

  // Compact poster wall priority & pageSize=36: first 6 eager+high, index 6+ lazy, all w185 + is-loaded
  assert.equal(sc.state.pageSize, 36);
  const loadedClasses = new Set();
  const mockImgComplete = {
    complete: true,
    naturalWidth: 185,
    classList: { add(c) { loadedClasses.add(c); } },
  };
  elements['sc-contents-grid'].querySelectorAll = sel => (sel === '.sc-poster-img' ? [mockImgComplete] : []);
  sc.state.contents = Array.from({ length: 8 }, (_, idx) => ({
    id: idx + 1,
    title: 'PosterItem-' + (idx + 1),
    media_type: idx % 2 === 0 ? 'movie' : 'tv',
    year: 2025,
    season: idx % 2 === 0 ? 0 : 1,
    poster_path: '/posterFile0' + (idx + 1) + '.jpg',
    source_tag: 'manual',
    enabled: true,
    status: 'active',
    match_count: idx,
  }));
  sc.state.total = 8;
  sc.renderContentsGrid();
  const imgTags = [...elements['sc-contents-grid'].innerHTML.matchAll(/<img\b[^>]*class="sc-poster-img"[^>]*>/g)].map(m => m[0]);
  assert.equal(imgTags.length, 8);
  for (let i = 0; i < 6; i++) {
    assert.match(imgTags[i], /size=w185/);
    assert.match(imgTags[i], /loading="eager"/);
    assert.match(imgTags[i], /fetchpriority="high"/);
    assert.match(imgTags[i], /decoding="async"/);
    assert.match(imgTags[i], /onload="this\.classList\.add\('is-loaded'\)"/);
  }
  for (let i = 6; i < 8; i++) {
    assert.match(imgTags[i], /size=w185/);
    assert.match(imgTags[i], /loading="lazy"/);
    assert.doesNotMatch(imgTags[i], /fetchpriority="high"/);
    assert.match(imgTags[i], /decoding="async"/);
  }
  assert.equal(loadedClasses.has('is-loaded'), true);
});

test('Scroll compositor perf regression: subscriptions.css eliminates backdrop-filter blur, content-visibility, and hover transform thrash', () => {
  const subCss = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // 1. Zero backdrop-filter: blur anywhere in subscriptions.css
  assert.doesNotMatch(subCss, /backdrop-filter\s*:\s*blur\(/i, 'subscriptions.css must not contain backdrop-filter: blur(...)');

  // 2. .sc-toolbar explicitly disables backdrop-filter and will-change
  const toolbarMatch = subCss.match(/\.sc-toolbar\s*\{([^}]*)\}/);
  assert.ok(toolbarMatch, '.sc-toolbar rule must exist');
  assert.match(toolbarMatch[1], /backdrop-filter\s*:\s*none/);
  assert.match(toolbarMatch[1], /-webkit-backdrop-filter\s*:\s*none/);
  assert.match(toolbarMatch[1], /will-change\s*:\s*auto/);

  // 3. Zero content-visibility: auto in subscriptions.css
  assert.doesNotMatch(subCss, /content-visibility\s*:\s*auto/i, 'subscriptions.css must not use content-visibility: auto');

  // 4. .sc-poster-card sets contain: layout style paint
  const posterCardMatch = subCss.match(/\.sc-poster-card\s*\{([^}]*)\}/);
  assert.ok(posterCardMatch, '.sc-poster-card rule must exist');
  assert.match(posterCardMatch[1], /contain\s*:\s*layout\s+style\s+paint/);

  // 5. .sc-poster-card:hover and .sc-poster-card:hover .sc-poster-img do not apply transform/scale
  const hoverBlocks = [...subCss.matchAll(/\.sc-poster-card:hover(?:\s+\.sc-poster-img)?\s*\{([^}]*)\}/g)];
  assert.ok(hoverBlocks.length > 0, 'expected .sc-poster-card:hover rule');
  for (const m of hoverBlocks) {
    assert.doesNotMatch(m[1], /\btransform\b|\bscale\(/i, 'hover rule must not apply transform or scale');
  }
  assert.doesNotMatch(subCss, /\.sc-poster-card:hover\s+\.sc-poster-img\s*\{/);

  // 6. Page-scoped sticky header & table header disable backdrop-filter
  const headerBlurMatch = subCss.match(/body:has\(#sc-root\)\s+header\s+\.apple-blur\s*\{([^}]*)\}/);
  assert.ok(headerBlurMatch, 'body:has(#sc-root) header .apple-blur rule must exist');
  assert.match(headerBlurMatch[1], /backdrop-filter\s*:\s*none/);
  assert.match(headerBlurMatch[1], /-webkit-backdrop-filter\s*:\s*none/);

  const tableThMatch = subCss.match(/\.sc-page\s+table\[data-app-table\]\s+thead\s+th\s*\{([^}]*)\}/);
  assert.ok(tableThMatch, '.sc-page table[data-app-table] thead th rule must exist');
  assert.match(tableThMatch[1], /backdrop-filter\s*:\s*none/);
  assert.match(tableThMatch[1], /-webkit-backdrop-filter\s*:\s*none/);
});

test('Scroll compositor perf regression: layout.css hides #global-toast blur when inactive and restores when visible', () => {
  const layoutCss = fs.readFileSync(path.join(__dirname, '../static/css/layout.css'), 'utf8');

  const baseToastMatch = layoutCss.match(/#global-toast\.app-toast-card\s*\{([^}]*)\}/);
  assert.ok(baseToastMatch, '#global-toast.app-toast-card rule must exist');
  assert.match(baseToastMatch[1], /visibility\s*:\s*hidden/);
  assert.match(baseToastMatch[1], /backdrop-filter\s*:\s*none/);
  assert.match(baseToastMatch[1], /-webkit-backdrop-filter\s*:\s*none/);

  const visibleToastMatch = layoutCss.match(/#global-toast\.app-toast-card\.is-visible\s*\{([^}]*)\}/);
  assert.ok(visibleToastMatch, '#global-toast.app-toast-card.is-visible rule must exist');
  assert.match(visibleToastMatch[1], /visibility\s*:\s*visible/);
  assert.match(visibleToastMatch[1], /backdrop-filter\s*:\s*blur\(/);
  assert.match(visibleToastMatch[1], /-webkit-backdrop-filter\s*:\s*blur\(/);
});

test('Scroll compositor perf regression: app-runtime.js MutationObserver ignores IMG class mutations and syncs modal attribute mutations', () => {
  const runtimeSource = fs.readFileSync(path.join(__dirname, '../static/js/app-runtime.js'), 'utf8');

  let observerCallback = null;
  const rafQueue = [];
  const docQueryAllCalls = [];
  const docListeners = {};
  const winListeners = {};
  const docElementClasses = new Set();

  function makeClassList(initial = []) {
    const set = new Set(initial);
    return {
      add(c) { set.add(c); },
      remove(c) { set.delete(c); },
      toggle(c, force) {
        if (force === undefined) {
          if (set.has(c)) set.delete(c);
          else set.add(c);
        } else if (force) set.add(c);
        else set.delete(c);
      },
      contains(c) { return set.has(c); },
    };
  }

  const fakeHead = { appendChild() {} };
  const fakeBody = { appendChild() {} };

  const modalCloseBtn = {
    nodeType: 1,
    tagName: 'BUTTON',
    disabled: false,
    textContent: '',
    attrs: { 'data-modal-close': '' },
    getAttribute(k) { return this.attrs[k] || null; },
    setAttribute(k, v) { this.attrs[k] = String(v); },
    hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); },
    removeAttribute(k) { delete this.attrs[k]; },
    querySelector() { return null; },
    focus() {},
  };

  const fakeModal = {
    nodeType: 1,
    tagName: 'DIV',
    isConnected: true,
    hidden: false,
    dataset: {},
    attrs: { 'data-app-modal': '' },
    classList: makeClassList(['fixed', 'inset-0']),
    children: [],
    offsetWidth: 400,
    matches(sel) { return sel.includes('[data-app-modal]') || sel.includes('.fixed.inset-0'); },
    contains() { return false; },
    closest() { return null; },
    getAttribute(k) { return this.attrs[k] || null; },
    setAttribute(k, v) { this.attrs[k] = String(v); },
    hasAttribute(k) { return Object.prototype.hasOwnProperty.call(this.attrs, k); },
    querySelector(sel) {
      if (sel.includes('data-modal-close')) return modalCloseBtn;
      if (sel.includes('button')) return modalCloseBtn;
      return null;
    },
    querySelectorAll() { return [modalCloseBtn]; },
  };

  let modalVisible = false;

  const mockDocument = {
    currentScript: { src: 'http://localhost/static/js/app-runtime.js?v=1' },
    head: fakeHead,
    body: fakeBody,
    activeElement: null,
    hidden: false,
    scrollingElement: { scrollTop: 0, scrollLeft: 0, addEventListener() {}, scrollTo() {} },
    documentElement: { classList: makeClassList([...docElementClasses]) },
    getElementById() { return null; },
    createElement(tag) {
      return {
        tagName: String(tag).toUpperCase(),
        id: '',
        className: '',
        textContent: '',
        classList: makeClassList(),
        setAttribute() {},
      };
    },
    querySelector() { return null; },
    querySelectorAll(sel) {
      docQueryAllCalls.push(sel);
      if (sel === '[data-app-modal], .fixed.inset-0') {
        return modalVisible ? [fakeModal] : [];
      }
      return [];
    },
    contains() { return true; },
    addEventListener(type, fn) {
      docListeners[type] = docListeners[type] || [];
      docListeners[type].push(fn);
    },
  };

  const ctx = {
    URL,
    console,
    navigator: { onLine: true },
    location: { href: 'http://localhost/subscriptions', origin: 'http://localhost', pathname: '/subscriptions', search: '' },
    history: { scrollRestoration: 'auto' },
    performance: { now: () => 0 },
    sessionStorage: { getItem: () => null, setItem() {} },
    localStorage: { getItem: () => null, setItem() {}, removeItem() {} },
    setTimeout(fn) { return 1; },
    clearTimeout() {},
    requestAnimationFrame(fn) {
      rafQueue.push(fn);
      return rafQueue.length;
    },
    getComputedStyle(el) {
      if (el === fakeModal) {
        return modalVisible
          ? { display: 'flex', visibility: 'visible', opacity: '1' }
          : { display: 'none', visibility: 'visible', opacity: '1' };
      }
      return { display: 'block', visibility: 'visible', opacity: '1' };
    },
    fetch: async () => ({ ok: true, json: async () => ({}) }),
    MutationObserver: class {
      constructor(cb) { observerCallback = cb; }
      observe() {}
      disconnect() {}
    },
    addEventListener(type, fn) {
      winListeners[type] = winListeners[type] || [];
      winListeners[type].push(fn);
    },
    document: mockDocument,
  };
  ctx.window = ctx;

  vm.runInNewContext(runtimeSource, ctx);

  // Trigger DOMContentLoaded to install MutationObserver
  (docListeners.DOMContentLoaded || []).forEach(fn => fn());
  assert.equal(typeof observerCallback, 'function', 'MutationObserver must be installed on DOMContentLoaded');

  // Clear initial DOMContentLoaded scan logs & queued rAFs
  docQueryAllCalls.length = 0;
  rafQueue.length = 0;

  // 1. Firing an attributes mutation (class) on an IMG element must NOT schedule rAF or trigger full-document querySelectorAll scans
  const fakeImg = {
    nodeType: 1,
    tagName: 'IMG',
    isConnected: true,
    matches() { return false; },
    contains() { return false; },
    querySelector() { return null; },
  };
  observerCallback([{
    type: 'attributes',
    attributeName: 'class',
    target: fakeImg,
    addedNodes: [],
    removedNodes: [],
  }]);
  assert.equal(rafQueue.length, 0, 'IMG class mutation must not schedule requestAnimationFrame');
  assert.equal(docQueryAllCalls.length, 0, 'IMG class mutation must not trigger document.querySelectorAll scans');

  // 2. Firing an attributes mutation (class) on a modal element MUST schedule rAF and run syncDialogs()
  modalVisible = true;
  observerCallback([{
    type: 'attributes',
    attributeName: 'class',
    target: fakeModal,
    addedNodes: [],
    removedNodes: [],
  }]);
  assert.equal(rafQueue.length, 1, 'Modal attribute mutation must schedule requestAnimationFrame');
  const cb = rafQueue.shift();
  cb();
  assert.ok(
    docQueryAllCalls.includes('[data-app-modal], .fixed.inset-0'),
    'syncDialogs() must query [data-app-modal], .fixed.inset-0 when modal attribute mutates'
  );
  assert.equal(mockDocument.documentElement.classList.contains('app-modal-open'), true, 'syncDialogs() must add app-modal-open on html');
  assert.equal(docQueryAllCalls.includes('button, a[role="button"]'), false, 'Modal attribute mutation alone must not rescan entire document action semantics');
});

test('MoviePilot PT filter toolbar: 7 metadata extractors handle structured fields, title/subtitle parsing, and meaningless group filtering', () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch() { return { ok: true, json: async () => ({ status: 'success', data: {} }) }; },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  const sc = ctx.SubscriptionCenter;

  // 1. site
  assert.equal(sc.extractPTSite({ site_name: 'SiteAlpha', site_domain: 'alpha.example' }), 'SiteAlpha');
  assert.equal(sc.extractPTSite({ site_name: '', site_domain: 'beta.example' }), 'beta.example');
  assert.equal(sc.extractPTSite({}), '未知站点');

  // 2. season (multi-season range, structured season, complete series, movie without season)
  assert.equal(sc.extractPTSeason({ season: 2, title: 'Synthetic.Series.S02E05.1080p.WEB-DL.mkv' }), 'S02');
  assert.equal(sc.extractPTSeason({ season: 1, title: 'Synthetic.Series.S01-S03.2160p.BluRay.x265-GroupA' }), 'S01-S03');
  assert.equal(sc.extractPTSeason({ season: 0, title: 'Synthetic.Series.Complete.Series.1080p.WEB-DL' }), '全季');
  assert.equal(sc.extractPTSeason({ season: 0, title: 'Synthetic.Drama.2025.1080p', subtitle: '全季合集 中字' }), '全季');
  assert.equal(sc.extractPTSeason({ season: 0, title: 'Synthetic.Movie.2025.2160p.REMUX.mkv' }), '无季标');

  // 3. promotion (structured flags, discount codes, title/tags fallback, avoid false positive on DRM-Free)
  assert.equal(sc.extractPTPromotion({ is_2x_free: true, is_free: true, discount: '2xFree' }), '2xFree');
  assert.equal(sc.extractPTPromotion({ is_free: true, discount: 'Free' }), 'Free');
  assert.equal(sc.extractPTPromotion({ discount: 'PERCENT_50' }), '50%');
  assert.equal(sc.extractPTPromotion({ discount: '_2X_PERCENT_50' }), '2x50%');
  assert.equal(sc.extractPTPromotion({ discount: 'PERCENT_30' }), '30%');
  assert.equal(sc.extractPTPromotion({ discount: '_2X' }), '2x');
  assert.equal(sc.extractPTPromotion({ title: 'Synthetic.Film.2025.2160p [50%]' }), '50%');
  assert.equal(sc.extractPTPromotion({ title: 'Synthetic.Audio.DRM-Free.1080p.mkv' }), '普通');

  // 4. videoCodec
  assert.equal(sc.extractPTVideoCodec({ title: 'Synthetic.Film.2025.2160p.WEB-DL.H.265-GroupA.mkv' }), 'H.265 / HEVC');
  assert.equal(sc.extractPTVideoCodec({ title: 'Synthetic.Film.2025.1080p.BluRay.x264-GroupB' }), 'H.264 / AVC');
  assert.equal(sc.extractPTVideoCodec({ title: 'Synthetic.Film.2025.1080p.AV1-GroupC' }), 'AV1');
  assert.equal(sc.extractPTVideoCodec({ title: 'Synthetic.Film.2025.720p.VP9.mkv' }), 'VP9');
  assert.equal(sc.extractPTVideoCodec({ title: 'Synthetic.Film.2008.1080p.BluRay.VC-1.REMUX' }), 'VC-1');
  assert.equal(sc.extractPTVideoCodec({ title: 'Synthetic.Film.2005.1080i.HDTV.MPEG2.ts' }), 'MPEG2');

  // 5. quality
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.2160p.UHD.BluRay.REMUX.HEVC-GroupA' }), 'Remux');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.2160p.UHD.BluRay.DIY.BDMV.iso' }), '原盘/ISO');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.1080p.BluRay.x264-GroupB' }), 'BluRay');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.2160p.WEB-DL.H265-GroupA' }), 'WEB-DL');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.1080p.WEBRip.x265-GroupC' }), 'WEBRip');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.720p.HDTV.x264-GroupD' }), 'HDTV');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.1080p.BDRip.HEVC-GroupE' }), 'BDRip');
  assert.equal(sc.extractPTQuality({ title: 'Synthetic.Film.2025.480p.DVDRip.XviD-GroupF' }), 'DVDRip');

  // 6. resolution
  assert.equal(sc.extractPTResolution({ title: 'Synthetic.Film.2025.2160p.WEB-DL' }), '2160p / 4K');
  assert.equal(sc.extractPTResolution({ title: 'Synthetic.Film.2025.4K.HDR.mkv' }), '2160p / 4K');
  assert.equal(sc.extractPTResolution({ title: 'Synthetic.Film.2025.1080p.BluRay' }), '1080p');
  assert.equal(sc.extractPTResolution({ title: 'Synthetic.Film.2025.1080i.HDTV' }), '1080i');
  assert.equal(sc.extractPTResolution({ title: 'Synthetic.Film.2025.720p.HDTV' }), '720p');
  assert.equal(sc.extractPTResolution({ title: 'Synthetic.Film.2025.480p.DVDRip' }), '480p / SD');

  // 7. releaseGroup (structured, -Group, @Group, [Group], and rejects meaningless tokens)
  assert.equal(sc.extractPTReleaseGroup({ release_group: 'StructTeam', title: 'Synthetic.2025.1080p' }), 'StructTeam');
  assert.equal(sc.extractPTReleaseGroup({ title: 'Synthetic.Film.2025.2160p.WEB-DL.H265-GroupAlpha.mkv' }), 'GroupAlpha');
  assert.equal(sc.extractPTReleaseGroup({ title: 'Synthetic.Film.2025.1080p.BluRay.x264-TeamBeta@SiteTwo' }), 'TeamBeta@SiteTwo');
  assert.equal(sc.extractPTReleaseGroup({ title: 'Synthetic.Film.2025.720p.HDTV.x264@SiteOne' }), 'SiteOne');
  assert.equal(sc.extractPTReleaseGroup({ title: '[StudioGamma] Synthetic Show 01 [1080p][AV1]' }), 'StudioGamma');
  assert.equal(sc.extractPTReleaseGroup({ title: 'Synthetic.Film.2025.2160p.WEB-DL.mkv' }), '未知');
  assert.equal(sc.extractPTReleaseGroup({ title: 'Synthetic.Film.2025.1080p.BluRay.DTS-HD.mkv' }), '未知');
  assert.equal(sc.extractPTReleaseGroup({ title: 'Synthetic.Film.2025.1080p.VC-1.mkv' }), '未知');
});

test('MoviePilot PT filter toolbar: same-dim OR / cross-dim AND filtering, sorting, unified panel sync, count pill, Escape/outside close', () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const listeners = {};
  const dimButtons = ['site', 'season', 'promotion', 'videoCodec', 'quality', 'resolution', 'releaseGroup', 'all'].map(dim => {
    const el = makeElement('btn-dim-' + dim);
    el.getAttribute = attr => (attr === 'data-sc-mp-dim' ? dim : '');
    return el;
  });
  const dimBadges = ['site', 'season', 'promotion', 'videoCodec', 'quality', 'resolution', 'releaseGroup', 'all'].map(dim => {
    const el = makeElement('badge-dim-' + dim, { classes: ['hidden'] });
    el.getAttribute = attr => (attr === 'data-sc-mp-badge' ? dim : '');
    return el;
  });

  const ids = [
    'sc-pt-result-controls', 'sc-pt-mp-count-pill', 'sc-pt-mp-count-text',
    'sc-pt-mp-sort-btn', 'sc-pt-mp-sort-label', 'sc-pt-mp-sort-menu',
    'sc-pt-mp-dim-popover', 'sc-pt-mp-all-panel', 'sc-pt-mp-all-dims',
    'sc-pt-mp-active-bar', 'sc-pt-mp-active-tags', 'sc-pt-mp-clear-all',
    'sc-pt-mp-reset-all', 'sc-pt-mp-close-all', 'sc-pt-search-status',
    'sc-pt-res-matched-only', 'sc-pt-res-free-only', 'sc-pt-res-filter',
    'sc-pt-res-sort', 'sc-pt-res-count', 'sc-pt-search-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  ['sc-pt-mp-sort-menu', 'sc-pt-mp-dim-popover', 'sc-pt-mp-all-panel', 'sc-pt-mp-active-bar'].forEach(id => {
    elements[id].classList.add('hidden');
  });

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-mp-dim]') return dimButtons;
        if (sel === '[data-sc-mp-badge]') return dimBadges;
        return [];
      },
      addEventListener(type, fn) {
        listeners[type] = listeners[type] || [];
        listeners[type].push(fn);
      },
    },
    async fetch() { return { ok: true, json: async () => ({ status: 'success', data: {} }) }; },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.init();

  sc.state.ptSearchCandidates = [
    {
      site_id: 1, site_name: 'SiteAlpha', torrent_id: 'c0',
      title: 'Synth.Show.S01E01.2160p.WEB-DL.H265-GroupA.mkv',
      size_bytes: 12_000_000_000, seeders: 45, leechers: 2,
      discount: 'Free', is_free: true, is_2x_free: false,
      pub_date: '2026-12-20T08:00:00Z', season: 1, rule_matched: true, rule_score: 85, matched_tags: ['2160p'],
    },
    {
      site_id: 1, site_name: 'SiteAlpha', torrent_id: 'c1',
      title: 'Synth.Show.S02E01.1080p.BluRay.x264-GroupB.mkv',
      size_bytes: 32_000_000_000, seeders: 180, leechers: 4,
      discount: '2xFree', is_free: true, is_2x_free: true,
      pub_date: '2026-12-28T10:00:00Z', season: 2, rule_matched: true, rule_score: 75, matched_tags: ['1080p'],
    },
    {
      site_id: 2, site_name: 'SiteBeta', torrent_id: 'c2',
      title: 'Synth.Show.S01E02.2160p.UHD.BluRay.REMUX.HEVC-GroupA.mkv',
      size_bytes: 64_000_000_000, seeders: 95, leechers: 1,
      discount: '50%', is_free: false, is_2x_free: false,
      pub_date: '2026-12-25T12:00:00Z', season: 1, rule_matched: true, rule_score: 96, matched_tags: ['2160p', 'REMUX'],
    },
    {
      site_id: 3, site_name: 'SiteGamma', torrent_id: 'c3',
      title: 'Synth.Show.S01-S03.720p.HDTV.AV1-GroupC.mkv',
      size_bytes: 8_000_000_000, seeders: 12, leechers: 0,
      discount: '', is_free: false, is_2x_free: false,
      pub_date: '2026-12-10T06:00:00Z', season: 1, rule_matched: false, rule_score: 20, reject_reason: '分辨率低',
    },
  ];
  sc.state.ptSearchSiteStatuses = [
    { site_id: 1, site_name: 'SiteAlpha', count: 2 },
    { site_id: 2, site_name: 'SiteBeta', count: 1 },
    { site_id: 3, site_name: 'SiteGamma', count: 1 },
  ];

  // Initial unfiltered render: purple pill shows "4 个资源"
  sc.renderPTSearchResults(null);
  assert.equal(elements['sc-pt-mp-count-text'].textContent, '4 个资源');
  assert.equal(elements['sc-pt-mp-sort-label'].textContent, '默认');
  assert.equal(elements['sc-pt-mp-active-bar'].classList.contains('hidden'), true);

  // Same-dimension OR: promotion = Free OR 2xFree -> matches c0, c1 (2 / 4)
  sc.togglePTMPFilterValue('promotion', 'Free');
  sc.togglePTMPFilterValue('promotion', '2xFree');
  assert.equal(elements['sc-pt-mp-count-text'].textContent, '2 / 4 个资源');
  assert.equal(elements['sc-pt-mp-active-bar'].classList.contains('hidden'), false);
  assert.match(elements['sc-pt-mp-active-tags'].innerHTML, /Free/);
  assert.match(elements['sc-pt-mp-active-tags'].innerHTML, /2xFree/);
  const promoBadge = dimBadges.find(b => b.getAttribute('data-sc-mp-badge') === 'promotion');
  assert.equal(promoBadge.textContent, '2');
  assert.equal(promoBadge.classList.contains('hidden'), false);
  // Two-way sync: unified panel reflects selected Free & 2xFree chips
  assert.match(elements['sc-pt-mp-all-dims'].innerHTML, /sc-mp-all-chip is-selected" data-sc-mp-chip-dim="promotion" data-sc-mp-chip-val="Free"/);
  assert.match(elements['sc-pt-mp-all-dims'].innerHTML, /sc-mp-all-chip is-selected" data-sc-mp-chip-dim="promotion" data-sc-mp-chip-val="2xFree"/);

  // Cross-dimension AND: add resolution = 2160p / 4K -> narrows to c0 only (1 / 4)
  sc.togglePTMPFilterValue('resolution', '2160p / 4K');
  assert.equal(elements['sc-pt-mp-count-text'].textContent, '1 / 4 个资源');
  let idxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(idxs, [0]);

  // Reset all clears every dimension, keyword, matchedOnly, and restores "4 个资源"
  sc.setPTMPMatchedOnly(true);
  sc.setPTMPKeyword('Synth');
  sc.resetPTMPFilters();
  assert.equal(elements['sc-pt-mp-count-text'].textContent, '4 个资源');
  assert.equal(elements['sc-pt-res-matched-only'].checked, false);
  assert.equal(elements['sc-pt-res-filter'].value, '');
  assert.equal(elements['sc-pt-mp-active-bar'].classList.contains('hidden'), true);
  assert.equal(promoBadge.classList.contains('hidden'), true);

  // Sorting modes: seeders, size_desc, pub_date, score, site
  sc.setPTMPSort('seeders');
  assert.equal(elements['sc-pt-mp-sort-label'].textContent, '做种数');
  idxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(idxs, [1, 2, 0, 3]);

  sc.setPTMPSort('size_desc');
  assert.equal(elements['sc-pt-mp-sort-label'].textContent, '文件大小');
  idxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(idxs, [2, 1, 0, 3]);

  sc.setPTMPSort('pub_date');
  assert.equal(elements['sc-pt-mp-sort-label'].textContent, '发布时间');
  idxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(idxs, [1, 2, 0, 3]);

  sc.setPTMPSort('score');
  assert.equal(elements['sc-pt-mp-sort-label'].textContent, '评分');
  idxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(idxs, [2, 0, 1, 3]);

  sc.setPTMPSort('site');
  assert.equal(elements['sc-pt-mp-sort-label'].textContent, '站点');
  idxs = [...elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(idxs, [0, 1, 2, 3]);

  // Opening a single-dimension popover renders options & closes on Escape
  sc.togglePTMPPopover('quality');
  assert.equal(elements['sc-pt-mp-dim-popover'].classList.contains('hidden'), false);
  assert.match(elements['sc-pt-mp-dim-popover'].innerHTML, /Remux/);
  assert.match(elements['sc-pt-mp-dim-popover'].innerHTML, /WEB-DL/);
  let escPrevented = false;
  (listeners.keydown || []).forEach(fn => fn({ key: 'Escape', defaultPrevented: false, preventDefault() { escPrevented = true; } }));
  assert.equal(escPrevented, true);
  assert.equal(elements['sc-pt-mp-dim-popover'].classList.contains('hidden'), true);

  // Opening unified 综合筛选 panel and clicking outside closes it
  sc.togglePTMPPopover('all');
  assert.equal(elements['sc-pt-mp-all-panel'].classList.contains('hidden'), false);
  (listeners.click || []).forEach(fn => fn({ target: { closest: () => null } }));
  assert.equal(elements['sc-pt-mp-all-panel'].classList.contains('hidden'), true);
});

test('Poster wall grid fill & zero backdrop-filter regression: @container sc-wall columns divide 36 evenly, pageSize stays 36, #sc-root padding converged, zero active backdrop-filter', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const twCss = fs.readFileSync(path.join(__dirname, '../static/css/tailwind.min.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Extract every .sc-poster-wall grid-template-columns repeat(N, minmax(0, 1fr)) rule
  const wallSectionStart = css.indexOf('.sc-poster-wall {');
  const wallSectionEnd = css.indexOf('.sc-poster-empty {');
  assert.ok(wallSectionStart !== -1 && wallSectionEnd > wallSectionStart, 'expected .sc-poster-wall breakpoint block');
  const wallBlock = css.slice(wallSectionStart, wallSectionEnd);
  const colMatches = [...wallBlock.matchAll(/grid-template-columns\s*:\s*repeat\((\d+),\s*minmax\(0,\s*1fr\)\)/g)];
  const cols = colMatches.map(m => Number(m[1]));
  assert.deepEqual(cols, [2, 3, 4, 6, 9, 12], 'poster wall breakpoints must use exact divisors of 36: [2, 3, 4, 6, 9, 12]');
  for (const n of cols) {
    assert.equal(36 % n, 0, `column count ${n} must divide pageSize 36 evenly`);
  }
  assert.doesNotMatch(wallBlock, /min-width:\s*760px/, '5-column breakpoint (760px) must be removed');
  assert.doesNotMatch(wallBlock, /min-width:\s*1160px/, '7-column breakpoint (1160px) must be removed');
  assert.doesNotMatch(wallBlock, /min-width:\s*1140px/, '8-column breakpoint (1140px) must be replaced by 9-column 1200px');

  // 2. state.pageSize stays fixed at 36
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: { readyState: 'complete', getElementById: () => null, querySelectorAll: () => [], addEventListener() {} },
    async fetch() { return { ok: true, json: async () => ({ status: 'success', data: {} }) }; },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  assert.equal(ctx.SubscriptionCenter.state.pageSize, 36);

  // 3. #sc-root bottom padding converged to pb-28 md:pb-8 (and both exist in tailwind.min.css)
  const rootMatch = tpl.match(/<div\s+id="sc-root"\s+class="([^"]+)"/);
  assert.ok(rootMatch, '#sc-root element must exist');
  assert.match(rootMatch[1], /\bpb-28\b/);
  assert.match(rootMatch[1], /\bmd:pb-8\b/);
  assert.doesNotMatch(rootMatch[1], /\bpb-32\b/);
  assert.match(twCss, /\.pb-28\b/);
  assert.match(twCss, /\.md\\:pb-8\b/);

  // 4. Static CSS scan: ZERO active backdrop-filter (every occurrence must be explicit `none`)
  const bfMatches = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `subscriptions.css must not use active backdrop-filter: ${m[0]}`);
  }
  assert.doesNotMatch(css, /backdrop-filter\s*:\s*blur\(/i, 'subscriptions.css must have zero backdrop-filter blur');
});

test('Subscription Center action buttons moved to Tab 2 (规则与导入) and Tab 1 toolbar stays filter-only', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  const contentsStart = tpl.indexOf('id="sc-panel-contents"');
  const templatesStart = tpl.indexOf('id="sc-panel-templates"');
  const popularStart = tpl.indexOf('id="sc-panel-popular"');
  assert.ok(contentsStart !== -1 && templatesStart > contentsStart && popularStart > templatesStart);

  const contentsPanel = tpl.slice(contentsStart, templatesStart);
  const templatesPanel = tpl.slice(templatesStart, popularStart);

  const movedButtonIds = [
    'sc-btn-refresh-contents',
    'sc-btn-export-backup',
    'sc-btn-open-import',
    'sc-btn-add-content',
  ];

  // 1. Tab 1 (#sc-panel-contents) MUST NOT contain any of the 4 action buttons, while keeping filter & batch controls
  for (const btnId of movedButtonIds) {
    assert.equal(contentsPanel.includes(`id="${btnId}"`), false, `#sc-panel-contents must not contain #${btnId}`);
  }
  assert.match(contentsPanel, /class="sc-filter-grid"/);
  assert.match(contentsPanel, /id="sc-filter-q"/);
  assert.match(contentsPanel, /id="sc-filter-media-type"/);
  assert.match(contentsPanel, /id="sc-filter-status"/);
  assert.match(contentsPanel, /id="sc-filter-source"/);
  assert.match(contentsPanel, /id="sc-batch-bar"/);

  // 2. Tab 2 (#sc-panel-templates) MUST contain ALL 4 action buttons inside .sc-quick-actions-card strictly above #sc-templates-card
  const templatesCardIdx = templatesPanel.indexOf('id="sc-templates-card"');
  const quickCardIdx = templatesPanel.indexOf('sc-quick-actions-card');
  assert.ok(quickCardIdx !== -1 && templatesCardIdx !== -1, 'Expected .sc-quick-actions-card and #sc-templates-card in #sc-panel-templates');
  assert.ok(quickCardIdx < templatesCardIdx, '.sc-quick-actions-card must appear strictly above #sc-templates-card');
  const aboveTemplates = templatesPanel.slice(0, templatesCardIdx);
  for (const btnId of movedButtonIds) {
    assert.equal(aboveTemplates.includes(`id="${btnId}"`), true, `#sc-panel-templates must contain #${btnId} above #sc-templates-card`);
  }

  // 3. CSS defines .sc-card.sc-quick-actions-card without active backdrop-filter
  const quickCardCss = css.match(/\.sc-card\.sc-quick-actions-card\s*\{([^}]*)\}/);
  assert.ok(quickCardCss, '.sc-card.sc-quick-actions-card CSS rule must exist');
  assert.match(quickCardCss[1], /backdrop-filter\s*:\s*none/);
  assert.match(quickCardCss[1], /-webkit-backdrop-filter\s*:\s*none/);

  // 4. Empty state hints reference 「规则与导入」 and manual refresh button provides toast feedback while automatic loadContents stays quiet
  const toasts = [];
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-contents-grid': makeElement('sc-contents-grid'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
    'sc-contents-count-pill': makeElement('sc-contents-count-pill'),
    'sc-batch-bar': makeElement('sc-batch-bar', { classes: ['hidden'] }),
    'sc-batch-count': makeElement('sc-batch-count'),
    'sc-btn-refresh-contents': makeElement('sc-btn-refresh-contents'),
  };
  const iconClasses = new Set();
  elements['sc-btn-refresh-contents'].querySelector = sel => (sel === 'i' ? {
    classList: {
      add(c) { iconClasses.add(c); },
      remove(c) { iconClasses.delete(c); },
      contains(c) { return iconClasses.has(c); },
    },
  } : null);

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url.includes('/contents?')) {
        return {
          ok: true,
          json: async () => ({ status: 'success', data: { total: 0, stats: { total: 0, active: 0, movies: 0, tv_shows: 0 }, items: [] } }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  assert.match(elements['sc-contents-grid'].innerHTML, /可前往「规则与导入」点击「添加订阅」开始追更/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /可前往「规则与导入」点击「添加订阅」开始追更/);

  // Automatic loadContents() stays quiet (no success toast)
  toasts.length = 0;
  await sc.loadContents();
  assert.equal(toasts.length, 0, 'automatic loadContents() must not emit a toast on success');

  // Button-triggered refresh emits success toast and cleans up spin state
  await sc.refreshContentsFromButton();
  assert.equal(toasts.length, 1);
  assert.equal(toasts[0].type, 'success');
  assert.equal(toasts[0].title, '订阅列表已刷新');
  assert.equal(elements['sc-btn-refresh-contents'].disabled, false);
  assert.equal(iconClasses.has('fa-spin'), false);
});

test('Apple Bento Tabs 2-5 polish regression: header glow, lowered Bento breakpoints, pill toggle switches, PT capsule chips, and Tab 5 monograms', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Header ambient glow with pointer-events: none & zero backdrop-filter
  const headerGlow = css.match(/\.sc-header::before\s*\{([^}]*)\}/);
  assert.ok(headerGlow, '.sc-header::before ambient glow must exist');
  assert.match(headerGlow[1], /pointer-events\s*:\s*none/);
  assert.doesNotMatch(headerGlow[1], /backdrop-filter/);

  // 2. Lowered container breakpoints for 1160px & 1440px zero-orphan Bento layouts
  assert.match(css, /@container\s+sc-split\s*\(min-width:\s*820px\)/);
  assert.match(css, /@container\s+sc-src\s*\(min-width:\s*780px\)/);
  assert.match(css, /@container\s+sc-prov\s*\(min-width:\s*780px\)/);
  assert.doesNotMatch(css, /@container\s+sc-prov\s*\(min-width:\s*1320px\)/, 'Tab 5 must stay 3x3 on wide desktop rather than 4+4+1 orphan');

  // 3. Pill toggle switches on Tab 3 option cards & source cards (appearance: none over native checkbox)
  assert.match(css, /\.sc-toggle-card\s+input\[type="checkbox"\][\s\S]*?appearance:\s*none/);
  assert.match(css, /\.sc-source-card\s+input\[type="checkbox"\]\[data-sc-src-field="enabled"\]/);
  assert.match(css, /\.sc-source-card:has\(input\[data-sc-src-field="enabled"\]:checked\)/);

  // 4. Tab 4 Apple capsule site pills & single-row site action bar
  const sitePillMatch = css.match(/\.sc-site-pill\s*\{([^}]*)\}/);
  assert.ok(sitePillMatch, '.sc-site-pill rule must exist');
  assert.match(sitePillMatch[1], /border-radius\s*:\s*9999px/);
  assert.match(css, /\.sc-pt-site-actions\s*\{[^}]*flex-wrap\s*:\s*nowrap/);

  // 5. Tab 5 subtitle simplified (no hardcoded "8 个资源站" or engineering jargon) and monogram squircle rendered
  assert.doesNotMatch(tpl, /洁净室原生适配\s*8\s*个资源站/);
  assert.match(tpl, /按优先级自动检索与转存，凭据加密存储/);

  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-templates-count': makeElement('sc-templates-count'),
    'sc-templates-list': makeElement('sc-templates-list'),
    'sc-pop-sources-grid': makeElement('sc-pop-sources-grid'),
    'sc-pt-sites-grid': makeElement('sc-pt-sites-grid'),
    'sc-pt-sites-summary': makeElement('sc-pt-sites-summary'),
    'sc-rh-providers-grid': makeElement('sc-rh-providers-grid'),
  };
  const rhCtx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url.endsWith('/rule-templates')) {
        return { ok: true, json: async () => ({ status: 'success', data: [{ id: 1, name: 'Default 4K', media_type: 'all', is_default: true, rule_config: { resolutions: ['2160p'], allow_single_iso: true, block_disc_fragments: true } }] }) };
      }
      if (url.includes('/popular/charts')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              fbz_configured: true,
              fbz_available: true,
              limit_max: 100,
              charts: [
                { chart_key: 'fbz_hot_movies', name: 'FBZ 热门电影', source_plugin: 'tmdb', kind: 'movie', item_count: 50, config: { enabled: true, min_rating: 7.5, min_year: 2022, max_items: 12 } },
                { chart_key: 'fbz_hot_tv', name: 'FBZ 热门剧集', source_plugin: 'douban', kind: 'tv', item_count: 40, config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 } },
                { chart_key: 'fbz_mixed', name: 'FBZ 综合热榜', source_plugin: 'bangumi', kind: 'mixed', item_count: 30, config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 } },
              ],
              config: { enabled: true, sources: { fbz_hot_movies: { enabled: true, min_rating: 7.5, min_year: 2022, max_items: 12 } } },
            },
          }),
        };
      }
      if (url.endsWith('/popular/runs')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      if (url.endsWith('/pt/sites')) {
        return { ok: true, json: async () => ({ status: 'success', data: [{ id: 1, name: 'M-Team', domain: 'm-team.cc', adapter_type: 'mteam_v2', enabled: true, search_enabled: true, rss_enabled: true, has_rss_url: true }] }) };
      }
      if (url.endsWith('/sources')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            items: [
              { key: 'aiying', name: '爱影', enabled: true, priority: 10, max_credit: 0, legacy: true },
              { key: 'mikan', name: '蜜柑计划', enabled: true, priority: 60, max_credit: 0, legacy: false },
              { key: 'dian115', name: '癫影 (Dian115)', enabled: false, priority: 70, max_credit: 0, legacy: false },
            ],
          }),
        };
      }
      if (url.endsWith('/providers')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [
              { provider_key: 'mikan', display_name: '蜜柑计划', base_url: 'https://mikanani.me', enabled: true, capabilities: { search: true } },
              { provider_key: 'dian115', display_name: '癫影 (Dian115)', base_url: 'https://m.dian115.com/', enabled: false, capabilities: { search: true, checkin: true } },
            ],
          }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  rhCtx.window = rhCtx;
  vm.runInNewContext(jsSource, rhCtx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  await rhCtx.SubscriptionCenter.loadPopularTab();
  rhCtx.SubscriptionCenter.setPopularFilter('all');
  await rhCtx.SubscriptionCenter.loadPTSites();
  await rhCtx.SubscriptionCenter.loadRHProviders();

  assert.match(elements['sc-templates-list'].innerHTML, /sc-tpl-card sc-tpl-item is-default/);
  assert.match(elements['sc-templates-list'].innerHTML, /sc-chip-indigo/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /sc-source-card/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /sc-kind-pill--movie/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /sc-kind-pill--tv/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /sc-kind-pill--mixed/);
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /pt-mp-card/);
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /pt-mp-proxy-btn/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /sc-rh-monogram sc-rh-monogram--0/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /sc-rh-monogram sc-rh-monogram--8/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /sc-rh-status-toggle is-on/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /sc-rh-card-actions/);
});

test('PR #72 Carbon P2 regression: CSS cascade specificity, code-textarea ordering, PT free toggle dark/focus-visible, and unified PT details toggles', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // P2-1: .sc-card.sc-quick-actions-card beats later .sc-card on desktop, dark mode, and mobile
  const quickCardDesktop = css.match(/(^|\n)\.sc-card\.sc-quick-actions-card\s*\{([^}]*)\}/);
  assert.ok(quickCardDesktop, '.sc-card.sc-quick-actions-card desktop rule must exist');
  assert.match(quickCardDesktop[2], /padding\s*:\s*14px\s+16px/);
  assert.match(quickCardDesktop[2], /border-color\s*:\s*rgba\(99,\s*102,\s*241,\s*0\.16\)/);
  assert.match(quickCardDesktop[2], /backdrop-filter\s*:\s*none/);
  assert.match(quickCardDesktop[2], /-webkit-backdrop-filter\s*:\s*none/);
  assert.match(css, /html\.dark\s+\.sc-card\.sc-quick-actions-card\s*\{[^}]*border-color\s*:\s*rgba\(129,\s*140,\s*248,\s*0\.22\)/);
  const mobileMediaIdx = css.indexOf('@media (max-width: 767px)');
  assert.ok(mobileMediaIdx !== -1, '@media (max-width: 767px) block must exist');
  const mobileCss = css.slice(mobileMediaIdx);
  assert.match(mobileCss, /\.sc-card\.sc-quick-actions-card\s*\{[^}]*padding\s*:\s*13px\s+14px/);

  // P2-2: .sc-input.sc-source-metric-input beats later .sc-input and .sc-input--sm while staying before .sc-input:focus
  const metricInputMatch = css.match(/\.sc-input\.sc-source-metric-input\s*\{([^}]*)\}/);
  assert.ok(metricInputMatch, '.sc-input.sc-source-metric-input rule must exist');
  assert.match(metricInputMatch[1], /height\s*:\s*28px/);
  assert.match(metricInputMatch[1], /padding\s*:\s*0\s+7px/);
  assert.match(metricInputMatch[1], /border-radius\s*:\s*7px/);
  assert.match(metricInputMatch[1], /background-color\s*:\s*var\(--ra-card\)/);
  assert.match(metricInputMatch[1], /font-weight\s*:\s*700/);
  const metricInputIdx = css.indexOf('.sc-input.sc-source-metric-input {');
  const inputFocusIdx = css.indexOf('.sc-input:focus,');
  assert.ok(metricInputIdx !== -1 && inputFocusIdx !== -1 && metricInputIdx < inputFocusIdx, '.sc-input.sc-source-metric-input must precede .sc-input:focus');

  // P2-3: .sc-code-textarea appears after .sc-textarea so line-height: 1.58 wins, and before .sc-textarea:focus
  const textareaIdx = css.indexOf('.sc-textarea {\n');
  const codeTextareaIdx = css.indexOf('.sc-code-textarea {\n');
  const textareaFocusIdx = css.indexOf('.sc-textarea:focus {');
  assert.ok(textareaIdx !== -1 && codeTextareaIdx !== -1 && textareaFocusIdx !== -1);
  assert.ok(textareaIdx < codeTextareaIdx, '.sc-code-textarea must be placed after .sc-textarea');
  assert.ok(codeTextareaIdx < textareaFocusIdx, '.sc-code-textarea must precede .sc-textarea:focus');
  const codeTextareaMatch = css.match(/\.sc-code-textarea\s*\{([^}]*)\}/);
  assert.ok(codeTextareaMatch);
  assert.match(codeTextareaMatch[1], /line-height\s*:\s*1\.58/);

  // P2-4: .sc-pt-free-toggle checkbox dark track, dark checked border, and keyboard :focus-visible ring
  assert.match(css, /html\.dark\s+\.sc-pt-free-toggle\s+input\[type="checkbox"\]\s*\{[^}]*background-color\s*:\s*rgba\(148,\s*163,\s*184,\s*0\.24\)[^}]*border-color\s*:\s*rgba\(255,\s*255,\s*255,\s*0\.12\)/);
  assert.match(css, /html\.dark\s+\.sc-pt-free-toggle\s+input\[type="checkbox"\]:checked\s*\{[^}]*background-color\s*:\s*#10b981[^}]*border-color\s*:\s*#34d399/);
  assert.match(css, /\.sc-pt-free-toggle\s+input\[type="checkbox"\]:focus-visible\s*\{[^}]*outline\s*:\s*2px\s+solid\s+#6366f1[^}]*outline-offset\s*:\s*2px/);

  // P2-4: remaining .sc-pt-details block uses unified .sc-pt-details-toggle capsule with chevron (push override migrated to .sc-advanced-fold)
  const detailsToggles = tpl.match(/class="sc-pt-details-toggle"><span>展开 \/ 收起<\/span><i class="fa-solid fa-chevron-down sc-pt-details-chevron" aria-hidden="true"><\/i><\/span>/g) || [];
  assert.equal(detailsToggles.length, 1, 'remaining .sc-pt-details summary must use .sc-pt-details-toggle with rotating chevron');
  assert.doesNotMatch(tpl, /点击展开\/收起/, 'legacy plain text toggle hint must be replaced');
});

test('PR #70 + PR #72 fusion regression: Tab 1 source filter, 115 auto-runner, progress bar, and Tab 5 13-source Bento controller', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Tab 1 source filter options include request, manual, popular, mp_import, gap_autofill
  for (const val of ['request', 'manual', 'popular', 'mp_import', 'gap_autofill']) {
    assert.match(tpl, new RegExp(`<option value="${val}">`), `Expected #sc-filter-source option ${val}`);
  }
  // Auto-runner streamlined IDs present in Tab 2 (#sc-panel-templates), removed advanced fields absent
  for (const id of ['sc-auto-enabled', 'sc-auto-run', 'sc-auto-status-badge']) {
    assert.ok(tpl.includes(`id="${id}"`), `Expected #${id} in subscriptions.html`);
  }
  for (const removedId of ['sc-auto-interval', 'sc-auto-limit', 'sc-auto-cooldown', 'sc-auto-save']) {
    assert.equal(tpl.includes(`id="${removedId}"`), false, `Removed #${removedId} must be absent from subscriptions.html`);
  }

  const makeInteractiveEl = (id, initial) => {
    const el = makeElement(id, initial);
    const evts = {};
    el.disabled = Boolean(initial && initial.disabled);
    el.addEventListener = (type, fn) => {
      evts[type] = evts[type] || [];
      evts[type].push(fn);
    };
    el.trigger = type => (evts[type] || []).forEach(fn => fn({ target: el }));
    return el;
  };
  const listeners = {};
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-contents-grid': makeElement('sc-contents-grid'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
    'sc-contents-count-pill': makeElement('sc-contents-count-pill'),
    'sc-batch-bar': makeElement('sc-batch-bar', { classes: ['hidden'] }),
    'sc-batch-count': makeElement('sc-batch-count'),
    'sc-auto-enabled': makeInteractiveEl('sc-auto-enabled', { disabled: true }),
    'sc-auto-status-badge': makeElement('sc-auto-status-badge'),
    'sc-auto-run': makeInteractiveEl('sc-auto-run'),
    'sc-rh-providers-grid': makeElement('sc-rh-providers-grid'),
    'sc-rh-search-provider-chips': makeElement('sc-rh-search-provider-chips'),
    'sc-content-modal': makeElement('sc-content-modal', { classes: ['hidden'] }),
    'sc-tmdb-search-box': makeElement('sc-tmdb-search-box'),
    'sc-content-edit-summary': makeElement('sc-content-edit-summary', { classes: ['hidden'] }),
    'sc-content-modal-edit-actions': makeElement('sc-content-modal-edit-actions', { classes: ['hidden'] }),
  };
  const runLabel = { textContent: '立即执行' };
  elements['sc-auto-run'].querySelector = sel => (sel === 'span' ? runLabel : null);

  const thirteenSources = [
    { key: 'aiying', name: '爱影', enabled: true, priority: 10, max_credit: 0, legacy: true },
    { key: 'hdhive', name: '影巢', enabled: true, priority: 20, max_credit: 50, legacy: true },
    { key: 'tg_monitor', name: 'TG', enabled: true, priority: 30, max_credit: 0, legacy: true },
    { key: 'sidhub', name: 'SidHub', enabled: true, priority: 40, max_credit: 0, legacy: false },
    { key: 'hhkan', name: '好好看 (HHKan)', enabled: true, priority: 50, max_credit: 0, legacy: false },
    { key: 'mikan', name: '蜜柑计划', enabled: false, priority: 60, max_credit: 0, legacy: false },
    { key: 'dian115', name: '癫影 (Dian115)', enabled: false, priority: 70, max_credit: 0, legacy: false },
    { key: 'guanying', name: '观影', enabled: false, priority: 80, max_credit: 0, legacy: false },
    { key: 'wn4k', name: '玩偶4K', enabled: false, priority: 90, max_credit: 0, legacy: false },
    { key: 'framehdr', name: '帧影 (FrameHDR)', enabled: true, priority: 100, max_credit: 20, legacy: false },
    { key: 'quanyibao', name: '全意宝', enabled: false, priority: 110, max_credit: 0, legacy: false },
    { key: 'juying', name: '聚影', enabled: false, priority: 120, max_credit: 0, legacy: false },
    { key: 'gimy', name: '剧迷', enabled: false, priority: 130, max_credit: 0, legacy: false },
  ];

  const apiCalls = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener(type, fn) {
        listeners[type] = listeners[type] || [];
        listeners[type].push(fn);
      },
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.endsWith('/auto-runner/config') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: { enabled: true, interval_minutes: 45, max_per_run: 15, cooldown_minutes: 90 } }) };
      }
      if (url.endsWith('/auto-runner/config') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: Object.assign({ enabled: true, interval_minutes: 45, max_per_run: 15, cooldown_minutes: 90 }, body) }) };
      }
      if (url.endsWith('/auto-runner/run') && method === 'POST') {
        return { ok: true, json: async () => ({ status: 'success', data: { started: true } }) };
      }
      if (url.endsWith('/sources') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', items: thirteenSources }) };
      }
      if (url.endsWith('/sources') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', items: thirteenSources }) };
      }
      if (url.endsWith('/providers')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: thirteenSources.filter(s => !s.legacy).map(s => ({
              provider_key: s.key,
              display_name: s.name,
              base_url: `https://${s.key}.example.com`,
              enabled: s.enabled,
              priority: s.priority,
              max_credit: s.max_credit,
              capabilities: { search: true, checkin: s.key === 'framehdr' },
              last_status: s.enabled ? 'ok' : '',
            })),
          }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // 2. Auto-runner hydrated on init, toggle + fallback save + run hit exact endpoints without advanced DOM inputs
  assert.equal(elements['sc-auto-enabled'].checked, true);
  assert.equal(elements['sc-auto-enabled'].disabled, false);
  assert.equal(elements['sc-auto-status-badge'].textContent, '自动追更中');

  elements['sc-auto-enabled'].checked = false;
  elements['sc-auto-enabled'].trigger('change');
  await new Promise(r => setImmediate(r));
  const autoToggleCall = apiCalls.find(c => c.url.endsWith('/auto-runner/config') && c.method === 'PUT');
  assert.ok(autoToggleCall, 'toggling #sc-auto-enabled must PUT /auto-runner/config');
  assert.deepEqual(autoToggleCall.body, { enabled: false });
  assert.equal(elements['sc-auto-status-badge'].textContent, '手动触发');

  elements['sc-auto-run'].trigger('click');
  await new Promise(r => setImmediate(r));
  assert.ok(apiCalls.some(c => c.url.endsWith('/auto-runner/run') && c.method === 'POST'), 'clicking #sc-auto-run must POST /auto-runner/run');
  assert.equal(runLabel.textContent, '立即执行');

  // 3. Tab 1 poster cards render source badges (求片 / 缺集补齐) + progressbar & modal progress
  const sc = ctx.SubscriptionCenter;
  sc.state.contents = [
    { id: 201, title: '求片剧集', media_type: 'tv', year: 2025, season: 1, total_episodes: 10, downloaded_episodes: [1, 2, 3, 4], enabled: true, status: 'active', source_tag: 'request', requester_name: 'Alice', last_provider: 'hdhive' },
    { id: 202, title: '缺集补齐剧', media_type: 'tv', year: 2024, season: 2, total_episodes: 12, downloaded_episodes: [1, 2], enabled: true, status: 'active', source_tag: 'gap_autofill' },
  ];
  sc.state.total = 2;
  sc.renderContentsGrid();
  assert.match(elements['sc-contents-grid'].innerHTML, /<span class="sc-poster-source">求片<\/span>/);
  assert.match(elements['sc-contents-grid'].innerHTML, /<span class="sc-poster-source">缺集补齐<\/span>/);
  sc.openContentModal(sc.state.contents[0]);
  assert.match(elements['sc-content-edit-summary'].innerHTML, /<progress class="sc-library-progress"/);
  assert.match(elements['sc-content-edit-summary'].innerHTML, /申请人 Alice/);

  // 4. Tab 5 renders all 13 sources (enabled pinned top, disabled inside fold), 0 exposed inputs, and config action on both native & legacy
  await sc.loadRHProviders();
  const provHTML = elements['sc-rh-providers-grid'].innerHTML;
  const cardCount = (provHTML.match(/class="sc-rh-provider-card/g) || []).length;
  assert.equal(cardCount, 13, 'Tab 5 must render all 13 unified sources (3 legacy + 10 native)');
  assert.match(provHTML, /class="sc-rh-disabled-fold"/);
  assert.doesNotMatch(provHTML, /data-sc-source-priority/);
  assert.doesNotMatch(provHTML, /data-sc-source-credit/);
  assert.doesNotMatch(provHTML, /data-sc-rh-action="priority"/);
  assert.match(provHTML, /data-sc-rh-action="config" data-sc-rh-key="framehdr"/);
  assert.match(provHTML, /data-sc-rh-action="config" data-sc-rh-key="hhkan"/, 'hhkan is now a native resourcehub provider with config button');
  assert.match(provHTML, /data-sc-rh-embedded-panel="aiying"/, 'aiying opens inline embedded panel directly in Tab 5');
  assert.match(provHTML, /data-sc-rh-toggle-source="aiying"/, 'aiying exposes inline toggle source button');
  assert.match(provHTML, />P10</);

  const fakeBtn = { disabled: false };
  await sc.saveSourceSettings(fakeBtn, { key: 'hdhive', priority: 15, max_credit: 30 });
  const srcPut = apiCalls.find(c => c.url.endsWith('/sources') && c.method === 'PUT');
  assert.ok(srcPut, 'saveSourceSettings must PUT /api/subscription-center/sources');
  assert.deepEqual(srcPut.body, { key: 'hdhive', priority: 15, max_credit: 30 });
  assert.equal(fakeBtn.disabled, false);
});

test('115 auto patrol moved from #sc-panel-contents to #sc-panel-templates with Apple Bento styling and tab-switch hydration', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  const contentsStart = tpl.indexOf('id="sc-panel-contents"');
  const templatesStart = tpl.indexOf('id="sc-panel-templates"');
  const popularStart = tpl.indexOf('id="sc-panel-popular"');
  assert.ok(contentsStart !== -1 && templatesStart > contentsStart && popularStart > templatesStart);

  const contentsPanel = tpl.slice(contentsStart, templatesStart);
  const templatesPanel = tpl.slice(templatesStart, popularStart);

  const patrolIds = [
    'sc-auto-enabled',
    'sc-auto-status-badge',
    'sc-auto-run',
  ];
  const removedPatrolIds = [
    'sc-auto-interval',
    'sc-auto-limit',
    'sc-auto-cooldown',
    'sc-auto-save',
  ];

  // 1. Tab 1 (#sc-panel-contents) MUST NOT contain .sc-auto-toolbar or any #sc-auto-* controls
  assert.doesNotMatch(contentsPanel, /sc-auto-toolbar/, '#sc-panel-contents must not contain .sc-auto-toolbar');
  assert.doesNotMatch(contentsPanel, /sc-auto-patrol-card/, '#sc-panel-contents must not contain .sc-auto-patrol-card');
  for (const id of [...patrolIds, ...removedPatrolIds]) {
    assert.equal(contentsPanel.includes(`id="${id}"`), false, `#sc-panel-contents must not contain #${id}`);
  }
  assert.match(contentsPanel, /class="sc-filter-grid"/, '#sc-panel-contents must keep filter grid');
  assert.match(contentsPanel, /id="sc-batch-bar"/, '#sc-panel-contents must keep batch bar');

  // 2. Tab 2 (#sc-panel-templates) MUST place single-line .sc-auto-patrol-card immediately after .sc-quick-actions-card and above #sc-templates-card
  const quickCardIdx = templatesPanel.indexOf('sc-quick-actions-card');
  const patrolCardIdx = templatesPanel.indexOf('sc-auto-patrol-card');
  const templatesCardIdx = templatesPanel.indexOf('id="sc-templates-card"');
  assert.ok(quickCardIdx !== -1 && patrolCardIdx !== -1 && templatesCardIdx !== -1);
  assert.ok(quickCardIdx < patrolCardIdx && patrolCardIdx < templatesCardIdx, '.sc-auto-patrol-card must appear between .sc-quick-actions-card and #sc-templates-card');

  const patrolBlock = templatesPanel.slice(patrolCardIdx, templatesCardIdx);
  for (const id of patrolIds) {
    assert.equal(patrolBlock.includes(`id="${id}"`), true, `#sc-panel-templates must contain #${id} inside .sc-auto-patrol-card`);
  }
  for (const id of removedPatrolIds) {
    assert.equal(templatesPanel.includes(`id="${id}"`), false, `#sc-panel-templates must NOT contain removed #${id}`);
  }
  assert.match(patrolBlock, /id="sc-auto-enabled"\s+type="checkbox"\s+role="switch"/);
  assert.match(patrolBlock, /115 自动追更/);
  assert.match(patrolBlock, /定时从 115 资源源自动搜索并转存追更中的缺集与影片/);
  assert.match(patrolBlock, /id="sc-auto-status-badge"/);
  assert.match(patrolBlock, /立即执行/);
  assert.doesNotMatch(patrolBlock, /高级巡检参数/, '.sc-auto-patrol-card must not contain 高级巡检参数 fold');
  assert.doesNotMatch(patrolBlock, /<details\b/, '.sc-auto-patrol-card must not contain any <details> fold');

  // 3. CSS Bento rules for .sc-auto-patrol-card & .sc-auto-switch have dark/focus/disabled/mobile rules and zero backdrop-filter
  const patrolCssStart = css.indexOf('.sc-card.sc-auto-patrol-card {');
  const patrolCssEnd = css.indexOf('.sc-library-progress {');
  assert.ok(patrolCssStart !== -1 && patrolCssEnd > patrolCssStart, '.sc-card.sc-auto-patrol-card CSS block must exist');
  const patrolCssBlock = css.slice(patrolCssStart, patrolCssEnd);
  assert.doesNotMatch(patrolCssBlock, /backdrop-filter/i, 'new 115 patrol CSS must not use backdrop-filter');
  assert.match(patrolCssBlock, /html\.dark\s+\.sc-card\.sc-auto-patrol-card\s*\{/);
  assert.match(patrolCssBlock, /\.sc-auto-switch\s+input\[type="checkbox"\]:focus-visible/);
  assert.match(patrolCssBlock, /\.sc-auto-switch\s+input\[type="checkbox"\]:disabled/);
  const mobileCss = css.slice(css.indexOf('@media (max-width: 767px)'));
  assert.match(mobileCss, /\.sc-card\.sc-auto-patrol-card\s*\{[^}]*padding\s*:\s*13px\s+14px/);

  // 4. Lifecycle: works without #sc-panel-contents and removed advanced inputs, retries hydration on Tab 2 switch, and supports toggle/fallback-save/run
  const makeInteractiveEl = (id, initial) => {
    const el = makeElement(id, initial);
    const evts = {};
    el.disabled = Boolean(initial && initial.disabled);
    el.addEventListener = (type, fn) => {
      evts[type] = evts[type] || [];
      evts[type].push(fn);
    };
    el.trigger = type => (evts[type] || []).forEach(fn => fn({ target: el }));
    return el;
  };
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-panel-templates': makeElement('sc-panel-templates', { classes: ['hidden'] }),
    'sc-auto-enabled': makeInteractiveEl('sc-auto-enabled', { disabled: true }),
    'sc-auto-status-badge': makeElement('sc-auto-status-badge'),
    'sc-auto-run': makeInteractiveEl('sc-auto-run'),
  };
  const runLabel = { textContent: '立即执行' };
  elements['sc-auto-run'].querySelector = sel => (sel === 'span' ? runLabel : null);

  let configFetchCount = 0;
  const apiCalls = [];
  const toasts = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.endsWith('/auto-runner/config') && method === 'GET') {
        configFetchCount++;
        if (configFetchCount === 1) {
          return { ok: false, status: 503, json: async () => ({ status: 'error', message: 'temporary unavailable' }) };
        }
        return { ok: true, json: async () => ({ status: 'success', data: { enabled: false, interval_minutes: 25, max_per_run: 8, cooldown_minutes: 60 } }) };
      }
      if (url.endsWith('/auto-runner/config') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: Object.assign({ enabled: false, interval_minutes: 25, max_per_run: 8, cooldown_minutes: 60 }, body) }) };
      }
      if (url.endsWith('/auto-runner/run') && method === 'POST') {
        return { ok: true, json: async () => ({ status: 'success', data: { started: true } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // First load failed -> autoConfig still null, switch still disabled
  assert.equal(ctx.SubscriptionCenter.state.autoConfig, null);
  assert.equal(elements['sc-auto-enabled'].disabled, true);

  // Switching to Tab 2 (templates / 规则与导入) retries loadAutoRunner() and hydrates switch + badge without advanced inputs
  ctx.SubscriptionCenter.switchTab('templates');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(elements['sc-panel-templates'].classList.contains('hidden'), false);
  assert.equal(elements['sc-auto-enabled'].disabled, false);
  assert.equal(elements['sc-auto-enabled'].checked, false);
  assert.equal(elements['sc-auto-status-badge'].textContent, '手动触发');

  // Toggle switch sends toggle-only PUT { enabled: true } and updates badge to 自动追更中
  elements['sc-auto-enabled'].checked = true;
  elements['sc-auto-enabled'].trigger('change');
  await new Promise(r => setImmediate(r));
  const toggleCall = apiCalls.find(c => c.url.endsWith('/auto-runner/config') && c.method === 'PUT');
  assert.deepEqual(toggleCall.body, { enabled: true });
  assert.equal(elements['sc-auto-status-badge'].textContent, '自动追更中');

  // Non-toggle saveAutoRunner(false) without DOM inputs falls back to state.autoConfig or defaults 30/10/120
  ctx.SubscriptionCenter.state.autoConfig = { enabled: true };
  await ctx.SubscriptionCenter.saveAutoRunner(false);
  const saveCalls = apiCalls.filter(c => c.url.endsWith('/auto-runner/config') && c.method === 'PUT');
  assert.equal(saveCalls.length, 2);
  assert.deepEqual(saveCalls[1].body, { enabled: true, interval_minutes: 30, max_per_run: 10, cooldown_minutes: 120 });

  // Run now sends POST, toasts 已启动 115 自动追更, and restores 立即执行 button label
  elements['sc-auto-run'].trigger('click');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.ok(apiCalls.some(c => c.url.endsWith('/auto-runner/run') && c.method === 'POST'));
  assert.ok(toasts.some(t => t.type === 'success' && t.title === '已启动 115 自动追更'));
  assert.equal(elements['sc-auto-run'].disabled, false);
  assert.equal(runLabel.textContent, '立即执行');
});

test('Wash queue (待洗版) full alignment: 5-card KPI grid, dropdown bidirectional sync, poster/table badges, modal status switch, batch action, CSS completeness & zero active backdrop-filter', async () => {
  const html = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const raCss = fs.readFileSync(path.join(__dirname, '../static/css/requests-admin.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. HTML structure: 5 KPI cards including 待洗版, filter dropdown, edit modal dropdown, and batch button
  const kpiMatches = [...html.matchAll(/data-sc-kpi="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(kpiMatches, ['all', 'active', 'wash_pending', 'movie', 'tv']);
  assert.match(html, /class="ra-kpi-grid sc-kpi-grid"/);
  assert.doesNotMatch(html, /ra-kpi-grid--4/);
  assert.match(html, /data-sc-kpi="wash_pending"[\s\S]*?待洗版[\s\S]*?fa-wand-magic-sparkles[\s\S]*?id="sc-stat-wash-pending"[\s\S]*?筛选待洗版/);
  assert.match(html, /id="sc-filter-status"[\s\S]*?<option value="wash_pending">待洗版<\/option>/);
  assert.match(html, /id="sc-f-status"[\s\S]*?<option value="wash_pending">待洗版<\/option>/);
  assert.match(html, /id="sc-batch-bar"[\s\S]*?data-sc-batch="wash_pending"[^>]*class="ra-act-btn ra-act-btn--violet"[\s\S]*?移至待洗版/);

  // 2. CSS completeness (light + dark themes), responsive 5-card grid without orphan gaps, and zero active backdrop-filter
  const combinedCss = css + '\n' + raCss;
  for (const cls of [
    'sc-kpi-card--violet',
    'sc-kpi-icon--violet',
    'sc-chip-wash',
    'sc-poster-status.is-wash-pending',
    'sc-poster-dot.is-wash-pending',
    'ra-act-btn--violet',
  ]) {
    assert.ok(combinedCss.includes('.' + cls), `missing CSS definition for .${cls}`);
  }
  assert.match(css, /html\.dark\s+\.sc-kpi-card--violet\b/);
  assert.match(css, /html\.dark\s+\.sc-kpi-icon--violet\b/);
  assert.match(css, /html\.dark\s+\.sc-chip-wash\b/);
  assert.match(css, /html\.dark\s+\.sc-poster-status\.is-wash-pending\b/);
  assert.match(css, /html\.dark\s+\.sc-poster-dot\.is-wash-pending\b/);
  assert.match(css, /\.ra-kpi-grid\.sc-kpi-grid\s*>\s*\.sc-kpi-card:first-child\s*\{[^}]*grid-column\s*:\s*1\s*\/\s*-1/);
  assert.match(css, /@container\s+sc-kpi\s*\(min-width:\s*640px\)\s*and\s*\(max-width:\s*999\.98px\)[\s\S]*?repeat\(6,\s*minmax\(0,\s*1fr\)\)/);
  assert.match(css, /@container\s+sc-kpi\s*\(min-width:\s*1000px\)[\s\S]*?repeat\(5,\s*minmax\(0,\s*1fr\)\)/);
  assert.match(css, /@container\s+sc-kpi\s*\(min-width:\s*1000px\)[\s\S]*?\.ra-kpi-grid\.sc-kpi-grid\s*>\s*\.sc-kpi-card:first-child\s*\{[^}]*grid-column\s*:\s*auto/);
  assert.match(css, /@container\s+sc-kpi\s*\(max-width:\s*460px\)\s*\{[\s\S]*?\.ra-kpi-grid\.sc-kpi-grid\s*\{[^}]*gap\s*:\s*8px/);

  const bfMatches = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `subscriptions.css must not use active backdrop-filter: ${m[0]}`);
  }

  // 3. Interactive runtime test: KPI <-> status dropdown bidirectional sync, poster/table badges, modal switch & batch wash_pending
  const docListeners = {};
  const kpiBtns = ['all', 'active', 'wash_pending', 'movie', 'tv'].map(kind => {
    const btn = makeElement('kpi-' + kind, { classes: kind === 'all' ? ['is-active'] : [] });
    btn.getAttribute = attr => (attr === 'data-sc-kpi' ? kind : '');
    return btn;
  });

  const ids = [
    'sc-root', 'sc-stat-total', 'sc-stat-active', 'sc-stat-wash-pending', 'sc-stat-movies', 'sc-stat-tv',
    'sc-filter-q', 'sc-filter-media-type', 'sc-filter-status', 'sc-filter-source',
    'sc-contents-grid', 'sc-contents-tbody', 'sc-contents-page-info', 'sc-contents-count-pill',
    'sc-batch-bar', 'sc-batch-count', 'sc-select-all-contents', 'sc-select-all-grid',
    'sc-content-modal', 'sc-content-modal-title', 'sc-content-edit-summary', 'sc-tmdb-search-box',
    'sc-tmdb-search-results', 'sc-content-modal-edit-actions',
    'sc-f-id', 'sc-f-title', 'sc-f-original-title', 'sc-f-media-type', 'sc-f-tmdb-id', 'sc-f-year',
    'sc-f-season', 'sc-f-start-episode', 'sc-f-total-episodes', 'sc-f-template-id', 'sc-f-status',
    'sc-f-save-dir', 'sc-f-include-regex', 'sc-f-exclude-regex', 'sc-f-poster-path', 'sc-f-overview', 'sc-f-enabled',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-batch-bar'].classList.add('hidden');
  elements['sc-content-modal'].classList.add('hidden');

  const sampleItems = [
    {
      id: 201,
      title: 'Synthetic Wash Movie',
      media_type: 'movie',
      tmdb_id: 95001,
      year: 2024,
      season: 0,
      source_tag: 'manual',
      enabled: false,
      status: 'wash_pending',
      match_count: 3,
      effective_save_dir: '/115转存/电影',
      downloaded_episodes: [],
    },
    {
      id: 202,
      title: 'Synthetic Active Series',
      media_type: 'tv',
      tmdb_id: 95002,
      year: 2025,
      season: 1,
      total_episodes: 10,
      downloaded_episodes: [1, 2],
      source_tag: 'request',
      enabled: true,
      status: 'active',
      match_count: 1,
      effective_save_dir: '/115转存/剧集',
    },
  ];

  const apiCalls = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: sel => (sel === '[data-sc-kpi]' ? kpiBtns : []),
      addEventListener(type, fn) {
        docListeners[type] = docListeners[type] || [];
        docListeners[type].push(fn);
      },
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.startsWith('/api/subscription-center/contents?')) {
        const u = new URL('http://local' + url);
        const st = u.searchParams.get('status') || '';
        const items = st ? sampleItems.filter(it => it.status === st) : sampleItems;
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              items,
              total: items.length,
              page: 1,
              page_size: 24,
              stats: { total: 2, active: 1, paused: 0, wash_pending: 1, completed: 0, movies: 1, tv_shows: 1 },
            },
          }),
        };
      }
      if (url.startsWith('/api/subscription-center/contents/202') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: Object.assign({}, sampleItems[1], body) }) };
      }
      if (url === '/api/subscription-center/contents/batch' && method === 'POST') {
        return { ok: true, json: async () => ({ status: 'success', data: { action: body.action, affected: body.ids.length } }) };
      }
      if (url.includes('/rule-templates')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // Verify KPI counter renders wash_pending stat and initial default is active + updated_desc
  assert.equal(elements['sc-stat-wash-pending'].textContent, '1');
  assert.equal(elements['sc-stat-total'].textContent, '2');
  assert.equal(elements['sc-filter-status'].value, 'active');
  const activeKpiBtn = kpiBtns.find(b => b.id === 'kpi-active');
  const washKpiBtn = kpiBtns.find(b => b.id === 'kpi-wash_pending');
  const allKpiBtn = kpiBtns.find(b => b.id === 'kpi-all');
  assert.equal(activeKpiBtn.classList.contains('is-active'), true);
  assert.equal(allKpiBtn.classList.contains('is-active'), false);

  // Bidirectional sync A: clicking wash_pending KPI card updates #sc-filter-status, highlights card, queries ?status=wash_pending, and renders 待洗版 badges
  const clickHandlers = docListeners.click || [];
  clickHandlers.forEach(fn => fn({ target: { closest: sel => (sel === '[data-sc-kpi]' ? washKpiBtn : null) } }));
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(elements['sc-filter-status'].value, 'wash_pending');
  assert.equal(washKpiBtn.classList.contains('is-active'), true);
  assert.equal(allKpiBtn.classList.contains('is-active'), false);
  assert.ok(apiCalls.some(c => c.url.includes('status=wash_pending')));
  assert.match(elements['sc-contents-grid'].innerHTML, /class="sc-poster-status is-wash-pending">待洗版<\/span>/);
  assert.match(elements['sc-contents-grid'].innerHTML, /class="sc-poster-dot is-wash-pending"/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /class="sc-chip sc-chip-wash">待洗版<\/span>/);

  // Bidirectional sync B: changing #sc-filter-status to '' restores 'all' KPI active state, then back to 'wash_pending' re-highlights wash KPI
  const changeHandlers = docListeners.change || [];
  elements['sc-filter-status'].value = '';
  changeHandlers.forEach(fn => fn({ target: elements['sc-filter-status'] }));
  await new Promise(r => setImmediate(r));
  assert.equal(washKpiBtn.classList.contains('is-active'), false);
  assert.equal(allKpiBtn.classList.contains('is-active'), true);

  elements['sc-filter-status'].value = 'wash_pending';
  changeHandlers.forEach(fn => fn({ target: elements['sc-filter-status'] }));
  await new Promise(r => setImmediate(r));
  assert.equal(washKpiBtn.classList.contains('is-active'), true);
  assert.equal(allKpiBtn.classList.contains('is-active'), false);

  // Edit modal: opens wash_pending item with echoed value, supports bidirectional enabled<->status sync, and changing active -> wash_pending syncs enabled=false and PUTs wash_pending
  ctx.SubscriptionCenter.openContentModal(sampleItems[0]);
  assert.equal(elements['sc-f-status'].value, 'wash_pending');
  assert.equal(elements['sc-f-enabled'].checked, false);

  elements['sc-f-enabled'].checked = true;
  changeHandlers.forEach(fn => fn({ target: elements['sc-f-enabled'] }));
  assert.equal(elements['sc-f-status'].value, 'active');

  elements['sc-f-enabled'].checked = false;
  changeHandlers.forEach(fn => fn({ target: elements['sc-f-enabled'] }));
  assert.equal(elements['sc-f-status'].value, 'paused');

  ctx.SubscriptionCenter.openContentModal(sampleItems[1]);
  assert.equal(elements['sc-f-status'].value, 'active');
  assert.equal(elements['sc-f-enabled'].checked, true);
  elements['sc-f-status'].value = 'wash_pending';
  changeHandlers.forEach(fn => fn({ target: elements['sc-f-status'] }));
  assert.equal(elements['sc-f-enabled'].checked, false);
  await ctx.SubscriptionCenter.saveContentFromModal();
  const putCall = apiCalls.find(c => c.url === '/api/subscription-center/contents/202' && c.method === 'PUT');
  assert.ok(putCall, 'expected PUT /contents/202');
  assert.equal(putCall.body.status, 'wash_pending');
  assert.equal(putCall.body.enabled, false);

  // Batch action: clicking [data-sc-batch="wash_pending"] sends POST /contents/batch with action='wash_pending'
  ctx.SubscriptionCenter.state.selectedContentIDs.add(202);
  const fakeBatchBtn = { getAttribute: attr => (attr === 'data-sc-batch' ? 'wash_pending' : '') };
  clickHandlers.forEach(fn => fn({ target: { closest: sel => (sel === '[data-sc-batch]' ? fakeBatchBtn : null) } }));
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  const batchCall = apiCalls.find(c => c.url === '/api/subscription-center/contents/batch' && c.method === 'POST');
  assert.ok(batchCall, 'expected POST /contents/batch');
  assert.deepEqual(batchCall.body, { action: 'wash_pending', ids: [202] });
});

test('v2.1.25 Feature 1: Tab 1 poster cards move source badge to top-left, add missing-ep chasing pill, compact ep/pct row, and 5px gradient progress bar', () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  const elements = { 'sc-contents-grid': makeElement('sc-contents-grid') };
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: { readyState: 'complete', getElementById: id => elements[id] || null, querySelectorAll: () => [], addEventListener() {} },
    async fetch() { return { ok: true, json: async () => ({ status: 'success', data: {} }) }; },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.state.contents = [
    { id: 1, title: '长篇番剧', media_type: 'tv', season: 1, total_episodes: 580, downloaded_episodes: Array.from({ length: 579 }, (_, i) => i + 1), enabled: true, status: 'active', source_tag: 'mp_import' },
    { id: 2, title: '完结剧集', media_type: 'tv', season: 2, total_episodes: 12, downloaded_episodes: Array.from({ length: 12 }, (_, i) => i + 1), enabled: true, status: 'completed', source_tag: 'popular' },
    { id: 3, title: '无总集数剧', media_type: 'tv', season: 1, total_episodes: 0, downloaded_episodes: [], enabled: true, status: 'active', source_tag: 'manual' },
    { id: 4, title: '待入库电影', media_type: 'movie', year: 2026, enabled: true, status: 'active', last_provider: 'aiying', source_tag: 'request' },
  ];
  sc.renderContentsGrid();
  const html = elements['sc-contents-grid'].innerHTML;

  // Source pill moved before .sc-poster-overlay (not inside any .sc-poster-ep-row)
  const epRows = [...html.matchAll(/<div class="sc-poster-ep-row">[\s\S]*?<\/div><\/div>/g)].map(m => m[0]);
  assert.equal(epRows.length, 4);
  for (const row of epRows) {
    assert.doesNotMatch(row, /sc-poster-source/);
  }
  assert.match(html, /sc-poster-check-wrap[\s\S]*?<span class="sc-poster-source">MP 导入<\/span>/);
  // Chasing missing badge + compact 3-digit progress + percentage
  assert.match(html, /<span class="sc-poster-status is-chasing">缺 1 集<\/span>/);
  assert.match(html, /<span class="sc-poster-ep-text">S01 · 579\/580<\/span>/);
  assert.match(html, /<span class="sc-poster-ep-pct">99%<\/span>/);
  // Completed card keeps 已完成 and is-done percentage/bar
  assert.match(html, /<span class="sc-poster-status is-completed">已完成<\/span>/);
  assert.match(html, /<span class="sc-poster-ep-pct is-done">100%<\/span>/);
  assert.match(html, /sc-poster-progress-bar is-done/);
  // Movie waiting & TV without total_episodes keep clean layout
  assert.match(html, /<span class="sc-poster-status">待入库<\/span>/);
  assert.match(html, /<span class="sc-poster-ep-text">S01 · 追更<\/span>/);

  // CSS invariants: top-left fade on hover/focus-within/selected, 5px capsule progress bar with gradients
  assert.match(css, /\.sc-poster-source\s*\{[^}]*top:\s*8px[^}]*left:\s*8px/);
  assert.match(css, /\.sc-poster-card:hover\s+\.sc-poster-source[\s\S]*?opacity:\s*0/);
  assert.match(css, /\.sc-poster-progress\s*\{[^}]*height:\s*5px[^}]*border-radius:\s*9999px/);
  assert.match(css, /\.sc-poster-progress-bar\s*\{[^}]*linear-gradient\(90deg,\s*#38bdf8\s+0%,\s*#6366f1\s+100%\)/);
  assert.match(css, /\.sc-poster-progress-bar\.is-done\s*\{[^}]*linear-gradient\(90deg,\s*#34d399\s+0%,\s*#10b981\s+100%\)/);
});

test('v2.1.25 Feature 2: Tab persistence, PT search localStorage persistence with URL redaction, and missing-episode matching/filtering', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const localMap = {};
  const sessionMap = {};
  const toasts = [];
  const dimBadges = ['site', 'season', 'promotion', 'videoCodec', 'quality', 'resolution', 'releaseGroup', 'missing', 'all'].map(dim => {
    const el = makeElement('badge-' + dim, { classes: ['hidden'] });
    el.getAttribute = a => (a === 'data-sc-mp-badge' ? dim : '');
    return el;
  });

  function buildEnv(pushFailMsg) {
    const ids = [
      'sc-root', 'sc-panel-contents', 'sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-providers',
      'sc-contents-grid', 'sc-contents-tbody', 'sc-contents-page-info', 'sc-contents-count-pill',
      'sc-pt-search-sub', 'sc-pt-search-keyword', 'sc-pt-search-media-type', 'sc-pt-search-free-only',
      'sc-pt-search-site-select', 'sc-pt-site-selected-count', 'sc-pt-search-site-chips',
      'sc-pt-search-status', 'sc-pt-result-controls', 'sc-pt-missing-banner',
      'sc-pt-mp-count-pill', 'sc-pt-mp-count-text', 'sc-pt-mp-sort-btn', 'sc-pt-mp-sort-label',
      'sc-pt-mp-missing-btn', 'sc-pt-mp-active-bar', 'sc-pt-mp-active-tags',
      'sc-pt-mp-sort-menu', 'sc-pt-mp-dim-popover', 'sc-pt-mp-all-panel', 'sc-pt-mp-all-dims',
      'sc-pt-res-matched-only', 'sc-pt-res-free-only', 'sc-pt-res-missing-only',
      'sc-pt-res-filter', 'sc-pt-res-sort', 'sc-pt-res-count', 'sc-pt-search-tbody',
      'sc-pt-sites-tbody', 'sc-pt-history-tbody', 'sc-pt-snapshot-tbody',
    ];
    const elements = {};
    ids.forEach(id => { elements[id] = makeElement(id); });
    ['sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-providers', 'sc-pt-search-status', 'sc-pt-result-controls', 'sc-pt-missing-banner', 'sc-pt-mp-active-bar'].forEach(id => {
      elements[id].classList.add('hidden');
    });

    const ctx = {
      URLSearchParams,
      console,
      setTimeout,
      clearTimeout,
      localStorage: {
        getItem: k => (Object.prototype.hasOwnProperty.call(localMap, k) ? localMap[k] : null),
        setItem: (k, v) => { localMap[k] = String(v); },
        removeItem: k => { delete localMap[k]; },
      },
      sessionStorage: {
        getItem: k => (Object.prototype.hasOwnProperty.call(sessionMap, k) ? sessionMap[k] : null),
        setItem: (k, v) => { sessionMap[k] = String(v); },
        removeItem: k => { delete sessionMap[k]; },
      },
      showToast(type, title, msg) { toasts.push({ type, title, msg }); },
      document: {
        readyState: 'complete',
        getElementById: id => elements[id] || null,
        querySelectorAll(sel) {
          if (sel === '[data-sc-mp-badge]') return dimBadges;
          return [];
        },
        addEventListener() {},
      },
      async fetch(url) {
        if (url.includes('/contents?')) {
          return {
            ok: true,
            json: async () => ({
              status: 'success',
              data: {
                total: 2,
                stats: { total: 2, active: 2, movies: 0, tv_shows: 2 },
                items: [
                  {
                    id: 50,
                    title: '心诉',
                    original_title: 'Heart Appeal',
                    media_type: 'tv',
                    season: 1,
                    start_episode: 1,
                    total_episodes: 30,
                    downloaded_episodes: Array.from({ length: 22 }, (_, i) => i + 1),
                    status: 'active',
                    enabled: true,
                  },
                  {
                    id: 51,
                    title: '三体',
                    media_type: 'tv',
                    season: 1,
                    start_episode: 1,
                    total_episodes: 30,
                    downloaded_episodes: [1, 2, 3],
                    status: 'paused',
                    enabled: false,
                  },
                ],
              },
            }),
          };
        }
        if (url.endsWith('/pt/sites')) {
          return { ok: true, json: async () => ({ status: 'success', data: [{ id: 3, name: 'M-Team', domain: 'm-team.cc', enabled: true, search_enabled: true }] }) };
        }
        if (url.endsWith('/pt/search')) {
          return {
            ok: true,
            json: async () => ({
              status: 'success',
              data: {
                site_statuses: [{ site_id: 3, site_name: 'M-Team', count: 5 }],
                candidates: [
                  { site_id: 3, site_name: 'M-Team', torrent_id: 'e18', title: '心诉.S01E18.1080p.WEB-DL.mkv', download_url: 'https://pt.example/dl?id=1&passkey=SECRET123&token=TOK456', magnet_url: 'magnet:?xt=urn:btih:abc&tr=https://t.example/a?authkey=AUTH9', guid: 'https://pt.example/g?secret=SEC', seeders: 20, size_bytes: 2e9, is_free: true, rule_matched: true, rule_score: 80 },
                  { site_id: 3, site_name: 'M-Team', torrent_id: 'e22', title: '心诉.S01E22.1080p.WEB-DL.mkv', seeders: 25, size_bytes: 2e9, is_free: true, rule_matched: true, rule_score: 82 },
                  { site_id: 3, site_name: 'M-Team', torrent_id: 'e23', title: '心诉.S01E23.1080p.WEB-DL.mkv', seeders: 40, size_bytes: 2e9, is_free: true, rule_matched: true, rule_score: 90 },
                  { site_id: 3, site_name: 'M-Team', torrent_id: 'e24-25', title: '心诉.S01E24-E25.2160p.WEB-DL.mkv', seeders: 50, size_bytes: 4e9, is_free: true, rule_matched: true, rule_score: 92 },
                  { site_id: 3, site_name: 'M-Team', torrent_id: 's02', title: '心诉.S02E01.1080p.WEB-DL.mkv', season: 2, episode: 1, seeders: 15, size_bytes: 2e9, is_free: false, rule_matched: true, rule_score: 70 },
                ],
              },
            }),
          };
        }
        if (url.endsWith('/pt/push')) {
          if (pushFailMsg) {
            return { ok: false, status: 400, json: async () => ({ status: 'error', message: pushFailMsg }) };
          }
          return { ok: true, json: async () => ({ status: 'success', data: { status: 'pushed', message: 'ok' } }) };
        }
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      },
    };
    ctx.window = ctx;
    vm.runInNewContext(jsSource, ctx);
    return { ctx, sc: ctx.SubscriptionCenter, elements };
  }

  // 1. Pure helpers: formatEpisodeRanges, sanitizePTCandidateForStorage, resolvePTMissingContext, extractPTEpisodeRange, evaluatePTCandidateMissing
  const env1 = buildEnv('');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  const sc1 = env1.sc;

  assert.equal(sc1.formatEpisodeRanges([23, 24, 25, 26, 27, 28, 29, 30]), 'E23-E30');
  assert.equal(sc1.formatEpisodeRanges([12, 8, 10, 11, 10]), 'E08, E10-E12');
  assert.equal(sc1.formatEpisodeRanges([1, 3, 5, 7, 9]), 'E01, E03, E05, E07 等 5 集');

  const sanitized = sc1.sanitizePTCandidateForStorage({
    title: 'Test',
    download_url: 'https://pt.example/download.php?id=9&passkey=MYPASS&key=K99',
    magnet_url: 'magnet:?xt=urn:btih:123&tr=https%3A%2F%2Ftr.example%2Fa%3Fauthkey%3DA9',
    guid: 'https://pt.example/t?token=TOK1&secret=SEC2',
  });
  assert.doesNotMatch(sanitized.download_url, /MYPASS|K99/);
  assert.match(sanitized.download_url, /passkey=\*\*\*\*/);
  assert.doesNotMatch(sanitized.magnet_url, /A9/);
  assert.doesNotMatch(sanitized.guid, /TOK1|SEC2/);

  assert.deepEqual(Object.assign({}, sc1.extractPTEpisodeRange({ episode: 23, episode_end: 25 })), { start: 23, end: 25, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc1.extractPTEpisodeRange({ title: '心诉.S01E23-E25.2160p' })), { start: 23, end: 25, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc1.extractPTEpisodeRange({ title: '心诉 第23-24集 1080p' })), { start: 23, end: 24, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc1.extractPTEpisodeRange({ title: '心诉 全30集' })), { start: 1, end: 30, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc1.extractPTEpisodeRange({ title: '心诉.S01.Complete.2160p' })), { isSeasonPack: true });

  const tvSubs = [
    { id: 50, title: '心诉', original_title: 'Heart Appeal', media_type: 'tv', season: 1, start_episode: 1, total_episodes: 30, downloaded_episodes: Array.from({ length: 22 }, (_, i) => i + 1), status: 'active' },
  ];
  const mCtx = sc1.resolvePTMissingContext(0, '心诉', tvSubs);
  assert.ok(mCtx && mCtx.missingCount === 8 && mCtx.missingRangesText === 'E23-E30');
  assert.equal(sc1.evaluatePTCandidateMissing({ title: '心诉.S01E22.1080p' }, null, mCtx).status, 'downloaded');
  assert.equal(sc1.evaluatePTCandidateMissing({ title: '心诉.S01E23.1080p' }, null, mCtx).status, 'missing');
  assert.equal(sc1.evaluatePTCandidateMissing({ title: '心诉.S01E23-E25.1080p' }, null, mCtx).label, '含缺集 E23-E25');
  assert.equal(sc1.evaluatePTCandidateMissing({ title: '心诉.S02E01.1080p', season: 2 }, null, mCtx).status, 'wrong_season');
  assert.equal(sc1.evaluatePTCandidateMissing({ title: '心诉.S01.Complete.2160p' }, null, mCtx).status, 'missing');

  // 2. Switch to Tab 4 -> persists in sessionStorage; runPTSearch saves sanitized payload to localStorage
  sc1.switchTab('pt');
  await sc1.state.ptLoadPromise;
  assert.equal(sessionMap.mh_subs_active_tab_v1, 'pt');

  env1.elements['sc-pt-search-keyword'].value = '心诉';
  await sc1.runPTSearch();
  assert.ok(localMap.mh_subs_pt_last_search_v1, 'runPTSearch must persist last search to localStorage');
  assert.doesNotMatch(localMap.mh_subs_pt_last_search_v1, /SECRET123|TOK456|AUTH9|SEC/);
  assert.match(env1.elements['sc-pt-missing-banner'].innerHTML, /追更比对：心诉 S01 · 已入库 22\/30 集 · 还差 8 集（E23-E30）/);

  // Enable missing-only filter -> only E23 and E24-E25 survive
  sc1.setPTMPMissingOnly(true);
  const filteredIdxs = [...env1.elements['sc-pt-search-tbody'].innerHTML.matchAll(/data-sc-pt-push-idx="(\d+)"/g)].map(m => Number(m[1]));
  assert.deepEqual(filteredIdxs, [3, 2]);
  assert.match(env1.elements['sc-pt-mp-active-tags'].innerHTML, /仅看还差集/);

  // 3. Simulated page reload: init() restores Tab 4 from sessionStorage and restores PT last search from localStorage
  const env2 = buildEnv('链接已过期或包含脱敏 passkey');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  if (env2.sc.state.ptLoadPromise) await env2.sc.state.ptLoadPromise;
  assert.equal(env2.sc.state.activeTab, 'pt');
  assert.equal(env2.elements['sc-pt-search-keyword'].value, '心诉');
  assert.equal(env2.sc.state.ptSearchCandidates.length, 5);
  assert.equal(env2.sc.state.ptMPMissingOnly, true);
  assert.match(env2.elements['sc-pt-search-status'].innerHTML, /已恢复上次搜索（\d{2}:\d{2}）/);
  assert.match(env2.elements['sc-pt-search-status'].innerHTML, /data-sc-pt-clear-saved="true"/);

  // Pushing candidate with expired/redacted error appends refresh hint
  toasts.length = 0;
  await env2.sc.pushPTSearchCandidate(2, false);
  assert.ok(toasts.some(t => t.type === 'error' && String(t.msg).includes('请点击「开始搜种」刷新最新下载链接')));

  // Unmatched keyword with missing-only active displays non-blocking prompt
  env2.elements['sc-pt-search-keyword'].value = '未知冷门片';
  env2.elements['sc-pt-search-sub'].value = '';
  env2.sc.renderPTSearchResults(null);
  assert.match(env2.elements['sc-pt-missing-banner'].innerHTML, /未匹配到在追剧集，请在上方「绑定内容订阅」选择剧集后筛选还差集/);

  // Clear saved search cleans localStorage and resets UI
  env2.sc.clearSavedPTSearch();
  assert.equal(localMap.mh_subs_pt_last_search_v1, undefined);
  assert.equal(env2.sc.state.ptSearchCandidates.length, 0);
  assert.equal(env2.elements['sc-pt-search-status'].classList.contains('hidden'), true);
});

test('v2.1.25 Feature 3: Tab 5 RH provider selection toolbar, real ping verification with concurrency cap, save PUT /sources, and prefs persistence', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const localMap = {};
  const toasts = [];
  const pingCalls = [];
  let inFlightPings = 0;
  let maxInFlightPings = 0;
  let savedSourcesBody = null;

  const providersState = [
    { provider_key: 'mikan', display_name: '蜜柑计划', enabled: true, last_status: '' },
    { provider_key: 'framehdr', display_name: '帧影', enabled: true, last_status: '' },
    { provider_key: 'guanying', display_name: '观影', enabled: false, last_status: '' },
    { provider_key: 'wn4k', display_name: '玩偶4K', enabled: true, last_status: '' },
    { provider_key: 'sidhub', display_name: 'SidHub', enabled: true, last_status: '' },
  ];

  const ids = [
    'sc-rh-providers-grid', 'sc-rh-search-provider-chips', 'sc-rh-selected-count',
    'sc-rh-unsaved-badge', 'sc-btn-rh-verify-selected', 'sc-btn-rh-save-selection',
    'sc-rh-verify-summary', 'sc-rh-search-verify115', 'sc-rh-search-expand',
    'sc-rh-search-sub', 'sc-rh-snapshots-tbody', 'sc-rh-snapshot-detail',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-rh-unsaved-badge'].classList.add('hidden');
  elements['sc-rh-verify-summary'].classList.add('hidden');
  const verifySpan = { textContent: '验证选中站点' };
  elements['sc-btn-rh-verify-selected'].querySelector = sel => (sel === 'span' ? verifySpan : null);

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    localStorage: {
      getItem: k => (Object.prototype.hasOwnProperty.call(localMap, k) ? localMap[k] : null),
      setItem: (k, v) => { localMap[k] = String(v); },
      removeItem: k => { delete localMap[k]; },
    },
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      if (url.endsWith('/providers') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: providersState.map(p => Object.assign({}, p)) }) };
      }
      if (url.endsWith('/sources') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            items: providersState.map((p, idx) => ({ key: p.provider_key, name: p.display_name, enabled: p.enabled, priority: (idx + 1) * 10, max_credit: 0, legacy: false })),
          }),
        };
      }
      if (url.endsWith('/sources') && method === 'PUT') {
        savedSourcesBody = JSON.parse(opts.body);
        (savedSourcesBody.items || []).forEach(it => {
          const found = providersState.find(p => p.provider_key === it.key);
          if (found) found.enabled = Boolean(it.enabled);
        });
        return { ok: true, json: async () => ({ status: 'success', items: [] }) };
      }
      const pingM = url.match(/\/providers\/([^/]+)\/ping$/);
      if (pingM && method === 'POST') {
        const key = decodeURIComponent(pingM[1]);
        pingCalls.push(key);
        inFlightPings++;
        if (inFlightPings > maxInFlightPings) maxInFlightPings = inFlightPings;
        await new Promise(r => setTimeout(r, 10));
        inFlightPings--;
        const found = providersState.find(p => p.provider_key === key);
        if (key === 'mikan') {
          if (found) found.last_status = 'ok';
          return { ok: true, json: async () => ({ status: 'success', data: { ok: true, status: 'ok', message: '连通正常', latency_ms: 85 } }) };
        }
        if (key === 'framehdr') {
          if (found) { found.last_status = 'auth_required'; found.last_error = 'Cookie 已失效'; }
          return { ok: true, json: async () => ({ status: 'success', data: { ok: false, status: 'auth_required', message: 'Cookie 已失效', latency_ms: 120 } }) };
        }
        if (found) { found.last_status = 'blocked'; found.last_error = 'Cloudflare 拦截'; }
        return { ok: true, json: async () => ({ status: 'success', data: { ok: false, status: 'blocked', message: 'Cloudflare 拦截', latency_ms: 140 } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  await sc.loadProvidersTab();

  // Initial state: 4 selected / 5 total, clean (no unsaved badge)
  assert.equal(elements['sc-rh-selected-count'].textContent, '已选 4 / 5 站 · 可用 0 站');
  assert.equal(elements['sc-rh-unsaved-badge'].classList.contains('hidden'), true);
  assert.match(elements['sc-rh-search-provider-chips'].innerHTML, /data-sc-rh-chip-ping="mikan"/);

  // Preset 'usable' when 0 usable emits warning toast
  toasts.length = 0;
  assert.equal(sc.applyRHSelectionPreset('usable'), false);
  assert.ok(toasts.some(t => t.type === 'warning' && String(t.msg).includes('尚无已验证可用的资源站')));

  // Modify draft selection -> marks dirty & shows unsaved badge
  sc.state.rhDraftSelectedKeys.add('guanying');
  sc.syncRHSelectionUI();
  assert.equal(sc.isRHSelectionDirty(), true);
  assert.equal(elements['sc-rh-unsaved-badge'].classList.contains('hidden'), false);

  // Verify selected providers -> calls /ping with concurrency <= 3, preserves draft selection, renders summary with 去配置
  await sc.verifySelectedRHProviders();
  assert.equal(pingCalls.length, 5);
  assert.ok(maxInFlightPings <= 3, 'ping concurrency must not exceed 3, got ' + maxInFlightPings);
  assert.equal(sc.state.rhDraftSelectedKeys.has('guanying'), true, 'draft selection must be preserved after ping refresh');
  assert.equal(elements['sc-rh-verify-summary'].classList.contains('hidden'), false);
  assert.match(elements['sc-rh-verify-summary'].innerHTML, /85 ms/);
  assert.match(elements['sc-rh-verify-summary'].innerHTML, /去配置/);
  assert.match(elements['sc-rh-search-provider-chips'].innerHTML, /可用/);
  assert.match(elements['sc-rh-search-provider-chips'].innerHTML, /需Cookie/);
  assert.match(elements['sc-rh-search-provider-chips'].innerHTML, /CF拦截/);

  // Preset 'usable' now selects only mikan
  assert.equal(sc.applyRHSelectionPreset('usable'), true);
  assert.deepEqual(Array.from(sc.state.rhDraftSelectedKeys), ['mikan']);

  // Save selection -> PUT /sources with all items + saves prefs to localStorage + clears unsaved badge
  elements['sc-rh-search-verify115'].checked = true;
  elements['sc-rh-search-expand'].checked = true;
  await sc.saveRHProviderSelection();
  assert.ok(savedSourcesBody && Array.isArray(savedSourcesBody.items) && savedSourcesBody.items.length === 5);
  assert.equal(savedSourcesBody.items.find(i => i.key === 'mikan').enabled, true);
  assert.equal(savedSourcesBody.items.find(i => i.key === 'framehdr').enabled, false);
  assert.equal(elements['sc-rh-unsaved-badge'].classList.contains('hidden'), true);
  assert.ok(localMap.mh_subs_rh_prefs_v1, 'RH search prefs must be saved to localStorage');

  // Reload prefs restores verify115 & expand checkboxes
  elements['sc-rh-search-verify115'].checked = false;
  elements['sc-rh-search-expand'].checked = false;
  sc.loadRHPrefs();
  assert.equal(elements['sc-rh-search-verify115'].checked, true);
  assert.equal(elements['sc-rh-search-expand'].checked, true);
});

test('PR #75 Review P1-1/P1-2/P1-3 regression: URL/BasicAuth/double-encoded redaction + pushedKeys fidelity, 4-digit/580-ep/out-of-range missing eval, and HTTP 200 status=failed push hint', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const localMap = {};
  const toasts = [];
  const ids = [
    'sc-pt-search-sub', 'sc-pt-search-keyword', 'sc-pt-search-media-type', 'sc-pt-search-free-only',
    'sc-pt-search-status', 'sc-pt-result-controls', 'sc-pt-missing-banner',
    'sc-pt-mp-count-pill', 'sc-pt-mp-count-text', 'sc-pt-mp-sort-btn', 'sc-pt-mp-sort-label',
    'sc-pt-mp-missing-btn', 'sc-pt-mp-active-bar', 'sc-pt-mp-active-tags',
    'sc-pt-res-matched-only', 'sc-pt-res-free-only', 'sc-pt-res-missing-only',
    'sc-pt-res-filter', 'sc-pt-res-sort', 'sc-pt-res-count', 'sc-pt-search-tbody',
    'sc-pt-history-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  let pushMode = 'http200_failed';
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    localStorage: {
      getItem: k => (Object.prototype.hasOwnProperty.call(localMap, k) ? localMap[k] : null),
      setItem: (k, v) => { localMap[k] = String(v); },
      removeItem: k => { delete localMap[k]; },
    },
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url.endsWith('/pt/push')) {
        if (pushMode === 'http200_failed') {
          return { ok: true, status: 200, json: async () => ({ status: 'success', data: { status: 'failed', message: '下载链接缓存已失效' } }) };
        }
        return { ok: false, status: 500, json: async () => ({ status: 'error', message: '下载链接已过期' }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0 } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  const sc = ctx.SubscriptionCenter;

  // --- P1-1: Extended URL redaction (all params, Basic Auth, single & double encoded %253D) + pushedKeys consistency ---
  const url1 = 'https://alice:TopSecretPass@pt.example/dl?id=7&apikey=AK1&api_key=AK2&auth=AU3&sign=SG4&dlkey=DL5&password=PW6&rsskey=RK7&torrent_pass=TP8';
  const red1 = sc.redactSensitiveURL(url1);
  assert.doesNotMatch(red1, /alice|TopSecretPass|AK1|AK2|AU3|SG4|DL5|PW6|RK7|TP8/);
  assert.match(red1, /https:\/\/\*\*\*\*:\*\*\*\*@pt\.example\/dl\?id=7/);
  assert.match(red1, /torrent_pass=\*\*\*\*/);

  const dblEnc = 'https://proxy.example/r?target=https%253A%252F%252Fpt.example%252Fdl%253Fpasskey%253DMYSECRET99%2526id%253D1';
  const redDbl = sc.redactSensitiveURL(dblEnc);
  assert.doesNotMatch(redDbl, /MYSECRET99/);
  assert.match(redDbl, /passkey%253D\*\*\*\*.*%2526id%253D1/);

  const rawCand = {
    site_id: 9,
    site_name: 'SiteZ',
    guid: 'https://user:pw@sitez.example/t?id=42&rsskey=RAWSECRET',
    download_url: 'https://sitez.example/dl?id=42&dlkey=DLSECRET',
    title: 'Show.S01E01.1080p.mkv',
    rule_matched: true,
    rule_score: 88,
  };
  const sanitizedCand = sc.sanitizePTCandidateForStorage(rawCand);
  assert.equal(sc.ptCandidateKey(rawCand), sc.ptCandidateKey(sanitizedCand));
  assert.doesNotMatch(sc.ptCandidateKey(rawCand), /RAWSECRET|user:pw/);

  // Simulate legacy unredacted pushedKey in localStorage -> restorePTLastSearchState redacts & still matches restored candidate
  sc.state.ptSearchCandidates = [rawCand];
  sc.state.ptSearchSiteStatuses = [{ site_id: 9, site_name: 'SiteZ', count: 1 }];
  sc.state.ptPushedKeys = new Set(['9:https://user:pw@sitez.example/t?id=42&rsskey=RAWSECRET']);
  sc.savePTLastSearchState();
  assert.doesNotMatch(localMap.mh_subs_pt_last_search_v1, /RAWSECRET|DLSECRET|user:pw/);

  // Inject legacy unredacted pushedKey into saved payload and restore
  const parsed = JSON.parse(localMap.mh_subs_pt_last_search_v1);
  parsed.pushedKeys = ['9:https://user:pw@sitez.example/t?id=42&rsskey=RAWSECRET'];
  localMap.mh_subs_pt_last_search_v1 = JSON.stringify(parsed);
  sc.state.ptSearchCandidates = [];
  sc.state.ptPushedKeys.clear();
  assert.equal(sc.restorePTLastSearchState(), true);
  assert.equal(sc.state.ptPushedKeys.has(sc.ptCandidateKey(sc.state.ptSearchCandidates[0])), true);
  assert.match(elements['sc-pt-search-tbody'].innerHTML, /已推送/);

  // --- P1-2: 4-digit episode parsing, S01E05-S01E08 range, 580-ep missing E580 (no 500-ep cap), out-of-range -> 'unknown' ---
  assert.deepEqual(Object.assign({}, sc.extractPTEpisodeRange({ title: 'LongAnime.S01E1050.1080p.WEB-DL.mkv' })), { start: 1050, end: 1050, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc.extractPTEpisodeRange({ title: 'LongAnime.S01E100-E1050.1080p.mkv' })), { start: 100, end: 1050, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc.extractPTEpisodeRange({ title: 'Drama.S01E05-S01E08.2160p.WEB-DL.mkv' })), { start: 5, end: 8, isSeasonPack: false });
  assert.deepEqual(Object.assign({}, sc.extractPTEpisodeRange({ title: '凡人修仙传 全580集 2160p' })), { start: 1, end: 580, isSeasonPack: false });

  const longSub = {
    id: 77,
    title: '凡人修仙传',
    media_type: 'tv',
    season: 1,
    start_episode: 1,
    total_episodes: 580,
    downloaded_episodes: Array.from({ length: 579 }, (_, i) => i + 1),
    status: 'active',
  };
  const longCtx = sc.resolvePTMissingContext(77, '', [longSub]);
  const longEval = sc.evaluatePTCandidateMissing({ title: '凡人修仙传 全580集 2160p' }, null, longCtx);
  assert.equal(longEval.status, 'missing');
  assert.deepEqual(Array.from(longEval.matchedMissing), [580]);
  assert.equal(longEval.label, '含缺集 E580');

  const boundedSub = {
    id: 78,
    title: '短剧',
    media_type: 'tv',
    season: 1,
    start_episode: 5,
    total_episodes: 30,
    downloaded_episodes: Array.from({ length: 26 }, (_, i) => i + 5),
    status: 'active',
  };
  const boundedCtx = sc.resolvePTMissingContext(78, '', [boundedSub]);
  assert.equal(sc.evaluatePTCandidateMissing({ title: '短剧.S01E02.1080p' }, null, boundedCtx).status, 'unknown');
  assert.equal(sc.evaluatePTCandidateMissing({ title: '短剧.S01E31.1080p' }, null, boundedCtx).status, 'unknown');
  assert.equal(sc.evaluatePTCandidateMissing({ title: '短剧.S01E10.1080p' }, null, boundedCtx).status, 'downloaded');

  // --- P1-3: formatPTPushErrorMessage + HTTP 200 data.status==='failed' emits error toast with refresh hint ---
  assert.match(sc.formatPTPushErrorMessage('下载链接缓存已失效'), /下载链接缓存已失效（请点击「开始搜种」刷新最新下载链接）/);
  assert.equal(sc.formatPTPushErrorMessage('网络超时'), '网络超时');

  toasts.length = 0;
  pushMode = 'http200_failed';
  await sc.pushPTSearchCandidate(0, false);
  assert.ok(toasts.some(t => t.type === 'error' && t.title === '推送失败' && String(t.msg).includes('请点击「开始搜种」刷新最新下载链接')));

  toasts.length = 0;
  pushMode = 'http500';
  await sc.pushPTSearchCandidate(0, false);
  assert.ok(toasts.some(t => t.type === 'error' && t.title === '推送失败' && String(t.msg).includes('请点击「开始搜种」刷新最新下载链接')));
});

test('PR #75 Review P2-1/P2-2 regression: ping/modal/source preserveSelection, rhVerifyInFlight guard, empty-save & empty-search guards, and jumpToPTSearchForSubscription banner refresh', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const toasts = [];
  const apiCalls = [];
  let releasePing;

  const providersState = [
    { provider_key: 'mikan', display_name: '蜜柑计划', enabled: true, last_status: '' },
    { provider_key: 'framehdr', display_name: '帧影', enabled: true, last_status: 'auth_required', last_error: '旧Cookie失效' },
    { provider_key: 'guanying', display_name: '观影', enabled: false, last_status: '' },
  ];

  const chipPingBtns = [
    { disabled: false, getAttribute: a => (a === 'data-sc-rh-chip-ping' ? 'mikan' : '') },
    { disabled: false, getAttribute: a => (a === 'data-sc-rh-chip-ping' ? 'framehdr' : '') },
  ];
  const uncheckedRHCheckboxes = [
    { checked: false, getAttribute: a => (a === 'data-sc-rh-search-provider' ? 'mikan' : '') },
    { checked: false, getAttribute: a => (a === 'data-sc-rh-search-provider' ? 'framehdr' : '') },
  ];

  const ids = [
    'sc-panel-contents', 'sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-providers',
    'sc-rh-providers-grid', 'sc-rh-search-provider-chips', 'sc-rh-selected-count',
    'sc-rh-unsaved-badge', 'sc-btn-rh-verify-selected', 'sc-btn-rh-save-selection',
    'sc-rh-verify-summary', 'sc-rh-search-sub', 'sc-rh-search-keyword',
    'sc-rh-search-verify115', 'sc-rh-search-expand', 'sc-rh-results-list',
    'sc-rh-provider-modal', 'sc-rh-f-key', 'sc-rh-f-enabled', 'sc-rh-f-base-url', 'sc-rh-f-mirrors',
    'sc-rh-f-proxy-url', 'sc-rh-f-username', 'sc-rh-f-priority', 'sc-rh-f-max-credit',
    'sc-rh-f-cookie', 'sc-rh-f-clear-cookie', 'sc-rh-f-password', 'sc-rh-f-clear-password',
    'sc-rh-f-api-id', 'sc-rh-f-clear-api-id', 'sc-rh-f-api-key', 'sc-rh-f-clear-api-key',
    'sc-rh-f-app-token', 'sc-rh-f-clear-app-token',
    'sc-pt-search-card', 'sc-pt-search-sub', 'sc-pt-search-keyword', 'sc-pt-search-status',
    'sc-pt-result-controls', 'sc-pt-missing-banner', 'sc-pt-mp-count-text', 'sc-pt-mp-sort-label',
    'sc-pt-search-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  const verifySpan = { textContent: '验证选中站点' };
  elements['sc-btn-rh-verify-selected'].querySelector = sel => (sel === 'span' ? verifySpan : null);
  elements['sc-btn-rh-verify-selected'].disabled = false;

  let blockFirstPing = false;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-rh-chip-ping]') return chipPingBtns;
        if (sel === '[data-sc-rh-search-provider]') return uncheckedRHCheckboxes;
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.endsWith('/providers') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: providersState.map(p => Object.assign({}, p)) }) };
      }
      if (url.endsWith('/sources') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', items: providersState.map((p, i) => ({ key: p.provider_key, name: p.display_name, enabled: p.enabled, priority: (i + 1) * 10, legacy: false })) }) };
      }
      if (url.endsWith('/sources') && method === 'PUT') {
        if (body && body.key) {
          const found = providersState.find(p => p.provider_key === body.key);
          if (found && typeof body.enabled === 'boolean') found.enabled = body.enabled;
        }
        return { ok: true, json: async () => ({ status: 'success', items: [] }) };
      }
      if (url.endsWith('/providers/framehdr') && method === 'PUT') {
        const found = providersState.find(p => p.provider_key === 'framehdr');
        if (found) { found.enabled = Boolean(body.enabled); found.last_status = ''; found.last_error = ''; }
        return { ok: true, json: async () => ({ status: 'success', data: found }) };
      }
      if (url.includes('/providers/') && url.endsWith('/ping') && method === 'POST') {
        if (blockFirstPing) {
          blockFirstPing = false;
          await new Promise(resolve => { releasePing = resolve; });
        }
        return { ok: true, json: async () => ({ status: 'success', data: { ok: true, status: 'ok', message: '连通正常', latency_ms: 42 } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  const sc = ctx.SubscriptionCenter;

  // --- P2-2a: saveRHProviderSelection guards empty rhProviders ---
  sc.state.rhProviders = [];
  assert.equal(await sc.saveRHProviderSelection(), false);
  assert.equal(apiCalls.some(c => c.url.endsWith('/sources') && c.method === 'PUT'), false);

  // Load real provider list and make an unsaved draft change (check guanying)
  await sc.loadRHProviders();
  sc.state.rhDraftSelectedKeys.add('guanying');
  assert.equal(sc.isRHSelectionDirty(), true);

  // --- P2-1a: pingRHProvider updates state.rhVerifyResults and preserves draft selection ---
  await sc.pingRHProvider(providersState[0]);
  assert.equal(sc.state.rhVerifyResults.mikan.status, 'ok');
  assert.equal(sc.state.rhDraftSelectedKeys.has('guanying'), true, 'pingRHProvider must preserve unsaved draft selection');

  // --- P2-1b: saveRHProviderFromModal clears stale verify cache, syncs single key enabled, preserves other draft ---
  sc.state.rhVerifyResults.framehdr = { provider_key: 'framehdr', ok: false, status: 'auth_required', message: '旧Cookie失效' };
  elements['sc-rh-f-key'].value = 'framehdr';
  elements['sc-rh-f-enabled'].checked = false;
  await sc.saveRHProviderFromModal();
  assert.equal(sc.state.rhVerifyResults.framehdr, undefined, 'stale verify result must be cleared after saving modal');
  assert.equal(sc.state.rhDraftSelectedKeys.has('framehdr'), false, 'disabled key synced out of draft');
  assert.equal(sc.state.rhDraftSelectedKeys.has('guanying'), true, 'unrelated unsaved draft key must be preserved');

  // --- P2-1c: saveSourceSettings syncs toggled key and preserves unrelated draft ---
  const dummyBtn = { disabled: false };
  await sc.saveSourceSettings(dummyBtn, { key: 'mikan', enabled: false });
  assert.equal(sc.state.rhDraftSelectedKeys.has('mikan'), false);
  assert.equal(sc.state.rhDraftSelectedKeys.has('guanying'), true);

  // --- P2-2b: rhVerifyInFlight prevents concurrent re-entry and disables both batch & chip ping buttons ---
  blockFirstPing = true;
  const p1 = sc.verifySelectedRHProviders(['mikan']);
  assert.equal(sc.state.rhVerifyInFlight, 1);
  assert.equal(elements['sc-btn-rh-verify-selected'].disabled, true);
  assert.equal(chipPingBtns[0].disabled, true);
  assert.equal(chipPingBtns[1].disabled, true);
  // Second concurrent call is ignored
  const p2Res = await sc.verifySelectedRHProviders(['framehdr']);
  assert.deepEqual(Array.from(p2Res), []);
  releasePing();
  await p1;
  assert.equal(sc.state.rhVerifyInFlight, 0);
  assert.equal(elements['sc-btn-rh-verify-selected'].disabled, false);
  assert.equal(chipPingBtns[0].disabled, false);
  assert.equal(verifySpan.textContent, '验证选中站点');

  // --- P2-2c: runRHSearch blocks empty provider selection when checkboxes exist ---
  toasts.length = 0;
  const searchBefore = apiCalls.filter(c => c.url.endsWith('/providers/search')).length;
  elements['sc-rh-search-keyword'].value = '沙丘2';
  await sc.runRHSearch();
  assert.equal(apiCalls.filter(c => c.url.endsWith('/providers/search')).length, searchBefore, 'empty RH selection must not call /providers/search');
  assert.ok(toasts.some(t => t.type === 'warning' && String(t.msg).includes('请至少勾选一个资源站')));

  // --- P2-2d: jumpToPTSearchForSubscription refreshes #sc-pt-missing-banner when candidates already loaded ---
  const showA = { id: 301, title: '剧集A', media_type: 'tv', season: 1, start_episode: 1, total_episodes: 10, downloaded_episodes: [1, 2], status: 'active' };
  const showB = { id: 302, title: '剧集B', media_type: 'tv', season: 2, start_episode: 1, total_episodes: 20, downloaded_episodes: [1, 2, 3, 4, 5], status: 'active' };
  sc.state.ptLoaded = true;
  sc.state.ptLoadPromise = Promise.resolve();
  sc.state.ptAllSubscriptions = [showA, showB];
  sc.state.ptSearchCandidates = [{ site_id: 1, site_name: 'M-Team', title: '剧集B.S02E06.1080p.mkv', rule_matched: true, rule_score: 90 }];
  elements['sc-pt-search-sub'].value = '301';
  elements['sc-pt-search-keyword'].value = '剧集A';
  sc.renderPTSearchResults(null);
  assert.match(elements['sc-pt-missing-banner'].innerHTML, /追更比对：剧集A S01/);

  await sc.jumpToPTSearchForSubscription(showB);
  assert.equal(elements['sc-pt-search-sub'].value, '302');
  assert.equal(elements['sc-pt-search-keyword'].value, '剧集B');
  assert.match(elements['sc-pt-missing-banner'].innerHTML, /追更比对：剧集B S02 · 已入库 5\/20 集 · 还差 15 集（E06-E20）/);
});

test('HHKan resourcehub migration regression: chip & card render, dedicated modal 6-param roundtrip, empty base_url allowed, field visibility restore, CSS audit MISSING 0 & zero active backdrop-filter', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Template carries #sc-rh-hhkan-fields and all 6 hhkan inputs + wrapper IDs
  for (const id of [
    'sc-rh-hhkan-fields', 'sc-rh-f-hhkan-limit', 'sc-rh-f-hhkan-probe-max', 'sc-rh-f-hhkan-timeout',
    'sc-rh-f-hhkan-cid', 'sc-rh-f-hhkan-dry-run', 'sc-rh-f-hhkan-whole-season',
    'sc-rh-f-base-url-label', 'sc-rh-f-app-token-label',
    'sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit',
    'sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-api-creds',
  ]) {
    assert.ok(tpl.includes(`id="${id}"`), `Expected #${id} in subscriptions.html`);
  }

  // 2. Zero active backdrop-filter in subscriptions.css and CSS class completeness (MISSING 0 for sc-* classes)
  const bfMatches = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `subscriptions.css must not use active backdrop-filter: ${m[0]}`);
  }
  const scClassesUsed = new Set();
  for (const m of tpl.matchAll(/\b(sc-[a-z0-9_-]+)\b/g)) {
    const cls = m[1];
    if (!cls.startsWith('sc-panel-') && !cls.startsWith('sc-tab-') && !cls.startsWith('sc-btn-') && !cls.startsWith('sc-f-') && !cls.startsWith('sc-rh-f-') && !cls.startsWith('sc-rh-wrap-') && !cls.startsWith('sc-rh-hhkan-') && !cls.startsWith('sc-pt-f-') && !cls.startsWith('sc-pt-mp-') && !cls.startsWith('sc-pt-test-') && !cls.startsWith('sc-filter-') && !cls.startsWith('sc-content-') && !cls.startsWith('sc-batch-') && !cls.startsWith('sc-auto-') && !cls.startsWith('sc-pop-') && !cls.startsWith('sc-tpl-f-') && !cls.startsWith('sc-search-') && !cls.startsWith('sc-backup-') && !cls.startsWith('sc-tmdb-') && !cls.startsWith('sc-root') && !cls.startsWith('sc-kpi-') && !cls.startsWith('sc-contents-') && !cls.startsWith('sc-templates-') && !cls.startsWith('sc-pt-sites-') && !cls.startsWith('sc-pt-rss-') && !cls.startsWith('sc-pt-history-') && !cls.startsWith('sc-pt-custom-') && !cls.startsWith('sc-rh-modal-') && !cls.startsWith('sc-rh-providers-') && !cls.startsWith('sc-rh-search-') && !cls.startsWith('sc-rh-selected-') && !cls.startsWith('sc-rh-unsaved-') && !cls.startsWith('sc-rh-results-') && !cls.startsWith('sc-rh-snapshots-') && !cls.startsWith('sc-rh-snapshot-')) {
      scClassesUsed.add(cls);
    }
  }
  // Check actual class="..." attributes in Modal 8 & Tab 5 against subscriptions.css / requests-admin.css / tailwind
  const modal8Start = tpl.indexOf('id="sc-rh-provider-modal"');
  const modal8End = tpl.indexOf('id="sc-pt-test-modal"', modal8Start);
  const modal8Html = tpl.slice(modal8Start, modal8End);
  for (const attr of modal8Html.matchAll(/class="([^"]+)"/g)) {
    for (const token of attr[1].split(/\s+/).filter(Boolean)) {
      if (token.startsWith('sc-')) {
        assert.ok(css.includes('.' + token), `Modal 8 class .${token} must be defined in subscriptions.css`);
      }
    }
  }

  // 3. Runtime test: chip & card render, modal open/save roundtrip with empty base_url, restore for non-hhkan provider
  const ids = [
    'sc-rh-providers-grid', 'sc-rh-search-provider-chips', 'sc-rh-selected-count', 'sc-rh-unsaved-badge',
    'sc-rh-verify-summary', 'sc-rh-provider-modal', 'sc-rh-modal-title', 'sc-rh-f-key',
    'sc-rh-f-base-url', 'sc-rh-f-base-url-label', 'sc-rh-f-mirrors', 'sc-rh-f-proxy-url',
    'sc-rh-f-username', 'sc-rh-f-priority', 'sc-rh-f-max-credit', 'sc-rh-f-enabled',
    'sc-rh-f-cookie', 'sc-rh-f-password', 'sc-rh-f-api-id', 'sc-rh-f-api-key', 'sc-rh-f-app-token',
    'sc-rh-f-app-token-label',
    'sc-rh-f-clear-cookie', 'sc-rh-f-clear-password', 'sc-rh-f-clear-api-id', 'sc-rh-f-clear-api-key', 'sc-rh-f-clear-app-token',
    'sc-rh-f-cookie-hint', 'sc-rh-f-password-hint', 'sc-rh-f-api-id-hint', 'sc-rh-f-api-key-hint', 'sc-rh-f-app-token-hint',
    'sc-rh-hhkan-fields', 'sc-rh-f-hhkan-limit', 'sc-rh-f-hhkan-probe-max', 'sc-rh-f-hhkan-timeout',
    'sc-rh-f-hhkan-cid', 'sc-rh-f-hhkan-dry-run', 'sc-rh-f-hhkan-whole-season',
    'sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit',
    'sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-api-creds',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-rh-hhkan-fields'].classList.add('hidden');

  let savedKey = '';
  let savedBody = null;
  const hhkanProv = {
    provider_key: 'hhkan',
    display_name: '好好看 (HHKan)',
    enabled: true,
    base_url: '',
    priority: 50,
    max_credit: 0,
    has_app_token: true,
    app_token_masked: 'to****en',
    capabilities: { search: true, ping: true, checkin: false, unlock: false, supports_magnet: true, supports_115: false },
    extra: {
      default_limit: 30,
      probe_max: 7,
      timeout_seconds: 45,
      offline_target_cid: '115888',
      offline_dry_run: true,
      allow_whole_season: true,
    },
    last_status: 'ok',
  };
  const mikanProv = {
    provider_key: 'mikan',
    display_name: '蜜柑计划 (Mikan)',
    enabled: false,
    base_url: 'https://mikanani.me/',
    priority: 60,
    max_credit: 0,
    capabilities: { search: true, ping: true },
    extra: {},
  };

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      if (url.endsWith('/sources') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            items: [
              { key: 'hhkan', name: '好好看 (HHKan)', enabled: hhkanProv.enabled, priority: 50, max_credit: 0, legacy: false },
              { key: 'mikan', name: '蜜柑计划 (Mikan)', enabled: mikanProv.enabled, priority: 60, max_credit: 0, legacy: false },
            ],
          }),
        };
      }
      if (url.endsWith('/providers') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: [hhkanProv, mikanProv] }) };
      }
      if (url.includes('/providers/') && method === 'PUT') {
        savedKey = url.split('/providers/')[1];
        savedBody = body;
        return { ok: true, json: async () => ({ status: 'success', data: Object.assign({}, hhkanProv, body) }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  const sc = ctx.SubscriptionCenter;

  await sc.loadRHProviders();
  // hhkan renders in top chips and provider cards with native config/ping actions
  assert.match(elements['sc-rh-search-provider-chips'].innerHTML, /data-sc-rh-chip="hhkan"/);
  assert.match(elements['sc-rh-search-provider-chips'].innerHTML, /好好看 \(HHKan\)/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /data-sc-rh-action="config" data-sc-rh-key="hhkan"/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /内置协议直连/);

  // Open modal for hhkan: dedicated fields visible, irrelevant fields hidden, labels updated, 6 params backfilled
  sc.openRHProviderModal(hhkanProv);
  assert.equal(elements['sc-rh-hhkan-fields'].classList.contains('hidden'), false);
  for (const hiddenWrap of ['sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit', 'sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-api-creds']) {
    assert.equal(elements[hiddenWrap].classList.contains('hidden'), true, `${hiddenWrap} must be hidden for hhkan`);
  }
  assert.equal(elements['sc-rh-f-base-url-label'].textContent, '外部后端地址（可选，留空直连内置好好看协议）');
  assert.equal(elements['sc-rh-f-app-token-label'].textContent, '外部后端访问令牌（可选，AES-GCM 加密存储）');
  assert.equal(elements['sc-rh-f-base-url'].value, '');
  assert.equal(elements['sc-rh-f-hhkan-limit'].value, '30');
  assert.equal(elements['sc-rh-f-hhkan-probe-max'].value, '7');
  assert.equal(elements['sc-rh-f-hhkan-timeout'].value, '45');
  assert.equal(elements['sc-rh-f-hhkan-cid'].value, '115888');
  assert.equal(elements['sc-rh-f-hhkan-dry-run'].checked, true);
  assert.equal(elements['sc-rh-f-hhkan-whole-season'].checked, true);

  // Edit 6 params + keep empty base_url, then save
  elements['sc-rh-f-base-url'].value = '';
  elements['sc-rh-f-hhkan-limit'].value = '25';
  elements['sc-rh-f-hhkan-probe-max'].value = '6';
  elements['sc-rh-f-hhkan-timeout'].value = '60';
  elements['sc-rh-f-hhkan-cid'].value = '999000';
  elements['sc-rh-f-hhkan-dry-run'].checked = false;
  elements['sc-rh-f-hhkan-whole-season'].checked = true;
  await sc.saveRHProviderFromModal();

  assert.equal(savedKey, 'hhkan');
  assert.equal(savedBody.base_url, '');
  assert.deepEqual(savedBody.extra, {
    default_limit: 25,
    probe_max: 6,
    timeout_seconds: 60,
    offline_target_cid: '999000',
    offline_dry_run: false,
    allow_whole_season: true,
  });

  // Open modal for another provider (mikan): restores all original fields & hides #sc-rh-hhkan-fields
  sc.openRHProviderModal(mikanProv);
  assert.equal(elements['sc-rh-hhkan-fields'].classList.contains('hidden'), true);
  for (const visibleWrap of ['sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit', 'sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-api-creds']) {
    assert.equal(elements[visibleWrap].classList.contains('hidden'), false, `${visibleWrap} must be restored for non-hhkan`);
  }
  assert.equal(elements['sc-rh-f-base-url-label'].textContent, '站点主地址 (base_url)');
  assert.equal(elements['sc-rh-f-app-token-label'].textContent, 'App Token (x-app-user-token)');
});

test('Standalone /gaps & /requests_admin restored: merged gaps and requests tabs removed from subscriptions center', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const tplSource = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const cssSource = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  assert.doesNotMatch(tplSource, /data-sc-contents-mode="requests"/, 'merged requests mode switcher must be removed from subscriptions.html');
  assert.doesNotMatch(tplSource, /id="sc-requests-view-body"/, 'merged requests panel must be removed from subscriptions.html');
  assert.doesNotMatch(tplSource, /id="sc-requests-tbody"/, 'merged requests table must be removed from subscriptions.html');
  assert.doesNotMatch(tplSource, /data-sc-tab="gaps"/, 'merged gaps tab button must be removed from subscriptions.html');
  assert.doesNotMatch(tplSource, /id="sc-panel-gaps"/, 'merged gaps panel must be removed from subscriptions.html');
  assert.doesNotMatch(tplSource, /id="sc-gaps-tbody"/, 'merged gaps table must be removed from subscriptions.html');
  assert.doesNotMatch(jsSource, /\/api\/gaps\//, 'subscriptions.js must not call /api/gaps/* endpoints');
  assert.doesNotMatch(jsSource, /\/api\/manage\/requests/, 'subscriptions.js must not call /api/manage/requests endpoints');
  assert.doesNotMatch(cssSource, /\.sc-gaps-toolbar\b/, 'removed gaps tab CSS must be cleaned from subscriptions.css');

  const makeEnv = (opts) => {
    const ids = [
      'sc-root', 'sc-panel-contents', 'sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-providers',
      'sc-contents-grid', 'sc-contents-tbody', 'sc-contents-page-info', 'sc-contents-count-pill',
      'sc-batch-bar', 'sc-batch-count',
    ];
    const elements = {};
    ids.forEach(id => { elements[id] = makeElement(id); });
    ['sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-providers'].forEach(id => {
      elements[id].classList.add('hidden');
    });

    const tabBtns = ['contents', 'templates', 'popular', 'pt', 'providers'].map(t => {
      const el = makeElement('tab-' + t);
      el.getAttribute = a => (a === 'data-sc-tab' ? t : '');
      return el;
    });

    const calls = [];
    const ctx = {
      URLSearchParams,
      console,
      setTimeout,
      clearTimeout,
      location: { search: opts.search || '' },
      __EP_NAV_IS_ADMIN: opts.isAdmin,
      __EP_NAV_PERMISSIONS: opts.perms,
      showToast() {},
      async showConfirm() { return true; },
      document: {
        readyState: 'complete',
        getElementById: id => elements[id] || null,
        querySelectorAll(sel) {
          if (sel === '[data-sc-tab]') return tabBtns;
          return [];
        },
        addEventListener() {},
      },
      async fetch(url, fOpts) {
        const method = (fOpts && fOpts.method) || 'GET';
        const body = fOpts && fOpts.body ? JSON.parse(fOpts.body) : null;
        calls.push({ url, method, body });
        return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
      },
    };
    ctx.window = ctx;
    vm.runInNewContext(jsSource, ctx);
    return { ctx, elements, calls, tabBtns };
  };

  // 1. Default admin /subscriptions init loads contents without touching /api/gaps/* or /api/manage/requests
  const adminEnv = makeEnv({ isAdmin: true, perms: ['all'], search: '' });
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(adminEnv.ctx.SubscriptionCenter.state.activeTab, 'contents');
  assert.equal(adminEnv.calls.some(c => c.url.startsWith('/api/gaps')), false);
  assert.equal(adminEnv.calls.some(c => c.url.startsWith('/api/manage/requests')), false);

  // 2. Switching to removed 'gaps' or 'requests' tabs is a safe no-op
  adminEnv.ctx.SubscriptionCenter.switchTab('gaps');
  adminEnv.ctx.SubscriptionCenter.switchTab('requests');
  assert.equal(adminEnv.ctx.SubscriptionCenter.state.activeTab, 'contents');

  // 3. sub_admin (even with ['gaps'] or ['all']) sees all subscription tabs hidden and triggers zero subscription-center fetches
  for (const perms of [['gaps'], ['requests_admin'], ['all']]) {
    const subEnv = makeEnv({ isAdmin: false, perms, search: '' });
    await new Promise(r => setImmediate(r));
    await new Promise(r => setImmediate(r));
    assert.equal(subEnv.calls.length, 0, `sub_admin(${perms.join(',')}) must issue zero fetches on /subscriptions`);
    for (const hiddenTab of ['contents', 'templates', 'popular', 'pt', 'providers']) {
      assert.equal(subEnv.tabBtns.find(b => b.id === 'tab-' + hiddenTab).classList.contains('hidden'), true);
    }
  }
});

test('Default active filter and latest-updated sort: template markup, initial load, total KPI reset, explicit URL overrides, and sort switching', async () => {
  const html = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Template defaults: active KPI card carries is-active (not all), #sc-filter-status defaults to active, #sc-filter-sort defaults to updated_desc
  assert.match(html, /class="ra-kpi-card sc-kpi-card sc-kpi-card--indigo" data-sc-kpi="all"/);
  assert.match(html, /class="ra-kpi-card sc-kpi-card sc-kpi-card--emerald is-active" data-sc-kpi="active"/);
  assert.match(html, /id="sc-filter-status"[\s\S]*?<option value="active" selected>追更中<\/option>/);
  assert.match(html, /id="sc-filter-sort"[\s\S]*?<option value="updated_desc" selected>最新更新<\/option>/);

  const sortSelectMatch = html.match(/<select[^>]*id="sc-filter-sort"[^>]*>([\s\S]*?)<\/select>/);
  assert.ok(sortSelectMatch, 'template must render #sc-filter-sort select');
  const sortOptionValues = Array.from(sortSelectMatch[1].matchAll(/<option\b[^>]*\bvalue="([^"]*)"/g), m => m[1]);
  assert.deepEqual(sortOptionValues, [
    'updated_desc',
    'updated_asc',
    'created_desc',
    'created_asc',
    'matched_desc',
    'title_asc',
  ]);

  const filterSelectRuleMatch = css.match(/\.sc-filter-grid\s*>\s*\.ra-select\s*\{([^}]*)\}/);
  assert.ok(filterSelectRuleMatch, 'subscriptions.css must define .sc-filter-grid > .ra-select');
  const filterSelectRuleBody = filterSelectRuleMatch[1];
  assert.match(filterSelectRuleBody, /width\s*:\s*100%\s*;/);
  assert.match(filterSelectRuleBody, /min-width\s*:\s*0\s*;/);
  assert.doesNotMatch(filterSelectRuleBody, /backdrop-filter/i);

  async function bootWithSearch(search) {
    const docListeners = {};
    const kpiBtns = ['all', 'active', 'wash_pending', 'movie', 'tv'].map(kind => {
      const btn = makeElement('kpi-' + kind, { classes: kind === 'active' ? ['is-active'] : [] });
      btn.getAttribute = attr => (attr === 'data-sc-kpi' ? kind : '');
      return btn;
    });
    const ids = [
      'sc-root', 'sc-stat-total', 'sc-stat-active', 'sc-stat-wash-pending', 'sc-stat-movies', 'sc-stat-tv',
      'sc-filter-q', 'sc-filter-media-type', 'sc-filter-status', 'sc-filter-source', 'sc-filter-sort',
      'sc-contents-grid', 'sc-contents-tbody', 'sc-contents-page-info', 'sc-contents-count-pill',
      'sc-batch-bar', 'sc-batch-count', 'sc-select-all-contents', 'sc-select-all-grid',
    ];
    const elements = {};
    ids.forEach(id => { elements[id] = makeElement(id); });
    elements['sc-batch-bar'].classList.add('hidden');
    const validSortOptionSet = new Set(sortOptionValues);
    let currentSortValue = sortOptionValues[0] || '';
    Object.defineProperty(elements['sc-filter-sort'], 'value', {
      configurable: true,
      enumerable: true,
      get() {
        return currentSortValue;
      },
      set(next) {
        const normalized = String(next == null ? '' : next);
        currentSortValue = validSortOptionSet.has(normalized) ? normalized : '';
      },
    });

    const contentCalls = [];
    const ctx = {
      URLSearchParams,
      console,
      setTimeout,
      clearTimeout,
      location: { search: search || '' },
      showToast() {},
      document: {
        readyState: 'complete',
        getElementById: id => elements[id] || null,
        querySelectorAll: sel => (sel === '[data-sc-kpi]' ? kpiBtns : []),
        addEventListener(type, fn) {
          docListeners[type] = docListeners[type] || [];
          docListeners[type].push(fn);
        },
      },
      async fetch(url) {
        if (url.startsWith('/api/subscription-center/contents?')) {
          contentCalls.push(url);
          return {
            ok: true,
            json: async () => ({
              status: 'success',
              data: {
                items: [{
                  id: 301,
                  title: 'Synthetic Ongoing Show',
                  media_type: 'tv',
                  tmdb_id: 96001,
                  year: 2026,
                  season: 1,
                  source_tag: 'manual',
                  enabled: true,
                  status: 'active',
                  effective_save_dir: '/115转存/剧集',
                }],
                total: 1,
                page: 1,
                page_size: 24,
                sort: 'updated_desc',
                stats: { total: 4, active: 2, paused: 1, wash_pending: 1, completed: 0, movies: 1, tv_shows: 3 },
              },
            }),
          };
        }
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      },
    };
    ctx.window = ctx;
    vm.runInNewContext(jsSource, ctx);
    await new Promise(r => setImmediate(r));
    await new Promise(r => setImmediate(r));
    return { sc: ctx.SubscriptionCenter, elements, kpiBtns, docListeners, contentCalls };
  }

  // 2. Fresh open (/subscriptions): defaults to status=active + sort=updated_desc, highlights active KPI card
  const fresh = await bootWithSearch('');
  const freshAllKpi = fresh.kpiBtns.find(b => b.id === 'kpi-all');
  const freshActiveKpi = fresh.kpiBtns.find(b => b.id === 'kpi-active');
  assert.equal(fresh.elements['sc-filter-status'].value, 'active');
  assert.equal(fresh.elements['sc-filter-sort'].value, 'updated_desc');
  assert.equal(freshActiveKpi.classList.contains('is-active'), true);
  assert.equal(freshAllKpi.classList.contains('is-active'), false);
  assert.equal(fresh.contentCalls.length, 1);
  const firstParams = new URL('http://local' + fresh.contentCalls[0]).searchParams;
  assert.equal(firstParams.get('status'), 'active');
  assert.equal(firstParams.get('sort'), 'updated_desc');

  // 3. Clicking 总订阅数 KPI resets status to '' (all), highlights all KPI, and omits status query param
  (fresh.docListeners.click || []).forEach(fn => fn({ target: { closest: sel => (sel === '[data-sc-kpi]' ? freshAllKpi : null) } }));
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(fresh.elements['sc-filter-status'].value, '');
  assert.equal(freshAllKpi.classList.contains('is-active'), true);
  assert.equal(freshActiveKpi.classList.contains('is-active'), false);
  const afterResetParams = new URL('http://local' + fresh.contentCalls[fresh.contentCalls.length - 1]).searchParams;
  assert.equal(afterResetParams.has('status'), false, 'clicking total KPI must not lock status=active');
  assert.equal(afterResetParams.get('sort'), 'updated_desc');

  // 4. Changing sort dropdown and status dropdown stay synchronized and preserve each other
  fresh.elements['sc-filter-sort'].value = 'created_desc';
  (fresh.docListeners.change || []).forEach(fn => fn({ target: fresh.elements['sc-filter-sort'] }));
  await new Promise(r => setImmediate(r));
  const afterSortParams = new URL('http://local' + fresh.contentCalls[fresh.contentCalls.length - 1]).searchParams;
  assert.equal(afterSortParams.get('sort'), 'created_desc');
  assert.equal(afterSortParams.has('status'), false);

  fresh.elements['sc-filter-status'].value = 'active';
  (fresh.docListeners.change || []).forEach(fn => fn({ target: fresh.elements['sc-filter-status'] }));
  await new Promise(r => setImmediate(r));
  const afterStatusParams = new URL('http://local' + fresh.contentCalls[fresh.contentCalls.length - 1]).searchParams;
  assert.equal(afterStatusParams.get('status'), 'active');
  assert.equal(afterStatusParams.get('sort'), 'created_desc');
  assert.equal(freshActiveKpi.classList.contains('is-active'), true);

  // Changing status dropdown back to '' switches to all and highlights 总订阅数
  fresh.elements['sc-filter-status'].value = '';
  (fresh.docListeners.change || []).forEach(fn => fn({ target: fresh.elements['sc-filter-status'] }));
  await new Promise(r => setImmediate(r));
  const backToAllParams = new URL('http://local' + fresh.contentCalls[fresh.contentCalls.length - 1]).searchParams;
  assert.equal(backToAllParams.has('status'), false);
  assert.equal(freshAllKpi.classList.contains('is-active'), true);
  assert.equal(freshActiveKpi.classList.contains('is-active'), false);

  // 5. Explicit URL query ?status=wash_pending is respected
  const washEnv = await bootWithSearch('?status=wash_pending');
  assert.equal(washEnv.elements['sc-filter-status'].value, 'wash_pending');
  assert.equal(washEnv.kpiBtns.find(b => b.id === 'kpi-wash_pending').classList.contains('is-active'), true);
  assert.equal(washEnv.kpiBtns.find(b => b.id === 'kpi-active').classList.contains('is-active'), false);
  const washParams = new URL('http://local' + washEnv.contentCalls[0]).searchParams;
  assert.equal(washParams.get('status'), 'wash_pending');
  assert.equal(washParams.get('sort'), 'updated_desc');

  // 6. Explicit URL query ?status=all resets to all subscriptions (status='')
  const allEnv = await bootWithSearch('?status=all');
  assert.equal(allEnv.elements['sc-filter-status'].value, '');
  assert.equal(allEnv.kpiBtns.find(b => b.id === 'kpi-all').classList.contains('is-active'), true);
  assert.equal(allEnv.kpiBtns.find(b => b.id === 'kpi-active').classList.contains('is-active'), false);
  const allParams = new URL('http://local' + allEnv.contentCalls[0]).searchParams;
  assert.equal(allParams.has('status'), false);
  assert.equal(allParams.get('sort'), 'updated_desc');

  // 7. Explicit URL query ?status=paused&sort=title_asc is respected, and invalid params fall back safely
  const customEnv = await bootWithSearch('?status=paused&sort=title_asc');
  assert.equal(customEnv.elements['sc-filter-status'].value, 'paused');
  assert.equal(customEnv.elements['sc-filter-sort'].value, 'title_asc');
  const customParams = new URL('http://local' + customEnv.contentCalls[0]).searchParams;
  assert.equal(customParams.get('status'), 'paused');
  assert.equal(customParams.get('sort'), 'title_asc');

  const invalidEnv = await bootWithSearch('?status=nonexistent&sort=drop_table');
  assert.equal(invalidEnv.elements['sc-filter-status'].value, 'active');
  assert.equal(invalidEnv.elements['sc-filter-sort'].value, 'updated_desc');
  const invalidParams = new URL('http://local' + invalidEnv.contentCalls[0]).searchParams;
  assert.equal(invalidParams.get('status'), 'active');
  assert.equal(invalidParams.get('sort'), 'updated_desc');

  // 8. Explicit URL query ?sort=updated_asc and ?sort=created_asc select real template options and forward to API
  const updatedAscEnv = await bootWithSearch('?sort=updated_asc');
  assert.equal(updatedAscEnv.elements['sc-filter-sort'].value, 'updated_asc');
  const updatedAscParams = new URL('http://local' + updatedAscEnv.contentCalls[0]).searchParams;
  assert.equal(updatedAscParams.get('status'), 'active');
  assert.equal(updatedAscParams.get('sort'), 'updated_asc');

  const createdAscEnv = await bootWithSearch('?sort=created_asc');
  assert.equal(createdAscEnv.elements['sc-filter-sort'].value, 'created_asc');
  const createdAscParams = new URL('http://local' + createdAscEnv.contentCalls[0]).searchParams;
  assert.equal(createdAscParams.get('status'), 'active');
  assert.equal(createdAscParams.get('sort'), 'created_asc');

  // Verify browser-like <select> constraint: assigning a value absent from template options clears value to ''
  createdAscEnv.elements['sc-filter-sort'].value = 'missing_template_option';
  assert.equal(createdAscEnv.elements['sc-filter-sort'].value, '');
});

test('Tab 2 adaptive rule templates Bento grid & rule sandbox removal regression', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Card order in #sc-panel-templates: .sc-quick-actions-card < .sc-auto-patrol-card < id="sc-templates-card" < MoviePilot 订阅导入
  const tplStart = tpl.indexOf('id="sc-panel-templates"');
  const popStart = tpl.indexOf('id="sc-panel-popular"');
  assert.ok(tplStart !== -1 && popStart > tplStart);
  const tab2Html = tpl.slice(tplStart, popStart);
  const quickIdx = tab2Html.indexOf('sc-quick-actions-card');
  const patrolIdx = tab2Html.indexOf('sc-auto-patrol-card');
  const templatesIdx = tab2Html.indexOf('id="sc-templates-card"');
  const mpImportIdx = tab2Html.indexOf('MoviePilot 订阅导入');
  assert.ok(quickIdx !== -1 && patrolIdx !== -1 && templatesIdx !== -1 && mpImportIdx !== -1, 'Expected all 4 cards in #sc-panel-templates');
  assert.ok(quickIdx < patrolIdx && patrolIdx < templatesIdx && templatesIdx < mpImportIdx, 'Tab 2 card order must be quick-actions < auto-patrol < sc-templates-card < MP import');
  assert.doesNotMatch(tab2Html, /sc-split-shell/, '#sc-panel-templates must not use .sc-split-shell');
  assert.doesNotMatch(tab2Html, /sc-rules-bento-grid/, '#sc-panel-templates must not use .sc-rules-bento-grid');
  assert.match(tab2Html, /class="sc-tpl-empty py-8 text-center sc-muted text-xs"/, 'Initial loading placeholder must include .sc-tpl-empty');

  // Keep .sc-split-shell / .sc-split-5-7 intact in Tab 5 (Selection Snapshots)
  const rhSnapStart = tpl.indexOf('id="sc-rh-snapshots-panel"');
  assert.ok(rhSnapStart !== -1);
  const rhSnapSlice = tpl.slice(rhSnapStart, rhSnapStart + 1500);
  assert.match(rhSnapSlice, /class="sc-split-shell"/);
  assert.match(rhSnapSlice, /class="sc-split-5-7"/);

  // 2. Header copy updated & zero sandbox leftovers in subscriptions.html and subscriptions.js
  assert.match(tpl, /内容追更订阅 · 规则模板与导入 · 榜单自动订阅 · PT 与多源资源站/);
  const forbidden = ['sc-sandbox-', '规则测试沙盒', '沙盒试跑', '规则沙盒与导入', 'data-sc-tpl-action="sandbox"'];
  for (const token of forbidden) {
    assert.equal(tpl.includes(token), false, `subscriptions.html must not contain ${token}`);
    assert.equal(js.includes(token), false, `subscriptions.js must not contain ${token}`);
  }
  assert.doesNotMatch(js, /\bparseSandboxLines\b|\brunRuleSandbox\b|sc-btn-sandbox-/);

  // 3. CSS adaptive Bento grid, full-span empty state, equal-height cards, footer auto margin, container query, and dead selector removal
  assert.doesNotMatch(css, /\.sc-rules-bento-grid\b/, 'dead .sc-rules-bento-grid selector must be removed');
  assert.match(css, /\.sc-templates-card\s*\{[^}]*container-type:\s*inline-size;[^}]*container-name:\s*sc-tpl-grid;/);
  assert.match(css, /\.sc-tpl-list\s*\{[^}]*display:\s*grid;[^}]*grid-template-columns:\s*repeat\(auto-fit,\s*minmax\(min\(100%,\s*340px\),\s*1fr\)\);[^}]*gap:\s*12px;[^}]*align-items:\s*stretch;/);
  assert.match(css, /\.sc-tpl-empty\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;/);
  assert.match(css, /\.sc-tpl-card,\s*\.sc-tpl-item\s*\{[^}]*height:\s*100%;/);
  assert.match(css, /\.sc-tpl-card-foot\s*\{[^}]*margin-top:\s*auto;[^}]*padding-top:\s*6px;/);
  const bfMatches = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `subscriptions.css must not contain active backdrop-filter: ${m[0]}`);
  }

  // 4. Runtime renderTemplatesList(): renders only Edit/Delete buttons for templates and .sc-tpl-empty for empty state
  let mockTemplates = [
    {
      id: 1,
      name: '默认高质量',
      is_default: true,
      media_type: 'all',
      description: '短描述',
      rule_config: { resolutions: ['2160p', '1080p'], allow_single_iso: true, block_disc_fragments: true },
    },
    {
      id: 2,
      name: '动漫轻量化模板',
      is_default: false,
      media_type: 'tv',
      description: '较长的模板描述用于验证两张卡片并排等高且底栏按钮保持水平齐平',
      rule_config: { resolutions: ['1080p'], allow_single_iso: false, block_disc_fragments: true },
    },
  ];
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-templates-count': makeElement('sc-templates-count'),
    'sc-templates-list': makeElement('sc-templates-list'),
    'sc-f-template-id': makeElement('sc-f-template-id'),
    'sc-batch-template-select': makeElement('sc-batch-template-select'),
    'sc-pop-movie-tpl': makeElement('sc-pop-movie-tpl'),
    'sc-pop-tv-tpl': makeElement('sc-pop-tv-tpl'),
    'sc-mp-target-template': makeElement('sc-mp-target-template'),
  };
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url.endsWith('/rule-templates')) {
        return { ok: true, json: async () => ({ status: 'success', data: mockTemplates }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(js, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const listHtml = elements['sc-templates-list'].innerHTML;
  assert.equal(elements['sc-templates-count'].textContent, '共 2 个');
  assert.equal((listHtml.match(/data-sc-tpl-action="edit"/g) || []).length, 2);
  assert.equal((listHtml.match(/data-sc-tpl-action="delete"/g) || []).length, 2);
  assert.doesNotMatch(listHtml, /data-sc-tpl-action="sandbox"|沙盒试跑/);

  mockTemplates = [];
  await ctx.SubscriptionCenter.loadTemplates();
  assert.equal(elements['sc-templates-count'].textContent, '共 0 个');
  assert.match(elements['sc-templates-list'].innerHTML, /class="sc-tpl-empty py-8 text-center sc-muted text-\[13px\]"/);
  assert.match(elements['sc-templates-list'].innerHTML, /暂无规则模板/);
});

test('External poster whitelist (Douban & Bangumi) & proxy URL routing in subscriptions.js', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-contents-grid': makeElement('sc-contents-grid'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
  };
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'loading',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch() {
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  assert.equal(typeof sc.normalizePosterPath, 'function');
  assert.equal(typeof sc.normalizeExternalPosterURL, 'function');
  assert.equal(typeof sc.posterProxyURL, 'function');

  // 1. Existing TMDB normalizePosterPath remains unchanged
  assert.equal(sc.normalizePosterPath('/AbCd_1234.JPG'), '/AbCd_1234.jpg');
  assert.equal(sc.normalizePosterPath('https://image.tmdb.org/t/p/w500/kyeqWdyUXW608qlYkRqosgbbJyK.jpg'), '/kyeqWdyUXW608qlYkRqosgbbJyK.jpg');
  assert.equal(sc.normalizePosterPath('https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg'), '');

  // 2. Valid Douban (img3/img9, .jpg/.webp, :443) and Bangumi (lain.bgm.tv https & http upgraded to https)
  const doubanJpg = 'https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg';
  const doubanWebp = 'https://img9.doubanio.com/view/photo/l/public/p2987654321.webp';
  const douban443 = 'https://IMG3.DOUBANIO.COM:443/view/photo/s_ratio_poster/public/p2912345678.JPG';
  const bgmJpg = 'https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg';
  const bgmPng = 'https://LAIN.BGM.TV:443/pic/cover/c/0a/ff/654321_xy.png';
  const bgmHttpJpg = 'http://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg';
  const bgmHttpPort80Png = 'http://LAIN.BGM.TV:80/pic/cover/c/0a/ff/654321_xy.png';

  assert.equal(sc.normalizeExternalPosterURL(doubanJpg), doubanJpg);
  assert.equal(sc.normalizeExternalPosterURL(doubanWebp), doubanWebp);
  assert.equal(sc.normalizeExternalPosterURL(douban443), 'https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.JPG');
  assert.equal(sc.normalizeExternalPosterURL(bgmJpg), bgmJpg);
  assert.equal(sc.normalizeExternalPosterURL(bgmPng), 'https://lain.bgm.tv/pic/cover/c/0a/ff/654321_xy.png');
  assert.equal(sc.normalizeExternalPosterURL(bgmHttpJpg), bgmJpg);
  assert.equal(sc.normalizeExternalPosterURL(bgmHttpPort80Png), 'https://lain.bgm.tv/pic/cover/c/0a/ff/654321_xy.png');

  // 3. Rejects malicious domains, non-Bangumi HTTP, mismatched ports, userinfo, query, fragment, traversal, double slash, backslash, percent-encoding
  const badExternal = [
    '',
    'http://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'http://lain.bgm.tv:443/pic/cover/l/8f/2a/123456_AbCdE.jpg',
    'http://lain.bgm.tv:8080/pic/cover/l/8f/2a/123456_AbCdE.jpg',
    'https://lain.bgm.tv:80/pic/cover/l/8f/2a/123456_AbCdE.jpg',
    'https://evil.example/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'https://img0.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'https://img10.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'https://img3.doubanio.com.evil.example/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'https://user:pass@img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.jpg?x=1',
    'https://lain.bgm.tv/pic/cover/l/8f/2a/123456_AbCdE.jpg#top',
    'https://img3.doubanio.com/view/photo/s_ratio_poster/public/../public/p2912345678.jpg',
    'https://img3.doubanio.com/view/photo//s_ratio_poster/public/p2912345678.jpg',
    'https://img3.doubanio.com/view/photo/s_ratio_poster/public\\p2912345678.jpg',
    'https://img3.doubanio.com:8443/view/photo/s_ratio_poster/public/p2912345678.jpg',
    'https://lain.bgm.tv:/pic/cover/l/8f/2a/123456_AbCdE.jpg',
    'https://img3.doubanio.com/view/photo/s_ratio_poster/public/%702912345678.jpg',
    'https://img3.doubanio.com/view/photo/s_ratio_poster/public/p2912345678.svg',
    'https://lain.bgm.tv/pic/cover/x/8f/2a/123456_AbCdE.jpg',
    'https://image.tmdb.org/t/p/w185/abcDEF1234.jpg',
  ];
  for (const bad of badExternal) {
    assert.equal(sc.normalizeExternalPosterURL(bad), '', `expected reject for ${bad}`);
  }

  // 4. posterProxyURL routes TMDB -> /api/proxy/tmdb_poster and Douban/Bangumi -> /api/proxy/external_poster
  assert.equal(
    sc.posterProxyURL('/abcDEF1234.jpg', 'w185'),
    '/api/proxy/tmdb_poster?path=%2FabcDEF1234.jpg&size=w185'
  );
  assert.equal(
    sc.posterProxyURL(doubanJpg, 'w185'),
    '/api/proxy/external_poster?url=' + encodeURIComponent(doubanJpg)
  );
  assert.equal(
    sc.posterProxyURL(bgmJpg, 'w185'),
    '/api/proxy/external_poster?url=' + encodeURIComponent(bgmJpg)
  );
  assert.equal(
    sc.posterProxyURL(bgmHttpJpg, 'w185'),
    '/api/proxy/external_poster?url=' + encodeURIComponent(bgmJpg)
  );
  assert.equal(
    sc.posterProxyURL(bgmHttpPort80Png, 'w185'),
    '/api/proxy/external_poster?url=' + encodeURIComponent('https://lain.bgm.tv/pic/cover/c/0a/ff/654321_xy.png')
  );
  assert.equal(sc.posterProxyURL('https://evil.example/a.jpg', 'w185'), '');

  // 5. renderContentsGrid & renderContentsTable emit external_poster proxy URLs for Douban/Bangumi and omit unsafe URLs
  sc.state.contents = [
    { id: 1, title: '夜店小子', media_type: 'movie', year: 2026, poster_path: doubanJpg, source_tag: 'popular', enabled: true, status: 'active' },
    { id: 2, title: '墨', media_type: 'tv', year: 2026, season: 1, poster_path: bgmJpg, source_tag: 'popular', enabled: true, status: 'active' },
    { id: 3, title: 'TMDB影片', media_type: 'movie', year: 2026, poster_path: '/tmdbPoster99.jpg', source_tag: 'manual', enabled: true, status: 'active' },
    { id: 4, title: '非法海报', media_type: 'movie', year: 2026, poster_path: 'http://evil.example/x.jpg', source_tag: 'manual', enabled: true, status: 'active' },
  ];
  sc.state.total = 4;
  sc.renderContentsGrid();
  sc.renderContentsTable();

  const gridHTML = elements['sc-contents-grid'].innerHTML;
  const tbodyHTML = elements['sc-contents-tbody'].innerHTML;
  assert.ok(gridHTML.includes('/api/proxy/external_poster?url=' + encodeURIComponent(doubanJpg)));
  assert.ok(gridHTML.includes('/api/proxy/external_poster?url=' + encodeURIComponent(bgmJpg)));
  assert.ok(gridHTML.includes('/api/proxy/tmdb_poster?path=%2FtmdbPoster99.jpg&amp;size=w185'));
  assert.equal(gridHTML.includes('evil.example'), false);

  assert.ok(tbodyHTML.includes('/api/proxy/external_poster?url=' + encodeURIComponent(doubanJpg)));
  assert.ok(tbodyHTML.includes('/api/proxy/external_poster?url=' + encodeURIComponent(bgmJpg)));
  assert.ok(tbodyHTML.includes('/api/proxy/tmdb_poster?path=%2FtmdbPoster99.jpg&amp;size=w185'));
  assert.equal(tbodyHTML.includes('evil.example'), false);
});

test('FBZ dynamic popular rankings: renders live charts without hardcoded defaults, filters/searches, instant toggle auto-enables scheduler with CSRF, and degrades gracefully', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const tplHtml = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const cssSource = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // 1. No hardcoded legacy popular chart copy or POPULAR_SOURCES_META remains
  assert.doesNotMatch(tplHtml, /支持 TMDB、豆瓣热门、Bangumi 放送表/);
  assert.match(tplHtml, /id="sc-pop-catalog-meta"/);
  assert.doesNotMatch(jsSource, /POPULAR_SOURCES_META/);

  // 2. Zero active backdrop-filter declarations in subscriptions.css
  const activeBackdrop = [...cssSource.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim())
    .filter(v => v.toLowerCase() !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must have zero active backdrop-filter');

  const ids = [
    'sc-pop-enabled', 'sc-pop-skip-lib', 'sc-pop-skip-exist',
    'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add',
    'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-pop-catalog-meta', 'sc-pop-filter-pills', 'sc-pop-chart-search',
    'sc-pop-sources-grid', 'sc-pop-runs-tbody', 'sc-btn-popular-sync-charts',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  const calls = [];
  const toasts = [];
  let fbzAvailable = true;

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=test-csrf-token-7788',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      calls.push({ url, method: (opts && opts.method) || 'GET', headers: (opts && opts.headers) || {}, body: opts && opts.body });
      if (url.includes('/popular/charts') && (!opts || !opts.method || opts.method === 'GET')) {
        if (!fbzAvailable) {
          return {
            ok: true,
            json: async () => ({
              status: 'success',
              data: {
                fbz_configured: true,
                fbz_available: false,
                fbz_error: '连接 FBZ 超时',
                limit_max: 100,
                charts: [],
                config: { enabled: false, cron_expr: '0 */6 * * *', interval_minutes: 360, max_add_per_run: 10, skip_in_library: true, skip_existing_subscription: true, sources: {} },
              },
            }),
          };
        }
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              fbz_configured: true,
              fbz_available: true,
              cached: false,
              fetched_at: '2026-12-29T10:00:00Z',
              limit_max: 100,
              charts: [
                {
                  chart_key: 'fbz_hot_movies',
                  name: '热门电影榜 <script>alert(1)</script>',
                  source_plugin: 'tmdb_plugin',
                  description: '本周热映电影',
                  kind: 'movie',
                  item_count: 50,
                  synced_at: '2026-12-29T09:30:00Z',
                  config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
                },
                {
                  chart_key: 'bangumi_today',
                  name: 'Bangumi 今日放送',
                  source_plugin: 'bangumi_plugin',
                  description: '每日新番',
                  kind: 'tv',
                  item_count: 24,
                  synced_at: '2026-12-29T09:30:00Z',
                  config: { enabled: false, min_rating: 7.5, min_year: 2024, max_items: 30 },
                },
                {
                  chart_key: 'fbz_all_mix',
                  name: '全站热播综合',
                  source_plugin: 'mix_plugin',
                  description: '影剧综合榜单',
                  kind: 'mixed',
                  item_count: 80,
                  synced_at: '2026-12-29T09:30:00Z',
                  config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
                },
              ],
              config: {
                enabled: false,
                cron_expr: '0 */6 * * *',
                interval_minutes: 360,
                max_add_per_run: 10,
                skip_in_library: true,
                skip_existing_subscription: true,
                sources: {},
              },
            },
          }),
        };
      }
      if (url.endsWith('/popular/charts/toggle')) {
        const parsed = JSON.parse(opts.body);
        const autoEnabled = parsed.enabled && parsed.auto_enable_scheduler;
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              chart_key: parsed.chart_key,
              auto_enabled_scheduler: Boolean(autoEnabled),
              source: {
                enabled: parsed.enabled,
                min_rating: parsed.min_rating || 0,
                min_year: parsed.min_year || 0,
                max_items: parsed.max_items || 20,
              },
              config: {
                enabled: parsed.enabled ? true : true,
                cron_expr: '0 */6 * * *',
                interval_minutes: 360,
                max_add_per_run: 10,
                skip_in_library: true,
                skip_existing_subscription: true,
                sources: {
                  [parsed.chart_key]: {
                    enabled: parsed.enabled,
                    min_rating: parsed.min_rating || 0,
                    min_year: parsed.min_year || 0,
                    max_items: parsed.max_items || 20,
                  },
                },
              },
            },
          }),
        };
      }
      if (url.endsWith('/popular/config') && opts && opts.method === 'PUT') {
        const parsed = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: parsed }) };
      }
      if (url.includes('/popular/runs')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;

  // Poster proxy must map FBZ relative primary paths without leaking api_key
  assert.equal(sc.posterProxyURL('/Items/abc-123/Images/Primary?api_key=secret', 'w185'), '/api/proxy/image/abc-123/primary');
  assert.equal(sc.posterProxyURL('/api/proxy/image/abc-123/primary', 'w185'), '/api/proxy/image/abc-123/primary');

  // Load dynamic FBZ charts: defaults to 'enabled' filter with guided empty state when 0 enabled
  await sc.loadPopularTab(false);
  assert.equal(sc.state.popularFilter, 'enabled');
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /暂未开启自动订阅榜单/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /浏览全部榜单 \(3\)/);

  // Switch to 'all' to verify all dynamic FBZ charts (0 exposed number inputs by default; gear expands inline drawer with max="100")
  sc.setPopularFilter('all');
  const gridHTML = elements['sc-pop-sources-grid'].innerHTML;
  assert.match(gridHTML, /data-sc-source-card="fbz_hot_movies"/);
  assert.match(gridHTML, /data-sc-source-card="bangumi_today"/);
  assert.doesNotMatch(gridHTML, /<input[^>]+type="number"/, 'popular chart cards must hide threshold inputs by default');
  sc.togglePopularChartParams('bangumi_today');
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /max="100"/);
  sc.togglePopularChartParams('bangumi_today');
  assert.doesNotMatch(gridHTML, /<script>/, 'chart names must be XSS-escaped');
  assert.match(gridHTML, /&lt;script&gt;/);
  assert.doesNotMatch(gridHTML, /tmdb_trending_movie/, 'legacy hardcoded default charts must not appear');

  // Filter & search
  sc.setPopularFilter('tv');
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /bangumi_today/);
  assert.doesNotMatch(elements['sc-pop-sources-grid'].innerHTML, /fbz_hot_movies/);
  sc.setPopularFilter('all');
  sc.setPopularSearch('综合');
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /fbz_all_mix/);
  assert.doesNotMatch(elements['sc-pop-sources-grid'].innerHTML, /bangumi_today/);
  sc.setPopularSearch('');

  // Turning ON a chart switch persists immediately with X-CSRF-Token and auto-enables #sc-pop-enabled
  const mockSwitch = { checked: true, disabled: false };
  await sc.togglePopularChart('bangumi_today', true, mockSwitch);
  const toggleCall = calls.find(c => c.url.endsWith('/popular/charts/toggle') && c.method === 'POST');
  assert.ok(toggleCall, 'togglePopularChart must POST /popular/charts/toggle');
  assert.equal(toggleCall.headers['X-CSRF-Token'], 'test-csrf-token-7788', 'write request must include X-CSRF-Token');
  assert.equal(elements['sc-pop-enabled'].checked, true, 'enabling first chart must sync #sc-pop-enabled to checked');
  assert.ok(toasts.some(t => t.type === 'success' && String(t.msg).includes('并已自动启用定时订阅')));

  // Turning OFF a chart switch persists immediately with clear toast
  await sc.togglePopularChart('bangumi_today', false, mockSwitch);
  assert.ok(toasts.some(t => t.type === 'info' && String(t.msg).includes('已关闭')));

  // Turning OFF top #sc-pop-enabled persists via PUT /popular/config with X-CSRF-Token
  elements['sc-pop-enabled'].checked = false;
  await sc.togglePopularGlobalEnabled(false, elements['sc-pop-enabled']);
  const putCall = calls.find(c => c.url.endsWith('/popular/config') && c.method === 'PUT');
  assert.ok(putCall && putCall.headers['X-CSRF-Token'] === 'test-csrf-token-7788');

  // FBZ unavailable degrades gracefully with retry button and NO fallback to hardcoded default charts
  fbzAvailable = false;
  await sc.loadPopularTab(true);
  const degradedHTML = elements['sc-pop-sources-grid'].innerHTML;
  assert.match(degradedHTML, /连接 FBZ 超时/);
  assert.match(degradedHTML, /data-sc-pop-retry-charts/);
  assert.doesNotMatch(degradedHTML, /tmdb_trending_movie/);
});

test('PR #94 P1 regression: concurrent togglePopularChart out-of-order responses and in-flight rerender checkbox recovery', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-pop-enabled', 'sc-pop-skip-lib', 'sc-pop-skip-exist',
    'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add',
    'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-pop-catalog-meta', 'sc-pop-filter-pills', 'sc-pop-chart-search',
    'sc-pop-sources-grid', 'sc-pop-runs-tbody', 'sc-btn-popular-sync-charts',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  // Track active card/checkbox nodes rebuilt whenever sc-pop-sources-grid.innerHTML is updated.
  let activeCards = [];
  let activeCheckboxes = [];
  const gridEl = elements['sc-pop-sources-grid'];
  let rawGridHTML = '';
  Object.defineProperty(gridEl, 'innerHTML', {
    get() { return rawGridHTML; },
    set(html) {
      rawGridHTML = String(html || '');
      activeCards = [];
      activeCheckboxes = [];
      const cardRe = /<div class="sc-source-card" data-sc-source-card="([^"]+)">([\s\S]*?)<\/div><\/div>/g;
      let m;
      while ((m = cardRe.exec(rawGridHTML)) !== null) {
        const key = m[1];
        const body = m[2];
        const inputMatch = body.match(/<input type="checkbox" data-sc-src-field="enabled"[^>]*>/);
        const inputTag = inputMatch ? inputMatch[0] : '';
        const cb = {
          checked: /\bchecked\b/.test(inputTag),
          disabled: /\bdisabled\b/.test(inputTag),
          getAttribute(attr) { return attr === 'data-sc-chart-key' ? key : ''; },
        };
        activeCheckboxes.push(cb);
        activeCards.push({
          getAttribute(attr) { return attr === 'data-sc-source-card' ? key : ''; },
          querySelector(sel) {
            if (sel === '[data-sc-src-field="enabled"]') return cb;
            return null;
          },
        });
      }
    },
  });

  const pendingToggles = new Map();
  const makeDeferred = () => {
    let resolve, reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  };

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=test-csrf-token',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-source-card]') return activeCards;
        if (sel === '[data-sc-source-card] input[data-sc-src-field="enabled"]') return activeCheckboxes;
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      if (url.endsWith('/popular/charts/toggle')) {
        const parsed = JSON.parse(opts.body);
        const d = makeDeferred();
        pendingToggles.set(parsed.chart_key, { deferred: d, parsed });
        return d.promise;
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.state.popularCatalog = { fbz_configured: true, fbz_available: true, limit_max: 100 };
  sc.state.popularCharts = [
    { chart_key: 'chart_a', name: '榜单 A', kind: 'movie', item_count: 20, config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 } },
    { chart_key: 'chart_b', name: '榜单 B', kind: 'tv', item_count: 20, config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 } },
    { chart_key: 'chart_c', name: '榜单 C', kind: 'mixed', item_count: 20, config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 } },
  ];
  sc.state.popularConfig = {
    enabled: false,
    cron_expr: '0 */6 * * *',
    interval_minutes: 360,
    max_add_per_run: 10,
    skip_in_library: true,
    skip_existing_subscription: true,
    sources: {},
  };
  sc.state.popularFilter = 'all';
  sc.renderPopularConfig();

  // 1. Concurrent toggles: chart_b resolves first, chart_a resolves later with a stale config snapshot lacking chart_b.
  const cbA1 = activeCheckboxes.find(c => c.getAttribute('data-sc-chart-key') === 'chart_a');
  const cbB1 = activeCheckboxes.find(c => c.getAttribute('data-sc-chart-key') === 'chart_b');
  cbA1.checked = true;
  cbB1.checked = true;
  const pA = sc.togglePopularChart('chart_a', true, cbA1);
  const pB = sc.togglePopularChart('chart_b', true, cbB1);

  assert.ok(pendingToggles.has('chart_a') && pendingToggles.has('chart_b'));

  // Trigger in-flight rerender producing brand-new checkbox DOM instances (initially disabled: true).
  sc.renderPopularChartsGrid();
  const cbA2 = activeCheckboxes.find(c => c.getAttribute('data-sc-chart-key') === 'chart_a');
  const cbB2 = activeCheckboxes.find(c => c.getAttribute('data-sc-chart-key') === 'chart_b');
  assert.notEqual(cbA2, cbA1, 'rerender must produce a new checkbox instance for chart_a');
  assert.equal(cbA2.disabled, true, 'in-flight rerendered checkbox for chart_a must start disabled');
  assert.equal(cbB2.disabled, true, 'in-flight rerendered checkbox for chart_b must start disabled');

  // Resolve chart_b FIRST
  pendingToggles.get('chart_b').deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        chart_key: 'chart_b',
        auto_enabled_scheduler: true,
        source: { enabled: true, min_rating: 0, min_year: 0, max_items: 20 },
        config: {
          enabled: true,
          sources: { chart_b: { enabled: true, min_rating: 0, min_year: 0, max_items: 20 } },
        },
      },
    }),
  });
  await pB;

  // Resolve chart_a SECOND with stale config snapshot that does NOT contain chart_b
  pendingToggles.get('chart_a').deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        chart_key: 'chart_a',
        auto_enabled_scheduler: true,
        source: { enabled: true, min_rating: 0, min_year: 0, max_items: 20 },
        config: {
          enabled: false,
          sources: { chart_a: { enabled: true, min_rating: 0, min_year: 0, max_items: 20 } },
        },
      },
    }),
  });
  await pA;

  // Both chart_a and chart_b must remain enabled in state AND collectPopularConfig(),
  // and rerendered checkboxes must be unlocked (disabled === false) and checked === true.
  assert.equal(sc.state.popularConfig.sources.chart_a.enabled, true);
  assert.equal(sc.state.popularConfig.sources.chart_b.enabled, true);
  assert.equal(sc.state.popularConfig.enabled, true, 'stale response must not regress top-level enabled');
  assert.equal(cbA2.disabled, false, 'rerendered chart_a checkbox must be re-enabled on settle');
  assert.equal(cbA2.checked, true, 'rerendered chart_a checkbox must be checked on success');
  assert.equal(cbB2.disabled, false, 'rerendered chart_b checkbox must be re-enabled on settle');
  assert.equal(cbB2.checked, true, 'rerendered chart_b checkbox must be checked on success');

  const collected = sc.collectPopularConfig();
  assert.equal(collected.sources.chart_a.enabled, true);
  assert.equal(collected.sources.chart_b.enabled, true);

  // 2. Failure path with in-flight rerender: new checkbox must roll back to checked === false and disabled === false.
  const cbC1 = activeCheckboxes.find(c => c.getAttribute('data-sc-chart-key') === 'chart_c');
  cbC1.checked = true;
  const pC = sc.togglePopularChart('chart_c', true, cbC1);
  sc.renderPopularChartsGrid();
  const cbC2 = activeCheckboxes.find(c => c.getAttribute('data-sc-chart-key') === 'chart_c');
  assert.equal(cbC2.disabled, true);

  pendingToggles.get('chart_c').deferred.resolve({
    ok: false,
    status: 500,
    json: async () => ({ status: 'error', message: '服务器保存失败' }),
  });
  await pC;

  assert.equal(cbC2.disabled, false, 'rerendered chart_c checkbox must be re-enabled on failure');
  assert.equal(cbC2.checked, false, 'rerendered chart_c checkbox must roll back to unchecked on failure');
  assert.equal(cbC1.disabled, false);
  assert.equal(cbC1.checked, false);
});

test('MoviePilot-style PT Site Card Wall: card anatomy, icon fallback, traffic formatting & log-scale math, proxy quick toggle, filter/sort, sync popover, and detail/edit modal', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const cssSource = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // 1. Static CSS audit: ZERO active non-none backdrop-filter & container-query 5/4/3/2/1 columns
  const bfMatches = [...cssSource.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `subscriptions.css must not use active backdrop-filter: ${m[0]}`);
  }
  assert.match(cssSource, /@container\s+pt-wall\s*\(min-width:\s*1380px\)/);
  assert.match(cssSource, /@container\s+pt-wall\s*\(min-width:\s*1080px\)/);
  assert.match(cssSource, /@container\s+pt-wall\s*\(min-width:\s*780px\)/);
  assert.match(cssSource, /@container\s+pt-wall\s*\(min-width:\s*520px\)/);
  assert.match(tpl, /id="sc-pt-sites-grid"/);
  assert.match(tpl, /id="sc-pt-site-stats-banner"/);
  assert.match(tpl, /id="sc-pt-sync-include-inactive"/);

  const ids = [
    'sc-root', 'sc-pt-sites-grid', 'sc-pt-sites-summary', 'sc-pt-sites-search', 'sc-pt-sites-sort',
    'sc-pt-mp-sync-popover', 'sc-btn-pt-sync-mp-toggle', 'sc-pt-sync-include-inactive', 'sc-pt-sync-force-icons',
    'sc-btn-pt-sync-mp-now', 'sc-btn-pt-refresh-sites',
    'sc-pt-site-modal', 'sc-pt-site-modal-title', 'sc-pt-site-stats-banner', 'sc-pt-site-modal-edit-actions',
    'sc-btn-pt-modal-toggle', 'sc-btn-pt-modal-refresh', 'sc-btn-pt-modal-test', 'sc-btn-pt-modal-delete',
    'sc-pt-f-id', 'sc-pt-f-name', 'sc-pt-f-adapter', 'sc-pt-f-site-url', 'sc-pt-f-domain',
    'sc-pt-f-rss-url', 'sc-pt-f-cookie', 'sc-pt-f-api-key',
    'sc-pt-f-rss-hint', 'sc-pt-f-cookie-hint', 'sc-pt-f-apikey-hint',
    'sc-pt-f-ua', 'sc-pt-f-priority', 'sc-pt-f-enabled', 'sc-pt-f-rss-enabled',
    'sc-pt-f-search-enabled', 'sc-pt-f-proxy-enabled',
    'sc-pt-search-site-chips', 'sc-pt-site-selected-count', 'sc-pt-search-site-select',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-pt-site-modal'].classList.add('hidden');
  elements['sc-pt-mp-sync-popover'].classList.add('hidden');
  elements['sc-pt-sync-include-inactive'].checked = true;
  elements['sc-pt-sync-force-icons'].checked = false;

  const sitesData = [
    {
      id: 1,
      name: '观众',
      domain: 'audiences.me',
      site_url: 'https://audiences.me',
      adapter_type: 'nexusphp',
      has_rss_url: true,
      has_cookie: true,
      has_api_key: false,
      rss_url_masked: 'https://audiences.me/rss.php?passkey=****',
      cookie_masked: 'c_****99',
      proxy_enabled: true,
      rss_enabled: true,
      search_enabled: true,
      priority: 1,
      enabled: true,
      has_icon: true,
      icon_url: '/api/subscription-center/pt/sites/1/icon?v=abcdef123456',
      last_rss_status: 'ok',
      last_rss_count: 15,
      stats: {
        has_data: true,
        upload_bytes: 74876750000000,   // ~68.10 TB
        download_bytes: 712910000000,   // ~663.95 GB
        ratio: 105.03,
        ratio_infinite: false,
        bonus: 123456,
        seeding: 210,
        seeding_size_bytes: 8796093022208,
        message_unread: 2,
        username: 'fufu',
        user_level: 'Nexus Master',
        updated_at_remote: '2026-12-29 10:00:00',
        synced_at: '2026-12-29T10:00:00Z',
      },
    },
    {
      id: 2,
      name: '家园',
      domain: 'hdhome.org',
      site_url: 'https://hdhome.org',
      adapter_type: 'nexusphp',
      has_rss_url: false,
      has_cookie: true,
      has_api_key: false,
      proxy_enabled: false,
      rss_enabled: false,
      search_enabled: true,
      priority: 5,
      enabled: false,
      has_icon: false,
      icon_url: '',
      stats: {
        has_data: true,
        upload_bytes: 5134719000000,    // ~4.67 TB
        download_bytes: 2100000000000,  // ~1.91 TB
        ratio: 2.44,
        ratio_infinite: false,
        bonus: 8000,
        seeding: 18,
        seeding_size_bytes: 536870912000,
        message_unread: 0,
      },
    },
    {
      id: 3,
      name: '听听歌',
      domain: 'totheglory.im',
      site_url: 'https://totheglory.im',
      adapter_type: 'nexusphp',
      proxy_enabled: false,
      rss_enabled: true,
      search_enabled: true,
      priority: 2,
      enabled: true,
      has_icon: false,
      icon_url: '',
      stats: {
        has_data: false,
        upload_bytes: 0,
        download_bytes: 0,
        ratio: 0,
      },
    },
  ];

  const requests = [];
  const confirms = [];
  const toasts = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    async showConfirm(opts) { confirms.push(opts); return true; },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      requests.push({ url, method, body });
      if (url.endsWith('/pt/sites') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: sitesData,
            summary: {
              total_sites: 3,
              enabled_sites: 2,
              disabled_sites: 1,
              proxy_sites: 1,
              total_upload_bytes: 80011469000000,
              total_download_bytes: 2812910000000,
              total_seeding: 228,
              total_seeding_size_bytes: 9332963934208,
            },
          }),
        };
      }
      if (url.endsWith('/pt/sites/1') && method === 'PUT') {
        const updated = Object.assign({}, sitesData[0], body);
        return { ok: true, json: async () => ({ status: 'success', data: updated }) };
      }
      if (url.endsWith('/pt/sites/2') && method === 'DELETE') {
        return { ok: true, json: async () => ({ status: 'success' }) };
      }
      if (url.endsWith('/pt/import-mp-sites') && method === 'POST') {
        return { ok: true, json: async () => ({ status: 'success', data: { added: 1, updated: 2, stats_synced: 3, icons_synced: 2 } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;

  // 2. Traffic formatting & log-scale bar math
  assert.equal(sc.formatPTTrafficBytes(0), '0.00 B');
  assert.equal(sc.formatPTTrafficBytes(712910000000), '663.95 GB');
  assert.equal(sc.formatPTTrafficBytes(74876750000000), '68.10 TB');
  assert.equal(sc.computePTTrafficBarPct(0, 74876750000000), 0);
  const pctTB = sc.computePTTrafficBarPct(74876750000000, 74876750000000);
  const pctGB = sc.computePTTrafficBarPct(712910000000, 74876750000000);
  assert.equal(pctTB, 100);
  assert.ok(pctGB >= 50 && pctGB < 95, `expected readable log-scaled GB bar width, got ${pctGB}`);

  // 3. Load PT sites -> summary pills & card wall anatomy
  await sc.loadPTSites();
  assert.match(elements['sc-pt-sites-summary'].innerHTML, /2 \/ 3 启用/);
  assert.match(elements['sc-pt-sites-summary'].innerHTML, /做种 228/);
  const gridHTML = elements['sc-pt-sites-grid'].innerHTML;
  assert.match(gridHTML, /data-sc-pt-card-id="1"/);
  assert.match(gridHTML, /\/api\/subscription-center\/pt\/sites\/1\/icon\?v=abcdef123456/);
  assert.match(gridHTML, /onerror="this\.onerror=null;this\.remove\(\)"/);
  assert.match(gridHTML, /pt-mp-unread-badge[^>]*>2</);
  assert.match(gridHTML, /pt-mp-card is-disabled" data-sc-pt-card-id="2"/);
  assert.match(gridHTML, /0\.00 B/);
  assert.match(gridHTML, /68\.10 TB/);

  // 4. Filter & sort behavior
  sc.setPTSitesFilter('proxy');
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /audiences\.me/);
  assert.doesNotMatch(elements['sc-pt-sites-grid'].innerHTML, /hdhome\.org/);

  sc.setPTSitesFilter('disabled');
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /hdhome\.org/);
  assert.doesNotMatch(elements['sc-pt-sites-grid'].innerHTML, /audiences\.me/);

  sc.setPTSitesFilter('all');
  sc.setPTSitesSearch('totheglory');
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /听听歌/);
  assert.doesNotMatch(elements['sc-pt-sites-grid'].innerHTML, /audiences\.me/);

  sc.setPTSitesSearch('');
  sc.setPTSitesSort('download');
  const sortedByDownload = sc.filterAndSortPTSites(sc.state.ptSites, { sort: 'download' });
  assert.equal(sortedByDownload[0].id, 2, 'highest download site (1.91 TB) must sort first');
  assert.equal(sortedByDownload[1].id, 1);

  // 5. Proxy quick toggle sends ONLY { proxy_enabled }, never opens modal, unlocks button, and supports consecutive toggles
  await sc.togglePTSiteProxy(sc.state.ptSites[0]);
  const proxyPutsAfterFirst = requests.filter(r => r.url.endsWith('/pt/sites/1') && r.method === 'PUT');
  assert.equal(proxyPutsAfterFirst.length, 1, 'expected first PUT /pt/sites/1 on proxy quick toggle');
  assert.deepEqual(proxyPutsAfterFirst[0].body, { proxy_enabled: false });
  assert.equal(elements['sc-pt-site-modal'].classList.contains('hidden'), true, 'proxy toggle must not open modal');
  const firstProxyBtnMatch = elements['sc-pt-sites-grid'].innerHTML.match(/<button[^>]*data-sc-pt-proxy-toggle="1"[^>]*>/);
  assert.ok(firstProxyBtnMatch, 'expected rerendered proxy toggle button for site 1');
  assert.equal(firstProxyBtnMatch[0].includes(' disabled'), false, 'rerendered proxy toggle button must not remain disabled');

  await sc.togglePTSiteProxy(sc.state.ptSites[0]);
  const proxyPutsAfterSecond = requests.filter(r => r.url.endsWith('/pt/sites/1') && r.method === 'PUT');
  assert.equal(proxyPutsAfterSecond.length, 2, 'expected second consecutive PUT /pt/sites/1');
  assert.deepEqual(proxyPutsAfterSecond[1].body, { proxy_enabled: true });
  assert.equal(sc.state.ptSites[0].proxy_enabled, true);
  const secondProxyBtnMatch = elements['sc-pt-sites-grid'].innerHTML.match(/<button[^>]*data-sc-pt-proxy-toggle="1"[^>]*>/);
  assert.ok(secondProxyBtnMatch, 'expected rerendered proxy toggle button after second toggle');
  assert.equal(secondProxyBtnMatch[0].includes(' disabled'), false, 'proxy toggle button must not remain disabled after second toggle');

  // 6. MP sync popover passes include_inactive, sync_stats=true, sync_icons=true
  await sc.syncMPFromPopover();
  const syncPost = requests.find(r => r.url.endsWith('/pt/import-mp-sites') && r.method === 'POST');
  assert.ok(syncPost, 'expected POST /pt/import-mp-sites');
  assert.equal(syncPost.body.include_inactive, true);
  assert.equal(syncPost.body.sync_stats, true);
  assert.equal(syncPost.body.sync_icons, true);

  // 7. Card click opens Detail/Edit modal with stats banner, blank secret inputs, and delete via showConfirm
  sc.openPTSiteModal(sc.state.ptSites[1]);
  assert.equal(elements['sc-pt-site-modal'].classList.contains('hidden'), false);
  assert.equal(elements['sc-pt-site-stats-banner'].classList.contains('hidden'), false);
  assert.match(elements['sc-pt-site-stats-banner'].innerHTML, /4\.67 TB/);
  assert.equal(elements['sc-pt-f-cookie'].value, '');
  await sc.deletePTSite(sc.state.ptSites[1], true);
  assert.equal(confirms.length, 1, 'delete must go through window.showConfirm');
  assert.ok(requests.some(r => r.url.endsWith('/pt/sites/2') && r.method === 'DELETE'));
});

test('PR #97 regression: popover outside click closes over filter/card controls, closeModal clears editingPTSite, syncPTSnapshot refreshes sites, and proxy toggle failure restores live button', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-root', 'sc-pt-sites-grid', 'sc-pt-sites-summary', 'sc-pt-sites-search', 'sc-pt-sites-sort',
    'sc-pt-mp-sync-popover', 'sc-btn-pt-sync-mp-toggle',
    'sc-pt-site-modal', 'sc-pt-site-modal-title', 'sc-pt-site-stats-banner', 'sc-pt-site-modal-edit-actions',
    'sc-btn-pt-modal-toggle', 'sc-btn-pt-modal-refresh', 'sc-btn-pt-modal-test', 'sc-btn-pt-modal-delete',
    'sc-pt-f-id', 'sc-pt-f-name', 'sc-pt-f-adapter', 'sc-pt-f-site-url', 'sc-pt-f-domain',
    'sc-pt-f-rss-url', 'sc-pt-f-cookie', 'sc-pt-f-api-key',
    'sc-pt-f-rss-hint', 'sc-pt-f-cookie-hint', 'sc-pt-f-apikey-hint',
    'sc-pt-f-ua', 'sc-pt-f-priority', 'sc-pt-f-enabled', 'sc-pt-f-rss-enabled',
    'sc-pt-f-search-enabled', 'sc-pt-f-proxy-enabled',
    'sc-pt-search-site-chips', 'sc-pt-site-selected-count', 'sc-pt-search-site-select',
    'sc-pt-snap-base-url', 'sc-pt-snap-token', 'sc-pt-snapshot-meta', 'sc-pt-snapshot-tbody',
  ];
  const elements = {};
  ids.forEach(id => {
    const el = makeElement(id);
    const attrs = new Map();
    el.setAttribute = (k, v) => { attrs.set(k, String(v)); };
    el.getAttribute = k => (attrs.has(k) ? attrs.get(k) : '');
    el.hasAttribute = k => attrs.has(k);
    elements[id] = el;
  });
  elements['sc-pt-site-modal'].classList.add('hidden');
  elements['sc-pt-mp-sync-popover'].classList.add('hidden');

  const liveProxyBtn = { disabled: true };
  elements['sc-pt-sites-grid'].querySelector = sel => (sel === '[data-sc-pt-proxy-toggle="1"]' ? liveProxyBtn : null);

  const docListeners = {};
  const requests = [];
  let failNextProxyPut = false;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener(type, fn) {
        if (!docListeners[type]) docListeners[type] = [];
        docListeners[type].push(fn);
      },
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      requests.push({ url, method, body: opts && opts.body ? JSON.parse(opts.body) : null });
      if (url.endsWith('/pt/sites') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              id: 1,
              name: '观众',
              domain: 'audiences.me',
              site_url: 'https://audiences.me',
              adapter_type: 'nexusphp',
              proxy_enabled: true,
              enabled: true,
              rss_enabled: true,
              search_enabled: true,
              priority: 1,
              stats: { has_data: true, upload_bytes: 1024, download_bytes: 512, ratio: 2.0 },
            }],
          }),
        };
      }
      if (url.endsWith('/pt/sites/1') && method === 'PUT' && failNextProxyPut) {
        failNextProxyPut = false;
        return { ok: false, status: 500, json: async () => ({ status: 'error', message: 'save failed' }) };
      }
      if (url.endsWith('/pt/mp-snapshot/sync') && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { synced_at: '2026-12-29T12:00:00Z', total: 1, items: [] },
          }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  await sc.loadPTSites();
  assert.ok(Array.isArray(docListeners.click) && docListeners.click.length > 0, 'document click listener must be registered');

  const dispatchDocClick = target => {
    for (const fn of docListeners.click) fn({ target });
  };

  // 1. Popover open -> clicking external filter chip closes popover AND still applies filter
  elements['sc-pt-mp-sync-popover'].classList.remove('hidden');
  elements['sc-btn-pt-sync-mp-toggle'].setAttribute('aria-expanded', 'true');
  const filterChip = {
    getAttribute(attr) { return attr === 'data-sc-pt-site-filter' ? 'proxy' : ''; },
    closest(sel) { return sel === '[data-sc-pt-site-filter]' ? this : null; },
  };
  dispatchDocClick(filterChip);
  assert.equal(elements['sc-pt-mp-sync-popover'].classList.contains('hidden'), true, 'clicking filter chip must hide sync popover');
  assert.equal(elements['sc-btn-pt-sync-mp-toggle'].getAttribute('aria-expanded'), 'false', 'aria-expanded must reset to false');
  assert.equal(sc.state.ptSitesFilter, 'proxy', 'filter chip click must still take effect');

  // 2. Popover open -> clicking external site card closes popover AND still opens site modal
  elements['sc-pt-mp-sync-popover'].classList.remove('hidden');
  elements['sc-btn-pt-sync-mp-toggle'].setAttribute('aria-expanded', 'true');
  const cardEl = {
    getAttribute(attr) { return attr === 'data-sc-pt-card-id' ? '1' : ''; },
    closest(sel) { return sel === '[data-sc-pt-card-id]' ? this : null; },
  };
  dispatchDocClick(cardEl);
  assert.equal(elements['sc-pt-mp-sync-popover'].classList.contains('hidden'), true, 'clicking site card must hide sync popover');
  assert.equal(elements['sc-btn-pt-sync-mp-toggle'].getAttribute('aria-expanded'), 'false');
  assert.equal(elements['sc-pt-site-modal'].classList.contains('hidden'), false, 'site card click must still open detail modal');
  assert.ok(sc.state.editingPTSite && sc.state.editingPTSite.id === 1);

  // 3. closeModal('sc-pt-site-modal') clears state.editingPTSite
  sc.closeModal('sc-pt-site-modal');
  assert.equal(elements['sc-pt-site-modal'].classList.contains('hidden'), true);
  assert.equal(sc.state.editingPTSite, null, 'closing sc-pt-site-modal must reset state.editingPTSite to null');

  // 4. syncPTSnapshot() triggers GET /pt/sites after POST /pt/mp-snapshot/sync
  const sitesGetBefore = requests.filter(r => r.url.endsWith('/pt/sites') && r.method === 'GET').length;
  await sc.syncPTSnapshot();
  assert.ok(requests.some(r => r.url.endsWith('/pt/mp-snapshot/sync') && r.method === 'POST'));
  const sitesGetAfter = requests.filter(r => r.url.endsWith('/pt/sites') && r.method === 'GET').length;
  assert.equal(sitesGetAfter, sitesGetBefore + 1, 'syncPTSnapshot must refresh PT sites via GET /pt/sites');

  // 5. Failed proxy toggle restores both detached btnEl and live DOM button inside #sc-pt-sites-grid
  failNextProxyPut = true;
  const detachedBtn = { disabled: false };
  liveProxyBtn.disabled = true;
  await sc.togglePTSiteProxy(sc.state.ptSites[0], detachedBtn);
  assert.equal(detachedBtn.disabled, false, 'original button must be re-enabled on failure');
  assert.equal(liveProxyBtn.disabled, false, 'live DOM button in #sc-pt-sites-grid must be re-enabled on failure');
});

test('Wash strategy Bento card, wash_pending quick actions, CSS completeness & zero active backdrop-filter', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. Template markup checks inside Tab 1 (#sc-panel-contents)
  const contentsStart = tpl.indexOf('id="sc-panel-contents"');
  const templatesStart = tpl.indexOf('id="sc-panel-templates"');
  const contentsPanel = tpl.slice(contentsStart, templatesStart);
  for (const id of [
    'sc-wash-card', 'sc-wash-toggle-btn', 'sc-wash-body', 'sc-wash-target-quality',
    'sc-wash-enabled', 'sc-wash-save-btn', 'sc-wash-run-btn', 'sc-wash-result-banner',
  ]) {
    assert.ok(contentsPanel.includes(`id="${id}"`), `#sc-panel-contents must contain #${id}`);
  }
  for (const removedId of ['sc-wash-interval', 'sc-wash-max-per-run', 'sc-wash-dryrun-btn']) {
    assert.equal(contentsPanel.includes(`id="${removedId}"`), false, `#sc-panel-contents must remove simplified field #${removedId}`);
  }
  for (const src of ['cloud', 'pt', 'cloud_first', 'pt_first']) {
    assert.ok(contentsPanel.includes(`data-sc-wash-source="${src}"`), `wash card must include source option ${src}`);
  }
  for (const tq of ['4k', '4k_remux', '1080p_remux', 'any_higher']) {
    assert.ok(contentsPanel.includes(`value="${tq}"`), `wash card must include target_quality option ${tq}`);
  }

  // 2. CSS audit: ZERO active non-none backdrop-filter & all new sc-wash-* / sc-poster-wash-* classes defined
  const bfMatches = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `subscriptions.css must not use active backdrop-filter: ${m[0]}`);
  }
  for (const cls of [
    'sc-card-icon--violet', 'sc-wash-card', 'sc-wash-head', 'sc-wash-summary-pills',
    'sc-wash-toggle-btn', 'sc-wash-toggle-chevron', 'sc-wash-body', 'sc-wash-row',
    'sc-wash-field-block', 'sc-wash-seg', 'sc-wash-seg-btn', 'sc-wash-controls-row',
    'sc-wash-switch', 'sc-wash-switch-copy', 'sc-wash-num-field', 'sc-wash-actions',
    'sc-wash-result-banner', 'sc-poster-wash-actions', 'sc-poster-wash-btn',
    'sc-poster-wash-btn--primary', 'sc-poster-wash-btn--done',
  ]) {
    assert.ok(css.includes('.' + cls), `subscriptions.css must define .${cls}`);
  }

  // 3. Runtime lifecycle: loadWashConfig, switch source, save PUT /wash/config, wash_pending auto-expand, card wash-now & mark-completed
  const elements = {};
  const makeEl = (id, init = {}) => {
    const classes = new Set(init.classes || []);
    const attrs = Object.assign({}, init.attrs || {});
    const listeners = {};
    const el = {
      id,
      value: init.value != null ? init.value : '',
      checked: Boolean(init.checked),
      disabled: false,
      textContent: '',
      innerHTML: '',
      classList: {
        add: (...c) => c.forEach(x => classes.add(x)),
        remove: (...c) => c.forEach(x => classes.delete(x)),
        toggle: (c, force) => {
          if (force === undefined) {
            if (classes.has(c)) classes.delete(c);
            else classes.add(c);
          } else if (force) classes.add(c);
          else classes.delete(c);
        },
        contains: c => classes.has(c),
      },
      getAttribute: k => (k in attrs ? attrs[k] : null),
      setAttribute: (k, v) => { attrs[k] = String(v); },
      addEventListener: (ev, fn) => { (listeners[ev] = listeners[ev] || []).push(fn); },
      trigger: (ev, payload = {}) => (listeners[ev] || []).forEach(fn => fn(Object.assign({ target: el }, payload))),
      querySelectorAll: () => [],
    };
    if (id) elements[id] = el;
    return el;
  };

  makeEl('sc-root');
  makeEl('sc-panel-contents');
  makeEl('sc-filter-q');
  makeEl('sc-filter-media-type');
  makeEl('sc-filter-status', { value: 'active' });
  makeEl('sc-filter-source');
  makeEl('sc-filter-sort', { value: 'updated_desc' });
  makeEl('sc-contents-grid');
  makeEl('sc-contents-tbody');
  makeEl('sc-contents-page-info');
  makeEl('sc-contents-count-pill');
  makeEl('sc-batch-bar', { classes: ['hidden'] });
  makeEl('sc-batch-count');
  makeEl('sc-wash-card');
  makeEl('sc-wash-toggle-btn', { attrs: { 'aria-expanded': 'false' } });
  makeEl('sc-wash-body', { classes: ['hidden'] });
  makeEl('sc-wash-target-quality', { value: '4k' });
  makeEl('sc-wash-enabled', { checked: false });
  makeEl('sc-wash-summary-source');
  makeEl('sc-wash-summary-quality');
  makeEl('sc-wash-summary-auto');
  makeEl('sc-wash-save-btn');
  makeEl('sc-wash-run-btn');
  makeEl('sc-wash-result-banner', { classes: ['hidden'] });

  const sourceBtns = ['cloud', 'pt', 'cloud_first', 'pt_first'].map(src => makeEl('wash-src-' + src, {
    classes: src === 'cloud_first' ? ['is-active'] : [],
    attrs: { 'data-sc-wash-source': src, 'aria-checked': src === 'cloud_first' ? 'true' : 'false' },
  }));
  const kpiBtns = ['all', 'active', 'wash_pending', 'movie', 'tv'].map(kind => makeEl('kpi-' + kind, {
    attrs: { 'data-sc-kpi': kind },
  }));

  const apiCalls = [];
  const toasts = [];
  const washConfigStore = {
    enabled: false,
    source: 'cloud_first',
    target_quality: '4k',
    interval_minutes: 180,
    max_per_run: 10,
  };
  const contentsList = [
    { id: 343, title: '心诉', media_type: 'tv', tmdb_id: 279405, season: 1, total_episodes: 30, downloaded_episodes: Array.from({ length: 30 }, (_, i) => i + 1), status: 'wash_pending', enabled: false, source_tag: 'mp_import' },
    { id: 344, title: '追更中剧集', media_type: 'tv', tmdb_id: 279406, season: 1, total_episodes: 24, downloaded_episodes: [1, 2], status: 'active', enabled: true, source_tag: 'manual' },
  ];

  const docListeners = {};
  const ctx = vm.createContext({
    console,
    setTimeout,
    clearTimeout,
    URLSearchParams,
    __EP_NAV_IS_ADMIN: true,
    location: { search: '' },
    showToast: (type, title, msg) => toasts.push({ type, title, msg }),
    fetch: async (url, opts) => {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.endsWith('/wash/config') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: Object.assign({}, washConfigStore) }) };
      }
      if (url.endsWith('/wash/config') && method === 'PUT') {
        Object.assign(washConfigStore, body);
        return { ok: true, json: async () => ({ status: 'success', data: Object.assign({}, washConfigStore) }) };
      }
      if (url.endsWith('/wash/run') && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              dry_run: Boolean(body && body.dry_run),
              source: (body && body.source_override) || washConfigStore.source,
              target_quality: washConfigStore.target_quality,
              processed: 1,
              washed_count: body && body.dry_run ? 0 : 1,
              would_wash_count: body && body.dry_run ? 1 : 0,
              satisfied_count: 0,
              no_match_count: 0,
              skipped_count: 0,
              error_count: 0,
              items: [{ subscription_id: 343, title: '心诉', action: body && body.dry_run ? 'would_wash' : 'washed', source: 'pt', provider: 'PT-Alpha', candidate_title: '心诉 S01 2160p' }],
            },
          }),
        };
      }
      if (url.endsWith('/contents/batch') && method === 'POST') {
        return { ok: true, json: async () => ({ status: 'success', data: { action: body.action, affected: 1 } }) };
      }
      if (url.includes('/contents?')) {
        const isWash = url.includes('status=wash_pending');
        const items = isWash ? [contentsList[0]] : contentsList;
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { items, total: items.length, page: 1, page_size: 24, stats: { total: 2, active: 1, paused: 0, wash_pending: 1, completed: 0, movies: 0, tv_shows: 2 } },
          }),
        };
      }
      if (url.endsWith('/rule-templates')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=test-csrf-token',
      getElementById: id => elements[id] || null,
      querySelectorAll: sel => {
        if (sel === '[data-sc-wash-source]') return sourceBtns;
        if (sel === '[data-sc-kpi]') return kpiBtns;
        return [];
      },
      addEventListener: (ev, fn) => { (docListeners[ev] = docListeners[ev] || []).push(fn); },
    },
  });
  ctx.window = ctx;
  ctx.globalThis = ctx;

  vm.runInContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  assert.ok(apiCalls.some(c => c.url.endsWith('/wash/config') && c.method === 'GET'), 'init must fetch GET /wash/config');
  assert.equal(elements['sc-wash-body'].classList.contains('hidden'), true, 'wash card starts collapsed on active view');

  // Switching KPI to wash_pending highlights and auto-expands wash settings card, and renders quick action buttons
  await sc.applyKPIFilter('wash_pending');
  assert.equal(elements['sc-wash-card'].classList.contains('is-highlighted'), true, 'wash card highlighted when viewing wash_pending');
  assert.equal(elements['sc-wash-body'].classList.contains('hidden'), false, 'wash card auto-expands when viewing wash_pending');
  assert.ok(elements['sc-contents-grid'].innerHTML.includes('data-sc-action="wash-now"'), 'wash_pending poster card must render 立即洗版 button');
  assert.ok(elements['sc-contents-grid'].innerHTML.includes('title="立即洗版"'), 'wash_pending poster primary button must carry title="立即洗版"');
  assert.ok(elements['sc-contents-grid'].innerHTML.includes('data-sc-action="mark-completed"'), 'wash_pending poster card must render mark-completed button');
  assert.ok(elements['sc-contents-grid'].innerHTML.includes('title="标记已完成" aria-label="标记已完成"'), 'wash_pending poster done button must preserve accessible label 标记已完成');
  assert.ok(elements['sc-contents-grid'].innerHTML.includes('<span>完成</span>'), 'wash_pending poster done button must use compact 完成 label');
  assert.ok(elements['sc-contents-tbody'].innerHTML.includes('data-sc-action="wash-now"'), 'wash_pending table row must render 立即洗版 button');

  // Switch source to pt_first, change target_quality, enable auto, save -> PUT /wash/config preserves server/default interval_minutes & max_per_run when inputs removed from DOM
  sc.selectWashSource('pt_first');
  elements['sc-wash-target-quality'].value = '4k_remux';
  elements['sc-wash-enabled'].checked = true;
  await sc.saveWashConfig();
  const putWash = apiCalls.find(c => c.url.endsWith('/wash/config') && c.method === 'PUT');
  assert.ok(putWash, 'saveWashConfig must PUT /wash/config');
  assert.deepEqual(putWash.body, {
    enabled: true,
    source: 'pt_first',
    target_quality: '4k_remux',
    interval_minutes: 180,
    max_per_run: 10,
  });
  assert.equal(elements['sc-wash-summary-source'].textContent, 'PT 优先');
  assert.equal(elements['sc-wash-summary-quality'].textContent, '4K 原盘');
  assert.equal(elements['sc-wash-summary-auto'].textContent, '自动洗版');

  // When server returned custom interval/max_per_run, subsequent saveWashConfig preserves them without DOM inputs
  sc.state.washConfig = { enabled: true, source: 'pt_first', target_quality: '4k_remux', interval_minutes: 90, max_per_run: 15 };
  await sc.saveWashConfig();
  const putWash2 = apiCalls.filter(c => c.url.endsWith('/wash/config') && c.method === 'PUT')[1];
  assert.equal(putWash2.body.interval_minutes, 90);
  assert.equal(putWash2.body.max_per_run, 15);

  // Dry-run & single-card wash-now & mark-completed
  await sc.runWashBatch(true);
  const dryCall = apiCalls.find(c => c.url.endsWith('/wash/run') && c.body && c.body.dry_run === true);
  assert.ok(dryCall, 'runWashBatch(true) must POST /wash/run with dry_run:true');
  assert.equal(elements['sc-wash-result-banner'].classList.contains('hidden'), false);

  await sc.runWashForSubscription(343, null);
  const singleCall = apiCalls.find(c => c.url.endsWith('/wash/run') && c.body && c.body.subscription_id === 343);
  assert.ok(singleCall, 'runWashForSubscription must POST /wash/run with subscription_id');
  assert.ok(toasts.some(t => t.title === '心诉' && t.msg.includes('PT-Alpha')), 'wash toast must show hit provider');

  await sc.markSubscriptionCompleted(343, null);
  const doneCall = apiCalls.find(c => c.url.endsWith('/contents/batch') && c.body && c.body.action === 'set_status' && c.body.status === 'completed');
  assert.ok(doneCall && doneCall.body.ids[0] === 343, 'markSubscriptionCompleted must POST /contents/batch set_status completed');

  // CSS responsive layout check for 768px 2-col intermediate and 1180px 4-col expansion
  assert.match(css, /@media\s*\(min-width:\s*1180px\)/, 'subscriptions.css must define 1180px breakpoint for .sc-wash-controls-row');
});

test('Wash P2-3 regression: runWashForSubscription omits source_override before washConfig loads and poster wash action gap blocks card modal click', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const apiCalls = [];
  const docListeners = {};
  let modalOpened = false;

  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-content-modal': makeElement('sc-content-modal', { classes: ['hidden'] }),
  };
  const origRemove = elements['sc-content-modal'].classList.remove.bind(elements['sc-content-modal'].classList);
  elements['sc-content-modal'].classList.remove = c => {
    if (c === 'hidden') modalOpened = true;
    origRemove(c);
  };

  const ctx = vm.createContext({
    console,
    setTimeout,
    clearTimeout,
    URLSearchParams,
    __EP_NAV_IS_ADMIN: true,
    location: { search: '' },
    showToast() {},
    fetch: async (url, opts) => {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.endsWith('/wash/run') && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { items: [{ subscription_id: 343, title: '心诉', action: 'no_match' }] },
          }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=test-csrf-token',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener: (ev, fn) => { (docListeners[ev] = docListeners[ev] || []).push(fn); },
    },
  });
  ctx.window = ctx;
  ctx.globalThis = ctx;

  vm.runInContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  // Without #sc-wash-card in DOM, washConfig was never loaded -> washDraftSource stays ''
  assert.equal(sc.state.washDraftSource, '', 'washDraftSource must initialize empty so it never overrides server strategy');

  await sc.runWashForSubscription(343, null);
  const washCall = apiCalls.find(c => c.url.endsWith('/wash/run') && c.method === 'POST');
  assert.ok(washCall, 'runWashForSubscription must call POST /wash/run');
  assert.equal(Object.prototype.hasOwnProperty.call(washCall.body, 'source_override'), false, 'must NOT send hardcoded source_override when washConfig not loaded');

  // Clicking gap inside .sc-poster-wash-actions must NOT bubble to open poster card edit modal
  sc.state.contents = [{ id: 343, title: '心诉', media_type: 'tv', status: 'wash_pending' }];
  const gapTarget = {
    closest(sel) {
      if (sel.includes('.sc-poster-wash-actions')) return { className: 'sc-poster-wash-actions' };
      if (sel === '[data-sc-card-id]') return { getAttribute: () => '343' };
      return null;
    },
  };
  (docListeners.click || []).forEach(fn => fn({ target: gapTarget }));
  assert.equal(modalOpened, false, 'clicking inside .sc-poster-wash-actions gap must not open edit modal');
});

test('Wash UI polish: pill button markup and auto-collapse wash panel on non-wash KPI or filter changes while preserving manual toggle', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // CSS pill polish assertions (flex asymmetric pills, reduced-motion, zero active backdrop-filter)
  assert.match(css, /\.sc-poster-wash-actions\s*\{[^}]*display:\s*flex;/);
  assert.match(css, /\.sc-poster-wash-btn\s*\{[^}]*border-radius:\s*9999px;/);
  assert.match(css, /\.sc-poster-wash-btn--primary\s*\{[^}]*flex:\s*1\s+1\s+auto;/);
  assert.match(css, /\.sc-poster-wash-btn--done\s*\{[^}]*flex:\s*0\s+0\s+auto;/);
  assert.match(css, /@media\s*\(prefers-reduced-motion:\s*reduce\)\s*\{[\s\S]*\.sc-poster-wash-btn/);

  const elements = {};
  const makeEl = (id, init = {}) => {
    const classes = new Set(init.classes || []);
    const attrs = Object.assign({}, init.attrs || {});
    const listeners = {};
    const el = {
      id,
      value: init.value != null ? init.value : '',
      checked: Boolean(init.checked),
      disabled: false,
      textContent: '',
      innerHTML: '',
      classList: {
        add: (...c) => c.forEach(x => classes.add(x)),
        remove: (...c) => c.forEach(x => classes.delete(x)),
        toggle: (c, force) => {
          if (force === undefined) {
            if (classes.has(c)) classes.delete(c);
            else classes.add(c);
          } else if (force) classes.add(c);
          else classes.delete(c);
        },
        contains: c => classes.has(c),
      },
      getAttribute: k => (k in attrs ? attrs[k] : null),
      setAttribute: (k, v) => { attrs[k] = String(v); },
      addEventListener: (ev, fn) => { (listeners[ev] = listeners[ev] || []).push(fn); },
      trigger: (ev, payload = {}) => (listeners[ev] || []).forEach(fn => fn(Object.assign({ target: el }, payload))),
      querySelectorAll: () => [],
    };
    if (id) elements[id] = el;
    return el;
  };

  makeEl('sc-root');
  makeEl('sc-panel-contents');
  makeEl('sc-filter-q');
  makeEl('sc-filter-media-type', { value: '' });
  makeEl('sc-filter-status', { value: 'active' });
  makeEl('sc-filter-source', { value: '' });
  makeEl('sc-filter-sort', { value: 'updated_desc' });
  makeEl('sc-contents-grid');
  makeEl('sc-contents-tbody');
  makeEl('sc-contents-page-info');
  makeEl('sc-contents-count-pill');
  makeEl('sc-batch-bar', { classes: ['hidden'] });
  makeEl('sc-batch-count');
  makeEl('sc-wash-card');
  makeEl('sc-wash-toggle-btn', { attrs: { 'aria-expanded': 'false' } });
  makeEl('sc-wash-body', { classes: ['hidden'] });
  makeEl('sc-wash-target-quality', { value: '4k' });
  makeEl('sc-wash-enabled', { checked: false });
  makeEl('sc-wash-interval', { value: '180' });
  makeEl('sc-wash-max-per-run', { value: '10' });
  makeEl('sc-wash-summary-source');
  makeEl('sc-wash-summary-quality');
  makeEl('sc-wash-summary-auto');
  makeEl('sc-wash-result-banner', { classes: ['hidden'] });

  const kpiBtns = ['all', 'active', 'wash_pending', 'movie', 'tv'].map(kind => makeEl('kpi-' + kind, {
    attrs: { 'data-sc-kpi': kind },
  }));
  const docListeners = {};

  const ctx = vm.createContext({
    console,
    setTimeout,
    clearTimeout,
    URLSearchParams,
    __EP_NAV_IS_ADMIN: true,
    location: { search: '' },
    showToast() {},
    fetch: async url => {
      if (url.endsWith('/wash/config')) {
        return { ok: true, json: async () => ({ status: 'success', data: { enabled: false, source: 'cloud_first', target_quality: '4k', interval_minutes: 180, max_per_run: 10 } }) };
      }
      if (url.includes('/contents?')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              items: [{ id: 501, title: '沙丘2', media_type: 'movie', year: 2024, status: 'wash_pending', enabled: false, source_tag: 'manual' }],
              total: 1,
              page: 1,
              page_size: 24,
              stats: { total: 1, active: 0, paused: 0, wash_pending: 1, completed: 0, movies: 1, tv_shows: 0 },
            },
          }),
        };
      }
      if (url.endsWith('/rule-templates')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=test-csrf-token',
      getElementById: id => elements[id] || null,
      querySelectorAll: sel => (sel === '[data-sc-kpi]' ? kpiBtns : []),
      addEventListener: (ev, fn) => { (docListeners[ev] = docListeners[ev] || []).push(fn); },
    },
  });
  ctx.window = ctx;
  ctx.globalThis = ctx;

  vm.runInContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  const assertOpen = msg => {
    assert.equal(sc.state.washPanelOpen, true, msg + ' (state.washPanelOpen)');
    assert.equal(elements['sc-wash-body'].classList.contains('hidden'), false, msg + ' (#sc-wash-body visible)');
    assert.equal(elements['sc-wash-toggle-btn'].getAttribute('aria-expanded'), 'true', msg + ' (aria-expanded=true)');
  };
  const assertCollapsed = msg => {
    assert.equal(sc.state.washPanelOpen, false, msg + ' (state.washPanelOpen)');
    assert.equal(elements['sc-wash-body'].classList.contains('hidden'), true, msg + ' (#sc-wash-body hidden)');
    assert.equal(elements['sc-wash-toggle-btn'].getAttribute('aria-expanded'), 'false', msg + ' (aria-expanded=false)');
  };
  const triggerDocChange = el => {
    (docListeners.change || []).forEach(fn => fn({ target: el }));
  };

  assertCollapsed('initial state on active view');

  // 1. Clicking wash_pending KPI auto-expands wash panel
  await sc.applyKPIFilter('wash_pending');
  assertOpen('after applyKPIFilter(wash_pending)');

  // 2. Clicking active KPI auto-collapses wash panel
  await sc.applyKPIFilter('active');
  assertCollapsed('after applyKPIFilter(active)');

  // 3. Re-expand via wash_pending, then click all KPI (reset) -> auto-collapses
  await sc.applyKPIFilter('wash_pending');
  assertOpen('re-expanded before all');
  await sc.applyKPIFilter('all');
  assertCollapsed('after applyKPIFilter(all)');

  // 4. Re-expand via wash_pending, then click movie KPI -> auto-collapses
  await sc.applyKPIFilter('wash_pending');
  assertOpen('re-expanded before movie');
  await sc.applyKPIFilter('movie');
  assertCollapsed('after applyKPIFilter(movie)');

  // 5. Re-expand via wash_pending, then click tv KPI -> auto-collapses
  elements['sc-filter-status'].value = 'active';
  sc.state.contentStatus = 'active';
  await sc.applyKPIFilter('wash_pending');
  assertOpen('re-expanded before tv');
  await sc.applyKPIFilter('tv');
  assertCollapsed('after applyKPIFilter(tv)');

  // 6. Re-expand via wash_pending, then click wash_pending again to cancel -> auto-collapses
  elements['sc-filter-status'].value = '';
  sc.state.contentStatus = '';
  await sc.applyKPIFilter('wash_pending');
  assertOpen('re-expanded before second wash_pending toggle-off');
  await sc.applyKPIFilter('wash_pending');
  assertCollapsed('after toggling off wash_pending KPI');

  // 7. Dropdown #sc-filter-status -> wash_pending auto-expands; other status auto-collapses
  elements['sc-filter-status'].value = 'wash_pending';
  triggerDocChange(elements['sc-filter-status']);
  assertOpen('after #sc-filter-status change to wash_pending');

  elements['sc-filter-status'].value = 'active';
  triggerDocChange(elements['sc-filter-status']);
  assertCollapsed('after #sc-filter-status change to active');

  // 8. Dropdown #sc-filter-media-type / #sc-filter-source / #sc-filter-sort changes auto-collapse
  for (const [elId, nextVal] of [
    ['sc-filter-media-type', 'movie'],
    ['sc-filter-source', 'manual'],
    ['sc-filter-sort', 'created_desc'],
  ]) {
    elements['sc-filter-status'].value = 'wash_pending';
    triggerDocChange(elements['sc-filter-status']);
    assertOpen('re-expanded before ' + elId);
    elements[elId].value = nextVal;
    triggerDocChange(elements[elId]);
    assertCollapsed('after ' + elId + ' change');
  }

  // 9. Manual toggle button (#sc-wash-toggle-btn) still opens & closes freely; internal controls do not collapse it
  elements['sc-wash-toggle-btn'].trigger('click');
  assertOpen('after manual toggle click to open');

  elements['sc-wash-target-quality'].value = '4k_remux';
  triggerDocChange(elements['sc-wash-target-quality']);
  elements['sc-wash-enabled'].checked = true;
  triggerDocChange(elements['sc-wash-enabled']);
  assertOpen('internal wash controls must NOT auto-collapse wash panel');

  elements['sc-wash-toggle-btn'].trigger('click');
  assertCollapsed('after manual toggle click to close');
});

test('Subscriptions Center full simplification: clean Chinese options, default-closed .sc-advanced-fold across all tabs/modals, and simplified Tab 1-5 layout', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // 1. Unified .sc-advanced-fold CSS rules (Light/Dark, reduced-motion, zero active backdrop-filter)
  for (const cls of ['.sc-advanced-fold', '.sc-advanced-fold-summary', '.sc-advanced-fold-chevron', '.sc-advanced-fold-body']) {
    assert.ok(css.includes(cls), `subscriptions.css must define ${cls}`);
  }
  const activeBackdrop = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must contain zero active non-none backdrop-filter');

  // 2. All .sc-advanced-fold elements across all 5 tabs & modals MUST be closed by default (no open attribute)
  const foldTags = [...tpl.matchAll(/<details\b[^>]*class="[^"]*\bsc-advanced-fold\b[^"]*"[^>]*>/g)].map(m => m[0]);
  assert.ok(foldTags.length >= 10, `expected at least 10 .sc-advanced-fold blocks across tabs & modals, got ${foldTags.length}`);
  for (const tag of foldTags) {
    assert.doesNotMatch(tag, /\bopen\b/i, `advanced fold must be closed by default: ${tag}`);
  }

  // 3. Clean Chinese <option> labels without English enum suffixes on all target selects
  const getSelectInner = id => {
    const m = tpl.match(new RegExp(`<select[^>]*id="${id}"[^>]*>([\\s\\S]*?)<\\/select>`));
    assert.ok(m, `missing select #${id}`);
    return m[1];
  };
  const forbiddenTokens = ['(active)', '(paused)', '(wash_pending)', '(completed)', '(all)', '(movie)', '(tv)', 'skip_existing', 'upsert', 'pushed', 'duplicate', 'failed'];
  for (const selId of ['sc-filter-status', 'sc-f-status', 'sc-f-media-type', 'sc-tpl-media-type', 'sc-pt-hist-status', 'sc-backup-mode']) {
    const inner = getSelectInner(selId);
    const optionTexts = [...inner.matchAll(/<option\b[^>]*>([\s\S]*?)<\/option>/g)].map(m => m[1].trim());
    assert.ok(optionTexts.length >= 2, `#${selId} must have options`);
    for (const txt of optionTexts) {
      for (const bad of forbiddenTokens) {
        assert.equal(txt.includes(bad), false, `#${selId} option text "${txt}" must not contain English enum token "${bad}"`);
      }
    }
  }

  // 4. Tab 1 wash card removes redundant subtitle & interval/max/dryrun fields
  const tab1 = tpl.slice(tpl.indexOf('id="sc-panel-contents"'), tpl.indexOf('id="sc-panel-templates"'));
  assert.equal(tab1.includes('满集剧集与已入库影片自动进入待洗版队列'), false, 'Tab 1 wash card must remove redundant subtitle');
  assert.equal(tab1.includes('id="sc-wash-interval"'), false, 'Tab 1 must remove #sc-wash-interval');
  assert.equal(tab1.includes('id="sc-wash-max-per-run"'), false, 'Tab 1 must remove #sc-wash-max-per-run');
  assert.equal(tab1.includes('id="sc-wash-dryrun-btn"'), false, 'Tab 1 must remove #sc-wash-dryrun-btn');

  // 5. Tab 3 puts FBZ sources shell above advanced scheduling fold while retaining all 7 IDs
  const tab3 = tpl.slice(tpl.indexOf('id="sc-panel-popular"'), tpl.indexOf('id="sc-panel-pt"'));
  const sourcesIdx = tab3.indexOf('class="sc-sources-shell');
  const tab3FoldIdx = tab3.indexOf('class="sc-advanced-fold"');
  assert.ok(sourcesIdx !== -1 && tab3FoldIdx > sourcesIdx, 'Tab 3 must place FBZ charts above advanced scheduling fold');
  const tab3Fold = tab3.slice(tab3FoldIdx);
  for (const id of ['sc-pop-skip-lib', 'sc-pop-skip-exist', 'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add', 'sc-pop-movie-tpl', 'sc-pop-tv-tpl']) {
    assert.ok(tab3Fold.includes(`id="${id}"`), `Tab 3 advanced fold must contain #${id}`);
  }

  // 6. Tab 4 engine folds 5 advanced params & preserves all IDs, and push override fold avoids .sc-pt-push-opts double padding
  const tab4 = tpl.slice(tpl.indexOf('id="sc-panel-pt"'), tpl.indexOf('id="sc-panel-providers"'));
  for (const id of ['sc-pt-push-client', 'sc-pt-push-save-path', 'sc-pt-push-category', 'sc-pt-skip-lib', 'sc-pt-rss-interval', 'sc-pt-save-path', 'sc-pt-category', 'sc-pt-max-push', 'sc-pt-snap-base-url', 'sc-pt-snap-token']) {
    assert.ok(tab4.includes(`id="${id}"`), `Tab 4 must retain #${id}`);
  }
  assert.match(tab4, /<details class="sc-advanced-fold">\s*<summary class="sc-advanced-fold-summary">\s*<span>推送覆盖选项/, 'Tab 4 push override fold must use plain .sc-advanced-fold without .sc-pt-push-opts');
  assert.doesNotMatch(tab4, /\bsc-pt-push-opts\b/, 'Tab 4 must not reference deprecated .sc-pt-push-opts');
  assert.doesNotMatch(css, /\.sc-pt-push-opts\s*\{[^}]*padding\s*:/, 'subscriptions.css must not define padding on deprecated .sc-pt-push-opts');

  // 6b. Dead .sc-advanced-fold-body > .sc-auto-fields removed & .sc-poster-wall prevents grid row stretch via align-items: start
  assert.doesNotMatch(
    css,
    /\.sc-advanced-fold-body\s*>\s*\.sc-auto-fields\b/,
    'subscriptions.css must clean up unused .sc-advanced-fold-body > .sc-auto-fields rule'
  );
  assert.match(
    css,
    /\.sc-poster-wall\s*\{[^}]*align-items\s*:\s*start;/,
    'subscriptions.css must set align-items: start on .sc-poster-wall'
  );

  // 7. All 4 target modals + MP PT import modal include closed .sc-advanced-fold and preserve every form field ID
  for (const modalId of ['sc-content-modal', 'sc-template-modal', 'sc-pt-site-modal', 'sc-pt-mp-import-modal', 'sc-rh-provider-modal']) {
    const start = tpl.indexOf(`id="${modalId}"`);
    const nextModal = tpl.indexOf('<!-- ==================== MODAL', start + 20);
    const block = tpl.slice(start, nextModal !== -1 ? nextModal : tpl.length);
    assert.match(block, /<details class="sc-advanced-fold">/, `#${modalId} must contain a default-closed .sc-advanced-fold`);
  }
  const rhModalStart = tpl.indexOf('id="sc-rh-provider-modal"');
  const rhModalBlock = tpl.slice(rhModalStart);
  assert.ok(
    rhModalBlock.includes('<span>高级参数（代理 / 镜像 / 用户名 / 优先级 / 积分 / 抓取与离线）</span>'),
    '#sc-rh-provider-modal advanced fold summary must surface 用户名 and 积分'
  );
});

test('JuYing personal API Key labels and redacted modal credential hints without noisy card badges', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  assert.ok(
    tpl.includes('for="sc-rh-f-api-id">API ID / app_id（聚影开发者扩展可选）</label>'),
    'subscriptions.html must display optional Dev API ID label'
  );
  assert.ok(
    tpl.includes('for="sc-rh-f-api-key">API Key（聚影个人 Key，免 AppID 即可查片与签到）</label>'),
    'subscriptions.html must display personal API Key label'
  );

  const elements = {
    'sc-rh-providers-grid': makeElement('sc-rh-providers-grid'),
    'sc-rh-search-provider-chips': makeElement('sc-rh-search-provider-chips'),
    'sc-rh-selected-count': makeElement('sc-rh-selected-count'),
    'sc-rh-unsaved-badge': makeElement('sc-rh-unsaved-badge'),
    'sc-rh-verify-summary': makeElement('sc-rh-verify-summary'),
    'sc-rh-provider-modal': makeElement('sc-rh-provider-modal', { classes: ['hidden'] }),
    'sc-rh-modal-title': makeElement('sc-rh-modal-title'),
    'sc-rh-f-key': makeElement('sc-rh-f-key'),
    'sc-rh-f-enabled': makeElement('sc-rh-f-enabled'),
    'sc-rh-f-api-id': makeElement('sc-rh-f-api-id'),
    'sc-rh-f-api-key': makeElement('sc-rh-f-api-key'),
    'sc-rh-f-api-id-hint': makeElement('sc-rh-f-api-id-hint'),
    'sc-rh-f-api-key-hint': makeElement('sc-rh-f-api-key-hint'),
  };

  let currentProviders = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url.endsWith('/sources')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            items: [
              { key: 'juying', name: '聚影 (Juying)', enabled: true, priority: 120, max_credit: 0, legacy: false },
            ],
          }),
        };
      }
      if (url.endsWith('/providers')) {
        return { ok: true, json: async () => ({ status: 'success', data: currentProviders }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  const sc = ctx.SubscriptionCenter;

  // 1. Only has_api_key -> card stays clean without credential noise; modal shows masked hint
  currentProviders = [{
    provider_key: 'juying',
    display_name: '聚影 (Juying)',
    enabled: true,
    base_url: 'https://www.jying.top/',
    has_api_id: false,
    has_api_key: true,
    api_key_masked: 'jy****88',
    capabilities: { search: true, ping: true, checkin: true },
  }];
  await sc.loadRHProviders();
  assert.doesNotMatch(elements['sc-rh-providers-grid'].innerHTML, /个人 API Key 已配|未配置凭据|支持签到/);
  sc.openRHProviderModal(currentProviders[0]);
  assert.equal(elements['sc-rh-f-api-id-hint'].textContent, '当前未配置');
  assert.match(elements['sc-rh-f-api-key-hint'].textContent, /jy\*\*\*\*88/);

  // 2. Both has_api_id && has_api_key -> modal shows both masked hints
  currentProviders = [{
    provider_key: 'juying',
    display_name: '聚影 (Juying)',
    enabled: true,
    base_url: 'https://www.jying.top/',
    has_api_id: true,
    api_id_masked: 'id****11',
    has_api_key: true,
    api_key_masked: 'jy****88',
    capabilities: { search: true, ping: true, checkin: true },
  }];
  sc.openRHProviderModal(currentProviders[0]);
  assert.match(elements['sc-rh-f-api-id-hint'].textContent, /id\*\*\*\*11/);
  assert.match(elements['sc-rh-f-api-key-hint'].textContent, /jy\*\*\*\*88/);
});

test('Poster wall mixed view hides wash footer to prevent blank white boxes while wash_pending view and table view retain wash actions', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // CSS root-cause guard
  assert.match(css, /\.sc-poster-wall\s*\{[^}]*align-items\s*:\s*start;/);

  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-contents-grid': makeElement('sc-contents-grid'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
    'sc-contents-count-pill': makeElement('sc-contents-count-pill'),
    'sc-batch-bar': makeElement('sc-batch-bar', { classes: ['hidden'] }),
    'sc-batch-count': makeElement('sc-batch-count'),
    'sc-filter-status': makeElement('sc-filter-status', { value: '' }),
  };

  const mixedItems = [
    { id: 901, title: '待洗版影片A', media_type: 'movie', year: 2024, status: 'wash_pending', enabled: false, source_tag: 'manual' },
    { id: 902, title: '追更剧集B', media_type: 'tv', year: 2025, season: 1, total_episodes: 16, downloaded_episodes: [1, 2, 3], status: 'active', enabled: true, source_tag: 'manual' },
    { id: 903, title: '待洗版剧集C', media_type: 'tv', year: 2023, season: 1, total_episodes: 12, downloaded_episodes: Array.from({ length: 12 }, (_, i) => i + 1), status: 'wash_pending', enabled: false, source_tag: 'mp_import' },
  ];

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch() {
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));

  const sc = ctx.SubscriptionCenter;
  sc.state.contents = mixedItems;
  sc.state.total = mixedItems.length;

  // 1. Mixed views ('' = 全部, 'active' = 追更中): 0 .sc-poster-wash-actions in poster wall, badge & dot preserved, table keeps wash-now
  for (const mixedStatus of ['', 'active']) {
    sc.state.contentStatus = mixedStatus;
    sc.renderContentsGrid();
    sc.renderContentsTable();
    const gridHtml = elements['sc-contents-grid'].innerHTML;
    const tbodyHtml = elements['sc-contents-tbody'].innerHTML;
    const washActionMatches = gridHtml.match(/sc-poster-wash-actions/g) || [];
    assert.equal(washActionMatches.length, 0, `mixed status "${mixedStatus}" must render 0 .sc-poster-wash-actions in poster wall`);
    assert.match(gridHtml, /sc-poster-status is-wash-pending">待洗版<\/span>/, `mixed status "${mixedStatus}" must preserve purple 待洗版 badge`);
    assert.match(gridHtml, /sc-poster-dot is-wash-pending/, `mixed status "${mixedStatus}" must preserve purple wash_pending dot`);
    assert.match(tbodyHtml, /data-sc-action="wash-now"/, `table view must still render wash-now button in status "${mixedStatus}"`);
    assert.match(tbodyHtml, /data-sc-action="mark-completed"/, `table view must still render mark-completed button in status "${mixedStatus}"`);
  }

  // 2. Dedicated wash_pending view: renders .sc-poster-wash-actions (立即洗版 + 完成) for every wash_pending card
  const washOnlyItems = mixedItems.filter(it => it.status === 'wash_pending');
  sc.state.contents = washOnlyItems;
  sc.state.total = washOnlyItems.length;
  sc.state.contentStatus = 'wash_pending';
  sc.renderContentsGrid();
  sc.renderContentsTable();
  const washGridHtml = elements['sc-contents-grid'].innerHTML;
  const washFooterCount = (washGridHtml.match(/class="sc-poster-wash-actions"/g) || []).length;
  assert.equal(washFooterCount, washOnlyItems.length, 'dedicated wash_pending view must render .sc-poster-wash-actions for every wash_pending card');
  assert.match(washGridHtml, /data-sc-action="wash-now"[^>]*>[\s\S]*?<span>立即洗版<\/span>/);
  assert.match(washGridHtml, /data-sc-action="mark-completed"[^>]*>[\s\S]*?<span>完成<\/span>/);
});

test('Wash strategy card (#sc-wash-card) visibility strictly bound to status === wash_pending with SSR hidden & popstate sync', async () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');

  // 1. SSR HTML defaults: #sc-wash-card carries hidden class, hidden attribute, and aria-hidden="true"
  const washCardTagMatch = tpl.match(/<div\b[^>]*id="sc-wash-card"[^>]*>/);
  assert.ok(washCardTagMatch, 'subscriptions.html must render #sc-wash-card');
  const washCardTag = washCardTagMatch[0];
  assert.match(washCardTag, /\bclass="[^"]*\bhidden\b[^"]*"/, '#sc-wash-card must have default hidden class for zero-flicker SSR');
  assert.match(washCardTag, /\bhidden(?:\s|>|=)/, '#sc-wash-card must carry default hidden attribute');
  assert.match(washCardTag, /\baria-hidden="true"/, '#sc-wash-card must carry default aria-hidden="true"');

  // 2. CSS specificity & cascade: explicit display: none !important rule follows .sc-card.sc-wash-card { display: flex }
  const flexIdx = css.indexOf('.sc-card.sc-wash-card {');
  const hiddenRuleMatch = css.match(/#sc-wash-card\.hidden[\s\S]*?\.sc-wash-card\[hidden\]\s*\{\s*display:\s*none\s*!important;\s*\}/);
  assert.ok(flexIdx !== -1, 'subscriptions.css must define .sc-card.sc-wash-card');
  assert.ok(hiddenRuleMatch, 'subscriptions.css must enforce display: none !important on #sc-wash-card/.sc-wash-card .hidden and [hidden]');
  assert.ok(hiddenRuleMatch.index > flexIdx, 'wash card hidden override must appear after .sc-card.sc-wash-card { display: flex }');
  assert.match(css, /\.sc-page\s+\[hidden\]/, 'strict hidden enforcement must cover .sc-page [hidden]');
  const activeBackdrop = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must keep zero active backdrop-filter');

  // 3. Helper to boot SubscriptionCenter with full attribute + popstate support
  async function bootWashVisibility(initialSearch) {
    const elements = {};
    const makeEl = (id, init = {}) => {
      const classes = new Set(init.classes || []);
      const attrs = Object.assign({}, init.attrs || {});
      const listeners = {};
      const el = {
        id,
        value: init.value != null ? init.value : '',
        checked: Boolean(init.checked),
        hidden: Boolean(init.hidden),
        disabled: false,
        textContent: '',
        innerHTML: '',
        classList: {
          add: (...c) => c.forEach(x => classes.add(x)),
          remove: (...c) => c.forEach(x => classes.delete(x)),
          toggle: (c, force) => {
            if (force === undefined) {
              if (classes.has(c)) classes.delete(c);
              else classes.add(c);
            } else if (force) classes.add(c);
            else classes.delete(c);
          },
          contains: c => classes.has(c),
        },
        getAttribute: k => (k in attrs ? attrs[k] : null),
        setAttribute: (k, v) => { attrs[k] = String(v); },
        removeAttribute: k => { delete attrs[k]; },
        hasAttribute: k => k in attrs,
        addEventListener: (ev, fn) => { (listeners[ev] = listeners[ev] || []).push(fn); },
        trigger: (ev, payload = {}) => (listeners[ev] || []).forEach(fn => fn(Object.assign({ target: el }, payload))),
        querySelectorAll: () => [],
      };
      if (id) elements[id] = el;
      return el;
    };

    makeEl('sc-root');
    makeEl('sc-panel-contents');
    makeEl('sc-filter-q', { value: '' });
    makeEl('sc-filter-media-type', { value: '' });
    makeEl('sc-filter-status', { value: 'active' });
    makeEl('sc-filter-source', { value: '' });
    makeEl('sc-filter-sort', { value: 'updated_desc' });
    makeEl('sc-contents-grid');
    makeEl('sc-contents-tbody');
    makeEl('sc-contents-page-info');
    makeEl('sc-contents-count-pill');
    makeEl('sc-batch-bar', { classes: ['hidden'] });
    makeEl('sc-batch-count');
    makeEl('sc-wash-card', {
      classes: ['apple-card', 'sc-card', 'sc-wash-card', 'hidden'],
      hidden: true,
      attrs: { hidden: '', 'aria-hidden': 'true' },
    });
    makeEl('sc-wash-toggle-btn', { attrs: { 'aria-expanded': 'false' } });
    makeEl('sc-wash-body', { classes: ['sc-wash-body', 'hidden'] });
    makeEl('sc-wash-target-quality', { value: '4k' });
    makeEl('sc-wash-enabled', { checked: false });
    makeEl('sc-wash-summary-source');
    makeEl('sc-wash-summary-quality');
    makeEl('sc-wash-summary-auto');
    makeEl('sc-wash-save-btn');
    makeEl('sc-wash-run-btn');
    makeEl('sc-wash-result-banner', { classes: ['hidden'] });

    const kpiBtns = ['all', 'active', 'wash_pending', 'movie', 'tv'].map(kind => makeEl('kpi-' + kind, {
      classes: kind === 'active' ? ['is-active'] : [],
      attrs: { 'data-sc-kpi': kind },
    }));
    const docListeners = {};
    const winListeners = {};
    const syntheticItems = [
      { id: 801, title: 'Synthetic Movie Alpha', media_type: 'movie', year: 2025, status: 'wash_pending', enabled: false, source_tag: 'manual' },
      { id: 802, title: 'Synthetic Series Beta', media_type: 'tv', year: 2026, season: 1, total_episodes: 12, downloaded_episodes: [1, 2], status: 'active', enabled: true, source_tag: 'manual' },
    ];

    const ctx = vm.createContext({
      console,
      setTimeout,
      clearTimeout,
      URLSearchParams,
      __EP_NAV_IS_ADMIN: true,
      location: { search: initialSearch || '' },
      addEventListener: (ev, fn) => { (winListeners[ev] = winListeners[ev] || []).push(fn); },
      showToast() {},
      fetch: async url => {
        if (url.endsWith('/wash/config')) {
          return { ok: true, json: async () => ({ status: 'success', data: { enabled: false, source: 'cloud_first', target_quality: '4k', interval_minutes: 180, max_per_run: 10 } }) };
        }
        if (url.includes('/contents?')) {
          const isWash = url.includes('status=wash_pending');
          const items = isWash ? [syntheticItems[0]] : syntheticItems;
          return {
            ok: true,
            json: async () => ({
              status: 'success',
              data: { items, total: items.length, page: 1, page_size: 24, stats: { total: 2, active: 1, paused: 0, wash_pending: 1, completed: 0, movies: 1, tv_shows: 1 } },
            }),
          };
        }
        if (url.endsWith('/rule-templates')) {
          return { ok: true, json: async () => ({ status: 'success', data: [] }) };
        }
        return { ok: true, json: async () => ({ status: 'success', data: {} }) };
      },
      document: {
        readyState: 'complete',
        cookie: 'ep_csrf=synthetic-csrf-token',
        getElementById: id => elements[id] || null,
        querySelectorAll: sel => (sel === '[data-sc-kpi]' ? kpiBtns : []),
        addEventListener: (ev, fn) => { (docListeners[ev] = docListeners[ev] || []).push(fn); },
      },
    });
    ctx.window = ctx;
    ctx.globalThis = ctx;

    vm.runInNewContext(jsSource, ctx);
    await new Promise(r => setImmediate(r));
    await new Promise(r => setImmediate(r));

    const assertCardHidden = label => {
      assert.equal(elements['sc-wash-card'].classList.contains('hidden'), true, label + ' (#sc-wash-card.hidden)');
      assert.equal(elements['sc-wash-card'].hidden, true, label + ' (#sc-wash-card.hidden prop)');
      assert.equal(elements['sc-wash-card'].hasAttribute('hidden'), true, label + ' (#sc-wash-card[hidden])');
      assert.equal(elements['sc-wash-card'].getAttribute('aria-hidden'), 'true', label + ' (aria-hidden=true)');
      assert.equal(elements['sc-wash-card'].classList.contains('is-highlighted'), false, label + ' (not highlighted)');
      assert.equal(elements['sc-wash-body'].classList.contains('hidden'), true, label + ' (#sc-wash-body collapsed)');
      assert.equal(elements['sc-wash-toggle-btn'].getAttribute('aria-expanded'), 'false', label + ' (aria-expanded=false)');
      assert.equal(ctx.SubscriptionCenter.state.washPanelOpen, false, label + ' (state.washPanelOpen=false)');
    };

    const assertCardVisible = label => {
      assert.equal(elements['sc-wash-card'].classList.contains('hidden'), false, label + ' (#sc-wash-card visible)');
      assert.equal(elements['sc-wash-card'].hidden, false, label + ' (#sc-wash-card.hidden prop=false)');
      assert.equal(elements['sc-wash-card'].hasAttribute('hidden'), false, label + ' (#sc-wash-card no [hidden] attr)');
      assert.equal(elements['sc-wash-card'].getAttribute('aria-hidden'), 'false', label + ' (aria-hidden=false)');
      assert.equal(elements['sc-wash-card'].classList.contains('is-highlighted'), true, label + ' (highlighted)');
    };

    const triggerDocChange = el => (docListeners.change || []).forEach(fn => fn({ target: el }));
    const triggerPopstate = nextSearch => {
      ctx.location.search = nextSearch;
      (winListeners.popstate || []).forEach(fn => fn({}));
    };

    return {
      sc: ctx.SubscriptionCenter,
      elements,
      assertCardHidden,
      assertCardVisible,
      triggerDocChange,
      triggerPopstate,
    };
  }

  // 4. Default load (/subscriptions -> status=active): #sc-wash-card hidden
  const fresh = await bootWashVisibility('');
  fresh.assertCardHidden('default initial active view');

  // 5. Clicking movie / tv KPI while on active view keeps #sc-wash-card hidden
  await fresh.sc.applyKPIFilter('movie');
  fresh.assertCardHidden('movie KPI on active view');
  await fresh.sc.applyKPIFilter('tv');
  fresh.assertCardHidden('tv KPI on active view');
  await fresh.sc.applyKPIFilter('all');
  fresh.assertCardHidden('all KPI reset');

  // 6. Clicking wash_pending KPI shows #sc-wash-card and expands #sc-wash-body; manual toggle collapses/re-expands while keeping card visible
  await fresh.sc.applyKPIFilter('wash_pending');
  fresh.assertCardVisible('after clicking wash_pending KPI');
  assert.equal(fresh.elements['sc-wash-body'].classList.contains('hidden'), false, 'body auto-expands on wash_pending KPI');
  assert.equal(fresh.elements['sc-wash-toggle-btn'].getAttribute('aria-expanded'), 'true');
  fresh.elements['sc-wash-toggle-btn'].trigger('click');
  fresh.assertCardVisible('after collapsing body via toggle button');
  assert.equal(fresh.elements['sc-wash-body'].classList.contains('hidden'), true);
  assert.equal(fresh.elements['sc-wash-toggle-btn'].getAttribute('aria-expanded'), 'false');
  fresh.elements['sc-wash-toggle-btn'].trigger('click');
  fresh.assertCardVisible('after re-expanding body via toggle button');
  assert.equal(fresh.elements['sc-wash-body'].classList.contains('hidden'), false);

  // 7. Superimposing media_type / source / sort / search keyword while status === wash_pending keeps #sc-wash-card visible
  fresh.elements['sc-filter-media-type'].value = 'movie';
  fresh.triggerDocChange(fresh.elements['sc-filter-media-type']);
  fresh.assertCardVisible('wash_pending + media_type=movie');

  fresh.elements['sc-filter-source'].value = 'manual';
  fresh.triggerDocChange(fresh.elements['sc-filter-source']);
  fresh.assertCardVisible('wash_pending + source=manual');

  fresh.elements['sc-filter-sort'].value = 'created_desc';
  fresh.triggerDocChange(fresh.elements['sc-filter-sort']);
  fresh.assertCardVisible('wash_pending + sort=created_desc');

  fresh.elements['sc-filter-q'].value = 'Alpha';
  await fresh.sc.loadContents();
  fresh.assertCardVisible('wash_pending + keyword search');

  // 8. Leaving wash_pending via active / all / wash_pending toggle-off KPI or status dropdown immediately hides entire #sc-wash-card & collapses body
  await fresh.sc.applyKPIFilter('active');
  fresh.assertCardHidden('after clicking active KPI');

  await fresh.sc.applyKPIFilter('wash_pending');
  fresh.assertCardVisible('re-enter wash_pending before all reset');
  await fresh.sc.applyKPIFilter('all');
  fresh.assertCardHidden('after clicking all KPI');

  await fresh.sc.applyKPIFilter('wash_pending');
  fresh.assertCardVisible('re-enter wash_pending before toggle off');
  await fresh.sc.applyKPIFilter('wash_pending');
  fresh.assertCardHidden('after toggling wash_pending KPI off');

  for (const nonWashStatus of ['', 'active', 'paused', 'completed']) {
    fresh.elements['sc-filter-status'].value = 'wash_pending';
    fresh.triggerDocChange(fresh.elements['sc-filter-status']);
    fresh.assertCardVisible('dropdown -> wash_pending before ' + (nonWashStatus || 'all'));
    assert.equal(fresh.elements['sc-wash-body'].classList.contains('hidden'), false);

    fresh.elements['sc-filter-status'].value = nonWashStatus;
    fresh.triggerDocChange(fresh.elements['sc-filter-status']);
    fresh.assertCardHidden('dropdown -> ' + (nonWashStatus || 'all'));
  }

  // 9. Popstate browser navigation toggles #sc-wash-card cleanly
  fresh.triggerPopstate('?status=wash_pending');
  await new Promise(r => setImmediate(r));
  fresh.assertCardVisible('popstate -> ?status=wash_pending');
  assert.equal(fresh.elements['sc-wash-body'].classList.contains('hidden'), false);

  fresh.triggerPopstate('');
  await new Promise(r => setImmediate(r));
  fresh.assertCardHidden('popstate -> default active');

  // 10. Direct URL access (/subscriptions?status=wash_pending) shows #sc-wash-card on load
  const directWash = await bootWashVisibility('?status=wash_pending');
  directWash.assertCardVisible('direct URL ?status=wash_pending');
  assert.equal(directWash.elements['sc-wash-body'].classList.contains('hidden'), false);
  assert.equal(directWash.elements['sc-wash-toggle-btn'].getAttribute('aria-expanded'), 'true');
});
