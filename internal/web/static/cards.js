// Transcript cards. Prompts and replies are prose. Everything the agent did
// shares one row: what ran, on what, what came of it, and how long it took.
import { el, state, icon, copyText, fmtElapsed, showToast } from './state.js';
import { get, post, scoped } from './api.js';
import { escHtml, flushIncrementalMarkdown, renderMarkdown } from './markdown.js';
import { countDiffStats, moreButton, moreLines, mountDiff } from './diff.js';
import { openImage, openModal } from './modal.js';
import { prefill } from './composer.js';
import { DURATION, detail, finalTime, isPathTool, phase, thoughtTitle, time as formatTime, title, toolPath } from './spans.js';

// --- Text blocks ---

const TEXT_LINES = 250;

// Lay out the first screens of long output. The rest is one click away.
export function mountText(parent, text, className) {
  let cut = -1, lines = 1;
  for (let at = text.indexOf('\n'); at !== -1 && at + 1 < text.length; at = text.indexOf('\n', at + 1)) {
    if (lines++ === TEXT_LINES) cut = at;
  }
  const pre = document.createElement('pre');
  pre.className = className;
  pre.textContent = cut < 0 ? text : text.slice(0, cut);
  parent.append(pre);
  if (cut >= 0) {
    parent.append(moreButton(moreLines(lines - TEXT_LINES), () => pre.firstChild.appendData(text.slice(cut))));
  }
  return pre;
}

export function copyButton(label, text) {
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'icon-btn copy';
  button.title = button.ariaLabel = label;
  button.innerHTML = icon('copy');
  button.addEventListener('click', () => copyText(text(), button));
  return button;
}

// --- The right edge of a card: actions on hover, then its time ---

const COPY = ['copy', 'copy', 'Copy message'];
const ACTIONS = {
  user: [COPY, ['rewind', 'edit', 'Edit and resend'], ['branch', 'branch', 'Branch from before this message']],
  assistant: [COPY, ['rewind', 'rewind', 'Rewind to here'], ['branch', 'branch', 'Branch from here']],
};
ACTIONS.bash = ACTIONS.compaction = ACTIONS.assistant.slice(1);

function buildAside({ item, node, refs }) {
  const aside = document.createElement('div');
  aside.className = 'aside';
  aside.innerHTML = '<div><span class="acts"></span></div>';
  refs.acts = aside.querySelector('.acts');
  if (item.kind !== 'user') {
    aside.firstChild.insertAdjacentHTML('beforeend',
      `<button type="button" class="time" data-inspect="${escHtml(item.id)}" aria-pressed="false">${icon('panel')}<span></span></button>`);
    refs.time = aside.querySelector('.time');
  }
  node.append(aside);
}

// Only a saved, finished entry can be rewound to or branched from.
function syncActions({ item, refs }) {
  if (!refs.acts) return;
  const available = item.entryId && phase(item) !== 'Running' ? ACTIONS[item.kind] || [] : [];
  refs.acts.innerHTML = available.filter(([act]) => act !== 'copy' || item.text).map(([act, glyph, label]) =>
    `<button type="button" class="icon-btn" data-act="${act}" title="${label}" aria-label="${label}">${icon(glyph)}</button>`).join('');
}

// The time doubles as the way into the inspector. A running row counts up.
function syncTime({ item, refs }) {
  if (!refs.time) return;
  const live = item.kind !== 'assistant' && item.span && phase(item) === 'Running';
  if (live) refs.time.dataset.since = item.span.epochMs + item.span.startOffsetMs;
  else delete refs.time.dataset.since;
  const text = live ? fmtElapsed(Date.now() - refs.time.dataset.since) : finalTime(item);
  refs.time.lastChild.textContent = text;
  refs.time.title = 'Inspect';
  refs.time.ariaLabel = ['Inspect ' + title(item), text].filter(Boolean).join(', ');
}

export function tickTimes(now) {
  for (const time of el.transcript.querySelectorAll('.time[data-since]')) {
    time.lastChild.textContent = fmtElapsed(now - time.dataset.since);
  }
}

// --- Rewind and branch ---

const locked = () => state.switching || state.runState.running;

async function branch(entryId, mode) {
  if (locked()) return;
  const sid = state.sid;
  try {
    const { sessionId, restoredText } = await post('/api/activate', { action: 'fork', entryId, mode });
    if (sid === state.sid && !sessionId) prefill(restoredText);
  } catch (err) {
    showToast(err.message);
  }
}

async function rewind(entryId, mode) {
  if (locked()) return;
  const sid = state.sid;
  try {
    const { restoredText } = await post('/api/turns/rewind', { entryId, mode });
    if (sid !== state.sid) return;
    prefill(restoredText);
    el.composer.focus();
  } catch (err) {
    showToast(err.message);
  }
}

async function confirmRewind({ entryId, kind }, mode) {
  if (locked()) return;
  const sid = state.sid;
  try {
    const { removedEntries, hadSideEffects } = await post('/api/turns/rewind/preview', { entryId, mode });
    if (sid !== state.sid || locked()) return;
    if (!removedEntries) return showToast('Already at the latest turn.');
    const edit = kind === 'user';
    const count = `${removedEntries} ${removedEntries === 1 ? 'entry' : 'entries'}`;
    openModal({
      title: edit ? 'Edit and resend?' : 'Rewind to here?',
      body: edit ? `This removes the prompt and everything after it (${count}). Your text returns to the composer.`
        : `This removes everything after this point (${count}).`,
      warn: hadSideEffects && 'File edits and shell commands are not undone.',
      buttons: [
        { label: 'Branch instead', apart: true, onClick: () => branch(entryId, mode) },
        { label: 'Cancel' },
        { label: edit ? 'Edit' : 'Rewind', variant: 'danger', onClick: () => rewind(entryId, mode) },
      ],
    });
  } catch (err) {
    showToast(err.message);
  }
}

export function runAction(button, { item }) {
  // A prompt is replaced. Anything else stays, and later entries go.
  const mode = item.kind === 'user' ? 'before' : 'after';
  switch (button.dataset.act) {
    case 'copy': return copyText(item.text, button);
    case 'rewind': return confirmRewind(item, mode);
    case 'branch': return branch(item.entryId, mode);
  }
}

// --- Prompts and notices ---

const PROMPT_LINES = 16, PROMPT_CHARS = 2000;
const RICH = /`{3}|~{3}|\$|\\(?:\(|\[)|^(?: {4}| {0,3}\t)/m;

function buildPrompt(rec) {
  const { item, node } = rec;
  node.className = 'prompt';
  node.role = 'group';
  node.ariaLabel = 'You';
  if (item.text) {
    const text = document.createElement('div');
    text.className = 'prompt-text';
    // Show prompts exactly as typed, except for code and math.
    const html = RICH.test(item.text) ? renderMarkdown(item.text) : '';
    if (/class="(?:code-wrap|katex)"/.test(html)) {
      text.classList.add('md');
      text.innerHTML = html;
    } else {
      text.textContent = item.text;
    }
    node.append(text);
    // A pasted log shouldn't push the conversation away.
    if (item.text.length > PROMPT_CHARS || item.text.split('\n', PROMPT_LINES + 1).length > PROMPT_LINES) {
      text.classList.add('clamped');
      node.append(moreButton('Show full message', () => text.classList.remove('clamped')));
    }
  }
  if (item.imageRefs?.length) {
    const strip = document.createElement('div');
    strip.className = 'thumbs';
    strip.append(...item.imageRefs.map(thumb));
    node.append(strip);
  }
  buildAside(rec);
}

function thumb({ url, label }) {
  const name = label || 'Image';
  const missing = document.createElement('span');
  missing.className = 'thumb missing';
  missing.textContent = name;
  if (!url) return missing;
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'thumb';
  button.title = name;
  const img = document.createElement('img');
  img.loading = 'lazy';
  img.alt = name;
  img.src = scoped(url);
  img.addEventListener('error', () => button.replaceWith(missing));
  button.append(img);
  button.addEventListener('click', () => openImage(img.src, name));
  return button;
}

function buildNotice({ item, node }) {
  node.className = 'notice';
  node.classList.toggle('bad', Boolean(item.isError));
  node.textContent = item.text || '';
}

// --- Replies ---

const LEAD = `<span class="lead">${icon('right')}</span>`;
const BLOCKS = '<div class="md-blocks"></div><div class="md-tail"></div>';

function markdownTarget(root) {
  const [mdBlocks, mdTail] = root.children;
  return {
    mdBlocks, mdTail, committedOffset: 0, scanPos: 0, scannedLength: 0, lastTailText: '', lastTailPaintAt: 0,
    tailTimer: null, liveCodeEl: null, liveCodeStart: 0, liveCodeFenceLen: 0, liveCodeRendered: 0,
  };
}

function buildReply(rec) {
  const { item, node, refs } = rec;
  node.className = 'reply';
  node.role = 'group';
  node.ariaLabel = 'Agent';
  node.innerHTML =
    `<details class="thought"><summary class="row">${LEAD}<span class="row-name">Thinking</span><span class="row-arg"></span></summary>` +
    `<div class="md">${BLOCKS}</div></details><div class="md">${BLOCKS}</div>`;
  refs.details = node.firstChild;
  refs.details.open = state.showThinking;
  refs.excerpt = node.querySelector('.row-arg');
  refs.thought = markdownTarget(refs.details.lastChild);
  refs.text = markdownTarget(node.lastChild);
  // Timers inside the Markdown stream read the latest thought, not a copy.
  refs.thinking = {
    get text() { return rec.item.thought; },
    get streaming() { return rec.item.streaming; },
  };
  refs.details.addEventListener('toggle', () => syncReply(rec));
  buildAside(rec);
  syncReply(rec);
}

// A model call that only requested tools has nothing to say, so it takes no
// space. One that only thought first is a single row, like the tools after it.
export function syncReply({ item, node, refs }) {
  node.classList.toggle('silent', !item.text && !item.thought);
  node.classList.toggle('brief', Boolean(!item.text && item.thought));
  refs.details.hidden = !item.thought;
  if (item.thought) {
    const name = thoughtTitle(item);
    if (refs.excerpt.textContent !== name) refs.excerpt.textContent = name;
    if (refs.details.open) flushIncrementalMarkdown(refs.thinking, refs.thought);
  }
  flushIncrementalMarkdown(item, refs.text);
  if (item.stopReason === 'length' && !item.streaming && !refs.cut) {
    refs.cut = document.createElement('p');
    refs.cut.className = 'cut';
    refs.cut.textContent = 'Cut off at the output limit.';
    refs.acts.closest('.aside').before(refs.cut);
  }
}

// --- Rows: tools, shell commands and compactions ---

const LONG_COMMAND = 88; // What a full-width row can show.
const isDone = (item) => item.kind === 'compaction' || Boolean(item.toolDone || item.bashDone);
const output = (item) => (item.kind === 'bash' ? item.bashOutput : item.toolOutput) || '';

function buildRow(rec, expand) {
  const { item, node, refs } = rec;
  const what = detail(item), path = isPathTool(item);
  const style = path ? ' mono path' : item.kind === 'compaction' ? '' : ' mono';
  node.className = 'op';
  node.innerHTML = `<details><summary class="row">${LEAD}<span class="row-name">${escHtml(title(item))}</span>` +
    `<span class="row-arg${style}" title="${escHtml(item.toolCmd || item.toolArg || item.bashCmd || '')}">` +
    // A long path loses its start, so the file name stays readable.
    `${path ? `<bdi dir="ltr">${escHtml(what)}</bdi>` : escHtml(what)}</span><span class="row-note"></span></summary>` +
    `<div class="op-body" tabindex="0" role="group" aria-label="${escHtml(title(item))} output"></div></details>`;
  refs.details = node.firstChild;
  refs.body = refs.details.lastChild;
  refs.note = node.querySelector('.row-note');
  buildAside(rec);
  if (!isDone(item)) trackTail(refs);

  refs.details.firstChild.addEventListener('click', () => { refs.toggled = true; });
  refs.details.addEventListener('toggle', () => {
    if (!refs.details.open || refs.filled) return;
    fillBody(rec);
    if (!isDone(rec.item)) pinTail(refs);
  });
  refs.details.open = expand || opensItself(item);
  if (refs.details.open) fillBody(rec);
}

// Changes and failures are worth reading at once. Shell output waits for a click.
function opensItself(item) {
  return item.kind === 'tool' && item.toolName !== 'bash' && !item.deferred &&
    Boolean(item.toolDiff || item.isError || (!item.toolDone && item.toolOutput));
}

const COMPACTED = { auto: 'context was nearly full', overflow: 'context was full' };

// What came of it, without anything the row already says.
export function noteHtml(item) {
  const parts = [];
  const add = (text, tone = '') => parts.push(`<span class="${tone}">${escHtml(text)}</span>`);
  const meta = (item.toolMeta || '').split(' · ').filter((part) => part && !DURATION.test(part));
  const exit = item.bashExitCode ? 'exit ' + item.bashExitCode : meta.find((part) => part.startsWith('exit '));
  const status = phase(item);
  if (status === 'Failed') add(exit || 'failed', 'bad');
  if (status === 'Stopped' || status === 'Queued') add(status.toLowerCase());
  if (item.toolDiff) {
    const { added, removed } = countDiffStats(item.toolDiff);
    if (added) add('+' + added, 'good');
    if (removed) add('−' + removed, 'bad');
  } else {
    const size = meta.find((part) => /^\d+ (?:lines|edits?)$/.test(part)) || meta.find((part) => /\d[KMG]?B$/.test(part));
    if (size) add(size);
  }
  if (meta.includes('truncated') || item.bashTruncated) add('truncated');
  if (item.bashExcluded) add('local only');
  if (COMPACTED[item.compactReason]) add(COMPACTED[item.compactReason]);
  return parts.join('');
}

// Large bodies stay on the server until someone looks.
export function loadBody(rec) {
  const { item, refs } = rec;
  if (refs.loading) return refs.loading;
  refs.body.textContent = 'Loading…';
  refs.loading = get('/api/history?item=' + encodeURIComponent(item.id))
    .then((full) => {
      if (rec.item !== item || !refs.body.isConnected) return;
      Object.assign(item, full, { deferred: false });
      syncCard(rec);
      if (refs.details.open) fillBody(rec);
    })
    .catch(() => { refs.body.textContent = 'Could not load the output. Close and reopen to retry.'; })
    .finally(() => { refs.loading = null; });
  return refs.loading;
}

function fillBody(rec) {
  const { item, refs } = rec;
  if (refs.filled) return;
  if (item.deferred) return loadBody(rec);
  refs.filled = true;
  refs.live = null;
  refs.body.replaceChildren();
  if (item.kind === 'compaction') return fillSummary(rec);
  // Repeat the command only when the row had to cut it.
  const command = item.toolCmd || item.bashCmd || '';
  if (command.length > LONG_COMMAND || command.includes('\n')) addBlock(refs.body, 'command', command);
  if (isDone(item)) fillResult(rec);
  else writeLive(refs, output(item));
}

function addBlock(body, className, text) {
  const block = document.createElement('div');
  block.className = 'block';
  block.append(copyButton(className === 'command' ? 'Copy command' : 'Copy output', () => text));
  mountText(block, text, className);
  body.append(block);
}

function fillResult(rec) {
  const { item, refs } = rec;
  const { body } = refs;
  const text = output(item);
  if (item.toolDiff) {
    refs.live?.remove();
    refs.live = null;
    mountDiff(body, item.toolDiff, isPathTool(item) ? toolPath(item) : '');
  } else if (refs.live && text) {
    // Keep a stream someone is watching. Capping it now would hide its end.
    writeLive(refs, text);
    refs.live.before(copyButton('Copy output', () => text));
    pinTail(refs);
  } else if (text) {
    addBlock(body, 'output', text);
  }
  if (item.bashTruncated && item.bashSpill) {
    const note = document.createElement('p');
    note.className = 'spill';
    note.textContent = 'Full output: ' + item.bashSpill;
    body.append(note);
  }
  if (!body.childElementCount) body.textContent = 'No output';
}

function fillSummary({ item, refs }) {
  const list = (label, files) => files?.length && `**${label}**\n\n${files.map((file) => `- \`${file}\``).join('\n')}`;
  const text = [item.compactSummary, list('Files changed', item.compactMod), list('Files read', item.compactRead)];
  refs.body.classList.add('md');
  refs.body.innerHTML = renderMarkdown(text.filter(Boolean).join('\n\n'));
}

// The server sends all output so far, until its rolling buffer drops old lines.
function writeLive(refs, text) {
  if (!refs.live) {
    if (!text) return;
    refs.live = document.createElement('pre');
    refs.live.className = 'output';
    refs.body.append(refs.live);
  }
  const shown = refs.live.firstChild;
  if (shown && text.startsWith(shown.data)) {
    if (text.length > shown.length) shown.appendData(text.slice(shown.length));
  } else {
    refs.live.textContent = text;
  }
}

function trackTail(refs) {
  refs.follow = true;
  let last = 0;
  refs.body.addEventListener('scroll', () => {
    const { scrollTop, scrollHeight, clientHeight } = refs.body;
    if (scrollTop < last - 2 || !refs.follow) refs.follow = scrollHeight - scrollTop - clientHeight < 24;
    last = scrollTop;
  }, { passive: true });
}

export function pinTail(refs) {
  if (refs.follow && refs.live) refs.body.scrollTop = refs.body.scrollHeight;
}

// Paint new text. Returns true when the row's body still has to scroll, so the
// caller can write every card before it measures one.
export function paint(rec) {
  const { item, refs } = rec;
  if (item.kind === 'assistant') {
    syncReply(rec);
    return false;
  }
  if (!refs.toggled && opensItself(item)) refs.details.open = true;
  if (!refs.details.open) {
    refs.filled = false; // Reopen from the latest output.
    return false;
  }
  if (refs.filled) writeLive(refs, output(item));
  else fillBody(rec);
  return refs.follow;
}

export function finishRow(rec) {
  const { item, node, refs } = rec;
  syncCard(rec);
  if (!refs.toggled && opensItself(item)) refs.details.open = true;
  if (!refs.details.open) refs.filled = false;
  else if (refs.filled) fillResult(rec);
  else fillBody(rec);
  const group = node.closest('.group');
  if (group) syncGroup(group);
}

export function createCard(item, expand = state.expandTools) {
  if (item.text) item.text = item.text.replace(/\r\n/g, '\n');
  const node = document.createElement('div');
  node.dataset.id = item.id;
  const rec = { item, node, refs: {} };
  if (item.kind === 'user') buildPrompt(rec);
  else if (item.kind === 'assistant') buildReply(rec);
  else if (item.kind === 'notice') buildNotice(rec);
  else buildRow(rec, expand);
  syncCard(rec);
  return rec;
}

// Everything around the content: outcome, time and actions.
export function syncCard(rec) {
  const { item, node, refs } = rec;
  if (refs.note) {
    node.classList.toggle('live', phase(item) === 'Running');
    refs.note.innerHTML = noteHtml(item);
  }
  syncTime(rec);
  syncActions(rec);
}

// --- Consecutive reads share one row ---

const isRead = (node) => Boolean(state.items.get(node.dataset.id)?.item.toolReadOnly);

function createGroup() {
  const group = document.createElement('details');
  group.className = 'group';
  group.open = state.expandTools;
  group.innerHTML = `<summary class="row">${LEAD}<span class="row-name"></span><span class="row-arg mono"></span>` +
    '<span class="row-note"></span><span class="time"></span></summary><div class="group-body"></div>';
  const [, name, arg, note, time] = group.firstChild.children;
  group.refs = { name, arg, note, time, body: group.lastChild };
  return group;
}

// Join a read to the ones just before it. Silent model calls sit between
// rounds of reads, so they move along to keep the page in transcript order.
export function groupRead(node) {
  let before = node.previousElementSibling;
  while (before?.classList.contains('silent')) before = before.previousElementSibling;
  let group = before;
  if (!before?.classList.contains('group')) {
    if (!before || !isRead(before)) return null;
    group = createGroup();
    before.before(group);
  }
  while (node.parentElement !== group.refs.body) group.refs.body.append(group.nextElementSibling);
  return group;
}

export function syncGroup(group) {
  const { name, arg, note, time, body } = group.refs;
  const reads = [...body.children].filter(isRead).map((node) => state.items.get(node.dataset.id).item);
  if (reads.length < 2) {
    group.replaceWith(...body.children);
    return;
  }
  const files = [...new Set(reads.map((item) => toolPath(item).replace(/:\d+$/, '')))];
  const running = reads.some((item) => phase(item) === 'Running');
  const failed = reads.filter((item) => phase(item) === 'Failed').length;
  const same = reads.every((item) => item.toolName === reads[0].toolName);
  group.classList.toggle('same', same);
  name.textContent = same ? title(reads[0]) : 'Explored';
  arg.textContent = files.slice(0, 24).map((file) => file.split(/[\\/]/).pop()).join(', ');
  arg.title = files.slice(0, 24).join('\n');
  // A few names speak for themselves. A long list is cut, so count it.
  const count = files.length > 4 ? files.length + ' files' : files.length === 1 ? reads.length + ' reads' : '';
  note.innerHTML = (count && `<span>${count}</span>`) + (failed ? `<span class="bad">${failed} failed</span>` : '');
  time.textContent = running ? '' : formatTime(busyTime(reads));
}

// Reads overlap, and the model thinks between batches. Count only the time in
// which at least one read was running.
function busyTime(reads) {
  const spans = reads.map((item) => item.span).filter((span) => span?.endOffsetMs != null)
    .map((span) => [span.epochMs + span.startOffsetMs, span.epochMs + span.endOffsetMs]).sort((a, b) => a[0] - b[0]);
  let total = spans.length ? 0 : NaN, end = -Infinity;
  for (const [from, to] of spans) {
    total += Math.max(0, to - Math.max(from, end));
    end = Math.max(end, to);
  }
  return total;
}
