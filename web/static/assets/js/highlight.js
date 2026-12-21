// A small nginx config highlighter: one HTML string per source line.
import { esc } from './i18n.js';

const BLOCKS = new Set(['http', 'server', 'location', 'if', 'map', 'upstream', 'events', 'stream', 'types',
  'limit_except', 'geo', 'split_clients', 'mail']);

function vars(s) {
  return esc(s).replace(/\$(\{[A-Za-z0-9_]+\}|[A-Za-z0-9_]+)/g, '<span class="t-v">$&</span>');
}

export function highlight(text) {
  const lines = [];
  let cur = '';
  let expectName = true;
  let prevWord = '';
  let regexNext = false;
  const push = (html) => { cur += html; };
  const newline = () => { lines.push(cur); cur = ''; };
  let i = 0;
  const n = text.length;
  while (i < n) {
    const c = text[i];
    if (c === '\n') { newline(); i++; continue; }
    if (c === ' ' || c === '\t' || c === '\r') {
      let j = i;
      while (j < n && (text[j] === ' ' || text[j] === '\t' || text[j] === '\r')) j++;
      push(text.slice(i, j).replace(/\r/g, ''));
      i = j;
      continue;
    }
    if (c === '#') {
      let j = text.indexOf('\n', i);
      if (j < 0) j = n;
      push(`<span class="t-c">${esc(text.slice(i, j))}</span>`);
      i = j;
      continue;
    }
    if (c === ';' || c === '{' || c === '}') {
      push(`<span class="t-p">${c}</span>`);
      expectName = true;
      regexNext = false;
      i++;
      continue;
    }
    if (c === '"' || c === "'") {
      let j = i + 1;
      while (j < n && text[j] !== c) { if (text[j] === '\\') j++; j++; }
      const s = text.slice(i, Math.min(j + 1, n));
      const parts = s.split('\n');
      parts.forEach((p, k) => {
        if (k > 0) newline();
        push(`<span class="${regexNext ? 't-r' : 't-s'}">${vars(p)}</span>`);
      });
      regexNext = false;
      expectName = false;
      i = j + 1;
      continue;
    }
    let j = i;
    let inVar = false;
    while (j < n) {
      const d = text[j];
      if (d === '{' && text[j - 1] === '$') { inVar = true; j++; continue; }
      if (d === '}' && inVar) { inVar = false; j++; continue; }
      if (' \t\r\n;{}'.includes(d)) break;
      if (d === '\\') j++;
      j++;
    }
    const word = text.slice(i, j);
    if (expectName) {
      push(`<span class="${BLOCKS.has(word) ? 't-k' : 't-d'}">${esc(word)}</span>`);
      expectName = false;
      prevWord = word;
    } else if (prevWord === 'location' && /^(=|~\*?|\^~|@)/.test(word)) {
      const m = word.match(/^(=|~\*?|\^~|@)/)[0];
      const rest = word.slice(m.length);
      push(`<span class="t-m">${esc(m)}</span>`);
      if (rest) push(`<span class="${m.startsWith('~') ? 't-r' : 't-s'}">${esc(rest)}</span>`);
      regexNext = rest === '' && m.startsWith('~');
      prevWord = '';
    } else if (regexNext || (prevWord === 'rewrite') || /^!?~\*?$/.test(word)) {
      const isOp = /^!?~\*?$/.test(word);
      push(`<span class="${isOp ? 't-m' : 't-r'}">${esc(word)}</span>`);
      regexNext = isOp;
      if (prevWord === 'rewrite') prevWord = '';
    } else {
      push(vars(word));
      regexNext = false;
    }
    i = j;
  }
  lines.push(cur);
  return lines;
}
