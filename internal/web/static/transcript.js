// Transcript scheduling, viewport scrolling, lazy expansion, windowed history,
// compaction dimming, and top-level transcript events.

import {
  copyText,
  el,
  state,
  scoped,
  showToast,
  syncComposerHint,
} from './state.js';
import { flushIncrementalMarkdown } from './markdown.js';
import { openImageLightbox } from './modal.js';
import {
  attachCardActions,
  createCard,
  flushBoxOutput,
  groupTailReadOnlyCard,
  pinBoxBodyToBottom,
  syncAssistantThought,
  syncAssistantTruncBadge,
  syncReadOnlyGroups,
  updateBashCardInPlace,
  updateReadOnlyGroupSummary,
  updateToolCardInPlace,
} from './cards.js';

export {
  attachCardActions,
  createCard,
  syncAssistantThought,
  syncAssistantTruncBadge,
  syncReadOnlyGroups,
  updateBashCardInPlace,
  updateToolCardInPlace,
};

// --- Scroll & rAF Frame Scheduler ---

const observesLayout = typeof ResizeObserver !== 'undefined';

export function isNearBottom() {
  const w = el.viewport;
  return w.scrollHeight - w.scrollTop - w.clientHeight < 16;
}

function setScrollTop(top) {
  state.programmaticScroll = true;
  el.viewport.scrollTop = top;
  state.lastScrollTop = el.viewport.scrollTop;
}

export function scrollToBottom(force) {
  if (el.viewport.hidden || (!force && !state.followTail)) return;
  const w = el.viewport;
  const target = w.scrollHeight - w.clientHeight;
  if (Math.abs(target - w.scrollTop) >= 1) setScrollTop(target);
  if (unread) setUnread(0);
  el.jumpBtn.classList.remove('show');
}

export function scheduleFrameFlush(wantScroll = true) {
  // ResizeObserver follows layout changes without forcing layout per token.
  // A fresh submit can also resume following before the next size change.
  if (wantScroll && state.followTail && (!observesLayout || el.jumpBtn.classList.contains('show'))) {
    state.pendingScroll = true;
  }
  if (state.rafScheduled) return;
  if (!state.pendingScroll && !state.dirtyAssistants.size && !state.dirtyTools.size && !state.dirtyBashes.size) return;
  state.rafScheduled = true;
  requestAnimationFrame(() => {
    state.rafScheduled = false;
    for (const dirtyId of state.dirtyAssistants) {
      const rec = state.items.get(dirtyId);
      if (!rec) continue;
      state.onStream?.(dirtyId);
      if (rec.refs.dirtyThought) {
        rec.refs.dirtyThought = false;
        syncAssistantThought(rec.item, rec.refs);
      }
      if (rec.refs.dirtyText) {
        rec.refs.dirtyText = false;
        flushIncrementalMarkdown(rec.item, rec.refs);
      }
    }
    state.dirtyAssistants.clear();

    // Apply every output patch before measuring the first scroll height.
    if (state.dirtyTools.size || state.dirtyBashes.size) {
      const pins = [];
      for (const pending of [state.dirtyTools, state.dirtyBashes]) {
        for (const id of pending) {
          const rec = state.items.get(id);
          state.onStream?.(id);
          const refs = rec && flushBoxOutput(rec);
          if (refs) pins.push(refs);
        }
        pending.clear();
      }
      for (const refs of pins) pinBoxBodyToBottom(refs);
    }

    if (state.pendingScroll) {
      state.pendingScroll = false;
      scrollToBottom(false);
    }
  });
}

export function scheduleAssistantFlush(id) {
  state.dirtyAssistants.add(id);
  scheduleFrameFlush(true);
}

export function scheduleToolFlush(id) {
  state.dirtyTools.add(id);
  scheduleFrameFlush(true);
}

export function scheduleBashFlush(id) {
  state.dirtyBashes.add(id);
  scheduleFrameFlush(true);
}

// Match the server snapshot size. Keep up to two pages while streaming.
const PAGE_SIZE = 120;

function trimHistory() {
  // Map insertion order is transcript order. Drop only the old prefix, leaving
  // the live tail's DOM, folds, partial Markdown and in-flight bodies intact.
  let group;
  for (const [id, rec] of state.items) {
    if (state.items.size < PAGE_SIZE) break;
    if (expandObserver) {
      const details = rec.refs.details || rec.node.querySelector('details');
      if (details) expandObserver.unobserve(details);
    }
    if (rec.node === state.focusedNode) state.clearSearchFocus?.();
    group = rec.node.parentElement === el.transcript ? null : rec.node.closest('details.ro-group');
    rec.node.remove();
    state.items.delete(id);
    if (group && !group._refs.body.childElementCount) group.remove();
  }
  // Only the group straddling the cut can still be mounted.
  if (group?.isConnected) {
    const body = group._refs.body;
    if (body.childElementCount === 1) group.replaceWith(body.firstElementChild);
    else updateReadOnlyGroupSummary(group);
  }
  if (state.start) el.transcript.firstElementChild.remove();
  state.start = state.total - PAGE_SIZE;
  el.transcript.prepend(earlierButton());
}

let unread = 0;
function setUnread(count) {
  unread = count;
  el.jumpBtn.title = count ? 'Jump to latest · ' + count + ' new' : 'Jump to latest';
  el.jumpBtn.setAttribute('aria-label', el.jumpBtn.title);
  el.jumpBtn.dataset.count = count ? String(count) : '';
}

export function addItem(item) {
  if (state.items.has(item.id)) return;
  state.total++;
  if (!state.followTail) setUnread(unread + 1);
  if (state.detached || (!state.followTail && state.items.size >= 2 * PAGE_SIZE)) {
    const end = state.start + state.items.size;
    if (!state.detached) el.transcript.appendChild(newerButton(end));
    else el.transcript.lastElementChild.firstElementChild.textContent = newerLabel(end);
    state.detached = true;
    el.jumpBtn.classList.add('show');
    return;
  }
  if (state.items.size >= 2 * PAGE_SIZE) trimHistory();
  if (!state.items.size) {
    el.viewport.classList.remove('empty-mode');
    syncComposerHint();
  }
  const rec = createCard(item);
  state.items.set(item.id, rec);
  el.transcript.appendChild(rec.node);
  if (item.kind === 'tool' && item.toolReadOnly) groupTailReadOnlyCard(rec.node);
  if (item.kind === 'compaction') applyCompactedStyling();
  scheduleFrameFlush(true);
}

// --- Lazy Expand / Collapse All Tools ---

let expandObserver = null;
let expandRafId = 0;

function stopLazyExpand() {
  if (expandObserver) {
    expandObserver.disconnect();
    expandObserver = null;
  }
  if (expandRafId) {
    cancelAnimationFrame(expandRafId);
    expandRafId = 0;
  }
}

export function setExpandAllTools(expand) {
  stopLazyExpand();
  for (const rec of state.items.values()) {
    if (rec.refs) rec.refs.userToggled = false;
  }
  el.transcript.querySelectorAll('details.ro-group').forEach((g) => {
    delete g.dataset.userToggled;
    g.open = expand;
  });

  const targets = el.transcript.querySelectorAll('details.box-card, .card-compact details');
  if (!expand) {
    targets.forEach((d) => { d.open = false; });
    return;
  }

  if (typeof IntersectionObserver !== 'undefined') {
    expandObserver = new IntersectionObserver(
      (entries, observer) => {
        if (observer !== expandObserver) return;
        for (const entry of entries) {
          if (!entry.isIntersecting || !entry.target.isConnected) continue;
          entry.target.open = true;
          observer.unobserve(entry.target);
        }
      },
      { root: el.viewport, rootMargin: '400px 0px' }
    );
    targets.forEach((d) => {
      if (!d.open) expandObserver.observe(d);
    });
    return;
  }

  // Fallback when IntersectionObserver is unavailable: chunk 8 opens per animation frame.
  const queue = [...targets].filter((d) => !d.open);
  let idx = 0;
  const step = () => {
    const end = Math.min(idx + 8, queue.length);
    for (; idx < end; idx++) {
      if (queue[idx].isConnected) queue[idx].open = true;
    }
    if (idx < queue.length) {
      expandRafId = requestAnimationFrame(step);
    } else {
      expandRafId = 0;
    }
  };
  if (queue.length > 0) expandRafId = requestAnimationFrame(step);
}

// --- Windowed History & Compaction Styling ---

export function allTranscriptItems() {
  return Array.from(state.items.values(), (rec) => rec.item);
}

export function applyCompactedStyling() {
  const all = allTranscriptItems();
  let lastCompactIdx = -1;
  for (let i = all.length - 1; i >= 0; i--) {
    if (all[i].kind === 'compaction') {
      lastCompactIdx = i;
      break;
    }
  }
  if (lastCompactIdx < 0) return;
  const comp = all[lastCompactIdx];
  let boundaryIdx = lastCompactIdx;
  if (comp.compactFirstKeptId) {
    const keptIdx = all.findIndex(
      (it) => it.entryId === comp.compactFirstKeptId || it.responseEntryId === comp.compactFirstKeptId
    );
    if (keptIdx >= 0 && keptIdx < lastCompactIdx) {
      boundaryIdx = keptIdx;
    }
  }
  for (let i = 0; i < all.length; i++) {
    state.items.get(all[i].id).node.classList.toggle('is-compacted', i < boundaryIdx);
  }
  el.transcript.querySelectorAll('details.ro-group').forEach((g) => updateReadOnlyGroupSummary(g));
}

let pageRequest;
let alignAnchor;
const positions = new Map();

function captureAnchor(fromEnd = false) {
  const top = el.viewport.getBoundingClientRect().top;
  // Measure only top-level cards. A collapsed exploration group occupies a
  // single row even when its individual tool cards have no layout boxes.
  let node = fromEnd ? el.transcript.lastElementChild : el.transcript.firstElementChild;
  for (; node; node = fromEnd ? node.previousElementSibling : node.nextElementSibling) {
    const body = node._refs?.body;
    const card = body ? (fromEnd ? body.lastElementChild : body.firstElementChild) : node;
    const rec = state.items.get(card.dataset.id);
    if (!rec) continue;
    const rect = node.getBoundingClientRect();
    if (rect.height && rect.bottom > top) {
      return {
        scroll: el.viewport.scrollTop,
        id: rec.item.id,
        entry: rec.item.entryId,
        delta: rect.top - top,
        start: state.start,
      };
    }
  }
}

export function rememberPosition() {
  if (!state.sid || state.switching || el.viewport.hidden) return;
  const pos = (!state.followTail || state.detached) && captureAnchor();
  if (pos) positions.set(state.sid, pos);
  else positions.delete(state.sid);
}

function restoreAnchor(pos) {
  const rec =
    state.items.get(pos.id) ||
    [...state.items.values()].find((r) => pos.entry && r.item.entryId === pos.entry);
  if (!rec) return false;
  state.followTail = false;
  const node = rec.node.closest('details.ro-group') || rec.node;
  // content-visibility reveals nearby rows over several layouts. Hold the
  // anchor through these changes, releasing it on the next user scroll.
  alignAnchor = () => {
    if (!node.isConnected || state.followTail) {
      alignAnchor = null;
      return;
    }
    setScrollTop(pos.scroll < 2 && pos.start === state.start
      ? 0
      : el.viewport.scrollTop + node.getBoundingClientRect().top -
        el.viewport.getBoundingClientRect().top - pos.delta);
  };
  alignAnchor();
  el.jumpBtn.classList.add('show');
  return true;
}

function pageButton(text, start, newer = false) {
  const wrap = document.createElement('div');
  wrap.className = 'load-older-wrap';
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'load-older-btn';
  btn.textContent = text;
  btn.addEventListener('click', () => loadRange({ start }, captureAnchor(newer)));
  wrap.appendChild(btn);
  return wrap;
}

function earlierButton() {
  return pageButton('↑ Earlier · ' + state.start, Math.max(0, state.start - PAGE_SIZE + 20));
}

function newerLabel(end) {
  return '↓ Newer · ' + (state.total - end);
}

function newerButton(end) {
  return pageButton(newerLabel(end), Math.max(0, end - 10), true);
}

export function mountRange(items, start, total) {
  pageRequest?.abort();
  alignAnchor = null;
  state.clearSearchFocus?.();
  stopLazyExpand();
  state.start = start;
  state.total = total;
  setUnread(0);
  state.detached = start + items.length < total;
  state.items.clear();
  state.dirtyAssistants.clear();
  state.dirtyTools.clear();
  state.dirtyBashes.clear();
  state.pendingScroll = false;

  const frag = document.createDocumentFragment();
  if (start > 0) frag.appendChild(earlierButton());
  for (const item of items) {
    // Expand only nearby bodies after mounting, even when expand-all is on.
    const rec = createCard(item, false);
    state.items.set(item.id, rec);
    frag.appendChild(rec.node);
  }
  if (state.detached) frag.appendChild(newerButton(start + items.length));
  el.transcript.replaceChildren(frag);
  el.viewport.classList.toggle('empty-mode', items.length === 0);
  if (items.length) {
    syncReadOnlyGroups();
    applyCompactedStyling();
    if (state.expandTools) setExpandAllTools(true);
  }
}

export function mountSnapshot(snap) {
  const items = snap.items || [];
  const total = snap.total ?? items.length;
  const pos = positions.get(state.sid);
  mountRange(items, total - items.length, total);
  if (pos && !state.pendingFocusEntryId) {
    if (restoreAnchor(pos)) return;
    if (pos.start < state.start) {
      loadRange({ start: pos.start }, pos);
      return;
    }
  }
  state.followTail = true;
  scrollToBottom(true);
}

export async function loadRange(params, pos = null, signal) {
  if (signal?.aborted || state.switching) return;
  pageRequest?.abort();
  const request = pageRequest = new AbortController();
  const abort = () => request.abort();
  signal?.addEventListener('abort', abort);
  const sid = state.sid;
  try {
    const res = await fetch(scoped('/api/history?' + new URLSearchParams(params)), {
      credentials: 'same-origin',
      signal: request.signal,
    });
    // Full-session search can also match an inactive path.
    if (res.status === 404 && params.entry && !request.signal.aborted && sid === state.sid) {
      state.openHistory?.(params.entry);
      return;
    }
    if (!res.ok) throw new Error('History moved. Try again.');
    const page = await res.json();
    if (request.signal.aborted || sid !== state.sid) return;
    pageRequest = null;
    // Live appends won the race; retain total and any actively streamed cards.
    if (page.total < state.total) page.total = state.total;
    page.items = page.items.map((item) => state.items.get(item.id)?.item || item);
    state.followTail = false;
    mountRange(page.items, page.start, page.total);
    state.onRange?.();
    if (!pos || !restoreAnchor(pos)) {
      setScrollTop(0);
    }
    el.jumpBtn.classList.add('show');
  } catch (err) {
    if (!request.signal.aborted && sid === state.sid) showToast(err.message);
  } finally {
    signal?.removeEventListener('abort', abort);
    if (pageRequest === request) pageRequest = null;
  }
}

export async function revealItemById(id, index, signal) {
  if (!state.items.has(id)) {
    await loadRange({ around: index }, null, signal);
  }
  return state.items.get(id) || null;
}

export function initTranscriptEvents() {
  if (observesLayout) {
    // Covers streamed text, late math/images and composer or window resizing.
    const observer = new ResizeObserver(() => {
      alignAnchor?.();
      scrollToBottom(false);
    });
    observer.observe(el.transcript);
    observer.observe(el.viewport);
  }
  el.viewport.addEventListener('scroll', () => {
    if (el.viewport.hidden) return;
    const curTop = el.viewport.scrollTop;
    // No-op and coalesced programmatic scrolls must not swallow a user's scroll.
    if (!state.programmaticScroll || Math.abs(curTop - state.lastScrollTop) >= 1) {
      alignAnchor = null;
      if (!state.detached && isNearBottom()) state.followTail = true;
      else if (curTop < state.lastScrollTop - 2) state.followTail = false;
    }
    if (state.followTail && unread) setUnread(0);
    state.programmaticScroll = false;
    state.lastScrollTop = curTop;
    el.jumpBtn.classList.toggle('show', !state.followTail && state.items.size > 0);
  }, { passive: true });

  el.jumpBtn.addEventListener('click', () => {
    pageRequest?.abort();
    if (state.detached) {
      positions.delete(state.sid);
      state.detached = false;
      state.followTail = true;
      state.reconnect?.();
      return;
    }
    state.followTail = true;
    scrollToBottom(true);
  });

  el.transcript.addEventListener('click', async (e) => {
    // A deliberate disclosure is reading intent. Don't let the resize
    // observer move the clicked heading above the screen as its body opens.
    const summary = e.target.closest('summary');
    if (summary || e.target.closest('button[data-fold]')) {
      alignAnchor = null;
      state.followTail = false;
      const sync = async () => {
        const id = summary?.closest('[data-id]')?.dataset.id;
        const loading = state.items.get(id)?.refs.loading;
        if (loading) await loading;
        if (!e.target.isConnected) return;
        state.followTail = !state.detached && isNearBottom();
        el.jumpBtn.classList.toggle('show', !state.followTail);
      };
      // The native toggle event hydrates the body, sometimes after the next frame.
      if (summary) summary.parentElement.addEventListener('toggle', sync, { once: true });
      else requestAnimationFrame(sync);
    }
    const thumb = e.target.closest('button.img-thumb[data-lightbox-src]');
    if (thumb) {
      openImageLightbox(thumb.dataset.lightboxSrc, thumb.dataset.lightboxCap || '');
      return;
    }
    const fold = e.target.closest('button[data-fold]');
    if (fold) {
      const pre = fold.closest('.code-wrap').querySelector('pre');
      pre.hidden = !pre.hidden;
      fold.setAttribute('aria-expanded', String(!pre.hidden));
      return;
    }
    const copyBtn = e.target.closest('button[data-copy], button[data-copy-cmd]');
    if (copyBtn) {
      const source = copyBtn.hasAttribute('data-copy')
        ? copyBtn.closest('.code-wrap')?.querySelector('pre code')
        : copyBtn.closest('.cmd-block')?.querySelector('.cmd-pre');
      if (source && await copyText(source.textContent)) {
        copyBtn.textContent = 'Copied';
        setTimeout(() => { copyBtn.textContent = 'Copy'; }, 1200);
      }
    }
  });
}
