import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, beforeEach, describe, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';

describe('append-only coordination event log', () => {
  let tmpDir: string;
  let engine: KithEngine;

  beforeEach(() => {
    tmpDir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-events-'));
    execFileSync('git', ['init', '-b', 'main'], { cwd: tmpDir });
    execFileSync('git', ['config', 'user.email', 't@kith.dev'], { cwd: tmpDir });
    execFileSync('git', ['config', 'user.name', 'Kith Test'], { cwd: tmpDir });
    fs.writeFileSync(path.join(tmpDir, 'a.txt'), 'a\n');
    execFileSync('git', ['add', '.'], { cwd: tmpDir });
    execFileSync('git', ['commit', '-m', 'init'], { cwd: tmpDir });
    engine = new KithEngine(tmpDir);
  });

  afterEach(() => {
    engine.close();
    fs.rmSync(tmpDir, { recursive: true, force: true });
  });

  it('stamps every event with a versioned envelope, stable machine and repo identity', () => {
    const first = engine.coordDb.logEvent('agent-1', 'locks_acquired', { patterns: ['a.txt'] });
    const second = engine.coordDb.logEvent(null, 'lock_conflict', { pattern: 'a.txt' });
    expect(second).toBeGreaterThan(first);

    const events = engine.coordDb.getEventsSince(0, 10);
    expect(events.length).toBeGreaterThanOrEqual(2);
    for (const ev of events) {
      expect(ev.payload.event_v).toBe(1);
      expect(String(ev.payload.machine_id)).toMatch(/^m-[0-9a-f]{16}$/);
      expect(String(ev.payload.repo_id)).toMatch(/^r-[0-9a-f]{16}$/);
    }
    // Caller payload fields survive alongside the envelope.
    const acquired = events.find(e => e.event_type === 'locks_acquired');
    expect(acquired?.payload.patterns).toEqual(['a.txt']);
    // Ids are monotonic, so a sync cursor can resume with `id > since`.
    const ids = events.map(e => e.id);
    expect([...ids].sort((a, b) => a - b)).toEqual(ids);
  });

  it('prevents caller payloads from spoofing envelope fields and derives matching repo_id across clones', () => {
    engine.coordDb.logEvent('agent-1', 'locks_acquired', {
      event_v: 999,
      machine_id: 'm-spoofed00000000',
      repo_id: 'r-spoofed00000000',
      note: 'kept',
    });
    const [ev] = engine.coordDb.getEventsSince(0, 10);
    expect(ev.payload.event_v).toBe(1);
    expect(ev.payload.machine_id).not.toBe('m-spoofed00000000');
    expect(ev.payload.repo_id).not.toBe('r-spoofed00000000');
    expect(ev.payload.note).toBe('kept');

    // A separate clone of the same repo (different path, same root commit / remote) gets the same repo_id.
    const cloneDir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-events-clone-'));
    try {
      execFileSync('git', ['clone', '-q', tmpDir, cloneDir]);
      // Remove origin in clone so it resolves via root commit, matching tmpDir (which has no origin).
      execFileSync('git', ['remote', 'remove', 'origin'], { cwd: cloneDir });
      const cloneEngine = new KithEngine(cloneDir);
      try {
        cloneEngine.coordDb.logEvent('agent-2', 'locks_acquired', { patterns: ['a.txt'] });
        const [cloneEv] = cloneEngine.coordDb.getEventsSince(0, 10);
        expect(cloneEv.payload.repo_id).toBe(ev.payload.repo_id);
      } finally {
        cloneEngine.close();
      }
    } finally {
      fs.rmSync(cloneDir, { recursive: true, force: true });
    }
  });

  it('keeps event shells when a stored event has corrupt payload_json', () => {
    engine.coordDb.db.prepare(
      'INSERT INTO events (timestamp, agent_id, event_type, payload_json) VALUES (?, ?, ?, ?)'
    ).run(Date.now(), 'corrupt-agent', 'lock_conflict', '{broken-json');
    const events = engine.coordDb.getEventsSince(0, 10);
    expect(events.some(e => e.agent_id === 'corrupt-agent' && Object.keys(e.payload).length === 0)).toBe(true);
  });
});
