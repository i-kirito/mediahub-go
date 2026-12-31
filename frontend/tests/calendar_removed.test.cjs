'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');

function readFrontend(relPath) {
  return fs.readFileSync(path.join(ROOT, relPath), 'utf8');
}

function stripCssComments(css) {
  return css.replace(/\/\*[\s\S]*?\*\//g, '');
}

test('calendar.html template is deleted', () => {
  assert.equal(fs.existsSync(path.join(ROOT, 'templates/calendar.html')), false);
});

test('no user-facing calendar references remain in modified frontend files', () => {
  const targets = [
    'templates/layout.html',
    'static/js/layout-mobile-nav.js',
    'templates/index.html',
    'templates/settings.html',
    'static/js/settings.js',
    'static/js/init.js',
    'static/js/dashboard/state.js',
    'static/js/dashboard/init.js',
    'static/js/dashboard/widgets.js',
    'static/js/dashboard/details.js',
    'static/js/dashboard/utils.js',
    'static/css/dashboard.css',
  ];

  const forbidden = [
    '/calendar',
    'widget-calendar',
    'fetchTodayCalendar',
    'detail-calendar-',
    '追剧日历',
  ];

  for (const relPath of targets) {
    const content = readFrontend(relPath);
    for (const needle of forbidden) {
      assert.equal(
        content.includes(needle),
        false,
        `${relPath} must not contain "${needle}"`
      );
    }
  }
});

test('cache-busting query tokens bumped with -nocal1 on modified frontend assets', () => {
  const layoutHtml = readFrontend('templates/layout.html');
  const indexHtml = readFrontend('templates/index.html');
  const settingsHtml = readFrontend('templates/settings.html');

  assert.match(layoutHtml, /layout-mobile-nav\.js\?v=\{\{\s*asset_version\s*\}\}-20261229-gaps-nocal1/);
  assert.match(indexHtml, /dashboard\.css\?v=\{\{\s*asset_version\s*\}\}-[^"]*-nocal1/);
  assert.match(indexHtml, /dashboard\/state\.js\?v=[^"]*-nocal1/);
  assert.match(indexHtml, /dashboard\/utils\.js\?v=\{\{\s*asset_version\s*\}\}-[^"]*-nocal1/);
  assert.match(indexHtml, /dashboard\/widgets\.js\?v=\{\{\s*asset_version\s*\}\}-[^"]*-nocal1/);
  assert.match(indexHtml, /dashboard\/details\.js\?v=\{\{\s*asset_version\s*\}\}-[^"]*-nocal1/);
  assert.match(indexHtml, /dashboard\/init\.js\?v=\{\{\s*asset_version\s*\}\}-[^"]*-nocal1/);
  assert.match(settingsHtml, /settings\.js\?v=\{\{\s*asset_version\s*\}\}-dbwh1-bento-v3-nocal1/);
});

test('DashboardState prunes widget-calendar from legacy persisted desktop and mobile state', async () => {
  const stateCode = readFrontend('static/js/dashboard/state.js');

  for (const scenario of [
    { device: 'desktop', width: 1280 },
    { device: 'mobile', width: 390 },
  ]) {
    const storageKey = `ep_dashboard_state_${scenario.device}`;
    const store = new Map();
    const legacyState = {
      order: ['widget-attention', 'widget-calendar', 'widget-quality'],
      sizes: { 'widget-attention': '2x4', 'widget-calendar': '2x4', 'widget-quality': '1x4' },
      visible: { 'widget-attention': true, 'widget-calendar': true, 'widget-quality': true },
      manualHeights: { 'widget-calendar': true, 'widget-quality': false },
    };
    store.set(storageKey, JSON.stringify(legacyState));

    const serverState = {
      order: ['widget-attention', 'widget-calendar', 'widget-tasks'],
      sizes: { 'widget-calendar': '2x4', 'widget-tasks': '1x4' },
      visible: { 'widget-calendar': false, 'widget-tasks': true },
      manualHeights: { 'widget-calendar': true },
    };

    const postedBodies = [];
    const ctx = {
      window: { innerWidth: scenario.width },
      localStorage: {
        getItem: (k) => (store.has(k) ? store.get(k) : null),
        setItem: (k, v) => { store.set(k, String(v)); },
        removeItem: (k) => { store.delete(k); },
      },
      document: {
        querySelectorAll: () => [],
      },
      fetch: async (url, opts) => {
        if (opts && opts.method === 'POST') {
          postedBodies.push({ url, body: JSON.parse(opts.body) });
          return { ok: true, json: async () => ({ status: 'success' }) };
        }
        return {
          ok: true,
          json: async () => ({ status: 'success', data: serverState }),
        };
      },
      setTimeout,
      clearTimeout,
      console,
    };
    vm.createContext(ctx);
    vm.runInContext(stateCode, ctx, { filename: 'dashboard/state.js' });

    const DS = ctx.window.DashboardState;
    assert.equal(DS.defaultOrder.includes('widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(DS.widgetNames, 'widget-calendar'), false);

    const loaded = await DS.load();
    assert.equal(loaded.order.includes('widget-calendar'), false, `${scenario.device} order must prune widget-calendar`);
    assert.equal(Object.prototype.hasOwnProperty.call(loaded.sizes, 'widget-calendar'), false, `${scenario.device} sizes must prune widget-calendar`);
    assert.equal(Object.prototype.hasOwnProperty.call(loaded.visible, 'widget-calendar'), false, `${scenario.device} visible must prune widget-calendar`);
    assert.equal(Object.prototype.hasOwnProperty.call(loaded.manualHeights, 'widget-calendar'), false, `${scenario.device} manualHeights must prune widget-calendar`);

    const persistedLocal = JSON.parse(store.get(storageKey));
    assert.equal(persistedLocal.order.includes('widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(persistedLocal.sizes, 'widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(persistedLocal.visible, 'widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(persistedLocal.manualHeights, 'widget-calendar'), false);

    assert.ok(postedBodies.length >= 1, `${scenario.device} should persist pruned layout back to server`);
    const lastPost = postedBodies[postedBodies.length - 1];
    assert.equal(lastPost.url, `/api/dashboard/layout?device=${scenario.device}`);
    assert.equal(lastPost.body.order.includes('widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(lastPost.body.sizes, 'widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(lastPost.body.visible, 'widget-calendar'), false);
    assert.equal(Object.prototype.hasOwnProperty.call(lastPost.body.manualHeights, 'widget-calendar'), false);
  }
});

test('layout-mobile-nav.js drops legacy calendar key from ep_mobile_nav safely', () => {
  const mobileNavCode = readFrontend('static/js/layout-mobile-nav.js');
  const container = {
    innerHTML: '',
    classList: {
      removed: [],
      remove(cls) { this.removed.push(cls); },
    },
  };
  const ctx = {
    window: {
      __EP_NAV_PERMISSIONS: ['all'],
      __EP_NAV_IS_ADMIN: true,
    },
    location: { pathname: '/' },
    localStorage: {
      getItem: (k) => (k === 'ep_mobile_nav' ? JSON.stringify(['calendar', 'requests_admin']) : null),
    },
    document: {
      getElementById: (id) => (id === 'mobile-dynamic-nav-container' ? container : null),
    },
  };
  vm.createContext(ctx);
  vm.runInContext(mobileNavCode, ctx, { filename: 'layout-mobile-nav.js' });

  assert.equal(container.innerHTML.includes('/calendar'), false);
  assert.equal(container.innerHTML.includes('/requests_admin'), true);
  assert.deepEqual(container.classList.removed, ['dynav-init']);
});

test('dashboard.css has balanced braces and zero active backdrop-filter', () => {
  const rawCss = readFrontend('static/css/dashboard.css');
  const css = stripCssComments(rawCss);

  let depth = 0;
  let inSingle = false;
  let inDouble = false;
  let escaped = false;
  for (let i = 0; i < css.length; i += 1) {
    const ch = css[i];
    if (escaped) {
      escaped = false;
      continue;
    }
    if (ch === '\\') {
      escaped = true;
      continue;
    }
    if (!inDouble && ch === '\'') {
      inSingle = !inSingle;
      continue;
    }
    if (!inSingle && ch === '"') {
      inDouble = !inDouble;
      continue;
    }
    if (inSingle || inDouble) continue;
    if (ch === '{') depth += 1;
    else if (ch === '}') {
      depth -= 1;
      assert.ok(depth >= 0, `dashboard.css has unmatched closing brace at offset ${i}`);
    }
  }
  assert.equal(depth, 0, 'dashboard.css braces must be balanced');

  const activeBackdrop = [];
  const re = /(?:^|[;{\s])(?:-webkit-)?backdrop-filter\s*:\s*([^;{}]+)/gi;
  let m;
  while ((m = re.exec(css)) !== null) {
    const val = m[1].trim().toLowerCase();
    if (val !== 'none' && val !== 'initial' && val !== 'unset') {
      activeBackdrop.push(m[0].trim());
    }
  }
  assert.deepEqual(activeBackdrop, [], 'dashboard.css must have 0 active backdrop-filter rules');
});
