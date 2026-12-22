// App-styled dialogs on top of <dialog>: focus stays inside, Esc and a click
// on the backdrop cancel. They replace the browser's confirm().
import { t, esc } from './i18n.js';

// modal shows a dialog and resolves with the value of the pressed button,
// or with `cancel` when it is dismissed. `body` is a DOM node or plain text.
export function modal({ title, body, buttons, cancel = null, wide = false, className = '' }) {
  return new Promise((resolve) => {
    const dlg = document.createElement('dialog');
    dlg.className = 'modal' + (wide ? ' wide' : '') + (className ? ' ' + className : '');
    const id = 'modal-' + Math.random().toString(36).slice(2);
    dlg.setAttribute('aria-labelledby', id + '-t');
    dlg.innerHTML = `<form method="dialog"><h2 id="${id}-t" class="modal-title">${esc(title)}</h2>` +
      '<div class="modal-body"></div><div class="modal-actions"></div></form>';
    const bodyBox = dlg.querySelector('.modal-body');
    if (body instanceof Node) bodyBox.append(body);
    else for (const para of String(body ?? '').split('\n\n')) {
      const p = document.createElement('p');
      p.textContent = para;
      bodyBox.append(p);
    }
    let result = cancel;
    const actions = dlg.querySelector('.modal-actions');
    for (const b of buttons) {
      const btn = document.createElement('button');
      btn.type = 'button';
      btn.className = 'btn ' + ({ primary: 'btn-primary', danger: 'btn-danger', ghost: 'btn-ghost' }[b.kind] || '');
      btn.textContent = b.label;
      if (b.autofocus) btn.autofocus = true;
      btn.addEventListener('click', () => { result = b.value; dlg.close(); });
      actions.append(btn);
    }
    dlg.addEventListener('cancel', () => { result = cancel; });
    // a click on the backdrop lands on the dialog element itself
    dlg.addEventListener('click', (e) => { if (e.target === dlg) { result = cancel; dlg.close(); } });
    dlg.addEventListener('close', () => { dlg.remove(); resolve(result); });
    document.body.append(dlg);
    dlg.showModal();
  });
}

// confirmModal asks a yes/no question; danger paints the OK button red.
export function confirmModal({ title, text, ok, danger = false }) {
  return modal({
    title,
    body: text,
    cancel: false,
    buttons: [
      { label: t('common.cancel'), value: false, kind: 'ghost' },
      { label: ok || t('common.ok'), value: true, kind: danger ? 'danger' : 'primary', autofocus: true },
    ],
  });
}
