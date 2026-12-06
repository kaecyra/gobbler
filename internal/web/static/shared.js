// The public page of a share link (internal/web/shared).
//
// For a visitor with no identity the page holds a <dialog>: this opens it as a
// modal, so the recipe is blurred behind it and Escape closes it, and its Close
// and "Just read it" buttons close it. Closed, the recipe is readable. Without
// scripts the dialog stays closed and the recipe is readable the same way.
//
// Signing in returns to the page with ?add=1, the add pending. A member of
// another household then presses the page's own Add button once; the parameter
// is dropped from the address first, so Back and a reload never add it again.
(function () {
  'use strict';

  var gate = document.getElementById('shared-gate');
  if (gate && typeof gate.showModal === 'function') {
    gate.showModal();
    // Focus the dialog itself, not its first control, so no ring is drawn on the
    // close button before anyone has pressed a key; Tab still reaches the controls.
    gate.focus();
    gate.addEventListener('click', function (e) {
      if (e.target.closest && e.target.closest('[data-gate-close]')) gate.close();
    });
  }

  var params = new URLSearchParams(window.location.search);
  if (params.get('add') === '1') {
    var button = document.querySelector('[data-add-pending-target]');
    params.delete('add');
    var query = params.toString();
    window.history.replaceState(null, '', window.location.pathname + (query ? '?' + query : ''));
    if (button && button.form) button.form.requestSubmit(button);
  }
})();
