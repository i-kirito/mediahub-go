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

test('plugins.html and plugin-center.js share clean cover-studio-v4 cache-busting tag and allowlist standalone cover-studio assets', () => {
  const tpl = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');
  const loader = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');

  assert.match(tpl, /EMBYPULSE_PLUGIN_CONFIG\s*=\s*\{\s*version:\s*\{\{\s*asset_version\s*\|\s*tojson\s*\}\}\s*\}/);
  assert.doesNotMatch(tpl, /EMBYPULSE_PLUGIN_CONFIG.*cover-studio-v4/);
  assert.match(tpl, /plugin-center\.js\?v=.*cover-studio-v4/);
  assert.match(loader, /PLUGIN_ASSET_VERSION.*cover-studio-v4/);
  assert.doesNotMatch(loader, /PLUGIN_ASSET_VERSION.*cover-studio-v3/);
  assert.match(loader, /cover_studio/);
  assert.match(loader, /\/static\/\$\{directory\}\/cover-studio\.\$\{extension\}/);
});

test('FBZ style cards use real backend GIF preview images (no fake .cs-dm-* blocks) and expose MP native controls', () => {
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const html = fs.readFileSync(HTML_PATH, 'utf8');

  assert.doesNotMatch(css, /\.cs-dm-/);
  assert.doesNotMatch(js, /\bcs-dm-/);
  assert.match(js, /cs-fbz-preview-gif/);
  assert.match(js, /\/fbz-previews\/\$\{encodeURIComponent\(st\.id\)\}\?v=cover-studio-v4/);
  assert.match(css, /\.cs-fbz-preview-gif\s*\{/);
  assert.match(css, /\.cs-fbz-preview-fallback\s*\{/);
  for (const id of ['cs-anim-duration', 'cs-reduce-colors', 'cs-title-offset-y', 'cs-color-mode', 'cs-accent-color', 'cs-color-ratio']) {
    assert.match(html, new RegExp(`id="${id}"`), `cover_studio.html missing MP control #${id}`);
  }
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
      if (url.includes('/preview')) {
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
  const previewCall = fetchCalls.find(c => c.url.includes('/preview'));
  assert.ok(previewCall, 'expected POST /preview call on open');
  assert.equal(previewCall.opts.headers['X-CSRF-Token'], 'synthetic_csrf_token');

  // Verify showConfirm is wired for destructive operations (batch apply).
  const batchBtn = elements['cs-apply-all-btn'];
  assert.ok(js.includes('window.showConfirm'), 'cover-studio.js must use window.showConfirm for destructive actions');
  void batchBtn;
  void confirmCalls;
});

test('cover-studio.js renderPreview guards out-of-order responses and closeModal aborts in-flight preview and clears timer', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id) => {
    const classes = new Set();
    const el = {
      id,
      value: '',
      checked: false,
      type: 'text',
      src: '',
      innerHTML: '',
      textContent: '',
      dataset: {},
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
      addEventListener() {},
      querySelectorAll: () => [],
      querySelector: () => null,
    };
    elements[id] = el;
    return el;
  };

  makeEl('cover-studio-modal');
  for (const id of [
    'cs-preview-loading', 'cs-preview-img', 'cs-preview-meta',
    'cs-notice-bar', 'cs-notice-text', 'cs-title-text', 'cs-format-select',
  ]) {
    makeEl(id);
  }
  elements['cs-preview-loading'].classList.add('hidden');

  let blobSeq = 0;
  const revokedUrls = [];
  const clearedTimers = [];
  const pendingPreviews = [];

  const ctx = {
    console,
    AbortController,
    URL: {
      createObjectURL: (blob) => `blob:preview-${blob.id}`,
      revokeObjectURL: (url) => { revokedUrls.push(url); },
    },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout: () => 42,
    clearTimeout: (id) => { clearedTimers.push(id); },
    document: {
      cookie: '',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      addEventListener() {},
    },
    fetch(url, opts = {}) {
      if (url.includes('/preview')) {
        return new Promise((resolve, reject) => {
          pendingPreviews.push({ signal: opts.signal, resolve, reject });
        });
      }
      return Promise.resolve({ ok: true, status: 200, async json() { return { status: 'success', success: true, data: {} }; } });
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  const panel = ctx.window.CoverStudioPanel;

  // Start slow request #1, then fast request #2.
  const p1 = panel.renderPreview();
  const p2 = panel.renderPreview();
  assert.equal(pendingPreviews.length, 2);
  assert.equal(pendingPreviews[0].signal.aborted, true, 'first in-flight preview must be aborted when newer preview starts');
  assert.equal(pendingPreviews[1].signal.aborted, false);

  // Resolve #2 first (newer response).
  const id2 = ++blobSeq;
  pendingPreviews[1].resolve({
    ok: true,
    status: 200,
    headers: new Map([['Content-Type', 'image/png'], ['X-Cover-Width', '1280'], ['X-Cover-Height', '720'], ['X-Cover-Frames', '1']]),
    async blob() { return { id: id2, size: 1024, type: 'image/png' }; },
  });
  await p2;
  assert.equal(elements['cs-preview-img'].src, `blob:preview-${id2}`);
  assert.equal(elements['cs-preview-loading'].classList.contains('hidden'), true);
  assert.equal(panel.state.rendering, false);

  // Resolve stale #1 afterwards (simulating out-of-order network response): must NOT overwrite #2.
  const id1 = ++blobSeq;
  pendingPreviews[0].resolve({
    ok: true,
    status: 200,
    headers: new Map([['Content-Type', 'image/gif'], ['X-Cover-Width', '960'], ['X-Cover-Height', '540'], ['X-Cover-Frames', '12']]),
    async blob() { return { id: id1, size: 8192, type: 'image/gif' }; },
  });
  await p1;
  assert.equal(elements['cs-preview-img'].src, `blob:preview-${id2}`, 'stale response must not overwrite newer preview');
  assert.deepEqual(revokedUrls, [], 'stale response must not revoke newer preview object URL');

  // Start #3 and closeModal while in-flight + with pending debounce timer.
  panel.state.previewTimer = 99;
  const p3 = panel.renderPreview();
  assert.equal(pendingPreviews.length, 3);
  assert.equal(elements['cs-preview-loading'].classList.contains('hidden'), false);

  panel.close();
  assert.ok(clearedTimers.includes(99), 'closeModal must clear pending previewTimer');
  assert.equal(pendingPreviews[2].signal.aborted, true, 'closeModal must abort in-flight preview request');
  assert.equal(elements['cs-preview-loading'].classList.contains('hidden'), true);
  assert.equal(panel.state.rendering, false);

  const abortErr = new Error('aborted');
  abortErr.name = 'AbortError';
  pendingPreviews[2].reject(abortErr);
  await p3;
  assert.equal(elements['cs-notice-text'].textContent, '', 'AbortError must be silently ignored');
});

test('cover-studio.js supports URL-delivery preview, blob->dataURL fallback on img error, and clears loading on failure', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id) => {
    const classes = new Set();
    const listeners = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      type: 'text',
      hidden: false,
      complete: false,
      naturalWidth: 0,
      naturalHeight: 0,
      _src: '',
      get src() { return this._src; },
      set src(v) {
        this._src = v;
        const handlers = [...(listeners.get('load') || []), ...(listeners.get('error') || [])];
        void handlers;
        if (typeof this.onSrcAssigned === 'function') this.onSrcAssigned(v);
      },
      innerHTML: '',
      textContent: '',
      dataset: {},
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
      removeEventListener(ev, fn) {
        if (!listeners.has(ev)) return;
        listeners.set(ev, listeners.get(ev).filter(x => x !== fn));
      },
      emit(ev) {
        const list = [...(listeners.get(ev) || [])];
        listeners.set(ev, []);
        list.forEach(fn => fn());
      },
      querySelectorAll: () => [],
      querySelector: () => null,
    };
    elements[id] = el;
    return el;
  };

  makeEl('cover-studio-modal');
  for (const id of [
    'cs-preview-loading', 'cs-preview-loading-text', 'cs-preview-error', 'cs-preview-error-text',
    'cs-preview-img', 'cs-preview-meta', 'cs-notice-bar', 'cs-notice-text', 'cs-title-text', 'cs-format-select',
  ]) {
    makeEl(id);
  }
  elements['cs-preview-loading'].classList.add('hidden');
  elements['cs-preview-loading'].hidden = true;
  elements['cs-preview-error'].classList.add('hidden');
  elements['cs-preview-error'].hidden = true;

  let mode = 'url';
  const ctx = {
    console,
    Image: function () {},
    AbortController,
    URL: {
      createObjectURL: () => 'blob:blocked-by-csp',
      revokeObjectURL() {},
    },
    FileReader: class {
      readAsDataURL() {
        this.result = 'data:image/png;base64,iVBORw0KGgo=';
        setTimeout(() => this.onload && this.onload(), 0);
      }
    },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout,
    clearTimeout,
    setInterval: () => 1,
    clearInterval() {},
    document: {
      cookie: '',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      addEventListener() {},
    },
    async fetch(url) {
      if (!url.includes('/preview')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: {} }; } };
      }
      if (mode === 'url') {
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'application/json; charset=utf-8']]),
          async json() {
            return {
              status: 'success',
              success: true,
              data: {
                preview_url: '/api/plugins/cover_studio/preview/tok123',
                mime_type: 'image/png',
                width: 1280,
                height: 720,
                frames: 1,
                size_bytes: 204800,
                poster_source: 'media',
                poster_count: 6,
              },
            };
          },
        };
      }
      if (mode === 'blob-fallback') {
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'image/png'], ['X-Cover-Width', '1280'], ['X-Cover-Height', '720'], ['X-Cover-Frames', '1']]),
          async blob() { return { size: 4096, type: 'image/png' }; },
        };
      }
      return {
        ok: false,
        status: 500,
        headers: new Map([['Content-Type', 'application/json']]),
        async json() { return { status: 'error', message: 'render failed' }; },
      };
    },
  };
  ctx.window = ctx;

  // Simulate browser image load/error transitions.
  elements['cs-preview-img'].onSrcAssigned = (v) => {
    setTimeout(() => {
      if (v.startsWith('blob:')) {
        elements['cs-preview-img'].naturalWidth = 0;
        elements['cs-preview-img'].naturalHeight = 0;
        elements['cs-preview-img'].emit('error');
      } else {
        elements['cs-preview-img'].complete = true;
        elements['cs-preview-img'].naturalWidth = 1280;
        elements['cs-preview-img'].naturalHeight = 720;
        elements['cs-preview-img'].emit('load');
      }
    }, 0);
  };

  vm.runInNewContext(js, ctx);
  const panel = ctx.window.CoverStudioPanel;

  // 1. Same-origin URL delivery succeeds and hides loading mask cleanly.
  mode = 'url';
  await panel.renderPreview();
  assert.equal(elements['cs-preview-img'].src, '/api/plugins/cover_studio/preview/tok123');
  assert.equal(elements['cs-preview-loading'].classList.contains('hidden'), true);
  assert.equal(elements['cs-preview-loading'].hidden, true);
  assert.equal(elements['cs-preview-error'].hidden, true);
  assert.match(elements['cs-preview-meta'].textContent, /真实海报 6 张/);

  // 2. When blob: URL errors (e.g. strict CSP), falls back automatically to data: URL.
  mode = 'blob-fallback';
  await panel.renderPreview();
  assert.equal(elements['cs-preview-img'].src, 'data:image/png;base64,iVBORw0KGgo=');
  assert.equal(elements['cs-preview-loading'].hidden, true);
  assert.equal(elements['cs-preview-error'].hidden, true);

  // 3. On server error, loading hides and error overlay displays readable message.
  mode = 'fail';
  await panel.renderPreview();
  assert.equal(elements['cs-preview-loading'].classList.contains('hidden'), true);
  assert.equal(elements['cs-preview-loading'].hidden, true);
  assert.equal(elements['cs-preview-error'].hidden, false);
  assert.match(elements['cs-preview-error-text'].textContent, /render failed/);
});

test('cover-studio.js commits preview state atomically, revokes failed ObjectURLs, and cleans up superseded image listeners', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id) => {
    const classes = new Set();
    const listeners = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      type: 'text',
      hidden: false,
      complete: false,
      naturalWidth: 0,
      naturalHeight: 0,
      _src: '',
      _attrSrc: null,
      get src() { return this._src; },
      set src(v) {
        this._src = v;
        this._attrSrc = v;
        if (typeof this.onSrcAssigned === 'function') this.onSrcAssigned(v);
      },
      getAttribute(name) {
        return name === 'src' ? this._attrSrc : null;
      },
      removeAttribute(name) {
        if (name === 'src') {
          this._src = '';
          this._attrSrc = null;
        }
      },
      innerHTML: '',
      textContent: '',
      dataset: {},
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
      removeEventListener(ev, fn) {
        if (!listeners.has(ev)) return;
        listeners.set(ev, listeners.get(ev).filter(x => x !== fn));
      },
      listenerCount(ev) {
        return (listeners.get(ev) || []).length;
      },
      emit(ev) {
        const list = [...(listeners.get(ev) || [])];
        list.forEach(fn => fn());
      },
      querySelectorAll: () => [],
      querySelector: () => null,
    };
    elements[id] = el;
    return el;
  };

  makeEl('cover-studio-modal');
  for (const id of [
    'cs-preview-loading', 'cs-preview-loading-text', 'cs-preview-error', 'cs-preview-error-text',
    'cs-preview-img', 'cs-preview-meta', 'cs-notice-bar', 'cs-notice-text', 'cs-title-text', 'cs-format-select',
  ]) {
    makeEl(id);
  }

  const revokedUrls = [];
  let blobCounter = 0;
  let fetchMode = 'url-good';

  const ctx = {
    console,
    Image: function () {},
    AbortController,
    URL: {
      createObjectURL: () => `blob:obj-${++blobCounter}`,
      revokeObjectURL: (u) => { revokedUrls.push(u); },
    },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout,
    clearTimeout,
    setInterval: () => 1,
    clearInterval() {},
    document: {
      cookie: '',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      addEventListener() {},
    },
    async fetch(url) {
      if (!url.includes('/preview')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: {} }; } };
      }
      if (fetchMode === 'url-good') {
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'application/json']]),
          async json() {
            return {
              status: 'success',
              data: {
                preview_url: '/api/plugins/cover_studio/preview/tok-good',
                mime_type: 'image/png',
                width: 1280,
                height: 720,
                frames: 1,
                size_bytes: 10240,
              },
            };
          },
        };
      }
      if (fetchMode === 'blob-bad-decode') {
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'image/gif'], ['X-Cover-Width', '960'], ['X-Cover-Height', '540'], ['X-Cover-Frames', '8']]),
          async blob() { return { size: 8192, type: 'image/gif' }; },
        };
      }
      if (fetchMode === 'blob-hang') {
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'image/png'], ['X-Cover-Width', '1280'], ['X-Cover-Height', '720'], ['X-Cover-Frames', '1']]),
          async blob() { return { size: 2048, type: 'image/png' }; },
        };
      }
      return {
        ok: true,
        status: 200,
        headers: new Map([['Content-Type', 'application/json']]),
        async json() {
          return {
            status: 'success',
            data: {
              preview_url: '/api/plugins/cover_studio/preview/tok-second',
              mime_type: 'image/jpeg',
              width: 1280,
              height: 720,
              frames: 1,
              size_bytes: 20480,
            },
          };
        },
      };
    },
  };
  ctx.window = ctx;

  const img = elements['cs-preview-img'];
  let deferLoadFor = null;
  img.onSrcAssigned = (v) => {
    if (v === deferLoadFor) return;
    setTimeout(() => {
      if (v.startsWith('blob:')) {
        img.naturalWidth = 0;
        img.naturalHeight = 0;
        img.emit('error');
      } else {
        img.complete = true;
        img.naturalWidth = 1280;
        img.naturalHeight = 720;
        img.emit('load');
      }
    }, 0);
  };

  vm.runInNewContext(js, ctx);
  const panel = ctx.window.CoverStudioPanel;

  // 1. Initial URL preview succeeds and commits state.
  fetchMode = 'url-good';
  await panel.renderPreview();
  assert.equal(panel.state.previewUrl, '/api/plugins/cover_studio/preview/tok-good');
  assert.equal(panel.state.previewMime, 'image/png');
  assert.equal(panel.state.previewImageCleanup, null);

  // 2. Subsequent blob preview fails image decoding (no FileReader fallback):
  //    previous committed state must remain intact and failed ObjectURL must be revoked.
  fetchMode = 'blob-bad-decode';
  await panel.renderPreview();
  assert.equal(panel.state.previewUrl, '/api/plugins/cover_studio/preview/tok-good', 'failed decode must not overwrite prior previewUrl');
  assert.equal(panel.state.previewMime, 'image/png', 'failed decode must not overwrite prior previewMime');
  assert.ok(revokedUrls.includes('blob:obj-1'), 'failed ObjectURL must be revoked immediately');
  assert.equal(panel.state.previewImageCleanup, null);

  // 3. Concurrent renderPreview: first image stays pending while second starts;
  //    first cleanup must be revoked immediately and never interfere with second result.
  deferLoadFor = 'blob:obj-2';
  fetchMode = 'blob-hang';
  const p1 = panel.renderPreview();
  // Wait a microtask tick so p1 reaches loadImageElement and registers previewImageCleanup.
  await new Promise(r => setTimeout(r, 10));
  assert.equal(typeof panel.state.previewImageCleanup, 'function', 'first pending load must register previewImageCleanup');
  assert.equal(img.listenerCount('load'), 1);
  assert.equal(img.listenerCount('error'), 1);

  const firstCleanup = panel.state.previewImageCleanup;
  fetchMode = 'url-second';
  deferLoadFor = null;
  const p2 = panel.renderPreview();
  assert.notEqual(panel.state.previewImageCleanup, firstCleanup, 'second renderPreview must clear previous previewImageCleanup immediately');
  assert.equal(img.listenerCount('load'), 0, 'previous image load listener must be detached before second fetch completes');

  await Promise.all([p1, p2]);
  assert.ok(revokedUrls.includes('blob:obj-2'), 'superseded ObjectURL must be revoked');
  assert.equal(panel.state.previewUrl, '/api/plugins/cover_studio/preview/tok-second');
  assert.equal(panel.state.previewMime, 'image/jpeg');
  assert.equal(img.src, '/api/plugins/cover_studio/preview/tok-second');
  assert.equal(panel.state.previewImageCleanup, null);
});

test('cover-studio.js defaults to animated GIF in FBZ mode, switches inspector sub-tabs, and syncs color swatches & sliders', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const selectorBuckets = {
    '[data-cs-inspector]': [],
    '[data-cs-inspector-pane]': [],
    '[data-cs-mode]': [],
    '[data-cs-swatch-target]': [],
    '[data-cs-motion-preset]': [],
  };
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      disabled: false,
      type: 'text',
      tagName: 'INPUT',
      style: {},
      src: '',
      innerHTML: '',
      textContent: '',
      dataset: {},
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
      closest: () => null,
      querySelectorAll: (sel) => selectorBuckets[sel] || [],
      querySelector: () => null,
      ...extra,
    };
    if (id) elements[id] = el;
    return el;
  };

  const modal = makeEl('cover-studio-modal');
  modal.classList.add('hidden');
  for (const id of [
    'cs-status-pill', 'cs-notice-bar', 'cs-notice-text', 'cs-preview-loading',
    'cs-preview-img', 'cs-preview-meta', 'cs-motion-dot', 'cs-motion-pill-text',
    'cs-library-select', 'cs-fbz-panel', 'cs-subx-panel', 'cs-fbz-grid',
    'cs-layout-grid', 'cs-theme-grid', 'cs-title-font', 'cs-bg-asset',
    'cs-title-text', 'cs-subtitle-text', 'cs-badge-text', 'cs-res-select',
    'cs-frames-val', 'cs-fps-val', 'cs-title-color-swatch', 'cs-title-color-hex',
    'cs-quick-poster-strip', 'cs-current-cover-stage', 'cs-current-cover-img',
    'cs-current-cover-empty',
  ]) {
    makeEl(id);
  }
  makeEl('cs-animated-toggle', { type: 'checkbox', checked: true });
  makeEl('cs-format-select', { tagName: 'SELECT', value: 'gif' });
  makeEl('cs-frames-input', { type: 'range', value: '16' });
  makeEl('cs-fps-input', { type: 'range', value: '10' });
  makeEl('cs-title-color', { type: 'color', value: '#ffffff' });

  for (const pane of ['motion', 'typography', 'backdrop', 'layers']) {
    const btn = makeEl('', { dataset: { csInspector: pane } });
    const box = makeEl('', { dataset: { csInspectorPane: pane } });
    if (pane === 'motion') btn.classList.add('is-active');
    else box.classList.add('hidden');
    selectorBuckets['[data-cs-inspector]'].push(btn);
    selectorBuckets['[data-cs-inspector-pane]'].push(box);
  }
  for (const mode of ['fbz', 'subx']) {
    const btn = makeEl('', { dataset: { csMode: mode } });
    if (mode === 'fbz') btn.classList.add('is-active');
    selectorBuckets['[data-cs-mode]'].push(btn);
  }
  const quickSwatch = makeEl('', { dataset: { csSwatchTarget: 'cs-title-color', csSwatchColor: '#fde68a' } });
  selectorBuckets['[data-cs-swatch-target]'].push(quickSwatch);

  const previewBodies = [];
  const ctx = {
    console,
    AbortController,
    URL: { createObjectURL: () => 'blob:gif', revokeObjectURL() {} },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout: () => 1,
    clearTimeout() {},
    document: {
      cookie: '',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      addEventListener() {},
    },
    async fetch(url, opts = {}) {
      if (url.includes('/preview')) {
        previewBodies.push(JSON.parse(opts.body));
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'application/json']]),
          async json() {
            return {
              status: 'success',
              data: {
                preview_url: '/api/plugins/cover_studio/preview/gif-tok',
                mime_type: 'image/gif',
                width: 768,
                height: 432,
                frames: 12,
                size_bytes: 512000,
                poster_source: 'media',
                poster_count: 4,
              },
            };
          },
        };
      }
      const data = url.endsWith('/status')
        ? { gateway_ready: true, media_server_type: 'fbz', has_cjk_font: true }
        : url.endsWith('/catalog')
          ? { fbz_styles: [{ id: 'fbz_imax', name: '巨幕', slots: 4, description: '满幅大图' }], subx_layouts: [], curated_themes: [], font_presets: [] }
          : url.endsWith('/libraries')
            ? [{ id: 'lib-1', name: '4K 电影', item_count: 42 }]
            : url.endsWith('/fonts')
              ? { presets: [], system: [], uploads: [], has_cjk: true }
              : [];
      return { ok: true, status: 200, async json() { return { status: 'success', data }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  const panel = ctx.window.CoverStudioPanel;

  // 1. Default open in FBZ mode renders animated GIF immediately with sliders enabled.
  await panel.open();
  assert.equal(panel.state.design.mode, 'fbz');
  assert.equal(panel.state.design.animated, true);
  assert.equal(panel.state.design.format, 'gif');
  assert.equal(elements['cs-animated-toggle'].checked, true);
  assert.equal(elements['cs-format-select'].value, 'gif');
  assert.equal(elements['cs-frames-input'].disabled, false);
  assert.equal(elements['cs-fps-input'].disabled, false);
  assert.equal(previewBodies[0].design.animated, true);
  assert.equal(previewBodies[0].design.format, 'gif');
  assert.equal(elements['cs-motion-dot'].classList.contains('is-live'), true);
  assert.match(elements['cs-motion-pill-text'].textContent, /动态 GIF 播放中.*12帧.*10fps/);

  // 2. Switching to SubX mode defaults to static PNG; switching back to FBZ restores animated GIF.
  selectorBuckets['[data-cs-mode]'][1].dispatch('click');
  assert.equal(panel.state.design.mode, 'subx');
  assert.equal(panel.state.design.animated, false);
  assert.equal(panel.state.design.format, 'png');
  selectorBuckets['[data-cs-mode]'][0].dispatch('click');
  assert.equal(panel.state.design.mode, 'fbz');
  assert.equal(panel.state.design.animated, true);
  assert.equal(panel.state.design.format, 'gif');

  // 3. Switching all 4 inspector sub-tabs toggles active tab & visible pane cleanly.
  for (let i = 0; i < 4; i++) {
    selectorBuckets['[data-cs-inspector]'][i].dispatch('click');
    selectorBuckets['[data-cs-inspector-pane]'].forEach((paneEl, idx) => {
      assert.equal(paneEl.classList.contains('hidden'), idx !== i);
    });
  }

  // 4. Quick color swatch dot syncs native color input, swatch preview chip, uppercase Hex text, and design state.
  quickSwatch.dispatch('click');
  assert.equal(elements['cs-title-color'].value, '#fde68a');
  assert.equal(elements['cs-title-color-swatch'].style.background, '#FDE68A');
  assert.equal(elements['cs-title-color-hex'].textContent, '#FDE68A');
  assert.equal(panel.state.design.title.color, '#fde68a');

  // 5. Slider input updates numeric value capsule and design state live.
  elements['cs-frames-input'].value = '20';
  elements['cs-frames-input'].dispatch('input');
  assert.equal(elements['cs-frames-val'].textContent, '20 帧');
  assert.equal(panel.state.design.frames, 20);
});

test('PR #98 review regressions: slider precision/bounds, stage topbar & mobile caption clearance, quick-poster empty full-span, same-mode SubX GIF guard, and hidden text layer sync', async () => {
  const html = fs.readFileSync(HTML_PATH, 'utf8');
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const js = fs.readFileSync(JS_PATH, 'utf8');

  // 1. P1: Sliders use 0.01/1 precision and match NormalizeDesign() bounds so 0.62/0.42/saved values are never snapped or clipped.
  const expectRange = (id, attrs) => {
    const m = html.match(new RegExp(`<input[^>]*id="${id}"[^>]*>`));
    assert.ok(m, `missing range input #${id}`);
    for (const [k, v] of Object.entries(attrs)) {
      assert.match(m[0], new RegExp(`\\b${k}="${v.replace('.', '\\.')}"`), `#${id} expected ${k}="${v}" in ${m[0]}`);
    }
  };
  expectRange('cs-overlay-opacity', { min: '0', max: '1', step: '0.01', value: '0.62' });
  expectRange('cs-overlay-vignette', { min: '0', max: '1', step: '0.01', value: '0.42' });
  expectRange('cs-poster-opacity', { min: '0.01', max: '1', step: '0.01', value: '0.96' });
  expectRange('cs-title-size', { min: '36', max: '260', step: '1' });
  expectRange('cs-subtitle-size', { min: '18', max: '120', step: '1' });
  expectRange('cs-frames-input', { min: '4', max: '30', step: '1' });
  expectRange('cs-fps-input', { min: '4', max: '20', step: '1' });
  expectRange('cs-poster-radius', { min: '0', max: '80', step: '1' });
  expectRange('cs-poster-gap', { min: '0', max: '80', step: '1' });
  expectRange('cs-poster-scale', { min: '0.4', max: '1.8', step: '0.01' });
  expectRange('cs-poster-rotation', { min: '-45', max: '45', step: '1' });
  expectRange('cs-bg-brightness', { min: '0.2', max: '2.0', step: '0.01' });
  expectRange('cs-title-shadow', { min: '0', max: '1', step: '0.01' });

  // 2. P2: Unified flex .cs-stage-topbar wraps pill & right controls; mobile caption raised to bottom: 42px; empty state spans 1 / -1.
  assert.match(html, /<div class="cs-stage-topbar">[\s\S]*id="cs-motion-pill"[\s\S]*class="cs-stage-overlay-right"[\s\S]*<\/div>/);
  assert.match(css, /\.cs-stage-topbar\s*\{[^}]*display:\s*flex;/);
  assert.match(css, /@media\s*\(max-width:\s*680px\)[\s\S]*\.cs-current-cover-caption\s*\{[^}]*bottom:\s*42px;/);
  assert.match(css, /\.cs-span-full\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;/);
  assert.match(js, /cs-empty-state cs-span-full/);

  // 3. P2: Clicking SubX mode again while SubX animated GIF is ON must NOT reset to PNG,
  //    and syncControlsFromDesign() must merge getLayerVisible() so hidden text layers stay hidden.
  const elements = {};
  const selectorBuckets = {
    '[data-cs-mode]': [],
  };
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      disabled: false,
      type: 'text',
      tagName: 'INPUT',
      style: {},
      src: '',
      innerHTML: '',
      textContent: '',
      dataset: {},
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
      closest: () => null,
      querySelectorAll: (sel) => selectorBuckets[sel] || [],
      querySelector: () => null,
      ...extra,
    };
    if (id) elements[id] = el;
    return el;
  };

  makeEl('cover-studio-modal');
  for (const id of [
    'cs-status-pill', 'cs-notice-bar', 'cs-notice-text', 'cs-preview-loading',
    'cs-preview-img', 'cs-preview-meta', 'cs-motion-dot', 'cs-motion-pill-text',
    'cs-library-select', 'cs-fbz-panel', 'cs-subx-panel', 'cs-quick-poster-strip',
  ]) {
    makeEl(id);
  }
  makeEl('cs-animated-toggle', { type: 'checkbox', checked: false });
  makeEl('cs-format-select', { tagName: 'SELECT', value: 'png' });
  makeEl('cs-layer-title', { type: 'checkbox', checked: true });
  makeEl('cs-layer-subtitle', { type: 'checkbox', checked: true });
  makeEl('cs-layer-badge', { type: 'checkbox', checked: true });
  makeEl('cs-layer-posters', { type: 'checkbox', checked: true });
  makeEl('cs-layer-overlay', { type: 'checkbox', checked: true });

  for (const mode of ['fbz', 'subx']) {
    selectorBuckets['[data-cs-mode]'].push(makeEl('', { dataset: { csMode: mode } }));
  }

  const savedProjectWithHiddenLayers = {
    library_id: 'lib-hidden',
    library_name: '隐藏层测试库',
    design: {
      version: 1,
      mode: 'subx',
      layout: 'minimal',
      format: 'png',
      animated: false,
      title: { text: '主标题' },
      subtitle: { text: '副标题' },
      badge: { text: '角标' },
      layers: [
        { id: 'background', kind: 'background', visible: true },
        { id: 'posters', kind: 'posters', visible: true },
        { id: 'overlay', kind: 'overlay', visible: true },
        { id: 'title', kind: 'title', visible: false },
        { id: 'subtitle', kind: 'subtitle', visible: false },
        { id: 'badge', kind: 'badge', visible: false },
      ],
    },
  };

  let lastPreviewBody = null;
  const ctx = {
    console,
    AbortController,
    URL: { createObjectURL: () => 'blob:ok', revokeObjectURL() {} },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout: () => 1,
    clearTimeout() {},
    document: {
      cookie: '',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      addEventListener() {},
    },
    async fetch(url, opts = {}) {
      if (url.includes('/preview')) {
        lastPreviewBody = JSON.parse(opts.body);
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'application/json']]),
          async json() {
            return { status: 'success', data: { preview_url: '/api/plugins/cover_studio/preview/tok', mime_type: 'image/png', width: 1280, height: 720, frames: 1 } };
          },
        };
      }
      const data = url.endsWith('/status')
        ? { gateway_ready: true, media_server_type: 'fbz', has_cjk_font: true }
        : url.endsWith('/catalog')
          ? { fbz_styles: [], subx_layouts: [], curated_themes: [], font_presets: [] }
          : url.endsWith('/libraries')
            ? [{ id: 'lib-hidden', name: '隐藏层测试库', item_count: 10 }]
            : url.endsWith('/projects')
              ? [savedProjectWithHiddenLayers]
              : url.endsWith('/fonts')
                ? { presets: [], system: [], uploads: [], has_cjk: true }
                : [];
      return { ok: true, status: 200, async json() { return { status: 'success', data }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  const panel = ctx.window.CoverStudioPanel;
  await panel.open();

  // Hidden text layers from template/project layers[] must stay unchecked and NOT be re-enabled by readDesignFromControls().
  assert.equal(elements['cs-layer-title'].checked, false, 'hidden title layer must stay unchecked');
  assert.equal(elements['cs-layer-subtitle'].checked, false, 'hidden subtitle layer must stay unchecked');
  assert.equal(elements['cs-layer-badge'].checked, false, 'hidden badge layer must stay unchecked');
  assert.equal(lastPreviewBody.design.title.visible, false, 'hidden title layer must remain false in rendered payload');
  assert.equal(lastPreviewBody.design.subtitle.visible, false, 'hidden subtitle layer must remain false in rendered payload');
  assert.equal(lastPreviewBody.design.badge.visible, false, 'hidden badge layer must remain false in rendered payload');

  // Empty quick poster strip uses full-span class.
  assert.match(elements['cs-quick-poster-strip'].innerHTML, /cs-span-full/);

  // Enable animated GIF in SubX mode, then click SubX mode button again: must keep animated=true & format='gif'.
  elements['cs-animated-toggle'].checked = true;
  elements['cs-animated-toggle'].dispatch('change');
  assert.equal(panel.state.design.mode, 'subx');
  assert.equal(panel.state.design.animated, true);
  assert.equal(panel.state.design.format, 'gif');
  selectorBuckets['[data-cs-mode]'][1].dispatch('click');
  assert.equal(panel.state.design.mode, 'subx');
  assert.equal(panel.state.design.animated, true, 'repeated click on active SubX mode must not reset animated GIF');
  assert.equal(panel.state.design.format, 'gif', 'repeated click on active SubX mode must keep gif format');
});

test('renderPickers caches FBZ style cards by renderedKey and toggles .is-selected without rewriting innerHTML', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      disabled: false,
      type: 'text',
      tagName: 'DIV',
      style: {},
      src: '',
      innerHTML: '',
      textContent: '',
      dataset: {},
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
      closest: () => null,
      querySelectorAll: () => [],
      querySelector: () => null,
      ...extra,
    };
    if (id) elements[id] = el;
    return el;
  };

  makeEl('cover-studio-modal');
  for (const id of [
    'cs-status-pill', 'cs-notice-bar', 'cs-notice-text', 'cs-preview-loading',
    'cs-preview-img', 'cs-preview-meta', 'cs-motion-dot', 'cs-motion-pill-text',
    'cs-library-select', 'cs-fbz-panel', 'cs-subx-panel', 'cs-layout-grid',
    'cs-theme-grid', 'cs-title-font', 'cs-bg-asset', 'cs-quick-poster-strip',
  ]) {
    makeEl(id);
  }

  let fbzInnerHTMLWrites = 0;
  let fbzInnerHTMLValue = '';
  const fbzBtns = [
    makeEl('', { dataset: { csFbz: 'fbz_prologue' } }),
    makeEl('', { dataset: { csFbz: 'fbz_imax' } }),
  ];
  fbzBtns[0].classList.add('is-selected');
  const fbzGrid = makeEl('cs-fbz-grid', {
    querySelectorAll: (sel) => (sel === '[data-cs-fbz]' ? fbzBtns : []),
  });
  Object.defineProperty(fbzGrid, 'innerHTML', {
    get() { return fbzInnerHTMLValue; },
    set(v) {
      fbzInnerHTMLWrites++;
      fbzInnerHTMLValue = v;
    },
  });

  const ctx = {
    console,
    AbortController,
    URL: { createObjectURL: () => 'blob:gif', revokeObjectURL() {} },
    structuredClone: v => JSON.parse(JSON.stringify(v)),
    setTimeout: () => 1,
    clearTimeout() {},
    document: {
      cookie: '',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      addEventListener() {},
    },
    async fetch(url) {
      if (url.includes('/preview')) {
        return {
          ok: true,
          status: 200,
          headers: new Map([['Content-Type', 'application/json']]),
          async json() {
            return { status: 'success', data: { preview_url: '/api/plugins/cover_studio/preview/tok', mime_type: 'image/gif', width: 768, height: 432, frames: 8 } };
          },
        };
      }
      const data = url.endsWith('/status')
        ? { gateway_ready: true, media_server_type: 'fbz', has_cjk_font: true }
        : url.endsWith('/catalog')
          ? {
              fbz_styles: [
                { id: 'fbz_prologue', name: '序幕', slots: 4, description: '四幕联动' },
                { id: 'fbz_imax', name: '巨幕', slots: 4, description: '满幅大图' },
              ],
              subx_layouts: [],
              curated_themes: [],
              font_presets: [],
            }
          : url.endsWith('/libraries')
            ? [{ id: 'lib-1', name: '电影库', item_count: 10 }]
            : url.endsWith('/fonts')
              ? { presets: [], system: [], uploads: [], has_cjk: true }
              : [];
      return { ok: true, status: 200, async json() { return { status: 'success', data }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  const panel = ctx.window.CoverStudioPanel;
  await panel.open();

  assert.equal(fbzInnerHTMLWrites, 1, 'initial open should render fbzGrid innerHTML once');
  assert.equal(fbzGrid.dataset.renderedKey, 'fbz_prologue:序幕:4|fbz_imax:巨幕:4');

  // Click second style button: triggers syncControlsFromDesign() -> renderPickers()
  // Must reuse existing DOM nodes (no innerHTML rewrite) and update .is-selected only.
  fbzBtns[1].dispatch('click');
  assert.equal(fbzInnerHTMLWrites, 1, 'clicking an FBZ style card must not rewrite fbzGrid.innerHTML');
  assert.equal(fbzBtns[0].classList.contains('is-selected'), false);
  assert.equal(fbzBtns[1].classList.contains('is-selected'), true);
});
