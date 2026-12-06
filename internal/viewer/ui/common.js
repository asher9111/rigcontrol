// Shared helpers for the viewer pages (plain ES module, no dependencies).

const TIMEOUT_MS = 8000;

// mapErr turns a fetch/body failure into our Error shape. Our own errors carry a string
// .code; native DOMExceptions have a numeric legacy .code (TimeoutError 23, AbortError 20)
// and must not pass through.
export function mapErr(e, timeout, signal) {
  if (e && typeof e.code === 'string') return e;
  const name = e && e.name;
  if (signal && signal.aborted) return Object.assign(new Error('Cancelled.'), { code: 'aborted', status: 0 });
  if (timeout.aborted || name === 'TimeoutError') return Object.assign(new Error('The PC is not responding.'), { code: 'timeout', status: 0 });
  if (name === 'AbortError') return Object.assign(new Error('Cancelled.'), { code: 'aborted', status: 0 });
  return Object.assign(new Error('The viewer lost its connection to RigControl.'), { code: 'network', status: 0 });
}

// api calls the viewer back end; failures throw an Error with .code and .status.
// Requests give up after 8 s (code "timeout"); an optional signal cancels (code "aborted").
// The returned response's body readers (json/blob) are wrapped so they fail the same way.
export async function api(method, path, body, signal) {
  const init = { method, headers: {} };
  if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  const timeout = AbortSignal.timeout(TIMEOUT_MS);
  init.signal = signal ? AbortSignal.any([timeout, signal]) : timeout;
  try {
    const resp = await fetch(path, init);
    if (!resp.ok) {
      let data = {}, err = {};
      try { data = await resp.json(); err = data.error || {}; } catch (e) { /* not JSON */ }
      throw Object.assign(new Error(err.message || 'Request failed (' + resp.status + ')'), { code: err.code || 'http', status: resp.status, data });
    }
    const wrap = (name) => async () => {
      try { return await resp[name](); } catch (e) { throw mapErr(e, timeout, signal); }
    };
    return { json: wrap('json'), blob: wrap('blob'), status: resp.status, headers: resp.headers };
  } catch (e) {
    throw mapErr(e, timeout, signal);
  }
}

export async function apiJSON(method, path, body, signal) {
  return (await api(method, path, body, signal)).json();
}

// el builds a DOM element; text goes in as textContent, never as HTML.
export function el(tag, props, ...kids) {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props || {})) {
    if (v === undefined || v === null || v === false) continue;
    if (k === 'class') n.className = v;
    else if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v === true ? '' : v);
  }
  for (const kid of kids.flat()) {
    if (kid === null || kid === undefined || kid === false) continue;
    n.append(kid instanceof Node ? kid : document.createTextNode(String(kid)));
  }
  return n;
}

export function fmtBytes(n) {
  if (!Number.isFinite(n) || n < 0) return '?';
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB'];
  let i = 0;
  while (n >= 1024 && i < u.length - 1) { n /= 1024; i++; }
  return (i === 0 || n >= 100 ? Math.round(n) : n.toFixed(1)) + ' ' + u[i];
}

export function fmtDuration(sec) {
  sec = Math.max(0, Math.floor(sec));
  const d = Math.floor(sec / 86400), h = Math.floor(sec % 86400 / 3600), m = Math.floor(sec % 3600 / 60);
  if (d > 0) return d + 'd ' + h + 'h';
  if (h > 0) return h + 'h ' + m + 'm';
  return m + 'm';
}

// timeLeft says how long a transfer still needs, rounded up, in plain words.
export function timeLeft(sec) {
  const min = Math.ceil(sec / 60);
  if (sec < 60) return 'under a minute left';
  if (min <= 60) return 'about ' + min + ' min left';
  return 'about ' + Math.floor(min / 60) + ' h ' + (min % 60) + ' min left';
}

// transferView is what the Transfers box shows for a running or queued pull job j. shown is the
// byte count this window last showed for it: the bar never steps back (a retried part is counted
// again by the node) and never passes the total. pct is null while the size is not known.
export function transferView(j, shown) {
  const p = j.spec.pull;
  const title = (p.source_machine ? p.source_machine + ':' : '') + p.source_path + (p.glob ? ' (' + p.glob + ')' : '') +
    ' → ' + j.machine + ':' + p.dest_path;
  const prev = Number(shown) || 0;
  if (j.state === 'queued') return { title, detail: 'Waiting to start', pct: null, done: prev };
  const g = j.progress || {};
  const total = Number(g.bytes_total);
  if (!(total > 0)) return { title, detail: 'Starting…', pct: null, done: prev };
  const done = Math.min(total, Math.max(Number(g.bytes_done) || 0, prev));
  const pct = Math.floor((done / total) * 100);
  const parts = [];
  if (Number(g.files_total) > 0) parts.push((Number(g.files_done) || 0) + ' of ' + g.files_total + ' files');
  parts.push(fmtBytes(done) + ' of ' + fmtBytes(total), pct + '%');
  const rate = Number(g.rate_bps);
  if (rate > 0) {
    parts.push(fmtBytes(rate) + '/s');
    if (done < total) parts.push(timeLeft((total - done) / rate));
  }
  return { title, detail: parts.join(' · '), pct, done };
}

export const THEME_CHOICES = ['system', 'light', 'dark'];

// applyTheme resolves the effective theme (System follows Windows) and sets it on <html>.
export async function applyTheme() {
  const t = await apiJSON('GET', '/api/theme');
  document.documentElement.dataset.theme = t.theme === 'dark' ? 'dark' : 'light';
}

export async function getThemeSetting() {
  return (await apiJSON('GET', '/api/settings')).theme || 'system';
}

// setThemeSetting stores the choice and re-applies the resolved theme.
export async function setThemeSetting(theme) {
  await apiJSON('PUT', '/api/settings', { theme });
  await applyTheme();
}
