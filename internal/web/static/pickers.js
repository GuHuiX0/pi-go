// Model, thinking effort and context: the settings of the next run.
import { el, state, fmtTokens, showToast } from './state.js';
import { post } from './api.js';
import { submit } from './composer.js';
import { bindMenu, bindPopover, closePopover, menuItem } from './menu.js';
import { openModal } from './modal.js';
import { applyStats } from './topbar.js';

const levelName = (level) => (level ? level[0].toUpperCase() + level.slice(1) : 'Default');
const modelName = (id) => state.models.find((m) => m.id === id)?.description || id || 'Model';

let synced = '';

export function syncPickers() {
  const { stats, models, thinkingLevels } = state;
  const locked = !stats || !state.connected || state.switching || state.runState.running;
  const fixed = stats?.thinkingStyle === 'none';
  el.modelSelect.disabled = locked;
  el.thinkingSelect.disabled = locked || fixed || !thinkingLevels.length;
  // An open list goes stale when a command or another tab changes the setting.
  const key = [locked, stats?.sessionId, stats?.model, stats?.thinkingLevel, models.length].join();
  if (key !== synced) for (const menu of [el.modelMenu, el.thinkingMenu]) closePopover(menu);
  synced = key;
  if (!stats) return;

  el.modelSelect.querySelector('.picker-value').textContent = modelName(stats.model);
  el.modelSelect.title = stats.model || '';
  el.thinkingSelect.querySelector('.picker-value').textContent = fixed ? 'Not available' : levelName(stats.thinkingLevel);
  el.thinkingSelect.title = fixed ? 'This model does not think' : 'Thinking effort';
  syncUsage(stats);
  el.btnCompact.disabled = locked || !stats.entryCount;
}

// Small nonzero contexts stay visible, and 100% means the window is full.
function percent(value) {
  if (value > 0 && value < 1) return '<1%';
  return value > 99 && value < 100 ? '>99%' : Math.round(value) + '%';
}

function syncUsage({ contextTokens, contextWindow, totalUsage }) {
  const used = Math.max(0, contextTokens || 0);
  el.ctxChip.hidden = !(contextWindow > 0 && used);
  const share = contextWindow > 0 ? Math.min(100, 100 * used / contextWindow) : 0;
  const label = percent(share);
  const count = `${used.toLocaleString('en-US')} of ${(contextWindow || 0).toLocaleString('en-US')} tokens`;
  el.ctxChip.lastElementChild.textContent = label;
  el.ctxChip.dataset.level = el.ctxMeter.dataset.level = share >= 80 ? 'high' : '';
  el.ctxMeter.ariaValueNow = String(Math.round(share * 10) / 10);
  el.ctxMeter.ariaValueText = `${label} used, ${count}`;
  el.ctxShare.textContent = label;
  el.ctxFill.style.width = share + '%';
  el.ctxCount.textContent = count;
  for (const cell of el.usage.querySelectorAll('[data-tokens]')) {
    cell.textContent = (totalUsage?.[cell.dataset.tokens] || 0).toLocaleString('en-US');
  }
}

async function configure(key, value) {
  const { stats } = state;
  if (!value || state.switching || state.runState.running) return;
  try {
    const next = await post('/api/config', { [key]: value });
    // Newer stats from the event stream win over this response.
    if (state.stats === stats) applyStats(next.stats);
  } catch (err) {
    if (state.sid === stats.sessionId) showToast(err.message);
  }
}

function note(item, text) {
  const hint = document.createElement('span');
  hint.className = 'hint';
  hint.textContent = text;
  item.append(hint);
}

function customModel() {
  openModal({
    title: 'Custom model',
    input: { label: 'Gemini or fine-tuned model ID', value: state.stats.model },
    buttons: [
      { label: 'Cancel' },
      { label: 'Use model', variant: 'primary', onClick: (id) => configure('model', id) },
    ],
  });
}

export function initPickers() {
  bindMenu(el.modelMenu, {
    before() {
      const { stats, models } = state;
      const known = models.some((m) => m.id === stats.model);
      // Mention the context window only when it tells models apart.
      const vary = new Set(models.map((m) => m.contextWindow)).size > 1;
      el.modelMenu.firstElementChild.replaceChildren(...[...models, ...(known ? [] : [{ id: stats.model }])].map((m) => {
        const item = menuItem(m.description || m.id, m.id, m.id === stats.model);
        item.title = m.id;
        if (vary && m.contextWindow) note(item, fmtTokens(m.contextWindow));
        return item;
      }));
    },
    select: (item) => (item.value ? configure('model', item.value) : customModel()),
  });
  bindMenu(el.thinkingMenu, {
    before() {
      const { stats, thinkingLevels } = state;
      el.thinkingMenu.firstElementChild.replaceChildren(...thinkingLevels.map((level) => {
        const item = menuItem(levelName(level), level, level === stats.thinkingLevel);
        item.disabled = level === 'off' && stats.allowDisable === false;
        if (item.disabled) note(item, 'Not available');
        else if (level === 'minimal' && stats.thinkingStyle === 'level' && !stats.allowDisable) note(item, 'Uses Low');
        return item;
      }));
    },
    select: (item) => configure('thinking', item.value),
  });
  // Reading the numbers is the common case. Compacting takes a deliberate step.
  const close = bindPopover(el.usage, { opened: () => el.usage.focus() });
  el.btnCompact.addEventListener('click', () => {
    close();
    submit('/compact');
  });
}
