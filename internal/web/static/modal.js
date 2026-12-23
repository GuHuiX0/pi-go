// Dialogs. The native element traps focus, returns it, and closes on Escape.
import { el, refocus } from './state.js';

export function initDialog(dialog) {
  dialog.addEventListener('keydown', (e) => e.stopPropagation()); // Page shortcuts wait.
  dialog.addEventListener('mousedown', (e) => {
    // Only a press that starts outside closes, not a text selection that ends there.
    const { left, right, top, bottom } = dialog.getBoundingClientRect();
    if (e.target === dialog && (e.clientX < left || e.clientX > right || e.clientY < top || e.clientY > bottom)) {
      dialog.close();
    }
  });
  dialog.addEventListener('close', () => {
    const at = document.activeElement;
    if (at === document.body || dialog.contains(at)) refocus();
  });
}

// Buttons: { label, variant: 'primary' | 'danger', apart, onClick }.
export function openModal({ title, body = '', warn = '', input, buttons }) {
  const { modalDialog: dialog, modalActions: actions } = el;
  el.modalTitle.textContent = title;
  el.modalBody.textContent = body;
  el.modalBody.hidden = !body;
  el.modalWarn.lastElementChild.textContent = warn;
  el.modalWarn.hidden = !warn;
  el.modalField.hidden = !input;
  el.modalField.firstElementChild.textContent = input?.label || '';
  el.modalInput.value = input?.value || '';

  actions.replaceChildren(...buttons.map(({ label, variant = '', apart, onClick }) => {
    const button = document.createElement('button');
    button.type = variant === 'primary' ? 'submit' : 'button';
    button.className = 'btn ' + variant;
    button.classList.toggle('apart', Boolean(apart));
    button.textContent = label;
    // Without a field, Enter must not run anything that can't be taken back.
    button.autofocus = !input && !variant && !apart;
    button.addEventListener('click', (e) => {
      e.preventDefault();
      dialog.close();
      onClick?.(el.modalInput.value.trim());
    });
    return button;
  }));
  syncField();
  dialog.showModal();
  if (input) el.modalInput.select();
}

function syncField() {
  const submit = el.modalActions.querySelector('[type="submit"]');
  if (submit) submit.disabled = !el.modalField.hidden && !el.modalInput.value.trim();
}

// A screenshot fits the window first. A click shows it at its real size.
export function openImage(src, name) {
  const dialog = document.createElement('dialog');
  dialog.className = 'lightbox';
  dialog.ariaLabel = name;
  const img = document.createElement('img');
  img.src = src;
  img.alt = name;
  const close = el.closeKeys.cloneNode(true);
  close.removeAttribute('id');
  dialog.append(img, close);
  dialog.addEventListener('keydown', (e) => e.stopPropagation());
  dialog.addEventListener('click', (e) => {
    if (e.target !== img || !dialog.classList.contains('zooms')) return dialog.close();
    dialog.classList.toggle('actual');
  });
  dialog.addEventListener('close', () => dialog.remove());
  document.body.append(dialog);
  dialog.showModal();
  img.decode().then(() => {
    dialog.classList.toggle('zooms', img.naturalWidth > img.clientWidth);
  }, () => {});
}

// Nothing in this dialog needs the focus first, so the dialog itself takes it.
export function openShortcuts() {
  el.shortcuts.showModal();
  el.shortcuts.focus();
}

export function initModal() {
  initDialog(el.modalDialog);
  initDialog(el.shortcuts);
  el.modalInput.addEventListener('input', syncField);
  el.closeKeys.addEventListener('click', () => el.shortcuts.close());
}
