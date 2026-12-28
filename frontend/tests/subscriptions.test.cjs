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

test('SubscriptionCenter JS parses sandbox lines, escapes XSS, renders contents, sandbox and MP import', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-root', 'sc-stat-total', 'sc-stat-active', 'sc-stat-movies', 'sc-stat-tv',
    'sc-contents-tbody', 'sc-contents-page-info', 'sc-batch-bar', 'sc-batch-count',
    'sc-templates-list', 'sc-sandbox-template', 'sc-sandbox-include-regex', 'sc-sandbox-exclude-regex',
    'sc-sandbox-samples', 'sc-sandbox-summary', 'sc-sandbox-results',
    'sc-f-template-id', 'sc-batch-template-select', 'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-mp-target-template', 'sc-mp-raw-json', 'sc-mp-preview-section', 'sc-mp-preview-stats',
    'sc-mp-preview-tbody', 'sc-mp-import-enabled', 'sc-mp-execute-result',
    'sc-search-drawer', 'sc-drawer-title', 'sc-drawer-subtitle', 'sc-drawer-body',
    'sc-panel-pt', 'sc-pt-rss-enabled', 'sc-pt-dry-default', 'sc-pt-prefer-free', 'sc-pt-skip-lib',
    'sc-pt-rss-interval', 'sc-pt-default-client', 'sc-pt-save-path', 'sc-pt-category', 'sc-pt-max-push',
    'sc-pt-rss-result', 'sc-pt-sites-tbody', 'sc-pt-search-site-chips', 'sc-pt-search-sub',
    'sc-pt-search-keyword', 'sc-pt-search-free-only', 'sc-pt-search-status', 'sc-pt-search-tbody',
    'sc-pt-history-tbody', 'sc-pt-hist-status', 'sc-pt-hist-dryrun',
    'sc-pt-snapshot-meta', 'sc-pt-snapshot-tbody',
    'sc-pt-site-modal', 'sc-pt-site-modal-title', 'sc-pt-f-id', 'sc-pt-f-name', 'sc-pt-f-adapter',
    'sc-pt-f-site-url', 'sc-pt-f-domain', 'sc-pt-f-rss-url', 'sc-pt-f-cookie', 'sc-pt-f-api-key',
    'sc-pt-f-rss-hint', 'sc-pt-f-cookie-hint', 'sc-pt-f-apikey-hint', 'sc-pt-f-ua', 'sc-pt-f-priority',
    'sc-pt-f-enabled', 'sc-pt-f-rss-enabled', 'sc-pt-f-search-enabled', 'sc-pt-f-proxy-enabled',
    'sc-pt-mp-raw-json', 'sc-pt-mp-import-result',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-sandbox-samples'].value = [
    'Movie.2024.2160p.UHD.BluRay.DIY.BDMV.iso | 68.4',
    'Movie/BDMV/STREAM/00001.m2ts | 30.0',
  ].join('\n');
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
              dry_run_default: true,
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
          json: async () => ({ status: 'success', data: { dry_run: true, sites_polled: 1, fetched_total: 10, matched_total: 1, would_push_count: 1, pushed_count: 0, skipped_duplicate: 0, matches: [] } }),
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

  const parsed = sc.parseSandboxLines(elements['sc-sandbox-samples'].value);
  assert.equal(parsed.length, 2);
  assert.equal(parsed[0].size_gb, 68.4);

  // XSS must be escaped in contents table
  assert.equal(elements['sc-stat-total'].textContent, '1');
  assert.doesNotMatch(elements['sc-contents-tbody'].innerHTML, /<script>/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /&lt;script&gt;/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /\/115转存\/电影/);

  // Sandbox test rendering
  await sc.runRuleSandbox(false);
  assert.match(elements['sc-sandbox-summary'].textContent, /命中 1 \/ 2/);
  assert.match(elements['sc-sandbox-results'].innerHTML, /SingleISO/);
  assert.match(elements['sc-sandbox-results'].innerHTML, /\/BDMV\//);

  // MP Import preview + execute
  await sc.previewMPImport('json');
  assert.match(elements['sc-mp-preview-tbody'].innerHTML, /沙丘2/);
  await sc.executeMPImport();
  assert.match(elements['sc-mp-execute-result'].innerHTML, /新增 1/);
  assert.ok(calls.some(c => c.url.endsWith('/mp-import/execute') && c.method === 'POST'));

  // PT tab: config, sites (redacted credentials, empty edit inputs), RSS dry-run, search, push, history
  await sc.loadPTTab();
  assert.equal(elements['sc-pt-save-path'].value, '/media/待上传/');
  assert.equal(elements['sc-pt-category'].value, '115');
  assert.equal(elements['sc-pt-rss-enabled'].checked, false);
  assert.equal(elements['sc-pt-dry-default'].checked, true);
  assert.match(elements['sc-pt-sites-tbody'].innerHTML, /M-Team/);
  assert.match(elements['sc-pt-sites-tbody'].innerHTML, /API Key 已配置/);
  assert.match(elements['sc-pt-history-tbody'].innerHTML, /演练 would_push/);
  assert.match(elements['sc-pt-snapshot-tbody'].innerHTML, /tester01|u1/);

  // Editing site MUST keep credential inputs blank (never backfill plaintext)
  sc.openPTSiteModal(sc.state.ptSites[0]);
  assert.equal(elements['sc-pt-f-rss-url'].value, '');
  assert.equal(elements['sc-pt-f-cookie'].value, '');
  assert.equal(elements['sc-pt-f-api-key'].value, '');

  // RSS dry-run + cross-site search + push
  await sc.runPTRSS(true);
  assert.match(elements['sc-pt-rss-result'].innerHTML, /演练 Dry-Run/);
  elements['sc-pt-search-keyword'].value = 'Dune';
  await sc.runPTSearch();
  assert.match(elements['sc-pt-search-tbody'].innerHTML, /2xFree/);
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

test('Codex P2 regression: PT search subscription selector loads all pages beyond page 1 and preserves explicit empty site selection', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-pt-search-sub', 'sc-pt-search-keyword', 'sc-pt-search-free-only',
    'sc-pt-search-status', 'sc-pt-search-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-pt-search-keyword'].value = 'Dune';

  const uncheckedCheckbox = {
    checked: false,
    getAttribute(attr) { return attr === 'data-sc-pt-search-site' ? '3' : ''; },
  };
  let capturedSearchBody = null;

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
  assert.ok(capturedSearchBody, 'expected /pt/search call');
  assert.deepEqual(Array.from(capturedSearchBody.site_ids), []);
});

test('Subscription Center template, CSS and layout sidebar entry exist without adding /downloads routes', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const layout = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');

  assert.match(tpl, /data-sc-tab="contents"/);
  assert.match(tpl, /data-sc-tab="templates"/);
  assert.match(tpl, /data-sc-tab="popular"/);
  assert.match(tpl, /data-sc-tab="mp-import"/);
  assert.match(tpl, /data-sc-tab="pt"/);
  assert.match(tpl, /data-sc-tab="providers"/);
  assert.match(tpl, /data-sc-tab="automation"/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-p2/);
  assert.doesNotMatch(tpl, /\/api\/download-center/);
  assert.match(css, /var\(--ra-card\)/);
  assert.match(css, /var\(--ra-subtle\)/);
  assert.match(css, /\.sc-rh-provider-card/);
  assert.match(css, /\.sc-auto-stop-banner/);
  assert.match(css, /\.sc-auto-vote-pill/);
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

test('Apple Bento rewrite regression: CSS load order, zero missing CSS classes, and native MediaHub modal contracts on all 11 dialogs', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const js = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const subCss = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');

  // 1. requests-admin.css MUST be loaded BEFORE subscriptions.css
  const raIdx = tpl.indexOf('/static/css/requests-admin.css?v={{ asset_version }}-20261223-full');
  const subIdx = tpl.indexOf('/static/css/subscriptions.css?v={{ asset_version }}-bento-p2');
  assert.ok(raIdx !== -1, 'requests-admin.css link must exist');
  assert.ok(subIdx !== -1, 'subscriptions.css bento-p2 link must exist');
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

  // 4. All 11 dialogs (9 Phase 1A/1B + 2 Phase 2) have [data-app-modal], [data-app-modal-surface], [data-modal-actions], .ra-modal-backdrop, .ra-modal-panel, .ra-modal-head, .ra-modal-close, .ra-modal-foot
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
    'sc-auto-task-modal',
    'sc-auto-kw-modal',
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
  assert.ok(tableCount >= 13 && scrollWrapCount >= tableCount, 'Every table must be wrapped in [data-app-table-scroll]');
  assert.doesNotMatch(subCss, /\.sc-page\s*\{[^}]*container-type/, '#sc-root/.sc-page must never set container-type');

  // 6. 64-bit integer inputs MUST remain type="text" (never type="number")
  for (const id of ['sc-auto-task-peer-id', 'sc-auto-task-access-hash', 'sc-auto-kw-peer-id', 'sc-auto-kw-access-hash']) {
    const m = tpl.match(new RegExp(`<input[^>]*id="${id}"[^>]*>`));
    assert.ok(m, `Missing 64-bit input #${id}`);
    assert.match(m[0], /type="text"/, `#${id} must remain type="text" to avoid IEEE-754 precision loss`);
  }

  // 7. No raw global.confirm() calls outside confirmAction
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

  // 5. KPI filter toggles media_type / status and resets cleanly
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
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /测试连通/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /签到/);
  assert.match(elements['sc-rh-search-sub'].innerHTML, /沙丘2.*TMDB:693134/);
  assert.match(elements['sc-rh-snapshots-tbody'].innerHTML, /#5/);
  assert.match(elements['sc-rh-snapshot-detail'].innerHTML, /selected/);
  assert.match(elements['sc-rh-snapshot-detail'].innerHTML, /skipped/);

  // Masked config modal leaves credential inputs blank & submits explicit clear_cookie
  sc.openRHProviderModal(sc.state.rhProviders[0]);
  assert.equal(elements['sc-rh-f-cookie'].value, '');
  assert.match(elements['sc-rh-f-cookie-hint'].textContent, /si\*\*\*\*99/);
  elements['sc-rh-f-clear-cookie'].checked = true;
  await sc.saveRHProviderFromModal();
  assert.equal(putBody.clear_cookie, true);

  // Search renders escaped title, score, rule-gate badge, locked unlock button
  await sc.runRHSearch();
  assert.doesNotMatch(elements['sc-rh-results-list'].innerHTML, /<img src=x>/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /评分 140/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /规则通过/);
  assert.match(elements['sc-rh-results-list'].innerHTML, /解锁 \(10 积分\)/);

  // Batch 115 check updates badge to valid
  await sc.check115ForCurrentResults();
  assert.match(elements['sc-rh-results-list'].innerHTML, /115 有效/);

  // Unlock updates locked candidate in place to transferable 115 link
  await sc.unlockRHCandidate(1);
  assert.equal(sc.state.rhCandidates[1].locked, false);
  assert.equal(sc.state.rhCandidates[1].share_url, 'https://115.com/s/swunlocked?password=uk11');

  // Transfer sends candidate to /providers/transfer
  await sc.transferRHCandidate(0, true);
  assert.ok(transferBody && transferBody.dry_run === true);
  assert.equal(transferBody.candidate.share_url, 'https://115.com/s/swok1?password=abcd');
});

test('Phase 2 自动化 tab: safety-stop banner, masked TG/WeCom credentials, numeric_gte Armed/Disarmed + rearm, 4-source votes & CookieCloud redacted summary', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/subscriptions.js'), 'utf8');
  const ids = [
    'sc-panel-automation', 'sc-auto-tg-config-card',
    'sc-auto-sub-tg-tasks', 'sc-auto-sub-tg-keywords', 'sc-auto-sub-wecom-ip',
    'sc-auto-tasks-stop-banner', 'sc-auto-tasks-stop-text',
    'sc-auto-kw-stop-banner', 'sc-auto-kw-stop-text',
    'sc-auto-tg-tasks-enabled', 'sc-auto-tg-kw-enabled', 'sc-auto-tg-proxy',
    'sc-auto-tg-api-id', 'sc-auto-tg-api-hash', 'sc-auto-tg-session',
    'sc-auto-tg-clear-api-id', 'sc-auto-tg-clear-api-hash', 'sc-auto-tg-clear-session', 'sc-auto-tg-clear-proxy',
    'sc-auto-tg-api-id-hint', 'sc-auto-tg-api-hash-hint', 'sc-auto-tg-session-hint', 'sc-auto-tg-proxy-hint',
    'sc-auto-task-modal', 'sc-auto-task-modal-title', 'sc-auto-task-id', 'sc-auto-task-name',
    'sc-auto-task-target-type', 'sc-auto-task-peer-id', 'sc-auto-task-access-hash', 'sc-auto-task-username',
    'sc-auto-task-target-name', 'sc-auto-task-message', 'sc-auto-task-schedule-type', 'sc-auto-task-daily-time',
    'sc-auto-task-interval-value', 'sc-auto-task-interval-unit', 'sc-auto-task-enabled',
    'sc-auto-kw-modal', 'sc-auto-kw-modal-title', 'sc-auto-kw-id', 'sc-auto-kw-name',
    'sc-auto-kw-target-type', 'sc-auto-kw-peer-id', 'sc-auto-kw-access-hash', 'sc-auto-kw-username',
    'sc-auto-kw-target-name', 'sc-auto-kw-match-type', 'sc-auto-kw-keyword', 'sc-auto-kw-response',
    'sc-auto-kw-cooldown', 'sc-auto-kw-threshold', 'sc-auto-kw-priority', 'sc-auto-kw-repeat', 'sc-auto-kw-enabled',
    'sc-auto-tasks-tbody', 'sc-auto-tasks-history-tbody',
    'sc-auto-kw-tbody', 'sc-auto-kw-history-tbody',
    'sc-auto-wecom-current-ip', 'sc-auto-wecom-prev-ip', 'sc-auto-wecom-last-status',
    'sc-auto-wecom-votes', 'sc-auto-wecom-votes-pills',
    'sc-auto-wecom-enabled', 'sc-auto-wecom-alert', 'sc-auto-wecom-cron', 'sc-auto-wecom-mode',
    'sc-auto-wecom-overwrite-box', 'sc-auto-wecom-confirm-overwrite', 'sc-auto-wecom-planned-ips',
    'sc-auto-wecom-webhook', 'sc-auto-wecom-clear-webhook', 'sc-auto-wecom-webhook-hint',
    'sc-auto-wecom-cc-url', 'sc-auto-wecom-cc-uuid', 'sc-auto-wecom-clear-cc-uuid', 'sc-auto-wecom-cc-uuid-hint',
    'sc-auto-wecom-cc-pass', 'sc-auto-wecom-clear-cc-pass', 'sc-auto-wecom-cc-pass-hint',
    'sc-auto-wecom-cc-summary', 'sc-auto-wecom-history-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  let rearmCalled = false;
  let wecomPutBody = null;
  let tgConfigPutBody = null;
  let taskPostBody = null;
  let kwPostBody = null;
  let showConfirmCalls = 0;
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    async showConfirm() {
      showConfirmCalls++;
      return true;
    },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      if (url.endsWith('/automation/tg-tasks/config') && (!opts || !opts.method || opts.method === 'GET')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              tasks_enabled: false,
              tasks_stop_state: 'flood_wait',
              tasks_stop_message: '触发 FloodWait 300s',
              keywords_enabled: false,
              keywords_stop_state: 'permission_denied',
              keywords_stop_message: '群组禁言',
              has_api_id: true,
              api_id_masked: '12****89',
              has_api_hash: true,
              api_hash_masked: 'ab****ef',
              has_session_string: true,
              session_string_masked: '1B****ZZ',
              has_proxy_url: true,
              proxy_url_masked: 'socks5://***@proxy.example.com:1080',
            },
          }),
        };
      }
      if (url.endsWith('/automation/tg-tasks/config') && opts && opts.method === 'PUT') {
        tgConfigPutBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { has_proxy_url: false, proxy_url_masked: '' } }) };
      }
      if (url.endsWith('/automation/tg-tasks/tasks') && opts && opts.method === 'POST') {
        taskPostBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { id: 99 } }) };
      }
      if (url.endsWith('/automation/tg-keywords/rules') && opts && opts.method === 'POST') {
        kwPostBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { id: 100 } }) };
      }
      if (url.endsWith('/automation/tg-tasks/tasks')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              id: 1,
              name: '签到 <script>x</script>',
              target_peer_id: 1001,
              target_name: 'SignBot',
              target_type: 'bot',
              message: '/qd',
              schedule_type: 'daily',
              daily_time: '08:30',
              enabled: true,
              last_status: 'success',
            }],
          }),
        };
      }
      if (url.includes('/automation/tg-tasks/history')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      if (url.endsWith('/automation/tg-keywords/rules')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{
              id: 11,
              name: '积分阈值',
              target_peer_id: 2002,
              target_name: 'SignGroup',
              target_type: 'group',
              match_type: 'numeric_gte',
              keyword: '当前积分',
              response_text: '/redeem',
              cooldown_seconds: 30,
              numeric_threshold: 1000,
              threshold_armed: false,
              last_observed_value: 1200,
              priority: 10,
              enabled: true,
            }],
          }),
        };
      }
      if (url.endsWith('/automation/tg-keywords/rules/11/rearm')) {
        rearmCalled = true;
        return { ok: true, json: async () => ({ status: 'success', data: { id: 11, threshold_armed: true } }) };
      }
      if (url.includes('/automation/tg-keywords/history')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      if (url.endsWith('/automation/wecom-ip/config') && (!opts || !opts.method || opts.method === 'GET')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              enabled: false,
              cron_expr: '*/10 * * * *',
              mode: 'rotate',
              last_detected_ip: '203.0.113.10',
              previous_ip: '203.0.113.5',
              planned_ips: ['203.0.113.10'],
              cookiecloud_url: 'https://cc.example.com',
              has_cookiecloud_uuid: true,
              cookiecloud_uuid_masked: 'uu****99',
              has_cookiecloud_password: true,
              cookiecloud_password_masked: '****',
              has_webhook_url: true,
              webhook_url_masked: 'ht****ok',
              alert_on_change: true,
              last_status: 'changed',
            },
          }),
        };
      }
      if (url.endsWith('/automation/wecom-ip/config') && opts && opts.method === 'PUT') {
        wecomPutBody = JSON.parse(opts.body);
        return { ok: true, json: async () => ({ status: 'success', data: { mode: 'overwrite', planned_ips: ['203.0.113.10'] } }) };
      }
      if (url.endsWith('/automation/wecom-ip/detect')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              consensus_ip: '203.0.113.10',
              votes: { '203.0.113.10': 3 },
              sources: [
                { source: 'https://4.ipw.cn', ip: '203.0.113.10' },
                { source: 'https://myip.ipip.net', ip: '203.0.113.10' },
                { source: 'https://ddns.oray.com/checkip', ip: '203.0.113.10' },
                { source: 'https://ip.3322.net', error: 'timeout' },
              ],
            },
          }),
        };
      }
      if (url.endsWith('/automation/wecom-ip/cookiecloud/test')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              ok: true,
              domain: 'work.weixin.qq.com',
              cookie_count: 4,
              latest_expiry: '2027-01-01T00:00:00Z',
              message: 'CookieCloud 解密成功，发现 4 条有效 Cookie',
            },
          }),
        };
      }
      if (url.includes('/automation/wecom-ip/history')) {
        return { ok: true, json: async () => ({ status: 'success', data: [] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  await sc.loadAutomationTab();

  // Safety stop banners visible & credentials masked (never backfilled into inputs)
  assert.equal(elements['sc-auto-tasks-stop-banner'].classList.contains('hidden'), false);
  assert.match(elements['sc-auto-tasks-stop-text'].textContent, /flood_wait/);
  assert.equal(elements['sc-auto-kw-stop-banner'].classList.contains('hidden'), false);
  assert.match(elements['sc-auto-kw-stop-text'].textContent, /permission_denied/);
  assert.equal(elements['sc-auto-tg-api-id'].value, '');
  assert.equal(elements['sc-auto-tg-api-hash'].value, '');
  assert.equal(elements['sc-auto-tg-session'].value, '');
  assert.match(elements['sc-auto-tg-api-id-hint'].textContent, /12\*\*\*\*89/);

  // XSS escaped in tasks table
  assert.doesNotMatch(elements['sc-auto-tasks-tbody'].innerHTML, /<script>/);
  assert.match(elements['sc-auto-tasks-tbody'].innerHTML, /&lt;script&gt;/);

  // Disarmed pill + manual rearm button for numeric_gte rule
  assert.match(elements['sc-auto-kw-tbody'].innerHTML, /Disarmed/);
  assert.match(elements['sc-auto-kw-tbody'].innerHTML, /重武装/);
  await sc.rearmAutoKeywordRule(11);
  assert.equal(rearmCalled, true);

  // WeCom 4-source vote breakdown pills + overwrite confirmation + CookieCloud redacted summary
  await sc.detectAutoWeComIP();
  assert.equal(elements['sc-auto-wecom-votes'].classList.contains('hidden'), false);
  assert.match(elements['sc-auto-wecom-votes-pills'].innerHTML, /203\.0\.113\.10/);
  assert.match(elements['sc-auto-wecom-votes-pills'].innerHTML, /3 票/);

  elements['sc-auto-wecom-mode'].value = 'overwrite';
  elements['sc-auto-wecom-confirm-overwrite'].checked = true;
  await sc.saveAutoWeComConfig();
  assert.equal(wecomPutBody.mode, 'overwrite');
  assert.equal(wecomPutBody.confirm_overwrite, true);

  await sc.testAutoCookieCloud();
  assert.match(elements['sc-auto-wecom-cc-summary'].innerHTML, /4 条有效 Cookie/);
  assert.match(elements['sc-auto-wecom-cc-summary'].innerHTML, /2027-01-01/);

  // P1-5 regression: proxy_url is never backfilled in plaintext and supports masked hint + clear_proxy_url
  assert.equal(elements['sc-auto-tg-proxy'].value, '');
  assert.match(elements['sc-auto-tg-proxy-hint'].textContent, /socks5:\/\/\*\*\*@proxy\.example\.com:1080/);
  elements['sc-auto-tg-clear-proxy'].checked = true;
  await sc.saveAutoTGConfig(false, false);
  assert.equal(tgConfigPutBody.clear_proxy_url, true);

  // P1-1 regression: 64-bit signed target_access_hash & target_peer_id preserved as exact decimal strings
  sc.openAutoTaskModal({
    name: 'BigIntTask',
    target_type: 'bot',
    target_peer_id: '9007199254740993',
    target_access_hash: '9223372036854775807',
    message: '/qd',
    schedule_type: 'daily',
    daily_time: '08:30',
  });
  await sc.saveAutoTaskFromModal();
  assert.equal(taskPostBody.target_peer_id, '9007199254740993');
  assert.equal(taskPostBody.target_access_hash, '9223372036854775807');

  sc.openAutoKeywordModal({
    name: 'BigIntKw',
    target_type: 'group',
    target_peer_id: '1002345678901',
    target_access_hash: '-7319283746519283741',
    match_type: 'contains',
    keyword: 'hi',
    response_text: 'yo',
  });
  await sc.saveAutoKeywordFromModal();
  assert.equal(kwPostBody.target_peer_id, '1002345678901');
  assert.equal(kwPostBody.target_access_hash, '-7319283746519283741');

  // Verify delete buttons route through native showConfirm
  await sc.deleteAutoScheduledTask(1);
  await sc.deleteAutoKeywordRule(11);
  assert.equal(showConfirmCalls, 2);
});
