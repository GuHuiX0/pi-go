// What the session is doing, said in one place: the strip on the composer. The
// tab title and the screen reader announcement follow the same state.
import { el, state, fmtElapsed, repoName, sessionName, showToast } from './state.js';
import { post } from './api.js';
import { tickTimes } from './cards.js';
import { prefill, syncComposer } from './composer.js';
import { syncPickers } from './pickers.js';

let problem = '';     // Why the connection is down, if anyone should know.
let canRetry = false;
let clock;

export function setConnection(live, text = '', retry = false) {
  state.connected = live;
  problem = text;
  canRetry = retry;
  syncStatus();
}

// The strip shows up only when there is something to know or to do.
function strip() {
  const { running, runLabel, outcome, queuedCount, queuedPreview } = state.runState;
  if (!state.connected) return problem && { tone: 'off', text: problem, action: canRetry && el.btnReconnect };
  if (state.stopping) return { tone: 'live', text: 'Stopping…', action: el.stopBtn };
  if (running) {
    return {
      tone: 'live', text: (runLabel || 'Working').replace(/\.*$/, '…'), action: el.stopBtn,
      note: queuedCount ? [queuedCount + ' queued', queuedPreview].filter(Boolean).join(': ') : '',
    };
  }
  if (outcome === 'Needs input') {
    return { tone: 'warn', text: 'Paused at the turn limit', note: 'Raise it with --max-turns', action: el.proceed };
  }
  if (outcome === 'Failed') return { tone: 'bad', text: 'The run failed', action: el.proceed };
  const last = [...state.items.values()].at(-1)?.item;
  if (last?.stopReason === 'length') return { tone: 'warn', text: 'The reply is incomplete', action: el.proceed };
}

export function syncStatus() {
  const { running, outcome } = state.runState;
  const phase = !state.connected ? 'Offline' : state.stopping ? 'Stopping' : running ? 'Running' : outcome || 'Idle';
  if (el.life.textContent !== phase) el.life.textContent = phase;

  const now = strip();
  el.runStatus.hidden = !now;
  el.runStatus.dataset.tone = now?.tone || '';
  el.stripText.textContent = now?.text || '';
  el.stripNote.textContent = el.stripNote.title = now?.note || '';
  for (const action of [el.stopBtn, el.proceed, el.btnReconnect]) action.hidden = action !== now?.action;
  el.stopBtn.disabled = state.stopping;
  el.transcript.classList.toggle('busy', Boolean(running));

  clearInterval(clock);
  tick();
  if (running && state.connected && !document.hidden) clock = setInterval(tick, 1000);
  syncTitle();
  syncComposer();
  syncPickers();
}

function tick() {
  const { running, startedAtMs } = state.runState;
  const now = Date.now();
  el.stripTime.textContent = running && state.connected && startedAtMs ? fmtElapsed(now - startedAtMs) : '';
  if (running) tickTimes(now);
}

export function syncTitle() {
  const { stats, runState } = state;
  if (!stats) return;
  const mark = runState.running ? '● ' : { 'Needs input': '? ', Failed: '! ' }[runState.outcome] || '';
  document.title = mark + (sessionName(stats) || el.tbSess.textContent || repoName(stats.cwd)) + ' · pi';
}

export function applyRunState(next) {
  // A stop request belongs to one run.
  if (!next?.running || next.startedAtMs !== state.runState.startedAtMs) state.stopping = false;
  state.runState = next || { running: false };
  syncStatus();
}

async function stop() {
  if (state.stopping || !state.connected || !state.runState.running) return;
  const { sid } = state;
  state.stopping = true;
  syncStatus();
  try {
    await post('/api/cancel');
  } catch (err) {
    if (sid !== state.sid) return;
    state.stopping = false;
    syncStatus();
    showToast(err.message);
  }
}

export function initStatus(reconnect) {
  document.addEventListener('visibilitychange', syncStatus);
  el.stopBtn.addEventListener('click', stop);
  el.btnReconnect.addEventListener('click', reconnect);
  el.proceed.addEventListener('click', () => {
    if (!el.composer.value.trim()) prefill('continue');
    el.composer.focus();
    el.composer.setSelectionRange(el.composer.value.length, el.composer.value.length);
  });
}
