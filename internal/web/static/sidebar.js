// Sessions sidebar, collapse state, rename/pin/delete management, and cross-session search.

import {
  el,
  state,
  ICON_PIN,
  ICON_EDIT,
  ICON_TRASH,
  apiMethod,
  apiPost,
  isSidebarCollapsed,
  shortModel,
  showToast,
} from './state.js';
import { escHtml } from './markdown.js';
import { openModal } from './modal.js';
import { focusEntryById } from './find.js';

export function setSidebarCollapsed(collapsed) {
  el.sidebar.classList.toggle('collapsed', collapsed);
  el.btnOpenSb.classList.toggle('is-hidden', !collapsed);
  try { localStorage.setItem('pi-go-sb', collapsed ? '1' : '0'); } catch (_) {}
  if (!collapsed && (!state.sessionsLoaded || state.sessionsDirty)) {
    maybeLoadSessions();
  }
}

export function initSidebar() {
  let collapsed = window.innerWidth < 860;
  try {
    const saved = localStorage.getItem('pi-go-sb');
    if (saved === '1') collapsed = true;
    else if (saved === '0' && window.innerWidth >= 760) collapsed = false;
  } catch (_) {}
  el.sidebar.classList.toggle('collapsed', collapsed);
  el.btnOpenSb.classList.toggle('is-hidden', !collapsed);

  el.btnCollapseSb.addEventListener('click', () => setSidebarCollapsed(true));
  el.btnOpenSb.addEventListener('click', () => setSidebarCollapsed(false));

  el.sbSearch.addEventListener('input', triggerSidebarSearch);
  el.sbSearchClear.addEventListener('click', () => {
    el.sbSearch.value = '';
    triggerSidebarSearch();
    el.sbSearch.focus();
  });
}

function startInlineRename(row, sessionItem) {
  const titleEl = row.querySelector('.sess-title');
  if (!titleEl) return;
  const input = document.createElement('input');
  input.type = 'text';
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
    if (save) {
      try {
        await apiMethod('PATCH', '/api/sessions/' + encodeURIComponent(sessionItem.id), { title: input.value.trim() });
        showToast(input.value.trim() ? 'Session renamed.' : 'Custom title cleared.');
        return;
      } catch (err) {
        showToast(err.message);
      }
    }
    renderSidebarList();
  };
  input.addEventListener('click', (e) => e.stopPropagation());
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.key === 'Enter') { e.preventDefault(); commit(true); }
    else if (e.key === 'Escape') { e.preventDefault(); commit(false); }
  });
  input.addEventListener('blur', () => commit(true));
}

function confirmDeleteSession(s) {
  const label = s.title || s.preview || s.id;
  openModal({
    title: 'Delete session?',
    body: `Permanently delete "${label}" (#${s.id})?${s.current ? ' A fresh empty session will be started.' : ''}`,
    buttons: [
      { label: 'Cancel' },
      {
        label: 'Delete',
        variant: 'danger',
        onClick: async () => {
          try {
            await apiMethod('DELETE', '/api/sessions/' + encodeURIComponent(s.id));
          } catch (err) {
            showToast(err.message);
          }
        },
      },
    ],
  });
}

function renderSessionRow(s) {
  const row = document.createElement('div');
  row.className = 'sess-row' + (s.current ? ' current' : '');
  row.tabIndex = 0;

  const head = document.createElement('div');
  head.className = 'sess-head';
  if (s.pinned) {
    const g = document.createElement('span');
    g.className = 'sess-glyph pin';
    g.textContent = '★';
    g.title = 'Pinned';
    head.appendChild(g);
  }
  if (s.parentId) {
    const g = document.createElement('span');
    g.className = 'sess-glyph';
    g.textContent = '↳';
    g.title = `Branched from #${s.parentId}`;
    head.appendChild(g);
  }

  const title = document.createElement('div');
  title.className = 'sess-title';
  title.textContent = s.title || s.preview || 'New session';
  head.appendChild(title);

  const acts = document.createElement('div');
  acts.className = 'sess-actions';

  const btnPin = document.createElement('button');
  btnPin.type = 'button';
  btnPin.className = 'sess-act-btn' + (s.pinned ? ' pinned' : '');
  btnPin.title = s.pinned ? 'Unpin' : 'Pin';
  btnPin.innerHTML = ICON_PIN;
  btnPin.addEventListener('click', async (e) => {
    e.stopPropagation();
    try {
      await apiMethod('PATCH', '/api/sessions/' + encodeURIComponent(s.id), { pinned: !s.pinned });
    } catch (err) { showToast(err.message); }
  });

  const btnRen = document.createElement('button');
  btnRen.type = 'button';
  btnRen.className = 'sess-act-btn';
  btnRen.title = 'Rename';
  btnRen.innerHTML = ICON_EDIT;
  btnRen.addEventListener('click', (e) => {
    e.stopPropagation();
    startInlineRename(row, s);
  });

  const btnDel = document.createElement('button');
  btnDel.type = 'button';
  btnDel.className = 'sess-act-btn del';
  btnDel.title = 'Delete';
  btnDel.innerHTML = ICON_TRASH;
  btnDel.addEventListener('click', (e) => {
    e.stopPropagation();
    confirmDeleteSession(s);
  });

  acts.append(btnPin, btnRen, btnDel);
  head.appendChild(acts);

  const sub = document.createElement('div');
  sub.className = 'sess-sub';
  const count = s.messageCount ? `${s.messageCount}m` : `${Math.max(1, Math.round(s.fileSize / 1024))}K`;
  const dateShort = (s.updatedAt || '').slice(5);
  const modelTag = shortModel(s.model);
  const leftText = modelTag ? `${s.id} · ${modelTag}` : s.id;
  sub.innerHTML = `<span class="sess-sub-left">${escHtml(leftText)}</span><span class="sess-sub-right">${escHtml(dateShort)} · ${count}</span>`;

  const tipLines = [s.title || s.preview || s.id];
  if (s.model) tipLines.push(`Model: ${s.model}`);
  if (s.createdAt) tipLines.push(`Created: ${s.createdAt}`);
  if (s.updatedAt) tipLines.push(`Updated: ${s.updatedAt}`);
  if (s.path) tipLines.push(s.path);
  row.title = tipLines.join('\n');

  row.append(head, sub);
  row.addEventListener('click', async () => {
    if (s.current) return;
    try {
      await apiPost('/api/sessions/switch', { ref: s.id });
      if (window.innerWidth < 760) setSidebarCollapsed(true);
    } catch (err) {
      showToast(err.message);
    }
  });
  return row;
}

export function renderSidebarList() {
  if (state.stats?.ephemeral) {
    el.sessionsList.innerHTML = '<div class="sb-empty">Ephemeral (--no-session)</div>';
    return;
  }

  const q = state.sbQuery.trim().toLowerCase();
  if (q && state.sbSearchResults !== null) {
    if (!state.sbSearchResults.length) {
      el.sessionsList.innerHTML = '<div class="sb-empty">No matching sessions</div>';
      return;
    }
    const frag = document.createDocumentFragment();
    for (const hit of state.sbSearchResults) {
      const s = hit.session;
      const grp = document.createElement('div');
      grp.className = 'search-group';
      const head = document.createElement('div');
      head.className = 'search-group-head';
      head.innerHTML =
        `<span class="search-group-title">${s.pinned ? '★ ' : ''}${escHtml(s.title || s.preview || s.id)}</span>` +
        `<span class="sess-glyph">${hit.hitCount}</span>`;
      head.addEventListener('click', async () => {
        if (!s.current) {
          try { await apiPost('/api/sessions/switch', { ref: s.id }); }
          catch (err) { showToast(err.message); }
        }
        if (window.innerWidth < 760) setSidebarCollapsed(true);
      });
      grp.appendChild(head);

      for (const m of hit.matches || []) {
        const snip = document.createElement('button');
        snip.type = 'button';
        snip.className = 'search-snippet';
        snip.innerHTML = `<span class="search-role">${escHtml(m.role || 'msg')}</span>${escHtml(m.text)}`;
        snip.addEventListener('click', async () => {
          if (s.current) {
            if (m.entryId) focusEntryById(m.entryId);
          } else {
            state.pendingFocusEntryId = m.entryId || '';
            try { await apiPost('/api/sessions/switch', { ref: s.id }); }
            catch (err) { state.pendingFocusEntryId = ''; showToast(err.message); }
          }
          if (window.innerWidth < 760) setSidebarCollapsed(true);
        });
        grp.appendChild(snip);
      }
      frag.appendChild(grp);
    }
    el.sessionsList.innerHTML = '';
    el.sessionsList.appendChild(frag);
    return;
  }

  let list = state.sessions;
  if (q) {
    list = list.filter((s) =>
      (s.title || '').toLowerCase().includes(q) ||
      (s.preview || '').toLowerCase().includes(q) ||
      (s.model || '').toLowerCase().includes(q) ||
      (s.id || '').toLowerCase().includes(q)
    );
  }
  if (!list.length) {
    el.sessionsList.innerHTML = `<div class="sb-empty">${q ? 'Searching...' : 'No saved sessions'}</div>`;
    return;
  }
  const frag = document.createDocumentFragment();
  for (const s of list) {
    frag.appendChild(renderSessionRow(s));
  }
  el.sessionsList.innerHTML = '';
  el.sessionsList.appendChild(frag);
}

export function triggerSidebarSearch() {
  clearTimeout(state.sbSearchTimer);
  if (state.sbSearchAbort) {
    state.sbSearchAbort.abort();
    state.sbSearchAbort = null;
  }
  const q = el.sbSearch.value;
  state.sbQuery = q;
  el.sbSearchClear.classList.toggle('is-hidden', !q);
  state.sbSearchResults = null;
  renderSidebarList();

  const trimmed = q.trim();
  if (trimmed.length < 2 || state.stats?.ephemeral) return;

  const seq = ++state.sbSearchSeq;
  state.sbSearchTimer = setTimeout(async () => {
    const ctrl = new AbortController();
    state.sbSearchAbort = ctrl;
    try {
      const res = await fetch('/api/sessions/search?q=' + encodeURIComponent(trimmed) + '&limit=30', {
        credentials: 'same-origin',
        signal: ctrl.signal,
      });
      if (!res.ok || seq !== state.sbSearchSeq) return;
      const data = await res.json();
      if (seq !== state.sbSearchSeq) return;
      state.sbSearchResults = data.results || [];
      renderSidebarList();
    } catch (_) {}
  }, 220);
}

export async function maybeLoadSessions() {
  if (state.stats?.ephemeral) {
    state.sessions = [];
    state.sessionsLoaded = true;
    state.sessionsDirty = false;
    renderSidebarList();
    return;
  }
  if (isSidebarCollapsed()) {
    state.sessionsDirty = true;
    return;
  }
  try {
    const res = await fetch('/api/sessions', { credentials: 'same-origin' });
    if (!res.ok) return;
    const data = await res.json();
    state.sessions = data.sessions || [];
    state.sessionsLoaded = true;
    state.sessionsDirty = false;
    renderSidebarList();
  } catch (_) {}
}
