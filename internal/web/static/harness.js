import { el, state, setComposerDraft } from './state.js';
import { escHtml } from './markdown.js';
import { closeFindBar } from './find.js';
import { loadRange, scrollToBottom, rememberPosition } from './transcript.js';
import { openModal } from './modal.js';
import { initGraph, drawGraph } from './graph.js';
import { initInspector, inspect, showPanel, tickInspector, updateStream } from './inspector.js';
import { icon, title, detail, duration, phase, endMs, time } from './spans.js';

const $ = (id) => document.getElementById(id);
const trace = $('trace'), picker = $('runPicker'), timeline = $('timeline'), graph = $('graph');
const sessions = new Map();
const camera = () => ({ x: 0, y: 20, k: 1 });
const initial = () => ({
  tracing: false, inspector: false, mode: '', run: '', selected: null, stable: null,
  errors: false, camera: camera(), scroll: 0,
});
let view = initial(), activeSid, structuralFrame, clock, liveRows = [], marks = [], axis, shown = [];
let selectedNode;

function identity(it) {
  if (it.span) return 'span:' + it.span.spanId;
  if (it.entryId && it.kind !== 'tool') return it.kind + ':' + it.entryId;
  return null;
}

function rememberSelection(item) {
  view.selected = item?.id;
  view.stable = item ? identity(item) : null;
}

function highlight() {
  selectedNode?.classList.remove('inspected');
  selectedNode = state.items.get(view.selected)?.node;
  if (view.inspector) selectedNode?.classList.add('inspected');
  const targets = (graph.hidden ? timeline : graph).querySelectorAll('[data-target]');
  let current = null;
  for (const target of targets) {
    const selected = target.dataset.target === view.selected;
    target.setAttribute('aria-pressed', selected);
    target.setAttribute('tabindex', '-1');
    if (selected) current = target;
  }
  (current || targets[0])?.setAttribute('tabindex', '0');
}

function toggleInspector(open, reset = false) {
  view.inspector = open;
  showPanel(open);
  highlight();
  inspect(state.items.get(view.selected), reset);
}

export function dismissInspector() {
  if (!view.inspector) return false;
  toggleInspector(false);
  return true;
}

function choose(id) {
  const item = state.items.get(id)?.item;
  if (!item) return;
  rememberSelection(item);
  if (item.span) {
    if (view.run && item.span.runId !== view.run) view.camera = camera();
    view.run = item.span.runId;
    picker.value = view.run;
  } else view.mode = 'events';
  toggleInspector(true, true);
}

function setView(tracing, user = true) {
  if (tracing && state.find.open) closeFindBar();
  if (tracing && user) rememberPosition();
  if (view.tracing && !tracing) view.scroll = timeline.scrollTop;
  view.tracing = tracing;
  trace.hidden = !tracing;
  el.viewport.hidden = tracing;
  el.consoleTab.setAttribute('aria-pressed', !tracing);
  $('traceTab').setAttribute('aria-pressed', tracing);
  if (tracing) {
    if (user && innerWidth >= 1024) view.inspector = true;
    renderTrace();
    timeline.scrollTop = view.scroll;
  } else {
    liveRows = [];
    if (!user && state.followTail) scrollToBottom(false);
    if (user) {
      const node = state.items.get(view.selected)?.node;
      if (node) {
        const group = node.closest('.ro-group');
        if (group) group.open = true;
        state.followTail = false;
        node.scrollIntoView({ block: 'nearest' });
      } else scrollToBottom(false);
    }
  }
  toggleInspector(view.inspector);
}

export function restoreWorkspace() {
  const changed = activeSid !== state.sid;
  if (view.tracing) view.scroll = timeline.scrollTop;
  if (changed) {
    activeSid = state.sid;
    if (!sessions.has(activeSid)) sessions.set(activeSid, initial());
    view = sessions.get(activeSid);
    if (innerWidth < 1024) view.inspector = false;
  }
  const match = view.stable && [...state.items.values()].find(({ item }) => identity(item) === view.stable);
  rememberSelection(match?.item);
  if (state.pendingFocusEntryId) view.tracing = false;
  setView(view.tracing, false);
}

function makeRow(it, timed) {
  const b = document.createElement('button');
  const status = phase(it);
  const hint = detail(it);
  b.type = 'button';
  b.className = 'trace-row';
  b.dataset.phase = status;
  b.dataset.target = it.id;
  b.title = [title(it), hint, status].filter(Boolean).join(' · ');
  b.setAttribute('aria-label', b.title + (it.span ? ' · ' + duration(it) : ''));
  const glyph = status === 'Failed' ? 'error' : it.toolName || it.kind;
  b.innerHTML = `<span class="operation">${icon(glyph)}<strong>${escHtml(title(it))}</strong>
    <span>${escHtml(hint.slice(0, 100))}</span></span>` +
    (timed ? '<span class="track"><i></i></span>' : `<span class="row-state">${status}</span>`) +
    '<span class="latency"></span>';
  const label = b.lastElementChild;
  label.textContent = duration(it);
  const mark = { it, label, bar: b.querySelector('.track i') };
  if (timed) marks.push(mark);
  if (it.span && it.span.endOffsetMs == null) liveRows.push(mark);
  return b;
}

function tick(now) {
  tickInspector(now);
  if (!view.tracing) return;
  for (const { it, label } of liveRows) label.textContent = duration(it, now);
  if (!axis) return;
  let maximum = 1;
  for (const it of axis.run) maximum = Math.max(maximum, endMs(it.span, now));
  // Keep ticks fixed between scale boundaries, including during long calls.
  const quantum = Math.pow(10, Math.floor(Math.log10(maximum)) - 1);
  const scale = Math.ceil(maximum / (4 * quantum)) * 4 * quantum;
  const rescale = axis.scale !== scale;
  if (rescale) {
    axis.scale = scale;
    [...axis.children].forEach((label, i) => { label.textContent = i ? time(scale * i / 4) : '0'; });
  }
  for (const { it, bar } of marks) {
    const s = it.span;
    if (s.status === 'queued') { bar.hidden = true; continue; }
    if (!rescale && s.endOffsetMs != null) continue;
    bar.style.left = s.startOffsetMs * 100 / scale + '%';
    bar.style.width = Math.max(0, endMs(s, now) - s.startOffsetMs) * 100 / scale + '%';
  }
}

function refreshClock() {
  clearInterval(clock);
  if (state.runState.running && state.connected && !document.hidden) clock = setInterval(() => tick(Date.now()), 125);
}

function renderTrace() {
  const previous = document.activeElement.closest('[data-target]')?.dataset.target;
  const items = [...state.items.values()].map((r) => r.item);
  const runs = new Map();
  for (const it of items) if (it.span) {
    const id = it.span.runId;
    if (!runs.has(id)) runs.set(id, []);
    runs.get(id).push(it);
  }
  const ids = [...runs.keys()].reverse();
  if (view.run && !runs.has(view.run)) view.run = '';
  const run = runs.get(view.run || ids[0]) || [];
  const mode = !run.length ? 'events' : view.mode || 'waterfall';
  const events = mode === 'events';
  const dag = mode === 'dag';
  const timed = mode === 'waterfall';
  for (const b of trace.querySelectorAll('[data-mode]')) {
    b.setAttribute('aria-pressed', b.dataset.mode === mode);
    b.disabled = b.dataset.mode !== 'events' && !runs.size;
    b.title = b.disabled ? 'Timing unavailable for these events' : '';
  }
  const selectedRun = view.run;
  picker.hidden = events;
  picker.replaceChildren(new Option('Latest · ' + (ids[0] || '').slice(0, 8), ''));
  for (const id of ids) picker.add(new Option('Run · ' + id, id));
  picker.value = selectedRun;
  $('errorsOnly').setAttribute('aria-pressed', view.errors);
  const all = events ? items : run;
  const failures = all.filter((it) => phase(it) === 'Failed');
  shown = all;
  if (view.errors) {
    const keep = new Set(failures.map((it) => it.span?.spanId).filter(Boolean));
    for (const it of all.slice().reverse()) {
      if (it.span && keep.has(it.span.spanId)) {
        for (const dep of it.span.dependsOn || []) keep.add(dep);
      }
    }
    shown = all.filter((it) => phase(it) === 'Failed' || keep.has(it.span?.spanId));
  }
  const paged = state.start || state.detached;
  $('past').hidden = !state.start;
  $('future').hidden = !state.detached;
  const windowLabel = paged ? ` · Events ${state.start + 1}–${state.start + items.length} of ${state.total}` : '';
  const count = events ? 'events' : dag ? 'nodes' : 'spans';
  $('range').textContent = `${shown.length} ${count} · ${failures.length} failed${windowLabel}`;
  const scroll = timeline.scrollTop;
  liveRows = [];
  marks = [];
  axis = null;
  timeline.replaceChildren();
  timeline.classList.toggle('timed', timed);
  timeline.hidden = dag && shown.length > 0;
  graph.hidden = !timeline.hidden;
  if (!shown.length) {
    const empty = document.createElement('div');
    empty.className = 'trace-empty';
    empty.textContent = view.errors ? 'No failed events in this view.' : 'Send a prompt or run a shell command to start tracing.';
    timeline.append(empty);
  } else if (dag) {
    drawGraph(shown, view.camera);
    graph.querySelectorAll('[data-target]').forEach((node) => {
      const it = state.items.get(node.dataset.target).item;
      if (it.span.endOffsetMs == null) liveRows.push({ it, label: node.querySelector('.latency') });
    });
  } else {
    const head = document.createElement('div');
    head.className = 'trace-head';
    head.innerHTML = '<span>Operation</span>' +
      (timed ? '<div class="ticks"><span></span><span></span><span></span><span></span><span></span></div>' : '<span>State</span>') +
      '<span>Duration</span>';
    timeline.append(head);
    axis = head.querySelector('.ticks');
    if (axis) axis.run = run;
    const frag = document.createDocumentFragment();
    for (const it of shown) frag.append(makeRow(it, timed));
    timeline.append(frag);
    timeline.scrollTop = scroll;
  }
  tick(Date.now());
  highlight();
  if (previous) {
    const list = (dag ? graph : timeline).querySelectorAll('[data-target]');
    [...list].find((n) => n.dataset.target === previous)?.focus({ preventScroll: true });
  }
}

// Structure changes are coalesced independently of token flushes. A delta can
// only touch the selected inspector leaf, never the graph or the session list.
export function changed(id) {
  if (view.selected === id) {
    const rec = state.items.get(id);
    rememberSelection(rec?.item);
    inspect(rec);
  }
  if (!view.tracing || structuralFrame) return;
  structuralFrame = requestAnimationFrame(() => {
    structuralFrame = 0;
    if (view.selected && !state.items.has(view.selected)) {
      rememberSelection(null);
      inspect(null);
    }
    if (view.tracing) renderTrace();
  });
}

export function syncStatus() {
  const rs = state.runState;
  const life = $('life');
  const phaseName = !state.connected ? 'Offline' : state.stopping ? 'Stopping' :
    rs.running ? 'Running' : rs.outcome || 'Idle';
  if (life.textContent !== phaseName) life.textContent = phaseName;
  life.dataset.phase = phaseName;
  $('proceed').hidden = phaseName !== 'Needs input';
  el.modelSelect.disabled = el.btnFork.disabled = !state.connected || rs.running;
  el.thinkingSelect.disabled = el.modelSelect.disabled || state.stats?.thinkingStyle === 'none';
  el.btnUndo.disabled = el.btnCompact.disabled = el.modelSelect.disabled || !state.total;
  el.stopBtn.disabled = !state.connected || state.stopping || !rs.running;
  el.runBanner.hidden = !state.connected;
  el.runBanner.dataset.phase = rs.runLabel?.startsWith('Running ') ? 'Tool call' : 'Running';
  refreshClock();
}

export function syncUsage() {
  $('heroCwd').querySelector('span').textContent = state.stats.cwd;
  if (view.inspector && !view.selected) inspect(null);
}

function handleKeys(e) {
  if (e.defaultPrevented || e.altKey || e.metaKey || e.ctrlKey || e.isComposing) return;
  const target = e.target.closest('[data-target]');
  if (!target && e.target !== $('dag')) return;
  const nodes = [...(graph.hidden ? timeline : graph).querySelectorAll('[data-target]')];
  const i = nodes.indexOf(target);
  if (!graph.hidden && target && (e.key === 'Enter' || e.key === ' ')) {
    e.preventDefault();
    choose(target.dataset.target);
    return;
  }
  const index = { ArrowDown: i + 1, ArrowUp: i - 1, Home: 0, End: nodes.length - 1 }[e.key];
  if (index == null) return;
  e.preventDefault();
  nodes[Math.max(0, Math.min(index, nodes.length - 1))]?.focus();
}

export function initHarness() {
  initGraph();
  initInspector(dismissInspector, () => { rememberSelection(null); toggleInspector(true, true); });
  state.onStream = updateStream;
  state.onRange = restoreWorkspace;
  document.addEventListener('visibilitychange', refreshClock);
  el.consoleTab.onclick = () => { if (view.tracing) setView(false); };
  $('traceTab').onclick = () => { if (!view.tracing) setView(true); };
  $('inspectToggle').onclick = () => toggleInspector(!view.inspector);
  el.transcript.addEventListener('click', (e) => {
    const b = e.target.closest('[data-inspect]');
    if (b) choose(b.dataset.inspect);
  });
  trace.addEventListener('keydown', handleKeys);
  trace.addEventListener('click', (e) => {
    const target = e.target.closest('[data-target]');
    if (target) { choose(target.dataset.target); return; }
    const mode = e.target.closest('[data-mode]')?.dataset.mode;
    if (mode) {
      if (mode !== 'events' && !state.items.get(view.selected)?.item.span) rememberSelection(null);
      view.mode = mode;
      renderTrace();
      if (!view.selected) inspect(null);
    }
  });
  picker.onchange = () => {
    view.run = picker.value;
    view.camera = camera();
    rememberSelection(null);
    renderTrace();
    inspect(null);
  };
  $('errorsOnly').onclick = () => { view.errors = !view.errors; renderTrace(); };
  $('past').onclick = () => loadRange({ start: Math.max(0, state.start - 120) });
  $('future').onclick = () => loadRange({ start: state.start + state.items.size });
  $('heroCwd').onclick = () => $('chooseCwd').click();
  $('proceed').onclick = () => {
    if (el.composer.value.trim()) el.composer.focus();
    else setComposerDraft('continue');
  };
  $('railOpen').onclick = () => el.btnOpenSb.click();
  $('railNew').onclick = () => el.btnNew.click();
  $('railSearch').onclick = () => { el.btnOpenSb.click(); el.sbSearch.focus(); };
  for (const b of document.querySelectorAll('[data-insert]')) b.onclick = () => {
    const input = el.composer;
    input.focus();
    input.setRangeText(b.dataset.insert, input.selectionStart, input.selectionEnd, 'end');
    input.dispatchEvent(new Event('input', { bubbles: true }));
  };
  $('keys').onclick = () => openModal({
    title: 'Keyboard shortcuts',
    body: ['Enter    Send, steer or queue', 'Shift + Enter    New line', 'Tab    Complete a suggestion',
      'Ctrl / ⌘ + K    Search sessions', 'Ctrl / ⌘ + F    Find in conversation', 'Ctrl / ⌘ + B    Toggle sessions',
      'Alt + ↑ / ↓    Change session', 'Alt + Shift + ↑ / ↓    Needs attention', '↑ / ↓    Navigate trace rows',
      'Enter    Inspect a row', '+ / − / 0    Zoom or fit graph', 'Esc    Dismiss a panel, then stop a run'].join('\n'),
    buttons: [{ label: 'Close', variant: 'primary' }],
  });
}
