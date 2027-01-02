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
    '默认补齐已启用 · 仅已完结 · 网盘/磁力优先 → PT 兜底 · FBZ 原生缺集',
  );
  assert.equal(vmObj.workerPolicyTag(), '仅已完结 · 网盘/磁力优先 → PT 兜底');

  vmObj.workerConfig = { ended_only: false, pt_fallback_enabled: true, max_pt_push_per_run: 5 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 全部剧集 · 网盘/磁力优先 → PT 兜底 · FBZ 原生缺集',
  );
  assert.equal(vmObj.workerPolicyTag(), '全部剧集 · 网盘/磁力优先 → PT 兜底');

  vmObj.workerConfig = { ended_only: true, pt_fallback_enabled: false, max_pt_push_per_run: 0 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 仅已完结 · 全网盘/磁力优先 · FBZ 原生缺集',
  );
  assert.equal(vmObj.workerPolicyTag(), '仅已完结 · 网盘/磁力优先');

  vmObj.workerConfig = { ended_only: false, pt_fallback_enabled: false, max_pt_push_per_run: 0 };
  assert.equal(
    vmObj.autoFillPanelSubtitle(),
    '默认补齐已启用 · 全部剧集 · 全网盘/磁力优先 · FBZ 原生缺集',
  );
  assert.equal(vmObj.workerPolicyTag(), '全部剧集 · 网盘/磁力优先');

  for (const cfg of [
    { ended_only: true, pt_fallback_enabled: true },
    { ended_only: false, pt_fallback_enabled: true },
    { ended_only: true, pt_fallback_enabled: false },
    { ended_only: false, pt_fallback_enabled: false },
  ]) {
    vmObj.workerConfig = cfg;
    assert.doesNotMatch(vmObj.autoFillPanelSubtitle(), /影巢优先|爱影/);
  }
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

function extractAutoFillModalHtml() {
  const start = gapsHtml.indexOf('<!-- 自动补季/集面板 -->');
  const end = gapsHtml.indexOf('<!-- 悬浮批量操作栏');
  assert.ok(start >= 0 && end > start, 'gaps.html must contain bounded auto-fill modal markup');
  return gapsHtml.slice(start, end);
}

test('auto-fill modal removes dry-run UI and runWorker always triggers real run', async () => {
  const modalHtml = extractAutoFillModalHtml();
  assert.doesNotMatch(modalHtml, /模拟预演/);
  assert.doesNotMatch(modalHtml, /Dry-Run/i);
  assert.doesNotMatch(modalHtml, /gap-worker-dry-run/);
  assert.doesNotMatch(modalHtml, /workerPreview/);
  assert.doesNotMatch(modalHtml, /runWorker\(\s*true\s*\)/);
  assert.doesNotMatch(gapsCss, /\.gap-worker-dry-run\b/);
  assert.match(modalHtml, /@click="runWorker\(\)"/);
  assert.match(modalHtml, /立即执行一轮/);

  const vmObj = extractGapManager();
  assert.equal('workerPreview' in vmObj, false, 'workerPreview state must be removed');
  const calls = [];
  vmObj.workerRequest = async (endpoint, payload) => {
    calls.push({ endpoint, payload });
    if (endpoint === 'run') return { running: true };
    return { config: { enabled: true }, running: true, history: [] };
  };
  vmObj.loadAutoFillJobs = async () => {
    calls.push({ endpoint: 'jobs' });
  };
  await vmObj.runWorker();
  assert.deepEqual(JSON.parse(JSON.stringify(calls)), [
    { endpoint: 'run', payload: { dry_run: false } },
    { endpoint: 'status' },
    { endpoint: 'jobs' },
  ]);
});

test('episode summary compresses ranges, deduplicates card display, and hides empty search placeholder', () => {
  const modalHtml = extractAutoFillModalHtml();
  assert.match(modalHtml, /:title="autoFillEpisodeSummary\(job\.episodes\)\.fullText"/);
  assert.doesNotMatch(modalHtml, /autoFillJobMeta\(job\)/);
  assert.doesNotMatch(modalHtml, /缺失 E/);
  assert.doesNotMatch(modalHtml, /尚无搜索记录/);
  assert.match(modalHtml, /x-show="autoFillJobActivitySummary\(job\)"/);

  const vmObj = extractGapManager();
  assert.deepEqual(JSON.parse(JSON.stringify(vmObj.autoFillEpisodeSummary([1, 2, 3, 4, 5, 6, 7, 8]))), {
    count: 8,
    countLabel: '缺 8 集',
    rangeText: 'E1–E8',
    fullText: 'E1, E2, E3, E4, E5, E6, E7, E8',
  });
  assert.deepEqual(JSON.parse(JSON.stringify(vmObj.autoFillEpisodeSummary([3]))), {
    count: 1,
    countLabel: '缺 1 集',
    rangeText: 'E3',
    fullText: 'E3',
  });
  assert.deepEqual(JSON.parse(JSON.stringify(vmObj.autoFillEpisodeSummary([10, 2, 5, 6, 1, 7, 5]))), {
    count: 6,
    countLabel: '缺 6 集',
    rangeText: 'E1–E2, E5–E7, E10',
    fullText: 'E1, E2, E5, E6, E7, E10',
  });
  assert.deepEqual(JSON.parse(JSON.stringify(vmObj.autoFillEpisodeSummary([1, 3, 5, 7, 9, 11, 13]))), {
    count: 7,
    countLabel: '缺 7 集',
    rangeText: 'E1, E3, E5, E7 +3',
    fullText: 'E1, E3, E5, E7, E9, E11, E13',
  });

  // Untouched unsearched job produces no activity line
  assert.equal(vmObj.autoFillJobActivitySummary({ registered: false, status: 'waiting', episodes: [1, 2] }), '');
  // Jobs with real activity produce compact summaries
  const msgSummary = vmObj.autoFillJobActivitySummary({
    last_message: '无匹配资源',
    attempts: 2,
    last_run_at: '2027-01-02T07:30:00Z',
    cooldown_until: 1798878600,
  });
  assert.match(msgSummary, /无匹配资源/);
  assert.match(msgSummary, /尝试 2 次/);
  assert.match(msgSummary, /最近 \d{4}-\d{2}-\d{2} \d{2}:\d{2}/);
  assert.match(msgSummary, /冷却至 \d{4}-\d{2}-\d{2} \d{2}:\d{2}/);
});

test('pause button uses neutral tonal styling and resume button uses soft accent emphasis', () => {
  const modalHtml = extractAutoFillModalHtml();
  assert.match(modalHtml, /job\.enabled \? '暂停' : '恢复'/);
  assert.doesNotMatch(modalHtml, /job\.enabled \? '暂停' : '启用'/);

  const vmObj = extractGapManager();
  assert.equal(vmObj.autoFillToggleButtonClass({ view_state: 'current', enabled: true }), 'gap-af-toggle-btn--pause');
  assert.equal(vmObj.autoFillToggleButtonClass({ view_state: 'current', enabled: false }), 'gap-af-toggle-btn--resume');
  assert.equal(vmObj.autoFillToggleButtonClass({ view_state: 'history', enabled: true }), 'gap-af-toggle-btn--disabled');

  const pauseRule = gapsCss.match(/\.gap-af-toggle-btn--pause\s*\{([^}]*)\}/);
  assert.ok(pauseRule, '.gap-af-toggle-btn--pause rule must exist in gaps-bento.css');
  assert.doesNotMatch(pauseRule[1], /#10b981|#059669|#047857|16,\s*185,\s*129|emerald/i);

  const resumeRule = gapsCss.match(/\.gap-af-toggle-btn--resume\s*\{([^}]*)\}/);
  assert.ok(resumeRule, '.gap-af-toggle-btn--resume rule must exist in gaps-bento.css');
  assert.match(resumeRule[1], /16,\s*185,\s*129|#047857/i);
});

test('all auto-fill modal gap-* CSS classes exist in gaps-bento.css with zero active backdrop-filter and zero emoji', () => {
  const modalHtml = extractAutoFillModalHtml();
  const referenced = new Set();
  for (const m of modalHtml.matchAll(/\bgap-[a-z0-9_-]+\b/g)) {
    referenced.add(m[0]);
  }
  const helperNames = ['autoFillStatusMeta', 'autoFillProviderMeta', 'workerStatusPill', 'autoFillToggleButtonClass', 'autoFillAccessBadge'];
  for (const name of helperNames) {
    const fnMatch = gapsHtml.match(new RegExp(`\\b${name}\\([^)]*\\)\\s*\\{[\\s\\S]*?\\n        \\},`));
    assert.ok(fnMatch, `helper ${name} must exist in gaps.html`);
    for (const m of fnMatch[0].matchAll(/\bgap-[a-z0-9_-]+\b/g)) {
      referenced.add(m[0]);
    }
  }
  const missing = [...referenced].filter(cls => !new RegExp(`\\.${cls}(?![a-z0-9_-])`).test(gapsCss));
  assert.deepEqual(missing, [], `CSS MISSING classes in gaps-bento.css: ${missing.join(', ')}`);

  const checkNoActiveBackdrop = (text, label) => {
    const matches = [...text.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;"'\n}]+)/gi)];
    for (const m of matches) {
      assert.equal(m[1].trim().toLowerCase(), 'none', `active backdrop-filter in ${label}: ${m[0]}`);
    }
  };
  checkNoActiveBackdrop(gapsCss, 'gaps-bento.css');
  checkNoActiveBackdrop(gapsHtml, 'gaps.html');
  assert.doesNotMatch(modalHtml, /\bbackdrop-blur(?:-sm|-md|-lg|-xl|-2xl|-3xl)?\b/);

  const emojiRe = /[\u{1F300}-\u{1FAFF}\u{2600}-\u{27BF}]/u;
  assert.equal(emojiRe.test(gapsCss), false, 'gaps-bento.css must contain zero emojis');
  assert.equal(emojiRe.test(modalHtml), false, 'auto-fill modal HTML must contain zero emojis');
});

test('workerStatusPill reflects running, active, paused, and idle states', () => {
  const vmObj = extractGapManager();
  vmObj.autoFillCache = { available: true, complete: true };
  vmObj.autoFillJobs = [{ series_id: 's1', view_state: 'current', enabled: true }];

  vmObj.workerStatus = { running: true, config: { enabled: true } };
  assert.equal(vmObj.workerStatusPill().label, '巡检中');

  vmObj.workerStatus = { running: false, config: { enabled: true } };
  assert.equal(vmObj.workerStatusPill().label, '自动补齐运行中');

  vmObj.workerStatus = { running: false, config: { enabled: false } };
  assert.equal(vmObj.workerStatusPill().label, '已暂停');

  vmObj.workerStatus = { running: false, config: null };
  assert.equal(vmObj.workerStatusPill().label, '状态待确认');

  vmObj.autoFillJobs = [];
  vmObj.workerStatus = { running: false, config: { enabled: true } };
  assert.equal(vmObj.workerStatusPill().label, '无启用剧集');
});
