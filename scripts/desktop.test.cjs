// Run with node --test scripts/desktop.test.cjs using Playwright and Chromium.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { once } = require('node:events');
const { chromium } = require('playwright');
const { start } = require('./dbg/server.cjs');

test('desktop console and trace', async (t) => {
  const server = start();
  t.after(() => { server.close(); server.closeAllConnections(); });
  await once(server, 'listening');
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
  t.after(() => browser.close());
  const page = await browser.newPage({
    viewport: { width: 1366, height: 870 }, reducedMotion: 'reduce', colorScheme: 'light',
  });
  const errors = [];
  page.on('pageerror', (err) => errors.push(err.message));
  await page.goto('http://127.0.0.1:' + server.address().port);
  await page.waitForSelector('.msg-assistant .md');
  await page.waitForSelector('.sess-row');

  await t.test('a blank session keeps both marks and one visible workspace picker', async () => {
    await page.click('#btnNew');
    await page.waitForSelector('.empty-mode .hero');
    assert.ok(await page.locator('.sb-top svg').first().isVisible());
    assert.ok(await page.locator('.hero .brand').isVisible());
    assert.equal(await page.getAttribute('#composer', 'placeholder'), 'Ask anything…');
    assert.ok(await page.locator('#chooseCwd').isHidden());
    await page.click('#heroCwd');
    await page.waitForSelector('#cwdFolders button');
    await page.keyboard.press('Escape');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'heroCwd');
    await page.click('#traceTab');
    assert.ok(await page.locator('#chooseCwd').isVisible());
    assert.match(await page.getAttribute('#composer', 'placeholder'), /commands/);
    await page.click('#consoleTab');
    await page.click('[data-session=welcome] .sess-title');
    await page.waitForSelector('.msg-assistant .md');
  });

  // Exercise the same rendering path as a loaded history window, without a model.
  const mount = (items) => page.evaluate(async (items) => {
    const { mountRange } = await import('/static/transcript.js');
    const { restoreWorkspace } = await import('/static/harness.js');
    mountRange(items, 0, items.length);
    restoreWorkspace();
    await document.fonts.ready;
  }, items);
  const prompt = { kind: 'user', id: 'p', entryId: 'p', text: 'Review the files.' };
  await t.test('code stays colored and readable in prose and tables', async () => {
    await mount([prompt, { kind: 'assistant', id: 'a', entryId: 'a',
      text: '### Files\n\nCheck `a.go` and [docs](https://example.org).\n\n| Source |\n| --- |\n| `a.go` |' }]);
    for (const theme of ['light', 'dark']) {
      const result = await page.evaluate(async (theme) => {
        (await import('/static/state.js')).applyTheme(theme);
        const css = (s) => getComputedStyle(document.querySelector('.md ' + s));
        const rect = (s) => document.querySelector('.msg-user ' + s).getBoundingClientRect();
        return [css('h3').fontSize, css('p code').fontSize, css('td code').fontSize,
          css('td code').color === css('a').color, css('td code').color !== css('td').color,
          css('td code').backgroundColor !== 'rgba(0, 0, 0, 0)',
          rect('.speaker').right <= rect('.user-text').left];
      }, theme);
      assert.deepEqual(result, ['20px', '14px', '13px', true, true, true, true]);
    }
  });

  await t.test('timing controls follow the window, selection opens Inspector', async () => {
    await page.click('#traceTab');
    assert.ok(await page.locator('#inspector').isHidden());
    assert.ok(await page.locator('#eventsTitle').isVisible());
    assert.equal(await page.locator('#timeline .latency').count(), 0);
    assert.ok(await page.locator('[data-mode=dag]').isHidden());
    const path = 'example/'.repeat(18) + 'SessionInspector.tsx';
    const reads = Array.from({ length: 12 }, (_, i) => ({
      kind: 'tool', id: 't' + i, toolName: 'read', toolDone: true,
      toolArg: i === 10 ? path + ' (offset=9, limit=4)' : 'source' + i + '.go',
      span: { spanId: 's' + i, runId: 'run', status: 'done', startOffsetMs: i * 10,
        endOffsetMs: i * 10 + 8, dependsOn: i ? ['s' + (i - 1)] : [] },
    }));
    await mount([prompt, ...reads]);
    await page.click('[data-mode=events]');
    assert.equal(await page.locator('#timeline .latency').count(), 13);
    assert.equal(await page.locator('#timeline .latency').first().textContent(), '—');
    await page.click('[data-mode=waterfall]');
    const row = page.locator('.trace-row[data-target=t10]');
    assert.equal(await row.locator('bdi').textContent(), path);
    assert.match(await row.getAttribute('title'), /offset=9, limit=4/);
    await row.click();
    assert.ok(await page.locator('#inspector').isVisible());
    await page.click('[data-mode=dag]');
    assert.equal(await page.textContent('#zoomValue'), '100%');
    const selected = page.locator('#dag [aria-pressed=true]');
    const graph = await page.locator('#dag').boundingBox();
    const box = await selected.boundingBox();
    assert.ok(box.y >= graph.y && box.y + box.height <= graph.y + graph.height);
    await page.click('[data-zoom=fit]');
    await page.waitForFunction(() => parseInt(document.getElementById('zoomValue').textContent) < 100);
    await selected.press('ArrowUp');
    await page.waitForSelector('#graphDetail');
    assert.match(await page.textContent('#graphDetail'), /source9\.go/);
    await page.click('#zoomValue');
    await page.waitForFunction(() => document.getElementById('zoomValue').textContent === '100%');
    await page.click('[data-mode=events]');
    await page.locator('.trace-row[data-target=t0]').click();
    await page.click('[data-mode=dag]');
    const first = await selected.boundingBox();
    assert.ok(first.y >= graph.y && first.y + first.height <= graph.y + graph.height);
    await page.click('#closeInspector');
    await page.click('#consoleTab');
    await page.click('#traceTab');
    assert.ok(await page.locator('#inspector').isHidden());
  });
  assert.deepEqual(errors, []);
});
