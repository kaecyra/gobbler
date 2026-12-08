// Tabs (the WAI-ARIA tabs pattern), used by the Integrations and Maintenance
// sections of the Deployment page (internal/web/settings/settings.templ). The server
// renders every panel and marks the selected tab: aria-selected="true",
// tabindex="0", its panel shown and the others hidden. This script only moves
// that selection, on a click or with the arrow keys, Home and End, keeping one
// tab in the tab order (roving tabindex). Listeners are on the document, so a
// tab list htmx swaps in works without being set up again.
(function () {
  'use strict';

  function tabsOf(list) {
    return Array.prototype.slice.call(list.querySelectorAll('[role="tab"]'));
  }

  // reveal scrolls a tab list sideways, never the page, so tab is in view.
  function reveal(tab) {
    var list = tab.closest('[role="tablist"]');
    if (!list) return;
    var left = tab.offsetLeft;
    var right = left + tab.offsetWidth;
    if (left < list.scrollLeft) list.scrollLeft = left;
    else if (right > list.scrollLeft + list.clientWidth) list.scrollLeft = right - list.clientWidth;
  }

  function select(tab) {
    var list = tab.closest('[role="tablist"]');
    tabsOf(list).forEach(function (t) {
      var on = t === tab;
      t.setAttribute('aria-selected', on ? 'true' : 'false');
      t.tabIndex = on ? 0 : -1;
      var panel = document.getElementById(t.getAttribute('aria-controls'));
      if (panel) panel.hidden = !on;
    });
    reveal(tab);
  }

  // tabFor is the tab of a link to a tab panel, such as a Features row's link
  // to an integration, or null.
  function tabFor(link) {
    var hash = link.getAttribute('href');
    if (!hash || hash.charAt(0) !== '#' || hash.length < 2) return null;
    var panel = document.getElementById(hash.slice(1));
    if (!panel || panel.getAttribute('role') !== 'tabpanel') return null;
    return document.querySelector('[role="tab"][aria-controls="' + panel.id + '"]');
  }

  document.addEventListener('click', function (e) {
    var link = e.target instanceof Element ? e.target.closest('a[href^="#"]') : null;
    if (link) {
      // Open the tab before the browser scrolls to its panel, which is hidden
      // until then.
      var linked = tabFor(link);
      if (linked) select(linked);
      return;
    }
    var tab = e.target instanceof Element ? e.target.closest('[role="tab"]') : null;
    if (!tab || !tab.closest('[role="tablist"]')) return;
    select(tab);
    // Safari does not focus a button on click; the arrow keys need it focused.
    tab.focus();
  });

  document.addEventListener('keydown', function (e) {
    var tab = e.target instanceof Element ? e.target.closest('[role="tab"]') : null;
    var list = tab ? tab.closest('[role="tablist"]') : null;
    if (!list) return;
    var tabs = tabsOf(list);
    var i = tabs.indexOf(tab);
    var next;
    switch (e.key) {
      case 'ArrowRight': next = tabs[(i + 1) % tabs.length]; break;
      case 'ArrowLeft': next = tabs[(i - 1 + tabs.length) % tabs.length]; break;
      case 'Home': next = tabs[0]; break;
      case 'End': next = tabs[tabs.length - 1]; break;
      default: return;
    }
    e.preventDefault();
    select(next);
    next.focus();
  });

  // The server's selection may sit past the edge of a narrow strip.
  function revealSelected(root) {
    var sel = root.querySelectorAll('[role="tab"][aria-selected="true"]');
    for (var i = 0; i < sel.length; i++) reveal(sel[i]);
  }
  revealSelected(document);
  document.addEventListener('htmx:load', function (e) {
    if (e.target instanceof Element) revealSelected(e.target);
  });
})();
