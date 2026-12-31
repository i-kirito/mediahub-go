const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

function read(rel) {
  return fs.readFileSync(path.join(__dirname, '..', rel), 'utf8');
}

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add: (...c) => c.forEach(x => set.add(x)),
    remove: (...c) => c.forEach(x => set.delete(x)),
    toggle: (x, force) => {
      if (force === undefined) {
        if (set.has(x)) { set.delete(x); return false; }
        set.add(x); return true;
      }
      if (force) set.add(x); else set.delete(x);
      return !!force;
    },
    contains: x => set.has(x),
  };
}

function makeElement(id, opts = {}) {
  const listeners = {};
  const icon = { classList: makeClassList([]) };
  return {
    id,
    value: opts.value || '',
    checked: !!opts.checked,
    disabled: false,
    innerHTML: '',
    textContent: '',
    dataset: {},
    classList: makeClassList(opts.classes || []),
    addEventListener(type, fn) {
      listeners[type] = listeners[type] || [];
      listeners[type].push(fn);
    },
    async trigger(type, ev = {}) {
      for (const fn of (listeners[type] || [])) {
        await fn(ev);
      }
    },
    querySelector(sel) {
      if (sel === 'i') return icon;
      return null;
    },
    querySelectorAll() { return []; },
    getAttribute() { return ''; },
    setAttribute() {},
    _icon: icon,
  };
}

test('FBZ subscription sync template, cache version, CSS classes, and zero active backdrop-filter', () => {
  const tpl = read('templates/subscriptions.html');
  const css = read('static/css/subscriptions.css');
  const js = read('static/js/subscriptions.js');

  // 1. Source filter option & sync button
  assert.match(tpl, /<option value="fbz_subscription">FBZ 订阅<\/option>/);
  assert.match(tpl, /id="sc-sync-fbz-btn"/);
  assert.match(tpl, /同步 FBZ 订阅/);

  // 2. Cache version bumped with -bento-v16-upload115-fbzsub1
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1/);

  // 3. Source label & CSS classes defined
  assert.match(js, /fbz_subscription:\s*'FBZ 订阅'/);
  for (const cls of ['.sc-fbz-sync-btn', '.sc-fbz-link-tag', '.sc-fbz-link-chip']) {
    assert.ok(css.includes(cls), `Expected ${cls} in subscriptions.css`);
  }

  // 4. Zero active backdrop-filter in subscriptions.css
  const activeBackdrop = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;]+);/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'subscriptions.css must have zero active backdrop-filter');
});

test('FBZ subscription sync button, linked badges, and delete confirmation warnings', async () => {
  const jsSource = read('static/js/subscriptions.js');
  const elements = {};
  const ids = [
    'sc-root', 'sc-sync-fbz-btn', 'sc-filter-q', 'sc-filter-media-type', 'sc-filter-status',
    'sc-filter-source', 'sc-filter-sort', 'sc-contents-grid', 'sc-contents-tbody',
    'sc-contents-page-info', 'sc-contents-count-pill', 'sc-batch-bar', 'sc-batch-count',
    'sc-select-all-contents', 'sc-select-all-grid', 'sc-content-edit-summary',
    'sc-stat-total', 'sc-stat-active', 'sc-stat-wash-pending', 'sc-stat-movies', 'sc-stat-tv',
  ];
  ids.forEach(id => { elements[id] = makeElement(id); });
  elements['sc-filter-status'].value = 'active';
  elements['sc-filter-sort'].value = 'updated_desc';

  const docListeners = {};
  const toasts = [];
  const confirms = [];
  const fetchCalls = [];
  let syncPayload = { status: 'success', data: { fetched: 2, created: 1, linked: 1 } };

  const sampleItems = [
    {
      id: 11,
      title: 'FBZ 来源电影',
      media_type: 'movie',
      tmdb_id: 550,
      source_tag: 'fbz_subscription',
      fbz_linked: true,
      enabled: true,
      status: 'active',
    },
    {
      id: 12,
      title: '手动兼联动剧集',
      media_type: 'tv',
      tmdb_id: 95396,
      season: 2,
      source_tag: 'manual',
      fbz_linked: true,
      enabled: true,
      status: 'active',
    },
    {
      id: 13,
      title: '纯手动电影',
      media_type: 'movie',
      tmdb_id: 693134,
      source_tag: 'manual',
      fbz_linked: false,
      enabled: true,
      status: 'active',
    },
  ];

  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    location: { search: '' },
    showToast(type, title, msg) {
      toasts.push({ type, title, msg });
    },
    showConfirm(opts) {
      confirms.push(opts);
      return Promise.resolve(true);
    },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener(type, fn) {
        docListeners[type] = docListeners[type] || [];
        docListeners[type].push(fn);
      },
    },
    async fetch(url, opts = {}) {
      fetchCalls.push({ url, method: (opts && opts.method) || 'GET' });
      if (url === '/api/subscription-center/fbz-sync') {
        return { ok: true, status: 200, async json() { return syncPayload; } };
      }
      if (url.startsWith('/api/subscription-center/contents?')) {
        return {
          ok: true,
          status: 200,
          async json() {
            return {
              status: 'success',
              items: sampleItems,
              total: sampleItems.length,
              page: 1,
              page_size: 36,
              stats: { total: 3, active: 3, wash_pending: 0, movies: 2, tv_shows: 1 },
            };
          },
        };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', items: [], data: {} }; } };
    },
  };
  ctx.window = ctx;
  ctx.globalThis = ctx;

  vm.runInNewContext(jsSource, ctx);
  await new Promise(r => setTimeout(r, 20));

  // Verify poster wall & table render FBZ 订阅 and lightweight FBZ tag for linked non-fbz_subscription
  assert.match(elements['sc-contents-grid'].innerHTML, /FBZ 订阅/);
  assert.match(elements['sc-contents-grid'].innerHTML, /sc-fbz-link-tag/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /FBZ 订阅/);
  assert.match(elements['sc-contents-tbody'].innerHTML, /sc-fbz-link-chip">FBZ</);

  // Trigger #sc-sync-fbz-btn click -> POST /api/subscription-center/fbz-sync + success toast + reload
  toasts.length = 0;
  fetchCalls.length = 0;
  await elements['sc-sync-fbz-btn'].trigger('click');
  assert.ok(fetchCalls.some(c => c.url === '/api/subscription-center/fbz-sync' && c.method === 'POST'));
  assert.ok(fetchCalls.some(c => c.url.startsWith('/api/subscription-center/contents?')));
  assert.equal(toasts[0].type, 'success');
  assert.match(toasts[0].msg, /新增 1/);
  assert.match(toasts[0].msg, /关联 1/);
  assert.equal(elements['sc-sync-fbz-btn'].disabled, false);

  // Trigger unsupported response -> warning toast
  toasts.length = 0;
  syncPayload = { status: 'success', data: { unsupported: true } };
  await elements['sc-sync-fbz-btn'].trigger('click');
  assert.equal(toasts[0].type, 'warning');
  assert.match(toasts[0].title, /暂不支持/);

  // Trigger no-change response -> info toast
  toasts.length = 0;
  syncPayload = { status: 'success', data: { fetched: 3, created: 0, linked: 0 } };
  await elements['sc-sync-fbz-btn'].trigger('click');
  assert.equal(toasts[0].type, 'info');
  assert.match(toasts[0].msg, /共检查 3 条/);

  // Single delete confirmation mentions FBZ for fbz_subscription / fbz_linked, and does NOT for plain manual
  const clickHandlers = docListeners.click || [];
  const fireAction = async (action, id) => {
    const btn = {
      getAttribute: attr => (attr === 'data-sc-action' ? action : (attr === 'data-sc-id' ? String(id) : '')),
      closest: sel => (sel === '[data-sc-action]' ? btn : null),
    };
    for (const h of clickHandlers) await h({ target: btn });
    await new Promise(r => setTimeout(r, 15));
  };

  confirms.length = 0;
  await fireAction('delete', 12);
  assert.equal(confirms.length, 1);
  assert.match(confirms[0].message, /FBZ/);

  confirms.length = 0;
  await fireAction('delete', 13);
  assert.equal(confirms.length, 1);
  assert.doesNotMatch(confirms[0].message, /FBZ/);

  // Batch delete confirmation mentions FBZ when a linked item is selected
  const changeHandlers = docListeners.change || [];
  const selectCb = {
    checked: true,
    hasAttribute: attr => attr === 'data-sc-select-id',
    getAttribute: attr => (attr === 'data-sc-select-id' ? '11' : ''),
  };
  for (const h of changeHandlers) await h({ target: selectCb });
  confirms.length = 0;
  const batchDelBtn = {
    getAttribute: attr => (attr === 'data-sc-batch' ? 'delete' : ''),
    closest: sel => (sel === '[data-sc-batch]' ? batchDelBtn : null),
  };
  for (const h of clickHandlers) await h({ target: batchDelBtn });
  await new Promise(r => setTimeout(r, 15));
  assert.equal(confirms.length, 1);
  assert.match(confirms[0].message, /FBZ/);
});
