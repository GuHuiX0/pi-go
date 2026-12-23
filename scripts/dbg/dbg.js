// Exercise the UI through its public controls. No test hooks in the application.
const preview = document.querySelector('#preview');
const run = document.querySelector('#run');
const status = document.querySelector('#status');
const frame = () => new Promise((resolve) => requestAnimationFrame(resolve));

async function until(ready, description) {
  const deadline = performance.now() + 5000;
  while (!ready()) {
    if (performance.now() > deadline) throw new Error('Timed out waiting for ' + description);
    await frame();
  }
  // Allow at least one paint opportunity after the target DOM state.
  await frame();
  await frame();
}

async function benchmark(report) {
  const { results, errors } = report;
  const check = (ok, message) => { if (!ok && !errors.includes(message)) errors.push(message); };
  const elapsed = (start) => Math.round((performance.now() - start) * 10) / 10;
  async function measure(name, action, cleanup) {
    const samples = [];
    for (let i = 0; i < 5; i++) {
      const start = performance.now();
      await action();
      samples.push(elapsed(start));
      await cleanup();
      await frame();
    }
    results[name] = samples.sort((a, b) => a - b)[2] + ' ms';
  }

  // Start each run from the same snapshot, regardless of manual preview use.
  sessionStorage.removeItem('selected');
  const original = preview.contentDocument;
  preview.src = '/';
  const $ = (selector) => preview.contentDocument.querySelector(selector);
  await until(() => preview.contentDocument !== original && $('.reply') && $('.sess'), 'snapshot');
  const win = preview.contentWindow;
  const doc = win.document;
  report.viewport = win.innerWidth + ' × ' + win.innerHeight;
  await doc.fonts.ready;
  results['Conversation ready'] = Math.round(win.performance.now()) + ' ms';
  const assets = win.performance.getEntriesByType('resource').filter((e) => e.name.includes('/static/'));
  const bytes = (ext) => assets.filter((e) => e.name.endsWith(ext)).reduce((sum, e) => sum + e.decodedBodySize, 0);
  results['Initial JavaScript'] = (bytes('.js') / 1024).toFixed(1) + ' KiB';
  results['Initial CSS'] = (bytes('.css') / 1024).toFixed(1) + ' KiB';
  results['Initial fonts'] = (bytes('.woff2') / 1024).toFixed(1) + ' KiB';
  check(!assets.some((e) => /\/(highlight|katex)\.min\.js$/.test(e.name)), 'An optional renderer loaded at startup.');
  check(bytes('.js') > 0 && bytes('.js') < 200 * 1024, 'Initial JavaScript exceeded the 200 KiB budget or was unavailable.');
  check(bytes('.css') > 0 && bytes('.css') <= 48 * 1024, 'Initial CSS exceeded the 48 KiB budget or was unavailable.');
  check([...doc.fonts].every((font) => font.status !== 'error'), 'A local font failed to load.');
  check(bytes('.woff2') > 0 && bytes('.woff2') <= 64 * 1024, 'Initial fonts exceeded the 64 KiB budget or were unavailable.');
  check($('#topbar').scrollWidth <= $('#topbar').clientWidth + 1, 'Header overflows the window.');
  const button = $('#sendBtn').getBoundingClientRect();
  check(button.right <= win.innerWidth && button.bottom <= win.innerHeight, 'Send is clipped.');

  for (const [key, label] of [['model', 'Model menu'], ['thinking', 'Thinking menu']]) {
    const trigger = $('#' + key + 'Select');
    const menu = $('#' + key + 'Menu');
    await measure(label, async () => {
      trigger.click();
      await until(() => menu.matches(':popover-open'), label);
      const rect = menu.getBoundingClientRect();
      check(rect.left >= 0 && rect.right <= win.innerWidth && rect.top >= 0 && rect.bottom <= win.innerHeight,
        label + ' is clipped.');
      check(menu.querySelectorAll('[aria-checked="true"]').length === 1, label + ' has no unique selection.');
    }, () => menu.hidePopover());
  }

  await measure('Inspector', async () => {
    $('.reply .time').click();
    await until(() => !$('#inspector').hidden && $('#inspectBody').textContent, 'event');
    check($('#inspectBody').scrollWidth <= $('#inspectBody').clientWidth, 'Inspector overflows horizontally.');
  }, () => $('#closeInspector').click());

  await measure('Folder picker · 2,000 folders', async () => {
    $('#chooseCwd').click();
    await until(() => $('#cwdFolders button'), 'folder rows');
    const rows = $('#cwdFolders').childElementCount;
    results['Initial folder rows'] = rows;
    check(rows === 48, 'Folder list did not render a single batch.');
    check($('#cwdUse').getBoundingClientRect().bottom <= win.innerHeight, 'Folder actions are clipped.');
  }, () => $('#cwdCancel').click());

  const input = $('#composer');
  function type(value) {
    input.focus();
    input.value = value;
    input.dispatchEvent(new win.Event('input', { bubbles: true }));
  }
  await measure('Slash commands', async () => {
    type('/');
    await until(() => $('#acMenu:not([hidden]) [role="option"]'), 'suggestions');
  }, () => type(''));

  async function switchTo(id, count) {
    if ($('#sidebar').hidden) $('#btnSidebar').click();
    const target = '[data-session="' + id + '"] .sess-open';
    if (!$(target)) await until(() => $(target), 'session list');
    $(target).click();
    await until(() => $('#transcript').childElementCount === count && !$('#viewport').inert, id);
  }
  await measure('Open history · 120 messages', () => switchTo('history', 120), () => switchTo('welcome', 2));
  await switchTo('history', 120);
  await measure('Timeline · 120 events', async () => {
    $('[data-view="timeline"]').click();
    await until(() => !$('#trace').hidden && doc.querySelectorAll('.trace-row').length === 120, 'timeline rows');
  }, () => $('[data-view="console"]').click());
  await measure('SSE · 100 Markdown updates', async () => {
    await switchTo('stream', 1);
    await until(() => $('#life').textContent === 'Done' && $('.reply .acts button'), 'stream completion');
    check(doc.querySelectorAll('.reply .md strong').length === 100, 'Incomplete streamed Markdown.');
  }, () => switchTo('welcome', 2));
}

run.onclick = async () => {
  run.disabled = true;
  preview.inert = true;
  window.report = null;
  status.textContent = 'Testing…';
  const report = { results: {}, errors: [] };
  try {
    await benchmark(report);
  } catch (err) {
    report.errors.push(err.message);
  } finally {
    run.disabled = false;
    preview.inert = false;
  }
  status.textContent = report.errors.length ? 'Checks failed' : 'Checks passed';
  document.querySelector('#summary').textContent = [report.viewport, status.textContent].filter(Boolean).join(' · ');
  document.querySelector('#errors').textContent = report.errors.join('\n');
  const body = document.querySelector('tbody');
  body.replaceChildren();
  for (const [label, value] of Object.entries(report.results)) {
    const row = body.insertRow();
    row.insertCell().textContent = label;
    row.insertCell().textContent = value;
  }
  document.querySelector('dialog').showModal();
  window.report = report;
};
