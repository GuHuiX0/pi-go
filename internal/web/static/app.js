// Application entry point: SSE wiring, topbar controls, stats/snapshot sync, and bootstrap.

import {
  el,
  state,
  apiPost,
  copyText,
  scoped,
  autoSizeComposer,
  fmtTokens,
  initTheme,
  isSidebarCollapsed,
  repoName,
  showToast,
  syncSelectValue,
  updateSendBtn,
} from './state.js';
import { initDirectoryPicker } from './directories.js';
import { escHtml, flushIncrementalMarkdown } from './markdown.js';
import { initModal, openModal } from './modal.js';
import {
  addItem,
  attachCardActions,
  initTranscriptEvents,
  mountSnapshot,
  rememberPosition,
  scheduleAssistantFlush,
  scheduleBashFlush,
  scheduleFrameFlush,
  scheduleToolFlush,
  setExpandAllTools,
  syncAssistantThought,
  syncAssistantTruncBadge,
  updateBashCardInPlace,
  updateToolCardInPlace,
} from './transcript.js';
import { closeFindBar, focusEntryById, initFind, openFindBar, runFind } from './find.js';
import { closeSidebarDrawer, initSidebar, maybeLoadSessions, setSidebarCollapsed, switchSidebarSession } from './sidebar.js';
import {
  closeAC,
  initComposerEvents,
  loadDraft,
  saveDraft,
  submitInput,
} from './composer.js';

import { duration } from './spans.js';
import { initHarness, restoreWorkspace, syncStatus, syncUsage, changed, dismissInspector } from './harness.js';

const appName = document.title;

// --- Stats, RunState & Snapshot ---

function syncThinkingOptions(st) {
  const modelId = st?.model || '';
  const listed = state.models.find((m) => m.id.toLowerCase() === modelId.toLowerCase());
  const description = st?.modelDescription || listed?.description || '';
  const contextWindow = st?.contextWindow || listed?.contextWindow || 1048576;
  const thinkingStyle = st?.thinkingStyle || listed?.thinkingStyle || 'budget';
  const allowDisable = st?.allowDisable ?? listed?.allowDisable ?? true;

  el.modelSelect.title = description
    ? `${description} · ${fmtTokens(contextWindow)} ctx`
    : (modelId || 'Gemini model');

  const noThinking = thinkingStyle === 'none';
  for (const opt of el.thinkingSelect.options) {
    opt.disabled = false;
    if (opt.value === 'off' && !allowDisable && !noThinking) {
      opt.disabled = true;
      opt.textContent = 'Off (unavailable)';
    } else if (opt.value === 'minimal' && thinkingStyle === 'level' && !allowDisable) {
      opt.textContent = 'Minimal (low)';
    } else {
      opt.textContent = opt.value[0].toUpperCase() + opt.value.slice(1);
    }
  }
  el.thinkingSelect.disabled = Boolean(state.runState.running) || noThinking;
  el.thinkingSelect.title = noThinking
    ? 'Thinking config is not used by this model'
    : (!allowDisable ? 'Thinking effort (Pro models cannot fully disable thinking)' : 'Thinking effort');
}

function applyStats(st) {
  if (!st) return;
  state.stats = st;
  syncUsage();
  const repo = repoName(st.cwd);
  el.tbRepo.textContent = repo;
  const name = st.title || repo;
  document.title = name === appName ? name : name + ' · ' + appName;
  document.getElementById('chooseCwd').title = 'Choose working directory · ' + st.cwd;
  const preview = state.sessions.find((s) => s.id === st.sessionId)?.preview;
  el.tbSess.textContent = st.title || preview || (st.ephemeral ? 'Ephemeral' : st.entryCount ? '#' + st.sessionId : '');
  el.tbSess.hidden = !el.tbSess.textContent;
  el.tbSess.disabled = st.ephemeral || !st.sessionPath;
  el.tbSess.title = st.ephemeral
    ? 'Ephemeral session (not saved to disk)'
    : `${st.sessionPath} (${st.entryCount || 0} entries) — click to copy path`;
  if (st.parentId) {
    el.tbParent.textContent = `↳ #${st.parentId}`;
    el.tbParent.title = `Branched from session ${st.parentId} — click to open parent`;
    el.tbParent.classList.remove('is-hidden');
  } else {
    el.tbParent.classList.add('is-hidden');
  }
  el.sbCwd.textContent = st.cwd || '';
  el.sbCwd.title = st.cwd || '';

  const pctNum = st.contextWindow > 0 ? Math.min(100, (st.contextTokens * 100) / st.contextWindow) : 0;
  el.ctxPct.textContent = pctNum < 10 ? pctNum.toFixed(1) + '%' : Math.round(pctNum) + '%';
  el.ctxFill.style.width = pctNum.toFixed(1) + '%';
  el.ctxFill.className = 'ctx-fill' + (pctNum >= 80 ? ' high' : pctNum >= 60 ? ' warn' : '');
  el.ctxChip.setAttribute('aria-valuenow', pctNum.toFixed(1));
  el.ctxChip.title = `Context: ${fmtTokens(st.contextTokens)} / ${fmtTokens(st.contextWindow)} (${pctNum.toFixed(1)}%)`;

  const u = st.totalUsage || {};
  el.sbUsage.textContent = (u.totalTokens || 0).toLocaleString('en-US') + ' tokens used';
  el.sbUsage.title =
    `Total: ${(u.totalTokens || 0).toLocaleString()}\n` +
    `Input: ${(u.inputTokens || 0).toLocaleString()}` +
    (u.cachedTokens > 0 ? ` (${(u.cachedTokens || 0).toLocaleString()} cached)` : '') + '\n' +
    `Output: ${(u.outputTokens || 0).toLocaleString()}` +
    (u.thoughtTokens > 0 ? `\nThoughts: ${(u.thoughtTokens || 0).toLocaleString()}` : '');

  syncSelectValue(el.modelSelect, st.model);
  syncSelectValue(el.thinkingSelect, st.thinkingLevel);
  syncThinkingOptions(st);
}

function renderRunBannerText() {
  if (!state.runState.running) return;
  const secs = state.runState.startedAtMs
    ? Math.max(0, Math.floor((Date.now() - state.runState.startedAtMs) / 1000))
    : 0;
  const elapsed = secs < 60 ? secs + 's' : Math.floor(secs / 60) + 'm ' + (secs % 60) + 's';
  const { queuedCount, queuedPreview, runLabel } = state.runState;
  const preview = (queuedPreview || '').replace(/\s+/g, ' ').trim();
  const queued = queuedCount ? ` · ${queuedCount} queued${preview ? ' · ' + preview : ''}` : '';
  el.runBannerMsg.textContent = `${runLabel || 'Working…'} · ${elapsed}${queued}`;
}

function syncRunTimer() {
  if (state.runState.running && !state.serverStopped && !document.hidden) {
    renderRunBannerText();
    state.runTimer ??= setInterval(renderRunBannerText, 1000);
  } else {
    clearInterval(state.runTimer);
    state.runTimer = null;
  }
}

function applyRunState(rs) {
  const prevRunning = state.runState.running;
  state.runState = rs || { running: false };
  const busy = Boolean(state.runState.running);
  if (!busy || prevRunning && rs?.startedAtMs !== state.lastStart) state.stopping = false;
  state.lastStart = rs?.startedAtMs;
  document.body.classList.toggle('is-running', busy);

  el.runBanner.classList.toggle('show', busy);
  syncStatus();
  el.composer.placeholder = busy
    ? (state.runState.runningPrompt
      ? 'Steer this run…'
      : 'Queue a follow-up…')
    : 'Ask anything, / for commands, @ for files…';
  el.runBannerMsg.title = state.runState.queuedPreview || '';
  syncRunTimer();
  updateSendBtn();

  // A first turn can turn a hidden blank session into a saved chat.
  if (prevRunning && !busy) {
    const top = state.sessions[0];
    if (!top?.current || !top.preview) maybeLoadSessions();
  }
}

let nextDraft = '';

function applySnapshot(snap) {
  rememberPosition();
  const previous = state.stats?.sessionId;
  const switching = state.switching;
  state.sid = snap.stats?.sessionId || '';
  state.switching = false;
  el.composerCard.inert = el.viewport.inert = el.topbar.inert = false;
  el.btnNew.disabled = false;
  try {
    sessionStorage.setItem('selected', state.sid);
  } catch (_) {}

  state.models = snap.models || [];
  state.thinkingLevels = snap.thinkingLevels || [];
  state.commands = snap.commands || [];

  el.modelSelect.innerHTML =
    state.models
      .map((m) => {
        const tip = `${m.description || m.id} (${fmtTokens(m.contextWindow)} ctx)`;
        const label = m.description?.includes(' — ') ? m.description.split(' — ')[0] : m.id;
        return `<option value="${escHtml(m.id)}" title="${escHtml(tip)}">${escHtml(label)}</option>`;
      })
      .join('') +
    `<option value="__custom__">Custom model ID...</option>`;
  el.thinkingSelect.innerHTML = state.thinkingLevels
    .map((l) => `<option value="${escHtml(l)}">${escHtml(l)}</option>`)
    .join('');

  const sessionChanged = previous !== state.sid || switching;
  applyStats(snap.stats);
  if (sessionChanged) {
    // The first snapshot may arrive after the user has started typing.
    if (previous || switching) {
      loadDraft(state.sid, nextDraft);
      switchSidebarSession(previous);
    }
    nextDraft = '';
    state.followTail = true;
    state.sessionsLoaded = false;
    if (state.find.open) closeFindBar();
  }

  mountSnapshot(snap);
  restoreWorkspace();
  applyRunState(snap.runState);
  if (switching && !state.pendingFocusEntryId && matchMedia('(pointer: fine)').matches) {
    el.composer.focus({ preventScroll: true });
  }
  if (state.pendingFocusEntryId) {
    const target = state.pendingFocusEntryId;
    state.pendingFocusEntryId = '';
    focusEntryById(target);
  }
  if (state.find.open && state.find.query) {
    runFind(false);
  }
  if (!state.sessionsLoaded) maybeLoadSessions();
}

// --- SSE Connection ---

function setConnBanner(show, msg, isErr, showBtn) {
  el.connBanner.classList.toggle('show', show);
  el.connBanner.classList.toggle('err', Boolean(isErr));
  if (msg) el.connBannerText.textContent = msg;
  el.btnReconnect.classList.toggle('is-hidden', !showBtn);
}

async function diagnoseDisconnect() {
  if (state.connProbePending === es || state.serverStopped) return;
  const source = es;
  state.connProbePending = source;
  const active = state.sid;
  try {
    const res = await fetch('/api/ping', { credentials: 'same-origin' });
    if (source !== es || state.serverStopped) return;
    if (active && active === state.sid && res.ok) {
      const scopedRes = await fetch(scoped('/api/ping'), { credentials: 'same-origin' });
      if (scopedRes.status === 404 && source === es && active === state.sid) {
        state.selectSession('');
        return;
      }
    }
    if (res.status === 401 || res.status === 403) {
      if (es) es.close();
      setConnBanner(true, 'Session token changed or unauthorized — open the latest URL printed by pi.', true, false);
      return;
    }
  } catch (_) {
    if (source === es && es.readyState !== EventSource.OPEN && !state.serverStopped) {
      setConnBanner(true, 'Connection lost. Waiting for pi to reconnect…', false, true);
    }
  } finally {
    if (state.connProbePending === source) state.connProbePending = null;
  }
}

function setConnection(status) {
  state.connected = status === 'live';
  updateSendBtn();
  syncStatus();
  el.connDot.className = 'conn-dot ' + status;
  const label = status === 'live' ? 'Connected' : status === 'error' ? 'Disconnected' : 'Connecting';
  el.connDot.title = label;
  el.connDot.setAttribute('aria-label', label);
}

let es = null;
function connectSSE() {
  if (es) es.close();
  state.serverStopped = false;
  setConnection('');
  es = new EventSource(scoped('/api/events'));
  es.addEventListener('jobs', () => { if (es === source) maybeLoadSessions(); });

  // A connection is writable only after its fresh atomic snapshot.
  const source = es;
  const listen = (name, fn) => source.addEventListener(name, (event) => {
    if (source === es && !state.serverStopped) fn(event);
  });
  es.onerror = () => {
    if (source !== es || state.serverStopped) return;
    setConnection('error');
    setConnBanner(true, 'Reconnecting…', false, true);
    diagnoseDisconnect();
  };

  listen('snapshot', (e) => {
    setConnection('live');
    setConnBanner(false);
    applySnapshot(JSON.parse(e.data));
  });
  listen('toast', (e) => {
    const { message } = JSON.parse(e.data);
    if (message) showToast(message);
  });
  listen('item_add', (e) => {
    const { item } = JSON.parse(e.data);
    if (item) { addItem(item); changed(item.id); }
  });
  listen('span_start', (e) => {
    const { id, span } = JSON.parse(e.data);
    const rec = state.items.get(id);
    if (rec) { rec.item.span = span; changed(id); }
  });
  listen('sessions_changed', maybeLoadSessions);
  listen('assistant_delta', (e) => {
    const { id, kind, delta } = JSON.parse(e.data);
    const rec = state.items.get(id);
    if (!rec) return;
    const norm = String(delta || '').replace(/\r\n/g, '\n');
    if (kind === 'thought') {
      rec.item.thought = (rec.item.thought || '') + norm;
      rec.refs.dirtyThought = true;
    } else {
      rec.item.text = (rec.item.text || '') + norm;
      rec.refs.dirtyText = true;
    }
    scheduleAssistantFlush(id);
  });
  listen('assistant_end', (e) => {
    const { id, entryId, stopReason, span } = JSON.parse(e.data);
    const rec = state.items.get(id);
    if (!rec) return;
    state.dirtyAssistants.delete(id);
    rec.item.streaming = false;
    if (span) {
      rec.item.span = span;
      rec.refs.inspect.firstElementChild.textContent = duration(rec.item);
    }
    rec.node.classList.toggle('tool-request', !rec.item.text && !rec.item.thought);
    rec.node.querySelector('.speaker').dataset.caption = span?.status === 'failed' ? 'Failed' :
      span?.status === 'stopped' ? 'Stopped' : 'Tool request';
    if (entryId) rec.item.entryId = entryId;
    if (stopReason) rec.item.stopReason = stopReason;
    changed(id);
    rec.refs.dirtyThought = false;
    rec.refs.dirtyText = false;
    syncAssistantThought(rec.item, rec.refs);
    flushIncrementalMarkdown(rec.item, rec.refs);
    if (rec.refs.caret) rec.refs.caret.classList.add('is-hidden');
    syncAssistantTruncBadge(rec.node, rec.item, rec.refs);
    attachCardActions(rec.node, rec.item);
    scheduleFrameFlush(true);
  });
  listen('tool_update', (e) => {
    const { id, output } = JSON.parse(e.data);
    const rec = state.items.get(id);
    if (!rec) return;
    rec.item.toolOutput = output;
    scheduleToolFlush(id);
  });
  listen('tool_end', (e) => {
    const { item } = JSON.parse(e.data);
    const rec = state.items.get(item.id);
    if (!rec) return;
    state.dirtyTools.delete(item.id);
    rec.item = item;
    changed(item.id);
    if (item.span) rec.refs.inspect.firstElementChild.textContent = duration(item);
    updateToolCardInPlace(rec);
    scheduleFrameFlush(true);
  });
  listen('bash_update', (e) => {
    const { id, output } = JSON.parse(e.data);
    const rec = state.items.get(id);
    if (!rec) return;
    rec.item.bashOutput = output;
    scheduleBashFlush(id);
  });
  listen('bash_end', (e) => {
    const { item } = JSON.parse(e.data);
    const rec = state.items.get(item.id);
    if (!rec) return;
    state.dirtyBashes.delete(item.id);
    rec.item = item;
    changed(item.id);
    if (item.span) rec.refs.inspect.firstElementChild.textContent = duration(item);
    updateBashCardInPlace(rec);
    attachCardActions(rec.node, rec.item);
    scheduleFrameFlush(true);
  });
  listen('stats', (e) => applyStats(JSON.parse(e.data)));
  listen('run_state', (e) => applyRunState(JSON.parse(e.data)));
  listen('restore_draft', (e) => {
    const { text, droppedImages } = JSON.parse(e.data);
    if (text) {
      closeAC();
      const cur = el.composer.value;
      el.composer.value = cur.trim() ? `${text}\n${cur}` : text;
      autoSizeComposer();
      updateSendBtn();
    }
    if (Array.isArray(droppedImages) && droppedImages.length > 0) {
      showToast(`Unsent image(s) not restored — please re-attach: ${droppedImages.join(', ')}`);
    }
  });
  listen('shutdown', (e) => {
    const { reason } = JSON.parse(e.data);
    state.serverStopped = true;
    updateSendBtn();
    syncRunTimer();
    setConnection('error');
    setConnBanner(true, reason || 'pi server stopped.', false, false);
    es.close();
  });
}

// --- Topbar & Global Controls ---

async function switchToModel(modelId, prev) {
  const id = String(modelId || '').trim();
  if (!id) {
    if (prev) syncSelectValue(el.modelSelect, prev);
    return;
  }
  try {
    await apiPost('/api/config', { model: id });
    showToast(`Model: ${id}`);
  } catch (err) {
    if (prev) syncSelectValue(el.modelSelect, prev);
    showToast(err.message);
  }
}

function initControls() {
  const actions = document.getElementById('sessionActions');
  // Close before a button opens a dialog, so its return target stays visible.
  actions.addEventListener('click', (e) => {
    if (!e.target.closest('button') || !actions.matches(':popover-open')) return;
    actions.hidePopover();
    document.getElementById('btnMore').focus({ preventScroll: true });
  }, true);

  document.addEventListener('visibilitychange', syncRunTimer);
  el.btnReconnect.addEventListener('click', connectSSE);

  el.tbSess.addEventListener('click', async () => {
    if (await copyText(state.stats.sessionPath)) showToast('Copied session path');
  });

  el.tbParent.addEventListener('click', async () => {
    const pid = state.stats?.parentId;
    if (!pid) return;
    try {
      await apiPost('/api/activate', { action: 'open', ref: pid });
    } catch (err) {
      showToast(err.message);
    }
  });

  el.modelSelect.addEventListener('change', async () => {
    const prev = state.stats?.model;
    const chosen = el.modelSelect.value;
    if (chosen === '__custom__') {
      if (prev) syncSelectValue(el.modelSelect, prev);
      openModal({
        title: 'Custom Gemini model',
        body: 'Enter a Gemini or fine-tuned model ID.',
        input: {
          value: prev || '',
          placeholder: 'gemini-...',
          label: 'Model ID',
        },
        buttons: [
          { label: 'Cancel' },
          { label: 'Switch model', variant: 'primary', onClick: (val) => switchToModel(val, prev) },
        ],
      });
      return;
    }
    await switchToModel(chosen, prev);
  });

  el.thinkingSelect.addEventListener('change', async () => {
    const prev = state.stats?.thinkingLevel;
    try {
      await apiPost('/api/config', { thinking: el.thinkingSelect.value });
      showToast(`Thinking: ${el.thinkingSelect.value}`);
    } catch (err) {
      if (prev) syncSelectValue(el.thinkingSelect, prev);
      showToast(err.message);
    }
  });

  el.btnThink.addEventListener('click', () => {
    state.showThinking = !state.showThinking;
    el.btnThink.setAttribute('aria-pressed', String(state.showThinking));
    el.transcript.querySelectorAll('details.thought').forEach((d) => { d.open = state.showThinking; });
  });

  el.btnExpand.addEventListener('click', () => {
    state.expandTools = !state.expandTools;
    el.btnExpand.setAttribute('aria-pressed', String(state.expandTools));
    setExpandAllTools(state.expandTools);
  });

  el.btnUndo.addEventListener('click', () => openModal({
    title: 'Undo last turn?',
    body: 'This removes the last turn from the conversation. File changes stay on disk.',
    buttons: [{ label: 'Cancel' }, { label: 'Undo turn', variant: 'danger', onClick: () => submitInput('/undo') }],
  }));
  el.btnFork.addEventListener('click', () => submitInput('/fork'));
  el.btnCompact.addEventListener('click', () => submitInput('/compact'));
  el.btnNew.addEventListener('click', async () => {
    el.btnNew.disabled = true;
    try {
      await apiPost('/api/activate', { action: 'new' });
    } catch (err) {
      showToast(err.message);
    } finally {
      el.btnNew.disabled = state.switching;
    }
  });
  el.stopBtn.addEventListener('click', () => {
    if (state.stopping || !state.connected || !state.runState.running) return;
    const sid = state.sid;
    state.stopping = true;
    updateSendBtn();
    syncStatus();
    apiPost('/api/cancel').catch((err) => {
      if (sid !== state.sid) return;
      state.stopping = false;
      syncStatus();
      updateSendBtn();
      showToast(err.message);
    });
  });

  if (navigator.platform?.startsWith('Mac')) document.querySelector('.search-key').textContent = '⌘ K';
  document.addEventListener('keydown', (e) => {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || state.switching || document.querySelector('dialog[open]')) return;
    // Leave Escape to a native select or open popover before cancelling a run.
    if (e.key === 'Escape' && (e.repeat || e.target.tagName === 'SELECT' || document.querySelector(':popover-open'))) return;
    const shortcut = (e.ctrlKey || e.metaKey) && !e.altKey && !e.shiftKey && e.key.toLowerCase();
    if (shortcut === 'k') {
      e.preventDefault();
      if (isSidebarCollapsed()) setSidebarCollapsed(false);
      el.sbSearch.focus();
      el.sbSearch.select();
      return;
    }
    if (shortcut === 'f') {
      e.preventDefault();
      closeSidebarDrawer();
      el.consoleTab.click();
      openFindBar();
      return;
    }
    if (shortcut === 'b') {
      e.preventDefault();
      if (!e.repeat) setSidebarCollapsed(!isSidebarCollapsed());
      return;
    }
    if (e.key === 'Escape' && state.find.open) {
      e.preventDefault();
      closeFindBar();
      return;
    }
    if (e.key === 'Escape' && dismissInspector()) {
      e.preventDefault();
      return;
    }
    if (e.key === 'Escape' && state.runState.running) {
      e.preventDefault();
      el.stopBtn.click();
    } else if (e.key === 'Escape' && matchMedia('(pointer: fine)').matches) {
      el.composer.focus({ preventScroll: true });
    }
  });
}

// --- Bootstrap ---

initTheme();
initModal();
initSidebar();
initTranscriptEvents();
initFind();
initComposerEvents();
initHarness();
initControls();
initDirectoryPicker();

state.reconnect = connectSSE;
state.selectSession = (id, extra = '') => {
  rememberPosition();
  saveDraft();
  closeAC();
  closeSidebarDrawer();
  state.switching = true;
  state.stopping = false;
  // Keep old controls from acting on the next session while its snapshot loads.
  el.composerCard.inert = el.viewport.inert = el.topbar.inert = true;
  el.btnNew.disabled = true;
  updateSendBtn();
  state.sid = id;
  nextDraft = extra;
  connectSSE();
};

async function start() {
  if (matchMedia('(pointer: fine)').matches) el.composer.focus();
  let id = '';
  try {
    id = sessionStorage.getItem('selected') || '';
  } catch (_) {}
  if (id) {
    try {
      const res = await fetch('/api/activate', {
        method: 'POST',
        credentials: 'same-origin',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ action: 'open', ref: id }),
      });
      if (res.ok) state.sid = id;
    } catch (_) {}
  }
  connectSSE();
}

start();
