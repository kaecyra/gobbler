// Shopping pages: the live phone view, the print button and the copy button. Plain JavaScript
// because HTMX has no server-sent-events extension in this build (ADR-00002).
// Without it the pages still work: a tap on an item posts its form and the
// server redirects back.
(function () {
  'use strict';

  var live = document.getElementById('live-items');
  var status = document.getElementById('live-status');
  var reload = document.getElementById('live-reload');

  // What the stream last said, and what a refused tap has to say over it until
  // the next list or tap.
  var stream = { text: 'Connecting', state: 'connecting' };
  var refusal = '';

  function showStatus() {
    if (!status) return;
    var text = stream.text;
    var state = stream.state;
    if (refusal) {
      text = refusal;
      state = 'error';
    } else if (anyUnsaved()) {
      text = 'Not saved yet. Retrying.';
      state = 'error';
    }
    status.textContent = text;
    status.setAttribute('data-state', state);
    // A reload is offered while the view is not live, because a stream that
    // keeps failing may mean the sign-in session ended, and a new page load
    // sends the person to sign in again. Not while a tap is unsaved: a reload
    // would lose it.
    if (reload) reload.hidden = state === 'live' || state === 'connecting' || anyUnsaved();
  }

  function setStatus(text, state) {
    stream = { text: text, state: state };
    showStatus();
  }

  if (reload) {
    reload.addEventListener('click', function () { window.location.reload(); });
  }

  var RETRY_MIN = 1000;
  var RETRY_MAX = 30000;
  var SAVE_TIMEOUT = 15000;
  // How long a saved tap still wins over a list that disagrees with it.
  var SETTLE = 2000;

  // Taps the server's list does not show yet, by item key. A tap changes the
  // page at once and is saved behind it. Each holds:
  //   want    the state the person asked for, '1' or '0'
  //   base    the last state the server is known to have, to go back to
  //   sending a save is on its way
  //   saved   the server took want, and a list showing it is on its way
  //   delay   the wait before the next try, 0 while no save has failed
  //   timer   the next try, or the end of the settling time
  var taps = new Map();

  function anyUnsaved() {
    var found = false;
    taps.forEach(function (tap) { if (tap.delay) found = true; });
    return found;
  }

  function rows(root, key) {
    return Array.prototype.filter.call(root.querySelectorAll('.item'), function (li) {
      return li.getAttribute('data-key') === key;
    });
  }

  function stateOf(li) {
    return li.getAttribute('data-checked') === 'true' ? '1' : '0';
  }

  // paint shows item key as ticked or not under root, in every group it is in,
  // and moves the basket's count and meter with it. It writes just what the
  // server would, so a list that only confirms a tap changes nothing. The one
  // exception is "Basket full", which is taken away here but only the server adds.
  function paint(root, key, want) {
    var changed = rows(root, key).filter(function (li) { return stateOf(li) !== want; });
    if (!changed.length) return;
    changed.forEach(function (li) {
      li.setAttribute('data-checked', String(want === '1'));
      li.querySelector('[role="checkbox"]').setAttribute('aria-checked', String(want === '1'));
      li.querySelector('input[name="checked"]').setAttribute('value', want === '1' ? '0' : '1');
    });
    var count = root.querySelector('[data-testid="basket-count"]');
    var tally = count && /^(\d+) of (\d+)(.*)$/.exec(count.textContent);
    if (!tally) return;
    // By recipe, one item of the list shows under each recipe that needs it.
    var items = root.querySelector('[data-testid="groups"]') ? 1 : changed.length;
    var total = Number(tally[2]);
    var ticked = Math.max(0, Math.min(total, Number(tally[1]) + (want === '1' ? items : -items)));
    count.textContent = ticked + ' of ' + total + tally[3];
    root.querySelector('.meter i').setAttribute('style', 'width:' + Math.floor(ticked * 100 / total) + '%;');
    var full = root.querySelector('[data-testid="basket-full"]');
    if (full && ticked < total) full.remove();
  }

  // save sends a tap. One item's saves go one at a time, so two quick taps
  // cannot reach the server in the wrong order.
  function save(key, tap, action) {
    if (tap.sending) return;
    clearTimeout(tap.timer);
    tap.sending = true;
    var sent = tap.want;
    var abort = new AbortController();
    var timeout = setTimeout(function () { abort.abort(); }, SAVE_TIMEOUT);
    fetch(action, {
      method: 'POST',
      headers: { 'X-Requested-With': 'fetch' },
      body: new URLSearchParams({ key: key, checked: sent }),
      keepalive: true,
      redirect: 'manual',
      signal: abort.signal,
    }).then(function (res) { return res.status; }, function () { return -1; }).then(function (code) {
      clearTimeout(timeout);
      tap.sending = false;
      if (taps.get(key) !== tap) return;
      if (code === 204) {
        tap.base = sent;
        tap.delay = 0;
        if (tap.want !== sent) {
          save(key, tap, action);
        } else {
          tap.saved = true;
          tap.timer = setTimeout(function () { settle(key, tap); }, SETTLE);
        }
      } else if (code === -1 || code === 429 || code >= 500) {
        // No signal, or the server is restarting: the tap stands, and is sent
        // again, slower each time up to a cap.
        tap.delay = Math.min(tap.delay ? tap.delay * 2 : RETRY_MIN, RETRY_MAX);
        tap.timer = setTimeout(function () { save(key, tap, action); }, tap.delay);
        tap.retry = function () { save(key, tap, action); };
      } else {
        // Refused, such as after the sign-in session ended.
        taps.delete(key);
        paint(live, key, tap.base);
        refusal = 'Could not save that tap. Try again.';
      }
      showStatus();
    });
  }

  // settle ends a saved tap's hold on the page. If the last list disagreed,
  // somebody else changed the item since, and theirs is the state to show.
  function settle(key, tap) {
    if (taps.get(key) !== tap) return;
    taps.delete(key);
    paint(live, key, tap.base);
  }

  // showList puts the server's list on the page, under the taps it does not
  // have yet. A list that matches the page is left alone, because replacing the
  // rows under a finger loses the tap.
  function showList(html) {
    var next = document.createElement('div');
    next.innerHTML = html;
    taps.forEach(function (tap, key) {
      var row = rows(next, key)[0];
      if (row) tap.base = stateOf(row);
      if (tap.saved && (!row || tap.base === tap.want)) {
        clearTimeout(tap.timer);
        taps.delete(key);
        return;
      }
      paint(next, key, tap.want);
    });
    if (next.innerHTML !== live.innerHTML) live.replaceChildren.apply(live, next.childNodes);
  }

  document.addEventListener('submit', function (e) {
    var form = e.target;
    if (!live || !form.matches || !form.matches('form[data-check]')) return;
    e.preventDefault();
    var key = form.querySelector('input[name="key"]').value;
    var want = form.querySelector('input[name="checked"]').value;
    var tap = taps.get(key);
    if (!tap) {
      tap = { base: want === '1' ? '0' : '1', sending: false, delay: 0 };
      taps.set(key, tap);
    }
    tap.want = want;
    tap.saved = false;
    refusal = '';
    paint(live, key, want);
    showStatus();
    save(key, tap, form.action);
  });

  // Back in signal: do not sit out the rest of a wait.
  window.addEventListener('online', function () {
    taps.forEach(function (tap) { if (tap.delay && tap.retry) tap.retry(); });
  });

  function follow(url) {
    var delay = RETRY_MIN;
    var source;

    function connect() {
      source = new EventSource(url);
      // Every connection, the first and each reconnect, begins with the whole
      // list, so a view that missed changes while it was away catches up.
      source.addEventListener('list', function (e) {
        delay = RETRY_MIN;
        refusal = '';
        showList(e.data);
        setStatus('Live', 'live');
      });
      source.addEventListener('gone', function () {
        source.close();
        taps.forEach(function (tap) { clearTimeout(tap.timer); });
        taps.clear();
        setStatus('This list was deleted.', 'error');
      });
      source.onerror = function () {
        if (source.readyState !== EventSource.CLOSED) {
          // The browser is retrying the dropped connection itself.
          setStatus('Reconnecting', 'error');
          return;
        }
        // The browser gave up: the answer was not an event stream (a 502 while
        // the server restarts, or a redirect to sign-in). It never
        // retries that, so do it here, slower each time up to a cap.
        source.close();
        setStatus('Reconnecting in ' + Math.round(delay / 1000) + 's', 'error');
        setTimeout(connect, delay);
        delay = Math.min(delay * 2, RETRY_MAX);
      };
    }

    connect();
  }

  if (live && window.EventSource) {
    follow(live.getAttribute('data-events'));
  }

  document.addEventListener('click', function (e) {
    if (e.target.closest && e.target.closest('button[data-print]')) window.print();
  });

  document.addEventListener('click', function (e) {
    var btn = e.target.closest ? e.target.closest('button[data-copy]') : null;
    if (!btn) return;
    var field = document.getElementById(btn.getAttribute('data-copy'));
    if (!field) return;
    field.select();
    var done = function () { btn.textContent = 'Copied'; };
    if (navigator.clipboard && navigator.clipboard.writeText) {
      navigator.clipboard.writeText(field.value).then(done, function () {
        btn.textContent = 'Press copy on the selected text';
      });
    } else {
      btn.textContent = 'Press copy on the selected text';
    }
  });
})();
