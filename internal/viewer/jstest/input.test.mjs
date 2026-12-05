// Run: node --test internal/viewer/jstest
import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const { normXY, WheelAccumulator, buttonName, buttonChanges } = await loadUI('input.js');

test('normalised coordinates from the displayed box', () => {
  const r = { left: 100, top: 50, width: 800, height: 450 };
  assert.deepEqual(normXY(100, 50, r), { nx: 0, ny: 0 });
  assert.deepEqual(normXY(900, 500, r), { nx: 1, ny: 1 });
  assert.deepEqual(normXY(500, 275, r), { nx: 0.5, ny: 0.5 });
  assert.deepEqual(normXY(0, 1000, r), { nx: 0, ny: 1 }); // clamped (pointer capture lets it leave)
  assert.deepEqual(normXY(5, 5, { left: 0, top: 0, width: 0, height: 0 }), { nx: 0, ny: 0 });
});

test('wheel: one notch per mouse-wheel event, small deltas accumulate', () => {
  const w = new WheelAccumulator();
  assert.equal(w.add(100, 0), -1); // down → negative (up is +)
  assert.equal(w.add(-100, 0), 1);
  assert.equal(w.add(240, 0), -1); // one notch per event
  assert.equal(w.add(3, 1), -1);   // line mode: 3 lines is a notch
  for (let i = 0; i < 9; i++) assert.equal(w.add(-10, 0), 0);
  assert.equal(w.add(-10, 0), 1);  // 100 px of trackpad
  assert.equal(w.add(-30, 0), 0);
  assert.equal(w.add(60, 0), 0);   // direction change drops the partial sum
  assert.equal(w.add(40, 0), 1 * -1);
  assert.equal(w.add(0, 0), 0);
});

test('buttons', () => {
  assert.equal(buttonName(0), 'left');
  assert.equal(buttonName(1), 'middle');
  assert.equal(buttonName(2), 'right');
  assert.equal(buttonName(3), null);
  assert.deepEqual(buttonChanges(0, 1), [{ button: 'left', down: true }]);
  assert.deepEqual(buttonChanges(1, 3), [{ button: 'right', down: true }]);
  assert.deepEqual(buttonChanges(7, 4), [{ button: 'left', down: false }, { button: 'right', down: false }]);
  assert.deepEqual(buttonChanges(0, 8), []); // back button is not forwarded
});
