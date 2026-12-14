// Transcript card rendering, in-place tool/bash updates, rAF batching,
// compaction dimming, windowed older loading, and per-turn rewind/branch actions.

import {
  el,
  state,
  ICON_CHEV,
  ICON_REWIND,
  ICON_BRANCH,
  SNAPSHOT_OLDER_BATCH,
  apiPost,
  fmtTokens,
  repoName,
  showToast,
  setComposerDraft,
} from './state.js';
import {
  escHtml,
  flushIncrementalMarkdown,
} from './markdown.js';
import {
  countDiffStats,
  mountDiffViewer,
} from './diff.js';
import { openImageLightbox, openModal } from './modal.js';

// --- Scroll & rAF Frame Scheduler ---

export function isNearBottom() {
  const w = el.viewport;
  return w.scrollHeight - w.scrollTop - w.clientHeight < 64;
}

export function scrollToBottom(force) {
  if (!force && !state.followTail) return;
  el.viewport.scrollTop = el.viewport.scrollHeight;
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
    if (refs.outputPre) refs.outputPre.textContent = output;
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
    if (refs.outputPre) refs.outputPre.textContent = output;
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

// --- Turn Rewind & Branch Actions ---

async function executeBranch(entryId, mode) {
  try {
    const res = await apiPost('/api/turns/branch', { entryId, mode });
    if (res.restoredText) setComposerDraft(res.restoredText);
  } catch (err) {
    showToast(err.message);
  }
}

async function executeRewind(entryId, mode) {
  try {
    const res = await apiPost('/api/turns/rewind', { entryId, mode });
    if (res.restoredText) setComposerDraft(res.restoredText);
  } catch (err) {
    showToast(err.message);
  }
}

async function requestRewind(entryId, mode, kind) {
  if (state.runState.running || !entryId) return;
  try {
    const prev = await apiPost('/api/turns/rewind/preview', { entryId, mode });
    if (!prev.removedEntries) {
      showToast('Already at the latest turn.');
      return;
    }
    const isEdit = kind === 'user' && mode === 'before';
    const title = isEdit ? 'Edit & Rewind?' : 'Rewind conversation here?';
    let body = `This will remove ${prev.removedEntries} ${prev.removedEntries === 1 ? 'entry' : 'entries'} from this session.`;
    if (isEdit) body += ' Your original prompt will be restored to the input box to edit and resend.';
    const warn = prev.hadSideEffects
      ? 'File edits or shell commands executed after this turn will remain on disk (only conversation history is rewound).'
      : '';

    openModal({
      title,
      body,
      warn,
      buttons: [
        { label: 'Cancel' },
        { label: 'Branch instead', onClick: () => executeBranch(entryId, mode) },
        { label: isEdit ? 'Edit & Rewind' : 'Rewind', variant: 'danger', onClick: () => executeRewind(entryId, mode) },
      ],
    });
  } catch (err) {
    showToast(err.message);
  }
}

export function attachCardActions(wrap, item) {
  wrap.querySelector(':scope > .card-actions')?.remove();
  if (!item.entryId) return;
  const isUser = item.kind === 'user';
  const isAssistantDone = item.kind === 'assistant' && !item.streaming;
  const isBashDone = item.kind === 'bash' && item.bashDone;
  const isCompaction = item.kind === 'compaction';
  if (!isUser && !isAssistantDone && !isBashDone && !isCompaction) return;

  wrap.classList.add('card-host');
  const mode = isUser ? 'before' : 'after';
  const bar = document.createElement('div');
  bar.className = 'card-actions';

  const btnRewind = document.createElement('button');
  btnRewind.type = 'button';
  btnRewind.className = 'card-act-btn';
  btnRewind.title = isUser ? 'Rewind & edit this prompt' : 'Rewind conversation to here';
  btnRewind.innerHTML = `${ICON_REWIND}<span>${isUser ? 'Edit' : 'Rewind'}</span>`;
  btnRewind.addEventListener('click', (e) => {
    e.stopPropagation();
    requestRewind(item.entryId, mode, item.kind);
  });

  const btnBranch = document.createElement('button');
  btnBranch.type = 'button';
  btnBranch.className = 'card-act-btn';
  btnBranch.title = isUser ? 'Branch new session before this prompt' : 'Branch new session from here';
  btnBranch.innerHTML = `${ICON_BRANCH}<span>Branch</span>`;
  btnBranch.addEventListener('click', (e) => {
    e.stopPropagation();
    executeBranch(item.entryId, mode);
  });

  bar.append(btnRewind, btnBranch);
  wrap.appendChild(bar);
}

// --- Empty Hero & Cards ---

export function clearHero() {
  const h = el.transcript.querySelector('.hero');
  if (h) h.remove();
  el.viewport.classList.remove('empty-mode');
}

export function renderHero() {
  el.viewport.classList.add('empty-mode');
  const repo = repoName(state.stats?.cwd);
  const toolsStr = state.tools.length ? state.tools.join(' · ') : 'ready';
  const starters = [
    'Summarize the architecture of this repository',
    'Review recent git changes for potential bugs',
    'Run the test suite and explain any failures',
  ];
  el.transcript.innerHTML =
    `<div class="hero">` +
    `<div class="hero-mark">π</div>` +
    `<h1>${escHtml(repo || 'pi-go')}</h1>` +
    `<p class="hero-sub">${escHtml(toolsStr)}</p>` +
    `<div class="hero-prompts">${starters.map((s) => `<button type="button" class="prompt-chip" data-starter="${escHtml(s)}">${escHtml(s)}</button>`).join('')}</div>` +
    `</div>`;
}

export function syncAssistantThought(item, refs) {
  const raw = item.thought || '';
  if (!raw) {
    refs.thoughtWrap.classList.add('is-hidden');
    return;
  }
  refs.thoughtWrap.classList.remove('is-hidden');
  refs.thoughtLabel.textContent = `Thought · ${raw.length} chars`;
  if (!refs.thoughtWrap.open) return;

  if (refs.thoughtRenderedLen < 0) {
    const trimmed = raw.trimStart();
    if (!trimmed) return;
    refs.thoughtBody.textContent = item.streaming ? trimmed : trimmed.trimEnd();
    refs.thoughtRenderedLen = raw.length;
    refs.thoughtTrimmedEnd = !item.streaming;
    return;
  }

  if (raw.length > refs.thoughtRenderedLen) {
    const delta = raw.slice(refs.thoughtRenderedLen);
    refs.thoughtBody.insertAdjacentText('beforeend', delta);
    refs.thoughtRenderedLen = raw.length;
    refs.thoughtTrimmedEnd = false;
  }
  if (!item.streaming && !refs.thoughtTrimmedEnd) {
    const cur = refs.thoughtBody.textContent || '';
    const trimmedEnd = cur.trimEnd();
    if (trimmedEnd.length !== cur.length) {
      refs.thoughtBody.textContent = trimmedEnd;
    }
    refs.thoughtTrimmedEnd = true;
  }
}

export function syncAssistantTruncBadge(wrap, item, refs) {
  const truncated = !item.streaming && item.stopReason === 'length';
  if (truncated) {
    if (!refs.truncBadge) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'trunc-badge';
      btn.textContent = 'Output truncated (max tokens) · Click to continue';
      btn.title = 'Fill "continue" in composer to resume';
      btn.addEventListener('click', () => setComposerDraft('continue'));
      wrap.appendChild(btn);
      refs.truncBadge = btn;
    }
  } else if (refs.truncBadge) {
    refs.truncBadge.remove();
    refs.truncBadge = null;
  }
}

function buildCommandBlock(cmdText) {
  const block = document.createElement('div');
  block.className = 'cmd-block';
  block.innerHTML =
    `<div class="cmd-head"><span>command</span><button type="button" class="copy-btn" data-copy-cmd>Copy</button></div>`;
  const pre = document.createElement('pre');
  pre.className = 'cmd-pre';
  pre.textContent = cmdText;
  block.appendChild(pre);
  return block;
}

function toolMetaLabel(item) {
  if (!item.toolDone) return 'running';
  const mp = [];
  if (item.toolDiff) mp.push('diff');
  else if (item.isError && (!item.toolMeta || !item.toolMeta.startsWith('exit '))) mp.push('error');
  if (item.toolMeta) mp.push(item.toolMeta);
  return mp.join(' · ');
}

function toolStatusHtml(item) {
  if (!item.toolDone) return `<span class="spin"></span>`;
  return item.isError ? `<span class="st-err">✗</span>` : `<span class="st-ok">✓</span>`;
}

function toolDiffStatsHtml(item) {
  if (item.toolDiff) {
    const { added, removed } = countDiffStats(item.toolDiff);
    if (added > 0 || removed > 0) {
      let out = '';
      if (added > 0) out += `<span class="ds-add">+${added}</span>`;
      if (removed > 0) out += `<span class="ds-del">-${removed}</span>`;
      return out;
    }
  }
  if (item.toolDone && !item.isError && item.toolName === 'write' && item.toolMeta) {
    const m = item.toolMeta.match(/(\d+)\s+lines?/);
    if (m && Number(m[1]) > 0) {
      return `<span class="ds-add">+${m[1]}</span>`;
    }
  }
  return '';
}

function hydrateToolBody(item, refs) {
  if (refs.bodyHydrated) return;
  refs.bodyHydrated = true;
  refs.body.innerHTML = '';
  refs.outputPre = null;
  refs.bodyKind = '';
  if (item.toolCmd) {
    refs.body.appendChild(buildCommandBlock(item.toolCmd));
  }
  if (item.toolDiff) {
    const diffWrap = document.createElement('div');
    diffWrap.className = 'diff-pre';
    mountDiffViewer(diffWrap, item.toolDiff);
    refs.body.appendChild(diffWrap);
    refs.bodyKind = 'diff';
  } else if (item.toolOutput) {
    const pre = document.createElement('pre');
    pre.className = 'box-pre' + (item.isError ? ' err-text' : '');
    pre.textContent = item.toolOutput;
    refs.body.appendChild(pre);
    refs.outputPre = pre;
    refs.bodyKind = 'text';
  }
}

function populateToolCard(wrap, item, refs) {
  const hasBody = Boolean(item.toolCmd || item.toolDiff || item.toolOutput);
  const shouldOpen = state.expandTools || Boolean(item.toolDiff) || Boolean(item.isError) || (!item.toolDone && Boolean(item.toolOutput));
  const diffStats = toolDiffStatsHtml(item);

  const details = document.createElement('details');
  details.className = 'box-card' + (item.isError ? ' err-card' : '') + (item.toolReadOnly ? ' ro-card' : '');
  details.open = shouldOpen;
  details.innerHTML =
    `<summary>${ICON_CHEV}<span class="st-slot">${toolStatusHtml(item)}</span>` +
    `<span class="tool-name">${escHtml(item.toolName || 'tool')}</span>` +
    `<span class="tool-arg" title="${escHtml(item.toolCmd || item.toolArg || '')}">${escHtml(item.toolArg || '')}</span>` +
    `<span class="diff-stats${diffStats ? '' : ' is-hidden'}">${diffStats}</span>` +
    `<span class="ro-tag${item.toolReadOnly ? '' : ' is-hidden'}" title="Read-only tool">ro</span>` +
    `<span class="meta-tag">${escHtml(toolMetaLabel(item))}</span></summary>`;

  const summary = details.firstElementChild;
  const body = document.createElement('div');
  body.className = 'box-body';
  if (!hasBody) body.classList.add('is-hidden');
  details.appendChild(body);

  refs.item = item;
  refs.body = body;
  refs.details = details;
  refs.statusSlot = summary.querySelector('.st-slot');
  refs.nameEl = summary.querySelector('.tool-name');
  refs.argEl = summary.querySelector('.tool-arg');
  refs.diffStatsEl = summary.querySelector('.diff-stats');
  refs.roTag = summary.querySelector('.ro-tag');
  refs.metaEl = summary.querySelector('.meta-tag');
  refs.outputPre = null;
  refs.bodyKind = '';
  refs.bodyHydrated = false;
  refs.userToggled = false;

  summary.addEventListener('click', () => { refs.userToggled = true; });
  summary.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') refs.userToggled = true;
  });

  if (hasBody && details.open) {
    hydrateToolBody(item, refs);
  }
  details.addEventListener('toggle', () => {
    const cur = refs.item;
    if (details.open && (cur.toolCmd || cur.toolDiff || cur.toolOutput)) {
      body.classList.remove('is-hidden');
      hydrateToolBody(cur, refs);
    }
  });

  wrap.innerHTML = '';
  wrap.appendChild(details);
}

export function updateToolCardInPlace(rec) {
  const item = rec.item;
  const refs = rec.refs;
  refs.item = item;
  if (!refs.details) {
    populateToolCard(rec.node, item, refs);
    return;
  }

  refs.details.classList.toggle('err-card', Boolean(item.isError));
  refs.details.classList.toggle('ro-card', Boolean(item.toolReadOnly));
  refs.statusSlot.innerHTML = toolStatusHtml(item);
  refs.nameEl.textContent = item.toolName || 'tool';
  refs.argEl.textContent = item.toolArg || '';
  refs.argEl.title = item.toolCmd || item.toolArg || '';
  const diffStats = toolDiffStatsHtml(item);
  refs.diffStatsEl.innerHTML = diffStats;
  refs.diffStatsEl.classList.toggle('is-hidden', !diffStats);
  refs.roTag.classList.toggle('is-hidden', !item.toolReadOnly);
  refs.metaEl.textContent = toolMetaLabel(item);

  const hasBody = Boolean(item.toolCmd || item.toolDiff || item.toolOutput);
  refs.body.classList.toggle('is-hidden', !hasBody);

  if (!refs.userToggled && (item.toolDiff || item.isError)) {
    refs.details.open = true;
  }

  const parentGroup = rec.node.closest('details.ro-group');
  if (parentGroup) {
    updateReadOnlyGroupSummary(parentGroup);
  }

  if (!refs.details.open) {
    refs.bodyHydrated = false;
    refs.outputPre = null;
    refs.bodyKind = '';
    return;
  }

  if (!hasBody) {
    refs.body.innerHTML = '';
    refs.outputPre = null;
    refs.bodyKind = '';
    refs.bodyHydrated = true;
    return;
  }

  if (item.toolDiff) {
    const prevScroll = refs.body.scrollTop;
    refs.bodyHydrated = false;
    hydrateToolBody(item, refs);
    refs.body.scrollTop = prevScroll;
    return;
  }

  if (refs.bodyHydrated && refs.bodyKind === 'text' && refs.outputPre && item.toolOutput) {
    refs.outputPre.className = 'box-pre' + (item.isError ? ' err-text' : '');
    refs.outputPre.textContent = item.toolOutput;
    return;
  }

  const prevScroll = refs.body.scrollTop;
  refs.bodyHydrated = false;
  hydrateToolBody(item, refs);
  refs.body.scrollTop = prevScroll;
}

function bashStatusHtml(item) {
  if (!item.bashDone) return `<span class="spin"></span>`;
  if (item.isError || item.bashExitCode !== 0) return `<span class="st-err">exit ${item.bashExitCode}</span>`;
  if (item.bashCancelled) return `<span class="st-run">stopped</span>`;
  return `<span class="st-ok">✓</span>`;
}

function isBashError(item) {
  return Boolean(item.bashDone && (item.isError || item.bashExitCode !== 0));
}

function hasBashLongCmd(item) {
  return Boolean(item.bashCmd && (item.bashCmd.includes('\n') || item.bashCmd.length > 80));
}

function hydrateBashBody(item, refs) {
  if (refs.bodyHydrated) return;
  refs.bodyHydrated = true;
  refs.body.innerHTML = '';
  refs.outputPre = null;
  refs.spillEl = null;
  if (hasBashLongCmd(item)) {
    refs.body.appendChild(buildCommandBlock(item.bashCmd));
  }
  if (item.bashOutput) {
    const pre = document.createElement('pre');
    pre.className = 'box-pre';
    pre.textContent = item.bashOutput;
    refs.body.appendChild(pre);
    refs.outputPre = pre;
  }
  if (item.bashTruncated && item.bashSpill) {
    const spill = document.createElement('div');
    spill.className = 'spill-note';
    spill.textContent = 'Full output: ' + item.bashSpill;
    refs.body.appendChild(spill);
    refs.spillEl = spill;
  }
}

function populateBashCard(wrap, item, refs) {
  const prefix = item.bashExcluded ? '!!' : '$';
  const scope = item.bashExcluded ? 'local' : 'context';
  const hasBody = Boolean(hasBashLongCmd(item) || item.bashOutput || (item.bashTruncated && item.bashSpill));

  const details = document.createElement('details');
  details.className = 'box-card' + (isBashError(item) ? ' err-card' : '');
  details.open = state.expandTools || !item.bashDone || isBashError(item);
  details.innerHTML =
    `<summary>${ICON_CHEV}<span class="st-slot">${bashStatusHtml(item)}</span>` +
    `<span class="bash-tag">${prefix}</span>` +
    `<span class="tool-arg" title="${escHtml(item.bashCmd || '')}">${escHtml(item.bashCmd || '')}</span>` +
    `<span class="meta-tag">${scope}</span></summary>`;

  const summary = details.firstElementChild;
  const body = document.createElement('div');
  body.className = 'box-body';
  if (!hasBody) body.classList.add('is-hidden');
  details.appendChild(body);

  refs.item = item;
  refs.body = body;
  refs.details = details;
  refs.statusSlot = summary.querySelector('.st-slot');
  refs.argEl = summary.querySelector('.tool-arg');
  refs.outputPre = null;
  refs.spillEl = null;
  refs.bodyHydrated = false;
  refs.userToggled = false;

  summary.addEventListener('click', () => { refs.userToggled = true; });
  summary.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') refs.userToggled = true;
  });

  if (hasBody && details.open) {
    hydrateBashBody(item, refs);
  }
  details.addEventListener('toggle', () => {
    const cur = refs.item;
    if (details.open && (hasBashLongCmd(cur) || cur.bashOutput || (cur.bashTruncated && cur.bashSpill))) {
      body.classList.remove('is-hidden');
      hydrateBashBody(cur, refs);
    }
  });

  wrap.innerHTML = '';
  wrap.appendChild(details);
}

export function updateBashCardInPlace(rec) {
  const item = rec.item;
  const refs = rec.refs;
  refs.item = item;
  if (!refs.details) {
    populateBashCard(rec.node, item, refs);
    return;
  }

  const err = isBashError(item);
  refs.details.classList.toggle('err-card', err);
  refs.statusSlot.innerHTML = bashStatusHtml(item);
  refs.argEl.textContent = item.bashCmd || '';
  refs.argEl.title = item.bashCmd || '';

  const hasBody = Boolean(hasBashLongCmd(item) || item.bashOutput || (item.bashTruncated && item.bashSpill));
  refs.body.classList.toggle('is-hidden', !hasBody);

  if (!refs.userToggled && err) {
    refs.details.open = true;
  }

  if (!refs.details.open) {
    refs.bodyHydrated = false;
    refs.outputPre = null;
    refs.spillEl = null;
    return;
  }

  if (!hasBody) {
    refs.body.innerHTML = '';
    refs.outputPre = null;
    refs.spillEl = null;
    refs.bodyHydrated = true;
    return;
  }

  if (!refs.bodyHydrated) {
    hydrateBashBody(item, refs);
    return;
  }

  if (item.bashOutput) {
    if (!refs.outputPre) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre';
      if (refs.spillEl) refs.body.insertBefore(pre, refs.spillEl);
      else refs.body.appendChild(pre);
      refs.outputPre = pre;
    }
    refs.outputPre.textContent = item.bashOutput;
  } else if (refs.outputPre) {
    refs.outputPre.remove();
    refs.outputPre = null;
  }

  if (item.bashTruncated && item.bashSpill) {
    if (!refs.spillEl) {
      const spill = document.createElement('div');
      spill.className = 'spill-note';
      refs.body.appendChild(spill);
      refs.spillEl = spill;
    }
    refs.spillEl.textContent = 'Full output: ' + item.bashSpill;
  } else if (refs.spillEl) {
    refs.spillEl.remove();
    refs.spillEl = null;
  }
}

export function createCard(item) {
  if (item.text) item.text = item.text.replace(/\r\n/g, '\n');
  const wrap = document.createElement('div');
  wrap.dataset.id = item.id;
  const refs = {};

  if (item.kind === 'user') {
    wrap.className = 'msg-user';
    if (item.text) {
      const txt = document.createElement('div');
      txt.className = 'user-text';
      txt.textContent = item.text;
      wrap.appendChild(txt);
    }
    if (item.imageRefs?.length) {
      const strip = document.createElement('div');
      strip.className = 'img-thumbs';
      for (const ref of item.imageRefs) {
        if (ref.url) {
          const btn = document.createElement('button');
          btn.type = 'button';
          btn.className = 'img-thumb';
          btn.dataset.lightboxSrc = ref.url;
          btn.dataset.lightboxCap = ref.label || '';
          btn.title = ref.label || 'Click to view image';

          const img = document.createElement('img');
          img.src = ref.url;
          img.loading = 'lazy';
          img.alt = ref.label || 'attached image';
          img.addEventListener('error', () => {
            const badge = document.createElement('span');
            badge.className = 'img-badge';
            badge.textContent = ref.label || 'image';
            btn.replaceWith(badge);
          });

          const cap = document.createElement('span');
          cap.className = 'img-thumb-cap';
          cap.textContent = ref.label || 'image';

          btn.append(img, cap);
          strip.appendChild(btn);
        } else {
          const badge = document.createElement('span');
          badge.className = 'img-badge';
          badge.textContent = ref.label || 'image';
          strip.appendChild(badge);
        }
      }
      wrap.appendChild(strip);
    } else if (item.images?.length) {
      const badges = document.createElement('div');
      badges.className = 'img-badges';
      badges.innerHTML = item.images.map((img) => `<span class="img-badge">${escHtml(img)}</span>`).join('');
      wrap.appendChild(badges);
    }
  } else if (item.kind === 'assistant') {
    wrap.className = 'msg-assistant';
    wrap.innerHTML =
      `<details class="thought is-hidden"><summary>${ICON_CHEV}<span class="th-label"></span></summary><div class="thought-body"></div></details>` +
      `<div class="md"><div class="md-blocks"></div><div class="md-tail"></div></div>` +
      `<span class="stream-caret is-hidden"></span>`;
    refs.thoughtWrap = wrap.querySelector('details.thought');
    refs.thoughtWrap.open = state.showThinking;
    refs.thoughtLabel = refs.thoughtWrap.querySelector('.th-label');
    refs.thoughtBody = refs.thoughtWrap.querySelector('.thought-body');
    refs.thoughtRenderedLen = -1;
    refs.thoughtTrimmedEnd = false;
    refs.mdBlocks = wrap.querySelector('.md-blocks');
    refs.mdTail = wrap.querySelector('.md-tail');
    refs.caret = wrap.querySelector('.stream-caret');
    refs.committedOffset = 0;
    refs.liveCodeEl = null;
    refs.liveCodeFenceLen = 0;
    refs.liveCodeScanPos = 0;
    refs.liveCodeRendered = 0;
    refs.dirtyThought = false;
    refs.dirtyText = false;

    refs.thoughtWrap.addEventListener('toggle', () => {
      if (refs.thoughtWrap.open) {
        syncAssistantThought(item, refs);
      }
    });

    syncAssistantThought(item, refs);
    flushIncrementalMarkdown(item, refs);
    refs.caret.classList.toggle('is-hidden', !item.streaming);
    syncAssistantTruncBadge(wrap, item, refs);
  } else if (item.kind === 'tool') {
    populateToolCard(wrap, item, refs);
  } else if (item.kind === 'bash') {
    populateBashCard(wrap, item, refs);
  } else if (item.kind === 'compaction') {
    wrap.className = 'card-compact';
    const meta = [];
    if (item.compactMod?.length) meta.push(`Modified: ${item.compactMod.join(', ')}`);
    if (item.compactRead?.length) meta.push(`Read: ${item.compactRead.join(', ')}`);
    const head = document.createElement('div');
    head.className = 'compact-head';
    const reasonTag = item.compactReason ? ` (${item.compactReason})` : '';
    head.textContent = `Context compacted${reasonTag} · ~${fmtTokens(item.compactBefore)} tokens`;
    wrap.appendChild(head);
    if (meta.length) {
      const mDiv = document.createElement('div');
      mDiv.className = 'compact-meta';
      mDiv.innerHTML = meta.map(escHtml).join('<br>');
      wrap.appendChild(mDiv);
    }
    if (item.compactSummary) {
      const details = document.createElement('details');
      details.open = state.expandTools;
      details.innerHTML = '<summary>Checkpoint summary</summary>';
      const body = document.createElement('div');
      body.className = 'box-pre';
      details.appendChild(body);
      let hydrated = false;
      const hydrate = () => {
        if (hydrated) return;
        hydrated = true;
        body.textContent = item.compactSummary;
      };
      if (details.open) hydrate();
      details.addEventListener('toggle', () => { if (details.open) hydrate(); });
      wrap.appendChild(details);
    }
  } else if (item.kind === 'notice') {
    wrap.className = 'card-notice' + (item.isError ? ' err' : '');
    wrap.textContent = (item.isError ? 'error: ' : '') + (item.text || '');
  }

  attachCardActions(wrap, item);
  return { item, node: wrap, refs };
}

export function addItem(item) {
  clearHero();
  const rec = createCard(item);
  state.items.set(item.id, rec);
  el.transcript.appendChild(rec.node);
  if (item.kind === 'tool' && item.toolReadOnly) syncReadOnlyGroups();
  if (item.kind === 'compaction') applyCompactedStyling();
  scheduleFrameFlush(true);
}

// --- Consecutive Read-Only Tool Stacking ---

function isGroupableReadOnlyCard(node) {
  const id = node?.dataset?.id;
  if (!id) return false;
  const rec = state.items.get(id);
  return Boolean(rec && rec.item.kind === 'tool' && rec.item.toolReadOnly);
}

function createReadOnlyGroup() {
  const grp = document.createElement('details');
  grp.className = 'ro-group';
  grp.open = state.expandTools;
  grp.innerHTML =
    `<summary>${ICON_CHEV}<span class="st-slot"></span>` +
    `<span class="ro-group-title"></span>` +
    `<span class="meta-tag ro-group-meta"></span></summary>` +
    `<div class="ro-group-body"></div>`;
  const summary = grp.firstElementChild;
  summary.addEventListener('click', () => { grp.dataset.userToggled = '1'; });
  summary.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') grp.dataset.userToggled = '1';
  });
  return grp;
}

export function updateReadOnlyGroupSummary(grp) {
  const body = grp.querySelector(':scope > .ro-group-body');
  if (!body) return;
  let total = 0;
  let reads = 0;
  let others = 0;
  let running = 0;
  let errors = 0;
  let allCompacted = true;

  for (const child of body.children) {
    const rec = state.items.get(child.dataset?.id);
    if (!rec) continue;
    total++;
    if (rec.item.toolName === 'read') reads++;
    else others++;
    if (!rec.item.toolDone) running++;
    if (rec.item.isError) errors++;
    if (!child.classList.contains('is-compacted')) allCompacted = false;
  }

  const parts = [];
  if (reads > 0) parts.push(`${reads} ${reads === 1 ? 'file' : 'files'}`);
  if (others > 0) parts.push(`${others} ${others === 1 ? 'check' : 'checks'}`);
  const verb = running > 0 ? 'Exploring' : 'Explored';
  const titleText = parts.length ? `${verb} ${parts.join(' · ')}` : `${verb} ${total} steps`;

  const statusSlot = grp.querySelector(':scope > summary .st-slot');
  const titleEl = grp.querySelector(':scope > summary .ro-group-title');
  const metaEl = grp.querySelector(':scope > summary .ro-group-meta');

  if (running > 0) {
    statusSlot.innerHTML = '<span class="spin"></span>';
    metaEl.textContent = `${total - running}/${total}`;
  } else if (errors > 0) {
    statusSlot.innerHTML = '<span class="st-err">✗</span>';
    metaEl.textContent = `${errors} error${errors > 1 ? 's' : ''} · ${total} calls`;
  } else {
    statusSlot.innerHTML = '<span class="st-ok">✓</span>';
    metaEl.textContent = `${total} calls`;
  }
  titleEl.textContent = titleText;
  grp.classList.toggle('err-group', errors > 0);
  grp.classList.toggle('is-compacted', total > 0 && allCompacted);

  if (!grp.dataset.userToggled && errors > 0) {
    grp.open = true;
  }
}

export function syncReadOnlyGroups() {
  const children = [...el.transcript.children];
  let i = 0;
  while (i < children.length) {
    const child = children[i];
    const isGrp = child.classList?.contains('ro-group');
    if (!isGrp && !isGroupableReadOnlyCard(child)) {
      i++;
      continue;
    }

    // Collect maximal contiguous run of read-only tool cards and existing ro-groups.
    let j = i;
    const runNodes = [];
    let existingGrp = null;
    while (j < children.length) {
      const cur = children[j];
      if (cur.classList?.contains('ro-group')) {
        if (!existingGrp) existingGrp = cur;
        const body = cur.querySelector(':scope > .ro-group-body');
        if (body) {
          for (const inner of [...body.children]) {
            if (isGroupableReadOnlyCard(inner)) runNodes.push(inner);
          }
        }
        j++;
      } else if (isGroupableReadOnlyCard(cur)) {
        runNodes.push(cur);
        j++;
      } else {
        break;
      }
    }

    if (runNodes.length < 2) {
      // Unwrap singleton group if any.
      if (existingGrp) {
        for (const n of runNodes) el.transcript.insertBefore(n, existingGrp);
        existingGrp.remove();
      }
      i = j;
      continue;
    }

    const targetGrp = existingGrp || createReadOnlyGroup();
    const anchor = children[i];
    if (targetGrp !== anchor) {
      el.transcript.insertBefore(targetGrp, anchor);
    }
    const targetBody = targetGrp.querySelector(':scope > .ro-group-body');
    for (const n of runNodes) {
      if (n.parentNode !== targetBody) {
        targetBody.appendChild(n);
      }
    }
    // Remove any secondary merged groups in the run.
    for (let k = i; k < j; k++) {
      if (children[k] !== targetGrp && children[k].classList?.contains('ro-group')) {
        children[k].remove();
      }
    }
    updateReadOnlyGroupSummary(targetGrp);
    i = j;
  }
}

// --- Windowed History & Compaction Styling ---

export function allTranscriptItems() {
  const out = [...state.olderItems];
  for (const child of el.transcript.children) {
    if (child.classList?.contains('ro-group')) {
      const body = child.querySelector(':scope > .ro-group-body');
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

  el.viewport.scrollTop = prevTop + (el.viewport.scrollHeight - prevHeight);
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
  el.viewport.scrollTop = prevTop + (el.viewport.scrollHeight - prevHeight);
  return state.items.get(itemId) || null;
}

export function initTranscriptEvents() {
  el.viewport.addEventListener('scroll', () => {
    el.topbar.classList.toggle('scrolled', el.viewport.scrollTop > 8);
    state.followTail = isNearBottom();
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
