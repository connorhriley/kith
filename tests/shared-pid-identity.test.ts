import { describe, expect, it } from 'vitest';
import {
  isPresenceRepresentedByAgent,
  matchPresenceForAgent,
} from '../src/cli/auto-session.js';

describe('shared-PID session identity matching', () => {
  const sharedPid = process.pid;

  it('matches presence rows by exact agentId when multiple sessions share a host PID', () => {
    const agents = [
      { id: 'auto-claude-aaa', pid: sharedPid },
      { id: 'auto-claude-bbb', pid: sharedPid },
    ];
    const peers = [
      { agentId: 'auto-claude-aaa', sessionKey: 'claude:aaa', pid: sharedPid, files: ['a.ts'] },
      { agentId: 'auto-claude-bbb', sessionKey: 'claude:bbb', pid: sharedPid, files: ['b.ts'] },
    ];

    expect(matchPresenceForAgent(agents[0]!, peers, agents)?.files).toEqual(['a.ts']);
    expect(matchPresenceForAgent(agents[1]!, peers, agents)?.files).toEqual(['b.ts']);
  });

  it('refuses to cross-contaminate files when an agent has no exact match on a shared PID', () => {
    const agents = [
      { id: 'mcp-agent-1', pid: sharedPid },
      { id: 'auto-claude-aaa', pid: sharedPid },
    ];
    const peers = [
      { agentId: 'auto-claude-aaa', sessionKey: 'claude:aaa', pid: sharedPid, files: ['a.ts'] },
      { agentId: '', sessionKey: 'claude:bbb', pid: sharedPid, files: ['b.ts'] },
    ];

    expect(matchPresenceForAgent(agents[0]!, peers, agents)).toBeUndefined();
    expect(matchPresenceForAgent(agents[1]!, peers, agents)?.files).toEqual(['a.ts']);
  });

  it('falls back to PID only when both sides are strictly 1-to-1 unscoped on that process', () => {
    const singleAgent = [{ id: 'mcp-solo', pid: sharedPid }];
    const singlePeer = [{ agentId: '', sessionKey: 'claude:solo', pid: sharedPid, files: ['solo.ts'] }];

    expect(matchPresenceForAgent(singleAgent[0]!, singlePeer, singleAgent)?.files).toEqual(['solo.ts']);
    expect(isPresenceRepresentedByAgent(singlePeer[0]!, new Set(['mcp-solo']), singleAgent, singlePeer)).toBe(true);
  });

  it('keeps unpromoted sibling sessions visible when multiple sessions share a host PID', () => {
    const activeAgents = [{ id: 'auto-claude-aaa', pid: sharedPid }];
    const activeIds = new Set(['auto-claude-aaa']);
    const peers = [
      { agentId: 'auto-claude-aaa', sessionKey: 'claude:aaa', client: 'claude', pid: sharedPid },
      { agentId: '', sessionKey: 'claude:bbb', client: 'claude', pid: sharedPid },
    ];

    expect(isPresenceRepresentedByAgent(peers[0]!, activeIds, activeAgents, peers)).toBe(true);
    expect(isPresenceRepresentedByAgent(peers[1]!, activeIds, activeAgents, peers)).toBe(false);
  });
});
