// In-transcript search (Ctrl+F) and entry-ID navigation.

import { el, state } from './state.js';
import { allTranscriptItems, revealItemById } from './transcript.js';

export function clearSearchFocus() {
  if (state.focusedNode) {
    state.focusedNode.classList.remove('search-focus');
    state.focusedNode = null;
  }
}

export function focusRecord(rec, opts = {}) {
  if (!rec) return;
  clearSearchFocus();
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
  rec.node.scrollIntoView({ behavior: 'smooth', block: 'center' });
}

export function focusEntryById(entryId) {
  if (!entryId) return;
  for (const rec of state.items.values()) {
    if (rec.item.entryId === entryId || rec.item.responseEntryId === entryId) {
      focusRecord(rec, { openBox: rec.item.kind === 'tool' || rec.item.kind === 'bash' || rec.item.kind === 'compaction' });
      return;
    }
  }
  const older = state.olderItems.find((it) => it.entryId === entryId || it.responseEntryId === entryId);
  if (older) {
    const rec = revealItemById(older.id);
    focusRecord(rec, { openBox: older.kind === 'tool' || older.kind === 'bash' || older.kind === 'compaction' });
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
  if (el.findInput.value) runFind(false);
}

export function closeFindBar() {
  state.find.open = false;
  state.find.matches = [];
  state.find.index = -1;
  el.findBar.classList.add('is-hidden');
  el.findCount.textContent = '';
  clearSearchFocus();
  el.composer.focus();
}

export function runFind(jump = true) {
  const q = el.findInput.value.trim().toLowerCase();
  state.find.query = q;
  state.find.matches = [];
  state.find.index = -1;
  if (!q) {
    el.findCount.textContent = '';
    clearSearchFocus();
    return;
  }
  for (const item of allTranscriptItems()) {
    const hit = matchItemFields(item, q);
    if (hit) state.find.matches.push({ id: item.id, opts: hit });
  }
  if (state.find.matches.length === 0) {
    el.findCount.textContent = '0 / 0';
    clearSearchFocus();
    return;
  }
  state.find.index = state.find.matches.length - 1;
  el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
  if (jump) jumpToFindMatch();
}

function jumpToFindMatch() {
  const m = state.find.matches[state.find.index];
  if (!m) return;
  el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
  const rec = revealItemById(m.id);
  focusRecord(rec, m.opts);
}

export function stepFind(delta) {
  const n = state.find.matches.length;
  if (!n) return;
  state.find.index = (state.find.index + delta + n) % n;
  jumpToFindMatch();
}

export function initFind() {
  el.btnFind.addEventListener('click', () => (state.find.open ? closeFindBar() : openFindBar()));
  el.findClose.addEventListener('click', closeFindBar);
  el.findPrev.addEventListener('click', () => stepFind(-1));
  el.findNext.addEventListener('click', () => stepFind(1));
  el.findInput.addEventListener('input', () => runFind(true));
  el.findInput.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') { e.preventDefault(); closeFindBar(); return; }
    if (e.key === 'Enter') { e.preventDefault(); stepFind(e.shiftKey ? -1 : 1); }
  });
}
