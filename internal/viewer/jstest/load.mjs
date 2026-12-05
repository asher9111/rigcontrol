// loadUI imports a dependency-free ES module from ../ui. The .js files there are
// served to the browser as modules, but node would treat them as CommonJS, so the
// file is copied to a temporary .mjs first.
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { pathToFileURL, fileURLToPath } from 'node:url';

export async function loadUI(name) {
  const src = path.join(path.dirname(fileURLToPath(import.meta.url)), '..', 'ui', name);
  const tmp = path.join(fs.mkdtempSync(path.join(os.tmpdir(), 'rcv-')), name.replace(/\.js$/, '.mjs'));
  fs.writeFileSync(tmp, fs.readFileSync(src));
  return import(pathToFileURL(tmp).href);
}
