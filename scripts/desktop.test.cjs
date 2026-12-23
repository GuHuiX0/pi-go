// How the page behaves in daily use, on sample data. Playwright drives the real
// modules and stylesheet. Run with node --test scripts/desktop.test.cjs.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const { once } = require('node:events');
const { readFileSync, readdirSync } = require('node:fs');
const { join } = require('node:path');
const { chromium } = require('playwright');
const { start } = require('./dbg/server.cjs');
const fixtures = require('./dbg/fixtures.cjs');

const root = join(__dirname, '../internal/web/static');

test('every element and icon the modules ask for is on the page', () => {
  const html = readFileSync(join(root, 'index.html'), 'utf8');
  const all = (pattern) => [...html.matchAll(pattern)].map((match) => match[1]);
  const ids = new Set(all(/\bid="([\w-]+)"/g)), icons = new Set(all(/<symbol id="i-([\w-]+)"/g));
  assert.equal(ids.size, all(/\bid="([\w-]+)"/g).length, 'ids are unique');
  for (const file of readdirSync(root).filter((name) => name.endsWith('.js') && !name.includes('.min.'))) {
    const source = readFileSync(join(root, file), 'utf8');
    const shared = /import \{[^}]*\bel\b[^}]*\} from '\.\/state\.js'/.test(source);
    for (const [, id] of shared ? source.matchAll(/\bel\.([a-zA-Z]\w*)/g) : []) assert.ok(ids.has(id), `${file} uses el.${id}`);
    for (const [, name] of source.matchAll(/\bicon\('([\w-]+)'\)/g)) assert.ok(icons.has(name), `${file} draws ${name}`);
  }
  for (const id of all(/(?:popovertarget|aria-controls|aria-labelledby)="([\w-]+)"/g)) assert.ok(ids.has(id), id);
  for (const name of all(/<use href="#i-([\w-]+)"/g)) assert.ok(icons.has(name), name);
});

// Stands in for the server's event stream, so a test decides what arrives when.
function fakeStream() {
  window.streams = [];
  window.EventSource = class extends EventTarget {
    static OPEN = 1;
    readyState = 1;
    constructor(url) { super(); this.url = url; window.streams.push(this); }
    close() { this.readyState = 2; }
  };
  window.emit = (events) => {
    for (const [name, data] of events) {
      window.streams.at(-1).dispatchEvent(new MessageEvent(name, { data: JSON.stringify(data) }));
    }
  };
}

const focused = (page) => page.evaluate(() => document.activeElement.id);
const paint = (page) => page.evaluate(() => new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done))));
const scroll = (page) => page.evaluate(() => {
  const { scrollTop, scrollHeight, clientHeight } = document.getElementById('viewport');
  return { top: scrollTop, left: scrollHeight - clientHeight - scrollTop };
});

// Everything a picture would have to be checked for: parts outside the window or
// their bar, cut labels, text that is small or hard to read against what is behind it.
function faults() {
  const found = [];
  const colour = (text) => {
    const [r, g, b, a = 1] = text.match(/[\d.]+/g).map(Number);
    return [r, g, b, a];
  };
  const mix = (top, under) => top.slice(0, 3).map((v, i) => v * top[3] + under[i] * (1 - top[3])).concat(1);
  const light = (c) => c.slice(0, 3).map((v) => (v /= 255) <= .04045 ? v / 12.92 : ((v + .055) / 1.055) ** 2.4)
    .reduce((sum, v, i) => sum + v * [.2126, .7152, .0722][i], 0);
  for (const bar of document.querySelectorAll('#topbar, .composer-bar, #runStatus, .trace-bar')) {
    if (bar.scrollWidth > bar.clientWidth + 1) found.push(`${bar.id || bar.className} overflows`);
  }
  for (const node of document.body.querySelectorAll('*')) {
    if (!node.checkVisibility({ opacityProperty: true, visibilityProperty: true, contentVisibilityAuto: true })) continue;
    if (node.closest('math, .sr-only, .slash, :disabled')) continue;
    const box = node.getBoundingClientRect(), css = getComputedStyle(node), svg = node.closest('svg');
    const name = `${node.id || node.getAttribute('class') || node.tagName} "${node.textContent.trim().slice(0, 30)}"`;
    if (!svg && !node.closest('.table-wrap, .code-wrap') && (box.left < -1 || box.right > innerWidth + 1)) found.push('outside the window: ' + name);
    if (node.matches('button') && node.scrollWidth > node.clientWidth + 1 && !node.querySelector('span')) found.push('cut: ' + name);
    if (![...node.childNodes].some((child) => child.nodeType === 3 && child.data.trim())) continue;
    if (!svg && parseFloat(css.fontSize) < 12) found.push('small: ' + name);
    const layers = svg ? [colour(getComputedStyle(node.parentElement.querySelector('rect')).fill)] : [];
    for (let at = node; at && layers.at(-1)?.[3] !== 1; at = at.parentElement) layers.push(colour(getComputedStyle(at).backgroundColor));
    const back = layers.reverse().reduce((under, top) => mix(top, under), [255, 255, 255, 1]);
    const [a, b] = [light(mix(colour(svg ? css.fill : css.color), back)), light(back)].sort((x, y) => y - x);
    if ((a + .05) / (b + .05) < 4.5) found.push(`contrast ${((a + .05) / (b + .05)).toFixed(1)}: ${name}`);
  }
  return found;
}

test('daily use', { timeout: 120_000, concurrency: 4 }, async (t) => {
  const server = start();
  await once(server, 'listening');
  const url = 'http://127.0.0.1:' + server.address().port;
  const browser = await chromium.launch({ executablePath: process.env.CHROMIUM_PATH });
  t.after(async () => {
    await browser.close();
    server.close();
    server.closeAllConnections();
  });

  // Every check has its own page and starts in one session. It fails on any page
  // error. With `stream`, the test itself sends the server's events.
  const checks = [];
  const check = (name, sid, { stream = false } = {}, run) => checks.push(t.test(name, async () => {
    const context = await browser.newContext({ viewport: { width: 1440, height: 900 }, reducedMotion: 'reduce' });
    try {
      const page = await context.newPage();
      page.setDefaultTimeout(8000);
      const errors = [];
      page.on('pageerror', (err) => errors.push(err.stack));
      await page.addInitScript((sid) => sessionStorage.setItem('selected', sid), sid);
      if (stream) await page.addInitScript(fakeStream);
      await page.goto(url);
      const emit = (...events) => page.evaluate((events) => window.emit(events), events);
      const snapshot = (id, more) => emit(['snapshot', { ...fixtures.snapshot(id), ...more }]);
      if (stream) {
        await page.waitForFunction(() => window.streams.length);
        await snapshot(sid);
      }
      await page.waitForSelector('.sess');
      await page.evaluate(() => document.fonts.ready);
      await run(page, { emit, snapshot });
      assert.deepEqual(errors, []);
    } finally {
      await context.close();
    }
  }));

  check('a run streams into the page', 'blank', { stream: true }, async (page, { emit }) => {
    const cancelled = [];
    await page.route('**/api/cancel*', (route) => {
      cancelled.push(route.request().method());
      return route.fulfill({ json: { ok: true } });
    });
    assert.ok(await page.getByRole('heading', { name: 'What shall we work on?' }).isVisible());
    assert.ok(await page.locator('#views').isHidden(), 'nothing to switch between yet');

    const epochMs = Date.now() - 5000;
    const span = (n, start, end) => ({
      runId: 'r', spanId: 's' + n, epochMs, startOffsetMs: start, status: end ? 'done' : 'running', ...(end && { endOffsetMs: end }),
    });
    const running = { running: true, runningPrompt: true, runLabel: 'Thinking...', startedAtMs: epochMs };
    await emit(
      ['run_state', running],
      ['item_add', { item: { id: 'p', entryId: 'p', kind: 'user', text: 'Fix the test.' } }],
      ['item_add', { item: { id: 'a', kind: 'assistant', streaming: true, span: span(1, 0) } }],
    );
    await paint(page);
    const dock = await page.locator('#composerCard').boundingBox();
    assert.equal(Math.round(dock.y + dock.height), 884, 'the composer moved to its place at the bottom');
    assert.ok(await page.locator('.reply').isHidden(), 'a reply without words takes no space');
    assert.match(await page.textContent('#runStatus'), /Thinking….*\ds.*Stop/s);
    assert.match(await page.title(), /^● /);
    assert.ok(await page.locator('#modelSelect').isDisabled());

    // Thoughts show their newest heading while they arrive, then all of them.
    const say = (kind, delta) => emit(['assistant_delta', { id: 'a', kind, delta }]);
    const title = page.locator('.reply .row-arg');
    await say('thought', '**Reading the test**\n\nIt waits for the wrong event.\n\n');
    await paint(page);
    assert.equal(await title.textContent(), 'Reading the test');
    await say('thought', '**Finding the cause**\n\nThe request starts later.');
    await paint(page);
    assert.equal(await title.textContent(), 'Finding the cause');
    await page.click('.reply summary');
    await say('thought', ' Then the row moves.');
    await page.waitForFunction(() => document.querySelector('.thought .md').textContent.includes('Then the row moves.'));
    assert.ok(await title.isHidden(), 'an open thought shows its headings only once');
    await page.click('.reply summary');

    await say('text', 'Found it.\n\n');
    await emit(['assistant_end', { id: 'a', entryId: 'a', span: span(1, 0, 3120) }]);
    assert.equal(await title.textContent(), 'Reading the test · Finding the cause');
    assert.equal(await page.textContent('.reply .time'), '3.12 s');

    // Reads in one round share a row, and say when one failed.
    const read = (n, rest) => ({ id: 'r' + n, kind: 'tool', toolName: 'read', toolReadOnly: true, toolArg: `src/${n}.js`, ...rest });
    await emit(...[1, 2, 3].map((n) => ['item_add', { item: read(n, { span: span('r' + n, 3200) }) }]));
    assert.equal(await page.locator('.group').count(), 1);
    assert.equal(await page.textContent('.group > summary .row-arg'), '1.js, 2.js, 3.js');
    await emit(...[1, 2, 3].map((n) => ['tool_end', { item: read(n, {
      toolDone: true, isError: n === 3, toolOutput: n === 3 ? 'no such file' : 'ok', span: span('r' + n, 3200, 3200 + n * 10),
    }) }]));
    assert.match(await page.textContent('.group > summary'), /1 failed.*30 ms/);

    // Shell output stays folded until someone opens it, then follows its end.
    const bash = (rest) => ({ id: 'b', kind: 'tool', toolName: 'bash', toolCmd: 'npm test', toolArg: 'npm test', ...rest });
    await emit(['item_add', { item: bash({ span: span('b', 3300) }) }], ['tool_update', { id: 'b', output: 'one\n' }]);
    await paint(page);
    const row = page.locator('[data-id=b]');
    assert.equal(await row.locator('.output').count(), 0);
    assert.match(await row.locator('.time').textContent(), /^\d+s$/);
    await row.locator('summary').click();
    await emit(['tool_update', { id: 'b', output: 'one\n' + 'line\n'.repeat(200) + 'last' }]);
    await paint(page);
    assert.ok(await row.locator('.op-body').evaluate((el) => el.scrollHeight - el.clientHeight - el.scrollTop < 2));
    await emit(['tool_end', { item: bash({ toolDone: true, isError: true, toolMeta: 'exit 1 · 2s', toolOutput: 'done', span: span('b', 3300, 5300) }) }]);
    assert.match(await row.locator('summary').textContent(), /Bash.*npm test.*exit 1/);
    assert.equal(await row.locator('.time').textContent(), '2.00 s');

    // Queued messages show up in the strip. Escape stops the run, once.
    await emit(['run_state', { ...running, runLabel: 'Running bash...', queuedCount: 1, queuedPreview: 'Then the docs' }]);
    assert.match(await page.textContent('#runStatus'), /Running bash….*1 queued: Then the docs/s);
    await page.focus('#composer');
    await page.keyboard.press('Escape');
    await page.keyboard.press('Escape');
    assert.equal(await page.textContent('#stripText'), 'Stopping…');
    await emit(['run_state', { running: false, outcome: 'Stopped' }], ['restore_draft', { text: 'Then the docs' }]);
    assert.deepEqual(cancelled, ['POST']);
    assert.ok(await page.locator('#runStatus').isHidden());
    assert.equal(await page.inputValue('#composer'), 'Then the docs');
    assert.ok(await page.locator('#modelSelect').isEnabled());
  });

  check('the page follows the end until you scroll away', 'work', { stream: true }, async (page, { emit }) => {
    const add = (id) => emit(['item_add', { item: { id, kind: 'assistant', streaming: true } }]);
    const say = (id, delta) => emit(['assistant_delta', { id, delta }]);
    const paragraph = 'A paragraph long enough to wrap over more than a single line in the conversation column of this window.\n\n';
    const jump = page.locator('#jumpBtn');
    assert.ok((await scroll(page)).left < 1);
    assert.ok(await jump.isHidden());
    await add('x');
    await say('x', paragraph.repeat(20));
    await page.waitForFunction(() => document.querySelectorAll('[data-id=x] p').length === 20);
    await paint(page);
    assert.ok((await scroll(page)).left < 1, 'follows new text');

    await page.mouse.move(850, 400);
    await page.mouse.wheel(0, -300);
    await jump.waitFor();
    const { top } = await scroll(page);
    await say('x', paragraph.repeat(20));
    await add('y');
    await say('y', 'Next.');
    await page.waitForFunction(() => document.querySelectorAll('[data-id=x] p').length === 40);
    await paint(page);
    assert.equal((await scroll(page)).top, top, 'stays where you read');
    assert.match(await jump.textContent(), /1 new/);
    await jump.click();
    await paint(page);
    assert.ok((await scroll(page)).left < 1);
    assert.ok(await jump.isHidden());

    // Page keys scroll the conversation while the composer keeps the focus.
    await page.focus('#composer');
    await page.keyboard.press('PageUp');
    await jump.waitFor();
    assert.equal(await focused(page), 'composer');
    await page.keyboard.press('PageDown');
    await jump.waitFor({ state: 'hidden' });
  });

  check('sending from an older page of history arrives, then returns to the end', 'history', { stream: true }, async (page, { snapshot }) => {
    const all = Array.from({ length: 300 }, (_, i) => ({
      id: 'h' + i, entryId: 'h' + i, kind: i % 2 ? 'assistant' : 'user', text: `Message ${i}`,
    }));
    await page.route('**/api/history*', (route) => {
      const from = Number(new URL(route.request().url()).searchParams.get('start'));
      return route.fulfill({ json: { items: all.slice(from, from + 120), start: from, total: all.length } });
    });
    const sent = [];
    await page.route('**/api/input*', (route) => {
      sent.push(route.request().postDataJSON().text);
      return route.fulfill({ json: { status: 'started' } });
    });
    const newest = { items: all.slice(180), total: 300 };
    await snapshot('history', newest);
    await page.evaluate(() => document.getElementById('viewport').scrollTo(0, 0));
    const anchor = page.locator('[data-id=h180]');
    const { y } = await anchor.boundingBox();
    await page.getByRole('button', { name: 'Show earlier (180)' }).click();
    await page.getByRole('button', { name: 'Show newer (100)' }).waitFor({ state: 'attached' });
    assert.ok(Math.abs((await anchor.boundingBox()).y - y) < 2, 'the first message on screen stays there');

    const streams = await page.evaluate(() => window.streams.length);
    await page.fill('#composer', 'Go on');
    await page.keyboard.press('Enter');
    await page.waitForFunction((n) => window.streams.length === n + 1, streams);
    await snapshot('history', { items: [...newest.items, { id: 'new', kind: 'user', text: 'Go on' }], total: 301 });
    assert.deepEqual(sent, ['Go on']);
    assert.equal(await page.inputValue('#composer'), '');
    assert.ok((await scroll(page)).left < 1);
    assert.ok(await page.getByText('Go on', { exact: true }).isVisible());
  });

  check('scrolling back through a long session keeps the text steady', 'history', {}, async (page) => {
    await page.waitForFunction(() => document.querySelectorAll('.column > *').length === 120);
    await page.mouse.move(850, 400);
    for (let i = 0; i < 40; i++) {
      const { before, after } = await page.evaluate(async () => {
        const card = [...document.querySelectorAll('.column > *')].find((node) => node.getBoundingClientRect().top > 60);
        const before = card.getBoundingClientRect().top;
        document.getElementById('viewport').scrollBy(0, -160);
        await new Promise((done) => requestAnimationFrame(() => requestAnimationFrame(done)));
        return { before, after: card.getBoundingClientRect().top };
      });
      assert.ok(Math.abs(after - before - 160) < 1, `jumped by ${after - before - 160}px`);
    }
  });

  check('Escape closes the smallest thing first', 'running', { stream: true }, async (page) => {
    let stops = 0;
    await page.route('**/api/cancel*', (route) => {
      stops++;
      return route.fulfill({ json: { ok: true } });
    });
    const open = () => page.evaluate(() => [
      document.getElementById('moreMenu').matches(':popover-open'),
      !document.getElementById('findBar').hidden, !document.getElementById('inspector').hidden,
    ]);
    await page.locator('.op .time').last().click();
    await page.keyboard.press('Control+f');
    await page.keyboard.type('session');
    await page.click('#btnMore');
    assert.deepEqual(await open(), [true, true, true]);
    await page.keyboard.press('Escape');
    assert.deepEqual(await open(), [false, true, true]);
    assert.equal(await focused(page), 'btnMore');
    await page.keyboard.press('Escape');
    assert.deepEqual(await open(), [false, false, true]);
    await page.keyboard.press('Escape');
    assert.deepEqual(await open(), [false, false, false]);
    await page.focus('#composer');
    await page.keyboard.type('/');
    await page.locator('#acMenu').waitFor();
    await page.keyboard.press('Escape');
    assert.ok(await page.locator('#acMenu').isHidden());
    assert.equal(stops, 0);
    await page.keyboard.press('Escape');
    await page.waitForFunction(() => document.getElementById('stripText').textContent === 'Stopping…');
    assert.equal(stops, 1);
  });

  check('typing anywhere reaches the composer, and each session keeps its draft', 'work', {}, async (page) => {
    await page.locator('.reply').last().click();
    await page.keyboard.type('look here');
    assert.equal(await page.inputValue('#composer'), 'look here');
    await page.locator('#filePicker').setInputFiles({
      name: 'shot.png', mimeType: 'image/png',
      buffer: Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64'),
    });
    await page.locator('.attachment').waitFor();
    await page.click('[data-session=welcome] .sess-open');
    await page.waitForFunction(() => document.getElementById('tbSess').textContent.startsWith('How does'));
    assert.equal(await page.inputValue('#composer'), '');
    assert.equal(await page.locator('.attachment').count(), 0);
    assert.equal(await focused(page), 'composer');
    await page.keyboard.press('Alt+ArrowUp'); // The session above it in the list.
    await page.waitForFunction(() => document.getElementById('composer').value === 'look here');
    assert.equal(await page.locator('.attachment').count(), 1);
    assert.equal(await page.locator('.sess-open[aria-current=true]').count(), 1);

    // The preview refuses input. Nothing typed or attached may get lost.
    await page.keyboard.press('Enter');
    await page.locator('#toast.show').waitFor();
    assert.equal(await page.inputValue('#composer'), 'look here');
    assert.equal(await page.locator('.attachment').count(), 1);
    await page.getByRole('button', { name: 'Remove shot.png' }).click();
    assert.equal(await page.locator('.attachment').count(), 0);
  });

  check('earlier prompts are one key away, also right after a reload', 'work', {}, async (page) => {
    const text = () => page.inputValue('#composer');
    await page.keyboard.press('ArrowUp');
    assert.match(await text(), /^The row menu is cut off/);
    await page.keyboard.press('ArrowUp');
    assert.equal(await text(), '!git diff --stat', 'shell commands count too');
    await page.keyboard.press('ArrowUp');
    assert.match(await text(), /^Switching folders leaves/);
    await page.keyboard.press('ArrowUp');
    assert.match(await text(), /^Switching folders leaves/, 'the first one stays');
    for (let i = 0; i < 3; i++) await page.keyboard.press('ArrowDown');
    assert.equal(await text(), '', 'down returns to the draft');
  });

  check('what a compaction dropped steps back, and what it kept does not', 'work', { stream: true }, async (page, { snapshot }) => {
    const items = [
      { id: 'a', entryId: 'a', kind: 'user', text: 'Dropped prompt' },
      { id: 'b', entryId: 'b', kind: 'assistant', text: 'Dropped reply' },
      { id: 'c', entryId: 'c', kind: 'user', text: 'Kept prompt' },
      { id: 'd', entryId: 'd', kind: 'compaction', compactBefore: 1000, compactFirstKeptId: 'c', compactSummary: 'Summary' },
      { id: 'e', entryId: 'e', kind: 'assistant', text: 'Later reply' },
    ];
    await snapshot('work', { items, total: items.length });
    const colours = await page.locator('.prompt-text, .reply > .md').evaluateAll((nodes) => nodes.map((node) => getComputedStyle(node).color));
    assert.equal(colours[0], colours[1]);
    assert.notEqual(colours[1], colours[2]);
    assert.equal(colours[2], colours[3]);
    assert.deepEqual(await page.evaluate(faults), []);
  });

  check('commands and files complete from the keyboard', 'work', {}, async (page) => {
    const sent = [];
    await page.route('**/api/input*', (route) => {
      sent.push(route.request().postDataJSON().text);
      return route.fulfill({ json: { status: 'command' } });
    });
    const box = page.locator('#composer'), menu = page.locator('#acMenu');
    await box.pressSequentially('/mo');
    await page.keyboard.press('Tab');
    assert.equal(await box.inputValue(), '/model ');
    await page.keyboard.type('flash');
    await menu.waitFor();
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    assert.equal(await box.inputValue(), '/model gemini-2.5-flash-lite');
    assert.deepEqual(sent, [], 'the first Enter completes');
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => !document.getElementById('composer').value);
    await box.pressSequentially('Look at @sideb');
    await menu.waitFor();
    await menu.getByRole('option').click();
    assert.equal(await box.inputValue(), 'Look at @internal/web/static/sidebar.js ');

    // Enter that confirms an input method's word is not meant for us.
    assert.ok(await box.evaluate((node) => node.dispatchEvent(new KeyboardEvent('keydown', {
      key: 'Enter', isComposing: true, bubbles: true, cancelable: true,
    }))));
    await page.keyboard.press('Shift+Enter');
    await page.keyboard.type('and explain it');
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => !document.getElementById('composer').value);
    await page.keyboard.press('ArrowUp');
    const text = 'Look at @internal/web/static/sidebar.js \nand explain it';
    assert.equal(await box.inputValue(), text);
    assert.deepEqual(sent, ['/model gemini-2.5-flash-lite', text]);
  });

  check('images arrive by paste and by drop', 'work', {}, async (page) => {
    const give = (type, name, mime) => page.evaluate(([type, name, mime]) => {
      const data = new DataTransfer();
      data.items.add(new File(['x'], name, { type: mime }));
      const event = type === 'paste' ? new ClipboardEvent('paste', { clipboardData: data, bubbles: true, cancelable: true })
        : new DragEvent(type, { dataTransfer: data, bubbles: true, cancelable: true });
      document.getElementById(type === 'paste' ? 'composer' : 'transcript').dispatchEvent(event);
      return event.defaultPrevented;
    }, [type, name, mime]);
    assert.ok(await give('paste', 'a.png', 'image/png'));
    assert.ok(await give('dragover', 'b.webp', 'image/webp'));
    assert.ok(await page.locator('#composerCard.drop').isVisible());
    assert.ok(await give('drop', 'b.webp', 'image/webp'));
    assert.equal(await page.locator('.drop').count(), 0);
    assert.equal(await page.locator('.attachment').count(), 2);
    assert.ok(await page.locator('#sendBtn').isEnabled(), 'an image needs no text');
    assert.ok(await give('drop', 'c.pdf', 'application/pdf'), 'the browser never opens a dropped file');
    await page.locator('#toast.show').waitFor();
    assert.equal(await page.locator('.attachment').count(), 2);
  });

  check('rows open on a click, and dragging over one selects its text', 'work', {}, async (page) => {
    const row = page.locator('.op').filter({ hasText: 'popover.js' });
    const details = row.locator('details');
    const arg = await row.locator('.row-arg').boundingBox();
    await page.mouse.move(arg.x + 4, arg.y + 8);
    await page.mouse.down();
    await page.mouse.move(arg.x + 90, arg.y + 8, { steps: 4 });
    await page.mouse.up();
    assert.ok(await page.evaluate(() => getSelection().toString().length > 3));
    assert.equal(await details.getAttribute('open'), null);
    await row.locator('summary').click();
    assert.equal(await details.getAttribute('open'), '');
    await row.locator('.output').waitFor();

    // A command too long for its row moves into the body instead of showing twice.
    const long = page.locator('.op').filter({ hasText: 'go test ./internal/web/ && node' });
    await long.locator('summary').click();
    await long.locator('.output').waitFor();
    assert.equal(await long.locator('.row-arg').isVisible(), !(await long.locator('.command').count()));

    // Reads show their files once: as names while folded, as paths when open.
    const group = page.locator('.group').first();
    assert.ok(await group.locator('> summary .row-arg').isVisible());
    await group.locator('> summary').click();
    assert.ok(await group.locator('> summary .row-arg').isHidden());
    assert.equal(await group.locator('.op').count(), 4);
  });

  check('find walks through folded matches and gives the focus back', 'work', {}, async (page) => {
    const count = (pattern) => page.waitForFunction((source) =>
      new RegExp(source).test(document.getElementById('findCount').textContent), pattern.source);
    await page.focus('#composer');
    await page.keyboard.press('Control+f');
    await page.keyboard.type('strictly equal'); // Only in folded shell output.
    await count(/^1 \/ 1$/);
    await page.locator('.output').filter({ hasText: 'strictly equal' }).waitFor();
    await page.fill('#findInput', 'sidebar');
    await count(/^(\d+) \/ \1$/);
    await page.keyboard.press('Enter');
    await count(/^1 \//); // It wraps around.
    await page.keyboard.press('Shift+Enter');
    await count(/^(\d+) \/ \1$/);
    await page.fill('#findInput', 'nowhere to be found');
    await count(/^No matches$/);
    await page.keyboard.press('Escape');
    assert.equal(await focused(page), 'composer');
  });

  check('console, timeline and graph share one selection', 'work', {}, async (page) => {
    const edit = page.locator('.op').filter({ hasText: 'sidebar.js' }).filter({ hasText: '+11' });
    const id = await edit.getAttribute('data-id');
    await edit.locator('.time').click();
    assert.deepEqual(await page.locator('#inspectTabs button').allTextContents(), ['Diff', 'Details']);
    await page.click('[data-view=timeline]');
    const selected = page.locator('.trace-row[aria-pressed=true]');
    assert.equal(await selected.getAttribute('data-target'), id, 'the timeline opens the run of the selected event');
    await selected.press('ArrowDown');
    assert.match(await page.textContent('#inspectTarget'), /app\.js/);
    await page.click('[data-view=graph]');
    const node = page.locator('#dag [aria-pressed=true]');
    assert.match(await node.getAttribute('aria-label'), /^Edit, internal\/web\/static\/app\.js/);
    const [graph, box] = [await page.locator('#dag').boundingBox(), await node.boundingBox()];
    assert.ok(box.y >= graph.y && box.y + box.height <= graph.y + graph.height, 'the selected node is in view');
    await node.focus();
    await page.keyboard.press('0');
    await page.waitForFunction(() => parseInt(document.getElementById('zoomValue').textContent) < 100);
    await page.click('#zoomValue');
    await page.waitForFunction(() => document.getElementById('zoomValue').textContent === '100%');

    // Failures keep the events that led to them.
    await page.click('[data-view=timeline]');
    const rows = await page.locator('.trace-row').count();
    await page.click('#errorsOnly');
    const kept = await page.locator('.trace-row').count();
    assert.ok(kept > 1 && kept < rows);
    assert.equal(await page.locator('.trace-row[data-phase=Failed]').count(), 1);
    await page.click('#closeInspector');
    assert.equal(await page.locator('.trace-row[aria-pressed=true]').count(), 0);
    await page.click('[data-view=console]');
    assert.equal(await page.locator('.time[aria-pressed=true]').count(), 0);
  });

  check('half a screen shows an event next to where it came from', 'work', {}, async (page) => {
    await page.setViewportSize({ width: 960, height: 700 });
    const inside = async (locator, area) => {
      const [box, bounds] = [await locator.boundingBox(), await page.locator(area).boundingBox()];
      return box.y >= bounds.y && box.y + box.height <= bounds.y + bounds.height;
    };
    const time = page.locator('.time').last();
    await time.click();
    assert.ok(await inside(time, '#viewport'));
    for (const [view, area] of [['timeline', '#timeline'], ['graph', '#dag']]) {
      await page.click(`[data-view=${view}]`);
      assert.ok(await inside(page.locator(`${area} [aria-pressed=true]`), area), view);
    }
    const top = (selector) => page.locator(selector).evaluate((node) => node.getBoundingClientRect().top);
    assert.ok(await top('#inspector') > await top('.stage') && await top('#composerCard') > await top('#inspector'));
    const { height } = await page.locator('#inspector').boundingBox();
    await page.locator('#inspectorLift').press('ArrowDown');
    assert.equal((await page.locator('#inspector').boundingBox()).height, Math.min(height, 304));

    // A node half out of view moves into it, and the click still counts.
    await page.click('#closeInspector');
    await page.click('#zoomValue');
    await page.locator('#dag').hover();
    await page.mouse.wheel(0, 40);
    await paint(page);
    const first = page.locator('#dag [data-target]').first();
    const box = await first.boundingBox(), graph = await page.locator('#dag').boundingBox();
    assert.ok(box.y < graph.y && box.y + box.height > graph.y);
    await page.mouse.click(box.x + 20, graph.y + 8);
    await paint(page);
    assert.equal(await first.getAttribute('aria-pressed'), 'true');
    assert.ok(await inside(first, '#dag'));
  });

  for (const [width, height] of [[720, 600], [960, 1040], [1280, 720], [1920, 1080]]) {
    check(`everything fits and reads well at ${width} × ${height}`, 'work', {}, async (page) => {
      await page.setViewportSize({ width, height });
      for (const view of ['console', 'timeline', 'graph']) {
        await page.click(`[data-view=${view}]`);
        await paint(page);
        assert.deepEqual(await page.evaluate(faults), [], view);
      }
      await page.locator('#dag [data-target]').nth(1).click();
      assert.deepEqual(await page.evaluate(faults), [], 'inspector');
      await page.click('[data-view=console]');
      await page.evaluate(() => { document.getElementById('viewport').scrollTop = 0; });
      await page.fill('#composer', '!!git status');
      await paint(page);
      assert.deepEqual(await page.evaluate(faults), [], 'start of the conversation');
    });
  }
  for (const sid of ['running', 'waiting', 'failed', 'blank']) {
    check(`everything fits and reads well in the ${sid} session`, sid, {}, async (page) => {
      await page.setViewportSize({ width: 960, height: 700 });
      assert.deepEqual(await page.evaluate(faults), []);
    });
  }

  check('the focus never stays on something that went away', 'work', { stream: true }, async (page, { emit }) => {
    // The event was opened in the graph. By the time it closes, the console is back.
    await page.click('[data-view=graph]');
    await page.locator('#dag [data-target]').first().click();
    await page.click('[data-view=console]');
    await page.click('#closeInspector');
    assert.equal(await focused(page), 'composer');

    // A run starts while the model menu is open. Its button is disabled now.
    await page.click('#modelSelect');
    await emit(['run_state', { running: true, startedAtMs: Date.now() }]);
    assert.ok(await page.locator('#modelMenu').isHidden());
    assert.equal(await focused(page), 'composer');
    await emit(['run_state', { running: false, outcome: 'Done' }]);

    // The row that opened a dialog is gone when the dialog closes.
    const row = page.locator('[data-session=release]');
    await row.hover();
    await row.locator('.sess-more').click();
    await page.click('#rowMenu [data-action=delete]');
    assert.equal(await page.evaluate(() => document.activeElement.textContent), 'Cancel');
    await row.evaluate((node) => node.remove());
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.activeElement.id === 'composer');
  });

  check('pointing at something never moves anything', 'work', {}, async (page) => {
    const visit = async () => {
      const spots = await page.evaluate(() => {
        window.parts = [...document.body.querySelectorAll('*')].filter((node) => !node.closest('.sprite'));
        window.place = () => parts.map((node) => {
          const { x, y, width, height } = node.getBoundingClientRect();
          return [x, y, width, height].map(Math.round).join();
        });
        window.before = place();
        return parts.filter((node) => node.matches('button, summary, .prompt, .reply, input, [data-target]')).map((node) => {
          const { x, y, width, height } = node.getBoundingClientRect();
          return [x + width / 2, y + Math.min(height / 2, 14)];
        }).filter(([x, y]) => x > 0 && y > 0 && y < innerHeight);
      });
      for (const spot of spots) {
        await page.mouse.move(...spot);
        assert.deepEqual(await page.evaluate(() => {
          const now = place();
          return parts.filter((_, i) => now[i] !== before[i]).map((node) => node.outerHTML.slice(0, 90));
        }), [], `at ${spot}`);
      }
      return spots.length;
    };
    assert.ok(await visit() > 40);
    await page.click('[data-view=timeline]');
    await page.locator('.trace-row').first().click();
    assert.ok(await visit() > 30);
  });

  check('a folder is chosen like in a shell', 'work', {}, async (page) => {
    await page.click('#chooseCwd');
    const rows = page.locator('#cwdFolders button');
    await rows.first().waitFor();
    assert.equal(await rows.count(), 48, 'long lists load in pages');
    assert.equal(await focused(page), 'cwdPath');
    await page.keyboard.type('0042');
    assert.deepEqual(await rows.allTextContents(), ['project-0042']);
    const path = (value) => page.waitForFunction((value) => document.getElementById('cwdPath').value === value, value);
    await page.keyboard.press('ArrowDown');
    await page.keyboard.press('Enter');
    await path('/projects/pi-go/project-0042/');
    assert.equal(await page.textContent('#cwdFolders'), 'No folders in here');
    assert.equal(await focused(page), 'cwdPath');
    await page.click('#cwdUp');
    await page.waitForFunction(() => document.querySelectorAll('#cwdFolders button').length === 48);

    // Enter and Tab complete the highlighted name. A name that starts with it wins.
    await page.click('#cwdUp');
    await path('/projects/');
    await page.keyboard.type('p');
    assert.deepEqual(await rows.allTextContents(), ['pi-go', 'api-gateway']);
    await page.keyboard.press('Tab');
    await path('/projects/pi-go/');
    await page.keyboard.type('0007');
    await page.keyboard.press('Enter');
    await path('/projects/pi-go/project-0007/');
    await page.keyboard.press('Tab');
    assert.equal(await focused(page), 'cwdUp', 'with nothing to complete, Tab moves on');

    // Up also leads out of a folder that does not exist. Saying so moves nothing.
    const { y } = await page.locator('#cwdPath').boundingBox();
    await page.fill('#cwdPath', '/projects/typo/');
    await page.getByRole('alert').getByText('/projects/typo does not exist').waitFor();
    assert.equal((await page.locator('#cwdPath').boundingBox()).y, y);
    await page.click('#cwdUp');
    await path('/projects/');
    assert.equal(await rows.count(), 2);

    // A path the server resolves is listed once, and completes to its full form.
    let requests = 0;
    page.on('request', (request) => { requests += request.url().includes('/api/directories'); });
    await page.fill('#cwdPath', '~/');
    await page.waitForTimeout(500);
    assert.equal(requests, 1);
    await page.keyboard.type('pi');
    assert.deepEqual(await rows.allTextContents(), ['pi-go', 'api-gateway']);
    await page.keyboard.press('Tab');
    await path('/projects/pi-go/');
    await page.fill('#cwdPath', '/projects/');
    await rows.getByText('api-gateway').waitFor();

    // A whole name starts a session there. The preview refuses, and says so in place.
    await page.keyboard.type('pi-go');
    await page.keyboard.press('Enter');
    await page.getByText('Read-only preview').waitFor();
    assert.ok(await page.locator('#cwdDialog').isVisible());
    await page.keyboard.press('Escape');
    assert.equal(await focused(page), 'chooseCwd');
  });

  check('the sidebar and the shortcuts dialog answer to the keyboard', 'work', {}, async (page) => {
    // On many keyboards the slash is a shifted key.
    await page.evaluate(() => document.activeElement.dispatchEvent(
      new KeyboardEvent('keydown', { key: '/', ctrlKey: true, shiftKey: true, bubbles: true })));
    assert.ok(await page.locator('#shortcuts').isVisible());
    assert.equal(await page.locator('#shortcuts :focus-visible').count(), 0, 'opening highlights no button');
    await page.keyboard.press('Escape');
    assert.equal(await focused(page), 'composer');

    await page.keyboard.press('Control+b');
    assert.ok(await page.locator('#sidebar').isHidden());
    await page.keyboard.press('Control+k');
    assert.ok(await page.locator('#sidebar').isVisible());
    assert.equal(await focused(page), 'sbSearch');
    await page.keyboard.type('checklist');
    await page.waitForFunction(() => document.querySelectorAll('.sess').length === 1);
    await page.keyboard.press('Enter');
    await page.waitForFunction(() => document.getElementById('tbSess').textContent === 'Release checklist');
    assert.equal(await page.inputValue('#sbSearch'), '');

    // Rename in place. Escape keeps the old name.
    const row = page.locator('[data-session=release]');
    await row.hover();
    await row.locator('.sess-more').click();
    await page.click('#rowMenu [data-action=rename]');
    assert.ok(await page.locator('.sess-rename').evaluate((input) => input === document.activeElement));
    await page.keyboard.type('Something else');
    await page.keyboard.press('Escape');
    assert.equal(await row.locator('.sess-name').textContent(), 'Release checklist');

    const splitter = page.getByRole('separator', { name: 'Resize sidebar' });
    const width = async () => (await page.locator('#sidebar').boundingBox()).width;
    const initial = await width();
    await splitter.press('ArrowRight');
    assert.equal(await width(), initial + 16);
    await splitter.dblclick();
    assert.equal(await width(), initial);
  });

  check('a lost connection is said once and holds back writes', 'work', { stream: true }, async (page, { snapshot }) => {
    await page.route('**/api/ping*', (route) => route.abort());
    await page.evaluate(() => {
      const stream = window.streams.at(-1);
      stream.readyState = 0;
      stream.onerror();
    });
    await page.waitForFunction(() => /waiting for pi/i.test(document.getElementById('stripText').textContent));
    await page.fill('#composer', 'Keep this');
    assert.ok(await page.locator('#sendBtn').isDisabled());
    await page.getByRole('button', { name: 'Reconnect' }).click();
    await page.waitForFunction(() => window.streams.length === 2);
    await snapshot('work');
    assert.ok(await page.locator('#runStatus').isHidden());
    assert.ok(await page.locator('#sendBtn').isEnabled());
    assert.equal(await page.inputValue('#composer'), 'Keep this');
  });

  await Promise.all(checks);
});
