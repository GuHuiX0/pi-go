// Find in conversation: matches in every entry, highlighted without touching the
// DOM, and navigation to a single entry.
import { el, state, reducedMotion, refocus } from './state.js';
import { get } from './api.js';
import { loadBody } from './cards.js';
import { atEnd, loadRange, revealItem } from './transcript.js';
import { setView } from './trace.js';

const supportsCustomHighlight = Boolean(CSS.highlights) && typeof Highlight !== 'undefined';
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
const SKIP = 'button, .row-note, .thought > summary, .group > summary, .diff-number, details:not([open]) > :not(summary), [open]:has(.command) > summary';
function collectRangesInNode(root, pattern, out, limit) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  let node;
  while (out.length < limit && (node = walker.nextNode())) {
    const code = node.parentElement.closest('pre code, .diff-code');
    const text = code ? code.textContent : node.data;
    pattern.lastIndex = 0;
    let hit = pattern.exec(text);
    if (hit && !node.parentElement.closest(SKIP)) {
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

const motion = () => (reducedMotion() ? 'instant' : 'smooth');

function scrollRangeIntoView(range) {
  const inner = range.startContainer.parentElement.closest('.op-body, .code-wrap pre, .table-wrap');
  if (inner?.hidden) inner.closest('.code-wrap').querySelector('[data-fold]').click();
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
  el.viewport.scrollTo({ top, behavior: motion() });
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
    // Long prompts, output and diffs start folded.
    const more = root.querySelector('button[data-more]');
    if (reveal && more && (!activeRanges.length || more.previousElementSibling.classList.contains('clamped'))) {
      more.click();
      activeRanges.length = 0;
      collectRangesInNode(root, pattern, activeRanges, limit);
    }
    if (reveal && (!activeRanges.length || !scrollRangeIntoView(activeRanges[0]))) {
      root.scrollIntoView({ behavior: motion(), block: 'center' });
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

let focused = null; // The card that search or navigation last went to.
let focusTimer;

export function clearSearchFocus() {
  if (supportsCustomHighlight) {
    CSS.highlights.delete('find-all');
    CSS.highlights.delete('find-active');
  }
  clearTimeout(focusTimer);
  focused?.classList.remove('search-focus');
  focused = null;
}

function focusRecord({ node, refs }, { open, highlighted } = {}) {
  clearSearchFocus();
  const group = node.closest('.group');
  if (group) group.open = true;
  const details = open && refs.details;
  const opening = details && !details.open;
  if (opening) details.open = true;

  focused = node;
  state.followTail = false;
  // Highlighted words mark a match. Without them, outline the card for a moment.
  if (!highlighted || !supportsCustomHighlight) node.classList.add('search-focus');
  if (!highlighted) {
    node.scrollIntoView({ behavior: motion(), block: 'center' });
    focusTimer = setTimeout(clearSearchFocus, 2400);
    return;
  }

  // Lazy bodies are mounted by the toggle handler, which can run after rAF.
  const highlight = () => {
    if (state.find.open && focused === node) applyTextHighlights(state.items.get(node.dataset.id));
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
  if (rec) focusRecord(rec, { open: ['tool', 'bash', 'compaction'].includes(rec.item.kind) });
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

export function openFind() {
  if (!state.total) return;
  setView('console');
  if (!state.find.open) {
    focusOrigin = document.activeElement;
    state.find.open = true;
    el.findBar.hidden = false;
  }
  // Keep the selected hit unless live updates could have changed the results.
  if (el.findInput.value && (searchedTotal !== state.total || state.runState.running)) runFind(false);
  el.findInput.focus();
  el.findInput.select();
}

export function closeFind() {
  if (!state.find.open) return;
  // A short conversation may never fire a scroll event after focusing a hit.
  if (!state.detached && atEnd()) state.followTail = true;
  resetFind();
  state.find.open = false;
  el.findBar.hidden = true;
  refocus(focusOrigin);
  focusOrigin = null;
}

export async function runFind(jump = true, opts = {}) {
  resetFind();
  state.find.query = el.findInput.value.trim();
  if (!state.find.query) return;
  searchedTotal = state.runState.running ? -1 : state.total;
  const q = state.find.query.toLowerCase();
  jump = jump && (q.length >= 2 || opts.force);
  const complete = !state.start && !state.detached;
  const items = complete && Array.from(state.items.values(), ({ item }) => item);
  if (items && !items.some((item) => item.deferred)) {
    state.find.matches = localMatches(items, q);
  } else {
    const sid = state.sid;
    const controller = new AbortController();
    const { signal } = controller;
    findRequest = { controller, jump };
    el.findCount.textContent = 'Searching…';
    try {
      const matches = await get('/api/history?find=' + encodeURIComponent(q), signal);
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
    el.findCount.textContent = 'No matches';
  } else if (!jump) {
    el.findCount.textContent = String(count);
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
  const rec = await revealItem(m.id, m.index, signal);
  if (signal.aborted || !rec) return;
  if (m.openBox && rec.item.deferred) {
    rec.refs.details.open = true;
    await loadBody(rec);
    if (signal.aborted || !rec.node.isConnected) return;
  }
  focusRecord(rec, { open: m.openThought || m.openBox, highlighted: true });
}

function stepFind(delta) {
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
  // Loading a renderer replaces placeholder text nodes and invalidates ranges.
  document.addEventListener('markdown-upgraded', () => {
    if (!state.find.open || !state.find.matches.length || !supportsCustomHighlight) return;
    const match = state.find.matches[state.find.index];
    applyTextHighlights(match && state.items.get(match.id), false);
  });
  el.findClose.addEventListener('click', closeFind);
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
    if (e.key === 'Escape') { e.preventDefault(); closeFind(); return; }
    if (e.key === 'Enter') {
      e.preventDefault();
      stepFind(e.shiftKey ? -1 : 1);
    }
  });
}
