'use strict';

const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const ROOT = path.resolve(__dirname, '..');
const gapsHtml = fs.readFileSync(path.join(ROOT, 'templates/gaps.html'), 'utf8');
const gapsCss = fs.readFileSync(path.join(ROOT, 'static/css/gaps-bento.css'), 'utf8');

function extractGapManager() {
  const scriptMatches = [...gapsHtml.matchAll(/<script[^>]*>([\s\S]*?)<\/script>/gi)];
  const inline = scriptMatches.map(m => m[1]).find(s => s.includes("Alpine.data('gapManager'"));
  assert.ok(inline, 'gaps.html must contain gapManager inline script');

  let factory;
  const ctx = {
    console,
    ColorThief: function ColorThief() { return { getColor: () => [0, 0, 0] }; },
    document: {
      addEventListener(name, fn) {
        if (name === 'alpine:init') fn();
      },
      documentElement: { classList: { contains: () => false } },
      querySelector: () => null,
      getElementById: () => null,
    },
    window: {
      location: { origin: 'http://mediahub.local' },
      officialGapGroups: () => ({}),
      gapsQuickImport: () => ({}),
      EmbyLinks: { base: '', item: () => '#', openPath: () => '#' },
    },
    Alpine: {
      data(name, fn) {
        if (name === 'gapManager') factory = fn;
      },
    },
    localStorage: { getItem: () => null, setItem: () => {} },
    fetch: async () => ({ ok: true, json: async () => ({ status: 'success', data: {} }) }),
    setTimeout,
    clearTimeout,
    setInterval,
    clearInterval,
    URL,
    Date,
    Number,
    String,
    Array,
    Object,
    Boolean,
    Math,
    JSON,
    Map,
    Set,
  };
  vm.createContext(ctx);
  vm.runInContext(inline, ctx);
  assert.equal(typeof factory, 'function', 'gapManager factory must be registered');
  return factory();
}

test('gaps auto-fill modal wires ended_only, pt_fallback_enabled, and max_pt_push_per_run controls', () => {
  assert.match(gapsHtml, /x-model="workerConfig\.ended_only"[^>]*>仅补齐已完结剧集/);
  assert.match(gapsHtml, /x-model="workerConfig\.pt_fallback_enabled"[^>]*>网盘\/磁力无源时启用 PT 兜底/);
  assert.match(gapsHtml, /key:\s*'max_pt_push_per_run',\s*label:\s*'单轮 PT 推送上限',\s*min:\s*0,\s*max:\s*50/);
  assert.match(gapsHtml, /autoFillProviderMeta\(job\.provider\)/);
  assert.match(gapsHtml, /await this\.loadAutoFillJobs\(\);/);
});

test('autoFillPanelSubtitle dynamically renders all four ended_only and pt_fallback combinations', () => {
  const vmObj = extractGapManager();
  vmObj.autoFillEnabled = true;
  vmObj.autoFillGapSource = 'fbz_native';
  vmObj.autoFillCache = { available: true, complete: true };
  vmObj.autoFillPanel = { open: true, loading: false, filter: 'all', query: '' };
  vmObj.autoFillRun = { is_running: false };

  vmObj.workerConfig = { ended_only: true, pt_fallback_enabled: true, max_pt_push_per_run: 5 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 仅已完结 · 网盘/磁力优先 -> PT 兜底 · FBZ 原生缺集',
  );

  vmObj.workerConfig = { ended_only: false, pt_fallback_enabled: true, max_pt_push_per_run: 5 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 全部剧集 · 网盘/磁力优先 -> PT 兜底 · FBZ 原生缺集',
  );

  vmObj.workerConfig = { ended_only: true, pt_fallback_enabled: false, max_pt_push_per_run: 0 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 仅已完结 · 全网盘/磁力优先 · FBZ 原生缺集',
  );

  vmObj.workerConfig = { ended_only: false, pt_fallback_enabled: false, max_pt_push_per_run: 0 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 全部剧集 · 全网盘/磁力优先 · FBZ 原生缺集',
  );
});

test('saveWorkerConfig reloads auto-fill jobs so top badge stays synced with ended_only', async () => {
  const vmObj = extractGapManager();
  const calls = [];
  vmObj.workerConfig = {
    enabled: true,
    ended_only: false,
    pt_fallback_enabled: true,
    max_pt_push_per_run: 3,
    interval_minutes: 30,
    max_series_per_run: 10,
    waiting_cooldown_hours: 6,
    airing_backoff_hours: 12,
    ended_backoff_hours: 72,
    max_retries: 2,
    notify_enabled: true,
  };
  vmObj.workerRequest = async (endpoint, payload) => {
    calls.push({ endpoint, payload });
    if (endpoint === 'config') return { ...payload };
    return { config: { ...vmObj.workerConfig }, running: false, history: [] };
  };
  vmObj.loadAutoFillJobs = async () => {
    calls.push({ endpoint: 'jobs' });
    vmObj.autoFillJobs = [
      { series_id: 's1', view_state: 'current', enabled: true },
      { series_id: 's2', view_state: 'current', enabled: true },
    ];
    vmObj.autoFillOngoingSkipped = 0;
  };

  await vmObj.saveWorkerConfig();
  assert.deepEqual(
    calls.map(c => c.endpoint),
    ['config', 'status', 'jobs'],
  );
  assert.equal(vmObj.autoFillActiveCount(), 2);
});

test('provider badges, run summaries, and footer summary display PT, Mikan, other cloud, and ongoing skipped', () => {
  const vmObj = extractGapManager();
  assert.equal(vmObj.autoFillProviderMeta('hdhive').label, '影巢');
  assert.equal(vmObj.autoFillProviderMeta('aiying').label, '爱影');
  assert.equal(vmObj.autoFillProviderMeta('tg').label, 'TG');
  assert.equal(vmObj.autoFillProviderMeta('tg_monitor').label, 'TG');
  assert.equal(vmObj.autoFillProviderMeta('hhkan').label, '好好看');
  assert.equal(vmObj.autoFillProviderMeta('mikan').label, '蜜柑');
  assert.equal(vmObj.autoFillProviderMeta('pt').label, 'PT');
  assert.equal(vmObj.autoFillProviderMeta('dian115').label, '其他网盘');

  const drySummary = vmObj.workerRunSummary({
    dry_run: true,
    series: 2,
    eligible: 4,
    mikan: 1,
    pt: 2,
    ongoing_skipped: 3,
  });
  assert.match(drySummary, /蜜柑 1 次/);
  assert.match(drySummary, /PT 2 次/);
  assert.match(drySummary, /跳过连载 3 部/);

  const realSummary = vmObj.workerRunSummary({
    dry_run: false,
    series: 3,
    hdhive: 1,
    aiying: 0,
    tg: 0,
    hhkan: 0,
    mikan: 1,
    other_sources: 2,
    pt: 1,
    ongoing_skipped: 4,
    waiting_library: 5,
    no_resource: 0,
    manual_required: 0,
  });
  assert.match(realSummary, /影巢 1 次/);
  assert.match(realSummary, /蜜柑 1 次/);
  assert.match(realSummary, /其他网盘 2 次/);
  assert.match(realSummary, /PT 1 次/);
  assert.match(realSummary, /跳过连载 4 部/);

  const noSkipSummary = vmObj.workerRunSummary({
    dry_run: false,
    series: 1,
    hdhive: 0,
    aiying: 0,
    tg: 0,
    hhkan: 0,
    pt: 0,
    ongoing_skipped: 0,
    waiting_library: 0,
    no_resource: 1,
    manual_required: 0,
  });
  assert.doesNotMatch(noSkipSummary, /跳过连载/);

  vmObj.autoFillJobs = [{ series_id: 'e1', view_state: 'current', enabled: true, status: 'waiting' }];
  vmObj.autoFillOngoingSkipped = 2;
  assert.match(vmObj.autoFillPanelSummary(), /跳过连载 2 部/);
});

test('gaps-bento.css and gaps.html have zero active backdrop-filter and no emoji in gaps-bento.css', () => {
  const checkNoActiveBackdrop = (text, label) => {
    const matches = [...text.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;"'\n}]+)/gi)];
    for (const m of matches) {
      assert.equal(m[1].trim().toLowerCase(), 'none', `active backdrop-filter in ${label}: ${m[0]}`);
    }
  };
  checkNoActiveBackdrop(gapsCss, 'gaps-bento.css');
  checkNoActiveBackdrop(gapsHtml, 'gaps.html');
  const emojiRe = /[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/u;
  assert.equal(emojiRe.test(gapsCss), false, 'gaps-bento.css must contain zero emojis');
});
