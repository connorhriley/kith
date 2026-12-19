import fs from 'node:fs';
import path from 'node:path';
import { pathToFileURL } from 'node:url';

const resultFile = process.env.KITH_TEMP_RESULT;
if (!resultFile) throw new Error('KITH_TEMP_RESULT is required');
const mod = await import(pathToFileURL(path.resolve('dist/index.js')).href);
const dir = mod.createOwnedTempDir('kith-observe-');
fs.writeFileSync(resultFile, dir);
if (process.env.KITH_TEMP_MODE === 'exit') process.exit(1);
if (process.env.KITH_TEMP_MODE === 'throw') throw new Error('boom');
setInterval(() => {}, 1_000);
