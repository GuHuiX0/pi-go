// The transcript: painting live output once per frame, following its end, and
// paging through long histories.
import { el, state, copyText, pref, reducedMotion, showToast } from './state.js';
import { get } from './api.js';
import { createCard, groupRead, paint, pinTail, runAction, syncGroup } from './cards.js';
import { clearSearchFocus } from './find.js';
import { updateStream } from './inspector.js';
import { connect } from './stream.js';
import { restoreViews, select, syncViews } from './trace.js';

// --- One paint per frame ---

const dirty = new Set(); // Cards with text that isn't on the page yet.
let frame = 0;

export function schedulePaint(id) {
  dirty.add(id);
  frame ||= requestAnimationFrame(() => {
    frame = 0;
    const pins = [];
    for (const next of dirty) {
      const rec = state.items.get(next);
      if (!rec) continue;
      updateStream(next);
      if (paint(rec)) pins.push(rec.refs);
    }
    dirty.clear();
    // Write every card before measuring one. The page itself follows through a
    // resize observer, so tokens never force a layout.
    pins.forEach(pinTail);
  });
}

// A finished card has been painted by its final event.
export function settle(id) {
  dirty.delete(id);
}

// --- Following the end ---

let unread = 0;
let ownScroll = false, lastTop = 0;

export function atEnd() {
  const { scrollHeight, scrollTop, clientHeight } = el.viewport;
  return scrollHeight - scrollTop - clientHeight < 16;
}

function scrollTo(top) {
  ownScroll = true;
  el.viewport.scrollTop = top;
  lastTop = el.viewport.scrollTop;
}

export function scrollToEnd(force = false) {
  const { viewport } = el;
  if (viewport.hidden || !(force || state.followTail)) return;
  const end = viewport.scrollHeight - viewport.clientHeight;
  if (Math.abs(end - viewport.scrollTop) >= 1) scrollTo(end);
  syncJump(0);
}

function syncJump(count = unread) {
  unread = count;
  el.jumpBtn.hidden = !state.items.size || (state.followTail && !state.detached);
  const text = count ? count + ' new' : '';
  const label = el.jumpBtn.lastElementChild;
  if (label.textContent === text) return;
  label.textContent = text;
  el.jumpBtn.ariaLabel = 'Jump to latest' + (text && ', ' + text);
}

// Bring a card on screen, leaving the end if it has to.
export function showCard({ node, refs }) {
  const group = node.closest('.group');
  if (group) group.open = true;
  scrollToEnd();
  (refs.time || node).scrollIntoView({ block: 'nearest' });
  state.followTail = !state.detached && atEnd();
}

// The composer keeps the focus, so page keys pressed there scroll what is above it.
export function scrollPage(direction) {
  const pane = el.viewport.hidden ? el.timeline : el.viewport;
  pane.scrollBy({ top: direction * (pane.clientHeight - 48), behavior: reducedMotion() ? 'instant' : 'smooth' });
}

export function followLatest() {
  pageRequest?.abort();
  state.followTail = true;
  if (!state.detached) return scrollToEnd(true);
  // The mounted window is older. Reconnecting brings the newest one.
  positions.delete(state.sid);
  state.detached = false;
  connect();
}

// --- Adding and trimming cards ---

const PAGE = 120; // Matches the server's snapshot. Up to two pages stay mounted.

function setBlank(blank, animate) {
  const work = el.viewport.closest('.work'), dock = el.composerDock;
  if (work.classList.contains('blank') === blank) return;
  const from = dock.getBoundingClientRect().top;
  work.classList.toggle('blank', blank);
  if (!animate || reducedMotion()) return;
  // The composer moves from the middle to its place once, with the first message.
  const shift = from - dock.getBoundingClientRect().top;
  dock.animate({ transform: [`translateY(${shift}px)`, 'none'] }, { duration: 180, easing: 'cubic-bezier(.2, 0, 0, 1)' });
}

export function addItem(item) {
  if (state.items.has(item.id)) return;
  state.total++;
  if (!state.followTail) unread++;
  const full = state.items.size >= 2 * PAGE;
  if (state.detached || (full && !state.followTail)) {
    // Someone is reading further up. Count new items instead of moving the page.
    if (state.detached) el.transcript.lastElementChild.textContent = newerLabel();
    else el.transcript.append(newerButton());
    state.detached = true;
    syncJump();
    return;
  }
  if (full) trimHistory();
  setBlank(false, true);
  const rec = createCard(item);
  state.items.set(item.id, rec);
  el.transcript.append(rec.node);
  const group = item.toolReadOnly && groupRead(rec.node);
  if (group) syncGroup(group);
  if (item.kind === 'compaction') markPast();
  if (state.items.size === 1) syncViews();
  syncJump();
}

// Drop the oldest cards. The live end keeps its nodes, folds and streams.
function trimHistory() {
  let group;
  for (const [id, { node, refs }] of state.items) {
    if (state.items.size < PAGE) break;
    if (refs.details) opener?.unobserve(refs.details);
    if (node.classList.contains('search-focus')) clearSearchFocus();
    group = node.closest('.group');
    node.remove();
    state.items.delete(id);
    if (group && !group.refs.body.childElementCount) group.remove();
  }
  if (group?.isConnected) syncGroup(group); // The one group across the cut.
  if (state.start) el.transcript.firstElementChild.remove();
  state.start = state.total - PAGE;
  el.transcript.prepend(earlierButton());
}

// --- Expanding every row ---

// Rows open as they come near the screen. Opening hundreds at once would stall.
let opener = null;

function setExpanded(expand) {
  opener?.disconnect();
  opener = null;
  for (const { refs } of state.items.values()) refs.toggled = false;
  for (const group of el.transcript.querySelectorAll('.group')) group.open = expand;
  const rows = [...el.transcript.querySelectorAll('.op > details')];
  if (!expand) {
    for (const row of rows) row.open = false;
    return;
  }
  opener = new IntersectionObserver((entries, observer) => {
    for (const { isIntersecting, target } of entries) {
      if (!isIntersecting) continue;
      target.open = true;
      observer.unobserve(target);
    }
  }, { root: el.viewport, rootMargin: '400px 0px' });
  for (const row of rows) if (!row.open) opener.observe(row);
}

// The agent no longer sees anything before the last compaction, except for the
// turns it kept.
function markPast() {
  const all = [...state.items.values()];
  const last = all.findLastIndex(({ item }) => item.kind === 'compaction');
  if (last < 0) return;
  const kept = all[last].item.compactFirstKeptId;
  const first = kept ? all.findIndex(({ item }) => item.entryId === kept || item.responseEntryId === kept) : -1;
  const boundary = first >= 0 && first < last ? first : last;
  all.forEach(({ node }, i) => node.classList.toggle('past', i < boundary));
  for (const group of el.transcript.querySelectorAll('.group')) {
    group.classList.toggle('past', group.refs.body.lastElementChild.classList.contains('past'));
  }
}

// --- Pages and positions ---

const positions = new Map(); // session id -> where the reader left off
let pageRequest = null;
let holdAnchor = null;

// The first visible card, or the last one when loading newer pages.
function captureAnchor(fromEnd = false) {
  const { top } = el.viewport.getBoundingClientRect();
  let node = fromEnd ? el.transcript.lastElementChild : el.transcript.firstElementChild;
  for (; node; node = fromEnd ? node.previousElementSibling : node.nextElementSibling) {
    // A folded group is one row, whatever it contains.
    const cards = node.refs?.body.children;
    const rec = state.items.get((cards ? cards[fromEnd ? cards.length - 1 : 0] : node).dataset.id);
    const rect = rec && node.getBoundingClientRect();
    if (rect?.height && rect.bottom > top) {
      return {
        id: rec.item.id, entry: rec.item.entryId, offset: rect.top - top,
        scroll: el.viewport.scrollTop, start: state.start,
      };
    }
  }
}

function restoreAnchor(anchor) {
  const rec = state.items.get(anchor.id) ||
    [...state.items.values()].find(({ item }) => anchor.entry && item.entryId === anchor.entry);
  if (!rec) return false;
  state.followTail = false;
  const node = rec.node.closest('.group') || rec.node;
  // Rows near the screen get their real height over a few layouts. Hold the
  // position through them, until the reader scrolls.
  holdAnchor = () => {
    if (!node.isConnected || state.followTail) {
      holdAnchor = null;
      return;
    }
    const atTop = anchor.scroll < 2 && anchor.start === state.start;
    const shift = node.getBoundingClientRect().top - el.viewport.getBoundingClientRect().top - anchor.offset;
    scrollTo(atTop ? 0 : el.viewport.scrollTop + shift);
  };
  holdAnchor();
  syncJump();
  return true;
}

export function rememberPosition() {
  if (!state.sid || state.switching || el.viewport.hidden) return;
  const anchor = (!state.followTail || state.detached) && captureAnchor();
  if (anchor) positions.set(state.sid, anchor);
  else positions.delete(state.sid);
}

function pageButton(label, start, newer) {
  const button = document.createElement('button');
  button.type = 'button';
  button.className = 'btn page';
  button.textContent = label;
  button.addEventListener('click', () => {
    const anchor = captureAnchor(newer);
    el.viewport.focus({ preventScroll: true }); // The button goes away with the old page.
    loadRange({ start: Math.max(0, start) }, anchor);
  });
  return button;
}

function earlierButton() {
  return pageButton(`Show earlier (${state.start.toLocaleString('en-US')})`, state.start - PAGE + 20, false);
}

function newerLabel() {
  return `Show newer (${(state.total - state.start - state.items.size).toLocaleString('en-US')})`;
}

function newerButton() {
  return pageButton(newerLabel(), state.start + state.items.size - 10, true);
}

function mountRange(items, start, total) {
  pageRequest?.abort();
  holdAnchor = null;
  clearSearchFocus();
  opener?.disconnect();
  opener = null;
  dirty.clear();
  state.start = start;
  state.total = total;
  state.detached = start + items.length < total;
  state.items.clear();

  const cards = document.createDocumentFragment();
  for (const item of items) {
    // Even with every row expanded, only the ones near the screen open.
    const rec = createCard(item, false);
    state.items.set(item.id, rec);
    cards.append(rec.node);
  }
  const groups = new Set();
  for (const { item, node } of state.items.values()) {
    if (item.toolReadOnly) groups.add(groupRead(node));
  }
  groups.delete(null);
  groups.forEach(syncGroup);
  if (start) cards.prepend(earlierButton());
  if (state.detached) cards.append(newerButton());
  el.transcript.replaceChildren(cards);
  setBlank(!items.length, false);
  markPast();
  if (state.expandTools) setExpanded(true);
  syncJump(0);
}

export function mountSnapshot(snapshot) {
  const items = snapshot.items || [], total = snapshot.total ?? items.length;
  const anchor = positions.get(state.sid);
  mountRange(items, total - items.length, total);
  if (anchor && !state.pendingFocusEntryId) {
    if (restoreAnchor(anchor)) return;
    if (anchor.start < state.start) return void loadRange({ start: anchor.start }, anchor);
  }
  state.followTail = true;
  scrollToEnd(true);
}

export async function loadRange(params, anchor = null, signal) {
  if (signal?.aborted || state.switching) return;
  pageRequest?.abort();
  const page = pageRequest = new AbortController();
  const abort = () => page.abort();
  signal?.addEventListener('abort', abort);
  const { sid } = state;
  try {
    const { items, start, total } = await get('/api/history?' + new URLSearchParams(params), page.signal);
    if (page.signal.aborted || sid !== state.sid) return;
    pageRequest = null;
    state.followTail = false;
    // Items that arrived meanwhile still count, and open streams keep their text.
    mountRange(items.map((item) => state.items.get(item.id)?.item || item), start, Math.max(total, state.total));
    restoreViews();
    if (!anchor || !restoreAnchor(anchor)) scrollTo(0);
    syncJump();
  } catch (_) {
    if (!page.signal.aborted && sid === state.sid) showToast('Could not load that part of the history. Try again.');
  } finally {
    signal?.removeEventListener('abort', abort);
    if (pageRequest === page) pageRequest = null;
  }
}

export async function revealItem(id, index, signal) {
  if (!state.items.has(id)) await loadRange({ around: index }, null, signal);
  return state.items.get(id) || null;
}

// --- Events ---

export function initTranscript() {
  el.btnThink.ariaChecked = String(state.showThinking);
  el.btnExpand.ariaChecked = String(state.expandTools);

  // Covers streamed text, late math and images, and window resizing.
  const observer = new ResizeObserver(() => {
    // A classic scrollbar narrows the column. The composer stays aligned with it.
    const gutter = el.viewport.offsetWidth - el.viewport.clientWidth;
    el.viewport.closest('.work').style.setProperty('--gutters', gutter + 'px');
    holdAnchor?.();
    scrollToEnd();
  });
  observer.observe(el.transcript);
  observer.observe(el.viewport);

  el.viewport.addEventListener('scroll', () => {
    if (el.viewport.hidden) return;
    const { scrollTop } = el.viewport;
    // Our own scroll must not hide one the reader made in the same frame.
    if (!ownScroll || Math.abs(scrollTop - lastTop) >= 1) {
      holdAnchor = null;
      if (!state.detached && atEnd()) state.followTail = true;
      else if (scrollTop < lastTop - 2) state.followTail = false;
    }
    ownScroll = false;
    lastTop = scrollTop;
    syncJump(state.followTail ? 0 : unread);
  }, { passive: true });

  el.jumpBtn.addEventListener('click', followLatest);

  el.transcript.addEventListener('click', (e) => {
    const button = e.target.closest('button');
    const rec = state.items.get(e.target.closest('[data-id]')?.dataset.id);
    if (button?.dataset.act) return void runAction(button, rec);
    if (button?.dataset.inspect) return select(button.ariaPressed === 'true' ? null : button.dataset.inspect);
    const summary = e.target.closest('summary');
    // Dragging across a row selects its text and leaves the row as it is.
    const selection = getSelection();
    if (summary && !selection.isCollapsed && summary.contains(selection.focusNode)) return e.preventDefault();
    if (summary || button?.hasAttribute('data-fold') || button?.hasAttribute('data-more')) holdWhileOpening(summary, rec);
  });

  // Code blocks also appear in the inspector.
  document.addEventListener('click', (e) => {
    const button = e.target.closest?.('button');
    const block = button?.closest('.code-wrap');
    if (!block) return;
    if (button.hasAttribute('data-copy')) copyText(block.querySelector('code').textContent, button);
    if (button.hasAttribute('data-fold')) {
      const pre = block.querySelector('pre');
      pre.hidden = !pre.hidden;
      button.ariaExpanded = String(!pre.hidden);
    }
  });
}

// Opening something means reading it. Without this, following the end would
// scroll the clicked row away as its body grows.
function holdWhileOpening(summary, rec) {
  holdAnchor = null;
  state.followTail = false;
  const settleScroll = async () => {
    await rec?.refs.loading;
    state.followTail = !state.detached && atEnd();
    syncJump();
  };
  // A row fills its body on toggle, which can come after the next frame.
  if (summary) summary.parentElement.addEventListener('toggle', settleScroll, { once: true });
  else requestAnimationFrame(settleScroll);
}

export function toggleThinking() {
  state.showThinking = !state.showThinking;
  pref('thinking', state.showThinking ? '1' : '0');
  el.btnThink.ariaChecked = String(state.showThinking);
  for (const thought of el.transcript.querySelectorAll('.thought')) thought.open = state.showThinking;
}

export function toggleExpanded() {
  state.expandTools = !state.expandTools;
  pref('expand', state.expandTools ? '1' : '0');
  el.btnExpand.ariaChecked = String(state.expandTools);
  setExpanded(state.expandTools);
}
