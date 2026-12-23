// Synthetic sessions for the preview server, in the wire format of internal/web.
// They cover a day of real work: exploration, edits, failing and passing checks,
// a run in progress, a question, a failure, and a long history.
const cwd = '/projects/pi-go';
const model = 'gemini-2.5-pro';
const started = Date.now();
const minute = 60_000, hour = 60 * minute, day = 24 * hour;

// Lay spans out the way the runtime does: a model call waits for every earlier
// result, reads in one batch start together, and other tools take turns.
function recorder(runId, epochMs) {
  let clock = 0, count = 0, last = [];
  const span = (start, ms, dependsOn, status = 'done') => ({
    runId, spanId: runId + '-' + ++count, dependsOn, epochMs, queuedOffsetMs: start,
    startOffsetMs: start + 0.4, status, ...(ms == null ? {} : { endOffsetMs: start + 0.4 + ms }),
  });
  const finish = (spans) => {
    clock = Math.max(...spans.map((s) => s.endOffsetMs ?? s.startOffsetMs));
    last = spans.map((s) => s.spanId);
  };
  const record = (ms, item, status) => {
    const s = span(clock, ms, last, status);
    finish([s]);
    return { ...item, span: s };
  };
  return {
    model: (ms, item = {}) => record(ms, { kind: 'assistant', ...item }),
    tool: (ms, toolName, item) => record(ms, { kind: 'tool', toolName, toolDone: ms != null, ...item },
      ms == null ? 'running' : item.isError ? 'failed' : 'done'),
    reads(...files) {
      const start = clock, deps = last;
      const items = files.map(([ms, toolArg, lines]) => ({
        kind: 'tool', toolName: 'read', toolArg, toolReadOnly: true, toolDone: true,
        toolMeta: lines + ' lines', toolOutput: 'package web\n\n// ' + toolArg + '\n', span: span(start, ms, deps),
      }));
      finish(items.map((it) => it.span));
      return items;
    },
  };
}

const user = (text, rest) => ({ kind: 'user', text, ...rest });

function work() {
  const a = recorder('run-a', started - 24 * minute);
  const b = recorder('run-b', started - 6 * minute);
  return [
    user('Switching folders leaves the previous session highlighted in the sidebar until the list reloads. Find the cause and fix it. Add a regression test.'),
    a.model(3120, {
      thought: '**Tracing the selected row**\n\nThe highlight has to come from the session list or from the snapshot. I should read the sidebar, the snapshot handler and the shared state before changing anything.',
      text: 'I’ll trace how the sidebar decides which row is selected.',
    }),
    ...a.reads([14, 'internal/web/static/sidebar.js', 612], [11, 'internal/web/static/app.js', 418],
      [9, 'internal/web/static/state.js (offset=60, limit=80)', 80]),
    a.model(1840),
    ...a.reads([12, 'internal/web/hub.go', 344]),
    a.model(4460, {
      text: 'The highlight follows `state.sessions`, which only changes once `/api/sessions` returns. During a folder switch the new snapshot arrives first, so the old row keeps `current: true` until the list reloads.\n\nI’ll move the highlight when the snapshot lands and drop the stale request.',
    }),
    a.tool(9, 'edit', {
      toolArg: 'internal/web/static/sidebar.js', toolMeta: '1 edit', toolOutput: 'Applied 1 edit to internal/web/static/sidebar.js',
      toolDiff: [
        " 497 // Merge these notifications while retaining changes arriving during the fetch.",
        " 498 let refresh;",
        "-499 export function switchSidebarSession() {",
        "-500   clearSidebarSearch();",
        "-501   renderSidebarList();",
        "+499 export function switchSidebarSession(previous) {",
        "+500   clearSidebarSearch();",
        "+501   refresh?.controller.abort();",
        "+502   refresh = null;",
        "+503 ",
        "+504   // The new snapshot already owns the transcript. Move the highlight now,",
        "+505   // without waiting for the replacement list.",
        "+506   for (const id of [previous, state.sid]) {",
        "+507     const row = rendered.get(id)?.row;",
        "+508     row?.classList.toggle('current', id === state.sid);",
        "+509   }",
        " 502 }",
        " 503 ",
        " 504 export function maybeLoadSessions() {",
      ].join('\n'),
    }),
    a.tool(7, 'edit', {
      toolArg: 'internal/web/static/app.js', toolMeta: '1 edit', toolOutput: 'Applied 1 edit to internal/web/static/app.js',
      toolDiff: [
        " 142     if (previous || switching) {",
        " 143       loadDraft(state.sid, nextDraft);",
        "-144       switchSidebarSession();",
        "+144       switchSidebarSession(previous);",
        " 145     }",
        " 146     nextDraft = '';",
      ].join('\n'),
    }),
    a.tool(4210, 'bash', {
      isError: true, toolArg: 'node --test scripts/web.test.cjs', toolCmd: 'node --test scripts/web.test.cjs',
      toolMeta: 'exit 1 · 4.2s',
      toolOutput: '✖ a directory switch clears the old selection (312.4ms)\n  AssertionError [ERR_ASSERTION]: Expected values to be strictly equal:\n\n  1 !== 0\n\n      at TestContext.<anonymous> (scripts/web.test.cjs:418:14)\n\nℹ tests 7\nℹ pass 6\nℹ fail 1',
    }),
    a.model(2380, {
      thought: '**Reading the failed assertion**\n\nThe click resolves before the request starts, so the assertion runs against the old page.',
      text: 'The assertion runs before the new session is active. The test should wait for its request.',
    }),
    a.tool(6, 'edit', {
      toolArg: 'scripts/web.test.cjs', toolMeta: '2 edits', toolOutput: 'Applied 2 edits to scripts/web.test.cjs',
      toolDiff: [
        " 411     const started = nextFetch();",
        " 412     const stale = refresh();",
        "-413     await page.click('#cwdUse');",
        "+413     await started;",
        "+414     await Promise.all([nextFetch(), page.click('#cwdUse')]);",
        " 414     assert.equal(await page.locator('[aria-current=true]').count(), 0);",
        "     ...",
        " 431     gate.resolve();",
        "+433     await stale;",
        " 432   });",
      ].join('\n'),
    }),
    a.tool(7340, 'bash', {
      toolArg: 'go test ./internal/web/ && node --test scripts/web.test.cjs scripts/desktop.test.cjs',
      toolCmd: 'go test ./internal/web/ && node --test scripts/web.test.cjs scripts/desktop.test.cjs',
      toolMeta: '7.3s', toolOutput: 'ok  \tpi-go/internal/web\t3.118s\n✔ embedded WebUI with a local Gemini stream (4102.8ms)\n✔ desktop console and trace (1388.1ms)\nℹ tests 11\nℹ pass 11\nℹ fail 0',
    }),
    a.model(5230, {
      text: 'Fixed. The highlight now moves as soon as the new session’s snapshot arrives.\n\n### What changed\n\n- `sidebar.js` updates the two affected rows in place and cancels the stale refresh.\n- `app.js` passes the previous session, before the transcript mounts.\n- `web.test.cjs` holds back `/api/jobs` and checks that no row stays selected.\n\n| Check | Result | Time |\n| --- | --- | --- |\n| `go test ./internal/web/` | 27 passed | 3.1 s |\n| `web.test.cjs` | 7 passed | 4.1 s |\n| `desktop.test.cjs` | 4 passed | 1.4 s |\n\nThe refresh itself keeps its old contract:\n\n```js\nexport function maybeLoadSessions() {\n  state.sessionsDirty = true;\n  if (isSidebarCollapsed() || state.switching) return; // Reload on open.\n  return (refresh ??= startRefresh()).promise;\n}\n```\n\nIt still merges notifications that arrive during a fetch, so one action never loads the list twice.',
    }),
    { kind: 'bash', bashCmd: 'git diff --stat', bashDone: true, bashOutput: ' internal/web/static/app.js     |  2 +-\n internal/web/static/sidebar.js | 14 +++++++++++---\n scripts/web.test.cjs           |  4 +++-\n 3 files changed, 15 insertions(+), 5 deletions(-)', span: recorder('run-s', started - 9 * minute).tool(18, 'bash', {}).span },
    user('The row menu is cut off at the bottom of a short window. Keep it inside.', {
      imageRefs: [{ label: 'row-menu.png (image/png, 48.2KB)', url: '/api/blobs/sample' }],
    }),
    b.model(2270, { thought: '**Finding the menu position**\n\nThe menu opens below its trigger without checking the space left.' }),
    ...b.reads([10, 'internal/web/static/sidebar.js (offset=190, limit=60)', 60]),
    b.model(3050),
    b.tool(8, 'write', {
      toolArg: 'internal/web/static/popover.js', toolMeta: '38 lines · 1.1KB', toolOutput: 'Wrote 38 lines to internal/web/static/popover.js',
    }),
    b.model(2890, { text: 'The menu now opens upward when it would cross the bottom edge. The position lives in `popover.js`, so the model and session menus share it.' }),
  ];
}

function running() {
  const r = recorder('run-r', started - 83_000);
  return [
    user('Cache parsed session summaries so the sidebar doesn’t rescan every file.'),
    r.model(2910, { text: 'I’ll check how summaries are built and invalidated first.' }),
    ...r.reads([13, 'internal/session/discovery.go', 431], [8, 'internal/session/meta.go', 198]),
    r.model(6120, { thought: '**Choosing a cache key**\n\nSize and modification time are enough to detect an append.' }),
    r.tool(8, 'edit', {
      toolArg: 'internal/session/discovery.go', toolMeta: '1 edit', toolOutput: 'Applied 1 edit to internal/session/discovery.go',
      toolDiff: [
        " 251 \t\tif err != nil {",
        " 252 \t\t\tcontinue",
        " 253 \t\t}",
        "-254 \t\tsum := summarizeSessionFile(fullPath, info.Size(), info.ModTime())",
        "+254 \t\tsum := getCachedSummary(fullPath, info.Size(), info.ModTime())",
        " 255 \t\tif m, ok := metaMap[sum.ID]; ok {",
      ].join('\n'),
    }),
    r.tool(null, 'bash', {
      toolArg: 'go test -race ./internal/session/...', toolCmd: 'go test -race ./internal/session/...',
      toolOutput: '=== RUN   TestListSessions\n--- PASS: TestListSessions (0.02s)\n=== RUN   TestSummaryCache\n',
    }),
  ];
}

function waiting() {
  const r = recorder('run-w', started - 31 * minute);
  return [
    user('Rename the trace package to telemetry.'),
    r.model(3340, { text: 'Twelve files import `internal/trace`. I’ll move the package first, then update the imports.' }),
    r.tool(11, 'bash', { toolArg: 'git mv internal/trace internal/telemetry', toolCmd: 'git mv internal/trace internal/telemetry', toolMeta: '11ms' }),
  ];
}

function failed() {
  const r = recorder('run-f', started - 52 * minute);
  return [
    user('Upgrade the genai SDK and fix whatever breaks.'),
    r.tool(6120, 'bash', { toolArg: 'go get google.golang.org/genai@latest && go build ./...', toolCmd: 'go get google.golang.org/genai@latest && go build ./...', toolMeta: '6.1s' }),
    {
      kind: 'compaction', compactBefore: 182_340, compactReason: 'auto',
      compactMod: ['go.mod', 'go.sum'], compactRead: ['internal/llm/gemini.go'],
      compactSummary: '## Goal\n\nUpgrade `google.golang.org/genai` and keep the build green.\n\n## Done\n\n- Updated `go.mod` and `go.sum`.\n\n## Next\n\n- Replace the removed `ThinkingBudget` helper in `gemini.go`.',
    },
    r.model(1420, { text: 'The build passes. I’ll replace the removed helper next.', stopReason: 'length' }),
    { kind: 'bash', bashCmd: 'go vet ./...', bashDone: true, bashExitCode: 1, bashExcluded: true, bashOutput: 'internal/llm/gemini.go:88:14: undefined: genai.ThinkingBudget' },
    { kind: 'notice', isError: true, text: '503 UNAVAILABLE: The model is overloaded. Please try again later.' },
  ];
}

function questions(title, turns) {
  const items = [];
  for (let i = 0; i < turns; i++) {
    items.push(user(i ? 'How should I verify change ' + i + '?' : title), {
      kind: 'assistant',
      text: i
        ? 'Run the checks in the active workspace.\n\n- Review the changes in `git diff`.\n- Confirm the tests pass.\n- Check the result in a narrow window too.'
        : 'The session picker reads from the directory that is active when you open it.\n\n### Where to look\n\n- `sidebar.js` builds the saved session list.\n- `directories.js` resolves the folder you choose.\n- `hub.go` starts a session without moving the others.\n\nEach session keeps its own working directory. Switching folders also preserves any unsent drafts.',
    });
  }
  return items;
}

const saved = [
  { id: 'release', title: 'Release checklist', age: 2 * day, pinned: true },
  { id: 'work', title: 'Fix the stale highlight when switching folders', age: 6 * minute, build: work, context: 218_730 },
  { id: 'welcome', title: 'How does the session picker work?', age: 48 * minute, context: 18_320 },
  { id: 'stream', title: 'Stream a sample reply', age: 2 * hour },
  { id: 'fork', title: 'Fix the stale highlight when switching folders', age: 3 * hour, parentId: 'work' },
  { id: 'history', title: 'Long conversation', age: 5 * hour, context: 905_216 },
  { id: 'windows', title: 'Flaky TestWebPanicRecovery on Windows', age: day + hour },
  { id: 'spill', title: 'Spill large shell output to a temp file', age: 3 * day },
  { id: 'grep', title: 'Prefer rg over grep when it is installed', age: 5 * day },
  { id: 'cow', title: 'Copy-on-write snapshots for long transcripts', age: 9 * day },
];
const resident = [
  { id: 'running', title: 'Cache parsed session summaries', status: 'Running', runLabel: 'Running bash...', startedAtMs: started - 83_000, build: running, context: 41_200 },
  { id: 'waiting', title: 'Rename the trace package to telemetry', status: 'Needs input', build: waiting, context: 12_800 },
  { id: 'failed', title: 'Upgrade the genai SDK', status: 'Failed', cwd: '/projects/api-gateway', build: failed, context: 655_360 },
];
const all = new Map([...saved, ...resident].map((s) => [s.id, s]));

function stamp(ms) {
  const d = new Date(ms), pad = (n) => String(n).padStart(2, '0');
  return `${d.getFullYear()}-${pad(d.getMonth() + 1)}-${pad(d.getDate())} ${pad(d.getHours())}:${pad(d.getMinutes())}`;
}

const sessions = saved.map(({ id, title, age, pinned, parentId }) => ({
  id, title, pinned, parentId, cwd, model, preview: title,
  createdAt: stamp(started - age - hour), updatedAt: stamp(started - age), updatedAtMs: started - age,
  path: `/home/demo/.pi-go/sessions/projects-pi-go/${id}.jsonl`,
}));
const jobs = resident.map(({ id, title, status, runLabel, startedAtMs, cwd: folder = cwd }) => ({
  id, title, status, runLabel, startedAtMs, cwd: folder, preview: title,
}));

function items(id) {
  const session = all.get(id);
  if (!session || id === 'stream') return [];
  const list = session.build?.() || questions(session.title, id === 'history' ? 60 : 1);
  return list.map((item, i) => {
    const all = { id: String(i + 1), entryId: item.kind !== 'notice' && String(i + 1), ...item };
    return Object.fromEntries(Object.entries(all).filter(([, value]) => value)); // Like omitempty in Go.
  });
}

function snapshot(id) {
  const session = all.get(id);
  const list = items(id);
  const contextTokens = list.length ? session.context || 18_320 : 0;
  const run = session?.status === 'Running';
  return {
    stats: {
      sessionId: id, title: session?.title, parentId: session?.parentId, entryCount: list.length, cwd: session?.cwd || cwd, model,
      thinkingLevel: 'medium', thinkingStyle: 'budget', allowDisable: false,
      sessionPath: session ? `/home/demo/.pi-go/sessions/projects-pi-go/20260403T124631Z_${id}.jsonl` : '',
      contextWindow: 1_048_576, contextTokens,
      totalUsage: contextTokens ? {
        inputTokens: contextTokens - 80, outputTokens: 80 * list.length, thoughtTokens: 69 * list.length,
        cachedTokens: Math.round(contextTokens * .71), totalTokens: contextTokens - 80 + 149 * list.length,
      } : undefined,
    },
    models: [
      ['gemini-2.5-pro', 'Gemini 2.5 Pro'], ['gemini-2.5-flash', 'Gemini 2.5 Flash'],
      ['gemini-2.5-flash-lite', 'Gemini 2.5 Flash-Lite'], ['gemini-3-pro-preview', 'Gemini 3 Pro Preview'],
      ['gemini-3-flash-preview', 'Gemini 3 Flash Preview'], ['gemini-3.1-pro-preview', 'Gemini 3.1 Pro Preview'],
      ['gemini-3.1-flash-lite-preview', 'Gemini 3.1 Flash-Lite Preview'],
    ].map(([name, description]) => ({ id: name, description, contextWindow: 1_048_576 })),
    thinkingLevels: ['off', 'minimal', 'low', 'medium', 'high'],
    commands: [
      ['help', 'Show commands and keybindings'], ['model', 'List or switch Gemini model', '/model [name|index]'],
      ['thinking', 'Show or set thinking effort', '/thinking [off|minimal|low|medium|high]'],
      ['compact', 'Summarize older turns to free context', '/compact [instructions]'],
      ['fork', 'Clone this session into a new branch'], ['undo', 'Remove the last turn from conversation history'],
      ['new', 'Start a fresh session'], ['rename', 'Set or clear custom title for current session', '/rename <title>'],
    ].map(([name, description, usage = '/' + name]) => ({ name, usage, description, hasArgs: usage.includes(' ') })),
    items: list,
    runState: run
      ? { running: true, runningPrompt: true, runLabel: session.runLabel, startedAtMs: session.startedAtMs, queuedCount: 1, queuedPreview: 'Then update the README' }
      : { running: false, outcome: list.length ? session.status || 'Done' : 'Idle' },
  };
}

const files = [
  'README.md', 'cmd/pi/main.go', 'internal/agent/agent.go', 'internal/agent/prompt.go', 'internal/app/commands.go',
  'internal/session/discovery.go', 'internal/session/store.go', 'internal/tool/bash.go', 'internal/web/bridge.go',
  'internal/web/hub.go', 'internal/web/static/app.css', 'internal/web/static/app.js', 'internal/web/static/sidebar.js',
  'scripts/desktop.test.cjs', 'scripts/web.test.cjs',
];

// Match titles and message text, like internal/session/search.go.
function search(query) {
  const q = query.toLowerCase();
  return sessions.flatMap((session) => {
    const matches = items(session.id).filter((it) => it.text?.toLowerCase().includes(q)).map((it) => {
      const text = it.text.replace(/\s+/g, ' '), from = text.lastIndexOf(' ', text.toLowerCase().indexOf(q) - 24) + 1;
      const until = text.indexOf(' ', from + 80);
      return { role: it.kind, entryId: it.entryId, text: (from ? '…' : '') + (until < 0 ? text.slice(from) : text.slice(from, until) + '…') };
    });
    const hitCount = matches.length + session.title.toLowerCase().includes(q);
    return hitCount ? [{ session, matches: matches.slice(0, 3), hitCount }] : [];
  });
}

module.exports = {
  cwd, sessions, jobs, files, search, snapshot,
  has: (id) => id === 'blank' || all.has(id),
  folders: Array.from({ length: 2000 }, (_, i) => 'project-' + String(i + 1).padStart(4, '0')),
  // Stands in for a pasted screenshot.
  image: '<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 480 300"><path fill="#f4f4f5" d="M0 0h480v300H0z"/><path fill="#fff" stroke="#d5d5da" d="M20 20h180v280H20z"/><path fill="#e2e2e5" d="M36 44h112v10H36zm0 32h140v10H36zm0 32h96v10H36zm0 32h128v10H36zm0 32h108v10H36zm0 32h136v10H36z"/><path fill="#fff" stroke="#b8b8bf" d="M150 232h140v90H150z"/><path fill="#8b8e97" d="M166 250h60v8h-60zm0 24h84v8h-84z"/></svg>',
};
