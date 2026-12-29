const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

function makeClassList(initial) {
  const set = new Set(initial || []);
  return {
    add(...cls) { cls.forEach(c => set.add(c)); },
    remove(...cls) { cls.forEach(c => set.delete(c)); },
    toggle(c, force) {
      if (force === undefined) {
        if (set.has(c)) set.delete(c);
        else set.add(c);
      } else if (force) {
        set.add(c);
      } else {
        set.delete(c);
      }
    },
    contains(c) { return set.has(c); },
    toArray() { return Array.from(set); },
  };
}

function makeEl(id, initial) {
  const listeners = {};
  const attrs = Object.assign({}, (initial && initial.attrs) || {});
  const el = {
    id,
    value: (initial && initial.value) || '',
    checked: Boolean(initial && initial.checked),
    disabled: false,
    textContent: '',
    innerHTML: '',
    classList: makeClassList(initial && initial.classes),
    addEventListener(evt, fn) {
      listeners[evt] = listeners[evt] || [];
      listeners[evt].push(fn);
    },
    trigger(evt, evObj) {
      (listeners[evt] || []).forEach(fn => fn(evObj || { target: el }));
    },
    setAttribute(k, v) { attrs[k] = String(v); },
    getAttribute(k) { return attrs[k] !== undefined ? attrs[k] : null; },
    closest(sel) {
      if (sel.startsWith('#') && sel.slice(1) === id) return el;
      if (sel.startsWith('[') && sel.endsWith(']')) {
        const attr = sel.slice(1, -1);
        if (attrs[attr] !== undefined) return el;
      }
      return null;
    },
  };
  return el;
}

test('PTCustomRSS loads tasks, toggles mode fields, preserves masked RSS URLs, runs dry_run, and opens records/history modals', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/pt-custom-rss.js'), 'utf8');
  const ids = [
    'sc-pt-custom-rss-root',
    'sc-crss-summary-total', 'sc-crss-summary-enabled', 'sc-crss-summary-pending',
    'sc-crss-run-banner', 'sc-crss-task-list',
    'sc-crss-edit-modal', 'sc-crss-edit-title', 'sc-crss-f-id', 'sc-crss-f-name', 'sc-crss-f-mode',
    'sc-crss-f-cron', 'sc-crss-f-urls', 'sc-crss-f-urls-hint', 'sc-crss-f-clear-urls', 'sc-crss-f-clear-urls-wrap',
    'sc-crss-f-include', 'sc-crss-f-exclude', 'sc-crss-f-size', 'sc-crss-f-site', 'sc-crss-f-client',
    'sc-crss-f-save-path', 'sc-crss-f-category', 'sc-crss-f-enabled', 'sc-crss-f-use-filter',
    'sc-crss-f-use-proxy', 'sc-crss-f-notify', 'sc-crss-f-action',
    'sc-crss-subscribe-section', 'sc-crss-wash-section',
    'sc-crss-p-skip-exists', 'sc-crss-p-wait-next', 'sc-crss-p-same-fallback', 'sc-crss-p-dual-ver',
    'sc-crss-p-reject-sub1080', 'sc-crss-p-protect-remux', 'sc-crss-p-no-downgrade', 'sc-crss-p-strict-wash',
    'sc-crss-p-prior-season', 'sc-crss-p-delta', 'sc-crss-p-hist-limit', 'sc-crss-p-label',
    'sc-crss-records-modal', 'sc-crss-records-title', 'sc-crss-records-sub', 'sc-crss-rec-search',
    'sc-crss-import-box', 'sc-crss-import-json', 'sc-crss-records-body',
    'sc-crss-history-modal', 'sc-crss-history-title', 'sc-crss-hist-action', 'sc-crss-hist-count', 'sc-crss-history-body',
  ];
  const elements = {};
  ids.forEach(id => {
    const classes = id.endsWith('-modal') || id.endsWith('-banner') || id === 'sc-crss-subscribe-section' || id === 'sc-crss-import-box' || id === 'sc-crss-f-clear-urls-wrap'
      ? ['hidden']
      : [];
    elements[id] = makeEl(id, { classes });
  });

  const sampleTasks = [
    {
      id: 11,
      name: 'RSS择优洗版（观众）',
      mode: 'quality_wash',
      enabled: true,
      cron_expr: '*/30 * * * *',
      has_rss_urls: true,
      rss_url_count: 2,
      rss_urls_masked: 'https://audiences.me/torrentrss.php?passkey=****',
      rss_domains: ['audiences.me'],
      save_path: '/downloads/complete',
      category: '115',
      use_filter: true,
      notify_enabled: true,
      record_count: 5,
      pending_count: 2,
      history_count: 14,
      last_run_at: '2026-12-29T04:00:00Z',
      last_status: 'ok',
      last_downloaded_count: 1,
      last_skipped_count: 3,
      last_media_groups: 4,
      policy: {
        wait_next_hit: true,
        movie_dual_version: true,
        min_upgrade_delta: 2,
        history_limit: 200,
        allow_single_iso: true,
        pending_fallback_rounds: 5,
        pending_max_candidates: 6,
        pending_max_item_keys: 96,
      },
    },
    {
      id: 12,
      name: '自定义订阅（青蛙）',
      mode: 'custom_subscribe',
      enabled: false,
      cron_expr: '*/20 0-1,22-23 * * *',
      has_rss_urls: true,
      rss_url_count: 1,
      rss_urls_masked: 'https://qingwa.pro/rss?passkey=****',
      rss_domains: ['qingwa.pro'],
      action: 'subscribe',
      size_range: '5-50',
      record_count: 0,
      pending_count: 0,
      history_count: 3,
    },
  ];

  const apiCalls = [];
  const toasts = [];
  const showConfirmCalls = [];
  let nativeConfirmCalls = 0;
  let showConfirmReturn = false;
  const zoomChildren = [];
  const bodyChildren = [];
  const zoomShell = Object.assign(makeEl('ep-zoom-shell'), {
    appendChild(node) { zoomChildren.push(node); return node; },
  });
  elements['ep-zoom-shell'] = zoomShell;

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    confirm: () => { nativeConfirmCalls++; return true; },
    async showConfirm(opts) { showConfirmCalls.push(opts); return showConfirmReturn; },
    showToast(type, title, msg) { toasts.push({ type, title, msg }); },
    document: {
      readyState: 'complete',
      cookie: 'ep_csrf=test_csrf_tok',
      body: {
        appendChild(node) { bodyChildren.push(node); return node; },
      },
      createElement(tag) {
        return Object.assign(makeEl('created-' + tag), { tagName: tag.toUpperCase() });
      },
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      apiCalls.push({ url, method, body, headers: opts && opts.headers });
      if (url.endsWith('/pt/rss-tasks') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', data: sampleTasks }) };
      }
      if (url.endsWith('/pt/config')) {
        return { ok: true, json: async () => ({ status: 'success', data: { download_clients: [{ id: 1, name: 'qB-115', is_default: true }] } }) };
      }
      if (url.endsWith('/pt/sites')) {
        return { ok: true, json: async () => ({ status: 'success', data: [{ id: 5, name: 'Audiences', domain: 'audiences.me' }] }) };
      }
      if (url.endsWith('/pt/rss-tasks/11') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: sampleTasks[0] }) };
      }
      if (url.endsWith('/pt/rss-tasks/11/run') && method === 'POST') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              task_id: 11,
              task_name: 'RSS择优洗版（观众）',
              dry_run: true,
              items_fetched: 3,
              media_groups: 2,
              downloaded_count: 1,
              deferred_count: 1,
              skipped_count: 0,
              decisions: [
                { title: '沙丘2 (2024) [4K]', action: 'first_download', upgrade_priority: 1750, message: '[演练] 同轮命中 2 个不同发布' },
              ],
            },
          }),
        };
      }
      if (url.includes('/pt/rss-tasks/11/records') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: [
              {
                media_key: 'movie:tmdb:693134:4k',
                title: '沙丘2 (2024) [4K]',
                slot: '4k',
                best_upgrade_priority: 1800,
                best_torrent_title: 'Dune.Part.Two.2024.2160p.REMUX-FraMeSToR',
                short_quality: '2160p / Remux / DoVi',
                last_action: 'first_download',
                hit_count: 2,
                download_count: 1,
              },
              {
                media_key: 'movie:tmdb:12345:1080p',
                title: '等待择优片 [1080p]',
                slot: '1080p',
                best_upgrade_priority: 0,
                last_action: 'deferred',
                pending: { state: 'waiting', missed: 1, candidates: [{ torrent_title: 'Pending.2024.1080p.WEB-DL', upgrade_priority: 820 }] },
              },
            ],
          }),
        };
      }
      if (url.includes('/pt/rss-tasks/11/history') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              total: 1,
              items: [{ id: 99, title: '沙丘2', torrent_title: 'Dune.2024.2160p.REMUX', action: 'upgrade', priority: 95, message: '画质提升', dry_run: false, created_at: '2026-12-29T04:05:00Z' }],
            },
          }),
        };
      }
      return { ok: true, json: async () => ({ status: 'success', data: {} }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await new Promise(r => setImmediate(r));

  // 0) init() mounts #sc-pt-custom-rss-modals inside #ep-zoom-shell rather than document.body
  assert.equal(zoomChildren.length, 1);
  assert.equal(zoomChildren[0].id, 'sc-pt-custom-rss-modals');
  assert.equal(bodyChildren.length, 0);

  // 1) Summary & task list rendered with XSS safety & masked URLs
  assert.equal(elements['sc-crss-summary-total'].textContent, '2 个任务');
  assert.equal(elements['sc-crss-summary-enabled'].textContent, '启用 1');
  assert.equal(elements['sc-crss-summary-pending'].textContent, '挂起等待 2');
  assert.match(elements['sc-crss-task-list'].innerHTML, /RSS择优洗版（观众）/);
  assert.match(elements['sc-crss-task-list'].innerHTML, /自定义订阅（青蛙）/);
  assert.match(elements['sc-crss-task-list'].innerHTML, /audiences\.me/);

  // 2) Edit modal opens with blank RSS textarea (never prefills plaintext), masked hint shown, mode toggle works
  ctx.PTCustomRSS.openEditModal(sampleTasks[0]);
  assert.equal(elements['sc-crss-edit-modal'].classList.contains('hidden'), false);
  assert.equal(elements['sc-crss-f-urls'].value, '');
  assert.match(elements['sc-crss-f-urls-hint'].textContent, /passkey=\*\*\*\*/);
  assert.equal(elements['sc-crss-wash-section'].classList.contains('hidden'), false);
  assert.equal(elements['sc-crss-subscribe-section'].classList.contains('hidden'), true);

  // Switch to custom_subscribe mode -> hides wash policy, shows subscribe action
  elements['sc-crss-f-mode'].value = 'custom_subscribe';
  ctx.PTCustomRSS.syncModeVisibility();
  assert.equal(elements['sc-crss-wash-section'].classList.contains('hidden'), true);
  assert.equal(elements['sc-crss-subscribe-section'].classList.contains('hidden'), false);

  // Leaving rss_urls blank omits rss_urls from PUT payload so backend keeps encrypted URLs
  // AND preserves non-form policy fields (allow_single_iso, pending_fallback_rounds, etc.)
  elements['sc-crss-f-mode'].value = 'quality_wash';
  ctx.PTCustomRSS.syncModeVisibility();
  await ctx.PTCustomRSS.saveTask();
  const putCall = apiCalls.find(c => c.url.endsWith('/pt/rss-tasks/11') && c.method === 'PUT');
  assert.ok(putCall, 'expected PUT /pt/rss-tasks/11');
  assert.equal(putCall.headers['X-CSRF-Token'], 'test_csrf_tok');
  assert.equal('rss_urls' in putCall.body, false);
  assert.equal(putCall.body.policy.allow_single_iso, true);
  assert.equal(putCall.body.policy.pending_fallback_rounds, 5);
  assert.equal(putCall.body.policy.pending_max_candidates, 6);
  assert.equal(putCall.body.policy.pending_max_item_keys, 96);

  // 2b) deleteTask prefers global.showConfirm over native confirm and respects cancel/confirm
  showConfirmReturn = false;
  await ctx.PTCustomRSS.deleteTask(sampleTasks[0]);
  assert.equal(showConfirmCalls.length, 1);
  assert.equal(nativeConfirmCalls, 0);
  assert.equal(apiCalls.some(c => c.url.endsWith('/pt/rss-tasks/11') && c.method === 'DELETE'), false);

  showConfirmReturn = true;
  await ctx.PTCustomRSS.deleteTask(sampleTasks[0]);
  assert.equal(showConfirmCalls.length, 2);
  assert.equal(nativeConfirmCalls, 0);
  assert.equal(apiCalls.some(c => c.url.endsWith('/pt/rss-tasks/11') && c.method === 'DELETE'), true);

  // 3) Dry run renders decision banner
  await ctx.PTCustomRSS.runTask(11, true);
  assert.equal(elements['sc-crss-run-banner'].classList.contains('hidden'), false);
  assert.match(elements['sc-crss-run-banner'].innerHTML, /演练结果/);
  assert.match(elements['sc-crss-run-banner'].innerHTML, /沙丘2/);

  // 4) Records modal separates pending pool & baseline records
  await ctx.PTCustomRSS.openRecordsModal(sampleTasks[0]);
  assert.equal(elements['sc-crss-records-modal'].classList.contains('hidden'), false);
  assert.match(elements['sc-crss-records-body'].innerHTML, /挂起等待中（1）/);
  assert.match(elements['sc-crss-records-body'].innerHTML, /基线记录（1）/);

  // 5) History modal renders entries
  await ctx.PTCustomRSS.openHistoryModal(sampleTasks[0]);
  assert.equal(elements['sc-crss-history-modal'].classList.contains('hidden'), false);
  assert.match(elements['sc-crss-history-body'].innerHTML, /洗版升级/);
  assert.equal(elements['sc-crss-hist-count'].textContent, '共 1 条');
});

test('CSS class audit: every .sc-crss-* class in pt-custom-rss.js exists in subscriptions.css (MISSING 0) and zero active backdrop-filter', () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/pt-custom-rss.js'), 'utf8');
  const cssSource = fs.readFileSync(path.join(__dirname, '../static/css/subscriptions.css'), 'utf8');
  const htmlSource = fs.readFileSync(path.join(__dirname, '../templates/subscriptions.html'), 'utf8');

  // Verify subscriptions.html only added #sc-pt-custom-rss-root and pt-custom-rss.js script
  assert.match(htmlSource, /<div id="sc-pt-custom-rss-root"><\/div>/);
  assert.match(htmlSource, /<script src="\/static\/js\/pt-custom-rss\.js\?v=\{\{\s*asset_version\s*\}\}-crss-v1"><\/script>/);

  // Extract every sc-crss-* class referenced inside class="..." attributes in JS (plus dynamic tone pills)
  const used = new Set();
  for (const attr of jsSource.matchAll(/class="([^"]+)"/g)) {
    for (const token of attr[1].split(/\s+/)) {
      if (token.startsWith('sc-crss-') && !token.endsWith('-') && !token.includes("'")) {
        used.add(token);
      }
    }
  }
  ['indigo', 'emerald', 'sky', 'amber', 'rose', 'slate'].forEach(t => used.add('sc-crss-pill-' + t));
  assert.ok(used.size >= 25, 'expected at least 25 distinct .sc-crss-* classes audited, got ' + used.size);

  const missing = [];
  for (const cls of used) {
    const re = new RegExp('\\.' + cls.replace(/[-/\\^$*+?.()|[\]{}]/g, '\\$&') + '(?![a-z0-9_-])');
    if (!re.test(cssSource)) {
      missing.push(cls);
    }
  }
  assert.deepEqual(missing, [], 'Expected MISSING 0 .sc-crss-* CSS classes, missing: ' + missing.join(', '));

  // Verify ZERO active backdrop-filter across the entire subscriptions.css (only 'none' is permitted)
  const activeBackdrop = [];
  for (const m of cssSource.matchAll(/backdrop-filter\s*:\s*([^;!}]+)/gi)) {
    const val = m[1].trim().toLowerCase();
    if (val !== 'none') activeBackdrop.push(m[0].trim());
  }
  assert.deepEqual(activeBackdrop, [], 'Found active backdrop-filter in subscriptions.css: ' + activeBackdrop.join('; '));
});

test('P2-9 regression: sub_admin (__EP_NAV_IS_ADMIN = false, even with ["all"]) triggers ZERO /api/pt-sub/* requests', async () => {
  const jsSource = fs.readFileSync(path.join(__dirname, '../static/js/pt-custom-rss.js'), 'utf8');
  const rootEl = { id: 'sc-pt-custom-rss-root', innerHTML: '', addEventListener() {} };
  const apiCalls = [];
  const ctx = {
    console,
    setTimeout,
    clearTimeout,
    __EP_NAV_IS_ADMIN: false,
    __EP_NAV_PERMISSIONS: ['all'],
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => (id === 'sc-pt-custom-rss-root' ? rootEl : null),
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      apiCalls.push(url);
      return { ok: false, status: 403, json: async () => ({ status: 'error', message: 'forbidden' }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setImmediate(r));
  await ctx.PTCustomRSS.loadTasks();
  assert.equal(ctx.PTCustomRSS.state.mounted, false, 'PTCustomRSS must not mount for sub_admin');
  assert.deepEqual(apiCalls, [], 'sub_admin must trigger ZERO /api/pt-sub/* requests');
});
