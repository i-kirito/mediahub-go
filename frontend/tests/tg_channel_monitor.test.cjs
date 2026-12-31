const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

test('TG panel renders server mode, sorts mixed timestamps and safely retries a dedupe key', async () => {
  const fromJS = name => fs.readFileSync(path.join(__dirname, '../static/js', name), 'utf8');
  const body = {}, status = {}, lastScan = {}, lastScanBody = {};
  const elements = {
    'tgm-records-body': body, 'tgm-status-pills': status, 'tgm-last-scan': lastScan,
    'tgm-last-scan-body': lastScanBody,
  };
  const key = 'Fixture:2";/<> &';
  const paths = [];
  const ctx = {
    confirm: () => true,
    document: { getElementById: id => elements[id], addEventListener() {} },
    PluginPanelLoader: { register() {} },
    async fetch(url) {
      paths.push(url);
      let data = { items: [] };
      if (url.endsWith('/status')) {
        data = { settings: { auto_ingest: true }, dry_run: true, last_scan: { finished_at: '2026-12-21T08:00:00.123456789Z' } };
      } else if (url.includes('/records?')) {
        data = { items: [
          { title: 'Older episode', channel: 'Fixture', status: 'matched', created_at: 1766304000 },
          { title: 'New episode', channel: 'Fixture', status: 'transfer_failed', dedupe_key: key, updated_at: '2026-12-21T08:00:00Z' },
        ] };
      } else if (url.endsWith('/retry')) {
        data = { record: { status: 'transferred' } };
      }
      return { ok: true, json: async () => data };
    },
  };
  ctx.window = ctx;
  vm.runInNewContext(fromJS('plugin-panels/tg_channel_monitor.js'), ctx);
  await ctx.tgmReload(true);
  assert.match(status.innerHTML, /dry-run 模式/);
  assert.doesNotMatch(lastScan.textContent, /Invalid Date|—/);
  assert.ok(body.innerHTML.indexOf('New episode') < body.innerHTML.indexOf('Older episode'));
  assert.match(body.innerHTML, /data-record-key="Fixture:2&quot;;\/&lt;&gt; &amp;"/);
  assert.match(body.innerHTML, /onclick="tgmRetry\(this\.dataset\.recordKey\)"/);
  await ctx.tgmRetry(key);
  assert.ok(paths.includes('/api/plugins/tg_channel_monitor/records/' + encodeURIComponent(key) + '/retry'));

  const loader = fromJS('plugin-center.js');
  const template = fs.readFileSync(path.join(__dirname, '../templates/plugins.html'), 'utf8');
  assert.match(loader, /PLUGIN_ASSET_VERSION[^\n]+fbz0270/);
  assert.match(template, /plugin-center\.js\?v=[^\n]+fbz0270/);
});
