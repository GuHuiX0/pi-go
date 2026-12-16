// Opt-in integration check. Run with node --test scripts/web.test.cjs.
// Playwright is only used by this test. The app needs no JS packages or build step.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { execFileSync, spawn } = require('node:child_process');
const { mkdtempSync, rmSync } = require('node:fs');
const { createServer } = require('node:http');
const { once } = require('node:events');
const { tmpdir } = require('node:os');
const { join } = require('node:path');
const { createInterface } = require('node:readline');
const { chromium } = require('playwright');

test('embedded WebUI with a local Gemini stream', { timeout: 120000 }, async (t) => {
  // Use the production Go server, including its cookie, CSP, event stream and
  // on-disk sessions. Only the upstream model is simulated.
  const dir = mkdtempSync(join(tmpdir(), 'pi-web-'));
  const binary = join(dir, process.platform === 'win32' ? 'pi.exe' : 'pi');
  let pi, browser;
  const model = createServer((req, res) => {
    req.resume();
    res.writeHead(200, { 'Content-Type': 'text/event-stream' });
    const send = (text, finishReason) => {
      const content = { role: 'model', parts: [{ text }] };
      res.write('data: ' + JSON.stringify({ candidates: [{ content, finishReason }] }) + '\n\n');
    };
    send('## ');
    send('Example\n\n```go\nfunc main() {}\n```\n\n');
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
  const cover = page.getByRole('heading', { name: 'pi', exact: true });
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
  await box.fill('First request');
  await box.press('Enter');
  await page.waitForSelector('.hljs-keyword');
  assert.equal(await cover.isVisible(), false);
  await page.waitForSelector('math msup', { state: 'attached' });
  await page.waitForSelector('body:not(.is-running)');
  assert.equal(libraries.length, 2);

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

  for (const [width, height] of [[1440, 900], [1366, 768], [1280, 720], [1024, 576], [375, 700]]) {
    await page.setViewportSize({ width, height });
    await page.waitForSelector(width <= 960 ? '#btnMore' : '#btnTheme');
    const fits = await page.evaluate(() => {
      const rect = (id) => document.getElementById(id).getBoundingClientRect();
      return rect('thinkingSelect').right <= rect('sendBtn').left &&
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
  assert.deepEqual(errors, []);
});
