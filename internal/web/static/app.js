(() => {
  const $ = (id) => document.getElementById(id);
  const el = {
    sidebar: $('sidebar'),
    connDot: $('connDot'),
    btnCollapseSb: $('btnCollapseSb'),
    btnOpenSb: $('btnOpenSb'),
    btnNew: $('btnNew'),
    sbSearch: $('sbSearch'),
    sbSearchClear: $('sbSearchClear'),
    sessionsList: $('sessionsList'),
    sbCwd: $('sbCwd'),
    sbUsage: $('sbUsage'),
    topbar: $('topbar'),
    tbRepo: $('tbRepo'),
    tbSess: $('tbSess'),
    tbParent: $('tbParent'),
    ctxChip: $('ctxChip'),
    ctxFill: $('ctxFill'),
    ctxPct: $('ctxPct'),
    btnFind: $('btnFind'),
    btnThink: $('btnThink'),
    btnExpand: $('btnExpand'),
    btnUndo: $('btnUndo'),
    btnFork: $('btnFork'),
    btnCompact: $('btnCompact'),
    btnTheme: $('btnTheme'),
    connBanner: $('connBanner'),
    connBannerText: $('connBannerText'),
    btnReconnect: $('btnReconnect'),
    findBar: $('findBar'),
    findInput: $('findInput'),
    findCount: $('findCount'),
    findPrev: $('findPrev'),
    findNext: $('findNext'),
    findClose: $('findClose'),
    viewport: $('viewport'),
    transcript: $('transcript'),
    composerDock: $('composerDock'),
    jumpBtn: $('jumpBtn'),
    acMenu: $('acMenu'),
    composerCard: $('composerCard'),
    runBanner: $('runBanner'),
    runBannerMsg: $('runBannerMsg'),
    stopBtn: $('stopBtn'),
    pendingImgs: $('pendingImgs'),
    composer: $('composer'),
    attachBtn: $('attachBtn'),
    filePicker: $('filePicker'),
    modelSelect: $('modelSelect'),
    thinkingSelect: $('thinkingSelect'),
    sendBtn: $('sendBtn'),
    modalBackdrop: $('modalBackdrop'),
    modalTitle: $('modalTitle'),
    modalBody: $('modalBody'),
    modalWarn: $('modalWarn'),
    modalActions: $('modalActions'),
    toast: $('toast'),
  };

  const ICON_SUN = '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><line x1="12" y1="2" x2="12" y2="4"/><line x1="12" y1="20" x2="12" y2="22"/><line x1="4.93" y1="4.93" x2="6.34" y2="6.34"/><line x1="17.66" y1="17.66" x2="19.07" y2="19.07"/><line x1="2" y1="12" x2="4" y2="12"/><line x1="20" y1="12" x2="22" y2="12"/><line x1="4.93" y1="19.07" x2="6.34" y2="17.66"/><line x1="17.66" y1="6.34" x2="19.07" y2="4.93"/></svg>';
  const ICON_MOON = '<svg viewBox="0 0 24 24"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';
  const ICON_CHEV = '<span class="chev"><svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg></span>';
  const ICON_REWIND = '<svg viewBox="0 0 24 24"><polyline points="9 14 4 9 9 4"/><path d="M20 20v-7a4 4 0 0 0-4-4H4"/></svg>';
  const ICON_BRANCH = '<svg viewBox="0 0 24 24"><circle cx="6" cy="6" r="2.5"/><circle cx="18" cy="6" r="2.5"/><circle cx="12" cy="18" r="2.5"/><path d="M6 8.5v2a3 3 0 0 0 3 3h6a3 3 0 0 0 3-3v-2"/><line x1="12" y1="13.5" x2="12" y2="15.5"/></svg>';
  const ICON_PIN = '<svg viewBox="0 0 24 24"><path d="M12 17v5"/><path d="M9 10.76a2 2 0 0 1-1.11 1.79l-1.78.9A2 2 0 0 0 5 15.24V16h14v-.76a2 2 0 0 0-1.11-1.79l-1.78-.9A2 2 0 0 1 15 10.76V6a1 1 0 0 1 1-1V4H8v1a1 1 0 0 1 1 1z"/></svg>';
  const ICON_EDIT = '<svg viewBox="0 0 24 24"><path d="M12 20h9"/><path d="M16.5 3.5a2.12 2.12 0 1 1 3 3L7 19l-4 1 1-4z"/></svg>';
  const ICON_TRASH = '<svg viewBox="0 0 24 24"><polyline points="3 6 5 6 21 6"/><path d="M19 6l-1 14a2 2 0 0 1-2 2H8a2 2 0 0 1-2-2L5 6"/><path d="M10 11v6"/><path d="M14 11v6"/><path d="M9 6V4a1 1 0 0 1 1-1h4a1 1 0 0 1 1 1v2"/></svg>';

  const supportsFieldSizing = Boolean(window.CSS?.supports?.('field-sizing', 'content'));
  const SNAPSHOT_WINDOW_THRESHOLD = 200;
  const SNAPSHOT_INITIAL_TAIL = 120;
  const SNAPSHOT_OLDER_BATCH = 80;

  const state = {
    items: new Map(), // id -> { item, node, refs }
    olderItems: [],   // Leading historical items deferred until user clicks "Load earlier"
    olderBanner: null,
    stats: null,
    runState: { running: false, runningPrompt: false, runLabel: '', startedAtMs: 0, queuedCount: 0 },
    models: [],
    thinkingLevels: [],
    commands: [],
    tools: [],
    showThinking: false,
    expandTools: false,
    followTail: true,
    history: [],
    historyIdx: -1,
    draft: '',
    pendingImages: [], // { file, name, previewUrl }
    ac: { open: false, items: [], selected: 0, start: 0, end: 0 },
    acTimer: null,
    acAbort: null,
    acSeq: 0,
    dirtyAssistants: new Set(),
    dirtyTools: new Set(),
    dirtyBashes: new Set(),
    pendingScroll: false,
    rafScheduled: false,
    runTimer: null,
    toastTimer: null,
    wasRunning: false,
    submitting: false,
    connProbePending: false,
    serverStopped: false,
    sessions: [],
    sessionsLoaded: false,
    sessionsDirty: true,
    lastSessionId: '',
    sbQuery: '',
    sbSearchTimer: null,
    sbSearchAbort: null,
    sbSearchSeq: 0,
    sbSearchResults: null,
    pendingFocusEntryId: '',
    find: { open: false, query: '', matches: [], index: -1 },
    focusedNode: null,
    modalOpen: false,
  };

  // --- Theme & Sidebar ---

  function applyTheme(theme) {
    document.documentElement.setAttribute('data-theme', theme);
    el.btnTheme.innerHTML = theme === 'dark' ? ICON_SUN : ICON_MOON;
    el.btnTheme.title = theme === 'dark' ? 'Switch to light theme' : 'Switch to dark theme';
    try { localStorage.setItem('pi-go-theme', theme); } catch (_) {}
  }

  function initTheme() {
    let saved = null;
    try { saved = localStorage.getItem('pi-go-theme'); } catch (_) {}
    if (saved !== 'light' && saved !== 'dark') {
      saved = window.matchMedia?.('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
    }
    applyTheme(saved);
  }

  el.btnTheme.addEventListener('click', () => {
    const cur = document.documentElement.getAttribute('data-theme');
    applyTheme(cur === 'dark' ? 'light' : 'dark');
  });

  function isSidebarCollapsed() {
    return el.sidebar.classList.contains('collapsed');
  }

  function setSidebarCollapsed(collapsed) {
    el.sidebar.classList.toggle('collapsed', collapsed);
    el.btnOpenSb.classList.toggle('is-hidden', !collapsed);
    try { localStorage.setItem('pi-go-sb', collapsed ? '1' : '0'); } catch (_) {}
    if (!collapsed && (!state.sessionsLoaded || state.sessionsDirty)) {
      maybeLoadSessions();
    }
  }

  el.btnCollapseSb.addEventListener('click', () => setSidebarCollapsed(true));
  el.btnOpenSb.addEventListener('click', () => setSidebarCollapsed(false));

  function initSidebar() {
    let collapsed = window.innerWidth < 860;
    try {
      const saved = localStorage.getItem('pi-go-sb');
      if (saved === '1') collapsed = true;
      else if (saved === '0' && window.innerWidth >= 760) collapsed = false;
    } catch (_) {}
    el.sidebar.classList.toggle('collapsed', collapsed);
    el.btnOpenSb.classList.toggle('is-hidden', !collapsed);
  }

  function showToast(msg) {
    if (!msg) return;
    clearTimeout(state.toastTimer);
    el.toast.textContent = msg;
    el.toast.classList.add('show');
    state.toastTimer = setTimeout(() => el.toast.classList.remove('show'), 2800);
  }

  // --- Minimalist Confirm Modal ---

  function closeModal() {
    state.modalOpen = false;
    el.modalBackdrop.classList.add('is-hidden');
    el.modalBackdrop.querySelector('.modal-input')?.remove();
    el.modalActions.innerHTML = '';
  }

  function openModal({ title, body, warn, input, buttons }) {
    el.modalBackdrop.querySelector('.modal-input')?.remove();
    el.modalTitle.textContent = title || '';
    el.modalBody.textContent = body || '';
    if (warn) {
      el.modalWarn.textContent = warn;
      el.modalWarn.classList.remove('is-hidden');
    } else {
      el.modalWarn.classList.add('is-hidden');
    }

    let inputEl = null;
    if (input) {
      inputEl = document.createElement('input');
      inputEl.type = 'text';
      inputEl.className = 'modal-input';
      inputEl.value = input.value || '';
      inputEl.placeholder = input.placeholder || '';
      inputEl.autocomplete = 'off';
      inputEl.addEventListener('keydown', (e) => {
        if (e.key === 'Enter') {
          e.preventDefault();
          const val = inputEl.value;
          closeModal();
          if (input.onSubmit) input.onSubmit(val);
        }
      });
      el.modalActions.before(inputEl);
    }

    el.modalActions.innerHTML = '';
    for (const b of buttons || []) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'm-btn' + (b.variant ? ' ' + b.variant : '');
      btn.textContent = b.label;
      btn.addEventListener('click', () => {
        const val = inputEl ? inputEl.value : undefined;
        closeModal();
        if (b.onClick) b.onClick(val);
      });
      el.modalActions.appendChild(btn);
    }
    state.modalOpen = true;
    el.modalBackdrop.classList.remove('is-hidden');
    if (inputEl) {
      inputEl.focus();
      inputEl.select();
    }
  }

  el.modalBackdrop.addEventListener('click', (e) => {
    if (e.target === el.modalBackdrop) closeModal();
  });

  // --- Turn Rewind & Branch Actions ---

  function setComposerDraft(text) {
    if (!text) return;
    el.composer.value = text;
    autoSizeComposer();
    updateSendBtn();
    el.composer.focus();
    el.composer.setSelectionRange(el.composer.value.length, el.composer.value.length);
  }

  async function executeBranch(entryId, mode) {
    try {
      const res = await apiPost('/api/turns/branch', { entryId, mode });
      if (res.restoredText) setComposerDraft(res.restoredText);
    } catch (err) {
      showToast(err.message);
    }
  }

  async function executeRewind(entryId, mode) {
    try {
      const res = await apiPost('/api/turns/rewind', { entryId, mode });
      if (res.restoredText) setComposerDraft(res.restoredText);
    } catch (err) {
      showToast(err.message);
    }
  }

  async function requestRewind(entryId, mode, kind) {
    if (state.runState.running || !entryId) return;
    try {
      const prev = await apiPost('/api/turns/rewind/preview', { entryId, mode });
      if (!prev.removedEntries) {
        showToast('Already at the latest turn.');
        return;
      }
      const isEdit = kind === 'user' && mode === 'before';
      const title = isEdit ? 'Edit & Rewind?' : 'Rewind conversation here?';
      let body = `This will remove ${prev.removedEntries} ${prev.removedEntries === 1 ? 'entry' : 'entries'} from this session.`;
      if (isEdit) body += ' Your original prompt will be restored to the input box to edit and resend.';
      const warn = prev.hadSideEffects
        ? 'File edits or shell commands executed after this turn will remain on disk (only conversation history is rewound).'
        : '';

      openModal({
        title,
        body,
        warn,
        buttons: [
          { label: 'Cancel' },
          { label: 'Branch instead', onClick: () => executeBranch(entryId, mode) },
          { label: isEdit ? 'Edit & Rewind' : 'Rewind', variant: 'danger', onClick: () => executeRewind(entryId, mode) },
        ],
      });
    } catch (err) {
      showToast(err.message);
    }
  }

  function attachCardActions(wrap, item) {
    wrap.querySelector(':scope > .card-actions')?.remove();
    if (!item.entryId) return;
    const isUser = item.kind === 'user';
    const isAssistantDone = item.kind === 'assistant' && !item.streaming;
    const isBashDone = item.kind === 'bash' && item.bashDone;
    const isCompaction = item.kind === 'compaction';
    if (!isUser && !isAssistantDone && !isBashDone && !isCompaction) return;

    wrap.classList.add('card-host');
    const mode = isUser ? 'before' : 'after';
    const bar = document.createElement('div');
    bar.className = 'card-actions';

    const btnRewind = document.createElement('button');
    btnRewind.type = 'button';
    btnRewind.className = 'card-act-btn';
    btnRewind.title = isUser ? 'Rewind & edit this prompt' : 'Rewind conversation to here';
    btnRewind.innerHTML = `${ICON_REWIND}<span>${isUser ? 'Edit' : 'Rewind'}</span>`;
    btnRewind.addEventListener('click', (e) => {
      e.stopPropagation();
      requestRewind(item.entryId, mode, item.kind);
    });

    const btnBranch = document.createElement('button');
    btnBranch.type = 'button';
    btnBranch.className = 'card-act-btn';
    btnBranch.title = isUser ? 'Branch new session before this prompt' : 'Branch new session from here';
    btnBranch.innerHTML = `${ICON_BRANCH}<span>Branch</span>`;
    btnBranch.addEventListener('click', (e) => {
      e.stopPropagation();
      executeBranch(item.entryId, mode);
    });

    bar.append(btnRewind, btnBranch);
    wrap.appendChild(bar);
  }

  // --- Formatting & Incremental Markdown ---

  function fmtTokens(n) {
    n = Number(n) || 0;
    if (n >= 1_000_000) return (n / 1_000_000).toFixed(1) + 'M';
    if (n >= 1_000) return (n / 1_000).toFixed(1) + 'k';
    return String(n);
  }

  function escHtml(s) {
    return String(s ?? '')
      .replace(/&/g, '&amp;')
      .replace(/</g, '&lt;')
      .replace(/>/g, '&gt;')
      .replace(/"/g, '&quot;');
  }

  function renderInlineMd(raw) {
    let s = escHtml(raw);
    const codeSpans = [];
    s = s.replace(/`([^`]+)`/g, (_, code) => {
      const idx = codeSpans.push(`<code class="inline">${code}</code>`) - 1;
      return `\x00C${idx}\x00`;
    });
    s = s.replace(/\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)/g, '<a href="$2" target="_blank" rel="noopener noreferrer">$1</a>');
    s = s.replace(/\*\*([^*]+)\*\*/g, '<strong>$1</strong>');
    s = s.replace(/(^|[^*])\*([^*\n]+)\*/g, '$1<em>$2</em>');
    s = s.replace(/\x00C(\d+)\x00/g, (_, i) => codeSpans[Number(i)]);
    return s;
  }

  function matchOpenFence(line) {
    const m = line.match(/^(`{3,})([^\s`]*)\s*$/);
    if (!m) return null;
    return { len: m[1].length, lang: m[2] || 'text' };
  }

  function isClosingFence(line, fenceLen) {
    const trimmed = line.replace(/\s+$/, '');
    if (trimmed.length < fenceLen) return false;
    for (let i = 0; i < trimmed.length; i++) {
      if (trimmed.charCodeAt(i) !== 96) return false;
    }
    return true;
  }

  function isPotentialFencePrefix(partial) {
    return partial.length > 0 && /^`+$/.test(partial);
  }

  function renderMarkdown(text) {
    if (!text) return '';
    const lines = String(text).replace(/\r\n/g, '\n').split('\n');
    const out = [];
    let i = 0;

    while (i < lines.length) {
      const line = lines[i];
      const fence = matchOpenFence(line);
      if (fence) {
        const lang = fence.lang;
        const codeLines = [];
        i++;
        while (i < lines.length && !isClosingFence(lines[i], fence.len)) {
          codeLines.push(lines[i]);
          i++;
        }
        if (i < lines.length) i++;
        out.push(
          `<div class="code-wrap"><div class="code-head"><span>${escHtml(lang)}</span>` +
          `<button type="button" class="copy-btn" data-copy>Copy</button></div>` +
          `<pre><code>${escHtml(codeLines.join('\n'))}</code></pre></div>`
        );
        continue;
      }

      if (line.trim() === '') { i++; continue; }
      if (/^---+$/.test(line.trim())) { out.push('<hr>'); i++; continue; }

      const h = line.match(/^(#{1,4})\s+(.+)$/);
      if (h) {
        out.push(`<h${h[1].length}>${renderInlineMd(h[2])}</h${h[1].length}>`);
        i++;
        continue;
      }

      if (/^>\s?/.test(line)) {
        const bq = [];
        while (i < lines.length && /^>\s?/.test(lines[i])) {
          bq.push(renderInlineMd(lines[i].replace(/^>\s?/, '')));
          i++;
        }
        out.push(`<blockquote>${bq.join('<br>')}</blockquote>`);
        continue;
      }

      if (/^\s*[-*]\s+/.test(line)) {
        const lis = [];
        while (i < lines.length && /^\s*[-*]\s+/.test(lines[i])) {
          lis.push(`<li>${renderInlineMd(lines[i].replace(/^\s*[-*]\s+/, ''))}</li>`);
          i++;
        }
        out.push(`<ul>${lis.join('')}</ul>`);
        continue;
      }

      if (/^\s*\d+\.\s+/.test(line)) {
        const lis = [];
        while (i < lines.length && /^\s*\d+\.\s+/.test(lines[i])) {
          lis.push(`<li>${renderInlineMd(lines[i].replace(/^\s*\d+\.\s+/, ''))}</li>`);
          i++;
        }
        out.push(`<ol>${lis.join('')}</ol>`);
        continue;
      }

      if (/^\s*\|.+\|\s*$/.test(line) && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1])) {
        const splitRow = (r) => r.trim().replace(/^\|/, '').replace(/\|$/, '').split('|').map((c) => renderInlineMd(c.trim()));
        const headers = splitRow(line);
        i += 2;
        const rows = [];
        while (i < lines.length && /^\s*\|.+\|\s*$/.test(lines[i])) {
          rows.push(splitRow(lines[i]));
          i++;
        }
        const thead = `<thead><tr>${headers.map((hCell) => `<th>${hCell}</th>`).join('')}</tr></thead>`;
        const tbody = `<tbody>${rows.map((r) => `<tr>${r.map((c) => `<td>${c}</td>`).join('')}</tr>`).join('')}</tbody>`;
        out.push(`<div class="table-wrap"><table>${thead}${tbody}</table></div>`);
        continue;
      }

      const para = [];
      while (
        i < lines.length &&
        lines[i].trim() !== '' &&
        !matchOpenFence(lines[i]) &&
        !/^---+$/.test(lines[i].trim()) &&
        !/^#{1,4}\s+/.test(lines[i]) &&
        !/^>\s?/.test(lines[i]) &&
        !/^\s*[-*]\s+/.test(lines[i]) &&
        !/^\s*\d+\.\s+/.test(lines[i]) &&
        !(/^\s*\|.+\|\s*$/.test(lines[i]) && i + 1 < lines.length && /^\s*\|?[\s:-]+\|[\s|:-]*$/.test(lines[i + 1]))
      ) {
        para.push(renderInlineMd(lines[i]));
        i++;
      }
      out.push(`<p>${para.join('<br>')}</p>`);
    }
    return out.join('');
  }

  function resetLiveCode(refs) {
    refs.liveCodeEl = null;
    refs.liveCodeFenceLen = 0;
    refs.liveCodeScanPos = 0;
    refs.liveCodeRendered = 0;
  }

  function createLiveCodeNode(refs, lang, fenceLen, scanPos, codeStart) {
    refs.mdTail.innerHTML =
      `<div class="code-wrap"><div class="code-head"><span>${escHtml(lang)}</span>` +
      `<button type="button" class="copy-btn" data-copy>Copy</button></div>` +
      `<pre><code></code></pre></div>`;
    refs.liveCodeEl = refs.mdTail.querySelector('pre code');
    refs.liveCodeFenceLen = fenceLen;
    refs.liveCodeScanPos = scanPos;
    refs.liveCodeRendered = codeStart;
  }

  function appendLiveCodeDelta(text, refs, completeLineEnd) {
    const partial = text.slice(completeLineEnd);
    const appendEnd = isPotentialFencePrefix(partial) ? completeLineEnd : text.length;
    if (appendEnd > refs.liveCodeRendered) {
      refs.liveCodeEl.insertAdjacentText('beforeend', text.slice(refs.liveCodeRendered, appendEnd));
      refs.liveCodeRendered = appendEnd;
    }
  }

  // Scans only the uncommitted suffix of a streaming assistant message:
  // - Commits completed fenced blocks and blank-line-delimited blocks into mdBlocks in O(1) amortized time.
  // - Streams open fenced code blocks directly into a persistent <code> node without rebuilding DOM or losing selection.
  function flushIncrementalMarkdown(item, refs) {
    const text = item.text || '';
    if (!item.streaming) {
      resetLiveCode(refs);
      const rem = text.slice(refs.committedOffset);
      if (rem) {
        refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(rem));
        refs.committedOffset = text.length;
      }
      if (refs.mdTail.innerHTML !== '') refs.mdTail.innerHTML = '';
      return;
    }

    // Fast path: currently streaming inside an open fenced code block.
    if (refs.liveCodeEl) {
      let scanPos = refs.liveCodeScanPos;
      let closedAt = -1;
      while (scanPos < text.length) {
        const nl = text.indexOf('\n', scanPos);
        if (nl === -1) break;
        const line = text.slice(scanPos, nl);
        const nextPos = nl + 1;
        if (isClosingFence(line, refs.liveCodeFenceLen)) {
          closedAt = nextPos;
          break;
        }
        scanPos = nextPos;
      }
      if (closedAt === -1) {
        refs.liveCodeScanPos = scanPos;
        appendLiveCodeDelta(text, refs, scanPos);
        return;
      }
      // Fence closed: commit the complete fenced block into mdBlocks and continue scanning any remainder.
      const chunk = text.slice(refs.committedOffset, closedAt);
      refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(chunk));
      refs.committedOffset = closedAt;
      refs.mdTail.innerHTML = '';
      resetLiveCode(refs);
    }

    const baseOffset = refs.committedOffset;
    const slice = text.slice(baseOffset);
    let pos = 0;
    let blockStart = 0;
    let hasContent = false;
    let inFence = false;
    let fenceLen = 0;
    let fenceLang = 'text';
    let fenceCodeAbsStart = 0;
    let committedDelta = 0;

    while (pos < slice.length) {
      const nl = slice.indexOf('\n', pos);
      if (nl === -1) break; // Incomplete trailing line stays in tail.
      const line = slice.slice(pos, nl);
      const nextPos = nl + 1;

      if (!inFence) {
        const open = matchOpenFence(line);
        if (open) {
          if (hasContent && pos > blockStart) {
            const pre = slice.slice(blockStart, pos);
            refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(pre));
          }
          committedDelta = pos;
          blockStart = pos;
          hasContent = false;
          inFence = true;
          fenceLen = open.len;
          fenceLang = open.lang;
          fenceCodeAbsStart = baseOffset + nextPos;
        } else if (line.trim() === '') {
          if (hasContent) {
            const chunk = slice.slice(blockStart, pos);
            refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(chunk));
            committedDelta = nextPos;
            blockStart = nextPos;
            hasContent = false;
          } else {
            committedDelta = nextPos;
            blockStart = nextPos;
          }
        } else {
          hasContent = true;
        }
      } else if (isClosingFence(line, fenceLen)) {
        const chunk = slice.slice(blockStart, nextPos);
        refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(chunk));
        committedDelta = nextPos;
        blockStart = nextPos;
        inFence = false;
        fenceLen = 0;
        hasContent = false;
      }
      pos = nextPos;
    }

    if (committedDelta > 0) {
      refs.committedOffset = baseOffset + committedDelta;
    }

    if (inFence) {
      createLiveCodeNode(refs, fenceLang, fenceLen, baseOffset + pos, fenceCodeAbsStart);
      appendLiveCodeDelta(text, refs, baseOffset + pos);
      return;
    }

    const tail = text.slice(refs.committedOffset);
    refs.mdTail.innerHTML = tail ? renderMarkdown(tail) : '';
  }

  function renderDiffHtml(diff) {
    return String(diff).replace(/\n$/, '').split('\n').map((line) => {
      let cls = 'diff-ctx';
      if (line.startsWith('+')) cls = 'diff-add';
      else if (line.startsWith('-')) cls = 'diff-del';
      return `<div class="diff-line ${cls}">${escHtml(line)}</div>`;
    }).join('');
  }

  // --- Scroll ---

  function isNearBottom() {
    const w = el.viewport;
    return w.scrollHeight - w.scrollTop - w.clientHeight < 64;
  }

  function scrollToBottom(force) {
    if (!force && !state.followTail) return;
    el.viewport.scrollTop = el.viewport.scrollHeight;
    el.jumpBtn.classList.remove('show');
  }

  el.viewport.addEventListener('scroll', () => {
    el.topbar.classList.toggle('scrolled', el.viewport.scrollTop > 8);
    state.followTail = isNearBottom();
    el.jumpBtn.classList.toggle('show', !state.followTail && state.items.size > 0);
  }, { passive: true });

  el.jumpBtn.addEventListener('click', () => {
    state.followTail = true;
    scrollToBottom(true);
  });

  el.transcript.addEventListener('click', (e) => {
    const copyBtn = e.target.closest('button[data-copy]');
    if (copyBtn) {
      const code = copyBtn.closest('.code-wrap')?.querySelector('pre code')?.textContent || '';
      navigator.clipboard?.writeText(code).then(() => {
        copyBtn.textContent = 'Copied';
        setTimeout(() => { copyBtn.textContent = 'Copy'; }, 1200);
      });
      return;
    }
    const copyCmdBtn = e.target.closest('button[data-copy-cmd]');
    if (copyCmdBtn) {
      const cmd = copyCmdBtn.closest('.cmd-block')?.querySelector('.cmd-pre')?.textContent || '';
      navigator.clipboard?.writeText(cmd).then(() => {
        copyCmdBtn.textContent = 'Copied';
        setTimeout(() => { copyCmdBtn.textContent = 'Copy'; }, 1200);
      });
      return;
    }
    const chip = e.target.closest('button[data-starter]');
    if (chip) {
      el.composer.value = chip.dataset.starter || '';
      autoSizeComposer();
      updateSendBtn();
      el.composer.focus();
    }
  });

  // --- Empty Hero & Cards ---

  function clearHero() {
    const h = el.transcript.querySelector('.hero');
    if (h) h.remove();
    el.viewport.classList.remove('empty-mode');
  }

  function renderHero() {
    el.viewport.classList.add('empty-mode');
    const repo = repoName(state.stats?.cwd);
    const toolsStr = state.tools.length ? state.tools.join(' · ') : 'ready';
    const starters = [
      'Summarize the architecture of this repository',
      'Review recent git changes for potential bugs',
      'Run the test suite and explain any failures',
    ];
    el.transcript.innerHTML =
      `<div class="hero">` +
      `<div class="hero-mark">π</div>` +
      `<h1>${escHtml(repo || 'pi-go')}</h1>` +
      `<p class="hero-sub">${escHtml(toolsStr)}</p>` +
      `<div class="hero-prompts">${starters.map((s) => `<button type="button" class="prompt-chip" data-starter="${escHtml(s)}">${escHtml(s)}</button>`).join('')}</div>` +
      `</div>`;
  }

  function repoName(cwd) {
    if (!cwd) return 'pi-go';
    const parts = cwd.replace(/\\/g, '/').replace(/\/+$/, '').split('/');
    return parts[parts.length - 1] || cwd;
  }

  function syncAssistantThought(item, refs) {
    const raw = item.thought || '';
    if (!raw) {
      refs.thoughtWrap.classList.add('is-hidden');
      return;
    }
    refs.thoughtWrap.classList.remove('is-hidden');
    refs.thoughtLabel.textContent = `Thought · ${raw.length} chars`;
    if (!refs.thoughtWrap.open) return;

    if (refs.thoughtRenderedLen < 0) {
      const trimmed = raw.trimStart();
      if (!trimmed) return;
      refs.thoughtBody.textContent = item.streaming ? trimmed : trimmed.trimEnd();
      refs.thoughtRenderedLen = raw.length;
      refs.thoughtTrimmedEnd = !item.streaming;
      return;
    }

    if (raw.length > refs.thoughtRenderedLen) {
      const delta = raw.slice(refs.thoughtRenderedLen);
      refs.thoughtBody.insertAdjacentText('beforeend', delta);
      refs.thoughtRenderedLen = raw.length;
      refs.thoughtTrimmedEnd = false;
    }
    if (!item.streaming && !refs.thoughtTrimmedEnd) {
      const cur = refs.thoughtBody.textContent || '';
      const trimmedEnd = cur.trimEnd();
      if (trimmedEnd.length !== cur.length) {
        refs.thoughtBody.textContent = trimmedEnd;
      }
      refs.thoughtTrimmedEnd = true;
    }
  }

  function syncAssistantTruncBadge(wrap, item, refs) {
    const truncated = !item.streaming && item.stopReason === 'length';
    if (truncated) {
      if (!refs.truncBadge) {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'trunc-badge';
        btn.textContent = 'Output truncated (max tokens) · Click to continue';
        btn.title = 'Fill "continue" in composer to resume';
        btn.addEventListener('click', () => setComposerDraft('continue'));
        wrap.appendChild(btn);
        refs.truncBadge = btn;
      }
    } else if (refs.truncBadge) {
      refs.truncBadge.remove();
      refs.truncBadge = null;
    }
  }

  function createCard(item) {
    if (item.text) item.text = item.text.replace(/\r\n/g, '\n');
    const wrap = document.createElement('div');
    wrap.dataset.id = item.id;
    const refs = {};

    if (item.kind === 'user') {
      wrap.className = 'msg-user';
      let html = '';
      if (item.text) html += `<div class="user-text">${escHtml(item.text)}</div>`;
      if (item.images?.length) {
        html += `<div class="img-badges">${item.images.map((img) => `<span class="img-badge">${escHtml(img)}</span>`).join('')}</div>`;
      }
      wrap.innerHTML = html;
    } else if (item.kind === 'assistant') {
      wrap.className = 'msg-assistant';
      wrap.innerHTML =
        `<details class="thought is-hidden"><summary>${ICON_CHEV}<span class="th-label"></span></summary><div class="thought-body"></div></details>` +
        `<div class="md"><div class="md-blocks"></div><div class="md-tail"></div></div>` +
        `<span class="stream-caret is-hidden"></span>`;
      refs.thoughtWrap = wrap.querySelector('details.thought');
      refs.thoughtWrap.open = state.showThinking;
      refs.thoughtLabel = refs.thoughtWrap.querySelector('.th-label');
      refs.thoughtBody = refs.thoughtWrap.querySelector('.thought-body');
      refs.thoughtRenderedLen = -1;
      refs.thoughtTrimmedEnd = false;
      refs.mdBlocks = wrap.querySelector('.md-blocks');
      refs.mdTail = wrap.querySelector('.md-tail');
      refs.caret = wrap.querySelector('.stream-caret');
      refs.committedOffset = 0;
      refs.liveCodeEl = null;
      refs.liveCodeFenceLen = 0;
      refs.liveCodeScanPos = 0;
      refs.liveCodeRendered = 0;
      refs.dirtyThought = false;
      refs.dirtyText = false;

      refs.thoughtWrap.addEventListener('toggle', () => {
        if (refs.thoughtWrap.open) {
          syncAssistantThought(item, refs);
        }
      });

      syncAssistantThought(item, refs);
      flushIncrementalMarkdown(item, refs);
      refs.caret.classList.toggle('is-hidden', !item.streaming);
      syncAssistantTruncBadge(wrap, item, refs);
    } else if (item.kind === 'tool') {
      populateToolCard(wrap, item, refs);
    } else if (item.kind === 'bash') {
      populateBashCard(wrap, item, refs);
    } else if (item.kind === 'compaction') {
      wrap.className = 'card-compact';
      const meta = [];
      if (item.compactMod?.length) meta.push(`Modified: ${item.compactMod.join(', ')}`);
      if (item.compactRead?.length) meta.push(`Read: ${item.compactRead.join(', ')}`);
      const head = document.createElement('div');
      head.className = 'compact-head';
      const reasonTag = item.compactReason ? ` (${item.compactReason})` : '';
      head.textContent = `Context compacted${reasonTag} · ~${fmtTokens(item.compactBefore)} tokens`;
      wrap.appendChild(head);
      if (meta.length) {
        const mDiv = document.createElement('div');
        mDiv.className = 'compact-meta';
        mDiv.innerHTML = meta.map(escHtml).join('<br>');
        wrap.appendChild(mDiv);
      }
      if (item.compactSummary) {
        const details = document.createElement('details');
        details.open = state.expandTools;
        details.innerHTML = '<summary>Checkpoint summary</summary>';
        const body = document.createElement('div');
        body.className = 'box-pre';
        details.appendChild(body);
        let hydrated = false;
        const hydrate = () => {
          if (hydrated) return;
          hydrated = true;
          body.textContent = item.compactSummary;
        };
        if (details.open) hydrate();
        details.addEventListener('toggle', () => { if (details.open) hydrate(); });
        wrap.appendChild(details);
      }
    } else if (item.kind === 'notice') {
      wrap.className = 'card-notice' + (item.isError ? ' err' : '');
      wrap.textContent = (item.isError ? 'error: ' : '') + (item.text || '');
    }

    attachCardActions(wrap, item);
    return { item, node: wrap, refs };
  }

  function buildCommandBlock(cmdText) {
    const block = document.createElement('div');
    block.className = 'cmd-block';
    block.innerHTML =
      `<div class="cmd-head"><span>command</span><button type="button" class="copy-btn" data-copy-cmd>Copy</button></div>`;
    const pre = document.createElement('pre');
    pre.className = 'cmd-pre';
    pre.textContent = cmdText;
    block.appendChild(pre);
    return block;
  }

  function toolMetaLabel(item) {
    if (!item.toolDone) return 'running';
    const mp = [];
    if (item.toolDiff) mp.push('diff');
    else if (item.isError && (!item.toolMeta || !item.toolMeta.startsWith('exit '))) mp.push('error');
    if (item.toolMeta) mp.push(item.toolMeta);
    return mp.join(' · ');
  }

  function toolStatusHtml(item) {
    if (!item.toolDone) return `<span class="spin"></span>`;
    return item.isError ? `<span class="st-err">✗</span>` : `<span class="st-ok">✓</span>`;
  }

  function hydrateToolBody(item, refs) {
    if (refs.bodyHydrated) return;
    refs.bodyHydrated = true;
    refs.body.innerHTML = '';
    refs.outputPre = null;
    refs.bodyKind = '';
    if (item.toolCmd) {
      refs.body.appendChild(buildCommandBlock(item.toolCmd));
    }
    if (item.toolDiff) {
      const diffWrap = document.createElement('div');
      diffWrap.className = 'diff-pre';
      diffWrap.innerHTML = renderDiffHtml(item.toolDiff);
      refs.body.appendChild(diffWrap);
      refs.bodyKind = 'diff';
    } else if (item.toolOutput) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre' + (item.isError ? ' err-text' : '');
      pre.textContent = item.toolOutput;
      refs.body.appendChild(pre);
      refs.outputPre = pre;
      refs.bodyKind = 'text';
    }
  }

  function populateToolCard(wrap, item, refs) {
    const hasBody = Boolean(item.toolCmd || item.toolDiff || item.toolOutput);
    const shouldOpen = state.expandTools || Boolean(item.toolDiff) || Boolean(item.isError) || (!item.toolDone && Boolean(item.toolOutput));

    const details = document.createElement('details');
    details.className = 'box-card' + (item.isError ? ' err-card' : '') + (item.toolReadOnly ? ' ro-card' : '');
    details.open = shouldOpen;
    details.innerHTML =
      `<summary>${ICON_CHEV}<span class="st-slot">${toolStatusHtml(item)}</span>` +
      `<span class="tool-name">${escHtml(item.toolName || 'tool')}</span>` +
      `<span class="tool-arg" title="${escHtml(item.toolCmd || item.toolArg || '')}">${escHtml(item.toolArg || '')}</span>` +
      `<span class="ro-tag${item.toolReadOnly ? '' : ' is-hidden'}" title="Read-only tool">ro</span>` +
      `<span class="meta-tag">${escHtml(toolMetaLabel(item))}</span></summary>`;

    const summary = details.firstElementChild;
    const body = document.createElement('div');
    body.className = 'box-body';
    if (!hasBody) body.classList.add('is-hidden');
    details.appendChild(body);

    refs.item = item;
    refs.body = body;
    refs.details = details;
    refs.statusSlot = summary.querySelector('.st-slot');
    refs.nameEl = summary.querySelector('.tool-name');
    refs.argEl = summary.querySelector('.tool-arg');
    refs.roTag = summary.querySelector('.ro-tag');
    refs.metaEl = summary.querySelector('.meta-tag');
    refs.outputPre = null;
    refs.bodyKind = '';
    refs.bodyHydrated = false;
    refs.userToggled = false;

    summary.addEventListener('click', () => { refs.userToggled = true; });
    summary.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') refs.userToggled = true;
    });

    if (hasBody && details.open) {
      hydrateToolBody(item, refs);
    }
    details.addEventListener('toggle', () => {
      const cur = refs.item;
      if (details.open && (cur.toolCmd || cur.toolDiff || cur.toolOutput)) {
        body.classList.remove('is-hidden');
        hydrateToolBody(cur, refs);
      }
    });

    wrap.innerHTML = '';
    wrap.appendChild(details);
  }

  function updateToolCardInPlace(rec) {
    const item = rec.item;
    const refs = rec.refs;
    refs.item = item;
    if (!refs.details) {
      populateToolCard(rec.node, item, refs);
      return;
    }

    refs.details.classList.toggle('err-card', Boolean(item.isError));
    refs.details.classList.toggle('ro-card', Boolean(item.toolReadOnly));
    refs.statusSlot.innerHTML = toolStatusHtml(item);
    refs.nameEl.textContent = item.toolName || 'tool';
    refs.argEl.textContent = item.toolArg || '';
    refs.argEl.title = item.toolCmd || item.toolArg || '';
    refs.roTag.classList.toggle('is-hidden', !item.toolReadOnly);
    refs.metaEl.textContent = toolMetaLabel(item);

    const hasBody = Boolean(item.toolCmd || item.toolDiff || item.toolOutput);
    refs.body.classList.toggle('is-hidden', !hasBody);

    // Respect manual expand/collapse; only auto-open errors/diffs when user hasn't toggled.
    if (!refs.userToggled && (item.toolDiff || item.isError)) {
      refs.details.open = true;
    }

    if (!refs.details.open) {
      // Defer final body render until the user opens the card.
      refs.bodyHydrated = false;
      refs.outputPre = null;
      refs.bodyKind = '';
      return;
    }

    if (!hasBody) {
      refs.body.innerHTML = '';
      refs.outputPre = null;
      refs.bodyKind = '';
      refs.bodyHydrated = true;
      return;
    }

    if (item.toolDiff) {
      const prevScroll = refs.body.scrollTop;
      refs.bodyHydrated = false;
      hydrateToolBody(item, refs);
      refs.body.scrollTop = prevScroll;
      return;
    }

    // Preserve existing <pre> DOM node and scroll position when updating text output in place.
    if (refs.bodyHydrated && refs.bodyKind === 'text' && refs.outputPre && item.toolOutput) {
      refs.outputPre.className = 'box-pre' + (item.isError ? ' err-text' : '');
      refs.outputPre.textContent = item.toolOutput;
      return;
    }

    const prevScroll = refs.body.scrollTop;
    refs.bodyHydrated = false;
    hydrateToolBody(item, refs);
    refs.body.scrollTop = prevScroll;
  }

  function bashStatusHtml(item) {
    if (!item.bashDone) return `<span class="spin"></span>`;
    if (item.isError || item.bashExitCode !== 0) return `<span class="st-err">exit ${item.bashExitCode}</span>`;
    if (item.bashCancelled) return `<span class="st-run">stopped</span>`;
    return `<span class="st-ok">✓</span>`;
  }

  function isBashError(item) {
    return Boolean(item.bashDone && (item.isError || item.bashExitCode !== 0));
  }

  function hasBashLongCmd(item) {
    return Boolean(item.bashCmd && (item.bashCmd.includes('\n') || item.bashCmd.length > 80));
  }

  function hydrateBashBody(item, refs) {
    if (refs.bodyHydrated) return;
    refs.bodyHydrated = true;
    refs.body.innerHTML = '';
    refs.outputPre = null;
    refs.spillEl = null;
    if (hasBashLongCmd(item)) {
      refs.body.appendChild(buildCommandBlock(item.bashCmd));
    }
    if (item.bashOutput) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre';
      pre.textContent = item.bashOutput;
      refs.body.appendChild(pre);
      refs.outputPre = pre;
    }
    if (item.bashTruncated && item.bashSpill) {
      const spill = document.createElement('div');
      spill.className = 'spill-note';
      spill.textContent = 'Full output: ' + item.bashSpill;
      refs.body.appendChild(spill);
      refs.spillEl = spill;
    }
  }

  function populateBashCard(wrap, item, refs) {
    const prefix = item.bashExcluded ? '!!' : '$';
    const scope = item.bashExcluded ? 'local' : 'context';
    const hasBody = Boolean(hasBashLongCmd(item) || item.bashOutput || (item.bashTruncated && item.bashSpill));

    const details = document.createElement('details');
    details.className = 'box-card' + (isBashError(item) ? ' err-card' : '');
    details.open = state.expandTools || !item.bashDone || isBashError(item);
    details.innerHTML =
      `<summary>${ICON_CHEV}<span class="st-slot">${bashStatusHtml(item)}</span>` +
      `<span class="bash-tag">${prefix}</span>` +
      `<span class="tool-arg" title="${escHtml(item.bashCmd || '')}">${escHtml(item.bashCmd || '')}</span>` +
      `<span class="meta-tag">${scope}</span></summary>`;

    const summary = details.firstElementChild;
    const body = document.createElement('div');
    body.className = 'box-body';
    if (!hasBody) body.classList.add('is-hidden');
    details.appendChild(body);

    refs.item = item;
    refs.body = body;
    refs.details = details;
    refs.statusSlot = summary.querySelector('.st-slot');
    refs.argEl = summary.querySelector('.tool-arg');
    refs.outputPre = null;
    refs.spillEl = null;
    refs.bodyHydrated = false;
    refs.userToggled = false;

    summary.addEventListener('click', () => { refs.userToggled = true; });
    summary.addEventListener('keydown', (e) => {
      if (e.key === 'Enter' || e.key === ' ') refs.userToggled = true;
    });

    if (hasBody && details.open) {
      hydrateBashBody(item, refs);
    }
    details.addEventListener('toggle', () => {
      const cur = refs.item;
      if (details.open && (hasBashLongCmd(cur) || cur.bashOutput || (cur.bashTruncated && cur.bashSpill))) {
        body.classList.remove('is-hidden');
        hydrateBashBody(cur, refs);
      }
    });

    wrap.innerHTML = '';
    wrap.appendChild(details);
  }

  function updateBashCardInPlace(rec) {
    const item = rec.item;
    const refs = rec.refs;
    refs.item = item;
    if (!refs.details) {
      populateBashCard(rec.node, item, refs);
      return;
    }

    const err = isBashError(item);
    refs.details.classList.toggle('err-card', err);
    refs.statusSlot.innerHTML = bashStatusHtml(item);
    refs.argEl.textContent = item.bashCmd || '';
    refs.argEl.title = item.bashCmd || '';

    const hasBody = Boolean(hasBashLongCmd(item) || item.bashOutput || (item.bashTruncated && item.bashSpill));
    refs.body.classList.toggle('is-hidden', !hasBody);

    if (!refs.userToggled && err) {
      refs.details.open = true;
    }

    if (!refs.details.open) {
      refs.bodyHydrated = false;
      refs.outputPre = null;
      refs.spillEl = null;
      return;
    }

    if (!hasBody) {
      refs.body.innerHTML = '';
      refs.outputPre = null;
      refs.spillEl = null;
      refs.bodyHydrated = true;
      return;
    }

    if (!refs.bodyHydrated) {
      hydrateBashBody(item, refs);
      return;
    }

    // Mutate output <pre> and optional spill note in place without disrupting scroll position.
    if (item.bashOutput) {
      if (!refs.outputPre) {
        const pre = document.createElement('pre');
        pre.className = 'box-pre';
        if (refs.spillEl) refs.body.insertBefore(pre, refs.spillEl);
        else refs.body.appendChild(pre);
        refs.outputPre = pre;
      }
      refs.outputPre.textContent = item.bashOutput;
    } else if (refs.outputPre) {
      refs.outputPre.remove();
      refs.outputPre = null;
    }

    if (item.bashTruncated && item.bashSpill) {
      if (!refs.spillEl) {
        const spill = document.createElement('div');
        spill.className = 'spill-note';
        refs.body.appendChild(spill);
        refs.spillEl = spill;
      }
      refs.spillEl.textContent = 'Full output: ' + item.bashSpill;
    } else if (refs.spillEl) {
      refs.spillEl.remove();
      refs.spillEl = null;
    }
  }

  function addItem(item) {
    clearHero();
    const rec = createCard(item);
    state.items.set(item.id, rec);
    el.transcript.appendChild(rec.node);
    if (item.kind === 'compaction') applyCompactedStyling();
    scheduleFrameFlush(true);
  }

  function applyCompactedStyling() {
    const all = allTranscriptItems();
    let lastCompactIdx = -1;
    for (let i = all.length - 1; i >= 0; i--) {
      if (all[i].kind === 'compaction') {
        lastCompactIdx = i;
        break;
      }
    }
    if (lastCompactIdx < 0) {
      for (const rec of state.items.values()) {
        rec.node.classList.remove('is-compacted');
      }
      return;
    }
    const comp = all[lastCompactIdx];
    let boundaryIdx = lastCompactIdx;
    if (comp.compactFirstKeptId) {
      const keptIdx = all.findIndex(
        (it) => it.entryId === comp.compactFirstKeptId || it.responseEntryId === comp.compactFirstKeptId
      );
      if (keptIdx >= 0 && keptIdx < lastCompactIdx) {
        boundaryIdx = keptIdx;
      }
    }
    const compactedIds = new Set();
    for (let i = 0; i < boundaryIdx; i++) {
      compactedIds.add(all[i].id);
    }
    for (const [id, rec] of state.items) {
      rec.node.classList.toggle('is-compacted', compactedIds.has(id));
    }
  }

  function flushToolOutput(rec) {
    const item = rec.item;
    const refs = rec.refs;
    const output = item.toolOutput || '';
    if (output && !item.toolDone && !item.toolReadOnly && !refs.autoOpened && !refs.userToggled && refs.details) {
      refs.autoOpened = true;
      refs.details.open = true;
    }
    if (refs.details?.open) {
      refs.body.classList.remove('is-hidden');
      if (!refs.bodyHydrated) hydrateToolBody(item, refs);
      if (!refs.outputPre && output) {
        const pre = document.createElement('pre');
        pre.className = 'box-pre' + (item.isError ? ' err-text' : '');
        refs.body.appendChild(pre);
        refs.outputPre = pre;
        refs.bodyKind = 'text';
      }
      if (refs.outputPre) refs.outputPre.textContent = output;
    }
  }

  function flushBashOutput(rec) {
    const item = rec.item;
    const refs = rec.refs;
    const output = item.bashOutput || '';
    if (refs.details?.open) {
      refs.body.classList.remove('is-hidden');
      if (!refs.bodyHydrated) hydrateBashBody(item, refs);
      if (!refs.outputPre && output) {
        const pre = document.createElement('pre');
        pre.className = 'box-pre';
        refs.body.appendChild(pre);
        refs.outputPre = pre;
      }
      if (refs.outputPre) refs.outputPre.textContent = output;
    }
  }

  function scheduleFrameFlush(wantScroll = true) {
    if (wantScroll) state.pendingScroll = true;
    if (state.rafScheduled) return;
    state.rafScheduled = true;
    requestAnimationFrame(() => {
      state.rafScheduled = false;
      for (const dirtyId of state.dirtyAssistants) {
        const rec = state.items.get(dirtyId);
        if (!rec) continue;
        if (rec.refs.dirtyThought) {
          rec.refs.dirtyThought = false;
          syncAssistantThought(rec.item, rec.refs);
        }
        if (rec.refs.dirtyText) {
          rec.refs.dirtyText = false;
          flushIncrementalMarkdown(rec.item, rec.refs);
        }
      }
      state.dirtyAssistants.clear();

      for (const toolId of state.dirtyTools) {
        const rec = state.items.get(toolId);
        if (rec) flushToolOutput(rec);
      }
      state.dirtyTools.clear();

      for (const bashId of state.dirtyBashes) {
        const rec = state.items.get(bashId);
        if (rec) flushBashOutput(rec);
      }
      state.dirtyBashes.clear();

      if (state.pendingScroll) {
        state.pendingScroll = false;
        scrollToBottom(false);
      }
    });
  }

  function scheduleAssistantFlush(id) {
    state.dirtyAssistants.add(id);
    scheduleFrameFlush(true);
  }

  function scheduleToolFlush(id) {
    state.dirtyTools.add(id);
    scheduleFrameFlush(true);
  }

  function scheduleBashFlush(id) {
    state.dirtyBashes.add(id);
    scheduleFrameFlush(true);
  }

  // --- Stats, RunState & Snapshot ---

  function lookupModelInfo(modelId) {
    const id = String(modelId || '').trim();
    const found = state.models.find((m) => m.id.toLowerCase() === id.toLowerCase());
    if (found) return found;
    const lower = id.toLowerCase();
    let thinkingStyle = 'budget';
    if (lower.includes('gemini-3') || lower.includes('gemini-4')) thinkingStyle = 'level';
    else if (lower.includes('gemini-2.0') || lower.includes('gemini-1.5')) thinkingStyle = 'none';
    return {
      id,
      description: 'Custom Gemini model',
      contextWindow: 1048576,
      thinkingStyle,
      allowDisable: !lower.includes('pro'),
    };
  }

  function syncThinkingOptions(modelId) {
    const info = lookupModelInfo(modelId);
    el.modelSelect.title = info.description
      ? `${info.description} · ${fmtTokens(info.contextWindow)} ctx`
      : (modelId || 'Gemini model');

    const noThinking = info.thinkingStyle === 'none';
    for (const opt of el.thinkingSelect.options) {
      opt.disabled = false;
      if (opt.value === 'off' && !info.allowDisable && !noThinking) {
        opt.disabled = true;
        opt.textContent = 'think:off (n/a)';
      } else if (opt.value === 'minimal' && info.thinkingStyle === 'level' && !info.allowDisable) {
        opt.textContent = 'think:minimal (→low)';
      } else {
        opt.textContent = `think:${opt.value}`;
      }
    }
    el.thinkingSelect.disabled = Boolean(state.runState.running) || noThinking;
    el.thinkingSelect.title = noThinking
      ? 'Thinking config is not used by this model'
      : (!info.allowDisable ? 'Thinking effort (Pro models cannot fully disable thinking)' : 'Thinking effort');
  }

  function shortModel(model) {
    if (!model) return '';
    return String(model)
      .replace(/^models\//i, '')
      .replace(/^gemini-/i, '')
      .replace(/-preview$/i, '');
  }

  function applyStats(st) {
    if (!st) return;
    state.stats = st;
    el.tbRepo.textContent = st.title || repoName(st.cwd);
    el.tbRepo.title = st.title ? `${st.title} · ${st.cwd}` : (st.cwd || '');
    el.tbSess.textContent = st.ephemeral
      ? 'ephemeral'
      : (st.sessionId ? `#${st.sessionId}` : '');
    if (!st.ephemeral && st.sessionPath) {
      el.tbSess.classList.add('copyable');
      el.tbSess.title = `${st.sessionPath} (${st.entryCount || 0} entries) — click to copy path`;
    } else {
      el.tbSess.classList.remove('copyable');
      el.tbSess.title = st.ephemeral ? 'Ephemeral session (not saved to disk)' : '';
    }
    if (st.parentId) {
      el.tbParent.textContent = `↳ #${st.parentId}`;
      el.tbParent.title = `Branched from session ${st.parentId} — click to open parent`;
      el.tbParent.classList.remove('is-hidden');
    } else {
      el.tbParent.classList.add('is-hidden');
    }
    el.sbCwd.textContent = st.cwd || '';
    el.sbCwd.title = st.cwd || '';

    const pctNum = st.contextWindow > 0 ? Math.min(100, (st.contextTokens * 100) / st.contextWindow) : 0;
    el.ctxPct.textContent = pctNum < 10 ? pctNum.toFixed(1) + '%' : Math.round(pctNum) + '%';
    el.ctxFill.style.width = pctNum.toFixed(1) + '%';
    el.ctxFill.className = 'ctx-fill' + (pctNum >= 80 ? ' high' : pctNum >= 60 ? ' warn' : '');
    el.ctxChip.title = `Context: ${fmtTokens(st.contextTokens)} / ${fmtTokens(st.contextWindow)} (${pctNum.toFixed(1)}%)`;

    const u = st.totalUsage || {};
    const usageParts = [
      `${fmtTokens(u.totalTokens)} tok`,
      `in ${fmtTokens(u.inputTokens)}`,
      `out ${fmtTokens(u.outputTokens)}`,
    ];
    if (u.thoughtTokens > 0) usageParts.push(`th ${fmtTokens(u.thoughtTokens)}`);
    if (u.cachedTokens > 0) {
      const cachePct = u.inputTokens > 0 ? Math.round((u.cachedTokens * 100) / u.inputTokens) : 0;
      usageParts.push(cachePct > 0 ? `cache ${cachePct}%` : `cache ${fmtTokens(u.cachedTokens)}`);
    }
    el.sbUsage.textContent = usageParts.join(' · ');
    el.sbUsage.title =
      `Total: ${(u.totalTokens || 0).toLocaleString()}\n` +
      `Input: ${(u.inputTokens || 0).toLocaleString()}` +
      (u.cachedTokens > 0 ? ` (${(u.cachedTokens || 0).toLocaleString()} cached)` : '') + '\n' +
      `Output: ${(u.outputTokens || 0).toLocaleString()}` +
      (u.thoughtTokens > 0 ? `\nThoughts: ${(u.thoughtTokens || 0).toLocaleString()}` : '');

    syncSelectValue(el.modelSelect, st.model);
    syncSelectValue(el.thinkingSelect, st.thinkingLevel);
    syncThinkingOptions(st.model);
  }

  function syncSelectValue(sel, val) {
    if (!val) return;
    if (![...sel.options].some((o) => o.value === val)) {
      const opt = document.createElement('option');
      opt.value = val;
      opt.textContent = val;
      const customOpt = sel.querySelector('option[value="__custom__"]');
      if (customOpt) sel.insertBefore(opt, customOpt);
      else sel.appendChild(opt);
    }
    sel.value = val;
  }

  function renderRunBannerText() {
    if (!state.runState.running) return;
    const secs = state.runState.startedAtMs
      ? Math.max(0, Math.floor((Date.now() - state.runState.startedAtMs) / 1000))
      : 0;
    let extra = '';
    if (state.runState.queuedCount > 0) {
      const preview = (state.runState.queuedPreview || '').replace(/\s+/g, ' ').slice(0, 34);
      extra = ` · queued(${state.runState.queuedCount}): "${preview}"`;
    }
    el.runBannerMsg.textContent = `${state.runState.runLabel || 'Working...'} · ${secs}s${extra}`;
  }

  function syncRunTimer(running) {
    if (running && !state.runTimer) {
      state.runTimer = setInterval(renderRunBannerText, 1000);
    } else if (!running && state.runTimer) {
      clearInterval(state.runTimer);
      state.runTimer = null;
    }
  }

  function applyRunState(rs) {
    const prevRunning = state.wasRunning;
    state.runState = rs || { running: false };
    const busy = Boolean(state.runState.running);
    state.wasRunning = busy;
    document.body.classList.toggle('is-running', busy);

    el.runBanner.classList.toggle('show', busy);
    el.modelSelect.disabled = busy;
    el.thinkingSelect.disabled = busy || lookupModelInfo(state.stats?.model).thinkingStyle === 'none';
    el.btnUndo.disabled = busy;
    el.btnFork.disabled = busy;
    el.btnCompact.disabled = busy;
    el.btnNew.disabled = busy;
    el.composer.placeholder = busy
      ? (state.runState.runningPrompt
        ? 'Steer while running (Enter to steer, Esc to stop)...'
        : 'Queue follow-up message (runs after current task)...')
      : 'Ask anything, /help, !cmd, @file...';
    renderRunBannerText();
    syncRunTimer(busy);
    updateSendBtn();

    // Only refresh the sidebar sessions list on run end if the current session is not
    // already pinned at the top with a preview (e.g. first turn or resumed older session).
    if (prevRunning && !busy) {
      const top = state.sessions[0];
      const alreadyPinned = Boolean(top && top.current && top.preview);
      if (!alreadyPinned) {
        state.sessionsDirty = true;
        maybeLoadSessions();
      }
    }
  }

  function renderOlderBanner() {
    if (state.olderItems.length === 0) {
      if (state.olderBanner) {
        state.olderBanner.remove();
        state.olderBanner = null;
      }
      return null;
    }
    if (!state.olderBanner) {
      const wrap = document.createElement('div');
      wrap.className = 'load-older-wrap';
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'load-older-btn';
      btn.addEventListener('click', loadOlderBatch);
      wrap.appendChild(btn);
      state.olderBanner = wrap;
    }
    const nextBatch = Math.min(SNAPSHOT_OLDER_BATCH, state.olderItems.length);
    state.olderBanner.firstChild.textContent =
      `↑ Load ${nextBatch} earlier items (${state.olderItems.length} hidden)`;
    return state.olderBanner;
  }

  function loadOlderBatch() {
    if (state.olderItems.length === 0) return;
    const prevHeight = el.viewport.scrollHeight;
    const prevTop = el.viewport.scrollTop;

    const start = Math.max(0, state.olderItems.length - SNAPSHOT_OLDER_BATCH);
    const batch = state.olderItems.splice(start);
    const frag = document.createDocumentFragment();
    for (const item of batch) {
      const rec = createCard(item);
      state.items.set(item.id, rec);
      frag.appendChild(rec.node);
    }

    const banner = state.olderBanner;
    if (banner && banner.parentNode === el.transcript) {
      banner.after(frag);
    } else {
      el.transcript.prepend(frag);
    }
    renderOlderBanner();
    applyCompactedStyling();

    el.viewport.scrollTop = prevTop + (el.viewport.scrollHeight - prevHeight);
  }

  function applySnapshot(snap) {
    state.models = snap.models || [];
    state.thinkingLevels = snap.thinkingLevels || [];
    state.commands = snap.commands || [];
    state.tools = snap.tools || [];

    el.modelSelect.innerHTML =
      state.models
        .map((m) => {
          const tip = `${m.description || m.id} (${fmtTokens(m.contextWindow)} ctx)`;
          return `<option value="${escHtml(m.id)}" title="${escHtml(tip)}">${escHtml(m.id)}</option>`;
        })
        .join('') +
      `<option value="__custom__">Custom model ID...</option>`;
    el.thinkingSelect.innerHTML = state.thinkingLevels
      .map((l) => `<option value="${escHtml(l)}">think:${escHtml(l)}</option>`)
      .join('');

    const sessionChanged = (snap.stats?.sessionId || '') !== state.lastSessionId;
    state.lastSessionId = snap.stats?.sessionId || '';
    applyStats(snap.stats);

    const visibleItems = snap.items || [];
    state.items.clear();
    state.dirtyAssistants.clear();
    state.dirtyTools.clear();
    state.dirtyBashes.clear();
    state.pendingScroll = false;
    state.olderItems = [];
    state.olderBanner = null;
    el.transcript.innerHTML = '';
    if (visibleItems.length === 0) {
      renderHero();
    } else {
      clearHero();
      let mountItems = visibleItems;
      if (visibleItems.length > SNAPSHOT_WINDOW_THRESHOLD) {
        const cut = visibleItems.length - SNAPSHOT_INITIAL_TAIL;
        state.olderItems = visibleItems.slice(0, cut);
        mountItems = visibleItems.slice(cut);
      }
      const frag = document.createDocumentFragment();
      if (state.olderItems.length > 0) {
        frag.appendChild(renderOlderBanner());
      }
      for (const item of mountItems) {
        const rec = createCard(item);
        state.items.set(item.id, rec);
        frag.appendChild(rec.node);
      }
      el.transcript.appendChild(frag);
      applyCompactedStyling();
      scrollToBottom(true);
    }

    applyRunState(snap.runState);
    if (state.pendingFocusEntryId) {
      const target = state.pendingFocusEntryId;
      state.pendingFocusEntryId = '';
      focusEntryById(target);
    }
    if (state.find.open && state.find.query) {
      runFind(false);
    }
    if (!state.sessionsLoaded || sessionChanged) {
      state.sessionsDirty = true;
      maybeLoadSessions();
    }
  }

  // --- In-Transcript Find (Ctrl+F) & Entry Focus ---

  function clearSearchFocus() {
    if (state.focusedNode) {
      state.focusedNode.classList.remove('search-focus');
      state.focusedNode = null;
    }
  }

  function revealItemById(itemId) {
    if (state.items.has(itemId)) return state.items.get(itemId);
    const idx = state.olderItems.findIndex((it) => it.id === itemId);
    if (idx < 0) return null;

    // Mount all older items from idx upward so the target enters the DOM cleanly.
    const prevHeight = el.viewport.scrollHeight;
    const prevTop = el.viewport.scrollTop;
    const batch = state.olderItems.splice(idx);
    const frag = document.createDocumentFragment();
    for (const item of batch) {
      const rec = createCard(item);
      state.items.set(item.id, rec);
      frag.appendChild(rec.node);
    }
    const banner = state.olderBanner;
    if (banner && banner.parentNode === el.transcript) {
      banner.after(frag);
    } else {
      el.transcript.prepend(frag);
    }
    renderOlderBanner();
    applyCompactedStyling();
    el.viewport.scrollTop = prevTop + (el.viewport.scrollHeight - prevHeight);
    return state.items.get(itemId) || null;
  }

  function focusRecord(rec, opts = {}) {
    if (!rec) return;
    clearSearchFocus();
    if (opts.openThought && rec.refs.thoughtWrap) {
      rec.refs.thoughtWrap.open = true;
    }
    if (opts.openBox && rec.refs.details) {
      rec.refs.details.open = true;
    }
    if (opts.openBox && rec.item.kind === 'compaction') {
      const det = rec.node.querySelector('details');
      if (det) det.open = true;
    }
    rec.node.classList.add('card-host', 'search-focus');
    state.focusedNode = rec.node;
    state.followTail = false;
    rec.node.scrollIntoView({ behavior: 'smooth', block: 'center' });
  }

  function focusEntryById(entryId) {
    if (!entryId) return;
    for (const rec of state.items.values()) {
      if (rec.item.entryId === entryId || rec.item.responseEntryId === entryId) {
        focusRecord(rec, { openBox: rec.item.kind === 'tool' || rec.item.kind === 'bash' || rec.item.kind === 'compaction' });
        return;
      }
    }
    const older = state.olderItems.find((it) => it.entryId === entryId || it.responseEntryId === entryId);
    if (older) {
      const rec = revealItemById(older.id);
      focusRecord(rec, { openBox: older.kind === 'tool' || older.kind === 'bash' || older.kind === 'compaction' });
    }
  }

  function allTranscriptItems() {
    const out = [...state.olderItems];
    for (const child of el.transcript.children) {
      const id = child.dataset?.id;
      if (!id) continue;
      const rec = state.items.get(id);
      if (rec) out.push(rec.item);
    }
    return out;
  }

  function matchItemFields(item, q) {
    const has = (s) => Boolean(s) && String(s).toLowerCase().includes(q);
    if (item.kind === 'user' || item.kind === 'notice') {
      return has(item.text) ? {} : null;
    }
    if (item.kind === 'assistant') {
      const inText = has(item.text);
      const inThought = has(item.thought);
      if (inText || inThought) return { openThought: !inText && inThought };
      return null;
    }
    if (item.kind === 'tool') {
      const inHead = has(item.toolName) || has(item.toolArg);
      const inBody = has(item.toolCmd) || has(item.toolOutput) || has(item.toolDiff);
      if (inHead || inBody) return { openBox: inBody };
      return null;
    }
    if (item.kind === 'bash') {
      const inHead = has(item.bashCmd);
      const inBody = has(item.bashOutput);
      if (inHead || inBody) return { openBox: inBody };
      return null;
    }
    if (item.kind === 'compaction') {
      if (has(item.compactSummary)) return { openBox: true };
      return null;
    }
    return null;
  }

  function openFindBar() {
    state.find.open = true;
    el.findBar.classList.remove('is-hidden');
    el.findInput.focus();
    el.findInput.select();
    if (el.findInput.value) runFind(false);
  }

  function closeFindBar() {
    state.find.open = false;
    state.find.matches = [];
    state.find.index = -1;
    el.findBar.classList.add('is-hidden');
    el.findCount.textContent = '';
    clearSearchFocus();
    el.composer.focus();
  }

  function runFind(jump = true) {
    const q = el.findInput.value.trim().toLowerCase();
    state.find.query = q;
    state.find.matches = [];
    state.find.index = -1;
    if (!q) {
      el.findCount.textContent = '';
      clearSearchFocus();
      return;
    }
    for (const item of allTranscriptItems()) {
      const hit = matchItemFields(item, q);
      if (hit) state.find.matches.push({ id: item.id, opts: hit });
    }
    if (state.find.matches.length === 0) {
      el.findCount.textContent = '0 / 0';
      clearSearchFocus();
      return;
    }
    state.find.index = state.find.matches.length - 1; // start from most recent match
    el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
    if (jump) jumpToFindMatch();
  }

  function jumpToFindMatch() {
    const m = state.find.matches[state.find.index];
    if (!m) return;
    el.findCount.textContent = `${state.find.index + 1} / ${state.find.matches.length}`;
    const rec = revealItemById(m.id);
    focusRecord(rec, m.opts);
  }

  function stepFind(delta) {
    const n = state.find.matches.length;
    if (!n) return;
    state.find.index = (state.find.index + delta + n) % n;
    jumpToFindMatch();
  }

  el.btnFind.addEventListener('click', () => (state.find.open ? closeFindBar() : openFindBar()));
  el.findClose.addEventListener('click', closeFindBar);
  el.findPrev.addEventListener('click', () => stepFind(-1));
  el.findNext.addEventListener('click', () => stepFind(1));
  el.findInput.addEventListener('input', () => runFind(true));
  el.findInput.addEventListener('keydown', (e) => {
    if (e.key === 'Escape') { e.preventDefault(); closeFindBar(); return; }
    if (e.key === 'Enter') { e.preventDefault(); stepFind(e.shiftKey ? -1 : 1); }
  });

  // --- Sessions Sidebar, Management & Full-Text Search ---

  async function apiMethod(method, path, body) {
    const opts = { method, credentials: 'same-origin' };
    if (body !== undefined) {
      opts.headers = { 'Content-Type': 'application/json' };
      opts.body = JSON.stringify(body);
    }
    const res = await fetch(path, opts);
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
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

  function renderSidebarList() {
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

  function triggerSidebarSearch() {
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

  el.sbSearch.addEventListener('input', triggerSidebarSearch);
  el.sbSearchClear.addEventListener('click', () => {
    el.sbSearch.value = '';
    triggerSidebarSearch();
    el.sbSearch.focus();
  });

  el.tbSess.addEventListener('click', () => {
    const p = state.stats?.sessionPath;
    if (!p || state.stats?.ephemeral) return;
    navigator.clipboard?.writeText(p).then(() => showToast('Copied session path'));
  });

  el.tbParent.addEventListener('click', async () => {
    const pid = state.stats?.parentId;
    if (!pid || state.runState.running) return;
    try {
      await apiPost('/api/sessions/switch', { ref: pid });
    } catch (err) {
      showToast(err.message);
    }
  });

  async function maybeLoadSessions() {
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

  // --- API & SSE ---

  async function apiPost(path, body) {
    const res = await fetch(path, {
      method: 'POST',
      credentials: 'same-origin',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(body || {}),
    });
    const data = await res.json().catch(() => ({}));
    if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
    return data;
  }

  async function submitInput(rawText, pendingImgs) {
    try {
      let data;
      if (pendingImgs && pendingImgs.length > 0) {
        const fd = new FormData();
        fd.append('text', rawText);
        for (const img of pendingImgs) {
          fd.append('images', img.file, img.name);
        }
        const res = await fetch('/api/input', {
          method: 'POST',
          credentials: 'same-origin',
          body: fd,
        });
        data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      } else {
        data = await apiPost('/api/input', { text: rawText });
      }
      return { ok: true, status: data?.status || 'ok' };
    } catch (err) {
      showToast(err.message);
      return { ok: false, status: 'error' };
    }
  }

  function setConnBanner(show, msg, isErr, showBtn) {
    el.connBanner.classList.toggle('show', show);
    el.connBanner.classList.toggle('err', Boolean(isErr));
    if (msg) el.connBannerText.textContent = msg;
    el.btnReconnect.classList.toggle('is-hidden', !showBtn);
  }

  async function diagnoseDisconnect() {
    if (state.connProbePending || state.serverStopped) return;
    state.connProbePending = true;
    try {
      const res = await fetch('/api/ping', { credentials: 'same-origin' });
      if (res.status === 401 || res.status === 403) {
        if (es) es.close();
        setConnBanner(true, 'Session token changed or unauthorized — open the latest URL printed by pi.', true, false);
        return;
      }
    } catch (_) {
      setConnBanner(true, 'Connection lost — waiting for pi server to come back...', false, true);
    } finally {
      state.connProbePending = false;
    }
  }

  let es = null;
  function connectSSE() {
    if (es) es.close();
    state.serverStopped = false;
    el.connDot.className = 'conn-dot';
    es = new EventSource('/api/events');

    es.onopen = () => {
      el.connDot.className = 'conn-dot live';
      setConnBanner(false);
    };
    es.onerror = () => {
      el.connDot.className = 'conn-dot error';
      diagnoseDisconnect();
    };

    es.addEventListener('snapshot', (e) => {
      el.connDot.className = 'conn-dot live';
      setConnBanner(false);
      applySnapshot(JSON.parse(e.data));
    });
    es.addEventListener('toast', (e) => {
      const { message } = JSON.parse(e.data);
      if (message) showToast(message);
    });
    es.addEventListener('item_add', (e) => {
      const { item } = JSON.parse(e.data);
      if (item) addItem(item);
    });
    es.addEventListener('item_entry_id', (e) => {
      const { id, entryId } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec || !entryId) return;
      rec.item.entryId = entryId;
      attachCardActions(rec.node, rec.item);
    });
    es.addEventListener('sessions_changed', () => {
      state.sessionsDirty = true;
      maybeLoadSessions();
    });
    es.addEventListener('assistant_delta', (e) => {
      const { id, kind, delta } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      const norm = String(delta || '').replace(/\r\n/g, '\n');
      if (kind === 'thought') {
        rec.item.thought = (rec.item.thought || '') + norm;
        rec.refs.dirtyThought = true;
      } else {
        rec.item.text = (rec.item.text || '') + norm;
        rec.refs.dirtyText = true;
      }
      scheduleAssistantFlush(id);
    });
    es.addEventListener('assistant_end', (e) => {
      const { id, entryId, stopReason } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      state.dirtyAssistants.delete(id);
      rec.item.streaming = false;
      if (entryId) rec.item.entryId = entryId;
      if (stopReason) rec.item.stopReason = stopReason;
      rec.refs.dirtyThought = false;
      rec.refs.dirtyText = false;
      syncAssistantThought(rec.item, rec.refs);
      flushIncrementalMarkdown(rec.item, rec.refs);
      if (rec.refs.caret) rec.refs.caret.classList.add('is-hidden');
      syncAssistantTruncBadge(rec.node, rec.item, rec.refs);
      attachCardActions(rec.node, rec.item);
      scheduleFrameFlush(true);
    });
    es.addEventListener('tool_update', (e) => {
      const { id, output } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      rec.item.toolOutput = output;
      scheduleToolFlush(id);
    });
    es.addEventListener('tool_end', (e) => {
      const { item } = JSON.parse(e.data);
      const rec = state.items.get(item.id);
      if (!rec) { addItem(item); return; }
      state.dirtyTools.delete(item.id);
      rec.item = item;
      updateToolCardInPlace(rec);
      scheduleFrameFlush(true);
    });
    es.addEventListener('bash_update', (e) => {
      const { id, output } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      rec.item.bashOutput = output;
      scheduleBashFlush(id);
    });
    es.addEventListener('bash_end', (e) => {
      const { item } = JSON.parse(e.data);
      const rec = state.items.get(item.id);
      if (!rec) { addItem(item); return; }
      state.dirtyBashes.delete(item.id);
      rec.item = item;
      updateBashCardInPlace(rec);
      attachCardActions(rec.node, rec.item);
      scheduleFrameFlush(true);
    });
    es.addEventListener('stats', (e) => applyStats(JSON.parse(e.data)));
    es.addEventListener('run_state', (e) => applyRunState(JSON.parse(e.data)));
    es.addEventListener('restore_draft', (e) => {
      const { text, droppedImages } = JSON.parse(e.data);
      if (text) {
        const cur = el.composer.value;
        el.composer.value = cur.trim() ? `${text}\n${cur}` : text;
        autoSizeComposer();
        updateSendBtn();
      }
      if (Array.isArray(droppedImages) && droppedImages.length > 0) {
        showToast(`Unsent image(s) not restored — please re-attach: ${droppedImages.join(', ')}`);
      }
    });
    es.addEventListener('shutdown', (e) => {
      const { reason } = JSON.parse(e.data);
      state.serverStopped = true;
      syncRunTimer(false);
      el.connDot.className = 'conn-dot error';
      setConnBanner(true, reason || 'pi server stopped.', false, false);
      es.close();
    });
  }

  el.btnReconnect.addEventListener('click', () => connectSSE());

  // --- Controls ---

  async function switchToModel(modelId, prev) {
    const id = String(modelId || '').trim();
    if (!id) {
      if (prev) syncSelectValue(el.modelSelect, prev);
      return;
    }
    try {
      await apiPost('/api/config', { model: id });
      showToast(`Model: ${id}`);
    } catch (err) {
      if (prev) syncSelectValue(el.modelSelect, prev);
      showToast(err.message);
    }
  }

  el.modelSelect.addEventListener('change', async () => {
    const prev = state.stats?.model;
    const chosen = el.modelSelect.value;
    if (chosen === '__custom__') {
      if (prev) syncSelectValue(el.modelSelect, prev);
      openModal({
        title: 'Custom Gemini model',
        body: 'Enter any Gemini model ID (e.g. gemini-2.5-pro-preview-06-05 or a fine-tuned model ID).',
        input: {
          value: prev || '',
          placeholder: 'gemini-...',
          onSubmit: (val) => switchToModel(val, prev),
        },
        buttons: [
          { label: 'Cancel' },
          { label: 'Switch', variant: 'primary', onClick: (val) => switchToModel(val, prev) },
        ],
      });
      return;
    }
    await switchToModel(chosen, prev);
  });
  el.thinkingSelect.addEventListener('change', async () => {
    const prev = state.stats?.thinkingLevel;
    try {
      await apiPost('/api/config', { thinking: el.thinkingSelect.value });
      showToast(`Thinking: ${el.thinkingSelect.value}`);
    } catch (err) {
      if (prev) syncSelectValue(el.thinkingSelect, prev);
      showToast(err.message);
    }
  });

  el.btnThink.addEventListener('click', () => {
    state.showThinking = !state.showThinking;
    el.btnThink.classList.toggle('active', state.showThinking);
    el.transcript.querySelectorAll('details.thought').forEach((d) => { d.open = state.showThinking; });
  });
  el.btnExpand.addEventListener('click', () => {
    state.expandTools = !state.expandTools;
    el.btnExpand.classList.toggle('active', state.expandTools);
    for (const rec of state.items.values()) {
      if (rec.refs) rec.refs.userToggled = false;
    }
    el.transcript.querySelectorAll('details.box-card, .card-compact details').forEach((d) => { d.open = state.expandTools; });
  });

  el.btnUndo.addEventListener('click', () => submitInput('/undo'));
  el.btnFork.addEventListener('click', () => submitInput('/fork'));
  el.btnCompact.addEventListener('click', () => submitInput('/compact'));
  el.btnNew.addEventListener('click', () => submitInput('/new'));
  el.stopBtn.addEventListener('click', () => apiPost('/api/cancel', {}).catch(() => {}));

  // --- Image Attachments (zero-copy ObjectURL + multipart/form-data) ---

  function addImageFiles(fileList) {
    for (const file of fileList) {
      if (!/^image\/(png|jpeg|jpg|webp|gif)$/i.test(file.type)) continue;
      if (file.size > 15 * 1024 * 1024) {
        showToast(`Skipped ${file.name}: exceeds 15MB limit`);
        continue;
      }
      state.pendingImages.push({
        file,
        name: file.name || `image-${Date.now()}.png`,
        previewUrl: URL.createObjectURL(file),
      });
    }
    renderPendingImages();
    updateSendBtn();
  }

  function revokeImages(imgs) {
    for (const img of imgs) {
      if (img.previewUrl) URL.revokeObjectURL(img.previewUrl);
    }
  }

  function renderPendingImages() {
    el.pendingImgs.innerHTML = '';
    state.pendingImages.forEach((img, idx) => {
      const chip = document.createElement('div');
      chip.className = 'img-chip';
      const thumb = document.createElement('img');
      thumb.src = img.previewUrl;
      thumb.alt = '';
      const nameSpan = document.createElement('span');
      nameSpan.textContent = img.name;
      const rm = document.createElement('button');
      rm.type = 'button';
      rm.title = 'Remove';
      rm.textContent = '×';
      rm.addEventListener('click', () => {
        const [removed] = state.pendingImages.splice(idx, 1);
        if (removed) revokeImages([removed]);
        renderPendingImages();
        updateSendBtn();
      });
      chip.append(thumb, nameSpan, rm);
      el.pendingImgs.appendChild(chip);
    });
  }

  el.attachBtn.addEventListener('click', () => el.filePicker.click());
  el.filePicker.addEventListener('change', () => {
    if (el.filePicker.files?.length) addImageFiles(el.filePicker.files);
    el.filePicker.value = '';
  });
  el.composer.addEventListener('paste', (e) => {
    const files = [...(e.clipboardData?.items || [])]
      .filter((it) => it.kind === 'file' && it.type.startsWith('image/'))
      .map((it) => it.getAsFile())
      .filter(Boolean);
    if (files.length) {
      e.preventDefault();
      addImageFiles(files);
    }
  });
  el.composerCard.addEventListener('dragover', (e) => {
    e.preventDefault();
    el.composerCard.classList.add('drag');
  });
  el.composerCard.addEventListener('dragleave', () => el.composerCard.classList.remove('drag'));
  el.composerCard.addEventListener('drop', (e) => {
    e.preventDefault();
    el.composerCard.classList.remove('drag');
    if (e.dataTransfer?.files?.length) addImageFiles(e.dataTransfer.files);
  });

  // --- Autocomplete (/slash & @file with AbortController) ---

  function closeAC() {
    if (state.acAbort) {
      state.acAbort.abort();
      state.acAbort = null;
    }
    state.ac.open = false;
    state.ac.items = [];
    el.acMenu.classList.remove('open');
  }

  function renderAC() {
    if (!state.ac.open || !state.ac.items.length) { closeAC(); return; }
    el.acMenu.innerHTML = '';
    const frag = document.createDocumentFragment();
    state.ac.items.forEach((it, idx) => {
      const row = document.createElement('div');
      row.className = 'ac-item' + (idx === state.ac.selected ? ' selected' : '');
      row.innerHTML = `<span>${escHtml(it.label)}</span><span class="ac-desc">${escHtml(it.desc || '')}</span>`;
      row.addEventListener('mousedown', (e) => {
        e.preventDefault();
        acceptAC(idx);
      });
      frag.appendChild(row);
    });
    el.acMenu.appendChild(frag);
    el.acMenu.classList.add('open');
    el.acMenu.querySelector('.selected')?.scrollIntoView({ block: 'nearest' });
  }

  function acceptAC(idx) {
    const chosen = state.ac.items[idx ?? state.ac.selected];
    if (!chosen) return;
    const v = el.composer.value;
    const rep = chosen.insert + (chosen.addSpace ? ' ' : '');
    el.composer.value = v.slice(0, state.ac.start) + rep + v.slice(state.ac.end);
    const pos = state.ac.start + rep.length;
    el.composer.setSelectionRange(pos, pos);
    closeAC();
    autoSizeComposer();
    updateSendBtn();
  }

  function updateAC() {
    clearTimeout(state.acTimer);
    if (state.acAbort) {
      state.acAbort.abort();
      state.acAbort = null;
    }
    const pos = el.composer.selectionStart;
    const before = el.composer.value.slice(0, pos);

    if (before.startsWith('/') && !before.includes('\n')) {
      const sp = before.indexOf(' ');
      if (sp === -1) {
        const q = before.slice(1).toLowerCase();
        const items = state.commands
          .filter((c) => !q || c.name.startsWith(q))
          .map((c) => ({
            label: c.usage || ('/' + c.name),
            desc: c.description,
            insert: '/' + c.name,
            addSpace: Boolean(c.hasArgs),
          }));
        state.ac = { open: items.length > 0, items, selected: 0, start: 0, end: pos };
        renderAC();
        return;
      }
      const cmd = before.slice(1, sp).toLowerCase();
      const argStart = sp + 1;
      const arg = before.slice(argStart).trimStart();
      if (!arg.includes(' ')) {
        const q = arg.toLowerCase();
        let items = [];
        if (cmd === 'model') {
          items = state.models
            .filter((m) => !q || m.id.toLowerCase().includes(q))
            .map((m) => ({
              label: m.id,
              desc: m.contextWindow ? `${m.description} (${fmtTokens(m.contextWindow)})` : m.description,
              insert: m.id,
              addSpace: false,
            }));
        } else if (cmd === 'thinking') {
          items = state.thinkingLevels
            .filter((l) => !q || l.startsWith(q))
            .map((l) => ({ label: l, desc: 'thinking effort', insert: l, addSpace: false }));
        }
        state.ac = { open: items.length > 0, items, selected: 0, start: argStart, end: pos };
        renderAC();
        return;
      }
    }

    const m = before.match(/(^|\s)@([^\s]*)$/);
    if (m) {
      const query = m[2].replace(/^"/, '');
      const tokStart = pos - m[2].length - 1;
      const seq = ++state.acSeq;
      state.acTimer = setTimeout(async () => {
        const ctrl = new AbortController();
        state.acAbort = ctrl;
        try {
          const res = await fetch('/api/files?q=' + encodeURIComponent(query), {
            credentials: 'same-origin',
            signal: ctrl.signal,
          });
          if (!res.ok || seq !== state.acSeq) return;
          const { files } = await res.json();
          if (seq !== state.acSeq || el.composer.selectionStart !== pos) return;
          const items = (files || []).map((p) => ({
            label: p,
            desc: '',
            insert: p.includes(' ') ? `@"${p}"` : `@${p}`,
            addSpace: true,
          }));
          state.ac = { open: items.length > 0, items, selected: 0, start: tokStart, end: pos };
          renderAC();
        } catch (_) {}
      }, 70);
      return;
    }

    closeAC();
  }

  // --- Composer ---

  function autoSizeComposer() {
    if (supportsFieldSizing) return;
    el.composer.style.height = 'auto';
    el.composer.style.height = Math.min(220, Math.max(46, el.composer.scrollHeight)) + 'px';
  }

  function updateSendBtn() {
    const hasContent = Boolean(el.composer.value.trim() || state.pendingImages.length);
    el.sendBtn.classList.toggle('muted', !hasContent);
    el.sendBtn.title = state.runState.running
      ? (state.runState.runningPrompt ? 'Queue steering (Enter)' : 'Queue follow-up (Enter)')
      : 'Send (Enter)';
  }

  async function doSend() {
    if (state.submitting) return;
    const rawValue = el.composer.value;
    const text = rawValue.trim();
    const savedImgs = [...state.pendingImages];
    if (!text && !savedImgs.length) return;

    state.submitting = true;
    state.historyIdx = -1;
    state.draft = '';
    el.composer.value = '';
    state.pendingImages = [];
    renderPendingImages();
    closeAC();
    autoSizeComposer();
    updateSendBtn();
    state.followTail = true;

    const res = await submitInput(text, savedImgs);
    state.submitting = false;
    if (!res.ok || res.status === 'busy') {
      // Restore composer draft + attachments (keeping ObjectURLs alive) on errors or busy rejection.
      el.composer.value = el.composer.value ? `${rawValue}\n${el.composer.value}` : rawValue;
      state.pendingImages = [...savedImgs, ...state.pendingImages];
      renderPendingImages();
      autoSizeComposer();
      updateSendBtn();
      el.composer.focus();
      return;
    }
    revokeImages(savedImgs);
    if (text && (state.history.length === 0 || state.history[state.history.length - 1] !== text)) {
      state.history.push(text);
      if (state.history.length > 100) state.history.shift();
    }
  }

  el.composer.addEventListener('input', () => {
    autoSizeComposer();
    updateSendBtn();
    updateAC();
  });

  el.composer.addEventListener('keydown', (e) => {
    if (state.ac.open) {
      if (e.key === 'ArrowDown') {
        e.preventDefault();
        state.ac.selected = (state.ac.selected + 1) % state.ac.items.length;
        renderAC();
        return;
      }
      if (e.key === 'ArrowUp') {
        e.preventDefault();
        state.ac.selected = (state.ac.selected - 1 + state.ac.items.length) % state.ac.items.length;
        renderAC();
        return;
      }
      if (e.key === 'Tab') {
        e.preventDefault();
        acceptAC();
        return;
      }
      if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
        const chosen = state.ac.items[state.ac.selected];
        const currentTok = el.composer.value.slice(state.ac.start, state.ac.end);
        if (chosen && chosen.insert !== currentTok) {
          e.preventDefault();
          acceptAC();
          return;
        }
        closeAC();
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        closeAC();
        return;
      }
    }

    if (e.key === 'Escape') {
      if (state.runState.running) {
        e.preventDefault();
        apiPost('/api/cancel', {}).catch(() => {});
      }
      return;
    }

    if (e.key === 'Enter' && !e.shiftKey && !e.isComposing) {
      e.preventDefault();
      doSend();
      return;
    }

    if (e.key === 'ArrowUp' && el.composer.selectionStart === 0 && el.composer.selectionEnd === 0 && state.history.length) {
      e.preventDefault();
      if (state.historyIdx === -1) {
        state.draft = el.composer.value;
        state.historyIdx = state.history.length - 1;
      } else if (state.historyIdx > 0) {
        state.historyIdx--;
      }
      el.composer.value = state.history[state.historyIdx];
      autoSizeComposer();
      updateSendBtn();
      return;
    }

    if (e.key === 'ArrowDown' && state.historyIdx !== -1 && el.composer.selectionStart === el.composer.value.length) {
      e.preventDefault();
      if (state.historyIdx < state.history.length - 1) {
        state.historyIdx++;
        el.composer.value = state.history[state.historyIdx];
      } else {
        state.historyIdx = -1;
        el.composer.value = state.draft;
      }
      autoSizeComposer();
      updateSendBtn();
    }
  });

  el.sendBtn.addEventListener('click', doSend);

  document.addEventListener('keydown', (e) => {
    if (state.modalOpen && e.key === 'Escape') {
      e.preventDefault();
      closeModal();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'f') {
      e.preventDefault();
      openFindBar();
      return;
    }
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'b') {
      e.preventDefault();
      setSidebarCollapsed(!isSidebarCollapsed());
      return;
    }
    if (e.key === 'Escape' && state.find.open) {
      e.preventDefault();
      closeFindBar();
      return;
    }
    if (e.key === 'Escape' && state.runState.running && document.activeElement !== el.composer) {
      apiPost('/api/cancel', {}).catch(() => {});
    }
  });

  function initComposerResizeObserver() {
    if (!el.composerDock) return;
    const syncHeight = (h) => {
      const px = Math.max(120, Math.ceil(h || 0));
      el.viewport.style.setProperty('--composer-h', px + 'px');
      if (state.followTail) scheduleFrameFlush(true);
    };
    if (typeof ResizeObserver !== 'undefined') {
      const ro = new ResizeObserver((entries) => {
        for (const entry of entries) {
          const h = entry.borderBoxSize?.[0]?.blockSize ?? entry.target.offsetHeight;
          syncHeight(h);
        }
      });
      ro.observe(el.composerDock);
    }
    syncHeight(el.composerDock.offsetHeight || 160);
  }

  initTheme();
  initSidebar();
  initComposerResizeObserver();
  connectSSE();
  el.composer.focus();
})();
