// Shared DOM references, application state, icons, formatting, and HTTP helpers.

const $ = (id) => document.getElementById(id);

export const el = {
  sidebar: $('sidebar'),
  btnCollapseSb: $('btnCollapseSb'),
  btnOpenSb: $('btnOpenSb'),
  btnNew: $('btnNew'),
  sbSearch: $('sbSearch'),
  sbSearchClear: $('sbSearchClear'),
  sessionsList: $('sessionsList'),
  topbar: $('topbar'),
  consoleTab: $('consoleTab'),
  tbRepo: $('tbRepo'),
  tbSess: $('tbSess'),
  tbParent: $('tbParent'),
  ctxChip: $('ctxChip'),
  btnFind: $('btnFind'),
  btnThink: $('btnThink'),
  btnExpand: $('btnExpand'),
  btnUndo: $('btnUndo'),
  btnFork: $('btnFork'),
  btnCompact: $('btnCompact'),
  btnTheme: $('btnTheme'),
  connBanner: $('connBanner'),
  connBannerText: $('connBannerText'),
  btnReconnect: $('btnReconnect'),
  findBar: $('findBar'),
  findInput: $('findInput'),
  findCount: $('findCount'),
  findPrev: $('findPrev'),
  findNext: $('findNext'),
  findClose: $('findClose'),
  viewport: $('viewport'),
  transcript: $('transcript'),
  jumpBtn: $('jumpBtn'),
  acMenu: $('acMenu'),
  composerCard: $('composerCard'),
  runStatus: $('runStatus'),
  runBanner: $('runBanner'),
  runBannerMsg: $('runBannerMsg'),
  stopBtn: $('stopBtn'),
  pendingImgs: $('pendingImgs'),
  composer: $('composer'),
  attachBtn: $('attachBtn'),
  filePicker: $('filePicker'),
  modelSelect: $('modelSelect'),
  thinkingSelect: $('thinkingSelect'),
  sendBtn: $('sendBtn'),
  modalDialog: $('modalDialog'),
  modalTitle: $('modalTitle'),
  modalBody: $('modalBody'),
  modalWarn: $('modalWarn'),
  modalActions: $('modalActions'),
  toast: $('toast'),
};

export const ICON_SUN = '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><line x1="12" y1="2" x2="12" y2="4"/><line x1="12" y1="20" x2="12" y2="22"/><line x1="4.93" y1="4.93" x2="6.34" y2="6.34"/><line x1="17.66" y1="17.66" x2="19.07" y2="19.07"/><line x1="2" y1="12" x2="4" y2="12"/><line x1="20" y1="12" x2="22" y2="12"/><line x1="4.93" y1="19.07" x2="6.34" y2="17.66"/><line x1="17.66" y1="6.34" x2="19.07" y2="4.93"/></svg>';
export const ICON_MOON = '<svg viewBox="0 0 24 24"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';
export const ICON_COPY = '<svg aria-hidden="true" viewBox="0 0 24 24"><rect x="8" y="8" width="13" height="13" rx="2"/><path d="M15 5V4a1 1 0 0 0-1-1H5a2 2 0 0 0-2 2v9a1 1 0 0 0 1 1h1"/></svg>';
export const ICON_CHEV = '<span class="chev"><svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg></span>';
export const ICON_REWIND = '<svg viewBox="0 0 24 24"><polyline points="9 14 4 9 9 4"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg>';
export const ICON_BRANCH = '<svg viewBox="0 0 24 24"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="12" cy="18" r="2.5"/><path d="M6 8.5v2a3 3 0 0 0 3 3h6a3 3 0 0 0 3-3v-2"/><line x1="12" y1="13.5" x2="12" y2="15.5"/></svg>';
export const ICON_PIN = '<svg viewBox="0 0 24 24"><path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16h14v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V6a1 1 0 0 1 1-1V4H8v1a1 1 0 0 1 1 1z"/></svg>';
export const ICON_EDIT = '<svg viewBox="0 0 24 24"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4z"/></svg>';
export const ICON_TRASH = '<svg viewBox="0 0 24 24"><polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/></svg>';

export const supportsFieldSizing = Boolean(window.CSS?.supports?.('field-sizing', 'content'));

export const state = {
  sid: '',
  switching: false,
  items: new Map(), // id -> { item, node, refs }
  start: 0,
  total: 0,
  detached: false,
  selectSession: null,
  openHistory: null,
  reconnect: null,
  stats: null,
  runState: { running: false, runningPrompt: false, runLabel: '', startedAtMs: 0, queuedCount: 0 },
  models: [],
  thinkingLevels: [],
  commands: [],
  showThinking: false,
  expandTools: false,
  followTail: true,
  history: [],
  historyIdx: -1,
  draft: '',
  pendingImages: [], // { file, name, previewUrl }
  ac: { open: false, items: [], selected: 0, start: 0, end: 0 },
  acTimer: null,
  acAbort: null,
  dirtyAssistants: new Set(),
  dirtyTools: new Set(),
  dirtyBashes: new Set(),
  pendingScroll: false,
  rafScheduled: false,
  programmaticScroll: false,
  lastScrollTop: 0,
  runTimer: null,
  toastTimer: null,
  submitting: false,
  connProbePending: null,
  serverStopped: false,
  connected: false,
  stopping: false,
  sessions: [],
  sessionsLoaded: false,
  sessionsDirty: true,
  sbSearchTimer: null,
  sbSearchAbort: null,
  sbSearchResults: null,
  pendingFocusEntryId: '',
  find: { open: false, query: '', matches: [], index: -1 },
  focusedNode: null,
};

export function applyTheme(theme) {
  document.documentElement.setAttribute('data-theme', theme);
  const dark = theme === 'dark';
  el.btnTheme.title = dark ? 'Switch to light mode' : 'Switch to dark mode';
  el.btnTheme.innerHTML = (dark ? ICON_SUN : ICON_MOON) + '<span>' + el.btnTheme.title + '</span>';
  document.getElementById('sidebarTheme').innerHTML = el.btnTheme.innerHTML;
  try { localStorage.setItem('pi-go-theme', theme); } catch (_) {}
}

export function initTheme() {
  let saved = null;
  try { saved = localStorage.getItem('pi-go-theme'); } catch (_) {}
  if (saved !== 'light' && saved !== 'dark') {
    saved = matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  }
  applyTheme(saved);
  const toggle = () => applyTheme(document.documentElement.dataset.theme === 'dark' ? 'light' : 'dark');
  el.btnTheme.addEventListener('click', toggle);
  document.getElementById('sidebarTheme').addEventListener('click', toggle);
}

export function isSidebarCollapsed() {
  return el.sidebar.classList.contains('collapsed');
}

export function showToast(msg) {
  if (!msg) return;
  clearTimeout(state.toastTimer);
  el.toast.textContent = msg;
  el.toast.classList.add('show');
  state.toastTimer = setTimeout(() => el.toast.classList.remove('show'), 2800);
}

export async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return true;
  } catch {
    showToast('Could not copy. Check clipboard permissions.');
    return false;
  }
}

export function fmtTokens(n) {
  n = Number(n) || 0;
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1) + 'M';
  if (n >= 1_000) return (n / 1_000).toFixed(1) + 'k';
  return String(n);
}

// One elapsed-time format for the run strip and the session list.
export function fmtElapsed(ms) {
  const secs = Math.max(0, Math.floor(ms / 1000));
  return secs < 60 ? secs + 's' : Math.floor(secs / 60) + 'm ' + String(secs % 60).padStart(2, '0') + 's';
}

export function levelName(level) {
  return level ? level[0].toUpperCase() + level.slice(1) : 'Default';
}

export function modelName(id) {
  return state.models.find((m) => m.id === id)?.description || id || 'Model';
}

// Both the session menu and the inspector show the same window, distinct
// from cumulative token usage across turns.
export function updateContextMeter(meter, { contextTokens, contextWindow }) {
  const used = Math.max(0, contextTokens || 0);
  meter.hidden = !(contextWindow > 0);
  if (meter.hidden) return;
  const pct = Math.min(100, 100 * used / contextWindow);
  // Keep small nonzero sessions visible and reserve 100% for a full window.
  const label = pct > 0 && pct < 1 ? '<1%' : pct > 99 && pct < 100 ? '>99%' : Math.round(pct) + '%';
  const count = used.toLocaleString('en-US') + ' of ' + contextWindow.toLocaleString('en-US') + ' tokens';
  meter.dataset.level = pct >= 80 ? 'high' : pct >= 60 ? 'warn' : 'normal';
  meter.setAttribute('aria-valuenow', String(pct));
  meter.setAttribute('aria-valuetext', label + ' used, ' + count);
  meter.querySelector('.ctx-fill').style.width = pct + '%';
  meter.querySelector('.ctx-pct').textContent = label;
  const caption = meter.querySelector('.context-count');
  if (caption) caption.textContent = count;
  else meter.title = 'Context used · ' + count;
}

export function repoName(cwd) {
  if (!cwd) return 'Workspace';
  const parts = cwd.replace(/\\/g, '/').replace(/\/+$/, '').split('/');
  return parts[parts.length - 1] || cwd;
}

export function scoped(path) {
  if (!state.sid) return path;
  const url = new URL(path, location.origin);
  url.searchParams.set('sid', state.sid);
  return url.pathname + url.search;
}

export async function apiMethod(method, path, body, signal) {
  if (!state.connected && method !== 'GET' && !(path === '/api/activate' && body?.action === 'open')) {
    throw new Error('Waiting for a live connection. No changes were sent.');
  }
  const opts = { method, credentials: 'same-origin', signal };
  if (body !== undefined) {
    opts.headers = { 'Content-Type': 'application/json' };
    opts.body = JSON.stringify(body);
  }
  const origin = state.sid;
  const res = await fetch(scoped(path), opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  if (origin === state.sid && state.selectSession) {
    const target = data.sessionId || (data.deletedId === origin && data.defaultSession);
    if (target && target !== origin) {
      state.selectSession(target, data.restoredText || '');
    }
  }
  return data;
}

export async function apiPost(path, body) {
  return apiMethod('POST', path, body || {});
}

export function autoSizeComposer() {
  if (supportsFieldSizing) return;
  el.composer.style.height = 'auto';
  el.composer.style.height = Math.min(220, Math.max(46, el.composer.scrollHeight)) + 'px';
}

const desktopHero = matchMedia('(min-width: 1024px) and (min-height: 521px)');
desktopHero.addEventListener('change', syncComposerHint);

export function syncComposerHint() {
  const hero = desktopHero.matches && !el.viewport.hidden && el.viewport.classList.contains('empty-mode');
  $('chooseCwd').hidden = hero;
  const { running, runningPrompt } = state.runState;
  el.composer.placeholder = running
    ? (runningPrompt ? 'Steer this run…' : 'Queue a follow-up…')
    : hero ? 'Ask anything…' : 'Ask anything, / for commands, @ for files…';
}

export function updateSendBtn() {
  const hasContent = Boolean(el.composer.value.trim() || state.pendingImages.length);
  el.sendBtn.disabled = !hasContent || !state.connected || state.stopping || !state.stats || state.switching || state.submitting || state.serverStopped;
  document.getElementById('sendLabel').textContent = state.runState.running
    ? (state.runState.runningPrompt ? 'Steer' : 'Queue') : 'Send';
  const mode = document.getElementById('shellMode');
  const raw = el.composer.value.trimStart();
  mode.hidden = !raw.startsWith('!') || state.pendingImages.length > 0;
  mode.textContent = raw.startsWith('!!') ? 'Local only' : 'In context';
  el.sendBtn.title = state.runState.running
    ? (state.runState.runningPrompt ? 'Queue steering (Enter)' : 'Queue follow-up (Enter)')
    : 'Send (Enter)';
  el.sendBtn.setAttribute('aria-label', el.sendBtn.title);
}

export function setComposerDraft(text) {
  if (!text) return;
  el.composer.value = [text, el.composer.value].filter(Boolean).join('\n');
  autoSizeComposer();
  updateSendBtn();
  el.composer.focus();
  el.composer.setSelectionRange(el.composer.value.length, el.composer.value.length);
}
