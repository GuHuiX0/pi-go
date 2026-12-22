// Opt-in integration check. Run with node --test scripts/web.test.cjs.
// Playwright is only used by this test. The app needs no JS packages or build step.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { mkdtempSync, rmSync, writeFileSync } = require('node:fs');
const { createServer } = require('node:http');
const { once } = require('node:events');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { createInterface } = require('node:readline');
const { chromium } = require('playwright');

test('embedded WebUI with a local Gemini stream', { timeout: 120000 }, async (t) => {
  // Use the production Go server, including its cookie, CSP, event stream and
  // on-disk sessions with a simulated upstream model.
  const dir = mkdtempSync(join(tmpdir(), 'pi-web-'));
  const binary = join(dir, process.platform === 'win32' ? 'pi.exe' : 'pi');
  let pi, browser;
  const closeFence = Promise.withResolvers();
  let traceTurn = 0;
  const model = createServer(async (req, res) => {
    req.resume();
    res.writeHead(200, { 'Content-Type': 'text/event-stream' });
    if (traceTurn) {
      const parts = traceTurn === 1
        ? ['first.txt', 'second.txt'].map((path) => ({ functionCall: { name: 'read', args: { path } } }))
        : [{ text: 'Read both files.' }];
      traceTurn = traceTurn === 1 ? 2 : 0;
      const content = { role: 'model', parts };
      res.end('data: ' + JSON.stringify({ candidates: [{ content, finishReason: 'STOP' }] }) + '\n\n');
      return;
    }
    const send = (text, finishReason) => {
      const content = { role: 'model', parts: [{ text }] };
      const usageMetadata = finishReason ? {
        promptTokenCount: 943650, candidatesTokenCount: 68, thoughtsTokenCount: 2345, totalTokenCount: 946063,
      } : undefined;
      res.write('data: ' + JSON.stringify({ candidates: [{ content, finishReason }], usageMetadata }) + '\n\n');
    };
    send('## ');
    send('Example\n\n```go\nfunc main() {}');
    await closeFence.promise;
    send('\n```\n\n');
    send('Inline math $x^2$.', 'STOP');
    res.end();
  });
  t.after(async () => {
    await browser?.close();
    if (pi && pi.exitCode === null && pi.signalCode === null) {
      pi.kill();
      await once(pi, 'exit');
    }
    model.close();
    rmSync(dir, { recursive: true, force: true });
  });
  execFileSync('go', ['build', '-o', binary, './cmd/pi'], { cwd: join(__dirname, '..') });
  model.listen(0, '127.0.0.1');
  await once(model, 'listening');
  pi = spawn(binary, [
    '--no-open', '--api-key', 'local-test', '--base-url', 'http://127.0.0.1:' + model.address().port,
    '--session-dir', join(dir, 'sessions'),
  ], { cwd: dir, stdio: ['ignore', 'pipe', 'inherit'] });
  let url;
  for await (const line of createInterface({ input: pi.stdout })) {
    if (line.startsWith('Open: ')) {
      url = line.slice(6);
      break;
    }
  }
  assert.ok(url, 'pi did not start');
  browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
  const page = await browser.newPage({ viewport: { width: 1366, height: 768 }, reducedMotion: 'reduce' });
  page.setDefaultTimeout(5000);
  const errors = [];
  const libraries = [];
  page.on('pageerror', (e) => errors.push(e.message));
  page.on('request', (req) => {
    const { pathname } = new URL(req.url());
    if (pathname.endsWith('.min.js')) libraries.push(pathname);
  });
  await page.goto(url);
  const cover = page.getByRole('heading', { name: 'What shall we work on?', exact: true });
  await cover.waitFor();
  assert.match(await page.title(), / · pi$/);
  assert.equal(await page.locator('#transcript').evaluate((el) => el.childElementCount), 0);
  const box = page.locator('#composer');
  await box.fill('/');
  const menu = page.locator('#acMenu');
  await menu.waitFor();
  const card = await page.locator('#composerCard').boundingBox();
  const mark = await cover.boundingBox();
  const options = await menu.boundingBox();
  assert.ok(mark.y + mark.height < card.y && card.y < page.viewportSize().height / 2);
  assert.ok(options.y >= card.y + card.height && options.y + options.height <= page.viewportSize().height);
  await box.press('Escape');
  assert.deepEqual(libraries, []);
  // The first import fails while the model is still emitting the block.
  await page.route('**/highlight.min.js', (route) => route.abort(), { times: 1 });
  await box.fill('First request');
  await box.press('Enter');
  try {
    await page.waitForSelector('.md-tail .hljs-keyword');
    assert.ok(await page.locator('#modelSelect').isDisabled());
    assert.ok(await page.locator('#thinkingSelect').isDisabled());
    assert.equal(await page.locator('pre code').textContent(), 'func main() {}');
  } finally {
    closeFence.resolve();
  }
  await page.waitForSelector('.md-blocks .hljs-keyword');
  assert.equal(await cover.isVisible(), false);
  await page.waitForSelector('math msup', { state: 'attached' });
  await page.waitForSelector('body:not(.is-running)');
  assert.equal(libraries.filter((path) => path.endsWith('highlight.min.js')).length, 2);
  assert.equal(libraries.filter((path) => path.endsWith('katex.min.js')).length, 1);

  await box.fill('Unsent draft');
  await box.press('Home');
  await box.press('ArrowUp');
  assert.equal(await box.inputValue(), 'First request');
  await page.keyboard.type(' edited');
  await box.press('ArrowDown');
  assert.equal(await box.inputValue(), 'Unsent draft');
  await page.click('[data-fold]');
  await page.keyboard.press('Control+f');
  await page.locator('#findInput').fill('func main');
  await page.keyboard.press('Enter');
  await page.waitForSelector('.code-wrap pre:visible');
  assert.equal(await page.locator('#findCount').textContent(), '1 / 1');
  await page.keyboard.press('Escape');

  await page.click('#btnNew');
  await cover.waitFor();
  assert.equal(await box.inputValue(), '');
  await page.keyboard.press('Control+k');
  await page.keyboard.type('First request');
  await page.waitForSelector('#sessionsList button');
  await page.keyboard.press('Enter');
  await page.waitForSelector('.msg-assistant');
  assert.equal(await cover.isVisible(), false);
  assert.equal(await box.inputValue(), 'Unsent draft');

  await t.test('session overview distinguishes context from totals and copies the full path', async () => {
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.click('#inspectToggle');
    const overview = page.locator('#sessionOverview');
    const meter = overview.getByRole('meter', { name: 'Context used' });
    assert.equal((await page.locator('#inspector').boundingBox()).width, 336);
    assert.equal(await meter.locator('.ctx-pct').textContent(), '90%');
    assert.equal(await meter.getAttribute('data-level'), 'high');
    assert.equal(await meter.locator('.context-count').textContent(), '943,718 of 1,048,576 tokens');
    assert.equal(await overview.locator('#totalTokens').textContent(), '946,063');
    assert.equal(await overview.locator('#thoughtTokens').textContent(), '2,345');
    assert.equal(await overview.getByText('Thinking tokens', { exact: true }).count(), 1);
    assert.equal(await overview.locator('#sessionModel').textContent(), 'Gemini 2.5 Pro');
    assert.equal(await page.locator('#ctxChip').getAttribute('aria-valuenow'), await meter.getAttribute('aria-valuenow'));

    const file = overview.locator('#sessionPath');
    const name = file.locator('.path-value > span').first();
    const path = await file.locator('.path-row').getAttribute('title');
    assert.ok(path.startsWith(join(dir, 'sessions')));
    assert.equal(await name.textContent(), path.split(/[\\/]/).pop());
    assert.ok(await name.evaluate((label) => label.scrollWidth <= label.clientWidth));
    await file.locator('.path-value').press('Enter');
    assert.equal(await file.locator('.path-full:visible').textContent(), path);
    await file.locator('.path-value').press('Space');
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
    await file.getByRole('button', { name: 'Copy session file path' }).click();
    await page.getByText('Copied session file path', { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => navigator.clipboard.readText()), path);

    // Exercise the display boundaries without consuming a large real prompt.
    const states = await meter.evaluate(async (node) => {
      const { updateContextMeter } = await import('/static/state.js');
      const probe = node.cloneNode(true);
      return [0, 1, 590, 600, 800, 999, 1000, 1200].map((contextTokens) => {
        updateContextMeter(probe, { contextTokens, contextWindow: 1000 });
        return [probe.dataset.level, probe.querySelector('.ctx-pct').textContent, probe.querySelector('.ctx-fill').style.width];
      });
    });
    assert.deepEqual(states, [
      ['normal', '0%', '0%'], ['normal', '<1%', '0.1%'], ['normal', '59%', '59%'], ['warn', '60%', '60%'],
      ['high', '80%', '80%'], ['high', '>99%', '99.9%'], ['high', '100%', '100%'], ['high', '100%', '100%'],
    ]);

    await page.setViewportSize({ width: 320, height: 568 });
    await page.waitForSelector('#inspectSheet[open] #sessionOverview');
    await file.locator('.path-value').click();
    assert.ok(await page.locator('.inspect-scroll').evaluate((el) => el.clientWidth === el.scrollWidth));
    await overview.getByRole('button', { name: 'Copy workspace path' }).click();
    await page.waitForFunction(async (cwd) => (await navigator.clipboard.readText()) === cwd, dir);
    await page.keyboard.press('Escape');
    await page.locator('#inspector').waitFor({ state: 'hidden' });
    await page.setViewportSize({ width: 1366, height: 768 });
    assert.equal(await box.inputValue(), 'Unsent draft');
  });

  await t.test('parallel calls share selection and timings across Console, Waterfall and Events', async () => {
    writeFileSync(join(dir, 'first.txt'), 'first result');
    writeFileSync(join(dir, 'second.txt'), 'second result\n'.repeat(500));
    traceTurn = 1;
    await box.fill('Read both files');
    await box.press('Enter');
    await page.locator('#transcript').getByText('Read both files.', { exact: true }).waitFor();
    await page.waitForSelector('#life[data-phase="Done"]');
    await box.fill('Unsent draft');
    await page.click('#traceTab');
    const rows = page.locator('#timeline.timed .trace-row');
    assert.equal(await rows.count(), 4);
    assert.ok(await rows.evaluateAll((rows) => {
      const axis = document.querySelector('.ticks').getBoundingClientRect();
      return rows.every((row) => {
        const track = row.querySelector('.track').getBoundingClientRect();
        return track.width > 100 && Math.abs(track.left - axis.left) < 1 &&
          row.querySelector('.track i').getBoundingClientRect().width >= 1;
      });
    }), 'waterfall rows should line up with the time axis');
    await rows.nth(2).click();
    await page.locator('#inspectBody').getByText(/second result/).first().waitFor();
    const id = await rows.nth(2).getAttribute('data-target');
    await page.click('[data-mode="events"]');
    assert.equal(await page.locator('#timeline [aria-pressed="true"]').getAttribute('data-target'), id);
    await page.click('[data-mode="waterfall"]');
    assert.equal(await rows.nth(2).getAttribute('tabindex'), '0');
    await rows.nth(2).focus();
    await page.keyboard.press('ArrowUp');
    await page.keyboard.press('Enter');
    await page.locator('#inspectBody').getByText('first result', { exact: true }).waitFor();
    await page.click('#consoleTab');
    assert.equal(await page.locator('#transcript .inspected').getAttribute('data-id'),
      await rows.nth(1).getAttribute('data-target'));
    await page.click('#overview');
    assert.ok(await page.locator('#sessionOverview').isVisible());
    assert.ok(await page.locator('#inspectEvent').isHidden());
    await page.click('#closeInspector');
    assert.equal(await box.inputValue(), 'Unsent draft');
  });

  await t.test('composer pickers support keyboard navigation, live configuration and custom IDs', async () => {
    const model = page.locator('#modelSelect');
    const effort = page.locator('#thinkingSelect');
    const models = page.locator('#modelMenu');
    const levels = page.locator('#thinkingMenu');
    const focused = () => page.evaluate(() => document.activeElement.value || document.activeElement.id);
    const changed = async (selector, value) => {
      await page.waitForFunction(([selector, value]) => {
        const trigger = document.querySelector(selector);
        return trigger.querySelector('.picker-value').textContent === value && !trigger.hasAttribute('aria-busy');
      }, [selector, value]);
    };
    assert.equal(await page.locator('.composer-bar select').count(), 0);
    await model.press('Enter');
    assert.equal(await focused(), 'gemini-2.5-pro');
    assert.equal(await models.locator('[aria-checked=true]').count(), 1);
    assert.deepEqual(await models.locator('.picker-label').allTextContents(), [
      'Gemini 2.5 Pro', 'Gemini 2.5 Flash', 'Gemini 2.5 Flash-Lite',
      'Gemini 3 Pro Preview', 'Gemini 3 Flash Preview', 'Gemini 3.1 Pro Preview', 'Gemini 3.1 Flash-Lite Preview',
    ]);
    await page.keyboard.press('Tab');
    assert.equal(await focused(), 'thinkingSelect');
    assert.equal(await models.isVisible(), false);
    await page.keyboard.press('Space');
    assert.ok(await levels.locator('[value=off]').isDisabled());
    await page.keyboard.press('Home');
    assert.equal(await focused(), 'minimal');
    await page.keyboard.press('ArrowUp');
    assert.equal(await focused(), 'high');
    await page.keyboard.press('Escape');
    assert.equal(await focused(), 'thinkingSelect');
    assert.equal(await effort.getAttribute('aria-expanded'), 'false');

    await model.press('ArrowDown');
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await changed('#modelSelect', 'Gemini 2.5 Flash');
    await effort.click();
    assert.ok(await levels.locator('[value=off]').isEnabled());
    await page.keyboard.press('h');
    await page.keyboard.press('Enter');
    await changed('#thinkingSelect', 'High');

    // Leave the last confirmed value intact when an update is refused.
    await page.route('**/api/config*', (route) => route.fulfill({
      status: 409, json: { error: 'Busy fixture' },
    }), { times: 1 });
    await effort.click();
    await levels.locator('[value=low]').click();
    await page.locator('#toast').getByText('Busy fixture').waitFor();
    assert.equal(await effort.locator('.picker-value').textContent(), 'High');

    await model.click();
    await models.locator('[value="gemini-3-pro-preview"]').click();
    await changed('#modelSelect', 'Gemini 3 Pro Preview');
    await effort.click();
    assert.match(await levels.locator('[value=minimal]').textContent(), /Uses Low/);
    await box.click();
    assert.equal(await levels.isVisible(), false);
    await model.click();
    await models.getByRole('menuitem', { name: /Custom model/ }).click();
    const id = 'gemini-2.0-' + 'custom-'.repeat(12) + 'example';
    const field = page.getByLabel('Model ID', { exact: true });
    await field.fill(id);
    await field.press('Enter');
    await changed('#modelSelect', id);
    assert.ok(await effort.isDisabled());
    await page.setViewportSize({ width: 320, height: 360 });
    await model.click();
    assert.equal(await models.locator('[aria-checked=true]').getAttribute('value'), id);
    const bounds = await models.boundingBox();
    assert.ok(bounds.x >= 0 && bounds.y >= 0 && bounds.x + bounds.width <= 320 && bounds.y + bounds.height <= 360);
    await models.locator('[value="gemini-2.5-pro"]').click();
    await changed('#modelSelect', 'Gemini 2.5 Pro');
    assert.ok(await effort.isEnabled());
    assert.ok(await model.locator('.picker-value').evaluate((label) => label.scrollWidth <= label.clientWidth));
    await effort.click();
    await levels.locator('[value=medium]').click();
    await changed('#thinkingSelect', 'Medium');
    await page.setViewportSize({ width: 1366, height: 768 });
    assert.equal(await box.inputValue(), 'Unsent draft');
  });

  await t.test('dialogs contain focus, clear stale warnings and reject an empty model ID', async () => {
    const focus = () => page.evaluate(() => document.activeElement.id);
    await page.click('#keys');
    await page.waitForSelector('#shortcuts[open] kbd');
    await page.keyboard.press('Escape');
    assert.equal(await focus(), 'keys');

    await page.route('**/api/turns/rewind/preview*', (route) => route.fulfill({
      json: { removedEntries: 4, hadSideEffects: true },
    }), { times: 1 });
    await page.locator('.msg-user').first().hover();
    await page.locator('.msg-user [title^="Rewind"]').first().click();
    await page.waitForSelector('#modalWarn');
    assert.match(await page.getAttribute('#modalDialog', 'aria-describedby'), /modalWarn/);
    await page.keyboard.press('Escape');
    await page.click('#modelSelect');
    await page.locator('#modelMenu').getByRole('menuitem', { name: /Custom model/ }).click();
    assert.equal(await page.getAttribute('#modalDialog', 'aria-describedby'), 'modalBody');
    assert.equal((await page.textContent('#modalWarn')).trim(), '');
    const model = page.getByLabel('Model ID', { exact: true });
    await model.fill('   ');
    await model.press('Enter');
    assert.ok(await page.locator('#modalDialog[open] .primary').isDisabled());
    await page.keyboard.press('Escape');

    await page.click('#btnMore');
    await page.click('#btnUndo');
    await page.keyboard.press('Escape');
    assert.equal(await focus(), 'btnMore');
    await page.locator('.sess-row.current .sess-more').click();
    await page.click('#rowMenu [data-action="rename"]');
    await page.locator('.sess-rename-input').press('Escape');
    assert.equal(await page.locator('.sess-rename-input').count(), 0);
  });

  await t.test('edit preserves the previous path and History can switch back in the same session', async () => {
    const sid = await page.evaluate(() => sessionStorage.getItem('selected'));
    const prompt = page.locator('.msg-user').filter({ hasText: 'Read both files' });
    await box.fill('');
    await prompt.hover();
    await prompt.locator('[title^="Rewind"]').click();
    await page.getByRole('button', { name: 'Edit & rewind' }).click();
    await page.waitForFunction(() => document.getElementById('composer').value === 'Read both files');
    await prompt.waitFor({ state: 'detached' });
    await box.fill('Alternate request');
    await box.press('Enter');
    await page.waitForSelector('#life[data-phase="Done"]');
    await page.click('#btnMore');
    await page.click('#btnHistory');
    await page.waitForSelector('#historyList [aria-current=true]');
    assert.match(await page.textContent('#historyStatus'), /2 paths/);
    const original = page.locator('.history-row').filter({ hasText: 'Read both files.' });
    const alternate = await page.locator('.history-row[aria-current=true]').getAttribute('data-entry');
    assert.equal(await page.locator('.history-row:disabled').count(), 1);
    await page.setViewportSize({ width: 320, height: 640 });
    assert.ok(await page.locator('#historyList').evaluate((el) => el.scrollWidth <= el.clientWidth));
    await original.click();
    await page.getByRole('button', { name: 'Continue here' }).click();
    await page.locator('#transcript').getByText('Read both files.', { exact: true }).waitFor();
    assert.equal(await page.locator('#transcript').getByText('Alternate request').count(), 0);
    await page.setViewportSize({ width: 1366, height: 768 });
    await page.click('#traceTab');
    await page.locator('.history-row[data-entry="' + alternate + '"]').click();
    await page.getByRole('button', { name: 'Continue here' }).click();
    await page.locator('#transcript').getByText('Alternate request', { exact: true }).waitFor();
    assert.equal(await page.evaluate(() => sessionStorage.getItem('selected')), sid);
    await box.fill('Unsent draft');
  });

  await t.test('undo, search across paths and resume from an empty root', async () => {
    await page.click('#btnMore');
    await page.click('#btnUndo');
    await page.getByRole('button', { name: 'Undo turn' }).click();
    await page.locator('#transcript').getByText('Alternate request', { exact: true }).waitFor({ state: 'detached' });
    await page.fill('#sbSearch', 'Alternate request');
    await page.locator('.search-snippet').filter({ hasText: 'Alternate request' }).click();
    await page.waitForSelector('.history-row:focus');
    assert.match(await page.textContent('.history-row:focus'), /Alternate request/);
    await page.click('#sbSearchClear');
    await page.locator('.history-row[data-entry=""]').click();
    await page.getByRole('button', { name: 'Continue here' }).click();
    await cover.waitFor();
    await page.reload();
    await cover.waitFor();
    await page.waitForSelector('.sess-row.current');
    await page.click('#traceTab');
    await page.click('[data-mode=history]');
    await page.waitForSelector('.history-row[data-entry=""][aria-current=true]');
    await page.locator('.history-row').filter({ hasText: 'Read both files.' }).click();
    await page.getByRole('button', { name: 'Continue here' }).click();
    await page.locator('#transcript').getByText('Read both files.', { exact: true }).waitFor();
    await box.fill('Unsent draft');
  });

  await t.test('directory paging, keyboard navigation and short viewports', async () => {
    const route = '**/api/directories?*';
    const names = Array.from({ length: 2000 }, (_, i) => 'folder-' + i);
    await page.route(route, (intercept) => {
      const nested = new URL(intercept.request().url()).searchParams.get('path').endsWith('/folder-0');
      return intercept.fulfill({ json: {
        path: nested ? '/folder-0' : '/', parent: '/', directories: nested ? ['child'] : names,
      } });
    });
    try {
      await page.click('#chooseCwd');
      const rows = page.locator('#cwdFolders button');
      await rows.first().waitFor();
      assert.equal(await rows.count(), 48);
      await rows.last().scrollIntoViewIfNeeded();
      await rows.nth(48).waitFor();
      await rows.first().press('Enter');
      await page.waitForFunction(() => document.activeElement.textContent === 'child');
      await page.keyboard.press('Control+f');
      assert.equal(await page.locator('#findBar').isVisible(), false);
      await page.click('#cwdUp');
      await rows.first().waitFor();
      await page.setViewportSize({ width: 390, height: 360 });
      const use = await page.locator('#cwdUse').boundingBox();
      assert.ok(use.y + use.height <= 360);
      assert.ok(await page.locator('#cwdGo').evaluate((btn) => btn.scrollWidth <= btn.clientWidth));
      await page.keyboard.press('Escape');
      assert.equal(await page.evaluate(() => document.activeElement.id), 'chooseCwd');
    } finally {
      await page.unroute(route);
    }
  });

  for (const [width, height] of [[1440, 900], [1366, 768], [1280, 720], [1199, 760], [1024, 576], [960, 640], [768, 580], [761, 580], [320, 568], [375, 700]]) {
    await page.setViewportSize({ width, height });
    await page.waitForSelector('#btnMore');
    const fits = await page.evaluate(() => {
      const rect = (id) => document.getElementById(id).getBoundingClientRect();
      return rect('tbRepo').width > 0 &&
        (innerWidth > 620 || (rect('sendBtn').width >= 44 && rect('sendBtn').height >= 44)) &&
        rect('thinkingSelect').right <= rect('sendBtn').left &&
        rect('viewport').bottom <= rect('composerCard').top &&
        rect('sendBtn').right <= innerWidth && rect('sendBtn').bottom <= innerHeight &&
        document.getElementById('topbar').scrollWidth <= rect('topbar').width + 1;
    });
    assert.ok(fits, 'controls overlap or overflow at ' + width);
  }
  await page.click('#btnMore');
  await page.click('#btnTheme');
  await page.click('#btnOpenSb');
  await page.keyboard.press('Escape');
  await page.waitForSelector('#btnOpenSb');

  await t.test('a directory switch clears the old selection and keeps sidebar paging stable', async () => {
    await page.setViewportSize({ width: 1366, height: 768 });
    const previous = await page.locator('.sess-row.current').getAttribute('data-session');
    const cwd = await page.locator('#heroCwd span').textContent();
    await page.click('#chooseCwd');
    await page.locator('#cwdFolders').getByRole('button', { name: 'sessions', exact: true }).click();
    const next = await page.locator('#cwdPath').inputValue();

    // Keep the real activation and snapshot. Control only the sidebar responses
    // to reproduce a slow fetch and an unordered jobs list at the first page edge.
    const sessions = Array.from({ length: 44 }, (_, i) => ({ id: 'saved-' + i, cwd: next }));
    sessions.push({ id: 'shared', cwd });
    const jobs = [
      { id: 'idle', cwd, status: 'Done' },
      { id: previous, cwd, status: 'Done' }, // Owns the unsent draft.
      { id: 'running', cwd, status: 'Running' },
      { id: 'local-1', cwd: next }, { id: 'local-2', cwd: next },
    ];
    const gate = Promise.withResolvers();
    await page.route('**/api/sessions?*', (route) => route.fulfill({ json: { sessions } }));
    await page.route('**/api/jobs?*', async (route) => {
      await gate.promise;
      await route.fulfill({ json: jobs });
    });
    const refresh = () => page.evaluate(async () => (await import('/static/sidebar.js')).maybeLoadSessions());
    const nextFetch = () => page.waitForRequest('**/api/jobs?*');
    const started = nextFetch();
    const stale = refresh();
    await started;
    try {
      // The old folder's pending fetch must not block the new folder's refresh.
      await Promise.all([nextFetch(), page.click('#cwdUse')]);
      assert.equal(await page.locator('#tbRepo').textContent(), 'sessions');
      assert.equal(await page.locator('#sessionsList [aria-current=true]').count(), 0);
    } finally {
      gate.resolve();
      await stale;
    }
    const rows = page.locator('#sessionsList [data-session]');
    const ids = () => rows.evaluateAll((els) => els.map((el) => el.dataset.session));
    await page.waitForSelector('[data-session="running"]');
    const first = await ids();
    assert.equal(first.length, 48);
    assert.equal(first[0], 'running');
    jobs.reverse();
    await refresh();
    assert.deepEqual(await ids(), first);
    await rows.last().scrollIntoViewIfNeeded();
    await rows.nth(48).waitFor();
    const expected = [...sessions.map((s) => s.id), 'running', previous, 'local-1', 'local-2'];
    assert.deepEqual(new Set(await ids()), new Set(expected));
  });
  assert.deepEqual(errors, []);
});
