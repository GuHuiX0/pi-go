// Transcript scheduling, viewport scrolling, lazy expansion, windowed history,
// compaction dimming, and top-level transcript events.

import {
  el,
  state,
  scoped,
  showToast,
  setComposerDraft,
} from './state.js';
import { flushIncrementalMarkdown } from './markdown.js';
import { openImageLightbox } from './modal.js';
import {
  attachCardActions,
  clearHero,
  createCard,
  groupTailReadOnlyCard,
  hydrateBashBody,
  hydrateToolBody,
  pinBoxBodyToBottom,
  renderHero,
  syncAssistantThought,
  syncAssistantTruncBadge,
  syncReadOnlyGroups,
  updateBashCardInPlace,
  updateReadOnlyGroupSummary,
  updateToolCardInPlace,
} from './cards.js';

export {
  attachCardActions,
  clearHero,
  createCard,
  renderHero,
  syncAssistantThought,
  syncAssistantTruncBadge,
  syncReadOnlyGroups,
  updateBashCardInPlace,
  updateToolCardInPlace,
};

// --- Scroll & rAF Frame Scheduler ---

export function isNearBottom() {
  const w = el.viewport;
  return w.scrollHeight - w.scrollTop - w.clientHeight < 64;
}

export function scrollToBottom(force) {
  if (!force && !state.followTail) return;
  const prevTop = el.viewport.scrollTop;
  const targetTop = el.viewport.scrollHeight - el.viewport.clientHeight;
  if (Math.abs(targetTop - prevTop) >= 1) {
    state.programmaticScroll = true;
    el.viewport.scrollTop = el.viewport.scrollHeight;
  }
  state.lastScrollTop = el.viewport.scrollTop;
  el.jumpBtn.classList.remove('show');
}

function flushBoxOutput(rec) {
  const item = rec.item;
  const refs = rec.refs;
  const isBash = item.kind === 'bash';
  const output = (isBash ? item.bashOutput : item.toolOutput) || '';
  if (!isBash && item.toolName !== 'bash' && output && !item.toolDone && !item.toolReadOnly && !refs.autoOpened && !refs.userToggled && refs.details) {
    refs.autoOpened = true;
    refs.details.open = true;
  }
  if (refs.details?.open) {
    refs.body.classList.remove('is-hidden');
    if (!refs.bodyHydrated) {
      if (isBash) hydrateBashBody(item, refs);
      else hydrateToolBody(item, refs);
    }
    if (!refs.outputPre && output) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre' + (!isBash && item.isError ? ' err-text' : '');
      refs.body.appendChild(pre);
      refs.outputPre = pre;
      if (!isBash) refs.bodyKind = 'text';
    }
    if (refs.outputPre) {
      refs.outputPre.textContent = output;
      pinBoxBodyToBottom(refs);
    }
  }
}

export function scheduleFrameFlush(wantScroll = true) {
  if (wantScroll) state.pendingScroll = true;
  if (state.rafScheduled) return;
  state.rafScheduled = true;
  requestAnimationFrame(() => {
    state.rafScheduled = false;
    for (const dirtyId of state.dirtyAssistants) {
      const rec = state.items.get(dirtyId);
      if (!rec) continue;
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

    for (const toolId of state.dirtyTools) {
      const rec = state.items.get(toolId);
      if (rec) flushBoxOutput(rec);
    }
    state.dirtyTools.clear();

    for (const bashId of state.dirtyBashes) {
      const rec = state.items.get(bashId);
      if (rec) flushBoxOutput(rec);
    }
    state.dirtyBashes.clear();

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

export function addItem(item) {
  if (state.items.has(item.id)) return;
  state.total++;
  if (state.detached || (!state.followTail && state.items.size >= 240)) {
    state.detached = true;
    el.jumpBtn.classList.add('show');
    return;
  }
  if (state.items.size >= 240) {
    const tail = allTranscriptItems().slice(-119);
    tail.push(item);
    mountRange(tail, state.total - tail.length, state.total);
    scheduleFrameFlush(true);
    return;
  }
  clearHero();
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
      (entries) => {
        for (const entry of entries) {
          if (!entry.isIntersecting) continue;
          entry.target.open = true;
          expandObserver?.unobserve(entry.target);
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
    for (; idx < end; idx++) queue[idx].open = true;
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
  const out = [];
  for (const child of el.transcript.children) {
    if (child.classList?.contains('ro-group')) {
      const body = child._refs?.body || child.querySelector(':scope > .ro-group-body');
      if (body) {
        for (const inner of body.children) {
          const rec = state.items.get(inner.dataset?.id);
          if (rec) out.push(rec.item);
        }
      }
      continue;
    }
    const id = child.dataset?.id;
    if (!id) continue;
    const rec = state.items.get(id);
    if (rec) out.push(rec.item);
  }
  return out;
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
  if (lastCompactIdx < 0) {
    for (const rec of state.items.values()) {
      rec.node.classList.remove('is-compacted');
    }
    el.transcript.querySelectorAll('details.ro-group').forEach((g) => g.classList.remove('is-compacted'));
    return;
  }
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
  const compactedIds = new Set();
  for (let i = 0; i < boundaryIdx; i++) {
    compactedIds.add(all[i].id);
  }
  for (const [id, rec] of state.items) {
    rec.node.classList.toggle('is-compacted', compactedIds.has(id));
  }
  el.transcript.querySelectorAll('details.ro-group').forEach((g) => updateReadOnlyGroupSummary(g));
}

let pageRequest = 0;
const positions = new Map();

export function rememberPosition() {
  if (!state.sid || state.switching) return;
  if (state.followTail && !state.detached) {
    positions.delete(state.sid);
    return;
  }
  const top = el.viewport.getBoundingClientRect().top;
  for (const [id, { node, item }] of state.items) {
    const rect = node.getBoundingClientRect();
    if (rect.height && rect.bottom > top) {
      positions.set(state.sid, {
        scroll: el.viewport.scrollTop,
        id,
        entry: item.entryId,
        delta: rect.top - top,
        start: state.start,
      });
      break;
    }
  }
}

function restoreAnchor(pos) {
  const rec =
    state.items.get(pos.id) ||
    [...state.items.values()].find((r) => pos.entry && r.item.entryId === pos.entry);
  if (!rec) return false;
  state.followTail = false;
  state.programmaticScroll = true;
  const align = () => {
    if (!rec.node.isConnected || state.followTail) return;
    state.programmaticScroll = true;
    el.viewport.scrollTop =
      pos.scroll < 2 && pos.start === state.start
        ? 0
        : el.viewport.scrollTop +
          rec.node.getBoundingClientRect().top -
          el.viewport.getBoundingClientRect().top -
          pos.delta;
  };
  align();
  requestAnimationFrame(align);
  state.lastScrollTop = el.viewport.scrollTop;
  el.jumpBtn.classList.add('show');
  return true;
}

function pageButton(text, start) {
  const wrap = document.createElement('div');
  wrap.className = 'load-older-wrap';
  const btn = document.createElement('button');
  btn.type = 'button';
  btn.className = 'load-older-btn';
  btn.textContent = text;
  btn.addEventListener('click', () => loadRange({ start }));
  wrap.appendChild(btn);
  return wrap;
}

export function mountRange(items, start, total) {
  pageRequest++;
  stopLazyExpand();
  state.start = start;
  state.total = total;
  state.detached = start + items.length < total;
  state.items.clear();
  state.dirtyAssistants.clear();
  state.dirtyTools.clear();
  state.dirtyBashes.clear();
  state.pendingScroll = false;

  const frag = document.createDocumentFragment();
  if (start > 0) {
    frag.appendChild(pageButton('↑ Earlier · ' + start, Math.max(0, start - 100)));
  }
  for (const item of items) {
    const rec = createCard(item);
    state.items.set(item.id, rec);
    frag.appendChild(rec.node);
  }
  if (state.detached) {
    frag.appendChild(pageButton('↓ Newer · ' + (total - start - items.length), start + items.length - 10));
  }
  el.transcript.replaceChildren(frag);
  el.viewport.classList.toggle('empty-mode', items.length === 0);
  if (!items.length) {
    renderHero();
  } else {
    syncReadOnlyGroups();
    applyCompactedStyling();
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

export async function loadRange(params, pos = null) {
  const seq = ++pageRequest;
  const sid = state.sid;
  try {
    const res = await fetch(scoped('/api/history?' + new URLSearchParams(params)), {
      credentials: 'same-origin',
    });
    if (!res.ok) throw new Error('History moved. Try again.');
    const page = await res.json();
    if (seq !== pageRequest || sid !== state.sid) return;
    // Live appends won the race; retain total and any actively streamed cards.
    if (page.total < state.total) page.total = state.total;
    page.items = page.items.map((item) => state.items.get(item.id)?.item || item);
    state.followTail = false;
    mountRange(page.items, page.start, page.total);
    if (!pos || !restoreAnchor(pos)) {
      state.programmaticScroll = true;
      el.viewport.scrollTop = 0;
      state.lastScrollTop = 0;
    }
    el.jumpBtn.classList.add('show');
  } catch (err) {
    if (seq === pageRequest) showToast(err.message);
  }
}

export async function revealItemById(id, index) {
  if (!state.items.has(id)) {
    await loadRange({ around: index });
  }
  return state.items.get(id) || null;
}

export function initTranscriptEvents() {
  el.viewport.addEventListener('scroll', () => {
    const curTop = el.viewport.scrollTop;
    el.topbar.classList.toggle('scrolled', curTop > 8);
    const near = isNearBottom();
    if (state.programmaticScroll) {
      state.programmaticScroll = false;
      state.lastScrollTop = curTop;
      el.jumpBtn.classList.toggle('show', !state.followTail && state.items.size > 0);
      return;
    }
    if (near && !state.detached) {
      state.followTail = true;
    } else if (curTop < state.lastScrollTop - 2) {
      state.followTail = false;
    }
    state.lastScrollTop = curTop;
    el.jumpBtn.classList.toggle('show', !state.followTail && state.items.size > 0);
  }, { passive: true });

  el.jumpBtn.addEventListener('click', () => {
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

  el.transcript.addEventListener('click', (e) => {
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
    const copyBtn = e.target.closest('button[data-copy]');
    if (copyBtn) {
      const code = copyBtn.closest('.code-wrap')?.querySelector('pre code')?.textContent || '';
      navigator.clipboard?.writeText(code).then(() => {
        copyBtn.textContent = 'Copied';
        setTimeout(() => { copyBtn.textContent = 'Copy'; }, 1200);
      });
      return;
    }
    const copyCmdBtn = e.target.closest('button[data-copy-cmd]');
    if (copyCmdBtn) {
      const cmd = copyCmdBtn.closest('.cmd-block')?.querySelector('.cmd-pre')?.textContent || '';
      navigator.clipboard?.writeText(cmd).then(() => {
        copyCmdBtn.textContent = 'Copied';
        setTimeout(() => { copyCmdBtn.textContent = 'Copy'; }, 1200);
      });
      return;
    }
    const chip = e.target.closest('button[data-starter]');
    if (chip) {
      setComposerDraft(chip.dataset.starter || '');
    }
  });
}
