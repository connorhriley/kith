import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const root = fileURLToPath(new URL('..', import.meta.url));
const printNotes = process.argv.includes('--print-notes');
const schemaUrl = 'https://static.modelcontextprotocol.io/schemas/2025-12-11/server.schema.json';
const fail = (message) => {
  console.error(message);
  process.exit(1);
};
const readJson = (relativePath) => JSON.parse(fs.readFileSync(path.join(root, relativePath), 'utf8'));

const manifest = readJson('package.json');
const editorManifest = readJson('extensions/editor/package.json');
const pluginManifest = readJson('plugins/kith/.claude-plugin/plugin.json');
const marketplaceManifest = readJson('.claude-plugin/marketplace.json');
const geminiManifest = readJson('gemini-extension.json');
const cursorManifest = readJson('.cursor-plugin/plugin.json');
const listing = readJson('server.json');
const versionGo = fs.readFileSync(path.join(root, 'internal/version/version.go'), 'utf8');
const goMatch = versionGo.match(/Version\s*=\s*"([^"]+)"/);
if (!goMatch) fail('internal/version/version.go must declare Version = "X.Y.Z".');
const homebrewFormula = fs.readFileSync(path.join(root, 'packaging/homebrew/kith.rb'), 'utf8');
const formulaVersionMatch = homebrewFormula.match(/^\s*version\s+"([^"]+)"/m);
if (!formulaVersionMatch) fail('packaging/homebrew/kith.rb must declare version "X.Y.Z".');

const version = manifest.version;
if (!/^\d+\.\d+\.\d+$/.test(version)) {
  fail(`package.json version must be a plain X.Y.Z release, got ${version}.`);
}
if (goMatch[1] !== version) {
  fail(`internal/version/version.go Version is ${goMatch[1]}, package.json is ${version}.`);
}
if (editorManifest.version !== version) {
  fail(`extensions/editor/package.json version is ${editorManifest.version}, package.json is ${version}.`);
}
if (pluginManifest.version !== version) {
  fail(`plugins/kith/.claude-plugin/plugin.json version is ${pluginManifest.version}, package.json is ${version}.`);
}
if (marketplaceManifest.plugins?.[0]?.version !== version) {
  fail(`.claude-plugin/marketplace.json plugins[0].version is ${marketplaceManifest.plugins?.[0]?.version}, package.json is ${version}.`);
}
if (geminiManifest.version !== version) {
  fail(`gemini-extension.json version is ${geminiManifest.version}, package.json is ${version}.`);
}
if (cursorManifest.version !== version) {
  fail(`.cursor-plugin/plugin.json version is ${cursorManifest.version}, package.json is ${version}.`);
}
if (formulaVersionMatch[1] !== version) {
  fail(`packaging/homebrew/kith.rb version is ${formulaVersionMatch[1]}, package.json is ${version}.`);
}
if (/releases\/download\/v\d+\.\d+\.\d+\//.test(homebrewFormula)) {
  fail('packaging/homebrew/kith.rb hardcodes a release version tag in a download URL; use #{tag} instead.');
}
if (/releases\/download\/v#\{version\}/.test(homebrewFormula)) {
  fail('packaging/homebrew/kith.rb uses #{version} in a download URL, which is empty inside a resource; use #{tag} instead.');
}
if (typeof manifest.mcpName !== 'string' || manifest.mcpName.length === 0) {
  fail('package.json mcpName is required so the MCP Registry can verify the npm package.');
}
if (listing.name !== manifest.mcpName) {
  fail(`server.json name is ${listing.name}, package.json mcpName is ${manifest.mcpName}.`);
}
// The MCP Registry refuses anything longer, and only after npm is already published.
if (typeof listing.description !== 'string' || listing.description.length === 0 || listing.description.length > 100) {
  fail(`server.json description must be 1 to 100 characters, got ${listing.description?.length ?? 0}.`);
}
if (listing.version !== version) {
  fail(`server.json version is ${listing.version}, package.json is ${version}.`);
}
if (listing.packages?.[0]?.identifier !== manifest.name) {
  fail(`server.json package identifier is ${listing.packages?.[0]?.identifier}, package.json name is ${manifest.name}.`);
}
if (listing.packages?.[0]?.version !== version) {
  fail(`server.json package version is ${listing.packages?.[0]?.version}, package.json is ${version}.`);
}
if (listing.packages?.[0]?.registryType !== 'npm' || listing.packages?.[0]?.transport?.type !== 'stdio') {
  fail('server.json packages[0] must specify registryType "npm" and transport.type "stdio".');
}
if (listing.$schema !== schemaUrl) {
  fail(`server.json $schema must be ${schemaUrl}.`);
}

const changelog = fs.readFileSync(path.join(root, 'CHANGELOG.md'), 'utf8');
const heading = new RegExp(`^## ${version.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')}(?:\\s|$)`);
const lines = changelog.split('\n');
const start = lines.findIndex((line) => heading.test(line));
if (start < 0) fail(`CHANGELOG.md has no "## ${version}" section.`);
let end = lines.findIndex((line, index) => index > start && /^## /.test(line));
if (end < 0) end = lines.length;
const notes = lines.slice(start + 1, end).join('\n').trim();
if (notes.length === 0) fail(`CHANGELOG.md section ${version} is empty.`);

if (process.env.KITH_REQUIRE_RELEASE_TAG === '1') {
  const tag = process.env.GITHUB_REF_NAME ?? '';
  const refType = process.env.GITHUB_REF_TYPE ?? '';
  if (refType !== 'tag' || tag !== `v${version}`) {
    fail(`This release ref is ${refType || 'unknown'} ${tag || '(none)'}. Push tag v${version}, or run the workflow from that tag.`);
  }
}

if (printNotes) {
  process.stdout.write(`${notes}\n`);
  process.exit(0);
}

console.log(`Release manifest checks passed for ${version}.`);
