// Spots files with secrets before they leave the browser: htpasswd files with
// entries and private keys. The emulator needs neither: auth_basic only needs
// the file to exist, ssl_certificate_key is never read.

// user:hash with the hash formats htpasswd and openssl passwd produce
const HASHED = /^[^\s:#]+:(\$apr1\$|\$2[abxy]?\$|\$[156y]\$|\{SHA\}|\{SSHA\}|\{PLAIN\}|[./0-9A-Za-z]{13}(:|$))/;
const ENTRY = /^[^\s:#]+:\S/;
const KEY = /-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----/;

// secretKind returns 'htpasswd', 'private_key' or '' for a text file.
export function secretKind(path, text) {
  if (KEY.test(text)) return 'private_key';
  const base = path.split('/').pop().toLowerCase();
  if (base.endsWith('.conf')) return '';
  const lines = text.split(/\r?\n/).map((l) => l.trim()).filter((l) => l && !l.startsWith('#'));
  if (!lines.length) return '';
  if (/passwd|htpass|\.htusers?$|^users?$/.test(base) && lines.every((l) => ENTRY.test(l))) return 'htpasswd';
  if (lines.every((l) => HASHED.test(l))) return 'htpasswd';
  return '';
}
