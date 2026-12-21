// Applies the stored light/dark theme before the first paint.
(function () {
  var t = null;
  try { t = localStorage.getItem('nuc.theme'); } catch (e) { /* storage disabled */ }
  if (t !== 'light' && t !== 'dark') {
    t = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  }
  document.documentElement.setAttribute('data-theme', t);
})();
