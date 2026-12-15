// Composer input submission, image attachment handling, /slash & @file autocomplete,
// and dynamic floating-dock height tracking.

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
import { escHtml } from './markdown.js';
import { scheduleFrameFlush } from './transcript.js';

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
  for (const file of fileList) {
    if (!/^image\/(png|jpeg|jpg|webp|gif)$/i.test(file.type)) continue;
    if (file.size > 15 * 1024 * 1024) {
      showToast(`Skipped ${file.name}: exceeds 15MB limit`);
      continue;
    }
    const total = state.pendingImages.reduce((sum, img) => sum + img.file.size, file.size);
    if (total > 32 * 1024 * 1024) {
      showToast('Attachments exceed 32 MiB. Remove an image before adding another.');
      continue;
    }
    state.pendingImages.push({
      file,
      name: file.name || `image-${Date.now()}.png`,
      previewUrl: URL.createObjectURL(file),
    });
  }
  renderPendingImages();
  updateSendBtn();
}

export function revokeImages(imgs) {
  for (const img of imgs) {
    if (img.previewUrl) URL.revokeObjectURL(img.previewUrl);
  }
}

export function renderPendingImages() {
  el.pendingImgs.innerHTML = '';
  state.pendingImages.forEach((img, idx) => {
    const chip = document.createElement('div');
    chip.className = 'img-chip';
    const thumb = document.createElement('img');
    thumb.src = img.previewUrl;
    thumb.alt = '';
    const nameSpan = document.createElement('span');
    nameSpan.textContent = img.name;
    const rm = document.createElement('button');
    rm.type = 'button';
    rm.title = 'Remove';
    rm.textContent = '×';
    rm.addEventListener('click', () => {
      const [removed] = state.pendingImages.splice(idx, 1);
      if (removed) revokeImages([removed]);
      renderPendingImages();
      updateSendBtn();
    });
    chip.append(thumb, nameSpan, rm);
    el.pendingImgs.appendChild(chip);
  });
}

// --- Autocomplete (/slash & @file with AbortController) ---

export function closeAC() {
  if (state.acAbort) {
    state.acAbort.abort();
    state.acAbort = null;
  }
  state.ac.open = false;
  state.ac.items = [];
  el.acMenu.classList.remove('open');
}

function renderAC() {
  if (!state.ac.open || !state.ac.items.length) { closeAC(); return; }
  el.acMenu.innerHTML = '';
  const frag = document.createDocumentFragment();
  state.ac.items.forEach((it, idx) => {
    const row = document.createElement('div');
    row.className = 'ac-item' + (idx === state.ac.selected ? ' selected' : '');
    row.innerHTML = `<span>${escHtml(it.label)}</span><span class="ac-desc">${escHtml(it.desc || '')}</span>`;
    row.addEventListener('mousedown', (e) => {
      e.preventDefault();
      acceptAC(idx);
    });
    frag.appendChild(row);
  });
  el.acMenu.appendChild(frag);
  el.acMenu.classList.add('open');
  el.acMenu.querySelector('.selected')?.scrollIntoView({ block: 'nearest' });
}

function acceptAC(idx) {
  const chosen = state.ac.items[idx ?? state.ac.selected];
  if (!chosen) return;
  const v = el.composer.value;
  const rep = chosen.insert + (chosen.addSpace ? ' ' : '');
  el.composer.value = v.slice(0, state.ac.start) + rep + v.slice(state.ac.end);
  const pos = state.ac.start + rep.length;
  el.composer.setSelectionRange(pos, pos);
  closeAC();
  autoSizeComposer();
  updateSendBtn();
}

function updateAC() {
  clearTimeout(state.acTimer);
  if (state.acAbort) {
    state.acAbort.abort();
    state.acAbort = null;
  }
  const pos = el.composer.selectionStart;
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
      state.ac = { open: items.length > 0, items, selected: 0, start: 0, end: pos };
      renderAC();
      return;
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
      state.ac = { open: items.length > 0, items, selected: 0, start: argStart, end: pos };
      renderAC();
      return;
    }
  }

  const m = before.match(/(^|\s)@([^\s]*)$/);
  if (m) {
    const query = m[2].replace(/^"/, '');
    const tokStart = pos - m[2].length - 1;
    const seq = ++state.acSeq;
    state.acTimer = setTimeout(async () => {
      const ctrl = new AbortController();
      state.acAbort = ctrl;
      try {
        const res = await fetch(scoped('/api/files?q=' + encodeURIComponent(query)), {
          credentials: 'same-origin',
          signal: ctrl.signal,
        });
        if (!res.ok || seq !== state.acSeq) return;
        const { files } = await res.json();
        if (seq !== state.acSeq || el.composer.selectionStart !== pos) return;
        const items = (files || []).map((p) => ({
          label: p,
          desc: '',
          insert: p.includes(' ') ? `@"${p}"` : `@${p}`,
          addSpace: true,
        }));
        state.ac = { open: items.length > 0, items, selected: 0, start: tokStart, end: pos };
        renderAC();
      } catch (_) {}
    }, 70);
    return;
  }

  closeAC();
}

// --- Per-Session Drafts & Composer Events ---

const drafts = new Map();

// A draft is only visible in the tab that owns it.
export function draftPreview(id) {
  const d = drafts.get(id);
  return d?.text.trim().slice(0, 80) || (d?.images.length ? 'Image attachment' : '');
}

export function saveDraft() {
  if (!state.sid || state.switching) return;
  drafts.set(state.sid, {
    text: el.composer.value,
    images: state.pendingImages,
    history: state.history,
  });
}

export function loadDraft(id, extra = '') {
  closeAC();
  const saved = drafts.get(id);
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
  if (state.submitting || state.switching) return;
  const rawValue = el.composer.value;
  const text = rawValue.trim();
  const savedImgs = [...state.pendingImages];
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
  const res = await submitInput(text, savedImgs);
  state.submitting = false;
  if (!res.ok || res.status === 'busy' || res.status === 'full') {
    if (sid === state.sid && !state.switching) {
      el.composer.value = el.composer.value ? `${rawValue}\n${el.composer.value}` : rawValue;
      state.pendingImages = [...savedImgs, ...state.pendingImages];
      renderPendingImages();
      autoSizeComposer();
      updateSendBtn();
      el.composer.focus();
    } else if (sid) {
      const d = drafts.get(sid) || { text: '', images: [], history: [] };
      d.text = [rawValue, d.text].filter(Boolean).join('\n');
      d.images = [...savedImgs, ...d.images];
      drafts.set(sid, d);
    }
    return;
  }
  revokeImages(savedImgs);
  if (sid !== state.sid) return;
  if (text && (state.history.length === 0 || state.history[state.history.length - 1] !== text)) {
    state.history.push(text);
    if (state.history.length > 100) state.history.shift();
  }
}

export function initComposerEvents() {
  window.addEventListener('pagehide', saveDraft);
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
    if (files.length) {
      e.preventDefault();
      addImageFiles(files);
    }
  });
  el.composerCard.addEventListener('dragover', (e) => {
    e.preventDefault();
    el.composerCard.classList.add('drag');
  });
  el.composerCard.addEventListener('dragleave', () => el.composerCard.classList.remove('drag'));
  el.composerCard.addEventListener('drop', (e) => {
    e.preventDefault();
    el.composerCard.classList.remove('drag');
    if (e.dataTransfer?.files?.length) addImageFiles(e.dataTransfer.files);
  });

  el.composer.addEventListener('input', () => {
    autoSizeComposer();
    updateSendBtn();
    updateAC();
  });

  el.composer.addEventListener('keydown', (e) => {
    if (state.ac.open) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        state.ac.selected = (state.ac.selected + 1) % state.ac.items.length;
        renderAC();
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        state.ac.selected = (state.ac.selected - 1 + state.ac.items.length) % state.ac.items.length;
        renderAC();
        return;
      }
      if (e.key === 'Tab') {
        e.preventDefault();
        acceptAC();
        return;
      }
      if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
        const chosen = state.ac.items[state.ac.selected];
        const currentTok = el.composer.value.slice(state.ac.start, state.ac.end);
        if (chosen && chosen.insert !== currentTok) {
          e.preventDefault();
          acceptAC();
          return;
        }
        closeAC();
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        closeAC();
        return;
      }
    }

    if (e.key === 'Escape') {
      if (state.runState.running) {
        e.preventDefault();
        apiPost('/api/cancel', {}).catch(() => {});
      }
      return;
    }

    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      doSend();
      return;
    }

    if (e.key === 'ArrowUp' && el.composer.selectionStart === 0 && el.composer.selectionEnd === 0 && state.history.length) {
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

    if (e.key === 'ArrowDown' && state.historyIdx !== -1 && el.composer.selectionStart === el.composer.value.length) {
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

  el.sendBtn.addEventListener('click', doSend);
}

export function initComposerResizeObserver() {
  if (!el.composerDock) return;
  const syncHeight = (h) => {
    const px = Math.max(120, Math.ceil(h || 0));
    el.viewport.style.setProperty('--composer-h', px + 'px');
    if (state.followTail) scheduleFrameFlush(true);
  };
  if (typeof ResizeObserver !== 'undefined') {
    const ro = new ResizeObserver((entries) => {
      for (const entry of entries) {
        const h = entry.borderBoxSize?.[0]?.blockSize ?? entry.target.offsetHeight;
        syncHeight(h);
      }
    });
    ro.observe(el.composerDock);
  }
  syncHeight(el.composerDock.offsetHeight || 160);
}
