// nginx URI checker UI.
import { initI18n, setLang, languages, currentLang, t, tHTML, has, applyDOM, esc } from './i18n.js';
import { request, ensureSession, resetSession, onSessionRenewed, setRestorer, ApiError } from './api.js';
import { highlight } from './highlight.js';
import { modal, confirmModal } from './modal.js';
import { idbGet, idbSet, idbClear } from './idb.js';
import { isArchive, canExpand, expand, MAX_FILE } from './archive.js';
import { secretKind } from './secrets.js';

const $ = (sel, root = document) => root.querySelector(sel);
const $$ = (sel, root = document) => [...root.querySelectorAll(sel)];

const state = {
  config: null,
  result: null,
  file: null,          // open file path
  fileText: '',
  fileCache: new Map(),
  focus: null,         // {file, line, end_line}
  selStep: -1,
  editing: false,
  ttl: 0,
  traceSeq: 0,
};

const REQ_KEY = 'nuc.request';

// ---------- helpers ----------

function toast(msg, kind = '') {
  const el = document.createElement('div');
  el.className = 'toast ' + kind;
  el.textContent = msg;
  $('#toasts').append(el);
  setTimeout(() => el.remove(), kind === 'err' ? 7000 : 4000);
}

function errText(e) {
  if (e instanceof ApiError) {
    const key = 'errors.' + e.code;
    return has(key) ? t(key, e.details || {}) : e.message;
  }
  return t('toast.network');
}

function fail(e) {
  console.error(e);
  toast(errText(e), 'err');
}

function debounce(fn, ms) {
  let h;
  return (...a) => { clearTimeout(h); h = setTimeout(() => fn(...a), ms); };
}

function srcLink(src) {
  if (!src || !src.file) return '';
  const name = src.file.split('/').pop();
  return `<a class="src-link" data-file="${esc(src.file)}" data-line="${src.line}" data-end="${src.end_line || src.line}" title="${esc(src.file)}:${src.line}">${esc(name)}:${src.line}</a>`;
}

function fmtTTL(sec) {
  const lang = currentLang();
  if (sec >= 3600 && sec % 3600 === 0) {
    return new Intl.NumberFormat(lang, { style: 'unit', unit: 'hour', unitDisplay: 'long' }).format(sec / 3600);
  }
  return new Intl.NumberFormat(lang, { style: 'unit', unit: 'minute', unitDisplay: 'long' }).format(Math.round(sec / 60));
}

function fmtBytes(n) {
  return new Intl.NumberFormat(currentLang(), { style: 'unit', unit: n >= 1024 ? 'kilobyte' : 'byte', unitDisplay: 'narrow', maximumFractionDigits: 1 })
    .format(n >= 1024 ? n / 1024 : n);
}

// ---------- request bar ----------

function parseHeaders(text) {
  return text.split('\n').map((l) => l.trim()).filter(Boolean).map((l) => {
    const i = l.indexOf(':');
    return i < 0 ? { name: l, value: '' } : { name: l.slice(0, i).trim(), value: l.slice(i + 1).trim() };
  }).filter((h) => h.name);
}

function currentRequest() {
  return {
    url: $('#url').value.trim(),
    method: $('#method').value,
    headers: parseHeaders($('#headers').value),
    remote_addr: $('#remote-addr').value.trim(),
  };
}

function saveRequest() {
  const r = { url: $('#url').value, method: $('#method').value, headers: $('#headers').value, remote_addr: $('#remote-addr').value, live: $('#live').checked };
  try { localStorage.setItem(REQ_KEY, JSON.stringify(r)); } catch { /* ignore */ }
}

function restoreRequest() {
  try {
    const r = JSON.parse(localStorage.getItem(REQ_KEY) || 'null');
    if (!r) return;
    $('#url').value = r.url || '';
    $('#method').value = r.method || 'GET';
    $('#headers').value = r.headers || '';
    $('#remote-addr').value = r.remote_addr || '127.0.0.1';
    $('#live').checked = r.live !== false;
    if (r.headers) toggleOpts(true);
  } catch { /* ignore */ }
}

function toggleOpts(force) {
  const box = $('#reqopts');
  const show = force ?? box.hidden;
  box.hidden = !show;
  $('#opts-toggle').setAttribute('aria-expanded', String(show));
}

async function trace({ history = true, quiet = false } = {}) {
  const req = currentRequest();
  saveRequest();
  if (!req.url || !state.config || state.config.files.length === 0) return;
  const seq = ++state.traceSeq;
  try {
    const data = await request('POST', '/api/trace', { ...req, no_history: !history });
    if (seq !== state.traceSeq) return; // a newer trace is on its way
    state.result = data.result;
    state.selStep = -1;
    renderResult();
    renderVars();
    autoFocus();
    if (history) {
      persistHistory();
      if (!$('[data-panel="history"]').hidden) loadHistory();
    }
  } catch (e) {
    if (!quiet) fail(e);
  }
}

const liveTrace = debounce(() => { if ($('#live').checked) trace({ history: false, quiet: true }); }, 280);

// ---------- config & side pane ----------

async function loadConfig() {
  setConfig(await request('GET', '/api/config'));
}

function setConfig(st) {
  state.config = st;
  renderJumps();
  state.fileCache.clear();
  const empty = st.files.length === 0;
  $('#start').hidden = !empty && !state.showStart;
  if (empty) state.showStart = false;
  renderStartCancel();
  renderSide();
  renderDisk();
  if (!empty) {
    const keep = state.file && st.files.some((f) => f.path === state.file);
    const target = keep ? state.file : (st.entry || st.auto_entry || st.files[0].path);
    openFile(target, keep ? state.focus : null, true);
  } else {
    state.file = null;
    state.result = null;
    showSourceEmpty();
    renderResult();
    renderVars();
  }
}

function renderStartCancel() {
  let btn = $('#start-cancel');
  const hasFiles = state.config && state.config.files.length > 0;
  if (!btn) {
    btn = document.createElement('button');
    btn.id = 'start-cancel';
    btn.type = 'button';
    btn.className = 'btn btn-ghost';
    btn.dataset.i18n = 'common.cancel';
    btn.textContent = t('common.cancel');
    btn.addEventListener('click', () => { state.showStart = false; $('#start').hidden = true; });
    $('.start-actions').append(btn);
  }
  btn.hidden = !hasFiles;
}

function stepFiles() {
  const hits = new Map();
  for (const s of state.result?.steps || []) {
    if (s.src?.file) hits.set(s.src.file, (hits.get(s.src.file) || 0) + 1);
  }
  return hits;
}

function renderSide() {
  const st = state.config;
  if (!st) return;
  // parse error
  const pe = $('#parse-error');
  if (st.error) {
    pe.hidden = false;
    pe.innerHTML = tHTML('error.parse', { file: st.error.file || '?', line: st.error.line || 0, message: st.error.message });
    pe.onclick = () => st.error.file && openFile(st.error.file, { file: st.error.file, line: st.error.line, end_line: st.error.line, err: true });
  } else {
    pe.hidden = true;
  }
  const wi = $('#wrap-info');
  const wrapKey = st.wrapped ? 'files.wrapped_' + st.wrapped : (!st.auto_entry && st.files.length > 1 && !st.error ? 'files.combined' : '');
  wi.hidden = !wrapKey;
  if (wrapKey) wi.textContent = t(wrapKey);

  // files grouped by directory
  const main = st.entry || st.auto_entry;
  const hits = stepFiles();
  const groups = new Map();
  for (const f of st.files) {
    const i = f.path.lastIndexOf('/');
    const dir = i >= 0 ? f.path.slice(0, i + 1) : '';
    if (!groups.has(dir)) groups.set(dir, []);
    groups.get(dir).push(f);
  }
  const ul = $('#files');
  ul.innerHTML = '';
  for (const [dir, files] of groups) {
    if (dir) {
      const li = document.createElement('li');
      li.className = 'dir';
      li.textContent = dir;
      ul.append(li);
    }
    for (const f of files) {
      const li = document.createElement('li');
      li.className = 'file' + (f.path === state.file ? ' active' : '') + (f.used || st.error ? '' : ' unused');
      li.title = f.path + ' · ' + fmtBytes(f.size) + (f.used || st.error ? '' : ' · ' + t('files.unused'));
      const name = f.path.slice(dir.length);
      li.innerHTML = `<span class="name">${esc(name)}</span>` +
        (hits.get(f.path) ? `<span class="hits">●</span>` : '') +
        (f.path === main ? `<span class="main-mark" title="${esc(t('files.main'))}">★</span>` : '') +
        `<span class="acts"><button type="button" data-act="main" title="${esc(t('files.set_main'))}">★</button>` +
        `<button type="button" data-act="del" title="${esc(t('common.delete'))}">×</button></span>`;
      li.addEventListener('click', (ev) => {
        const act = ev.target.closest('button')?.dataset.act;
        if (act === 'main') { ev.stopPropagation(); setEntry(f.path === st.entry ? '' : f.path); return; }
        if (act === 'del') { ev.stopPropagation(); deleteFile(f.path); return; }
        openFile(f.path);
      });
      ul.append(li);
    }
  }
  renderOutline();
  renderNotes();
}

function sameSrc(a, b) { return a && b && a.file === b.file && a.line === b.line; }

function renderOutline() {
  const box = $('#outline');
  const sum = state.config?.summary;
  if (!sum || sum.servers.length === 0) {
    box.innerHTML = `<p class="hint">${esc(t('outline.empty'))}</p>`;
    return;
  }
  const res = state.result;
  const locHTML = (locs) => locs.map((l) => {
    const chosen = res?.location?.src && sameSrc(res.location.src, l.src);
    return `<div class="ol-loc${chosen ? ' chosen' : ''}" ${l.src ? `data-file="${esc(l.src.file)}" data-line="${l.src.line}" data-end="${l.src.end_line}"` : ''} title="location ${esc(l.label)}">${esc(l.label)}</div>` +
      (l.children?.length ? `<div class="ol-children">${locHTML(l.children)}</div>` : '');
  }).join('');
  let html = '';
  for (const s of sum.servers) {
    const chosen = res?.server?.src && sameSrc(res.server.src, s.src);
    const names = s.names?.length ? s.names.join(' ') : '""';
    const listens = s.listens.map((l) => (l.addr !== '*' ? l.addr + ':' : '') + l.port + (l.ssl ? ' ssl' : '') + (l.default_server ? ' default' : '')).join(', ');
    html += `<div class="ol-server${chosen ? ' chosen' : ''}"><div class="ol-head" ${s.src ? `data-file="${esc(s.src.file)}" data-line="${s.src.line}" data-end="${s.src.end_line}"` : ''}>` +
      `<span class="names">${esc(names)}</span><span class="listen">${esc(listens)}</span></div>${locHTML(s.locations)}</div>`;
  }
  if (sum.maps.length) {
    html += `<h3 class="sub">${esc(t('outline.maps'))}</h3>`;
    html += sum.maps.map((m) => `<div class="ol-loc" ${m.src ? `data-file="${esc(m.src.file)}" data-line="${m.src.line}" data-end="${m.src.end_line}"` : ''}>${esc(m.var)} ← ${esc(m.source)}</div>`).join('');
  }
  box.innerHTML = html;
}

function noteHTML(n) {
  const key = 'note.' + n.code;
  return (has(key) ? tHTML(key, n.params || {}) : esc(n.code)) + (n.src ? ' ' + srcLink(n.src) : '');
}

function renderNotes() {
  const notes = state.config?.notes || [];
  $('#notes-count').textContent = notes.length ? String(notes.length) : '';
  $('#notes').innerHTML = notes.length ? notes.map((n) => `<li>${noteHTML(n)}</li>`).join('') : `<li class="none">${esc(t('notes.none'))}</li>`;
}

async function setEntry(entry) {
  try {
    setConfig(await request('PUT', '/api/config/entry', { entry }));
    persist();
    trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
}

async function deleteFile(path) {
  const ok = await confirmModal({ title: t('files.delete_title'), text: t('files.delete_confirm', { file: path }), ok: t('common.delete'), danger: true });
  if (!ok) return;
  try {
    setConfig(await request('DELETE', '/api/config/file?path=' + encodeURIComponent(path)));
    persist();
    trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
}

// ---------- source view ----------

function showSourceEmpty() {
  $('#source-empty').hidden = false;
  $('#code').hidden = true;
  $('#editor').hidden = true;
  $('#edit-file').hidden = true;
  $('#save-file').hidden = true;
  $('#cancel-edit').hidden = true;
  const title = $('#source-title');
  title.className = '';
  title.textContent = t('source.title');
}

async function openFile(path, focus = null, keepScroll = false) {
  if (!path) return;
  if (state.editing && path !== state.file) {
    if ($('#code-edit').value !== state.fileText &&
      !(await confirmModal({ title: t('source.discard_title'), text: t('source.discard', { file: state.file }), ok: t('source.discard_ok'), danger: true }))) return;
    stopEdit();
  }
  let text = state.fileCache.get(path);
  if (text === undefined) {
    try {
      const data = await request('GET', '/api/config/file?path=' + encodeURIComponent(path));
      text = data.content;
      state.fileCache.set(path, text);
    } catch (e) {
      if (e instanceof ApiError && e.code === 'file_not_found') return;
      fail(e);
      return;
    }
  }
  const wrap = $('#code-wrap');
  const scroll = keepScroll && path === state.file ? wrap.scrollTop : 0;
  const changed = path !== state.file || text !== state.fileText;
  state.file = path;
  state.fileText = text;
  if (focus) state.focus = focus;
  else if (!keepScroll) state.focus = null;
  if (changed) renderCode();
  $('#source-empty').hidden = true;
  $('#code').hidden = state.editing;
  $('#edit-file').hidden = state.editing;
  const title = $('#source-title');
  title.className = 'file-title';
  title.textContent = path;
  title.title = path;
  $$('#files .file').forEach((li) => li.classList.toggle('active', li.title.startsWith(path + ' ')));
  applyMarks();
  if (state.focus && state.focus.file === path) scrollToLine(state.focus.line);
  else if (keepScroll) wrap.scrollTop = scroll;
  else wrap.scrollTop = 0;
}

function renderCode() {
  const lines = highlight(state.fileText);
  const html = lines.map((l, i) => `<div class="ln" data-n="${i + 1}"><span class="g">${i + 1}</span><span class="c">${l || ' '}</span></div>`).join('');
  $('#code').innerHTML = html;
}

const PHASE_VAR = {
  server: '--blue', location: '--accent', rewrite: '--amber', map: '--violet', access: '--red',
  try_files: '--cyan', content: '--accent', error_page: '--amber', redirect: '--violet', finish: '--red',
};

function applyMarks() {
  const code = $('#code');
  if (!code || !state.file) return;
  const lines = code.children;
  for (const el of lines) {
    el.classList.remove('hit', 'focus', 'block', 'err');
    el.style.removeProperty('--dot');
  }
  const mark = (from, to, cls) => {
    for (let n = from; n <= (to || from); n++) {
      const el = lines[n - 1];
      if (el) el.classList.add(cls);
    }
  };
  const res = state.result;
  if (res) {
    if (res.location?.src?.file === state.file) mark(res.location.src.line, res.location.src.end_line, 'block');
    for (const s of res.steps) {
      if (s.src?.file !== state.file) continue;
      const el = lines[s.src.line - 1];
      if (!el) continue;
      el.classList.add('hit');
      const v = PHASE_VAR[s.phase];
      if (v && !el.style.getPropertyValue('--dot')) el.style.setProperty('--dot', `var(${v})`);
    }
  }
  if (state.config?.error?.file === state.file) mark(state.config.error.line, state.config.error.line, 'err');
  const f = state.focus;
  if (f && f.file === state.file) {
    const end = f.end_line && f.end_line - f.line < 400 ? f.end_line : f.line;
    // focus the head line strongly; for blocks, the block background is enough
    mark(f.line, f.line, f.err ? 'err' : 'focus');
    if (end > f.line && !f.err) mark(f.line + 1, end, 'block');
  }
}

// scrollPane glides over short distances and jumps over long ones, so a
// jump to line 500 does not take a second and a half.
function scrollPane(top) {
  const wrap = $('#code-wrap');
  top = Math.max(0, top);
  const far = Math.abs(top - wrap.scrollTop) > wrap.clientHeight * 2;
  wrap.scrollTo({ top, behavior: far ? 'auto' : 'smooth' });
}

function scrollToLine(n) {
  const el = $('#code').children[n - 1];
  if (!el) return;
  const wrap = $('#code-wrap');
  scrollPane(el.offsetTop - wrap.clientHeight / 3);
}

function jumpTo(file, line, end) {
  if (!file) return;
  openFile(file, { file, line: Number(line), end_line: Number(end || line) });
}

// causeSrc finds the line that produced an error: the last decisive step
// (return, deny, try_files =404, ...) before error_page took over.
function causeSrc(res) {
  const ep = res.steps.findIndex((s) => s.code === 'error_page');
  const steps = ep >= 0 ? res.steps.slice(0, ep) : res.steps;
  for (let i = steps.length - 1; i >= 0; i--) {
    const s = steps[i];
    if ((s.level === 'final' || s.level === 'error') && s.src?.file) return { ...s.src, end_line: s.src.line };
  }
  return null;
}

// resultSrc is where a check jumps to: for an error the line that caused
// it, otherwise the chosen location (or server).
function resultSrc() {
  const res = state.result;
  if (!res) return null;
  const failed = res.status >= 400 || res.kind === 'error' || res.steps.some((s) => s.code === 'error_page');
  const cause = failed ? causeSrc(res) : null;
  if (cause) return cause;
  const src = res.location?.src || res.server?.src;
  return src?.file ? src : null;
}

function gotoSrc(src, err = false) {
  if (!src?.file) return;
  if (state.editing && src.file === state.file) { edGoto(src.line); return; }
  openFile(src.file, { file: src.file, line: src.line, end_line: src.end_line || src.line, err });
}

// renderJumps shows the buttons that bring back the result line and the
// line of a config error after browsing other files.
function renderJumps() {
  $('#goto-result').hidden = !resultSrc();
  const err = state.config?.error;
  const b = $('#goto-error');
  b.hidden = !err?.file;
  if (err?.file) {
    b.textContent = t('source.to_error', { line: err.line });
    b.title = `${err.file}:${err.line} ${err.message || ''}`;
  }
}

function autoFocus() {
  renderSide();
  const src = state.result ? resultSrc() : null;
  if (state.editing) {
    // never drop unsaved edits; the "to result" button can go there later
    if (src?.file === state.file) edGoto(src.line);
    return;
  }
  if (src) gotoSrc(src);
  else if (state.file) applyMarks();
}

// ---------- editor ----------
// The editor has the same geometry as the viewer (20px lines, 6px top
// padding, 56px gutter), so switching keeps every line where it was.

const ED_LINE = 20;
const ED_TOP = 6;
const ED_GUTTER = 56;
let edRaf = 0;
let edCur = 0;
let edCharW = 0;

function edRender() {
  edRaf = 0;
  const ta = $('#code-edit');
  const lines = highlight(ta.value);
  // the trailing space gives an empty last line its height
  $('#ed-hl').innerHTML = lines.join('\n') + ' ';
  const g = $('#ed-gutter');
  if (g.childElementCount !== lines.length) {
    g.innerHTML = lines.map((_, i) => `<div>${i + 1}</div>`).join('');
    edCur = 0;
  }
  edMarks(true);
}

function edSchedule() {
  if (!edRaf) edRaf = requestAnimationFrame(edRender);
}

function edCaret() {
  const ta = $('#code-edit');
  const before = ta.value.slice(0, ta.selectionEnd);
  const nl = before.lastIndexOf('\n');
  let line = 1;
  for (let i = nl; i >= 0; i = before.lastIndexOf('\n', i - 1)) line++;
  return { line, col: before.length - nl - 1 };
}

function edMarks(all = false) {
  const g = $('#ed-gutter');
  const { line } = edCaret();
  if (edCur !== line) {
    g.children[edCur - 1]?.classList.remove('cur');
    g.children[line - 1]?.classList.add('cur');
    edCur = line;
  }
  if (all) {
    const err = state.config?.error?.file === state.file ? state.config.error.line : 0;
    g.querySelector('.err')?.classList.remove('err');
    if (err) g.children[err - 1]?.classList.add('err');
  }
}

function charWidth() {
  if (!edCharW) {
    const s = document.createElement('span');
    s.textContent = 'x'.repeat(64);
    $('#ed-hl').append(s);
    edCharW = s.getBoundingClientRect().width / 64 || 7.5;
    s.remove();
  }
  return edCharW;
}

// edReveal keeps the caret visible: the pane scrolls, not the textarea.
function edReveal() {
  const wrap = $('#code-wrap');
  const { line, col } = edCaret();
  const top = ED_TOP + (line - 1) * ED_LINE;
  if (top < wrap.scrollTop) wrap.scrollTop = Math.max(0, top - ED_LINE);
  else if (top + ED_LINE > wrap.scrollTop + wrap.clientHeight) wrap.scrollTop = top + 2 * ED_LINE - wrap.clientHeight;
  const x = ED_GUTTER + col * charWidth();
  if (x < wrap.scrollLeft + ED_GUTTER) wrap.scrollLeft = Math.max(0, x - ED_GUTTER - 40);
  else if (x + 20 > wrap.scrollLeft + wrap.clientWidth) wrap.scrollLeft = x + 60 - wrap.clientWidth;
}

// edInsert replaces the selection keeping the browser's undo history.
function edInsert(text) {
  const ta = $('#code-edit');
  if (!document.execCommand('insertText', false, text)) {
    ta.setRangeText(text, ta.selectionStart, ta.selectionEnd, 'end');
    edSchedule();
  }
  edReveal();
}

function edKeydown(e) {
  const ta = e.target;
  if (e.key === 's' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); saveEdit(); return; }
  if (e.isComposing || e.ctrlKey || e.metaKey || e.altKey) return;
  const v = ta.value;
  const a = ta.selectionStart;
  const lineStart = v.lastIndexOf('\n', a - 1) + 1;
  if (e.key === 'Tab' && !e.shiftKey) {
    e.preventDefault();
    edInsert('    ');
  } else if (e.key === 'Enter' && !e.shiftKey) {
    // keep the indentation; one level more after "{"
    e.preventDefault();
    const indent = v.slice(lineStart).match(/^[ \t]*/)[0];
    const extra = v.slice(lineStart, a).trimEnd().endsWith('{') ? '    ' : '';
    edInsert('\n' + indent.slice(0, a - lineStart) + extra);
  } else if (e.key === '}' && a === ta.selectionEnd && /^ {4,}$/.test(v.slice(lineStart, a))) {
    // "}" on an indented empty line goes one level back
    e.preventDefault();
    ta.setSelectionRange(a - 4, a);
    edInsert('}');
  }
}

// edGoto puts the caret on a line and shows it a third from the top.
function edGoto(line) {
  const ta = $('#code-edit');
  const lines = ta.value.split('\n');
  const n = Math.min(Math.max(1, line), lines.length);
  const pos = lines.slice(0, n - 1).reduce((s, l) => s + l.length + 1, 0);
  ta.setSelectionRange(pos, pos);
  ta.focus({ preventScroll: true });
  scrollPane(ED_TOP + (n - 1) * ED_LINE - $('#code-wrap').clientHeight / 3);
  edMarks();
}

function startEdit() {
  if (!state.file) return;
  state.editing = true;
  const wrap = $('#code-wrap');
  const scroll = wrap.scrollTop;
  const ta = $('#code-edit');
  ta.value = state.fileText;
  edRender();
  $('#editor').hidden = false;
  $('#code').hidden = true;
  $('#edit-file').hidden = true;
  $('#save-file').hidden = false;
  $('#cancel-edit').hidden = false;
  $('#source-title').textContent = t('source.editing', { file: state.file });
  // the caret goes to the focused line, else to the first visible one
  const f = state.focus?.file === state.file ? state.focus.line : 0;
  const line = f || Math.max(1, Math.floor((scroll + ED_LINE - ED_TOP) / ED_LINE) + 1);
  const lines = ta.value.split('\n');
  const pos = lines.slice(0, line - 1).reduce((n, l) => n + l.length + 1, 0);
  wrap.scrollTop = scroll;
  ta.setSelectionRange(pos, pos);
  ta.focus({ preventScroll: true });
  edMarks(true);
}

function stopEdit() {
  state.editing = false;
  $('#editor').hidden = true;
  $('#code').hidden = false;
  $('#edit-file').hidden = false;
  $('#save-file').hidden = true;
  $('#cancel-edit').hidden = true;
  if (state.file) $('#source-title').textContent = state.file;
}

async function saveEdit() {
  const path = state.file;
  try {
    const st = await request('PUT', '/api/config/file', { path, content: $('#code-edit').value });
    // stay at the edited line rather than jump back to the result
    const line = edCaret().line;
    stopEdit();
    state.focus = { file: path, line, end_line: line };
    state.fileText = '';
    setConfig(st);
    persist();
    toast(t('toast.saved'));
    trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
}

// ---------- result ----------

const NESTED = {
  server_selected: { reason: 'reason.server.' },
  location_selected: { reason: 'reason.location.' },
  map_eval: { reason: 'reason.map.' },
  geo_eval: { reason: 'reason.geo.' },
  port_fallback: { why: 'reason.port.' },
  content_proxy: { how: 'how.' },
  content_grpc: { how: 'how.' },
  try_files_hit: { kind: 'fskind.' },
  try_files_miss: { kind: 'fskind.' },
};

function stepHTML(s) {
  const key = 'trace.' + s.code;
  const nested = {};
  for (const [p, prefix] of Object.entries(NESTED[s.code] || {})) {
    const v = s.params?.[p];
    if (v !== undefined && has(prefix + v)) nested[p] = tHTML(prefix + v, s.params);
  }
  return has(key) ? tHTML(key, s.params || {}, nested) : esc(s.code);
}

const OUTCOME_CLS = {
  exact_match: 'ok', longest_prefix: 'ok', regex_match: 'ok', selected: 'ok', auto_redirect: 'warn',
  shorter_prefix: 'mid', skipped_noregex: 'warn', regex_error: 'bad', not_checked: '', no_match: '', regex_no_match: '', other_port: '',
};

function candidatesHTML(c) {
  const rows = c.map((x) => {
    const cls = OUTCOME_CLS[x.outcome] ?? '';
    return `<tr${x.src ? ` class="click" data-file="${esc(x.src.file)}" data-line="${x.src.line}" data-end="${x.src.end_line}"` : ''}>` +
      `<td class="mono cd${Math.min(x.depth, 6)}">${x.depth ? '↳ ' : ''}${esc(x.label)}</td>` +
      `<td><span class="chip ${cls}">${esc(has('outcome.' + x.outcome) ? t('outcome.' + x.outcome) : x.outcome)}</span>${x.detail ? ` <code>${esc(x.detail)}</code>` : ''}</td>` +
      `<td>${srcLink(x.src)}</td></tr>`;
  }).join('');
  return `<details class="cands"${c.length <= 8 ? ' open' : ''}><summary>${esc(t('cand.show', { n: c.length }))}</summary><table class="tbl">${rows}</table></details>`;
}

function statusHTML(res) {
  if (res.status_from_upstream) return `<span class="status up">${esc(t('result.status_upstream'))}</span>`;
  if (!res.status) return '';
  return `<span class="status s${String(res.status)[0]}">${res.status}</span>`;
}

function headersTable(list) {
  return `<table class="tbl">${list.map((h) => `<tr><td class="mono">${esc(h.name)}</td><td class="mono">${esc(h.value)}</td></tr>`).join('')}</table>`;
}

function renderResult() {
  renderJumps();
  const box = $('#result');
  const res = state.result;
  if (!res) {
    box.innerHTML = `<p class="placeholder">${esc(t('result.none'))}</p>`;
    return;
  }
  const kindLabel = has('kind.' + res.kind) ? t('kind.' + res.kind) : res.kind;
  let main = res.target || '';
  if (res.kind === 'return') main = res.body ? JSON.stringify(res.body) : '';
  if (res.kind === 'error' || res.kind === 'no_server' || res.kind === 'no_config') main = main || '';
  let html = `<div class="card"><div class="res-head">${statusHTML(res)}<div class="res-main"><span class="kind">${esc(kindLabel)}</span>` +
    `<div class="target">${esc(main)}</div></div>` +
    `<button class="btn btn-ghost sm" type="button" id="copy-json">${esc(t('result.copy_json'))}</button></div><dl class="kv">`;
  if (res.server) html += `<dt>${esc(t('result.server'))}</dt><dd><code>${esc(res.server.label)}</code> ${srcLink(res.server.src)}</dd>`;
  if (res.kind !== 'no_server' && res.kind !== 'no_config') {
    html += `<dt>${esc(t('result.location'))}</dt><dd>${res.location ? `<code>${esc(res.location.label)}</code> ${srcLink(res.location.src)}` : esc(t('result.location_none'))}</dd>`;
    html += `<dt>${esc(t('result.final_uri'))}</dt><dd><code>${esc(res.uri)}</code></dd>`;
    if (res.args) html += `<dt>${esc(t('result.args'))}</dt><dd><code>${esc(res.args)}</code></dd>`;
  }
  if (res.handler) html += `<dt>${esc(t('result.handler'))}</dt><dd><code>${esc(res.handler)}</code> ${srcLink(res.handler_src)}</dd>`;
  if (res.upstream) html += `<dt>${esc(t('result.upstream', { name: res.upstream }))}</dt><dd>${(res.upstream_servers || []).map((s) => `<code>${esc(s)}</code>`).join(' ')}</dd>`;
  if (res.redirects) html += `<dt></dt><dd class="hint">${esc(t('result.redirects', { n: res.redirects }))}</dd>`;
  html += '</dl>';
  if (res.params?.length) {
    const key = res.kind === 'proxy' ? 'result.proxy_headers' : 'result.params';
    html += `<details class="more" open><summary>${esc(t(key))}</summary>${headersTable(res.params)}</details>`;
  }
  if (res.headers?.length) html += `<details class="more"><summary>${esc(t('result.headers'))}</summary>${headersTable(res.headers)}</details>`;
  if (res.notes?.length) html += `<ul class="warns">${res.notes.map((n) => `<li>${noteHTML(n)}</li>`).join('')}</ul>`;
  html += '</div>';

  html += `<h3 class="sub">${esc(t('result.trace'))}</h3><ol class="steps">`;
  res.steps.forEach((s, i) => {
    const ph = has('phase.' + s.phase) ? t('phase.' + s.phase) : s.phase;
    html += `<li class="st ph-${esc(s.phase)} lv-${esc(s.level)}${s.src ? ' has-src' : ''}${i === state.selStep ? ' sel' : ''} d${Math.min(s.depth, 6)}" data-i="${i}">` +
      `<div class="top"><span class="ph">${esc(ph)}</span><span class="msg">${stepHTML(s)}</span>${srcLink(s.src)}</div>` +
      (s.candidates?.length ? candidatesHTML(s.candidates) : '') + '</li>';
  });
  html += '</ol>';
  box.innerHTML = html;
  $('#copy-json').addEventListener('click', async () => {
    try { await navigator.clipboard.writeText(JSON.stringify(res, null, 2)); toast(t('common.copied')); } catch { /* clipboard denied */ }
  });
}

function renderVars() {
  const box = $('#vars');
  const vars = state.result?.vars;
  if (!vars?.length) {
    box.innerHTML = `<p class="placeholder">${esc(t('vars.empty'))}</p>`;
    return;
  }
  box.innerHTML = `<h3 class="sub">${esc(t('result.vars'))}</h3><table class="tbl"><tr><th>${esc(t('vars.name'))}</th><th>${esc(t('vars.value'))}</th></tr>` +
    vars.map((v) => `<tr><td class="mono">${esc(v.name)}</td><td class="mono">${v.value === '' ? `<span class="hint">${esc(t('common.empty'))}</span>` : esc(v.value)}</td></tr>`).join('') + '</table>';
}

// ---------- history / batch / disk ----------

async function loadHistory() {
  try {
    const data = await request('GET', '/api/history');
    const ul = $('#history');
    if (!data.items.length) {
      ul.innerHTML = `<li class="hint">${esc(t('history.empty'))}</li>`;
      return;
    }
    const fmt = new Intl.DateTimeFormat(currentLang(), { timeStyle: 'medium' });
    ul.innerHTML = data.items.map((h) => `<li data-id="${h.id}" title="${esc(t('history.rerun'))}"><span class="h-url"><b>${esc(h.request.method || 'GET')}</b> ${esc(h.request.url)}</span>` +
      `<span class="h-meta">${h.status ? `<span class="chip">${h.status}</span> ` : ''}${esc(has('kind.' + h.kind) ? t('kind.' + h.kind) : h.kind)}` +
      `${h.location ? `<br><code>${esc(h.location)}</code>` : ''}<br>${esc(fmt.format(new Date(h.time)))}</span></li>`).join('');
    ul.querySelectorAll('li[data-id]').forEach((li) => {
      const h = data.items.find((x) => String(x.id) === li.dataset.id);
      li.addEventListener('click', () => {
        $('#url').value = h.request.url;
        $('#method').value = h.request.method || 'GET';
        $('#headers').value = (h.request.headers || []).map((x) => `${x.name}: ${x.value}`).join('\n');
        if (h.request.remote_addr) $('#remote-addr').value = h.request.remote_addr;
        showTab('explain');
        trace({ history: false });
      });
    });
  } catch (e) { fail(e); }
}

async function runBatch() {
  const urls = $('#batch-urls').value.split('\n').map((s) => s.trim()).filter(Boolean);
  const req = currentRequest();
  try {
    const data = await request('POST', '/api/trace/batch', { urls, method: req.method, headers: req.headers, remote_addr: req.remote_addr });
    const rows = data.items.map((it) => `<tr class="click" data-url="${esc(it.url)}"><td class="mono">${esc(it.url)}</td>` +
      `<td class="nowrap">${it.status ? `<span class="chip ${it.status < 300 ? 'ok' : it.status < 400 ? 'mid' : 'bad'}">${it.status}</span> ` : ''}${esc(has('kind.' + it.kind) ? t('kind.' + it.kind) : it.kind)}${it.notes ? ' <span class="chip warn">!</span>' : ''}</td>` +
      `<td class="mono">${it.location ? esc(it.location.label) : '—'}</td><td class="mono">${esc(it.target || it.uri || '')}</td></tr>`).join('');
    $('#batch-result').innerHTML = `<table class="tbl"><tr><th>${esc(t('batch.url'))}</th><th>${esc(t('batch.result'))}</th><th>${esc(t('batch.location'))}</th><th>${esc(t('batch.target'))}</th></tr>${rows}</table>`;
    $$('#batch-result tr.click').forEach((tr) => tr.addEventListener('click', () => {
      $('#url').value = tr.dataset.url;
      showTab('explain');
      trace({ history: true });
    }));
  } catch (e) { fail(e); }
}

function renderDisk() {
  const fs = state.config?.fs || { mode: 'list', paths: [] };
  const mode = fs.mode || 'list';
  $$('input[name="disk-mode"]').forEach((r) => { r.checked = r.value === mode; });
  $('#disk-paths').value = (fs.paths || []).join('\n');
  $('#disk-paths').disabled = mode !== 'list';
}

async function saveDisk() {
  const mode = $('input[name="disk-mode"]:checked')?.value || 'list';
  const paths = $('#disk-paths').value.split('\n').map((s) => s.trim()).filter(Boolean);
  try {
    const fs = await request('PUT', '/api/fs', { mode, paths });
    state.config.fs = fs;
    persist();
    toast(t('disk.saved'));
    trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
}

function showTab(name) {
  $$('.tab').forEach((b) => b.classList.toggle('active', b.dataset.tab === name));
  $$('.tab-body').forEach((p) => { p.hidden = p.dataset.panel !== name; });
  if (name === 'history') loadHistory();
}

// ---------- uploads ----------

let mergeNext = false;

// Files the server ignores anyway: macOS metadata and git internals.
function junkPath(p) {
  const base = p.split('/').pop();
  return !p || p.startsWith('__MACOSX/') || p.includes('/__MACOSX/') || base === '.DS_Store' || base.startsWith('._') ||
    p.startsWith('.git/') || p.includes('/.git/');
}

// prepareUpload reads the files (and the archives) in the browser, so that
// secrets are found before anything is sent. Archives the browser cannot
// open go to the server as they are.
async function prepareUpload(entries) {
  const parts = [];
  const skipped = [];
  const dec = new TextDecoder('utf-8', { fatal: true });
  const addText = (path, bytes) => {
    if (junkPath(path)) return;
    if (bytes.length > MAX_FILE) { skipped.push(path); return; }
    let text;
    try { text = dec.decode(bytes); } catch { skipped.push(path); return; }
    if (text.slice(0, 8192).includes('\0')) { skipped.push(path); return; }
    parts.push({ path, text, secret: secretKind(path, text) });
  };
  for (const { file, path } of entries) {
    if (isArchive(path)) {
      if (!canExpand()) { parts.push({ path, file, secret: '' }); continue; }
      const a = await expand(file);
      skipped.push(...a.skipped);
      for (const f of a.files) addText(f.path, f.bytes);
    } else if (file.size > MAX_FILE) {
      skipped.push(path);
    } else {
      addText(path, new Uint8Array(await file.arrayBuffer()));
    }
  }
  return { parts, skipped };
}

// confirmSecrets warns about htpasswd files and private keys. On "continue"
// they are uploaded without their contents.
function confirmSecrets(list) {
  const box = document.createElement('div');
  const p1 = document.createElement('p');
  p1.textContent = t('secrets.text', { count: list.length });
  const ul = document.createElement('ul');
  ul.className = 'modal-list';
  for (const s of list.slice(0, 30)) {
    const li = document.createElement('li');
    li.innerHTML = `<code>${esc(s.path)}</code> <span class="chip warn">${esc(t('secrets.kind_' + s.secret))}</span>`;
    ul.append(li);
  }
  if (list.length > 30) {
    const li = document.createElement('li');
    li.className = 'hint';
    li.textContent = t('secrets.more', { count: list.length - 30 });
    ul.append(li);
  }
  const p2 = document.createElement('p');
  p2.className = 'hint';
  p2.textContent = t('secrets.note');
  box.append(p1, ul, p2);
  return modal({
    title: t('secrets.title'),
    body: box,
    cancel: false,
    className: 'warn',
    buttons: [
      { label: t('common.cancel'), value: false, kind: 'ghost' },
      { label: t('secrets.continue'), value: true, kind: 'primary', autofocus: true },
    ],
  });
}

async function upload(entries, merge) {
  if (!entries.length) return;
  let prep;
  try {
    prep = await prepareUpload(entries);
  } catch (e) {
    console.error(e);
    toast(t('errors.bad_archive'), 'err');
    return;
  }
  if (!prep.parts.length) {
    toast(t('errors.no_text_files'), 'err');
    if (prep.skipped.length) toast(t('toast.skipped', { files: prep.skipped.slice(0, 8).join(', ') }), 'warn');
    return;
  }
  const secrets = prep.parts.filter((x) => x.secret);
  if (secrets.length && !(await confirmSecrets(secrets))) return;
  const fd = new FormData();
  // The path goes in its own field too: browsers and servers may cut the
  // folders off a multipart file name.
  for (const part of prep.parts) {
    const text = part.secret ? t('secrets.placeholder') + '\n' : part.text;
    fd.append('path', part.path);
    fd.append('files', part.file || new Blob([text], { type: 'text/plain' }), part.path);
  }
  try {
    const data = await request('POST', '/api/config/upload' + (merge ? '?merge=1' : ''), fd);
    state.showStart = false;
    if (!merge) { state.file = null; state.focus = null; }
    setConfig(data.state);
    persist();
    toast(t('toast.loaded', { files: data.state.files.length }));
    if (secrets.length) toast(t('toast.secrets_stripped', { count: secrets.length }));
    const skipped = [...prep.skipped, ...(data.skipped || [])];
    if (skipped.length) toast(t('toast.skipped', { files: skipped.slice(0, 8).join(', ') }), 'warn');
    trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
}

function filesFromInput(input) {
  return [...input.files].map((f) => ({ file: f, path: f.webkitRelativePath || f.name }));
}

async function entriesFromDrop(dt) {
  const roots = [];
  for (const item of dt.items || []) {
    if (item.kind !== 'file') continue;
    const entry = item.webkitGetAsEntry ? item.webkitGetAsEntry() : null;
    roots.push(entry || item.getAsFile());
  }
  const out = [];
  const walk = async (entry, prefix) => {
    if (entry instanceof File) { out.push({ file: entry, path: entry.name }); return; }
    if (entry.isFile) {
      const f = await new Promise((res, rej) => entry.file(res, rej));
      out.push({ file: f, path: prefix + f.name });
    } else if (entry.isDirectory) {
      const reader = entry.createReader();
      for (;;) {
        const batch = await new Promise((res, rej) => reader.readEntries(res, rej));
        if (!batch.length) break;
        for (const e of batch) await walk(e, prefix + entry.name + '/');
      }
    }
  };
  for (const r of roots) if (r) await walk(r, '');
  return out;
}

async function pasteLoad() {
  const text = $('#paste-text').value;
  try {
    const st = await request('POST', '/api/config/text', { text, name: $('#paste-name').value.trim() });
    state.showStart = false;
    state.file = null;
    setConfig(st);
    persist();
    toast(t('toast.loaded', { files: st.files.length }));
    trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
}

async function loadExample() {
  try {
    const st = await request('POST', '/api/config/example', {});
    state.showStart = false;
    state.file = null;
    setConfig(st);
    persist();
    if (!$('#url').value.trim()) $('#url').value = 'https://example.com/api/v2/users?id=7';
    trace({ history: true });
  } catch (e) { fail(e); }
}

// ---------- session & browser storage ----------
// The workspace is kept in IndexedDB: after every change the browser reads
// it back from the server and stores it, and when the server has lost the
// session the copy is put into a new one. Other tabs hear about changes on
// a BroadcastChannel.

const WS_KEY = 'workspace';
const INTRO_KEY = 'nuc.intro';
const bc = 'BroadcastChannel' in window ? new BroadcastChannel('nuc') : null;
let persistQueue = Promise.resolve();

function queue(fn) {
  persistQueue = persistQueue.then(fn).catch((e) => console.warn('persist', e));
  return persistQueue;
}

// persist stores the whole workspace in the browser.
function persist() {
  return queue(async () => {
    const ws = await request('GET', '/api/workspace');
    if (await idbSet(WS_KEY, ws)) bc?.postMessage('changed');
  });
}

// persistHistory stores only the history, so a trace does not move all files.
function persistHistory() {
  return queue(async () => {
    const [data, ws] = await Promise.all([request('GET', '/api/history'), idbGet(WS_KEY)]);
    if (!ws) return;
    ws.history = data.items;
    if (await idbSet(WS_KEY, ws)) bc?.postMessage('history');
  });
}

function hasWorkspace(ws) {
  return !!ws && (ws.files?.length > 0 || ws.history?.length > 0 || ws.fs?.paths?.length > 0);
}

// restoreWorkspace puts the browser copy into the current server session.
async function restoreWorkspace() {
  const ws = await idbGet(WS_KEY);
  if (!hasWorkspace(ws)) return false;
  await request('PUT', '/api/workspace', ws, { noRetry: true });
  return true;
}

function renderSessionInfo() {
  $('#session-info').textContent = t('header.session');
  $('#session-info').title = state.ttl ? t('header.session_title', { ttl: fmtTTL(state.ttl) }) : '';
}

function clearView() {
  state.result = null;
  state.file = null;
  state.focus = null;
  state.showStart = false;
  state.fileCache.clear();
  $('#batch-result').innerHTML = '';
  $('#history').innerHTML = '';
  stopEdit();
}

async function doReset() {
  const ok = await confirmModal({ title: t('header.reset_title'), text: t('header.reset_confirm'), ok: t('header.reset'), danger: true });
  if (!ok) return;
  try {
    await persistQueue;
    await idbClear();
    const s = await resetSession();
    state.ttl = s.ttl_seconds || state.ttl;
    clearView();
    await loadConfig();
    bc?.postMessage('reset');
    toast(t('toast.reset_done'));
  } catch (e) { fail(e); }
}

// Another tab changed the shared workspace.
function onBroadcast(msg) {
  if (msg === 'history') {
    if (!$('[data-panel="history"]').hidden) loadHistory();
    return;
  }
  if (msg === 'reset') clearView();
  state.fileCache.clear();
  loadConfig().then(() => { if (state.config?.files.length) trace({ history: false, quiet: true }); }).catch(fail);
}

// ---------- about / privacy ----------

function showAbout() {
  const box = document.createElement('div');
  box.className = 'about';
  const para = (key, params, cls = '') => {
    const p = document.createElement('p');
    if (cls) p.className = cls;
    p.textContent = t(key, params);
    return p;
  };
  const head = (key) => {
    const h = document.createElement('h3');
    h.className = 'sub';
    h.textContent = t(key);
    return h;
  };
  const list = (keys, params) => {
    const ul = document.createElement('ul');
    ul.className = 'about-list';
    for (const k of keys) {
      const li = document.createElement('li');
      li.textContent = t(k, params);
      ul.append(li);
    }
    return ul;
  };
  const ttl = { ttl: fmtTTL(state.ttl || 7200) };
  box.append(
    para('about.lead'),
    list(['about.what_1', 'about.what_2', 'about.what_3']),
    head('about.privacy'),
    list(['about.privacy_1', 'about.privacy_2', 'about.privacy_3', 'about.privacy_4', 'about.privacy_5'], ttl),
    para('about.caution', null, 'about-caution'),
    para('about.version', { version: $('#app-ver').textContent.trim() }, 'about-version'),
  );
  return modal({
    title: t('about.title'),
    body: box,
    wide: true,
    buttons: [{ label: t('about.ok'), value: true, kind: 'primary', autofocus: true }],
  });
}

async function maybeIntro() {
  if (document.body.dataset.intro !== '1') return;
  try { if (localStorage.getItem(INTRO_KEY) === '1') return; } catch { /* storage disabled */ }
  await showAbout();
  try { localStorage.setItem(INTRO_KEY, '1'); } catch { /* storage disabled */ }
}

// ---------- language ----------

function fillLangs() {
  const sel = $('#lang');
  sel.innerHTML = languages().map((l) => `<option value="${l.code}">${esc(l.name)}</option>`).join('');
  sel.value = currentLang();
  sel.hidden = languages().length < 2;
}

async function changeLang(code) {
  try {
    await setLang(code);
    applyDOM();
    renderSessionInfo();
    renderLayoutButton();
    if (state.config) renderSide();
    renderResult();
    renderVars();
    if (!state.file) showSourceEmpty();
  } catch (e) { fail(e); }
}

// ---------- wiring ----------

function wire() {
  $('#url').addEventListener('input', liveTrace);
  $('#url').addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); trace({ history: true }); } });
  $('#method').addEventListener('change', liveTrace);
  $('#headers').addEventListener('input', liveTrace);
  $('#remote-addr').addEventListener('input', liveTrace);
  $('#live').addEventListener('change', saveRequest);
  $('#trace-btn').addEventListener('click', () => trace({ history: true }));
  $('#opts-toggle').addEventListener('click', () => toggleOpts());
  $('#theme').addEventListener('click', () => {
    const next = document.documentElement.getAttribute('data-theme') === 'light' ? 'dark' : 'light';
    document.documentElement.setAttribute('data-theme', next);
    try { localStorage.setItem('nuc.theme', next); } catch { /* ignore */ }
  });
  $('#lang').addEventListener('change', (e) => changeLang(e.target.value));
  $('#reset').addEventListener('click', doReset);
  $('#about').addEventListener('click', () => showAbout());
  $('#app-ver').addEventListener('click', () => showAbout());

  $$('.tab').forEach((b) => b.addEventListener('click', () => showTab(b.dataset.tab)));
  $('#history-clear').addEventListener('click', async () => {
    try { await request('DELETE', '/api/history'); loadHistory(); persistHistory(); } catch (e) { fail(e); }
  });
  $('#batch-run').addEventListener('click', runBatch);
  $('#batch-urls').addEventListener('keydown', (e) => { if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) runBatch(); });
  $('#disk-save').addEventListener('click', saveDisk);
  $$('input[name="disk-mode"]').forEach((r) => r.addEventListener('change', () => { $('#disk-paths').disabled = r.value !== 'list' && r.checked; }));

  $('#edit-file').addEventListener('click', startEdit);
  $('#cancel-edit').addEventListener('click', () => { stopEdit(); applyMarks(); });
  $('#save-file').addEventListener('click', saveEdit);
  const ed = $('#code-edit');
  ed.addEventListener('keydown', edKeydown);
  ed.addEventListener('input', () => { edSchedule(); edReveal(); });
  for (const ev of ['keyup', 'mouseup', 'focus']) ed.addEventListener(ev, () => edMarks());
  document.addEventListener('selectionchange', () => {
    if (state.editing && document.activeElement === ed) { edMarks(); edReveal(); }
  });
  $('#goto-result').addEventListener('click', () => gotoSrc(resultSrc()));
  $('#goto-error').addEventListener('click', () => gotoSrc(state.config?.error, true));

  // uploads
  const fileInput = $('#file-input');
  const folderInput = $('#folder-input');
  $('#pick-files').addEventListener('click', () => { mergeNext = false; fileInput.click(); });
  $('#pick-folder').addEventListener('click', () => { mergeNext = false; folderInput.click(); });
  $('#add-files').addEventListener('click', () => { mergeNext = true; fileInput.click(); });
  $('#add-folder').addEventListener('click', () => { mergeNext = true; folderInput.click(); });
  for (const input of [fileInput, folderInput]) {
    input.addEventListener('change', () => {
      upload(filesFromInput(input), mergeNext);
      input.value = '';
    });
  }
  $('#replace-config').addEventListener('click', () => { state.showStart = true; $('#start').hidden = false; renderStartCancel(); });
  $('#clear-config').addEventListener('click', async () => {
    const ok = await confirmModal({ title: t('files.clear_title'), text: t('files.clear_confirm'), ok: t('files.clear'), danger: true });
    if (!ok) return;
    try { state.result = null; setConfig(await request('DELETE', '/api/config')); persist(); } catch (e) { fail(e); }
  });
  $('#show-paste').addEventListener('click', () => { $('#paste').hidden = !$('#paste').hidden; $('#paste-text').focus(); });
  $('#paste-load').addEventListener('click', pasteLoad);
  $('#load-example').addEventListener('click', loadExample);

  let dragDepth = 0;
  window.addEventListener('dragenter', (e) => {
    if (![...(e.dataTransfer?.types || [])].includes('Files')) return;
    dragDepth++;
    $('#drop-overlay').hidden = false;
  });
  window.addEventListener('dragleave', () => { dragDepth = Math.max(0, dragDepth - 1); if (!dragDepth) $('#drop-overlay').hidden = true; });
  window.addEventListener('dragover', (e) => { if ([...(e.dataTransfer?.types || [])].includes('Files')) e.preventDefault(); });
  window.addEventListener('drop', async (e) => {
    if (![...(e.dataTransfer?.types || [])].includes('Files')) return;
    e.preventDefault();
    dragDepth = 0;
    $('#drop-overlay').hidden = true;
    upload(await entriesFromDrop(e.dataTransfer), false);
  });

  // jump to source from any src link or outline entry
  document.addEventListener('click', (e) => {
    const el = e.target.closest('[data-file][data-line]');
    if (!el || el.closest('#files')) return;
    const step = el.closest('.st');
    if (step) {
      state.selStep = Number(step.dataset.i);
      $$('.st.sel').forEach((x) => x.classList.remove('sel'));
      step.classList.add('sel');
    }
    jumpTo(el.dataset.file, el.dataset.line, el.dataset.end);
  });
  $('#result').addEventListener('click', (e) => {
    const st = e.target.closest('.st.has-src');
    if (!st || e.target.closest('[data-file]') || e.target.closest('details')) return;
    const s = state.result?.steps[Number(st.dataset.i)];
    if (!s?.src) return;
    state.selStep = Number(st.dataset.i);
    $$('.st.sel').forEach((x) => x.classList.remove('sel'));
    st.classList.add('sel');
    jumpTo(s.src.file, s.src.line, s.src.end_line);
  });

  setRestorer(restoreWorkspace);
  onSessionRenewed((restored) => {
    if (restored) toast(t('toast.session_restored'));
    state.fileCache.clear();
    loadConfig().catch(fail);
  });
  bc?.addEventListener('message', (e) => onBroadcast(e.data));
}

// ---------- layout & pane sizes ----------
// Two layouts: three columns, or files and code on top with the trace below
// (the phone layout, also on a desktop). The side column width and the
// explain column width / trace height can be dragged; they live in
// localStorage. Double-click a handle to go back to the default size.

const COLS_KEY = 'nuc.cols';
const LAYOUT_KEY = 'nuc.layout';
const MIN_SIDE = 180;
const MIN_SOURCE = 320;
const MIN_EXPLAIN = 340;
const MIN_TOP = 160;     // stacked: files and code
const MIN_BOTTOM = 160;  // stacked: the trace
const wide = window.matchMedia('(min-width: 1181px)');

function layout() {
  return document.documentElement.dataset.layout === 'stacked' ? 'stacked' : 'columns';
}

// stacked reports whether the trace is below the code right now: by choice
// on a wide screen, always on a narrow one (where nothing can be dragged).
function stacked() { return layout() === 'stacked' && wide.matches; }

function renderLayoutButton() {
  const b = $('#layout');
  const st = layout() === 'stacked';
  b.setAttribute('aria-pressed', String(st));
  const label = t(st ? 'header.layout_columns' : 'header.layout_stacked');
  b.title = label;
  b.setAttribute('aria-label', label);
  const h = $('#explain .col-resizer');
  h.setAttribute('aria-orientation', stacked() ? 'horizontal' : 'vertical');
}

function loadCols() {
  try {
    const c = JSON.parse(localStorage.getItem(COLS_KEY) || '{}');
    return c && typeof c === 'object' ? c : {};
  } catch { return {}; }
}

function saveCols(c) {
  try { localStorage.setItem(COLS_KEY, JSON.stringify(c)); } catch { /* private mode */ }
}

// clampCols keeps every pane usable in the current window. Columns mode
// uses side + explain widths, stacked mode side width + explain height.
function clampCols(c) {
  const box = $('#workspace').getBoundingClientRect();
  const out = {};
  if (stacked()) {
    if (c.side) out.side = Math.min(Math.max(MIN_SIDE, c.side), box.width - MIN_SOURCE);
    if (c.explainH) out.explainH = Math.min(Math.max(MIN_BOTTOM, c.explainH), box.height - MIN_TOP);
    return out;
  }
  const side = c.side ? Math.max(MIN_SIDE, c.side) : $('#side').getBoundingClientRect().width;
  if (c.side) out.side = Math.min(side, box.width - MIN_SOURCE - MIN_EXPLAIN);
  if (c.explain) out.explain = Math.min(Math.max(MIN_EXPLAIN, c.explain), box.width - (out.side || side) - MIN_SOURCE);
  return out;
}

function applyCols(c) {
  const ws = $('#workspace');
  const v = clampCols(c);
  const props = { side: '--w-side', explain: '--w-explain', explainH: '--h-explain' };
  for (const [k, prop] of Object.entries(props)) {
    if (v[k] > 0) ws.style.setProperty(prop, `${Math.round(v[k])}px`);
    else ws.style.removeProperty(prop);
  }
}

function initLayout(cols) {
  renderLayoutButton();
  const relayout = () => { applyCols(cols); renderLayoutButton(); };
  wide.addEventListener('change', relayout);
  $('#layout').addEventListener('click', () => {
    const next = layout() === 'stacked' ? 'columns' : 'stacked';
    document.documentElement.dataset.layout = next;
    try { localStorage.setItem(LAYOUT_KEY, next); } catch { /* private mode */ }
    relayout();
    if (state.focus?.file === state.file) scrollToLine(state.focus.line);
  });
}

function initResizers() {
  const cols = loadCols();
  applyCols(cols);
  initLayout(cols);
  window.addEventListener('resize', debounce(() => applyCols(cols), 80));
  for (const h of $$('.col-resizer')) {
    const col = h.dataset.col;
    const pane = col === 'side' ? $('#side') : $('#explain');
    // the explain handle sets the height of the trace in stacked mode
    const key = () => (col === 'explain' && stacked() ? 'explainH' : col);
    const set = (k, v) => { cols[k] = v; applyCols(cols); };
    const finish = () => {
      for (const [k, v] of Object.entries(clampCols(cols))) cols[k] = Math.round(v);
      saveCols(cols);
    };
    h.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      e.preventDefault();
      h.setPointerCapture(e.pointerId);
      h.classList.add('active');
      const k = key();
      const cls = k === 'explainH' ? 'resizing-row' : 'resizing';
      document.body.classList.add(cls);
      const box = $('#workspace').getBoundingClientRect();
      const move = (ev) => {
        if (k === 'explainH') set(k, box.bottom - ev.clientY);
        else set(k, col === 'side' ? ev.clientX - box.left : box.right - ev.clientX);
      };
      const up = () => {
        h.removeEventListener('pointermove', move);
        h.removeEventListener('pointerup', up);
        h.removeEventListener('pointercancel', up);
        h.classList.remove('active');
        document.body.classList.remove(cls);
        finish();
      };
      h.addEventListener('pointermove', move);
      h.addEventListener('pointerup', up);
      h.addEventListener('pointercancel', up);
    });
    h.addEventListener('dblclick', () => {
      cols[key()] = 0;
      applyCols(cols);
      saveCols(cols);
    });
    h.addEventListener('keydown', (e) => {
      const k = key();
      const step = e.shiftKey ? 64 : 16;
      const r = pane.getBoundingClientRect();
      let v;
      if (k === 'explainH') {
        if (e.key !== 'ArrowUp' && e.key !== 'ArrowDown') return;
        v = r.height + (e.key === 'ArrowUp' ? step : -step);
      } else {
        if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
        v = r.width + step * (e.key === 'ArrowRight' ? 1 : -1) * (col === 'side' ? 1 : -1);
      }
      e.preventDefault();
      set(k, v);
      finish();
    });
  }
}

async function main() {
  try {
    await initI18n();
  } catch (e) {
    console.error(e);
  }
  fillLangs();
  applyDOM();
  restoreRequest();
  wire();
  initResizers();
  if (location.pathname !== '/') {
    $('#notfound').hidden = false;
    return;
  }
  try {
    const s = await ensureSession();
    state.ttl = s.ttl_seconds || 0;
    renderSessionInfo();
    // a live but empty server session while the browser has a copy: put it back
    if (!s.files && !s.history) await restoreWorkspace();
    await loadConfig();
    if ($('#url').value.trim()) trace({ history: false, quiet: true });
  } catch (e) { fail(e); }
  maybeIntro();
}

main();
