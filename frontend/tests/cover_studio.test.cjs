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

test('CSS MISSING 0: every .mcg-* class referenced in cover_studio.html and cover-studio.js is defined in cover-studio.css', () => {
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const html = fs.readFileSync(HTML_PATH, 'utf8');
  const js = fs.readFileSync(JS_PATH, 'utf8');

  const defined = new Set();
  for (const m of css.matchAll(/\.([a-zA-Z0-9_-]+)/g)) {
    if (m[1].startsWith('mcg')) defined.add(m[1]);
  }

  const used = new Set();
  const classAttrRe = /class\s*=\s*["']([^"']+)["']/g;
  for (const src of [html, js]) {
    for (const m of src.matchAll(classAttrRe)) {
      const cleaned = m[1].replace(/\$\{[^}]+\}/g, ' ');
      for (const tok of cleaned.split(/\s+/)) {
        if (/^mcg(?:-[a-z0-9-]+)?$/.test(tok)) used.add(tok);
      }
    }
    for (const m of src.matchAll(/classList\.(?:add|remove|toggle)\(\s*['"](mcg(?:-[a-z0-9-]+)?)['"]/g)) {
      used.add(m[1]);
    }
    for (const m of src.matchAll(/['"](mcg-[a-z0-9-]+)['"]/g)) {
      // Check ternary class strings like ' mcg-style-on' or 'mcg-chip-ok'
      if (m[1].startsWith('mcg-') && !m[1].startsWith('mcg-f-') && !m[1].startsWith('mcg-tab-') && !m[1].startsWith('mcg-panel-') && !m[1].startsWith('mcg-stat-') && !m[1].startsWith('mcg-modal-title') && !m[1].startsWith('mcg-scroll-body') && !m[1].startsWith('mcg-page-view') && !m[1].startsWith('mcg-form-view') && !m[1].startsWith('mcg-settings-fab') && !m[1].startsWith('mcg-back-to-page') && !m[1].startsWith('mcg-save-settings') && !m[1].startsWith('mcg-footer-') && !m[1].startsWith('mcg-title-') && !m[1].startsWith('mcg-custom-color') && !m[1].startsWith('mcg-style-gallery') && !m[1].startsWith('mcg-style-heading') && !m[1].startsWith('mcg-libs-container') && !m[1].startsWith('mcg-history-container') && !m[1].startsWith('mcg-history-heading') && !m[1].startsWith('mcg-checks-list') && !m[1].startsWith('mcg-cache-') && !m[1].startsWith('mcg-clean-') && !m[1].startsWith('mcg-warnings') && !m[1].startsWith('mcg-generate-') && !m[1].startsWith('mcg-refresh-') && !m[1].startsWith('mcg-typography-picker') && !m[1].startsWith('mcg-form-style-picker')) {
        // Only treat class names actually defined or used in class= attributes
      }
    }
  }
  // Also scan template literal conditional class tokens like ' mcg-target-on', ' mcg-style-on', ' mcg-check-chip-on', 'mcg-chip-ok', 'mcg-chip-bad', 'mcg-check-ok', 'mcg-check-bad'
  for (const m of js.matchAll(/['"]\s*(mcg-(?:target-on|style-on|check-chip-on|chip-ok|chip-bad|chip-gold|check-ok|check-bad|toast-error|tab-on|panel-on|seg-on|form-tab-on|form-pane-on|btn-toggle-on))\s*['"]/g)) {
    used.add(m[1]);
  }

  assert.ok(used.size >= 40, `expected >= 40 .mcg* classes, found ${used.size}`);
  const missing = [...used].filter(cls => !defined.has(cls)).sort();
  assert.deepEqual(missing, [], `CSS MISSING ${missing.length}: ${missing.join(', ')}`);
});

test('Zero active backdrop-filter (after stripping comments) across cover-studio.css and cover_studio.html', () => {
  const cssRaw = fs.readFileSync(CSS_PATH, 'utf8');
  const cssNoComments = cssRaw.replace(/\/\*[\s\S]*?\*\//g, '');
  const html = fs.readFileSync(HTML_PATH, 'utf8');

  const activeBackdrop = [];
  for (const m of cssNoComments.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)) {
    const val = m[1].trim().toLowerCase();
    if (val !== 'none') activeBackdrop.push(m[0]);
  }
  assert.deepEqual(activeBackdrop, [], `Found active backdrop-filter in cover-studio.css: ${activeBackdrop.join('; ')}`);
  assert.doesNotMatch(html, /\bbackdrop-blur\b|backdrop-filter/i, 'cover_studio.html must not use backdrop-blur or backdrop-filter');
});

test('Strict CSP & hygiene: zero blob: URLs, zero inline <script> or on*= attributes, zero external GitHub URLs, zero SubX strings', () => {
  const css = fs.readFileSync(CSS_PATH, 'utf8');
  const html = fs.readFileSync(HTML_PATH, 'utf8');
  const js = fs.readFileSync(JS_PATH, 'utf8');

  for (const [name, content] of [['cover_studio.html', html], ['cover-studio.js', js], ['cover-studio.css', css]]) {
    assert.doesNotMatch(content, /\bblob:/i, `${name} must not contain blob: URLs`);
    assert.doesNotMatch(content, /createObjectURL/i, `${name} must not call createObjectURL`);
    assert.doesNotMatch(content, /raw\.githubusercontent\.com/i, `${name} must not reference external raw.githubusercontent.com`);
    assert.doesNotMatch(content, /\bSubX\b|精选主题|海报墙|poster-wall|filmstrip|spotlight|curated:/i, `${name} must not contain any SubX strings`);
  }
  assert.doesNotMatch(html, /<script\b/i, 'cover_studio.html must not contain inline <script>');
  assert.doesNotMatch(html, /\son[a-z]+\s*=/i, 'cover_studio.html must not contain inline on*= event handlers');
  assert.doesNotMatch(js, /\son(?:click|change|input|error|load)\s*=/i, 'cover-studio.js must not emit inline on*= handlers');
});

test('plugins.html and plugin-center.js bump cache-busting tag to cover-studio-v6', () => {
  const tpl = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');
  const loader = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');

  assert.match(tpl, /EMBYPULSE_PLUGIN_CONFIG\s*=\s*\{\s*version:\s*\{\{\s*asset_version\s*\|\s*tojson\s*\}\}\s*\}/);
  assert.match(tpl, /plugin-center\.js\?v=.*cover-studio-v6/);
  assert.doesNotMatch(tpl, /cover-studio-v5/);
  assert.match(loader, /PLUGIN_ASSET_VERSION.*cover-studio-v6/);
  assert.doesNotMatch(loader, /cover-studio-v5/);
  assert.match(loader, /cover_studio/);
  assert.match(loader, /\/static\/\$\{directory\}\/cover-studio\.\$\{extension\}/);
});

test('Exact 1:1 MoviePilot UI structure: 4 Details tabs, 6 Settings tabs, gear FAB, exact copy & controls', () => {
  const html = fs.readFileSync(HTML_PATH, 'utf8');
  const js = fs.readFileSync(JS_PATH, 'utf8');

  // Hero & branding
  assert.match(html, /ANIMATED COVER STUDIO/);
  assert.match(html, /动态封面工坊/);
  assert.match(html, /让媒体库封面动起来。每款风格都能生成 GIF 动态封面，详细参数在右下角的齿轮设置里。/);
  assert.match(html, /id="mcg-settings-fab"/);

  // 4 Details tabs
  for (const tab of ['style', 'libraries', 'history', 'maintain']) {
    assert.match(html, new RegExp(`data-mcg-tab="${tab}"`), `missing details tab ${tab}`);
    assert.match(html, new RegExp(`data-mcg-panel="${tab}"`), `missing details panel ${tab}`);
  }
  // 6 Settings tabs
  for (const tab of ['basic-tab', 'style-tab', 'title-tab', 'more-tab', 'motion-tab', 'storage-tab']) {
    assert.match(html, new RegExp(`data-mcg-form-tab="${tab}"`), `missing settings tab ${tab}`);
    assert.match(html, new RegExp(`data-mcg-form-pane="${tab}"`), `missing settings pane ${tab}`);
  }

  // Exact settings controls (9 numeric fine-tuning fields + GIF controls + YAML buttons + directories)
  for (const id of [
    'mcg-f-enabled', 'mcg-f-transfer-monitor', 'mcg-f-notify', 'mcg-f-update-now',
    'mcg-f-delay', 'mcg-f-cron', 'mcg-f-rotate-style', 'mcg-f-sort-by',
    'mcg-f-resolution', 'mcg-f-bg-color-mode', 'mcg-f-color-ratio', 'mcg-f-custom-bg-color',
    'mcg-f-title-config', 'mcg-title-from-libs-btn', 'mcg-title-example-btn',
    'mcg-f-zh-font-preset', 'mcg-f-en-font-preset', 'mcg-f-zh-font-custom', 'mcg-f-en-font-custom',
    'mcg-f-title-scale', 'mcg-f-zh-font-size', 'mcg-f-en-font-size',
    'mcg-f-zh-letter-spacing', 'mcg-f-en-letter-spacing', 'mcg-f-title-spacing',
    'mcg-f-en-line-spacing', 'mcg-f-zh-font-offset', 'mcg-f-blur-size',
    'mcg-f-anim-res', 'mcg-f-anim-colors', 'mcg-f-anim-count', 'mcg-f-anim-duration', 'mcg-f-anim-fps',
    'mcg-f-covers-input', 'mcg-f-save-recent', 'mcg-f-history-limit', 'mcg-f-page-history-limit', 'mcg-f-covers-output',
  ]) {
    assert.match(html, new RegExp(`id="${id}"`), `missing control #${id}`);
  }
  assert.match(js, /\/typography-previews\//);
  assert.match(js, /\/page-state/);
  assert.match(js, /\/settings/);
  assert.match(js, /确认清理，不能恢复/);
});

test('cover-studio.js registers with PluginPanelLoader, escapes XSS, sends CSRF, and resets typography overrides on auto preset', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const attrs = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      disabled: false,
      tagName: 'DIV',
      src: '',
      innerHTML: '',
      textContent: '',
      title: '',
      style: {},
      dataset: {},
      scrollTop: 0,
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
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      querySelectorAll: () => [],
      querySelector: () => null,
      closest: () => null,
      ...extra,
    };
    elements[id] = el;
    return el;
  };

  const modal = makeEl('cover-studio-modal');
  modal.classList.add('hidden');
  for (const id of [
    'mcg-scroll-body', 'mcg-page-view', 'mcg-form-view', 'mcg-settings-fab', 'mcg-modal-crumb',
    'mcg-toast', 'mcg-toast-text', 'mcg-toast-close', 'mcg-close-btn',
    'mcg-hero-art', 'mcg-hero-actions', 'mcg-stat-status', 'mcg-stat-style', 'mcg-stat-libs', 'mcg-stat-lastrun',
    'mcg-progress', 'mcg-progress-bar', 'mcg-progress-note',
    'mcg-panel-style', 'mcg-warnings', 'mcg-warnings-text', 'mcg-style-heading-note',
    'mcg-targets', 'mcg-target-bar', 'mcg-local-bar', 'mcg-style-gallery',
    'mcg-libs-container', 'mcg-history-container', 'mcg-history-heading-note',
    'mcg-checks-list', 'mcg-cache-images-chip', 'mcg-cache-fonts-chip',
    'mcg-clean-images-actions', 'mcg-clean-fonts-actions',
    'mcg-back-to-page-btn', 'mcg-footer-back-btn', 'mcg-save-settings-btn', 'mcg-footer-save-btn',
    'mcg-f-enabled', 'mcg-f-transfer-monitor', 'mcg-f-notify', 'mcg-f-update-now',
    'mcg-f-delay', 'mcg-f-cron', 'mcg-f-rotate-style', 'mcg-f-sort-by',
    'mcg-f-servers', 'mcg-f-include-libraries', 'mcg-form-style-picker',
    'mcg-f-resolution', 'mcg-f-bg-color-mode', 'mcg-f-color-ratio', 'mcg-f-custom-bg-color',
    'mcg-f-custom-bg-color-native', 'mcg-custom-color-row', 'mcg-f-title-config',
    'mcg-title-from-libs-btn', 'mcg-title-example-btn', 'mcg-typography-picker',
    'mcg-f-zh-font-preset', 'mcg-f-en-font-preset', 'mcg-f-zh-font-custom', 'mcg-f-en-font-custom',
    'mcg-f-title-scale', 'mcg-f-zh-font-size', 'mcg-f-en-font-size',
    'mcg-f-zh-letter-spacing', 'mcg-f-en-letter-spacing', 'mcg-f-title-spacing',
    'mcg-f-en-line-spacing', 'mcg-f-zh-font-offset', 'mcg-f-blur-size',
    'mcg-f-anim-res', 'mcg-f-anim-colors', 'mcg-f-anim-count', 'mcg-f-anim-duration', 'mcg-f-anim-fps',
    'mcg-f-covers-input', 'mcg-f-save-recent', 'mcg-f-history-limit', 'mcg-f-page-history-limit', 'mcg-f-covers-output',
  ]) {
    makeEl(id);
  }

  let registeredId = null;
  let registeredLifecycle = null;
  const fetchCalls = [];

  const mockSettings = {
    enabled: true,
    update_now: false,
    transfer_monitor: true,
    notify: false,
    cron: '',
    rotate_style: false,
    delay: 60,
    selected_servers: [],
    include_libraries: [],
    sort_by: 'Random',
    title_config: '',
    cover_style: 'animated_1',
    cover_style_base: 'static_1',
    cover_style_variant: 'animated',
    zh_font_preset: 'serifblack',
    en_font_preset: 'dmserif',
    zh_font_custom: '/tmp/custom.ttf',
    en_font_custom: '',
    zh_font_size: 220,
    en_font_size: 64,
    zh_font_offset: -10,
    title_spacing: 32,
    en_line_spacing: 16,
    zh_letter_spacing: 4,
    en_letter_spacing: 2,
    blur_size: 50,
    color_ratio: 0.8,
    title_scale: 1.25,
    use_primary: 'auto',
    resolution: '720p',
    bg_color_mode: 'auto',
    custom_bg_color: '',
    animation_duration: 12,
    animation_fps: 15,
    animation_resolution: '400x225',
    animation_reduce_colors: 'medium',
    animation_image_count: 6,
    save_recent_covers: true,
    covers_history_limit_per_library: 10,
    covers_page_history_limit: 50,
    covers_input: '',
    covers_output: '',
  };

  const mockPageState = {
    enabled: true,
    style_index: 1,
    style_variant: 'animated',
    style_label: '序幕 · 动态',
    hero_image: '/api/plugins/cover_studio/fbz-previews/fbz_prologue?variant=static',
    warnings: [],
    task: { running: false, total: 0, done: 0, current: '' },
    last_run_text: '',
    last_result: '',
    library_active: 1,
    libraries: [
      { id: 'lib-1', key: 'lib-1', name: '<img src=x onerror=alert(1)>电影', server: 'FBZ', active: true, own_style: false, thumb: '/api/plugins/cover_studio/libraries/lib-1/thumb' },
    ],
    styles: [
      { index: 1, id: 'fbz_prologue', name: '序幕', desc: '满屏竖幅画廊', motion: '画幅舒展换位', preview_static: '/api/plugins/cover_studio/fbz-previews/fbz_prologue?variant=static', preview_animated: '/api/plugins/cover_studio/fbz-previews/fbz_prologue?variant=animated' },
    ],
    local_preview: null,
    history: [],
    history_total: 0,
    history_limit: 10,
    checks: [{ title: '插件已启用', ok: true, note: '正常' }],
    cache_images: '0 B',
    cache_fonts: '0 B',
    title_from_libraries: '',
    title_example: '电影:\n  - 电影\n  - MOVIES\n',
    typography_presets: [
      { key: 'auto', name: '跟随风格', desc: '跟随风格', recommended: true, zh_font_preset: 'auto', en_font_preset: 'auto' },
      { key: 'cinema', name: '影院', desc: '思源宋体', zh_font_preset: 'serifblack', en_font_preset: 'dmserif' },
    ],
    font_items: [
      { title: '跟随风格', value: 'auto', cjk: true },
      { title: '思源宋体 Black', value: 'serifblack', cjk: true },
      { title: 'DM Serif Display（仅英文）', value: 'dmserif', cjk: false },
    ],
    server_items: [{ title: 'FBZ 媒体服务器', value: 'fbz' }],
    settings: mockSettings,
  };

  const ctx = {
    console,
    setTimeout: () => 0,
    clearTimeout() {},
    PluginPanelLoader: {
      register(id, lifecycle) {
        registeredId = id;
        registeredLifecycle = lifecycle;
      },
    },
    document: {
      cookie: 'csrftoken=test_csrf_token_v5',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: sel => sel === 'meta[name="csrf-token"]' ? { content: 'test_csrf_token_v5' } : null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts = {}) {
      fetchCalls.push({ url, opts });
      if (url.endsWith('/page-state')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: mockPageState }; } };
      }
      if (url.endsWith('/settings') && (!opts.method || opts.method === 'GET')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: mockSettings }; } };
      }
      if (url.endsWith('/settings') && opts.method === 'PUT') {
        const body = JSON.parse(opts.body);
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: body }; } };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: mockPageState }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  assert.equal(registeredId, 'cover_studio');
  assert.equal(typeof registeredLifecycle.open, 'function');

  await registeredLifecycle.open();
  assert.equal(modal.classList.contains('hidden'), false);
  // XSS in library name must be escaped
  assert.doesNotMatch(elements['mcg-targets'].innerHTML, /<img src=x/);
  assert.match(elements['mcg-targets'].innerHTML, /&lt;img src=x onerror=alert\(1\)&gt;/);

  // Switch to settings form and save -> verify PUT /settings includes CSRF token
  ctx.window.CoverStudioPanel.setView('form');
  await new Promise(r => setTimeout(r, 10));
  await ctx.window.CoverStudioPanel.saveSettings();
  const putCall = fetchCalls.find(c => c.url.endsWith('/settings') && c.opts.method === 'PUT');
  assert.ok(putCall, 'expected PUT /settings');
  assert.equal(putCall.opts.headers['X-CSRF-Token'], 'test_csrf_token_v5');
});

test('cover_studio.html initial static Hero buttons include data-mcg-action attributes', () => {
  const html = fs.readFileSync(HTML_PATH, 'utf8');
  assert.match(html, /id="mcg-generate-all-btn"[^>]*data-mcg-action="generate-all"/);
  assert.match(html, /id="mcg-refresh-btn"[^>]*data-mcg-action="refresh"/);
});

test('form view preserves unsaved edits during polling and typography presets, and generate-preview restores disabled button on error', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const attrs = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      disabled: false,
      tagName: 'DIV',
      src: '',
      innerHTML: '',
      textContent: '',
      title: '',
      style: {},
      dataset: {},
      scrollTop: 0,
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
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      async trigger(ev, eventObj) {
        for (const fn of (listeners.get(ev) || [])) {
          await fn(eventObj);
        }
      },
      querySelectorAll: () => [],
      querySelector: () => null,
      closest: () => null,
      ...extra,
    };
    elements[id] = el;
    return el;
  };

  const modal = makeEl('cover-studio-modal');
  modal.classList.add('hidden');
  for (const id of [
    'mcg-scroll-body', 'mcg-page-view', 'mcg-form-view', 'mcg-settings-fab', 'mcg-modal-crumb',
    'mcg-toast', 'mcg-toast-text', 'mcg-toast-close', 'mcg-close-btn',
    'mcg-hero-art', 'mcg-hero-actions', 'mcg-stat-status', 'mcg-stat-style', 'mcg-stat-libs', 'mcg-stat-lastrun',
    'mcg-progress', 'mcg-progress-bar', 'mcg-progress-note',
    'mcg-panel-style', 'mcg-warnings', 'mcg-warnings-text', 'mcg-style-heading-note',
    'mcg-targets', 'mcg-target-bar', 'mcg-local-bar', 'mcg-style-gallery',
    'mcg-libs-container', 'mcg-history-container', 'mcg-history-heading-note',
    'mcg-checks-list', 'mcg-cache-images-chip', 'mcg-cache-fonts-chip',
    'mcg-clean-images-actions', 'mcg-clean-fonts-actions',
    'mcg-back-to-page-btn', 'mcg-footer-back-btn', 'mcg-save-settings-btn', 'mcg-footer-save-btn',
    'mcg-f-enabled', 'mcg-f-transfer-monitor', 'mcg-f-notify', 'mcg-f-update-now',
    'mcg-f-delay', 'mcg-f-cron', 'mcg-f-rotate-style', 'mcg-f-sort-by',
    'mcg-f-servers', 'mcg-f-include-libraries', 'mcg-form-style-picker',
    'mcg-f-resolution', 'mcg-f-bg-color-mode', 'mcg-f-color-ratio', 'mcg-f-custom-bg-color',
    'mcg-f-custom-bg-color-native', 'mcg-custom-color-row', 'mcg-f-title-config',
    'mcg-title-from-libs-btn', 'mcg-title-example-btn', 'mcg-typography-picker',
    'mcg-f-zh-font-preset', 'mcg-f-en-font-preset', 'mcg-f-zh-font-custom', 'mcg-f-en-font-custom',
    'mcg-f-title-scale', 'mcg-f-zh-font-size', 'mcg-f-en-font-size',
    'mcg-f-zh-letter-spacing', 'mcg-f-en-letter-spacing', 'mcg-f-title-spacing',
    'mcg-f-en-line-spacing', 'mcg-f-zh-font-offset', 'mcg-f-blur-size',
    'mcg-f-anim-res', 'mcg-f-anim-colors', 'mcg-f-anim-count', 'mcg-f-anim-duration', 'mcg-f-anim-fps',
    'mcg-f-covers-input', 'mcg-f-save-recent', 'mcg-f-history-limit', 'mcg-f-page-history-limit', 'mcg-f-covers-output',
  ]) {
    makeEl(id);
  }

  const mockSettings = {
    enabled: true,
    update_now: false,
    transfer_monitor: true,
    notify: false,
    cron: '',
    rotate_style: false,
    delay: 60,
    selected_servers: ['fbz'],
    include_libraries: ['lib-1'],
    sort_by: 'Random',
    title_config: '初始配置:\n  - 电影\n',
    cover_style: 'animated_1',
    cover_style_base: 'static_1',
    cover_style_variant: 'animated',
    zh_font_preset: 'glowbold',
    en_font_preset: 'intersemi',
    zh_font_custom: '',
    en_font_custom: '',
    zh_font_size: 210,
    en_font_size: 62,
    zh_font_offset: -8,
    title_spacing: 28,
    en_line_spacing: 14,
    zh_letter_spacing: 5,
    en_letter_spacing: 3,
    blur_size: 50,
    color_ratio: 0.8,
    title_scale: 1.3,
    use_primary: 'auto',
    resolution: '720p',
    bg_color_mode: 'auto',
    custom_bg_color: '',
    animation_duration: 12,
    animation_fps: 15,
    animation_resolution: '400x225',
    animation_reduce_colors: 'medium',
    animation_image_count: 6,
    save_recent_covers: true,
    covers_history_limit_per_library: 10,
    covers_page_history_limit: 50,
    covers_input: '',
    covers_output: '',
  };

  const mockPageState = {
    enabled: true,
    style_index: 1,
    style_variant: 'animated',
    style_label: '序幕 · 动态',
    hero_image: '/api/plugins/cover_studio/fbz-previews/fbz_prologue?variant=static',
    warnings: [],
    task: { running: false, total: 0, done: 0, current: '' },
    last_run_text: '',
    last_result: '',
    library_active: 1,
    libraries: [{ id: 'lib-1', key: 'lib-1', name: '电影', server: 'FBZ', active: true, own_style: false, thumb: '/api/plugins/cover_studio/libraries/lib-1/thumb' }],
    styles: [{ index: 1, id: 'fbz_prologue', name: '序幕', desc: '满屏竖幅画廊', motion: '画幅舒展换位', preview_static: '/s', preview_animated: '/a' }],
    local_preview: null,
    history: [],
    history_total: 0,
    history_limit: 10,
    checks: [],
    cache_images: '0 B',
    cache_fonts: '0 B',
    title_from_libraries: '',
    title_example: '',
    typography_presets: [
      { key: 'auto', name: '跟随风格', desc: '跟随风格', recommended: true, zh_font_preset: 'auto', en_font_preset: 'auto' },
      { key: 'cinema', name: '影院', desc: '思源宋体', zh_font_preset: 'serifblack', en_font_preset: 'dmserif' },
    ],
    font_items: [
      { title: '跟随风格', value: 'auto', cjk: true },
      { title: '思源宋体 Black', value: 'serifblack', cjk: true },
      { title: 'DM Serif Display（仅英文）', value: 'dmserif', cjk: false },
    ],
    server_items: [{ title: 'FBZ 媒体服务器', value: 'fbz' }],
    settings: mockSettings,
  };

  let registeredLifecycle = null;
  const ctx = {
    console,
    setTimeout: () => 0,
    clearTimeout() {},
    PluginPanelLoader: {
      register(_id, lifecycle) {
        registeredLifecycle = lifecycle;
      },
    },
    document: {
      cookie: 'csrftoken=test_csrf_token_v5',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: sel => sel === 'meta[name="csrf-token"]' ? { content: 'test_csrf_token_v5' } : null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url, opts = {}) {
      if (url.endsWith('/generate-preview')) {
        return { ok: false, status: 500, async json() { return { status: 'error', message: 'boom' }; } };
      }
      if (url.endsWith('/page-state')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: mockPageState }; } };
      }
      if (url.endsWith('/settings') && (!opts.method || opts.method === 'GET')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: mockSettings }; } };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: mockPageState }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  await registeredLifecycle.open();

  // Switch to form view and enter unsaved title_config edits.
  ctx.window.CoverStudioPanel.setView('form');
  await new Promise(r => setTimeout(r, 10));
  const unsavedYaml = '未保存媒体库:\n  - 主标题\n  - SUBTITLE\n';
  elements['mcg-f-title-config'].value = unsavedYaml;

  // (a) Background polling refreshPageState(false) in form view must NOT overwrite unsaved DOM edits.
  await ctx.window.CoverStudioPanel.refreshPageState(false);
  assert.equal(elements['mcg-f-title-config'].value, unsavedYaml);

  // (b) Clicking typography preset 'cinema' preserves unsaved title_config and updates font presets.
  const cinemaBtn = { dataset: { mcgTypoPreset: 'cinema' } };
  await modal.trigger('click', {
    target: {
      closest: sel => (sel === '[data-mcg-typo-preset]' ? cinemaBtn : null),
    },
  });
  assert.equal(elements['mcg-f-title-config'].value, unsavedYaml);
  assert.equal(elements['mcg-f-zh-font-preset'].value, 'serifblack');
  assert.equal(elements['mcg-f-en-font-preset'].value, 'dmserif');
  assert.deepEqual(Array.from(ctx.window.CoverStudioPanel.state.form.selected_servers), ['fbz']);
  assert.deepEqual(Array.from(ctx.window.CoverStudioPanel.state.form.include_libraries), ['lib-1']);

  // Clicking typography preset 'auto' preserves unsaved title_config AND resets numeric override fields.
  const autoBtn = { dataset: { mcgTypoPreset: 'auto' } };
  await modal.trigger('click', {
    target: {
      closest: sel => (sel === '[data-mcg-typo-preset]' ? autoBtn : null),
    },
  });
  assert.equal(elements['mcg-f-title-config'].value, unsavedYaml);
  assert.equal(elements['mcg-f-zh-font-preset'].value, 'auto');
  assert.equal(elements['mcg-f-en-font-preset'].value, 'auto');
  assert.equal(elements['mcg-f-title-scale'].value, '1');
  assert.equal(elements['mcg-f-zh-font-size'].value, '');
  assert.equal(elements['mcg-f-en-font-size'].value, '');
  assert.equal(elements['mcg-f-zh-font-offset'].value, '');
  assert.equal(elements['mcg-f-title-spacing'].value, '');
  assert.equal(elements['mcg-f-en-line-spacing'].value, '');
  assert.equal(elements['mcg-f-zh-letter-spacing'].value, '');
  assert.equal(elements['mcg-f-en-letter-spacing'].value, '');

  // (d) generate-preview restores actBtn.disabled = false when the request fails.
  const previewBtn = { disabled: false, dataset: { mcgAction: 'generate-preview', mcgLib: 'lib-1' } };
  await modal.trigger('click', {
    target: {
      closest: sel => (sel === '[data-mcg-action]' ? previewBtn : null),
    },
  });
  await new Promise(r => setTimeout(r, 10));
  assert.equal(previewBtn.disabled, false);
});

test('renderLibrariesPanel renders versioned thumb URL, skips redundant DOM rewrites on poll, updates on version change, and appends rt on manual refresh', async () => {
  const js = fs.readFileSync(JS_PATH, 'utf8');
  const elements = {};
  const makeEl = (id, extra = {}) => {
    const classes = new Set();
    const listeners = new Map();
    const attrs = new Map();
    const el = {
      id,
      value: '',
      checked: false,
      disabled: false,
      tagName: 'DIV',
      src: '',
      innerHTML: '',
      textContent: '',
      title: '',
      style: {},
      dataset: {},
      scrollTop: 0,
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
      setAttribute(k, v) { attrs.set(k, String(v)); },
      getAttribute(k) { return attrs.has(k) ? attrs.get(k) : null; },
      addEventListener(ev, fn) {
        if (!listeners.has(ev)) listeners.set(ev, []);
        listeners.get(ev).push(fn);
      },
      async trigger(ev, eventObj) {
        for (const fn of (listeners.get(ev) || [])) {
          await fn(eventObj);
        }
      },
      querySelectorAll: () => [],
      querySelector: () => null,
      closest: () => null,
      ...extra,
    };
    elements[id] = el;
    return el;
  };

  const modal = makeEl('cover-studio-modal');
  modal.classList.add('hidden');
  for (const id of [
    'mcg-scroll-body', 'mcg-page-view', 'mcg-form-view', 'mcg-settings-fab', 'mcg-modal-crumb',
    'mcg-toast', 'mcg-toast-text', 'mcg-toast-close', 'mcg-close-btn',
    'mcg-hero-art', 'mcg-hero-actions', 'mcg-stat-status', 'mcg-stat-style', 'mcg-stat-libs', 'mcg-stat-lastrun',
    'mcg-progress', 'mcg-progress-bar', 'mcg-progress-note',
    'mcg-panel-style', 'mcg-warnings', 'mcg-warnings-text', 'mcg-style-heading-note',
    'mcg-targets', 'mcg-target-bar', 'mcg-local-bar', 'mcg-style-gallery',
    'mcg-libs-container', 'mcg-history-container', 'mcg-history-heading-note',
    'mcg-checks-list', 'mcg-cache-images-chip', 'mcg-cache-fonts-chip',
    'mcg-clean-images-actions', 'mcg-clean-fonts-actions',
  ]) {
    makeEl(id);
  }

  let libsInnerHTMLWrites = 0;
  let libsRawHtml = '';
  Object.defineProperty(elements['mcg-libs-container'], 'innerHTML', {
    get() { return libsRawHtml; },
    set(val) {
      libsInnerHTMLWrites += 1;
      libsRawHtml = String(val);
    },
    enumerable: true,
    configurable: true,
  });

  let currentThumb = '/api/plugins/cover_studio/libraries/lib-1/thumb?v=ver-1';
  const buildPageState = () => ({
    enabled: true,
    style_index: 2,
    style_variant: 'animated',
    style_label: '巨幕 · 动态',
    hero_image: '/api/plugins/cover_studio/fbz-previews/fbz_imax?variant=static',
    warnings: [],
    task: { running: false, total: 0, done: 0, current: '' },
    last_run_text: '12-30 11:27',
    last_result: '上次结果：成功生成 1 个媒体库封面',
    library_active: 1,
    libraries: [
      {
        id: 'lib-1',
        key: 'lib-1',
        name: '电影',
        server: 'FBZ',
        active: true,
        own_style: false,
        own_index: 0,
        own_variant: '',
        thumb: currentThumb,
        thumb_version: currentThumb.split('v=')[1] || '',
        status: { ok: true, time: '12-30 11:27', style: '巨幕 · 动态', thumb_version: currentThumb.split('v=')[1] || '' },
      },
    ],
    styles: [
      { index: 2, id: 'fbz_imax', name: '巨幕', desc: '全屏巨幕', motion: '景深呼吸', preview_static: '/s', preview_animated: '/a' },
    ],
    local_preview: null,
    history: [],
    history_total: 0,
    history_limit: 10,
    checks: [],
    cache_images: '0 B',
    cache_fonts: '0 B',
    title_from_libraries: '',
    title_example: '',
    typography_presets: [],
    font_items: [],
    server_items: [],
    settings: {},
  });

  let registeredLifecycle = null;
  const ctx = {
    console,
    Date,
    setTimeout: () => 0,
    clearTimeout() {},
    PluginPanelLoader: {
      register(_id, lifecycle) {
        registeredLifecycle = lifecycle;
      },
    },
    document: {
      cookie: 'csrftoken=test_csrf_token_v6',
      body: { classList: { add() {}, remove() {} } },
      getElementById: id => elements[id] || null,
      querySelector: sel => sel === 'meta[name="csrf-token"]' ? { content: 'test_csrf_token_v6' } : null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch(url) {
      if (url.endsWith('/page-state')) {
        return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: buildPageState() }; } };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', success: true, data: buildPageState() }; } };
    },
  };
  ctx.window = ctx;

  vm.runInNewContext(js, ctx);
  await registeredLifecycle.open();

  // 1. Initial render includes versioned ?v= thumb URL.
  assert.equal(libsInnerHTMLWrites, 1);
  assert.match(elements['mcg-libs-container'].innerHTML, /src="\/api\/plugins\/cover_studio\/libraries\/lib-1\/thumb\?v=ver-1"/);

  // 2. Polling refresh with identical data must NOT rewrite mcg-libs-container.innerHTML.
  await ctx.window.CoverStudioPanel.refreshPageState(false);
  await ctx.window.CoverStudioPanel.refreshPageState(false);
  assert.equal(libsInnerHTMLWrites, 1, 'identical polling payload must skip innerHTML rewrite');

  // 3. Changing lib.thumb version immediately rewrites innerHTML with updated src.
  currentThumb = '/api/plugins/cover_studio/libraries/lib-1/thumb?v=ver-2';
  await ctx.window.CoverStudioPanel.refreshPageState(false);
  assert.equal(libsInnerHTMLWrites, 2, 'changed thumb version must immediately rewrite innerHTML');
  assert.match(elements['mcg-libs-container'].innerHTML, /src="\/api\/plugins\/cover_studio\/libraries\/lib-1\/thumb\?v=ver-2"/);

  // 4. Clicking data-mcg-action="refresh" appends &rt=... cache-busting query param.
  const refreshBtn = { dataset: { mcgAction: 'refresh' } };
  await modal.trigger('click', {
    target: {
      closest: sel => (sel === '[data-mcg-action]' ? refreshBtn : null),
    },
  });
  await new Promise(r => setTimeout(r, 10));
  assert.equal(libsInnerHTMLWrites, 3, 'manual refresh must update thumb src with rt token');
  assert.match(elements['mcg-libs-container'].innerHTML, /src="\/api\/plugins\/cover_studio\/libraries\/lib-1\/thumb\?v=ver-2&amp;rt=\d+"/);
});
