const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const ROOT = path.join(__dirname, '..');

function read(rel) {
  return fs.readFileSync(path.join(ROOT, rel), 'utf8');
}

test('Subscriptions poster wall fullscreen responsive breakpoints, ultrawide cap, cache-busting, and zero backdrop-filter', () => {
  const css = read('static/css/subscriptions.css');
  const tpl = read('templates/subscriptions.html');

  // 1. Cache-busting version bumped to bento-v12
  assert.match(tpl, /subscriptions\.css\?v=\{\{\s*asset_version\s*\}\}-bento-v12/);
  assert.match(tpl, /subscriptions\.js\?v=\{\{\s*asset_version\s*\}\}-bento-v12/);

  // 2. Container-query shell remains intact and .sc-page never sets container-type
  assert.match(css, /\.sc-poster-wall-shell\s*\{[^}]*container-type\s*:\s*inline-size;[^}]*container-name\s*:\s*sc-wall;/);
  assert.doesNotMatch(css, /\.sc-page\s*\{[^}]*container-type/);

  // 3. Ultrawide max-width cap prevents giant posters on 3440px / 4K displays
  assert.match(css, /\.sc-page\s*\{[^}]*max-width\s*:\s*2440px;/);
  assert.match(css, /\.sc-page\.ra-page-shell\s*\{[^}]*max-width\s*:\s*2440px;/);

  // 4. Breakpoints: [2, 3, 4, 6, 9, 12] all divide pageSize 36 evenly; 9-col at 1200px and 12-col at 1620px
  const wallStart = css.indexOf('.sc-poster-wall {');
  const wallEnd = css.indexOf('.sc-poster-empty {');
  assert.ok(wallStart !== -1 && wallEnd > wallStart, 'expected .sc-poster-wall block');
  const wallBlock = css.slice(wallStart, wallEnd);

  const colMatches = [...wallBlock.matchAll(/grid-template-columns\s*:\s*repeat\((\d+),\s*minmax\(0,\s*1fr\)\)/g)];
  const cols = colMatches.map(m => Number(m[1]));
  assert.deepEqual(cols, [2, 3, 4, 6, 9, 12]);
  for (const n of cols) {
    assert.equal(36 % n, 0, `column count ${n} must divide 36 evenly`);
  }
  assert.match(wallBlock, /@container\s+sc-wall\s*\(min-width:\s*1200px\)[\s\S]*?repeat\(9,\s*minmax\(0,\s*1fr\)\)[\s\S]*?gap\s*:\s*10px;/);
  assert.match(wallBlock, /@container\s+sc-wall\s*\(min-width:\s*1380px\)[\s\S]*?gap\s*:\s*12px;/);
  assert.match(wallBlock, /@container\s+sc-wall\s*\(min-width:\s*1620px\)[\s\S]*?repeat\(12,\s*minmax\(0,\s*1fr\)\)[\s\S]*?gap\s*:\s*10px;/);
  assert.match(wallBlock, /@container\s+sc-wall\s*\(min-width:\s*1960px\)[\s\S]*?gap\s*:\s*12px;/);
  assert.doesNotMatch(
    wallBlock,
    /\.sc-poster-wash-actions\b/,
    'compact .sc-poster-wash-actions overrides must not be placed before base .sc-poster-wash-* rules'
  );

  // 4b. Cascade order: compact @container overrides for narrow 9-col and 12-col cards must appear after base and mobile wash rules
  const washActionsIdx = css.indexOf('.sc-poster-wash-actions {');
  const washBtnIdx = css.indexOf('.sc-poster-wash-btn {');
  const washPrimaryIdx = css.indexOf('.sc-poster-wash-btn--primary {');
  const washDoneIdx = css.indexOf('.sc-poster-wash-btn--done {');
  assert.ok(washActionsIdx !== -1, 'expected base .sc-poster-wash-actions rule');
  assert.ok(washBtnIdx > washActionsIdx, 'expected base .sc-poster-wash-btn rule');
  assert.ok(washPrimaryIdx > washBtnIdx, 'expected base .sc-poster-wash-btn--primary rule');
  assert.ok(washDoneIdx > washPrimaryIdx, 'expected base .sc-poster-wash-btn--done rule');

  const mobileWashMatch = css
    .slice(washDoneIdx)
    .match(/@media\s*\(max-width:\s*640px\)\s*\{(?:[^{}]|\{[^{}]*\})*\}/);
  assert.ok(mobileWashMatch, 'expected mobile @media (max-width: 640px) block after base wash rules');
  assert.match(mobileWashMatch[0], /\.sc-poster-wash-actions\s*\{/, 'expected .sc-poster-wash-actions inside mobile @media (max-width: 640px)');
  const mobileWashDoneOffset = mobileWashMatch[0].indexOf('.sc-poster-wash-btn--done');
  assert.ok(mobileWashDoneOffset !== -1, 'expected .sc-poster-wash-btn--done inside mobile @media (max-width: 640px)');
  const mobileWashDoneIdx = washDoneIdx + mobileWashMatch.index + mobileWashDoneOffset;

  const compactRanges = [
    {
      label: '9-col narrow (1200px..1599.98px)',
      re: /@container\s+sc-wall\s*\(min-width:\s*1200px\)\s*and\s*\(max-width:\s*1599\.98px\)\s*\{(?:[^{}]|\{[^{}]*\})*\}/,
    },
    {
      label: '12-col narrow (1620px..2135.98px)',
      re: /@container\s+sc-wall\s*\(min-width:\s*1620px\)\s*and\s*\(max-width:\s*2135\.98px\)\s*\{(?:[^{}]|\{[^{}]*\})*\}/,
    },
  ];
  for (const { label, re } of compactRanges) {
    const match = css.match(re);
    assert.ok(match, `expected compact wash-action @container block for ${label}`);
    assert.match(match[0], /\.sc-poster-wash-actions\s*\{/, `expected .sc-poster-wash-actions in ${label}`);
    assert.match(match[0], /\.sc-poster-wash-btn\s*\{/, `expected .sc-poster-wash-btn in ${label}`);
    assert.match(match[0], /\.sc-poster-wash-btn--done\s+i\s*\{/, `expected .sc-poster-wash-btn--done i in ${label}`);
    assert.ok(
      match.index > washDoneIdx,
      `compact block for ${label} must appear after base .sc-poster-wash-btn--done rule`
    );
    assert.ok(
      match.index > mobileWashDoneIdx,
      `compact block for ${label} must appear after mobile @media (max-width: 640px) .sc-poster-wash-btn--done rule`
    );
  }

  // 5. Zero active backdrop-filter in subscriptions.css
  const bfMatches = [...css.matchAll(/backdrop-filter\s*:\s*([^;]+);/gi)];
  for (const m of bfMatches) {
    assert.equal(m[1].trim().toLowerCase(), 'none', `unexpected active backdrop-filter: ${m[0]}`);
  }
});

test('Request portal poster grids replace uncompiled lg:grid-cols-7 with self-contained .request-poster-grid', () => {
  const reqHtml = read('templates/request.html');
  const exploreHtml = read('templates/request/tab_explore.html');
  const searchHtml = read('templates/request/tab_search.html');
  const reqCss = read('static/css/request.css');

  // 1. Cache-busting version bumped to poster-grid-v540
  assert.match(reqHtml, /request\.css\?v=\{\{\s*asset_version\s*\}\}-poster-grid-v540/);

  // 2. No remaining uncompiled lg:grid-cols-7 in explore or search templates
  assert.doesNotMatch(exploreHtml, /\blg:grid-cols-7\b/, 'tab_explore.html must not rely on uncompiled lg:grid-cols-7');
  assert.doesNotMatch(searchHtml, /\blg:grid-cols-7\b/, 'tab_search.html must not rely on uncompiled lg:grid-cols-7');

  // 3. All 4 explore sections + search results use .request-poster-grid
  const exploreMatches = exploreHtml.match(/\brequest-poster-grid\b/g) || [];
  assert.equal(exploreMatches.length, 4, 'expected 4 .request-poster-grid containers in tab_explore.html');
  const searchMatches = searchHtml.match(/\brequest-poster-grid\b/g) || [];
  assert.equal(searchMatches.length, 1, 'expected 1 .request-poster-grid container in tab_search.html');

  // 4. .request-poster-grid defines 3 / 4 / 5 / 7 responsive columns in request.css
  const gridStart = reqCss.indexOf('.request-poster-grid {');
  const gridEnd = reqCss.indexOf('.poster-card {');
  assert.ok(gridStart !== -1 && gridEnd > gridStart, 'expected .request-poster-grid block before .poster-card');
  const gridBlock = reqCss.slice(gridStart, gridEnd);
  const colMatches = [...gridBlock.matchAll(/grid-template-columns\s*:\s*repeat\((\d+),\s*minmax\(0,\s*1fr\)\)/g)];
  assert.deepEqual(colMatches.map(m => Number(m[1])), [3, 4, 5, 7]);
  assert.match(gridBlock, /@media\s*\(min-width:\s*640px\)/);
  assert.match(gridBlock, /@media\s*\(min-width:\s*768px\)/);
  assert.match(gridBlock, /@media\s*\(min-width:\s*1024px\)/);
});
