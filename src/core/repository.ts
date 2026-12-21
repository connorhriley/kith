import { execFileSync } from 'node:child_process';
import crypto from 'node:crypto';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';

export interface RepositoryLayout {
  checkoutRoot: string;
  commonGitDir: string | null;
  isLinkedWorktree: boolean;
  coordDir: string;
  externalState: boolean;
}

const CLOUD_SYNC_PATTERNS: Array<{ provider: string; re: RegExp }> = [
  { provider: 'Google Drive', re: /(?:^|\/)(?:Google Drive|My Drive|Shared drives|CloudStorage\/GoogleDrive-[^/]+)(?:\/|$)/i },
  { provider: 'iCloud Drive', re: /(?:^|\/)Library\/Mobile Documents(?:\/|$)/i },
  { provider: 'Dropbox', re: /(?:^|\/)(?:Dropbox|CloudStorage\/Dropbox)(?:\/|$)/i },
  { provider: 'OneDrive', re: /(?:^|\/)(?:OneDrive(?:\s*-[^/]*)?|CloudStorage\/OneDrive-[^/]+)(?:\/|$)/i },
  { provider: 'Box', re: /(?:^|\/)(?:Box|CloudStorage\/Box-Box)(?:\/|$)/i },
];

export function detectCloudSyncProvider(targetPath: string): string | null {
  const normalized = targetPath.split(path.sep).join('/');
  for (const entry of CLOUD_SYNC_PATTERNS) {
    if (entry.re.test(normalized)) return entry.provider;
  }
  return null;
}

/**
 * Resolve an external state directory under `~/.local/share/kith/repos/<slug>-<hash>` (or `KITH_STATE_DIR`).
 * Used automatically when a repository lives inside a cloud-synced folder (Google Drive, iCloud,
 * Dropbox, OneDrive, Box) and has no legacy `.coord/state.db`, or whenever `KITH_EXTERNAL_STATE=1` /
 * `KITH_STATE_DIR` is set.
 */
export function externalCoordDirFor(repoKey: string): string {
  const customRoot = process.env.KITH_STATE_DIR?.trim();
  const home = process.env.KITH_HOME || process.env.HOME || os.homedir();
  const base = customRoot
    ? physicalPath(customRoot)
    : path.join(physicalPath(home), '.local/share/kith/repos');
  const hash = crypto.createHash('sha256').update(repoKey).digest('hex').slice(0, 16);
  const rawSlug = path.basename(repoKey).replace(/[^a-zA-Z0-9._-]+/g, '-');
  let start = 0;
  let end = rawSlug.length;
  while (start < end && rawSlug.charCodeAt(start) === 45) start++;
  while (end > start && rawSlug.charCodeAt(end - 1) === 45) end--;
  const slug = rawSlug.slice(start, end).slice(0, 32) || 'repo';
  return path.join(base, `${slug}-${hash}`);
}

export function resolveExternalCoordDir(repoKey: string, defaultCoordDir?: string): string | null {
  const customRoot = process.env.KITH_STATE_DIR?.trim();
  const explicitExternal = Boolean(customRoot) || /^(1|true|yes|on)$/i.test(process.env.KITH_EXTERNAL_STATE?.trim() ?? '');
  if (explicitExternal) return externalCoordDirFor(repoKey);
  if (/^(0|false|no|off)$/i.test(process.env.KITH_EXTERNAL_STATE?.trim() ?? '')) return null;
  if (defaultCoordDir && detectCloudSyncProvider(defaultCoordDir)) {
    // Keep reading an existing legacy `.coord/state.db` until migrated; place brand-new cloud-synced repos outside sync automatically.
    if (!fs.existsSync(path.join(defaultCoordDir, 'state.db'))) {
      return externalCoordDirFor(repoKey);
    }
  }
  return null;
}

/** Resolve missing leaves through their nearest existing parent; never hide a broken link. */
export function physicalPath(input: string): string {
  if (process.platform === 'win32') input = input.replaceAll('/', path.sep);
  const absolute = path.isAbsolute(input) ? input : process.cwd() + path.sep + input;
  let current = path.parse(absolute).root;
  for (const component of absolute.slice(current.length).split(path.sep)) {
    if (!component || component === '.') continue;
    if (component === '..') { current = path.dirname(current); continue; }
    const candidate = path.join(current, component);
    try {
      fs.lstatSync(candidate);
      current = fs.realpathSync.native(candidate);
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== 'ENOENT') throw error;
      // A symlink with a missing target is not a missing leaf.
      try { fs.lstatSync(candidate); throw new Error(`Unresolved symlink: ${candidate}`); }
      catch (statError) { if ((statError as NodeJS.ErrnoException).code !== 'ENOENT') throw statError; }
      current = candidate;
    }
  }
  return current;
}

export function isWithin(root: string, target: string): boolean {
  const relative = path.relative(root, target);
  return relative !== '..' && !relative.startsWith('..' + path.sep) && !path.isAbsolute(relative);
}

/** Resolve a concrete file, including missing leaves, and refuse symlinks leaving the checkout. */
export function repositoryFile(root: string, file: string): string {
  if (!file || /[\x00-\x1f\x7f]/u.test(file) || process.platform !== 'win32' && file.includes('\\')) throw new Error(`Invalid file path: ${file}`);
  const canonicalRoot = physicalPath(root);
  const target = physicalPath(path.isAbsolute(file) ? file : canonicalRoot + path.sep + file);
  if (!isWithin(canonicalRoot, target) || target === canonicalRoot) {
    throw new Error(`File is outside repository: ${file}`);
  }
  return path.relative(canonicalRoot, target).split(path.sep).join('/');
}

const discoveryCache = new Map<string, RepositoryLayout>();

/** Git's common directory identifies shared coordination; Git operations stay in this checkout. */
export function discoverRepository(input: string): RepositoryLayout {
  const directory = fs.realpathSync.native(input);
  const cacheKey = `${process.env.GIT_DIR ?? ''}\0${process.env.GIT_WORK_TREE ?? ''}\0${process.env.KITH_STATE_DIR ?? ''}\0${process.env.KITH_EXTERNAL_STATE ?? ''}\0${process.env.KITH_HOME ?? ''}\0${directory}`;
  const cached = discoveryCache.get(cacheKey);
  if (cached) return cached;
  if (directory === path.parse(directory).root) {
    throw new Error('Cannot coordinate a filesystem root; select an explicit project with --repo.');
  }
  if (!fs.statSync(directory).isDirectory()) throw new Error(`Not a directory: ${input}`);
  try {
    const lines = execFileSync('git', [
      'rev-parse', '--path-format=absolute', '--show-toplevel', '--git-common-dir', '--absolute-git-dir',
    ], {
      cwd: directory, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'],
    }).split(/\r?\n/).filter(Boolean);
    if (lines.length < 3) throw new Error('git rev-parse returned an incomplete repository layout');
    const checkoutRoot = fs.realpathSync(lines[0]!);
    if (!isWithin(checkoutRoot, directory)) throw new Error('Git routing environment selects a different checkout');
    const commonGitDir = fs.realpathSync(lines[1]!);
    const isLinkedWorktree = fs.realpathSync(lines[2]!) !== commonGitDir;
    const repoBaseDir = path.basename(commonGitDir) === '.git' ? path.dirname(commonGitDir) : commonGitDir;
    // Preserve the existing main-checkout .coord location for ordinary repositories.
    // Separate Git directories use their own shared state, independent of checkout location.
    const defaultCoordDir = path.basename(commonGitDir) === '.git'
      ? path.join(path.dirname(commonGitDir), '.coord')
      : path.join(commonGitDir, 'kith');
    const externalCoordDir = resolveExternalCoordDir(repoBaseDir, defaultCoordDir);
    const coordDir = externalCoordDir ?? defaultCoordDir;
    const layout = { checkoutRoot, commonGitDir, coordDir, isLinkedWorktree, externalState: Boolean(externalCoordDir) };
    // Avoid caching when cloud-sync auto-isolation depends on whether legacy state.db exists yet.
    if (!detectCloudSyncProvider(defaultCoordDir)) {
      discoveryCache.set(cacheKey, layout);
    }
    return layout;
  } catch (error) {
    // Never silently create an independent coordinator inside a broken/unavailable Git repo.
    const markerExists = (file: string) => {
      try { fs.lstatSync(file); return true; }
      catch (failure) { if ((failure as NodeJS.ErrnoException).code === 'ENOENT') return false; throw failure; }
    };
    for (let current = directory; ; current = path.dirname(current)) {
      if (markerExists(path.join(current, '.git')) || fs.existsSync(path.join(current, 'HEAD')) && fs.existsSync(path.join(current, 'objects'))) {
        throw new Error(`Cannot discover Git repository at ${directory}: ${error instanceof Error ? error.message : String(error)}`);
      }
      if (path.dirname(current) === current) break;
    }
    if (process.env.GIT_DIR || process.env.GIT_WORK_TREE || process.env.GIT_COMMON_DIR) throw error;
    return { checkoutRoot: directory, commonGitDir: null, coordDir: path.join(directory, '.coord'), isLinkedWorktree: false, externalState: false };
  }
}

/**
 * When a workspace directory (such as a multi-repo parent folder) is not itself a Git repository,
 * discover immediate child directories that are Git repositories.
 */
export function discoverChildRepositories(input: string): RepositoryLayout[] {
  let directory: string;
  try {
    directory = fs.realpathSync.native(input);
    if (!fs.statSync(directory).isDirectory()) return [];
  } catch {
    return [];
  }
  const results: RepositoryLayout[] = [];
  let entries: fs.Dirent[] = [];
  try {
    entries = fs.readdirSync(directory, { withFileTypes: true });
  } catch {
    return [];
  }
  for (const entry of entries) {
    if (entry.name.startsWith('.') || entry.name === 'node_modules' || entry.name === '_archive') continue;
    if (!entry.isDirectory()) continue;
    const childPath = path.join(directory, entry.name);
    if (!fs.existsSync(path.join(childPath, '.git'))) continue;
    try {
      const layout = discoverRepository(childPath);
      if (layout.commonGitDir) results.push(layout);
    } catch {
      // Ignore broken or inaccessible child directories.
    }
  }
  return results.sort((a, b) => a.checkoutRoot.localeCompare(b.checkoutRoot));
}

/** Read-only probe using an existing directory; uncertain results retain exclusion. */
export function caseSensitivePaths(root: string): boolean {
  for (let current = physicalPath(root); path.dirname(current) !== current; current = path.dirname(current)) {
    const name = path.basename(current);
    const variant = name.replace(/[a-zA-Z]/, c => c === c.toLowerCase() ? c.toUpperCase() : c.toLowerCase());
    if (variant === name) continue;
    try {
      const original = fs.statSync(current);
      const alias = fs.statSync(path.join(path.dirname(current), variant));
      return original.dev !== alias.dev || original.ino !== alias.ino;
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code === 'ENOENT') return true;
      return false;
    }
  }
  return false;
}
