// API client. The session id lives in sessionStorage, so each browser tab
// is its own temporary workspace; an expired session is replaced on the fly.
const SKEY = 'nuc.session';
const listeners = new Set();

export function onSessionRenewed(fn) { listeners.add(fn); }

export class ApiError extends Error {
  constructor(status, body) {
    super(body?.error || `HTTP ${status}`);
    this.status = status;
    this.code = body?.code || 'http_' + status;
    this.details = body?.details;
  }
}

function sid() {
  try { return sessionStorage.getItem(SKEY) || ''; } catch { return ''; }
}
function setSid(id) {
  try { sessionStorage.setItem(SKEY, id); } catch { /* storage disabled */ }
}

let creating = null;
export async function newSession() {
  if (!creating) {
    creating = (async () => {
      const res = await fetch('/api/session', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: '{}' });
      const body = await res.json().catch(() => ({}));
      if (!res.ok) throw new ApiError(res.status, body);
      setSid(body.id);
      return body;
    })().finally(() => { creating = null; });
  }
  return creating;
}

export async function ensureSession() {
  if (sid()) {
    try { return await request('GET', '/api/session', undefined, { noRetry: true }); } catch (e) {
      if (!(e instanceof ApiError) || e.code !== 'session_expired') throw e;
    }
  }
  return newSession();
}

export async function request(method, path, body, opts = {}) {
  const headers = { 'X-Session-ID': sid() };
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
      await newSession();
      listeners.forEach((fn) => fn());
      return request(method, path, body, { ...opts, noRetry: true });
    }
    throw err;
  }
  return data;
}

export async function resetSession() {
  try { await request('DELETE', '/api/session', undefined, { noRetry: true }); } catch { /* already gone */ }
  return newSession();
}
