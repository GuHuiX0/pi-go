// Sessions sidebar, collapse state, rename/pin/delete management, and cross-session search.

import {
  el,
  state,
  ICON_PIN,
  ICON_EDIT,
  ICON_TRASH,
  apiMethod,
  apiPost,
  scoped,
  isSidebarCollapsed,
  repoName,
  showToast,
  fmtElapsed,
} from './state.js';
import { escHtml } from './markdown.js';
import { menuKeys } from './pickers.js';
import { discardDraft, draftPreview } from './composer.js';
import { openModal } from './modal.js';
import { focusEntryById } from './find.js';

const drawer = window.matchMedia('(max-width: 1199px)');

function applySidebarPreference() {
  let collapsed = window.innerWidth < 860;
  try {
    const saved = localStorage.getItem('pi-go-sb');
    if (saved !== null) collapsed = saved === '1';
  } catch (_) {}
  setSidebarCollapsed(drawer.matches || collapsed, false);
}

export function setSidebarCollapsed(collapsed, user = true) {
  const hadFocus = el.sidebar.contains(document.activeElement);
  el.sidebar.classList.toggle('collapsed', collapsed);
  el.sidebar.inert = collapsed;
  document.querySelector('.main').inert = drawer.matches && !collapsed;
  el.btnOpenSb.classList.toggle('is-hidden', !collapsed);
  el.btnOpenSb.setAttribute('aria-expanded', String(!collapsed));
  if (user && !drawer.matches) {
    try { localStorage.setItem('pi-go-sb', collapsed ? '1' : '0'); } catch (_) {}
  }
  if (collapsed && hadFocus) {
    const rail = document.getElementById('railOpen');
    (rail.getClientRects().length ? rail : el.btnOpenSb).focus();
  }
  if (!collapsed && user) (drawer.matches ? el.btnCollapseSb : el.sbSearch).focus();
  syncJobTimer();
  if (!collapsed && state.stats && (!state.sessionsLoaded || state.sessionsDirty)) {
    return maybeLoadSessions();
  }
}

export function closeSidebarDrawer() {
  if (drawer.matches && !isSidebarCollapsed()) setSidebarCollapsed(true);
}

let activating = false;

async function openSession(id, entryId = '') {
  if (activating || state.switching) return;
  if (id === state.sid) {
    closeSidebarDrawer();
    if (entryId) { el.consoleTab.click(); focusEntryById(entryId); }
    return;
  }
  activating = true;
  try {
    await apiPost('/api/activate', { action: 'open', ref: id });
    if (state.sid === id) state.pendingFocusEntryId = entryId;
  } catch (err) {
    showToast(err.message);
  } finally {
    activating = false;
  }
}

export function initSidebar() {
  applySidebarPreference();
  drawer.addEventListener('change', applySidebarPreference);
  document.getElementById('sbBackdrop').addEventListener('click', closeSidebarDrawer);
  document.addEventListener('visibilitychange', syncJobTimer);
  el.btnCollapseSb.addEventListener('click', () => setSidebarCollapsed(true));
  el.btnOpenSb.addEventListener('click', () => setSidebarCollapsed(false));

  document.addEventListener('keydown', async (e) => {
    if (e.defaultPrevented || e.isComposing || e.keyCode === 229 || document.querySelector('dialog[open]')) return;
    if (e.key === 'Escape' && document.querySelector(':popover-open')) return;
    if (e.key === 'Escape' && !isSidebarCollapsed() && (drawer.matches || el.sidebar.contains(e.target))) {
      e.preventDefault();
      if (el.sbSearch.value) el.sbSearchClear.click();
      else if (drawer.matches) closeSidebarDrawer();
      else el.composer.focus();
      return;
    }
    if (!e.altKey || !['ArrowDown', 'ArrowUp'].includes(e.key) || e.target.tagName === 'SELECT') return;
    e.preventDefault();
    if (isSidebarCollapsed()) await setSidebarCollapsed(false);
    const list = e.shiftKey
      ? state.sessions.filter((s) => s.id === state.sid || ['Needs input', 'Failed'].includes(s.status))
      : state.sessions;
    if (!list.length) return;
    const index = list.findIndex((s) => s.id === state.sid);
    const next = e.key === 'ArrowDown' ? index + 1 : (index <= 0 ? list.length - 1 : index - 1);
    openSession(list[next % list.length].id);
  });

  initSessionMenu();
  el.sessionsList.addEventListener('click', onSessionClick);
  el.sbSearch.addEventListener('input', triggerSidebarSearch);
  el.sbSearchClear.addEventListener('click', () => {
    clearSidebarSearch();
    renderSidebarList();
    el.sbSearch.focus();
  });
  el.sidebar.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229 || e.altKey || e.ctrlKey || e.metaKey) return;
    if (e.target === el.sbSearch && e.key === 'Enter') {
      e.preventDefault();
      el.sessionsList.querySelector('button')?.click();
      return;
    }
    if (!['ArrowDown', 'ArrowUp'].includes(e.key)) return;
    if (e.target !== el.sbSearch && !el.sessionsList.contains(e.target)) return;
    e.preventDefault();
    const buttons = el.sessionsList.querySelectorAll('.sess-title, .search-group-head, .search-snippet');
    const current = e.target.closest('.sess-row')?.querySelector('.sess-title') || e.target;
    const index = Array.prototype.indexOf.call(buttons, current);
    const delta = e.key === 'ArrowDown' ? 1 : -1;
    (buttons[index + delta] || el.sbSearch).focus();
  });
}

function startInlineRename(row, sessionItem) {
  const titleEl = row.querySelector('.sess-title');
  if (!titleEl) return;
  const input = document.createElement('input');
  input.type = 'text';
  input.setAttribute('aria-label', 'Session title');
  input.className = 'sess-rename-input';
  input.value = sessionItem.title || '';
  input.placeholder = sessionItem.preview || 'Session title...';
  titleEl.replaceWith(input);
  input.focus();
  input.select();

  let finished = false;
  const commit = async (save) => {
    if (finished) return;
    finished = true;
    const focused = document.activeElement === input;
    input.replaceWith(titleEl);
    if (focused) titleEl.focus();
    const nextTitle = input.value.trim();
    if (save && nextTitle !== (sessionItem.title || '')) {
      try {
        await apiMethod('PATCH', '/api/sessions/' + encodeURIComponent(sessionItem.id), { title: nextTitle });
        showToast(nextTitle ? 'Session renamed.' : 'Custom title cleared.');
      } catch (err) {
        showToast(err.message);
      }
    }
    renderSidebarList();
  };
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.isComposing || e.keyCode === 229) return;
    if (e.key === 'Enter') { e.preventDefault(); commit(true); }
    else if (e.key === 'Escape') { e.preventDefault(); commit(false); }
  });
  input.addEventListener('blur', () => commit(true));
}

function confirmDeleteSession(s) {
  const label = s.title || s.preview || s.id;
  openModal({
    title: 'Delete session?',
    body: `Permanently delete "${label}" (#${s.id})?${s.current ? ' This is the current session.' : ''}`,
    buttons: [
      { label: 'Cancel' },
      {
        label: 'Delete',
        variant: 'danger',
        onClick: async () => {
          try {
            await apiMethod('DELETE', '/api/sessions/' + encodeURIComponent(s.id));
            discardDraft(s.id);
          } catch (err) {
            showToast(err.message);
          }
        },
      },
    ],
  });
}

// One native popover shared by all session rows, including paged results.
function initSessionMenu() {
  const menu = document.createElement('div');
  menu.id = 'rowMenu';
  menu.className = 'menu';
  menu.popover = 'auto';
  menu.setAttribute('role', 'menu');
  menu.setAttribute('aria-label', 'Session');
  menu.innerHTML = `
    <button type="button" role="menuitem" tabindex="-1" data-action="pin">${ICON_PIN}<span></span></button>
    <button type="button" role="menuitem" tabindex="-1" data-action="rename">${ICON_EDIT}Rename</button>
    <button type="button" role="menuitem" tabindex="-1" data-action="delete">${ICON_TRASH}Delete</button>`;
  el.sidebar.append(menu);
  const navigate = menuKeys(menu);
  menu.onkeydown = (e) => {
    if (e.key === 'Tab') menu.hidePopover();
    else navigate(e);
  };
  menu.ontoggle = (e) => {
    if (e.newState === 'open') [...menu.children].find((b) => !b.hidden)?.focus({ preventScroll: true });
  };
  let target, trigger;
  // Safari does not focus buttons on pointer activation.
  el.sessionsList.addEventListener('click', (e) => { trigger = e.target.closest('.sess-more'); });
  menu.onbeforetoggle = (e) => {
    if (e.newState !== 'open') return;
    const button = e.source || trigger || document.activeElement;
    target = rendered.get(button.closest('[data-session]')?.dataset.session);
    if (!target) { e.preventDefault(); return; }
    const { session } = target;
    menu.querySelector('span').textContent = session.pinned ? 'Unpin' : 'Pin';
    for (const b of menu.querySelectorAll('button:not([data-action="delete"])')) {
      b.hidden = session.ephemeral || !session.path;
    }
    const rect = button.getBoundingClientRect();
    menu.style.left = Math.round(Math.max(8, rect.right - 168)) + 'px';
    const above = rect.bottom + 156 > innerHeight;
    menu.style.top = above ? 'auto' : Math.round(rect.bottom + 4) + 'px';
    menu.style.bottom = above ? Math.round(innerHeight - rect.top + 4) + 'px' : 'auto';
  };
  menu.onclick = async (e) => {
    const btn = e.target.closest('button');
    if (!btn || state.switching) return;
    menu.hidePopover();
    const rec = rendered.get(target.session.id);
    if (!rec) return;
    const { row, session } = rec;
    row.querySelector('.sess-more')?.focus();
    switch (btn.dataset.action) {
      case 'rename': return startInlineRename(row, session);
      case 'delete': return confirmDeleteSession(session);
      case 'pin':
        try {
          await apiMethod('PATCH', '/api/sessions/' + encodeURIComponent(session.id), { pinned: !session.pinned });
        } catch (err) { showToast(err.message); }
    }
  };
  el.sessionsList.addEventListener('scroll', () => {
    if (menu.matches(':popover-open')) menu.hidePopover();
  });
}

function onSessionClick(e) {
  const row = e.target.closest('[data-session]');
  if (!row || e.target.closest('input, .sess-more') || state.switching) return;
  openSession(row.dataset.session, e.target.closest('button')?.dataset.entry);
}

function renderSessionRow(s) {
  const row = document.createElement('div');
  row.className = 'sess-row' + (s.current ? ' current' : '');
  row.innerHTML = `<div class="sess-head">
    ${s.pinned ? '<span class="sess-glyph pin" title="Pinned">★</span>' : ''}
    ${s.parentId ? `<span class="sess-glyph" title="Branched from #${escHtml(s.parentId)}">↳</span>` : ''}
    <button type="button" class="sess-title" aria-current="${!!s.current}"
      aria-label="${escHtml([s.title || s.preview || s.id, s.status].filter(Boolean).join(', '))}">${escHtml(s.title || s.preview || 'New session')}</button>
    <button type="button" class="icon-btn sess-more" data-action="more" popovertarget="rowMenu"
      aria-label="Actions for ${escHtml(s.title || s.preview || s.id)}">
      <svg viewBox="0 0 24 24"><circle cx="5" cy="12" r="1"/><circle cx="12" cy="12" r="1"/><circle cx="19" cy="12" r="1"/></svg>
    </button>
  </div>`;
  if (s.cwd && s.cwd !== state.stats?.cwd) {
    const workspace = document.createElement('span');
    workspace.className = 'sess-workspace';
    workspace.textContent = repoName(s.cwd);
    row.append(workspace);
  }

  const tipLines = [s.title || s.preview || 'New session', '#' + s.id];
  if (s.model) tipLines.push(`Model: ${s.model}`);
  if (s.createdAt) tipLines.push(`Created: ${s.createdAt}`);
  if (s.updatedAt) tipLines.push(`Updated: ${s.updatedAt}`);
  if (s.cwd) tipLines.push(s.cwd);
  if (s.path) tipLines.push(s.path);
  row.title = tipLines.join('\n');

  if (s.status) {
    const job = document.createElement('div');
    job.className = 'job-status';
    job.dataset.status = s.status;
    job.dataset.since = String(s.startedAtMs || 0);
    if (s.runLabel) job.dataset.label = s.runLabel;
    updateStatus(job);
    row.append(job);
  }
  return row;
}

function renderSearchGroup(s, hit) {
  const grp = document.createElement('div');
  grp.className = 'search-group';
  grp.innerHTML = `<button type="button" class="search-group-head" aria-current="${!!s.current}">
    <span class="search-group-title">${s.pinned ? '★ ' : ''}${escHtml(s.title || s.preview || s.id)}</span>
    <span class="sess-glyph">${escHtml(hit.hitCount)}</span>
  </button>`;
  for (const m of hit.matches || []) {
    if (m.role === 'title') continue;
    const snip = document.createElement('button');
    snip.type = 'button';
    snip.className = 'search-snippet';
    snip.dataset.entry = m.entryId || '';
    snip.innerHTML = `<span class="search-role">${escHtml(m.role || 'msg')}</span>${escHtml(m.text)}`;
    grp.appendChild(snip);
  }
  return grp;
}

// Start with a few screens of rows. Extend the list near the edge, retaining
// unchanged buttons (and their focus) across job updates and filter changes.
const pageSize = 48;
let limit = pageSize;
let rendered = new Map();
const moreRows = new IntersectionObserver(([entry]) => {
  if (entry.isIntersecting && entry.target === el.sessionsList.lastElementChild) {
    limit += pageSize;
    renderSidebarList();
  }
}, { root: el.sessionsList, rootMargin: '320px' });

function sameSession(a, b) {
  if (a === b) return true;
  const keys = Object.keys(a);
  return keys.length === Object.keys(b).length && keys.every((k) => a[k] === b[k]);
}

const groupNames = ['Running', 'Needs attention', 'Pinned', 'Recent'];
function sessionGroup(s) {
  if (s.status === 'Running') return groupNames[0];
  if (['Failed', 'Needs input'].includes(s.status)) return groupNames[1];
  return groupNames[s.pinned ? 2 : 3];
}

function renderSidebarList() {
  if (el.sessionsList.querySelector('.sess-rename-input')) return;
  moreRows.disconnect();
  const q = el.sbSearch.value.trim().toLowerCase();
  // Full-text search can find sessions saved by a second pi instance
  // after our list was fetched. Keep local-only drafts and model matches too.
  const hits = new Map();
  for (const hit of state.sbSearchResults || []) {
    if (!hit.session.empty) hits.set(hit.session.id, hit);
  }
  const list = !q ? state.sessions : state.sessions.filter((s) =>
    hits.has(s.id) || [s.title, s.preview, s.model, s.id].some((v) => v?.toLowerCase().includes(q))
  );
  if (hits.size) {
    const found = new Set(list.map((s) => s.id));
    for (const [id, hit] of hits) {
      if (!found.has(id)) list.push({ ...hit.session, current: id === state.sid });
    }
  }
  document.getElementById('sessionCount').textContent = list.length || '';
  const visible = list.slice(0, limit);
  const active = list.find((s) => s.current);
  if (active && !visible.includes(active)) visible.unshift(active);

  const next = new Map();
  const focused = document.activeElement;
  const focusId = focused.closest('[data-session]')?.dataset.session;
  for (const session of visible) {
    const { id } = session;
    const prev = rendered.get(id);
    const hit = hits.get(id);
    if (prev && prev.hit === hit && prev.cwd === state.stats?.cwd && sameSession(session, prev.session)) {
      next.set(id, prev);
    } else {
      const row = hit ? renderSearchGroup(session, hit) : renderSessionRow(session);
      row.dataset.session = id;
      next.set(id, { row, session, hit, cwd: state.stats?.cwd });
    }
  }
  for (const [id, rec] of rendered) {
    if (rec !== next.get(id)) rec.row.remove();
  }
  if (!rendered.size) el.sessionsList.replaceChildren();
  let cursor = el.sessionsList.firstElementChild;
  let lastGroup;
  for (const { row, session } of next.values()) {
    const group = q ? '' : sessionGroup(session);
    if (group && group !== lastGroup) row.dataset.group = group;
    else delete row.dataset.group;
    lastGroup = group;
    if (row === cursor) cursor = cursor.nextElementSibling;
    else el.sessionsList.insertBefore(row, cursor);
  }
  rendered = next;
  if (focusId && document.activeElement !== focused) {
    // Reveal the row menu trigger before restoring its focus.
    const row = next.get(focusId)?.row;
    (row?.querySelector('button') || el.sbSearch).focus({ preventScroll: true });
    const action = focused.dataset.action;
    if (action) row?.querySelector(`[data-action="${action}"]`)?.focus({ preventScroll: true });
  }
  if (!list.length) {
    const waiting = state.sbSearchAbort || state.sbSearchTimer;
    const empty = q ? (waiting ? 'Searching…' : 'No matching sessions')
      : (state.stats?.ephemeral ? 'Ephemeral (--no-session)' : 'No saved sessions');
    el.sessionsList.innerHTML = `<div class="sb-empty" role="status">${empty}</div>`;
  } else if (list.length > limit) {
    moreRows.observe(el.sessionsList.lastElementChild);
  }
  syncJobTimer();
}

function clearSidebarSearch() {
  el.sbSearch.value = '';
  resetResults();
}

function resetResults() {
  clearTimeout(state.sbSearchTimer);
  state.sbSearchTimer = null;
  state.sbSearchAbort?.abort();
  state.sbSearchAbort = null;
  el.sbSearchClear.classList.toggle('is-hidden', !el.sbSearch.value);
  state.sbSearchResults = null;
  limit = pageSize;
  el.sessionsList.scrollTop = 0;
}

function triggerSidebarSearch() {
  resetResults();
  const q = el.sbSearch.value.trim();
  if (q.length >= 2 && !state.stats?.ephemeral) {
    state.sbSearchTimer = setTimeout(async () => {
      state.sbSearchTimer = null;
      const ctrl = new AbortController();
      state.sbSearchAbort = ctrl;
      try {
        const res = await fetch(scoped('/api/sessions/search?q=' + encodeURIComponent(q) + '&limit=30'), {
          credentials: 'same-origin',
          signal: ctrl.signal,
        });
        if (!res.ok) throw new Error();
        const data = await res.json();
        if (!ctrl.signal.aborted) state.sbSearchResults = data.results || [];
      } catch (_) {
        if (!ctrl.signal.aborted) showToast('Full-text search unavailable. Showing local matches.');
      } finally {
        if (!ctrl.signal.aborted) {
          state.sbSearchAbort = null;
          renderSidebarList();
        }
      }
    }, 220);
  }
  renderSidebarList();
}

function updateStatus(node) {
  const { status, since, label } = node.dataset;
  if (status === 'Running') {
    const elapsed = fmtElapsed(Number(since) > 0 ? Date.now() - Number(since) : 0);
    node.textContent = `${label || 'Running'} · ${elapsed}`;
  } else {
    node.textContent = status;
  }
}

let jobTimer;
function syncJobTimer() {
  clearInterval(jobTimer);
  if (document.hidden || isSidebarCollapsed()) return;
  const running = el.sessionsList.querySelectorAll('.job-status[data-status="Running"]');
  if (!running.length) return;
  running.forEach(updateStatus);
  jobTimer = setInterval(() => running.forEach(updateStatus), 1000);
}

// A single action can emit jobs, sessions_changed and run_state together.
// Merge these notifications while retaining changes arriving during the fetch.
let refresh;
export function switchSidebarSession(previous) {
  clearSidebarSearch();
  refresh?.controller.abort();
  refresh = null;

  // The new snapshot already owns the transcript. Don't leave the old session
  // selected while waiting for its replacement list, or rebuild all rows twice.
  for (const s of state.sessions) s.current = s.id === state.sid;
  for (const id of [previous, state.sid]) {
    const row = rendered.get(id)?.row;
    const selected = id === state.sid;
    row?.classList.toggle('current', selected);
    row?.querySelector('[aria-current]')?.setAttribute('aria-current', String(selected));
  }
}

export function maybeLoadSessions() {
  state.sessionsDirty = true;
  if (isSidebarCollapsed() || state.switching) return;
  if (!refresh) {
    const controller = new AbortController();
    const promise = new Promise(requestAnimationFrame).then(() => loadSessions(controller.signal));
    refresh = { controller, promise };
  }
  return refresh.promise;
}

async function loadSessions(signal) {
  if (signal.aborted) return;
  if (isSidebarCollapsed() || state.switching) {
    refresh = null;
    return;
  }
  state.sessionsDirty = false;
  const sid = state.sid;
  try {
    const [sessionsRes, jobsRes] = await Promise.all([
      state.stats?.ephemeral ? {} : apiMethod('GET', '/api/sessions', undefined, signal),
      apiMethod('GET', '/api/jobs', undefined, signal),
    ]);
    if (signal.aborted || sid !== state.sid) return;
    if (isSidebarCollapsed()) {
      state.sessionsDirty = true;
      return;
    }

    const rows = new Map();
    for (const s of sessionsRes.sessions || []) {
      s.current = s.id === sid;
      rows.set(s.id, s);
    }
    // The hub enumerates workers in Go map order. Sort just those workers so
    // job-only rows stay put, preserving the saved list's pin and date order.
    jobsRes.sort((a, b) => a.id.localeCompare(b.id));
    for (const j of jobsRes) {
      const old = rows.get(j.id);
      const draft = j.id !== sid && draftPreview(j.id);
      // The saved list is scoped to this folder (or a shared --session-dir).
      // A resident worker alone must not bring back an unrelated idle chat.
      if (!old && j.cwd && j.cwd !== state.stats.cwd && !j.ephemeral && !draft &&
          !['Running', 'Needs input', 'Failed'].includes(j.status)) continue;
      rows.set(j.id, {
        ...old,
        ...j,
        title: old?.title || j.title,
        empty: j.empty && !draft,
        preview: j.empty && draft ? 'Draft · ' + draft : old?.preview || j.preview,
        current: j.id === sid,
      });
    }
    state.sessions = [...rows.values()].filter((s) => !s.empty).sort(
      (a, b) => groupNames.indexOf(sessionGroup(a)) - groupNames.indexOf(sessionGroup(b))
    );
    const current = rows.get(sid);
    if (!state.stats?.title && current?.preview && !current.empty) {
      el.tbSess.textContent = current.preview;
      el.tbSess.hidden = false;
    }
    state.sessionsLoaded = true;
    state.onSessions?.();
    renderSidebarList();
  } catch (_) {
    if (!signal.aborted && sid === state.sid) {
      state.sessionsLoaded = false;
      showToast('Could not refresh sessions.');
    }
  } finally {
    if (!signal.aborted) {
      refresh = null;
      if (state.sessionsDirty) return maybeLoadSessions();
    }
  }
}
