import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const { formatCode, splitLines, nearbyLabel, joinResult, reconcileQueue, decideError, requestView, joinedAlready } = await loadUI('pairing.js');

test('formatCode groups six digits', () => {
  assert.equal(formatCode('482913'), '482 913');
  assert.equal(formatCode('482 913'), '482 913');
  assert.equal(formatCode(''), '');
  assert.equal(formatCode(undefined), '');
  assert.equal(formatCode('12345'), '12345');
});

test('splitLines keeps the unfinished tail and skips junk', () => {
  let r = splitLines('{"code":"1"}\n{"outc');
  assert.deepEqual(r.events, [{ code: '1' }]);
  assert.equal(r.rest, '{"outc');
  r = splitLines(r.rest + 'ome":"allowed"}\nnot json\n\n');
  assert.deepEqual(r.events, [{ outcome: 'allowed' }]);
  assert.equal(r.rest, '');
  assert.deepEqual(splitLines('').events, []);
});

test('nearbyLabel names the group by its main PC', () => {
  assert.equal(nearbyLabel({ name: 'desk', group: '' }), '');
  assert.equal(nearbyLabel({ name: 'lap', group: 'g', main: 'desk' }), 'group of desk');
  assert.equal(nearbyLabel({ name: 'desk', group: 'g', main: 'desk', ca_holder: true }), 'main PC of its group');
  assert.equal(nearbyLabel({ name: 'lap', group: 'g' }), 'in another group');
});

test('joinResult covers every outcome', () => {
  assert.equal(joinResult({ outcome: 'allowed' }, 'desk').kind, 'done');
  assert.equal(joinResult({ outcome: 'allowed' }, 'desk').text, 'Done \u2014 this PC is now in your group.');
  assert.equal(joinResult({ outcome: 'denied' }, 'desk').text, 'desk said no.');
  assert.equal(joinResult({ outcome: 'expired' }, 'desk').text, 'No answer from desk within 10 minutes.');
  assert.equal(joinResult({ outcome: 'replaced' }, 'desk').kind, 'close');
  assert.equal(joinResult({ outcome: 'error', error: { message: 'boom' } }, 'desk').text, 'boom');
  assert.equal(joinResult({ outcome: 'denied', host: 'x' }, '').text, 'x said no.');
});

const R = (id, expires) => ({ id, name: id, expires });

test('reconcileQueue adds new requests last and drops gone ones', () => {
  let q = reconcileQueue([], [R('a', '2026-01-01T00:02:00Z')], new Set());
  assert.deepEqual(q.map((r) => r.id), ['a']);
  q = reconcileQueue(q, [R('a', '2026-01-01T00:02:00Z'), R('b', '2026-01-01T00:03:00Z')], new Set());
  assert.deepEqual(q.map((r) => r.id), ['a', 'b']);
  q = reconcileQueue(q, [R('b', '2026-01-01T00:03:00Z'), R('c', '2026-01-01T00:04:00Z')], new Set());
  assert.deepEqual(q.map((r) => r.id), ['b', 'c']);
  assert.deepEqual(reconcileQueue(q, [], new Set()), []);
});

test('reconcileQueue does not bring back handled requests', () => {
  const q = reconcileQueue([], [R('a', '1'), R('b', '2')], new Set(['a']));
  assert.deepEqual(q.map((r) => r.id), ['b']);
});

test('reconcileQueue keeps the order of the waiting ones when several arrive at once', () => {
  const q = reconcileQueue([], [R('late', '2026-01-01T00:09:00Z'), R('early', '2026-01-01T00:05:00Z')], new Set());
  assert.deepEqual(q.map((r) => r.id), ['early', 'late']);
});

test('declined closes with a plain note', () => {
  assert.equal(joinResult({ outcome: 'declined' }, 'desk').kind, 'no');
});

test('requestView', () => {
  assert.equal(requestView({ id: 'a', state: 'waiting' }, new Set()), 'ask');
  assert.equal(requestView({ id: 'a' }, new Set()), 'ask');
  assert.equal(requestView({ id: 'a', state: 'approved' }, new Set()), 'waiting');
  assert.equal(requestView({ id: 'a', state: 'waiting' }, new Set(['a'])), 'waiting');
});

test('joinedAlready', () => {
  assert.equal(joinedAlready('lap', [{ name: 'desk' }, { name: 'lap' }]), true);
  assert.equal(joinedAlready('lap', []), false);
});

test('decideError', () => {
  assert.equal(decideError({ code: 'not_ca_holder', data: { ca_holder: 'desk' } }), 'Approve this on desk, which manages your group.');
  assert.match(decideError({ code: 'not_ca_holder' }), /PC that manages your group/);
  assert.match(decideError({ status: 404, message: 'x' }), /gone/);
  assert.equal(decideError({ message: 'boom' }), 'boom');
});

test('joinResult shows stream errors, shutting_down plainly', () => {
  const e = joinResult({ outcome: 'error', error: { code: 'shutting_down', message: 'x' } }, 'desk');
  assert.equal(e.kind, 'error');
  assert.match(e.text, /^RigControl on desk is restarting .* try again in a minute\.$/);
  assert.equal(joinResult({ outcome: 'error', error: { code: 'unreachable', message: 'desk is unreachable' } }, 'desk').text, 'desk is unreachable');
  assert.equal(joinResult({ outcome: 'error' }, 'desk').text, 'Joining failed.');
});
