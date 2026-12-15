// Transcript card builders, capped pre viewers, live box-body scrolling,
// turn rewind/branch actions, and O(1) read-only exploration grouping.

import {
  el,
  state,
  ICON_CHEV,
  ICON_REWIND,
  ICON_BRANCH,
  apiPost,
  scoped,
  fmtTokens,
  repoName,
  showToast,
  setComposerDraft,
} from './state.js';
import {
  escHtml,
  flushIncrementalMarkdown,
  renderMarkdown,
} from './markdown.js';
import {
  countDiffStats,
  mountDiffViewer,
} from './diff.js';
import { openModal } from './modal.js';

export const PRE_INITIAL_MAX_LINES = 250;

// --- Capped Pre Viewer & Live Box-Body Tail Scroll ---

export function mountPreViewer(container, text, className, insertBeforeNode = null) {
  const pre = document.createElement('pre');
  pre.className = className;
  const str = String(text ?? '');
  let lines = 0;
  let pos = 0;
  let cutIdx = -1;
  while (pos <= str.length) {
    const nl = str.indexOf('\n', pos);
    lines++;
    if (lines === PRE_INITIAL_MAX_LINES && nl !== -1 && nl + 1 < str.length) {
      cutIdx = nl;
    }
    if (nl === -1) break;
    pos = nl + 1;
  }

  let moreBtn = null;
  if (cutIdx !== -1) {
    const remaining = lines - PRE_INITIAL_MAX_LINES;
    pre.textContent = str.slice(0, cutIdx);
    moreBtn = document.createElement('button');
    moreBtn.type = 'button';
    moreBtn.className = 'diff-more-btn';
    moreBtn.dataset.preMore = '1';
    moreBtn.textContent = `Show remaining ${remaining} lines`;
    moreBtn.addEventListener('click', () => {
      moreBtn.remove();
      pre.textContent = str;
    });
  } else {
    pre.textContent = str;
  }

  if (insertBeforeNode) {
    container.insertBefore(pre, insertBeforeNode);
    if (moreBtn) container.insertBefore(moreBtn, insertBeforeNode);
  } else {
    container.appendChild(pre);
    if (moreBtn) container.appendChild(moreBtn);
  }
  return { pre, moreBtn };
}

function attachBoxBodyScrollTracker(body, refs) {
  refs.bodyFollowTail = true;
  refs.bodyLastScrollTop = 0;
  refs.bodyProgrammaticScroll = false;
  body.addEventListener('scroll', () => {
    const curTop = body.scrollTop;
    const near = body.scrollHeight - curTop - body.clientHeight < 24;
    if (refs.bodyProgrammaticScroll) {
      refs.bodyProgrammaticScroll = false;
      refs.bodyLastScrollTop = curTop;
      return;
    }
    if (near) {
      refs.bodyFollowTail = true;
    } else if (curTop < refs.bodyLastScrollTop - 2) {
      refs.bodyFollowTail = false;
    }
    refs.bodyLastScrollTop = curTop;
  }, { passive: true });
}

export function pinBoxBodyToBottom(refs) {
  if (!refs.bodyFollowTail || !refs.body) return;
  const prevTop = refs.body.scrollTop;
  const targetTop = refs.body.scrollHeight - refs.body.clientHeight;
  if (Math.abs(targetTop - prevTop) >= 1) {
    refs.bodyProgrammaticScroll = true;
    refs.body.scrollTop = refs.body.scrollHeight;
  }
  refs.bodyLastScrollTop = refs.body.scrollTop;
}

// --- Turn Rewind & Branch Actions ---

async function executeBranch(entryId, mode) {
  try {
    const res = await apiPost('/api/activate', { action: 'fork', entryId, mode });
    if (!res.sessionId && res.restoredText) setComposerDraft(res.restoredText);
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

// --- Empty Hero & Assistant Helpers ---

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

// --- Tool & Bash Cards ---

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

export function loadBody(item, refs) {
  if (refs.loading) return refs.loading;
  refs.body.textContent = 'Loading output…';
  refs.loading = fetch(scoped('/api/history?item=' + encodeURIComponent(item.id)), {
    credentials: 'same-origin',
  })
    .then(async (res) => {
      if (!res.ok) throw new Error();
      const full = await res.json();
      if (refs.item !== item) return;
      Object.assign(item, full, { deferred: false });
      refs.bodyHydrated = false;
      if (item.kind === 'bash') hydrateBashBody(item, refs);
      else hydrateToolBody(item, refs);
    })
    .catch(() => {
      refs.body.textContent = 'Could not load output. Reopen to retry.';
    })
    .finally(() => {
      refs.loading = null;
    });
  return refs.loading;
}

export function hydrateToolBody(item, refs) {
  if (item.deferred) return loadBody(item, refs);
  if (refs.bodyHydrated) return;
  refs.bodyHydrated = true;
  refs.body.innerHTML = '';
  refs.outputPre = null;
  refs.moreBtn = null;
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
    const cls = 'box-pre' + (item.isError ? ' err-text' : '');
    if (item.toolDone) {
      const mounted = mountPreViewer(refs.body, item.toolOutput, cls);
      refs.outputPre = mounted.pre;
      refs.moreBtn = mounted.moreBtn;
    } else {
      const pre = document.createElement('pre');
      pre.className = cls;
      pre.textContent = item.toolOutput;
      refs.body.appendChild(pre);
      refs.outputPre = pre;
    }
    refs.bodyKind = 'text';
  }
}

function populateToolCard(wrap, item, refs) {
  const hasBody = Boolean(item.deferred || item.toolCmd || item.toolDiff || item.toolOutput);
  const shouldOpen = state.expandTools || (item.toolName !== 'bash' &&
    (item.toolDiff || item.isError || (!item.toolDone && item.toolOutput)));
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
  refs.moreBtn = null;
  refs.bodyKind = '';
  refs.bodyHydrated = false;
  refs.userToggled = false;
  attachBoxBodyScrollTracker(body, refs);

  summary.addEventListener('click', () => { refs.userToggled = true; });
  summary.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') refs.userToggled = true;
  });

  if (hasBody && details.open) {
    hydrateToolBody(item, refs);
  }
  details.addEventListener('toggle', () => {
    const cur = refs.item;
    if (details.open && (cur.deferred || cur.toolCmd || cur.toolDiff || cur.toolOutput)) {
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

  const hasBody = Boolean(item.deferred || item.toolCmd || item.toolDiff || item.toolOutput);
  refs.body.classList.toggle('is-hidden', !hasBody);

  if (item.toolName !== 'bash' && !refs.userToggled && (item.toolDiff || item.isError)) {
    refs.details.open = true;
  }

  const parentGroup = rec.node.closest('details.ro-group');
  if (parentGroup) {
    updateReadOnlyGroupSummary(parentGroup);
  }

  if (!refs.details.open) {
    refs.bodyHydrated = false;
    refs.outputPre = null;
    refs.moreBtn = null;
    refs.bodyKind = '';
    return;
  }

  if (!hasBody) {
    refs.body.innerHTML = '';
    refs.outputPre = null;
    refs.moreBtn = null;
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

  if (refs.bodyHydrated && refs.bodyKind === 'text' && refs.outputPre && item.toolOutput && !item.toolDone) {
    refs.outputPre.className = 'box-pre' + (item.isError ? ' err-text' : '');
    refs.outputPre.textContent = item.toolOutput;
    pinBoxBodyToBottom(refs);
    return;
  }

  const prevScroll = refs.body.scrollTop;
  refs.bodyHydrated = false;
  hydrateToolBody(item, refs);
  if (!item.toolDone && refs.bodyFollowTail) {
    pinBoxBodyToBottom(refs);
  } else {
    refs.body.scrollTop = prevScroll;
  }
}

function bashStatusHtml(item) {
  if (!item.bashDone) return `<span class="spin"></span>`;
  if (item.bashCancelled) return `<span class="st-run">stopped</span>`;
  if (isBashError(item)) {
    const label = item.bashExitCode ? 'exit ' + item.bashExitCode : 'failed';
    return `<span class="st-err">${escHtml(label)}</span>`;
  }
  return `<span class="st-ok">✓</span>`;
}

function isBashError(item) {
  // Zero exit codes are omitted from the JSON payload.
  return Boolean(item.bashDone && !item.bashCancelled && (item.isError || item.bashExitCode));
}

function hasBashLongCmd(item) {
  return Boolean(item.bashCmd && (item.bashCmd.includes('\n') || item.bashCmd.length > 80));
}

export function hydrateBashBody(item, refs) {
  if (item.deferred) return loadBody(item, refs);
  if (refs.bodyHydrated) return;
  refs.bodyHydrated = true;
  refs.body.innerHTML = '';
  refs.outputPre = null;
  refs.moreBtn = null;
  refs.spillEl = null;
  if (hasBashLongCmd(item)) {
    refs.body.appendChild(buildCommandBlock(item.bashCmd));
  }
  if (item.bashOutput) {
    if (item.bashDone) {
      const mounted = mountPreViewer(refs.body, item.bashOutput, 'box-pre');
      refs.outputPre = mounted.pre;
      refs.moreBtn = mounted.moreBtn;
    } else {
      const pre = document.createElement('pre');
      pre.className = 'box-pre';
      pre.textContent = item.bashOutput;
      refs.body.appendChild(pre);
      refs.outputPre = pre;
    }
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
  const hasBody = Boolean(item.deferred || hasBashLongCmd(item) || item.bashOutput || (item.bashTruncated && item.bashSpill));

  const details = document.createElement('details');
  details.className = 'box-card' + (isBashError(item) ? ' err-card' : '');
  details.open = state.expandTools;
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
  refs.moreBtn = null;
  refs.spillEl = null;
  refs.bodyHydrated = false;
  refs.userToggled = false;
  attachBoxBodyScrollTracker(body, refs);

  summary.addEventListener('click', () => { refs.userToggled = true; });
  summary.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') refs.userToggled = true;
  });

  if (hasBody && details.open) {
    hydrateBashBody(item, refs);
  }
  details.addEventListener('toggle', () => {
    const cur = refs.item;
    if (details.open && (cur.deferred || hasBashLongCmd(cur) || cur.bashOutput || (cur.bashTruncated && cur.bashSpill))) {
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

  const hasBody = Boolean(item.deferred || hasBashLongCmd(item) || item.bashOutput || (item.bashTruncated && item.bashSpill));
  refs.body.classList.toggle('is-hidden', !hasBody);

  if (!refs.details.open) {
    refs.bodyHydrated = false;
    refs.outputPre = null;
    refs.moreBtn = null;
    refs.spillEl = null;
    return;
  }

  if (!hasBody) {
    refs.body.innerHTML = '';
    refs.outputPre = null;
    refs.moreBtn = null;
    refs.spillEl = null;
    refs.bodyHydrated = true;
    return;
  }

  if (!refs.bodyHydrated) {
    hydrateBashBody(item, refs);
    return;
  }

  if (item.bashDone) {
    const prevScroll = refs.body.scrollTop;
    const wasAtTail = refs.bodyFollowTail;
    refs.bodyHydrated = false;
    hydrateBashBody(item, refs);
    if (wasAtTail) pinBoxBodyToBottom(refs);
    else refs.body.scrollTop = prevScroll;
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
    pinBoxBodyToBottom(refs);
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
      // Preserve whitespace in ordinary prompts and the original text for rewind.
      const rich = /`{3}|~{3}|\$|\\(?:\(|\[)/.test(item.text) && renderMarkdown(item.text);
      if (rich && (rich.includes('class="code-wrap"') || rich.includes('class="katex"'))) {
        txt.classList.add('md');
        txt.innerHTML = rich;
      } else {
        txt.textContent = item.text;
      }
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
          btn.dataset.lightboxSrc = scoped(ref.url);
          btn.dataset.lightboxCap = ref.label || '';
          btn.title = ref.label || 'Click to view image';

          const img = document.createElement('img');
          img.src = scoped(ref.url);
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
    refs.liveCodeStart = 0;
    refs.liveCodeFenceLen = 0;
    refs.liveCodeScanPos = 0;
    refs.liveCodeRendered = 0;
    refs.lastTailText = '';
    refs.lastTailPaintAt = 0;
    refs.tailTimer = null;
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
  const body = grp.lastElementChild;
  grp._refs = {
    body,
    statusSlot: summary.querySelector('.st-slot'),
    titleEl: summary.querySelector('.ro-group-title'),
    metaEl: summary.querySelector('.ro-group-meta'),
  };
  summary.addEventListener('click', () => { grp.dataset.userToggled = '1'; });
  summary.addEventListener('keydown', (e) => {
    if (e.key === 'Enter' || e.key === ' ') grp.dataset.userToggled = '1';
  });
  return grp;
}

export function updateReadOnlyGroupSummary(grp) {
  const r = grp._refs;
  const body = r?.body || grp.querySelector(':scope > .ro-group-body');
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

  const statusSlot = r?.statusSlot || grp.querySelector(':scope > summary .st-slot');
  const titleEl = r?.titleEl || grp.querySelector(':scope > summary .ro-group-title');
  const metaEl = r?.metaEl || grp.querySelector(':scope > summary .ro-group-meta');

  const nextStatus = running > 0 ? 'run' : errors > 0 ? 'err' : 'ok';
  if (grp.dataset.status !== nextStatus) {
    grp.dataset.status = nextStatus;
    statusSlot.innerHTML =
      nextStatus === 'run' ? '<span class="spin"></span>' :
      nextStatus === 'err' ? '<span class="st-err">✗</span>' :
      '<span class="st-ok">✓</span>';
  }
  metaEl.textContent =
    nextStatus === 'run' ? `${total - running}/${total}` :
    nextStatus === 'err' ? `${errors} error${errors > 1 ? 's' : ''} · ${total} calls` :
    `${total} calls`;
  titleEl.textContent = titleText;
  grp.classList.toggle('err-group', errors > 0);
  grp.classList.toggle('is-compacted', total > 0 && allCompacted);

  if (!grp.dataset.userToggled && errors > 0) {
    grp.open = true;
  }
}

// O(1) incremental grouping when a new read-only tool card is appended at the tail.
export function groupTailReadOnlyCard(node) {
  if (!isGroupableReadOnlyCard(node)) return;
  const prev = node.previousElementSibling;
  if (!prev) return;
  if (prev.classList?.contains('ro-group')) {
    const body = prev._refs?.body || prev.querySelector(':scope > .ro-group-body');
    if (body) {
      body.appendChild(node);
      updateReadOnlyGroupSummary(prev);
    }
    return;
  }
  if (isGroupableReadOnlyCard(prev)) {
    const grp = createReadOnlyGroup();
    el.transcript.insertBefore(grp, prev);
    const body = grp._refs?.body || grp.querySelector(':scope > .ro-group-body');
    body.append(prev, node);
    updateReadOnlyGroupSummary(grp);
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
        const body = cur._refs?.body || cur.querySelector(':scope > .ro-group-body');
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
      if (existingGrp) {
        for (const n of runNodes) el.transcript.insertBefore(n, existingGrp);
        existingGrp.remove();
      }
      i = j;
      continue;
    }

    let mutated = !existingGrp;
    const targetGrp = existingGrp || createReadOnlyGroup();
    const anchor = children[i];
    if (targetGrp !== anchor) {
      el.transcript.insertBefore(targetGrp, anchor);
      mutated = true;
    }
    const targetBody = targetGrp._refs?.body || targetGrp.querySelector(':scope > .ro-group-body');
    for (const n of runNodes) {
      if (n.parentNode !== targetBody) {
        targetBody.appendChild(n);
        mutated = true;
      }
    }
    for (let k = i; k < j; k++) {
      if (children[k] !== targetGrp && children[k].classList?.contains('ro-group')) {
        children[k].remove();
        mutated = true;
      }
    }
    if (mutated) {
      updateReadOnlyGroupSummary(targetGrp);
    }
    i = j;
  }
}
