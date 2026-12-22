// Conversation history uses entry IDs across the whole session. The event
// timeline has a separate, windowed set of transient display IDs.
import { apiMethod, apiPost, el, state, showToast } from './state.js';
import { openModal } from './modal.js';

const panel = document.getElementById('historyPanel');
const list = document.getElementById('historyList');
const status = document.getElementById('historyStatus');
const roles = { root: 'Start', user: 'You', assistant: 'Model', result: 'Tools',
  bash: 'Shell', compaction: 'Summary', config: 'Settings' };
let request;
let switching = false;

function select(node, leafId, sid) {
  if (state.switching || state.sid !== sid || switching) return;
  if (node.id === leafId) { el.consoleTab.click(); return; }
  if (state.runState.running) { showToast('Stop the active run before switching paths.'); return; }
  openModal({
    title: 'Continue from here?',
    body: 'Your current path will stay in History. Resume at “' + (node.label || roles[node.kind]) + '”?',
    warn: 'File edits and shell actions stay in effect.',
    buttons: [
      { label: 'Cancel' },
      { label: 'Continue here', variant: 'primary', onClick: async () => {
        if (state.switching || state.sid !== sid || switching) return;
        switching = true;
        try {
          await apiPost('/api/turns/select', { entryId: node.id, fromId: leafId });
          if (state.sid === sid) el.consoleTab.click();
        } catch (err) {
          if (state.sid === sid) { showToast(err.message); refreshHistory(); }
        } finally {
          switching = false;
        }
      } },
    ],
  });
}

// Indent only at forks: long conversations stay readable on narrow screens.
// Walk iteratively so long linear logs cannot exhaust the JS call stack.
function render({ nodes, leafId }, sid, focusId) {
  const root = { id: '', kind: 'root', label: 'Start of conversation', children: [] };
  const byId = new Map([['', root]]);
  for (const node of nodes) {
    node.children = [];
    byId.set(node.id, node);
    byId.get(node.parentId).children.push(node);
  }
  for (let node = byId.get(leafId); node; node = byId.get(node.parentId)) node.active = true;

  const frag = document.createDocumentFragment();
  const stack = [{ node: root, parent: frag, depth: 0 }];
  let tips = 0, current, match;
  while (stack.length) {
    const { node, parent, depth, branch } = stack.pop();
    const row = document.createElement('button');
    row.type = 'button';
    row.className = 'history-row';
    row.dataset.entry = node.id;
    row.classList.toggle('on-path', !!node.active);
    row.tabIndex = -1;
    const role = document.createElement('strong');
    role.textContent = roles[node.kind] || 'Entry';
    const label = document.createElement('span');
    label.className = 'history-label';
    label.textContent = node.label || (node.kind === 'user' ? 'Attachment' : 'Message');
    const tag = document.createElement('small');
    if (node.id === leafId) {
      current = row;
      row.setAttribute('aria-current', 'true');
      tag.textContent = 'Current';
    } else if (node.pairedCall) {
      row.disabled = true;
      tag.textContent = 'Call';
    } else if (!node.children.length) {
      tag.textContent = 'Tip';
    }
    if (node.id === focusId) {
      if (node.pairedCall) focusId = node.children.find((child) => child.kind === 'result')?.id;
      else match = row;
    }
    if (!node.children.length && node !== root) tips++;
    row.title = node.pairedCall ? 'Select the tool results to keep the call and response together.' : label.textContent;
    if (branch) {
      const badge = document.createElement('small');
      badge.className = 'branch-number';
      badge.textContent = branch;
      row.append(badge);
    }
    row.append(role, label, tag);
    row.onclick = () => select(node, leafId, sid);
    parent.append(row);
    const split = node.children.length > 1;
    const children = node.children.map((child, i) => {
      let group = parent;
      if (split && depth < 8) {
        group = document.createElement('div');
        group.className = 'history-branch';
        if (i === node.children.length - 1) group.classList.add('last');
        parent.append(group);
      }
      return { node: child, parent: group, depth: depth + Number(split),
        branch: split ? (i + 1) + '/' + node.children.length : '' };
    });
    for (let i = children.length - 1; i >= 0; i--) stack.push(children[i]);
  }
  const focus = match || current;
  focus.tabIndex = 0;
  list.replaceChildren(frag);
  status.textContent = nodes.length ? tips + (tips === 1 ? ' path' : ' paths') + ' · Select a point to continue' : 'No saved messages yet';
  focus.scrollIntoView({ block: 'center' });
  if (match) match.focus({ preventScroll: true });
}

export function hideHistory() {
  request?.abort();
  panel.hidden = true;
}

export async function refreshHistory(focusId) {
  if (panel.hidden || state.switching) return;
  request?.abort();
  request = new AbortController();
  const { signal } = request;
  const sid = state.sid;
  if (panel.dataset.sid !== sid) {
    list.replaceChildren();
    status.textContent = 'Loading history…';
    panel.dataset.sid = sid;
  }
  try {
    const tree = await apiMethod('GET', '/api/turns/tree', undefined, signal);
    if (signal.aborted || sid !== state.sid) return;
    render(tree, sid, focusId);
  } catch (err) {
    if (signal.aborted || sid !== state.sid) return;
    list.replaceChildren();
    status.textContent = err.message;
  }
}

export function showHistory(focusId) {
  panel.hidden = false;
  refreshHistory(focusId);
}

document.getElementById('historyCurrent').onclick = () => {
  const row = list.querySelector('[aria-current="true"]');
  row?.focus();
  row?.scrollIntoView({ block: 'center' });
};
list.addEventListener('keydown', (e) => {
  if (!['ArrowUp', 'ArrowDown', 'Home', 'End'].includes(e.key)) return;
  const rows = [...list.querySelectorAll('button:enabled')];
  const index = rows.indexOf(e.target);
  const next = { ArrowUp: index - 1, ArrowDown: index + 1, Home: 0, End: rows.length - 1 }[e.key];
  e.preventDefault();
  rows[Math.max(0, Math.min(rows.length - 1, next))]?.focus();
});
