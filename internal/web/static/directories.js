// Choose a folder on the machine that runs pi. The path field works like a
// shell: a slash lists that folder, typing narrows the list, and Tab completes.
import { el, state, icon } from './state.js';
import { get, post } from './api.js';
import { initDialog } from './modal.js';

const PAGE = 48;

let listing = null; // { path, parent, directories, asked } of the folder on screen.
let shown = [];     // The names that match what is typed.
let request = null;
let timer;

const trimmed = (path) => path.replace(/[\\/]+$/, '');
const open = (name) => browse(trimmed(listing.path) + '/' + name);

// The path up to its last slash, and the name being typed after it.
function typed() {
  const [, folder = '', name] = el.cwdPath.value.match(/^(.*[\\/])?(.*)$/s);
  // The server resolves ~/ and ../, so what was asked for can differ from the path.
  const listed = Boolean(listing) &&
    (folder === listing.asked || (folder && trimmed(folder) === trimmed(listing.path)));
  return { folder, name, listed };
}

// --- The box: folders, or why there are none ---

// Lay out a few screens of rows. Folders can hold thousands.
const more = new IntersectionObserver(([entry]) => {
  if (entry.isIntersecting && entry.target === el.cwdFolders.lastElementChild) appendRows();
}, { root: el.cwdFolders, rootMargin: '320px' });

function appendRows() {
  more.disconnect();
  const from = el.cwdFolders.childElementCount;
  el.cwdFolders.append(...shown.slice(from, from + PAGE).map((name) => {
    const row = document.createElement('button');
    row.type = 'button';
    row.tabIndex = -1;
    row.innerHTML = icon('folder');
    row.append(name);
    return row;
  }));
  if (from + PAGE < shown.length) more.observe(el.cwdFolders.lastElementChild);
}

function say(message, failed) {
  const text = document.createElement('p');
  text.role = failed ? 'alert' : 'status';
  text.classList.toggle('bad', failed);
  text.textContent = message;
  el.cwdFolders.replaceChildren(text);
}

function render(name = '') {
  const q = name.toLowerCase(), at = (folder) => folder.toLowerCase().indexOf(q);
  const names = listing.directories;
  // Names that start with it come first. The first one is what Tab completes.
  shown = q ? names.filter((folder) => at(folder) >= 0).sort((a, b) => !at(b) - !at(a)) : names;
  el.cwdFolders.classList.toggle('narrowed', Boolean(q));
  el.cwdFolders.replaceChildren();
  el.cwdFolders.scrollTop = 0;
  if (shown.length) appendRows();
  else say(names.length ? 'No matching folders' : 'No folders in here', false);
}

// --- Moving around ---

async function browse(path, { complete = true } = {}) {
  clearTimeout(timer);
  request?.abort();
  const { signal } = request = new AbortController();
  try {
    const next = await get('/api/directories?path=' + encodeURIComponent(path), signal);
    if (signal.aborted) return;
    listing = { ...next, asked: path };
    el.cwdUp.disabled = next.path === next.parent;
    if (complete) {
      el.cwdPath.value = trimmed(next.path) + '/';
      el.cwdPath.scrollLeft = el.cwdPath.scrollWidth;
      render();
    } else {
      onInput(); // More may have been typed since.
    }
  } catch (err) {
    if (signal.aborted) return;
    listing = null;
    shown = [];
    el.cwdUp.disabled = false;
    say(err.message, true);
  }
}

function onInput() {
  clearTimeout(timer);
  const { folder, name, listed } = typed();
  if (listed) render(name);
  else timer = setTimeout(() => browse(folder, { complete: false }), 120);
}

// Enter on part of a name opens the first match. Tab also opens a full name.
function completes(key) {
  const { name, listed } = typed();
  if (!listed || !name || !shown.length || (key === 'Enter' && shown.includes(name))) return false;
  open(shown.includes(name) ? name : shown[0]);
  return true;
}

async function start() {
  const path = el.cwdPath.value.trim() || listing?.path;
  if (state.switching || !path) return;
  el.cwdUse.disabled = true;
  try {
    await post('/api/activate', { action: 'new', cwd: path });
    el.cwdDialog.close();
  } catch (err) {
    say(err.message, true);
  } finally {
    el.cwdUse.disabled = false;
  }
}

// Down leaves the field for the list, and Up from the first folder returns.
function onKeydown(e) {
  if (e.isComposing || e.altKey || e.ctrlKey || e.metaKey) return;
  if (e.target === el.cwdPath && (e.key === 'Enter' || (e.key === 'Tab' && !e.shiftKey))) {
    if (completes(e.key)) e.preventDefault();
    return;
  }
  if (!['ArrowDown', 'ArrowUp'].includes(e.key)) return;
  const rows = [...el.cwdFolders.querySelectorAll('button')];
  const i = rows.indexOf(document.activeElement);
  if (i < 0 && (e.target !== el.cwdPath || e.key === 'ArrowUp')) return;
  e.preventDefault();
  (rows[i + (e.key === 'ArrowDown' ? 1 : -1)] || (e.key === 'ArrowUp' ? el.cwdPath : rows.at(-1)))?.focus();
}

export function initDirectories() {
  initDialog(el.cwdDialog);
  el.chooseCwd.addEventListener('click', () => {
    if (!state.stats || state.switching) return;
    el.cwdPath.value = trimmed(state.stats.cwd) + '/';
    el.cwdDialog.showModal();
    browse(state.stats.cwd);
  });
  el.cwdUp.addEventListener('click', () => {
    el.cwdPath.focus();
    // After a wrong turn, go to the folder above the one that failed.
    browse(listing?.parent ?? el.cwdPath.value.replace(/[^\\/]*[\\/]*$/, ''));
  });
  el.cwdFolders.addEventListener('click', (e) => {
    const row = e.target.closest('button');
    if (!row) return;
    el.cwdPath.focus();
    open(row.textContent);
  });
  el.cwdPath.addEventListener('input', onInput);
  el.cwdDialog.addEventListener('keydown', onKeydown);
  el.cwdBrowse.addEventListener('submit', (e) => {
    e.preventDefault();
    start();
  });
  el.cwdCancel.addEventListener('click', () => el.cwdDialog.close());
  el.cwdDialog.addEventListener('close', () => {
    clearTimeout(timer);
    request?.abort();
    more.disconnect();
    listing = null;
    el.cwdFolders.replaceChildren();
  });
}
