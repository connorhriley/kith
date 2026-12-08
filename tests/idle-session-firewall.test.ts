import { spawn } from 'node:child_process';
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { DatabaseSync } from 'node:sqlite';
import { afterEach, describe, expect, it } from 'vitest';
import {
  clearAutoSession,
  listRepoPresence,
  presenceDbPath,
  promoteAutoSession,
  recordPresence,
} from '../src/cli/auto-session.js';
import { commandMovesSharedCheckout } from '../src/core/shared-ref-update.js';
import { KithEngine } from '../src/index.js';

const engines: KithEngine[] = [];
const children: Array<{ kill: (signal?: NodeJS.Signals) => boolean }> = [];
const dirs: string[] = [];

function git(cwd: string, ...args: string[]): string {
  return execFileSync('git', args, { cwd, encoding: 'utf8', stdio: ['ignore', 'pipe', 'pipe'] }).trim();
}

function initRepo(): string {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-idle-firewall-'));
  dirs.push(dir);
  git(dir, 'init', '-b', 'main');
  git(dir, 'config', 'user.email', 'test@example.invalid');
  git(dir, 'config', 'user.name', 'Test');
  fs.mkdirSync(path.join(dir, 'src'));
  fs.writeFileSync(path.join(dir, 'src/a.ts'), 'export const a = 1;\n');
  git(dir, 'add', '.');
  git(dir, 'commit', '-m', 'seed');
  return dir;
}

function open(dir: string): KithEngine {
  const engine = new KithEngine(dir);
  engines.push(engine);
  return engine;
}

afterEach(() => {
  for (const child of children.splice(0)) {
    try { child.kill('SIGTERM'); } catch { /* already gone */ }
  }
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* already closed */ }
  }
  for (const dir of dirs.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

describe('git subcommand firewall', () => {
  it('treats only the git subcommand as merge, not a substring', () => {
    expect(commandMovesSharedCheckout('git merge feature')).toBe(true);
    expect(commandMovesSharedCheckout('git -C /tmp merge feature')).toBe(true);
    expect(commandMovesSharedCheckout('git.exe merge --no-ff feature')).toBe(true);
    expect(commandMovesSharedCheckout('git merge-base HEAD main')).toBe(false);
    expect(commandMovesSharedCheckout('git merge-file a b c')).toBe(false);
    expect(commandMovesSharedCheckout('git log --merges')).toBe(false);
    expect(commandMovesSharedCheckout('git log --grep=merge')).toBe(false);
    expect(commandMovesSharedCheckout('git branch feature/merge-fix')).toBe(false);
    expect(commandMovesSharedCheckout('git rev-parse merge-base')).toBe(false);
    expect(commandMovesSharedCheckout('git status && echo merge')).toBe(false);
  });
});

describe('idle sessions do not block the shared checkout', () => {
  it('does not block git merge for a long-lived idle pid with no claims', () => {
    const dir = initRepo();
    const engine = open(dir);
    engine.fencing.registerAgent({ id: 'worker', pid: process.pid });
    const idle = engine.fencing.registerAgent({ id: 'auto-claude-e0f3c88a', pid: process.pid, client: 'claude' });
    const stale = Date.now() - 2 * 60 * 60 * 1000;
    engine.coordDb.db.prepare(
      'UPDATE agents SET worktree_path=NULL, branch=NULL, last_heartbeat_at=?, lease_expires_at=? WHERE id=?'
    ).run(stale, stale + 12 * 60 * 60 * 1000, idle.agent.id);

    const merge = engine.bashGuard.checkCommandSafety({ agentId: 'worker', command: 'git merge feature' });
    expect(merge.safe).toBe(true);
    const still = engine.fencing.getAgent(idle.agent.id);
    const blocksWhileActive = still?.status === 'active' && still.last_heartbeat_at !== stale;
    expect(blocksWhileActive).toBe(false);
  });

  it('does not treat a swept heartbeat as activity when that session presence is stale', () => {
    const dir = initRepo();
    const home = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-idle-home-'));
    dirs.push(home);
    const previous = process.env.KITH_HOME;
    process.env.KITH_HOME = home;
    try {
      const engine = open(dir);
      engine.fencing.registerAgent({ id: 'worker', pid: process.pid });
      const common = engine.coordDb.commonGitDir!;
      const recorded = recordPresence(home, {
        sessionKey: 'claude:idle-tab',
        repoCommonDir: common,
        checkoutRoot: dir,
        client: 'claude',
        pid: process.pid,
      });
      const idlePresence = recorded.find((peer) => peer.sessionKey === 'claude:idle-tab');
      expect(idlePresence).toBeTruthy();
      const idle = engine.fencing.registerAgent({ id: idlePresence!.agentId, pid: process.pid, client: 'claude' });
      const stale = Date.now() - 2 * 60 * 60 * 1000;
      const db = new DatabaseSync(presenceDbPath(home));
      db.prepare(`INSERT INTO capabilities (repo_common_dir, session_key, agent_id, session_token, updated_at)
        VALUES (?, ?, ?, ?, ?)`).run(common, 'claude:idle-tab', idlePresence!.agentId, 'test-token', Date.now());
      db.prepare('UPDATE presence SET last_seen_at=?').run(stale);
      db.close();
      engine.coordDb.db.prepare('UPDATE agents SET worktree_path=NULL, branch=NULL WHERE id=?').run(idle.agent.id);

      const merge = engine.bashGuard.checkCommandSafety({ agentId: 'worker', command: 'git merge feature' });
      expect(merge.safe).toBe(true);
    } finally {
      if (previous === undefined) delete process.env.KITH_HOME;
      else process.env.KITH_HOME = previous;
    }
  });

  it('still blocks git merge when another agent is genuinely active in the same checkout', () => {
    const dir = initRepo();
    const engine = open(dir);
    engine.fencing.registerAgent({ id: 'worker', pid: process.pid });
    engine.fencing.registerAgent({ id: 'auto-claude-live', pid: process.pid, client: 'claude' });
    engine.coordDb.db.prepare('UPDATE agents SET worktree_path=NULL, branch=NULL WHERE id=?').run('auto-claude-live');

    const merge = engine.bashGuard.checkCommandSafety({ agentId: 'worker', command: 'git merge feature' });
    expect(merge.safe).toBe(false);

    for (const command of [
      'git merge-base HEAD main',
      'git log --merges',
      'git branch feature/merge-fix',
      'git rev-parse --verify merge-base',
    ]) {
      expect(engine.bashGuard.checkCommandSafety({ agentId: 'worker', command }).safe, command).toBe(true);
    }
  });

  it('still blocks git merge when the other session holds a live claim even if its heartbeat is old', () => {
    const dir = initRepo();
    const engine = open(dir);
    engine.fencing.registerAgent({ id: 'worker', pid: process.pid });
    engine.fencing.registerAgent({ id: 'auto-claude-holder', pid: process.pid, client: 'claude' });
    expect(engine.locks.acquireLocks({
      agentId: 'auto-claude-holder', patterns: ['src/a.ts'], lockType: 'file',
    }).ok).toBe(true);
    const stale = Date.now() - 2 * 60 * 60 * 1000;
    engine.coordDb.db.prepare(
      'UPDATE agents SET worktree_path=NULL, branch=NULL, last_heartbeat_at=?, lease_expires_at=? WHERE id=?'
    ).run(stale, Date.now() + 60 * 60 * 1000, 'auto-claude-holder');

    const merge = engine.bashGuard.checkCommandSafety({ agentId: 'worker', command: 'git merge feature' });
    expect(merge.safe).toBe(false);
    expect(engine.fencing.getAgent('auto-claude-holder')?.status).toBe('active');
  });
});

describe('another agent may reap only an idle session', () => {
  it('reaps a stale session with no claims and records an audit event', () => {
    const dir = initRepo();
    const engine = open(dir);
    const home = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-idle-home-'));
    dirs.push(home);
    engine.fencing.registerAgent({ id: 'worker', pid: process.pid });
    engine.fencing.registerAgent({ id: 'auto-claude-e0f3c88a', pid: process.pid, client: 'claude' });
    const stale = Date.now() - 2 * 60 * 60 * 1000;
    engine.coordDb.db.prepare(
      'UPDATE agents SET worktree_path=NULL, branch=NULL, last_heartbeat_at=?, lease_expires_at=? WHERE id=?'
    ).run(stale, stale + 12 * 60 * 60 * 1000, 'auto-claude-e0f3c88a');

    const result = clearAutoSession(home, engine, {
      repoCommonDir: path.join(dir, '.git'),
      target: 'auto-claude-e0f3c88a',
      callerAgentId: 'worker',
    });
    expect(result.reclaimed).toBe(true);
    expect(engine.fencing.getAgent('auto-claude-e0f3c88a')?.status).toBe('dead');
    const audit = engine.coordDb.getEventsSince(0).filter((event) => event.event_type === 'session_reaped');
    expect(audit).toHaveLength(1);
    expect(audit[0]).toMatchObject({
      agent_id: 'worker',
      payload: { target: 'auto-claude-e0f3c88a', reason: 'idle' },
    });
  });

  it('refuses to clear a session that holds a live claim and tells a person what to run', () => {
    const dir = initRepo();
    const engine = open(dir);
    const home = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-idle-home-'));
    dirs.push(home);
    engine.fencing.registerAgent({ id: 'worker', pid: process.pid });
    engine.fencing.registerAgent({ id: 'auto-claude-e0f3c88a', pid: process.pid, client: 'claude' });
    expect(engine.locks.acquireLocks({
      agentId: 'auto-claude-e0f3c88a', patterns: ['src/a.ts'], lockType: 'file',
    }).ok).toBe(true);

    expect(() => clearAutoSession(home, engine, {
      repoCommonDir: path.join(dir, '.git'),
      target: 'auto-claude-e0f3c88a',
      callerAgentId: 'worker',
    })).toThrow(/src\/a\.ts[\s\S]*kith session clear auto-claude-e0f3c88a --force/);
    expect(engine.fencing.getAgent('auto-claude-e0f3c88a')?.status).toBe('active');
    expect(engine.locks.listLocks().some((lock) => lock.owner_agent_id === 'auto-claude-e0f3c88a')).toBe(true);
  });
});

describe('peer promotion does not refresh an idle session', () => {
  it('does not heartbeat another live pid when this agent runs a hook', () => {
    const dir = initRepo();
    const engine = open(dir);
    const home = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-idle-home-'));
    dirs.push(home);
    const child = spawn(process.execPath, ['-e', 'setTimeout(() => {}, 60000)'], { stdio: 'ignore' });
    children.push(child);
    const idlePid = child.pid;
    expect(idlePid).toBeTruthy();

    const common = engine.coordDb.commonGitDir!;
    const idleKey = 'claude:idle-tab';
    recordPresence(home, {
      sessionKey: idleKey,
      repoCommonDir: common,
      checkoutRoot: dir,
      client: 'claude',
      pid: idlePid!,
    });
    recordPresence(home, {
      sessionKey: 'claude:other-tab',
      repoCommonDir: common,
      checkoutRoot: dir,
      client: 'claude',
      pid: process.pid,
    });
    const peers = listRepoPresence(home, common);
    const idle = peers.find((peer) => peer.sessionKey === idleKey)!;
    promoteAutoSession(home, engine, {
      repoCommonDir: common,
      sessionKey: idleKey,
      client: 'claude',
      pid: idlePid!,
      peers,
    });
    const stamped = Date.now() - 3 * 60 * 60 * 1000;
    engine.coordDb.db.prepare(
      'UPDATE agents SET worktree_path=NULL, branch=NULL, last_heartbeat_at=?, lease_expires_at=? WHERE id=?'
    ).run(stamped, stamped + 12 * 60 * 60 * 1000, idle.agentId);
    const db = new DatabaseSync(presenceDbPath(home));
    db.prepare('UPDATE presence SET last_seen_at=? WHERE session_key=?').run(stamped, idleKey);
    db.close();

    const again = listRepoPresence(home, common);
    promoteAutoSession(home, engine, {
      repoCommonDir: common,
      sessionKey: 'claude:other-tab',
      client: 'claude',
      pid: process.pid,
      peers: again,
    });

    const after = engine.fencing.getAgent(idle.agentId);
    const refreshedWhileActive = after?.status === 'active' && after.last_heartbeat_at !== stamped;
    expect(refreshedWhileActive).toBe(false);
  });
});
