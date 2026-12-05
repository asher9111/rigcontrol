import { api, apiJSON, el, fmtBytes, fmtDuration, applyTheme, getThemeSetting, setThemeSetting, THEME_CHOICES } from './common.js';

const POLL_MS = 5000;
const LOW_FREE = 0.1; // a disk with less than 10 % free turns amber

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;

const SELECT_DEBOUNCE_MS = 250;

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
document.addEventListener('visibilitychange', () => { if (!document.hidden) tick(); });
