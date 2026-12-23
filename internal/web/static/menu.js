// One contract for every popover: where it opens, how keys move through it, and
// where focus goes afterwards.
import { refocus } from './state.js';

// Open next to the trigger, on the side with room, inside the window.
function place(panel, trigger) {
  const gap = 4, edge = 8;
  const at = trigger.getBoundingClientRect();
  const above = at.top - gap - edge, below = innerHeight - at.bottom - gap - edge;
  panel.style.maxHeight = '';
  const up = panel.offsetHeight > below && above > below;
  panel.style.maxHeight = Math.floor(up ? above : below) + 'px';
  const { offsetWidth: width, offsetHeight: height } = panel;
  // Line up with the trigger's outer edge, so the panel opens toward the page.
  const x = at.left + at.right > innerWidth ? at.right - width : at.left;
  panel.style.left = Math.round(Math.max(edge, x)) + 'px';
  panel.style.top = Math.round(up ? at.top - gap - height : at.bottom + gap) + 'px';
}

const isOpen = (panel) => panel.matches(':popover-open');

export function closePopover(panel) {
  if (!isOpen(panel)) return;
  panel.hidePopover();
  if (panel.contains(document.activeElement)) refocus(); // The trigger could not take it back.
}

// `before(trigger)` fills the panel, or returns false to keep it closed.
// `opened(key)` moves focus. The key is empty unless an arrow opened the panel.
export function bindPopover(panel, { before, opened }) {
  let trigger;
  const owner = (e) => e.target.closest?.(`[popovertarget="${panel.id}"]:enabled`);

  function open(from, key = '') {
    closePopover(panel);
    if (before?.(from) === false) return;
    trigger = from;
    panel.showPopover();
    place(panel, from);
    from.setAttribute('aria-expanded', 'true');
    opened(key);
  }
  function close() {
    closePopover(panel);
    refocus(trigger);
  }

  document.addEventListener('click', (e) => {
    const from = owner(e);
    if (!from) return;
    e.preventDefault(); // Showing and placing it together avoids a jump.
    if (isOpen(panel) && from === trigger) close();
    else open(from);
  });
  document.addEventListener('keydown', (e) => {
    if (e.defaultPrevented || e.altKey || !['ArrowDown', 'ArrowUp'].includes(e.key)) return;
    const from = owner(e);
    if (!from) return;
    e.preventDefault();
    open(from, e.key);
  });
  panel.addEventListener('beforetoggle', (e) => {
    if (e.newState === 'closed') trigger?.setAttribute('aria-expanded', 'false');
  });
  panel.addEventListener('keydown', (e) => {
    e.stopPropagation(); // Page shortcuts wait until the popover closes.
    if (e.key !== 'Escape') return;
    e.preventDefault();
    close();
  });
  addEventListener('resize', () => closePopover(panel));
  return close;
}

// Arrows wrap, Home and End jump, and typing finds an item by its label.
export function bindMenu(menu, { before, select }) {
  const enabled = () => [...menu.querySelectorAll('button:enabled')].filter((b) => !b.hidden);
  let prefix = '', typedAt = 0;

  const close = bindPopover(menu, {
    before,
    opened(key) {
      const items = enabled();
      const chosen = items.find((b) => b.role === 'menuitemradio' && b.ariaChecked === 'true');
      (key === 'ArrowUp' ? items.at(-1) : (!key && chosen) || items[0])?.focus();
    },
  });

  menu.addEventListener('click', (e) => {
    const item = e.target.closest('button:enabled');
    if (!item) return;
    // Return focus first, so a dialog the item opens gives it back to the trigger.
    close();
    if (item.role !== 'menuitemradio' || item.ariaChecked !== 'true') select(item);
  });
  menu.addEventListener('keydown', (e) => {
    if (e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
    if (e.key === 'Tab') return close();
    const items = enabled();
    const i = items.indexOf(document.activeElement), n = items.length;
    let next = { ArrowDown: (i + 1) % n, ArrowUp: i < 0 ? n - 1 : (i - 1 + n) % n, Home: 0, End: n - 1 }[e.key];
    if (e.key.length === 1 && e.key !== ' ') {
      const now = performance.now();
      prefix = (now - typedAt < 650 ? prefix : '') + e.key.toLowerCase();
      typedAt = now;
      next = items.findIndex((b) => b.textContent.trim().toLowerCase().startsWith(prefix));
    }
    if (next === undefined) return;
    e.preventDefault();
    items[next]?.focus();
  });
}

export function menuItem(label, value, checked) {
  const item = document.createElement('button');
  item.type = 'button';
  item.tabIndex = -1;
  item.value = value;
  item.role = 'menuitemradio';
  item.ariaChecked = String(checked);
  item.textContent = label;
  return item;
}
