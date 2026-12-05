import { api, apiJSON, el, applyTheme } from './common.js';
import {
  fmtSize, fmtSpeed, fmtMtime, sortEntries, nextSort, joinPath, parentPath, isRoot, baseName, validName,
  clickSelect, keepSelection, stepSelect, dragNames, pollDelay, jobKey, jobView, speedTracker, queueRows,
  safeName, copyErrText,
} from './filemodel.js';

const MACHINES_MS = 5000;
const MAX_FINISHED = 10; // finished copies kept in the queue; running ones are always all shown
const RECENT_MS = 10 * 60 * 1000;

const $ = (id) => document.getElementById(id);
const enc = encodeURIComponent;

const st = {
  machines: [],
  extra: new Set(),      // machines that run jobs we started (they may no longer be shown in a pane)
  jobs: [],
  hidden: new Set(),     // finished jobs the user cleared from the queue
  wasActive: new Map(),  // job key -> was running at the last poll
  pending: new Set(),    // copies started here whose folders still have to be re-read once they end
  errs: new Map(),       // kind -> message of the latest failure
  note: '',
};
const speeds = speedTracker();
let drag = null; // { side, names } while rows are being dragged

/* ---------- status line ---------- */

function renderStatus() {
  const err = st.errs.values().next().value;
  const s = $('status');
  s.textContent = err || st.note;
  s.classList.toggle('err', !!err);
}

function setNote(msg, isErr) {
  if (isErr) st.errs.set('action', msg); else st.errs.delete('action');
  st.note = isErr ? '' : msg || '';
  renderStatus();
}

// report records (or clears, with e = null) the failure of one kind of background request.
function report(kind, e, name) {
  if (e && e.code === 'aborted') return;
  if (e) st.errs.set(kind, e.code === 'timeout' && name ? name + ' is not responding.' : e.message);
  else st.errs.delete(kind);
  renderStatus();
}

const errText = (e, machine) => (e.code === 'timeout' ? machine + ' is not responding.' : e.message);

/* ---------- dialogs ---------- */

const dlg = $('dlg');
function showDialog(...kids) {
  dlg.replaceChildren(...kids.filter(Boolean));
  if (!dlg.open) dlg.showModal();
}

// promptName asks for a file or folder name; resolves to the name, or null when cancelled.
function promptName(title, initial, okLabel) {
  return new Promise((resolve) => {
    const msg = el('div', { class: 'err', role: 'alert' });
    const input = el('input', { type: 'text', value: initial, 'aria-label': 'Name', autocomplete: 'off', spellcheck: 'false' });
    let result = null;
    const submit = () => {
      const bad = validName(input.value);
      if (bad) { msg.textContent = bad; input.focus(); return; }
      result = input.value;
      dlg.close();
    };
    dlg.addEventListener('close', () => resolve(result), { once: true });
    input.addEventListener('keydown', (e) => { if (e.key === 'Enter') { e.preventDefault(); submit(); } });
    showDialog(el('h2', { id: 'dlgTitle' }, title), input, msg,
      el('div', { class: 'btns' },
        el('button', { type: 'button', class: 'btn primary', onclick: submit }, okLabel),
        el('button', { type: 'button', class: 'btn', onclick: () => dlg.close() }, 'Cancel')));
    input.focus();
    const dot = initial.lastIndexOf('.');
    input.setSelectionRange(0, dot > 0 ? dot : initial.length);
  });
}

/* ---------- panes ---------- */

const COLS = [['name', 'Name'], ['size', 'Size'], ['mtime', 'Modified']];

function makePane(side, root) {
  const p = {
    side, root, machine: '', path: '', entries: [], disks: [], last: new Map(), // last: machine -> last folder
    sort: { key: 'name', dir: 'asc' }, sel: { sel: new Set(), anchor: null, focus: null },
    gen: 0, ctl: new AbortController(), err: '', loading: false, order: [],
  };
  const d = p.dom = {};
  d.machine = el('select', { 'aria-label': 'PC', onchange: () => setMachine(p, d.machine.value) });
  d.path = el('input', { type: 'text', 'aria-label': 'Folder', spellcheck: 'false', autocomplete: 'off',
    onkeydown: (e) => { if (e.key === 'Enter') { e.preventDefault(); navigate(p, d.path.value.trim()); } else if (e.key === 'Escape') d.path.value = p.path; } });
  d.drives = el('div', { class: 'drives', role: 'group', 'aria-label': 'Drives' });
  const tool = (label, title, fn) => el('button', { type: 'button', class: 'btn', title, onclick: fn }, label);
  d.up = tool('\u2191 Up', 'Go to the parent folder', () => goUp(p));
  d.refresh = tool('\u21BB Refresh', 'Read the folder again', () => refresh(p));
  d.mkdir = tool('New folder', 'Create a folder here', () => newFolder(p));
  d.rename = tool('Rename', 'Rename the selected item (F2)', () => renameSel(p));
  d.del = tool('Delete', 'Delete the selected items (Delete)', () => deleteSel(p));
  d.heads = {};
  const headRow = el('tr', {}, COLS.map(([key, label]) => {
    const arrow = el('span', { 'aria-hidden': 'true' });
    const b = el('button', { type: 'button', onclick: () => { p.sort = nextSort(p.sort, key); renderList(p); } }, label, arrow);
    d.heads[key] = { th: el('th', { scope: 'col' }, b), arrow };
    return d.heads[key].th;
  }));
  d.body = el('tbody');
  d.table = el('table', { role: 'grid', 'aria-multiselectable': 'true', 'aria-label': 'Files', tabindex: '0', onkeydown: (e) => onKey(p, e) },
    el('colgroup', {}, el('col'), el('col', { class: 'size' }), el('col', { class: 'mtime' })),
    el('thead', {}, headRow), d.body);
  d.empty = el('div', { class: 'empty' });
  d.info = el('div', { class: 'pstatus', role: 'status' });
  root.append(
    el('div', { class: 'ph' }, d.machine, d.path),
    d.drives,
    el('div', { class: 'tools' }, d.up, d.refresh, d.mkdir, d.rename, d.del),
    el('div', { class: 'scroll' }, d.table, d.empty),
    d.info);
  // Drop target: the pane (into its current folder) or one of its folder rows.
  root.addEventListener('dragover', (e) => {
    if (!drag || drag.side === p.side) return;
    e.preventDefault();
    e.dataTransfer.dropEffect = 'copy';
    const row = e.target.closest && e.target.closest('tr[data-dir]');
    for (const r of d.body.querySelectorAll('.dropfolder')) if (r !== row) r.classList.remove('dropfolder');
    if (row) row.classList.add('dropfolder');
    root.classList.toggle('drop', !row);
  });
  root.addEventListener('dragleave', (e) => {
    if (e.relatedTarget && root.contains(e.relatedTarget)) return;
    clearDrop(p);
  });
  root.addEventListener('drop', (e) => {
    if (!drag || drag.side === p.side) return;
    e.preventDefault();
    const row = e.target.closest && e.target.closest('tr[data-dir]');
    clearDrop(p);
    const from = panes[drag.side], names = drag.names;
    drag = null;
    copyItems(from, names, p, row ? row.dataset.path : p.path);
  });
  return p;
}

function clearDrop(p) {
  p.root.classList.remove('drop');
  for (const r of p.dom.body.querySelectorAll('.dropfolder')) r.classList.remove('dropfolder');
}

const panes = {
  L: makePane('L', $('paneL')),
  R: makePane('R', $('paneR')),
};
const other = (p) => (p.side === 'L' ? panes.R : panes.L);

const entryOf = (p, name) => p.entries.find((e) => e.name === name);
const selectedEntries = (p) => p.order.map((n) => entryOf(p, n)).filter((e) => e && p.sel.sel.has(e.name));

function paintHeads(p) {
  for (const [key] of COLS) {
    const h = p.dom.heads[key];
    const on = p.sort.key === key;
    h.th.setAttribute('aria-sort', on ? (p.sort.dir === 'asc' ? 'ascending' : 'descending') : 'none');
    h.arrow.textContent = on ? (p.sort.dir === 'asc' ? '\u25B2' : '\u25BC') : '';
  }
}

function icon(e) { return e.is_dir ? '\u{1F4C1} ' : '\u{1F4C4} '; }

function renderList(p) {
  const d = p.dom;
  const sorted = sortEntries(p.entries, p.sort.key, p.sort.dir);
  p.order = sorted.map((e) => e.name);
  p.sel = keepSelection(p.sel, p.order);
  paintHeads(p);
  d.body.replaceChildren(...sorted.map((e) => {
    const tr = el('tr', {
      role: 'row', draggable: 'true', 'data-name': e.name,
      'data-dir': e.is_dir ? '1' : false, 'data-path': e.path,
      'aria-selected': p.sel.sel.has(e.name) ? 'true' : 'false',
      class: p.sel.focus === e.name ? 'cur' : false,
      onclick: (ev) => { p.sel = clickSelect(p.sel, p.order, e.name, { ctrl: ev.ctrlKey || ev.metaKey, shift: ev.shiftKey }); paintSelection(p); d.table.focus(); },
      ondblclick: () => { if (e.is_dir) navigate(p, e.path); },
      ondragstart: (ev) => {
        if (!p.sel.sel.has(e.name)) { p.sel = clickSelect(p.sel, p.order, e.name, {}); paintSelection(p); }
        drag = { side: p.side, names: dragNames(p.sel, p.order, e.name) };
        ev.dataTransfer.effectAllowed = 'copy';
        ev.dataTransfer.setData('text/plain', drag.names.join('\n'));
      },
      ondragend: () => { drag = null; clearDrop(other(p)); },
    },
      el('td', { role: 'gridcell', title: safeName(e.name) }, icon(e) + safeName(e.name)),
      el('td', { role: 'gridcell', class: 'num' }, e.is_dir ? '' : fmtSize(e.size)),
      el('td', { role: 'gridcell', class: 'when' }, fmtMtime(e.mtime)));
    return tr;
  }));
  d.empty.textContent = p.loading ? '' : p.entries.length === 0 && p.path ? 'This folder is empty.' : '';
  paintSelection(p);
}

// paintSelection updates the row marks and buttons without rebuilding the list.
function paintSelection(p) {
  const d = p.dom;
  for (const tr of d.body.children) {
    const n = tr.dataset.name;
    tr.setAttribute('aria-selected', p.sel.sel.has(n) ? 'true' : 'false');
    tr.classList.toggle('cur', p.sel.focus === n);
  }
  const n = p.sel.sel.size;
  d.rename.disabled = n !== 1;
  d.del.disabled = n === 0;
  d.mkdir.disabled = !p.path;
  d.up.disabled = !p.path || isRoot(p.path);
  d.refresh.disabled = !p.path;
  d.info.classList.toggle('err', !!p.err);
  d.info.textContent = p.err || (p.path ? p.entries.length + (p.entries.length === 1 ? ' item' : ' items') + (n ? ' \u00b7 ' + n + ' selected' : '') : '');
  if (document.activeElement !== d.path) d.path.value = p.path;
  updateCopyButtons();
}

function updateCopyButtons() {
  $('copyR').disabled = panes.L.sel.sel.size === 0 || !panes.R.path;
  $('copyL').disabled = panes.R.sel.sel.size === 0 || !panes.L.path;
}

function paintDrives(p) {
  const d = p.dom;
  d.drives.replaceChildren(...(p.disks.length ? p.disks.map((k) => {
    const root = k.root || '';
    const here = p.path && p.path.toLowerCase().startsWith(root.toLowerCase().replace(/[\\/]+$/, ''));
    const label = root.replace(/[\\/]+$/, '') || root;
    return el('button', { type: 'button', class: 'drv', 'aria-pressed': here ? 'true' : 'false',
      title: (k.label ? k.label + ' \u2014 ' : '') + (k.total > 0 ? fmtSize(k.total) + ' total' : ''),
      onclick: () => navigate(p, root) }, label + (k.total > 0 ? ' ' + fmtSize(k.free) + ' free' : ''));
  }) : [el('span', { class: 'muted' }, p.machine ? 'No drives reported.' : '')]));
}

function paintMachines(p) {
  const d = p.dom;
  d.machine.replaceChildren(...st.machines.map((m) => {
    const o = el('option', { value: m.name }, m.name + (m.self ? ' (this PC)' : '') + (m.online ? '' : ' \u2014 offline'));
    if (!m.online && m.name !== p.machine) o.disabled = true;
    return o;
  }));
  d.machine.value = p.machine;
}

/* ---------- loading ---------- */

// call runs an API request for the pane; a newer request for the same pane cancels it.
function begin(p) {
  p.ctl.abort();
  p.ctl = new AbortController();
  p.gen++;
  return { gen: p.gen, signal: p.ctl.signal };
}

function failPane(p, e, machine) {
  if (e.code === 'aborted') return;
  p.err = errText(e, machine);
  p.loading = false;
  renderList(p);
}

async function setMachine(p, name) {
  if (!name) return;
  if (p.machine && p.path) p.last.set(p.machine, p.path);
  p.machine = name;
  p.disks = [];
  p.entries = [];
  p.path = '';
  p.sel = { sel: new Set(), anchor: null, focus: null };
  p.err = '';
  p.loading = true;
  paintMachines(p);
  paintDrives(p);
  renderList(p);
  const { gen, signal } = begin(p);
  try {
    p.disks = await apiJSON('GET', '/api/fs/' + enc(name) + '/disks', undefined, signal);
  } catch (e) {
    if (gen === p.gen) failPane(p, e, name);
    return;
  }
  if (gen !== p.gen) return;
  paintDrives(p);
  const first = p.last.get(name) || (p.disks[0] && p.disks[0].root) || '';
  if (!first) { p.loading = false; p.err = 'No drives to show on ' + name + '.'; renderList(p); return; }
  await navigate(p, first);
}

async function navigate(p, path) {
  if (!p.machine || !path) return;
  const machine = p.machine;
  const { gen, signal } = begin(p);
  p.loading = true;
  p.err = '';
  paintSelection(p);
  try {
    const es = await apiJSON('GET', '/api/fs/' + enc(machine) + '/list?path=' + enc(path), undefined, signal);
    if (gen !== p.gen) return;
    if (p.path !== path) p.sel = { sel: new Set(), anchor: null, focus: null };
    p.path = path;
    p.entries = es;
    p.loading = false;
    p.last.set(machine, path);
    p.dom.path.value = path;
    renderList(p);
    paintDrives(p);
  } catch (e) {
    if (gen === p.gen) { p.dom.path.value = p.path; failPane(p, e, machine); }
  }
}

const refresh = (p) => navigate(p, p.path);
function goUp(p) { const up = parentPath(p.path); if (up) navigate(p, up); }

/* ---------- actions on the selection ---------- */

async function newFolder(p) {
  if (!p.path) return;
  const name = await promptName('New folder', 'New folder', 'Create');
  if (name === null) return;
  try {
    await api('POST', '/api/fs/' + enc(p.machine) + '/mkdir', { path: joinPath(p.path, name) });
    setNote('', false);
    await refresh(p);
    p.sel = clickSelect(p.sel, p.order, name, {});
    paintSelection(p);
  } catch (e) {
    setNote(errText(e, p.machine), true);
  }
}

async function renameSel(p) {
  const [e] = selectedEntries(p);
  if (!e || p.sel.sel.size !== 1) return;
  const name = await promptName('Rename', e.name, 'Rename');
  if (name === null || name === e.name) return;
  try {
    await api('POST', '/api/fs/' + enc(p.machine) + '/rename', { from: e.path, to: joinPath(parentPath(e.path) || p.path, name) });
    setNote('', false);
    await refresh(p);
    p.sel = clickSelect({ sel: new Set(), anchor: null }, p.order, name, {});
    paintSelection(p);
  } catch (err) {
    setNote(errText(err, p.machine), true);
  }
}

async function deleteSel(p) {
  const items = selectedEntries(p);
  if (!items.length) return;
  const machine = p.machine;
  const folders = items.filter((e) => e.is_dir);
  const names = items.slice(0, 6).map((e) => el('li', {}, icon(e) + safeName(e.name)));
  const more = items.length > 6 ? el('div', { class: 'muted' }, 'and ' + (items.length - 6) + ' more') : null;
  const inside = el('div', { role: 'status' }, folders.length ? 'Counting what is inside\u2026' : '');
  const go = el('button', { type: 'button', class: 'btn danger', disabled: folders.length > 0 }, 'Delete');
  const title = items.length === 1 ? 'Delete ' + safeName(items[0].name) + '?' : 'Delete ' + items.length + ' items?';
  let open = true;
  dlg.addEventListener('close', () => { open = false; }, { once: true });
  showDialog(el('h2', { id: 'dlgTitle' }, title),
    el('div', {}, 'On ' + machine + '. This cannot be undone.'), el('ul', {}, names), more, inside,
    el('div', { class: 'btns' }, go, el('button', { type: 'button', class: 'btn', autofocus: true, onclick: () => dlg.close() }, 'Cancel')));
  if (folders.length) {
    // The dialog says how much a folder holds before anything is deleted.
    let files = 0, partial = false, failed = '';
    for (const f of folders) {
      try {
        const c = await apiJSON('GET', '/api/fs/' + enc(machine) + '/count?path=' + enc(f.path));
        files += c.count;
        partial = partial || c.more;
      } catch (e) { failed = errText(e, machine); }
    }
    if (!open) return;
    inside.className = failed ? 'err' : '';
    inside.textContent = failed ? 'Could not count what is inside: ' + failed
      : 'Everything inside is deleted too: ' + (partial ? 'more than ' : '') + files + (files === 1 ? ' file' : ' files') + '.';
    go.disabled = false;
  }
  go.addEventListener('click', async () => {
    go.disabled = true;
    const failures = [];
    for (const e of items) {
      try {
        await api('POST', '/api/fs/' + enc(machine) + '/delete', { path: e.path, recursive: e.is_dir, confirm: true });
      } catch (err) { failures.push(safeName(e.name) + ': ' + errText(err, machine)); }
    }
    dlg.close();
    setNote(failures.length ? 'Could not delete ' + failures.join('; ') : '', failures.length > 0);
    if (p.machine === machine) await refresh(p);
  });
}

function onKey(p, e) {
  const mod = e.ctrlKey || e.metaKey;
  if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    p.sel = stepSelect(p.sel, p.order, e.key === 'ArrowDown' ? 1 : -1, e.shiftKey);
    paintSelection(p);
    p.dom.body.querySelector('tr.cur')?.scrollIntoView({ block: 'nearest' });
  } else if (e.key === 'a' && mod) {
    e.preventDefault();
    p.sel = { sel: new Set(p.order), anchor: p.order[0] ?? null, focus: p.order[p.order.length - 1] ?? null };
    paintSelection(p);
  } else if (e.key === 'Enter') {
    const [f] = selectedEntries(p);
    if (f && f.is_dir && p.sel.sel.size === 1) navigate(p, f.path);
  } else if (e.key === 'Backspace') {
    e.preventDefault();
    goUp(p);
  } else if (e.key === 'F2') {
    renameSel(p);
  } else if (e.key === 'Delete') {
    deleteSel(p);
  } else if (e.key === 'F5') {
    e.preventDefault();
    refresh(p);
  }
}

/* ---------- copy ---------- */

// confirmMerge asks before a folder is copied into one of the same name; resolves true on Merge.
function confirmMerge(name, machine) {
  return new Promise((resolve) => {
    let ok = false;
    dlg.addEventListener('close', () => resolve(ok), { once: true });
    showDialog(el('h2', { id: 'dlgTitle' }, 'Merge into existing folder?'),
      el('div', {}, safeName(name) + ' already exists on ' + machine + '. Merge into it? Files with the same size and date are skipped; others are overwritten.'),
      el('div', { class: 'btns' },
        el('button', { type: 'button', class: 'btn primary', onclick: () => { ok = true; dlg.close(); } }, 'Merge'),
        el('button', { type: 'button', class: 'btn', autofocus: true, onclick: () => dlg.close() }, 'Cancel')));
  });
}

// copyItems starts one copy job per item (each is a pull job on the destination).
async function copyItems(from, names, to, dstDir) {
  if (!from.machine || !to.machine || !dstDir) return;
  const items = names.map((n) => entryOf(from, n)).filter(Boolean);
  if (!items.length) return;
  const failures = [];
  let started = 0;
  for (const it of items) {
    const body = { from: { machine: from.machine, path: it.path }, to: { machine: to.machine, dir: dstDir } };
    try {
      let resp;
      try {
        resp = await api('POST', '/api/copy', body);
      } catch (e) {
        if (e.code !== 'exists') throw e;
        if (!(await confirmMerge(it.name, to.machine))) continue;
        resp = await api('POST', '/api/copy', { ...body, merge: true });
      }
      const j = await resp.json();
      st.pending.add(jobKey(j));
      started++;
    } catch (e) { failures.push(safeName(it.name) + ': ' + copyErrText(e, from.machine, to.machine)); }
  }
  if (started) st.extra.add(to.machine);
  if (failures.length) setNote('Could not start copying ' + failures.join('; '), true);
  else setNote(started ? 'Copying ' + started + (started === 1 ? ' item' : ' items') + ' to ' + to.machine + '.' : '', false);
  if (started) pollNow();
}

$('copyR').addEventListener('click', () => copyItems(panes.L, [...panes.L.sel.sel], panes.R, panes.R.path));
$('copyL').addEventListener('click', () => copyItems(panes.R, [...panes.R.sel.sel], panes.L, panes.L.path));

/* ---------- transfer queue ---------- */

const qrows = new Map(); // job key -> row parts, updated in place so clicks are never lost to a rebuild

function makeQRow(j) {
  const r = { title: el('span', { class: 't' }), route: el('span'), speed: el('span'), cancel: null,
    detail: el('div', { class: 'jd' }), fill: el('i', { class: 'ok' }) };
  r.cancel = el('button', { type: 'button', class: 'btn sm', onclick: async () => {
    r.cancel.disabled = true;
    try { await api('POST', '/api/jobs/' + enc(j.machine) + '/' + enc(j.id) + '/cancel'); pollNow(); } catch (e) { r.cancel.disabled = false; setNote(errText(e, j.machine), true); }
  } }, 'Cancel');
  r.bar = el('div', { class: 'bar', role: 'progressbar', 'aria-valuemin': '0', 'aria-valuemax': '100' }, r.fill);
  r.root = el('div', { class: 'job' }, el('div', { class: 'jl' }, r.title, el('span', { class: 'r' }, r.route, r.speed, r.cancel)), r.bar, r.detail);
  return r;
}

function renderQueue() {
  const q = $('queue');
  const rows = queueRows(st.jobs, Date.now(), st.hidden, MAX_FINISHED, RECENT_MS);
  const keys = new Set(rows.map(jobKey));
  for (const [k, r] of qrows) if (!keys.has(k)) { r.root.remove(); qrows.delete(k); }
  q.querySelector('.muted')?.remove();
  rows.forEach((j, i) => {
    const k = jobKey(j);
    let r = qrows.get(k);
    if (!r) { r = makeQRow(j); qrows.set(k, r); }
    const v = jobView(j);
    r.title.textContent = v.title;
    r.route.textContent = v.route;
    const bps = v.active ? speeds.update(k, v.done, Date.now()) : null;
    r.speed.textContent = v.active && bps !== null ? fmtSpeed(bps) : '';
    r.cancel.hidden = !v.active;
    r.detail.textContent = v.detail;
    r.detail.className = 'jd' + (v.cls ? ' ' + v.cls : '');
    r.bar.setAttribute('aria-valuenow', String(v.pct));
    r.bar.setAttribute('aria-label', v.title + ' progress');
    r.fill.className = v.active && !v.known ? 'ok indet' : 'ok';
    r.fill.style.width = v.active && !v.known ? '' : v.pct + '%';
    if (q.children[i] !== r.root) q.insertBefore(r.root, q.children[i] || null);
  });
  const running = rows.filter((j) => jobView(j).active);
  $('cancelAll').hidden = running.length < 2;
  if (!rows.length) q.append(el('div', { class: 'muted' }, 'No copies yet. Select files and press Copy, or drag them to the other side.'));
}

$('cancelAll').addEventListener('click', async () => {
  const btn = $('cancelAll');
  btn.disabled = true;
  const failures = [];
  for (const j of st.jobs) {
    if (!j.spec || j.spec.kind !== 'pull' || !jobView(j).active) continue;
    try { await api('POST', '/api/jobs/' + enc(j.machine) + '/' + enc(j.id) + '/cancel'); } catch (e) { failures.push(errText(e, j.machine)); }
  }
  btn.disabled = false;
  if (failures.length) setNote('Could not cancel every copy: ' + failures[0], true);
  pollNow();
});

$('clearDone').addEventListener('click', () => {
  for (const j of st.jobs) if (!jobView(j).active) st.hidden.add(jobKey(j));
  renderQueue();
});

/* ---------- polling ---------- */

let timer = 0, busy = false, lastMachines = 0;

function watched() {
  return [...new Set([panes.L.machine, panes.R.machine, ...st.extra].filter(Boolean))];
}

async function refreshMachines() {
  try {
    st.machines = await apiJSON('GET', '/api/machines');
    report('machines', null);
    lastMachines = Date.now();
    paintMachines(panes.L);
    paintMachines(panes.R);
    return true;
  } catch (e) {
    report('machines', e, 'RigControl');
    return false;
  }
}

async function pollJobs() {
  const ms = watched();
  if (!ms.length) return;
  try {
    const js = await apiJSON('GET', '/api/jobs?machines=' + ms.map(enc).join(','));
    report('jobs', null);
    st.jobs = js;
    const now = new Set();
    for (const j of js) {
      const k = jobKey(j), active = jobView(j).active;
      now.add(k);
      // A copy that just ended changed the folders it wrote into.
      const wasRunning = st.wasActive.get(k), ours = st.pending.delete(k);
      if (!active && (wasRunning || ours)) for (const p of [panes.L, panes.R]) if (p.machine === j.machine) refresh(p);
      st.wasActive.set(k, active);
      if (!active) speeds.forget(k);
    }
    for (const k of st.wasActive.keys()) if (!now.has(k)) st.wasActive.delete(k);
    renderQueue();
  } catch (e) {
    report('jobs', e, ms.join(', '));
  }
}

async function tick() {
  clearTimeout(timer);
  if (!document.hidden && !busy) {
    busy = true;
    try {
      if (Date.now() - lastMachines >= MACHINES_MS) await refreshMachines();
      await pollJobs();
    } finally { busy = false; }
  }
  const d = pollDelay(st.jobs, document.hidden);
  if (d !== null) timer = setTimeout(tick, d);
}

function pollNow() { clearTimeout(timer); timer = setTimeout(tick, 0); }

document.addEventListener('visibilitychange', () => { if (document.hidden) clearTimeout(timer); else pollNow(); });

/* ---------- start ---------- */

async function start() {
  applyTheme().catch(() => {});
  renderQueue();
  if (!(await refreshMachines())) return setTimeout(start, MACHINES_MS);
  const online = st.machines.filter((m) => m.online);
  const self = online.find((m) => m.self) || online[0];
  const peer = online.find((m) => m !== self) || self;
  if (!self) { setNote('No PC is online.', true); return; }
  setMachine(panes.L, self.name);
  setMachine(panes.R, peer.name);
  pollNow();
}

start();
