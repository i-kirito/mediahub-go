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

test('Tab 3 & Tab 6 simplification: bento-v16 cache bump, zero active backdrop-filter, clean 6-tab template structure', () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');

  // 1. Cache-busting version bumped to bento-v16
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16/);
  assert.doesNotMatch(tpl, /-bento-v15\b/);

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

  // 4. Tab 6 providers panel: removed aggregated search / 115 check / snapshots, updated clear subtitle
  const tab6 = tpl.slice(tpl.indexOf('id="sc-panel-providers"'), tpl.indexOf('MODAL 1:'));
  assert.match(tab6, /启用即默认开启搜索与入库来源（覆盖追更订阅、求片、缺集与洗版），按优先级自动择优，凭据加密存储/);
  assert.doesNotMatch(tab6, /聚合多站检索与 115 验活/);
  assert.doesNotMatch(tab6, /sc-rh-search-/);
  assert.doesNotMatch(tab6, /sc-rh-snapshots-/);
  assert.doesNotMatch(tab6, /sc-btn-rh-check115/);
  assert.doesNotMatch(tab6, /sc-btn-rh-save-selection/);
  assert.doesNotMatch(tab6, /sc-rh-verify-summary/);
  assert.doesNotMatch(tab6, /AES-256-GCM|Phase 1A 规则门控/);

  // 5. 6-tab navigation: PT 订阅 & PT 站点 split cleanly
  const actualTabs = [...tpl.matchAll(/data-sc-tab="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(actualTabs, ['contents', 'templates', 'popular', 'pt', 'pt-sites', 'providers']);
  assert.match(tpl, /data-sc-tab="pt"[^>]*>[\s\S]*?<span>PT 订阅<\/span>/);
  assert.match(tpl, /data-sc-tab="pt-sites"[^>]*>[\s\S]*?<span>PT 站点<\/span>/);
  const ptPanel = tpl.slice(tpl.indexOf('id="sc-panel-pt"'), tpl.indexOf('id="sc-panel-pt-sites"'));
  const ptSitesPanel = tpl.slice(tpl.indexOf('id="sc-panel-pt-sites"'), tpl.indexOf('id="sc-panel-providers"'));
  assert.match(ptPanel, /id="sc-pt-search-card"/);
  assert.match(ptPanel, /id="sc-u115-queue-table-wrap"/);
  assert.doesNotMatch(ptPanel, /id="sc-pt-sites-card"/);
  assert.match(ptSitesPanel, /id="sc-pt-sites-card"/);
  assert.match(ptSitesPanel, /id="sc-pt-sites-grid"/);
  assert.match(ptSitesPanel, /id="sc-pt-mp-snapshot-details"/);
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

  // 1. Single-line concise meta in Beijing time (14:25 UTC -> 22:25 Asia/Shanghai) without FBZ 实时榜单 pill
  assert.equal(elements['sc-pop-catalog-meta'].textContent, '36 个榜单 · 已开启 3 个 · 同步于 22:25');
  assert.doesNotMatch(elements['sc-pop-catalog-meta'].innerHTML, /FBZ 实时榜单/);
  assert.equal(sc.state.popularFilter, 'enabled', 'Tab 3 must default to enabled filter');
  assert.equal((elements['sc-pop-sources-grid'].innerHTML.match(/data-sc-source-card="/g) || []).length, 3, 'default enabled filter shows 3 enabled charts');

  // Switch to 'all' to verify all 36 cards
  sc.setPopularFilter('all');

  // 2. All 36 cards have 0 exposed number inputs, never print fbz.cloud.charts or per-card sync timestamp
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

  // 8. Merged sync button refreshes catalog cleanly (15:05 UTC -> 23:05 Asia/Shanghai)
  await sc.syncFBZPopularCharts();
  assert.ok(calls.some(c => c.url.endsWith('/popular/charts/sync') && c.method === 'POST'));
  assert.equal(elements['sc-pop-catalog-meta'].textContent, '36 个榜单 · 已开启 3 个 · 同步于 23:05');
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
  assert.match(enabledRegion, /data-sc-rh-embedded-panel="aiying"/);

  // 4. Disabled cards hide red error text (only keep title tooltip), have ONLY 配置 button for external sites (no ping/checkin)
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
  assert.equal(elements['sc-rh-wrap-creds'].classList.contains('hidden'), true, 'mikan must hide entire credentials container');
  assert.equal(elements['sc-rh-wrap-advanced'].classList.contains('hidden'), false);
  assert.equal(elements['sc-rh-hhkan-fields'].classList.contains('hidden'), true);
  for (const id of ['sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit', 'sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-api-creds']) {
    assert.equal(elements[id].classList.contains('hidden'), true, `${id} must stay hidden for mikan`);
  }
  assert.equal(elements['sc-rh-modal-error-banner'].classList.contains('hidden'), false, 'config modal must display last_error for errored provider');
  assert.match(elements['sc-rh-modal-error-banner'].textContent, /Cloudflare 522/);

  const framehdrProv = providersData.find(p => p.provider_key === 'framehdr');
  sc.openRHProviderModal(framehdrProv);
  assert.equal(elements['sc-rh-wrap-creds'].classList.contains('hidden'), false);
  for (const id of ['sc-rh-wrap-cookie', 'sc-rh-wrap-password', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit']) {
    assert.equal(elements[id].classList.contains('hidden'), false, `${id} must be restored when switching back to framehdr`);
  }
  for (const id of ['sc-rh-wrap-mirrors', 'sc-rh-wrap-api-creds', 'sc-rh-hhkan-fields']) {
    assert.equal(elements[id].classList.contains('hidden'), true, `${id} must stay hidden for framehdr`);
  }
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

  // 1. Switch to all, expand drawer and dispatch input + change events: ONLY popularParamDrafts is written
  sc.state.popularFilter = 'all';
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

  sc.state.popularFilter = 'all';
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
  sc.state.popularFilter = 'all';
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
  sc.state.popularFilter = 'all';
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

test('Tab 3 optimization: default enabled filter empty state, Beijing time, duration, valid/all run folding, 4-col table, localized detail modal', async () => {
  const tpl = read('templates/subscriptions.html');
  const jsSource = read('static/js/subscriptions.js');

  // Template structural checks for Tab 3 run history & filter pills
  const tab3 = tpl.slice(tpl.indexOf('id="sc-panel-popular"'), tpl.indexOf('id="sc-panel-pt"'));
  assert.match(tab3, /data-sc-pop-filter="all">全部[\s\S]*data-sc-pop-filter="enabled">已开启[\s\S]*data-sc-pop-filter="movie">电影[\s\S]*data-sc-pop-filter="tv">剧集[\s\S]*data-sc-pop-filter="mixed">综合/);
  assert.match(tab3, /class="sc-pop-filter-btn is-active" data-sc-pop-filter="enabled"/);
  assert.match(tab3, /class="sc-table-wrap sc-table-wrap--minimal" data-app-table-scroll data-no-table-tools/);
  assert.match(tab3, /<th>运行 \/ 时间（北京时间）<\/th>/);
  assert.doesNotMatch(tab3, /<th>模式<\/th>/, 'redundant 模式 column must be removed');
  assert.match(tab3, /data-sc-pop-runs-filter="valid"/);
  assert.match(tab3, /data-sc-pop-runs-filter="all"/);
  assert.match(tab3, /id="sc-pop-runs-fold-bar"/);

  const ids = [
    'sc-pop-enabled', 'sc-pop-skip-lib', 'sc-pop-skip-exist',
    'sc-pop-cron', 'sc-pop-interval', 'sc-pop-max-add',
    'sc-pop-movie-tpl', 'sc-pop-tv-tpl',
    'sc-pop-catalog-meta', 'sc-pop-filter-pills', 'sc-pop-chart-search',
    'sc-pop-sources-grid', 'sc-pop-runs-tbody', 'sc-pop-runs-fold-bar',
    'sc-pop-run-modal', 'sc-pop-run-modal-title', 'sc-pop-run-modal-meta', 'sc-pop-run-items-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  const filterBtns = ['valid', 'all'].map(mode => {
    const el = makeElement('seg-' + mode);
    el.getAttribute = attr => (attr === 'data-sc-pop-runs-filter' ? mode : '');
    return el;
  });

  const sampleRuns = [
    {
      id: 21,
      status: 'completed',
      dry_run: false,
      started_at: '2026-12-31T04:00:52Z',
      finished_at: '2026-12-31T04:01:09Z',
      fetched_count: 12,
      added_count: 2,
      would_add_count: 0,
      skipped_library_count: 5,
      skipped_existing_count: 3,
      filtered_count: 2,
      error_message: '',
    },
    {
      id: 20,
      status: 'completed',
      dry_run: false,
      started_at: '2026-12-30T22:00:00Z',
      finished_at: '2026-12-30T22:00:00.200Z',
      fetched_count: 0,
      added_count: 0,
      would_add_count: 0,
      skipped_library_count: 0,
      skipped_existing_count: 0,
      filtered_count: 0,
      error_message: '',
    },
    {
      id: 19,
      status: 'partial',
      dry_run: true,
      started_at: '2026-12-30T16:00:00Z',
      finished_at: '2026-12-30T16:01:12Z',
      fetched_count: 8,
      added_count: 0,
      would_add_count: 3,
      skipped_library_count: 2,
      skipped_existing_count: 1,
      filtered_count: 2,
      error_message: 'bangumi timeout',
    },
  ];

  const ctx = {
    URLSearchParams,
    Intl,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll(sel) {
        if (sel === '#sc-pop-runs-filter [data-sc-pop-runs-filter]') return filterBtns;
        return [];
      },
      addEventListener() {},
    },
    async fetch(url) {
      if (url.includes('/popular/charts')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              fbz_configured: true,
              fbz_available: true,
              fetched_at: '2026-12-31T05:21:00Z',
              charts: [
                { chart_key: 'c1', name: '榜单1', kind: 'movie', item_count: 20, config: { enabled: false } },
                { chart_key: 'c2', name: '榜单2', kind: 'tv', item_count: 15, config: { enabled: false } },
              ],
              config: { enabled: false, sources: {} },
            },
          }),
        };
      }
      if (url.includes('/popular/runs/21')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              ...sampleRuns[0],
              items: [
                { source: 'c1', title: '电影A', year: 2026, rating: 8.5, decision: 'added', reason: '已创建' },
                { source: 'c1', title: '电影B', year: 2026, rating: 8.1, decision: 'would_add', reason: '预演' },
                { source: 'c1', title: '电影C', year: 2025, rating: 8.0, decision: 'skipped_in_library', reason: '库已有' },
                { source: 'c1', title: '电影D', year: 2025, rating: 7.9, decision: 'skipped_existing', reason: '已订' },
                { source: 'c1', title: '电影E', year: 2010, rating: 6.0, decision: 'filtered', reason: '低于阈值' },
                { source: 'c1', title: '电影F', year: 2026, rating: 8.2, decision: 'failed', reason: '异常' },
              ],
            },
          }),
        };
      }
      if (url.includes('/popular/runs')) {
        return { ok: true, json: async () => ({ status: 'success', data: sampleRuns }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  assert.equal(sc.formatBeijingDateTime('2026-12-31T04:00:52Z'), '2026-12-31 12:00:52');
  assert.equal(sc.formatBeijingTimeHHMM('2026-12-31T05:21:00Z'), '13:21');
  assert.equal(sc.formatRunDuration('2026-12-31T04:00:52Z', '2026-12-31T04:01:09Z'), '17s');
  assert.equal(sc.formatRunDuration('2026-12-30T22:00:00Z', '2026-12-30T22:00:00.200Z'), '<1s');
  assert.equal(sc.formatRunDuration('2026-12-30T16:00:00Z', '2026-12-30T16:01:12Z'), '1m 12s');
  assert.equal(sc.formatRunDuration('2026-12-30T16:00:00Z', ''), '');

  await sc.loadPopularTab(false);

  // Beijing synced time + 0-enabled empty guidance
  assert.equal(elements['sc-pop-catalog-meta'].textContent, '2 个榜单 · 已开启 0 个 · 同步于 13:21');
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /暂未开启自动订阅榜单/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /已同步 2 个 FBZ 榜单/);
  assert.match(elements['sc-pop-sources-grid'].innerHTML, /data-sc-pop-filter="all"[^>]*><span>浏览全部榜单 \(2\)<\/span>/);

  // Default run filter folds the 1 empty run (#20) and displays #21 + #19 with Beijing times & Chinese statuses
  assert.equal(sc.state.popularRunsFilter, 'valid');
  const validRowsHTML = elements['sc-pop-runs-tbody'].innerHTML;
  assert.match(validRowsHTML, /#21/);
  assert.match(validRowsHTML, /2026-12-31 12:00:52/);
  assert.match(validRowsHTML, /耗时 17s/);
  assert.match(validRowsHTML, />已入库</);
  assert.match(validRowsHTML, /抓取 12/);
  assert.match(validRowsHTML, /sc-pop-stat-pill is-added">新增 2/);
  assert.match(validRowsHTML, /过滤 2/);
  assert.match(validRowsHTML, /#19/);
  assert.match(validRowsHTML, />演练</);
  assert.match(validRowsHTML, />部分失败</);
  assert.match(validRowsHTML, /预演 3/);
  assert.doesNotMatch(validRowsHTML, /#20/, 'empty run must be folded by default when valid runs exist');
  assert.equal(elements['sc-pop-runs-fold-bar'].classList.contains('hidden'), false);
  assert.match(elements['sc-pop-runs-fold-bar'].innerHTML, /已折叠 1 条无抓取记录/);
  assert.match(elements['sc-pop-runs-fold-bar'].innerHTML, /data-sc-pop-runs-filter="all">查看全部/);

  // Switching to 'all' reveals #20 with 无抓取 status and concise empty text
  sc.setPopularRunsFilter('all');
  const allRowsHTML = elements['sc-pop-runs-tbody'].innerHTML;
  assert.match(allRowsHTML, /#20/);
  assert.match(allRowsHTML, />无抓取</);
  assert.match(allRowsHTML, /未开启榜单，本轮无抓取/);
  assert.equal(elements['sc-pop-runs-fold-bar'].classList.contains('hidden'), true);

  // When ALL runs are empty, default filter automatically becomes 'all' to avoid empty table
  sc.state.popularRunsFilterExplicit = false;
  sc.state.popularRuns = [sampleRuns[1]];
  sc.renderPopularRuns();
  assert.equal(sc.state.popularRunsFilter, 'all');
  assert.match(elements['sc-pop-runs-tbody'].innerHTML, /#20/);

  // Run detail modal renders Beijing time, duration, filtered count, and localized decision badges
  await sc.openPopularRunDetail(21);
  assert.match(elements['sc-pop-run-modal-meta'].innerHTML, /2026-12-31 12:00:52/);
  assert.match(elements['sc-pop-run-modal-meta'].innerHTML, /耗时 17s/);
  assert.match(elements['sc-pop-run-modal-meta'].innerHTML, /过滤 2/);
  const detailHTML = elements['sc-pop-run-items-tbody'].innerHTML;
  for (const label of ['已新增', '预演新增', '库中已有', '已在订阅', '规则过滤', '失败']) {
    assert.ok(detailHTML.includes(`>${label}<`), `detail modal must localize decision to ${label}`);
  }
});

test('Tab 6 HDHive/Aiying panel migration & simplified providers controller: single card, inline panel loader, immediate toggle with zero draft/search/snapshots', async () => {
  const tpl = read('templates/subscriptions.html');
  const jsSource = read('static/js/subscriptions.js');

  // 1. Template checks: #plugin-panel-host present, single provider card in #sc-panel-providers, zero search/snapshots markup
  assert.match(tpl, /<div id="plugin-panel-host" aria-live="polite"><\/div>/);
  assert.doesNotMatch(tpl, /Phase 1A 规则门控/);
  assert.doesNotMatch(jsSource, /Phase 1A 规则门控/);
  const tab6 = tpl.slice(tpl.indexOf('id="sc-panel-providers"'), tpl.indexOf('MODAL 1:'));
  assert.equal((tab6.match(/class="apple-card sc-card/g) || []).length, 1, 'Tab 6 must have exactly 1 card (资源源总控)');
  assert.doesNotMatch(tab6, /聚合多站检索与 115 验活|sc-rh-search-|sc-rh-snapshots-|sc-btn-rh-check115/);

  const ids = [
    'sc-panel-contents', 'sc-panel-templates', 'sc-panel-popular', 'sc-panel-pt', 'sc-panel-pt-sites', 'sc-panel-providers',
    'sc-rh-providers-grid', 'plugin-panel-host',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });
  let mountedChildren = [];
  elements['plugin-panel-host'].appendChild = node => { mountedChildren.push(node); };
  elements['plugin-panel-host'].querySelector = sel => {
    const m = sel && sel.match(/data-plugin-panel-root="([^"]+)"/);
    if (!m) return null;
    return mountedChildren.find(n => n && n.dataset && n.dataset.pluginPanelRoot === m[1]) || null;
  };

  let sources = [
    { key: 'aiying', name: '爱影', enabled: true, priority: 10, max_credit: 0, legacy: true },
    { key: 'hdhive', name: '影巢', enabled: true, priority: 20, max_credit: 0, legacy: true },
    { key: 'tg_monitor', name: 'TG', enabled: true, priority: 30, max_credit: 0, legacy: true },
    { key: 'sidhub', name: 'SidHub', enabled: true, priority: 40, max_credit: 0, legacy: false },
    { key: 'mikan', name: '蜜柑计划', enabled: false, priority: 60, max_credit: 0, legacy: false },
  ];
  const providers = [
    { provider_key: 'sidhub', display_name: 'SidHub', enabled: true, priority: 40, capabilities: { search: true, ping: true } },
    { provider_key: 'mikan', display_name: '蜜柑计划', enabled: false, priority: 60, capabilities: { search: true, ping: true } },
  ];

  const apiCalls = [];
  const appendedHead = [];
  let openedHDHiveCount = 0;
  let openedAiyingCount = 0;

  const ctx = {
    URL,
    URLSearchParams,
    Intl,
    console,
    location: { origin: 'http://127.0.0.1:8080' },
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      head: {
        appendChild(el) {
          appendedHead.push(el);
          if (el.src && el.src.includes('hdhive.js')) {
            ctx.openHDHivePanel = () => { openedHDHiveCount++; };
            ctx.PluginPanelLoader.register('hdhive', { open: ctx.openHDHivePanel });
          }
          if (el.src && el.src.includes('aiying.js')) {
            ctx.openAiyingPanel = () => { openedAiyingCount++; };
            ctx.PluginPanelLoader.register('aiying', { open: ctx.openAiyingPanel });
          }
          if (typeof el.onload === 'function') el.onload();
        },
      },
      createElement(tag) {
        return {
          tagName: tag.toUpperCase(),
          dataset: {},
          innerHTML: '',
          remove() {
            mountedChildren = mountedChildren.filter(n => n !== this);
          },
        };
      },
      getElementById: id => elements[id] || null,
      querySelector: sel => (sel.includes('subscriptions.js') ? { src: 'http://127.0.0.1:8080/static/js/subscriptions.js?v=test-bento-v16-upload115-fbzsub1' } : null),
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body });
      if (url === '/api/plugin-center/panels/hdhive') {
        return { ok: true, status: 200, text: async () => '<div id="hdhive-panel-modal"></div>' };
      }
      if (url === '/api/plugin-center/panels/aiying') {
        return { ok: true, status: 200, text: async () => '<div id="aiying-panel-modal"></div>' };
      }
      if (url.endsWith('/sources') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', items: sources }) };
      }
      if (url.endsWith('/sources') && method === 'PUT') {
        if (body && body.key && typeof body.enabled === 'boolean') {
          const s = sources.find(item => item.key === body.key);
          if (s) s.enabled = body.enabled;
        }
        return { ok: true, json: async () => ({ status: 'success', items: sources }) };
      }
      if (url.endsWith('/providers') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: providers }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.switchTab('providers');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // Switching to providers makes ONLY /providers and /sources GET requests (zero /snapshots or /contents requests)
  const getPaths = apiCalls.filter(c => c.method === 'GET').map(c => c.url);
  assert.ok(getPaths.some(u => u.endsWith('/providers')));
  assert.ok(getPaths.some(u => u.endsWith('/sources')));
  assert.equal(getPaths.some(u => u.includes('/snapshots')), false, 'must not fetch /providers/snapshots');
  assert.equal(getPaths.some(u => u.includes('/contents')), false, 'must not fetch /contents');

  // 2. Both Aiying and HDHive cards have zero /plugins link, render [配置] + [停用]
  const gridHTML = elements['sc-rh-providers-grid'].innerHTML;
  const aiyingIdx = gridHTML.indexOf('>爱影<');
  assert.ok(aiyingIdx !== -1, 'aiying card must be rendered');
  const aiyingBlock = gridHTML.slice(aiyingIdx, gridHTML.indexOf('<div class="sc-rh-provider-card', aiyingIdx));
  assert.doesNotMatch(aiyingBlock, /href="\/plugins"/, 'aiying card must NOT link to /plugins');
  assert.match(aiyingBlock, /data-sc-rh-embedded-panel="aiying"/);
  assert.match(aiyingBlock, /data-sc-rh-toggle-source="aiying"/);
  assert.match(aiyingBlock, />停用</);

  const hdhiveIdx = gridHTML.indexOf('>影巢<');
  assert.ok(hdhiveIdx !== -1, 'hdhive card must be rendered');
  const hdhiveBlock = gridHTML.slice(hdhiveIdx, gridHTML.indexOf('<div class="sc-rh-provider-card', hdhiveIdx));
  assert.doesNotMatch(hdhiveBlock, /href="\/plugins"/, 'hdhive card must NOT link to /plugins');
  assert.match(hdhiveBlock, /data-sc-rh-embedded-panel="hdhive"/);
  assert.match(hdhiveBlock, /data-sc-rh-hdhive-panel="1"/);
  assert.match(hdhiveBlock, /data-sc-rh-toggle-source="hdhive"/);
  assert.match(hdhiveBlock, />停用</);

  // 3. Direct toggle immediately persists enabled state via PUT /sources without any draft save logic
  const toggleBtn = { disabled: false };
  await sc.saveSourceSettings(toggleBtn, { key: 'mikan', enabled: true });
  const putSrc = apiCalls.filter(c => c.url.endsWith('/sources') && c.method === 'PUT').pop();
  assert.deepEqual(putSrc.body, { key: 'mikan', enabled: true });
  assert.equal(sources.find(s => s.key === 'mikan').enabled, true);

  // 4. Inline panel loader fetches HTML once per panel, loads same-origin CSS/JS with bento-v16, and reuses registration on second open
  await sc.openHDHiveConfigPanel();
  assert.equal(openedHDHiveCount, 1);
  assert.ok(appendedHead.some(el => el.href && el.href.includes('/static/css/plugin-panels/hdhive.css?v=test-bento-v16')));
  assert.ok(appendedHead.some(el => el.src && el.src.includes('/static/js/plugin-panels/hdhive.js?v=test-bento-v16')));
  await sc.openHDHiveConfigPanel();
  assert.equal(openedHDHiveCount, 2);
  assert.equal(apiCalls.filter(c => c.url === '/api/plugin-center/panels/hdhive').length, 1, 'second hdhive open must reuse mounted panel');

  await sc.openAiyingConfigPanel();
  assert.equal(openedAiyingCount, 1);
  assert.ok(appendedHead.some(el => el.href && el.href.includes('/static/css/plugin-panels/aiying.css?v=test-bento-v16')));
  assert.ok(appendedHead.some(el => el.src && el.src.includes('/static/js/plugin-panels/aiying.js?v=test-bento-v16')));
  await sc.openAiyingConfigPanel();
  assert.equal(openedAiyingCount, 2);
  assert.equal(apiCalls.filter(c => c.url === '/api/plugin-center/panels/aiying').length, 1, 'second aiying open must reuse mounted panel');

  // Non-whitelisted panel ID is rejected safely
  const badOpen = await sc.openEmbeddedPluginPanel('tg_monitor');
  assert.equal(badOpen, false);
});

test('Tab 5 PT Sites independent tab: switchTab(pt-sites) visibility, on-demand site & snapshot load, polling isolation, and query/hash/sessionStorage restore', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const tabs = ['contents', 'templates', 'popular', 'pt', 'pt-sites', 'providers'];
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-pt-sites-grid': makeElement('sc-pt-sites-grid'),
    'sc-pt-sites-summary': makeElement('sc-pt-sites-summary'),
    'sc-pt-search-site-select': makeElement('sc-pt-search-site-select'),
    'sc-pt-search-site-chips': makeElement('sc-pt-search-site-chips'),
    'sc-pt-site-selected-count': makeElement('sc-pt-site-selected-count'),
    'sc-pt-snapshot-meta': makeElement('sc-pt-snapshot-meta'),
    'sc-pt-snapshot-tbody': makeElement('sc-pt-snapshot-tbody'),
    'sc-pt-search-sub': makeElement('sc-pt-search-sub'),
    'sc-pt-history-tbody': makeElement('sc-pt-history-tbody'),
    'sc-u115-queue-tbody': makeElement('sc-u115-queue-tbody'),
  };
  tabs.forEach(t => {
    elements['sc-panel-' + t] = makeElement('sc-panel-' + t, { classes: t === 'contents' ? [] : ['hidden'] });
  });
  const tabButtons = tabs.map(t => {
    const el = makeElement('btn-' + t, { classes: t === 'contents' ? ['is-active'] : [] });
    let ariaSelected = t === 'contents' ? 'true' : 'false';
    el.getAttribute = attr => (attr === 'data-sc-tab' ? t : (attr === 'aria-selected' ? ariaSelected : ''));
    el.setAttribute = (attr, val) => { if (attr === 'aria-selected') ariaSelected = String(val); };
    return el;
  });

  const sessionMap = {};
  const apiCalls = [];
  const ctx = {
    URL,
    URLSearchParams,
    console,
    location: { origin: 'http://127.0.0.1:8080', search: '', hash: '' },
    sessionStorage: {
      getItem: k => (Object.prototype.hasOwnProperty.call(sessionMap, k) ? sessionMap[k] : null),
      setItem: (k, v) => { sessionMap[k] = String(v); },
      removeItem: k => { delete sessionMap[k]; },
    },
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      hidden: false,
      getElementById: id => elements[id] || null,
      querySelectorAll: sel => (sel === '[data-sc-tab]' ? tabButtons : []),
      addEventListener() {},
    },
    async fetch(url) {
      apiCalls.push(url);
      if (url.endsWith('/pt/sites')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [{ id: 7, name: 'HDHome', domain: 'hdhome.org', adapter_type: 'nexusphp', enabled: true, search_enabled: true, rss_enabled: true }],
            summary: { total: 1, enabled: 1 },
          }),
        };
      }
      if (url.endsWith('/pt/mp-snapshot')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { synced_at: '2026-12-31T08:00:00Z', items: [{ site_name: 'HDHome', username: 'fufu', ratio: 3.5 }] },
          }),
        };
      }
      if (url.includes('/upload115/history')) {
        return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, active_summary: null } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;

  // 1. Switch to pt-sites first: shows only #sc-panel-pt-sites, loads sites & snapshots, persists sessionStorage, keeps upload115 polling off
  sc.switchTab('pt-sites');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  assert.equal(sc.state.activeTab, 'pt-sites');
  assert.equal(sessionMap.mh_subs_active_tab_v1, 'pt-sites');
  for (const t of tabs) {
    assert.equal(elements['sc-panel-' + t].classList.contains('hidden'), t !== 'pt-sites');
  }
  const ptSitesBtn = tabButtons.find(b => b.getAttribute('data-sc-tab') === 'pt-sites');
  assert.equal(ptSitesBtn.classList.contains('is-active'), true);
  assert.equal(ptSitesBtn.getAttribute('aria-selected'), 'true');
  assert.equal(sc.state.ptSitesLoaded, true);
  assert.equal(sc.state.ptSnapshotsLoaded, true);
  assert.match(elements['sc-pt-sites-grid'].innerHTML, /HDHome/);
  assert.match(elements['sc-pt-snapshot-tbody'].innerHTML, /fufu/);
  assert.match(elements['sc-pt-search-site-select'].innerHTML, /HDHome/);
  assert.equal(sc.state.upload115PollTimer, null, 'upload115 polling must stay inactive on pt-sites');

  // 2. Switch from pt-sites -> pt: reuses loaded sites (no duplicate /pt/sites fetch), starts upload115 polling
  const siteFetchesBeforePT = apiCalls.filter(u => u.endsWith('/pt/sites')).length;
  sc.switchTab('pt');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(apiCalls.filter(u => u.endsWith('/pt/sites')).length, siteFetchesBeforePT, 'pt tab should reuse already-loaded ptSites');
  assert.notEqual(sc.state.upload115PollTimer, null, 'upload115 polling must start on pt tab');

  // 3. Switch back to pt-sites: immediately stops upload115 polling
  sc.switchTab('pt-sites');
  assert.equal(sc.state.upload115PollTimer, null, 'upload115 polling must stop when leaving pt tab');

  // 4. Hash #pt-sites restores pt-sites tab during init()
  ctx.location.search = '';
  ctx.location.hash = '#pt-sites';
  delete sessionMap.mh_subs_active_tab_v1;
  sc.switchTab('contents');
  await sc.init();
  assert.equal(sc.state.activeTab, 'pt-sites');
  assert.equal(elements['sc-panel-pt-sites'].classList.contains('hidden'), false);
});

test('PR #126 P1-1 regression: ensureSubscriptionsPluginPanelLoader fallbacks for showToast and showConfirm never recurse', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const host = makeElement('plugin-panel-host');
  let mountedChildren = [];
  host.appendChild = node => { mountedChildren.push(node); };
  host.querySelector = sel => (sel === '[data-plugin-panel-root="hdhive"]' ? mountedChildren[0] || null : null);

  let confirmCalls = [];
  let confirmResult = false;
  let openedPanelCount = 0;

  const ctx = {
    URL,
    URLSearchParams,
    console,
    location: { origin: 'http://127.0.0.1:8080' },
    setTimeout,
    clearTimeout,
    confirm(msg) {
      confirmCalls.push(msg);
      return confirmResult;
    },
    document: {
      readyState: 'complete',
      head: {
        appendChild(el) {
          if (el.src && el.src.includes('hdhive.js')) {
            ctx.openHDHivePanel = () => { openedPanelCount++; };
            ctx.PluginPanelLoader.register('hdhive', { open: ctx.openHDHivePanel });
          }
          if (typeof el.onload === 'function') el.onload();
        },
      },
      createElement(tag) {
        return { tagName: tag.toUpperCase(), dataset: {}, innerHTML: '', remove() { mountedChildren = []; } };
      },
      getElementById: id => (id === 'plugin-panel-host' ? host : null),
      querySelector: () => null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url === '/api/plugin-center/panels/hdhive') {
        return { ok: true, status: 200, text: async () => '<div id="hdhive-panel-modal"></div>' };
      }
      if (url === '/api/plugin-center/panels/aiying') {
        return { ok: true, status: 200, text: async () => '<div id="aiying-panel-modal"></div>' };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  // Intentionally leave ctx.showToast and ctx.showConfirm undefined
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  assert.equal(typeof ctx.showToast, 'undefined');
  assert.equal(typeof ctx.showConfirm, 'undefined');

  await ctx.SubscriptionCenter.openHDHiveConfigPanel();
  assert.equal(openedPanelCount, 1);
  assert.equal(typeof ctx.showToast, 'function');
  assert.equal(typeof ctx.showConfirm, 'function');

  // Must return / resolve cleanly without stack overflow or async recursion
  assert.doesNotThrow(() => ctx.showToast('info', 't', 'm'));

  confirmResult = false;
  const r1 = await ctx.showConfirm({ title: '测试', message: '确认？' });
  assert.equal(r1, false);
  assert.deepEqual(confirmCalls, ['确认？']);

  confirmResult = true;
  const r2 = await ctx.showConfirm({ title: '仅标题' });
  assert.equal(r2, true);
  assert.deepEqual(confirmCalls, ['确认？', '仅标题']);

  // Also verify without native global.confirm
  delete ctx.confirm;
  const r3 = await ctx.showConfirm({ title: '测试', message: '无原生 confirm' });
  assert.equal(r3, true);
});

test('Aiying migration: panel priority sync, race-safe loadConfig, close refresh, CSS MISSING 0, and zero active backdrop-filter', async () => {
  const aiyingHtml = read('templates/plugin_panels/aiying.html');
  const aiyingJs = read('static/js/plugin-panels/aiying.js');
  const aiyingCss = read('static/css/plugin-panels/aiying.css');
  const subCss = read('static/css/subscriptions.css');
  const twCss = read('static/css/tailwind.min.css');

  // 1. Strictly zero active non-none backdrop-filter in both aiying.css and subscriptions.css
  for (const [name, css] of [['aiying.css', aiyingCss], ['subscriptions.css', subCss]]) {
    const activeBF = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;]+);/gi)]
      .map(m => m[1].trim().toLowerCase())
      .filter(v => v !== 'none');
    assert.deepEqual(activeBF, [], `${name} must have zero active non-none backdrop-filter`);
  }

  // 2. CSS MISSING 0: every aiying-* class referenced in class="..." or className in aiying.html/aiying.js exists in aiying.css
  const referenced = new Set();
  for (const m of aiyingHtml.matchAll(/\bclass="([^"]+)"/g)) {
    for (const tok of m[1].split(/\s+/)) {
      if (tok.startsWith('aiying-')) referenced.add(tok);
    }
  }
  for (const m of aiyingJs.matchAll(/className\s*=\s*['"]([^'"]+)['"]/g)) {
    for (const tok of m[1].split(/\s+/)) {
      if (tok.startsWith('aiying-')) referenced.add(tok);
    }
  }
  const missingAiyingClasses = [...referenced].filter(cls => !aiyingCss.includes('.' + cls)).sort();
  assert.deepEqual(missingAiyingClasses, [], 'Expected 0 missing aiying CSS classes, got: ' + missingAiyingClasses.join(', '));
  // Verify Tailwind utilities added on the priority block exist in compiled tailwind.min.css
  for (const util of ['mt-3', 'pt-3', 'border-t', 'border-gray-100', 'grid', 'grid-cols-1', 'gap-3', 'items-end', 'pb-2']) {
    assert.ok(twCss.includes('.' + util + '{') || twCss.includes('.' + util + ' '), `Expected utility .${util} in tailwind.min.css`);
  }

  // 3. Priority input exists in aiying.html
  assert.match(aiyingHtml, /id="aiying-sub-priority"[^>]*name="priority"/);

  // 4. Runtime verification of aiying.js: loadConfig priority backfill, submit dual-sync, and closeModal refresh
  const listeners = {};
  const makeField = (name, type, value, checked) => ({
    name,
    type,
    value: value ?? '',
    checked: Boolean(checked),
    disabled: false,
    placeholder: '',
  });
  const fields = {
    api_id: makeField('api_id', 'number', '42'),
    api_hash: makeField('api_hash', 'password', ''),
    bot_username: makeField('bot_username', 'text', 'ayclub_bot'),
    proxy_url: makeField('proxy_url', 'text', ''),
    timeout_seconds: makeField('timeout_seconds', 'number', '45'),
    max_pages: makeField('max_pages', 'number', '3'),
    min_interval_seconds: makeField('min_interval_seconds', 'number', '5'),
    enabled: makeField('enabled', 'checkbox', '', false),
    allow_whole_season_for_partial: makeField('allow_whole_season_for_partial', 'checkbox', '', true),
    priority: makeField('priority', 'number', '10'),
  };
  const fieldList = Object.values(fields);
  const saveBtn = { disabled: false };
  const closeBtn = {
    addEventListener(ev, fn) { listeners['close:' + ev] = fn; },
  };
  const configForm = {
    elements: Object.assign(fieldList, fields),
    querySelector: sel => (sel === 'button[type="submit"]' ? saveBtn : null),
    addEventListener(ev, fn) { listeners['config:' + ev] = fn; },
    reset() {},
  };
  const resultsEl = { replaceChildren() {}, append() {} };
  const modal = {
    classList: makeElement('aiying-panel-modal').classList,
    querySelector(sel) {
      if (sel === '[data-aiying-form="config"]') return configForm;
      if (sel === '[data-aiying-results]') return resultsEl;
      if (sel === '[data-aiying-close]') return closeBtn;
      return null;
    },
    querySelectorAll() { return []; },
    addEventListener() {},
  };
  const content = makeElement('aiying-panel-content');
  const bodyClassList = makeElement('body').classList;

  const calls = [];
  let rhReloadCount = 0;
  const draftSelectedKeys = new Set();
  const registered = {};
  let slowFirstSourcesResolve = null;
  let sourcesGetCount = 0;

  const ctx = {
    console,
    setTimeout: fn => { fn(); return 1; },
    clearTimeout() {},
    requestAnimationFrame: fn => fn(),
    __formEntriesJson: () => JSON.stringify(Object.values(fields).map(f => [f.name, String(f.value ?? '')])),
    PluginPanelLoader: {
      register(id, lifecycle) { registered[id] = lifecycle; },
    },
    SubscriptionCenter: {
      state: { rhDraftSelectedKeys: draftSelectedKeys },
      async loadRHProviders(opts) {
        rhReloadCount++;
        assert.equal(opts && opts.preserveSelection, true);
      },
    },
    document: {
      body: { classList: bodyClassList },
      getElementById(id) {
        if (id === 'aiying-panel-modal') return modal;
        if (id === 'aiying-panel-content') return content;
        return null;
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      calls.push({ url, method, body });
      if (url === '/api/plugins/aiying/config' && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            config: {
              api_id: 42,
              has_api_hash: true,
              bot_username: 'ayclub_bot',
              proxy_url: '',
              timeout_seconds: 45,
              max_pages: 3,
              min_interval_seconds: 5,
              enabled: false,
              allow_whole_season_for_partial: true,
            },
          }),
        };
      }
      if (url === '/api/subscription-center/sources' && method === 'GET') {
        sourcesGetCount++;
        if (sourcesGetCount === 1) {
          // Simulate slow stale response returning priority=99
          return new Promise(resolve => {
            slowFirstSourcesResolve = () => resolve({
              ok: true,
              json: async () => ({
                status: 'success',
                items: [{ key: 'aiying', enabled: true, priority: 99, max_credit: 0, legacy: true }],
              }),
            });
          });
        }
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            items: [{ key: 'aiying', enabled: false, priority: 18, max_credit: 0, legacy: true }],
          }),
        };
      }
      if (url === '/api/plugins/aiying/status') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: { enabled: fields.enabled.checked, authorization: 'authorized', connected: false, quota: { queries_today: 0 } },
          }),
        };
      }
      if (url === '/api/plugins/aiying/config' && method === 'POST') {
        return { ok: true, json: async () => ({ status: 'success' }) };
      }
      if (url === '/api/subscription-center/sources' && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', items: [{ key: 'aiying', enabled: body.enabled, priority: body.priority }] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(
    'class FormData { [Symbol.iterator]() { return JSON.parse(__formEntriesJson())[Symbol.iterator](); } }\n' + aiyingJs,
    ctx
  );

  assert.equal(typeof registered.aiying?.open, 'function');
  assert.equal(typeof ctx.openAiyingPanel, 'function');

  // Race-safe loadConfig: 1st call hangs with stale priority=99, 2nd call completes with priority=18 and enabled=false;
  // inputs stay disabled while loading and late 1st response is discarded!
  const firstOpen = registered.aiying.open();
  assert.equal(fields.priority.disabled, true, 'priority input must be disabled while loading');
  const secondOpen = registered.aiying.open();
  await secondOpen;
  assert.equal(fields.priority.value, '18');
  assert.equal(fields.enabled.checked, false);
  slowFirstSourcesResolve();
  await firstOpen;
  assert.equal(fields.priority.value, '18', 'stale out-of-order response must be discarded');
  assert.equal(fields.enabled.checked, false, 'stale enabled state must be discarded');
  assert.equal(fields.priority.disabled, false, 'priority input must re-enable after all loads settle');

  // User enables Aiying from disabled state & changes priority to 5, then submits
  fields.enabled.checked = true;
  fields.priority.value = '5';
  let submitDone;
  const submitWait = new Promise(resolve => { submitDone = resolve; });
  const origReload = ctx.SubscriptionCenter.loadRHProviders;
  ctx.SubscriptionCenter.loadRHProviders = async opts => {
    await origReload(opts);
    submitDone();
  };
  listeners['config:submit']({ preventDefault() {} });
  await submitWait;

  const postCfg = calls.find(c => c.url === '/api/plugins/aiying/config' && c.method === 'POST');
  const putSrc = calls.find(c => c.url === '/api/subscription-center/sources' && c.method === 'PUT');
  assert.ok(postCfg, 'submit must POST /api/plugins/aiying/config');
  assert.equal(postCfg.body.enabled, true);
  assert.equal('priority' in postCfg.body, false, 'plugin config payload must not include priority');
  assert.deepEqual(putSrc.body, { key: 'aiying', enabled: true, priority: 5 });
  assert.equal(draftSelectedKeys.has('aiying'), true);

  // Closing modal triggers silent loadRHProviders({ preserveSelection: true })
  const beforeCloseReloads = rhReloadCount;
  listeners['close:click']();
  assert.equal(rhReloadCount, beforeCloseReloads + 1);
});

test('ResourceHub provider modal capability matrix, browser UA fill, extra.user_agent merge, and hidden-field save protection', async () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');
  const jsSource = read('static/js/subscriptions.js');

  // 1. Template & CSS assertions: rhua1 cache suffix, UA input + fill button, app-token wrapper, zero missing sc-rh-ua-* CSS
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1/);
  assert.match(tpl, /id="sc-rh-wrap-user-agent"/);
  assert.match(tpl, /id="sc-rh-f-user-agent"/);
  assert.match(tpl, /id="sc-rh-btn-fill-browser-ua"/);
  assert.match(tpl, /使用当前浏览器 UA/);
  assert.match(tpl, /id="sc-rh-wrap-app-token"/);
  for (const cls of ['sc-rh-ua-row', 'sc-rh-ua-input', 'sc-rh-ua-btn']) {
    assert.ok(css.includes('.' + cls), `subscriptions.css must define .${cls}`);
  }

  const ids = [
    'sc-root',
    'sc-rh-provider-modal', 'sc-rh-modal-title', 'sc-rh-modal-error-banner',
    'sc-rh-f-key', 'sc-rh-f-enabled', 'sc-rh-f-enabled-label',
    'sc-rh-wrap-base-url', 'sc-rh-f-base-url', 'sc-rh-f-base-url-label',
    'sc-rh-wrap-creds', 'sc-rh-wrap-advanced',
    'sc-rh-legacy-fields', 'sc-rh-f-legacy-priority', 'sc-rh-wrap-legacy-credit', 'sc-rh-f-legacy-credit',
    'sc-rh-wrap-cookie', 'sc-rh-f-cookie', 'sc-rh-f-clear-cookie', 'sc-rh-f-cookie-hint',
    'sc-rh-wrap-user-agent', 'sc-rh-f-user-agent', 'sc-rh-btn-fill-browser-ua',
    'sc-rh-wrap-password', 'sc-rh-f-password', 'sc-rh-f-clear-password', 'sc-rh-f-password-hint',
    'sc-rh-wrap-api-creds', 'sc-rh-f-api-id', 'sc-rh-f-clear-api-id', 'sc-rh-f-api-id-hint',
    'sc-rh-f-api-key', 'sc-rh-f-clear-api-key', 'sc-rh-f-api-key-hint',
    'sc-rh-wrap-app-token', 'sc-rh-f-app-token', 'sc-rh-f-clear-app-token', 'sc-rh-f-app-token-hint', 'sc-rh-f-app-token-label',
    'sc-rh-wrap-proxy-url', 'sc-rh-f-proxy-url',
    'sc-rh-wrap-mirrors', 'sc-rh-f-mirrors',
    'sc-rh-wrap-username', 'sc-rh-f-username',
    'sc-rh-wrap-priority', 'sc-rh-f-priority',
    'sc-rh-wrap-max-credit', 'sc-rh-f-max-credit',
    'sc-rh-hhkan-fields', 'sc-rh-f-hhkan-limit', 'sc-rh-f-hhkan-probe-max', 'sc-rh-f-hhkan-timeout',
    'sc-rh-f-hhkan-cid', 'sc-rh-f-hhkan-dry-run', 'sc-rh-f-hhkan-whole-season',
  ];
  const elements = {};
  const clickHandlers = {};
  ids.forEach(id => {
    const el = makeElement(id);
    el.addEventListener = (ev, fn) => {
      if (ev === 'click') clickHandlers[id] = fn;
    };
    elements[id] = el;
  });

  const browserUA = 'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 Chrome/134.0.0.0 Safari/537.36';
  const putRequests = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    navigator: { userAgent: browserUA },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      if (method === 'PUT') putRequests.push({ url, body });
      return { ok: true, json: async () => ({ status: 'success', data: [], items: [] }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  const isHidden = id => elements[id].classList.contains('hidden');

  // 2. dian115: shows cookie + user_agent + proxy_url + mirrors + priority + max_credit; hides api-creds / password / username / app-token / hhkan-fields
  sc.openRHProviderModal({
    provider_key: 'dian115',
    display_name: '癫影',
    base_url: 'https://m.dian115.com/',
    enabled: true,
    priority: 90,
    max_credit: 10,
    extra: { preserve_flag: 'keep-me', user_agent: 'OldUA/1.0' },
  });
  assert.equal(isHidden('sc-rh-wrap-creds'), false);
  assert.equal(isHidden('sc-rh-wrap-cookie'), false);
  assert.equal(isHidden('sc-rh-wrap-user-agent'), false);
  assert.equal(isHidden('sc-rh-wrap-api-creds'), true);
  assert.equal(isHidden('sc-rh-wrap-password'), true);
  assert.equal(isHidden('sc-rh-wrap-app-token'), true);
  assert.equal(isHidden('sc-rh-wrap-username'), true);
  assert.equal(isHidden('sc-rh-wrap-mirrors'), false);
  assert.equal(isHidden('sc-rh-wrap-max-credit'), false);
  assert.equal(isHidden('sc-rh-hhkan-fields'), true);
  assert.equal(elements['sc-rh-f-user-agent'].value, 'OldUA/1.0');

  // 3. Click #sc-rh-btn-fill-browser-ua fills navigator.userAgent and save persists extra.user_agent without clobbering existing extra or hidden credentials
  assert.equal(typeof clickHandlers['sc-rh-btn-fill-browser-ua'], 'function', 'fill browser UA button click listener must be bound');
  clickHandlers['sc-rh-btn-fill-browser-ua']();
  assert.equal(elements['sc-rh-f-user-agent'].value, browserUA);

  // Dirty hidden controls in DOM to prove save omits hidden credentials / clear_* / username
  elements['sc-rh-f-clear-password'].checked = true;
  elements['sc-rh-f-clear-api-id'].checked = true;
  elements['sc-rh-f-clear-api-key'].checked = true;
  elements['sc-rh-f-clear-app-token'].checked = true;
  elements['sc-rh-f-password'].value = 'leaked-hidden-pw';
  elements['sc-rh-f-username'].value = 'leaked-hidden-user';
  await sc.saveRHProviderFromModal();

  const dianPut = putRequests.pop();
  assert.ok(dianPut && dianPut.url.endsWith('/providers/dian115'));
  assert.deepEqual(dianPut.body.extra, { preserve_flag: 'keep-me', user_agent: browserUA });
  for (const forbiddenKey of ['password', 'clear_password', 'api_id', 'clear_api_id', 'api_key', 'clear_api_key', 'app_token', 'clear_app_token', 'username']) {
    assert.equal(forbiddenKey in dianPut.body, false, `dian115 PUT payload must omit hidden field ${forbiddenKey}`);
  }
  assert.equal('cookie' in dianPut.body, true);
  assert.equal('clear_cookie' in dianPut.body, true);
  assert.equal('mirror_urls' in dianPut.body, true);
  assert.equal('max_credit' in dianPut.body, true);

  // 4. juying: shows api-creds + cookie + app-token + password + username; hides user_agent + mirrors + max_credit + hhkan-fields
  sc.openRHProviderModal({ provider_key: 'juying', display_name: '聚影', enabled: true, priority: 60 });
  assert.equal(isHidden('sc-rh-wrap-creds'), false);
  assert.equal(isHidden('sc-rh-wrap-api-creds'), false);
  assert.equal(isHidden('sc-rh-wrap-cookie'), false);
  assert.equal(isHidden('sc-rh-wrap-app-token'), false);
  assert.equal(isHidden('sc-rh-wrap-password'), false);
  assert.equal(isHidden('sc-rh-wrap-user-agent'), true);
  assert.equal(isHidden('sc-rh-wrap-username'), false);
  assert.equal(isHidden('sc-rh-wrap-mirrors'), true);
  assert.equal(isHidden('sc-rh-wrap-max-credit'), true);
  assert.equal(isHidden('sc-rh-hhkan-fields'), true);

  // 5. mikan: hides entire #sc-rh-wrap-creds and saves without any credential/clear/mirror/username/max_credit/extra overwrite
  sc.openRHProviderModal({ provider_key: 'mikan', display_name: '蜜柑计划', base_url: 'https://mikanani.me/', enabled: true, priority: 10 });
  assert.equal(isHidden('sc-rh-wrap-creds'), true);
  assert.equal(isHidden('sc-rh-wrap-advanced'), false);
  assert.equal(isHidden('sc-rh-wrap-proxy-url'), false);
  assert.equal(isHidden('sc-rh-wrap-priority'), false);
  assert.equal(isHidden('sc-rh-wrap-mirrors'), true);
  assert.equal(isHidden('sc-rh-wrap-username'), true);
  assert.equal(isHidden('sc-rh-wrap-max-credit'), true);
  elements['sc-rh-f-clear-cookie'].checked = true;
  elements['sc-rh-f-clear-app-token'].checked = true;
  await sc.saveRHProviderFromModal();
  const mikanPut = putRequests.pop();
  assert.ok(mikanPut && mikanPut.url.endsWith('/providers/mikan'));
  for (const forbiddenKey of ['cookie', 'clear_cookie', 'password', 'clear_password', 'api_id', 'clear_api_id', 'api_key', 'clear_api_key', 'app_token', 'clear_app_token', 'mirror_urls', 'username', 'max_credit', 'extra']) {
    assert.equal(forbiddenKey in mikanPut.body, false, `mikan PUT payload must omit hidden field ${forbiddenKey}`);
  }

  // 6. Spot-check remaining profiles (sidhub, gimy, guanying, quanyibao, wn4k, unknown fallback)
  const expected = {
    sidhub: { show: ['sc-rh-wrap-cookie', 'sc-rh-wrap-user-agent', 'sc-rh-wrap-mirrors'], hide: ['sc-rh-wrap-password', 'sc-rh-wrap-api-creds', 'sc-rh-wrap-app-token', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit'] },
    gimy: { show: ['sc-rh-wrap-cookie', 'sc-rh-wrap-user-agent', 'sc-rh-wrap-max-credit'], hide: ['sc-rh-wrap-password', 'sc-rh-wrap-api-creds', 'sc-rh-wrap-app-token', 'sc-rh-wrap-username', 'sc-rh-wrap-mirrors'] },
    guanying: { show: ['sc-rh-wrap-cookie', 'sc-rh-wrap-user-agent', 'sc-rh-wrap-password', 'sc-rh-wrap-mirrors', 'sc-rh-wrap-username'], hide: ['sc-rh-wrap-api-creds', 'sc-rh-wrap-app-token', 'sc-rh-wrap-max-credit'] },
    quanyibao: { show: ['sc-rh-wrap-cookie', 'sc-rh-wrap-user-agent', 'sc-rh-wrap-password', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit'], hide: ['sc-rh-wrap-api-creds', 'sc-rh-wrap-app-token', 'sc-rh-wrap-mirrors'] },
    wn4k: { show: ['sc-rh-wrap-cookie', 'sc-rh-wrap-user-agent', 'sc-rh-wrap-password', 'sc-rh-wrap-username'], hide: ['sc-rh-wrap-api-creds', 'sc-rh-wrap-app-token', 'sc-rh-wrap-mirrors', 'sc-rh-wrap-max-credit'] },
    unknown_custom_site: { show: ['sc-rh-wrap-cookie', 'sc-rh-wrap-user-agent', 'sc-rh-wrap-proxy-url', 'sc-rh-wrap-priority'], hide: ['sc-rh-wrap-password', 'sc-rh-wrap-api-creds', 'sc-rh-wrap-app-token', 'sc-rh-wrap-mirrors', 'sc-rh-wrap-username', 'sc-rh-wrap-max-credit', 'sc-rh-hhkan-fields'] },
  };
  for (const [k, spec] of Object.entries(expected)) {
    sc.openRHProviderModal({ provider_key: k, display_name: k, enabled: true, priority: 50 });
    for (const id of spec.show) assert.equal(isHidden(id), false, `${k} must show ${id}`);
    for (const id of spec.hide) assert.equal(isHidden(id), true, `${k} must hide ${id}`);
  }
});

test('Tab 3 popular run title chart names: cache token poptitle1, run row summaries, legacy fallback, detail modal & zero backdrop-filter', async () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');
  const jsSource = read('static/js/subscriptions.js');

  // 1. Verify poptitle1 cache token appended cleanly after existing prefix
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1/);

  // 2. Verify zero active non-none backdrop-filter in subscriptions.css
  const activeBackdrop = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must keep zero active non-none backdrop-filter');
  assert.match(css, /\.sc-pop-run-charts\s*\{/);
  assert.match(css, /\.sc-pop-run-modal-charts\s*\{/);

  const ids = [
    'sc-pop-runs-tbody', 'sc-pop-runs-fold-bar',
    'sc-pop-run-modal', 'sc-pop-run-modal-title', 'sc-pop-run-modal-meta', 'sc-pop-run-items-tbody',
  ];
  const elements = {};
  ids.forEach(id => { elements[id] = makeElement(id); });

  const detailByID = {
    101: {
      id: 101,
      status: 'completed',
      dry_run: false,
      fetched_count: 10,
      added_count: 2,
      filtered_count: 1,
      source_keys: ['douban_movie', 'tmdb_trending_tv'],
      started_at: '2026-12-31T04:00:00Z',
      finished_at: '2026-12-31T04:00:15Z',
      items: [
        { source: 'douban_movie', title: '豆瓣历史片A', year: 2026, rating: 8.4, decision: 'added', reason: '已自动创建订阅 #1' },
        { source: 'tmdb_trending_tv', title: 'TMDB历史剧B', year: 2026, rating: 8.6, decision: 'filtered', reason: '评分过滤' },
      ],
    },
    102: {
      id: 102,
      status: 'completed',
      dry_run: false,
      fetched_count: 25,
      added_count: 3,
      filtered_count: 0,
      source_names: ['国内院线票房榜', '国内剧集播放榜', 'Bangumi 今日放送', '豆瓣热门电影', 'TMDB 热门剧集'],
      started_at: '2026-12-31T05:00:00Z',
      finished_at: '2026-12-31T05:00:20Z',
      items: [],
    },
    103: {
      id: 103,
      status: 'completed',
      dry_run: false,
      fetched_count: 0,
      added_count: 0,
      filtered_count: 0,
      started_at: '2026-12-31T06:00:00Z',
      finished_at: '2026-12-31T06:00:01Z',
      items: [],
    },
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
      const m = /\/popular\/runs\/(\d+)$/.exec(url);
      if (m && detailByID[Number(m[1])]) {
        return { ok: true, json: async () => ({ status: 'success', data: detailByID[Number(m[1])] }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);

  const sc = ctx.SubscriptionCenter;
  sc.state.popularCharts = [
    { chart_key: 'lighthouse_movie_now', name: '国内院线票房榜' },
  ];
  sc.state.popularRunsFilterExplicit = true;
  sc.state.popularRunsFilter = 'all';
  sc.state.popularRuns = [
    {
      id: 501,
      status: 'completed',
      fetched_count: 10,
      added_count: 1,
      source_names: ['国内院线票房榜'],
      started_at: '2026-12-31T01:00:00Z',
      finished_at: '2026-12-31T01:00:05Z',
    },
    {
      id: 502,
      status: 'completed',
      fetched_count: 20,
      added_count: 2,
      source_names: ['国内院线票房榜', '国内剧集播放榜'],
      started_at: '2026-12-31T02:00:00Z',
      finished_at: '2026-12-31T02:00:08Z',
    },
    {
      id: 503,
      status: 'completed',
      fetched_count: 30,
      added_count: 3,
      source_names: ['国内院线票房榜', '国内剧集播放榜', 'Bangumi 今日放送', '豆瓣新片榜'],
      started_at: '2026-12-31T03:00:00Z',
      finished_at: '2026-12-31T03:00:12Z',
    },
    {
      id: 504,
      status: 'completed',
      fetched_count: 15,
      added_count: 1,
      source_keys: ['douban_movie', 'tmdb_trending_tv'],
      started_at: '2026-12-31T04:00:00Z',
      finished_at: '2026-12-31T04:00:10Z',
    },
    {
      id: 505,
      status: 'completed',
      fetched_count: 0,
      added_count: 0,
      started_at: '2026-12-31T05:00:00Z',
      finished_at: '2026-12-31T05:00:01Z',
    },
  ];

  sc.renderPopularRuns();
  const rows = elements['sc-pop-runs-tbody'].innerHTML.match(/<tr>[\s\S]*?<\/tr>/g) || [];
  assert.equal(rows.length, 5);

  // 1 chart -> exact chart name inside div.sc-pop-run-id-row
  assert.match(rows[0], /<div class="sc-pop-run-id-row"><span class="font-bold sc-pop-run-id-num">#501<\/span><span class="sc-pop-run-charts" title="国内院线票房榜">国内院线票房榜<\/span>/);

  // 2 charts -> "A · B" with title="A、B"
  assert.match(rows[1], /<span class="sc-pop-run-charts" title="国内院线票房榜、国内剧集播放榜">国内院线票房榜 · 国内剧集播放榜<\/span>/);

  // 3+ charts -> "A · B 等 N 榜" with full title listing all names
  assert.match(rows[2], /<span class="sc-pop-run-charts" title="国内院线票房榜、国内剧集播放榜、Bangumi 今日放送、豆瓣新片榜">国内院线票房榜 · 国内剧集播放榜 等 4 榜<\/span>/);

  // Historical run with only legacy source_keys -> mapped to Chinese fallback names
  assert.match(rows[3], /<span class="sc-pop-run-charts" title="豆瓣热门电影、TMDB 热门剧集">豆瓣热门电影 · TMDB 热门剧集<\/span>/);

  // Empty run with 0 charts -> NO sc-pop-run-charts span
  assert.match(rows[4], /#505/);
  assert.doesNotMatch(rows[4], /sc-pop-run-charts/, 'empty run with 0 charts must not render sc-pop-run-charts');

  // Detail modal: legacy source_keys -> title + meta chip + localized item source label
  await sc.openPopularRunDetail(101);
  assert.equal(elements['sc-pop-run-modal-title'].textContent, '运行 #101 · 豆瓣热门电影 · TMDB 热门剧集');
  assert.match(elements['sc-pop-run-modal-meta'].innerHTML, /<span class="sc-chip sc-chip-neutral sc-pop-run-modal-charts" title="豆瓣热门电影、TMDB 热门剧集">豆瓣热门电影、TMDB 热门剧集<\/span>/);
  assert.match(elements['sc-pop-run-items-tbody'].innerHTML, /title="douban_movie">豆瓣热门电影</);
  assert.match(elements['sc-pop-run-items-tbody'].innerHTML, /title="tmdb_trending_tv">TMDB 热门剧集</);

  // Detail modal: 5 charts -> meta chip uses shortText with fullText in title
  await sc.openPopularRunDetail(102);
  assert.equal(elements['sc-pop-run-modal-title'].textContent, '运行 #102 · 国内院线票房榜 · 国内剧集播放榜 等 5 榜');
  assert.match(elements['sc-pop-run-modal-meta'].innerHTML, /<span class="sc-chip sc-chip-neutral sc-pop-run-modal-charts" title="国内院线票房榜、国内剧集播放榜、Bangumi 今日放送、豆瓣热门电影、TMDB 热门剧集">国内院线票房榜 · 国内剧集播放榜 等 5 榜<\/span>/);

  // Detail modal: 0 charts -> falls back cleanly to default title and no chart chip
  await sc.openPopularRunDetail(103);
  assert.equal(elements['sc-pop-run-modal-title'].textContent, '运行 #103 判定明细');
  assert.doesNotMatch(elements['sc-pop-run-modal-meta'].innerHTML, /sc-pop-run-modal-charts/);
});
