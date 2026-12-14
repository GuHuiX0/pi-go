// Transcript scheduling, viewport scrolling, lazy expansion, windowed history,
// compaction dimming, and top-level transcript events.

import {
  el,
  state,
  SNAPSHOT_OLDER_BATCH,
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

function flushToolOutput(rec) {
  const item = rec.item;
  const refs = rec.refs;
  const output = item.toolOutput || '';
  if (output && !item.toolDone && !item.toolReadOnly && !refs.autoOpened && !refs.userToggled && refs.details) {
    refs.autoOpened = true;
    refs.details.open = true;
  }
  if (refs.details?.open) {
    refs.body.classList.remove('is-hidden');
    if (!refs.bodyHydrated) hydrateToolBody(item, refs);
    if (!refs.outputPre && output) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre' + (item.isError ? ' err-text' : '');
      refs.body.appendChild(pre);
      refs.outputPre = pre;
      refs.bodyKind = 'text';
    }
    if (refs.outputPre) {
      refs.outputPre.textContent = output;
      pinBoxBodyToBottom(refs);
    }
  }
}

function flushBashOutput(rec) {
  const item = rec.item;
  const refs = rec.refs;
  const output = item.bashOutput || '';
  if (refs.details?.open) {
    refs.body.classList.remove('is-hidden');
    if (!refs.bodyHydrated) hydrateBashBody(item, refs);
    if (!refs.outputPre && output) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre';
      refs.body.appendChild(pre);
      refs.outputPre = pre;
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
      if (rec) flushToolOutput(rec);
    }
    state.dirtyTools.clear();

    for (const bashId of state.dirtyBashes) {
      const rec = state.items.get(bashId);
      if (rec) flushBashOutput(rec);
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
  const out = [...state.olderItems];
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

export function renderOlderBanner() {
  if (state.olderItems.length === 0) {
    if (state.olderBanner) {
      state.olderBanner.remove();
      state.olderBanner = null;
    }
    return null;
  }
  if (!state.olderBanner) {
    const wrap = document.createElement('div');
    wrap.className = 'load-older-wrap';
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'load-older-btn';
    btn.addEventListener('click', loadOlderBatch);
    wrap.appendChild(btn);
    state.olderBanner = wrap;
  }
  const nextBatch = Math.min(SNAPSHOT_OLDER_BATCH, state.olderItems.length);
  state.olderBanner.firstChild.textContent =
    `↑ Load ${nextBatch} earlier items (${state.olderItems.length} hidden)`;
  return state.olderBanner;
}

export function loadOlderBatch() {
  if (state.olderItems.length === 0) return;
  const prevHeight = el.viewport.scrollHeight;
  const prevTop = el.viewport.scrollTop;

  const start = Math.max(0, state.olderItems.length - SNAPSHOT_OLDER_BATCH);
  const batch = state.olderItems.splice(start);
  const frag = document.createDocumentFragment();
  for (const item of batch) {
    const rec = createCard(item);
    state.items.set(item.id, rec);
    frag.appendChild(rec.node);
  }

  const banner = state.olderBanner;
  if (banner && banner.parentNode === el.transcript) {
    banner.after(frag);
  } else {
    el.transcript.prepend(frag);
  }
  renderOlderBanner();
  syncReadOnlyGroups();
  applyCompactedStyling();

  const delta = el.viewport.scrollHeight - prevHeight;
  if (delta !== 0) {
    state.programmaticScroll = true;
    el.viewport.scrollTop = prevTop + delta;
  }
  state.lastScrollTop = el.viewport.scrollTop;
}

export function revealItemById(itemId) {
  if (state.items.has(itemId)) return state.items.get(itemId);
  const idx = state.olderItems.findIndex((it) => it.id === itemId);
  if (idx < 0) return null;

  const prevHeight = el.viewport.scrollHeight;
  const prevTop = el.viewport.scrollTop;
  const batch = state.olderItems.splice(idx);
  const frag = document.createDocumentFragment();
  for (const item of batch) {
    const rec = createCard(item);
    state.items.set(item.id, rec);
    frag.appendChild(rec.node);
  }
  const banner = state.olderBanner;
  if (banner && banner.parentNode === el.transcript) {
    banner.after(frag);
  } else {
    el.transcript.prepend(frag);
  }
  renderOlderBanner();
  syncReadOnlyGroups();
  applyCompactedStyling();

  const delta = el.viewport.scrollHeight - prevHeight;
  if (delta !== 0) {
    state.programmaticScroll = true;
    el.viewport.scrollTop = prevTop + delta;
  }
  state.lastScrollTop = el.viewport.scrollTop;
  return state.items.get(itemId) || null;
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
    if (near) {
      state.followTail = true;
    } else if (curTop < state.lastScrollTop - 2) {
      state.followTail = false;
    }
    state.lastScrollTop = curTop;
    el.jumpBtn.classList.toggle('show', !state.followTail && state.items.size > 0);
  }, { passive: true });

  el.jumpBtn.addEventListener('click', () => {
    state.followTail = true;
    scrollToBottom(true);
  });

  el.transcript.addEventListener('click', (e) => {
    const thumb = e.target.closest('button.img-thumb[data-lightbox-src]');
    if (thumb) {
      openImageLightbox(thumb.dataset.lightboxSrc, thumb.dataset.lightboxCap || '');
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
