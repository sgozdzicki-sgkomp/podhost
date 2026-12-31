// Browser terminal: xterm.js <-> panel WebSocket (which forwards to the agent).
// Binary frames carry terminal bytes. Browser text frames carry {"type":"resize",...}.
(function () {
  'use strict';
  var el = document.getElementById('terminal');
  var status = document.getElementById('term-status');
  if (!el || typeof Terminal === 'undefined') { return; }

  var term = new Terminal({
    cursorBlink: true,
    scrollback: 5000,
    fontSize: 14,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, monospace',
    theme: { background: '#0d1117', foreground: '#e6edf3' }
  });
  var fit = new FitAddon.FitAddon();
  term.loadAddon(fit);
  term.open(el);
  fit.fit();
  term.focus();

  function say(text) { if (status) { status.textContent = text; } }

  var popout = document.getElementById('terminal-popout');
  if (popout) {
    popout.addEventListener('click', function () {
      window.open(location.href, '_blank', 'noopener,noreferrer');
    });
  }
  var fullscreen = document.getElementById('terminal-fullscreen');
  if (fullscreen) {
    fullscreen.addEventListener('click', function () {
      if (document.fullscreenElement) {
        document.exitFullscreen();
      } else if (el.requestFullscreen) {
        el.requestFullscreen();
      }
    });
    document.addEventListener('fullscreenchange', function () {
      fullscreen.textContent = document.fullscreenElement ? 'Exit full screen' : 'Full screen';
      window.setTimeout(function () { fit.fit(); term.focus(); }, 50);
    });
  }

  var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  var url = proto + '//' + location.host + el.dataset.ws + '?cols=' + term.cols + '&rows=' + term.rows;
  var ws = new WebSocket(url);
  ws.binaryType = 'arraybuffer';
  var enc = new TextEncoder();

  ws.onopen = function () { say('Connected.'); };
  ws.onmessage = function (e) {
    if (typeof e.data === 'string') { term.write(e.data); } else { term.write(new Uint8Array(e.data)); }
  };
  ws.onclose = function (e) {
    var why = e.reason ? ' (' + e.reason + ')' : '';
    term.write('\r\n\x1b[33m[connection closed' + why + ']\x1b[0m\r\n');
    say('Disconnected' + why + '. Refresh the page to reconnect.');
  };
  ws.onerror = function () { say('Terminal connection error.'); };

  term.onData(function (d) { if (ws.readyState === 1) { ws.send(enc.encode(d)); } });
  term.onBinary(function (d) {
    if (ws.readyState !== 1) { return; }
    var b = new Uint8Array(d.length);
    for (var i = 0; i < d.length; i++) { b[i] = d.charCodeAt(i) & 255; }
    ws.send(b);
  });
  term.onResize(function (s) {
    if (ws.readyState === 1) { ws.send(JSON.stringify({ type: 'resize', cols: s.cols, rows: s.rows })); }
  });
  window.addEventListener('resize', function () { fit.fit(); });
})();
