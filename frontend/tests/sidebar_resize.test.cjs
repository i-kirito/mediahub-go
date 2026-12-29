const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const JS_PATH = path.join(__dirname, '../static/js/layout-beta.js');
const CSS_PATH = path.join(__dirname, '../static/css/layout-beta.css');
const TEMPLATE_PATH = path.join(__dirname, '../templates/layout.html');

function createClassList() {
  const classes = new Set();
  return {
    add(...names) {
      names.forEach(n => classes.add(n));
    },
    remove(...names) {
      names.forEach(n => classes.delete(n));
    },
    contains(name) {
      return classes.has(name);
    },
    toggle(name, force) {
      if (force === undefined) {
        if (classes.has(name)) {
          classes.delete(name);
          return false;
        }
        classes.add(name);
        return true;
      }
      if (force) {
        classes.add(name);
        return true;
      }
      classes.delete(name);
      return false;
    },
    toArray() {
      return Array.from(classes);
    },
  };
}

function createEventTarget() {
  const listeners = new Map();
  return {
    addEventListener(type, fn) {
      if (!listeners.has(type)) listeners.set(type, []);
      listeners.get(type).push(fn);
    },
    removeEventListener(type, fn) {
      const list = listeners.get(type);
      if (!list) return;
      const idx = list.indexOf(fn);
      if (idx !== -1) list.splice(idx, 1);
    },
    dispatchEvent(event) {
      const list = (listeners.get(event.type) || []).slice();
      for (const fn of list) fn(event);
      return true;
    },
    _listenerCount(type) {
      return (listeners.get(type) || []).length;
    },
  };
}

function createMockElement(id) {
  const attrs = new Map();
  const target = createEventTarget();
  const captured = [];
  const released = [];
  return {
    id,
    className: '',
    classList: createClassList(),
    setAttribute(k, v) {
      attrs.set(k, String(v));
    },
    getAttribute(k) {
      return attrs.has(k) ? attrs.get(k) : null;
    },
    setPointerCapture(pid) {
      captured.push(pid);
    },
    releasePointerCapture(pid) {
      released.push(pid);
    },
    _captured: captured,
    _released: released,
    ...target,
  };
}

function createLayoutContext(options = {}) {
  const code = fs.readFileSync(JS_PATH, 'utf8');
  const storageMap = new Map(Object.entries(options.storage || {}));
  const props = new Map();
  const rootClassList = createClassList();
  const resizer = createMockElement('desktopSidebarResizer');
  const toggle = createMockElement('desktopSidebarToggle');
  const toggleIcon = createMockElement('desktopSidebarToggleIcon');
  const elements = {
    desktopSidebarResizer: resizer,
    desktopSidebarToggle: toggle,
    desktopSidebarToggleIcon: toggleIcon,
  };
  const winTarget = createEventTarget();
  const docTarget = createEventTarget();
  let resizeDispatches = 0;

  let currentZoom = options.zoom ?? 1;

  const ctx = {
    console,
    Math,
    Number,
    String,
    Boolean,
    parseFloat,
    Event: class Event {
      constructor(type) {
        this.type = type;
      }
    },
    innerWidth: options.innerWidth ?? 1440,
    setTimeout: fn => {
      fn();
      return 1;
    },
    clearTimeout: () => {},
    localStorage: {
      getItem(k) {
        return storageMap.has(k) ? storageMap.get(k) : null;
      },
      setItem(k, v) {
        storageMap.set(k, String(v));
      },
      removeItem(k) {
        storageMap.delete(k);
      },
    },
    epGetPageZoom() {
      return currentZoom;
    },
    document: {
      readyState: 'complete',
      documentElement: {
        classList: rootClassList,
        style: {
          setProperty(k, v) {
            props.set(k, String(v));
          },
          getPropertyValue(k) {
            return props.get(k) || '';
          },
          removeProperty(k) {
            props.delete(k);
          },
        },
      },
      getElementById(id) {
        return elements[id] || null;
      },
      ...docTarget,
    },
    addEventListener: winTarget.addEventListener,
    removeEventListener: winTarget.removeEventListener,
    dispatchEvent(event) {
      if (event && event.type === 'resize') resizeDispatches += 1;
      return winTarget.dispatchEvent(event);
    },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext(code, ctx);

  return {
    ctx,
    storageMap,
    props,
    rootClassList,
    resizer,
    toggle,
    setZoom(z) {
      currentZoom = z;
    },
    getResizeDispatches() {
      return resizeDispatches;
    },
    resetResizeDispatches() {
      resizeDispatches = 0;
    },
  };
}

test('clampDesktopSidebarWidth enforces min/max, 45% narrow viewport cap, and invalid fallback', () => {
  const { ctx } = createLayoutContext({ innerWidth: 1440 });

  assert.equal(ctx.clampDesktopSidebarWidth(100, 1440, 1), 180);
  assert.equal(ctx.clampDesktopSidebarWidth(180, 1440, 1), 180);
  assert.equal(ctx.clampDesktopSidebarWidth(275.4, 1440, 1), 275);
  assert.equal(ctx.clampDesktopSidebarWidth(275.6, 1440, 1), 276);
  assert.equal(ctx.clampDesktopSidebarWidth(500, 1440, 1), 380);

  // Narrow desktop viewport 45% cap: floor((800 / 1) * 0.45) = 360
  assert.equal(ctx.clampDesktopSidebarWidth(380, 800, 1), 360);
  // Narrow viewport + zoom 1.25: floor((800 / 1.25) * 0.45) = 288
  assert.equal(ctx.clampDesktopSidebarWidth(350, 800, 1.25), 288);
  // Very narrow viewport floors maxW to MIN_WIDTH (180)
  assert.equal(ctx.clampDesktopSidebarWidth(300, 360, 1), 180);

  // Invalid / NaN inputs fall back to DEFAULT_WIDTH (240)
  assert.equal(ctx.clampDesktopSidebarWidth(NaN, 1440, 1), 240);
  assert.equal(ctx.clampDesktopSidebarWidth('invalid', 1440, 1), 240);
  assert.equal(ctx.clampDesktopSidebarWidth('', 1440, 1), 240);
  assert.equal(ctx.clampDesktopSidebarWidth(null, 1440, 1), 240);
  assert.equal(ctx.clampDesktopSidebarWidth(undefined, 1440, 1), 240);
});

test('pointer drag uses zoom-aware logical delta at zoom 0.85 and 1.25', () => {
  // Zoom 0.85: +85 screen px => +100 logical px (240 -> 340)
  const envLow = createLayoutContext({ innerWidth: 1440, zoom: 0.85 });
  envLow.resetResizeDispatches();

  envLow.resizer.dispatchEvent({
    type: 'pointerdown',
    button: 0,
    clientX: 204,
    pointerId: 1,
    preventDefault() {},
  });
  assert.equal(envLow.rootClassList.contains('sidebar-resizing'), true);
  assert.deepEqual(envLow.resizer._captured, [1]);

  envLow.resizer.dispatchEvent({
    type: 'pointermove',
    clientX: 289, // +85px screen delta
    pointerId: 1,
  });
  assert.equal(envLow.props.get('--desktop-sidebar-width'), '340px');
  // Must not persist mid-drag
  assert.equal(envLow.storageMap.has('desktopSidebarWidth'), false);

  envLow.resizer.dispatchEvent({
    type: 'pointerup',
    clientX: 289,
    pointerId: 1,
  });
  assert.equal(envLow.rootClassList.contains('sidebar-resizing'), false);
  assert.deepEqual(envLow.resizer._released, [1]);
  assert.equal(envLow.storageMap.get('desktopSidebarWidth'), '340');
  assert.equal(envLow.getResizeDispatches(), 1);

  // Zoom 1.25: +100 screen px => +80 logical px (240 -> 320)
  const envHigh = createLayoutContext({ innerWidth: 1440, zoom: 1.25 });
  envHigh.resetResizeDispatches();

  envHigh.resizer.dispatchEvent({
    type: 'pointerdown',
    button: 0,
    clientX: 300,
    pointerId: 2,
    preventDefault() {},
  });
  envHigh.resizer.dispatchEvent({
    type: 'pointermove',
    clientX: 400, // +100px screen delta
    pointerId: 2,
  });
  assert.equal(envHigh.props.get('--desktop-sidebar-width'), '320px');

  envHigh.resizer.dispatchEvent({
    type: 'pointerup',
    clientX: 400,
    pointerId: 2,
  });
  assert.equal(envHigh.storageMap.get('desktopSidebarWidth'), '320');
  assert.equal(envHigh.getResizeDispatches(), 1);
});

test('localStorage save, fresh restore, resize clamping without overwrite, and reset', () => {
  const first = createLayoutContext({ innerWidth: 1440 });
  first.ctx.applyDesktopSidebarWidth(360, { persist: true });
  assert.equal(first.storageMap.get('desktopSidebarWidth'), '360');
  assert.equal(first.props.get('--desktop-sidebar-width'), '360px');

  // Fresh context restores saved 360px on 1440px viewport
  const restored = createLayoutContext({
    innerWidth: 1440,
    storage: { desktopSidebarWidth: first.storageMap.get('desktopSidebarWidth') },
  });
  assert.equal(restored.props.get('--desktop-sidebar-width'), '360px');
  assert.equal(restored.resizer.getAttribute('aria-valuenow'), '360');

  // Viewport narrows to 768px (45% cap = 345px): clamps applied width WITHOUT overwriting localStorage
  restored.ctx.innerWidth = 768;
  restored.ctx.dispatchEvent(new restored.ctx.Event('resize'));
  assert.equal(restored.props.get('--desktop-sidebar-width'), '345px');
  assert.equal(restored.resizer.getAttribute('aria-valuemax'), '345');
  assert.equal(restored.resizer.getAttribute('aria-valuenow'), '345');
  assert.equal(restored.storageMap.get('desktopSidebarWidth'), '360');

  // Viewport widens back to 1440px: saved 360px preference is automatically restored
  restored.ctx.innerWidth = 1440;
  restored.ctx.dispatchEvent(new restored.ctx.Event('resize'));
  assert.equal(restored.props.get('--desktop-sidebar-width'), '360px');
  assert.equal(restored.storageMap.get('desktopSidebarWidth'), '360');

  // Reset clears storage key and restores 240px
  restored.resetResizeDispatches();
  restored.ctx.resetDesktopSidebarWidth();
  assert.equal(restored.storageMap.has('desktopSidebarWidth'), false);
  assert.equal(restored.props.get('--desktop-sidebar-width'), '240px');
  assert.equal(restored.resizer.getAttribute('aria-valuenow'), '240');
  assert.equal(restored.getResizeDispatches(), 1);
});

test('html.sidebar-narrow toggles cleanly below 205px threshold', () => {
  const { ctx, rootClassList } = createLayoutContext({ innerWidth: 1440 });

  ctx.applyDesktopSidebarWidth(204, { persist: false });
  assert.equal(rootClassList.contains('sidebar-narrow'), true);

  ctx.applyDesktopSidebarWidth(205, { persist: false });
  assert.equal(rootClassList.contains('sidebar-narrow'), false);

  ctx.applyDesktopSidebarWidth(180, { persist: false });
  assert.equal(rootClassList.contains('sidebar-narrow'), true);
});

test('keyboard controls support ArrowLeft, ArrowRight, Home, End, Enter, and 0', () => {
  const { ctx, resizer, props, storageMap, rootClassList } = createLayoutContext({
    innerWidth: 1440,
  });

  // ArrowLeft: 240 -> 224
  resizer.dispatchEvent({ type: 'keydown', key: 'ArrowLeft', preventDefault() {} });
  assert.equal(props.get('--desktop-sidebar-width'), '224px');
  assert.equal(storageMap.get('desktopSidebarWidth'), '224');

  // ArrowRight: 224 -> 240
  resizer.dispatchEvent({ type: 'keydown', key: 'ArrowRight', preventDefault() {} });
  assert.equal(props.get('--desktop-sidebar-width'), '240px');
  assert.equal(storageMap.get('desktopSidebarWidth'), '240');

  // Home -> 180 (narrow active)
  resizer.dispatchEvent({ type: 'keydown', key: 'Home', preventDefault() {} });
  assert.equal(props.get('--desktop-sidebar-width'), '180px');
  assert.equal(storageMap.get('desktopSidebarWidth'), '180');
  assert.equal(rootClassList.contains('sidebar-narrow'), true);

  // End -> 380
  resizer.dispatchEvent({ type: 'keydown', key: 'End', preventDefault() {} });
  assert.equal(props.get('--desktop-sidebar-width'), '380px');
  assert.equal(storageMap.get('desktopSidebarWidth'), '380');
  assert.equal(rootClassList.contains('sidebar-narrow'), false);

  // Enter -> reset to 240 & remove storage
  resizer.dispatchEvent({ type: 'keydown', key: 'Enter', preventDefault() {} });
  assert.equal(props.get('--desktop-sidebar-width'), '240px');
  assert.equal(storageMap.has('desktopSidebarWidth'), false);

  // Set custom then press '0' -> reset
  ctx.applyDesktopSidebarWidth(310, { persist: true });
  assert.equal(storageMap.get('desktopSidebarWidth'), '310');
  resizer.dispatchEvent({ type: 'keydown', key: '0', preventDefault() {} });
  assert.equal(props.get('--desktop-sidebar-width'), '240px');
  assert.equal(storageMap.has('desktopSidebarWidth'), false);

  // From collapsed state: ArrowLeft is no-op, ArrowRight expands to MIN_WIDTH (180)
  ctx.applyDesktopSidebarState(true);
  storageMap.set('desktopSidebarCollapsed', '1');
  resizer.dispatchEvent({ type: 'keydown', key: 'ArrowLeft', preventDefault() {} });
  assert.equal(rootClassList.contains('sidebar-collapsed'), true);

  resizer.dispatchEvent({ type: 'keydown', key: 'ArrowRight', preventDefault() {} });
  assert.equal(rootClassList.contains('sidebar-collapsed'), false);
  assert.equal(storageMap.get('desktopSidebarCollapsed'), '0');
  assert.equal(props.get('--desktop-sidebar-width'), '180px');
  assert.equal(storageMap.get('desktopSidebarWidth'), '180');
});

test('dragging rightward from collapsed state respects 18px expand threshold', () => {
  const { resizer, props, storageMap, rootClassList } = createLayoutContext({
    innerWidth: 1440,
    storage: { desktopSidebarCollapsed: '1', desktopSidebarWidth: '310' },
  });

  assert.equal(rootClassList.contains('sidebar-collapsed'), true);

  resizer.dispatchEvent({
    type: 'pointerdown',
    button: 0,
    clientX: 88,
    pointerId: 7,
    preventDefault() {},
  });

  // Below threshold (+10px < 18px): stays collapsed
  resizer.dispatchEvent({ type: 'pointermove', clientX: 98, pointerId: 7 });
  assert.equal(rootClassList.contains('sidebar-collapsed'), true);

  // Reaches threshold (+18px): expands to MIN_WIDTH (180px)
  resizer.dispatchEvent({ type: 'pointermove', clientX: 106, pointerId: 7 });
  assert.equal(rootClassList.contains('sidebar-collapsed'), false);
  assert.equal(storageMap.get('desktopSidebarCollapsed'), '0');
  assert.equal(props.get('--desktop-sidebar-width'), '180px');

  // Continue dragging +40px -> 220px
  resizer.dispatchEvent({ type: 'pointermove', clientX: 146, pointerId: 7 });
  assert.equal(props.get('--desktop-sidebar-width'), '220px');

  resizer.dispatchEvent({ type: 'pointerup', clientX: 146, pointerId: 7 });
  assert.equal(storageMap.get('desktopSidebarWidth'), '220');
});

test('initDesktopSidebar guards against duplicate listener binding across repeated calls', () => {
  const { ctx, resizer } = createLayoutContext({ innerWidth: 1440 });
  const initialCount = resizer._listenerCount('pointerdown');
  assert.equal(initialCount, 1);

  ctx.initDesktopSidebar();
  ctx.initDesktopSidebar();
  ctx.dispatchEvent(new ctx.Event('resize'));
  assert.equal(resizer._listenerCount('pointerdown'), 1);
  assert.equal(resizer._listenerCount('keydown'), 1);
  assert.equal(resizer._listenerCount('dblclick'), 1);
});

test('static template and CSS include anti-FOUC init, cache-bust query, ARIA attrs, and zero backdrop-filter', () => {
  const html = fs.readFileSync(TEMPLATE_PATH, 'utf8');
  const css = fs.readFileSync(CSS_PATH, 'utf8');

  // layout.html anti-FOUC in <head>
  const headEnd = html.indexOf('</head>');
  assert.notEqual(headEnd, -1);
  const headHtml = html.slice(0, headEnd);
  assert.match(headHtml, /localStorage\.getItem\('desktopSidebarWidth'\)/);
  assert.match(headHtml, /--desktop-sidebar-width/);
  assert.match(headHtml, /sidebar-narrow/);
  assert.match(headHtml, /ep_page_zoom/);

  // Cache-bust query strings on both assets
  assert.match(html, /\/static\/css\/layout-beta\.css\?v=\{\{\s*asset_version\s*\}\}-sidebar-resize/);
  assert.match(html, /\/static\/js\/layout-beta\.js\?v=\{\{\s*asset_version\s*\}\}-sidebar-resize/);

  // #desktopSidebarResizer ARIA attributes
  assert.match(html, /id="desktopSidebarResizer"/);
  assert.match(html, /class="sidebar-resize-handle"/);
  assert.match(html, /role="separator"/);
  assert.match(html, /aria-orientation="vertical"/);
  assert.match(html, /aria-valuemin="180"/);
  assert.match(html, /aria-valuemax="380"/);
  assert.match(html, /aria-valuenow="240"/);
  assert.match(html, /tabindex="0"/);

  // layout-beta.css assertions
  assert.match(css, /\.desktop-sidebar\s*\{[^}]*width:\s*var\(--desktop-sidebar-width,\s*240px\);/);
  assert.match(css, /html\.sidebar-resizing\s+\.desktop-sidebar/);
  assert.match(css, /html\.sidebar-collapsed\s+\.desktop-sidebar\s*\{[^}]*width:\s*88px;/);
  assert.match(css, /\.sidebar-resize-handle::after/);
  assert.doesNotMatch(css, /backdrop-filter/i);
});
