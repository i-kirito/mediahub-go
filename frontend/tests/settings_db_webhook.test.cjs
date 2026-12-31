const assert = require('node:assert/strict');
const crypto = require('node:crypto');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ROOT = path.join(__dirname, '..');

function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

function createMiniDOM() {
  class MiniClassList {
    constructor(el) { this._el = el; }
    _set() { return new Set(String(this._el._className || '').split(/\s+/).filter(Boolean)); }
    _sync(set) { this._el._className = Array.from(set).join(' '); }
    add(...tokens) { const s = this._set(); tokens.forEach(t => { if (t) s.add(t); }); this._sync(s); }
    remove(...tokens) { const s = this._set(); tokens.forEach(t => s.delete(t)); this._sync(s); }
    contains(t) { return this._set().has(t); }
    toggle(t, force) {
      const s = this._set();
      const on = force === undefined ? !s.has(t) : Boolean(force);
      if (on) s.add(t); else s.delete(t);
      this._sync(s);
      return on;
    }
    replace(a, b) {
      const s = this._set();
      if (s.has(a)) { s.delete(a); s.add(b); this._sync(s); return true; }
      return false;
    }
  }

  class MiniElement {
    constructor(tagName, id = '') {
      this.tagName = String(tagName || 'div').toUpperCase();
      this.id = id;
      this._className = '';
      this._textContent = '';
      this._innerHTML = '';
      this.value = '';
      this.type = 'text';
      this.checked = false;
      this.disabled = false;
      this.children = [];
      this.parentElement = null;
      this.attributes = new Map();
      this.dataset = {};
      this.listeners = new Map();
      this.style = {};
      this.classList = new MiniClassList(this);
      if (id) this.attributes.set('id', id);
    }
    get className() { return this._className; }
    set className(val) { this._className = String(val == null ? '' : val); }
    get textContent() { return this._textContent; }
    set textContent(val) { this._textContent = String(val == null ? '' : val); }
    get innerHTML() { return this._innerHTML; }
    set innerHTML(val) { this._innerHTML = String(val == null ? '' : val); }
    insertAdjacentHTML(_pos, html) {
      this._innerHTML += String(html || '');
    }
    appendChild(child) {
      child.parentElement = this;
      this.children.push(child);
      return child;
    }
    removeChild(child) {
      const idx = this.children.indexOf(child);
      if (idx >= 0) this.children.splice(idx, 1);
      child.parentElement = null;
      return child;
    }
    remove() {
      if (this.parentElement) this.parentElement.removeChild(this);
    }
    setAttribute(k, v) { this.attributes.set(k, String(v)); }
    getAttribute(k) { return this.attributes.has(k) ? this.attributes.get(k) : null; }
    addEventListener(type, fn) {
      if (!this.listeners.has(type)) this.listeners.set(type, []);
      this.listeners.get(type).push(fn);
    }
    dispatch(type) {
      for (const fn of this.listeners.get(type) || []) fn({ target: this });
    }
    select() { this._selected = true; }
    closest(sel) {
      let cur = this;
      while (cur) {
        if (sel === 'div' && cur.tagName === 'DIV') return cur;
        if (sel.startsWith('.') && cur.classList.contains(sel.slice(1))) return cur;
        cur = cur.parentElement;
      }
      return null;
    }
    querySelector(sel) {
      const walk = (node) => {
        for (const ch of node.children) {
          if (sel === 'i' && ch.tagName === 'I') return ch;
          if (sel === 'span' && ch.tagName === 'SPAN') return ch;
          if (sel === 'button' && ch.tagName === 'BUTTON') return ch;
          if (sel.startsWith('.') && ch.classList.contains(sel.slice(1))) return ch;
          const nested = walk(ch);
          if (nested) return nested;
        }
        return null;
      };
      return walk(this);
    }
    querySelectorAll() { return []; }
  }

  const byId = new Map();
  const makeEl = (tag, id = '', cls = '') => {
    const el = new MiniElement(tag, id);
    if (cls) el._className = cls;
    if (id) byId.set(id, el);
    return el;
  };
  return { MiniElement, byId, makeEl };
}

function loadSettingsRuntime(overrides = {}) {
  const dom = createMiniDOM();
  const body = dom.makeEl('body');

  // Core status & webhook elements
  dom.makeEl('span', 'db-status-system');
  dom.makeEl('span', 'db-status-playback');
  dom.makeEl('span', 'db-status-tables');
  const refreshBtn = dom.makeEl('button', 'db-status-refresh-btn');
  refreshBtn.appendChild(dom.makeEl('i', '', 'fa-solid fa-arrows-rotate'));

  dom.makeEl('span', 'webhook-status-badge', 'dbwh-badge is-neutral');
  dom.makeEl('code', 'webhook-url-preview');

  const whField = dom.makeEl('div', 'webhook-token-field', 'dbwh-token-field');
  const whControls = dom.makeEl('div', '', 'dbwh-token-controls');
  const whWrap = dom.makeEl('div', '', 'dbwh-token-input-wrap');
  const whInput = dom.makeEl('input', 'webhook_token', 'dbwh-token-input');
  whInput.type = 'password';
  const whToggle = dom.makeEl('button', 'webhook_token_toggle_btn');
  whToggle.appendChild(dom.makeEl('i', 'icon-webhook_token', 'fa-solid fa-eye'));
  whWrap.appendChild(whInput);
  whWrap.appendChild(whToggle);
  whControls.appendChild(whWrap);
  whControls.appendChild(dom.makeEl('button', 'webhook-generate-btn'));
  whControls.appendChild(dom.makeEl('button', 'webhook-copy-token-btn'));
  whField.appendChild(whControls);
  whField.appendChild(dom.makeEl('p', 'webhook-token-pending-tip', 'dbwh-pending-tip hidden'));
  body.appendChild(whField);

  // Toast & modals
  const toast = dom.makeEl('div', 'settings-toast', 'fixed opacity-0 -translate-y-20');
  toast.appendChild(dom.makeEl('span', 'settings-toast-msg'));
  dom.makeEl('div', 'db-scan-modal', 'hidden');
  dom.makeEl('div', 'db-scan-container');
  dom.makeEl('div', 'db-backup-modal', 'hidden');
  dom.makeEl('div', 'backup-list-container');
  dom.makeEl('span', 'backup-dir-path');

  const toasts = [];
  const invalidated = [];
  const fetchCalls = [];
  const assignedUrls = [];
  const clipboardWrites = [];
  let execCopyCalled = false;

  const doc = {
    body,
    getElementById: (id) => dom.byId.get(id) || null,
    createElement: (tag) => new dom.MiniElement(tag),
    querySelector: () => null,
    querySelectorAll: () => [],
    addEventListener: () => {},
    execCommand: (cmd) => {
      if (cmd === 'copy') {
        execCopyCalled = true;
        return true;
      }
      return false;
    },
  };

  const sandbox = {
    console,
    setTimeout: (fn) => {
      if (overrides.runTimeouts) fn();
      return 1;
    },
    clearTimeout: () => {},
    Intl,
    Date,
    Uint8Array,
    Array,
    Object,
    String,
    Number,
    Boolean,
    JSON,
    Math,
    Error,
    Promise,
    encodeURIComponent,
    crypto: {
      getRandomValues: (arr) => crypto.randomFillSync(arr),
    },
    navigator: overrides.disableClipboard ? {} : {
      clipboard: {
        writeText: async (text) => {
          clipboardWrites.push(text);
        },
      },
    },
    document: doc,
    window: {
      location: {
        origin: 'https://hub.example.com',
        assign: (url) => assignedUrls.push(url),
      },
      showConfirm: overrides.showConfirm || (async () => true),
    },
    ApiCache: {
      getSync: () => null,
      invalidate: (key) => invalidated.push(key),
      fetch: async (url, opts) => {
        fetchCalls.push({ via: 'ApiCache', url, opts });
        return overrides.fetchImpl(url, opts);
      },
    },
    fetch: async (url, opts) => {
      fetchCalls.push({ via: 'fetch', url, opts });
      return overrides.fetchImpl(url, opts);
    },
  };
  sandbox.globalThis = sandbox;
  sandbox.window.document = doc;

  const code = read('static/js/settings.js');
  vm.runInNewContext(code, sandbox, { filename: 'settings.js' });

  const origToast = sandbox.showSettingsToast;
  sandbox.showSettingsToast = (msg, type = 'success') => {
    toasts.push({ msg, type });
    return origToast(msg, type);
  };

  return { dom, sandbox, toasts, invalidated, fetchCalls, assignedUrls, clipboardWrites, getExecCopyCalled: () => execCopyCalled };
}

test('Static template & CSS audit for merged #db-webhook-center-card', () => {
  const html = read('templates/settings.html');
  assert.match(html, /settings\.css\?v=\{\{\s*asset_version\s*\}\}-cloud115-unified-dbwh1/);
  assert.match(html, /settings\.js\?v=\{\{\s*asset_version\s*\}\}-dbwh1/);

  const cardStart = html.indexOf('id="db-webhook-center-card"');
  const nextCard = html.indexOf('本地账号管理', cardStart);
  assert.ok(cardStart > 0 && nextCard > cardStart, 'must locate #db-webhook-center-card block');
  const cardHtml = html.slice(cardStart, nextCard);

  assert.match(cardHtml, /数据库管理中心/);
  assert.match(cardHtml, /系统神经感知 \(Webhook\)/);
  assert.match(cardHtml, /id="db-status-system"/);
  assert.match(cardHtml, /id="db-status-playback"/);
  assert.match(cardHtml, /id="db-status-tables"/);
  assert.match(cardHtml, /onclick="loadDbStatus\(true\)"/);
  assert.match(cardHtml, /id="webhook-status-badge"/);
  assert.match(cardHtml, /id="webhook-url-preview"/);
  assert.match(cardHtml, /id="webhook_token"/);
  assert.match(cardHtml, /id="webhook_token_toggle_btn"/);
  assert.match(cardHtml, /id="webhook-generate-btn"/);
  assert.match(cardHtml, /id="webhook-copy-token-btn"/);
  assert.match(cardHtml, /id="webhook-token-pending-tip"/);

  // Obsolete migration button removed from card, modal kept for compatibility
  assert.equal(cardHtml.includes('数据迁移 (从旧数据库)'), false, 'card must not include obsolete migration button');
  assert.match(html, /id="db-migration-modal"/, 'migration modal must remain in template');

  // No red-cross / warning / check emojis in merged card
  assert.equal(/[❌⚠️✅🔒]/.test(cardHtml), false, 'merged card must not contain status emojis');

  const css = read('static/css/settings.css');
  const activeBackdrop = [...css.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], 'settings.css must have zero active backdrop-filter');
  assert.match(css, /\.dbwh-card\s*\{/);
  assert.match(css, /\.dbwh-status-box\s*\{[^}]*font-variant-numeric:\s*tabular-nums/);
});

test('loadDbStatus: normal cache fetch, force refresh, and error handling', async () => {
  let mode = 'ok';
  const rt = loadSettingsRuntime({
    fetchImpl: async () => {
      if (mode === 'error') {
        return { ok: false, status: 500, json: async () => ({ error: 'boom' }) };
      }
      return {
        ok: true,
        status: 200,
        json: async () => ({
          status: 'success',
          healthy: true,
          mediahub: { configured: true, healthy: true, quick_check: 'ok', journal_mode: 'wal', file_size_bytes: 2 * 1048576, table_count: 14 },
          telemetry: { configured: true, healthy: true, quick_check: 'ok', journal_mode: 'wal', file_size_bytes: 1048576, table_count: 5 },
          table_check: { healthy: true, total_tables: 19, mediahub_tables: 14, telemetry_tables: 5, missing_tables: [] },
        }),
      };
    },
  });

  await rt.sandbox.loadDbStatus();
  assert.equal(rt.fetchCalls[0].via, 'ApiCache');
  assert.match(rt.dom.byId.get('db-status-system').innerHTML, /2\.00 MB/);
  assert.match(rt.dom.byId.get('db-status-system').innerHTML, /WAL/);
  assert.match(rt.dom.byId.get('db-status-playback').innerHTML, /1\.00 MB/);
  assert.match(rt.dom.byId.get('db-status-tables').innerHTML, /19 张表/);
  assert.match(rt.dom.byId.get('db-status-tables').innerHTML, /quick_check=ok/);
  assert.equal(/[❌⚠️✅]/.test(rt.dom.byId.get('db-status-system').innerHTML), false);

  await rt.sandbox.loadDbStatus(true);
  assert.deepEqual(rt.invalidated, ['/api/db/health']);
  assert.equal(rt.fetchCalls[1].via, 'fetch');
  assert.equal(rt.fetchCalls[1].opts.cache, 'no-store');

  mode = 'error';
  await rt.sandbox.loadDbStatus(true);
  assert.match(rt.dom.byId.get('db-status-system').innerHTML, /检测失败/);
  assert.match(rt.dom.byId.get('db-status-playback').innerHTML, /检测失败/);
  assert.match(rt.dom.byId.get('db-status-tables').innerHTML, /检测失败/);
});

test('runDbBackup, loadBackupList, restoreBackup (dry-run & live), and updateDbScanProgress issues', async () => {
  let restorePayload = { status: 'dry_run', success: false, dry_run: true, restored: false, quick_check: 'ok', message: 'dry-run active: backup verified (quick_check=ok)' };
  const rt = loadSettingsRuntime({
    runTimeouts: true,
    fetchImpl: async (url, opts) => {
      if (url === '/api/db/backup') {
        assert.equal(opts.method, 'POST');
        assert.deepEqual(JSON.parse(opts.body), { db: 'all' });
        return {
          ok: true,
          status: 200,
          json: async () => ({
            status: 'success',
            success: true,
            backup_dir: '/data/backups',
            items: [
              { filename: 'mediahub_20261231.db', database: 'mediahub', size_bytes: 2 * 1048576, size_mb: 2.0 },
              { filename: 'telemetry_20261231.db', database: 'telemetry', size_bytes: 524288, size_mb: 0.5 },
            ],
          }),
        };
      }
      if (url === '/api/db/backups') {
        return {
          ok: true,
          status: 200,
          json: async () => ({
            status: 'success',
            success: true,
            backup_dir: '/data/backups',
            items: [
              { filename: 'mediahub_20261231.db', database: 'mediahub', size_bytes: 2 * 1048576, size_mb: 2.0, modified_at: '2026-12-31T08:00:00Z' },
              { filename: 'telemetry_20261231.db', database: 'telemetry', size_bytes: 524288, size_mb: 0.5, modified_at: '2026-12-31T08:00:00Z' },
            ],
          }),
        };
      }
      if (url === '/api/db/restore') {
        const body = JSON.parse(opts.body);
        assert.equal(body.confirm, true);
        return { ok: true, status: 200, json: async () => restorePayload };
      }
      return { ok: true, status: 200, json: async () => ({ status: 'success' }) };
    },
  });

  const btn = rt.dom.makeEl('button');
  btn.innerHTML = '数据备份';
  await rt.sandbox.runDbBackup(btn);
  assert.equal(rt.toasts.at(-1).type, 'success');
  assert.match(rt.toasts.at(-1).msg, /mediahub_20261231\.db/);
  assert.match(rt.toasts.at(-1).msg, /2\.50 MB/);

  await rt.sandbox.loadBackupList();
  assert.equal(rt.dom.byId.get('backup-dir-path').textContent, '/data/backups');
  const listHtml = rt.dom.byId.get('backup-list-container').innerHTML;
  assert.match(listHtml, /系统主库/);
  assert.match(listHtml, /遥测库/);
  assert.match(listHtml, /2\.00 MB/);
  assert.match(listHtml, /0\.50 MB/);
  assert.match(listHtml, /restoreBackup\(this\.dataset\.filename, this\.dataset\.database\)/);
  assert.match(listHtml, /data-database="telemetry"/);

  // Dry-run restore must toast info and NOT navigate to /login
  await rt.sandbox.restoreBackup('telemetry_20261231.db', 'telemetry');
  const restoreCall1 = JSON.parse(rt.fetchCalls.at(-1).opts.body);
  assert.deepEqual(restoreCall1, { filename: 'telemetry_20261231.db', db: 'telemetry', confirm: true });
  assert.equal(rt.toasts.at(-1).type, 'info');
  assert.equal(rt.assignedUrls.length, 0);

  // Live restore must navigate to /login
  restorePayload = { status: 'success', success: true, dry_run: false, restored: true, quick_check: 'ok', message: 'restored ok' };
  await rt.sandbox.restoreBackup('mediahub_20261231.db');
  const restoreCall2 = JSON.parse(rt.fetchCalls.at(-1).opts.body);
  assert.deepEqual(restoreCall2, { filename: 'mediahub_20261231.db', db: 'mediahub', confirm: true });
  assert.equal(rt.toasts.at(-1).type, 'success');
  assert.deepEqual(rt.assignedUrls, ['/login']);

  // updateDbScanProgress safely escapes summary.issues
  rt.sandbox.updateDbScanProgress({
    is_healthy: false,
    system_db: { scan_log: [] },
    summary: { missing_tables: 0, missing_columns: 0, issues: ['<script>alert(1)</script> integrity mismatch'] },
  });
  const scanHtml = rt.dom.byId.get('db-scan-container').innerHTML;
  assert.match(scanHtml, /&lt;script&gt;alert\(1\)&lt;\/script&gt; integrity mismatch/);
  assert.equal(scanHtml.includes('<script>'), false);
});

test('applySettings, updateWebhookPreview, generateWebhookToken, copyWebhookUrl, copyWebhookToken', async () => {
  const rt = loadSettingsRuntime({ fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({}) }) });

  // 1. Configured normal state
  rt.sandbox.applySettings({
    webhook_token: '****',
    webhook_token_configured: true,
    webhook_token_readonly: false,
  });
  assert.equal(rt.dom.byId.get('webhook-url-preview').textContent, 'https://hub.example.com/api/v1/webhook');
  assert.equal(rt.dom.byId.get('webhook-url-preview').textContent.includes('?token='), false);
  assert.equal(rt.dom.byId.get('webhook-status-badge').textContent, '已配置');
  assert.equal(rt.dom.byId.get('webhook-token-pending-tip').classList.contains('hidden'), true);
  assert.equal(rt.dom.byId.get('webhook_token').value, '****');

  // Copy masked token must be rejected
  await rt.sandbox.copyWebhookToken();
  assert.equal(rt.clipboardWrites.length, 0);
  assert.equal(rt.toasts.at(-1).type, 'info');
  assert.match(rt.toasts.at(-1).msg, /脱敏/);

  // Copy clean webhook URL
  await rt.sandbox.copyWebhookUrl();
  assert.deepEqual(rt.clipboardWrites, ['https://hub.example.com/api/v1/webhook']);

  // Generate new 32-char secure token -> switches input to text, reveals pending tip, allows copy
  rt.sandbox.generateWebhookToken();
  const generated = rt.dom.byId.get('webhook_token').value;
  assert.equal(generated.length, 32);
  assert.match(generated, /^[A-Za-z0-9_-]{32}$/);
  assert.equal(rt.dom.byId.get('webhook_token').type, 'text');
  assert.equal(rt.dom.byId.get('webhook-token-pending-tip').classList.contains('hidden'), false);

  await rt.sandbox.copyWebhookToken();
  assert.equal(rt.clipboardWrites.at(-1), generated);

  // 2. Env-locked readonly state disables & hides generate/toggle/copy buttons and mentions EP_WEBHOOK_TOKEN
  rt.sandbox.applySettings({
    webhook_token: '****',
    webhook_token_configured: true,
    webhook_token_readonly: true,
    webhook_token_source: 'env',
  });
  assert.equal(rt.dom.byId.get('webhook_token').disabled, true);
  assert.equal(rt.dom.byId.get('webhook-generate-btn').disabled, true);
  assert.equal(rt.dom.byId.get('webhook_token_toggle_btn').disabled, true);
  assert.equal(rt.dom.byId.get('webhook-copy-token-btn').disabled, true);
  assert.equal(rt.dom.byId.get('webhook-status-badge').textContent, '环境变量只读');
  const tipEl = rt.dom.byId.get('webhook-token-field').querySelector('.env-readonly-tip');
  assert.ok(tipEl, 'must render env readonly tip');
  assert.match(tipEl.innerHTML, /EP_WEBHOOK_TOKEN/);

  // 3. Fallback copy when navigator.clipboard is unavailable
  const rtFallback = loadSettingsRuntime({ disableClipboard: true, fetchImpl: async () => ({ ok: true, status: 200, json: async () => ({}) }) });
  await rtFallback.sandbox.copyWebhookUrl();
  assert.equal(rtFallback.getExecCopyCalled(), true);
});
