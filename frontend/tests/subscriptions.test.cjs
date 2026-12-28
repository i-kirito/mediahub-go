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

test('Subscription Center template, CSS and layout sidebar entry exist without adding /downloads routes', () => {
  const tpl = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');
  const css = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const layout = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');

  assert.match(tpl, /data-sc-tab="contents"/);
  assert.match(tpl, /data-sc-tab="templates"/);
  assert.match(tpl, /data-sc-tab="popular"/);
  assert.match(tpl, /data-sc-tab="mp-import"/);
  assert.match(tpl, /subscriptions\.js/);
  assert.doesNotMatch(tpl, /\/api\/download-center/);
  assert.match(css, /--sc-surface-low/);
  assert.match(css, /\.dark\s*\{/);
  assert.match(layout, /href="\/subscriptions"/);
});
