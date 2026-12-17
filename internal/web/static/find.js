// In-transcript search (Ctrl+F), CSS Custom Highlight API word highlighting, and entry-ID navigation.

import { el, state, scoped } from './state.js';
import { loadBody } from './cards.js';
import { allTranscriptItems, isNearBottom, loadRange, revealItemById } from './transcript.js';

const supportsCustomHighlight =
  typeof CSS !== 'undefined' && Boolean(CSS.highlights) && typeof Highlight !== 'undefined';
const MAX_HIGHLIGHT_RANGES = 400;
const HIGHLIGHT_WINDOW = 25;
const FIND_DEBOUNCE_MS = 120;

let findTimer = null;
let findRequest = null;
let revealRequest = null;
let focusOrigin = null;
let searchedTotal = -1;

// Search highlighted code as a single string. A literal like "func main" can
// span multiple syntax tokens. Advance a single cursor through them in order.
function collectRangesInNode(root, pattern, out, limit) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let node;
  while (out.length < limit && (node = walker.nextNode())) {
    const code = node.parentElement.closest('pre code');
    const text = code ? code.textContent : node.data;
    pattern.lastIndex = 0;
    let hit = pattern.exec(text);
    if (hit && !node.parentElement.closest('button, .th-label, .meta-tag, .diff-ln, details:not([open]) .thought-body')) {
      let offset = 0;
      const point = (i) => {
        while (i > offset + node.length) {
          offset += node.length;
          node = walker.nextNode();
        }
        return [node, i - offset];
      };
      do {
        const r = document.createRange();
        r.setStart(...point(hit.index));
        r.setEnd(...point(pattern.lastIndex));
        out.push(r);
      } while (out.length < limit && (hit = pattern.exec(text)));
    }
    if (code) {
      let last = code;
      while (last.lastChild) last = last.lastChild;
      walker.currentNode = last;
    }
  }
}

function motionBehavior() {
  return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth';
}

function scrollRangeIntoView(range) {
  const inner = range.startContainer.parentElement.closest('.box-body, .code-wrap pre, .table-wrap');
  if (inner?.hidden) {
    inner.hidden = false;
    inner.closest('.code-wrap')?.querySelector('[data-fold]')?.setAttribute('aria-expanded', 'true');
  }
  let rect = range.getBoundingClientRect();
  if (!rect.width && !rect.height) return false;
  // The matching line can be thousands of pixels below a capped output box.
  // Reveal it inside that box first, then center it in the visible transcript.
  if (inner) {
    const box = inner.getBoundingClientRect();
    inner.scrollTop += rect.top - box.top - (box.height - rect.height) / 2;
    if (rect.left < box.left || rect.right > box.right) {
      inner.scrollLeft += rect.left - box.left - Math.max(0, (box.width - rect.width) / 2);
    }
    rect = range.getBoundingClientRect();
  }
  const vp = el.viewport.getBoundingClientRect();
  const top = el.viewport.scrollTop + rect.top + (rect.height - vp.top - vp.bottom) / 2;
  el.viewport.scrollTo({ top, behavior: motionBehavior() });
  return true;
}

function applyTextHighlights(activeRec, reveal = true) {
  const { query, matches, index } = state.find;
  if (!query) return;
  // Literal case-insensitive offsets must refer to the original text. Unicode
  // lowercasing can change its length, e.g. dotted capital I.
  const pattern = new RegExp(query.replace(/[.*+?^${}()|[\]\\]/g, '\\$&'), 'giu');
  const activeRanges = [];
  if (activeRec) {
    const root = activeRec.node;
    const limit = supportsCustomHighlight ? 200 : 1;
    collectRangesInNode(root, pattern, activeRanges, limit);
    if (reveal && !activeRanges.length) {
      const more = root.querySelector('button[data-diff-more], button[data-pre-more]');
      if (more) {
        more.click();
        collectRangesInNode(root, pattern, activeRanges, limit);
      }
    }
    if (reveal && (!activeRanges.length || !scrollRangeIntoView(activeRanges[0]))) {
      root.scrollIntoView({ behavior: motionBehavior(), block: 'center' });
    }
  }
  if (!supportsCustomHighlight) return;
  if (activeRanges.length) CSS.highlights.set('find-active', new Highlight(...activeRanges));

  const center = index >= 0 ? index : matches.length - 1;
  const lo = Math.max(0, center - HIGHLIGHT_WINDOW);
  const hi = Math.min(matches.length - 1, center + HIGHLIGHT_WINDOW);
  const allRanges = [];
  const limit = MAX_HIGHLIGHT_RANGES - activeRanges.length;
  for (let i = lo; i <= hi && allRanges.length < limit; i++) {
    const rec = state.items.get(matches[i].id);
    if (rec && rec !== activeRec) collectRangesInNode(rec.node, pattern, allRanges, limit);
  }
  if (allRanges.length) CSS.highlights.set('find-all', new Highlight(...allRanges));
}

export function clearSearchFocus() {
  if (supportsCustomHighlight) {
    CSS.highlights.delete('find-all');
    CSS.highlights.delete('find-active');
  }
  if (state.focusedNode) {
    state.focusedNode.classList.remove('search-focus');
    state.focusedNode = null;
  }
}

export function focusRecord(rec, opts = {}) {
  if (!rec) return;
  clearSearchFocus();

  const parentGroup = rec.node.closest('details.ro-group');
  if (parentGroup) parentGroup.open = true;
  const details = opts.openThought ? rec.refs.thoughtWrap
    : opts.openBox && (rec.refs.details || rec.node.querySelector('details'));
  const opening = details && !details.open;
  if (opening) details.open = true;

  rec.node.classList.add('card-host', 'search-focus');
  state.focusedNode = rec.node;
  state.followTail = false;

  if (!opts.highlight) {
    rec.node.scrollIntoView({ behavior: motionBehavior(), block: 'center' });
    return;
  }

  // Lazy bodies are mounted by the toggle handler, which can run after rAF.
  const highlight = () => {
    if (state.find.open && state.focusedNode === rec.node) applyTextHighlights(rec);
  };
  if (opening) details.addEventListener('toggle', highlight, { once: true });
  else requestAnimationFrame(highlight);
}

export async function focusEntryById(entryId) {
  if (!entryId) return;
  const findMounted = () => {
    for (const rec of state.items.values()) {
      if (rec.item.entryId === entryId || rec.item.responseEntryId === entryId) return rec;
    }
  };
  let rec = findMounted();
  if (!rec) {
    await loadRange({ entry: entryId });
    rec = findMounted();
  }
  if (rec) {
    focusRecord(rec, {
      openBox: rec.item.kind === 'tool' || rec.item.kind === 'bash' || rec.item.kind === 'compaction',
    });
  }
}

// Keep the same result shape and field rules as findHistory in history.go.
function localMatches(items, q) {
  const matches = [];
  const has = (s) => Boolean(s) && s.toLowerCase().includes(q);
  for (const [index, item] of items.entries()) {
    const text = has(item.text) || has(item.toolName) || has(item.toolArg) || has(item.bashCmd);
    const openThought = !text && has(item.thought);
    const openBox = has(item.toolOutput) || has(item.toolDiff) || has(item.toolCmd) ||
      has(item.bashOutput) || has(item.compactSummary);
    if (text || openThought || openBox) matches.push({ id: item.id, index, openThought, openBox });
  }
  return matches;
}

function resetFind() {
  clearTimeout(findTimer);
  findTimer = null;
  findRequest?.controller.abort();
  revealRequest?.abort();
  findRequest = revealRequest = null;
  state.find.query = '';
  state.find.matches = [];
  state.find.index = -1;
  el.findCount.textContent = '';
  searchedTotal = -1;
  clearSearchFocus();
}

export function openFindBar() {
  el.consoleTab.click();
  if (!state.find.open) {
    focusOrigin = document.activeElement;
    state.find.open = true;
    el.btnFind.setAttribute('aria-expanded', 'true');
    el.findBar.classList.remove('is-hidden');
  }
  // Keep the selected hit unless live updates could have changed the results.
  if (el.findInput.value && (searchedTotal !== state.total || state.runState.running)) runFind(false);
  el.findInput.focus();
  el.findInput.select();
}

export function closeFindBar() {
  // A short conversation may never fire a scroll event after focusing a hit.
  if (!state.detached && isNearBottom()) state.followTail = true;
  resetFind();
  state.find.open = false;
  el.btnFind.setAttribute('aria-expanded', 'false');
  el.findBar.classList.add('is-hidden');
  const target = focusOrigin?.isConnected && focusOrigin !== document.body ? focusOrigin : el.composer;
  target.focus({ preventScroll: true });
  focusOrigin = null;
}

export async function runFind(jump = true, opts = {}) {
  resetFind();
  state.find.query = el.findInput.value.trim();
  if (!state.find.query) return;
  searchedTotal = state.runState.running ? -1 : state.total;
  const q = state.find.query.toLowerCase();
  jump = jump && (q.length >= 2 || opts.force);
  const items = state.start > 0 || state.detached ? null : allTranscriptItems();
  if (items && !items.some((item) => item.deferred)) {
    state.find.matches = localMatches(items, q);
  } else {
    const sid = state.sid;
    const controller = new AbortController();
    const { signal } = controller;
    findRequest = { controller, jump };
    el.findCount.textContent = 'Searching…';
    try {
      const res = await fetch(scoped('/api/history?find=' + encodeURIComponent(q)), {
        credentials: 'same-origin', signal,
      });
      if (!res.ok) throw new Error();
      const matches = await res.json();
      if (signal.aborted || sid !== state.sid) return;
      jump = findRequest.jump;
      state.find.matches = matches;
    } catch (_) {
      if (!signal.aborted && sid === state.sid) {
        searchedTotal = -1;
        el.findCount.textContent = 'Search failed';
      }
      return;
    } finally {
      if (!signal.aborted) findRequest = null;
    }
  }

  const count = state.find.matches.length;
  if (!count) {
    el.findCount.textContent = '0 / 0';
  } else if (!jump) {
    el.findCount.textContent = count === 1 ? '1 match' : `${count} matches`;
    if (q.length >= 2) applyTextHighlights(null);
  } else {
    state.find.index = count - 1;
    await jumpToFindMatch();
  }
}

async function jumpToFindMatch() {
  const m = state.find.matches[state.find.index];
  if (!m) return;
  revealRequest?.abort();
  revealRequest = new AbortController();
  const { signal } = revealRequest;
  clearSearchFocus();
  el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
  const rec = await revealItemById(m.id, m.index, signal);
  if (signal.aborted || !rec) return;
  if (m.openBox && rec.item.deferred && rec.refs?.details) {
    rec.refs.details.open = true;
    await loadBody(rec.item, rec.refs);
    if (signal.aborted || !rec.node.isConnected) return;
  }
  focusRecord(rec, { ...m, highlight: true });
}

export function stepFind(delta) {
  if (findRequest) {
    // Enter can arrive while a one-character query is still being counted.
    findRequest.jump = true;
    return;
  }
  const n = state.find.matches.length;
  if (!n) {
    if (el.findInput.value.trim()) runFind(true, { force: true });
    return;
  }
  state.find.index = state.find.index < 0 ? n - 1 : (state.find.index + delta + n) % n;
  jumpToFindMatch();
}

export function initFind() {
  state.clearSearchFocus = clearSearchFocus;
  // Loading a renderer replaces placeholder text nodes and invalidates ranges.
  document.addEventListener('markdown-upgraded', () => {
    if (!state.find.open || !state.find.matches.length || !supportsCustomHighlight) return;
    const match = state.find.matches[state.find.index];
    applyTextHighlights(match && state.items.get(match.id), false);
  });
  el.btnFind.setAttribute('aria-expanded', 'false');
  el.btnFind.addEventListener('click', () => (state.find.open ? closeFindBar() : openFindBar()));
  el.findClose.addEventListener('click', closeFindBar);
  el.findPrev.addEventListener('click', () => stepFind(-1));
  el.findNext.addEventListener('click', () => stepFind(1));
  function scheduleFind(e) {
    // Invalidate old requests immediately, including during the debounce window.
    resetFind();
    if (!e.isComposing && el.findInput.value.trim()) {
      findTimer = setTimeout(runFind, FIND_DEBOUNCE_MS);
    }
  }
  el.findInput.addEventListener('input', scheduleFind);
  el.findInput.addEventListener('compositionend', scheduleFind);
  el.findInput.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Escape') { e.preventDefault(); closeFindBar(); return; }
    if (e.key === 'Enter') {
      e.preventDefault();
      stepFind(e.shiftKey ? -1 : 1);
    }
  });
}
