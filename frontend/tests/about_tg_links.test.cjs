'use strict';

const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const test = require('node:test');

const ABOUT_TEMPLATE_PATH = path.join(__dirname, '../templates/about.html');

test('about.html uses invite URLs for 官方 TG 频道 and TG 交流群组 and drops legacy t.me/c links', () => {
    const html = fs.readFileSync(ABOUT_TEMPLATE_PATH, 'utf8');

    const anchorBlocks = html.match(/<a\b[\s\S]*?<\/a>/g) || [];
    const channelCard = anchorBlocks.find((block) => block.includes('官方 TG 频道'));
    const groupCard = anchorBlocks.find((block) => block.includes('TG 交流群组'));

    assert.ok(channelCard, 'expected 官方 TG 频道 card anchor in about.html');
    assert.ok(groupCard, 'expected TG 交流群组 card anchor in about.html');

    assert.match(channelCard, /href="https:\/\/t\.me\/\+wc7kdALeJCk0ZGM1"/);
    assert.match(channelCard, /target="_blank"\s+rel="noopener noreferrer"/);

    assert.match(groupCard, /href="https:\/\/t\.me\/\+6GLlqj_Lm_xmNjA1"/);
    assert.match(groupCard, /target="_blank"\s+rel="noopener noreferrer"/);

    assert.ok(
        !html.includes('https://t.me/c/2083717355'),
        'legacy channel link https://t.me/c/2083717355 must not remain in about.html'
    );
    assert.ok(
        !html.includes('https://t.me/c/2719071228'),
        'legacy group link https://t.me/c/2719071228 must not remain in about.html'
    );
});
