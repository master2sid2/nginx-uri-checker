// Interface texts: the catalog comes from /i18n/<lang>.json; English is the
// fallback built into every catalog by the server.
const LANGS = [
  { code: 'en', name: 'English' },
  { code: 'ru', name: 'Русский' },
];
const KEY = 'nuc.lang';
let catalog = {};
let lang = 'en';
const version = document.querySelector('meta[name="app-version"]')?.content || '';

export function languages() { return LANGS; }
export function currentLang() { return lang; }

function pickLang() {
  let stored = null;
  try { stored = localStorage.getItem(KEY); } catch { /* storage disabled */ }
  if (stored && LANGS.some((l) => l.code === stored)) return stored;
  for (const l of navigator.languages || [navigator.language || 'en']) {
    const base = String(l).toLowerCase().split('-')[0];
    if (LANGS.some((x) => x.code === base)) return base;
  }
  return 'en';
}

export async function initI18n() {
  await setLang(pickLang(), false);
}

export async function setLang(code, persist = true) {
  const res = await fetch(`/i18n/${code}.json?v=${encodeURIComponent(version)}`);
  if (!res.ok) throw new Error(`i18n ${res.status}`);
  catalog = await res.json();
  lang = code;
  document.documentElement.lang = code;
  if (persist) {
    try { localStorage.setItem(KEY, code); } catch { /* storage disabled */ }
    document.cookie = `lang=${code}; path=/; max-age=31536000; samesite=lax`;
  }
}

export function has(key) { return Object.prototype.hasOwnProperty.call(catalog, key); }

function fill(text, params) {
  if (!params) return text;
  return text.replace(/\{(\w+)\}/g, (m, k) => (k in params ? String(params[k]) : m));
}

export function t(key, params) {
  let v = catalog[key];
  if (v === undefined) {
    console.warn('i18n: missing key', key);
    return key;
  }
  if (typeof v === 'object') {
    const n = params && typeof params.n === 'number' ? params.n : 0;
    v = v[new Intl.PluralRules(lang).select(n)] ?? v.other ?? '';
  }
  return fill(v, params);
}

export function tn(key, n, params) {
  return t(key, { ...(params || {}), n });
}

const esc = (s) => String(s).replace(/[&<>"']/g, (c) => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
export { esc };

// tHTML renders a message with its parameters as <code> elements. html
// holds parameter values that are already HTML (nested messages).
export function tHTML(key, params, html = {}) {
  let v = catalog[key];
  if (v === undefined) {
    console.warn('i18n: missing key', key);
    return esc(key);
  }
  if (typeof v === 'object') v = v.other ?? '';
  return esc(v).replace(/\{(\w+)\}/g, (m, k) => {
    if (k in html) return html[k];
    if (!params || !(k in params)) return m;
    const val = String(params[k]);
    return `<code>${val === '' ? '<span class="empty">""</span>' : esc(val)}</code>`;
  });
}

// applyDOM fills data-i18n* attributes below root.
export function applyDOM(root = document) {
  root.querySelectorAll('[data-i18n]').forEach((el) => { el.textContent = t(el.dataset.i18n); });
  for (const attr of ['title', 'placeholder', 'aria-label']) {
    const data = `data-i18n-${attr}`;
    root.querySelectorAll(`[${data}]`).forEach((el) => el.setAttribute(attr, t(el.getAttribute(data))));
  }
}
