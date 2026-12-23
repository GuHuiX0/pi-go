// Console, Timeline and Graph show the same events and share one selection.
// Selecting an event opens it in the inspector. Closing that clears it.
import { el, refocus, state } from './state.js';
import { noteHtml } from './cards.js';
import { escHtml } from './markdown.js';
import { closeFind } from './find.js';
import { drawGraph, initGraph, showNode } from './graph.js';
import { initInspector, inspect, tickInspector } from './inspector.js';
import { bindMenu, menuItem } from './menu.js';
import { detail, duration, endMs, isPathTool, phase, time, title } from './spans.js';
import { loadRange, rememberPosition, scrollToEnd, showCard } from './transcript.js';

const sessions = new Map(); // session id -> its view
const newCamera = () => ({ x: 0, y: 20, k: 1, fresh: true });
const newView = () => ({
  name: 'console',
  run: '',          // '' follows the latest run, 'all' lists every event.
  failures: false,
  selected: null, key: null,
  camera: newCamera(), scroll: 0,
});
let view = newView();
let owner;          // The session that `view` belongs to.

// Ids are per connection. Spans and entries identify an event across them.
function identity({ span, entryId, kind }) {
  if (span) return 'span:' + span.spanId;
  return entryId && kind !== 'tool' ? kind + ':' + entryId : null;
}

const items = () => Array.from(state.items.values(), ({ item }) => item);

// --- Selection ---

export function select(id) {
  const rec = state.items.get(id);
  view.selected = rec ? id : null;
  view.key = rec ? identity(rec.item) : null;
  const runId = rec?.item.span?.runId;
  if (runId && view.run !== 'all' && runId !== shown.run) {
    view.run = runId;
    view.camera = newCamera();
  }
  mark();
  inspect(rec);
  reveal();
  syncClock();
}

// The inspector takes room from the page. The event it shows stays in view.
function reveal() {
  const rec = state.items.get(view.selected);
  if (!rec) return;
  if (view.name === 'console') return showCard(rec);
  const node = targets().find(({ dataset }) => dataset.target === view.selected);
  if (view.name === 'graph') node && showNode(node);
  else node?.scrollIntoView({ block: 'nearest' });
}

export function dismissInspector() {
  if (!view.selected) return false;
  select(null);
  return true;
}

function targets() {
  return [...(el.graph.hidden ? el.timeline : el.graph).querySelectorAll('[data-target]')];
}

// The open event is pressed everywhere it appears. Tab lands on it.
function mark() {
  for (const time of el.transcript.querySelectorAll('.time[aria-pressed="true"]')) time.ariaPressed = 'false';
  const rec = state.items.get(view.selected);
  if (rec?.refs.time) rec.refs.time.ariaPressed = 'true';
  if (view.name === 'console') return;
  const list = targets();
  const current = list.find((node) => node.dataset.target === view.selected);
  for (const node of list) {
    node.setAttribute('aria-pressed', String(node === current));
    node.setAttribute('tabindex', '-1');
  }
  (current || list[0])?.setAttribute('tabindex', '0');
}

// --- Views ---

export function syncViews() {
  const buttons = Object.fromEntries([...el.views.children].map((b) => [b.dataset.view, b]));
  el.views.hidden = !state.total;
  // Dependencies come from spans. Older sessions have none.
  buttons.graph.hidden = !items().some((item) => item.span);
  for (const [name, button] of Object.entries(buttons)) button.ariaPressed = String(name === view.name);
}

export function setView(name) {
  if (name === view.name) return;
  if (view.name === 'console') {
    closeFind();
    rememberPosition();
  }
  if (view.name === 'timeline') view.scroll = el.timeline.scrollTop;
  show(name);
  if (name === 'console') scrollToEnd();
  reveal();
}

function show(name) {
  view.name = name;
  el.viewport.hidden = name !== 'console';
  el.trace.hidden = name === 'console';
  syncViews();
  if (name !== 'console') render();
  if (name === 'timeline') el.timeline.scrollTop = view.scroll;
  mark();
}

// After a snapshot or another page of history. Find the selected event again.
export function restoreViews() {
  if (view.name === 'timeline') view.scroll = el.timeline.scrollTop;
  if (owner !== state.sid) {
    owner = state.sid;
    if (!sessions.has(owner)) sessions.set(owner, newView());
    view = sessions.get(owner);
  }
  const match = view.key && items().find((item) => identity(item) === view.key);
  view.selected = match?.id ?? null;
  if (!match) view.key = null;
  show(state.pendingFocusEntryId || !state.total ? 'console' : view.name);
  if (view.name === 'console' && state.followTail) scrollToEnd();
  inspect(state.items.get(view.selected));
}

// Coalesce changes to one render per frame. Tokens never get here.
let frame = 0;
export function changed(id) {
  if (id === view.selected) {
    const rec = state.items.get(id);
    view.key = rec ? identity(rec.item) : null; // A finished event gets its entry.
    inspect(rec);
  }
  frame ||= requestAnimationFrame(() => {
    frame = 0;
    if (view.selected && !state.items.has(view.selected)) select(null);
    syncViews();
    if (view.name !== 'console') render();
    syncClock();
  });
}

// --- Rows ---

let shown = { run: '', runs: new Map(), items: [] };
let live = [];   // Rows and nodes whose duration still grows.
let bars = [];
let axis = null; // { node, items, scale } while there is a time axis.

function runsOf(list) {
  const runs = new Map(); // run id -> { name, items }, oldest first
  let prompt = '';
  for (const item of list) {
    if (item.kind === 'user') prompt = detail(item);
    const id = item.span?.runId;
    if (!id) continue;
    if (!runs.has(id)) runs.set(id, { name: item.kind === 'bash' ? '! ' + detail(item) : prompt, items: [] });
    runs.get(id).items.push(item);
  }
  return runs;
}

// Failures alone don't explain themselves. Keep everything they waited for.
function withCauses(list) {
  const keep = new Set();
  for (const item of list.toReversed()) {
    const id = item.span?.spanId;
    if (phase(item) !== 'Failed' && !keep.has(id)) continue;
    keep.add(id ?? item.id);
    for (const dependency of item.span?.dependsOn || []) keep.add(dependency);
  }
  return list.filter((item) => keep.has(item.span?.spanId ?? item.id));
}

function render() {
  const focused = document.activeElement.closest('[data-target]')?.dataset.target;
  const all = items(), runs = runsOf(all);
  if (view.run !== 'all' && !runs.has(view.run)) view.run = '';
  const graph = view.name === 'graph';
  // Without spans there is no time axis, only a list.
  const run = !runs.size || (view.run === 'all' && !graph) ? '' : view.run && view.run !== 'all' ? view.run : [...runs.keys()].at(-1);
  const list = run ? runs.get(run).items : all;
  const failures = list.filter((item) => phase(item) === 'Failed').length;
  if (!failures) view.failures = false;
  shown = { run, runs, items: view.failures ? withCauses(list) : list };

  el.runPicker.hidden = !runs.size;
  el.runPicker.firstElementChild.textContent = !run ? 'All events' : view.run ? runs.get(run).name || 'Run' : 'Latest run';
  el.errorsOnly.hidden = !failures;
  el.errorsOnly.ariaPressed = String(view.failures);
  el.errorsOnly.textContent = failures + ' failed';
  el.past.hidden = !state.start;
  el.future.hidden = !state.detached;
  el.range.hidden = !state.start && !state.detached;
  el.range.textContent = `${state.start + 1}–${state.start + all.length} of ${state.total}`;

  const { scrollTop } = el.timeline;
  live = [];
  bars = [];
  axis = null;
  el.graph.hidden = !graph;
  el.timeline.hidden = graph;
  if (graph) {
    el.timeline.replaceChildren();
    drawGraph(shown.items, view.camera, view.selected);
    for (const node of targets()) {
      const { item } = state.items.get(node.dataset.target);
      if (item.span.endOffsetMs == null) live.push({ item, label: node.querySelector('.latency') });
    }
  } else {
    const head = document.createElement('div');
    head.className = 'trace-head';
    head.innerHTML = `<span>Event</span><div class="${run ? 'ticks' : ''}" aria-hidden="true">${run ? '' : 'Result'}</div><span>Time</span>`;
    if (run) axis = { node: head.children[1], items: list };
    el.timeline.replaceChildren(head, ...shown.items.map((item) => makeRow(item, Boolean(run))));
    el.timeline.scrollTop = scrollTop;
  }
  tick(Date.now());
  mark();
  syncClock();
  if (focused) refocus(targets().find((node) => node.dataset.target === focused));
}

function makeRow(item, timed) {
  const row = document.createElement('button');
  const status = phase(item), name = title(item), what = detail(item);
  const path = isPathTool(item);
  const style = path ? 'mono path' : item.kind === 'tool' || item.kind === 'bash' ? 'mono' : '';
  row.type = 'button';
  row.className = 'trace-row';
  row.dataset.target = item.id;
  row.dataset.phase = status;
  row.title = what;
  row.ariaLabel = [name, what, status, duration(item)].filter(Boolean).join(', ');
  row.innerHTML = `<span class="row-name">${escHtml(name)}</span>` +
    `<span class="row-arg ${style}">${path ? `<bdi dir="ltr">${escHtml(what)}</bdi>` : escHtml(what)}</span>` +
    (timed ? '<span class="track"><i></i></span>' : `<span class="row-note">${noteHtml(item)}</span>`) +
    '<span class="latency"></span>';
  const mark = { item, label: row.lastChild, bar: row.querySelector('i') };
  mark.label.textContent = duration(item);
  if (timed) {
    mark.bar.dataset.kind = item.kind === 'assistant' ? 'model' : 'tool';
    bars.push(mark);
  }
  if (item.span && item.span.endOffsetMs == null) live.push(mark);
  return row;
}

// --- Time axis ---

// Steps are 1, 2 or 5 × 10^k, with at most five intervals.
function niceStep(maximum) {
  const raw = maximum / 5;
  const base = 10 ** Math.floor(Math.log10(raw));
  return [1, 2, 5, 10].map((m) => m * base).find((step) => step >= raw * (1 - 1e-9));
}

function tickLabel(ms) {
  if (!ms) return '0';
  return ms < 1000 ? +ms.toPrecision(3) + ' ms' : ms < 60_000 ? +(ms / 1000).toPrecision(3) + ' s' : time(ms).replace(/ 00[ms]$/, '');
}

function setScale(step, count) {
  axis.scale = step * count;
  axis.node.replaceChildren(...Array.from({ length: count }, (_, i) => {
    const label = document.createElement('span');
    label.style.left = i * 100 / count + '%';
    label.textContent = tickLabel(i * step);
    return label;
  }));
  el.timeline.style.setProperty('--intervals', count);
}

function tick(now) {
  tickInspector(now);
  for (const { item, label } of live) label.textContent = duration(item, now);
  syncTotals(now);
  if (!axis) return;
  const maximum = axis.items.reduce((max, { span }) => Math.max(max, endMs(span, now)), 1);
  // The scale moves in steps, so a long call doesn't squeeze the bars all the time.
  const step = niceStep(maximum), count = Math.max(1, Math.ceil(maximum / step - 1e-9));
  const rescale = axis.scale !== step * count;
  if (rescale) setScale(step, count);
  for (const { item: { span }, bar } of bars) {
    const running = span.endOffsetMs == null;
    if (!rescale && !running) continue;
    const start = span.startOffsetMs * 100 / axis.scale;
    const width = Math.max(0, endMs(span, now) - span.startOffsetMs) * 100 / axis.scale;
    bar.hidden = span.status === 'queued';
    bar.style.left = start + '%';
    // A running bar grows by transform, so its clock never lays out the page.
    bar.style.width = (running ? 100 - start : width) + '%';
    bar.style.transform = running ? `scaleX(${start < 100 ? Math.min(1, width / (100 - start)) : 0})` : '';
  }
}

// The key to the two bar tones is also the answer to where the time went.
function syncTotals(now) {
  const sum = { model: 0, tool: 0 };
  for (const { span, kind } of shown.items) {
    if (span && span.status !== 'queued') sum[kind === 'assistant' ? 'model' : 'tool'] += Math.max(0, endMs(span, now) - span.startOffsetMs);
  }
  el.modelTotal.textContent = time(sum.model);
  el.toolTotal.textContent = time(sum.tool);
}

let clock;
function syncClock() {
  clearInterval(clock);
  const open = state.items.get(view.selected)?.item.span;
  const growing = live.length || (open && open.endOffsetMs == null);
  if (growing && !document.hidden) clock = setInterval(() => state.connected && tick(Date.now()), 125);
}

// --- Events ---

function onKeydown(e) {
  if (e.defaultPrevented || e.altKey || e.metaKey || e.ctrlKey || e.isComposing) return;
  const from = e.target.closest('[data-target]');
  if (!from && e.target !== el.dag) return;
  if (from && !el.graph.hidden && (e.key === 'Enter' || e.key === ' ')) {
    e.preventDefault();
    select(from.dataset.target);
    return;
  }
  const list = targets(), i = list.indexOf(from);
  const next = { ArrowDown: i + 1, ArrowUp: i - 1, Home: 0, End: list.length - 1 }[e.key];
  if (next === undefined) return;
  e.preventDefault();
  const node = list[Math.max(0, Math.min(next, list.length - 1))];
  node?.focus();
  // With the inspector open, moving through events reads through them.
  if (node && view.selected) select(node.dataset.target);
}

export function initTrace() {
  initGraph();
  initInspector(() => select(null));
  document.addEventListener('visibilitychange', syncClock);
  el.views.addEventListener('click', (e) => {
    const button = e.target.closest('button');
    if (button) setView(button.dataset.view);
  });
  el.trace.addEventListener('keydown', onKeydown);
  el.trace.addEventListener('click', (e) => {
    const target = e.target.closest('[data-target]');
    if (target) select(target.dataset.target);
  });
  bindMenu(el.runMenu, {
    before() {
      const runs = [...shown.runs].reverse().map(([id, { name }]) => menuItem(name || 'Run', id, id === view.run));
      const latest = menuItem('Latest run', '', !view.run);
      const everything = menuItem('All events', 'all', view.run === 'all');
      el.runMenu.replaceChildren(latest, ...(view.name === 'timeline' ? [everything] : []), document.createElement('hr'), ...runs);
    },
    select(item) {
      view.run = item.value;
      view.camera = newCamera();
      render();
      if (view.selected && !shown.items.some(({ id }) => id === view.selected)) select(null);
    },
  });
  el.errorsOnly.addEventListener('click', () => {
    view.failures = !view.failures;
    view.camera = newCamera();
    render();
  });
  el.past.addEventListener('click', () => loadRange({ start: Math.max(0, state.start - 120) }));
  el.future.addEventListener('click', () => loadRange({ start: state.start + state.items.size }));
}
