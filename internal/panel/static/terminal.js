// Terminal w przeglądarce: xterm.js <-> WebSocket do panelu (który przekazuje do agenta).
// Ramki binarne: bajty terminala. Ramki tekstowe z przeglądarki: {"type":"resize",...}.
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

  var proto = location.protocol === 'https:' ? 'wss:' : 'ws:';
  var url = proto + '//' + location.host + el.dataset.ws + '?cols=' + term.cols + '&rows=' + term.rows;
  var ws = new WebSocket(url);
  ws.binaryType = 'arraybuffer';
  var enc = new TextEncoder();

  ws.onopen = function () { say('Połączono.'); };
  ws.onmessage = function (e) {
    if (typeof e.data === 'string') { term.write(e.data); } else { term.write(new Uint8Array(e.data)); }
  };
  ws.onclose = function (e) {
    var why = e.reason ? ' (' + e.reason + ')' : '';
    term.write('\r\n\x1b[33m[połączenie zamknięte' + why + ']\x1b[0m\r\n');
    say('Rozłączono' + why + '. Odśwież stronę, aby połączyć ponownie.');
  };
  ws.onerror = function () { say('Błąd połączenia z terminalem.'); };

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
