// Reads zip, tar and tar.gz archives in the browser, so their files can be
// checked for secrets before anything is sent. Uses DecompressionStream; when
// the browser lacks it, canExpand() is false and archives go to the server
// as they are.
export const MAX_FILE = 4 << 20;   // the server skips larger files anyway
const MAX_TOTAL = 256 << 20;       // guard against archive bombs

export function isArchive(name) {
  const l = name.toLowerCase();
  return l.endsWith('.zip') || l.endsWith('.tar') || l.endsWith('.tar.gz') || l.endsWith('.tgz');
}

export function canExpand() {
  return typeof DecompressionStream === 'function';
}

class TooLarge extends Error {}

async function readCapped(stream, cap) {
  const reader = stream.getReader();
  const chunks = [];
  let n = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    n += value.length;
    if (n > cap) { await reader.cancel(); throw new TooLarge(); }
    chunks.push(value);
  }
  const out = new Uint8Array(n);
  let off = 0;
  for (const c of chunks) { out.set(c, off); off += c.length; }
  return out;
}

function inflate(bytes, format, cap) {
  return readCapped(new Blob([bytes]).stream().pipeThrough(new DecompressionStream(format)), cap);
}

const utf8 = new TextDecoder();

// expand returns {files: [{path, bytes}], skipped: [path]}.
export async function expand(file) {
  const l = file.name.toLowerCase();
  const data = new Uint8Array(await file.arrayBuffer());
  if (l.endsWith('.zip')) return unzip(data);
  if (l.endsWith('.tar')) return untar(data);
  let tar;
  try {
    tar = await inflate(data, 'gzip', MAX_TOTAL);
  } catch (e) {
    if (e instanceof TooLarge) throw new Error('archive too large');
    throw e;
  }
  return untar(tar);
}

async function unzip(data) {
  const dv = new DataView(data.buffer, data.byteOffset, data.byteLength);
  // end of central directory: the last 0x06054b50 within 64 KiB of the end
  let eocd = -1;
  for (let i = data.length - 22; i >= Math.max(0, data.length - 65557); i--) {
    if (dv.getUint32(i, true) === 0x06054b50) { eocd = i; break; }
  }
  if (eocd < 0) throw new Error('not a zip archive');
  const count = dv.getUint16(eocd + 10, true);
  let p = dv.getUint32(eocd + 16, true);
  if (p === 0xffffffff) throw new Error('zip64 is not supported');
  const files = [];
  const skipped = [];
  let total = 0;
  for (let i = 0; i < count; i++) {
    if (dv.getUint32(p, true) !== 0x02014b50) throw new Error('broken zip directory');
    const flags = dv.getUint16(p + 8, true);
    const method = dv.getUint16(p + 10, true);
    const csize = dv.getUint32(p + 20, true);
    const usize = dv.getUint32(p + 24, true);
    const nlen = dv.getUint16(p + 28, true);
    const elen = dv.getUint16(p + 30, true);
    const clen = dv.getUint16(p + 32, true);
    const local = dv.getUint32(p + 42, true);
    const name = utf8.decode(data.subarray(p + 46, p + 46 + nlen));
    p += 46 + nlen + elen + clen;
    if (name.endsWith('/')) continue;
    if ((flags & 1) || (method !== 0 && method !== 8) || usize > MAX_FILE) { skipped.push(name); continue; }
    const start = local + 30 + dv.getUint16(local + 26, true) + dv.getUint16(local + 28, true);
    const raw = data.subarray(start, start + csize);
    let bytes;
    try {
      bytes = method === 0 ? raw.slice() : await inflate(raw, 'deflate-raw', MAX_FILE);
    } catch (e) {
      if (e instanceof TooLarge) { skipped.push(name); continue; }
      throw e;
    }
    total += bytes.length;
    if (total > MAX_TOTAL) throw new Error('archive too large');
    files.push({ path: name, bytes });
  }
  return { files, skipped };
}

function str(data, off, len) {
  const s = data.subarray(off, off + len);
  const end = s.indexOf(0);
  return utf8.decode(end < 0 ? s : s.subarray(0, end));
}

function untar(data) {
  const files = [];
  const skipped = [];
  let longName = '';
  let paxPath = '';
  for (let p = 0; p + 512 <= data.length;) {
    const h = data.subarray(p, p + 512);
    if (h.every((b) => b === 0)) break;
    const size = parseInt(str(data, p + 124, 12).trim() || '0', 8);
    const type = String.fromCharCode(h[156] || 48);
    let name = str(data, p, 100);
    const prefix = str(data, p + 345, 155);
    if (prefix && utf8.decode(h.subarray(257, 262)) === 'ustar') name = prefix + '/' + name;
    const body = data.subarray(p + 512, p + 512 + size);
    p += 512 + Math.ceil(size / 512) * 512;
    if (type === 'L') { longName = str(body, 0, body.length); continue; }
    if (type === 'x') {
      for (const rec of utf8.decode(body).split('\n')) {
        const m = /^\d+ path=(.*)$/.exec(rec);
        if (m) paxPath = m[1];
      }
      continue;
    }
    if (type === 'g') continue;
    if (longName) { name = longName; longName = ''; }
    if (paxPath) { name = paxPath; paxPath = ''; }
    if (type !== '0') continue;
    if (size > MAX_FILE) { skipped.push(name); continue; }
    files.push({ path: name, bytes: body.slice() });
  }
  return { files, skipped };
}
