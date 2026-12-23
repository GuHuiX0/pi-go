// Requests to the local pi server, scoped to the open session.
import { state } from './state.js';
import { selectSession } from './stream.js';

export function scoped(path) {
  if (!state.sid) return path;
  const url = new URL(path, location.origin);
  url.searchParams.set('sid', state.sid);
  return url.pathname + url.search;
}

export async function request(method, path, body, signal) {
  // Opening a session is how a lost connection recovers.
  const reopening = path === '/api/activate' && body?.action === 'open';
  if (!state.connected && method !== 'GET' && !reopening) {
    throw new Error('Waiting for a live connection. No changes were sent.');
  }
  const opts = { method, credentials: 'same-origin', signal };
  if (body instanceof FormData) {
    opts.body = body;
  } else if (body !== undefined) {
    opts.headers = { 'Content-Type': 'application/json' };
    opts.body = JSON.stringify(body);
  }
  const origin = state.sid;
  const res = await fetch(scoped(path), opts).catch((err) => {
    throw signal?.aborted ? err : new Error('Could not reach pi. Check that it is still running.');
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw new Error(data.error || `HTTP ${res.status}`);
  if (origin === state.sid) {
    // New, open and fork name the next session. Deleting the open one names its fallback.
    const target = data.sessionId || (data.deletedId === origin && data.defaultSession);
    if (target && target !== origin) selectSession(target, data.restoredText || '');
  }
  return data;
}

export const get = (path, signal) => request('GET', path, undefined, signal);
export const post = (path, body = {}) => request('POST', path, body);
