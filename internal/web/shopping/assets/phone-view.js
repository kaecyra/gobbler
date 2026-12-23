// The phone view of a shopping list (docs/ui/design.md). Opening a list on a
// phone goes straight to its phone view, unless nothing is on it yet: the forms
// that fill it are on the list page. Leaving that view, by its toggle or
// by Edit, or submitting a form on the list page, holds for the rest of the
// browser tab, so the form posts that land back on the list do not bounce the
// person out of it.
//
// Loaded without defer, above the page's content, so the move happens before
// the first paint. The list page's script tag names the phone view in
// data-live, and carries data-empty while the list has no items. Without this script the toggle is still a plain link. Storage may
// be blocked, as in theme.js, so every access is guarded.
(function () {
  'use strict';

  var KEY = 'gob-list-view';

  function left() {
    try {
      return window.sessionStorage.getItem(KEY) === 'full';
    } catch (e) {
      // With no memory of the choice, moving would trap the person in the
      // phone view, so stay.
      return true;
    }
  }

  function remember(view) {
    try {
      window.sessionStorage.setItem(KEY, view);
    } catch (e) {
      // Not remembered; left() never moves anyone when storage is blocked.
    }
  }

  var live = document.currentScript.getAttribute('data-live');
  var empty = document.currentScript.hasAttribute('data-empty');
  if (live && !empty && window.matchMedia('(max-width: 40rem) and (pointer: coarse)').matches && !left()) {
    window.location.replace(live);
  }

  document.addEventListener('click', function (e) {
    var link = e.target.closest ? e.target.closest('a[data-list-view]') : null;
    if (link) remember(link.getAttribute('data-list-view'));
  });

  // A list opened with the phone held sideways is too wide to move, so no
  // choice is stored yet. Editing it is one: the page the form lands on stays
  // put once the phone is upright, a refused form's message included.
  if (live) {
    document.addEventListener('submit', function (e) {
      if (e.target.closest('.one-list')) remember('full');
    });
  }
})();
