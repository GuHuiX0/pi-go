// The live connection: one event stream for the open session, applied to the
// page, and the switch from one session to the next.
import { el, state, showToast } from './state.js';
import { scoped } from './api.js';
import { finishRow, syncCard, syncReply } from './cards.js';
import { closeSuggestions, loadDraft, prefill, saveDraft } from './composer.js';
import { closeFind, focusEntryById, runFind } from './find.js';
import { refreshSessions, switchRow } from './sidebar.js';
import { applyRunState, setConnection, syncStatus } from './status.js';
import { applyStats } from './topbar.js';
import { changed, restoreViews } from './trace.js';
import { addItem, mountSnapshot, rememberPosition, schedulePaint, settle } from './transcript.js';

let source = null;    // Events from any earlier connection are ignored.
let probing = null;
let handedOver = '';  // Text from a rewind or branch, for the next session's draft.

export function connect() {
  source?.close();
  setConnection(false);
  const stream = source = new EventSource(scoped('/api/events'));
  const on = (name, apply) => stream.addEventListener(name, (event) => {
    if (stream === source) apply(JSON.parse(event.data || '{}'));
  });
  // Work with a mounted card. Items outside the loaded window have none.
  const update = (name, apply) => on(name, (data) => {
    const rec = state.items.get(data.id ?? data.item?.id);
    if (rec) apply(rec, data);
  });

  stream.onerror = () => {
    if (stream !== source) return;
    setConnection(false, 'Reconnecting…', true);
    diagnose(stream);
  };
  // Writes wait for a snapshot, so they never act on a page that is out of date.
  on('snapshot', (snapshot) => {
    setConnection(true);
    applySnapshot(snapshot);
  });

  on('item_add', ({ item }) => {
    addItem(item);
    changed(item.id);
  });
  update('span_start', (rec, { id, span }) => {
    rec.item.span = span;
    syncCard(rec);
    changed(id);
  });
  update('assistant_delta', ({ item }, { id, kind, delta }) => {
    const field = kind === 'thought' ? 'thought' : 'text';
    item[field] = (item[field] || '') + String(delta || '').replace(/\r\n/g, '\n');
    schedulePaint(id);
  });
  update('assistant_end', (rec, { id, entryId, stopReason, span }) => {
    settle(id);
    Object.assign(rec.item, { streaming: false }, entryId && { entryId }, stopReason && { stopReason }, span && { span });
    syncReply(rec);
    syncCard(rec);
    changed(id);
  });
  for (const [kind, field] of [['tool', 'toolOutput'], ['bash', 'bashOutput']]) {
    update(kind + '_update', ({ item }, { id, output }) => {
      item[field] = output;
      schedulePaint(id);
    });
    update(kind + '_end', (rec, { item }) => {
      settle(item.id);
      rec.item = item;
      finishRow(rec);
      changed(item.id);
    });
  }

  on('stats', applyStats);
  on('run_state', applyRunState);
  on('sessions_changed', refreshSessions);
  on('jobs', refreshSessions);
  on('toast', ({ message }) => showToast(message));
  on('restore_draft', ({ text, droppedImages }) => {
    prefill(text);
    if (droppedImages?.length) showToast('Unsent images were not restored. Attach them again: ' + droppedImages.join(', '));
  });
  on('shutdown', ({ reason }) => {
    stream.close();
    source = null;
    setConnection(false, reason || 'pi has stopped.');
  });
}

// Tell a restarted server or a deleted session apart from a lost connection.
async function diagnose(stream) {
  if (probing === stream) return;
  probing = stream;
  const { sid } = state;
  const relevant = () => stream === source && sid === state.sid;
  const ping = (path) => fetch(path, { credentials: 'same-origin' });
  try {
    const { ok, status } = await ping('/api/ping');
    if (!relevant()) return;
    if (status === 401 || status === 403) {
      stream.close();
      setConnection(false, 'This link has expired. Open the latest URL printed by pi.');
    } else if (ok && sid && (await ping(scoped('/api/ping'))).status === 404 && relevant()) {
      selectSession('');
    }
  } catch (_) {
    if (relevant() && stream.readyState !== EventSource.OPEN) {
      setConnection(false, 'Connection lost. Waiting for pi to come back…', true);
    }
  } finally {
    if (probing === stream) probing = null;
  }
}

export function selectSession(id, restored = '') {
  rememberPosition();
  saveDraft();
  closeSuggestions();
  handedOver = restored;
  state.sid = id;
  state.switching = true;
  state.stopping = false;
  el.main.inert = true; // Old controls must not act on the next session.
  connect();
}

function applySnapshot(snapshot) {
  const { stats, runState } = snapshot;
  rememberPosition();
  const previous = state.stats?.sessionId;
  const { switching } = state;
  state.sid = stats?.sessionId || '';
  state.switching = false;
  el.main.inert = false;
  try {
    sessionStorage.setItem('selected', state.sid);
  } catch (_) {}
  state.models = snapshot.models || [];
  state.thinkingLevels = snapshot.thinkingLevels || [];
  state.commands = snapshot.commands || [];

  const arrived = switching || previous !== state.sid;
  if (arrived) {
    // On page load, someone may have started typing before the first snapshot.
    if (previous || switching) {
      loadDraft(state.sid, handedOver);
      switchRow(previous);
    }
    handedOver = '';
    state.followTail = true;
    closeFind();
  }
  applyStats(stats);
  mountSnapshot(snapshot);
  applyRunState(runState);
  restoreViews();

  if (state.pendingFocusEntryId) {
    focusEntryById(state.pendingFocusEntryId);
    state.pendingFocusEntryId = '';
  } else if (switching) {
    el.composer.focus({ preventScroll: true });
  }
  if (state.find.open && state.find.query) runFind(false);
  if (arrived) refreshSessions();
  else syncStatus();
}
