(() => {
  const $ = (id) => document.getElementById(id);
  const el = {
    sidebar: $('sidebar'),
    connDot: $('connDot'),
    btnCollapseSb: $('btnCollapseSb'),
    btnOpenSb: $('btnOpenSb'),
    btnNew: $('btnNew'),
    sessionsList: $('sessionsList'),
    sbCwd: $('sbCwd'),
    sbUsage: $('sbUsage'),
    topbar: $('topbar'),
    tbRepo: $('tbRepo'),
    tbSess: $('tbSess'),
    ctxChip: $('ctxChip'),
    ctxFill: $('ctxFill'),
    ctxPct: $('ctxPct'),
    btnThink: $('btnThink'),
    btnExpand: $('btnExpand'),
    btnUndo: $('btnUndo'),
    btnFork: $('btnFork'),
    btnCompact: $('btnCompact'),
    btnTheme: $('btnTheme'),
    connBanner: $('connBanner'),
    connBannerText: $('connBannerText'),
    btnReconnect: $('btnReconnect'),
    viewport: $('viewport'),
    transcript: $('transcript'),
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
    toast: $('toast'),
  };

  const ICON_SUN = '<svg viewBox="0 0 24 24"><circle cx="12" cy="12" r="4"/><line x1="12" y1="2" x2="12" y2="4"/><line x1="12" y1="20" x2="12" y2="22"/><line x1="4.93" y1="4.93" x2="6.34" y2="6.34"/><line x1="17.66" y1="17.66" x2="19.07" y2="19.07"/><line x1="2" y1="12" x2="4" y2="12"/><line x1="20" y1="12" x2="22" y2="12"/><line x1="4.93" y1="19.07" x2="6.34" y2="17.66"/><line x1="17.66" y1="6.34" x2="19.07" y2="4.93"/></svg>';
  const ICON_MOON = '<svg viewBox="0 0 24 24"><path d="M21 12.79A9 9 0 1 1 11.21 3 7 7 0 0 0 21 12.79z"/></svg>';
  const ICON_CHEV = '<span class="chev"><svg width="13" height="13" viewBox="0 0 24 24" fill="none" stroke="currentColor" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"><polyline points="9 18 15 12 9 6"/></svg></span>';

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

  function renderMarkdown(text) {
    if (!text) return '';
    const lines = String(text).replace(/\r\n/g, '\n').split('\n');
    const out = [];
    let i = 0;

    while (i < lines.length) {
      const line = lines[i];
      const fence = line.match(/^```(\S*)\s*$/);
      if (fence) {
        const lang = fence[1] || 'text';
        const codeLines = [];
        i++;
        while (i < lines.length && !lines[i].startsWith('```')) {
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
        !lines[i].startsWith('```') &&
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

  // Scans only the uncommitted suffix of a streaming assistant message, committing any
  // top-level block closed by a blank line outside fenced code blocks in O(1) amortized time.
  function flushIncrementalMarkdown(item, refs) {
    const text = item.text || '';
    if (!item.streaming) {
      const rem = text.slice(refs.committedOffset);
      if (rem) {
        refs.mdBlocks.insertAdjacentHTML('beforeend', renderMarkdown(rem));
        refs.committedOffset = text.length;
      }
      if (refs.mdTail.innerHTML !== '') refs.mdTail.innerHTML = '';
      return;
    }

    const slice = text.slice(refs.committedOffset);
    let pos = 0;
    let blockStart = 0;
    let hasContent = false;
    let inFence = false;
    let committedDelta = 0;

    while (pos < slice.length) {
      const nl = slice.indexOf('\n', pos);
      if (nl === -1) break; // Incomplete trailing line stays in tail.
      const line = slice.slice(pos, nl);
      const nextPos = nl + 1;

      if (!inFence && /^```(\S*)\s*$/.test(line)) {
        inFence = true;
        hasContent = true;
      } else if (inFence && line.startsWith('```')) {
        inFence = false;
        hasContent = true;
      } else if (!inFence && line.trim() === '') {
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
      } else if (line.trim() !== '') {
        hasContent = true;
      }
      pos = nextPos;
    }

    if (committedDelta > 0) {
      refs.committedOffset += committedDelta;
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
  });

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
    if (item.thought) {
      refs.thoughtWrap.classList.remove('is-hidden');
      refs.thoughtLabel.textContent = `Thought · ${item.thought.length} chars`;
      if (refs.thoughtWrap.open && refs.thoughtRenderedLen !== item.thought.length) {
        refs.thoughtBody.textContent = item.thought.trim();
        refs.thoughtRenderedLen = item.thought.length;
      }
    } else {
      refs.thoughtWrap.classList.add('is-hidden');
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
      refs.mdBlocks = wrap.querySelector('.md-blocks');
      refs.mdTail = wrap.querySelector('.md-tail');
      refs.caret = wrap.querySelector('.stream-caret');
      refs.committedOffset = 0;
      refs.dirtyThought = false;
      refs.dirtyText = false;

      refs.thoughtWrap.addEventListener('toggle', () => {
        if (refs.thoughtWrap.open && item.thought && refs.thoughtRenderedLen !== item.thought.length) {
          refs.thoughtBody.textContent = item.thought.trim();
          refs.thoughtRenderedLen = item.thought.length;
        }
      });

      syncAssistantThought(item, refs);
      flushIncrementalMarkdown(item, refs);
      refs.caret.classList.toggle('is-hidden', !item.streaming);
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
      head.textContent = `Context compacted · ~${fmtTokens(item.compactBefore)} tokens`;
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

    return { item, node: wrap, refs };
  }

  function hydrateToolBody(item, refs) {
    if (refs.bodyHydrated) return;
    refs.bodyHydrated = true;
    refs.body.innerHTML = '';
    if (item.toolDiff) {
      refs.body.innerHTML = `<div class="diff-pre">${renderDiffHtml(item.toolDiff)}</div>`;
      refs.outputPre = null;
    } else if (item.toolOutput) {
      const pre = document.createElement('pre');
      pre.className = 'box-pre' + (item.isError ? ' err-text' : '');
      pre.textContent = item.toolOutput;
      refs.body.appendChild(pre);
      refs.outputPre = pre;
    }
  }

  function populateToolCard(wrap, item, refs) {
    const hasBody = Boolean(item.toolDiff || item.toolOutput);
    const shouldOpen = state.expandTools || Boolean(item.toolDiff) || Boolean(item.isError) || (!item.toolDone && hasBody);
    const statusHtml = !item.toolDone
      ? `<span class="spin"></span>`
      : item.isError
        ? `<span class="st-err">✗</span>`
        : `<span class="st-ok">✓</span>`;

    const details = document.createElement('details');
    details.className = 'box-card' + (item.isError ? ' err-card' : '');
    details.open = shouldOpen;
    details.innerHTML =
      `<summary>${ICON_CHEV}${statusHtml}<span class="tool-name">${escHtml(item.toolName || 'tool')}</span>` +
      `<span class="tool-arg" title="${escHtml(item.toolArg || '')}">${escHtml(item.toolArg || '')}</span>` +
      `<span class="meta-tag">${item.toolDiff ? 'diff' : item.toolDone ? (item.isError ? 'error' : '') : 'running'}</span></summary>`;

    const body = document.createElement('div');
    body.className = 'box-body';
    if (!hasBody) body.classList.add('is-hidden');
    details.appendChild(body);

    refs.body = body;
    refs.details = details;
    refs.outputPre = null;
    refs.bodyHydrated = false;

    if (hasBody && details.open) {
      hydrateToolBody(item, refs);
    }
    details.addEventListener('toggle', () => {
      if (details.open && (item.toolDiff || item.toolOutput)) {
        body.classList.remove('is-hidden');
        hydrateToolBody(item, refs);
      }
    });

    wrap.innerHTML = '';
    wrap.appendChild(details);
  }

  function hydrateBashBody(item, refs) {
    if (refs.bodyHydrated) return;
    refs.bodyHydrated = true;
    refs.body.innerHTML = '';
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
    }
  }

  function populateBashCard(wrap, item, refs) {
    const prefix = item.bashExcluded ? '!!' : '$';
    const scope = item.bashExcluded ? 'local' : 'context';
    let statusHtml = `<span class="spin"></span>`;
    let errCls = '';
    if (item.bashDone) {
      if (item.isError || item.bashExitCode !== 0) {
        statusHtml = `<span class="st-err">exit ${item.bashExitCode}</span>`;
        errCls = ' err-card';
      } else if (item.bashCancelled) {
        statusHtml = `<span class="st-run">stopped</span>`;
      } else {
        statusHtml = `<span class="st-ok">✓</span>`;
      }
    }

    const hasBody = Boolean(item.bashOutput || (item.bashTruncated && item.bashSpill));
    const details = document.createElement('details');
    details.className = 'box-card' + errCls;
    details.open = state.expandTools || !item.bashDone || Boolean(item.isError) || (item.bashExitCode !== 0 && item.bashDone);
    details.innerHTML =
      `<summary>${ICON_CHEV}${statusHtml}<span class="bash-tag">${prefix}</span>` +
      `<span class="tool-arg" title="${escHtml(item.bashCmd || '')}">${escHtml(item.bashCmd || '')}</span>` +
      `<span class="meta-tag">${scope}</span></summary>`;

    const body = document.createElement('div');
    body.className = 'box-body';
    if (!hasBody) body.classList.add('is-hidden');
    details.appendChild(body);

    refs.body = body;
    refs.details = details;
    refs.outputPre = null;
    refs.bodyHydrated = false;

    if (hasBody && details.open) {
      hydrateBashBody(item, refs);
    }
    details.addEventListener('toggle', () => {
      if (details.open && (item.bashOutput || (item.bashTruncated && item.bashSpill))) {
        body.classList.remove('is-hidden');
        hydrateBashBody(item, refs);
      }
    });

    wrap.innerHTML = '';
    wrap.appendChild(details);
  }

  function addItem(item) {
    clearHero();
    const rec = createCard(item);
    state.items.set(item.id, rec);
    el.transcript.appendChild(rec.node);
    scrollToBottom(false);
  }

  function scheduleAssistantFlush(id) {
    state.dirtyAssistants.add(id);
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
      scrollToBottom(false);
    });
  }

  // --- Stats, RunState & Snapshot ---

  function applyStats(st) {
    if (!st) return;
    state.stats = st;
    el.tbRepo.textContent = repoName(st.cwd);
    el.tbSess.textContent = st.ephemeral
      ? 'ephemeral'
      : (st.sessionId ? `#${st.sessionId}` : '');
    el.sbCwd.textContent = st.cwd || '';
    el.sbCwd.title = st.cwd || '';

    const pctNum = st.contextWindow > 0 ? Math.min(100, (st.contextTokens * 100) / st.contextWindow) : 0;
    el.ctxPct.textContent = pctNum < 10 ? pctNum.toFixed(1) + '%' : Math.round(pctNum) + '%';
    el.ctxFill.style.width = pctNum.toFixed(1) + '%';
    el.ctxFill.className = 'ctx-fill' + (pctNum >= 80 ? ' high' : pctNum >= 60 ? ' warn' : '');
    el.ctxChip.title = `Context: ${fmtTokens(st.contextTokens)} / ${fmtTokens(st.contextWindow)} (${pctNum.toFixed(1)}%)`;

    const u = st.totalUsage || {};
    el.sbUsage.textContent = `${fmtTokens(u.totalTokens)} tok · in ${fmtTokens(u.inputTokens)} · out ${fmtTokens(u.outputTokens)}`;

    syncSelectValue(el.modelSelect, st.model);
    syncSelectValue(el.thinkingSelect, st.thinkingLevel);
  }

  function syncSelectValue(sel, val) {
    if (!val) return;
    if (![...sel.options].some((o) => o.value === val)) {
      const opt = document.createElement('option');
      opt.value = val;
      opt.textContent = val;
      sel.appendChild(opt);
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

    el.runBanner.classList.toggle('show', busy);
    el.modelSelect.disabled = busy;
    el.thinkingSelect.disabled = busy;
    el.btnUndo.disabled = busy;
    el.btnFork.disabled = busy;
    el.btnCompact.disabled = busy;
    el.btnNew.disabled = busy;
    el.composer.placeholder = busy
      ? 'Steer while running (Enter to queue, Esc to stop)...'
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

    el.viewport.scrollTop = prevTop + (el.viewport.scrollHeight - prevHeight);
  }

  function applySnapshot(snap) {
    state.models = snap.models || [];
    state.thinkingLevels = snap.thinkingLevels || [];
    state.commands = snap.commands || [];
    state.tools = snap.tools || [];

    el.modelSelect.innerHTML = state.models
      .map((m) => `<option value="${escHtml(m.id)}">${escHtml(m.id)}</option>`)
      .join('');
    el.thinkingSelect.innerHTML = state.thinkingLevels
      .map((l) => `<option value="${escHtml(l)}">think:${escHtml(l)}</option>`)
      .join('');

    const sessionChanged = (snap.stats?.sessionId || '') !== state.lastSessionId;
    state.lastSessionId = snap.stats?.sessionId || '';
    applyStats(snap.stats);

    const visibleItems = snap.items || [];
    state.items.clear();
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
      scrollToBottom(true);
    }

    applyRunState(snap.runState);
    if (!state.sessionsLoaded || sessionChanged) {
      state.sessionsDirty = true;
      maybeLoadSessions();
    }
  }

  // --- Sessions Sidebar ---

  async function maybeLoadSessions() {
    if (state.stats?.ephemeral) {
      state.sessions = [];
      state.sessionsLoaded = true;
      state.sessionsDirty = false;
      el.sessionsList.innerHTML = '<div class="sb-empty">Ephemeral (--no-session)</div>';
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
      const list = data.sessions || [];
      state.sessions = list;
      state.sessionsLoaded = true;
      state.sessionsDirty = false;

      if (!list.length) {
        el.sessionsList.innerHTML = '<div class="sb-empty">No saved sessions</div>';
        return;
      }
      const frag = document.createDocumentFragment();
      for (const s of list) {
        const btn = document.createElement('button');
        btn.type = 'button';
        btn.className = 'sess-row' + (s.current ? ' current' : '');
        const count = s.messageCount ? `${s.messageCount}m` : `${Math.max(1, Math.round(s.fileSize / 1024))}K`;
        const dateShort = (s.updatedAt || '').slice(5);
        btn.innerHTML =
          `<div class="sess-title">${escHtml(s.preview || 'New session')}</div>` +
          `<div class="sess-sub"><span>${escHtml(s.id)}</span><span>${escHtml(dateShort)} · ${count}</span></div>`;
        btn.addEventListener('click', async () => {
          if (s.current) return;
          try {
            await apiPost('/api/sessions/switch', { ref: s.id });
            if (window.innerWidth < 760) setSidebarCollapsed(true);
          } catch (err) {
            showToast(err.message);
          }
        });
        frag.appendChild(btn);
      }
      el.sessionsList.innerHTML = '';
      el.sessionsList.appendChild(frag);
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
        const data = await res.json().catch(() => ({}));
        if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
      } else {
        await apiPost('/api/input', { text: rawText });
      }
      return true;
    } catch (err) {
      showToast(err.message);
      return false;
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
      const { id } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      rec.item.streaming = false;
      rec.refs.dirtyThought = false;
      rec.refs.dirtyText = false;
      syncAssistantThought(rec.item, rec.refs);
      flushIncrementalMarkdown(rec.item, rec.refs);
      if (rec.refs.caret) rec.refs.caret.classList.add('is-hidden');
      scrollToBottom(false);
    });
    es.addEventListener('tool_update', (e) => {
      const { id, output } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      rec.item.toolOutput = output;
      if (output && !rec.item.toolDone && !rec.item.toolReadOnly && !rec.refs.autoOpened && rec.refs.details) {
        rec.refs.autoOpened = true;
        rec.refs.details.open = true;
      }
      if (rec.refs.details?.open) {
        rec.refs.body.classList.remove('is-hidden');
        if (!rec.refs.bodyHydrated) hydrateToolBody(rec.item, rec.refs);
        if (rec.refs.outputPre) rec.refs.outputPre.textContent = output;
      }
      scrollToBottom(false);
    });
    es.addEventListener('tool_end', (e) => {
      const { item } = JSON.parse(e.data);
      const rec = state.items.get(item.id);
      if (!rec) { addItem(item); return; }
      rec.item = item;
      populateToolCard(rec.node, rec.item, rec.refs);
      scrollToBottom(false);
    });
    es.addEventListener('bash_update', (e) => {
      const { id, output } = JSON.parse(e.data);
      const rec = state.items.get(id);
      if (!rec) return;
      rec.item.bashOutput = output;
      if (rec.refs.details?.open) {
        rec.refs.body.classList.remove('is-hidden');
        if (!rec.refs.bodyHydrated) hydrateBashBody(rec.item, rec.refs);
        if (rec.refs.outputPre) rec.refs.outputPre.textContent = output;
      }
      scrollToBottom(false);
    });
    es.addEventListener('bash_end', (e) => {
      const { item } = JSON.parse(e.data);
      const rec = state.items.get(item.id);
      if (!rec) { addItem(item); return; }
      rec.item = item;
      populateBashCard(rec.node, rec.item, rec.refs);
      scrollToBottom(false);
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

  el.modelSelect.addEventListener('change', async () => {
    const prev = state.stats?.model;
    try {
      await apiPost('/api/config', { model: el.modelSelect.value });
      showToast(`Model: ${el.modelSelect.value}`);
    } catch (err) {
      if (prev) syncSelectValue(el.modelSelect, prev);
      showToast(err.message);
    }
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
          .map((c) => ({ label: '/' + c.name, desc: c.description, insert: '/' + c.name, addSpace: Boolean(c.hasArgs) }));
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
            .map((m) => ({ label: m.id, desc: m.description, insert: m.id, addSpace: false }));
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
    el.sendBtn.title = state.runState.running ? 'Queue steering (Enter)' : 'Send (Enter)';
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

    const ok = await submitInput(text, savedImgs);
    state.submitting = false;
    if (!ok) {
      // Restore composer draft + attachments (keeping ObjectURLs alive) on transient errors.
      el.composer.value = el.composer.value ? `${rawValue}\n${el.composer.value}` : rawValue;
      state.pendingImages = [...savedImgs, ...state.pendingImages];
      renderPendingImages();
      autoSizeComposer();
      updateSendBtn();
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
    if ((e.ctrlKey || e.metaKey) && e.key.toLowerCase() === 'b') {
      e.preventDefault();
      setSidebarCollapsed(!isSidebarCollapsed());
      return;
    }
    if (e.key === 'Escape' && state.runState.running && document.activeElement !== el.composer) {
      apiPost('/api/cancel', {}).catch(() => {});
    }
  });

  initTheme();
  initSidebar();
  connectSSE();
  el.composer.focus();
})();
