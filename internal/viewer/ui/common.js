// Shared helpers for the viewer pages (plain ES module, no dependencies).

// api calls the viewer back end; failures throw an Error with .code and .status.
export async function api(method, path, body) {
  const init = { method, headers: {} };
  if (body !== undefined) {
    init.headers['Content-Type'] = 'application/json';
    init.body = JSON.stringify(body);
  }
  let resp;
  try {
    resp = await fetch(path, init);
  } catch (e) {
    throw Object.assign(new Error('The viewer lost its connection to RigControl.'), { code: 'network', status: 0 });
  }
  if (!resp.ok) {
    let err = {};
    try { err = (await resp.json()).error || {}; } catch (e) { /* not JSON */ }
    throw Object.assign(new Error(err.message || 'Request failed (' + resp.status + ')'), { code: err.code || 'http', status: resp.status });
  }
  return resp;
}

export async function apiJSON(method, path, body) {
  return (await api(method, path, body)).json();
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
