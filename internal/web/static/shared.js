// The public page of a share link (internal/web/shared).
//
// For a visitor with no identity the page holds a <dialog>: this opens it as a
// modal, so the recipe is blurred behind it and Escape closes it, and its Close
// and "Just read it" buttons close it. Closed, the recipe is readable. Without
// scripts the dialog stays closed and the recipe is readable the same way.
//
// The dialog's sign-in route marks the add as pending in a cookie the server
// sets and clears. When the page comes back with it, the server marks the Add
// button data-add-now and this presses it once. Nothing in the address can ask
// for an add, and a reload or Back finds no mark left.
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

  var button = document.querySelector('[data-add-now]');
  if (button && button.form) button.form.requestSubmit(button);
})();
