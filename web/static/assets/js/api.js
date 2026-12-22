// API client. The session id lives in localStorage, so all tabs of a browser
// share one workspace and it outlives closing the browser. The server only
// caches the workspace: when it has forgotten the session (idle timeout,
// restart, eviction), a new session is made and the restorer puts the copy
// kept in the browser back before the request is retried.
const SKEY = 'nuc.session';
const listeners = new Set();
let restorer = null;

// onSessionRenewed(fn): fn(restored) runs after a lost session was replaced.
export function onSessionRenewed(fn) { listeners.add(fn); }

// setRestorer(fn): fn() puts the browser copy into the new session and
// returns whether there was anything to restore.
export function setRestorer(fn) { restorer = fn; }

export class ApiError extends Error {
  constructor(status, body) {
    super(body?.error || `HTTP ${status}`);
    this.status = status;
    this.code = body?.code || 'http_' + status;
    this.details = body?.details;
  }
}

export function sid() {
  try { return localStorage.getItem(SKEY) || ''; } catch { return ''; }
}
function setSid(id) {
  try { localStorage.setItem(SKEY, id); } catch { /* storage disabled */ }
}

async function createSession() {
  const res = await fetch('/api/session', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
  const body = await res.json().catch(() => ({}));
  if (!res.ok) throw new ApiError(res.status, body);
  setSid(body.id);
  return body;
}

// Tabs of one browser must not each replace the lost session: the Web Locks
// API (secure origins only) serializes them, and a tab that finds a fresh id
// written by another tab just uses it.
function withLock(fn) {
  return navigator.locks?.request ? navigator.locks.request('nuc-session', fn) : fn();
}

let renewing = null;
function renew(lostID) {
  if (!renewing) {
    renewing = withLock(async () => {
      if (sid() && sid() !== lostID) return { id: sid(), reused: true };
      const s = await createSession();
      let restored = false;
      if (restorer) {
        try { restored = await restorer(); } catch (e) { console.warn('restore', e); }
      }
      listeners.forEach((fn) => fn(restored));
      return s;
    }).finally(() => { renewing = null; });
  }
  return renewing;
}

// ensureSession returns the session info, replacing a lost session.
export async function ensureSession() {
  const id = sid();
  if (id) {
    try { return await request('GET', '/api/session', undefined, { noRetry: true }); } catch (e) {
      if (!(e instanceof ApiError) || e.code !== 'session_expired') throw e;
    }
  }
  await renew(id);
  return request('GET', '/api/session', undefined, { noRetry: true });
}

export async function request(method, path, body, opts = {}) {
  const id = sid();
  const headers = { 'X-Session-ID': id };
  let payload = body;
  if (body !== undefined && !(body instanceof FormData)) {
    headers['Content-Type'] = 'application/json';
    payload = JSON.stringify(body);
  }
  const res = await fetch(path, { method, headers, body: payload });
  if (res.status === 204) return null;
  const data = await res.json().catch(() => ({}));
  if (!res.ok) {
    const err = new ApiError(res.status, data);
    if (err.code === 'session_expired' && !opts.noRetry) {
      await renew(id);
      return request(method, path, body, { ...opts, noRetry: true });
    }
    throw err;
  }
  return data;
}

// resetSession drops the server session and starts an empty one; the caller
// clears the browser copy first.
export async function resetSession() {
  try { await request('DELETE', '/api/session', undefined, { noRetry: true }); } catch { /* already gone */ }
  return createSession();
}
