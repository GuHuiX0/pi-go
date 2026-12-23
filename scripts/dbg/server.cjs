// Serve the actual UI directly from disk with read-only, deterministic fixtures.
// No Go process, workspace, saved sessions, API keys or model calls.
const { createServer } = require('node:http');
const { readFile } = require('node:fs/promises');
const { join, extname } = require('node:path');
const fixtures = require('./fixtures.cjs');

const root = join(__dirname, '../../internal/web/static');
const mime = {
  '.js': 'text/javascript', '.css': 'text/css', '.html': 'text/html',
  '.svg': 'image/svg+xml', '.woff2': 'font/woff2',
};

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
      emit('snapshot', fixtures.snapshot(id));
      if (id === 'stream') streamReply(res, emit);
      return;
    }
    if (pathname === '/api/ping') return json({ ok: true });
    if (pathname === '/api/sessions') return json({ sessions: fixtures.sessions });
    if (pathname === '/api/jobs') return json(fixtures.jobs);
    if (pathname === '/api/sessions/search') return json({ results: fixtures.search(searchParams.get('q')) });
    if (pathname === '/api/files') {
      const q = (searchParams.get('q') || '').toLowerCase();
      return json({ files: fixtures.files.filter((file) => file.toLowerCase().includes(q)) });
    }
    if (pathname === '/api/blobs/sample') {
      res.writeHead(200, { 'Content-Type': 'image/svg+xml' });
      res.end(fixtures.image);
      return;
    }
    if (pathname === '/api/directories') {
      const path = searchParams.get('path').replace('~', '/projects').replace(/(.)\/+$/, '$1');
      const slash = path.lastIndexOf('/'), parent = path.slice(0, slash) || '/';
      const tree = { '/': ['projects'], '/projects': ['api-gateway', 'pi-go'], [fixtures.cwd]: fixtures.folders };
      const directories = tree[path] || (tree[parent]?.includes(path.slice(slash + 1)) && []);
      return directories ? json({ path, parent, directories }) : json({ error: path + ' does not exist' }, 400);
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
    if (action === 'open' && fixtures.has(ref)) return json({ sessionId: ref });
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
