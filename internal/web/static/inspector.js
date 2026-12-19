import { state, copyText, showToast, updateContextMeter, levelName, modelName, ICON_COPY } from './state.js';
import { loadBody, mountPreViewer } from './cards.js';
import { mountDiffViewer } from './diff.js';
import { title, phase, time, duration, icon } from './spans.js';

const $ = (selector) => document.querySelector(selector);
const panel = $('#inspector');
const sheet = $('#inspectSheet');
const info = $('#inspectInfo');
const tabs = $('.inspect-tabs');
const body = $('#inspectBody');
const narrow = matchMedia('(max-width: 1023px)');
let record, current, serial = 0, stream, elapsed, returnFocus;

export function showPanel(visible) {
  const opening = panel.hidden && visible;
  if (opening) returnFocus = document.activeElement;
  $('#inspectToggle').setAttribute('aria-expanded', visible);
  panel.hidden = !visible;
  if (visible && narrow.matches) {
    sheet.append(panel);
    if (!sheet.open) sheet.showModal();
  } else {
    if (sheet.open) sheet.close();
    if (panel.parentElement === sheet) $('.work-area').append(panel);
    if (!visible && panel.contains(document.activeElement)) returnFocus?.focus({ preventScroll: true });
  }
}

export function initInspector(close, reset) {
  $('#closeInspector').onclick = close;
  $('#overview').onclick = reset;
  sheet.oncancel = (event) => { event.preventDefault(); close(); };
  sheet.onkeydown = (event) => event.stopPropagation();
  sheet.onclick = (event) => { if (event.target === sheet) close(); };
  narrow.addEventListener('change', () => showPanel(!panel.hidden));
  // Tabs follow focus: arrows, Home and End select the neighbouring view.
  tabs.onkeydown = (event) => {
    const list = [...tabs.children];
    const i = list.indexOf(document.activeElement);
    const n = list.length;
    const next = { ArrowRight: (i + 1) % n, ArrowLeft: (i - 1 + n) % n, Home: 0, End: n - 1 }[event.key];
    if (i < 0 || next == null) return;
    event.preventDefault();
    list[next].focus();
    list[next].click();
  };
}

function element(parent, tag, text, cls = '') {
  const el = document.createElement(tag);
  el.className = cls;
  el.textContent = text;
  parent.append(el);
  return el;
}

function copyButton(parent, value) {
  const button = element(parent, 'button', 'Copy', 'quiet copy-value');
  button.type = 'button';
  button.onclick = async () => {
    if (await copyText(typeof value === 'function' ? value() : value)) showToast('Copied');
  };
}

function fields(parent, pairs) {
  const list = element(parent, 'dl', '', 'fields');
  for (const [label, value] of pairs) {
    if (value === undefined || value === null || value === '') continue;
    element(list, 'dt', label);
    const dd = element(list, 'dd', value);
    if (label === 'State') dd.dataset.phase = value;
    if (label === 'Elapsed') elapsed = dd;
  }
}

// Only replace the controls when the path changes. Live usage updates must
// leave focus, the expanded path and clipboard feedback intact.
function sessionPath(section, path, label) {
  section.hidden = !path;
  const previous = section.querySelector('.path-row');
  if (previous?.title === path) return;
  previous?.remove();
  if (!path) return;

  const row = element(section, 'div', '', 'path-row');
  row.title = path;
  const value = element(row, 'button', '', 'path-value');
  value.type = 'button';
  value.setAttribute('aria-label', path);
  value.setAttribute('aria-expanded', 'false');
  const end = path.replace(/[\\/]+$/, '');
  const split = Math.max(end.lastIndexOf('/'), end.lastIndexOf('\\')) + 1;
  const parent = end.slice(0, split);
  // Elide whole folders first, keeping the last directory recognizable.
  const compact = parent.length > 38 ? parent.replace(/^.*([\\/][^\\/]+[\\/])$/, '…$1') : parent;
  for (const part of [end.slice(split) || path, compact]) {
    if (!part) continue;
    const line = element(value, 'span', '');
    element(line, 'bdi', part).dir = 'ltr';
  }
  const full = element(value, 'bdi', path, 'path-full');
  full.dir = 'ltr';
  value.onclick = () => value.setAttribute('aria-expanded', value.getAttribute('aria-expanded') !== 'true');

  const copy = element(row, 'button', '', 'icon-btn copy-path');
  copy.type = 'button';
  copy.innerHTML = ICON_COPY;
  copy.title = 'Copy ' + label + ' path';
  copy.setAttribute('aria-label', copy.title);
  let timer;
  copy.onclick = async () => {
    if (!await copyText(path)) return;
    copy.innerHTML = '<svg aria-hidden="true" viewBox="0 0 24 24"><path d="m5 12 4 4L19 6"/></svg>';
    showToast('Copied ' + label + ' path');
    clearTimeout(timer);
    timer = setTimeout(() => { copy.innerHTML = ICON_COPY; }, 1500);
  };
}

function overview() {
  const st = state.stats;
  if (!st) return;
  const n = (value) => (value || 0).toLocaleString('en-US');
  updateContextMeter($('#sessionContext'), st);
  $('#sessionModel').textContent = modelName(st.model);
  $('#sessionModel').title = st.model;
  $('#sessionThinking').textContent = st.thinkingStyle === 'none' ? 'Unavailable' : levelName(st.thinkingLevel);
  $('#sessionEntries').textContent = n(st.entryCount);
  $('#sessionId').textContent = st.sessionId;
  $('#parentLabel').hidden = $('#sessionParent').hidden = !st.parentId;
  $('#sessionParent').textContent = st.parentId || '';
  for (const field of ['totalTokens', 'inputTokens', 'outputTokens', 'cachedTokens', 'thoughtTokens']) {
    $('#' + field).textContent = n(st.totalUsage?.[field]);
  }
  sessionPath($('#workspacePath'), st.cwd, 'workspace');
  sessionPath($('#sessionPath'), st.sessionPath, 'session file');
}

function section(label, text) {
  if (!text) return;
  const head = element(body, 'h4', label);
  copyButton(head, text);
  mountPreViewer(body, text, 'inspect-pre');
}

function output(it) {
  return it.toolOutput || it.bashOutput || it.text || it.compactSummary || '';
}

// Updates only the mounted text leaf. No JSON serialization, layout reads,
// or re-render of a completed viewer on a token or cumulative shell update.
export function updateStream(id) {
  if (!stream || panel.hidden || record?.item.id !== id) return;
  const text = output(record.item);
  stream.textContent = text.length > 8192 ? '…' + text.slice(-8192) : text || 'Waiting for output…';
}

export function tickInspector(now) {
  if (!panel.hidden && elapsed && record) elapsed.textContent = duration(record.item, now);
}

function renderBody(it) {
  stream = null;
  body.replaceChildren();
  for (const b of tabs.children) {
    const selected = b.textContent === current;
    b.setAttribute('aria-selected', selected);
    b.tabIndex = selected ? 0 : -1;
    if (selected) body.setAttribute('aria-labelledby', b.id);
  }
  if (current === 'Event') {
    // Exclude output bodies and image URLs. Those are available separately.
    const { toolOutput, bashOutput, toolDiff, imageRefs, text, thought, compactSummary, ...event } = it;
    section('Event metadata', JSON.stringify(event, null, 2));
    return;
  }
  if (current === 'Diff') {
    const heading = element(body, 'h4', 'Changes');
    copyButton(heading, it.toolDiff);
    mountDiffViewer(element(body, 'div', '', 'diff-pre'), it.toolDiff);
    return;
  }
  section('Command', it.toolCmd || it.bashCmd);
  if (!it.toolCmd) section('Argument summary', it.toolArg);
  section(it.toolName === 'bash' ? 'Process metadata' : 'Result metadata', it.toolMeta);
  if (it.kind === 'bash') fields(body, [
    ['Model context', it.bashExcluded ? 'Excluded' : 'Included'],
    ['Exit code', it.bashDone && !it.isError && !it.bashCancelled ? it.bashExitCode || 0 : undefined],
    ['Truncated', it.bashTruncated ? 'Yes' : undefined],
    ['Full output', it.bashSpill],
  ]);
  if (['Running', 'Tool call', 'Queued'].includes(phase(it))) {
    const head = element(body, 'h4', 'Live output');
    copyButton(head, () => output(it));
    stream = element(body, 'pre', '', 'inspect-pre');
    updateStream(it.id);
  } else {
    const label = it.kind === 'user' ? 'Input' : it.kind === 'compaction' ? 'Summary' : 'Output';
    section(label, output(it) || (it.kind === 'assistant' ? 'No text response' : 'No output'));
  }
}

export async function inspect(rec, resetTab = false) {
  const request = ++serial;
  record = rec;
  stream = elapsed = null;
  if (panel.hidden) return;
  const focused = tabs.contains(document.activeElement);
  const scroll = $('.inspect-scroll');
  const session = $('#sessionOverview');
  if (resetTab || session.hidden !== !!rec) scroll.scrollTop = 0;
  if (!rec && !session.hidden) return overview();
  session.hidden = !!rec;
  $('#inspectEvent').hidden = !rec;
  $('#inspectTitle').textContent = rec ? 'Inspector' : 'Session overview';
  info.replaceChildren();
  tabs.replaceChildren();
  body.replaceChildren();
  $('#overview').hidden = !rec;
  if (!rec) return overview();
  const it = rec.item;
  const h = element(info, 'h3', '');
  h.innerHTML = icon(it.toolName || it.kind);
  h.append(title(it));
  const span = it.span;
  fields(info, [
    ['State', phase(it)], ['Span ID', span?.spanId], ['Run ID', span?.runId],
    ['Start', span && span.status !== 'queued' ? '+' + time(span.startOffsetMs) : undefined],
    ['Queue', span && span.status !== 'queued' && span.startOffsetMs - span.queuedOffsetMs >= 1
      ? time(span.startOffsetMs - span.queuedOffsetMs) : undefined],
    [span?.endOffsetMs == null ? 'Elapsed' : 'Duration', span ? duration(it) : 'Timing unavailable'],
    ['Depends on', span?.dependsOn?.join(', ')], ['Stop reason', it.stopReason || (it.streaming ? '—' : '')],
  ]);
  if (it.deferred) {
    element(body, 'p', 'Loading output…', 'muted');
    await loadBody(it, rec.refs);
    if (request !== serial || panel.hidden || state.items.get(it.id) !== rec) return;
    if (it.deferred) {
      body.replaceChildren();
      element(body, 'p', 'Could not load output.', 'muted');
      element(body, 'button', 'Retry', 'quiet').onclick = () => inspect(rec, resetTab);
      return;
    }
  }
  const names = it.toolDiff ? ['Details', 'Diff', 'Event'] : ['Details', 'Event'];
  if (resetTab || !names.includes(current)) current = it.toolDiff ? 'Diff' : 'Details';
  for (const name of names) {
    const b = element(tabs, 'button', name, 'view-tab');
    b.type = 'button';
    b.id = 'inspectTab' + name;
    b.setAttribute('role', 'tab');
    b.setAttribute('aria-controls', 'inspectBody');
    b.onclick = () => { current = name; renderBody(it); };
    if (name === current && focused) b.focus({ preventScroll: true });
  }
  renderBody(it);
}
