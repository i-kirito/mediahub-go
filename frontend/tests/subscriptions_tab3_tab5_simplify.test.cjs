const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');

function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function makeElement(id, initial) {
  const classes = new Set((initial && initial.classes) || []);
  return {
    id,
    value: (initial && initial.value) || '',
    checked: Boolean(initial && initial.checked),
    disabled: Boolean(initial && initial.disabled),
    textContent: '',
    innerHTML: '',
    placeholder: '',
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

test('Tab 3 & Tab 5 simplification: bento-v13 cache bump, zero active backdrop-filter, clean template structure', () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');

  // 1. Cache-busting version bumped to bento-v13
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v13/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v13/);
  assert.doesNotMatch(tpl, /-bento-v12\b/);

  // 2. Strictly zero active non-none backdrop-filter in subscriptions.css
  const activeBackdrop = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must have zero active non-none backdrop-filter');

  // 3. Tab 3 top bar & catalog slimming
  const tab3 = tpl.slice(tpl.indexOf('id="sc-panel-popular"'), tpl.indexOf('id="sc-panel-pt"'));
  const tab3Head = tab3.slice(0, tab3.indexOf('class="sc-sources-shell'));
  assert.match(tab3Head, /id="sc-pop-enabled"/);
  assert.match(tab3Head, /id="sc-btn-popular-sync-charts"/);
  assert.match(tab3Head, /id="sc-btn-popular-run"/);
  assert.doesNotMatch(tab3Head, /id="sc-btn-popular-refresh-charts"/, 'redundant refresh button must be merged into sync');
  assert.doesNotMatch(tab3Head, /id="sc-btn-popular-save"/, 'top-bar manual save button must be moved into advanced fold');
  assert.doesNotMatch(tab3Head, /默认每 6 小时 · 跳过已有/, 'redundant header schedule chip must be removed');
  assert.doesNotMatch(tab3, /<h3[^>]*>FBZ 排行榜榜单/, 'redundant secondary heading must be removed');

  const tab3Fold = tab3.slice(tab3.indexOf('class="sc-advanced-fold"'));
  assert.match(tab3Fold, /id="sc-btn-popular-save"[\s\S]*保存策略/, 'advanced fold must include standalone 保存策略 button');

  // 4. Tab 5 plain-language subtitles
  const tab5 = tpl.slice(tpl.indexOf('id="sc-panel-providers"'));
  assert.match(tab5, /按优先级自动检索与转存，凭据加密存储/);
  assert.match(tab5, /跨源聚合检索与一键 115 转存/);
  assert.doesNotMatch(tab5, /AES-256-GCM|Phase 1A 规则门控/);
});

test('Tab 3 simplification runtime: 0 exposed inputs, gear inline drawer save, search keeps source_plugin, toggle & collect preserve thresholds', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const ids = [
    'sc-pop-enabled', 'sc-pop-skip-lib', 'sc-pop-skip-exist',
    'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add',
    'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-pop-catalog-meta', 'sc-pop-filter-pills', 'sc-pop-chart-search',
    'sc-pop-sources-grid', 'sc-pop-runs-tbody', 'sc-btn-popular-sync-charts',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  const syntheticCharts = Array.from({ length: 36 }, (_, i) => ({
    chart_key: `fbz_chart_${i + 1}`,
    name: `FBZ 精选榜单 ${i + 1}`,
    source_plugin: 'fbz.cloud.charts',
    description: `精选影视榜单简介第 ${i + 1} 号，悬停可看全文`,
    kind: i % 3 === 0 ? 'movie' : (i % 3 === 1 ? 'tv' : 'mixed'),
    item_count: 20 + i,
    synced_at: '2026-12-30T14:25:00Z',
    config: i === 2
      ? { enabled: true, min_rating: 7.8, min_year: 2023, max_items: 35 }
      : { enabled: i < 2, min_rating: 0, min_year: 0, max_items: 20 },
  }));

  const calls = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=csrf-tab3-test',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-source-card]') {
          // Simulate collapsed cards: only enabled checkbox exists, NO threshold inputs in DOM
          return syntheticCharts.map(ch => ({
            getAttribute(attr) { return attr === 'data-sc-source-card' ? ch.chart_key : ''; },
            querySelector(q) {
              if (q === '[data-sc-src-field="enabled"]') {
                return { checked: ch.config.enabled };
              }
              return null;
            },
          }));
        }
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      calls.push({ url, method, body });
      if (url.includes('/popular/charts/sync') && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              sync: { charts_updated: 36, entries_written: 720 },
              catalog: {
                fbz_configured: true,
                fbz_available: true,
                fetched_at: '2026-12-30T15:05:00Z',
                limit_max: 100,
                charts: syntheticCharts,
                config: {
                  enabled: true,
                  cron_expr: '0 */6 * * *',
                  interval_minutes: 360,
                  max_add_per_run: 10,
                  skip_in_library: true,
                  skip_existing_subscription: true,
                  sources: {
                    fbz_chart_3: { enabled: true, min_rating: 7.8, min_year: 2023, max_items: 35 },
                  },
                },
              },
            },
          }),
        };
      }
      if (url.includes('/popular/charts/toggle') && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              chart_key: body.chart_key,
              auto_enabled_scheduler: false,
              source: {
                enabled: body.enabled,
                min_rating: body.min_rating,
                min_year: body.min_year,
                max_items: body.max_items,
              },
              config: { enabled: true },
            },
          }),
        };
      }
      if (url.includes('/popular/charts') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              fbz_configured: true,
              fbz_available: true,
              fetched_at: '2026-12-30T14:25:00Z',
              limit_max: 100,
              charts: syntheticCharts,
              config: {
                enabled: true,
                cron_expr: '0 */6 * * *',
                interval_minutes: 360,
                max_add_per_run: 10,
                skip_in_library: true,
                skip_existing_subscription: true,
                sources: {
                  fbz_chart_3: { enabled: true, min_rating: 7.8, min_year: 2023, max_items: 35 },
                },
              },
            },
          }),
        };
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
  assert.equal(sc.state.pageSize, 36, 'Tab 1 state.pageSize must remain 36');

  await sc.loadPopularTab(false);

  // 1. Single-line concise meta without FBZ 实时榜单 pill
  assert.equal(elements['sc-pop-catalog-meta'].textContent, '36 个榜单 · 已开启 3 个 · 同步于 14:25');
  assert.doesNotMatch(elements['sc-pop-catalog-meta'].innerHTML, /FBZ 实时榜单/);

  // 2. Default 36 cards have 0 exposed number inputs, never print fbz.cloud.charts or per-card sync timestamp
  const gridHTML = elements['sc-pop-sources-grid'].innerHTML;
  assert.equal((gridHTML.match(/data-sc-source-card="/g) || []).length, 36);
  assert.doesNotMatch(gridHTML, /<input[^>]+type="number"/, 'must have 0 exposed threshold inputs by default');
  assert.doesNotMatch(gridHTML, /fbz\.cloud\.charts/, 'must not print fbz.cloud.charts 36 times on cards');
  assert.doesNotMatch(gridHTML, /同步 2026-/, 'must not print per-card sync timestamp');

  // 3. Only chart 3 (non-default threshold) shows summary param badge
  const paramBadges = gridHTML.match(/class="sc-source-param-badge"/g) || [];
  assert.equal(paramBadges.length, 1, 'only non-default chart should show summary param badge');
  assert.match(gridHTML, /≥7\.8分 · ≥2023年 · 限35条/);

  // 4. Searching by source_plugin (fbz.cloud.charts) still matches all 36 charts
  sc.setPopularSearch('fbz.cloud.charts');
  assert.equal((elements['sc-pop-sources-grid'].innerHTML.match(/data-sc-source-card="/g) || []).length, 36);
  sc.setPopularSearch('');

  // 5. CRITICAL ANTI-REGRESSION: toggling a collapsed card MUST NOT reset min_rating / min_year / max_items to 0 / 0 / 20
  const collapsedCardEl = {
    querySelector() { return null; }, // drawer collapsed -> no inputs in DOM
  };
  const mockCheckbox = {
    checked: false,
    disabled: false,
    closest(sel) { return sel === '[data-sc-source-card]' ? collapsedCardEl : null; },
  };
  await sc.togglePopularChart('fbz_chart_3', false, mockCheckbox);
  const toggleCall = calls.find(c => c.url.endsWith('/popular/charts/toggle') && c.body.chart_key === 'fbz_chart_3');
  assert.ok(toggleCall, 'togglePopularChart must POST /popular/charts/toggle');
  assert.equal(toggleCall.body.enabled, false);
  assert.equal(toggleCall.body.min_rating, 7.8, 'must preserve min_rating when drawer is collapsed');
  assert.equal(toggleCall.body.min_year, 2023, 'must preserve min_year when drawer is collapsed');
  assert.equal(toggleCall.body.max_items, 35, 'must preserve max_items when drawer is collapsed');

  // 6. collectPopularConfig() MUST ALSO preserve collapsed cards' custom thresholds
  const collected = sc.collectPopularConfig();
  assert.equal(collected.sources.fbz_chart_3.min_rating, 7.8);
  assert.equal(collected.sources.fbz_chart_3.min_year, 2023);
  assert.equal(collected.sources.fbz_chart_3.max_items, 35);

  // 7. Expanding gear shows inline drawer for ONLY that card, and savePopularChartParams persists & collapses
  sc.togglePopularChartParams('fbz_chart_1');
  const expandedHTML = elements['sc-pop-sources-grid'].innerHTML;
  assert.equal((expandedHTML.match(/data-sc-pop-drawer="/g) || []).length, 1);
  assert.match(expandedHTML, /data-sc-pop-gear="fbz_chart_1" aria-expanded="true"/);
  assert.match(expandedHTML, /data-sc-pop-gear="fbz_chart_2" aria-expanded="false"/);
  const fakeExpandedCard = {
    querySelector(sel) {
      if (sel === '[data-sc-src-field="min_rating"]') return { value: '8.2' };
      if (sel === '[data-sc-src-field="min_year"]') return { value: '2025' };
      if (sel === '[data-sc-src-field="max_items"]') return { value: '15' };
      return null;
    },
  };
  const fakeSaveBtn = {
    disabled: false,
    closest(sel) { return sel === '[data-sc-source-card]' ? fakeExpandedCard : null; },
  };
  await sc.savePopularChartParams('fbz_chart_1', fakeSaveBtn);
  const paramSaveCall = calls.filter(c => c.url.endsWith('/popular/charts/toggle')).pop();
  assert.equal(paramSaveCall.body.chart_key, 'fbz_chart_1');
  assert.equal(paramSaveCall.body.min_rating, 8.2);
  assert.equal(paramSaveCall.body.min_year, 2025);
  assert.equal(paramSaveCall.body.max_items, 15);
  assert.equal(paramSaveCall.body.auto_enable_scheduler, false);
  assert.doesNotMatch(elements['sc-pop-sources-grid'].innerHTML, /data-sc-pop-drawer="/, 'drawer should collapse after saving params');
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /≥8\.2分 · ≥2025年 · 限15条/);

  // 8. Merged sync button refreshes catalog cleanly
  await sc.syncFBZPopularCharts();
  assert.ok(calls.some(c => c.url.endsWith('/popular/charts/sync') && c.method === 'POST'));
  assert.equal(elements['sc-pop-catalog-meta'].textContent, '36 个榜单 · 已开启 3 个 · 同步于 15:05');
});

test('Tab 5 simplification runtime: 0 exposed inputs, enabled pinned, disabled fold memory & no red error bloat, legacy plugin modal + external field restore', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const ids = [
    'sc-rh-providers-grid', 'sc-rh-search-provider-chips', 'sc-rh-selected-count', 'sc-rh-unsaved-badge',
    'sc-rh-verify-summary', 'sc-rh-provider-modal', 'sc-rh-modal-title', 'sc-rh-modal-error-banner',
    'sc-rh-f-key', 'sc-rh-f-enabled', 'sc-rh-f-enabled-label',
    'sc-rh-wrap-base-url', 'sc-rh-f-base-url', 'sc-rh-f-base-url-label',
    'sc-rh-wrap-creds', 'sc-rh-wrap-advanced',
    'sc-rh-legacy-fields', 'sc-rh-f-legacy-priority', 'sc-rh-wrap-legacy-credit', 'sc-rh-f-legacy-credit',
    'sc-rh-f-mirrors', 'sc-rh-f-proxy-url', 'sc-rh-f-username', 'sc-rh-f-priority', 'sc-rh-f-max-credit',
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
  elements['sc-rh-legacy-fields'].classList.add('hidden');
  elements['sc-rh-wrap-legacy-credit'].classList.add('hidden');
  elements['sc-rh-modal-error-banner'].classList.add('hidden');

  let sourcesData = [
    { key: 'aiying', name: '爱影', enabled: true, priority: 10, max_credit: 0, legacy: true },
    { key: 'hdhive', name: '影巢', enabled: true, priority: 20, max_credit: 50, legacy: true },
    { key: 'tg_monitor', name: 'TG', enabled: true, priority: 30, max_credit: 0, legacy: true },
    { key: 'hhkan', name: '好好看 (HHKan)', enabled: true, priority: 40, max_credit: 0, legacy: false },
    { key: 'framehdr', name: '帧影 (FrameHDR)', enabled: true, priority: 50, max_credit: 0, legacy: false },
    { key: 'mikan', name: '蜜柑计划', enabled: false, priority: 60, max_credit: 0, legacy: false },
    { key: 'dian115', name: '癫影', enabled: false, priority: 70, max_credit: 0, legacy: false },
    { key: 'guanying', name: '观影', enabled: false, priority: 80, max_credit: 0, legacy: false },
    { key: 'wn4k', name: '玩偶4K', enabled: false, priority: 90, max_credit: 0, legacy: false },
    { key: 'quanyibao', name: '全意宝', enabled: false, priority: 100, max_credit: 0, legacy: false },
    { key: 'juying', name: '聚影', enabled: false, priority: 110, max_credit: 0, legacy: false },
    { key: 'sidhub', name: 'SidHub', enabled: false, priority: 120, max_credit: 0, legacy: false },
    { key: 'gimy', name: '剧迷', enabled: false, priority: 130, max_credit: 0, legacy: false },
  ];

  const longError = 'Cloudflare 522 connection timed out after 30000ms while contacting upstream origin endpoint';
  const providersData = sourcesData.filter(s => !s.legacy).map(s => ({
    provider_key: s.key,
    display_name: s.name,
    base_url: s.key === 'hhkan' ? '' : `https://${s.key}.example.com`,
    enabled: s.enabled,
    priority: s.priority,
    max_credit: s.max_credit,
    has_cookie: s.key === 'framehdr',
    cookie_masked: s.key === 'framehdr' ? 'fh****99' : '',
    capabilities: { search: true, ping: true, checkin: s.key === 'framehdr' || s.key === 'dian115', requires_tmdb: true },
    last_status: s.enabled ? (s.key === 'framehdr' ? 'ok' : '') : 'error',
    last_error: s.enabled ? '' : longError,
  }));

  const putCalls = [];
  const docListeners = {};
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
        docListeners[type] = docListeners[type] || [];
        docListeners[type].push(fn);
      },
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      if (method === 'PUT') putCalls.push({ url, body });
      if (url.endsWith('/sources') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', items: sourcesData }) };
      }
      if (url.endsWith('/sources') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', items: sourcesData }) };
      }
      if (url.endsWith('/providers') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: providersData }) };
      }
      if (url.includes('/providers/') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: {} }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  await sc.loadRHProviders();

  const html = elements['sc-rh-providers-grid'].innerHTML;

  // 1. Zero exposed priority/credit inputs and zero noise badges
  assert.doesNotMatch(html, /<input[^>]+type="number"/, 'must have 0 exposed number inputs on provider cards');
  assert.doesNotMatch(html, /data-sc-source-priority|data-sc-source-credit|data-sc-rh-action="priority"/);
  for (const noise of ['>插件源<', '>在插件中心配置<', '>未检测<', '>未配置凭据<', '>支持签到<', '>TMDB索引<', '>内置协议免鉴权<', 'fh****99']) {
    assert.equal(html.includes(noise), false, `provider card must not render noise badge ${noise}`);
  }

  // 2. Enabled cards pinned before disabled fold; fold is closed by default
  const foldStart = html.indexOf('<details class="sc-rh-disabled-fold"');
  assert.ok(foldStart > 0, 'disabled fold must appear after enabled cards');
  const enabledRegion = html.slice(0, foldStart);
  const disabledRegion = html.slice(foldStart);

  assert.equal((enabledRegion.match(/class="sc-rh-provider-card is-enabled"/g) || []).length, 5);
  assert.equal((disabledRegion.match(/class="sc-rh-provider-card is-disabled-compact"/g) || []).length, 8);
  assert.match(disabledRegion, /<details class="sc-rh-disabled-fold">/); // NOT open by default
  assert.match(disabledRegion, /已停用资源源（8 个）/);

  // 3. Enabled cards keep Pxx priority, max 1 status chip + hdhive credit chip, compact actions
  assert.match(enabledRegion, />P10</);
  assert.match(enabledRegion, /上限 50 积分/);
  assert.match(enabledRegion, /data-sc-rh-action="ping" data-sc-rh-key="framehdr"/);
  assert.match(enabledRegion, /data-sc-rh-action="checkin" data-sc-rh-key="framehdr"/);
  assert.match(enabledRegion, /data-sc-rh-action="config" data-sc-rh-key="aiying"/);

  // 4. Disabled cards hide red error text (only keep title tooltip), have ONLY 配置 button (no ping/checkin)
  assert.doesNotMatch(disabledRegion, /sc-rh-card-error|sc-danger-text/, 'disabled cards must not render visible red error blocks');
  assert.match(disabledRegion, new RegExp(`title="${longError.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}"`), 'disabled card preserves error via title tooltip');
  assert.doesNotMatch(disabledRegion, /data-sc-rh-action="ping"/, 'disabled cards must not render ping action');
  assert.doesNotMatch(disabledRegion, /data-sc-rh-action="checkin"/, 'disabled cards must not render checkin action');
  assert.equal((disabledRegion.match(/data-sc-rh-action="config"/g) || []).length, 8);

  // 5. state.rhDisabledFoldOpen remembers expanded state across re-render
  sc.state.rhDisabledFoldOpen = true;
  sc.renderRHProviders();
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /<details class="sc-rh-disabled-fold" open>/);

  // 6. Auto-expands disabled fold when 0 enabled sources
  sc.state.rhDisabledFoldOpen = false;
  sourcesData = sourcesData.map(s => Object.assign({}, s, { enabled: false }));
  await sc.loadRHProviders();
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /<details class="sc-rh-disabled-fold" open>/);
  assert.match(elements['sc-rh-providers-grid'].innerHTML, /已停用资源源（13 个）/);

  // 7. Legacy plugin-source modal mode: aiying hides credit limit; hdhive shows credit limit & saves PUT /sources
  sc.openRHProviderModal({ key: 'aiying', name: '爱影', enabled: true, priority: 10, max_credit: 0, legacy: true });
  assert.equal(elements['sc-rh-legacy-fields'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-legacy-credit'].classList.contains('hidden'), true, 'aiying must hide credit limit');
  assert.equal(elements['sc-rh-wrap-base-url'].classList.contains('hidden'), true);
  assert.equal(elements['sc-rh-wrap-creds'].classList.contains('hidden'), true);
  assert.equal(elements['sc-rh-wrap-advanced'].classList.contains('hidden'), true);

  sc.openRHProviderModal({ key: 'hdhive', name: '影巢', enabled: true, priority: 20, max_credit: 50, legacy: true });
  assert.equal(elements['sc-rh-legacy-fields'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-legacy-credit'].classList.contains('hidden'), false, 'hdhive must show credit limit');
  elements['sc-rh-f-legacy-priority'].value = '15';
  elements['sc-rh-f-legacy-credit'].value = '80';
  elements['sc-rh-f-enabled'].checked = true;
  await sc.saveRHProviderFromModal();
  const legacyPut = putCalls.find(c => c.url.endsWith('/sources'));
  assert.ok(legacyPut, 'saving legacy plugin source must call PUT /sources');
  assert.deepEqual(legacyPut.body, { key: 'hdhive', enabled: true, priority: 15, max_credit: 80 });

  // 8. Switching from legacy back to hhkan and then external mikan restores ALL fields + shows last_error banner
  const hhkanProv = providersData.find(p => p.provider_key === 'hhkan');
  sc.openRHProviderModal(hhkanProv);
  assert.equal(elements['sc-rh-legacy-fields'].classList.contains('hidden'), true);
  assert.equal(elements['sc-rh-wrap-base-url'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-creds'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-advanced'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-hhkan-fields'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-cookie'].classList.contains('hidden'), true);

  const mikanProv = providersData.find(p => p.provider_key === 'mikan');
  sc.openRHProviderModal(mikanProv);
  assert.equal(elements['sc-rh-legacy-fields'].classList.contains('hidden'), true);
  assert.equal(elements['sc-rh-wrap-base-url'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-creds'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-wrap-advanced'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-hhkan-fields'].classList.contains('hidden'), true);
  for (const id of ['sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit', 'sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-api-creds']) {
    assert.equal(elements[id].classList.contains('hidden'), false, `${id} must be restored when switching back to external provider`);
  }
  assert.equal(elements['sc-rh-modal-error-banner'].classList.contains('hidden'), false, 'config modal must display last_error for errored provider');
  assert.match(elements['sc-rh-modal-error-banner'].textContent, /Cloudflare 522/);
});

test('PR #113 P1 #1 regression: popularParamDrafts isolates unsaved inputs, close clears draft, failed save never pollutes persisted state or badges', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const ids = [
    'sc-root',
    'sc-pop-enabled', 'sc-pop-skip-lib', 'sc-pop-skip-exist',
    'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add',
    'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-pop-catalog-meta', 'sc-pop-filter-pills', 'sc-pop-chart-search',
    'sc-pop-sources-grid', 'sc-pop-runs-tbody', 'sc-btn-popular-sync-charts',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  const docListeners = {};
  const apiCalls = [];
  let failNextToggle = false;

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=csrf-p1-draft',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-source-card]') {
          return [{
            getAttribute(attr) { return attr === 'data-sc-source-card' ? 'chart_draft' : ''; },
            querySelector(q) {
              if (q === '[data-sc-src-field="enabled"]') return { checked: false };
              if (q === '[data-sc-src-field="min_rating"]') return { value: '9.1' };
              if (q === '[data-sc-src-field="min_year"]') return { value: '2025' };
              if (q === '[data-sc-src-field="max_items"]') return { value: '45' };
              return null;
            },
          }];
        }
        return [];
      },
      addEventListener(type, fn) {
        docListeners[type] = docListeners[type] || [];
        docListeners[type].push(fn);
      },
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url.endsWith('/popular/charts/toggle')) {
        if (failNextToggle) {
          return { ok: false, status: 500, json: async () => ({ status: 'error', message: '模拟保存失败' }) };
        }
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              chart_key: body.chart_key,
              auto_enabled_scheduler: false,
              source: {
                enabled: body.enabled,
                min_rating: body.min_rating,
                min_year: body.min_year,
                max_items: body.max_items,
              },
              config: { enabled: true },
            },
          }),
        };
      }
      if (url.endsWith('/popular/config') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: body }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.state.popularCatalog = { fbz_configured: true, fbz_available: true, limit_max: 100 };
  sc.state.popularCharts = [{
    chart_key: 'chart_draft',
    name: '草稿隔离测试榜',
    kind: 'movie',
    item_count: 30,
    config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
  }];
  sc.state.popularConfig = {
    enabled: true,
    cron_expr: '0 */6 * * *',
    interval_minutes: 360,
    max_add_per_run: 10,
    skip_in_library: true,
    skip_existing_subscription: true,
    sources: {
      chart_draft: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
    },
  };

  // 1. Expand drawer and dispatch input + change events: ONLY popularParamDrafts is written
  sc.togglePopularChartParams('chart_draft');
  const dispatchFieldEvent = (type, field, value) => {
    const target = {
      value: String(value),
      hasAttribute(attr) { return attr === 'data-sc-src-field'; },
      getAttribute(attr) {
        if (attr === 'data-sc-src-field') return field;
        if (attr === 'data-sc-chart-key') return 'chart_draft';
        return '';
      },
    };
    (docListeners[type] || []).forEach(fn => fn({ target }));
  };
  dispatchFieldEvent('input', 'min_rating', '9.1');
  dispatchFieldEvent('change', 'min_year', '2025');
  dispatchFieldEvent('change', 'max_items', '45');

  assert.deepEqual({ ...sc.state.popularParamDrafts.chart_draft }, { min_rating: 9.1, min_year: 2025, max_items: 45 });
  assert.deepEqual({ ...sc.state.popularConfig.sources.chart_draft }, { enabled: false, min_rating: 0, min_year: 0, max_items: 20 }, 'input/change must NEVER mutate persisted popularConfig.sources');
  assert.deepEqual({ ...sc.state.popularCharts[0].config }, { enabled: false, min_rating: 0, min_year: 0, max_items: 20 }, 'input/change must NEVER mutate persisted ch.config');

  // Re-rendering while drawer is open keeps draft inside inputs but does NOT show custom param badge
  sc.renderPopularChartsGrid();
  const openHTML = elements['sc-pop-sources-grid'].innerHTML;
  assert.doesNotMatch(openHTML, /sc-source-param-badge/, 'unsaved draft must NEVER display custom param badge');
  assert.match(openHTML, /value="9\.1"/);
  assert.match(openHTML, /value="2025"/);
  assert.match(openHTML, /value="45"/);

  // 2. collectPopularConfig() and togglePopularChart() while draft exists MUST send ONLY persisted values
  const collectedBeforeClose = sc.collectPopularConfig();
  assert.equal(collectedBeforeClose.sources.chart_draft.min_rating, 0);
  assert.equal(collectedBeforeClose.sources.chart_draft.min_year, 0);
  assert.equal(collectedBeforeClose.sources.chart_draft.max_items, 20);

  const mockSwitch = {
    checked: true,
    disabled: false,
    closest() {
      return {
        querySelector(q) {
          if (q === '[data-sc-src-field="min_rating"]') return { value: '9.1' };
          return null;
        },
      };
    },
  };
  await sc.togglePopularChart('chart_draft', true, mockSwitch);
  const toggleCall = apiCalls.filter(c => c.url.endsWith('/popular/charts/toggle')).pop();
  assert.equal(toggleCall.body.min_rating, 0, 'togglePopularChart must NOT silently persist unsaved draft min_rating');
  assert.equal(toggleCall.body.min_year, 0, 'togglePopularChart must NOT silently persist unsaved draft min_year');
  assert.equal(toggleCall.body.max_items, 20, 'togglePopularChart must NOT silently persist unsaved draft max_items');

  // 3. Closing drawer via 「收起」 clears popularParamDrafts and leaves no badge
  sc.closePopularChartParams('chart_draft');
  assert.equal(sc.state.popularParamDrafts.chart_draft, undefined, 'closing drawer must delete popularParamDrafts[key]');
  assert.doesNotMatch(elements['sc-pop-sources-grid'].innerHTML, /sc-source-param-badge/);

  // 4. Failed save must NEVER pollute persisted state, badge, or subsequent PUT /popular/config
  sc.togglePopularChartParams('chart_draft');
  sc.syncPopularDraftInput('chart_draft', 'min_rating', '8.6');
  failNextToggle = true;
  const failBtn = { disabled: false };
  await sc.savePopularChartParams('chart_draft', failBtn);
  assert.equal(failBtn.disabled, false);
  assert.equal(sc.state.popularConfig.sources.chart_draft.min_rating, 0, 'failed save must not mutate popularConfig.sources');
  assert.equal(sc.state.popularCharts[0].config.min_rating, 0, 'failed save must not mutate ch.config');
  sc.renderPopularChartsGrid();
  assert.doesNotMatch(elements['sc-pop-sources-grid'].innerHTML, /sc-source-param-badge/, 'failed save must not display badge');

  await sc.savePopularConfig();
  const putCfgCall = apiCalls.filter(c => c.url.endsWith('/popular/config') && c.method === 'PUT').pop();
  assert.equal(putCfgCall.body.sources.chart_draft.min_rating, 0, 'PUT /popular/config after failed param save must not silently persist draft');

  // 5. Successful save persists to sources & ch.config, clears draft, closes drawer, renders badge
  failNextToggle = false;
  await sc.savePopularChartParams('chart_draft', failBtn);
  assert.equal(sc.state.popularConfig.sources.chart_draft.min_rating, 8.6);
  assert.equal(sc.state.popularCharts[0].config.min_rating, 8.6);
  assert.equal(sc.state.popularParamDrafts.chart_draft, undefined, 'successful save must clear draft');
  assert.equal(sc.state.popularExpandedKeys.has('chart_draft'), false);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /≥8\.6分/);
});

test('PR #113 P1 #2 regression: savePopularChartParams enforces popularTogglingKeys mutex, syncChartToggleCheckboxDOM, popularMutationSeq, and post-await chart lookup', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const ids = [
    'sc-pop-enabled', 'sc-pop-skip-lib', 'sc-pop-skip-exist',
    'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add',
    'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-pop-catalog-meta', 'sc-pop-filter-pills', 'sc-pop-chart-search',
    'sc-pop-sources-grid', 'sc-pop-runs-tbody', 'sc-btn-popular-sync-charts',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  let activeCheckboxes = [];
  let activeSaveBtns = [];
  let rawGridHTML = '';
  Object.defineProperty(elements['sc-pop-sources-grid'], 'innerHTML', {
    get() { return rawGridHTML; },
    set(html) {
      rawGridHTML = String(html || '');
      activeCheckboxes = [];
      activeSaveBtns = [];
      const cbRe = /<input type="checkbox" data-sc-src-field="enabled" data-sc-chart-key="([^"]+)"([^>]*)>/g;
      let m;
      while ((m = cbRe.exec(rawGridHTML)) !== null) {
        const key = m[1];
        const attrs = m[2];
        activeCheckboxes.push({
          checked: /\bchecked\b/.test(attrs),
          disabled: /\bdisabled\b/.test(attrs),
          getAttribute(attr) { return attr === 'data-sc-chart-key' ? key : ''; },
        });
      }
      const btnRe = /<button[^>]*data-sc-pop-params-save="([^"]+)"([^>]*)>/g;
      while ((m = btnRe.exec(rawGridHTML)) !== null) {
        const key = m[1];
        const attrs = m[2];
        activeSaveBtns.push({
          disabled: /\bdisabled\b/.test(attrs),
          getAttribute(attr) { return attr === 'data-sc-pop-params-save' ? key : ''; },
        });
      }
    },
  });

  const makeDeferred = () => {
    let resolve, reject;
    const promise = new Promise((res, rej) => { resolve = res; reject = rej; });
    return { promise, resolve, reject };
  };

  const pendingToggleCalls = [];
  const pendingPutConfigCalls = [];

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=csrf-p1-mutex',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-source-card] input[data-sc-src-field="enabled"]') return activeCheckboxes;
        if (sel === '[data-sc-pop-params-save]') return activeSaveBtns;
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      if (url.endsWith('/popular/charts/toggle') && method === 'POST') {
        const d = makeDeferred();
        pendingToggleCalls.push({ deferred: d, body });
        return d.promise;
      }
      if (url.endsWith('/popular/config') && method === 'PUT') {
        const d = makeDeferred();
        pendingPutConfigCalls.push({ deferred: d, body });
        return d.promise;
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.state.popularCatalog = { fbz_configured: true, fbz_available: true, limit_max: 100 };
  const oldChartObj = {
    chart_key: 'chart_a',
    name: '并发测试榜 A',
    kind: 'movie',
    item_count: 25,
    config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
  };
  sc.state.popularCharts = [oldChartObj];
  sc.state.popularConfig = {
    enabled: true,
    cron_expr: '0 */6 * * *',
    interval_minutes: 360,
    max_add_per_run: 10,
    skip_in_library: true,
    skip_existing_subscription: true,
    sources: {
      chart_a: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
    },
  };

  sc.togglePopularChartParams('chart_a');
  sc.syncPopularDraftInput('chart_a', 'min_rating', '8.8');
  const cbBefore = activeCheckboxes[0];
  const seqBefore = sc.state.popularMutationSeq;

  // 1. Start savePopularChartParams: must lock popularTogglingKeys, increment popularMutationSeq, and disable checkbox
  const saveBtn1 = { disabled: false };
  const pSave1 = sc.savePopularChartParams('chart_a', saveBtn1);
  assert.equal(sc.state.popularTogglingKeys.has('chart_a'), true, 'savePopularChartParams must acquire popularTogglingKeys mutex');
  assert.equal(sc.state.popularMutationSeq, seqBefore + 1, 'savePopularChartParams must increment popularMutationSeq');
  assert.equal(cbBefore.disabled, true, 'checkbox must be disabled during savePopularChartParams');
  assert.equal(saveBtn1.disabled, true);
  assert.equal(pendingToggleCalls.length, 1);

  // Concurrent togglePopularChart AND second savePopularChartParams on same chart MUST be blocked
  const blockedSwitch = { checked: true, disabled: false };
  await sc.togglePopularChart('chart_a', true, blockedSwitch);
  await sc.savePopularChartParams('chart_a', { disabled: false });
  assert.equal(pendingToggleCalls.length, 1, 'mutex must block concurrent toggle or duplicate param save on same chart');
  assert.equal(blockedSwitch.checked, false, 'blocked toggle must roll back checkbox');

  // Mid-flight rerender creates fresh checkbox & fresh chart_a object in state.popularCharts
  const freshChartObj = {
    chart_key: 'chart_a',
    name: '并发测试榜 A (刷新后)',
    kind: 'movie',
    item_count: 28,
    config: { enabled: false, min_rating: 0, min_year: 0, max_items: 20 },
  };
  sc.state.popularCharts = [freshChartObj];
  sc.renderPopularChartsGrid();
  const cbMidFlight = activeCheckboxes[0];
  assert.equal(cbMidFlight.disabled, true, 'rerendered checkbox must remain disabled while save is in flight');

  // Resolve savePopularChartParams -> must update freshChartObj (NOT stale oldChartObj) and release lock
  pendingToggleCalls[0].deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        chart_key: 'chart_a',
        auto_enabled_scheduler: false,
        source: { enabled: false, min_rating: 8.8, min_year: 0, max_items: 20 },
        config: { enabled: true },
      },
    }),
  });
  await pSave1;

  assert.equal(sc.state.popularTogglingKeys.has('chart_a'), false, 'mutex must be released in finally');
  assert.equal(saveBtn1.disabled, false);
  assert.equal(activeCheckboxes[0].disabled, false, 'checkbox must be re-enabled in finally');
  assert.equal(oldChartObj.config.min_rating, 0, 'stale pre-await chart object must NOT be mutated');
  assert.equal(freshChartObj.config.min_rating, 8.8, 'latest chart object looked up after await must receive saved config');

  // 2. Interleaved race Direction A: PUT /popular/config starts first (old params) -> savePopularChartParams finishes -> stale PUT resolves late
  sc.togglePopularChartParams('chart_a');
  sc.syncPopularDraftInput('chart_a', 'min_rating', '9.2');
  const pOldPut = sc.savePopularConfig();
  const pNewSave = sc.savePopularChartParams('chart_a', { disabled: false });
  assert.equal(pendingPutConfigCalls.length, 1);
  assert.equal(pendingToggleCalls.length, 2);

  pendingToggleCalls[1].deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        chart_key: 'chart_a',
        auto_enabled_scheduler: false,
        source: { enabled: false, min_rating: 9.2, min_year: 0, max_items: 20 },
        config: { enabled: true },
      },
    }),
  });
  await pNewSave;

  // Stale PUT /popular/config resolves late with older min_rating 8.8
  pendingPutConfigCalls[0].deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        enabled: true,
        sources: { chart_a: { enabled: false, min_rating: 8.8, min_year: 0, max_items: 20 } },
      },
    }),
  });
  await pOldPut;
  assert.equal(sc.state.popularConfig.sources.chart_a.min_rating, 9.2, 'stale PUT /popular/config must NOT overwrite newer savePopularChartParams result');
  assert.equal(freshChartObj.config.min_rating, 9.2);

  // 3. Interleaved race Direction B: savePopularChartParams starts first -> newer PUT /popular/config finishes -> stale savePopularChartParams resolves late
  sc.togglePopularChartParams('chart_a');
  sc.syncPopularDraftInput('chart_a', 'min_rating', '7.1');
  const pStaleParamSave = sc.savePopularChartParams('chart_a', { disabled: false });
  const pNewerPut = sc.savePopularConfig();
  assert.equal(pendingToggleCalls.length, 3);
  assert.equal(pendingPutConfigCalls.length, 2);

  pendingPutConfigCalls[1].deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        enabled: false,
        sources: { chart_a: { enabled: true, min_rating: 9.2, min_year: 0, max_items: 20 } },
      },
    }),
  });
  await pNewerPut;

  // Stale savePopularChartParams resolves late with old enabled=false and min_rating=7.1
  pendingToggleCalls[2].deferred.resolve({
    ok: true,
    json: async () => ({
      status: 'success',
      data: {
        chart_key: 'chart_a',
        auto_enabled_scheduler: false,
        source: { enabled: false, min_rating: 7.1, min_year: 0, max_items: 20 },
        config: { enabled: true },
      },
    }),
  });
  await pStaleParamSave;

  assert.equal(sc.state.popularConfig.enabled, false, 'stale savePopularChartParams must NOT revert newer global enabled');
  assert.equal(sc.state.popularConfig.sources.chart_a.enabled, true, 'stale savePopularChartParams must NOT revert newer chart enabled');
  assert.equal(sc.state.popularConfig.sources.chart_a.min_rating, 9.2, 'stale savePopularChartParams must NOT overwrite newer PUT /popular/config params');
  assert.equal(freshChartObj.config.enabled, true);
  assert.equal(freshChartObj.config.min_rating, 9.2);
  assert.equal(sc.state.popularTogglingKeys.has('chart_a'), false);
  assert.equal(activeCheckboxes[0].disabled, false);
  assert.equal(activeCheckboxes[0].checked, true, 'finally must restore checkbox to latest persisted enabled=true');
});
