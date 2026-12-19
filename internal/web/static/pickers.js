// Composer choices use native popovers so they escape the card's clipping and
// share light dismissal with the rest of the app. Build only the menu in use.
import { apiPost, el, fmtTokens, levelName, modelName, showToast, state } from './state.js';
import { openModal } from './modal.js';

const modelMenu = document.getElementById('modelMenu');
const thinkingMenu = document.getElementById('thinkingMenu');
const effort = el.thinkingSelect.querySelector('.effort-icon');
const check = '<svg class="picker-check" viewBox="0 0 24 24" aria-hidden="true"><path d="m5 12 4 4L19 6"/></svg>';

function setEffort(svg, level) {
  const bars = ['off', 'minimal', 'low', 'medium', 'high'].indexOf(level);
  [...svg.children].forEach((bar, i) => bar.classList.toggle('lit', i < bars));
}

export function syncPickers() {
  const st = state.stats;
  const locked = !st || !state.connected || state.switching || state.runState.running;
  const unsupported = st?.thinkingStyle === 'none';
  el.modelSelect.disabled = locked;
  el.thinkingSelect.disabled = locked || unsupported || !state.thinkingLevels.length;
  // A new snapshot or an external /model command invalidates any open list.
  for (const menu of [modelMenu, thinkingMenu]) {
    if (menu.matches(':popover-open')) menu.hidePopover();
  }
  if (!st) return;

  el.modelSelect.querySelector('.picker-value').textContent = modelName(st.model);
  el.modelSelect.title = [st.model, st.contextWindow && fmtTokens(st.contextWindow) + ' context'].filter(Boolean).join(' · ');
  el.thinkingSelect.querySelector('.picker-value').textContent = unsupported ? 'Unavailable' : levelName(st.thinkingLevel);
  el.thinkingSelect.title = unsupported ? 'This model does not support thinking' : 'Thinking effort';
  setEffort(effort, unsupported ? 'off' : st.thinkingLevel);
}

function choice(label, value, selected) {
  const button = document.createElement('button');
  button.type = 'button';
  button.tabIndex = -1;
  button.value = value;
  button.setAttribute('role', 'menuitemradio');
  button.setAttribute('aria-checked', String(selected));
  button.innerHTML = '<span class="picker-label"></span>' + check;
  button.firstChild.textContent = label;
  return button;
}

function modelChoices() {
  const st = state.stats;
  const models = [...state.models];
  if (st.model && !models.some((m) => m.id === st.model)) {
    models.push({ id: st.model });
  }
  return models.map((model) => {
    const button = choice(model.description || model.id, model.id, model.id === st.model);
    button.title = [model.id, model.contextWindow && fmtTokens(model.contextWindow) + ' context'].filter(Boolean).join(' · ');
    return button;
  });
}

function thinkingChoices() {
  const st = state.stats;
  return state.thinkingLevels.map((level) => {
    const button = choice(levelName(level), level, level === st.thinkingLevel);
    const bars = effort.cloneNode(true);
    setEffort(bars, level);
    button.prepend(bars);
    button.disabled = level === 'off' && st.allowDisable === false;
    if (button.disabled || (level === 'minimal' && st.thinkingStyle === 'level' && !st.allowDisable)) {
      const note = document.createElement('small');
      note.textContent = button.disabled ? 'Unavailable' : 'Uses Low';
      button.lastChild.before(note);
    }
    return button;
  });
}

// An empty session centers the composer. Prefer the side with more space,
// leaving the heading and custom-model action outside the scrolling region.
function position(menu, trigger) {
  const rect = trigger.getBoundingClientRect();
  const viewport = window.visualViewport;
  const x = viewport?.offsetLeft || 0, y = viewport?.offsetTop || 0;
  const width = viewport?.width || innerWidth, height = viewport?.height || innerHeight;
  const above = rect.top - y, below = height + y - rect.bottom;
  menu.style.maxWidth = Math.max(0, width - 20) + 'px';
  menu.style.maxHeight = Math.max(0, Math.max(above, below) - 18) + 'px';
  // Whole pixels keep the menu's text on the pixel grid.
  menu.style.left = Math.round(Math.max(x + 10, Math.min(rect.right, x + width - 10) - menu.offsetWidth)) + 'px';
  menu.style.top = Math.round(above >= below ? rect.top - menu.offsetHeight - 8 : rect.bottom + 8) + 'px';
}

// One keyboard model for every menu: wrapping arrows, Home and End, and
// typeahead on the visible label. Returns a keydown handler.
export function menuKeys(menu) {
  let prefix = '', typedAt = 0;
  return (e) => {
    if (e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
    const items = [...menu.querySelectorAll('button:enabled')].filter((b) => !b.hidden);
    const i = items.indexOf(document.activeElement);
    const n = items.length;
    let next = { ArrowDown: (i + 1) % n, ArrowUp: i < 0 ? n - 1 : (i - 1 + n) % n, Home: 0, End: n - 1 }[e.key];
    if (e.key.length === 1 && e.key !== ' ') {
      const now = performance.now();
      prefix = (now - typedAt < 650 ? prefix : '') + e.key.toLowerCase();
      typedAt = now;
      next = items.findIndex((b) => b.textContent.trim().toLowerCase().startsWith(prefix));
    }
    if (next == null) return;
    e.preventDefault();
    items[next]?.focus();
  };
}

function bindMenu(trigger, menu, choices, select) {
  const list = menu.querySelector('.picker-list');
  const reposition = () => position(menu, trigger);
  const resize = new ResizeObserver(reposition);
  const navigate = menuKeys(menu);

  function open(edge) {
    if (trigger.disabled || trigger.getAttribute('aria-busy') === 'true') return;
    list.replaceChildren(...choices());
    list.scrollTop = 0;
    menu.showPopover();
    trigger.setAttribute('aria-expanded', 'true');
    reposition();
    resize.observe(el.composerCard);
    window.addEventListener('resize', reposition);
    window.visualViewport?.addEventListener('resize', reposition);
    window.visualViewport?.addEventListener('scroll', reposition);
    const enabled = menu.querySelectorAll('button:enabled');
    const current = menu.querySelector('[aria-checked="true"]:enabled');
    const target = edge === 'end' ? enabled[enabled.length - 1] : edge === 'start' ? enabled[0] : current || enabled[0];
    target?.focus();
  }

  menu.onbeforetoggle = (e) => {
    if (e.newState !== 'closed') return;
    trigger.setAttribute('aria-expanded', 'false');
    resize.disconnect();
    window.removeEventListener('resize', reposition);
    window.visualViewport?.removeEventListener('resize', reposition);
    window.visualViewport?.removeEventListener('scroll', reposition);
  };
  function close() {
    menu.hidePopover();
    trigger.focus({ preventScroll: true });
  }
  trigger.onclick = (e) => {
    e.preventDefault();
    if (menu.matches(':popover-open')) close();
    else open();
  };
  trigger.onkeydown = (e) => {
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    e.preventDefault();
    open(e.key === 'ArrowUp' ? 'end' : 'start');
  };
  menu.onclick = (e) => {
    const item = e.target.closest('button:enabled');
    if (!item) return;
    close();
    if (item.getAttribute('aria-checked') !== 'true') select(item.value);
  };
  menu.onkeydown = (e) => {
    e.stopPropagation();
    if (e.key === 'Tab' || e.key === 'Escape') {
      if (e.key === 'Escape') e.preventDefault();
      close();
      return;
    }
    navigate(e);
  };
}

export function initPickers(applyStats) {
  async function update(key, value) {
    const previous = state.stats;
    if (!value || state.switching || state.runState.running) return;
    for (const trigger of [el.modelSelect, el.thinkingSelect]) trigger.setAttribute('aria-busy', 'true');
    try {
      const { stats } = await apiPost('/api/config', { [key]: value });
      if (state.sid !== previous.sessionId) return;
      // A newer SSE snapshot takes precedence over the HTTP response.
      if (state.stats === previous && stats) applyStats(stats);
      showToast((key === 'model' ? 'Model: ' : 'Thinking: ') + value);
    } catch (err) {
      if (state.sid === previous.sessionId) showToast(err.message);
    } finally {
      for (const trigger of [el.modelSelect, el.thinkingSelect]) trigger.removeAttribute('aria-busy');
    }
  }

  bindMenu(el.modelSelect, modelMenu, modelChoices, (id) => {
    if (id) return update('model', id);
    openModal({
      title: 'Custom Gemini model',
      body: 'Enter a Gemini or fine-tuned model ID.',
      input: { value: state.stats.model, placeholder: 'gemini-...', label: 'Model ID' },
      buttons: [
        { label: 'Cancel' },
        { label: 'Switch model', variant: 'primary', onClick: (val) => update('model', val.trim()) },
      ],
    });
  });
  bindMenu(el.thinkingSelect, thinkingMenu, thinkingChoices, (level) => update('thinking', level));
}
