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
  shortModel,
  repoName,
  showToast,
} from './state.js';
import { escHtml } from './markdown.js';
import { draftPreview } from './composer.js';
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

  document.addEventListener('keydown', async (e) => {
    if (!e.altKey || !['ArrowDown', 'ArrowUp'].includes(e.key) || state.modalOpen) return;
    e.preventDefault();
    if (isSidebarCollapsed()) {
      setSidebarCollapsed(false);
      await maybeLoadSessions();
    }
    const list = e.shiftKey
      ? state.sessions.filter((s) => s.id === state.sid || ['Needs input', 'Failed'].includes(s.status))
      : state.sessions;
    if (list.length < 2) return;
    const index = list.findIndex((s) => s.id === state.sid);
    const base = index >= 0 ? index : 0;
    const next = list[(base + (e.key === 'ArrowDown' ? 1 : -1) + list.length) % list.length];
    apiPost('/api/activate', { action: 'open', ref: next.id }).catch((err) => showToast(err.message));
  });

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
      const nextTitle = input.value.trim();
      try {
        await apiMethod('PATCH', '/api/sessions/' + encodeURIComponent(sessionItem.id), { title: nextTitle });
        sessionItem.title = nextTitle;
        showToast(nextTitle ? 'Session renamed.' : 'Custom title cleared.');
        renderSidebarList();
        await maybeLoadSessions();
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
  row.dataset.session = s.id;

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

  const title = document.createElement('button');
  title.type = 'button';
  title.className = 'sess-title';
  title.textContent = s.title || s.preview || 'New session';
  title.setAttribute('aria-current', s.current ? 'true' : 'false');
  title.setAttribute('aria-label', [s.title || s.preview || s.id, s.status].filter(Boolean).join(', '));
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

  if (!s.ephemeral && s.path) acts.append(btnPin, btnRen);
  acts.append(btnDel);
  head.appendChild(acts);

  const sub = document.createElement('div');
  sub.className = 'sess-sub';
  const count = !s.fileSize ? '' : (s.messageCount ? `${s.messageCount}m` : `${Math.max(1, Math.round(s.fileSize / 1024))}K`);
  const dateShort = (s.updatedAt || '').slice(5);
  const modelTag = shortModel(s.model);
  const workspace = s.cwd && s.cwd !== state.stats?.cwd ? repoName(s.cwd) : '';
  const leftText = [workspace, s.id, modelTag].filter(Boolean).join(' · ');
  sub.innerHTML =
    `<span class="sess-sub-left">${escHtml(leftText)}</span>` +
    `<span class="sess-sub-right">${[escHtml(dateShort), count].filter(Boolean).join(' · ')}</span>`;

  const tipLines = [s.title || s.preview || s.id];
  if (s.model) tipLines.push(`Model: ${s.model}`);
  if (s.createdAt) tipLines.push(`Created: ${s.createdAt}`);
  if (s.updatedAt) tipLines.push(`Updated: ${s.updatedAt}`);
  if (s.cwd) tipLines.push(s.cwd);
  if (s.path) tipLines.push(s.path);
  row.title = tipLines.join('\n');

  row.append(head, sub);
  if (s.status) {
    const job = document.createElement('div');
    job.className = 'job-status';
    job.dataset.status = s.status;
    job.dataset.since = String(s.startedAtMs || 0);
    if (s.runLabel) job.dataset.label = s.runLabel;
    updateStatus(job);
    row.append(job);
  }
  row.addEventListener('click', async () => {
    if (s.current) return;
    try {
      await apiPost('/api/activate', { action: 'open', ref: s.id });
      if (window.innerWidth < 760) setSidebarCollapsed(true);
    } catch (err) {
      showToast(err.message);
    }
  });
  return row;
}

export function renderSidebarList() {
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
      const head = document.createElement('button');
      head.type = 'button';
      head.className = 'search-group-head';
      head.innerHTML =
        `<span class="search-group-title">${s.pinned ? '★ ' : ''}${escHtml(s.title || s.preview || s.id)}</span>` +
        `<span class="sess-glyph">${hit.hitCount}</span>`;
      head.addEventListener('click', async () => {
        if (!s.current) {
          try { await apiPost('/api/activate', { action: 'open', ref: s.id }); }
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
            try { await apiPost('/api/activate', { action: 'open', ref: s.id }); }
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
    const emptyMsg = q ? 'Searching...' : (state.stats?.ephemeral ? 'Ephemeral (--no-session)' : 'No saved sessions');
    el.sessionsList.innerHTML = `<div class="sb-empty">${emptyMsg}</div>`;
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
  state.sbSearchSeq++;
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

  const seq = state.sbSearchSeq;
  state.sbSearchTimer = setTimeout(async () => {
    const ctrl = new AbortController();
    state.sbSearchAbort = ctrl;
    try {
      const res = await fetch(scoped('/api/sessions/search?q=' + encodeURIComponent(trimmed) + '&limit=30'), {
        credentials: 'same-origin',
        signal: ctrl.signal,
      });
      if (!res.ok || seq !== state.sbSearchSeq) return;
      const data = await res.json();
      if (seq !== state.sbSearchSeq) return;
      state.sbSearchResults = (data.results || []).filter((hit) => !hit.session.empty);
      renderSidebarList();
    } catch (_) {}
  }, 220);
}

function updateStatus(node) {
  const { status, since, label } = node.dataset;
  if (status === 'Running') {
    const secs = Number(since) > 0 ? Math.max(0, Math.floor((Date.now() - Number(since)) / 1000)) : 0;
    node.textContent = label ? `${label} · ${secs}s` : `Running · ${secs}s`;
  } else {
    node.textContent = status;
  }
}

setInterval(() => {
  el.sessionsList.querySelectorAll('.job-status[data-status="Running"]').forEach(updateStatus);
}, 1000);

let listSeq = 0;

export async function maybeLoadSessions() {
  if (isSidebarCollapsed()) {
    state.sessionsDirty = true;
    return;
  }
  const seq = ++listSeq;
  const sid = state.sid;
  try {
    const [sessionsRes, jobsRes] = await Promise.all([
      state.stats?.ephemeral
        ? Promise.resolve({})
        : fetch(scoped('/api/sessions'), { credentials: 'same-origin' }).then((r) => (r.ok ? r.json() : {})),
      fetch(scoped('/api/jobs'), { credentials: 'same-origin' }).then((r) => (r.ok ? r.json() : null)),
    ]);
    if (seq !== listSeq || sid !== state.sid || !Array.isArray(jobsRes)) return;

    const rows = new Map((sessionsRes.sessions || []).map((s) => [s.id, { ...s, current: s.id === sid }]));
    for (const j of jobsRes) {
      const old = rows.get(j.id) || { updatedAt: '', fileSize: 0 };
      // Keep unsent drafts reachable when switching away from a blank chat.
      const draft = j.empty && j.id !== sid && draftPreview(j.id);
      rows.set(j.id, {
        ...old,
        ...j,
        title: old.title || j.title,
        empty: j.empty && !draft,
        preview: draft ? 'Draft · ' + draft : old.preview || j.preview,
        current: j.id === sid,
      });
    }
    state.sessions = [...rows.values()].filter((s) => !s.empty).sort(
      (a, b) => Number(b.status === 'Running') - Number(a.status === 'Running')
    );
    state.sessionsLoaded = true;
    state.sessionsDirty = false;
    if (!el.sessionsList.querySelector('.sess-rename-input')) {
      renderSidebarList();
    }
  } catch (_) {}
}
