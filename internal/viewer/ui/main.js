import { api, apiJSON, el, fmtBytes, fmtDuration, applyTheme, getThemeSetting, setThemeSetting, THEME_CHOICES } from './common.js';

const POLL_MS = 5000;
const LOW_FREE = 0.1; // a disk with less than 10 % free turns amber

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;

const st = {
  machines: [],
  selected: '',
  userOf: new Map(), // machine -> logged-in user ('' = logon screen), learnt from polled info
  gen: 0,            // bumps on selection change so stale replies are dropped
  thumbUrl: '',
  busy: false,
};
let ui = null; // parts of the detail panel for the selected PC

const selMachine = () => st.machines.find((m) => m.name === st.selected);

function setStatus(msg, isErr) {
  const s = $('status');
  s.textContent = msg || '';
  s.classList.toggle('err', !!isErr);
}

/* ---------- PC list ---------- */

function statusLine(m) {
  if (!m.online) return 'offline';
  if (!st.userOf.has(m.name)) return 'online';
  const u = st.userOf.get(m.name);
  return u ? u + ' logged in' : 'logon screen';
}

function dotClass(m) {
  if (!m.online) return 'dot';
  return st.userOf.get(m.name) === '' ? 'dot lock' : 'dot on';
}

function renderList() {
  const list = $('list');
  const hadFocus = list.contains(document.activeElement) ? document.activeElement.dataset.name : null;
  list.replaceChildren();
  if (st.machines.length === 0) list.append(el('div', { class: 'empty' }, 'No PCs yet.'));
  for (const m of st.machines) {
    const sel = m.name === st.selected;
    const row = el('button', {
      class: 'row' + (m.online ? '' : ' offline'), role: 'option', type: 'button', 'data-name': m.name,
      'aria-selected': sel ? 'true' : 'false', tabindex: sel ? '0' : '-1',
      onclick: () => select(m.name),
    },
      el('span', { class: 'nm' }, el('b', {}, '\u{1F5A5} ' + m.name), el('small', {}, statusLine(m) + (m.self ? ' \u00b7 this PC' : ''))),
      el('span', { class: dotClass(m), 'aria-hidden': 'true' }, '\u25CF'));
    list.append(row);
    if (hadFocus === m.name) row.focus();
  }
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

function select(name, focus) {
  if (name !== st.selected) {
    st.selected = name;
    st.gen++;
    clearThumb();
    buildDetail();
    refreshSelected();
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
    const frac = k.total > 0 ? k.free / k.total : 0;
    const used = Math.round((1 - frac) * 100);
    const label = (k.root || '').replace(/\\$/, '') + (k.label ? ' ' + k.label : '');
    ui.disks.append(el('div', {},
      label + ' \u2014 ' + fmtBytes(k.free) + ' / ' + fmtBytes(k.total) + ' free',
      el('div', { class: 'bar', role: 'progressbar', 'aria-label': label + ' used', 'aria-valuemin': '0', 'aria-valuemax': '100', 'aria-valuenow': String(used) },
        el('i', { class: frac < LOW_FREE ? 'low' : '', style: 'width:' + used + '%' }))));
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

async function paintThumb(name, gen) {
  const resp = await api('GET', '/api/m/' + enc(name) + '/thumb');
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
    const wasOnline = selMachine()?.online;
    st.machines = ms;
    if (!selMachine()) {
      const first = ms.find((m) => m.self && m.online) || ms.find((m) => m.online) || ms[0];
      st.selected = first ? first.name : '';
      st.gen++;
      buildDetail();
    } else if (wasOnline !== selMachine().online) {
      buildDetail();
    }
    renderList();
    return true;
  } catch (e) {
    setStatus(e.message, true);
    return false;
  }
}

async function refreshSelected() {
  const m = selMachine();
  if (!m || !m.online || !ui) return;
  const name = m.name, gen = st.gen, base = '/api/m/' + enc(name);
  const fresh = () => gen === st.gen && ui;
  const results = await Promise.allSettled([
    apiJSON('GET', base + '/info').then((i) => {
      if (!fresh()) return;
      st.userOf.set(name, i.logged_in_user || '');
      renderList();
    }),
    apiJSON('GET', base + '/disks').then((ds) => fresh() && paintDisks(ds)),
    apiJSON('GET', base + '/jobs').then((js) => fresh() && paintJobs(js)),
    paintThumb(name, gen).catch((e) => {
      if (!fresh()) return;
      clearThumb();
      ui.shot.replaceChildren(document.createTextNode(e.status === 502 ? 'No screen available' : e.message));
    }),
  ]);
  if (!fresh()) return;
  const bad = results.slice(0, 3).find((r) => r.status === 'rejected');
  setStatus(bad ? name + ': ' + bad.reason.message : '', !!bad);
}

async function tick() {
  if (document.hidden || st.busy) return;
  st.busy = true;
  try {
    if (await refreshMachines()) {
      setStatus('', false);
      await refreshSelected();
    }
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
