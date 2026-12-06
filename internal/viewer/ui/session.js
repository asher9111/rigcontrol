// Session window: one remote monitor live, with mouse and keyboard in Control mode.
import { api, apiJSON, applyTheme } from './common.js';
import { FrameParser, tileType, paintTiles } from './frames.js';
import { scanFor, chordFor } from './keys.js';
import { normXY, WheelAccumulator, buttonChanges } from './input.js';

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;
const params = new URLSearchParams(location.search);
const M = params.get('m') || '';
const base = '/api/m/' + enc(M);

const BATCH_MS = 16;          // input batches go out at most this often
const MAX_BATCH = 500;        // events per POST
const BACKOFF_MIN = 1000, BACKOFF_MAX = 10000;
const STALL_MS = 10000;       // no message for this long (keepalives come every 2 s): reconnect
const SLOW_MS = 3000;         // latency shown as slow above this
const MAX_PENDING_PAINTS = 2; // stop reading while more frames than this wait to be painted
const DECODE_RESTART_MS = 5000; // at most one reconnect per this long after a tile failed to decode

const cv = $('cv');
const g = cv.getContext('2d', { alpha: false });

const st = {
  mode: params.get('mode') === 'view' ? 'view' : 'control',
  monitor: 0,             // requested monitor
  quality: 'balanced',
  fps: 10,
  fit: localStorage.getItem('rc.session.fit') !== '0',
  clipAuto: localStorage.getItem('rc.session.clip') !== '0',
  hidden: false,
  // stream
  loop: 0,                // bumps to stop the connection loop
  ctl: null,              // aborts the loop's current fetch and wait
  att: 0,                 // stream attempt; frames of an older attempt are never painted
  header: null,           // {rect:{x,y,w,h}, monitor} of the live stream
  lastSeq: -1,
  lastMsgAt: 0,
  paintChain: Promise.resolve(),
  pending: 0,
  decodeRestartAt: -Infinity, // when a failed tile decode last forced a reconnect
  // stats window
  bytes: 0, painted: 0, statAt: performance.now(), fpsNow: 0, kbpsNow: 0,
  // input
  held: new Map(),        // KeyboardEvent.code -> [scan, ext] the page believes is down
  buttons: 0,             // MouseEvent.buttons mask the page believes is down
  pos: { nx: 0, ny: 0 },
  endWhy: '',             // why the last stream ended (its 'E' message)
  msg: '', msgErr: false, msgKind: '', msgTimer: 0,
};

/* ---------- status ---------- */

function setConn(kind, text) {
  const c = $('conn');
  c.className = 'conn ' + kind;
  $('connText').textContent = text;
  const o = $('overlay');
  o.hidden = kind === 'live';
  o.textContent = text;
}

// say shows a message in the status bar; notes fade after 4 s, errors after 15 s.
function say(text, isErr) {
  st.msg = text; st.msgErr = !!isErr;
  const m = $('stMsg');
  m.textContent = text;
  m.classList.toggle('err', !!isErr);
  clearTimeout(st.msgTimer);
  if (text) st.msgTimer = setTimeout(() => say(''), isErr ? 15000 : 4000);
}

function renderStats() {
  const now = performance.now();
  const dt = (now - st.statAt) / 1000;
  if (dt >= 1) {
    st.fpsNow = st.painted / dt;
    st.kbpsNow = st.bytes * 8 / 1000 / dt;
    st.painted = 0; st.bytes = 0; st.statAt = now;
  }
  $('stFps').textContent = (st.header ? Math.round(st.fpsNow) : '–') + ' fps';
  $('stRate').textContent = (st.header ? Math.round(st.kbpsNow) : '–') + ' kbit/s';
  $('stSize').textContent = st.header ? 'Monitor ' + (st.header.monitor + 1) + ' · ' + st.header.rect.w + '×' + st.header.rect.h : '–';
  const last = $('stLast');
  if (st.header && st.lastMsgAt) {
    const ms = now - st.lastMsgAt;
    last.textContent = 'last update ' + (ms / 1000).toFixed(1) + ' s ago';
    last.classList.toggle('slow', ms > SLOW_MS);
  } else {
    last.textContent = '–';
    last.classList.remove('slow');
  }
}

/* ---------- stream ---------- */

const sleep = (ms, signal) => new Promise((resolve) => {
  const t = setTimeout(resolve, ms);
  signal.addEventListener('abort', () => { clearTimeout(t); resolve(); }, { once: true });
});

async function errorOf(resp) {
  let e = {};
  try { e = (await resp.json()).error || {}; } catch (x) { /* not JSON */ }
  return Object.assign(new Error(e.message || 'Request failed (' + resp.status + ')'), { code: e.code || 'http', status: resp.status });
}

function stopStream() {
  st.loop++;
  if (st.ctl) st.ctl.abort();
  st.ctl = null;
}

// startStream (re)starts the connection loop: open, read until the stream ends,
// then reconnect with backoff 1 → 10 s (reset after a stream that got going).
function startStream() {
  stopStream();
  const loop = st.loop;
  const ctl = new AbortController();
  st.ctl = ctl;
  (async () => {
    let delay = BACKOFF_MIN;
    setConn('wait', 'connecting…');
    while (loop === st.loop) {
      let started = false, why = '';
      try {
        started = await runStream(loop, ctl.signal);
      } catch (e) {
        if (loop !== st.loop) return;
        why = e instanceof TypeError ? 'connection lost' : e.message || String(e);
        if (e.code === 'bad_request' || e.status === 400) loadMonitors(true);
      }
      if (loop !== st.loop) return;
      if (started) delay = BACKOFF_MIN;
      why = why || st.endWhy;
      setConn('wait', 'reconnecting…' + (why ? ' (' + why + ')' : ''));
      await sleep(delay, ctl.signal);
      delay = Math.min(delay * 2, BACKOFF_MAX);
    }
  })();
}

// runStream reads one stream until it ends; it returns whether a header came.
async function runStream(loop, signal) {
  const att = ++st.att;
  st.endWhy = '';
  const ctl = new AbortController();
  const onAbort = () => ctl.abort();
  signal.addEventListener('abort', onAbort, { once: true });
  let lastRecv = performance.now();
  const watchdog = setInterval(() => { if (performance.now() - lastRecv > STALL_MS) ctl.abort(); }, 1000);
  let started = false;
  let reader = null;
  try {
    const q = 'monitor=' + st.monitor + '&fps=' + st.fps + '&quality=' + enc(st.quality);
    const resp = await fetch(base + '/stream?' + q, { signal: ctl.signal, cache: 'no-store' });
    if (!resp.ok) throw await errorOf(resp);
    reader = resp.body.getReader();
    const parser = new FrameParser();
    for (;;) {
      const { value, done } = await reader.read();
      if (done || loop !== st.loop) return started;
      lastRecv = performance.now();
      st.bytes += value.length;
      for (const m of parser.push(value)) {
        if (m.type === 'H') {
          onHeader(m);
          started = true;
          setConn('live', 'live');
        } else if (m.type === 'F') {
          st.lastMsgAt = lastRecv;
          onFrame(m, att);
        } else if (m.type === 'K') {
          st.lastMsgAt = lastRecv;
        } else if (m.type === 'E') {
          // Capture failed or the display changed: refresh the monitor list too.
          st.endWhy = m.message || m.code;
          loadMonitors(true);
          return started;
        }
      }
      if (st.pending > MAX_PENDING_PAINTS) await st.paintChain;
    }
  } catch (e) {
    if (ctl.signal.aborted && !signal.aborted) throw new Error('the PC stopped answering');
    throw e;
  } finally {
    clearInterval(watchdog);
    signal.removeEventListener('abort', onAbort);
    if (reader) reader.cancel().catch(() => {});
    ctl.abort();
  }
}

function onHeader(h) {
  if (cv.width !== h.rect.w || cv.height !== h.rect.h) {
    cv.width = h.rect.w;
    cv.height = h.rect.h;
  }
  st.header = h;
  st.lastSeq = -1;
  st.lastMsgAt = performance.now();
  $('selMonitor').value = String(h.monitor);
  layout();
}

// onFrame decodes the tiles at once but paints frames strictly in arrival
// order, never one older than the last painted, and never one of an older stream.
// A tile that fails to decode leaves a stale region, so the stream is restarted
// (the new one begins with a whole image), at most once per DECODE_RESTART_MS.
function onFrame(f, att) {
  const decoded = Promise.allSettled(f.tiles.map((t) => createImageBitmap(new Blob([t.data], { type: tileType(t.fmt) }))));
  st.pending++;
  st.paintChain = st.paintChain.then(async () => {
    const res = await decoded;
    st.pending--;
    const fresh = att === st.att && f.seq > st.lastSeq;
    const complete = paintTiles(res, f.tiles, fresh, (b, x, y) => g.drawImage(b, x, y));
    if (fresh) { st.lastSeq = f.seq; st.painted++; }
    const now = performance.now();
    if (!complete && !st.hidden && now - st.decodeRestartAt >= DECODE_RESTART_MS) {
      st.decodeRestartAt = now;
      startStream();
    }
  });
}

/* ---------- layout ---------- */

function layout() {
  const scr = $('screen');
  scr.classList.toggle('scroll', !st.fit);
  if (!st.header) return;
  const { w, h } = st.header.rect;
  let cw, ch;
  if (st.fit) {
    const s = Math.min(scr.clientWidth / w, scr.clientHeight / h);
    cw = Math.max(1, Math.floor(w * s)); ch = Math.max(1, Math.floor(h * s));
  } else {
    const dpr = window.devicePixelRatio || 1;
    cw = w / dpr; ch = h / dpr;
  }
  cv.style.width = cw + 'px';
  cv.style.height = ch + 'px';
}

/* ---------- input ---------- */

const queue = [];       // {monitor, ev} or {close: true}, in order
let pendingMove = null; // the latest pointer position not yet queued
let pumping = false;
const wheel = new WheelAccumulator();

const control = () => st.mode === 'control' && !st.hidden;

function flushMove() {
  if (pendingMove && st.header) queue.push({ monitor: st.header.monitor, ev: { kind: 'move', nx: pendingMove.nx, ny: pendingMove.ny } });
  pendingMove = null;
}

function send(ev) {
  if (!control() || !st.header) return;
  flushMove();
  queue.push({ monitor: st.header.monitor, ev });
}

// requestClose ends the back end's input stream after what is already queued:
// the rig then releases every key and button still held.
function requestClose() {
  queue.push({ close: true });
  pump();
}

// forgetInput drops what was not sent yet and what the page believes is held
// (the input stream's close releases it on the rig).
function forgetInput() {
  queue.length = 0;
  pendingMove = null;
  st.held.clear();
  st.buttons = 0;
}

// pump sends the queue in order, one request at a time.
async function pump() {
  if (pumping) return;
  pumping = true;
  try {
    while (queue.length) {
      if (queue[0].close) {
        queue.shift();
        try { await api('POST', base + '/input/close'); } catch (e) { /* the server closes it on exit anyway */ }
        continue;
      }
      const mon = queue[0].monitor;
      let n = 0;
      while (n < queue.length && n < MAX_BATCH && !queue[n].close && queue[n].monitor === mon) n++;
      const events = queue.splice(0, n).map((x) => x.ev);
      try {
        await api('POST', base + '/input', { monitor: mon, events });
        if (st.msgErr && st.msgKind === 'input') say('');
      } catch (e) {
        say('Input not delivered: ' + e.message, true);
        st.msgKind = 'input';
      }
    }
  } finally {
    pumping = false;
  }
}

function tick() {
  flushMove();
  requestAnimationFrame(tick);
}

// releaseHeld sends keyup / mouseup for everything the page believes is down
// (the browser delivers no keyup once the window has lost focus).
function releaseHeld() {
  for (const [, sc] of st.held) send({ kind: 'keyup', scan: sc[0], ext: sc[1] });
  st.held.clear();
  releaseButtons();
}

function releaseButtons() {
  for (const c of buttonChanges(st.buttons, 0)) send({ kind: 'mouseup', nx: st.pos.nx, ny: st.pos.ny, button: c.button });
  st.buttons = 0;
}

function onPointer(e) {
  if (!control() || !st.header) return;
  const p = normXY(e.clientX, e.clientY, cv.getBoundingClientRect());
  st.pos = p;
  // Buttons count only for presses that began on the canvas (it then holds the
  // pointer capture): a drag that wanders in from outside is just a move.
  const next = e.type === 'pointerdown' || cv.hasPointerCapture(e.pointerId) ? e.buttons & 7 : st.buttons;
  const changes = buttonChanges(st.buttons, next);
  if (!changes.length) { pendingMove = p; return; }
  pendingMove = null; // the button events carry the position
  for (const c of changes) send({ kind: c.down ? 'mousedown' : 'mouseup', nx: p.nx, ny: p.ny, button: c.button });
  st.buttons = next;
}

cv.addEventListener('pointerdown', (e) => {
  if (!control()) return;
  e.preventDefault();
  cv.focus();
  try { cv.setPointerCapture(e.pointerId); } catch (x) { /* pointer already gone */ }
  onPointer(e);
});
cv.addEventListener('pointermove', onPointer);
cv.addEventListener('pointerup', onPointer);
cv.addEventListener('pointercancel', releaseButtons);
cv.addEventListener('lostpointercapture', releaseButtons);
cv.addEventListener('contextmenu', (e) => e.preventDefault());
cv.addEventListener('wheel', (e) => {
  if (!control()) return;
  e.preventDefault();
  const n = wheel.add(e.deltaY, e.deltaMode);
  if (!n) return;
  const p = normXY(e.clientX, e.clientY, cv.getBoundingClientRect());
  send({ kind: 'scroll', nx: p.nx, ny: p.ny, delta: n });
}, { passive: false });

cv.addEventListener('keydown', (e) => {
  if (!control()) return;
  e.preventDefault();
  const chord = chordFor(e.code);
  if (chord) { tap(chord); return; }
  const sc = scanFor(e.code);
  if (!sc) return;
  st.held.set(e.code, sc);
  send({ kind: 'keydown', scan: sc[0], ext: sc[1] }); // auto-repeat sends keydown again, as a keyboard does
});
cv.addEventListener('keyup', (e) => {
  if (!control()) return;
  e.preventDefault();
  const sc = scanFor(e.code);
  if (!sc) return;
  st.held.delete(e.code);
  send({ kind: 'keyup', scan: sc[0], ext: sc[1] });
});
cv.addEventListener('blur', releaseHeld);

// tap presses [scan, ext] keys in order and releases them in reverse.
function tap(scs) {
  for (const sc of scs) send({ kind: 'keydown', scan: sc[0], ext: sc[1] });
  for (const sc of [...scs].reverse()) send({ kind: 'keyup', scan: sc[0], ext: sc[1] });
}

// pressKeys taps a chord of KeyboardEvent codes on the rig (toolbar buttons).
function pressKeys(codes) {
  if (!control() || !st.header) return;
  tap(codes.map(scanFor));
  pump();
  cv.focus();
}

/* ---------- toolbar ---------- */

function renderToolbar() {
  const ctl = st.mode === 'control';
  $('modeControl').setAttribute('aria-pressed', String(ctl));
  $('modeView').setAttribute('aria-pressed', String(!ctl));
  for (const id of ['btnSAS', 'btnWin', 'btnAltTab', 'btnClip']) $(id).disabled = !ctl;
  $('btnClip').setAttribute('aria-pressed', String(st.clipAuto));
  $('btnFit').setAttribute('aria-pressed', String(st.fit));
  $('btn1to1').setAttribute('aria-pressed', String(!st.fit));
  $('btnFull').setAttribute('aria-pressed', String(!!document.fullscreenElement));
  cv.className = ctl ? 'control' : 'view';
  document.title = M + (ctl ? '' : ' (view only)') + ' — RigControl';
}

function setMode(mode) {
  if (mode === st.mode) return;
  if (mode === 'view') {
    forgetInput();
    st.mode = mode;
    requestClose();
  } else {
    st.mode = mode;
  }
  const u = new URL(location.href);
  u.searchParams.set('mode', mode);
  history.replaceState(null, '', u);
  renderToolbar();
}

async function sendSAS() {
  try {
    await api('POST', base + '/sas');
    say('Ctrl+Alt+Del sent.');
  } catch (e) {
    say(e.message, true);
  }
  cv.focus();
}

async function clipboard(dir) {
  try {
    await api('POST', base + '/clipboard/' + dir);
    if (st.msgErr && st.msgKind === 'clip') say('');
  } catch (e) {
    say('Clipboard ' + (dir === 'push' ? 'to ' + M : 'from ' + M) + ' failed: ' + e.message, true);
    st.msgKind = 'clip';
  }
}

const clipSync = () => control() && st.clipAuto;

async function loadMonitors(fallback) {
  try {
    const info = await apiJSON('GET', base + '/info');
    const mons = info.monitors || [];
    const sel = $('selMonitor');
    sel.replaceChildren(...(mons.length ? mons : [{ index: 0 }]).map((m, i) => {
      const o = document.createElement('option');
      o.value = String(i);
      o.textContent = 'Monitor ' + (i + 1) + (m.rect ? ' · ' + m.rect.w + '×' + m.rect.h : '') + (m.primary ? ' (primary)' : '');
      return o;
    }));
    if (fallback && st.monitor >= Math.max(mons.length, 1)) {
      st.monitor = 0;
      startStream();
    }
    sel.value = String(st.header ? st.header.monitor : st.monitor);
  } catch (e) {
    /* the stream reports the PC's state */
  }
}

async function saveSetting(body) {
  try { await apiJSON('PUT', '/api/settings', body); } catch (e) { /* not essential */ }
}

$('modeControl').addEventListener('click', () => setMode('control'));
$('modeView').addEventListener('click', () => setMode('view'));
$('btnSAS').addEventListener('click', sendSAS);
$('btnWin').addEventListener('click', () => pressKeys(['MetaLeft']));
$('btnAltTab').addEventListener('click', () => pressKeys(['AltLeft', 'Tab']));
$('btnClip').addEventListener('click', () => {
  st.clipAuto = !st.clipAuto;
  localStorage.setItem('rc.session.clip', st.clipAuto ? '1' : '0');
  renderToolbar();
});
$('selMonitor').addEventListener('change', (e) => {
  st.monitor = Number(e.target.value) || 0;
  startStream();
});
$('selQuality').addEventListener('change', (e) => {
  st.quality = e.target.value;
  saveSetting({ quality: st.quality });
  startStream();
});
$('selFPS').addEventListener('change', (e) => {
  st.fps = Number(e.target.value) || 10;
  saveSetting({ fps: st.fps });
  startStream();
});
function setFit(fit) {
  st.fit = fit;
  localStorage.setItem('rc.session.fit', fit ? '1' : '0');
  renderToolbar();
  layout();
}
$('btnFit').addEventListener('click', () => setFit(true));
$('btn1to1').addEventListener('click', () => setFit(false));
$('btnFull').addEventListener('click', async () => {
  try {
    if (document.fullscreenElement) await document.exitFullscreen();
    else await document.documentElement.requestFullscreen();
  } catch (e) {
    say('Full screen is not available: ' + e.message, true);
  }
});
document.addEventListener('fullscreenchange', () => {
  document.documentElement.classList.toggle('full', !!document.fullscreenElement);
  renderToolbar();
  layout();
});

/* ---------- window life ---------- */

// A minimised WebView2 may stay "visible" but shrinks to nothing: treat both as hidden.
const isHidden = () => document.visibilityState === 'hidden' || window.innerWidth === 0 || window.innerHeight === 0;

function onVisibility() {
  const h = isHidden();
  if (h === st.hidden) return;
  if (h) {
    stopStream();
    if (st.mode === 'control') { forgetInput(); requestClose(); }
    st.hidden = true;
    setConn('wait', 'paused while hidden');
  } else {
    st.hidden = false;
    startStream();
  }
}

document.addEventListener('visibilitychange', onVisibility);
window.addEventListener('resize', () => { onVisibility(); layout(); });
new ResizeObserver(layout).observe($('screen'));
window.addEventListener('blur', () => {
  releaseHeld();
  pump();
  if (clipSync()) clipboard('pull');
});
window.addEventListener('focus', () => {
  if (clipSync()) clipboard('push');
});
window.addEventListener('pagehide', () => {
  if (st.mode === 'control') fetch(base + '/input/close', { method: 'POST', keepalive: true }).catch(() => {});
});

async function init() {
  applyTheme().catch(() => {});
  renderToolbar();
  if (!M) {
    setConn('err', 'no PC given');
    return;
  }
  cv.setAttribute('aria-label', 'Remote screen of ' + M);
  try {
    const s = await apiJSON('GET', '/api/settings');
    if (['fast', 'balanced', 'sharp'].includes(s.quality)) st.quality = s.quality;
    if ([5, 10, 20, 30].includes(s.fps)) st.fps = s.fps;
  } catch (e) { /* defaults */ }
  $('selQuality').value = st.quality;
  $('selFPS').value = String(st.fps);
  loadMonitors(false);
  setInterval(pump, BATCH_MS);
  setInterval(renderStats, 500);
  requestAnimationFrame(tick);
  st.hidden = isHidden();
  if (st.hidden) setConn('wait', 'paused while hidden');
  else startStream();
  cv.focus();
  if (document.hasFocus() && clipSync()) clipboard('push');
}

init();
