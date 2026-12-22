// Applies the stored light/dark theme and the layout before the first paint.
(function () {
  var t = null;
  var l = null;
  try {
    t = localStorage.getItem('nuc.theme');
    l = localStorage.getItem('nuc.layout');
  } catch (e) { /* storage disabled */ }
  if (t !== 'light' && t !== 'dark') {
    t = window.matchMedia && window.matchMedia('(prefers-color-scheme: light)').matches ? 'light' : 'dark';
  }
  document.documentElement.setAttribute('data-theme', t);
  document.documentElement.setAttribute('data-layout', l === 'stacked' ? 'stacked' : 'columns');
})();
