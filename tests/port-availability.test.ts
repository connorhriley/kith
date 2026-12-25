import { once } from 'node:events';
import net from 'node:net';
import fs from 'node:fs';
import os from 'node:os';
import path from 'node:path';
import { afterEach, describe, expect, it } from 'vitest';
import { KithEngine, ResourceBroker } from '../src/index.js';

const listeners: net.Server[] = [];
const ipv6Loopback = await canListen('::1');
const ipv6Wildcard = await canListen('::');

afterEach(async () => {
  await Promise.all(listeners.splice(0).map((server) => new Promise<void>((resolve) => server.close(() => resolve()))));
});

async function listen(host?: string): Promise<{ server: net.Server; port: number }> {
  const server = net.createServer();
  listeners.push(server);
  server.listen(host === undefined ? { port: 0 } : { port: 0, host });
  await once(server, 'listening');
  return { server, port: (server.address() as net.AddressInfo).port };
}

async function canListen(host: string): Promise<boolean> {
  const server = net.createServer();
  try {
    server.listen({ port: 0, host });
    await once(server, 'listening');
    await new Promise<void>((resolve) => server.close(() => resolve()));
    return true;
  } catch {
    try { server.close(); } catch { /* already closed */ }
    return false;
  }
}

async function occupyThenRelease(): Promise<number> {
  const { server, port } = await listen('127.0.0.1');
  await new Promise<void>((resolve) => server.close(() => resolve()));
  listeners.pop();
  return port;
}

describe('TCP port availability', () => {
  it('reports a genuinely unused port as free', async () => {
    const port = await occupyThenRelease();
    expect(await ResourceBroker.isTcpPortFree(port)).toBe(true);
  });

  it('reports a port occupied on 127.0.0.1 as in use', async () => {
    const { port } = await listen('127.0.0.1');
    expect(await ResourceBroker.isTcpPortFree(port)).toBe(false);
  });

  it('reports a port occupied on 0.0.0.0 as in use', async () => {
    const { port } = await listen('0.0.0.0');
    expect(await ResourceBroker.isTcpPortFree(port)).toBe(false);
  });

  it.skipIf(!ipv6Loopback)('reports a port occupied on ::1 as in use', async () => {
    const { port } = await listen('::1');
    expect(await ResourceBroker.isTcpPortFree(port)).toBe(false);
  });

  it.skipIf(!ipv6Wildcard)('reports a port occupied on :: as in use', async () => {
    const { port } = await listen('::');
    expect(await ResourceBroker.isTcpPortFree(port)).toBe(false);
  });

  it('reports a port occupied by a default Node listener as in use', async () => {
    const { port } = await listen();
    expect(await ResourceBroker.isTcpPortFree(port)).toBe(false);
  });

  it.skipIf(!ipv6Loopback)('does not reserve a port that is already listening on IPv6 loopback', async () => {
    const { port } = await listen('::1');
    const root = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-port-availability-'));
    const engine = new KithEngine(root);
    try {
      engine.fencing.registerAgent({ id: 'worker' });
      const reserved = await engine.broker.acquirePort({ agentId: 'worker', serviceName: 'web', basePort: port });
      expect(reserved.port).not.toBe(port);
    } finally {
      engine.close();
      fs.rmSync(root, { recursive: true, force: true });
    }
  });
});
