import {build} from 'esbuild';
import fs from 'node:fs';
import path from 'node:path';
import {fileURLToPath} from 'node:url';

const extension = fileURLToPath(new URL('..', import.meta.url));
const root = path.resolve(extension, '../..');
fs.mkdirSync(path.join(root, 'artifacts'), {recursive: true});
fs.rmSync(path.join(extension, 'dist'), {recursive: true, force: true});
fs.rmSync(path.join(extension, 'server'), {recursive: true, force: true});

const ui = await build({
  metafile: true,
  entryPoints: [path.join(extension, 'src/extension.ts')],
  outfile: path.join(extension, 'dist/extension.cjs'),
  bundle: true,
  minify: true,
  platform: 'node',
  format: 'cjs',
  mainFields: ['module', 'main'],
  target: 'node20',
  external: ['vscode'],
  sourcemap: true,
});

const packages = new Map();
for (const input of Object.keys(ui.metafile.inputs)) {
  if (!input.includes('node_modules')) continue;
  let dir = path.dirname(path.resolve(input));
  while (dir !== path.dirname(dir)) {
    const manifest = path.join(dir, 'package.json');
    if (fs.existsSync(manifest)) {
      const pkg = JSON.parse(fs.readFileSync(manifest, 'utf8'));
      if (pkg.name && pkg.version && !packages.has(`${pkg.name}@${pkg.version}`)) {
        const license = fs.readdirSync(dir).find((n) => /^licen[cs]e(?:\.|$)/i.test(n));
        packages.set(
          `${pkg.name}@${pkg.version}`,
          `## ${pkg.name}@${pkg.version}\n${pkg.license ?? ''}\n\n${license ? fs.readFileSync(path.join(dir, license), 'utf8') : 'See package repository for license terms.'}`
        );
      }
      if (pkg.name && pkg.version) break;
    }
    dir = path.dirname(dir);
  }
}
fs.writeFileSync(
  path.join(extension, 'THIRD_PARTY_NOTICES.md'),
  '# Bundled dependencies\n\n' + [...packages.values()].join('\n\n')
);
console.log('Bundled Kith editor extension (native Go CLI backend).');
