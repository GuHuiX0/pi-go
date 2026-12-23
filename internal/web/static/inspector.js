// The inspector: one event in full. What it acted on, what came back, and when.
import { el, refocus, state } from './state.js';
import { copyButton, loadBody, mountText } from './cards.js';
import { mountDiff } from './diff.js';
import { renderMarkdown } from './markdown.js';
import { initSplitter } from './splitter.js';
import { detail, duration, isPathTool, phase, time, title, toolPath } from './spans.js';
import { select } from './trace.js';

const STREAM_TAIL = 8192;

let record = null;
let chosen = '';        // The view picked by hand. It carries over to the next event.
let open = '';
let stream = null;      // Holds output that is still arriving.
let returnFocus = null;

const output = (item) => item.toolOutput || item.bashOutput || item.text || item.compactSummary || '';

function views(item) {
  const main = { user: 'Message', assistant: 'Reply', compaction: 'Summary' }[item.kind] || 'Output';
  return [
    item.toolDiff ? 'Diff' : (item.kind !== 'assistant' || item.text || item.streaming) && main,
    item.thought && 'Thinking',
    'Details',
  ].filter(Boolean);
}

export async function inspect(rec) {
  const same = rec && record?.item.id === rec.item.id;
  record = rec || null;
  if (!rec) {
    const inside = el.inspector.contains(document.activeElement);
    el.inspector.hidden = true;
    if (inside) refocus(returnFocus);
    return;
  }
  if (el.inspector.hidden) {
    returnFocus = document.activeElement;
    el.inspector.hidden = false;
  }
  const { item } = rec;
  el.inspectTitle.textContent = title(item);
  el.inspector.dataset.phase = phase(item);
  tickInspector();
  const full = item.toolCmd || item.toolArg || item.bashCmd || '';
  el.inspectTarget.hidden = !full;
  el.inspectTarget.replaceChildren(full, copyButton(isPathTool(item) ? 'Copy path' : 'Copy command',
    () => (isPathTool(item) ? toolPath(item) : full)));

  if (item.deferred) {
    show(rec, ['Output'], () => { el.inspectBody.textContent = 'Loading…'; });
    await loadBody(rec);
    if (record !== rec) return;
    if (item.deferred) {
      const retry = document.createElement('button');
      retry.type = 'button';
      retry.className = 'btn';
      retry.textContent = 'Retry';
      retry.addEventListener('click', () => inspect(rec));
      el.inspectBody.replaceChildren('Could not load the output. ', retry);
      return;
    }
  }
  const { scrollTop } = el.inspectBody;
  show(rec, views(rec.item), render);
  el.inspectBody.scrollTop = same ? scrollTop : 0;
}

function show(rec, names, draw) {
  open = names.includes(chosen) ? chosen : names[0];
  const focused = el.inspectTabs.contains(document.activeElement);
  el.inspectTabs.replaceChildren(...names.map((name) => {
    const tab = document.createElement('button');
    tab.type = 'button';
    tab.role = 'tab';
    tab.id = 'tab-' + name;
    tab.textContent = name;
    tab.ariaSelected = String(name === open);
    tab.tabIndex = name === open ? 0 : -1;
    tab.setAttribute('aria-controls', 'inspectBody');
    return tab;
  }));
  el.inspectBody.setAttribute('aria-labelledby', 'tab-' + open);
  if (focused) el.inspectTabs.querySelector('[aria-selected="true"]').focus({ preventScroll: true });
  draw(rec);
}

function render({ item }) {
  const body = el.inspectBody;
  stream = null;
  body.replaceChildren();
  body.classList.toggle('md', open === 'Reply' || open === 'Thinking' || open === 'Summary');
  if (open === 'Diff') return mountDiff(body, item.toolDiff, isPathTool(item) ? toolPath(item) : '', 400);
  if (open === 'Details') return details(item);
  if (phase(item) === 'Running' && open !== 'Thinking') {
    body.classList.remove('md');
    stream = mountText(body, '', 'output');
    return updateStream(item.id);
  }
  if (body.classList.contains('md')) {
    body.innerHTML = renderMarkdown(open === 'Thinking' ? item.thought : output(item));
    return;
  }
  const text = output(item);
  if (!text) return void (body.textContent = 'No output');
  body.append(copyButton('Copy output', () => text));
  mountText(body, text, 'output');
}

function details(item) {
  const { span } = item;
  const list = document.createElement('dl');
  const add = (label, value) => {
    if (!value || !value.length) return;
    const name = document.createElement('dt'), text = document.createElement('dd');
    name.textContent = label;
    text.append(...[value].flat());
    list.append(name, text);
  };
  if (span && span.status !== 'queued') {
    add('Started', time(span.startOffsetMs) + ' into the run');
    const queued = span.startOffsetMs - span.queuedOffsetMs;
    if (queued >= 1) add('Queued', time(queued));
  }
  // The events it had to wait for, as links to them.
  const events = [...state.items.values()].map((rec) => rec.item);
  add('Waited for', (span?.dependsOn || []).map((id) => {
    const event = events.find((other) => other.span?.spanId === id);
    if (!event) return Object.assign(document.createElement('span'), { textContent: id });
    const link = document.createElement('button');
    link.type = 'button';
    link.textContent = [title(event), isPathTool(event) ? toolPath(event).split(/[\\/]/).pop() : detail(event)].filter(Boolean).join(' ');
    link.addEventListener('click', () => select(event.id));
    return link;
  }));
  add('Result', item.toolMeta);
  add('Stop reason', item.stopReason);
  add('Full output', item.bashSpill);
  if (list.childElementCount) el.inspectBody.append(list);

  // Everything else about the event. Large bodies have their own views.
  const { toolOutput, bashOutput, toolDiff, imageRefs, text, thought, compactSummary, ...event } = item;
  const json = JSON.stringify(event, null, 2);
  el.inspectBody.append(copyButton('Copy event', () => json));
  mountText(el.inspectBody, json, 'output');
}

// Only the text changes while output arrives. Nothing else is rendered again.
export function updateStream(id) {
  if (!stream || record?.item.id !== id) return;
  const text = output(record.item);
  stream.textContent = text.length > STREAM_TAIL ? '…' + text.slice(-STREAM_TAIL) : text || 'Waiting for output…';
  el.inspectBody.scrollTop = el.inspectBody.scrollHeight;
}

export function tickInspector(now) {
  if (!record) return;
  const status = phase(record.item);
  const text = [status === 'Done' ? '' : status, duration(record.item, now)].filter(Boolean).join(' · ');
  if (el.inspectState.textContent !== text) el.inspectState.textContent = text;
}

export function initInspector(close) {
  initSplitter(el.inspectorSplit, { name: 'inspector', initial: 420, min: 320, max: 960, grow: -1 });
  initSplitter(el.inspectorLift, { name: 'inspector', axis: 'height', initial: 320, min: 160, max: 900, grow: -1 });
  el.closeInspector.addEventListener('click', close);
  el.inspectTabs.addEventListener('click', (e) => {
    const tab = e.target.closest('[role="tab"]');
    if (!tab) return;
    chosen = tab.textContent;
    show(record, views(record.item), render);
    el.inspectBody.scrollTop = 0;
  });
  // Arrows select the neighbouring view, as in any tab list.
  el.inspectTabs.addEventListener('keydown', (e) => {
    const tabs = [...el.inspectTabs.children], i = tabs.indexOf(e.target), n = tabs.length;
    const next = { ArrowRight: (i + 1) % n, ArrowLeft: (i - 1 + n) % n, Home: 0, End: n - 1 }[e.key];
    if (next === undefined) return;
    e.preventDefault();
    tabs[next].focus();
    tabs[next].click();
  });
}
