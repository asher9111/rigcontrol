import { api, apiJSON, el, fmtBytes, fmtDuration, applyTheme, getThemeSetting, setThemeSetting, THEME_CHOICES } from './common.js';
import { formatCode, splitLines, joinResult, reconcileQueue, decideError, requestView, joinedAlready, nearbyDetail, nearbyView, pausedNote, newRequestIDs, endMessage, confirmQuestion, searchHelp } from './pairing.js';

const POLL_MS = 5000;
const LOW_FREE = 0.1; // a disk with less than 10 % free turns amber

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;

const SELECT_DEBOUNCE_MS = 250;
const NEARBY_MS = 10000;   // PCs on the network
const REQUESTS_MS = 3000;  // join requests from other PCs

const st = {
  machines: [],
  selected: '',
  userOf: new Map(), // machine -> logged-in user ('' = logon screen), learnt from polled info of the selected PC
  gen: 0,            // bumps on selection change so stale replies are dropped
  ctl: new AbortController(), // cancels the fetch round of the previous selection
  inflight: new Map(),        // kind -> token while that request is running (one at a time per kind)
  errs: new Map(),            // kind -> message of the latest failure
  note: '',
  thumbUrl: '',
  busy: false,
  nearby: [],
  nearbyOK: false,  // the last nearby refresh reached the node
  nearbyRounds: 0,  // nearby refreshes that reached the node (searchHelp says "Looking" at first)
  self: null,       // /api/self, for searchHelp (null = not known)
  member: null,     // this PC is in a group (null = not known yet)
  lastReq: 0,       // when join requests were last asked for
  seenReq: new Set(), // request ids already noticed (for the taskbar flash)
  shownRow: null,   // the request the popup shows, as last polled
  ending: false,    // the popup shows how a request ended
  joining: false,   // the join dialog is open
  reqQueue: [],     // incoming join requests waiting for an answer, newest last
  handled: new Set(), // request ids answered or dismissed here
  reqShown: '',     // id and view of the request the popup shows
  waiting: new Set(), // requests allowed here, the new PC yet to confirm
};
let selTimer = 0;
let ui = null; // parts of the detail panel for the selected PC

const selMachine = () => st.machines.find((m) => m.name === st.selected);

function renderStatus() {
  const err = st.errs.values().next().value;
  const s = $('status');
  s.textContent = err || st.note;
  s.classList.toggle('err', !!err);
}

function setStatus(msg, isErr) {
  if (isErr) st.errs.set('action', msg); else st.errs.delete('action');
  st.note = isErr ? '' : msg || '';
  renderStatus();
}

// report records (or clears, with e = null) the failure of one kind of request.
function report(kind, e, name) {
  if (e && (e.code === 'aborted')) return;
  if (e) st.errs.set(kind, (e.code === 'timeout' && name ? name + ' is not responding.' : e.message));
  else st.errs.delete(kind);
  renderStatus();
}

// once runs fn for kind unless a request of that kind is still running.
async function once(kind, fn) {
  if (st.inflight.has(kind)) return;
  const token = {};
  st.inflight.set(kind, token);
  try { await fn(); } finally { if (st.inflight.get(kind) === token) st.inflight.delete(kind); }
}

/* ---------- PC list ---------- */

function statusLine(m) {
  if (!m.online) return 'offline';
  // Only the selected PC is polled, so only its user is known.
  if (m.name !== st.selected || !st.userOf.has(m.name)) return 'online';
  const u = st.userOf.get(m.name);
  return u ? u + ' logged in' : 'logon screen';
}

function dotClass(m) {
  if (!m.online) return 'dot';
  return m.name === st.selected && st.userOf.get(m.name) === '' ? 'dot lock' : 'dot on';
}

const rows = new Map(); // machine name -> row button, updated in place

function makeRow(name) {
  const b = el('button', { type: 'button', role: 'option', 'data-name': name, onclick: () => select(name) },
    el('span', { class: 'nm' }, el('b'), el('small')),
    el('span', { 'aria-hidden': 'true' }, '\u25CF'));
  return b;
}

function renderList() {
  const list = $('list');
  list.querySelector('.empty')?.remove();
  const names = new Set(st.machines.map((m) => m.name));
  for (const [n, b] of rows) if (!names.has(n)) { b.remove(); rows.delete(n); }
  st.machines.forEach((m, i) => {
    let b = rows.get(m.name);
    if (!b) { b = makeRow(m.name); rows.set(m.name, b); }
    const sel = m.name === st.selected;
    b.className = 'row' + (m.online ? '' : ' offline');
    b.setAttribute('aria-selected', sel ? 'true' : 'false');
    b.tabIndex = sel ? 0 : -1;
    const [nm, dot] = b.children;
    nm.firstChild.textContent = '\u{1F5A5} ' + m.name;
    nm.lastChild.textContent = statusLine(m) + (m.self ? ' \u00b7 this PC' : '');
    dot.className = dotClass(m);
    if (list.children[i] !== b) list.insertBefore(b, list.children[i] || null);
  });
  if (st.machines.length === 0) list.append(el('div', { class: 'empty' }, 'No PCs yet.'));
}

$('list').addEventListener('keydown', (e) => {
  const keys = { ArrowDown: 1, ArrowUp: -1, Home: 'first', End: 'last' };
  if (!(e.key in keys) || st.machines.length === 0) return;
  e.preventDefault();
  let i = st.machines.findIndex((m) => m.name === st.selected);
  const k = keys[e.key];
  i = k === 'first' ? 0 : k === 'last' ? st.machines.length - 1 : Math.min(st.machines.length - 1, Math.max(0, i + k));
  select(st.machines[i].name, true);
});

// changeSelection switches the PC: cancels the old round and drops what it showed.
function changeSelection(name) {
  st.selected = name;
  st.gen++;
  st.ctl.abort();
  st.ctl = new AbortController();
  st.inflight.clear();
  for (const k of ['info', 'disks', 'jobs', 'thumb']) st.errs.delete(k);
  st.note = '';
  renderStatus();
  clearThumb();
  buildDetail();
}

function select(name, focus) {
  if (name !== st.selected) {
    changeSelection(name);
    // Holding an arrow key walks through PCs; only the one it rests on is polled.
    clearTimeout(selTimer);
    selTimer = setTimeout(() => { selTimer = 0; refreshSelected(); }, SELECT_DEBOUNCE_MS);
  }
  renderList();
  if (focus) document.querySelector('#list [aria-selected=true]')?.focus();
}

/* ---------- detail panel ---------- */

function clearThumb() {
  if (st.thumbUrl) URL.revokeObjectURL(st.thumbUrl);
  st.thumbUrl = '';
}

function actBtn(icon, label, onclick, cls) {
  return el('button', { class: 'act' + (cls ? ' ' + cls : ''), type: 'button', onclick },
    el('span', { 'aria-hidden': 'true' }, icon), label);
}

function buildDetail() {
  const d = $('detail');
  d.replaceChildren();
  ui = null;
  const m = selMachine();
  if (!m) {
    d.append(el('div', { class: 'empty' }, 'Select a PC on the left.'));
    return;
  }
  ui = {
    shot: el('div', { class: 'shot' }, 'No screen yet'),
    disks: el('div', { class: 'disks' }),
    jobs: el('div', {}),
    acts: [],
  };
  const mk = (icon, label, fn, cls) => { const b = actBtn(icon, label, fn, cls); ui.acts.push(b); return b; };
  const acts = el('div', { class: 'acts' },
    mk('\u{1F5B1}', 'Full control', () => openWindow('session', 'control'), 'primary'),
    mk('\u{1F441}', 'View only', () => openWindow('session', 'view')),
    mk('\u{1F4C1}', 'Files', () => openWindow('files')),
    mk('\u2139', 'Info', showInfo),
    mk('\u23FB', 'Power', showPower));
  d.append(
    el('div', { class: 'top' }, ui.shot, acts),
    el('div', {}, el('div', { class: 'lbl' }, 'Disks'), ui.disks),
    el('div', { class: 'xfer' }, el('div', { class: 'lbl' }, 'Transfers'), ui.jobs));
  paintOffline();
}

function paintOffline() {
  const m = selMachine();
  if (!ui || !m) return;
  for (const b of ui.acts) b.disabled = !m.online;
  if (!m.online) {
    ui.shot.replaceChildren(document.createTextNode(m.name + ' is offline'));
    ui.disks.replaceChildren(el('span', { class: 'muted' }, 'Not available while offline.'));
    ui.jobs.replaceChildren(el('span', { class: 'muted' }, 'Not available while offline.'));
  }
}

function paintDisks(ds) {
  if (!ui) return;
  ui.disks.replaceChildren();
  if (!ds.length) ui.disks.append(el('span', { class: 'muted' }, 'No disks reported.'));
  for (const k of ds) {
    const known = k.total > 0;
    const frac = known ? k.free / k.total : 0;
    const used = Math.round((1 - frac) * 100);
    const label = (k.root || '').replace(/\\$/, '') + (k.label ? ' ' + k.label : '');
    ui.disks.append(el('div', {},
      label + (known ? ' \u2014 ' + fmtBytes(k.free) + ' / ' + fmtBytes(k.total) + ' free' : ' \u2014 size unknown'),
      el('div', known ? { class: 'bar', role: 'progressbar', 'aria-label': label + ' used', 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(used) } : { class: 'bar' },
        known ? el('i', { class: frac < LOW_FREE ? 'low' : '', style: 'width:' + used + '%' }) : null)));
  }
}

// Running pulls; the node reports a job's byte totals only when it knows them.
function paintJobs(js) {
  if (!ui) return;
  ui.jobs.replaceChildren();
  const running = js.filter((j) => (j.state === 'running' || j.state === 'queued') && j.spec && j.spec.kind === 'pull' && j.spec.pull);
  if (!running.length) ui.jobs.append(el('span', { class: 'muted' }, 'No transfers running.'));
  for (const j of running) {
    const p = j.spec.pull;
    const sm = p.source_machine ? p.source_machine + ':' : '';
    const prog = j.progress || j.summary || {};
    const done = Number(prog.bytes_done ?? prog.bytes), total = Number(prog.bytes_total);
    const known = Number.isFinite(done) && Number.isFinite(total) && total > 0;
    const pct = known ? Math.min(100, Math.round((done / total) * 100)) : 0;
    ui.jobs.append(el('div', { class: 'job' },
      sm + p.source_path + ' \u2192 ' + j.machine + ':' + p.dest_path,
      el('div', { class: 'note' }, (j.state === 'queued' ? 'queued' : known ? fmtBytes(done) + ' / ' + fmtBytes(total) + ' \u00b7 ' + pct + '%' : 'running')),
      el('div', known
        ? { class: 'bar', role: 'progressbar', 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(pct) }
        : { class: 'bar', role: 'progressbar', 'aria-label': 'transfer in progress' },
        el('i', known ? { class: 'ok', style: 'width:' + pct + '%' } : { class: 'ok indet' }))));
  }
}

async function paintThumb(name, gen, signal) {
  const resp = await api('GET', '/api/m/' + enc(name) + '/thumb', undefined, signal);
  const blob = await resp.blob();
  if (gen !== st.gen || !ui) return;
  clearThumb();
  st.thumbUrl = URL.createObjectURL(blob);
  ui.shot.replaceChildren(el('img', { src: st.thumbUrl, alt: 'Live screen of ' + name, draggable: 'false' }));
}

/* ---------- polling ---------- */

async function refreshMachines() {
  try {
    const ms = await apiJSON('GET', '/api/machines');
    report('machines', null);
    const wasOnline = selMachine()?.online;
    st.machines = ms;
    if (!selMachine()) {
      const first = ms.find((m) => m.self && m.online) || ms.find((m) => m.online) || ms[0];
      clearTimeout(selTimer);
      selTimer = 0;
      changeSelection(first ? first.name : '');
    } else if (wasOnline !== selMachine().online) {
      buildDetail();
    }
    renderList();
    return true;
  } catch (e) {
    report('machines', e, 'RigControl');
    return false;
  }
}

// Info, disks and jobs are awaited; the screen runs on its own so a slow capture never holds the rest.
async function refreshSelected() {
  const m = selMachine();
  if (!m || !m.online || !ui) return;
  const name = m.name, gen = st.gen, base = '/api/m/' + enc(name), signal = st.ctl.signal;
  const fresh = () => gen === st.gen && ui;
  const get = (kind, path, paint) => once(kind, async () => {
    try {
      const v = await apiJSON('GET', base + path, undefined, signal);
      if (!fresh()) return;
      report(kind, null);
      paint(v);
    } catch (e) {
      if (fresh()) report(kind, e, name);
    }
  });
  once('thumb', async () => {
    try {
      await paintThumb(name, gen, signal);
      if (fresh()) report('thumb', null);
    } catch (e) {
      if (!fresh() || e.code === 'aborted') return;
      clearThumb();
      ui.shot.replaceChildren(document.createTextNode(e.code === 'timeout' ? name + ' is not responding' : e.status === 502 ? 'No screen available' : e.message));
      report('thumb', e.code === 'timeout' ? e : null, name); // only a timeout is a status-line error
    }
  });
  await Promise.all([
    get('info', '/info', (i) => { st.userOf.set(name, i.logged_in_user || ''); renderList(); }),
    get('disks', '/disks', paintDisks),
    get('jobs', '/jobs', paintJobs),
  ]);
}

async function tick() {
  if (document.hidden || st.busy) return;
  st.busy = true;
  try {
    if ((await refreshMachines()) && !selTimer) await refreshSelected();
  } finally {
    st.busy = false;
  }
}

/* ---------- actions ---------- */

async function openWindow(window, mode) {
  const m = selMachine();
  if (!m) return;
  try {
    await api('POST', '/api/open', window === 'session' ? { window, machine: m.name, mode } : { window });
    setStatus('', false);
  } catch (e) {
    setStatus(e.message, true);
  }
}

const dlg = $('dlg');
function showDialog(...kids) {
  dlg.replaceChildren(...kids);
  if (!dlg.open) dlg.showModal();
}

function showInfo() {
  const m = selMachine();
  if (!m) return;
  const dl = el('dl', { class: 'info' });
  const body = el('div', {}, el('span', { class: 'muted' }, 'Loading\u2026'));
  showDialog(el('h2', { id: 'dlgTitle' }, m.name),
    body,
    el('div', { class: 'btns' }, el('button', { type: 'button', autofocus: true, onclick: () => dlg.close() }, 'Close')));
  apiJSON('GET', '/api/m/' + enc(m.name) + '/info').then((i) => {
    const mons = (i.monitors || []).map((x) => (x.name || 'Monitor ' + x.index) + ' ' + x.rect.w + '\u00d7' + x.rect.h + (x.primary ? ' (primary)' : '')).join(', ');
    const rows = [
      ['OS', i.os], ['Version', i.version], ['Uptime', fmtDuration(i.uptime_s || 0)],
      ['CPU load', Math.round(i.cpu_load || 0) + ' %'],
      ['RAM', fmtBytes(i.ram_used) + ' / ' + fmtBytes(i.ram_total)],
      ['Logged-in user', i.logged_in_user || 'nobody (logon screen)'],
      ['Monitors', mons || 'none'], ['RigControl', i.rc_version],
    ];
    for (const [k, v] of rows) dl.append(el('dt', {}, k), el('dd', {}, v ?? ''));
    body.replaceChildren(dl);
  }).catch((e) => body.replaceChildren(el('span', { class: 'err' }, e.message)));
}

const POWER = { reboot: 'Reboot', shutdown: 'Shut down', logoff: 'Log off' };

function showPower() {
  const m = selMachine();
  if (!m) return;
  const cancel = el('button', { type: 'button', autofocus: true, onclick: () => dlg.close() }, 'Cancel');
  showDialog(el('h2', { id: 'dlgTitle' }, 'Power \u2014 ' + m.name),
    el('div', {}, 'What should ' + m.name + ' do?'),
    el('div', { class: 'btns' },
      Object.entries(POWER).map(([a, label]) => el('button', { type: 'button', onclick: () => confirmPower(m.name, a) }, label)),
      cancel));
}

function confirmPower(name, action) {
  const label = POWER[action];
  const msg = el('div', {});
  const go = el('button', { type: 'button', class: 'danger', onclick: async () => {
    go.disabled = true;
    try {
      await api('POST', '/api/m/' + enc(name) + '/power', { action, confirm: true });
      dlg.close();
      setStatus(label + ' sent to ' + name + '.', false);
    } catch (e) {
      go.disabled = false;
      msg.textContent = e.message;
    }
  } }, label);
  showDialog(el('h2', { id: 'dlgTitle' }, label + ' ' + name + '?'),
    el('div', {}, 'This will ' + label.toLowerCase() + ' ' + name + ' in about 10 seconds.'),
    msg,
    el('div', { class: 'btns' }, go, el('button', { type: 'button', autofocus: true, onclick: () => dlg.close() }, 'Cancel')));
}

/* ---------- easy pairing (spec 7.2) ---------- */

const jdlg = $('jdlg');
const rdlg = $('rdlg');
const HIDDEN_REQUESTS_MS = 10000; // join requests are still looked for while the window is minimised
const ELLIPSIS = '\u2026';

// Is this PC in a group? From /api/self; until that is known, a PC list with other PCs in it says yes.
const isMember = () => (st.member === null ? st.machines.length > 1 : st.member);

// PCs on the network. A PC in no group gets a Join button per PC found (it names the PC's address and
// key, so the exact PC that will be asked is visible); a PC in a group only gets a note about new PCs.
function renderNearby() {
  const box = $('nearby');
  const v = nearbyView(st.nearby, isMember());
  // A PC in no group that has found no other PC says so, and what to check, rather than nothing.
  if (!isMember() && v.joins.length === 0 && st.nearbyOK) {
    const h = searchHelp(st.nearbyRounds, st.self);
    box.hidden = false;
    box.replaceChildren(
      el('div', { class: 'lbl' }, 'RigControl PCs on your network'),
      el('div', { class: 'nbsearch' }, h.title),
      h.tips.length ? el('ul', { class: 'note nbtips' }, h.tips.map((t) => el('li', {}, t))) : null);
    return;
  }
  box.hidden = v.joins.length === 0 && v.notes.length === 0;
  if (box.hidden) { box.replaceChildren(); return; }
  box.replaceChildren(
    el('div', { class: 'lbl' }, 'RigControl PCs on your network'),
    // replaceChildren does not flatten arrays (el does): spread them.
    ...v.joins.map((n) => el('div', { class: 'nb' },
      el('span', { class: 'nm' }, el('b', {}, n.name), el('small', {}, nearbyDetail(n))),
      el('button', { type: 'button', 'aria-label': 'Join ' + n.name + ' (' + nearbyDetail(n) + ')', disabled: st.joining, onclick: () => startJoin(n) }, 'Join'))),
    ...v.notes.map((t) => el('div', { class: 'note nbnote' }, t)));
}

async function refreshNearby() {
  if (document.hidden) return;
  await once('nearby', async () => {
    try {
      st.self = await apiJSON('GET', '/api/self');
      st.member = !!st.self.group?.member;
    } catch (e) { st.self = null; /* keep what was known of member */ }
    try {
      st.nearby = await apiJSON('GET', '/api/nearby');
      st.nearbyOK = true;
      st.nearbyRounds++;
    } catch (e) {
      if (e.code === 'aborted') return;
      st.nearby = []; // not worth a status-line error: the PC list reports a node that is down
      st.nearbyOK = false;
    }
    renderNearby();
  });
}

// startJoin asks nearby PC n (by its key, not its name) to let this PC in and follows the answer on one
// stream that may stay open for 10 minutes (so: no timeout, unlike api()).
async function startJoin(n) {
  if (st.joining) return;
  st.joining = true;
  renderNearby();
  const ctl = new AbortController();
  const body = el('div', {}, 'Contacting ' + n.name + ' (' + nearbyDetail(n) + ')' + ELLIPSIS);
  const cancel = el('button', { type: 'button', autofocus: true, onclick: () => jdlg.close() }, 'Cancel');
  const btns = el('div', { class: 'btns' }, cancel);
  jdlg.replaceChildren(el('h2', { id: 'jdlgTitle' }, 'Join ' + n.name), body, btns);
  jdlg.addEventListener('close', () => { ctl.abort(); st.joining = false; renderNearby(); }, { once: true });
  jdlg.showModal();

  let host = n.name, finished = false, joinID = '', joinCode = '', answered = false;
  // Once this PC has answered, Esc must not abort the stream: the main PC may
  // already be admitting it, and an abort would leave a half-finished join.
  const noEsc = (e) => { if (answered && !finished) e.preventDefault(); };
  jdlg.addEventListener('cancel', noEsc);
  jdlg.addEventListener('close', () => jdlg.removeEventListener('cancel', noEsc), { once: true });
  const answer = async (action, yes, no) => {
    answered = true;
    yes.disabled = no.disabled = true;
    try {
      await api('POST', '/api/pair/join/' + enc(joinID) + '/' + action, {});
      // The outcome follows on the stream. No Cancel from here: the answer is given.
      body.replaceChildren(action === 'confirm' ? 'Joining' + ELLIPSIS : 'Cancelling' + ELLIPSIS);
      btns.replaceChildren();
    } catch (e) {
      answered = false;
      yes.disabled = no.disabled = false;
      body.replaceChildren(el('div', { class: 'err' }, e.message));
    }
  };
  const askConfirm = () => {
    const yes = el('button', { type: 'button', class: 'primary', onclick: () => answer('confirm', yes, no) }, 'Yes, join');
    const no = el('button', { type: 'button', autofocus: true, onclick: () => answer('decline', yes, no) }, 'No');
    body.replaceChildren(confirmQuestion(host, joinCode));
    btns.replaceChildren(no, yes);
    no.focus();
  };
  const finish = (res) => {
    finished = true;
    if (res.kind === 'close') { jdlg.close(); return; }
    body.replaceChildren(res.text);
    body.className = res.kind === 'error' ? 'err' : '';
    btns.replaceChildren(el('button', { type: 'button', class: 'primary', autofocus: true, onclick: () => jdlg.close() }, 'OK'));
    btns.querySelector('button').focus();
    if (res.kind === 'done') { refreshMachines(); refreshNearby(); }
  };
  try {
    const resp = await fetch('/api/pair/join', {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ fingerprint: n.fingerprint }), signal: ctl.signal,
    });
    if (!resp.ok) {
      let err = {};
      try { err = (await resp.json()).error || {}; } catch (e) { /* not JSON */ }
      finish({ kind: 'error', text: err.code === 'already_in_group' ? 'This PC is already in a group.' : err.message || 'Could not ask ' + n.name + ' (' + resp.status + ').' });
      return;
    }
    const rd = resp.body.getReader();
    const dec = new TextDecoder();
    let rest = '';
    for (;;) {
      const { value, done } = await rd.read();
      if (done) break;
      const got = splitLines(rest + dec.decode(value, { stream: true }));
      rest = got.rest;
      for (const ev of got.events) {
        if (ev.outcome) { finish(joinResult(ev, host)); return; }
        if (ev.phase === 'code') {
          // Exactly the PC the code event names.
          host = ev.host || host;
          joinID = ev.id || joinID;
          joinCode = ev.code;
          body.replaceChildren(
            'Asking ' + host + ' to let this PC in. Check that ' + host + ' shows the code ',
            el('b', {}, formatCode(ev.code)), ' \u2014 click Allow there.');
        } else if (ev.phase === 'approved') {
          askConfirm();
        }
      }
    }
    if (!finished) finish({ kind: 'error', text: 'The answer from ' + host + ' was cut off. Try again.' });
  } catch (e) {
    if (ctl.signal.aborted) return;
    finish({ kind: 'error', text: 'The viewer lost its connection to RigControl.' });
  }
}

// Incoming requests: one popup at a time, oldest first.
function renderPause(until) {
  const t = pausedNote(until, Date.now());
  const box = $('pairnote');
  box.hidden = !t;
  box.textContent = t;
}

function pollRequests() {
  if (document.hidden && Date.now() - st.lastReq < HIDDEN_REQUESTS_MS) return;
  refreshRequests();
}

async function refreshRequests() {
  await once('requests', async () => {
    let list, pausedUntil;
    st.lastReq = Date.now();
    try {
      const resp = await api('GET', '/api/pair/requests');
      pausedUntil = resp.headers.get('X-Pair-Paused-Until') || '';
      list = await resp.json();
    } catch (e) { return; }
    renderPause(pausedUntil);
    // A new request while the window is minimised: flash its taskbar button.
    if (newRequestIDs(st.seenReq, list).length && document.hidden) api('POST', '/api/attention', {}).catch(() => {});
    const byID = new Map(list.map((r) => [r.id, r]));
    const shown = st.shownRow;
    if (shown && byID.has(shown.id)) st.shownRow = { ...byID.get(shown.id), state: st.waiting.has(shown.id) ? 'approved' : byID.get(shown.id).state };
    st.reqQueue = reconcileQueue(st.reqQueue, list, st.handled);
    // The request on screen is over once it has left the list (or, waiting, once the PC is listed).
    if (shown && !st.ending) {
      const gone = !byID.has(shown.id);
      if (gone || (requestView(st.shownRow, st.waiting) === 'waiting' && joinedAlready(st.shownRow.name, st.machines))) {
        if (gone) await refreshMachines(); // the joined PC may have just appeared
        const row = st.shownRow;
        st.handled.add(row.id);
        st.waiting.delete(row.id);
        st.reqQueue = st.reqQueue.filter((q) => q.id !== row.id);
        st.shownRow = null;
        showEnd(endMessage(row, st.machines, Date.now()));
        return;
      }
    }
    showRequest();
  });
}

let endTimer = 0;

// showEnd tells what became of the request on screen: joined (green, closes by itself), said no, cancelled, expired.
function showEnd(m) {
  st.ending = true;
  st.reqShown = 'end';
  clearTimeout(endTimer);
  rdlg.replaceChildren(
    el('h2', { id: 'rdlgTitle' }, 'Join request'),
    el('div', { class: m.kind === 'ok' ? 'okmsg' : '' }, m.text),
    el('div', { class: 'btns' }, el('button', { type: 'button', class: 'primary', autofocus: true, onclick: closeEnd }, 'OK')));
  if (!rdlg.open) rdlg.showModal();
  if (m.autoClose) endTimer = setTimeout(closeEnd, m.autoClose);
}

function closeEnd() {
  clearTimeout(endTimer);
  st.ending = false;
  st.reqShown = '';
  rdlg.close();
  showRequest();
}

function who(r) {
  return el('div', {}, el('b', {}, r.name), ' (' + (r.ip || 'unknown address') + ')');
}

function showRequest() {
  if (st.ending) return;
  const cur = st.reqQueue[0];
  if (!cur) {
    st.shownRow = null;
    if (st.reqShown) { st.reqShown = ''; rdlg.close(); }
    return;
  }
  const view = requestView(cur, st.waiting);
  if (st.reqShown === cur.id + ':' + view) return;
  st.reqShown = cur.id + ':' + view;
  st.shownRow = { ...cur, state: view === 'waiting' ? 'approved' : cur.state };
  const msg = el('div', { class: 'err' });
  if (view === 'waiting') {
    // Allowed here; what is left is the new PC's confirmation. Cancel withdraws the approval.
    const cancel = el('button', { type: 'button', autofocus: true, onclick: () => decide(cur, 'deny', msg, cancel, cancel) }, 'Cancel');
    rdlg.replaceChildren(
      el('h2', { id: 'rdlgTitle' }, 'Almost there'),
      who(cur),
      el('div', {}, 'Code'),
      el('div', { class: 'code' }, formatCode(cur.code)),
      el('div', { class: 'note' }, 'Waiting for ', el('b', {}, cur.name), ' to confirm' + ELLIPSIS),
      msg,
      el('div', { class: 'btns' }, cancel));
    if (!rdlg.open) rdlg.showModal();
    return;
  }
  const allow = el('button', { type: 'button', class: 'primary', onclick: () => decide(cur, 'allow', msg, allow, deny) }, 'Allow');
  const deny = el('button', { type: 'button', autofocus: true, onclick: () => decide(cur, 'deny', msg, allow, deny) }, 'Deny');
  rdlg.replaceChildren(
    el('h2', { id: 'rdlgTitle' }, 'A PC wants to join'),
    el('div', {}, el('b', {}, cur.name), ' (' + (cur.ip || 'unknown address') + ') wants to join your PCs.'),
    el('div', {}, 'Code'),
    el('div', { class: 'code' }, formatCode(cur.code)),
    el('div', { class: 'note' }, 'Allow only if ' + cur.name + ' shows the same code.'),
    msg,
    el('div', { class: 'btns' }, deny, allow));
  if (!rdlg.open) rdlg.showModal();
}

// An open request popup can only be answered, not dismissed with Esc.
rdlg.addEventListener('cancel', (e) => e.preventDefault());

async function decide(r, action, msg, allow, deny) {
  allow.disabled = deny.disabled = true;
  msg.textContent = '';
  try {
    await api('POST', '/api/pair/requests/' + enc(r.id) + '/' + action, action === 'allow' ? { code: r.code } : {});
    if (action === 'allow') {
      st.waiting.add(r.id); // the popup waits for the new PC to confirm
      st.reqShown = '';
      showRequest();
      refreshRequests();
    } else {
      st.waiting.delete(r.id);
      next(r);
    }
  } catch (e) {
    if (e.status === 404 || e.code === 'not_ca_holder') {
      // Nothing more to do with this one here.
      msg.textContent = decideError(e);
      const ok = el('button', { type: 'button', class: 'primary', autofocus: true, onclick: () => next(r) }, 'OK');
      allow.replaceWith(ok);
      if (deny !== allow) deny.remove();
      ok.focus();
      return;
    }
    allow.disabled = deny.disabled = false;
    msg.textContent = decideError(e);
  }
}

// next drops request r from the queue and moves on to the following one.
function next(r) {
  st.handled.add(r.id);
  st.reqQueue = st.reqQueue.filter((q) => q.id !== r.id);
  st.reqShown = '';
  st.shownRow = null;
  rdlg.close();
  showRequest();
}

/* ---------- theme switch ---------- */

async function buildThemeSwitch() {
  let cur = 'system';
  try { cur = await getThemeSetting(); } catch (e) { /* keep default */ }
  const box = $('themeSwitch');
  const paint = () => {
    box.replaceChildren(...THEME_CHOICES.map((t) => el('button', {
      type: 'button', 'aria-pressed': t === cur ? 'true' : 'false',
      onclick: async () => {
        try { await setThemeSetting(t); cur = t; paint(); } catch (e) { setStatus(e.message, true); }
      },
    }, t[0].toUpperCase() + t.slice(1))));
  };
  paint();
}

/* ---------- start ---------- */

applyTheme().catch(() => {});
buildThemeSwitch();
buildDetail();
tick();
setInterval(tick, POLL_MS);
refreshNearby();
refreshRequests();
setInterval(refreshNearby, NEARBY_MS);
setInterval(pollRequests, REQUESTS_MS);
document.addEventListener('visibilitychange', () => { if (!document.hidden) { tick(); refreshNearby(); } refreshRequests(); });
window.addEventListener('focus', refreshRequests);
