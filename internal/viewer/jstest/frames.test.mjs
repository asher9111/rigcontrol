// Run: node --test internal/viewer/jstest
import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const { FrameParser, tileType, paintTiles } = await loadUI('frames.js');

function msg(type, payload) {
  const b = new Uint8Array(5 + payload.length);
  b[0] = type.charCodeAt(0);
  new DataView(b.buffer).setUint32(1, payload.length);
  b.set(payload, 5);
  return b;
}
const json = (o) => new TextEncoder().encode(JSON.stringify(o));
function frame(seq, tiles) {
  const n = 6 + tiles.reduce((a, t) => a + 13 + t.data.length, 0);
  const b = new Uint8Array(n), v = new DataView(b.buffer);
  v.setUint32(0, seq); v.setUint16(4, tiles.length);
  let o = 6;
  for (const t of tiles) {
    v.setUint16(o, t.x); v.setUint16(o + 2, t.y); v.setUint16(o + 4, t.w); v.setUint16(o + 6, t.h);
    b[o + 8] = t.fmt; v.setUint32(o + 9, t.data.length); b.set(t.data, o + 13);
    o += 13 + t.data.length;
  }
  return msg('F', b);
}
const concat = (...a) => { const r = new Uint8Array(a.reduce((n, x) => n + x.length, 0)); let o = 0; for (const x of a) { r.set(x, o); o += x.length; } return r; };

const stream = concat(
  msg('H', json({ rect: { x: -1920, y: 0, w: 1920, h: 1080 }, monitor: 1 })),
  frame(7, [{ x: 64, y: 128, w: 64, h: 32, fmt: 1, data: new Uint8Array([1, 2, 3]) }, { x: 0, y: 0, w: 1, h: 1, fmt: 2, data: new Uint8Array([9]) }]),
  msg('K', new Uint8Array(0)),
  msg('E', json({ code: 'capture_failed', message: 'gone' })),
);

function check(msgs) {
  assert.deepEqual(msgs.map((m) => m.type), ['H', 'F', 'K', 'E']);
  assert.deepEqual(msgs[0].rect, { x: -1920, y: 0, w: 1920, h: 1080 });
  assert.equal(msgs[0].monitor, 1);
  assert.equal(msgs[1].seq, 7);
  assert.equal(msgs[1].tiles.length, 2);
  const [a, b] = msgs[1].tiles;
  assert.deepEqual([a.x, a.y, a.w, a.h, a.fmt, [...a.data]], [64, 128, 64, 32, 1, [1, 2, 3]]);
  assert.deepEqual([b.x, b.y, b.w, b.h, b.fmt, [...b.data]], [0, 0, 1, 1, 2, [9]]);
  assert.equal(msgs[3].code, 'capture_failed');
  assert.equal(msgs[3].message, 'gone');
}

test('whole stream in one chunk', () => {
  check(new FrameParser().push(stream));
});

test('any chunking gives the same messages', () => {
  for (const step of [1, 2, 5, 13, 64]) {
    const p = new FrameParser(), out = [];
    for (let i = 0; i < stream.length; i += step) out.push(...p.push(stream.subarray(i, i + step)));
    check(out);
  }
});

test('bad input throws', () => {
  assert.throws(() => new FrameParser().push(msg('Z', new Uint8Array(0))), /unknown message/);
  assert.throws(() => new FrameParser().push(msg('K', new Uint8Array(1))), /exceeds/);
  const big = new Uint8Array(5); big[0] = 0x48; new DataView(big.buffer).setUint32(1, 1 << 20);
  assert.throws(() => new FrameParser().push(big), /exceeds/);
  assert.throws(() => new FrameParser().push(frame(1, [{ x: 0, y: 0, w: 0, h: 1, fmt: 1, data: new Uint8Array(1) }])), /empty tile/);
  assert.throws(() => new FrameParser().push(frame(1, [{ x: 0, y: 0, w: 1, h: 1, fmt: 3, data: new Uint8Array(1) }])), /format/);
  const trunc = frame(1, [{ x: 0, y: 0, w: 1, h: 1, fmt: 1, data: new Uint8Array(4) }]);
  new DataView(trunc.buffer).setUint32(5 + 6 + 9, 99); // tile claims more bytes than the frame has
  assert.throws(() => new FrameParser().push(trunc), /truncated/);
});

test('tile types', () => {
  assert.equal(tileType(1), 'image/jpeg');
  assert.equal(tileType(2), 'image/png');
});

test('paintTiles draws decoded tiles, closes every bitmap and reports a failed decode', () => {
  const bm = (id) => ({ id, closed: false, close() { this.closed = true; } });
  const tiles = [{ x: 0, y: 0 }, { x: 256, y: 0 }, { x: 0, y: 256 }];
  const a = bm('a'), c = bm('c');
  const res = [{ status: 'fulfilled', value: a }, { status: 'rejected', reason: new Error('bad jpeg') }, { status: 'fulfilled', value: c }];
  const drawn = [];
  const draw = (b, x, y) => drawn.push([b.id, x, y]);
  assert.equal(paintTiles(res, tiles, true, draw), false, 'a failed tile means the picture is incomplete');
  assert.deepEqual(drawn, [['a', 0, 0], ['c', 0, 256]]);
  assert.ok(a.closed && c.closed);

  drawn.length = 0;
  const ok = [{ status: 'fulfilled', value: bm('x') }];
  assert.equal(paintTiles(ok, [{ x: 1, y: 2 }], true, draw), true);
  assert.deepEqual(drawn, [['x', 1, 2]]);

  // A stale frame is never drawn, and its failures do not matter.
  drawn.length = 0;
  const old = bm('o');
  assert.equal(paintTiles([{ status: 'fulfilled', value: old }, res[1]], tiles, false, draw), true);
  assert.deepEqual(drawn, []);
  assert.ok(old.closed);
});
