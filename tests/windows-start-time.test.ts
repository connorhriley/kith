import { afterEach, expect, it, vi } from 'vitest';
import { FencingAndAgentManager } from '../src/core/fencing.js';

afterEach(() => { vi.restoreAllMocks(); });

it('retries a timed-out Windows start-time query and then uses the CIM fallback', () => {
  let primary = 0;
  const retried = FencingAndAgentManager.lookupWindowsStart(
    42,
    () => {
      primary++;
      if (primary < 3) throw Object.assign(new Error('slow'), { code: 'ETIMEDOUT', signal: 'SIGTERM' });
      return '123456';
    },
    () => { throw new Error('cim should not run'); },
    true,
  );
  expect(retried).toBe('windows:123456');
  expect(primary).toBe(3);

  let fallback = 0;
  const recovered = FencingAndAgentManager.lookupWindowsStart(
    42,
    () => { throw Object.assign(new Error('slow'), { code: 'ETIMEDOUT' }); },
    () => { fallback++; return '777'; },
    true,
  );
  expect(recovered).toBe('windows:777');
  expect(fallback).toBe(1);
});

it('keeps a live owner alive when Windows cannot read a creation time, and binds the first real answer', () => {
  expect(FencingAndAgentManager.lookupWindowsStart(7, () => null, () => null, true)).toBe('windows:unresolved:7');
  expect(FencingAndAgentManager.lookupWindowsStart(7, () => null, () => null, false)).toBeNull();

  const expected = `windows:unresolved:${process.pid}`;
  const spy = vi.spyOn(FencingAndAgentManager, 'getProcessStartTime');
  spy.mockReturnValueOnce(null);
  expect(FencingAndAgentManager.isProcessAlive(process.pid, expected)).toBe(true);
  spy.mockReturnValueOnce('windows:111');
  expect(FencingAndAgentManager.isProcessAlive(process.pid, expected)).toBe(true);
  spy.mockReturnValueOnce('windows:111');
  expect(FencingAndAgentManager.isProcessAlive(process.pid, expected)).toBe(true);
  spy.mockReturnValueOnce('windows:222');
  expect(FencingAndAgentManager.isProcessAlive(process.pid, expected)).toBe(false);
});
