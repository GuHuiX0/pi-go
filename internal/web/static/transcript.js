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
  renderDiffHtml,
} from './markdown.js';
import { openModal } from './modal.js';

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
    diffWrap.innerHTML = renderDiffHtml(item.toolDiff);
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

  const details = document.createElement('details');
  details.className = 'box-card' + (item.isError ? ' err-card' : '') + (item.toolReadOnly ? ' ro-card' : '');
  details.open = shouldOpen;
  details.innerHTML =
    `<summary>${ICON_CHEV}<span class="st-slot">${toolStatusHtml(item)}</span>` +
    `<span class="tool-name">${escHtml(item.toolName || 'tool')}</span>` +
    `<span class="tool-arg" title="${escHtml(item.toolCmd || item.toolArg || '')}">${escHtml(item.toolArg || '')}</span>` +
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
  refs.roTag.classList.toggle('is-hidden', !item.toolReadOnly);
  refs.metaEl.textContent = toolMetaLabel(item);

  const hasBody = Boolean(item.toolCmd || item.toolDiff || item.toolOutput);
  refs.body.classList.toggle('is-hidden', !hasBody);

  if (!refs.userToggled && (item.toolDiff || item.isError)) {
    refs.details.open = true;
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
    let html = '';
    if (item.text) html += `<div class="user-text">${escHtml(item.text)}</div>`;
    if (item.images?.length) {
      html += `<div class="img-badges">${item.images.map((img) => `<span class="img-badge">${escHtml(img)}</span>`).join('')}</div>`;
    }
    wrap.innerHTML = html;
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
  if (item.kind === 'compaction') applyCompactedStyling();
  scheduleFrameFlush(true);
}

// --- Windowed History & Compaction Styling ---

export function allTranscriptItems() {
  const out = [...state.olderItems];
  for (const child of el.transcript.children) {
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
