#!/usr/bin/env node
// Thin zero-dependency launcher for `npx kith-coord` / `npm i -g kith-coord`.
// Resolves or downloads the SHA-256-verified native Go `kith` binary for this platform
// and executes it directly with zero Node runtime overhead on subsequent calls.
import { spawnSync } from 'node:child_process';
import { createHash } from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const pkgRoot = fileURLToPath(new URL('..', import.meta.url));
const pkg = JSON.parse(fs.readFileSync(path.join(pkgRoot, 'package.json'), 'utf8'));
const VERSION = pkg.version;
const REPO = 'connorhriley/kith';

function platformAssetName() {
  const platform = process.platform;
  const arch = process.arch;
  if (platform === 'darwin' && arch === 'arm64') return 'kith-darwin-arm64';
  if (platform === 'darwin' && arch === 'x64') return 'kith-darwin-amd64';
  if (platform === 'linux' && arch === 'x64') return 'kith-linux-amd64';
  if (platform === 'linux' && arch === 'arm64') return 'kith-linux-arm64';
  return null;
}

function isExecutable(filePath) {
  try {
    fs.accessSync(filePath, fs.constants.X_OK);
    return fs.statSync(filePath).isFile();
  } catch {
    return false;
  }
}

function resolveExistingBinary() {
  const override = process.env.KITH_BINARY?.trim();
  if (override && isExecutable(override)) return override;

  // Source checkout binary when running inside the repository.
  const localBin = path.join(pkgRoot, 'bin', 'kith');
  if (isExecutable(localBin)) return localBin;

  const home = process.env.KITH_HOME || os.homedir();
  const cached = path.join(home, '.local', 'share', 'kith', 'cache', `v${VERSION}`, 'kith');
  if (isExecutable(cached)) return cached;

  const installed = path.join(home, '.local', 'share', 'kith', 'bin', 'kith');
  if (isExecutable(installed)) {
    const probe = spawnSync(installed, ['version'], { encoding: 'utf8', timeout: 2000 });
    if (probe.status === 0 && probe.stdout.trim() === VERSION) return installed;
  }
  return null;
}

async function fetchBuffer(url) {
  const res = await fetch(url, { redirect: 'follow', signal: AbortSignal.timeout(60_000) });
  if (!res.ok) {
    throw new Error(`HTTP ${res.status} fetching ${url}`);
  }
  return Buffer.from(await res.arrayBuffer());
}

function parseChecksum(sumsText, filename) {
  for (const rawLine of sumsText.split(/\r?\n/)) {
    const line = rawLine.trim();
    if (!line) continue;
    const match = line.match(/^([0-9a-fA-F]{64})\s+\*?(.+)$/);
    if (match && path.basename(match[2].trim()) === filename) {
      return match[1].toLowerCase();
    }
  }
  return null;
}

async function downloadVerifiedAsset(baseUrl, sumsText, assetName, destPath) {
  const expected = parseChecksum(sumsText, assetName);
  if (!expected) {
    throw new Error(`Missing SHA-256 checksum for ${assetName} in SHA256SUMS.txt.`);
  }
  process.stderr.write(`[kith] Downloading ${assetName} (v${VERSION})...\n`);
  const bytes = await fetchBuffer(`${baseUrl}/${assetName}`);
  const actual = createHash('sha256').update(bytes).digest('hex');
  if (actual !== expected) {
    throw new Error(`Checksum mismatch for ${assetName}: expected ${expected}, got ${actual}.`);
  }
  fs.mkdirSync(path.dirname(destPath), { recursive: true });
  const tmp = `${destPath}.${process.pid}.tmp`;
  fs.writeFileSync(tmp, bytes, { mode: 0o755 });
  fs.chmodSync(tmp, 0o755);
  fs.renameSync(tmp, destPath);
  process.stderr.write(`[kith] Verified ${assetName} (${(bytes.length / (1024 * 1024)).toFixed(1)} MB, SHA-256 ok).\n`);
}

async function ensureMacMenubar(binPath, baseUrl, sumsText) {
  if (process.platform !== 'darwin') return;
  const menubarDest = path.join(path.dirname(binPath), 'kith-menubar');
  if (isExecutable(menubarDest)) return;
  try {
    const sums = sumsText ?? (await fetchBuffer(`${baseUrl}/SHA256SUMS.txt`)).toString('utf8');
    await downloadVerifiedAsset(baseUrl, sums, 'kith-menubar', menubarDest);
  } catch (err) {
    // Non-fatal: CLI/daemon/hooks still install cleanly without the menu bar helper.
    process.stderr.write(
      `[kith] Skipping optional macOS menu bar helper: ${err instanceof Error ? err.message : String(err)}\n`
    );
  }
}

async function ensureFleetModule(binPath, baseUrl, sumsText) {
  const asset = platformAssetName();
  if (!asset) return;
  const fleetAsset = asset.replace(/^kith-/, 'kith-fleet-');
  const home = process.env.KITH_HOME || os.homedir();
  const modulesDir = process.env.KITH_MODULES_DIR || path.join(home, '.local', 'share', 'kith', 'modules');
  const siblingDest = path.join(path.dirname(binPath), 'kith-fleet');
  if (isExecutable(siblingDest)) return;
  const installedMod = path.join(modulesDir, 'kith-fleet');
  if (isExecutable(installedMod)) {
    const probe = spawnSync(installedMod, ['--kith-manifest'], { encoding: 'utf8', timeout: 2000 });
    if (probe.status === 0 && probe.stdout.includes(`"${VERSION}"`)) return;
  }
  try {
    const sums = sumsText ?? (await fetchBuffer(`${baseUrl}/SHA256SUMS.txt`)).toString('utf8');
    await downloadVerifiedAsset(baseUrl, sums, fleetAsset, siblingDest);
  } catch (err) {
    process.stderr.write(
      `[kith] Skipping optional Kith Fleet module: ${err instanceof Error ? err.message : String(err)}\n`
    );
  }
}

async function ensureBinary(args) {
  const home = process.env.KITH_HOME || os.homedir();
  const cacheDir = path.join(home, '.local', 'share', 'kith', 'cache', `v${VERSION}`);
  const destBin = path.join(cacheDir, 'kith');
  const baseUrl = `https://github.com/${REPO}/releases/download/v${VERSION}`;
  const wantsFleet = args[0] === 'install' || args[0] === 'fleet' || args[0] === 'dispatch';

  const existing = resolveExistingBinary();
  if (existing) {
    // If `kith` was already cached or installed earlier (for example via `kith doctor`),
    // still fetch companion macOS menu bar / kith-fleet binaries when needed unless running from source checkout.
    const localBin = path.join(pkgRoot, 'bin', 'kith');
    if (existing !== localBin && !process.env.KITH_BINARY?.trim()) {
      if (args[0] === 'install') {
        await ensureMacMenubar(existing, baseUrl, null);
      }
      if (wantsFleet) {
        await ensureFleetModule(existing, baseUrl, null);
      }
    }
    return existing;
  }

  const asset = platformAssetName();
  if (!asset) {
    console.error(
      `Kith ${VERSION} ships native binaries for macOS (arm64/amd64) and Linux (amd64/arm64). ` +
      `Detected ${process.platform}/${process.arch}. On Windows, run Kith inside WSL.`
    );
    process.exit(1);
  }

  const sumsText = (await fetchBuffer(`${baseUrl}/SHA256SUMS.txt`)).toString('utf8');
  await downloadVerifiedAsset(baseUrl, sumsText, asset, destBin);

  if (args[0] === 'install') {
    await ensureMacMenubar(destBin, baseUrl, sumsText);
  }
  if (wantsFleet) {
    await ensureFleetModule(destBin, baseUrl, sumsText);
  }
  return destBin;
}

const args = process.argv.slice(2);
try {
  const binPath = await ensureBinary(args);
  const result = spawnSync(binPath, args, { stdio: 'inherit' });
  if (result.error) {
    console.error(`Failed to launch ${binPath}: ${result.error.message}`);
    process.exit(1);
  }
  if (result.signal) {
    process.kill(process.pid, result.signal);
  }
  process.exit(result.status ?? 0);
} catch (err) {
  console.error(`kith-coord launcher error: ${err instanceof Error ? err.message : String(err)}`);
  process.exit(1);
}
