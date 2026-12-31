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

test('Tab 3 removal & Tab 5/6 simplification: nopop1 cache bump, zero active backdrop-filter, clean 5-tab template structure', () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');

  // 1. Cache-busting version bumped to -nopop1
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1-washcond1-nopop1/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1-washcond1-nopop1/);
  assert.doesNotMatch(tpl, /-bento-v15\b/);

  // 2. Strictly zero active non-none backdrop-filter in subscriptions.css
  const activeBackdrop = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must have zero active non-none backdrop-filter');

  // 3. Tab 3 popular auto-subscription cleanly removed from template & CSS
  assert.doesNotMatch(tpl, /data-sc-tab="popular"/);
  assert.doesNotMatch(tpl, /id="sc-panel-popular"/);
  assert.doesNotMatch(tpl, /id="sc-pop-run-modal"/);
  assert.doesNotMatch(tpl, /·\s*榜单自动订阅/);
  assert.match(tpl, /<p class="sc-header-sub">内容追更订阅 · 规则模板与导入 · PT 订阅与站点 · 资源源总控<\/p>/);
  assert.doesNotMatch(css, /\.sc-pop-/);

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

  // 5. 5-tab navigation: PT 订阅 & PT 站点 split cleanly without popular tab
  const actualTabs = [...tpl.matchAll(/data-sc-tab="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(actualTabs, ['contents', 'templates', 'pt', 'pt-sites', 'providers']);
  assert.match(tpl, /data-sc-tab="pt"[^>]*>[\s\S]*?<span>PT 订阅<\/span>/);
  assert.match(tpl, /data-sc-tab="pt-sites"[^>]*>[\s\S]*?<span>PT 站点<\/span>/);
  const ptPanel = tpl.slice(tpl.indexOf('id="sc-panel-pt"'), tpl.indexOf('id="sc-panel-pt-sites"'));
  const ptSitesPanel = tpl.slice(tpl.indexOf('id="sc-panel-pt-sites"'), tpl.indexOf('id="sc-panel-providers"'));
  assert.match(ptPanel, /id="sc-pt-search-card"/);
  assert.doesNotMatch(ptPanel, /id="sc-u115-queue-table-wrap"/, '115 upload queue must be removed from subscriptions PT tab');
  assert.doesNotMatch(ptPanel, /id="sc-pt-history-table-wrap"/, 'push history must be removed from subscriptions PT tab');
  assert.doesNotMatch(ptPanel, /data-sc-pt-hist-view=/, 'push history / 115 queue sub-tabs must be removed from subscriptions');
  assert.doesNotMatch(ptPanel, /id="sc-pt-sites-card"/);
  assert.match(ptSitesPanel, /id="sc-pt-sites-card"/);
  assert.match(ptSitesPanel, /id="sc-pt-sites-grid"/);
  assert.match(ptSitesPanel, /id="sc-pt-mp-snapshot-details"/);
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
    'sc-panel-contents', 'sc-panel-templates', 'sc-panel-pt', 'sc-panel-pt-sites', 'sc-panel-providers',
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
  const tabs = ['contents', 'templates', 'pt', 'pt-sites', 'providers'];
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
  assert.equal(sc.state.upload115PollTimer, undefined, 'upload115 polling state must be removed from subscriptions');

  // 2. Switch from pt-sites -> pt: reuses loaded sites (no duplicate /pt/sites fetch), does not fetch removed history/upload115 endpoints
  const siteFetchesBeforePT = apiCalls.filter(u => u.endsWith('/pt/sites')).length;
  sc.switchTab('pt');
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));
  assert.equal(apiCalls.filter(u => u.endsWith('/pt/sites')).length, siteFetchesBeforePT, 'pt tab should reuse already-loaded ptSites');
  assert.equal(apiCalls.some(u => u.includes('/upload115/history')), false, 'pt tab must not poll removed upload115 history');
  assert.equal(apiCalls.some(u => u.includes('/pt/history')), false, 'pt tab must not fetch removed pt history');

  // 3. Switch back to pt-sites cleanly
  sc.switchTab('pt-sites');
  assert.equal(sc.state.activeTab, 'pt-sites');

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

test('Tab 3 removal regression: absent markup/CSS, ?tab=popular & #popular fallback to contents, and Tab 1 popular source filter & badge intact', async () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');
  const jsSource = read('static/js/subscriptions.js');
  const detailsJs = read('static/js/dashboard/details.js');

  // 1. Markup & CSS removal assertions
  assert.doesNotMatch(tpl, /data-sc-tab="popular"/, 'Tab 3 button must be absent from subscriptions.html');
  assert.doesNotMatch(tpl, /id="sc-panel-popular"/, '#sc-panel-popular must be absent from subscriptions.html');
  assert.doesNotMatch(tpl, /id="sc-pop-run-modal"/, '#sc-pop-run-modal must be absent from subscriptions.html');
  assert.doesNotMatch(css, /\.sc-pop-/, '.sc-pop-* rules must be removed from subscriptions.css');

  // 2. Tab 1 source_tag=popular filter option & dashboard label preserved for legacy rows
  const tab1 = tpl.slice(tpl.indexOf('id="sc-panel-contents"'), tpl.indexOf('id="sc-panel-templates"'));
  assert.match(tab1, /<option value="popular">榜单<\/option>/, 'Tab 1 source filter must keep popular option');
  assert.match(detailsJs, /src\s*===\s*'popular'/, 'dashboard details.js must preserve popular source label');

  // 3. Legacy ?tab=popular, #popular, #tab=popular, and sessionStorage='popular' all safely fall back to contents
  const bootWithLocation = async ({ search = '', hash = '', savedTab = '' }) => {
    const tabs = ['contents', 'templates', 'pt', 'pt-sites', 'providers'];
    const elements = {
      'sc-root': makeElement('sc-root'),
      'sc-contents-grid': makeElement('sc-contents-grid'),
      'sc-contents-tbody': makeElement('sc-contents-tbody'),
      'sc-contents-page-info': makeElement('sc-contents-page-info'),
      'sc-contents-count-pill': makeElement('sc-contents-count-pill'),
      'sc-batch-bar': makeElement('sc-batch-bar', { classes: ['hidden'] }),
      'sc-batch-count': makeElement('sc-batch-count'),
    };
    tabs.forEach(t => {
      elements['sc-panel-' + t] = makeElement('sc-panel-' + t, { classes: t === 'contents' ? [] : ['hidden'] });
    });
    const tabBtns = tabs.map(t => {
      const el = makeElement('btn-' + t, { classes: t === 'contents' ? ['is-active'] : [] });
      let aria = t === 'contents' ? 'true' : 'false';
      el.getAttribute = a => (a === 'data-sc-tab' ? t : (a === 'aria-selected' ? aria : ''));
      el.setAttribute = (a, v) => { if (a === 'aria-selected') aria = String(v); };
      return el;
    });
    const sess = savedTab ? { mh_subs_active_tab_v1: savedTab } : {};
    const fetchedUrls = [];
    const errors = [];
    const ctx = {
      URLSearchParams,
      console: { ...console, error: (...args) => errors.push(args.join(' ')) },
      setTimeout,
      clearTimeout,
      location: { search, hash },
      sessionStorage: {
        getItem: k => (Object.prototype.hasOwnProperty.call(sess, k) ? sess[k] : null),
        setItem: (k, v) => { sess[k] = String(v); },
      },
      showToast() {},
      document: {
        readyState: 'complete',
        getElementById: id => elements[id] || null,
        querySelectorAll: sel => (sel === '[data-sc-tab]' ? tabBtns : []),
        addEventListener() {},
      },
      async fetch(url) {
        fetchedUrls.push(String(url));
        if (String(url).includes('/contents?')) {
          return {
            ok: true,
            json: async () => ({
              status: 'success',
              data: {
                total: 1,
                stats: { total: 1, active: 1, movies: 1, tv_shows: 0 },
                items: [{
                  id: 901,
                  title: '历史榜单影片',
                  media_type: 'movie',
                  tmdb_id: 123456,
                  year: 2025,
                  poster_path: '/legacyPop123.jpg',
                  source_tag: 'popular',
                  enabled: true,
                  status: 'active',
                  match_count: 0,
                }],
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
    return { sc: ctx.SubscriptionCenter, elements, fetchedUrls, errors, sess };
  };

  for (const cfg of [
    { search: '?tab=popular' },
    { hash: '#popular' },
    { hash: '#tab=popular' },
    { savedTab: 'popular' },
  ]) {
    const res = await bootWithLocation(cfg);
    assert.equal(res.errors.length, 0, `legacy ${JSON.stringify(cfg)} must produce zero console errors`);
    assert.equal(res.sc.state.activeTab, 'contents', `legacy ${JSON.stringify(cfg)} must fall back to contents`);
    assert.equal(res.elements['sc-panel-contents'].classList.contains('hidden'), false);
    assert.equal(res.sess.mh_subs_active_tab_v1, 'contents');
    assert.equal(res.fetchedUrls.some(u => u.includes('/popular/')), false, 'must never request removed /popular/* APIs');
    // Verify legacy source_tag='popular' card & table badge render cleanly
    assert.match(res.elements['sc-contents-grid'].innerHTML, /榜单/);
    assert.match(res.elements['sc-contents-tbody'].innerHTML, /榜单/);
  }
});
