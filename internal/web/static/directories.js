// Browsers do not expose native absolute paths from a file input. Browse
// directories on the machine running pi, scoped to the active session.
import { apiMethod, apiPost, el, state } from './state.js';

export function initDirectoryPicker() {
  const dialog = document.getElementById('cwdDialog');
  const input = document.getElementById('cwdPath');
  const folders = document.getElementById('cwdFolders');
  const error = document.getElementById('cwdError');
  const up = document.getElementById('cwdUp');
  const use = document.getElementById('cwdUse');
  const trigger = document.getElementById('chooseCwd');
  let seq = 0;

  async function browse(path) {
    const request = ++seq;
    input.value = path;
    error.textContent = '';
    up.disabled = true;
    folders.textContent = 'Loading folders…';
    try {
      const data = await apiMethod('GET', '/api/directories?path=' + encodeURIComponent(path));
      if (request !== seq) return;
      input.value = data.path;
      input.scrollLeft = input.scrollWidth;
      up.disabled = data.path === data.parent;
      up.onclick = () => browse(data.parent);
      const frag = document.createDocumentFragment();
      for (const name of data.directories) {
        const row = document.createElement('button');
        row.type = 'button';
        row.append(trigger.querySelector('svg').cloneNode(true), document.createTextNode(name));
        row.onclick = () => browse(data.path.replace(/\/$/, '') + '/' + name);
        frag.appendChild(row);
      }
      folders.replaceChildren(frag);
      folders.scrollTop = 0;
      if (!folders.children.length) folders.textContent = 'No subdirectories';
    } catch (err) {
      if (request !== seq) return;
      error.textContent = err.message;
      folders.replaceChildren();
    }
  }

  function open() {
    if (!state.stats || state.switching) return;
    dialog.showModal();
    browse(state.stats.cwd);
  }

  trigger.onclick = open;
  el.sbCwd.onclick = open;
  input.oninput = () => {
    seq++;
    folders.textContent = 'Press Enter to browse this path.';
    up.disabled = true;
    error.textContent = '';
  };
  document.getElementById('cwdBrowse').onsubmit = (e) => {
    e.preventDefault();
    browse(input.value || '.');
  };
  document.getElementById('cwdCancel').onclick = () => dialog.close();
  dialog.onclose = () => { seq++; };
  dialog.onkeydown = (e) => e.stopPropagation();
  use.onclick = async () => {
    if (!input.value.trim() || state.switching) return;
    seq++;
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
