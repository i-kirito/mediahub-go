'use strict';

const assert = require('node:assert/strict');
const { execFileSync } = require('node:child_process');
const fs = require('node:fs');
const os = require('node:os');
const path = require('node:path');
const test = require('node:test');
const vm = require('node:vm');

const ABOUT_TEMPLATE_PATH = path.join(__dirname, '../templates/about.html');
const TAILWIND_CSS_PATH = path.join(__dirname, '../static/css/tailwind.min.css');

function extractInlineScripts(html) {
    const scripts = [];
    const re = /<script\b[^>]*>([\s\S]*?)<\/script>/gi;
    let match;
    while ((match = re.exec(html)) !== null) {
        scripts.push(match[1]);
    }
    return scripts;
}

function loadAboutChangelogModule() {
    const html = fs.readFileSync(ABOUT_TEMPLATE_PATH, 'utf8');
    const scripts = extractInlineScripts(html);
    assert.ok(scripts.length >= 1, 'expected at least one inline <script> in about.html');
    const sandbox = {};
    sandbox.window = sandbox;
    sandbox.globalThis = sandbox;
    for (const code of scripts) {
        vm.runInNewContext(code, sandbox, { filename: 'about.html.inline.js' });
    }
    assert.ok(sandbox.AboutChangelog, 'expected AboutChangelog to be exported');
    return sandbox.AboutChangelog;
}

test('about.html inline <script> passes node --check with zero syntax errors and balanced <div> tags', () => {
    const html = fs.readFileSync(ABOUT_TEMPLATE_PATH, 'utf8');
    const scripts = extractInlineScripts(html);
    assert.equal(scripts.length, 1, 'expected exactly 1 inline <script> in about.html');

    const tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'mh-about-check-'));
    try {
        scripts.forEach((scriptBody, idx) => {
            const scriptFile = path.join(tmpDir, `inline-${idx}.js`);
            fs.writeFileSync(scriptFile, scriptBody, 'utf8');
            execFileSync(process.execPath, ['--check', scriptFile], { stdio: 'pipe' });
        });
    } finally {
        fs.rmSync(tmpDir, { recursive: true, force: true });
    }

    // Verify balanced <div> / </div> tags in about.html outside <script> and <style>.
    const stripped = html
        .replace(/<script\b[^>]*>[\s\S]*?<\/script>/gi, '')
        .replace(/<style\b[^>]*>[\s\S]*?<\/style>/gi, '');
    const tags = stripped.match(/<\/?div\b[^>]*>/gi) || [];
    let depth = 0;
    for (const tag of tags) {
        if (/^<\/div/i.test(tag)) {
            depth -= 1;
            assert.ok(depth >= 0, 'orphan closing </div> found in about.html');
        } else {
            depth += 1;
        }
    }
    assert.equal(depth, 0, 'unbalanced <div> tags in about.html');

    // Confirm precompiled Tailwind or inline <style> covers about-cl-scroll max-height.
    assert.match(html, /\.about-cl-scroll\s*\{[^}]*max-height:\s*380px/);
    assert.ok(fs.existsSync(TAILWIND_CSS_PATH), 'expected tailwind.min.css to exist');
});

test('AboutChangelog Markdown formatter strictly neutralizes XSS and attribute injection payloads', () => {
    const cl = loadAboutChangelogModule();

    const maliciousInputs = [
        '<script>alert(1)</script>',
        '<img src=x onerror=alert(1)>',
        '[xss](javascript:alert(1))',
        '[xss](JAVASCRIPT:alert(1))',
        '[xss](data:text/html,<script>alert(1)</script>)',
        '[xss](vbscript:msgbox(1))',
        '[break](https://example.com"onclick="alert(1))',
        "[break](https://example.com'onmouseover='alert(1))",
        '[break](https://example.com/`"onclick="alert(1)`)',
        '**<img src=x onerror=alert(1)>**',
        '`<script>alert(1)</script>`',
    ];

    for (const payload of maliciousInputs) {
        const out = cl.formatInlineMarkdown(payload);
        assert.doesNotMatch(out, /<script\b/i, `executable <script> leaked for: ${payload}`);
        assert.doesNotMatch(out, /<img\b/i, `executable <img> leaked for: ${payload}`);
        assert.doesNotMatch(out, /href\s*=\s*["']\s*(?:javascript|data|vbscript):/i, `unsafe scheme leaked for: ${payload}`);
        assert.doesNotMatch(out, /<a\b[^>]*\bon[a-z]+\s*=/i, `event handler injected on <a> for: ${payload}`);
    }

    assert.equal(
        cl.formatInlineMarkdown('<script>alert(1)</script>'),
        '&lt;script&gt;alert(1)&lt;/script&gt;'
    );
    assert.equal(
        cl.formatInlineMarkdown('<img src=x onerror=alert(1)>'),
        '&lt;img src=x onerror=alert(1)&gt;'
    );
    assert.doesNotMatch(cl.formatInlineMarkdown('[xss](javascript:alert(1))'), /<a\b/i);
    assert.doesNotMatch(cl.formatInlineMarkdown('[break](https://example.com"onclick="alert(1))'), /<a\b/i);

    // Category item XSS protection
    const maliciousItem = cl.formatChangelogItem('- **<img src=x onerror=1> · <script>alert(1)</script>** [xss](javascript:alert(1))');
    assert.doesNotMatch(maliciousItem, /<script\b|<img\b|<a\b/i);
});

test('AboutChangelog renders inline code, bold, safe links, semantic category pills, and timeline DOM', () => {
    const cl = loadAboutChangelogModule();

    // 1. Inline code protects internal *stars* and _underscores_
    const codeHtml = cl.formatInlineMarkdown('支持 `code_with_*stars*_and_**bold**` 与 **加粗文本**');
    assert.match(codeHtml, /<code class="about-cl-code font-mono text-\[11px\] px-1\.5 py-0\.5 rounded-md">code_with_\*stars\*_and_\*\*bold\*\*<\/code>/);
    assert.match(codeHtml, /<strong class="font-semibold text-gray-900 dark:text-white">加粗文本<\/strong>/);

    // 2. Safe https:// link allowed with target="_blank" rel="noopener noreferrer"
    const linkHtml = cl.formatInlineMarkdown('详见 [GitHub Releases](https://github.com/i-kirito/mediahub-go/releases)');
    assert.match(
        linkHtml,
        /<a href="https:\/\/github\.com\/i-kirito\/mediahub-go\/releases" target="_blank" rel="noopener noreferrer" class="about-cl-link">GitHub Releases<\/a>/
    );

    // 3. Semantic category pills (Emerald / Amber / Indigo / Violet / Rose)
    const cases = [
        { raw: '- **新增 · 双槽位洗版**：4K 与 1080p 共存', cat: '新增', tone: 'about-cl-cat--emerald', title: '双槽位洗版' },
        { raw: '**修复与增强 · 洗版管理 115 原生探测** 严格拆分文件名', cat: '修复与增强', tone: 'about-cl-cat--amber', title: '洗版管理 115 原生探测' },
        { raw: '**修复 · 大库分页（`emby_paging`）** 自适应拉取', cat: '修复', tone: 'about-cl-cat--amber', title: '大库分页' },
        { raw: '**优化 · 毫秒级查询** 性能提升', cat: '优化', tone: 'about-cl-cat--indigo', title: '毫秒级查询' },
        { raw: '**加固 · 离线中转落盘校验** 轮询快照确认', cat: '加固', tone: 'about-cl-cat--violet', title: '离线中转落盘校验' },
        { raw: '**重绘 · Apple Bento 界面** 微色差分层', cat: '重绘', tone: 'about-cl-cat--rose', title: 'Apple Bento 界面' },
        { raw: '**重构 · 单二进制引擎** 零停机切换', cat: '重构', tone: 'about-cl-cat--rose', title: '单二进制引擎' },
    ];
    for (const c of cases) {
        const html = cl.formatChangelogItem(c.raw);
        assert.ok(html.includes(c.tone), `expected ${c.tone} for ${c.cat}, got: ${html}`);
        assert.ok(html.includes(`>${c.cat}</span>`), `expected category pill ${c.cat} in: ${html}`);
        assert.ok(html.includes(c.title), `expected title ${c.title} in: ${html}`);
    }

    // 4. Timeline rendering + summary prefix dedup + fallback summary + interactive toggle
    const entries = [
        {
            version: '2.1.8',
            date: '2026-12-24',
            summary: '2.1.8 版本：围绕 **生产稳定性** 与 `emby_paging` 全面收敛。',
            items: ['**修复与增强 · 洗版探测** 精准匹配']
        },
        {
            version: '2.0.1',
            date: '2026-01-01',
            title: '',
            summary: '',
            items: ['**新增 · 功能甲** 描述甲', '**优化 · 功能乙** 描述乙', '**修复 · 功能丙** 描述丙']
        }
    ];

    const panels = {};
    let clickHandler = null;
    const sectionEl = { dataset: { currentVersion: '2.1.8' } };
    const countEl = { textContent: '' };
    const dataEl = { textContent: JSON.stringify(entries) };
    const listEl = {
        innerHTML: '',
        addEventListener(type, fn) {
            if (type === 'click') clickHandler = fn;
        }
    };
    const fakeDoc = {
        body: { dataset: { appVersion: '2.1.8' } },
        getElementById(id) {
            if (id === 'about-changelog-section') return sectionEl;
            if (id === 'about-changelog-list') return listEl;
            if (id === 'about-changelog-data') return dataEl;
            if (id === 'about-changelog-count') return countEl;
            return panels[id] || null;
        }
    };

    cl.mount(fakeDoc);
    assert.equal(countEl.textContent, '共 2 个版本');
    assert.match(listEl.innerHTML, />v2\.1\.8<\/span>/);
    assert.match(listEl.innerHTML, />最新<\/span>/);
    assert.match(listEl.innerHTML, />当前<\/span>/);
    assert.match(listEl.innerHTML, />2026-12-24<\/time>/);
    assert.doesNotMatch(listEl.innerHTML, /2\.1\.8 版本：/);
    assert.match(listEl.innerHTML, /涵盖 <strong[^>]*>功能甲<\/strong>、<strong[^>]*>功能乙<\/strong> 等 3 项更新/);

    // Verify expand / collapse click delegation toggles aria-expanded and hidden class
    assert.equal(typeof clickHandler, 'function');
    const classSet = new Set(['about-cl-items', 'hidden']);
    panels['about-cl-panel-0'] = {
        classList: {
            remove: cls => classSet.delete(cls),
            add: cls => classSet.add(cls)
        }
    };
    const attrs = { 'aria-controls': 'about-cl-panel-0', 'aria-expanded': 'false' };
    const btn = {
        getAttribute: k => attrs[k],
        setAttribute: (k, v) => { attrs[k] = v; },
        closest: () => btn
    };
    clickHandler({ target: btn });
    assert.equal(attrs['aria-expanded'], 'true');
    assert.equal(classSet.has('hidden'), false);
    clickHandler({ target: btn });
    assert.equal(attrs['aria-expanded'], 'false');
    assert.equal(classSet.has('hidden'), true);
});

test('AboutChangelog parseCategoryItem resists ReDoS and supports single asterisk and inline-code bold headers', () => {
    const cl = loadAboutChangelogModule();

    const redosPayload = '**' + '`a`'.repeat(40) + ' unclosed bold without closing stars';
    const t0 = performance.now();
    const res = cl.parseCategoryItem(redosPayload);
    const elapsed = performance.now() - t0;

    assert.ok(elapsed < 50, `expected linear-time parse (<50ms), took ${elapsed.toFixed(2)}ms`);
    assert.equal(res.category, '');
    assert.equal(res.title, '');
    assert.equal(res.body, redosPayload);

    const formatted = cl.formatChangelogItem(redosPayload);
    assert.ok(formatted.includes('<code class="about-cl-code'), 'expected inline code rendered safely');
    assert.doesNotMatch(formatted, /<script\b/i);

    const parsed = cl.parseCategoryItem('- **优化 · 5*2 Bento 网格（`**grid**`）**：桌面端升级');
    assert.equal(parsed.category, '优化');
    assert.equal(parsed.tone, 'indigo');
    assert.equal(parsed.title, '5*2 Bento 网格（`**grid**`）');
    assert.equal(parsed.body, '桌面端升级');
});

test('AboutChangelog cleanSummaryPrefix reaches dynamic version branch and preserves paired bold delimiters', () => {
    const cl = loadAboutChangelogModule();

    assert.equal(cl.cleanSummaryPrefix('v2.1.8：精简前缀说明', '2.1.8'), '精简前缀说明');
    assert.equal(cl.cleanSummaryPrefix('**v2.1.8**：加粗版本号前缀', '2.1.8'), '加粗版本号前缀');
    assert.equal(cl.cleanSummaryPrefix('**2.1.8 版本**：加粗版本前缀', '2.1.8'), '加粗版本前缀');
    assert.equal(cl.cleanSummaryPrefix('**2.1.8 版本：** 冒号在加粗内前缀', '2.1.8'), '冒号在加粗内前缀');

    const fullBoldSummary = '**2.1.8 版本：整句加粗核心重构** 补充说明';
    const cleaned = cl.cleanSummaryPrefix(fullBoldSummary, '2.1.8');
    assert.equal(cleaned, fullBoldSummary);

    const rendered = cl.formatInlineMarkdown(cleaned);
    assert.ok(rendered.includes('<strong'), `expected <strong in rendered output: ${rendered}`);
    assert.ok(!rendered.includes('**'), `expected no stray ** in rendered output: ${rendered}`);
});
