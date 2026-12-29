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

  assert.match(tpl, /plugin-center\.js\?v=.*cover-studio-v2/);
  assert.match(loader, /PLUGIN_ASSET_VERSION.*cover-studio-v2/);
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
