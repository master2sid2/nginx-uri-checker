// A tiny key-value store on IndexedDB. The workspace (config files, disk
// settings, history) lives here, so it survives closing the browser and is
// never kept on the server for long. Without IndexedDB (some private modes)
// every call quietly does nothing.
const DB = 'nuc';
const STORE = 'kv';
let dbp = null;

function open() {
  if (!dbp) {
    dbp = new Promise((resolve, reject) => {
      if (!('indexedDB' in window)) { reject(new Error('no IndexedDB')); return; }
      const req = indexedDB.open(DB, 1);
      req.onupgradeneeded = () => req.result.createObjectStore(STORE);
      req.onsuccess = () => resolve(req.result);
      req.onerror = () => reject(req.error);
      req.onblocked = () => reject(new Error('IndexedDB blocked'));
    });
    dbp.catch(() => { dbp = null; });
  }
  return dbp;
}

async function run(mode, fn) {
  const db = await open();
  return new Promise((resolve, reject) => {
    const tx = db.transaction(STORE, mode);
    const req = fn(tx.objectStore(STORE));
    tx.oncomplete = () => resolve(req?.result);
    tx.onerror = () => reject(tx.error);
    tx.onabort = () => reject(tx.error);
  });
}

export async function idbGet(key) {
  try { return await run('readonly', (s) => s.get(key)); } catch (e) { console.warn('idb get', e); return undefined; }
}

export async function idbSet(key, value) {
  try { await run('readwrite', (s) => s.put(value, key)); return true; } catch (e) { console.warn('idb set', e); return false; }
}

export async function idbClear() {
  try { await run('readwrite', (s) => s.clear()); } catch (e) { console.warn('idb clear', e); }
}
