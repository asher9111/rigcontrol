// DOM append/replaceChildren/prepend do not flatten arrays: an array argument is
// drawn as "[object HTMLDivElement]" text. (That hid the "PCs on your network"
// list in 0.3.2.) This scans the UI sources for an array-making call passed to
// one of them without a spread.
import test from 'node:test';
import assert from 'node:assert/strict';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const uiDir = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'ui');

// topArgs returns the top-level arguments of the call whose '(' is at src[open].
function topArgs(src, open) {
  const args = [];
  let depth = 0, start = open + 1;
  for (let i = open; i < src.length; i++) {
    const c = src[i];
    if (c === "'" || c === '"' || c === '`') {
      for (i++; i < src.length && src[i] !== c; i++) if (src[i] === '\\') i++;
      continue;
    }
    if (c === '(' || c === '[' || c === '{') depth++;
    else if (c === ')' || c === ']' || c === '}') {
      depth--;
      if (depth === 0) { args.push(src.slice(start, i)); return args; }
    } else if (c === ',' && depth === 1) { args.push(src.slice(start, i)); start = i + 1; }
  }
  throw new Error('unbalanced call at ' + open);
}

// arrayCall: the argument's outermost expression ends in a call that returns an array.
const arrayCall = /\.(map|filter|flatMap|slice|concat)\(/;

export function unspreadArrays(src) {
  const bad = [];
  for (const m of src.matchAll(/\.(replaceChildren|append|prepend)\(/g)) {
    const open = m.index + m[0].length - 1;
    for (const a of topArgs(src, open)) {
      const t = a.replace(/^(\s*\/\/[^\n]*\n)*/, '').trim(); // drop leading line comments
      if (!t || t.startsWith('...')) continue;
      // Only the part outside nested calls/literals counts: el('x', {}, list.map(...))
      // is fine because el flattens.
      let depth = 0, outer = '';
      for (let i = 0; i < t.length; i++) {
        const c = t[i];
        if (c === "'" || c === '"' || c === '`') {
          for (i++; i < t.length && t[i] !== c; i++) if (t[i] === '\\') i++;
          continue;
        }
        if (depth === 0) outer += c;
        if (c === '(' || c === '[' || c === '{') depth++;
        else if (c === ')' || c === ']' || c === '}') depth--;
      }
      if (arrayCall.test(outer)) bad.push(src.slice(0, m.index).split('\n').length + ': ' + t.split('\n')[0]);
    }
  }
  return bad;
}

test('the checker catches an unspread array and accepts a spread one', () => {
  assert.equal(unspreadArrays("box.replaceChildren(head, xs.map((x) => el('b', {}, x)));").length, 1);
  assert.equal(unspreadArrays("box.replaceChildren(head, ...xs.map((x) => el('b', {}, x)));").length, 0);
  assert.equal(unspreadArrays("box.append(el('div', {}, xs.map((x) => x + ')')));").length, 0);
  assert.equal(unspreadArrays('box.prepend(xs.filter(Boolean));').length, 1);
  assert.equal(unspreadArrays('box.append(a,\n  // note\n  ...xs.map((x) => x));').length, 0);
  assert.equal(unspreadArrays('box.append(a,\n  // note\n  xs.map((x) => x));').length, 1);
});

test('no UI file passes an array to replaceChildren/append/prepend', () => {
  for (const f of fs.readdirSync(uiDir).filter((n) => n.endsWith('.js'))) {
    assert.deepEqual(unspreadArrays(fs.readFileSync(path.join(uiDir, f), 'utf8')), [], f);
  }
});
