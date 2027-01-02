'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const FRONTEND = path.join(__dirname, '..');

function makeClassList(initial) {
  const set = new Set(initial || []);
  return {
    add(...cls) { cls.forEach(c => { if (c) set.add(c); }); },
    remove(...cls) { cls.forEach(c => set.delete(c)); },
    contains(c) { return set.has(c); },
    toggle(c, force) {
      if (force === undefined) {
        if (set.has(c)) { set.delete(c); return false; }
        set.add(c); return true;
      }
      if (force) set.add(c);
      else set.delete(c);
      return Boolean(force);
    },
    toString() { return [...set].join(' '); },
  };
}

function makeElement(id, opts) {
  const o = opts || {};
  const listeners = {};
  const attrs = Object.assign({}, o.attrs || {});
  const el = {
    id,
    value: o.value !== undefined ? String(o.value) : '',
    checked: Boolean(o.checked),
    disabled: Boolean(o.disabled),
    textContent: o.textContent || '',
    innerHTML: o.innerHTML || '',
    className: (o.classes || []).join(' '),
    classList: makeClassList(o.classes || []),
    addEventListener(type, fn) {
      listeners[type] = listeners[type] || [];
      listeners[type].push(fn);
    },
    dispatchEvent(ev) {
      const e = ev || {};
      (listeners[e.type] || []).forEach(fn => fn(e));
    },
    getAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k) ? attrs[k] : null; },
    setAttribute(k, v) { attrs[k] = String(v); },
    hasAttribute(k) { return Object.prototype.hasOwnProperty.call(attrs, k); },
    querySelector: () => null,
    querySelectorAll: () => [],
  };
  return el;
}

function extractDefinedCssClasses(cssText) {
  const cleaned = cssText.replace(/\/\*[\s\S]*?\*\//g, '');
  const defined = new Set();
  const stack = [];
  let buf = '';
  const selectorChunks = [];
  for (let i = 0; i < cleaned.length; i++) {
    const ch = cleaned[i];
    if (ch === '\\') { buf += ch + (cleaned[i + 1] || ''); i++; continue; }
    if (ch === '"' || ch === "'") {
      const q = ch;
      buf += ch;
      i++;
      while (i < cleaned.length) {
        const c = cleaned[i];
        buf += c;
        if (c === '\\') { i++; buf += cleaned[i] || ''; }
        else if (c === q) break;
        i++;
      }
      continue;
    }
    if (ch === '{') {
      const header = buf.trim();
      const inRule = stack.length > 0 && stack[stack.length - 1] === 'rule';
      if (!inRule) {
        if (/^@(media|supports|container|layer|document|scope|starting-style)\b/i.test(header)) stack.push('at');
        else if (header.startsWith('@')) stack.push('rule');
        else { selectorChunks.push(header); stack.push('rule'); }
      } else {
        stack.push('rule');
      }
      buf = '';
      continue;
    }
    if (ch === '}') { stack.pop(); buf = ''; continue; }
    if (ch === ';' && !(stack.length > 0 && stack[stack.length - 1] === 'rule')) { buf = ''; continue; }
    buf += ch;
  }
  for (const sel of selectorChunks) {
    let noAttr = '';
    let inAttr = false;
    for (let j = 0; j < sel.length; j++) {
      const c = sel[j];
      if (c === '\\') { noAttr += c + (sel[j + 1] || ''); j++; continue; }
      if (c === '[') { inAttr = true; continue; }
      if (c === ']') { inAttr = false; continue; }
      if (!inAttr) noAttr += c;
    }
    const re = /\.((?:\\[0-9a-fA-F]{1,6}\s?|\\.|[a-zA-Z0-9_-])+)/g;
    let m;
    while ((m = re.exec(noAttr)) !== null) {
      const raw = m[1]
        .replace(/\\([0-9a-fA-F]{1,6})\s?/g, (_, hex) => String.fromCodePoint(parseInt(hex, 16)))
        .replace(/\\(.)/g, '$1');
      defined.add(raw);
    }
  }
  return defined;
}

function extractUsedHtmlJsClasses(content, isJs) {
  const used = new Set();
  const re = /\bclass\s*=\s*(?:"([^"]*)"|'([^']*)')/g;
  let m;
  while ((m = re.exec(content)) !== null) {
    let val = m[1] !== undefined ? m[1] : m[2];
    if (isJs) {
      val = val.replace(/'\s*\+[\s\S]*?\+\s*'/g, ' ').replace(/"\s*\+[\s\S]*?\+\s*"/g, ' ');
    }
    for (const token of val.split(/\s+/)) {
      const t = token.trim();
      if (!t) continue;
      if (t.startsWith('fa-') || t === 'fa' || t === 'fas' || t === 'far' || t === 'fab') continue;
      if (t.includes('{{') || t.includes('}}') || t.includes('${') || t.includes('+') || t.includes("'") || t.includes('"')) continue;
      used.add(t);
    }
  }
  return used;
}

test('Static invariants: 5 tabs, CSS MISSING 0, local @container only, table scroll wraps, zero forbidden patterns/emojis', () => {
  const subsHtml = fs.readFileSync(path.join(FRONTEND, 'templates/subscriptions.html'), 'utf8');
  const subsJs = fs.readFileSync(path.join(FRONTEND, 'static/js/subscriptions.js'), 'utf8');
  const saJs = fs.readFileSync(path.join(FRONTEND, 'static/js/subscription-assistant.js'), 'utf8');
  const subsCss = fs.readFileSync(path.join(FRONTEND, 'static/css/subscriptions.css'), 'utf8');

  const panelHtml = fs.readFileSync(path.join(FRONTEND, 'templates/plugin_panels/subscription_assistant.html'), 'utf8');
  const panelJs = fs.readFileSync(path.join(FRONTEND, 'static/js/plugin-panels/subscription_assistant.js'), 'utf8');
  const panelCss = fs.readFileSync(path.join(FRONTEND, 'static/css/plugin-panels/subscription_assistant.css'), 'utf8');

  // 1. Strictly 5 tabs in /subscriptions
  const tabs = [...subsHtml.matchAll(/data-sc-tab="([^"]+)"/g)].map(m => m[1]);
  assert.deepEqual(tabs, ['contents', 'templates', 'pt', 'pt-sites', 'providers']);

  // 2. Cache-busting tokens preserved with -sae1 suffix
  assert.match(subsHtml, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1-washcond1-nopop1-cloudfirst1-dashhist1-checkinsync1-sae1/);
  assert.match(subsHtml, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v16-upload115-fbzsub1-rhua1-poptitle1-washcond1-nopop1-cloudfirst1-dashhist1-checkinsync1-sae1/);
  assert.match(subsHtml, /subscription-assistant\.js\?v=\{\{\s*asset_version\s*\}\}-sae1/);

  // 3. CSS MISSING 0 for /subscriptions (including subscription-assistant.js)
  const commonCssFiles = [
    'static/css/tailwind.min.css',
    'static/css/requests-admin.css',
    'static/css/admin-ux.css',
  ];
  const subsDefined = new Set();
  for (const rel of [...commonCssFiles, 'static/css/subscriptions.css']) {
    for (const c of extractDefinedCssClasses(fs.readFileSync(path.join(FRONTEND, rel), 'utf8'))) subsDefined.add(c);
  }
  const subsUsed = new Set([
    ...extractUsedHtmlJsClasses(subsHtml, false),
    ...extractUsedHtmlJsClasses(subsJs, true),
    ...extractUsedHtmlJsClasses(saJs, true),
  ]);
  const subsMissing = [...subsUsed].filter(c => !subsDefined.has(c)).sort();
  assert.deepEqual(subsMissing, [], 'subscriptions CSS MISSING: ' + subsMissing.join(', '));

  // 4. CSS MISSING 0 for /plugins subscription_assistant panel
  const panelDefined = new Set();
  for (const rel of [...commonCssFiles, 'static/css/plugin-panels/subscription_assistant.css']) {
    for (const c of extractDefinedCssClasses(fs.readFileSync(path.join(FRONTEND, rel), 'utf8'))) panelDefined.add(c);
  }
  const panelUsed = new Set([
    ...extractUsedHtmlJsClasses(panelHtml, false),
    ...extractUsedHtmlJsClasses(panelJs, true),
  ]);
  const panelMissing = [...panelUsed].filter(c => !panelDefined.has(c)).sort();
  assert.deepEqual(panelMissing, [], 'plugin panel CSS MISSING: ' + panelMissing.join(', '));

  // 5. Local @container only on .sc-sae-shell (never on #sc-root or .sc-page)
  assert.match(subsCss, /\.sc-sae-shell\s*\{[^}]*container-type:\s*inline-size/);
  assert.doesNotMatch(subsCss, /#sc-root\s*\{[^}]*container-type/);
  assert.doesNotMatch(subsCss, /\.sc-page\s*\{[^}]*container-type/);

  // 6. Every <table> wrapped in [data-app-table-scroll]
  const tableCount = (subsHtml.match(/<table\b/g) || []).length;
  const scrollCount = (subsHtml.match(/\bdata-app-table-scroll\b/g) || []).length;
  assert.ok(tableCount >= 10 && scrollCount >= tableCount, `Expected every table wrapped (${scrollCount}/${tableCount})`);

  // 7. Zero native confirm() in new JS files
  assert.doesNotMatch(saJs, /\bconfirm\s*\(/);
  assert.doesNotMatch(panelJs, /\bconfirm\s*\(/);

  // 8. Zero --sc-*, bare .dark, active backdrop-filter, legacy M3 colors, or emojis
  const allAssets = [
    ['subscriptions.html', subsHtml],
    ['subscriptions.js', subsJs],
    ['subscription-assistant.js', saJs],
    ['subscriptions.css', subsCss],
    ['plugin_panels/subscription_assistant.html', panelHtml],
    ['plugin-panels/subscription_assistant.js', panelJs],
    ['plugin-panels/subscription_assistant.css', panelCss],
  ];
  for (const [name, content] of allAssets) {
    assert.doesNotMatch(content, /--sc-/, `${name} must not define/use --sc-*`);
    assert.doesNotMatch(content, /#FAF8FF|#395BA9/i, `${name} must not use legacy M3 hex colors`);
    const stripped = name.endsWith('.css') ? content.replace(/\/\*[\s\S]*?\*\//g, '') : content;
    const bfHits = [...stripped.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;}\n]+)/gi)]
      .map(m => m[1].trim().replace(/\s*!important\s*$/i, '').toLowerCase())
      .filter(v => v !== 'none');
    assert.deepEqual(bfHits, [], `${name} must not use active backdrop-filter: ${bfHits.join(', ')}`);
    assert.doesNotMatch(stripped, /\bbackdrop-blur(?:-[a-z0-9]+)?\b/i, `${name} must not use backdrop-blur`);
    assert.doesNotMatch(content, /[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/u, `${name} must not contain emojis`);
  }
  assert.doesNotMatch(subsCss, /(^|\n)\s*\.dark\s*[\s{]/);
  assert.doesNotMatch(panelCss, /(^|\n)\s*\.dark\s*[\s{]/);
});

test('Lifecycle badge mapping matches exact PR 1 contract and policy_exempt tooltip renders on cards and table rows', async () => {
  const subsJs = fs.readFileSync(path.join(FRONTEND, 'static/js/subscriptions.js'), 'utf8');
  const elements = {
    'sc-root': makeElement('sc-root'),
    'sc-contents-grid': makeElement('sc-contents-grid'),
    'sc-contents-tbody': makeElement('sc-contents-tbody'),
    'sc-contents-page-info': makeElement('sc-contents-page-info'),
    'sc-contents-count-pill': makeElement('sc-contents-count-pill'),
    'sc-batch-bar': makeElement('sc-batch-bar', { classes: ['hidden'] }),
    'sc-batch-count': makeElement('sc-batch-count'),
  };
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    showToast() {},
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelectorAll: () => [],
      addEventListener() {},
    },
    async fetch() {
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(subsJs, ctx);
  const sc = ctx.SubscriptionCenter;

  const expectedLabels = {
    external: '手动暂停',
    auto_source: '来源休眠',
    pre_air: '开播前休眠',
    airing_gap: '停播休眠',
    no_download: '无源休眠',
    guard_veto: '完结观察',
    download_pending: '下载在途',
    pending_judge: '待定观察',
    archived: '已归档',
  };
  assert.deepEqual(Object.assign({}, sc.LIFECYCLE_BADGE_LABELS), expectedLabels);

  const items = Object.keys(expectedLabels).map((key, idx) => ({
    id: idx + 1,
    title: 'Show ' + key,
    media_type: 'tv',
    season: 1,
    year: 2026,
    source_tag: 'manual',
    status: key === 'external' || key === 'pre_air' || key === 'airing_gap' || key === 'no_download' || key === 'auto_source' ? 'paused' : 'active',
    enabled: key === 'guard_veto' || key === 'download_pending' || key === 'pending_judge',
    lifecycle: {
      badge_key: key,
      badge_label: expectedLabels[key],
      managed_paused: key === 'pre_air' || key === 'airing_gap' || key === 'no_download' || key === 'auto_source',
      pause_reason: ['external', 'auto_source', 'pre_air', 'airing_gap', 'no_download'].includes(key) ? key : '',
      pending_sources: ['pending_judge', 'download_pending', 'guard_veto'].includes(key) ? [key] : [],
      policy_exempt: key === 'guard_veto',
      policy_name: key === 'guard_veto' ? '海贼王例外策略' : '',
    },
  }));
  sc.state.contents = items;
  sc.state.total = items.length;
  sc.renderContentsGrid();
  sc.renderContentsTable();

  const gridHTML = elements['sc-contents-grid'].innerHTML;
  const tableHTML = elements['sc-contents-tbody'].innerHTML;
  for (const [key, label] of Object.entries(expectedLabels)) {
    assert.match(gridHTML, new RegExp(`data-sc-sae-badge="${key}"[^>]*>${label}<`));
    assert.match(tableHTML, new RegExp(`data-sc-sae-badge="${key}"[^>]*>${label}<`));
  }
  assert.match(gridHTML, /data-sc-sae-exempt="1"[^>]*title="策略豁免: 海贼王例外策略"[^>]*>策略豁免</);
  assert.match(tableHTML, /data-sc-sae-exempt="1"[^>]*title="策略豁免: 海贼王例外策略"[^>]*>策略豁免</);

  // Bucket filter narrows visible cards cleanly
  await sc.setLifecycleFilter('guard_veto');
  assert.match(elements['sc-contents-grid'].innerHTML, /Show guard_veto/);
  assert.doesNotMatch(elements['sc-contents-grid'].innerHTML, /Show external/);
  await sc.setLifecycleFilter('guard_veto');
  assert.match(elements['sc-contents-grid'].innerHTML, /Show external/);
});

test('Assistant module: summary bar, 8+2 nav switching, config roundtrip, policy preview (stable identity only), ops views, showConfirm resets, and ?assistant=1 auto-open', async () => {
  const saJs = fs.readFileSync(path.join(FRONTEND, 'static/js/subscription-assistant.js'), 'utf8');
  const subsJs = fs.readFileSync(path.join(FRONTEND, 'static/js/subscriptions.js'), 'utf8');

  const elements = {};
  const navBtns = ['overview', 'pending', 'pause', 'probe', 'completion', 'wash', 'download', 'recognition', 'policies', 'ops'].map(k =>
    makeElement('nav-' + k, { attrs: { 'data-sc-sae-nav': k } })
  );
  const panes = ['overview', 'pending', 'pause', 'probe', 'completion', 'wash', 'download', 'recognition', 'policies', 'ops'].map(k =>
    makeElement('pane-' + k, { classes: k === 'overview' ? [] : ['hidden'], attrs: { 'data-sc-sae-pane': k } })
  );
  const opsBtns = ['audits', 'fingerprints', 'snapshots', 'runs'].map(k =>
    makeElement('opstab-' + k, { attrs: { 'data-sc-sae-ops-tab': k } })
  );
  const opsPanes = ['audits', 'fingerprints', 'snapshots', 'runs'].map(k =>
    makeElement('opspane-' + k, { classes: k === 'audits' ? [] : ['hidden'], attrs: { 'data-sc-sae-ops-pane': k } })
  );
  const filterBtns = ['pending_judge', 'download_pending', 'guard_veto', 'managed_paused', 'external'].map(k =>
    makeElement('filter-' + k, { attrs: { 'data-sc-sae-filter': k } })
  );
  const domainCbs = ['pending', 'pause', 'paused_probe', 'completion_guard', 'postcheck', 'wash_lifecycle', 'download_monitor', 'recognition_guard'].map(k =>
    makeElement('dom-' + k, { attrs: { 'data-sc-sae-policy-domain': k }, checked: k === 'completion_guard' })
  );
  const pauseSrcCbs = ['request', 'manual', 'popular', 'mp_import', 'gap_autofill', 'fbz_subscription'].map(k =>
    makeElement('ps-' + k, { attrs: { 'data-sc-sae-pause-source': k } })
  );
  const probeReasonCbs = ['no_download', 'airing_gap', 'pre_air', 'auto_source'].map(k =>
    makeElement('pr-' + k, { attrs: { 'data-sc-sae-probe-reason': k } })
  );

  const ids = [
    'sc-root', 'sc-sae-modal', 'sc-sae-status-pill', 'sc-sae-mode-pill',
    'sc-sae-modal-status-pill', 'sc-sae-modal-mode-pill',
    'sc-sae-cnt-pending', 'sc-sae-cnt-download', 'sc-sae-cnt-guard', 'sc-sae-cnt-managed', 'sc-sae-cnt-external', 'sc-sae-cnt-audit24h',
    'sc-sae-kpi-pending', 'sc-sae-kpi-download', 'sc-sae-kpi-guard', 'sc-sae-kpi-managed', 'sc-sae-kpi-external', 'sc-sae-kpi-meta',
    'sc-sae-last-run-text', 'sc-sae-filter-clear', 'sc-sae-run-banner',
    'sc-sae-f-enabled', 'sc-sae-f-dryrun', 'sc-sae-f-notify-enabled', 'sc-sae-f-interval-minutes',
    'sc-sae-f-auto-tv-pending-days', 'sc-sae-f-auto-tv-pending-episodes', 'sc-sae-f-pending-undated-season', 'sc-sae-f-pending-consume-volatility',
    'sc-sae-f-auto-pause-requesters', 'sc-sae-f-pre-air-movie-days', 'sc-sae-f-pre-air-tv-days', 'sc-sae-f-airing-gap-days',
    'sc-sae-f-no-download-tv-days', 'sc-sae-f-no-download-movie-days', 'sc-sae-f-no-download-action',
    'sc-sae-f-paused-probe-after-days', 'sc-sae-f-paused-probe-interval-hours',
    'sc-sae-f-completion-guard-mode', 'sc-sae-f-volatility-window-days', 'sc-sae-f-cadence-multiplier',
    'sc-sae-f-cadence-min-window-days', 'sc-sae-f-cadence-min-episodes', 'sc-sae-f-season-cooldown-days',
    'sc-sae-f-guard-timeout-days', 'sc-sae-f-snapshot-retention-days', 'sc-sae-f-postcheck-interval-hours',
    'sc-sae-f-wash-expire-movie-days', 'sc-sae-f-wash-expire-tv-days', 'sc-sae-f-wash-backfill-episodes', 'sc-sae-f-wash-episode-to-season',
    'sc-sae-f-download-monitor-dryrun', 'sc-sae-f-detect-manual-delete', 'sc-sae-f-delete-files-on-cleanup',
    'sc-sae-f-download-check-interval-minutes', 'sc-sae-f-stalled-window-minutes', 'sc-sae-f-stalled-progress-threshold',
    'sc-sae-f-queue-grace-multiplier', 'sc-sae-f-stalled-retry-limit', 'sc-sae-f-fingerprint-retention-hours',
    'sc-sae-f-excluded-tags', 'sc-sae-f-fatal-tracker-patterns',
    'sc-sae-f-recognition-mode', 'sc-sae-f-recognition-audit-retention-days', 'sc-sae-f-recognition-notify-cooldown-minutes',
    'sc-sae-f-recognition-check-media-type', 'sc-sae-f-recognition-check-format', 'sc-sae-f-recognition-check-tmdb', 'sc-sae-f-recognition-check-season-episode',
    'sc-sae-f-recognition-allow-keywords', 'sc-sae-f-recognition-block-keywords', 'sc-sae-f-recognition-hard-block-keywords',
    'sc-sae-policies-tbody', 'sc-sae-policy-form-title', 'sc-sae-p-id', 'sc-sae-p-name', 'sc-sae-p-priority',
    'sc-sae-p-enabled', 'sc-sae-p-exclude-all', 'sc-sae-p-tmdb-id', 'sc-sae-p-media-type', 'sc-sae-p-season',
    'sc-sae-p-source-tag', 'sc-sae-p-requester', 'sc-sae-p-title-pattern', 'sc-sae-p-domains-wrap', 'sc-sae-p-note',
    'sc-sae-policy-preview-box', 'sc-sae-policy-preview-meta', 'sc-sae-policy-preview-tbody',
    'sc-sae-audits-tbody', 'sc-sae-audits-page-info', 'sc-sae-audits-prev', 'sc-sae-audits-next',
    'sc-sae-fingerprints-tbody', 'sc-sae-snapshots-tbody', 'sc-sae-runs-tbody', 'sc-sae-runs-page-info', 'sc-sae-runs-prev', 'sc-sae-runs-next',
  ];
  ids.forEach(id => { elements[id] = makeElement(id, { classes: id === 'sc-sae-modal' || id === 'sc-sae-filter-clear' || id === 'sc-sae-policy-preview-box' ? ['hidden'] : [] }); });

  const calls = [];
  const confirmCalls = [];
  const ctx = {
    URLSearchParams,
    console,
    setTimeout,
    clearTimeout,
    location: { search: '?assistant=1', hash: '' },
    showToast() {},
    async showConfirm(opts) {
      confirmCalls.push(opts);
      return true;
    },
    document: {
      readyState: 'complete',
      getElementById: id => elements[id] || null,
      querySelector: () => null,
      querySelectorAll(sel) {
        if (sel === '[data-sc-sae-nav]') return navBtns;
        if (sel === '[data-sc-sae-pane]') return panes;
        if (sel === '[data-sc-sae-ops-tab]') return opsBtns;
        if (sel === '[data-sc-sae-ops-pane]') return opsPanes;
        if (sel === '[data-sc-sae-filter]') return filterBtns;
        if (sel === '[data-sc-sae-policy-domain]') return domainCbs;
        if (sel === '[data-sc-sae-pause-source]') return pauseSrcCbs;
        if (sel === '[data-sc-sae-probe-reason]') return probeReasonCbs;
        return [];
      },
      addEventListener() {},
    },
    async fetch(url, opts) {
      const method = (opts && opts.method) || 'GET';
      const body = opts && opts.body ? JSON.parse(opts.body) : null;
      calls.push({ url, method, body });
      if (url.endsWith('/assistant/summary')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              enabled: true,
              dry_run: true,
              recognition_mode: 'audit',
              completion_guard_mode: 'balanced',
              lifecycle_counts: { pending_judge: 2, download_pending: 1, guard_veto: 3, managed_paused: 4, external_paused: 5 },
              recognition_24h: { block: 6, hard_block: 1 },
              active_snapshots: 8,
              policies_count: 2,
            },
          }),
        };
      }
      if (url.endsWith('/assistant/config') && method === 'GET') {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              enabled: true,
              dry_run: true,
              interval_minutes: 45,
              auto_pause_source_tags: ['popular'],
              paused_probe_reasons: ['no_download'],
              completion_guard_mode: 'strict',
              recognition_mode: 'balanced',
              excluded_tags: ['H&R', 'keep'],
              fatal_tracker_patterns: ['(?i)torrent banned'],
            },
          }),
        };
      }
      if (url.endsWith('/assistant/config') && method === 'PUT') {
        return { ok: true, json: async () => ({ status: 'success', data: body }) };
      }
      if (url.endsWith('/assistant/policies/preview')) {
        return {
          ok: true,
          json: async () => ({
            status: 'success',
            data: {
              matched_total: 1,
              items: [{ subscription_id: 77, title: 'One Piece', media_type: 'tv', tmdb_id: 37854, season: 1, source_tag: 'manual', exclude_all: false, excluded_domains: ['completion_guard'] }],
            },
          }),
        };
      }
      if (url.endsWith('/assistant/policies') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', items: [] }) };
      }
      if (url.includes('/assistant/audits')) {
        return { ok: true, json: async () => ({ status: 'success', items: [{ id: 1, channel: 'cloud', provider: 'hdhive', decision: 'block', candidate_title: 'Bad.Movie', reason_code: 'format_mismatch' }], total: 1 }) };
      }
      if (url.includes('/assistant/fingerprints') && method === 'GET') {
        return { ok: true, json: async () => ({ status: 'success', items: [{ id: 9, subscription_id: 12, info_hash: 'deadbeef', reason: 'stalled', expires_at: '2026-12-20T00:00:00Z' }], total: 1 }) };
      }
      if (url.includes('/assistant/snapshots')) {
        return { ok: true, json: async () => ({ status: 'success', items: [{ id: 3, subscription_id: 12, tmdb_id: 100, season: 1, snapshot_aired_episodes: 10, snapshot_total_episodes: 10, tmdb_status: 'Ended', reopened_count: 1 }], total: 1 }) };
      }
      if (url.includes('/assistant/runs')) {
        return { ok: true, json: async () => ({ status: 'success', items: [{ id: 5, trigger_mode: 'manual', domain_scope: 'all', dry_run: true, status: 'ok', scanned_count: 15 }], total: 1 }) };
      }
      if (url.endsWith('/assistant/reset') || url.includes('/states/12/reset')) {
        return { ok: true, json: async () => ({ status: 'success', data: { affected: 2 } }) };
      }
      return { ok: true, json: async () => ({ status: 'success', data: { items: [], total: 0, stats: {} } }) };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(saJs, ctx);
  vm.runInNewContext(subsJs, ctx);

  await ctx.SubscriptionCenter.init();
  await new Promise(r => setImmediate(r));

  // ?assistant=1 auto-opens #sc-sae-modal and renders summary bar
  assert.equal(elements['sc-sae-modal'].classList.contains('hidden'), false);
  assert.equal(elements['sc-sae-cnt-pending'].textContent, '2');
  assert.equal(elements['sc-sae-cnt-managed'].textContent, '4');
  assert.equal(elements['sc-sae-cnt-external'].textContent, '5');
  assert.equal(elements['sc-sae-cnt-audit24h'].textContent, '7');
  assert.equal(elements['sc-sae-f-interval-minutes'].value, '45');
  assert.equal(elements['sc-sae-f-completion-guard-mode'].value, 'strict');

  const sa = ctx.MediaHubSubscriptionAssistant;
  // Save config roundtrip preserves fields cleanly
  elements['sc-sae-f-interval-minutes'].value = '60';
  await sa.saveConfig();
  const putCfg = calls.find(c => c.url.endsWith('/assistant/config') && c.method === 'PUT');
  assert.ok(putCfg);
  assert.equal(putCfg.body.interval_minutes, 60);
  assert.deepEqual(Array.from(putCfg.body.paused_probe_reasons), ['no_download']);

  // Policy preview uses stable identity and NEVER emits subscription_id / id_only
  await sa.switchNav('policies');
  elements['sc-sae-p-name'].value = '海贼王豁免';
  elements['sc-sae-p-tmdb-id'].value = '37854';
  elements['sc-sae-p-media-type'].value = 'tv';
  elements['sc-sae-p-season'].value = '-1';
  elements['sc-sae-p-exclude-all'].checked = false;
  await sa.previewPolicy();
  const previewCall = calls.find(c => c.url.endsWith('/assistant/policies/preview'));
  assert.ok(previewCall);
  assert.equal('subscription_id' in previewCall.body.policy, false);
  assert.equal('id_only' in previewCall.body.policy, false);
  assert.equal(previewCall.body.policy.match_tmdb_id, 37854);
  assert.equal(previewCall.body.policy.match_season, -1);
  assert.deepEqual(Array.from(previewCall.body.policy.excluded_domains), ['completion_guard']);
  assert.match(elements['sc-sae-policy-preview-tbody'].innerHTML, /One Piece/);

  // Switch all 8+2 panes cleanly
  for (const key of sa.NAV_KEYS) {
    await sa.switchNav(key);
    for (const p of panes) {
      assert.equal(p.classList.contains('hidden'), p.getAttribute('data-sc-sae-pane') !== key);
    }
  }
  await sa.switchOpsTab('fingerprints');
  assert.match(elements['sc-sae-fingerprints-tbody'].innerHTML, /deadbeef/);
  await sa.switchOpsTab('snapshots');
  assert.match(elements['sc-sae-snapshots-tbody'].innerHTML, /TMDB:100 S01/);
  await sa.switchOpsTab('runs');
  assert.match(elements['sc-sae-runs-tbody'].innerHTML, /manual \/ all/);

  // Single and global resets ALWAYS call window.showConfirm
  await sa.resetSubscriptionState(12);
  await sa.resetGlobalScope('fingerprints');
  assert.equal(confirmCalls.length, 2);
  assert.ok(calls.some(c => c.url.endsWith('/states/12/reset') && c.method === 'POST'));
  assert.ok(calls.some(c => c.url.endsWith('/assistant/reset') && c.body.scope === 'fingerprints'));
});

test('/plugins panel registers with PluginPanelLoader, fetches summary, and jumps to /subscriptions?assistant=1', async () => {
  const panelJs = fs.readFileSync(path.join(FRONTEND, 'static/js/plugin-panels/subscription_assistant.js'), 'utf8');
  const elements = {
    'sa-plugin-panel-modal': makeElement('sa-plugin-panel-modal', { classes: ['hidden'] }),
    'sa-panel-status-pill': makeElement('sa-panel-status-pill'),
    'sa-panel-mode-pill': makeElement('sa-panel-mode-pill'),
    'sa-panel-kpi-pending': makeElement('sa-panel-kpi-pending'),
    'sa-panel-kpi-download': makeElement('sa-panel-kpi-download'),
    'sa-panel-kpi-guard': makeElement('sa-panel-kpi-guard'),
    'sa-panel-kpi-managed': makeElement('sa-panel-kpi-managed'),
    'sa-panel-kpi-external': makeElement('sa-panel-kpi-external'),
    'sa-panel-kpi-audit': makeElement('sa-panel-kpi-audit'),
    'sa-panel-meta-counts': makeElement('sa-panel-meta-counts'),
    'sa-panel-last-run': makeElement('sa-panel-last-run'),
    'sa-panel-notice': makeElement('sa-panel-notice', { classes: ['hidden'] }),
  };
  let registered = null;
  const ctx = {
    console,
    location: { href: '/plugins' },
    PluginPanelLoader: {
      register(id, lifecycle) { registered = { id, lifecycle }; },
    },
    document: {
      getElementById: id => elements[id] || null,
      addEventListener() {},
    },
    async fetch(url) {
      assert.equal(url, '/api/subscription-center/assistant/summary');
      return {
        ok: true,
        json: async () => ({
          status: 'success',
          data: {
            enabled: true,
            dry_run: false,
            lifecycle_counts: { pending_judge: 1, download_pending: 2, guard_veto: 3, managed_paused: 4, external_paused: 5 },
            recognition_24h: { block: 2, hard_block: 1 },
            active_fingerprints: 4,
            active_snapshots: 9,
            policies_count: 3,
          },
        }),
      };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(panelJs, ctx);

  assert.ok(registered && registered.id === 'subscription_assistant');
  await registered.lifecycle.open();
  assert.equal(elements['sa-plugin-panel-modal'].classList.contains('hidden'), false);
  assert.equal(elements['sa-panel-status-pill'].textContent, '已开启');
  assert.equal(elements['sa-panel-mode-pill'].textContent, '实干模式');
  assert.equal(elements['sa-panel-kpi-managed'].textContent, '4');
  assert.equal(elements['sa-panel-kpi-audit'].textContent, '3');

  ctx.MediaHubSubscriptionAssistantPanel.jumpToAssistant();
  assert.equal(ctx.location.href, '/subscriptions?assistant=1');
  assert.equal(elements['sa-plugin-panel-modal'].classList.contains('hidden'), true);
});
