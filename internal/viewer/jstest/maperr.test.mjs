// Run: node --test internal/viewer/jstest   (pure check of common.js mapErr; no DOM needed)
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL, fileURLToPath } from 'node:url';

const src = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'ui', 'common.js');
const tmp = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'rcv-')), 'common.mjs');
fs.writeFileSync(tmp, fs.readFileSync(src));
const { mapErr } = await import(pathToFileURL(tmp).href);

const idle = () => new AbortController().signal;
const fired = () => { const c = new AbortController(); c.abort(); return c.signal; };

test('timeout DOMException maps to timeout', () => {
  assert.equal(mapErr(new DOMException('x', 'TimeoutError'), fired(), idle()).code, 'timeout');
  assert.equal(mapErr(new DOMException('x', 'TimeoutError'), idle(), undefined).code, 'timeout');
});
test('abort DOMException maps to aborted', () => {
  assert.equal(mapErr(new DOMException('x', 'AbortError'), idle(), fired()).code, 'aborted');
  assert.equal(mapErr(new DOMException('x', 'AbortError'), idle(), undefined).code, 'aborted');
});
test('own errors pass through', () => {
  const own = Object.assign(new Error('bad'), { code: 'http_502', status: 502 });
  assert.equal(mapErr(own, idle(), idle()), own);
});
test('anything else is a network error', () => {
  assert.equal(mapErr(new TypeError('failed'), idle(), idle()).code, 'network');
});
