const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

test('Standalone /gaps navigation restored across layout, mobile nav, and dashboard', () => {
  const layout = fs.readFileSync(path.join(__dirname, '../templates/layout.html'), 'utf8');
  const mobileNav = fs.readFileSync(path.join(__dirname, '../static/js/layout-mobile-nav.js'), 'utf8');
  const indexHtml = fs.readFileSync(path.join(__dirname, '../templates/index.html'), 'utf8');
  const detailsJs = fs.readFileSync(path.join(__dirname, '../static/js/dashboard/details.js'), 'utf8');

  assert.match(layout, /'gaps': 'a\[href="\/gaps"\]'/);
  assert.match(layout, /href="\/gaps"[^>]*active_page == 'gaps'/);
  assert.match(layout, /<a href="\/gaps"[^>]*>[\s\S]*缺失管理/);
  assert.doesNotMatch(layout, /href="\/subscriptions\?tab=gaps"/);
  assert.doesNotMatch(layout, /nav_permission_class_any\('subscriptions',\s*'gaps'\)/);
  assert.doesNotMatch(layout, /p === 'gaps'[\s\S]{0,80}effectivePermissions\.push\('subscriptions'\)/);

  assert.match(mobileNav, /gaps:\{i:'fa-puzzle-piece',t:'缺失',u:'\/gaps'\}/);
  assert.doesNotMatch(mobileNav, /\/subscriptions\?tab=gaps/);

  assert.match(indexHtml, /id="subs-gap-pill" href="\/gaps"/);
  assert.doesNotMatch(indexHtml, /\/subscriptions\?tab=gaps/);
  assert.doesNotMatch(detailsJs, /\/subscriptions\?tab=gaps/);
  assert.match(detailsJs, /\['\/gaps', 'fa-puzzle-piece', '缺失管理'\]/);

  // Verify safeNotificationUrl rewrites /subscriptions?tab=gaps -> /gaps while blocking open redirects.
  const fnMatch = layout.match(/function safeNotificationUrl\(value\) \{[\s\S]*?\n        \}/);
  assert.ok(fnMatch, 'safeNotificationUrl must exist in layout.html');
  const ctx = {
    URL,
    window: { location: { origin: 'https://hub.example.com' } },
  };
  vm.runInNewContext(fnMatch[0], ctx);
  assert.equal(ctx.safeNotificationUrl('/subscriptions?tab=gaps&search=Demo&legacy=1'), '/gaps?search=Demo');
  assert.equal(ctx.safeNotificationUrl('/subscriptions?tab=gaps'), '/gaps');
  assert.equal(ctx.safeNotificationUrl('/subscriptions?tab=requests&status=0'), '/requests_admin?status=0');
  assert.equal(ctx.safeNotificationUrl('/gaps?search=Demo'), '/gaps?search=Demo');
  assert.equal(ctx.safeNotificationUrl('//evil.example/gaps'), '');
  assert.equal(ctx.safeNotificationUrl('https://evil.example/gaps'), '');
});

test('gaps.html and gaps-bento.css enforce FBZ data source switcher and zero active backdrop-filter', () => {
  const gapsHtml = fs.readFileSync(path.join(__dirname, '../templates/gaps.html'), 'utf8');
  const quickImportModal = fs.readFileSync(path.join(__dirname, '../templates/gaps_quick_import_modal.html'), 'utf8');
  const gapsCss = fs.readFileSync(path.join(__dirname, '../static/css/gaps-bento.css'), 'utf8');

  assert.match(gapsHtml, /id="gaps-source-badge"/);
  assert.match(gapsHtml, /id="gaps-source-btn-fbz"/);
  assert.match(gapsHtml, /id="gaps-source-btn-self"/);
  assert.match(gapsHtml, /switchGapDataSource\('fbz_native'\)/);
  assert.match(gapsHtml, /switchGapDataSource\('self_scan'\)/);
  assert.match(gapsHtml, /refreshGapCache\(\)/);

  // Zero active backdrop-filter / backdrop-blur across gaps template & CSS.
  assert.doesNotMatch(gapsHtml, /\bbackdrop-blur(?:-sm|-md|-lg|-xl|-2xl|-3xl)?\b/);
  assert.doesNotMatch(quickImportModal, /\bbackdrop-blur(?:-sm|-md|-lg|-xl|-2xl|-3xl)?\b/);
  const backdropDecls = [...gapsCss.matchAll(/(?:-webkit-)?backdrop-filter\s*:\s*([^;]+);/g)]
    .map(m => m[1].trim())
    .filter(v => v.toLowerCase() !== 'none');
  assert.deepEqual(backdropDecls, [], `expected zero active backdrop-filter in gaps-bento.css, found: ${backdropDecls.join(', ')}`);
});
