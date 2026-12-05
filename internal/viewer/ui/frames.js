// Parser for the live frame stream (application/x-rc-frames). Messages are
// [type u8][len u32 BE][payload]: 'H' JSON {rect:{x,y,w,h},monitor}, 'F' a frame
// (u32 seq, u16 n, n × (u16 x,y,w,h; u8 fmt 1=JPEG 2=PNG; u32 len; bytes)),
// 'K' keepalive (empty), 'E' JSON {code,message} (the stream then ends).
// Dependency-free so node tests can load it.

const MAX_PAYLOAD = 64 << 20;
const MAX_SMALL = 64 << 10;
const LIMITS = { 0x48: MAX_SMALL, 0x46: MAX_PAYLOAD, 0x4b: 0, 0x45: MAX_SMALL }; // H F K E

export function tileType(fmt) {
  return fmt === 2 ? 'image/png' : 'image/jpeg';
}

// paintTiles draws a frame's decoded tiles (res: Promise.allSettled results,
// in tile order) when the frame is fresh, and closes every bitmap. It returns
// false when a fresh frame had a tile that failed to decode: that region of
// the picture is now stale, and only a new stream (which starts with a whole
// image) fixes it.
export function paintTiles(res, tiles, fresh, draw) {
  let complete = true;
  res.forEach((r, i) => {
    if (r.status !== 'fulfilled') { complete = !fresh && complete; return; }
    if (fresh) draw(r.value, tiles[i].x, tiles[i].y);
    r.value.close();
  });
  return complete;
}

export class FrameParser {
  constructor() {
    this.hdr = new Uint8Array(5);
    this.hn = 0;         // header bytes collected
    this.type = 0;
    this.body = null;    // payload being filled
    this.filled = 0;
    this.dec = new TextDecoder();
  }

  // push feeds a chunk and returns the messages it completed (possibly none).
  // Bad input throws; the parser is then unusable (drop the stream).
  push(chunk) {
    const out = [];
    let p = 0;
    while (p < chunk.length) {
      if (this.body === null) {
        const k = Math.min(5 - this.hn, chunk.length - p);
        this.hdr.set(chunk.subarray(p, p + k), this.hn);
        this.hn += k; p += k;
        if (this.hn < 5) break;
        this.hn = 0;
        this.type = this.hdr[0];
        const len = new DataView(this.hdr.buffer).getUint32(1);
        const limit = LIMITS[this.type];
        if (limit === undefined) throw new Error('frames: unknown message type ' + this.type);
        if (len > limit) throw new Error('frames: payload of ' + len + ' bytes exceeds the limit for ' + String.fromCharCode(this.type));
        this.body = new Uint8Array(len);
        this.filled = 0;
      }
      // (A zero-length payload completes right after its header.)
      const k = Math.min(this.body.length - this.filled, chunk.length - p);
      this.body.set(chunk.subarray(p, p + k), this.filled);
      this.filled += k; p += k;
      if (this.filled === this.body.length) {
        const body = this.body;
        this.body = null;
        out.push(this.decode(this.type, body));
      }
    }
    return out;
  }

  decode(type, b) {
    switch (type) {
      case 0x48: { // H
        const h = JSON.parse(this.dec.decode(b));
        const r = h && h.rect;
        if (!r || !(r.w > 0) || !(r.h > 0)) throw new Error('frames: bad header');
        return { type: 'H', rect: { x: r.x | 0, y: r.y | 0, w: r.w | 0, h: r.h | 0 }, monitor: h.monitor | 0 };
      }
      case 0x46: return parseFrame(b);
      case 0x4b: return { type: 'K' };
      default: { // E
        const e = JSON.parse(this.dec.decode(b));
        return { type: 'E', code: String(e.code || ''), message: String(e.message || '') };
      }
    }
  }
}

function parseFrame(b) {
  if (b.length < 6) throw new Error('frames: short frame');
  const v = new DataView(b.buffer, b.byteOffset, b.byteLength);
  const seq = v.getUint32(0), n = v.getUint16(4);
  const tiles = [];
  let o = 6;
  for (let i = 0; i < n; i++) {
    if (b.length - o < 13) throw new Error('frames: truncated tile header');
    const t = { x: v.getUint16(o), y: v.getUint16(o + 2), w: v.getUint16(o + 4), h: v.getUint16(o + 6), fmt: b[o + 8] };
    const len = v.getUint32(o + 9);
    o += 13;
    if (t.w === 0 || t.h === 0) throw new Error('frames: empty tile');
    if (t.fmt !== 1 && t.fmt !== 2) throw new Error('frames: unknown tile format ' + t.fmt);
    if (len > b.length - o) throw new Error('frames: truncated tile data');
    t.data = b.subarray(o, o + len);
    o += len;
    tiles.push(t);
  }
  if (o !== b.length) throw new Error('frames: trailing bytes in frame');
  return { type: 'F', seq, tiles };
}
