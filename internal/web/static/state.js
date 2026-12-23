// Shared DOM references, application state and formatting. This module imports
// nothing, so every other one can use it while loading.

// #composer is el.composer. Each element is looked up once.
export const el = new Proxy({}, {
  get: (found, id) => (found[id] ??= document.getElementById(id)),
});

// Layout and display choices outlive the tab. Browsers can refuse storage.
export function pref(name, value) {
  try {
    if (value === undefined) return localStorage.getItem('pi-go-' + name);
    localStorage.setItem('pi-go-' + name, value);
  } catch (_) {}
  return null;
}

export const state = {
  sid: '',
  connected: false,
  switching: false, // From choosing a session until its first snapshot.
  stopping: false,
  stats: null,
  runState: { running: false },
  models: [],
  thinkingLevels: [],
  commands: [],

  items: new Map(), // id -> { item, node, refs } in transcript order
  start: 0,         // Transcript position of the first mounted item.
  total: 0,
  detached: false,  // Newer items exist beyond the mounted window.
  followTail: true,
  showThinking: pref('thinking') === '1',
  expandTools: pref('expand') === '1',

  sessions: [],
  pendingFocusEntryId: '',
  find: { open: false, query: '', matches: [], index: -1 },
};

export const icon = (name) => `<svg class="icon" aria-hidden="true"><use href="#i-${name}"/></svg>`;

export const isMac = navigator.platform?.startsWith('Mac');

export const reducedMotion = () => matchMedia('(prefers-reduced-motion: reduce)').matches;

// Give the focus back. If that element is gone, hidden or disabled by now, the
// composer takes it, so the keyboard always goes somewhere.
export function refocus(node) {
  node?.focus({ preventScroll: true });
  if (!node || node === document.body || node !== document.activeElement) el.composer.focus({ preventScroll: true });
}

let toastTimer;
export function showToast(message) {
  if (!message) return;
  clearTimeout(toastTimer);
  el.toast.textContent = message;
  el.toast.classList.add('show');
  toastTimer = setTimeout(() => el.toast.classList.remove('show'), Math.max(2800, message.length * 60));
}

// A copy button confirms in place. Menu items have closed by then, so they use the toast.
export async function copyText(text, button) {
  try {
    await navigator.clipboard.writeText(text);
  } catch {
    showToast('Could not copy. Check clipboard permissions.');
    return;
  }
  if (!button) return showToast('Copied');
  const glyph = button.querySelector('use');
  const show = (done) => {
    if (glyph) glyph.setAttribute('href', done ? '#i-check' : '#i-copy');
    else button.textContent = done ? 'Copied' : 'Copy';
  };
  show(true);
  clearTimeout(button.copied);
  button.copied = setTimeout(show, 1200);
}

export function fmtTokens(n) {
  n = Number(n) || 0;
  if (n >= 1_000_000) return (n / 1_000_000).toFixed(1) + 'M';
  if (n >= 1_000) return (n / 1_000).toFixed(1) + 'k';
  return String(n);
}

// 12s, 1m 23s, 2h 05m
export function fmtElapsed(ms) {
  const s = Math.max(0, Math.floor(ms / 1000));
  const pad = (n) => String(n).padStart(2, '0');
  if (s < 60) return s + 's';
  if (s < 3600) return Math.floor(s / 60) + 'm ' + pad(s % 60) + 's';
  return Math.floor(s / 3600) + 'h ' + pad(Math.floor(s / 60) % 60) + 'm';
}

// now, 6m, 3h, 2d, then Mar 4 and Mar 2025
export function fmtAge(ms) {
  const minutes = Math.floor((Date.now() - ms) / 60_000);
  if (minutes < 1) return 'now';
  if (minutes < 60) return minutes + 'm';
  if (minutes < 24 * 60) return Math.floor(minutes / 60) + 'h';
  if (minutes < 7 * 24 * 60) return Math.floor(minutes / (24 * 60)) + 'd';
  const date = new Date(ms);
  const sameYear = date.getFullYear() === new Date().getFullYear();
  return date.toLocaleDateString('en-US', { month: 'short', ...(sameYear ? { day: 'numeric' } : { year: 'numeric' }) });
}

export function repoName(cwd) {
  if (!cwd) return 'Workspace';
  return cwd.replace(/[\\/]+$/, '').split(/[\\/]/).pop() || cwd;
}

export function sessionName(session) {
  return session.title || session.preview || '';
}
