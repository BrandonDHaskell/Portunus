// Applies the saved or preferred theme before the page paints. Loaded
// synchronously in <head> so the page never flashes the other theme; it is a
// file rather than an inline script because the Content-Security-Policy
// allows scripts only from this server.
(function () {
  'use strict';
  var t = null;
  try { t = localStorage.getItem('theme'); } catch (e) { /* storage disabled */ }
  if (!t) {
    t = window.matchMedia('(prefers-color-scheme: dark)').matches ? 'dark' : 'light';
  }
  document.documentElement.setAttribute('data-theme', t);
})();
