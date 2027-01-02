const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');
const PLUGINS_HTML_PATH = path.join(ROOT, 'templates/plugins.html');
const PLUGIN_CENTER_JS_PATH = path.join(ROOT, 'static/js/plugin-center.js');

function createMockElement(id = '', extra = {}) {
  const classes = new Set((extra.className || '').split(/\s+/).filter(Boolean));
  const attrs = new Map();
  const listeners = new Map();
  const el = {
    id,
    value: '',
    checked: false,
    disabled: false,
    innerHTML: '',
    textContent: '',
    dataset: { ...(extra.dataset || {}) },
    className: extra.className || '',
    classList: {
      add(...items) {
        items.forEach(c => classes.add(c));
      },
      remove(...items) {
        items.forEach(c => classes.delete(c));
      },
      contains(c) {
        return classes.has(c);
      },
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
    },
    setAttribute(name, val) {
      attrs.set(name, String(val));
    },
    getAttribute(name) {
      return attrs.has(name) ? attrs.get(name) : null;
    },
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    dispatch(type, event = {}) {
      (listeners.get(type) || []).forEach(fn => fn({ target: el, preventDefault() {}, ...event }));
    },
    focus() {
      el.focused = true;
    },
    closest() {
      return null;
    },
    querySelectorAll: () => [],
    querySelector: () => null,
    ...extra,
  };
  return el;
}

function loadPluginCenterSandbox(options = {}) {
  const js = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');
  const elements = {};
  const registerEl = (id, extra = {}) => {
    const el = createMockElement(id, extra);
    elements[id] = el;
    return el;
  };

  registerEl('plugins-grid');
  registerEl('plugin-search-input');
  registerEl('plugin-search-clear', { className: 'pc-search-clear hidden' });
  registerEl('pc-count-all');
  registerEl('pc-count-enabled');
  registerEl('pc-count-disabled');
  registerEl('plugin-panel-host');

  const filterButtons = ['all', 'enabled', 'disabled'].map(key =>
    createMockElement(`filter-${key}`, {
      className: key === 'all' ? 'pc-filter-pill pc-filter-active' : 'pc-filter-pill',
      dataset: { pcFilter: key },
    })
  );

  const fetchCalls = [];
  const toastCalls = [];
  let confirmResult = true;

  const ctx = {
    console,
    URL,
    setTimeout: (fn) => {
      void fn;
      return 0;
    },
    clearTimeout() {},
    requestAnimationFrame: () => 0,
    showToast: (...args) => toastCalls.push(args),
    showConfirm: async () => confirmResult,
    document: {
      head: { appendChild() {} },
      getElementById: id => elements[id] || null,
      querySelectorAll: sel => {
        if (sel === '[data-pc-filter]') return filterButtons;
        return [];
      },
      querySelector: () => null,
      createElement: (tag) => {
        if (tag === 'div') {
          let raw = '';
          return {
            set textContent(v) {
              raw = String(v == null ? '' : v)
                .replace(/&/g, '&amp;')
                .replace(/</g, '&lt;')
                .replace(/>/g, '&gt;');
            },
            get innerHTML() {
              return raw;
            },
          };
        }
        return createMockElement(tag);
      },
      addEventListener() {},
    },
    location: { origin: 'http://127.0.0.1:8080' },
    fetch: options.fetch || (async (url, opts) => {
      fetchCalls.push({ url, opts });
      return {
        ok: true,
        status: 200,
        async json() {
          return { status: 'success', success: true, data: options.plugins || [] };
        },
      };
    }),
  };
  ctx.window = ctx;
  ctx.EMBYPULSE_PLUGIN_CONFIG = { version: 'test-v1' };

  vm.runInNewContext(js, ctx);
  return {
    ctx,
    elements,
    filterButtons,
    fetchCalls,
    toastCalls,
    registerEl,
    setConfirmResult: v => { confirmResult = v; },
  };
}

test('CSS MISSING 0: every .pc-* and .plugin-* class referenced in plugins.html and plugin-center.js is defined in CSS', () => {
  const html = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');
  const js = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');

  const styleBlocks = [...html.matchAll(/<style[^>]*>([\s\S]*?)<\/style>/gi)].map(m => m[1]).join('\n');
  const defined = new Set();
  for (const m of styleBlocks.matchAll(/\.((?:pc|plugin)-[a-z0-9-]+)(?![a-z0-9_-])/g)) {
    defined.add(m[1]);
  }

  const used = new Set();
  const classAttrRe = /\bclass\s*=\s*["']([^"']+)["']/g;
  for (const src of [html, js]) {
    for (const m of src.matchAll(classAttrRe)) {
      const rawClassAttr = m[1];
      for (const expr of rawClassAttr.matchAll(/\$\{([^}]*)\}/g)) {
        for (const s of expr[1].matchAll(/['"]([^'"]+)['"]/g)) {
          for (const tok of s[1].split(/\s+/)) {
            if (/^(?:pc|plugin)-[a-z0-9-]+$/.test(tok)) used.add(tok);
          }
        }
      }
      const cleaned = rawClassAttr.replace(/\$\{[^}]*\}/g, ' ');
      for (const tok of cleaned.split(/\s+/)) {
        if (/^(?:pc|plugin)-[a-z0-9-]+$/.test(tok)) used.add(tok);
      }
    }
    for (const m of src.matchAll(/classList\.(?:add|remove|toggle)\(([^)]+)\)/g)) {
      for (const s of m[1].matchAll(/['"]((?:pc|plugin)-[a-z0-9-]+)['"]/g)) {
        used.add(s[1]);
      }
    }
  }

  assert.ok(used.size >= 20, `expected >= 20 .pc-*/.plugin-* classes in use, found ${used.size}`);
  const missing = [...used].filter(cls => !defined.has(cls)).sort();
  assert.deepEqual(missing, [], `CSS MISSING ${missing.length}: ${missing.join(', ')}`);
});

test('Zero active backdrop-filter/backdrop-blur and zero blob: URLs across plugins.html and plugin-center.js', () => {
  const html = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');
  const js = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');

  assert.doesNotMatch(html, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i, 'plugins.html must not contain backdrop-blur');
  assert.doesNotMatch(html, /(?:-webkit-)?backdrop-filter\s*:/i, 'plugins.html must not contain backdrop-filter');
  assert.doesNotMatch(js, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i, 'plugin-center.js must not contain backdrop-blur');
  assert.doesNotMatch(js, /(?:-webkit-)?backdrop-filter\s*:/i, 'plugin-center.js must not contain backdrop-filter');
  assert.match(html, /id="plugin-config-modal"[^>]*\bbg-black\/45\b/, '#plugin-config-modal must use bg-black/45');
  assert.doesNotMatch(html, /\bblob:/i, 'plugins.html must not contain blob: URLs');
  assert.doesNotMatch(js, /\bblob:/i, 'plugin-center.js must not contain blob: URLs');
});

test('Conflict-free boundaries: plugins.html script tag and plugin-center.js PanelLoader & globals remain intact', () => {
  const html = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');
  const js = fs.readFileSync(PLUGIN_CENTER_JS_PATH, 'utf8');

  assert.match(html, /<script src="\/static\/js\/plugin-center\.js\?v=\{\{\s*asset_version\s*\}\}-cover-studio-v\d+(?:-[a-z0-9-]+)?"><\/script>/);
  assert.match(js, /window\.PluginPanelLoader\s*=\s*PluginPanelLoader;/);
  assert.match(js, /function refreshPluginLogs\(pluginId\)/);
  assert.match(js, /function clearPluginLogs\(pluginId\)/);
});

test('renderActivePluginCard removes bloated metadata/dev noise, avoids inline handlers, and shows error badge only when errors_24h > 0', () => {
  const { ctx } = loadPluginCenterSandbox();

  const healthyEnabled = {
    id: 'cover_studio',
    name: '封面工坊',
    version: '1.0.0',
    description: '双引擎渲染、精选主题与定时刷新',
    author: 'MediaHub',
    icon: 'fa-wand-magic-sparkles',
    icon_color: 'from-violet-500 to-purple-600',
    enabled: true,
    permissions: ['媒体库读写', '定时任务'],
    compatibility: 'v2.1.39',
    panel: { button_text: '打开工坊', button_icon: 'fa-palette', button_color: 'text-violet-500' },
    runtime: { last_run: '2026-12-30 09:00', next_run: '2026-12-31 09:00', logs_24h: 18, errors_24h: 0, route_count: 37 },
  };

  const healthyHtml = ctx.renderActivePluginCard(healthyEnabled);
  for (const forbidden of ['兼容版本', '最后运行', '下次运行', '共享进程资源', '权限', '24h 日志', '个接口', 'fa-code-branch', 'MediaHub']) {
    assert.ok(!healthyHtml.includes(forbidden), `card must not include removed text "${forbidden}"`);
  }
  assert.doesNotMatch(healthyHtml, /\son[a-z]+\s*=/i, 'newly rendered card markup must not contain inline on*= handlers');
  assert.doesNotMatch(healthyHtml, /pc-error-badge/, 'healthy plugin with errors_24h=0 must not show error badge');
  assert.doesNotMatch(healthyHtml, /pc-card-disabled/, 'enabled plugin must not have pc-card-disabled');
  assert.match(healthyHtml, /pc-status-dot-on/);
  assert.match(healthyHtml, /data-plugin-panel="cover_studio"/);
  assert.match(healthyHtml, /pc-btn pc-btn-primary/);
  assert.match(healthyHtml, /data-plugin-config="cover_studio"/);
  assert.match(healthyHtml, /data-plugin-logs="cover_studio"[^>]*aria-expanded="false"/);
  assert.match(healthyHtml, /data-plugin-logs-refresh="cover_studio"/);
  assert.match(healthyHtml, /data-plugin-logs-clear="cover_studio"/);
  assert.match(healthyHtml, /id="plugin-logs-cover_studio"/);
  assert.match(healthyHtml, /id="plugin-logs-content-cover_studio"/);

  const errorPlugin = {
    id: 'tg_channel_monitor',
    name: 'TG 频道监控补缺',
    version: '1.0.0',
    description: '自动监控频道补齐剧集',
    icon: 'fa-tower-broadcast',
    icon_color: 'from-sky-500 to-sky-600',
    enabled: true,
    runtime: { errors_24h: 7, logs_24h: 42 },
  };
  const errorHtml = ctx.renderActivePluginCard(errorPlugin);
  assert.match(errorHtml, /pc-error-badge[^>]*>7 异常<\/span>/, 'plugin with errors_24h=7 must show 7 异常 badge');

  const disabledPlugin = {
    id: 'quark115',
    name: '<img src=x onerror=alert(1)>夸克转 115',
    version: '1.0.1',
    description: '<script>alert(2)</script>夸克转存',
    icon: 'fa-cloud',
    enabled: false,
    panel: { button_text: '管理面板', hide_config: true },
    runtime: { errors_24h: 0 },
  };
  const disabledHtml = ctx.renderActivePluginCard(disabledPlugin);
  assert.match(disabledHtml, /pc-card-disabled/, 'disabled plugin must render pc-card-disabled');
  assert.match(disabledHtml, /pc-status-dot-off/, 'disabled plugin must render muted status dot');
  assert.doesNotMatch(disabledHtml, /data-plugin-panel=/, 'disabled non-aiying plugin must not show panel button');
  assert.doesNotMatch(disabledHtml, /data-plugin-config=/, 'plugin with hide_config must omit config button');
  assert.doesNotMatch(disabledHtml, /<img src=x|<script>/, 'XSS payloads must be escaped');
  assert.match(disabledHtml, /&lt;img src=x onerror=alert\(1\)&gt;/);
});

test('renderActivePluginCard escapes quotes in double-quoted HTML attributes via escapeAttr', () => {
  const { ctx } = loadPluginCenterSandbox();

  // Confirm realistic browser escapeHtml does not escape quotes on text nodes
  assert.equal(ctx.escapeHtml('"quoted" \'single\''), '"quoted" \'single\'');
  assert.equal(ctx.escapeAttr('"quoted" \'single\''), '&quot;quoted&quot; &#39;single&#39;');

  const injected = {
    id: 'bad"id',
    name: 'foo" autofocus onfocus="alert(1)',
    version: '1.0.0',
    description: '包含 "引号" 描述',
    icon: 'fa-plug',
    icon_color: 'from-violet-500" onmouseover="alert(2)',
    enabled: true,
    panel: { button_text: '面板' },
    runtime: { errors_24h: 2 },
  };
  const html = ctx.renderActivePluginCard(injected);

  const openingTags = (html.match(/<[^/!][^>]*>/g) || []).join('\n');
  assert.doesNotMatch(openingTags, /autofocus onfocus="/, 'double quotes in name must not break out of attributes');
  assert.doesNotMatch(openingTags, /onmouseover="/, 'double quotes in icon_color must not break out of class attribute');
  assert.doesNotMatch(openingTags, /title="foo"\s/, 'title attribute must not be truncated at double quote');
  assert.match(html, /data-plugin-card="bad&quot;id"/);
  assert.match(html, /data-plugin-error-badge="bad&quot;id"/);
  assert.match(html, /data-plugin-panel="bad&quot;id"/);
  assert.match(html, /data-plugin-config="bad&quot;id"/);
  assert.match(html, /data-plugin-logs="bad&quot;id"/);
  assert.match(html, /data-plugin-toggle="bad&quot;id"/);
  assert.match(html, /data-plugin-logs-refresh="bad&quot;id"/);
  assert.match(html, /data-plugin-logs-clear="bad&quot;id"/);
  assert.match(html, /id="plugin-logs-bad&quot;id"/);
  assert.match(html, /id="plugin-logs-content-bad&quot;id"/);
  assert.match(html, /title="foo&quot; autofocus onfocus=&quot;alert\(1\)"/);
  assert.match(html, /aria-label="切换 foo&quot; autofocus onfocus=&quot;alert\(1\)"/);
  assert.match(html, /title="包含 &quot;引号&quot; 描述"/);
  assert.match(html, /bg-gradient-to-br from-violet-500&quot; onmouseover=&quot;alert\(2\)/);
});

test('Responsive container query for header/controls and active log button hover specificity', () => {
  const html = fs.readFileSync(PLUGINS_HTML_PATH, 'utf8');

  assert.match(html, /\.pc-page\s*\{[^}]*container-type:\s*inline-size;/s, '.pc-page must define container-type: inline-size');
  assert.match(html, /@container\s*\(\s*min-width:\s*780px\s*\)\s*\{\s*\.pc-header\s*\{/s, '.pc-header must switch layout at @container (min-width: 780px)');
  assert.match(html, /@container\s*\(\s*min-width:\s*780px\s*\)\s*\{\s*\.pc-controls\s*\{/s, '.pc-controls must switch layout at @container (min-width: 780px)');
  assert.doesNotMatch(html, /@media\s*\(\s*min-width:\s*960px\s*\)/, 'viewport @media (min-width: 960px) for .pc-header/.pc-controls must be removed');
  assert.match(html, /\.pc-btn\.pc-btn-active,\s*\.pc-btn\.pc-btn-active:hover\s*\{/s, 'light active button rule must cover :hover with higher specificity');
  assert.match(html, /\.dark\s+\.pc-btn\.pc-btn-active,\s*\.dark\s+\.pc-btn\.pc-btn-active:hover\s*\{/s, 'dark active button rule must cover :hover with higher specificity');
});

test('filterPluginsList and interactive UI controls accurately filter by status, search, clear, reset, and delegate logs', async () => {
  const samplePlugins = [
    { id: 'cover_studio', name: '封面工坊', version: '1.0.0', description: '双引擎动态封面', enabled: true, retired: false, runtime: { errors_24h: 0 } },
    { id: 'tg_channel_monitor', name: 'TG 频道监控补缺', version: '1.0.0', description: '监控 Telegram 频道', enabled: true, retired: false, runtime: { errors_24h: 7 } },
    { id: 'quark115', name: '夸克转 115', version: '1.0.1', description: '夸克分享转存', enabled: false, retired: false, runtime: { errors_24h: 0 } },
    { id: 'legacy_retired', name: '旧插件', version: '0.1.0', description: '已归档', enabled: false, retired: true, runtime: { errors_24h: 2 } },
  ];

  const logRequests = [];
  const { ctx, elements, filterButtons, registerEl } = loadPluginCenterSandbox({
    fetch: async (url, opts) => {
      logRequests.push({ url, method: opts?.method || 'GET' });
      if (url === '/api/plugins') {
        return { ok: true, status: 200, async json() { return { status: 'success', data: samplePlugins }; } };
      }
      if (url.endsWith('/logs')) {
        return { ok: true, status: 200, async json() { return { status: 'success', data: [{ level: 'error', created_at: '09:30', message: 'timeout' }] }; } };
      }
      if (url.endsWith('/logs/clear')) {
        return { ok: true, status: 200, async json() { return { status: 'success' }; } };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', data: [] }; } };
    },
  });

  // Pure function checks
  assert.deepEqual(ctx.filterPluginsList(samplePlugins, 'all', '').map(p => p.id), ['cover_studio', 'tg_channel_monitor', 'quark115']);
  assert.deepEqual(ctx.filterPluginsList(samplePlugins, 'enabled', '').map(p => p.id), ['cover_studio', 'tg_channel_monitor']);
  assert.deepEqual(ctx.filterPluginsList(samplePlugins, 'disabled', '').map(p => p.id), ['quark115']);
  assert.deepEqual(ctx.filterPluginsList(samplePlugins, 'all', 'telegram').map(p => p.id), ['tg_channel_monitor']);
  assert.deepEqual(ctx.filterPluginsList(samplePlugins, 'all', 'quark115').map(p => p.id), ['quark115']);
  assert.deepEqual(ctx.filterPluginsList(samplePlugins, 'enabled', 'quark').map(p => p.id), []);

  // Full loadPlugins + interactive filter/search flow
  await ctx.loadPlugins();
  assert.equal(elements['pc-count-all'].textContent, '3');
  assert.equal(elements['pc-count-enabled'].textContent, '2');
  assert.equal(elements['pc-count-disabled'].textContent, '1');
  assert.match(elements['plugins-grid'].innerHTML, /data-plugin-card="cover_studio"/);
  assert.match(elements['plugins-grid'].innerHTML, /data-plugin-card="quark115"/);
  assert.doesNotMatch(elements['plugins-grid'].innerHTML, /legacy_retired/);

  // Filter to disabled
  filterButtons[2].dispatch('click');
  assert.equal(filterButtons[2].classList.contains('pc-filter-active'), true);
  assert.equal(filterButtons[0].classList.contains('pc-filter-active'), false);
  assert.match(elements['plugins-grid'].innerHTML, /data-plugin-card="quark115"/);
  assert.doesNotMatch(elements['plugins-grid'].innerHTML, /data-plugin-card="cover_studio"/);

  // Search non-matching query -> empty filtered state with reset button
  elements['plugin-search-input'].value = 'not-a-real-plugin';
  elements['plugin-search-input'].dispatch('input');
  assert.equal(elements['plugin-search-clear'].classList.contains('hidden'), false);
  assert.match(elements['plugins-grid'].innerHTML, /data-pc-empty-filtered/);
  assert.match(elements['plugins-grid'].innerHTML, /重置筛选/);

  // Click delegated reset button
  elements['plugins-grid'].dispatch('click', {
    target: {
      closest: sel => (sel === '[data-pc-reset-filters]' ? { dataset: {} } : null),
    },
  });
  assert.equal(elements['plugin-search-input'].value, '');
  assert.equal(filterButtons[0].classList.contains('pc-filter-active'), true);
  assert.match(elements['plugins-grid'].innerHTML, /data-plugin-card="cover_studio"/);

  // Delegated inline log refresh & clear
  const logsContent = registerEl('plugin-logs-content-tg_channel_monitor');
  const logsDrawer = registerEl('plugin-logs-tg_channel_monitor', { className: 'pc-log-drawer hidden' });
  const logsBtnMock = createMockElement('logs-btn', { dataset: { pluginLogs: 'tg_channel_monitor' } });

  elements['plugins-grid'].dispatch('click', {
    target: {
      closest: sel => (sel === '[data-plugin-logs]' ? logsBtnMock : null),
    },
  });
  await new Promise(r => setImmediate(r));
  assert.equal(logsDrawer.classList.contains('hidden'), false);
  assert.equal(logsBtnMock.classList.contains('pc-btn-active'), true);
  assert.equal(logsBtnMock.getAttribute('aria-expanded'), 'true');
  assert.match(logsContent.innerHTML, /timeout/);

  // Collapse log drawer and verify aria-expanded resets to false
  elements['plugins-grid'].dispatch('click', {
    target: {
      closest: sel => (sel === '[data-plugin-logs]' ? logsBtnMock : null),
    },
  });
  assert.equal(logsDrawer.classList.contains('hidden'), true);
  assert.equal(logsBtnMock.classList.contains('pc-btn-active'), false);
  assert.equal(logsBtnMock.getAttribute('aria-expanded'), 'false');

  elements['plugins-grid'].dispatch('click', {
    target: {
      closest: sel => (sel === '[data-plugin-logs-clear]' ? { dataset: { pluginLogsClear: 'tg_channel_monitor' } } : null),
    },
  });
  await new Promise(r => setImmediate(r));
  assert.ok(logRequests.some(r => r.url === '/api/plugins/tg_channel_monitor/logs/clear' && r.method === 'POST'));
});

test('formatPluginLogTime formats timestamps in Asia/Shanghai (Beijing Time) and safely falls back on invalid input', async () => {
  const { ctx, registerEl } = loadPluginCenterSandbox({
    fetch: async (url) => {
      if (url.endsWith('/logs')) {
        return {
          ok: true,
          status: 200,
          async json() {
            return {
              status: 'success',
              data: [
                { level: 'info', created_at: '2026-12-30T00:58:45.491529410Z', message: 'synced' },
                { level: 'warn', created_at: '<script>bad</script>', message: 'fallback' },
              ],
            };
          },
        };
      }
      return { ok: true, status: 200, async json() { return { status: 'success', data: [] }; } };
    },
  });

  // UTC Z with nanoseconds
  assert.equal(ctx.formatPluginLogTime('2026-12-30T00:58:45.491529410Z'), '2026-12-30 08:58:45');
  // Cross-day rollover into Beijing Time (including midnight hour 00)
  assert.equal(ctx.formatPluginLogTime('2026-12-29T16:55:01.677Z'), '2026-12-30 00:55:01');
  assert.equal(ctx.formatPluginLogTime('2026-12-29T16:00:00Z'), '2026-12-30 00:00:00');
  // Non-UTC timezone offset string (+09:00 -> Asia/Shanghai UTC+8)
  assert.equal(ctx.formatPluginLogTime('2026-12-30T09:58:45+09:00'), '2026-12-30 08:58:45');
  // Space-separated UTC string
  assert.equal(ctx.formatPluginLogTime('2026-12-30 00:58:45'), '2026-12-30 08:58:45');
  // Empty and invalid inputs gracefully fall back without throwing
  assert.equal(ctx.formatPluginLogTime(''), '');
  assert.equal(ctx.formatPluginLogTime('   '), '');
  assert.equal(ctx.formatPluginLogTime(null), '');
  assert.equal(ctx.formatPluginLogTime(undefined), '');
  assert.equal(ctx.formatPluginLogTime('  not-a-timestamp  '), 'not-a-timestamp');
  assert.equal(ctx.formatPluginLogTime('2026-99-99T99:99:99Z'), '2026-99-99T99:99:99Z');

  // Verify refreshPluginLogs renders formatted CST time and preserves escapeHtml protection
  const logsContent = registerEl('plugin-logs-content-cloud115');
  await ctx.refreshPluginLogs('cloud115');
  assert.match(logsContent.innerHTML, /2026-12-30 08:58:45/);
  assert.match(logsContent.innerHTML, /&lt;script&gt;bad&lt;\/script&gt;/);
  assert.doesNotMatch(logsContent.innerHTML, /<script>bad<\/script>/);
});

test('HDHive panel uses FBZ plugin as default source, removes Symedia completely, simplifies settings, and sends fulfill metadata', () => {
  const hdhiveHtmlPath = path.join(ROOT, 'templates/plugin_panels/hdhive.html');
  const hdhiveJsPath = path.join(ROOT, 'static/js/plugin-panels/hdhive.js');
  const hdhiveCssPath = path.join(ROOT, 'static/css/plugin-panels/hdhive.css');
  const html = fs.readFileSync(hdhiveHtmlPath, 'utf8');
  const js = fs.readFileSync(hdhiveJsPath, 'utf8');
  const css = fs.readFileSync(hdhiveCssPath, 'utf8');

  // Template assertions: only fbz and direct options, zero symedia anywhere
  assert.match(html, /<option value="fbz">FBZ 插件（默认）<\/option>/);
  assert.match(html, /<option value="direct">直连 Open API<\/option>/);
  assert.doesNotMatch(html, /<option\s+value="cms"/i, 'hdhive.html must not expose a legacy cms source option');
  assert.doesNotMatch(html, /symedia/i, 'hdhive.html must contain zero symedia references');
  assert.doesNotMatch(js, /symedia/i, 'hdhive.js must contain zero symedia references');
  assert.doesNotMatch(css, /symedia/i, 'hdhive.css must contain zero symedia references');
  assert.match(html, /data-hdhive-fbz-field/);
  assert.match(html, /由 FBZ 原生插件统一托管影巢多账号、签到与入库/);

  // Redundant FBZ cards hidden behind data-hdhive-direct-field; advanced options collapsed by default
  assert.match(html, /<div class="hdhive-setting-card hidden" data-hdhive-direct-field>[\s\S]*?<h5 class="hdhive-setting-title">自动签到<\/h5>/);
  assert.match(html, /<div class="hdhive-setting-card hidden" data-hdhive-direct-field>[\s\S]*?<h5 class="hdhive-setting-title">授权到期提醒<\/h5>/);
  assert.match(html, /<details id="hdhive-advanced-settings" class="hdhive-advanced-details lg:col-span-2">/);
  assert.doesNotMatch(html, /<details[^>]*id="hdhive-advanced-settings"[^>]*\bopen\b/i, 'advanced settings details must be collapsed by default');
  assert.match(html, /<details id="hdhive-advanced-settings"[\s\S]*?id="hdhive-dry-run"[\s\S]*?id="hdhive-rate-count"[\s\S]*?id="hdhive-rate-window"[\s\S]*?<\/details>/);
  const checkinsSection = html.slice(html.indexOf('data-hdhive-section="checkins"'), html.indexOf('data-hdhive-section="jobs"'));
  assert.doesNotMatch(checkinsSection, /00:00～00:30/, 'checkins tab subtitle must not hardcode 00:00～00:30');

  // Zero new backdrop-filter anywhere in hdhive template/script/css
  assert.doesNotMatch(html, /(?:-webkit-)?backdrop-filter\s*:/i, 'hdhive.html must not contain backdrop-filter');
  assert.doesNotMatch(js, /(?:-webkit-)?backdrop-filter\s*:/i, 'hdhive.js must not contain backdrop-filter');
  assert.doesNotMatch(js, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i, 'hdhive.js must not contain backdrop-blur');

  // Script assertions for FBZ fallback, checkin, and fulfill metadata forwarding
  assert.match(js, /const source = \(raw === 'direct' \|\| raw === 're0'\) \? 'direct' : 'fbz'/);
  assert.match(js, /const canCheckin = cms\.authorized && \(cms\.source === 'fbz' \|\| cms\.source === 'direct'\)/);
  assert.match(js, /function hdhiveToggleSourceFields\(\)/);
  assert.match(js, /data-media-type=/);
  assert.match(js, /data-tmdb-id=/);
  assert.match(js, /data-pan-type=/);
  assert.match(js, /data-points=/);
  assert.match(js, /const pointsKnown = raw\.unlock_points_known !== false;/);
  assert.match(js, /item\.points_cost \?\? raw\.effective_points \?\? raw\.unlock_points \?\? 0/);
  assert.match(js, /'未知积分'/);
  assert.match(js, /data-points="\$\{pointsKnown \? esc\(pts\) : ''\}"/);
  assert.match(js, /payload\.media_type\s*=/);
  assert.match(js, /payload\.tmdb_id\s*=/);
  assert.match(js, /payload\.pan_type\s*=/);
  assert.match(js, /payload\.expected_points\s*=/);
});

test('cloud115 is hidden from Plugin Center and managed in System Settings unified 115 card', () => {
  const registryGo = fs.readFileSync(path.join(ROOT, '..', 'internal/domain/plugins/registry.go'), 'utf8');
  const cloud115BlockStart = registryGo.indexOf('ID:             "cloud115"');
  assert.ok(cloud115BlockStart > 0, 'registry.go must define cloud115');
  const cloud115Block = registryGo.slice(cloud115BlockStart, registryGo.indexOf('ID:             "hdhive"', cloud115BlockStart));
  assert.match(cloud115Block, /HiddenInCenter:\s*true/, 'cloud115 must set HiddenInCenter: true');

  const settingsHtml = fs.readFileSync(path.join(ROOT, 'templates/settings.html'), 'utf8');
  assert.match(settingsHtml, /id="cloud115-unified-card"/);
  assert.match(settingsHtml, /115 网盘与默认存储路由/);
});

test('subscription_assistant plugin entry card and panel assets satisfy Apple Bento and admin-only invariants', () => {
  const registryGo = fs.readFileSync(path.join(ROOT, '..', 'internal/domain/plugins/registry.go'), 'utf8');
  const pluginCenterGo = fs.readFileSync(path.join(ROOT, '..', 'internal/domain/plugins/plugin_center.go'), 'utf8');
  const subAdminGo = fs.readFileSync(path.join(ROOT, '..', 'internal/domain/auth/subadmin_permissions.go'), 'utf8');

  assert.match(registryGo, /ID:\s*"subscription_assistant"/);
  assert.match(pluginCenterGo, /"subscription_assistant":\s*true/);
  assert.match(pluginCenterGo, /"subscription_assistant":\s*\{[^\n]*panel:\s*true[^\n]*panelButton:\s*"订阅助手"[^\n]*hideConfig:\s*true/);

  const saAdminIdx = subAdminGo.indexOf('prefix: "/api/plugins/subscription_assistant", adminOnly: true');
  const genericPluginsIdx = subAdminGo.indexOf('prefix: "/api/plugins/", pages: []string{"plugins"}');
  assert.ok(saAdminIdx > 0 && saAdminIdx < genericPluginsIdx, 'subscription_assistant adminOnly rule must precede generic /api/plugins/ rule');

  const panelHtml = fs.readFileSync(path.join(ROOT, 'templates/plugin_panels/subscription_assistant.html'), 'utf8');
  const panelJs = fs.readFileSync(path.join(ROOT, 'static/js/plugin-panels/subscription_assistant.js'), 'utf8');
  const panelCss = fs.readFileSync(path.join(ROOT, 'static/css/plugin-panels/subscription_assistant.css'), 'utf8');

  assert.match(panelHtml, /id="sa-plugin-panel-modal"/);
  assert.match(panelHtml, /\bdata-app-modal\b/);
  assert.match(panelHtml, /\bdata-app-modal-surface\b/);
  assert.match(panelHtml, /\bdata-modal-actions\b/);
  assert.match(panelJs, /PluginPanelLoader\.register\('subscription_assistant'/);
  assert.match(panelJs, /\/subscriptions\?assistant=1/);
  assert.doesNotMatch(panelJs, /\bconfirm\s*\(/);

  for (const [name, src] of [['html', panelHtml], ['js', panelJs], ['css', panelCss]]) {
    assert.doesNotMatch(src, /(?:-webkit-)?backdrop-filter\s*:\s*(?!none\b)/i, `subscription_assistant.${name} must not use active backdrop-filter`);
    assert.doesNotMatch(src, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i, `subscription_assistant.${name} must not use backdrop-blur`);
    assert.doesNotMatch(src, /--sc-/, `subscription_assistant.${name} must not use --sc-* variables`);
    assert.doesNotMatch(src, /#FAF8FF|#395BA9/i, `subscription_assistant.${name} must not use legacy M3 colors`);
    assert.doesNotMatch(src, /[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/u, `subscription_assistant.${name} must not contain emojis`);
  }
  assert.doesNotMatch(panelCss, /(^|\n)\s*\.dark\s*[\s{]/, 'subscription_assistant.css must use html.dark instead of bare .dark');
});
