import test from 'node:test';
import assert from 'node:assert/strict';
import { loadUI } from './load.mjs';

const { transferView, timeLeft } = await loadUI('common.js');

const job = (progress, extra = {}) => ({
  id: 'j1', machine: 'rog-flow-x13', state: 'running', progress,
  spec: { kind: 'pull', pull: { source_machine: 'desktop', source_path: 'E:\\WBPP\\master', dest_path: 'D:\\Bubble\\master', glob: 'masterFlat*', ...extra } },
});

test('transferView names the files a job copies, so jobs from one folder differ', () => {
  const v = transferView(job({ bytes_done: 0, bytes_total: 100 }), 0);
  assert.equal(v.title, 'desktop:E:\\WBPP\\master (masterFlat*) \u2192 rog-flow-x13:D:\\Bubble\\master');
  assert.equal(transferView(job({ bytes_done: 0, bytes_total: 100 }, { glob: '' }), 0).title,
    'desktop:E:\\WBPP\\master \u2192 rog-flow-x13:D:\\Bubble\\master');
});

test('transferView shows files, bytes, percent, speed and time left (last night\'s flats)', () => {
  const v = transferView(job({ bytes_done: 3_435_973_837, bytes_total: 8_408_710_656, files_done: 9, files_total: 27, rate_bps: 4_700_000 }), 0);
  assert.equal(v.detail, '9 of 27 files \u00b7 3.2 GB of 7.8 GB \u00b7 40% \u00b7 4.5 MB/s \u00b7 about 18 min left');
  assert.equal(v.pct, 40);
  assert.equal(v.done, 3_435_973_837);
});

test('transferView never steps back, and says 100% only when every byte is in', () => {
  const p = { bytes_done: 500, bytes_total: 1000, files_done: 1, files_total: 2 };
  assert.equal(transferView(job(p), 700).done, 700); // a retried part was re-counted by the node
  assert.equal(transferView(job(p), 700).pct, 70);
  assert.equal(transferView(job({ ...p, bytes_done: 999 }), 0).pct, 99);
  assert.equal(transferView(job({ ...p, bytes_done: 1000 }), 0).pct, 100);
  assert.equal(transferView(job(p), 5000).done, 1000); // never past the total
});

test('transferView before the job knows its size, and while queued', () => {
  const v = transferView(job(undefined), 0);
  assert.equal(v.pct, null);
  assert.equal(v.detail, 'Starting\u2026');
  const q = transferView({ ...job(undefined), state: 'queued' }, 0);
  assert.equal(q.detail, 'Waiting to start');
  assert.equal(q.pct, null);
  // A node before 0.3.5 reports no speed: no speed or time left, the rest as usual.
  assert.equal(transferView(job({ bytes_done: 512, bytes_total: 1024, files_done: 0, files_total: 1 }), 0).detail,
    '0 of 1 files \u00b7 512 B of 1.0 KB \u00b7 50%');
});

test('timeLeft rounds up to plain words', () => {
  assert.equal(timeLeft(20), 'under a minute left');
  assert.equal(timeLeft(61), 'about 2 min left');
  assert.equal(timeLeft(3599), 'about 60 min left');
  assert.equal(timeLeft(3600 + 25 * 60), 'about 1 h 25 min left');
});
