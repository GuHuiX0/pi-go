// Minimalist confirm / input modal dialog.

import { el } from './state.js';

// Native dialogs handle focus trapping, return focus and Escape.
function initDialog(dialog) {
  dialog.addEventListener('keydown', (e) => e.stopPropagation());
  dialog.addEventListener('click', (e) => {
    if (e.target === dialog && !dialog.matches(':hover')) dialog.close();
  });
}

export function openModal({ title, body, warn, input, buttons }) {
  el.modalDialog.querySelector('.modal-input')?.remove();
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
    inputEl.setAttribute('aria-labelledby', 'modalTitle');
    inputEl.autocomplete = 'off';
    inputEl.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && !e.isComposing && e.keyCode !== 229) {
        e.preventDefault();
        const val = inputEl.value;
        el.modalDialog.close();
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
      el.modalDialog.close();
      if (b.onClick) b.onClick(val);
    });
    el.modalActions.appendChild(btn);
  }
  el.modalDialog.showModal();
  inputEl?.select();
}

export function openImageLightbox(src, caption) {
  if (!src) return;
  const backdrop = document.createElement('dialog');
  backdrop.className = 'lightbox-backdrop';
  backdrop.setAttribute('aria-label', 'Image preview');
  initDialog(backdrop);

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
  closeBtn.addEventListener('click', () => backdrop.close());

  frame.append(closeBtn, img);
  if (caption) {
    const cap = document.createElement('div');
    cap.className = 'lightbox-cap';
    cap.textContent = caption;
    frame.appendChild(cap);
  }
  backdrop.appendChild(frame);
  backdrop.addEventListener('close', () => backdrop.remove(), { once: true });
  document.body.appendChild(backdrop);
  backdrop.showModal();
}

export function initModal() {
  initDialog(el.modalDialog);
  el.modalDialog.addEventListener('close', () => {
    if (el.modalDialog.open) return;
    el.modalDialog.querySelector('.modal-input')?.remove();
    el.modalActions.replaceChildren();
  });
}
