// The operator's New ingredients page: what a cup weighs follows the chosen
// USDA food. Without it the weight shown is the suggested food's; the server
// works out the density either way.
(function () {
  'use strict';

  document.addEventListener('change', function (e) {
    if (!e.target.matches || !e.target.matches('select[data-food]')) return;
    var out = e.target.form.querySelector('output');
    out.value = e.target.selectedOptions[0].getAttribute('data-weight') || '';
  });
})();
