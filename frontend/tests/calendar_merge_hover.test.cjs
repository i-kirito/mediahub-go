const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const CALENDAR_HTML_PATH = path.join(__dirname, '../templates/calendar.html');
const TAILWIND_CSS_PATH = path.join(__dirname, '../static/css/tailwind.min.css');

function loadCalendarTemplate() {
  return fs.readFileSync(CALENDAR_HTML_PATH, 'utf8');
}

function extractInlineScript(html) {
  const match = html.match(/<script\b[^>]*>([\s\S]*?)<\/script>/i);
  assert.ok(match, 'calendar.html must contain an inline <script> block');
  return match[1];
}

function extractInlineStyle(html) {
  const match = html.match(/<style\b[^>]*>([\s\S]*?)<\/style>/i);
  assert.ok(match, 'calendar.html must contain an inline <style> block');
  return match[1];
}

function makeClassList(initial = []) {
  const set = new Set(initial);
  return {
    add(...names) {
      for (const n of names) set.add(n);
    },
    remove(...names) {
      for (const n of names) set.delete(n);
    },
    toggle(name, force) {
      if (force === undefined) {
        if (set.has(name)) {
          set.delete(name);
          return false;
        }
        set.add(name);
        return true;
      }
      if (force) set.add(name);
      else set.delete(name);
      return Boolean(force);
    },
    contains(name) {
      return set.has(name);
    },
    toString() {
      return [...set].join(' ');
    },
  };
}

function makeElement(id, extra = {}) {
  const el = {
    id,
    innerHTML: '',
    textContent: '',
    className: '',
    src: '',
    offsetHeight: 0,
    dataset: {},
    classList: makeClassList(),
    ...extra,
  };
  return el;
}

function createCalendarSandbox() {
  const html = loadCalendarTemplate();
  const scriptSrc = extractInlineScript(html);

  const elements = {
    'calendar-server-subtitle': makeElement('calendar-server-subtitle'),
    'calendar-grid': makeElement('calendar-grid'),
    'mobile-day-nav': makeElement('mobile-day-nav'),
    'detail-modal': makeElement('detail-modal', { classList: makeClassList(['hidden', 'opacity-0']) }),
    'modal-container': makeElement('modal-container', { classList: makeClassList(['scale-95']) }),
    'm-title': makeElement('m-title'),
    'm-episode-label': makeElement('m-episode-label'),
    'm-poster': makeElement('m-poster'),
    'm-date-val': makeElement('m-date-val'),
    'm-description': makeElement('m-description'),
    'm-progress-badge': makeElement('m-progress-badge', { classList: makeClassList(['hidden']) }),
    'm-episodes-section': makeElement('m-episodes-section', { classList: makeClassList(['hidden']) }),
    'm-status-badge': makeElement('m-status-badge'),
    'm-actions': makeElement('m-actions'),
  };

  let copiedText = '';
  const openedItems = [];
  const toastCalls = [];

  const sandbox = {
    console,
    setTimeout: () => 0,
    clearTimeout: () => {},
    document: {
      hidden: false,
      addEventListener: () => {},
      getElementById: (id) => elements[id] || null,
      querySelector: () => null,
      querySelectorAll: () => [],
    },
    navigator: {
      clipboard: {
        writeText: async (text) => {
          copiedText = text;
        },
      },
    },
    EmbyLinks: {
      base: 'https://media.example.invalid',
      serverLabel: 'DemoServer',
      openItem: (id, serverId) => openedItems.push({ id, serverId }),
    },
    showToast: (...args) => toastCalls.push(args),
    innerWidth: 1440,
  };
  sandbox.window = sandbox;

  const context = vm.createContext(sandbox);
  vm.runInContext(scriptSrc, context, { filename: 'calendar.html#inline-script' });

  return {
    ctx: context,
    elements,
    getCopiedText: () => copiedText,
    openedItems,
    toastCalls,
  };
}

test('inline script compiles cleanly and scoped CSS defines hover glass, reduced-motion, and all added classes', () => {
  const html = loadCalendarTemplate();
  const scriptSrc = extractInlineScript(html);
  const styleSrc = extractInlineStyle(html);
  const twCss = fs.readFileSync(TAILWIND_CSS_PATH, 'utf8');

  // Verify JS syntax parses cleanly via vm.Script
  assert.doesNotThrow(() => new vm.Script(scriptSrc, { filename: 'calendar.inline.js' }));

  // Verify key scoped CSS rules exist and zero active backdrop-filter remains
  assert.match(styleSrc, /@media\s*\(min-width:\s*768px\)\s*and\s*\(hover:\s*hover\)\s*and\s*\(pointer:\s*fine\)/);
  assert.match(styleSrc, /@media\s*\(prefers-reduced-motion:\s*reduce\)/);
  assert.match(styleSrc, /\.cal-hover-overlay[\s\S]*?pointer-events:\s*none;/);
  assert.match(styleSrc, /\.cal-hover-overlay[\s\S]*?backdrop-filter:\s*none;/);
  assert.match(styleSrc, /\.cal-hover-title[\s\S]*?-webkit-line-clamp:\s*2;/);
  assert.match(styleSrc, /\.cal-hover-desc[\s\S]*?-webkit-line-clamp:\s*3;/);
  assert.match(styleSrc, /\.cal-card:hover\s+\.cal-poster-meta-hide/);

  const activeBackdrop = [...styleSrc.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;!}]+)/gi)]
    .map(m => m[1].trim().toLowerCase())
    .filter(v => v !== 'none');
  assert.deepEqual(activeBackdrop, [], `calendar.html must have zero active backdrop-filter, found: ${activeBackdrop.join(', ')}`);
  assert.doesNotMatch(html, /\bbackdrop-blur\b/, 'calendar.html must not use backdrop-blur utility classes');

  // Verify every Tailwind/custom class in generateCardHtml and buildMergedEpisodesModalHtml exists
  const cardFnStart = html.indexOf('function generateCardHtml');
  const cardFnEnd = html.indexOf('/* ===== 🔥 极度丝滑');
  const modalFnStart = html.indexOf('function buildMergedEpisodesModalHtml');
  const modalFnEnd = html.indexOf('function closeDetails');
  const checkedSrc = html.slice(cardFnStart, cardFnEnd) + '\n' + html.slice(modalFnStart, modalFnEnd);

  const classes = new Set();
  for (const m of checkedSrc.matchAll(/class(?:Name)?\s*=\s*["'`]([^"'`]+)["'`]/g)) {
    const cleaned = m[1].replace(/\$\{[^}]+\}/g, ' ');
    for (const token of cleaned.split(/\s+/)) {
      if (token && !/[?{}$()]/.test(token) && !token.startsWith('fa-')) classes.add(token);
    }
  }
  const missing = [];
  for (const cls of classes) {
    if (cls === 'group' || cls === 'mac-scrollbar') continue;
    const twEsc = cls.replace(/([:/\[\]\.%#,()])/g, '\\$1');
    const inTw = twCss.includes('.' + twEsc);
    const inScoped = styleSrc.includes('.' + cls);
    if (!inTw && !inScoped) missing.push(cls);
  }
  assert.deepEqual(missing, [], `Uncompiled/missing CSS classes found: ${missing.join(', ')}`);
});

test('merges same-day same-show contiguous episodes and updates desktop & mobile column counts', () => {
  const { ctx, elements } = createCalendarSandbox();

  const days = ctx.normalizeCalendarDays([
    {
      date: '2026-12-25',
      weekday_cn: '周五',
      is_today: true,
      items: [
        {
          tmdb_id: '10001',
          series_id: 'emby-10001',
          series_name: 'Demo Show',
          season: 1,
          episode: 20,
          episode_title: '第二十集 破晓',
          status: 'ready',
          air_date: '2026-12-25',
          poster_path: '',
          overview: '分集二十简介',
        },
        {
          tmdb_id: '10002',
          series_id: 'emby-10002',
          series_name: '星海漫游',
          season: 2,
          episode: 5,
          episode_title: '星云航线',
          status: 'upcoming',
          air_date: '2026-12-25',
          poster_path: '/star.jpg',
          series_overview: '星海漫游总览',
        },
        {
          tmdb_id: '10001',
          series_id: 'emby-10001',
          series_name: 'Demo Show',
          season: 1,
          episode: 19,
          episode_title: '第十九集 启程',
          status: 'ready',
          air_date: '2026-12-25',
          poster_path: '/demo.jpg',
          series_overview: '合成测试剧集简介',
        },
      ],
    },
  ]);

  assert.equal(days.length, 1);
  assert.equal(days[0].items.length, 2, 'Two episodes of Demo Show should collapse into 1 card');

  // Preserves first-appearance order: Demo Show first, 星海漫游 second
  assert.equal(days[0].items[0].series_name, 'Demo Show');
  assert.equal(days[0].items[1].series_name, '星海漫游');

  const merged = days[0].items[0];
  assert.deepEqual([...merged.calendar_episodes], [19, 20]);
  assert.equal(merged.total_episodes, 2);
  assert.equal(merged.ready_count, 2);
  assert.equal(merged.status, 'ready');
  assert.equal(merged.poster_path, '/demo.jpg', 'Non-empty poster_path should be preferred');
  assert.equal(merged.series_overview, '合成测试剧集简介');
  assert.equal(merged.merged_episodes.length, 2);
  assert.equal(merged.merged_episodes[0].episode, 19);
  assert.equal(merged.merged_episodes[0].episode_name, '第十九集 启程');
  assert.equal(merged.merged_episodes[1].episode, 20);
  assert.equal(merged.merged_episodes[1].episode_name, '第二十集 破晓');

  assert.equal(ctx.formatCalendarEpisodeLabel(1, merged.calendar_episodes), 'S01E19-E20');
  assert.equal(ctx.formatCalendarEpisodeLabel(23, [19, 20, 21]), 'S23E19-E21');

  // Render full calendar and verify column counts & pills
  ctx.renderCalendar(days);
  const gridHtml = elements['calendar-grid'].innerHTML;

  // Both desktop and mobile headers display deduplicated show count "2 部", not 3
  const countMatches = gridHtml.match(/cal-count-badge[^>]*>2 部</g) || [];
  assert.equal(countMatches.length, 2, 'Desktop and mobile column headers must both show 2 部');
  assert.doesNotMatch(gridHtml, />3 部</);

  // Merged card pill displays "S01E19-E20 · 2集"; single episode card keeps concise "S02E05"
  assert.match(gridHtml, /S01E19-E20 · 2集/);
  assert.match(gridHtml, />S02E05</);
  assert.doesNotMatch(gridHtml, /S02E05 · 1集/);
});

test('formats non-contiguous episodes into exact segments without mislabeling skipped episodes', () => {
  const { ctx } = createCalendarSandbox();

  assert.equal(ctx.formatCalendarEpisodeLabel(1, [19, 21]), 'S01E19, E21');
  assert.notEqual(ctx.formatCalendarEpisodeLabel(1, [19, 21]), 'S01E19-E21');

  assert.equal(ctx.formatCalendarEpisodeLabel(1, [1, 2, 5]), 'S01E01-E02, E05');
  assert.equal(ctx.formatCalendarEpisodeLabel(23, [1, 2, 5, 6]), 'S23E01-E02, E05-E06');
  assert.equal(ctx.formatCalendarEpisodeLabel(23, [1, 3, 5, 7]), 'S23E01, E03 +2');
  assert.equal(ctx.formatCalendarEpisodeLabel(23, [1, 3, 5, 7], { maxSegments: 6 }), 'S23E01, E03, E05, E07');

  const merged = ctx.mergeCalendarDayItems([
    { tmdb_id: '20001', series_name: '测试动画', season: 1, episode: 21, status: 'upcoming' },
    { tmdb_id: '20001', series_name: '测试动画', season: 1, episode: 19, status: 'upcoming' },
  ]);
  assert.equal(merged.length, 1);
  assert.deepEqual([...merged[0].calendar_episodes], [19, 21]);
  assert.equal(merged[0].total_episodes, 2);

  const cardHtml = ctx.generateCardHtml(merged[0], false, 0);
  assert.match(cardHtml, /S01E19, E21 · 2集/);
  assert.doesNotMatch(cardHtml, /S01E19-E21/);
});

test('keeps different shows and different seasons of the same show separate, and supports fallback keys', () => {
  const { ctx } = createCalendarSandbox();

  const merged = ctx.mergeCalendarDayItems([
    { tmdb_id: '30001', series_name: '晨光剧场', season: 1, episode: 5, status: 'ready' },
    { tmdb_id: '30001', series_name: '晨光剧场', season: 2, episode: 1, status: 'upcoming' },
    { tmdb_id: '30002', series_name: '云端物语', season: 1, episode: 5, status: 'today' },
    // Fallback by normalized series_name (trim + case insensitive) when IDs missing
    { series_name: '  Demo   Anime ', season: 3, episode: 1, status: 'today' },
    { series_name: 'demo anime', season: 3, episode: 2, status: 'today', emby_series_id: 'emby-99' },
    // Same show without valid season merges by series key
    { emby_series_id: 'emby-special', series_name: '特别篇合集', season: null, episode: 1, status: 'upcoming' },
    { emby_series_id: 'emby-special', series_name: '特别篇合集', season: '', episode: 2, status: 'upcoming' },
    // Different tmdb_id with identical series_name must stay separate
    { tmdb_id: '30009', series_name: '同名重制剧', season: 1, episode: 1, status: 'upcoming' },
    { tmdb_id: '30010', series_name: '同名重制剧', season: 1, episode: 2, status: 'upcoming' },
  ]);

  assert.equal(merged.length, 7);
  assert.equal(merged[0].season, 1);
  assert.deepEqual([...merged[0].calendar_episodes], [5]);
  assert.equal(merged[1].season, 2);
  assert.deepEqual([...merged[1].calendar_episodes], [1]);
  assert.equal(merged[2].series_name, '云端物语');
  assert.deepEqual([...merged[3].calendar_episodes], [1, 2]);
  assert.equal(merged[3].series_id, 'emby-99');
  assert.deepEqual([...merged[4].calendar_episodes], [1, 2]);
  assert.equal(merged[5].tmdb_id, '30009');
  assert.equal(merged[6].tmdb_id, '30010');
});

test('merges per day independently without bleeding episodes across different days', () => {
  const { ctx } = createCalendarSandbox();

  const days = ctx.normalizeCalendarDays([
    {
      date: '2026-12-24',
      weekday_cn: '周四',
      is_today: false,
      items: [
        { tmdb_id: '40001', series_name: '星海漫游', season: 1, episode: 18, status: 'ready', air_date: '2026-12-24' },
      ],
    },
    {
      date: '2026-12-25',
      weekday_cn: '周五',
      is_today: true,
      items: [
        { tmdb_id: '40001', series_name: '星海漫游', season: 1, episode: 19, status: 'ready', air_date: '2026-12-25' },
        { tmdb_id: '40001', series_name: '星海漫游', season: 1, episode: 20, status: 'missing', air_date: '2026-12-25' },
      ],
    },
  ]);

  assert.equal(days[0].items.length, 1);
  assert.deepEqual([...days[0].items[0].calendar_episodes], [18]);
  assert.equal(days[0].items[0].status, 'ready');

  assert.equal(days[1].items.length, 1);
  assert.deepEqual([...days[1].items[0].calendar_episodes], [19, 20]);
  assert.equal(days[1].items[0].status, 'missing');
  assert.equal(days[1].items[0].ready_count, 1);
  assert.equal(days[1].items[0].total_episodes, 2);
});

test('resolves mixed episode statuses according to strict priority rules', () => {
  const { ctx } = createCalendarSandbox();

  const mergeStatusesFor = (statuses) => {
    const items = statuses.map((status, idx) => ({
      tmdb_id: '50001',
      series_name: '状态测试剧',
      season: 1,
      episode: idx + 1,
      status,
    }));
    return ctx.mergeCalendarDayItems(items)[0];
  };

  // All ready -> ready
  const allReady = mergeStatusesFor(['ready', 'ready']);
  assert.equal(allReady.status, 'ready');
  assert.equal(allReady.ready_count, 2);
  assert.equal(allReady.total_episodes, 2);

  // Ready + missing -> missing with 1/2
  const readyMissing = mergeStatusesFor(['ready', 'missing']);
  assert.equal(readyMissing.status, 'missing');
  assert.equal(readyMissing.ready_count, 1);
  assert.equal(readyMissing.total_episodes, 2);

  // Ready + today -> missing with 1/2
  const readyToday = mergeStatusesFor(['ready', 'today']);
  assert.equal(readyToday.status, 'missing');
  assert.equal(readyToday.ready_count, 1);
  assert.equal(readyToday.total_episodes, 2);

  // Ready + upcoming -> missing with 1/2
  const readyUpcoming = mergeStatusesFor(['ready', 'upcoming']);
  assert.equal(readyUpcoming.status, 'missing');
  assert.equal(readyUpcoming.ready_count, 1);
  assert.equal(readyUpcoming.total_episodes, 2);

  // Missing + upcoming -> missing with 0/2
  const missingUpcoming = mergeStatusesFor(['missing', 'upcoming']);
  assert.equal(missingUpcoming.status, 'missing');
  assert.equal(missingUpcoming.ready_count, 0);
  assert.equal(missingUpcoming.total_episodes, 2);

  // Today > upcoming > unknown
  assert.equal(mergeStatusesFor(['upcoming', 'today', 'unknown']).status, 'today');
  assert.equal(mergeStatusesFor(['unknown', 'upcoming']).status, 'upcoming');
  assert.equal(mergeStatusesFor(['unknown', '']).status, 'unknown');

  // Duplicate same episode number deduplicates without double counting
  const dup = ctx.mergeCalendarDayItems([
    { tmdb_id: '50002', series_name: '重复集测试', season: 1, episode: 3, status: 'upcoming' },
    { tmdb_id: '50002', series_name: '重复集测试', season: 1, episode: 3, status: 'ready', episode_title: '第三集标题' },
  ])[0];
  assert.equal(dup.total_episodes, 1);
  assert.equal(dup.ready_count, 1);
  assert.equal(dup.status, 'ready');
  assert.equal(dup.merged_episodes[0].episode_name, '第三集标题');
});

test('renders accessible hover glass card without native title tooltip and populates merged detail modal', () => {
  const { ctx, elements } = createCalendarSandbox();

  const days = ctx.normalizeCalendarDays([
    {
      date: '2026-12-25',
      weekday_cn: '周五',
      is_today: true,
      items: [
        {
          tmdb_id: '60001',
          series_id: 'emby-60001',
          series_name: '星海漫游：很长很长的完整剧集名称测试',
          season: 2,
          episode: 19,
          episode_title: '前夜',
          status: 'ready',
          air_date: '2026-12-25',
          poster_path: '/cosmos.jpg',
          series_overview: '一段跨越星海的合成测试剧情简介。',
        },
        {
          tmdb_id: '60001',
          series_id: 'emby-60001',
          series_name: '星海漫游：很长很长的完整剧集名称测试',
          season: 2,
          episode: 20,
          episode_title: '黎明',
          status: 'missing',
          air_date: '2026-12-25',
          poster_path: '/cosmos.jpg',
        },
      ],
    },
  ]);

  ctx.renderCalendar(days);
  const cardHtml = elements['calendar-grid'].innerHTML;

  // No ugly browser-native title="" tooltip on card or card heading
  assert.doesNotMatch(cardHtml, /\stitle="/);

  // Full accessibility attributes
  assert.match(cardHtml, /role="button"/);
  assert.match(cardHtml, /tabindex="0"/);
  assert.match(cardHtml, /onkeydown="handleCalendarCardKeydown\(event, 0\)"/);
  assert.match(cardHtml, /aria-label="星海漫游：很长很长的完整剧集名称测试，S02E19-E20，共 2 集，待补货，1\/2 已入库，播出日期 2026-12-25"/);

  // Hover glass overlay structure and content
  assert.match(cardHtml, /class="cal-hover-overlay"/);
  assert.match(cardHtml, /class="cal-hover-title">星海漫游：很长很长的完整剧集名称测试</);
  assert.match(cardHtml, /S02E19-E20 · 更新 2 集/);
  assert.match(cardHtml, /1\/2 已入库/);
  assert.match(cardHtml, /2026-12-25/);
  assert.match(cardHtml, /E19 前夜 · E20 黎明/);
  assert.match(cardHtml, /一段跨越星海的合成测试剧情简介。/);
  assert.match(cardHtml, /点击查看详情 →/);

  // Keyboard Enter triggers showDetailsByIndex
  let prevented = false;
  ctx.handleCalendarCardKeydown({ key: 'Enter', preventDefault: () => { prevented = true; } }, 0);
  assert.equal(prevented, true);

  // Verify #detail-modal populated properly
  assert.equal(elements['m-title'].textContent, '星海漫游：很长很长的完整剧集名称测试');
  assert.equal(elements['m-episode-label'].textContent, 'S02E19-E20');
  assert.equal(elements['m-status-badge'].textContent, '待补货');
  assert.equal(elements['m-progress-badge'].textContent, '1/2 已入库');
  assert.equal(elements['m-date-val'].textContent, '2026.12.25');
  assert.equal(elements['m-episodes-section'].classList.contains('hidden'), false);

  const epModalHtml = elements['m-episodes-section'].innerHTML;
  assert.match(epModalHtml, />E19</);
  assert.match(epModalHtml, />前夜</);
  assert.match(epModalHtml, />已入库</);
  assert.match(epModalHtml, />E20</);
  assert.match(epModalHtml, />黎明</);
  assert.match(epModalHtml, />待补货</);

  // Search targets only missing episode [20] when partially ready
  assert.deepEqual([...ctx.getCalendarSearchEpisodes(days[0].items[0])], [20]);
});

test('strictly escapes XSS payloads across card HTML, aria-label, hover overlay, and detail modal', () => {
  const { ctx, elements } = createCalendarSandbox();

  const xssName = `Demo "<script>alert(1)</script>' & <img src=x onerror=alert(2)>`;
  const xssEpName = `<svg/onload=alert('ep')>"'&`;
  const xssOverview = `<b>bold</b><script>evil()</script>"'`;

  const days = ctx.normalizeCalendarDays([
    {
      date: '2026-12-25',
      weekday_cn: '周五',
      is_today: false,
      items: [
        {
          tmdb_id: '70001',
          series_name: xssName,
          season: 1,
          episode: 1,
          episode_title: xssEpName,
          status: 'ready',
          air_date: '2026-12-25',
          overview: xssOverview,
        },
        {
          tmdb_id: '70001',
          series_name: xssName,
          season: 1,
          episode: 2,
          episode_title: `Episode 2 <script>x</script>`,
          status: 'missing',
          air_date: '2026-12-25',
        },
      ],
    },
  ]);

  ctx.renderCalendar(days);
  const cardHtml = elements['calendar-grid'].innerHTML;
  assert.doesNotMatch(cardHtml, /<script>/i);
  assert.doesNotMatch(cardHtml, /<img src=x/i);
  assert.doesNotMatch(cardHtml, /<svg\/onload/i);
  assert.match(cardHtml, /&lt;script&gt;alert\(1\)&lt;\/script&gt;/);
  assert.match(cardHtml, /&quot;/);
  assert.match(cardHtml, /&#39;/);

  ctx.showDetailsByIndex(0);
  const modalEpHtml = elements['m-episodes-section'].innerHTML;
  assert.doesNotMatch(modalEpHtml, /<script>/i);
  assert.doesNotMatch(modalEpHtml, /<svg\/onload/i);
  assert.match(modalEpHtml, /&lt;svg\/onload=alert\(&#39;ep&#39;\)&gt;&quot;&#39;&amp;/);
});
