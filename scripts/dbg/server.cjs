// Serve the actual UI directly from disk with read-only, deterministic fixtures.
// No Go process, workspace, saved sessions, API keys or model calls.
const { createServer } = require('node:http');
const { readFile } = require('node:fs/promises');
const { join, extname } = require('node:path');

const root = join(__dirname, '../../internal/web/static');
const mime = {
  '.js': 'text/javascript', '.css': 'text/css', '.html': 'text/html',
  '.svg': 'image/svg+xml', '.woff2': 'font/woff2',
};
const cwd = '/projects/pi-go';
const model = 'gemini-2.5-pro';
const sessions = [
  { id: 'welcome', title: 'How does the session picker work?', cwd, model },
  { id: 'stream', title: 'Stream a sample reply', cwd, model },
  { id: 'history', title: 'Long conversation', cwd, model },
];
const folders = Array.from({ length: 2000 }, (_, i) => 'project-' + String(i + 1).padStart(4, '0'));

function snapshot(id) {
  const session = sessions.find((s) => s.id === id);
  const items = [];
  const turns = id === 'history' ? 60 : id === 'welcome' ? 1 : 0;
  for (let i = 0; i < turns; i++) {
    const prompt = i ? 'How should I verify change ' + i + '?' : session.title;
    const answer = i
      ? 'Run the checks in the active workspace.\n\n- Review the changes in `git diff`.\n- Confirm the tests pass.\n- Check the result in both themes.'
      : 'The session picker reads from the directory that is active when you open it.\n\n### Where to look\n\n- `sidebar.js` builds the saved session list.\n- `directories.js` resolves the folder you choose.\n- `hub.go` starts a session without moving the others.\n\nEach session keeps its own working directory. Switching folders also preserves any unsent drafts.';
    for (const [kind, text] of [['user', prompt], ['assistant', answer]]) {
      const entryId = String(items.length + 1);
      items.push({ kind, text, id: entryId, entryId });
    }
  }
  return {
    stats: { sessionId: id, title: session?.title, entryCount: items.length, cwd, model,
      thinkingLevel: 'medium', thinkingStyle: 'budget', allowDisable: false,
      sessionPath: session ? '/home/demo/.pi-go/sessions/projects-pi-go/20260403T124631Z_' + id + '.jsonl' : '',
      contextWindow: 1048576, contextTokens: turns ? (turns === 1 ? 18320 : 905216) : 0,
      totalUsage: turns ? {
        inputTokens: turns * 18240, outputTokens: turns * 80, thoughtTokens: turns * 138,
        cachedTokens: turns * 13025, totalTokens: turns * 18458,
      } : undefined },
    models: [
      { id: model, description: 'Gemini 2.5 Pro' },
      { id: 'gemini-2.5-flash', description: 'Gemini 2.5 Flash' },
      { id: 'gemini-2.5-flash-lite', description: 'Gemini 2.5 Flash-Lite' },
      { id: 'gemini-3-pro-preview', description: 'Gemini 3 Pro Preview' },
      { id: 'gemini-3-flash-preview', description: 'Gemini 3 Flash Preview' },
      { id: 'gemini-3.1-pro-preview', description: 'Gemini 3.1 Pro Preview' },
      { id: 'gemini-3.1-flash-lite-preview', description: 'Gemini 3.1 Flash-Lite Preview' },
    ],
    thinkingLevels: ['off', 'minimal', 'low', 'medium', 'high'],
    commands: [
      ['help', 'Commands and shortcuts'], ['model', 'Choose a model'], ['thinking', 'Set thinking effort'],
      ['compact', 'Summarize history'], ['fork', 'Branch this session'], ['undo', 'Rewind one turn'],
    ].map(([name, description]) => ({ name, description })),
    items, runState: { running: false, outcome: items.length ? 'Done' : 'Idle' },
  };
}

// A fixed burst over the same SSE protocol as pi. Keep the connection open
// after completion so that EventSource does not reconnect and replay the run.
function streamReply(res, emit) {
  emit('run_state', { running: true, runningPrompt: true, startedAtMs: Date.now() });
  const id = 'sample';
  emit('item_add', { item: { id, kind: 'assistant', streaming: true } });
  let batch = 0;
  const timer = setInterval(() => {
    for (let i = 1; i <= 5; i++) {
      const delta = 'Check **' + (batch * 5 + i) + '** in `sidebar.js` and review the result.\n\n';
      emit('assistant_delta', { id, delta });
    }
    if (++batch === 20) {
      clearInterval(timer);
      emit('assistant_end', { id, entryId: id });
      emit('run_state', { running: false, outcome: 'Done' });
    }
  }, 12);
  res.on('close', () => clearInterval(timer));
}

async function serve(req, res, host) {
  if (req.headers.host !== host || (req.headers.origin && req.headers.origin !== 'http://' + host)) {
    res.writeHead(403).end();
    return;
  }
  const { pathname, searchParams } = new URL(req.url, 'http://' + host);
  res.setHeader('Cache-Control', 'no-store');
  res.setHeader('Content-Security-Policy', "default-src 'self'; img-src 'self' blob: data:; frame-ancestors 'self'");
  const json = (value, code = 200) => {
    res.writeHead(code, { 'Content-Type': 'application/json' });
    res.end(JSON.stringify(value));
  };
  if (req.method === 'GET') {
    let file;
    if (pathname === '/') file = join(root, 'index.html');
    if (pathname === '/dbg') file = join(__dirname, 'index.html');
    if (pathname === '/dbg.js' || pathname === '/dbg.css') file = join(__dirname, pathname.slice(1));
    if (/^\/static\/[a-z0-9-]+(?:\.min)?\.(?:js|css|svg|woff2)$/.test(pathname)) file = join(root, pathname.slice(8));
    if (file) {
      const bytes = await readFile(file);
      res.writeHead(200, { 'Content-Type': mime[extname(file)] });
      res.end(bytes);
      return;
    }
    if (pathname === '/api/events') {
      res.writeHead(200, { 'Content-Type': 'text/event-stream' });
      const id = searchParams.get('sid') || 'welcome';
      const emit = (event, data) => res.write('event: ' + event + '\ndata: ' + JSON.stringify(data) + '\n\n');
      emit('snapshot', snapshot(id));
      if (id === 'stream') streamReply(res, emit);
      return;
    }
    if (pathname === '/api/sessions') return json({ sessions });
    if (pathname === '/api/turns/tree') {
      const { items } = snapshot(searchParams.get('sid') || 'welcome');
      const nodes = items.map(({ entryId, kind, text }, i) =>
        ({ id: entryId, parentId: items[i - 1]?.entryId || '', kind, label: text.slice(0, 96) }));
      return json({ leafId: nodes.at(-1)?.id || '', nodes });
    }
    if (pathname === '/api/jobs') return json([]);
    if (pathname === '/api/sessions/search') return json({ results: [] });
    if (pathname === '/api/directories') {
      const path = searchParams.get('path') || cwd;
      const directories = path === cwd ? folders : path === '/projects' ? ['pi-go'] : [];
      return json({ path, parent: path.slice(0, path.lastIndexOf('/')) || '/', directories });
    }
  }
  if (req.method === 'POST' && pathname === '/api/activate') {
    let body = '';
    for await (const chunk of req) {
      body += chunk;
      if (body.length > 4096) return json({ error: 'Request too large' }, 413);
    }
    const { action, ref, cwd: folder } = JSON.parse(body);
    if (action === 'new' && !folder) return json({ sessionId: 'blank' });
    if (action === 'open' && (ref === 'blank' || sessions.some((s) => s.id === ref))) return json({ sessionId: ref });
  }
  if (pathname === '/api/turns/rewind/preview') return json({ removedEntries: 2, hadSideEffects: true });
  return json({ error: 'Read-only preview. No changes were made.' }, 400);
}

exports.start = function start() {
  const server = createServer((req, res) => {
    serve(req, res, '127.0.0.1:' + server.address().port).catch(() => {
      if (!res.headersSent) res.writeHead(400);
      res.end();
    });
  });
  return server.listen(0, '127.0.0.1');
};
