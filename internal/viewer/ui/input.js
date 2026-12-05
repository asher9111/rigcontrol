// Pure helpers for the session window's mouse input (dependency-free so node
// tests can load them).

const clamp01 = (v) => (v > 0 ? (v < 1 ? v : 1) : 0);

// normXY gives the pointer position normalised to the canvas's displayed box
// (its bounding client rect), so it is right at any CSS zoom, scroll or DPI.
export function normXY(clientX, clientY, rect) {
  return {
    nx: rect.width > 0 ? clamp01((clientX - rect.left) / rect.width) : 0,
    ny: rect.height > 0 ? clamp01((clientY - rect.top) / rect.height) : 0,
  };
}

const NOTCH_PX = 100;

// WheelAccumulator turns wheel events into notches (+ = up, as the rig wants):
// a mouse wheel's event (≥ 100 px) is one notch; small trackpad deltas add up
// to ±1 notch per 100 px.
export class WheelAccumulator {
  constructor() { this.acc = 0; }

  add(deltaY, deltaMode) {
    const px = deltaMode === 1 ? deltaY * NOTCH_PX / 3 : deltaMode === 2 ? deltaY * NOTCH_PX * 3 : deltaY;
    if (!px) return 0;
    if (Math.abs(px) >= NOTCH_PX) { this.acc = 0; return -Math.sign(px); }
    if (Math.sign(px) !== Math.sign(this.acc)) this.acc = 0;
    this.acc += px;
    if (Math.abs(this.acc) < NOTCH_PX) return 0;
    const n = -Math.sign(this.acc);
    this.acc = 0;
    return n;
  }
}

const BY_BUTTON = ['left', 'middle', 'right'];

// buttonName maps MouseEvent.button to the rig's name (others: null).
export function buttonName(button) {
  return BY_BUTTON[button] || null;
}

const BITS = [[1, 'left'], [2, 'right'], [4, 'middle']];

// buttonChanges compares two MouseEvent.buttons masks: what went down or up.
// Pointer events report a second button pressed during a drag as a
// pointermove, so the mask is the reliable source.
export function buttonChanges(prev, next) {
  const out = [];
  for (const [bit, button] of BITS) {
    if ((prev & bit) !== (next & bit)) out.push({ button, down: (next & bit) !== 0 });
  }
  return out;
}
