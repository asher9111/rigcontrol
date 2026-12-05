// Run: node --test internal/viewer/jstest
import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const m = await loadUI('filemodel.js');

const E = (name, o = {}) => ({ name, path: 'D:\\x\\' + name, size: 0, mtime: '2026-12-01T10:00:00Z', is_dir: false, ...o });

test('sort: folders first, natural name order, direction flips only within groups', () => {
  const es = [E('b10.fits'), E('B2.fits'), E('zdir', { is_dir: true }), E('a.txt'), E('Adir', { is_dir: true })];
  assert.deepEqual(m.sortEntries(es, 'name', 'asc').map((e) => e.name), ['Adir', 'zdir', 'a.txt', 'B2.fits', 'b10.fits']);
  assert.deepEqual(m.sortEntries(es, 'name', 'desc').map((e) => e.name), ['zdir', 'Adir', 'b10.fits', 'B2.fits', 'a.txt']);
  assert.equal(es[0].name, 'b10.fits', 'input untouched');
});

test('sort by size and modified; ties fall back to name', () => {
  const es = [E('c', { size: 5, mtime: '2026-12-03T00:00:00Z' }), E('a', { size: 5, mtime: '2026-12-01T00:00:00Z' }), E('b', { size: 9, mtime: '2026-12-02T00:00:00Z' }), E('d', { is_dir: true, size: 0 })];
  assert.deepEqual(m.sortEntries(es, 'size', 'asc').map((e) => e.name), ['d', 'a', 'c', 'b']);
  assert.deepEqual(m.sortEntries(es, 'size', 'desc').map((e) => e.name), ['d', 'b', 'c', 'a']);
  assert.deepEqual(m.sortEntries(es, 'mtime', 'desc').map((e) => e.name), ['d', 'c', 'b', 'a']);
});

test('nextSort toggles the same column and starts others ascending', () => {
  assert.deepEqual(m.nextSort({ key: 'name', dir: 'asc' }, 'name'), { key: 'name', dir: 'desc' });
  assert.deepEqual(m.nextSort({ key: 'name', dir: 'desc' }, 'name'), { key: 'name', dir: 'asc' });
  assert.deepEqual(m.nextSort({ key: 'name', dir: 'desc' }, 'size'), { key: 'size', dir: 'asc' });
});

test('fmtSize', () => {
  assert.equal(m.fmtSize(0), '0 B');
  assert.equal(m.fmtSize(1023), '1023 B');
  assert.equal(m.fmtSize(1536), '1.5 KB');
  assert.equal(m.fmtSize(32.1 * 1024 * 1024), '32.1 MB');
  assert.equal(m.fmtSize(250 * 1024 ** 3), '250 GB');
  assert.equal(m.fmtSize(-1), '?');
  assert.equal(m.fmtSize(NaN), '?');
  assert.equal(m.fmtSize(1.8 * 1024 ** 4), '1.8 TB');
});

test('fmtSpeed', () => {
  assert.equal(m.fmtSpeed(61 * 1024 * 1024), '61 MB/s');
  assert.equal(m.fmtSpeed(0), '0 B/s');
  assert.equal(m.fmtSpeed(NaN), '');
  assert.equal(m.fmtSpeed(-5), '');
});

test('fmtMtime: time today, date otherwise, empty for invalid', () => {
  const now = new Date(2026, 11, 3, 22, 0, 0);
  assert.equal(m.fmtMtime(new Date(2026, 11, 3, 21, 14).toISOString(), now), '21:14');
  assert.equal(m.fmtMtime(new Date(2026, 11, 1, 9, 5).toISOString(), now), 'Dec 1');
  assert.equal(m.fmtMtime(new Date(2025, 11, 1, 9, 5).toISOString(), now), 'Dec 1, 2025');
  assert.equal(m.fmtMtime('', now), '');
  assert.equal(m.fmtMtime('0001-01-01T00:00:00Z', now), '');
  assert.equal(m.fmtMtime('garbage', now), '');
});

test('paths: join, parent, root, separator', () => {
  assert.equal(m.joinPath('D:\\NINA', 'M42'), 'D:\\NINA\\M42');
  assert.equal(m.joinPath('D:\\', 'x'), 'D:\\x');
  assert.equal(m.joinPath('/home/u', 'x'), '/home/u/x');
  assert.equal(m.joinPath('/', 'x'), '/x');
  assert.equal(m.parentPath('D:\\NINA\\M42'), 'D:\\NINA');
  assert.equal(m.parentPath('D:\\NINA'), 'D:\\');
  assert.equal(m.parentPath('D:\\'), '');
  assert.equal(m.parentPath('D:\\NINA\\'), 'D:\\');
  assert.equal(m.parentPath('/home/u'), '/home');
  assert.equal(m.parentPath('/home'), '/');
  assert.equal(m.parentPath('/'), '');
  assert.equal(m.parentPath('\\\\srv\\share\\a'), '\\\\srv\\share');
  assert.equal(m.isRoot('D:\\'), true);
  assert.equal(m.isRoot('D:'), true);
  assert.equal(m.isRoot('/'), true);
  assert.equal(m.isRoot('D:\\x'), false);
  assert.equal(m.baseName('D:\\NINA\\M42.fits'), 'M42.fits');
  assert.equal(m.baseName('/a/b/'), 'b');
});

test('validName rejects what Windows and the node refuse', () => {
  for (const ok of ['M42', 'a b', 'x.fits', 'f (1)']) assert.equal(m.validName(ok), null, ok);
  for (const bad of ['', '  ', '.', '..', 'a/b', 'a\\b', 'a:b', 'a*', 'a?', 'a"b', 'a<b', 'a|b', 'x.', 'x ', 'CON', 'nul.txt']) {
    assert.equal(typeof m.validName(bad), 'string', JSON.stringify(bad));
  }
});

const order = ['a', 'b', 'c', 'd', 'e'];

test('click selects one; ctrl toggles; shift extends from the anchor', () => {
  let s = { sel: new Set(), anchor: null };
  s = m.clickSelect(s, order, 'b', {});
  assert.deepEqual([...s.sel], ['b']);
  assert.equal(s.anchor, 'b');
  s = m.clickSelect(s, order, 'd', { ctrl: true });
  assert.deepEqual([...s.sel].sort(), ['b', 'd']);
  assert.equal(s.anchor, 'd');
  s = m.clickSelect(s, order, 'b', { ctrl: true });
  assert.deepEqual([...s.sel], ['d']);
  s = m.clickSelect(s, order, 'a', { shift: true });
  assert.deepEqual([...s.sel].sort(), ['a', 'b', 'c', 'd'], 'range anchor..a replaces the selection');
  assert.equal(s.anchor, 'd', 'anchor stays for the next shift-click');
  s = m.clickSelect(s, order, 'e', { shift: true });
  assert.deepEqual([...s.sel].sort(), ['d', 'e']);
});

test('ctrl+shift adds the range to what is selected', () => {
  let s = m.clickSelect({ sel: new Set(), anchor: null }, order, 'a', {});
  s = m.clickSelect(s, order, 'c', { ctrl: true });
  s = m.clickSelect(s, order, 'e', { ctrl: true, shift: true });
  assert.deepEqual([...s.sel].sort(), ['a', 'c', 'd', 'e']);
});

test('shift without anchor selects just the clicked row; unknown anchor too', () => {
  let s = m.clickSelect({ sel: new Set(), anchor: null }, order, 'c', { shift: true });
  assert.deepEqual([...s.sel], ['c']);
  s = m.clickSelect({ sel: new Set(['zz']), anchor: 'zz' }, order, 'c', { shift: true });
  assert.deepEqual([...s.sel], ['c']);
});

test('keepSelection drops names that are gone', () => {
  const s = m.keepSelection({ sel: new Set(['a', 'x']), anchor: 'x' }, order);
  assert.deepEqual([...s.sel], ['a']);
  assert.equal(s.anchor, null);
});

test('stepSelect moves the single selection and clamps', () => {
  let s = m.stepSelect({ sel: new Set(['b']), anchor: 'b' }, order, 1, false);
  assert.deepEqual([...s.sel], ['c']);
  s = m.stepSelect({ sel: new Set(), anchor: null }, order, 1, false);
  assert.deepEqual([...s.sel], ['a']);
  s = m.stepSelect({ sel: new Set(), anchor: null }, order, -1, false);
  assert.deepEqual([...s.sel], ['e']);
  s = m.stepSelect({ sel: new Set(['e']), anchor: 'e' }, order, 1, false);
  assert.deepEqual([...s.sel], ['e']);
  s = m.stepSelect({ sel: new Set(['b']), anchor: 'b' }, order, 2, true);
  assert.deepEqual([...s.sel].sort(), ['b', 'c', 'd'], 'shift extends from the anchor');
});

test('dragNames: dragging a selected row takes the selection, an unselected row only itself', () => {
  const s = { sel: new Set(['a', 'c']), anchor: 'a' };
  assert.deepEqual(m.dragNames(s, order, 'c'), ['a', 'c']);
  assert.deepEqual(m.dragNames(s, order, 'd'), ['d']);
});

test('pollDelay: 1 s while a job runs, 5 s otherwise, null while hidden', () => {
  assert.equal(m.pollDelay([{ state: 'running' }], false), 1000);
  assert.equal(m.pollDelay([{ state: 'done' }, { state: 'queued' }], false), 1000);
  assert.equal(m.pollDelay([{ state: 'done' }, { state: 'failed' }], false), 5000);
  assert.equal(m.pollDelay([], false), 5000);
  assert.equal(m.pollDelay([{ state: 'running' }], true), null);
});

test('jobView: progress, label, speed and state', () => {
  const j = { id: 'ab12', machine: 'work', state: 'running', spec: { kind: 'pull', pull: { source_machine: 'rig', source_path: 'D:\\NINA\\M42', dest_path: 'E:\\Astro' } },
    progress: { bytes_done: 50, bytes_total: 200, files_done: 1, files_total: 4 } };
  let v = m.jobView(j, 1_000_000);
  assert.equal(v.key, 'work/ab12');
  assert.equal(v.pct, 25);
  assert.equal(v.known, true);
  assert.equal(v.active, true);
  assert.equal(v.title, 'M42');
  assert.equal(v.route, 'rig \u2192 work');
  assert.match(v.detail, /1 of 4 files/);
  assert.equal(v.cls, '');
  v = m.jobView({ ...j, progress: undefined }, 0);
  assert.equal(v.known, false);
  assert.equal(v.pct, 0);
  v = m.jobView({ ...j, state: 'failed', error: 'disk full' }, 0);
  assert.equal(v.active, false);
  assert.equal(v.cls, 'err');
  assert.match(v.detail, /disk full/);
  v = m.jobView({ ...j, state: 'done', progress: { bytes_done: 200, bytes_total: 200, files_done: 4, files_total: 4 } }, 0);
  assert.equal(v.pct, 100);
  assert.match(v.detail, /^Done/);
  v = m.jobView({ ...j, state: 'cancelled' }, 0);
  assert.match(v.detail, /^Cancelled/);
  v = m.jobView({ ...j, state: 'queued', progress: undefined }, 0);
  assert.match(v.detail, /^Waiting/);
});

test('speedTracker: bytes per second between polls, forgets finished jobs', () => {
  const t = m.speedTracker();
  assert.equal(t.update('a', 0, 1000), null, 'first sample has no speed');
  assert.equal(t.update('a', 1000, 2000), 1000);
  assert.equal(t.update('a', 1000, 3000), 0);
  assert.equal(t.update('a', 500, 4000), null, 'counter went backwards (restarted job)');
  assert.equal(t.update('a', 2500, 5000), 2000);
  t.forget('a');
  assert.equal(t.update('a', 9, 6000), null);
});

test('queueRows: active first, then recent finished, capped', () => {
  const now = Date.parse('2026-12-04T12:00:00Z');
  const mk = (id, state, createdMin, finishedMin) => ({ id, machine: 'work', state, kind: 'pull', spec: { kind: 'pull', pull: { source_path: 'x', dest_path: 'y' } },
    created: new Date(now - createdMin * 60000).toISOString(), finished: finishedMin == null ? undefined : new Date(now - finishedMin * 60000).toISOString() });
  const js = [mk('old', 'done', 120, 100), mk('r1', 'running', 1), mk('d1', 'done', 5, 2), mk('f1', 'failed', 9, 8), mk('x', 'running', 3),
    { id: 'e', machine: 'work', state: 'running', spec: { kind: 'exec', exec: {} }, created: new Date(now).toISOString() }];
  const rows = m.queueRows(js, now, new Set(), 10, 10 * 60000);
  assert.deepEqual(rows.map((j) => j.id), ['r1', 'x', 'd1', 'f1'], 'running newest first, then finished newest first; exec and old jobs left out');
  assert.deepEqual(m.queueRows(js, now, new Set(['work/d1']), 10, 10 * 60000).map((j) => j.id), ['r1', 'x', 'f1']);
  assert.deepEqual(m.queueRows(js, now, new Set(), 1, 10 * 60000).map((j) => j.id), ['r1', 'x', 'd1'], 'the cap is for finished jobs');
});

test('queueRows never hides a running job, however many there are', () => {
  const now = Date.parse('2026-12-04T12:00:00Z');
  const js = [];
  for (let i = 0; i < 25; i++) {
    js.push({ id: 'r' + i, machine: 'work', state: i % 2 ? 'running' : 'queued', spec: { kind: 'pull', pull: {} }, created: new Date(now - i * 1000).toISOString() });
  }
  for (let i = 0; i < 15; i++) {
    js.push({ id: 'f' + i, machine: 'work', state: 'done', spec: { kind: 'pull', pull: {} }, created: new Date(now - 5000).toISOString(), finished: new Date(now - i * 1000).toISOString() });
  }
  const rows = m.queueRows(js, now, new Set(), 10, 600000);
  assert.equal(rows.filter((j) => j.state !== 'done').length, 25);
  assert.equal(rows.filter((j) => j.state === 'done').length, 10);
  assert.equal(rows.length, 35);
  assert.ok(rows.slice(0, 25).every((j) => j.state !== 'done'), 'active rows come first');
});

test('safeName neutralises bidi overrides and control characters, keeps the rest', () => {
  assert.equal(m.safeName('M42 \u00e9\u4e2d.fits'), 'M42 \u00e9\u4e2d.fits');
  assert.equal(m.safeName('photo\u202Egpj.exe'), 'photo\uFFFDgpj.exe');
  assert.equal(m.safeName('a\u2066b\u2069c\u200Fd\u061Ce'), 'a\uFFFDb\uFFFDc\uFFFDd\uFFFDe');
  assert.equal(m.safeName('x\ny\u0000z\u007f'), 'x\uFFFDy\uFFFDz\uFFFD');
});

test('jobView title is safe', () => {
  const v = m.jobView({ id: 'a', machine: 'w', state: 'running', spec: { kind: 'pull', pull: { source_path: 'D:\\x\\a\u202Eb' } } });
  assert.equal(v.title, 'a\uFFFDb');
});

test('copyErrText names both machines', () => {
  assert.equal(m.copyErrText({ code: 'timeout', message: 'x' }, 'rig', 'work'), 'rig or work is not responding.');
  assert.equal(m.copyErrText({ code: 'exists', message: 'Disk full.' }, 'rig', 'work'), 'Disk full. (rig \u2192 work)');
});
