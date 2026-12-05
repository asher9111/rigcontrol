// Run: node --test internal/viewer/jstest
import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const { scanFor, chordFor, KEY_CODES } = await loadUI('keys.js');

test('main block, modifiers and extended keys', () => {
  const want = {
    Escape: [0x01, false], Digit1: [0x02, false], Digit0: [0x0B, false], KeyQ: [0x10, false], KeyA: [0x1E, false], KeyZ: [0x2C, false],
    KeyM: [0x32, false], Enter: [0x1C, false], Space: [0x39, false], Backspace: [0x0E, false], Tab: [0x0F, false],
    ShiftLeft: [0x2A, false], ShiftRight: [0x36, false], ControlLeft: [0x1D, false], ControlRight: [0x1D, true],
    AltLeft: [0x38, false], AltRight: [0x38, true], MetaLeft: [0x5B, true], MetaRight: [0x5C, true], ContextMenu: [0x5D, true],
    CapsLock: [0x3A, false], F1: [0x3B, false], F10: [0x44, false], F11: [0x57, false], F12: [0x58, false], F13: [0x64, false], F24: [0x76, false],
    ArrowUp: [0x48, true], ArrowDown: [0x50, true], ArrowLeft: [0x4B, true], ArrowRight: [0x4D, true],
    Insert: [0x52, true], Delete: [0x53, true], Home: [0x47, true], End: [0x4F, true], PageUp: [0x49, true], PageDown: [0x51, true],
    PrintScreen: [0x37, true], ScrollLock: [0x46, false], NumLock: [0x45, false],
    Numpad0: [0x52, false], Numpad7: [0x47, false], NumpadDecimal: [0x53, false], NumpadEnter: [0x1C, true], NumpadDivide: [0x35, true],
    NumpadMultiply: [0x37, false], NumpadSubtract: [0x4A, false], NumpadAdd: [0x4E, false],
    Backquote: [0x29, false], Minus: [0x0C, false], Equal: [0x0D, false], BracketLeft: [0x1A, false], BracketRight: [0x1B, false],
    Backslash: [0x2B, false], Semicolon: [0x27, false], Quote: [0x28, false], Comma: [0x33, false], Period: [0x34, false], Slash: [0x35, false],
    IntlBackslash: [0x56, false],
  };
  for (const [code, sc] of Object.entries(want)) assert.deepEqual(scanFor(code), sc, code);
});

test('full 104-key coverage', () => {
  const letters = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ'.split('').map((c) => 'Key' + c);
  const digits = [...Array(10).keys()].map((d) => 'Digit' + d);
  const fkeys = [...Array(24).keys()].map((i) => 'F' + (i + 1));
  const numpad = [...Array(10).keys()].map((d) => 'Numpad' + d);
  for (const c of [...letters, ...digits, ...fkeys, ...numpad]) assert.ok(scanFor(c), c);
  assert.ok(KEY_CODES.length + 1 >= 104 + 12); // + Pause, which is a chord
  // every scan code/extended pair is used by one code only (MetaLeft/OSLeft aliases aside)
  const seen = new Map();
  for (const c of KEY_CODES) {
    if (c.startsWith('OS')) continue;
    const k = scanFor(c).join();
    assert.ok(!seen.has(k), c + ' duplicates ' + seen.get(k));
    seen.set(k, c);
  }
});

test('unknown codes', () => {
  assert.equal(scanFor('Unidentified'), null);
  assert.equal(scanFor(''), null);
  assert.equal(scanFor('constructor'), null);
});

test('Pause is the chord real hardware sends (Ctrl + NumLock scan), not a plain key', () => {
  assert.equal(scanFor('Pause'), null); // scan 0x45 alone is NumLock
  assert.deepEqual(chordFor('Pause'), [[0x1D, false], [0x45, false]]);
  assert.equal(chordFor('KeyA'), null);
  assert.equal(chordFor('constructor'), null);
});
