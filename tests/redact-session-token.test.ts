import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { execFileSync } from 'node:child_process';
import { afterEach, expect, it } from 'vitest';
import { KithEngine } from '../src/index.js';
import { runVerificationCommand } from '../src/core/merge-train.js';

const token = 'kith-session-token-abcdefghijklmnopqrstuvwxyz';
const temps: string[] = [];
const engines: KithEngine[] = [];
afterEach(() => {
  delete process.env.KITH_SESSION_TOKEN;
  for (const engine of engines.splice(0)) {
    try { engine.close(); } catch { /* Already closed. */ }
  }
  for (const dir of temps.splice(0)) fs.rmSync(dir, { recursive: true, force: true });
});

it('redacts the session token from verification output', () => {
  const cwd = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-redact-'));
  temps.push(cwd);
  const env = { PATH: process.env.PATH, KITH_SESSION_TOKEN: token };
  const command = `${JSON.stringify(process.execPath)} -e "process.stdout.write(process.env.KITH_SESSION_TOKEN || '')"`;
  const passed = runVerificationCommand(command, cwd, env);
  expect(passed).not.toContain(token);
  expect(passed).toContain('[redacted]');
  let failed = '';
  try {
    runVerificationCommand(
      `${JSON.stringify(process.execPath)} -e "process.stderr.write(process.env.KITH_SESSION_TOKEN || ''); process.exit(1)"`,
      cwd,
      env,
    );
  } catch (error) {
    failed = error instanceof Error ? error.message : String(error);
  }
  expect(failed).toContain('[redacted]');
  expect(failed).not.toContain(token);
});

it('does not pass the coordinator session token into a supervised command', async () => {
  const repo = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-redact-cmd-'));
  temps.push(repo);
  execFileSync('git', ['init', '-q', '-b', 'main'], { cwd: repo });
  const engine = new KithEngine(repo);
  engines.push(engine);
  engine.fencing.registerAgent({ id: 'a' });
  process.env.KITH_SESSION_TOKEN = token;
  const result = await engine.broker.executeWithMutex({
    agentId: 'a',
    mutexName: 'echo-token',
    command: [process.execPath, '-e', 'process.stdout.write(process.env.KITH_SESSION_TOKEN || "missing")'],
  });
  expect(result.stdout).toBe('missing');
  expect(result.stdout).not.toContain(token);
});
