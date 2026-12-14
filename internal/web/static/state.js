// Shared DOM references, application state, icons, formatting, and HTTP helpers.

const $ = (id) => document.getElementById(id);

export const el = {
  sidebar: $('sidebar'),
  connDot: $('connDot'),
  btnCollapseSb: $('btnCollapseSb'),
  btnOpenSb: $('btnOpenSb'),
  btnNew: $('btnNew'),
  sbSearch: $('sbSearch'),
  sbSearchClear: $('sbSearchClear'),
  sessionsList: $('sessionsList'),
  sbCwd: $('sbCwd'),
  sbUsage: $('sbUsage'),
  topbar: $('topbar'),
  tbRepo: $('tbRepo'),
  tbSess: $('tbSess'),
  tbParent: $('tbParent'),
  ctxChip: $('ctxChip'),
  ctxFill: $('ctxFill'),
  ctxPct: $('ctxPct'),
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
  composerDock: $('composerDock'),
  jumpBtn: $('jumpBtn'),
  acMenu: $('acMenu'),
  composerCard: $('composerCard'),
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
  modalBackdrop: $('modalBackdrop'),
  modalTitle: $('modalTitle'),
  modalBody: $('modalBody'),
  modalWarn: $('modalWarn'),
  modalActions: $('modalActions'),
  toast: $('toast'),
};

export const ICON_SUN = '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><line x1="12" y1="2" x2="12" y2="4"/><line x1="12" y1="20" x2="12" y2="22"/><line x1="4.93" y1="4.93" x2="6.34" y2="6.34"/><line x1="17.66" y1="17.66" x2="19.07" y2="19.07"/><line x1="2" y1="12" x2="4" y2="12"/><line x1="20" y1="12" x2="22" y2="12"/><line x1="4.93" y1="19.07" x2="6.34" y2="17.66"/><line x1="17.66" y1="6.34" x2="19.07" y2="4.93"/></svg>';
export const ICON_MOON = '<svg viewBox="0 0 24 24"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';
export const ICON_CHEV = '<span class="chev"><svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg></span>';
export const ICON_REWIND = '<svg viewBox="0 0 24 24"><polyline points="9 14 4 9 9 4"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg>';
export const ICON_BRANCH = '<svg viewBox="0 0 24 24"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="12" cy="18" r="2.5"/><path d="M6 8.5v2a3 3 0 0 0 3 3h6a3 3 0 0 0 3-3v-2"/><line x1="12" y1="13.5" x2="12" y2="15.5"/></svg>';
export const ICON_PIN = '<svg viewBox="0 0 24 24"><path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16h14v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V6a1 1 0 0 1 1-1V4H8v1a1 1 0 0 1 1 1z"/></svg>';
export const ICON_EDIT = '<svg viewBox="0 0 24 24"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4z"/></svg>';
export const ICON_TRASH = '<svg viewBox="0 0 24 24"><polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/></svg>';

export const supportsFieldSizing = Boolean(window.CSS?.supports?.('field-sizing', 'content'));
export const SNAPSHOT_WINDOW_THRESHOLD = 200;
export const SNAPSHOT_INITIAL_TAIL = 120;
export const SNAPSHOT_OLDER_BATCH = 80;

export const state = {
  items: new Map(), // id -> { item, node, refs }
  olderItems: [],   // Leading historical items deferred until user clicks "Load earlier"
  olderBanner: null,
  stats: null,
  runState: { running: false, runningPrompt: false, runLabel: '', startedAtMs: 0, queuedCount: 0 },
  models: [],
  thinkingLevels: [],
  commands: [],
  tools: [],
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
  acSeq: 0,
  dirtyAssistants: new Set(),
  dirtyTools: new Set(),
  dirtyBashes: new Set(),
  pendingScroll: false,
  rafScheduled: false,
  runTimer: null,
  toastTimer: null,
  wasRunning: false,
  submitting: false,
  connProbePending: false,
  serverStopped: false,
  sessions: [],
  sessionsLoaded: false,
  sessionsDirty: true,
  lastSessionId: '',
  sbQuery: '',
  sbSearchTimer: null,
  sbSearchAbort: null,
  sbSearchSeq: 0,
  sbSearchResults: null,
  pendingFocusEntryId: '',
  find: { open: false, query: '', matches: [], index: -1 },
  focusedNode: null,
  modalOpen: false,
  lightboxOpen: false,
};

export function applyTheme(theme) {
  document.documentElement.setAttribute('data-theme', theme);
  el.btnTheme.innerHTML = theme === 'dark' ? ICON_SUN : ICON_MOON;
  el.btnTheme.title = theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme';
  try { localStorage.setItem('pi-go-theme', theme); } catch (_) {}
}

export function initTheme() {
  let saved = null;
  try { saved = localStorage.getItem('pi-go-theme'); } catch (_) {}
  if (saved !== 'light' && saved !== 'dark') {
    saved = window.matchMedia?.('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  }
  applyTheme(saved);
  el.btnTheme.addEventListener('click', () => {
    const cur = document.documentElement.getAttribute('data-theme');
    applyTheme(cur === 'dark' ? 'light' : 'dark');
  });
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

export function fmtTokens(n) {
  n = Number(n) || 0;
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1) + 'M';
  if (n >= 1_000) return (n / 1_000).toFixed(1) + 'k';
  return String(n);
}

export function shortModel(model) {
  if (!model) return '';
  return String(model)
    .replace(/^models\//i, '')
    .replace(/^gemini-/i, '')
    .replace(/-preview$/i, '');
}

export function repoName(cwd) {
  if (!cwd) return 'pi-go';
  const parts = cwd.replace(/\\/g, '/').replace(/\/+$/, '').split('/');
  return parts[parts.length - 1] || cwd;
}

export function lookupModelInfo(modelId) {
  const id = String(modelId || '').trim();
  const found = state.models.find((m) => m.id.toLowerCase() === id.toLowerCase());
  if (found) return found;
  const lower = id.toLowerCase();
  let thinkingStyle = 'budget';
  if (lower.includes('gemini-3') || lower.includes('gemini-4')) thinkingStyle = 'level';
  else if (lower.includes('gemini-2.0') || lower.includes('gemini-1.5')) thinkingStyle = 'none';
  return {
    id,
    description: 'Custom Gemini model',
    contextWindow: 1048576,
    thinkingStyle,
    allowDisable: !lower.includes('pro'),
  };
}

export function syncSelectValue(sel, val) {
  if (!val) return;
  if (![...sel.options].some((o) => o.value === val)) {
    const opt = document.createElement('option');
    opt.value = val;
    opt.textContent = val;
    const customOpt = sel.querySelector('option[value="__custom__"]');
    if (customOpt) sel.insertBefore(opt, customOpt);
    else sel.appendChild(opt);
  }
  sel.value = val;
}

export async function apiMethod(method, path, body) {
  const opts = { method, credentials: 'same-origin' };
  if (body !== undefined) {
    opts.headers = { 'Content-Type': 'application/json' };
    opts.body = JSON.stringify(body);
  }
  const res = await fetch(path, opts);
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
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

export function updateSendBtn() {
  const hasContent = Boolean(el.composer.value.trim() || state.pendingImages.length);
  el.sendBtn.classList.toggle('muted', !hasContent);
  el.sendBtn.title = state.runState.running
    ? (state.runState.runningPrompt ? 'Queue steering (Enter)' : 'Queue follow-up (Enter)')
    : 'Send (Enter)';
}

export function setComposerDraft(text) {
  if (!text) return;
  el.composer.value = text;
  autoSizeComposer();
  updateSendBtn();
  el.composer.focus();
  el.composer.setSelectionRange(el.composer.value.length, el.composer.value.length);
}
