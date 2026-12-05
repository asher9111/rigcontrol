import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const { formatCode, splitLines, nearbyLabel, joinResult, reconcileQueue, decideError, requestView, joinedAlready, nearbyDetail, nearbyView, pausedNote, newRequestIDs, endMessage, confirmQuestion } = await loadUI('pairing.js');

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
  // A PC's own claim to hold the key does not count; only the verified `main` does.
  assert.equal(nearbyLabel({ name: 'desk', group: 'g', main: 'desk', ca_holder: true }), 'in another group');
  assert.equal(nearbyLabel({ name: 'lap', group: 'g', ca_holder: true }), 'in another group');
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

test('nearbyDetail shows group, address and the start of the key', () => {
  assert.equal(nearbyDetail({ name: 'desk', addr: '192.168.0.5:47800', fingerprint: 'abcdef0123456789', group: '' }), '192.168.0.5 · key abcdef01');
  assert.match(nearbyDetail({ name: 'lap', addr: '10.0.0.2:1', fingerprint: 'ff00ff00ff', group: 'g', main: 'desk' }), /^group of desk · 10\.0\.0\.2 · key ff00ff00$/);
});

test('nearbyView: Join buttons only on a PC in no group', () => {
  const near = [{ name: 'a', group: '' }, { name: 'b', group: 'g' }];
  const free = nearbyView(near, false);
  assert.equal(free.joins.length, 2);
  assert.equal(free.notes.length, 0);
  const member = nearbyView(near, true);
  assert.equal(member.joins.length, 0);
  assert.equal(member.notes.length, 1);
  assert.match(member.notes[0], /^New PC found: a .* open the viewer on a and click Join$/);
});

test('pausedNote only while the pause lasts', () => {
  const now = Date.parse('2026-12-05T10:00:00Z');
  const until = '2026-12-05T10:05:00Z';
  const d = new Date(until);
  const hm = String(d.getHours()).padStart(2, '0') + ':' + String(d.getMinutes()).padStart(2, '0');
  assert.match(pausedNote(until, now), new RegExp('^Join requests are paused until ' + hm + ' .* dropping them\.$'));
  assert.equal(pausedNote(until, Date.parse('2026-12-05T10:06:00Z')), '');
  assert.equal(pausedNote('', now), '');
  assert.equal(pausedNote('nonsense', now), '');
});

test('newRequestIDs reports each id once', () => {
  const known = new Set();
  assert.deepEqual(newRequestIDs(known, [{ id: 'a' }, { id: 'b' }]), ['a', 'b']);
  assert.deepEqual(newRequestIDs(known, [{ id: 'a' }, { id: 'c' }]), ['c']);
  assert.deepEqual(newRequestIDs(known, []), []);
});

test('endMessage tells what happened to the request', () => {
  const now = Date.parse('2026-12-05T10:00:00Z');
  const base = { name: 'lap', expires: '2026-12-05T10:08:00Z' };
  assert.deepEqual(endMessage({ ...base, state: 'approved' }, [{ name: 'lap' }], now), { kind: 'ok', text: 'lap joined', autoClose: 5000 });
  assert.equal(endMessage({ ...base, state: 'approved' }, [], now).text, 'lap said no');
  assert.equal(endMessage({ ...base, state: 'waiting' }, [], now).text, 'lap cancelled');
  assert.equal(endMessage({ ...base, expires: '2026-12-05T09:59:00Z', state: 'waiting' }, [], now).text, 'Request expired');
});

test('confirmQuestion', () => {
  assert.equal(confirmQuestion('desk', '482913'), 'Did you click Allow on desk for code 482 913?');
});

test('joinResult: a joiner that began managing its own group, and already_in_group', () => {
  assert.equal(joinResult({ outcome: 'error', error: { code: 'now_ca_holder', message: 'x' } }, 'desk').text, "This PC now manages its own group, so it can't join another one.");
  assert.equal(joinResult({ outcome: 'error', error: { code: 'exists', message: 'name taken' } }, 'desk').text, 'name taken');
  assert.equal(joinResult({ outcome: 'error', error: { code: 'already_in_group', message: 'x' } }, 'desk').text, 'This PC is already in a group.');
});

const { searchHelp, LOOKING_ROUNDS } = await loadUI('pairing.js');

test('searchHelp says "Looking" before it has looked for long', () => {
  const self = { version: '0.3.4', addrs: ['192.168.0.10:47800'], firewall_ok: true };
  for (let r = 0; r < LOOKING_ROUNDS; r++) {
    const h = searchHelp(r, self);
    assert.match(h.title, /^Looking for your other RigControl PCs/);
    assert.deepEqual(h.tips, []);
  }
  assert.match(searchHelp(LOOKING_ROUNDS, self).title, /^No other RigControl PCs found yet/);
});

test('searchHelp lists what to check, with this PC\'s address and version', () => {
  const h = searchHelp(LOOKING_ROUNDS, { version: '0.3.4', addrs: ['[fe80::1]:47800', '192.168.0.10:47800'], firewall_ok: true });
  assert.equal(h.title, 'No other RigControl PCs found yet \u2014 still looking.');
  const all = h.tips.join('\n');
  assert.match(all, /switched on, with RigControl installed/);
  assert.match(all, /this one has 0\.3\.4/);
  assert.match(all, /This PC\u2019s address is 192\.168\.0\.10;/); // the IPv4 one, without the port
  assert.match(all, /Guest Wi-Fi/);
  assert.match(all, /ESET, Kaspersky, Norton/);
  assert.doesNotMatch(all, /Windows Firewall/);
});

test('searchHelp puts a missing firewall rule first', () => {
  const h = searchHelp(LOOKING_ROUNDS, { version: '0.3.4', addrs: ['192.168.0.10:47800'], firewall_ok: false });
  assert.equal(h.tips[0], 'Windows Firewall isn\u2019t open for RigControl on this PC. Run the RigControl setup again to fix it.');
});

test('searchHelp says when this PC has no network at all', () => {
  const h = searchHelp(LOOKING_ROUNDS, { version: '0.3.4', addrs: [], firewall_ok: true });
  assert.equal(h.title, 'This PC isn\u2019t connected to a network.');
  assert.equal(h.tips.length, 1);
  assert.match(h.tips[0], /home Wi-Fi or router/);
});

test('searchHelp without /api/self claims nothing it does not know', () => {
  const h = searchHelp(LOOKING_ROUNDS, null);
  assert.equal(h.title, 'No other RigControl PCs found yet \u2014 still looking.');
  const all = h.tips.join('\n');
  assert.doesNotMatch(all, /address is|this one has|Windows Firewall/);
  assert.match(all, /same router/);
});
