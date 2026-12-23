// Wire every module once, then reopen the session this tab had open.
import { el, isMac, state } from './state.js';
import { initComposer } from './composer.js';
import { initDirectories } from './directories.js';
import { closeFind, initFind, openFind } from './find.js';
import { initModal, openShortcuts } from './modal.js';
import { initPickers } from './pickers.js';
import { initSidebar, newSession, openSearch } from './sidebar.js';
import { initStatus } from './status.js';
import { connect } from './stream.js';
import { initTopbar } from './topbar.js';
import { dismissInspector, initTrace } from './trace.js';
import { initTranscript } from './transcript.js';

const SHORTCUTS = {
  k: openSearch,
  f: openFind,
  b: () => el.btnSidebar.click(),
  '/': openShortcuts,
  'shift+o': newSession,
};

// Name keys the way this keyboard does.
function initKeyLabels() {
  const mac = (text) => text.replace('Ctrl ⇧ ', '⇧⌘').replace(/Ctrl[ +]?/, '⌘');
  for (const hint of document.querySelectorAll('[data-keys]')) {
    hint.textContent = isMac ? mac(hint.dataset.keys) : hint.dataset.keys;
  }
  if (!isMac) return;
  for (const node of document.querySelectorAll('[title*="Ctrl"]')) node.title = mac(node.title);
  for (const key of document.querySelectorAll('kbd')) key.textContent = { Ctrl: '⌘', Alt: '⌥' }[key.textContent] || key.textContent;
}

function initKeys() {
  document.addEventListener('keydown', (e) => {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229) return;
    if (state.switching || document.querySelector('dialog[open]')) return;
    const plain = !(e.ctrlKey || e.metaKey || e.altKey);
    const typing = e.target.closest('input, textarea, [popover]');

    if ((isMac ? e.metaKey && !e.ctrlKey : e.ctrlKey && !e.metaKey) && !e.altKey) {
      const key = e.key.toLowerCase();
      const run = SHORTCUTS[(e.shiftKey && key !== '/' ? 'shift+' : '') + key]; // Many keyboards need Shift for a slash.
      // Pressed again in the find field, Ctrl+F reaches the browser's own search.
      if (run && !(run === openFind && e.target === el.findInput)) {
        e.preventDefault();
        if (!e.repeat) run();
      } else if (e.key === 'v' && !typing) {
        el.composer.focus({ preventScroll: true });
      }
      return;
    }
    // Escape goes from the smallest thing to the largest. Stopping the run is last.
    if (e.key === 'Escape' && plain) {
      if (e.repeat || document.querySelector(':popover-open')) return;
      e.preventDefault();
      if (state.find.open) closeFind();
      else if (!dismissInspector()) {
        if (state.runState.running) el.stopBtn.click();
        el.composer.focus({ preventScroll: true });
      }
      return;
    }
    // Typing anywhere lands in the composer. Space still scrolls and presses.
    if (plain && !typing && e.key.length === 1 && e.key !== ' ') el.composer.focus({ preventScroll: true });
  });
}

async function start() {
  el.composer.focus();
  let id = '';
  try {
    id = sessionStorage.getItem('selected') || '';
  } catch (_) {}
  if (id) {
    // The server may have unloaded it since. Without it, open the default session.
    const res = await fetch('/api/activate', {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ action: 'open', ref: id }),
    }).catch(() => null);
    if (res?.ok) state.sid = id;
  }
  connect();
}

initKeyLabels();
initModal();
initSidebar();
initTopbar(openShortcuts);
initTranscript();
initFind();
initComposer();
initPickers();
initDirectories();
initTrace();
initStatus(connect);
initKeys();
start();
