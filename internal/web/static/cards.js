// Transcript card builders, capped pre viewers, live box-body scrolling,
// turn rewind/branch actions, and O(1) read-only exploration grouping.

import {
  el,
  state,
  copyText,
  ICON_CHEV,
  ICON_COPY,
  ICON_REWIND,
  ICON_BRANCH,
  apiPost,
  scoped,
  fmtTokens,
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
import { title, duration, icon, isPathTool } from './spans.js';

export const PRE_INITIAL_MAX_LINES = 250;

// --- Capped Pre Viewer & Live Box-Body Tail Scroll ---

export function mountPreViewer(container, text, className, insertBeforeNode = null) {
  const pre = document.createElement('pre');
  pre.className = className;
  const str = String(text ?? '');
  let lines = 0;
  let pos = 0;
  let cutIdx = -1;
  while (pos < str.length) {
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
    moreBtn.textContent = `Show remaining ${remaining} ${remaining === 1 ? 'line' : 'lines'}`;
    moreBtn.addEventListener('click', () => {
      if (document.activeElement === moreBtn) container.focus({ preventScroll: true });
      pre.firstChild.appendData(str.slice(cutIdx));
      moreBtn.remove();
    });
  } else {
    pre.textContent = str;
  }

  container.insertBefore(pre, insertBeforeNode);
  if (moreBtn) container.insertBefore(moreBtn, insertBeforeNode);
  return { pre, moreBtn };
}

function attachBoxBodyScrollTracker(body, refs) {
  refs.bodyFollowTail = true;
  refs.bodyLastScrollTop = 0;
  body.addEventListener('scroll', () => {
    const top = body.scrollTop;
    if (top < refs.bodyLastScrollTop - 2 || !refs.bodyFollowTail) {
      refs.bodyFollowTail = body.scrollHeight - top - body.clientHeight < 24;
    }
    refs.bodyLastScrollTop = top;
  }, { passive: true });
}

export function pinBoxBodyToBottom(refs) {
  if (!refs.bodyFollowTail) return;
  refs.body.scrollTop = refs.body.scrollHeight;
  refs.bodyLastScrollTop = refs.body.scrollTop;
}

// --- Turn Rewind & Branch Actions ---

async function executeBranch(entryId, mode) {
  if (state.switching || state.runState.running) return;
  const sid = state.sid;
  try {
    const res = await apiPost('/api/activate', { action: 'fork', entryId, mode });
    if (state.sid === sid && !res.sessionId && res.restoredText) setComposerDraft(res.restoredText);
  } catch (err) {
    showToast(err.message);
  }
}

async function executeRewind(entryId, mode, fromId) {
  if (state.switching || state.runState.running) return;
  const sid = state.sid;
  try {
    const res = await apiPost('/api/turns/rewind', { entryId, mode, fromId });
    if (state.sid === sid && res.restoredText) setComposerDraft(res.restoredText);
  } catch (err) {
    showToast(err.message);
  }
}

async function requestRewind(entryId, mode, kind) {
  if (state.switching || state.runState.running || !entryId) return;
  const sid = state.sid;
  try {
    const prev = await apiPost('/api/turns/rewind/preview', { entryId, mode });
    if (state.sid !== sid || state.switching || state.runState.running) return;
    if (!prev.removedEntries) {
      showToast('Already at the latest turn.');
      return;
    }
    const isEdit = kind === 'user' && mode === 'before';
    const title = isEdit ? 'Edit and rewind?' : 'Rewind conversation here?';
    let body = `Go back ${prev.removedEntries} ${prev.removedEntries === 1 ? 'entry' : 'entries'}. The current path will stay available in History.`;
    if (isEdit) body += ' Your original prompt will return to the composer.';
    const warn = prev.hadSideEffects
      ? 'This won’t undo file edits or shell commands.'
      : '';

    openModal({
      title,
      body,
      warn,
      buttons: [
        { label: 'Fork session', variant: 'branch', onClick: () => state.sid === sid && executeBranch(entryId, mode) },
        { label: 'Cancel' },
        { label: isEdit ? 'Edit & rewind' : 'Rewind', variant: 'primary', onClick: () => state.sid === sid && executeRewind(entryId, mode, prev.fromId) },
      ],
    });
  } catch (err) {
    showToast(err.message);
  }
}

export function attachCardActions(wrap, item) {
  const footer = wrap.querySelector(':scope > .speaker');
  (footer || wrap).querySelector(':scope > .card-actions')?.remove();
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
  btnBranch.title = isUser ? 'Fork a new session before this prompt' : 'Fork a new session from here';
  btnBranch.innerHTML = `${ICON_BRANCH}<span>Fork</span>`;
  btnBranch.addEventListener('click', (e) => {
    e.stopPropagation();
    executeBranch(item.entryId, mode);
  });

  if (footer && item.text) {
    const copy = document.createElement('button');
    copy.type = 'button';
    copy.className = 'card-act-btn';
    copy.title = 'Copy message';
    copy.setAttribute('aria-label', copy.title);
    copy.innerHTML = ICON_COPY;
    copy.onclick = async () => {
      if (await copyText(item.text)) showToast('Copied message');
    };
    bar.append(copy);
  }
  bar.append(btnRewind, btnBranch);
  if (footer) footer.prepend(bar);
  else wrap.append(bar);
}

// --- Assistant helpers ---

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
    refs.thoughtBody.firstChild.appendData(delta);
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

const DURATION = /^([\d.]+(ns|µs|us|ms|s|m|h))+$/;

function toolMetaLabel(item, stats) {
  if (!item.toolDone) return 'running';
  const mp = [];
  if (item.toolDiff && !stats) mp.push('diff');
  else if (item.isError && !item.toolMeta?.startsWith('exit ')) mp.push('error');
  // The span duration has its own slot. The inspector keeps the raw timing.
  for (const part of (item.toolMeta || '').split(' · ')) {
    if (part && !(item.span && DURATION.test(part))) mp.push(part);
  }
  return mp.join(' · ');
}

// The summary shows the span duration once; the inspect button names it.
export function syncDuration(refs, item) {
  const timing = item.span && item.span.endOffsetMs != null ? duration(item) : '';
  if (refs.dur) refs.dur.textContent = timing;
  if (refs.inspect) {
    refs.inspect.firstElementChild.textContent = timing;
    refs.inspect.setAttribute('aria-label', 'Inspect ' + title(item) + (timing ? ', ' + timing : ''));
    refs.inspect.title = refs.inspect.getAttribute('aria-label');
  }
}

function toolStatusHtml(item) {
  if (!item.toolDone) return `<span class="spin"></span>`;
  return item.isError ? `<span class="st-err" role="img" aria-label="Failed">✗</span>` : `<span class="st-ok" role="img" aria-label="Completed">✓</span>`;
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

function syncToolMeta(item, refs) {
  const stats = toolDiffStatsHtml(item);
  refs.diffStatsEl.innerHTML = stats;
  refs.diffStatsEl.classList.toggle('is-hidden', !stats);
  refs.metaEl.textContent = toolMetaLabel(item, stats);
}

export function loadBody(item, refs) {
  if (refs.loading) return refs.loading;
  const { body } = refs;
  body.textContent = 'Loading output…';
  body.setAttribute('aria-busy', 'true');
  refs.loading = fetch(scoped('/api/history?item=' + encodeURIComponent(item.id)), {
    credentials: 'same-origin',
  })
    .then(async (res) => {
      if (!res.ok) throw new Error();
      const full = await res.json();
      if (refs.item !== item || !body.isConnected) return;
      Object.assign(item, full, { deferred: false });
      if (item.toolDiff) syncToolMeta(item, refs);
      if (refs.details.open) hydrateBoxBody(refs);
    })
    .catch(() => {
      body.textContent = 'Could not load output. Reopen to retry.';
    })
    .finally(() => {
      body.removeAttribute('aria-busy');
      refs.loading = null;
    });
  return refs.loading;
}

function isDone(item) {
  return item.kind === 'bash' ? item.bashDone : item.toolDone;
}

function bodyOutput(item) {
  return (item.kind === 'bash' ? item.bashOutput : item.toolOutput) || '';
}

// SSE sends cumulative snapshots until the rolling shell buffer drops older lines.
function writeLiveOutput(refs, output) {
  if (!output) {
    refs.outputPre?.remove();
    refs.outputPre = null;
    return;
  }
  if (!refs.outputPre) {
    const pre = document.createElement('pre');
    pre.className = 'box-pre';
    refs.body.appendChild(pre);
    refs.outputPre = pre;
  }
  const text = refs.outputPre.firstChild;
  if (text && output.startsWith(text.data)) {
    if (output.length > text.length) text.appendData(output.slice(text.length));
  } else {
    refs.outputPre.textContent = output;
  }
}

// Write all live bodies before the frame scheduler measures a single one.
export function flushBoxOutput({ item, refs }) {
  const output = bodyOutput(item);
  if (item.kind === 'tool' && item.toolName !== 'bash' && output && !item.toolDone &&
      !item.toolReadOnly && !refs.autoOpened && !refs.userToggled) {
    refs.autoOpened = true;
    refs.details.open = true;
  }
  if (!refs.details.open) {
    // Reopen from the latest snapshot, even if several updates arrived while closed.
    refs.bodyHydrated = false;
    return;
  }
  if (!refs.bodyHydrated) hydrateBoxBody(refs);
  else writeLiveOutput(refs, output);
  if (refs.bodyFollowTail && output) return refs;
}

function renderCompletedOutput(refs) {
  const { item, body } = refs;
  const output = bodyOutput(item);
  const error = item.kind === 'tool' && item.isError;
  if (item.toolDiff) {
    refs.outputPre?.remove();
    refs.outputPre = null;
    const diffWrap = document.createElement('div');
    diffWrap.className = 'diff-pre';
    mountDiffViewer(diffWrap, item.toolDiff);
    body.appendChild(diffWrap);
  } else if (refs.outputPre) {
    // Keep the visible stream and its scroll position. Recapping it at line
    // 250 on completion would hide the final result and jump the reader.
    writeLiveOutput(refs, output);
    if (error) refs.outputPre?.classList.add('err-text');
  } else if (output) {
    mountPreViewer(body, output, error ? 'box-pre err-text' : 'box-pre');
  }
  if (item.bashTruncated && item.bashSpill) {
    const spill = document.createElement('div');
    spill.className = 'spill-note';
    spill.textContent = 'Full output: ' + item.bashSpill;
    body.appendChild(spill);
  }
  if (refs.outputPre) pinBoxBodyToBottom(refs);
  if (!body.firstChild) {
    const empty = document.createElement('div');
    empty.className = 'box-pre';
    empty.textContent = 'No output';
    body.appendChild(empty);
  }
}

function hydrateBoxBody(refs) {
  if (refs.bodyHydrated) return;
  const { item, body } = refs;
  if (item.deferred) return loadBody(item, refs);
  refs.bodyHydrated = true;
  refs.outputPre = null;
  body.replaceChildren();
  // A command block only appears when the summary line could not hold it.
  const cmd = item.kind === 'bash' ? hasBashLongCmd(item) && item.bashCmd : item.toolCmd !== item.toolArg && item.toolCmd;
  if (cmd) body.appendChild(buildCommandBlock(cmd));
  if (isDone(item)) renderCompletedOutput(refs);
  else writeLiveOutput(refs, bodyOutput(item));
}

function bashStatusHtml(item) {
  if (!item.bashDone) return '<span class="spin" role="img" aria-label="Running"></span>';
  if (item.bashCancelled) return '<span class="st-run">stopped</span>';
  if (isBashError(item)) {
    const label = item.bashExitCode ? 'exit ' + item.bashExitCode : 'failed';
    return `<span class="st-err">${escHtml(label)}</span>`;
  }
  return '<span class="st-ok" role="img" aria-label="Completed">✓</span>';
}

function isBashError(item) {
  // Zero exit codes are omitted from the JSON payload.
  return Boolean(item.bashDone && !item.bashCancelled && (item.isError || item.bashExitCode));
}

function hasBashLongCmd(item) {
  return Boolean(item.bashCmd && (item.bashCmd.includes('\n') || item.bashCmd.length > 80));
}

function populateBoxCard(wrap, item, refs, expand) {
  const bash = item.kind === 'bash';
  const error = bash ? isBashError(item) : item.isError;
  const details = document.createElement('details');
  details.className = 'box-card' + (error ? ' err-card' : '') + (item.toolReadOnly ? ' ro-card' : '');
  details.open = expand || (!item.deferred && !bash && item.toolName !== 'bash' &&
    (item.toolDiff || error || (!item.toolDone && item.toolOutput)));

  const status = bash ? bashStatusHtml(item) : toolStatusHtml(item);
  const arg = bash ? item.bashCmd : item.toolArg;
  const name = bash
    ? `<span class="bash-tag">${item.bashExcluded ? '!!' : '$'}</span>`
    : `<span class="tool-name">${escHtml(item.toolName || 'tool')}</span>`;
  const ro = item.toolReadOnly ? '<span class="ro-tag" title="Read-only tool">ro</span>' : '';
  const meta = bash
    ? `<span class="meta-tag">${item.bashExcluded ? 'local' : 'context'}</span>`
    : `<span class="diff-stats is-hidden"></span>${ro}<span class="meta-tag"></span>`;
  // File paths elide from the start, so the file name stays visible.
  const path = !bash && isPathTool(item);
  const argHtml = path ? `<bdi dir="ltr">${escHtml(arg)}</bdi>` : escHtml(arg);
  details.innerHTML =
    `<summary>${ICON_CHEV}<span class="st-slot">${status}</span>${name}` +
    `<span class="tool-arg${path ? ' path' : ''}" title="${escHtml(item.toolCmd || arg)}">${argHtml}</span>` +
    `${meta}<span class="dur"></span></summary>`;

  const summary = details.firstElementChild;
  const body = document.createElement('div');
  body.className = 'box-body';
  body.tabIndex = 0;
  body.setAttribute('role', 'group');
  body.setAttribute('aria-label', (bash ? 'Shell' : item.toolName || 'Tool') + ' output');
  details.appendChild(body);

  refs.item = item;
  refs.body = body;
  refs.details = details;
  refs.statusSlot = summary.querySelector('.st-slot');
  refs.dur = summary.querySelector('.dur');
  if (!bash) {
    refs.diffStatsEl = summary.querySelector('.diff-stats');
    refs.metaEl = summary.querySelector('.meta-tag');
    syncToolMeta(item, refs);
    summary.addEventListener('click', () => { refs.userToggled = true; });
  }
  if (!isDone(item)) attachBoxBodyScrollTracker(body, refs);

  if (details.open) hydrateBoxBody(refs);
  details.addEventListener('toggle', () => {
    if (!details.open || refs.bodyHydrated) return;
    hydrateBoxBody(refs);
    if (!isDone(refs.item) && refs.outputPre) pinBoxBodyToBottom(refs);
  });
  wrap.appendChild(details);
  wrap.classList.add('operation-card');
}

function finishBoxCard(refs, item, error, status) {
  refs.item = item;
  syncDuration(refs, item);
  refs.details.classList.toggle('err-card', Boolean(error));
  refs.statusSlot.innerHTML = status;
  if (!refs.details.open) {
    refs.bodyHydrated = false;
  } else if (!refs.bodyHydrated) {
    hydrateBoxBody(refs);
  } else {
    renderCompletedOutput(refs);
  }
}

export function updateToolCardInPlace({ item, refs, node }) {
  syncToolMeta(item, refs);
  if (item.toolName !== 'bash' && !refs.userToggled && (item.toolDiff || item.isError)) {
    refs.details.open = true;
  }
  const previous = refs.item;
  finishBoxCard(refs, item, item.isError, toolStatusHtml(item));
  const parentGroup = node.closest('details.ro-group');
  if (parentGroup) updateReadOnlyGroupSummary(parentGroup, node, previous);
}

export function updateBashCardInPlace({ item, refs }) {
  finishBoxCard(refs, item, isBashError(item), bashStatusHtml(item));
}

export function createCard(item, expand = state.expandTools) {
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
      const rich = /`{3}|~{3}|\$|\\(?:\(|\[)|^(?: {4}| {0,3}\t)/m.test(item.text) && renderMarkdown(item.text);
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
    refs.scanPos = refs.scannedLength = 0;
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
  } else if (item.kind === 'tool' || item.kind === 'bash') {
    populateBoxCard(wrap, item, refs, expand);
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
      details.open = expand;
      details.innerHTML = `<summary>${ICON_CHEV}Checkpoint summary</summary>`;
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

  if (item.kind === 'assistant' && !item.streaming && !item.text && !item.thought) {
    wrap.classList.add('tool-request');
  }
  const inspect = document.createElement('button');
  inspect.type = 'button';
  inspect.className = 'inspect-item';
  inspect.dataset.inspect = item.id;
  inspect.innerHTML = '<span></span>' + icon('inspect');
  refs.inspect = inspect;
  syncDuration(refs, item);
  if (item.kind === 'assistant' || item.kind === 'user') {
    const header = document.createElement('div');
    header.className = 'speaker';
    wrap.setAttribute('role', 'group');
    wrap.setAttribute('aria-label', item.kind === 'user' ? 'You' : 'Agent');
    if (wrap.classList.contains('tool-request')) {
      header.dataset.caption = item.span?.status === 'failed' ? 'Failed' :
        item.span?.status === 'stopped' ? 'Stopped' : 'Tool request';
    }
    header.append(inspect);
    wrap.append(header);
  } else wrap.append(inspect);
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
  return grp;
}

function countReadOnlyTool(counts, node, item, delta = 1) {
  if (item.toolName === 'read') counts.reads += delta;
  if (!item.toolDone) counts.running += delta;
  if (item.isError) counts.errors += delta;
  if (node.classList.contains('is-compacted')) counts.compacted += delta;
}

// Stream events change a single child. Range mounts, trimming, and compaction
// can change an entire run, so only those paths need to recount the group.
export function updateReadOnlyGroupSummary(grp, node, previous) {
  const r = grp._refs;
  const item = node && state.items.get(node.dataset.id)?.item;
  if (item && r.counts && previous !== item) {
    if (previous) countReadOnlyTool(r.counts, node, previous, -1);
    countReadOnlyTool(r.counts, node, item);
  } else {
    r.counts = { reads: 0, running: 0, errors: 0, compacted: 0 };
    for (const child of r.body.children) {
      const rec = state.items.get(child.dataset.id);
      if (rec) countReadOnlyTool(r.counts, child, rec.item);
    }
  }
  const { reads, running, errors, compacted } = r.counts;
  const total = r.body.childElementCount;
  const others = total - reads;

  const parts = [];
  if (reads > 0) parts.push(`${reads} ${reads === 1 ? 'file' : 'files'}`);
  if (others > 0) parts.push(`${others} ${others === 1 ? 'check' : 'checks'}`);
  const verb = running > 0 ? 'Exploring' : 'Explored';
  const titleText = parts.length ? `${verb} ${parts.join(' · ')}` : `${verb} ${total} steps`;

  const { statusSlot, titleEl, metaEl } = r;

  const nextStatus = running > 0 ? 'run' : errors > 0 ? 'err' : 'ok';
  if (grp.dataset.status !== nextStatus) {
    grp.dataset.status = nextStatus;
    statusSlot.innerHTML =
      nextStatus === 'run' ? '<span class="spin"></span>' :
      nextStatus === 'err' ? '<span class="st-err" role="img" aria-label="Failed">✗</span>' :
      '<span class="st-ok" role="img" aria-label="Completed">✓</span>';
  }
  metaEl.textContent =
    nextStatus === 'run' ? `${total - running}/${total}` :
    nextStatus === 'err' ? `${errors} error${errors > 1 ? 's' : ''} · ${total} calls` :
    `${total} calls`;
  if (titleEl.textContent !== titleText) titleEl.textContent = titleText;
  grp.classList.toggle('err-group', errors > 0);
  grp.classList.toggle('is-compacted', total > 0 && compacted === total);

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
      updateReadOnlyGroupSummary(prev, node);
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
