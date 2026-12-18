// Minimalist confirm / input modal dialog.

import { el, ICON_BRANCH } from './state.js';

// Native dialogs handle focus trapping, return focus and Escape.
export function initDialog(dialog) {
  dialog.addEventListener('keydown', (e) => e.stopPropagation());
  dialog.addEventListener('click', (e) => {
    if (e.target !== dialog) return;
    const rect = dialog.getBoundingClientRect();
    if (e.clientX < rect.left || e.clientX > rect.right || e.clientY < rect.top || e.clientY > rect.bottom) {
      dialog.close();
    }
  });
}

export function openModal({ title, body, warn, input, buttons }) {
  const { modalDialog: dialog, modalBody, modalWarn, modalActions } = el;
  dialog.querySelector('.modal-field')?.remove();
  el.modalTitle.textContent = title;
  modalBody.textContent = body || '';
  modalBody.hidden = !body;
  modalWarn.querySelector('span').textContent = warn || '';
  modalWarn.hidden = !warn;
  const description = [body && 'modalBody', warn && 'modalWarn'].filter(Boolean);
  if (description.length) dialog.setAttribute('aria-describedby', description.join(' '));
  else dialog.removeAttribute('aria-describedby');

  let field;
  if (input) {
    const label = document.createElement('label');
    label.className = 'modal-field';
    label.textContent = input.label;
    field = document.createElement('input');
    field.className = 'modal-input';
    field.value = input.value || '';
    field.placeholder = input.placeholder || '';
    field.autocomplete = 'off';
    field.spellcheck = false;
    field.required = true;
    field.autofocus = true;
    field.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' && !e.isComposing && e.keyCode !== 229) {
        e.preventDefault();
        modalActions.querySelector('.primary').click();
      }
    });
    label.append(field);
    modalBody.before(label);
  }

  modalActions.replaceChildren();
  for (const { label, variant, onClick } of buttons) {
    const btn = document.createElement('button');
    btn.type = 'button';
    btn.className = 'm-btn' + (variant ? ' ' + variant : '');
    if (variant === 'branch') btn.innerHTML = ICON_BRANCH;
    btn.append(label);
    if (!field && !variant) btn.autofocus = true;
    if (field && variant === 'primary') {
      const validate = () => { btn.disabled = !field.value.trim(); };
      field.oninput = validate;
      validate();
    }
    btn.onclick = () => {
      dialog.close();
      onClick?.(field?.value);
    };
    modalActions.append(btn);
  }
  dialog.showModal();
  field?.select();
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
  const shortcuts = document.getElementById('shortcuts');
  initDialog(shortcuts);
  document.getElementById('keys').onclick = () => shortcuts.showModal();
  document.getElementById('closeKeys').onclick = () => shortcuts.close();
  if (navigator.platform?.startsWith('Mac')) {
    shortcuts.querySelectorAll('kbd').forEach((key) => {
      if (key.textContent === 'Ctrl') key.textContent = '⌘';
    });
  }
  initDialog(el.modalDialog);
  el.modalDialog.addEventListener('close', () => {
    if (el.modalDialog.open) return;
    el.modalDialog.querySelector('.modal-field')?.remove();
    el.modalActions.replaceChildren();
  });
}
