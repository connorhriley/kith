import { afterEach, describe, expect, it } from 'vitest';
import { extractHookScope, extractHookSessionKey, isScopedSessionKey } from '../src/cli/auto-session.js';

const ORIGINAL_SCOPE = process.env.KITH_AGENT_SCOPE;
afterEach(() => {
  if (ORIGINAL_SCOPE === undefined) delete process.env.KITH_AGENT_SCOPE;
  else process.env.KITH_AGENT_SCOPE = ORIGINAL_SCOPE;
});

function keyFor(payload: Record<string, unknown>, client = 'claude'): string | null {
  return extractHookSessionKey(client, payload as Record<string, any>);
}

describe('hook session key scope edges', () => {
  it('never lets an unscoped session id containing :: alias a scoped child', () => {
    const unscoped = keyFor({ session_id: 'sess::sub' });
    const scoped = keyFor({ session_id: 'sess', subagent_id: 'sub' });
    expect(unscoped).toBeTruthy();
    expect(scoped).toBeTruthy();
    expect(unscoped).not.toBe(scoped);
    expect(isScopedSessionKey(unscoped!)).toBe(false);
    expect(isScopedSessionKey(scoped!)).toBe(true);
  });

  it('escapes % and :: in raw session ids so encoded forms cannot collide', () => {
    const a = keyFor({ session_id: 'a::b' });
    const b = keyFor({ session_id: 'a%3A%3Ab' });
    expect(a).not.toBe(b);
    expect(isScopedSessionKey(a!)).toBe(false);
    expect(isScopedSessionKey(b!)).toBe(false);
  });

  it('gives unsanitizable and colliding scope names distinct scoped identities', () => {
    const weird = keyFor({ session_id: 's', subagent_id: '!!!' });
    const spaced = keyFor({ session_id: 's', subagent_id: 'Sub One!' });
    const dashed = keyFor({ session_id: 's', subagent_id: 'sub-one' });
    const longA = keyFor({ session_id: 's', subagent_id: `task-${'a'.repeat(80)}` });
    const longB = keyFor({ session_id: 's', subagent_id: `task-${'a'.repeat(80)}-different-tail` });
    for (const k of [weird, spaced, dashed, longA, longB]) {
      expect(k).toBeTruthy();
      expect(isScopedSessionKey(k!)).toBe(true);
    }
    expect(new Set([weird, spaced, dashed, longA, longB]).size).toBe(5);
  });

  it('keeps scoped keys under 200 chars and still scoped for maximum-length inputs', () => {
    const key = keyFor({ session_id: 'x'.repeat(200), subagent_id: 'y'.repeat(500) });
    expect(key).toBeTruthy();
    expect(key!.length).toBeLessThanOrEqual(200);
    expect(isScopedSessionKey(key!)).toBe(true);
  });

  it('treats empty and non-string scope fields as absent', () => {
    expect(keyFor({ session_id: 's', subagent_id: '   ' })).toBe('claude:s');
    expect(keyFor({ session_id: 's', subagent_id: 42 })).toBe('claude:s');
    expect(keyFor({ session_id: 's', subagent_id: { id: 'x' } })).toBe('claude:s');
    expect(keyFor({ session_id: 's', agent_scope: 'real-scope' })).not.toBe('claude:s');
  });

  it('prefers KITH_AGENT_SCOPE over payload fields and scopes every hook while set', () => {
    process.env.KITH_AGENT_SCOPE = 'env-scope';
    const fromEnv = keyFor({ session_id: 's', subagent_id: 'payload-scope' });
    const envOnly = keyFor({ session_id: 's' });
    expect(fromEnv).toBe(envOnly);
    expect(isScopedSessionKey(fromEnv!)).toBe(true);
    expect(extractHookScope({ session_id: 's' })).toBe(extractHookScope({ session_id: 's', subagent_id: 'other' }));
  });

  it('derives stable keys across calls so stop hooks find the same session', () => {
    const a = keyFor({ session_id: 'sess', subagent_id: 'sub-1', tool_name: 'Edit' });
    const b = keyFor({ session_id: 'sess', subagent_id: 'sub-1', tool_name: 'Bash' });
    expect(a).toBe(b);
  });

  it('recognizes payload.agent_id for subagents when distinct from session_id', () => {
    const sub = keyFor({ session_id: 'sess', agent_id: 'child-42' });
    const same = keyFor({ session_id: 'sess', agent_id: 'sess' });
    expect(isScopedSessionKey(sub!)).toBe(true);
    expect(same).toBe('claude:sess');
  });
});
