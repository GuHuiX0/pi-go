// Minimalist confirm / input modal dialog.

import { el, state } from './state.js';

export function closeModal() {
  state.modalOpen = false;
  el.modalBackdrop.classList.add('is-hidden');
  el.modalBackdrop.querySelector('.modal-input')?.remove();
  el.modalActions.innerHTML = '';
}

export function openModal({ title, body, warn, input, buttons }) {
  el.modalBackdrop.querySelector('.modal-input')?.remove();
  el.modalTitle.textContent = title || '';
  el.modalBody.textContent = body || '';
  if (warn) {
    el.modalWarn.textContent = warn;
    el.modalWarn.classList.remove('is-hidden');
  } else {
    el.modalWarn.classList.add('is-hidden');
  }

  let inputEl = null;
  if (input) {
    inputEl = document.createElement('input');
    inputEl.type = 'text';
    inputEl.className = 'modal-input';
    inputEl.value = input.value || '';
    inputEl.placeholder = input.placeholder || '';
    inputEl.autocomplete = 'off';
    inputEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter') {
        e.preventDefault();
        const val = inputEl.value;
        closeModal();
        if (input.onSubmit) input.onSubmit(val);
      }
    });
    el.modalActions.before(inputEl);
  }

  el.modalActions.innerHTML = '';
  for (const b of buttons || []) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'm-btn' + (b.variant ? ' ' + b.variant : '');
    btn.textContent = b.label;
    btn.addEventListener('click', () => {
      const val = inputEl ? inputEl.value : undefined;
      closeModal();
      if (b.onClick) b.onClick(val);
    });
    el.modalActions.appendChild(btn);
  }
  state.modalOpen = true;
  el.modalBackdrop.classList.remove('is-hidden');
  if (inputEl) {
    inputEl.focus();
    inputEl.select();
  }
}

let lightboxEl = null;

export function closeLightbox() {
  if (!lightboxEl) return;
  state.lightboxOpen = false;
  lightboxEl.remove();
  lightboxEl = null;
}

export function openImageLightbox(src, caption) {
  if (!src) return;
  closeLightbox();
  const backdrop = document.createElement('div');
  backdrop.className = 'lightbox-backdrop';
  backdrop.setAttribute('role', 'dialog');
  backdrop.setAttribute('aria-modal', 'true');

  const frame = document.createElement('div');
  frame.className = 'lightbox-frame';

  const img = document.createElement('img');
  img.src = src;
  img.alt = caption || 'Image preview';

  const closeBtn = document.createElement('button');
  closeBtn.type = 'button';
  closeBtn.className = 'lightbox-close';
  closeBtn.title = 'Close (Esc)';
  closeBtn.setAttribute('aria-label', 'Close image preview');
  closeBtn.textContent = '×';
  closeBtn.addEventListener('click', closeLightbox);

  frame.append(closeBtn, img);
  if (caption) {
    const cap = document.createElement('div');
    cap.className = 'lightbox-cap';
    cap.textContent = caption;
    frame.appendChild(cap);
  }
  backdrop.appendChild(frame);
  backdrop.addEventListener('click', (e) => {
    if (e.target === backdrop) closeLightbox();
  });

  document.body.appendChild(backdrop);
  lightboxEl = backdrop;
  state.lightboxOpen = true;
}

export function initModal() {
  el.modalBackdrop.addEventListener('click', (e) => {
    if (e.target === el.modalBackdrop) closeModal();
  });
}
