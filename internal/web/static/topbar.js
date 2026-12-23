// The open session: where it runs, what it is called, and what to copy from it.
import { el, state, copyText, repoName, sessionName, showToast } from './state.js';
import { post } from './api.js';
import { openFind } from './find.js';
import { bindMenu } from './menu.js';
import { syncPickers } from './pickers.js';
import { syncTitle } from './status.js';
import { toggleExpanded, toggleThinking } from './transcript.js';

export function applyStats(stats) {
  if (!stats) return;
  state.stats = stats;
  el.tbRepo.textContent = repoName(stats.cwd);
  el.chooseCwd.title = `${stats.cwd}\nStart a session in another folder`;
  syncCrumbs();
  syncPickers();
}

// The session list knows first prompts and parents that the stats only refer to.
export function syncCrumbs() {
  const { stats, sessions } = state;
  if (!stats) return;
  const listed = (id) => sessions.find((s) => s.id === id) || {};
  const name = stats.title || sessionName(listed(stats.sessionId)) ||
    (stats.ephemeral ? 'Not saved' : stats.entryCount ? '#' + stats.sessionId : 'New session');
  el.tbSess.textContent = el.tbSess.title = name;
  // A branch usually starts with its parent's prompt, so both have the same name.
  el.tbParent.hidden = !stats.parentId;
  el.tbParent.title = ['Open the session this one branched from', sessionName(listed(stats.parentId))].filter(Boolean).join('\n');
  syncTitle();
}

export function initTopbar(openShortcuts) {
  el.tbParent.addEventListener('click', () => {
    post('/api/activate', { action: 'open', ref: state.stats.parentId }).catch((err) => showToast(err.message));
  });
  const run = { btnFind: openFind, btnThink: toggleThinking, btnExpand: toggleExpanded, keys: openShortcuts };
  bindMenu(el.moreMenu, {
    before() {
      el.btnFind.disabled = !state.total;
      for (const item of el.moreMenu.querySelectorAll('[data-fact]')) item.disabled = !state.stats?.[item.dataset.fact];
    },
    select: (item) => (item.dataset.fact ? copyText(state.stats[item.dataset.fact]) : run[item.id]()),
  });
}
