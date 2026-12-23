// The session list. What runs or needs you comes first, then pins, then the rest.
import { el, state, icon, fmtAge, fmtElapsed, pref, repoName, sessionName, showToast } from './state.js';
import { get, post, request } from './api.js';
import { discardDraft, draftPreview } from './composer.js';
import { focusEntryById } from './find.js';
import { escHtml } from './markdown.js';
import { bindMenu, closePopover } from './menu.js';
import { openModal } from './modal.js';
import { initSplitter } from './splitter.js';
import { syncCrumbs } from './topbar.js';
import { setView } from './trace.js';

const finished = new Set(); // Background runs that ended since you last opened them.
const waiting = (s) => s.status === 'Needs input' || s.status === 'Failed';
const label = (s) => sessionName(s) || (s.draft ? 'Draft' : 'New session');

function toggleSidebar(show = el.sidebar.hidden) {
  const hadFocus = el.sidebar.contains(document.activeElement);
  el.sidebar.hidden = !show;
  el.btnSidebar.ariaExpanded = String(show);
  if (hadFocus && !show) el.btnSidebar.focus();
  syncClock();
}

// --- Opening and changing sessions ---

let busy = false;

async function activate(body) {
  if (busy || state.switching) return;
  busy = true;
  try {
    return await post('/api/activate', body);
  } catch (err) {
    showToast(err.message);
  } finally {
    busy = false;
  }
}

async function openSession(id, entryId = '') {
  if (id === state.sid) {
    if (!entryId) return el.composer.focus();
    setView('console');
    return focusEntryById(entryId);
  }
  if (await activate({ action: 'open', ref: id }) && state.sid === id) state.pendingFocusEntryId = entryId;
}

export async function newSession() {
  await activate({ action: 'new' });
  el.composer.focus();
}

function step(delta, attention) {
  const list = attention
    ? state.sessions.filter((s) => s.id === state.sid || waiting(s) || finished.has(s.id)) : state.sessions;
  if (!list.length) return;
  const i = list.findIndex((s) => s.id === state.sid);
  openSession(list[i < 0 ? (delta > 0 ? 0 : list.length - 1) : (i + delta + list.length) % list.length].id);
}

async function change(session, patch) {
  try {
    await request('PATCH', '/api/sessions/' + encodeURIComponent(session.id), patch);
  } catch (err) {
    showToast(err.message);
  }
}

function rename({ row, session }) {
  const button = row.firstElementChild;
  const input = document.createElement('input');
  input.className = 'sess-rename';
  input.ariaLabel = 'Session title';
  input.value = session.title || '';
  input.placeholder = session.preview || 'Session title';
  input.autocomplete = 'off';
  input.spellcheck = false;
  button.replaceWith(input);
  input.focus();
  input.select();

  let done = false;
  const finish = (save) => {
    if (done) return;
    done = true;
    const focused = document.activeElement === input;
    input.replaceWith(button);
    if (focused) button.focus();
    const title = input.value.trim();
    if (save && title !== (session.title || '')) {
      button.querySelector('.sess-name').textContent = title || session.preview || '';
      change(session, { title });
    }
    render();
  };
  input.addEventListener('blur', () => finish(true));
  input.addEventListener('keydown', (e) => {
    e.stopPropagation();
    if (e.isComposing || e.keyCode === 229 || (e.key !== 'Enter' && e.key !== 'Escape')) return;
    e.preventDefault();
    finish(e.key === 'Enter');
  });
}

function confirmDelete(session) {
  openModal({
    title: 'Delete session?',
    body: `“${label(session)}” will be removed from disk. This can’t be undone.`,
    buttons: [
      { label: 'Cancel' },
      {
        label: 'Delete', variant: 'danger',
        async onClick() {
          try {
            await request('DELETE', '/api/sessions/' + encodeURIComponent(session.id));
            discardDraft(session.id);
          } catch (err) {
            showToast(err.message);
          }
        },
      },
    ],
  });
}

function initRowMenu() {
  let target;
  bindMenu(el.rowMenu, {
    before(trigger) {
      target = rendered.get(trigger.closest('[data-session]').dataset.session);
      const { session } = target;
      el.rowMenu.querySelector('[data-action="pin"]').textContent = session.pinned ? 'Unpin' : 'Pin';
      for (const item of el.rowMenu.children) item.hidden = item.dataset.action !== 'delete' && !session.path;
    },
    select({ dataset: { action } }) {
      if (action === 'pin') return change(target.session, { pinned: !target.session.pinned });
      if (action === 'rename') return rename(target);
      confirmDelete(target.session);
    },
  });
  el.sessionsList.addEventListener('scroll', () => closePopover(el.rowMenu), { passive: true });
}

// --- Rows ---

function buildRow(session, hit, query) {
  const row = document.createElement('div');
  row.className = 'sess';
  row.dataset.session = session.id;
  const name = label(session);
  const folder = session.cwd && session.cwd !== state.stats?.cwd ? repoName(session.cwd) : '';
  row.innerHTML = `<button type="button" class="sess-open">
    ${session.parentId ? icon('branch') : ''}<span class="sess-name">${marked(name, query)}</span>
    ${folder ? `<span class="sess-folder">${escHtml(folder)}</span>` : ''}<span class="sess-side"></span></button>
    <button type="button" class="icon-btn sess-more" popovertarget="rowMenu" aria-haspopup="menu" aria-expanded="false"
      aria-label="Actions for ${escHtml(name)}" title="Actions">${icon('more')}</button>`;
  row.firstElementChild.title = [name, session.model, session.updatedAt && 'Updated ' + session.updatedAt, session.cwd]
    .filter(Boolean).join('\n');
  for (const { role, entryId, text } of hit?.matches || []) {
    if (role === 'title') continue; // The row above already shows it.
    const match = document.createElement('button');
    match.type = 'button';
    match.className = 'sess-match';
    match.dataset.entry = entryId || '';
    match.innerHTML = `<span>${marked(text, query)}</span>`;
    row.append(match);
  }
  return row;
}

function marked(text, query) {
  const at = query ? text.toLowerCase().indexOf(query) : -1;
  if (at < 0) return escHtml(text);
  const end = at + query.length;
  return `${escHtml(text.slice(0, at))}<mark>${escHtml(text.slice(at, end))}</mark>${escHtml(text.slice(end))}`;
}

// One slot says the most useful thing: a live clock, an outcome, or an age. The
// open session's clock is already above the composer.
function side({ id, status, startedAtMs, draft, updatedAtMs }) {
  if (status === 'Running') return ['live', id === state.sid ? '' : fmtElapsed(startedAtMs ? Date.now() - startedAtMs : 0)];
  if (status === 'Needs input') return ['warn', 'Paused'];
  if (status === 'Failed') return ['bad', 'Failed'];
  if (finished.has(id)) return ['live', 'Done'];
  return ['', draft ? 'Draft' : updatedAtMs ? fmtAge(updatedAtMs) : ''];
}

function syncRow({ row, session }) {
  const [tone, text] = side(session);
  const slot = row.querySelector('.sess-side');
  if (slot.textContent === text && slot.dataset.tone === tone) return;
  slot.textContent = text;
  slot.dataset.tone = tone;
}

let clock;
function syncClock() {
  clearInterval(clock);
  if (document.hidden || el.sidebar.hidden) return;
  const tick = () => rendered.forEach(syncRow);
  tick();
  const live = [...rendered.values()].some(({ session }) => session.status === 'Running');
  clock = setInterval(tick, live ? 1000 : 60_000);
}

// --- The list ---

const GROUPS = ['Running', 'Needs attention', 'Pinned', 'Recent'];
const groupOf = (s) => (s.status === 'Running' ? 0 : waiting(s) ? 1 : s.pinned ? 2 : 3);

// Start with a few screens of rows and extend the list near its end. Rows stay
// in place, with their focus, for as long as they look the same.
const PAGE = 48;
let limit = PAGE;
let rendered = new Map(); // session id -> { row, key, session }
const more = new IntersectionObserver(([entry]) => {
  if (entry.isIntersecting && entry.target === el.sessionsList.lastElementChild) {
    limit += PAGE;
    render();
  }
}, { root: el.sessionsList, rootMargin: '320px' });

function render() {
  if (el.sessionsList.querySelector('.sess-rename')) return;
  more.disconnect();
  const query = el.sbSearch.value.trim().toLowerCase();
  const hits = new Map((results || []).filter((hit) => !hit.session.empty).map((hit) => [hit.session.id, hit]));
  const list = !query ? state.sessions : state.sessions.filter((s) =>
    hits.has(s.id) || [s.title, s.preview, s.model, s.id].some((text) => text?.toLowerCase().includes(query)));
  // Another pi process can have saved a session after our list was fetched.
  for (const [id, { session }] of hits) if (!state.sessions.some((s) => s.id === id)) list.push(session);

  const next = new Map();
  for (const session of list.slice(0, limit)) {
    const hit = hits.get(session.id);
    const { title, preview, draft, parentId, model, updatedAt, cwd } = session;
    const key = JSON.stringify([title, preview, draft, parentId, model, updatedAt, cwd, state.stats?.cwd, query, hit?.matches]);
    const old = rendered.get(session.id);
    next.set(session.id, { row: old?.key === key ? old.row : buildRow(session, hit, query), key, session });
  }

  const focus = document.activeElement.closest('[data-session]')?.dataset.session;
  if (!rendered.size) el.sessionsList.replaceChildren();
  for (const [id, { row }] of rendered) if (next.get(id)?.row !== row) row.remove();
  // One group needs no heading.
  const grouped = !query && new Set(list.map(groupOf)).size > 1;
  let cursor = el.sessionsList.firstElementChild, last;
  for (const { row, session } of next.values()) {
    const group = groupOf(session);
    if (grouped && group !== last) row.dataset.group = GROUPS[group];
    else delete row.dataset.group;
    last = group;
    row.firstElementChild.ariaCurrent = String(session.id === state.sid);
    if (row === cursor) cursor = cursor.nextElementSibling;
    else el.sessionsList.insertBefore(row, cursor);
  }
  rendered = next;
  if (focus && !el.sessionsList.contains(document.activeElement)) {
    (next.get(focus)?.row.firstElementChild || el.sbSearch).focus({ preventScroll: true });
  }

  el.btnNew.ariaCurrent = String(Boolean(state.stats) && !state.sessions.some((s) => s.id === state.sid));
  if (!list.length) {
    const empty = document.createElement('p');
    empty.className = 'side-empty';
    empty.role = 'status';
    empty.textContent = query ? (searching ? 'Searching…' : 'No matches')
      : state.stats?.ephemeral ? 'Sessions are not saved in this mode' : 'No sessions yet';
    el.sessionsList.replaceChildren(empty);
  } else if (list.length > limit) {
    more.observe(el.sessionsList.lastElementChild);
  }
  syncClock();
}

// --- Search ---

let results = null;   // Full-text matches for the current query.
let searching = null; // { timer, request } until they arrive.

function resetSearch(text = el.sbSearch.value) {
  clearTimeout(searching?.timer);
  searching?.request.abort();
  searching = results = null;
  el.sbSearch.value = text;
  el.sbSearchClear.hidden = !text;
  limit = PAGE;
  el.sessionsList.scrollTop = 0;
}

function search() {
  resetSearch();
  const query = el.sbSearch.value.trim();
  if (query.length >= 2 && !state.stats?.ephemeral) {
    const pending = searching = { request: new AbortController() };
    pending.timer = setTimeout(async () => {
      try {
        const found = await get('/api/sessions/search?limit=30&q=' + encodeURIComponent(query), pending.request.signal);
        if (searching === pending) results = found.results;
      } catch (_) {
        if (searching === pending) showToast('Could not search inside sessions. Showing matching titles.');
      }
      if (searching !== pending) return;
      searching = null;
      render();
    }, 220);
  }
  render(); // Titles match at once.
}

export function openSearch() {
  toggleSidebar(true);
  el.sbSearch.focus();
  el.sbSearch.select();
}

// --- Loading ---

let refresh = null; // { controller, again } while the list loads.

// The new snapshot already owns the page. Move the highlight now, without
// waiting for the list, and drop a list requested for the old session.
export function switchRow(previous) {
  resetSearch('');
  refresh?.controller.abort();
  refresh = null;
  finished.delete(state.sid);
  for (const id of [previous, state.sid]) {
    const row = rendered.get(id)?.row;
    if (!row) continue;
    row.firstElementChild.ariaCurrent = String(id === state.sid);
    if (id === state.sid) row.scrollIntoView({ block: 'nearest' });
  }
}

// One action can announce jobs, sessions and run state together. Load once per
// frame, and once more if anything else happened during the request.
export async function refreshSessions() {
  if (state.switching || !state.stats) return;
  if (refresh) {
    refresh.again = true;
    return;
  }
  const current = refresh = { controller: new AbortController(), again: false };
  const { signal } = current.controller;
  await new Promise(requestAnimationFrame);
  if (signal.aborted) return;
  current.again = false;
  try {
    const [saved, jobs] = await Promise.all([
      state.stats.ephemeral ? { sessions: [] } : get('/api/sessions', signal),
      get('/api/jobs', signal),
    ]);
    if (signal.aborted) return;
    state.sessions = merge(saved.sessions, jobs);
    syncCrumbs();
    render();
  } catch (_) {
    if (!signal.aborted && state.connected) showToast('Could not refresh the session list.');
  }
  if (refresh !== current) return;
  refresh = null;
  if (current.again) refreshSessions();
}

function merge(saved, jobs) {
  const before = new Map(state.sessions.map((s) => [s.id, s.status]));
  const rows = new Map(saved.map((s) => [s.id, s]));
  // Workers arrive in no particular order. Sort them so rows stay put.
  for (const job of jobs.toSorted((a, b) => a.id.localeCompare(b.id))) {
    const { id, cwd, status } = job;
    const old = rows.get(id);
    const draft = id !== state.sid && draftPreview(id);
    if (status === 'Running') finished.delete(id);
    else if (before.get(id) === 'Running' && id !== state.sid) finished.add(id);
    // The saved list belongs to this folder. A session from another one shows up
    // only when it wants something.
    const wanted = job.ephemeral || draft || status === 'Running' || waiting(job) || finished.has(id);
    if (!old && cwd && cwd !== state.stats.cwd && !wanted) continue;
    rows.set(id, {
      ...old, ...job, title: old?.title || job.title,
      preview: job.empty && draft ? draft : old?.preview || job.preview,
      empty: job.empty && !draft, draft: Boolean(draft),
    });
  }
  return [...rows.values()].filter((s) => !s.empty).sort((a, b) => groupOf(a) - groupOf(b));
}

// --- Events ---

export function initSidebar() {
  initSplitter(el.sidebarSplit, { name: 'sidebar', initial: 264, min: 208, max: 420, grow: 1 });
  const saved = pref('sb');
  toggleSidebar(saved ? saved === '0' : innerWidth >= 860);
  initRowMenu();

  el.btnSidebar.addEventListener('click', () => {
    toggleSidebar();
    pref('sb', el.sidebar.hidden ? '1' : '0');
  });
  el.btnNew.addEventListener('click', newSession);
  document.addEventListener('visibilitychange', syncClock);

  el.sessionsList.addEventListener('click', (e) => {
    const button = e.target.closest('.sess-open, .sess-match');
    if (button) openSession(button.closest('.sess').dataset.session, button.dataset.entry);
  });
  el.sbSearch.addEventListener('input', search);
  el.sbSearchClear.addEventListener('click', () => {
    resetSearch('');
    render();
    el.sbSearch.focus();
  });

  el.sidebar.addEventListener('keydown', (e) => {
    if (e.isComposing || e.keyCode === 229 || e.altKey || e.ctrlKey || e.metaKey) return;
    if (e.key === 'Escape') {
      e.preventDefault();
      if (el.sbSearch.value) el.sbSearchClear.click();
      else el.composer.focus();
      return;
    }
    if (e.target === el.sbSearch && e.key === 'Enter') {
      e.preventDefault();
      el.sessionsList.querySelector('button')?.click();
      return;
    }
    if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
    if (e.target !== el.sbSearch && !el.sessionsList.contains(e.target)) return;
    e.preventDefault();
    const rows = [...el.sessionsList.querySelectorAll('.sess-open, .sess-match')];
    const at = rows.indexOf(e.target.closest('.sess-more') ? e.target.parentElement.firstElementChild : e.target);
    (rows[at + (e.key === 'ArrowDown' ? 1 : -1)] || (e.key === 'ArrowUp' ? el.sbSearch : e.target)).focus();
  });
  document.addEventListener('keydown', (e) => {
    if (!e.altKey || e.ctrlKey || e.metaKey || e.defaultPrevented || !['ArrowDown', 'ArrowUp'].includes(e.key)) return;
    if (document.querySelector('dialog[open], :popover-open')) return;
    e.preventDefault();
    step(e.key === 'ArrowDown' ? 1 : -1, e.shiftKey);
  });
}
