// Composer input submission, image attachment handling, /slash & @file autocomplete.

import {
  el,
  state,
  apiPost,
  scoped,
  autoSizeComposer,
  fmtTokens,
  showToast,
  updateSendBtn,
} from './state.js';

export async function submitInput(rawText, pendingImgs) {
  try {
    let data;
    if (pendingImgs && pendingImgs.length > 0) {
      const fd = new FormData();
      fd.append('text', rawText);
      for (const img of pendingImgs) {
        fd.append('images', img.file, img.name);
      }
      const res = await fetch(scoped('/api/input'), {
        method: 'POST',
        credentials: 'same-origin',
        body: fd,
      });
      data = await res.json().catch(() => ({}));
      if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    } else {
      data = await apiPost('/api/input', { text: rawText });
    }
    return { ok: true, status: data?.status || 'ok' };
  } catch (err) {
    showToast(err.message);
    return { ok: false, status: 'error' };
  }
}

// --- Image Attachments (zero-copy ObjectURL + multipart/form-data) ---

export function addImageFiles(fileList) {
  if (state.switching) return false;
  const pending = state.pendingImages;
  const count = pending.length;
  let total = pending.reduce((sum, img) => sum + img.file.size, 0);
  for (const file of fileList) {
    if (!file.size || !/^image\/(png|jpeg|jpg|webp|gif)$/i.test(file.type)) {
      showToast('Attach a non-empty PNG, JPEG, WebP or GIF image.');
      continue;
    }
    if (file.size > 15 * 1024 * 1024) {
      showToast(`Skipped ${file.name}: exceeds 15 MiB limit`);
      continue;
    }
    if (total + file.size > 32 * 1024 * 1024) {
      showToast('Attachments exceed 32 MiB. Remove an image before adding another.');
      continue;
    }
    total += file.size;
    const img = {
      file,
      name: file.name || `image-${Date.now()}.png`,
      previewUrl: URL.createObjectURL(file),
    };
    pending.push(img);
    appendImage(img);
  }
  if (pending.length === count) return false;
  updateSendBtn();
  el.composer.focus();
  return true;
}

function revokeImages(imgs) {
  for (const img of imgs) URL.revokeObjectURL(img.previewUrl);
}

function appendImage(img) {
  const chip = document.createElement('div');
  chip.className = 'img-chip';
  const thumb = document.createElement('img');
  thumb.src = img.previewUrl;
  thumb.alt = '';
  const nameSpan = document.createElement('span');
  nameSpan.textContent = nameSpan.title = img.name;
  const rm = document.createElement('button');
  rm.type = 'button';
  rm.title = 'Remove ' + img.name;
  rm.setAttribute('aria-label', rm.title);
  rm.textContent = '×';
  rm.addEventListener('click', () => {
    const idx = state.pendingImages.indexOf(img);
    if (state.switching || idx < 0) return;
    revokeImages(state.pendingImages.splice(idx, 1));
    const adjacent = chip.nextElementSibling || chip.previousElementSibling;
    chip.remove();
    updateSendBtn();
    (adjacent?.querySelector('button') || el.composer).focus();
  });
  chip.append(thumb, nameSpan, rm);
  el.pendingImgs.append(chip);
}

function renderPendingImages() {
  el.pendingImgs.replaceChildren();
  state.pendingImages.forEach(appendImage);
}

// --- Autocomplete (/slash & @file with AbortController) ---

export function closeAC() {
  clearTimeout(state.acTimer);
  state.acTimer = null;
  state.acAbort?.abort();
  state.acAbort = null;
  if (!state.ac.open) return;
  state.ac.open = false;
  state.ac.items = [];
  el.composer.removeAttribute('aria-activedescendant');
  el.acMenu.classList.remove('open');
  el.acMenu.replaceChildren();
}

function selectAC(idx) {
  const rows = el.acMenu.children;
  const prev = rows[state.ac.selected];
  if (prev) {
    prev.classList.remove('selected');
    prev.setAttribute('aria-selected', 'false');
  }
  state.ac.selected = idx;
  const next = rows[idx];
  next.classList.add('selected');
  next.setAttribute('aria-selected', 'true');
  el.composer.setAttribute('aria-activedescendant', next.id);
  next.scrollIntoView({ block: 'nearest' });
}

function showAC(items, start, end) {
  if (!items.length) return;
  state.ac = { open: true, items, selected: -1, start, end };
  const frag = document.createDocumentFragment();
  items.forEach((it, idx) => {
    const row = document.createElement('div');
    row.className = 'ac-item';
    row.id = 'ac-' + idx;
    row.setAttribute('role', 'option');
    const label = document.createElement('span');
    label.textContent = label.title = it.label;
    row.append(label);
    if (it.desc) {
      const desc = document.createElement('span');
      desc.className = 'ac-desc';
      desc.textContent = it.desc;
      row.append(desc);
    }
    row.addEventListener('click', () => acceptAC(idx));
    frag.appendChild(row);
  });
  el.acMenu.replaceChildren(frag);
  el.acMenu.classList.add('open');
  selectAC(0);
}

function atCaret(pos) {
  return el.composer.selectionStart === pos && el.composer.selectionEnd === pos;
}

function acceptAC(idx = state.ac.selected) {
  const { items, start, end } = state.ac;
  const chosen = items[idx];
  if (!chosen || !atCaret(end)) return closeAC();
  const space = chosen.addSpace && !/\s/.test(el.composer.value.charAt(end));
  el.composer.setRangeText(chosen.insert + (space ? ' ' : ''), start, end, 'end');
  closeAC();
  autoSizeComposer();
  updateSendBtn();
}

function updateAC() {
  closeAC();
  const pos = el.composer.selectionStart;
  if (el.composer.selectionEnd !== pos) return;
  const before = el.composer.value.slice(0, pos);

  if (before.startsWith('/') && !before.includes('\n')) {
    const sp = before.indexOf(' ');
    if (sp === -1) {
      const q = before.slice(1).toLowerCase();
      const items = state.commands
        .filter((c) => !q || c.name.startsWith(q))
        .map((c) => ({
          label: c.usage || ('/' + c.name),
          desc: c.description,
          insert: '/' + c.name,
          addSpace: Boolean(c.hasArgs),
        }));
      return showAC(items, 0, pos);
    }
    const cmd = before.slice(1, sp).toLowerCase();
    const argStart = sp + 1;
    const arg = before.slice(argStart).trimStart();
    if (!arg.includes(' ')) {
      const q = arg.toLowerCase();
      let items = [];
      if (cmd === 'model') {
        items = state.models
          .filter((m) => !q || m.id.toLowerCase().includes(q))
          .map((m) => ({
            label: m.id,
            desc: m.contextWindow ? `${m.description} (${fmtTokens(m.contextWindow)})` : m.description,
            insert: m.id,
            addSpace: false,
          }));
      } else if (cmd === 'thinking') {
        items = state.thinkingLevels
          .filter((l) => !q || l.startsWith(q))
          .map((l) => ({ label: l, desc: 'thinking effort', insert: l, addSpace: false }));
      }
      return showAC(items, argStart, pos);
    }
  }

  // A paste can be several MiB. Only the current line can contain an open mention.
  if (!before.includes('@')) return;
  const line = before.slice(before.lastIndexOf('\n') + 1);
  const m = line.match(/(?:^|\s)@("[^"]*|[^"\s]*)$/);
  if (!m) return;
  const query = m[1].replace(/^"/, '');
  const tokStart = pos - m[1].length - 1;
  state.ac.end = pos;
  state.acTimer = setTimeout(async () => {
    state.acTimer = null;
    const ctrl = new AbortController();
    state.acAbort = ctrl;
    try {
      const res = await fetch(scoped('/api/files?q=' + encodeURIComponent(query)), {
        credentials: 'same-origin',
        signal: ctrl.signal,
      });
      if (!res.ok) return;
      const { files } = await res.json();
      if (ctrl.signal.aborted || !atCaret(pos)) return;
      const items = (files || []).map((p) => ({
        label: p,
        insert: /\s/.test(p) ? `@"${p}"` : `@${p}`,
        addSpace: true,
      }));
      showAC(items, tokStart, pos);
    } catch (_) {
      // A cancelled or unavailable file lookup must not interrupt typing.
    } finally {
      if (state.acAbort === ctrl) state.acAbort = null;
    }
  }, 70);
}

// --- Per-Session Drafts & Composer Events ---

const drafts = new Map();

export function discardDraft(id) {
  const saved = drafts.get(id);
  if (saved) revokeImages(saved.images);
  drafts.delete(id);
}

// A draft is only visible in the tab that owns it.
export function draftPreview(id) {
  const d = drafts.get(id);
  return d?.text.trim().slice(0, 80) || (d?.images.length ? 'Image attachment' : '');
}

export function saveDraft() {
  if (!state.sid || state.switching) return;
  if (!el.composer.value && !state.pendingImages.length && !state.history.length && !state.submitting) {
    drafts.delete(state.sid);
    return;
  }
  drafts.set(state.sid, {
    text: el.composer.value,
    images: state.pendingImages,
    history: state.history,
  });
}

export function loadDraft(id, extra = '') {
  closeAC();
  const saved = drafts.get(id);
  drafts.delete(id);
  el.composer.value = [extra, saved?.text || ''].filter(Boolean).join('\n');
  state.pendingImages = saved?.images || [];
  state.history = saved?.history || [];
  state.historyIdx = -1;
  state.draft = '';
  renderPendingImages();
  autoSizeComposer();
  updateSendBtn();
}

export async function doSend() {
  if (!state.stats || !state.connected || state.stopping || state.serverStopped || state.submitting || state.switching) return;
  const rawValue = el.composer.value;
  const text = rawValue.trim();
  const savedImgs = state.pendingImages;
  if (!text && !savedImgs.length) return;

  state.submitting = true;
  state.historyIdx = -1;
  state.draft = '';
  el.composer.value = '';
  state.pendingImages = [];
  renderPendingImages();
  closeAC();
  autoSizeComposer();
  updateSendBtn();
  if (state.detached) el.jumpBtn.click();
  state.followTail = true;

  const sid = state.sid;
  const history = state.history;
  const res = await submitInput(text, savedImgs);
  state.submitting = false;
  if (!res.ok || res.status === 'busy' || res.status === 'full') {
    if (sid === state.sid && !state.switching) {
      closeAC();
      if (!el.composer.value) el.composer.value = rawValue;
      else if (rawValue) el.composer.setRangeText(rawValue + '\n', 0, 0, 'preserve');
      state.pendingImages = [...savedImgs, ...state.pendingImages];
      renderPendingImages();
      autoSizeComposer();
    } else if (sid) {
      const d = drafts.get(sid) || { text: '', images: [], history: [] };
      d.text = [rawValue, d.text].filter(Boolean).join('\n');
      d.images = [...savedImgs, ...d.images];
      drafts.set(sid, d);
    }
  } else {
    revokeImages(savedImgs);
    if (text && history[history.length - 1] !== text) {
      history.push(text);
      if (history.length > 100) history.shift();
    }
  }
  updateSendBtn();
}

export function initComposerEvents() {
  el.attachBtn.addEventListener('click', () => el.filePicker.click());
  el.filePicker.addEventListener('change', () => {
    if (el.filePicker.files?.length) addImageFiles(el.filePicker.files);
    el.filePicker.value = '';
  });
  el.composer.addEventListener('paste', (e) => {
    const files = [...(e.clipboardData?.items || [])]
      .filter((it) => it.kind === 'file' && it.type.startsWith('image/'))
      .map((it) => it.getAsFile())
      .filter(Boolean);
    if (files.length && addImageFiles(files)) e.preventDefault();
  });
  el.composerCard.addEventListener('dragover', (e) => {
    if (!e.dataTransfer.types.includes('Files')) return;
    e.preventDefault();
    el.composerCard.classList.add('drag');
  });
  el.composerCard.addEventListener('dragleave', (e) => {
    if (!el.composerCard.contains(e.relatedTarget)) el.composerCard.classList.remove('drag');
  });
  el.composerCard.addEventListener('drop', (e) => {
    if (!e.dataTransfer.types.includes('Files')) return;
    e.preventDefault();
    el.composerCard.classList.remove('drag');
    addImageFiles(e.dataTransfer.files);
  });

  el.acMenu.addEventListener('mousedown', (e) => e.preventDefault());
  el.composer.addEventListener('blur', closeAC);
  el.composer.addEventListener('compositionstart', closeAC);
  el.composer.addEventListener('selectionchange', () => {
    if ((state.ac.open || state.acTimer || state.acAbort) && !atCaret(state.ac.end)) closeAC();
  });
  el.composer.addEventListener('input', (e) => {
    // Preserve the unsent draft until Down exits history, even after edits.
    autoSizeComposer();
    updateSendBtn();
    if (!e.isComposing) updateAC();
  });

  el.composer.addEventListener('keydown', (e) => {
    // Safari can clear isComposing before the IME confirmation key reaches us.
    if (e.isComposing || e.keyCode === 229 || e.defaultPrevented) return;
    if (e.key === 'Escape' && (state.ac.open || state.acTimer || state.acAbort)) {
      e.preventDefault();
      closeAC();
      return;
    }

    const plain = !(e.shiftKey || e.altKey || e.ctrlKey || e.metaKey);
    if (state.ac.open && !atCaret(state.ac.end)) closeAC();
    if (plain && state.ac.open) {
      if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
        e.preventDefault();
        const n = state.ac.items.length;
        selectAC((state.ac.selected + (e.key === 'ArrowDown' ? 1 : -1) + n) % n);
        return;
      }
      if (e.key === 'Tab' || (e.key === 'Enter' &&
          state.ac.items[state.ac.selected].insert !== el.composer.value.slice(state.ac.start, state.ac.end))) {
        e.preventDefault();
        if (!e.repeat) acceptAC();
        return;
      }
    }

    if (e.key === 'Enter' && !e.shiftKey) {
      e.preventDefault();
      if (!e.repeat) doSend();
      return;
    }

    if (!plain || !state.history.length) return;
    if (e.key === 'ArrowUp') {
      // Allow repeated Up on single-line recalls, but keep multiline navigation native.
      if (!atCaret(0) && (state.historyIdx < 0 || !atCaret(el.composer.value.length) || el.composer.value.includes('\n'))) return;
      e.preventDefault();
      if (state.historyIdx === -1) {
        state.draft = el.composer.value;
        state.historyIdx = state.history.length - 1;
      } else if (state.historyIdx > 0) {
        state.historyIdx--;
      }
      el.composer.value = state.history[state.historyIdx];
      autoSizeComposer();
      updateSendBtn();
      return;
    }

    if (e.key === 'ArrowDown' && state.historyIdx !== -1 && atCaret(el.composer.value.length)) {
      e.preventDefault();
      if (state.historyIdx < state.history.length - 1) {
        state.historyIdx++;
        el.composer.value = state.history[state.historyIdx];
      } else {
        state.historyIdx = -1;
        el.composer.value = state.draft;
      }
      autoSizeComposer();
      updateSendBtn();
    }
  });

  el.sendBtn.addEventListener('click', () => {
    el.composer.focus();
    doSend();
  });
}
