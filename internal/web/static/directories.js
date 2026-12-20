// Browse directories on the machine running pi, scoped to the active session.
import { apiMethod, apiPost, state } from './state.js';
import { initDialog } from './modal.js';

export function initDirectoryPicker() {
  const dialog = document.getElementById('cwdDialog');
  const input = document.getElementById('cwdPath');
  const folders = document.getElementById('cwdFolders');
  const error = document.getElementById('cwdError');
  const up = document.getElementById('cwdUp');
  const use = document.getElementById('cwdUse');
  const trigger = document.getElementById('chooseCwd');
  const folderIcon = trigger.querySelector('svg');
  let request, listing, offset = 0;

  // Limit initial DOM work even in directories with thousands of children.
  const more = new IntersectionObserver(([entry]) => {
    if (entry.isIntersecting && entry.target === folders.lastElementChild) appendRows();
  }, { root: folders, rootMargin: '320px' });

  function appendRows() {
    more.disconnect();
    const frag = document.createDocumentFragment();
    for (const name of listing.directories.slice(offset, offset + 48)) {
      const row = document.createElement('button');
      row.type = 'button';
      row.append(folderIcon.cloneNode(true), name);
      frag.append(row);
      offset++;
    }
    folders.append(frag);
    if (offset < listing.directories.length) more.observe(folders.lastElementChild);
  }

  function reset() {
    request?.abort();
    more.disconnect();
    listing = null;
    offset = 0;
    up.disabled = true;
    error.textContent = '';
  }

  async function browse(path) {
    // Keep focus inside the modal while replacing the focused row.
    const moveFocus = folders.contains(document.activeElement) || document.activeElement === up;
    if (moveFocus) folders.focus({ preventScroll: true });
    reset();
    request = new AbortController();
    const { signal } = request;
    input.value = path;
    folders.textContent = 'Loading folders…';
    try {
      const data = await apiMethod('GET', '/api/directories?path=' + encodeURIComponent(path), undefined, signal);
      if (signal.aborted || !dialog.open) return;
      listing = data;
      input.value = data.path;
      input.scrollLeft = input.scrollWidth;
      up.disabled = data.path === data.parent;
      folders.replaceChildren();
      folders.scrollTop = 0;
      if (data.directories.length) appendRows();
      else folders.textContent = 'No subdirectories';
      if (moveFocus && document.activeElement === folders) {
        (folders.firstElementChild || (up.disabled ? use : up)).focus({ preventScroll: true });
      }
    } catch (err) {
      if (signal.aborted) return;
      error.textContent = err.message;
      folders.replaceChildren();
    }
  }

  function open() {
    if (!state.stats || state.switching) return;
    // Browsing on a phone should not bring up the software keyboard.
    input.autofocus = matchMedia('(pointer: fine)').matches;
    dialog.showModal();
    browse(state.stats.cwd);
  }

  initDialog(dialog);
  trigger.onclick = open;
  document.getElementById('heroCwd').onclick = open;
  up.onclick = () => browse(listing.parent);
  folders.onclick = (e) => {
    const row = e.target.closest('button');
    if (row && listing) browse(listing.path.replace(/\/$/, '') + '/' + row.textContent);
  };
  input.oninput = () => {
    reset();
    folders.textContent = 'Press Enter to browse this path.';
  };
  document.getElementById('cwdBrowse').onsubmit = (e) => {
    e.preventDefault();
    if (matchMedia('(pointer: coarse)').matches) folders.focus();
    browse(input.value || '.');
  };
  document.getElementById('cwdCancel').onclick = () => dialog.close();
  dialog.onclose = () => {
    if (dialog.open) return;
    reset();
    folders.replaceChildren();
  };
  use.onclick = async () => {
    if (state.switching) return;
    if (!input.value.trim()) {
      error.textContent = 'Enter a directory path.';
      input.focus();
      return;
    }
    request?.abort();
    use.disabled = true;
    try {
      await apiPost('/api/activate', { action: 'new', cwd: input.value });
      dialog.close();
    } catch (err) {
      error.textContent = err.message;
    } finally {
      use.disabled = false;
    }
  };
}
