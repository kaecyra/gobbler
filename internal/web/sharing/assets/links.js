// The share links dialog of the recipe page (internal/web/sharing/links.templ).
// The Share button opens the native modal <dialog>; Escape closes it by itself.
// New link and Revoke are htmx forms that swap the dialog's body. Copy writes
// the link's full address to the clipboard. htmx swaps nothing on an error
// status or a dropped connection, so a failed request is said in the dialog;
// there is no retry button, pressing the control again is the retry.
(function () {
  'use strict';
  var dialog = document.getElementById('share-links-dialog');
  if (!dialog || typeof dialog.showModal !== 'function') return;

  var problem = dialog.querySelector('[data-share-error]');
  function say(text) {
    problem.textContent = text;
    problem.hidden = text === '';
  }

  document.addEventListener('click', function (e) {
    var t = e.target;
    if (!t.closest) return;
    if (t.closest('[data-share-open]')) {
      say('');
      if (!dialog.open) dialog.showModal();
      return;
    }
    if (t.closest('[data-share-close]')) {
      dialog.close();
      return;
    }
    var copy = t.closest('[data-share-copy]');
    if (copy) copyLink(copy);
  });

  function copyLink(btn) {
    say('');
    var url = btn.getAttribute('data-url');
    if (!navigator.clipboard || !navigator.clipboard.writeText) {
      say('Could not copy the link.');
      return;
    }
    navigator.clipboard.writeText(url).then(function () {
      btn.textContent = 'Copied';
      setTimeout(function () { btn.textContent = 'Copy'; }, 2000);
    }, function () {
      say('Could not copy the link.');
    });
  }

  function failed(e) {
    var form = e.detail && e.detail.elt && e.detail.elt.closest ? e.detail.elt.closest('form') : null;
    if (form && dialog.contains(form)) say(form.getAttribute('data-fail') || 'That did not work.');
  }
  dialog.addEventListener('htmx:responseError', failed);
  dialog.addEventListener('htmx:sendError', failed);
  dialog.addEventListener('htmx:beforeRequest', function () { say(''); });
})();
