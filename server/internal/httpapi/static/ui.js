// Admin UI behavior. It lives here, not in onclick attributes, because the
// Content-Security-Policy forbids inline script.
//
//   data-confirm="Message"  on a button or link: asks before acting.
//   data-copy="text"        on a button: copies text to the clipboard.
(function () {
  'use strict';

  var toggle = document.getElementById('theme-toggle');
  function showThemeIcon() {
    toggle.textContent = document.documentElement.getAttribute('data-theme') === 'dark' ? '☀' : '☾';
  }
  if (toggle) {
    showThemeIcon();
    toggle.addEventListener('click', function () {
      var h = document.documentElement;
      var next = h.getAttribute('data-theme') === 'dark' ? 'light' : 'dark';
      h.setAttribute('data-theme', next);
      try { localStorage.setItem('theme', next); } catch (e) { /* storage disabled */ }
      showThemeIcon();
    });
  }

  // One listener for the whole page. A click's default action (submitting
  // the form) runs after listeners, so preventDefault here stops it.
  document.addEventListener('click', function (ev) {
    if (!(ev.target instanceof Element)) {
      return;
    }
    var ask = ev.target.closest('[data-confirm]');
    if (ask && !window.confirm(ask.getAttribute('data-confirm'))) {
      ev.preventDefault();
      return;
    }
    var copy = ev.target.closest('[data-copy]');
    if (copy) {
      ev.preventDefault();
      navigator.clipboard.writeText(copy.getAttribute('data-copy'))
        .then(function () { copy.textContent = 'Copied!'; })
        .catch(function () { /* clipboard unavailable: leave the button as is */ });
    }
  });
})();
