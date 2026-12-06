// The share links dialog of the recipe page (internal/web/sharing/links.templ),
// loaded by the dialog.
// The Share button opens the native modal <dialog> and, through htmx, fetches its
// body; Escape closes it by itself. Send, New link and Revoke are htmx forms that
// swap the dialog's body. Copy writes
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

  // A failed request is said in the dialog. The server can say what to say
  // (a change made but its list not drawn); otherwise the control that was
  // pressed says what it could not do.
  function failed(e) {
    var elt = e.detail && e.detail.elt;
    var holder = elt && elt.closest ? elt.closest('[data-fail]') : null;
    if (!holder || !(dialog.contains(holder) || holder.hasAttribute('data-share-open'))) return;
    var xhr = e.detail.xhr;
    var said = xhr && xhr.getResponseHeader ? xhr.getResponseHeader('X-Share-Problem') : null;
    say(said || holder.getAttribute('data-fail') || 'That did not work.');
  }
  document.addEventListener('htmx:responseError', failed);
  document.addEventListener('htmx:sendError', failed);
  document.addEventListener('htmx:beforeRequest', function (e) {
    var elt = e.detail && e.detail.elt;
    if (elt && elt.closest && (dialog.contains(elt) || elt.closest('[data-share-open]'))) say('');
  });
})();
