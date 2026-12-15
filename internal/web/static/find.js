// In-transcript search (Ctrl+F), CSS Custom Highlight API word highlighting, and entry-ID navigation.

import { el, state, scoped } from './state.js';
import { loadBody } from './cards.js';
import { allTranscriptItems, loadRange, revealItemById } from './transcript.js';

const supportsCustomHighlight =
  typeof CSS !== 'undefined' && Boolean(CSS.highlights) && typeof Highlight !== 'undefined';
const MAX_HIGHLIGHT_RANGES = 400;
const HIGHLIGHT_WINDOW = 25;
const FIND_DEBOUNCE_MS = 120;

let findTimer = null;

function clearTextHighlights() {
  if (!supportsCustomHighlight) return;
  CSS.highlights.delete('find-all');
  CSS.highlights.delete('find-active');
}

function isSkippableTextNode(node) {
  const parent = node.parentElement;
  if (!parent) return true;
  if (parent.closest('.card-actions, .copy-btn, .diff-more-btn, .trunc-badge')) return true;
  return false;
}

function collectRangesInNode(root, lowerQuery, out, limit) {
  if (!root || !lowerQuery || out.length >= limit) return;
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const qLen = lowerQuery.length;
  let textNode;
  while ((textNode = walker.nextNode())) {
    if (out.length >= limit) break;
    if (isSkippableTextNode(textNode)) continue;
    const raw = textNode.nodeValue;
    if (!raw || raw.length < qLen) continue;
    const lower = raw.toLowerCase();
    let idx = lower.indexOf(lowerQuery);
    while (idx !== -1 && out.length < limit) {
      const r = document.createRange();
      r.setStart(textNode, idx);
      r.setEnd(textNode, idx + qLen);
      out.push(r);
      idx = lower.indexOf(lowerQuery, idx + qLen);
    }
  }
}

function motionBehavior() {
  return window.matchMedia?.('(prefers-reduced-motion: reduce)').matches ? 'instant' : 'smooth';
}

function scrollRangeIntoView(range) {
  const rect = range.getBoundingClientRect();
  if (!rect || (rect.width === 0 && rect.height === 0)) return false;
  const vpRect = el.viewport.getBoundingClientRect();
  const targetTop = el.viewport.scrollTop + (rect.top - vpRect.top) - vpRect.height / 2 + rect.height / 2;
  el.viewport.scrollTo({ top: Math.max(0, targetTop), behavior: motionBehavior() });
  return true;
}

function applyTextHighlights(activeRec, precomputedActiveRanges = null) {
  if (!supportsCustomHighlight) return;
  clearTextHighlights();
  const q = state.find.query;
  if (!q) return;

  const matches = state.find.matches;
  const center = state.find.index >= 0 ? state.find.index : Math.max(0, matches.length - 1);
  const lo = Math.max(0, center - HIGHLIGHT_WINDOW);
  const hi = Math.min(matches.length - 1, center + HIGHLIGHT_WINDOW);

  const allRanges = [];
  for (let i = lo; i <= hi; i++) {
    const rec = state.items.get(matches[i].id);
    if (!rec) continue;
    collectRangesInNode(rec.node, q, allRanges, MAX_HIGHLIGHT_RANGES);
    if (allRanges.length >= MAX_HIGHLIGHT_RANGES) break;
  }
  if (allRanges.length > 0) {
    CSS.highlights.set('find-all', new Highlight(...allRanges));
  }

  if (activeRec) {
    const activeRanges = precomputedActiveRanges || [];
    if (!precomputedActiveRanges) {
      collectRangesInNode(activeRec.node, q, activeRanges, 200);
    }
    if (activeRanges.length > 0) {
      CSS.highlights.set('find-active', new Highlight(...activeRanges));
    }
  }
}

export function clearSearchFocus() {
  clearTextHighlights();
  if (state.focusedNode) {
    state.focusedNode.classList.remove('search-focus');
    state.focusedNode = null;
  }
}

export function focusRecord(rec, opts = {}) {
  if (!rec) return;
  clearSearchFocus();

  const parentGroup = rec.node.closest('details.ro-group');
  if (parentGroup) {
    parentGroup.open = true;
  }
  if (opts.openThought && rec.refs.thoughtWrap) {
    rec.refs.thoughtWrap.open = true;
  }
  if (opts.openBox && rec.refs.details) {
    rec.refs.details.open = true;
  }
  if (opts.openBox && rec.item.kind === 'compaction') {
    const det = rec.node.querySelector('details');
    if (det) det.open = true;
  }

  rec.node.classList.add('card-host', 'search-focus');
  state.focusedNode = rec.node;
  state.followTail = false;

  if (opts.highlight && supportsCustomHighlight) {
    // Wait one frame so lazily hydrated <details> bodies mount before checking ranges & scrolling once.
    requestAnimationFrame(() => {
      if (!state.find.open || state.focusedNode !== rec.node) return;
      const q = state.find.query;
      let activeRanges = [];
      if (q) {
        collectRangesInNode(rec.node, q, activeRanges, 200);
        if (activeRanges.length === 0) {
          const moreBtns = rec.node.querySelectorAll('button[data-diff-more], button[data-pre-more]');
          if (moreBtns.length > 0) {
            moreBtns.forEach((btn) => btn.click());
            activeRanges = [];
            collectRangesInNode(rec.node, q, activeRanges, 200);
          }
        }
      }
      applyTextHighlights(rec, activeRanges);
      if (activeRanges.length === 0 || !scrollRangeIntoView(activeRanges[0])) {
        rec.node.scrollIntoView({ behavior: motionBehavior(), block: 'center' });
      }
    });
    return;
  }

  rec.node.scrollIntoView({ behavior: motionBehavior(), block: 'center' });
}

export async function focusEntryById(entryId) {
  if (!entryId) return;
  const findMounted = () =>
    [...state.items.values()].find(({ item }) => item.entryId === entryId || item.responseEntryId === entryId);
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

function matchItemFields(item, q) {
  const has = (s) => Boolean(s) && String(s).toLowerCase().includes(q);
  if (item.kind === 'user' || item.kind === 'notice') {
    return has(item.text) ? {} : null;
  }
  if (item.kind === 'assistant') {
    const inText = has(item.text);
    const inThought = has(item.thought);
    if (inText || inThought) return { openThought: !inText && inThought };
    return null;
  }
  if (item.kind === 'tool') {
    const inHead = has(item.toolName) || has(item.toolArg);
    const inBody = has(item.toolCmd) || has(item.toolOutput) || has(item.toolDiff);
    if (inHead || inBody) return { openBox: inBody };
    return null;
  }
  if (item.kind === 'bash') {
    const inHead = has(item.bashCmd);
    const inBody = has(item.bashOutput);
    if (inHead || inBody) return { openBox: inBody };
    return null;
  }
  if (item.kind === 'compaction') {
    if (has(item.compactSummary)) return { openBox: true };
    return null;
  }
  return null;
}

export function openFindBar() {
  state.find.open = true;
  el.findBar.classList.remove('is-hidden');
  el.findInput.focus();
  el.findInput.select();
  if (el.findInput.value) runFind(false, { force: true });
}

export function closeFindBar() {
  clearTimeout(findTimer);
  findTimer = null;
  state.find.open = false;
  state.find.matches = [];
  state.find.index = -1;
  el.findBar.classList.add('is-hidden');
  el.findCount.textContent = '';
  clearSearchFocus();
  el.composer.focus();
}

let findRequest = 0;

export async function runFind(jump = true, opts = {}) {
  const q = el.findInput.value.trim().toLowerCase();
  const force = Boolean(opts.force);
  state.find.query = q;
  state.find.matches = [];
  state.find.index = -1;
  if (!q) {
    el.findCount.textContent = '';
    clearSearchFocus();
    return;
  }
  const seq = ++findRequest;
  if (state.start > 0 || state.detached || [...state.items.values()].some((r) => r.item.deferred)) {
    try {
      const sid = state.sid;
      const res = await fetch(scoped('/api/history?find=' + encodeURIComponent(q)), {
        credentials: 'same-origin',
      });
      if (!res.ok) return;
      const matches = await res.json();
      if (seq !== findRequest || state.sid !== sid || q !== state.find.query || !state.find.open) return;
      state.find.matches = matches.map((hit) => ({ ...hit, opts: hit }));
    } catch (_) {
      return;
    }
  } else {
    for (const [index, item] of allTranscriptItems().entries()) {
      const hit = matchItemFields(item, q);
      if (hit) state.find.matches.push({ id: item.id, index, opts: hit });
    }
  }
  if (state.find.matches.length === 0) {
    el.findCount.textContent = '0 / 0';
    clearSearchFocus();
    return;
  }
  if (q.length < 2 && !force) {
    el.findCount.textContent = `${state.find.matches.length} matches (type more or Enter)`;
    clearSearchFocus();
    return;
  }
  state.find.index = state.find.matches.length - 1;
  el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
  if (jump) {
    await jumpToFindMatch();
  } else {
    applyTextHighlights(null);
  }
}

async function jumpToFindMatch() {
  const m = state.find.matches[state.find.index];
  if (!m) return;
  el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
  const rec = await revealItemById(m.id, m.index);
  if (!state.find.open || state.find.matches[state.find.index] !== m || !rec) return;
  if (rec.item.deferred && rec.refs?.details) {
    rec.refs.details.open = true;
    await loadBody(rec.item, rec.refs);
    if (!state.find.open || state.find.matches[state.find.index] !== m) return;
  }
  focusRecord(rec, { ...m.opts, highlight: true });
}

export function stepFind(delta) {
  if (state.find.matches.length === 0 && el.findInput.value.trim()) {
    runFind(true, { force: true });
    return;
  }
  const n = state.find.matches.length;
  if (!n) return;
  if (state.find.index < 0) {
    state.find.index = delta < 0 ? n - 1 : 0;
  } else {
    state.find.index = (state.find.index + delta + n) % n;
  }
  jumpToFindMatch();
}

export function initFind() {
  el.btnFind.addEventListener('click', () => (state.find.open ? closeFindBar() : openFindBar()));
  el.findClose.addEventListener('click', closeFindBar);
  el.findPrev.addEventListener('click', () => stepFind(-1));
  el.findNext.addEventListener('click', () => stepFind(1));
  el.findInput.addEventListener('input', () => {
    clearTimeout(findTimer);
    if (!el.findInput.value.trim()) {
      runFind(false);
      return;
    }
    findTimer = setTimeout(() => {
      findTimer = null;
      runFind(true);
    }, FIND_DEBOUNCE_MS);
  });
  el.findInput.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') { e.preventDefault(); closeFindBar(); return; }
    if (e.key === 'Enter') {
      e.preventDefault();
      if (findTimer) {
        clearTimeout(findTimer);
        findTimer = null;
        runFind(true, { force: true });
        return;
      }
      if (state.find.index < 0 && el.findInput.value.trim()) {
        runFind(true, { force: true });
        return;
      }
      stepFind(e.shiftKey ? -1 : 1);
    }
  });
}
