// Pure helpers of the file manager window (no DOM, no network): sorting, size and time
// formatting, path handling, row selection and the transfer queue's numbers.

const UNITS = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];

export function fmtSize(n) {
  if (!Number.isFinite(n) || n < 0) return '?';
  let i = 0;
  while (n >= 1024 && i < UNITS.length - 1) { n /= 1024; i++; }
  return (i === 0 || n >= 100 ? String(Math.round(n)) : String(Number(n.toFixed(1)))) + ' ' + UNITS[i];
}

export function fmtSpeed(bps) {
  if (!Number.isFinite(bps) || bps < 0) return '';
  return fmtSize(bps) + '/s';
}

const MONTHS = ['Jan', 'Feb', 'Mar', 'Apr', 'May', 'Jun', 'Jul', 'Aug', 'Sep', 'Oct', 'Nov', 'Dec'];

// fmtMtime shows the time for today, "Dec 1" for this year, "Dec 1, 2025" otherwise; '' when unknown.
export function fmtMtime(iso, now = new Date()) {
  const d = new Date(iso);
  if (!iso || Number.isNaN(d.getTime()) || d.getFullYear() < 1971) return '';
  if (d.getFullYear() === now.getFullYear() && d.getMonth() === now.getMonth() && d.getDate() === now.getDate()) {
    return String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  }
  const s = MONTHS[d.getMonth()] + ' ' + d.getDate();
  return d.getFullYear() === now.getFullYear() ? s : s + ', ' + d.getFullYear();
}

/* ---------- sorting ---------- */

const byName = (a, b) => a.name.localeCompare(b.name, undefined, { numeric: true, sensitivity: 'base' });

// sortEntries returns a new array: folders first, then by key ('name' | 'size' | 'mtime').
// The direction applies within each group; ties fall back to the name.
export function sortEntries(entries, key, dir) {
  const sign = dir === 'desc' ? -1 : 1;
  const primary = (a, b) => {
    if (key === 'size') return (a.size || 0) - (b.size || 0);
    if (key === 'mtime') return (Date.parse(a.mtime) || 0) - (Date.parse(b.mtime) || 0);
    return 0;
  };
  return [...entries].sort((a, b) => {
    if (!!a.is_dir !== !!b.is_dir) return a.is_dir ? -1 : 1;
    const p = a.is_dir && key === 'size' ? 0 : primary(a, b);
    return sign * (p || byName(a, b));
  });
}

// nextSort is the sort after a click on a column header.
export function nextSort(cur, key) {
  if (cur.key === key) return { key, dir: cur.dir === 'asc' ? 'desc' : 'asc' };
  return { key, dir: 'asc' };
}

/* ---------- paths (either style; the machine may be Windows or Linux) ---------- */

const winPath = (p) => p.includes('\\') || /^[A-Za-z]:/.test(p);

export function isRoot(p) {
  return /^[A-Za-z]:[\\/]?$/.test(p) || p === '/' || /^\\\\[^\\]+\\[^\\]+\\?$/.test(p);
}

export function joinPath(dir, name) {
  const sep = winPath(dir) ? '\\' : '/';
  return /[\\/]$/.test(dir) ? dir + name : dir + sep + name;
}

// parentPath is the folder above p; '' above a drive or share root (where the drive list is).
export function parentPath(p) {
  if (isRoot(p)) return '';
  const t = p.replace(/[\\/]+$/, '');
  const i = Math.max(t.lastIndexOf('\\'), t.lastIndexOf('/'));
  if (i < 0) return '';
  const parent = t.slice(0, i);
  if (/^[A-Za-z]:$/.test(parent)) return parent + '\\';
  return parent === '' ? '/' : parent;
}

export function baseName(p) {
  const t = p.replace(/[\\/]+$/, '');
  return t.slice(Math.max(t.lastIndexOf('\\'), t.lastIndexOf('/')) + 1);
}

const RESERVED = /^(con|prn|aux|nul|com[1-9]|lpt[1-9])(\..*)?$/i;

// validName returns null for a usable file or folder name, else a message for the user.
export function validName(name) {
  if (!name || !name.trim()) return 'Type a name.';
  if (name === '.' || name === '..') return 'That name is not allowed.';
  if (name.length > 255) return 'That name is too long.';
  if (/[\\/:*?"<>|\u0000-\u001f]/.test(name)) return 'A name cannot contain any of \\ / : * ? " < > |';
  if (/[. ]$/.test(name)) return 'A name cannot end with a dot or a space.';
  if (RESERVED.test(name)) return 'Windows does not allow that name.';
  return null;
}

// safeName makes a file name safe to show: control characters and the bidi overrides/isolates that can make
// "gpj.exe" read as "exe.jpg" become a visible U+FFFD. Display only; operations keep the real name.
export function safeName(name) {
  return String(name).replace(/[\u0000-\u001f\u007f-\u009f\u061c\u200e\u200f\u202a-\u202e\u2066-\u2069]/g, '\uFFFD');
}

// copyErrText is the message for a copy that could not start; it names both machines.
export function copyErrText(e, from, to) {
  if (e.code === 'timeout') return from + ' or ' + to + ' is not responding.';
  return e.message + ' (' + from + ' \u2192 ' + to + ')';
}

/* ---------- selection ---------- */
// A selection is { sel: Set<name>, anchor: name|null, focus?: name }; order is the list of names as shown.

const range = (order, a, b) => {
  const i = order.indexOf(a), k = order.indexOf(b);
  if (i < 0 || k < 0) return null;
  return order.slice(Math.min(i, k), Math.max(i, k) + 1);
};

export function clickSelect(state, order, name, { ctrl = false, shift = false } = {}) {
  if (shift) {
    const r = state.anchor != null ? range(order, state.anchor, name) : null;
    if (r) return { sel: new Set(ctrl ? [...state.sel, ...r] : r), anchor: state.anchor, focus: name };
    return { sel: new Set([name]), anchor: name, focus: name };
  }
  if (ctrl) {
    const sel = new Set(state.sel);
    if (sel.delete(name)) return { sel, anchor: state.anchor, focus: name }; // unticking keeps the anchor
    sel.add(name);
    return { sel, anchor: name, focus: name };
  }
  return { sel: new Set([name]), anchor: name, focus: name };
}

// keepSelection drops names that are no longer listed.
export function keepSelection(state, order) {
  const have = new Set(order);
  const sel = new Set([...state.sel].filter((n) => have.has(n)));
  return { sel, anchor: have.has(state.anchor) ? state.anchor : null, focus: have.has(state.focus) ? state.focus : null };
}

// stepSelect moves the selection by delta rows (keyboard); extend grows it from the anchor.
export function stepSelect(state, order, delta, extend) {
  if (order.length === 0) return state;
  const cur = order.indexOf(state.focus ?? state.anchor);
  const to = cur < 0 ? (delta > 0 ? 0 : order.length - 1) : Math.min(order.length - 1, Math.max(0, cur + delta));
  const name = order[to];
  if (extend) {
    const anchor = order.includes(state.anchor) ? state.anchor : name;
    return { sel: new Set(range(order, anchor, name)), anchor, focus: name };
  }
  return { sel: new Set([name]), anchor: name, focus: name };
}

// dragNames are the rows a drag of `name` carries: the selection when the row is in it, else the row alone.
export function dragNames(state, order, name) {
  return state.sel.has(name) ? order.filter((n) => state.sel.has(n)) : [name];
}

/* ---------- transfer queue ---------- */

const ACTIVE = new Set(['running', 'queued']);
export const isActive = (j) => ACTIVE.has(j.state);

// pollDelay is how long to wait before asking the nodes for jobs again; null while the page is hidden.
export function pollDelay(jobs, hidden) {
  if (hidden) return null;
  return jobs.some(isActive) ? 1000 : 5000;
}

export const jobKey = (j) => j.machine + '/' + j.id;

// jobView turns a job into what the queue row shows.
export function jobView(j) {
  const p = (j.spec && j.spec.pull) || {};
  const pr = j.progress || {};
  const done = Number(pr.bytes_done), total = Number(pr.bytes_total);
  const known = Number.isFinite(total) && total > 0 && Number.isFinite(done);
  const ft = Number(pr.files_total) || 0, fd = Number(pr.files_done) || 0;
  let pct = known ? Math.min(100, Math.round((done / total) * 100)) : 0;
  if (j.state === 'done') pct = 100;
  const files = ft > 0 ? fd + ' of ' + ft + ' files' : '';
  let detail;
  switch (j.state) {
    case 'queued': detail = 'Waiting to start\u2026'; break;
    case 'running': detail = known ? [fmtSize(done) + ' / ' + fmtSize(total), files].filter(Boolean).join(' \u00b7 ') : 'Copying\u2026'; break;
    case 'done': detail = ['Done', ft > 0 ? ft + (ft === 1 ? ' file' : ' files') : '', known ? fmtSize(total) : ''].filter(Boolean).join(' \u00b7 '); break;
    case 'failed': detail = 'Failed' + (j.error ? ' \u00b7 ' + j.error : ''); break;
    case 'cancelled': detail = 'Cancelled'; break;
    default: detail = 'Interrupted' + (j.error ? ' \u00b7 ' + j.error : '');
  }
  return {
    key: jobKey(j),
    title: safeName(baseName(p.source_path || '')),
    route: (p.source_machine || '?') + ' \u2192 ' + j.machine,
    active: isActive(j),
    known, pct, detail,
    done: known ? done : 0,
    cls: j.state === 'failed' || j.state === 'interrupted' ? 'err' : '',
  };
}

// speedTracker derives bytes per second from successive polls of a job's byte count.
export function speedTracker() {
  const last = new Map();
  return {
    update(key, bytes, tMs) {
      const prev = last.get(key);
      last.set(key, { bytes, t: tMs });
      if (!prev || bytes < prev.bytes || tMs <= prev.t) return null;
      return (bytes - prev.bytes) / ((tMs - prev.t) / 1000);
    },
    forget(key) { last.delete(key); },
  };
}

// queueRows picks the copy jobs to show: every running or queued one (each must stay cancellable), then at
// most maxFinished that ended within recentMs, newest first.
export function queueRows(jobs, nowMs, hidden, maxFinished, recentMs) {
  const t = (s) => Date.parse(s) || 0;
  const pulls = jobs.filter((j) => j.spec && j.spec.kind === 'pull' && !hidden.has(jobKey(j)));
  const act = pulls.filter(isActive).sort((a, b) => t(b.created) - t(a.created));
  const fin = pulls.filter((j) => !isActive(j) && nowMs - t(j.finished || j.created) <= recentMs)
    .sort((a, b) => t(b.finished || b.created) - t(a.finished || a.created));
  return [...act, ...fin.slice(0, maxFinished)];
}
