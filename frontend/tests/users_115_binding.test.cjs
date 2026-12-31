const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const scriptPath = path.join(__dirname, '../static/js/users.js');
const cssPath = path.join(__dirname, '../static/css/users.css');
const templatePath = path.join(__dirname, '../templates/users.html');

function createUsersSandbox(fetchImpl) {
  const code = fs.readFileSync(scriptPath, 'utf8');
  const elements = new Map();
  const makeEl = id => ({
    id,
    value: '',
    innerText: '',
    textContent: '',
    innerHTML: '',
    style: { setProperty() {} },
    dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains: () => false },
    setAttribute() {},
    addEventListener() {},
    querySelectorAll: () => [],
  });
  for (const id of [
    'user-list-body-desktop',
    'user-list-body-mobile',
    'search-input',
    'stat-total',
    'stat-tpl-all-vip',
    'stat-tpl-normal',
    'stat-tpl-adult',
    'stat-free-request',
    'stat-tg',
    'stat-active',
    'stat-expiring',
    'stat-error',
    'stat-unbound115',
    'pagination-bar',
    'page-total-count',
    'page-current',
    'page-total-pages',
    'page-numbers',
    'selectAll-desktop',
    'selectAll-mobile',
    'batch-action-bar',
    'batch-count',
  ]) {
    elements.set(id, makeEl(id));
  }

  const storage = new Map();
  const ctx = {
    console,
    URL,
    URLSearchParams,
    AbortController,
    Set,
    Map,
    Date,
    Math,
    Number,
    String,
    Array,
    Object,
    JSON,
    Boolean,
    Promise,
    setTimeout: () => 0,
    clearTimeout: () => {},
    localStorage: {
      getItem: k => (storage.has(k) ? storage.get(k) : null),
      setItem: (k, v) => storage.set(k, String(v)),
    },
    location: { origin: 'http://localhost:10307', search: '' },
    addEventListener() {},
    matchMedia: () => ({ matches: false }),
    document: {
      addEventListener() {},
      getElementById: id => elements.get(id) || null,
      querySelector: () => null,
      querySelectorAll: () => [],
      createElement: () => makeEl('dyn'),
      body: { appendChild() {} },
    },
    ApiCache: {
      getSync: () => null,
      invalidate() {},
      fetch: async () => ({ ok: true, json: async () => ({ status: 'success', data: [] }) }),
    },
    fetch: fetchImpl || (async () => ({ ok: true, json: async () => ({ status: 'success', data: [] }) })),
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(code, ctx);
  return { ctx, elements };
}

test('normalizeBindingUserID and getUser115BindingRow match dashed vs 32-hex UUIDs case-insensitively', async () => {
  const { ctx } = createUsersSandbox(async () => ({
    ok: true,
    json: async () => ({
      status: 'success',
      data: [
        {
          emby_id: 'E1FB3F0A-DC6B-486A-9EEA-D6E0CC47D8C4',
          user_id: 'E1FB3F0A-DC6B-486A-9EEA-D6E0CC47D8C4',
          username: 'MaMba',
          bound: true,
          binding_mode: 'both',
          account_status: 'bound',
        },
        {
          emby_id: '11112222-3333-4444-5555-666677778888',
          user_id: '11112222-3333-4444-5555-666677778888',
          username: 'UnboundOne',
          bound: false,
          account_status: 'unbound',
        },
      ],
    }),
  }));

  assert.equal(ctx.normalizeBindingUserID('E1FB3F0A-DC6B-486A-9EEA-D6E0CC47D8C4'), 'e1fb3f0adc6b486a9eead6e0cc47d8c4');
  assert.equal(ctx.normalizeBindingUserID(' e1fb3f0adc6b486a9eead6e0cc47d8c4 '), 'e1fb3f0adc6b486a9eead6e0cc47d8c4');

  await ctx.loadBindingOverview();

  const matched = ctx.getUser115BindingRow({ Id: 'e1fb3f0adc6b486a9eead6e0cc47d8c4', Name: 'MaMba' });
  assert.ok(matched, '32-hex user ID must match dashed overview row');
  assert.equal(matched.binding_mode, 'both');
  assert.equal(ctx.isUserUnbound115({ Id: 'e1fb3f0adc6b486a9eead6e0cc47d8c4' }), false);
  assert.equal(ctx.isUserUnbound115({ Id: '11112222333344445555666677778888' }), true);
  assert.equal(ctx.exactUnbound115Count(), 1);
});

test('renderUser115BindingBadge renders all dual-track states and escapes XSS payloads', async () => {
  const overviewRows = [
    {
      user_id: 'u-both',
      bound: true,
      binding_mode: 'both',
      account_status: 'bound',
      '115_user_name': '37***56',
      personal_account_name: '我的"个人"<img src=x>',
      assigned_account_name: '共享&小号',
    },
    {
      user_id: 'u-personal',
      bound: true,
      binding_mode: 'personal',
      account_status: 'bound',
      '115_user_name': '99***11',
      personal_account_name: 'Alice<script>alert(1)</script>',
    },
    {
      user_id: 'u-assigned',
      bound: true,
      binding_mode: 'assigned',
      account_status: 'bound',
      assigned_account_name: 'CMS 主号 "115"',
    },
    {
      user_id: 'u-bound-fallback',
      bound: true,
      binding_mode: '',
      account_status: 'bound',
      '115_user_name': '12***89',
    },
    {
      user_id: 'u-expired',
      bound: false,
      binding_mode: '',
      account_status: 'expired',
    },
    {
      user_id: 'u-pending',
      bound: false,
      binding_mode: '',
      account_status: 'pending',
    },
    {
      user_id: 'u-req-unbound',
      bound: false,
      binding_mode: '',
      account_status: 'unbound',
      require_personal_115: true,
    },
    {
      user_id: 'u-opt-unbound',
      bound: false,
      binding_mode: '',
      account_status: 'unbound',
      require_personal_115: false,
    },
  ];

  const { ctx, elements } = createUsersSandbox(async () => ({
    ok: true,
    json: async () => ({ status: 'success', data: overviewRows }),
  }));

  await ctx.loadBindingOverview();

  // exactUnbound115Count counts all rows with bound !== true (4 rows)
  assert.equal(ctx.exactUnbound115Count(), 4);
  assert.equal(elements.get('stat-unbound115').innerText, 4);

  const bothHtml = ctx.renderUser115BindingBadge({ Id: 'u-both' });
  assert.match(bothHtml, /u-badge--emerald/);
  assert.match(bothHtml, /115 双绑/);
  assert.doesNotMatch(bothHtml, /<img/);
  assert.match(bothHtml, /&quot;个人&quot;&lt;img src=x&gt;/);
  assert.match(bothHtml, /共享&amp;小号/);

  const personalHtml = ctx.renderUser115BindingBadge({ Id: 'u-personal' });
  assert.match(personalHtml, /u-badge--emerald/);
  assert.match(personalHtml, /115 个人/);
  assert.doesNotMatch(personalHtml, /<script>/);
  assert.match(personalHtml, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);

  const assignedHtml = ctx.renderUser115BindingBadge({ Id: 'u-assigned' });
  assert.match(assignedHtml, /u-badge--sky/);
  assert.match(assignedHtml, /115 指定/);
  assert.match(assignedHtml, /CMS 主号 &quot;115&quot;/);

  const fallbackHtml = ctx.renderUser115BindingBadge({ Id: 'u-bound-fallback' });
  assert.match(fallbackHtml, /u-badge--emerald/);
  assert.match(fallbackHtml, /115 已绑/);

  const expiredHtml = ctx.renderUser115BindingBadge({ Id: 'u-expired' });
  assert.match(expiredHtml, /u-badge--rose/);
  assert.match(expiredHtml, /115 失效/);
  assert.match(expiredHtml, /授权已过期，需重新绑定/);

  const pendingHtml = ctx.renderUser115BindingBadge({ Id: 'u-pending' });
  assert.match(pendingHtml, /u-badge--amber/);
  assert.match(pendingHtml, /115 待扫码/);
  assert.match(pendingHtml, /等待扫码完成/);

  const reqHtml = ctx.renderUser115BindingBadge({ Id: 'u-req-unbound' });
  assert.match(reqHtml, /u-badge--amber/);
  assert.match(reqHtml, /未绑 115/);
  assert.match(reqHtml, /FBZ 已要求绑定个人 115/);

  // Optional unbound hidden when filter is 'all', shown muted when filter is 'unbound115'
  assert.equal(ctx.renderUser115BindingBadge({ Id: 'u-opt-unbound' }), '');
  vm.runInContext("currentFilter = 'unbound115';", ctx);
  const optUnboundHtml = ctx.renderUser115BindingBadge({ Id: 'u-opt-unbound' });
  assert.match(optUnboundHtml, /u-badge--neutral/);
  assert.match(optUnboundHtml, /未绑 115/);
});

test('renderUsers immediately updates badges in all view when loadBindingOverview resolves', async () => {
  const { ctx, elements } = createUsersSandbox(async () => ({
    ok: true,
    json: async () => ({
      status: 'success',
      data: [
        {
          user_id: 'aaaa1111-2222-3333-4444-555566667777',
          bound: true,
          binding_mode: 'personal',
          account_status: 'bound',
          '115_user_name': '88***22',
        },
      ],
    }),
  }));

  ctx.applyUsersPayload(
    {
      status: 'success',
      data: [
        {
          Id: 'aaaa1111222233334444555566667777',
          Name: 'Alice',
          IsAdmin: false,
          IsDisabled: false,
          EnableAllFolders: true,
        },
      ],
      total: 1,
      total_pages: 1,
      page: 1,
      server_managed: false,
      stats: { total: 1 },
    },
    false
  );

  // Before overview loads, no 115 badge yet
  assert.doesNotMatch(elements.get('user-list-body-desktop').innerHTML, /115 个人/);

  // Once overview resolves, both desktop and mobile render immediately in default 'all' view
  await ctx.loadBindingOverview();
  assert.match(elements.get('user-list-body-desktop').innerHTML, /115 个人/);
  assert.match(elements.get('user-list-body-mobile').innerHTML, /115 个人/);
});

test('Static audit: users.css has zero active backdrop-filter, users.html bumped -fbz115, zero emoji', () => {
  const css = fs.readFileSync(cssPath, 'utf8');
  const js = fs.readFileSync(scriptPath, 'utf8');
  const html = fs.readFileSync(templatePath, 'utf8');

  const cssNoComments = css.replace(/\/\*[\s\S]*?\*\//g, '');
  const activeBackdrop = [...cssNoComments.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'users.css must have zero active non-none backdrop-filter');

  assert.match(css, /\.u-badge--sky\b/);
  assert.match(css, /\.u-badge--rose\b/);
  assert.match(html, /\/static\/css\/users\.css\?v=\{\{ asset_version \}\}-20261225-bento5-fbz115/);
  assert.match(html, /\/static\/js\/users\.js\?v=\{\{ asset_version \}\}-20261225-bento5-fbz115/);

  assert.equal(/\p{Extended_Pictographic}/u.test(css), false, 'users.css must contain zero emoji');
  assert.equal(/\p{Extended_Pictographic}/u.test(js), false, 'users.js must contain zero emoji');
  assert.equal(/\p{Extended_Pictographic}/u.test(html), false, 'users.html must contain zero emoji');
});
