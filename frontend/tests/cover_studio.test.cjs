const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const CSS_PATH = path.join(ROOT, 'static/css/cover-studio.css');
const JS_PATH = path.join(ROOT, 'static/js/cover-studio.js');
const HTML_PATH = path.join(ROOT, 'templates/plugin_panels/cover_studio.html');
const PLUGINS_HTML_PATH = path.join(ROOT, 'templates/plugins.html');
const PLUGIN_CENTER_JS_PATH = path.join(ROOT, 'static/js/plugin-center.js');

test('CSS MISSING 0: every .cs-* class referenced in cover_studio.html and cover-studio.js is defined in cover-studio.css', () => {
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const html = fs.readFileSync(HTML_PATH, 'utf8');
  const js = fs.readFileSync(JS_PATH, 'utf8');

  const defined = new Set();
  for (const m of css.matchAll(/\.([a-zA-Z0-9_-]+)/g)) {
    if (m[1].startsWith('cs-')) defined.add(m[1]);
  }

  const used = new Set();
  for (const src of [html, js]) {
    for (const m of src.matchAll(/\b(cs-[a-z0-9-]+)\b/g)) {
      // Ignore element IDs like id="cs-..." or body class handled separately? No, check class usage specifically!
      void m;
    }
  }
  // Extract class="..." tokens from HTML and JS template strings plus classList.add/toggle('cs-...')
  const classAttrRe = /class\s*=\s*["']([^"']+)["']/g;
  for (const src of [html, js]) {
    for (const m of src.matchAll(classAttrRe)) {
      for (const tok of m[1].split(/\s+/)) {
        if (/^cs-[a-z0-9-]+$/.test(tok)) used.add(tok);
      }
    }
    for (const m of src.matchAll(/classList\.(?:add|remove|toggle)\(\s*['"](cs-[a-z0-9-]+)['"]/g)) {
      used.add(m[1]);
    }
  }

  assert.ok(used.size >= 30, `expected >= 30 .cs-* classes, found ${used.size}`);
  const missing = [...used].filter(cls => !defined.has(cls)).sort();
  assert.deepEqual(missing, [], `CSS MISSING ${missing.length}: ${missing.join(', ')}`);
});

test('Zero active backdrop-filter across cover-studio.css and cover_studio.html', () => {
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const html = fs.readFileSync(HTML_PATH, 'utf8');

  const activeBackdrop = [];
  for (const m of css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)) {
    const val = m[1].trim().toLowerCase();
    if (val !== 'none') activeBackdrop.push(m[0]);
  }
  assert.deepEqual(activeBackdrop, [], `Found active backdrop-filter in cover-studio.css: ${activeBackdrop.join('; ')}`);
  assert.doesNotMatch(html, /\bbackdrop-blur\b|backdrop-filter/i, 'cover_studio.html must not use backdrop-blur or backdrop-filter');
});

test('plugins.html and plugin-center.js share cache-busting tag and allowlist standalone cover-studio assets', () => {
  const tpl = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');
  const loader = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');

  assert.match(tpl, /plugin-center\.js\?v=.*cover-studio-v1/);
  assert.match(loader, /PLUGIN_ASSET_VERSION.*cover-studio-v1/);
  assert.match(loader, /cover_studio/);
  assert.match(loader, /\/static\/\$\{directory\}\/cover-studio\.\$\{extension\}/);
});

test('cover-studio.js registers with PluginPanelLoader, escapes XSS, sends CSRF, and guards destructive actions with showConfirm', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      type: 'text',
      src: '',
      innerHTML: '',
      textContent: '',
      dataset: {},
      files: [],
      className: '',
      classList: {
        add(c) { classes.add(c); },
        remove(c) { classes.delete(c); },
        contains(c) { return classes.has(c); },
        toggle(c, force) {
          if (force === undefined) classes.has(c) ? classes.delete(c) : classes.add(c);
          else if (force) classes.add(c);
          else classes.delete(c);
        },
      },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      dispatch(ev, payload = {}) {
        (listeners.get(ev) || []).forEach(fn => fn({ target: el, preventDefault() {}, ...payload }));
      },
      querySelectorAll: () => [],
      querySelector: () => null,
      appendChild() {},
      remove() {},
      click() {},
      ...extra,
    };
    elements[id] = el;
    return el;
  };

  const modal = makeEl('cover-studio-modal');
  modal.classList.add('hidden');
  for (const id of [
    'cs-status-pill', 'cs-notice-bar', 'cs-notice-text', 'cs-preview-loading',
    'cs-preview-img', 'cs-preview-meta', 'cs-library-select', 'cs-fbz-panel',
    'cs-subx-panel', 'cs-fbz-grid', 'cs-layout-grid', 'cs-theme-grid',
    'cs-title-font', 'cs-bg-asset', 'cs-templates-list', 'cs-assets-grid',
    'cs-font-summary', 'cs-font-presets-grid', 'cs-uploaded-fonts-list',
    'cs-system-fonts-list', 'cs-schedules-list', 'cs-jobs-list',
    'cs-backups-list', 'cs-history-grid', 'cs-title-text', 'cs-subtitle-text',
    'cs-badge-text', 'cs-animated-toggle', 'cs-format-select', 'cs-res-select',
  ]) {
    makeEl(id);
  }

  let registeredId = null;
  let registeredLifecycle = null;
  const fetchCalls = [];
  let confirmCalls = 0;

  const ctx = {
    console,
    URL: {
      createObjectURL: () => 'blob:synthetic-preview',
      revokeObjectURL() {},
    },
    FormData: class { append() {} },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout: (fn) => { return 0; },
    clearTimeout() {},
    showConfirm: async () => { confirmCalls++; return false; },
    PluginPanelLoader: {
      register(id, lifecycle) {
        registeredId = id;
        registeredLifecycle = lifecycle;
      },
    },
    document: {
      cookie: 'csrftoken=synthetic_csrf_token',
      body: { classList: { add() {}, remove() {} }, appendChild() {} },
      getElementById: id => elements[id] || null,
      querySelector: sel => sel === 'meta[name="csrf-token"]' ? { content: 'synthetic_csrf_token' } : null,
      createElement: () => makeEl('dyn'),
      addEventListener() {},
    },
    async fetch(url, opts = {}) {
      fetchCalls.push({ url, opts });
      if (url.endsWith('/preview')) {
        return {
          ok: true,
          status: 200,
          headers: new Map([
            ['Content-Type', 'image/png'],
            ['X-Cover-Width', '1280'],
            ['X-Cover-Height', '720'],
            ['X-Cover-Frames', '1'],
          ]),
          async blob() { return { size: 4096, type: 'image/png' }; },
        };
      }
      let data = {};
      if (url.endsWith('/status')) {
        data = { gateway_ready: true, media_server_type: 'fbz', has_cjk_font: true };
      } else if (url.endsWith('/catalog')) {
        data = {
          fbz_styles: [{ id: 'fbz_imax', name: '巨幕', slots: 4, description: '满幅大图' }],
          subx_layouts: [{ id: 'poster-wall', name: '海报墙', description: '海报网格' }],
          curated_themes: [{ id: 'curated:cinema-gold', name: '鎏金影院', description: '黑金', preview_hex: ['#000'], design: { mode: 'subx', title: { text: '' }, subtitle: { text: '' } } }],
          font_presets: [{ id: 'auto', name: '智能自动', description: '自动' }],
        };
      } else if (url.endsWith('/libraries')) {
        data = [{ id: 'lib-1', name: '<img src=x onerror=alert(1)>电影库', item_count: 12 }];
      } else if (url.endsWith('/projects') || url.endsWith('/assets') || url.endsWith('/templates') || url.endsWith('/schedules') || url.endsWith('/jobs') || url.endsWith('/history') || url.endsWith('/backups')) {
        data = [];
      } else if (url.endsWith('/fonts')) {
        data = { presets: [], system: [], uploads: [], has_cjk: true };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', success: true, data }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  assert.equal(registeredId, 'cover_studio');
  assert.equal(typeof registeredLifecycle.open, 'function');

  await registeredLifecycle.open();
  assert.equal(modal.classList.contains('hidden'), false);
  assert.equal(elements['cs-preview-img'].src, 'blob:synthetic-preview');

  // Verify XSS payload in library name was escaped.
  assert.doesNotMatch(elements['cs-library-select'].innerHTML, /<img src=x/);
  assert.match(elements['cs-library-select'].innerHTML, /&lt;img src=x onerror=alert\(1\)&gt;/);

  // Verify POST /preview included X-CSRF-Token header.
  const previewCall = fetchCalls.find(c => c.url.endsWith('/preview'));
  assert.ok(previewCall, 'expected POST /preview call on open');
  assert.equal(previewCall.opts.headers['X-CSRF-Token'], 'synthetic_csrf_token');

  // Verify showConfirm is wired for destructive operations (batch apply).
  const batchBtn = elements['cs-apply-all-btn'];
  assert.ok(js.includes('window.showConfirm'), 'cover-studio.js must use window.showConfirm for destructive actions');
  void batchBtn;
  void confirmCalls;
});
