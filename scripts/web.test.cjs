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
  const idle = () => page.waitForFunction(() => !document.querySelector('#transcript.busy') &&
    document.getElementById('life').textContent === 'Done');
  const box = page.locator('#composer');
  await box.fill('/');
  const menu = page.locator('#acMenu');
  await menu.waitFor();
  const card = await page.locator('#composerCard').boundingBox();
  const mark = await cover.boundingBox();
  const options = await menu.boundingBox();
  assert.ok(mark.y + mark.height <= card.y && card.y < page.viewportSize().height / 2);
  assert.ok(options.y >= card.y + card.height && options.y + options.height <= page.viewportSize().height);
  assert.ok(Math.abs(options.x - card.x) < 1 && Math.abs(options.width - card.width) < 1);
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
    assert.ok(await page.getByRole('button', { name: 'Stop' }).isVisible());
  } finally {
    closeFence.resolve();
  }
  await page.waitForSelector('.md-blocks .hljs-keyword');
  assert.equal(await cover.isVisible(), false);
  await page.waitForSelector('math msup', { state: 'attached' });
  await idle();
  assert.ok(await page.locator('#runStatus').isHidden(), 'a finished run says nothing');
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
  await page.keyboard.type('func main');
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
  await page.waitForSelector('.reply');
  assert.equal(await cover.isVisible(), false);
  assert.equal(await box.inputValue(), 'Unsent draft');

  await t.test('usage, facts and the title come from the real session', async () => {
    const row = page.locator('.sess', { hasText: 'First request' });
    assert.equal(await row.locator('.sess-side').textContent(), 'now');
    assert.equal(await page.locator('#ctxChip .picker-value').textContent(), '90%');
    assert.equal(await page.locator('#ctxChip').getAttribute('data-level'), 'high');
    await page.click('#ctxChip');
    const usage = page.locator('#usage');
    assert.equal(await usage.getByRole('meter', { name: 'Context used' }).getAttribute('aria-valuetext'),
      '90% used, 943,718 of 1,048,576 tokens');
    assert.equal(await usage.locator('[data-tokens=totalTokens]').textContent(), '946,063');
    assert.equal(await usage.locator('[data-tokens=thoughtTokens]').textContent(), '2,345');
    await page.keyboard.press('Escape');

    await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
    const copied = async (name) => {
      await page.click('#btnMore');
      await page.getByRole('menuitem', { name }).click();
      await page.getByText('Copied', { exact: true }).waitFor();
      return page.evaluate(() => navigator.clipboard.readText());
    };
    assert.equal(await copied('Copy workspace path'), dir);
    assert.ok((await copied('Copy session file path')).startsWith(join(dir, 'sessions')));

    // Renaming shows up in the list, the header and the tab.
    const name = async (title) => {
      await row.hover();
      await row.locator('.sess-more').click();
      await page.click('#rowMenu [data-action=rename]');
      await page.locator('.sess-rename').fill(title);
      await page.keyboard.press('Enter');
    };
    await name('First request, renamed');
    await page.waitForFunction(() => document.title === 'First request, renamed · pi');
    assert.equal(await page.locator('#tbSess').textContent(), 'First request, renamed');
    await name('');
    await page.waitForFunction(() => document.title === 'First request · pi');
    assert.equal(await box.inputValue(), 'Unsent draft');
  });

  await t.test('parallel calls share their selection and times across Console, Timeline and Graph', async () => {
    writeFileSync(join(dir, 'first.txt'), 'first result');
    writeFileSync(join(dir, 'second.txt'), 'second result\n'.repeat(500));
    traceTurn = 1;
    await box.fill('Read both files');
    await box.press('Enter');
    await page.locator('#transcript').getByText('Read both files.', { exact: true }).waitFor();
    await idle();
    assert.equal(await page.locator('.group > summary .row-arg').textContent(), 'first.txt, second.txt');
    await box.fill('Unsent draft');
    await page.click('[data-view=timeline]');
    const rows = page.locator('.trace-row');
    assert.equal(await rows.count(), 4);
    assert.ok(await rows.evaluateAll((rows) => {
      const axis = document.querySelector('.ticks').getBoundingClientRect();
      return rows.every((row) => {
        const track = row.querySelector('.track').getBoundingClientRect();
        return track.width > 100 && Math.abs(track.left - axis.left) < 1 &&
          row.querySelector('.track i').getBoundingClientRect().width >= 1;
      });
    }), 'the bars should line up with the time axis');
    await rows.nth(2).click();
    // The history leaves out long bodies. The inspector fetches this one.
    await page.locator('#inspectBody').getByText(/second result/).first().waitFor();
    const id = await rows.nth(2).getAttribute('data-target');
    await page.click('[data-view=graph]');
    assert.equal(await page.locator('#dag [data-target]').count(), 4);
    assert.equal(await page.locator('#dag path').count(), 4);
    assert.equal(await page.locator('#dag [aria-pressed=true]').getAttribute('data-target'), id);
    await page.click('[data-zoom=in]');
    await page.waitForFunction(() => document.getElementById('zoomValue').textContent === '120%');
    await page.click('[data-view=timeline]');
    assert.equal(await rows.nth(2).getAttribute('tabindex'), '0');
    await rows.nth(2).focus();
    await page.keyboard.press('ArrowUp');
    await page.locator('#inspectBody').getByText('first result', { exact: true }).waitFor();
    await page.click('[data-view=console]');
    const pressed = page.locator('.time[aria-pressed=true]');
    assert.ok(await pressed.isVisible(), 'its group opens to show the row');
    assert.equal(await pressed.getAttribute('data-inspect'), await page.locator('.group .op').first().getAttribute('data-id'));
    await page.click('#closeInspector');
    assert.equal(await pressed.count(), 0);
    assert.equal(await box.inputValue(), 'Unsent draft');
  });

  await t.test('a branch and a rewind return the prompt for editing', async () => {
    const prompt = page.locator('.prompt').last();
    await prompt.hover();
    await prompt.getByRole('button', { name: 'Branch from before this message' }).click();
    await page.waitForFunction(() => document.getElementById('composer').value === 'Read both files');
    assert.ok(await page.getByRole('button', { name: 'Parent' }).isVisible());
    assert.equal(await page.locator('.prompt').count(), 1);
    await page.getByRole('button', { name: 'Parent' }).click();
    await page.waitForFunction(() => document.querySelectorAll('.prompt').length === 2);
    assert.equal(await box.inputValue(), 'Unsent draft');

    await prompt.hover();
    await prompt.getByRole('button', { name: 'Edit and resend' }).click();
    const dialog = page.getByRole('dialog', { name: 'Edit and resend?' });
    assert.match(await dialog.textContent(), /This removes the prompt and everything after it \(\d+ entries\)/);
    await dialog.getByRole('button', { name: 'Edit', exact: true }).click();
    await page.waitForFunction(() => document.querySelectorAll('.prompt').length === 1);
    assert.equal(await box.inputValue(), 'Read both files\nUnsent draft');
    assert.equal(await page.evaluate(() => document.activeElement.id), 'composer');
    await box.fill('Unsent draft');
  });

  await t.test('composer pickers support keyboard navigation, live configuration and custom IDs', async () => {
    const model = page.locator('#modelSelect');
    const effort = page.locator('#thinkingSelect');
    const models = page.locator('#modelMenu');
    const levels = page.locator('#thinkingMenu');
    const focused = () => page.evaluate(() => document.activeElement.value || document.activeElement.id);
    const changed = (selector, value) => page.waitForFunction(([selector, value]) =>
      document.querySelector(selector + ' .picker-value').textContent === value, [selector, value]);
    await model.press('Enter');
    assert.equal(await focused(), 'gemini-2.5-pro');
    assert.equal(await models.locator('[aria-checked=true]').count(), 1);
    assert.deepEqual(await models.getByRole('menuitemradio').allTextContents(), [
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
    const field = page.getByLabel('Gemini or fine-tuned model ID');
    await field.fill(id);
    await field.press('Enter');
    await changed('#modelSelect', id);
    assert.ok(await effort.isDisabled());
    await page.setViewportSize({ width: 640, height: 360 });
    await model.click();
    assert.equal(await models.locator('[aria-checked=true]').getAttribute('value'), id);
    const bounds = await models.boundingBox();
    assert.ok(bounds.x >= 0 && bounds.y >= 0 && bounds.x + bounds.width <= 640 && bounds.y + bounds.height <= 360);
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

  await t.test('dialogs return the focus, clear stale warnings and reject an empty model ID', async () => {
    const focus = () => page.evaluate(() => document.activeElement.id);
    await page.click('#btnMore');
    await page.getByRole('menuitem', { name: 'Keyboard shortcuts' }).click();
    await page.waitForSelector('#shortcuts[open] kbd');
    await page.keyboard.press('Escape');
    assert.equal(await focus(), 'btnMore');

    await page.route('**/api/turns/rewind/preview*', (route) => route.fulfill({
      json: { removedEntries: 4, hadSideEffects: true },
    }), { times: 1 });
    await page.locator('.prompt').first().hover();
    await page.locator('.prompt [data-act=rewind]').first().click();
    await page.waitForSelector('#modalWarn:visible');
    assert.equal(await page.evaluate(() => document.activeElement.textContent), 'Cancel', 'Enter is safe');
    await page.keyboard.press('Escape');
    await page.click('#modelSelect');
    await page.locator('#modelMenu').getByRole('menuitem', { name: /Custom model/ }).click();
    assert.ok(await page.locator('#modalWarn').isHidden());
    assert.equal((await page.textContent('#modalWarn')).trim(), '');
    const model = page.getByLabel('Gemini or fine-tuned model ID');
    await model.fill('   ');
    await model.press('Enter');
    assert.ok(await page.locator('#modalDialog[open] .primary').isDisabled());
    await page.keyboard.press('Escape');
    assert.equal(await focus(), 'modelSelect');
  });

  await t.test('directory paging, keyboard navigation and short windows', async () => {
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
      await page.waitForFunction(() => document.getElementById('cwdFolders').textContent === 'child');
      await page.keyboard.press('Control+f');
      assert.equal(await page.locator('#findBar').isVisible(), false);
      await page.click('#cwdUp');
      await page.waitForFunction(() => document.querySelectorAll('#cwdFolders button').length === 48);
      await page.setViewportSize({ width: 640, height: 360 });
      const dialog = page.locator('#cwdDialog');
      await dialog.evaluate((el) => el.scrollTo(0, el.scrollHeight));
      const use = await page.locator('#cwdUse').boundingBox();
      assert.ok(use.y + use.height <= 360);
      await page.keyboard.press('Escape');
      assert.equal(await page.evaluate(() => document.activeElement.id), 'chooseCwd');
    } finally {
      await page.unroute(route);
    }
  });

  await t.test('a directory switch clears the old selection and keeps sidebar paging stable', async () => {
    await page.setViewportSize({ width: 1366, height: 768 });
    const previous = await page.locator('.sess:has([aria-current=true])').getAttribute('data-session');
    const cwd = dir;
    await page.click('#chooseCwd');
    await page.locator('#cwdFolders').getByRole('button', { name: 'sessions', exact: true }).click();
    await page.waitForFunction(() => /\/sessions\/$/.test(document.getElementById('cwdPath').value));
    const next = join(dir, 'sessions');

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
    const refresh = () => page.evaluate(async () => (await import('/static/sidebar.js')).refreshSessions());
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
