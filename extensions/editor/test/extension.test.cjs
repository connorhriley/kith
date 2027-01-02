const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const net = require('node:net');
const path = require('node:path');
const os = require('node:os');
const Module = require('node:module');
const { execFileSync } = require('node:child_process');

const base = path.resolve(__dirname, '..');
const repoRootDir = path.resolve(base, '../..');
const kithBin = path.join(repoRootDir, 'bin', process.platform === 'win32' ? 'kith.exe' : 'kith');

function createGitRepo(root) {
  fs.mkdirSync(root, { recursive: true });
  const git = (...args) => execFileSync('git', args, { cwd: root, stdio: 'ignore' });
  git('init', '-q', '-b', 'main');
  fs.writeFileSync(path.join(root, 'work.mjs'), 'export const base = true;\n');
  git('add', '.');
  git('-c', 'user.name=Fixture', '-c', 'user.email=fixture@example.invalid', 'commit', '-qm', 'fixture');
  return root;
}

async function fixture(options = {}) {
  const temp = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-ed-'));
  const sockDir = fs.mkdtempSync(path.join('/tmp', 'kith-eds-'));
  const sockPath = path.join(sockDir, 'd.sock');
  const root = createGitRepo(path.join(temp, 'repo'));
  const home = path.join(temp, 'home');
  fs.mkdirSync(home, { recursive: true });

  const oldHome = process.env.HOME;
  const oldKithHome = process.env.KITH_HOME;
  const oldStateDir = process.env.KITH_STATE_DIR;
  const oldSock = process.env.KITH_SOCKET;
  process.env.HOME = home;
  process.env.KITH_HOME = home;
  process.env.KITH_STATE_DIR = path.join(home, '.local/share/kith');
  process.env.KITH_SOCKET = sockPath;

  const events = {
    registered: [],
    unregistered: [],
    output: '',
    bar: { text: '', tooltip: '', backgroundColor: undefined, accessibilityInformation: undefined },
    commands: new Map(),
    executed: [],
    webviewProvider: null,
    postedMessages: [],
    decorationProvider: null,
    decorationFires: 0,
    configListeners: [],
  };
  let fleetDecorations = options.fleetDecorations !== false;
  let configuredBin = options.badBinary ? path.join(temp, 'missing-kith') : kithBin;

  class Disposable {
    constructor(fn = () => {}) { this.fn = fn; }
    dispose() { this.fn(); }
  }
  class Emitter {
    constructor() {
      this._listeners = [];
      this.event = (fn) => {
        this._listeners.push(fn);
        return new Disposable(() => { this._listeners = this._listeners.filter((l) => l !== fn); });
      };
    }
    fire(v) { for (const fn of this._listeners) fn(v); }
    dispose() { this._listeners = []; }
  }
  class ThemeIcon { constructor(id, color) { this.id = id; this.color = color; } }
  class ThemeColor { constructor(id) { this.id = id; } }
  const Uri = { file: (p) => ({ scheme: 'file', fsPath: p }) };

  const config = {
    get: (key, fallback) =>
      key === 'mcp.enabled' ? true
        : key === 'fleetDecorations' ? fleetDecorations
        : fallback,
    inspect: (key) => ({ globalValue: key === 'binaryPath' ? configuredBin : undefined }),
  };

  const vscode = {
    Disposable,
    EventEmitter: Emitter,
    StatusBarAlignment: { Left: 1 },
    Uri,
    window: {
      createOutputChannel: () => ({ replace: (t) => { events.output = t; }, show() {}, dispose() {} }),
      createStatusBarItem: () => ({
        set text(v) { events.bar.text = v; },
        get text() { return events.bar.text; },
        set tooltip(v) { events.bar.tooltip = v; },
        set backgroundColor(v) { events.bar.backgroundColor = v; },
        set command(v) { events.bar.command = v; },
        set accessibilityInformation(v) { events.bar.accessibilityInformation = v; },
        get accessibilityInformation() { return events.bar.accessibilityInformation; },
        show() {},
        dispose() {},
      }),
      showWarningMessage: async (_msg, _opts, action) => (options.confirmAction === false ? undefined : action),
      showInformationMessage: async () => undefined,
      registerWebviewViewProvider: (id, provider, opts) => {
        events.webviewProvider = { id, provider, opts };
        return new Disposable();
      },
      registerFileDecorationProvider: (provider) => {
        events.decorationProvider = provider;
        provider.onDidChangeFileDecorations(() => { events.decorationFires++; });
        return new Disposable();
      },
    },
    workspace: {
      isTrusted: options.trusted !== false,
      workspaceFolders: [{ uri: { scheme: 'file', fsPath: root } }],
      getConfiguration: () => config,
      onDidChangeWorkspaceFolders: () => new Disposable(),
      onDidGrantWorkspaceTrust: () => new Disposable(),
      onDidChangeConfiguration: (fn) => { events.configListeners.push(fn); return new Disposable(); },
    },
    commands: {
      registerCommand: (name, fn) => { events.commands.set(name, fn); return new Disposable(); },
      executeCommand: async (name, ...args) => { events.executed.push({ name, args }); return undefined; },
    },
    ThemeIcon,
    ThemeColor,
    lm: {
      registerMcpServerDefinitionProvider: (id, provider) => {
        events.registered.push({ id, provider });
        return new Disposable(() => events.unregistered.push(id));
      },
      mcpServerDefinitions: [],
    },
    McpStdioServerDefinition: class {
      constructor(label, command, args, env, version) {
        Object.assign(this, { label, command, args, env, version });
      }
    },
  };

  const setFleetDecorations = (enabled) => {
    fleetDecorations = enabled;
    for (const fn of events.configListeners) fn({ affectsConfiguration: (k) => k === 'kith.fleetDecorations' });
  };

  const setBinaryPath = (nextBin) => {
    configuredBin = nextBin;
    for (const fn of events.configListeners) fn({ affectsConfiguration: (k) => k === 'kith.binaryPath' });
  };

  if (options.cursor) {
    vscode.cursor = {
      mcp: {
        registerServer: (c) => events.registered.push(c),
        unregisterServer: (n) => events.unregistered.push(n),
      },
    };
  }

  const ctx = {
    extensionPath: base,
    asAbsolutePath: (p) => path.join(base, p),
    subscriptions: [],
    extension: { packageJSON: { version: require('../package.json').version } },
  };

  if (options.manual) {
    const dir = path.join(root, options.cursor ? '.cursor' : '.vscode');
    fs.mkdirSync(dir);
    fs.writeFileSync(path.join(dir, 'mcp.json'), '{ // preserve comment\n "servers":{"kith":{"command":"custom"},"peer":{"env":{"TOKEN":"fixture-private"}}}\n}');
  }
  if (options.workspaceConfig) {
    const file = path.join(temp, 'existing.code-workspace');
    fs.writeFileSync(file, '{"mcp":{"servers":{"Kith":null}},"folders":[]}');
    vscode.workspace.workspaceFile = { scheme: 'file', fsPath: file };
  }
  if (options.malformed) {
    const dir = path.join(root, '.vscode');
    fs.mkdirSync(dir);
    fs.writeFileSync(path.join(dir, 'mcp.json'), '{"servers":{"kith":{"env":{"TOKEN":"fixture-private"}}}');
  }

  const load = Module._load;
  Module._load = function (request, ...args) {
    return request === 'vscode' ? vscode : load.call(this, request, ...args);
  };
  delete require.cache[require.resolve('../dist/extension.cjs')];
  let api;
  try {
    api = require('../dist/extension.cjs').activate(ctx);
  } finally {
    Module._load = load;
  }
  try {
    await api.ready;
  } catch (error) {
    await close();
    throw error;
  }

  async function shutdownDaemon(socketFile) {
    if (!fs.existsSync(socketFile)) return;
    await new Promise((resolve) => {
      const timer = setTimeout(resolve, 1000);
      const sock = net.createConnection(socketFile);
      const done = () => {
        clearTimeout(timer);
        sock.destroy();
        resolve();
      };
      sock.once('error', done);
      sock.once('close', done);
      sock.once('data', done);
      sock.once('connect', () => {
        sock.write('{"method":"shutdown"}\n');
      });
    });
    const deadline = Date.now() + 1000;
    while (fs.existsSync(socketFile) && Date.now() < deadline) {
      await new Promise((r) => setTimeout(r, 20));
    }
  }

  async function close() {
    for (const item of ctx.subscriptions.reverse()) item.dispose();
    await shutdownDaemon(sockPath);
    if (oldHome === undefined) delete process.env.HOME; else process.env.HOME = oldHome;
    if (oldKithHome === undefined) delete process.env.KITH_HOME; else process.env.KITH_HOME = oldKithHome;
    if (oldStateDir === undefined) delete process.env.KITH_STATE_DIR; else process.env.KITH_STATE_DIR = oldStateDir;
    if (oldSock === undefined) delete process.env.KITH_SOCKET; else process.env.KITH_SOCKET = oldSock;
    fs.rmSync(temp, { recursive: true, force: true });
    fs.rmSync(sockDir, { recursive: true, force: true });
  }

  return { root, home, sockPath, events, api, close, setFleetDecorations, setBinaryPath };
}

test('VS Code registration uses the native Go kith binary without creating repo-local state', async () => {
  const f = await fixture();
  try {
    assert.equal(f.events.registered.length, 1);
    const r = f.events.registered[0];
    assert.equal(r.id, 'kith.editor');
    const [d] = await r.provider.provideMcpServerDefinitions();
    assert.equal(d.command, fs.realpathSync(kithBin));
    assert.deepEqual(d.args, ['mcp']);
    assert.equal(f.api.getSnapshot().complete, true);
    assert.equal(fs.existsSync(path.join(f.root, '.coord/state.db')), false);
    assert.equal(f.events.output.includes('\u2014'), false, 'Output must not contain em dashes');
    assert.equal(f.events.commands.has('kith.installGlobal'), true);
  } finally {
    await f.close();
  }
});

test('Cursor uses its native MCP API and cleans up on dispose', async () => {
  const f = await fixture({ cursor: true });
  try {
    assert.equal(f.events.registered[0].name, 'kith-editor');
    assert.equal(fs.existsSync(path.join(f.root, '.cursor/mcp.json')), false);
  } finally {
    await f.close();
  }
  assert.deepEqual(f.events.unregistered, ['kith-editor']);
});

test('preserves commented/custom existing MCP configuration and avoids duplicates', async () => {
  const f = await fixture({ manual: true });
  try {
    assert.equal(f.events.registered.length, 0);
    assert.match(f.api.getRegistration(), /Existing Kith configuration preserved/);
    const text = fs.readFileSync(path.join(f.root, '.vscode/mcp.json'), 'utf8');
    assert.match(text, /preserve comment/);
    assert.match(text, /fixture-private/);
  } finally {
    await f.close();
  }
});

test('untrusted workspaces and missing Kith binary never report a clean verdict', async () => {
  for (const options of [{ trusted: false }, { badBinary: true }]) {
    const f = await fixture(options);
    try {
      assert.equal(f.events.registered.length, 0);
      assert.equal(f.api.getSnapshot().complete, false);
    } finally {
      await f.close();
    }
  }
});

test('preserves workspace-file MCP entries and refuses registration over malformed config', async () => {
  for (const options of [{ workspaceConfig: true }, { malformed: true }]) {
    const f = await fixture(options);
    try {
      assert.equal(f.events.registered.length, 0);
      assert.match(f.api.getRegistration(), options.malformed ? /cannot be read/ : /Existing Kith configuration preserved/);
    } finally {
      await f.close();
    }
  }
});

test('Fleet sidebar, Explorer badges, Audit, Doctor, and Release Session work end-to-end against Go daemon', async () => {
  const f = await fixture();
  try {
    // Register a live session and claim via the Go binary directly.
    execFileSync(kithBin, ['claim', '--repo', f.root, '--session', 'claude-auth', 'work.mjs', 'symbol:src/api.ts#handler'], {
      env: process.env,
      encoding: 'utf8',
    });

    const fleet = await f.events.commands.get('kith.showFleet')();
    assert.equal(fleet.length, 1);
    assert.equal(fleet[0].state, 'ready');
    assert.equal(fleet[0].agents.length, 1);
    assert.equal(fleet[0].locks.length, 2);

    let renderedHtml = '';
    let messageHandler = null;
    const mockView = {
      visible: true,
      webview: {
        options: {},
        set html(v) { renderedHtml = v; },
        get html() { return renderedHtml; },
        postMessage: (m) => { f.events.postedMessages.push(m); return Promise.resolve(true); },
        onDidReceiveMessage: (fn) => { messageHandler = fn; return { dispose() {} }; },
      },
      onDidChangeVisibility: () => ({ dispose() {} }),
      onDidDispose: () => ({ dispose() {} }),
    };
    f.events.webviewProvider.provider.resolveWebviewView(mockView);
    assert.match(renderedHtml, /Content-Security-Policy/);
    assert.equal(renderedHtml.includes('\u2014'), false, 'Webview must not contain em dashes');
    assert.equal(renderedHtml.includes('\u2013'), false, 'Webview must not contain en dashes');

    const payload = f.events.webviewProvider.provider.getPayload();
    assert.equal(payload.repos[0].agents.length, 1);
    const agent = payload.repos[0].agents[0];
    assert.equal(agent.claims.length, 2);

    const claimDec = f.events.decorationProvider.provideFileDecoration({ scheme: 'file', fsPath: path.join(f.root, 'work.mjs') });
    assert.ok(claimDec?.badge, 'Expected Explorer claim badge on work.mjs');
    const symbolDec = f.events.decorationProvider.provideFileDecoration({ scheme: 'file', fsPath: path.join(f.root, 'src/api.ts') });
    assert.ok(symbolDec?.badge, 'Expected Explorer claim badge on symbol lock');

    const firesBefore = f.events.decorationFires;
    f.setFleetDecorations(false);
    assert.ok(f.events.decorationFires > firesBefore);
    assert.equal(f.events.decorationProvider.provideFileDecoration({ scheme: 'file', fsPath: path.join(f.root, 'work.mjs') }), undefined);

    // Run Audit & Doctor against Go daemon.
    const audits = await f.events.commands.get('kith.runAudit')();
    assert.equal(audits.length, 1);
    const doctors = await f.events.commands.get('kith.runDoctor')();
    assert.equal(doctors.length, 1);
    assert.equal(doctors[0].ok, true);

    // Release Session via sidebar action clears the session from the Go daemon.
    await messageHandler({ type: 'releaseAgent', repoRoot: f.root, agentId: agent.id, displayName: agent.displayName });
    assert.equal(f.events.webviewProvider.provider.getPayload().repos[0].agents.length, 0);
  } finally {
    await f.close();
  }
});

test('Session states classify blocked, ready for review, working, and idle truthfully and sort blocked first', async () => {
  const vscodeStub = {
    Disposable: class { dispose() {} },
    EventEmitter: class { event = () => {}; fire() {}; dispose() {} },
    ThemeColor: class { constructor(id) { this.id = id; } },
    workspace: { getConfiguration: () => ({ get: (_k, d) => d }) },
  };
  const load = Module._load;
  Module._load = function (request, ...args) {
    return request === 'vscode' ? vscodeStub : load.call(this, request, ...args);
  };
  delete require.cache[require.resolve('../dist/extension.cjs')];
  let mod;
  try { mod = require('../dist/extension.cjs'); } finally { Module._load = load; }

  const now = 1_700_000_000_000;
  const quietTs = now - mod.ACTIVE_ACTIVITY_WINDOW_MS - 60_000;
  const recentTs = now - 90_000;
  const repoRoot = '/tmp/kith-state-test';
  const vm = mod.buildFleetViewModel({
    root: repoRoot,
    state: 'ready',
    workflowMode: 'worktrees',
    observedAt: now,
    agents: [
      { id: 'codex-idle', client: 'codex', status: 'active', pid: 101, last_heartbeat_at: quietTs, lease_expires_at: now + 600_000 },
      { id: 'claude-working', client: 'claude', status: 'active', pid: 102, last_heartbeat_at: recentTs, lease_expires_at: now + 600_000 },
      { id: 'claude-mergefail', client: 'claude', status: 'active', pid: 105, branch: 'kith/merge-fail', last_heartbeat_at: recentTs, lease_expires_at: now + 600_000 },
    ],
    locks: [{ owner_agent_id: 'claude-working', pattern: 'src/auth.ts', mode: 'exclusive', expires_at: now + 600_000 }],
    conflicts: [],
    mergeQueue: [{ agent_id: 'claude-mergefail', branch: 'kith/merge-fail', status: 'failed', diagnostics_output: 'tests failed' }],
    resources: [],
    tasks: [{ id: 't-1', title: 'Wire auth', status: 'active', owner_agent_id: 'claude-working' }],
    worktrees: [],
  });
  assert.deepEqual(
    vm.agents.map((a) => [a.id, a.sessionState]),
    [
      ['claude-mergefail', 'blocked'],
      ['claude-working', 'working'],
      ['codex-idle', 'idle'],
    ]
  );
  const html = mod.renderWebviewShell({
    trusted: true,
    hasWorkspace: true,
    initialized: true,
    error: null,
    mcpStatus: 'Ready',
    setup: { claudeHooks: true, cursorHooks: true, autostart: false },
    repos: [vm],
    selectedRepo: repoRoot,
    diagnostic: null,
    updatedAt: now,
    busyAction: null,
  });
  assert.equal(html.includes('\u2014'), false, 'Webview HTML must not contain em dashes');
  assert.equal(html.includes('@keyframes'), false, 'Webview styles must not use decorative pulse animations');
  assert.match(html, /role="status"[^>]*aria-live="polite"/, 'Webview must expose polite live region');
  assert.match(html, /role="alert"[^>]*aria-live="assertive"/, 'Webview must expose assertive alert region');
  assert.match(html, /<main id="root"/, 'Webview must use main landmark');
  assert.match(html, /@media \(forced-colors: active\)/, 'Webview styles must support forced-colors');
  assert.match(html, /var\(--vscode-font-size/, 'Webview styles must respect VS Code font size');
  assert.match(html, /min-height:\s*24px/, 'Buttons must meet 24px minimum target size');
});

test('openClaimFile blocks symlink escape and untrusted roots; unchanged polls skip rebuilds; binaryPath recovers', async () => {
  const f = await fixture({ badBinary: true });
  try {
    // Missing binary must surface error in sidebar payload and status bar accessibility label.
    assert.ok(f.events.webviewProvider.provider.getPayload().error, 'Expected startup error in sidebar payload');
    assert.match(f.events.bar.accessibilityInformation?.label ?? '', /Kith error|unavailable/i);

    // Updating kith.binaryPath clears the failed lookup cache and recovers without reload.
    f.setBinaryPath(kithBin);
    await f.api.refresh();
    assert.equal(f.api.getSnapshot().complete, true);
    assert.equal(f.events.webviewProvider.provider.getPayload().error, null);

    // Wire a mock visible webview and verify unchanged refresh does not re-post state or re-fire decorations.
    let messageHandler = null;
    const mockView = {
      visible: true,
      webview: {
        options: {},
        html: '',
        postMessage: (m) => { f.events.postedMessages.push(m); return Promise.resolve(true); },
        onDidReceiveMessage: (fn) => { messageHandler = fn; return { dispose() {} }; },
      },
      onDidChangeVisibility: () => ({ dispose() {} }),
      onDidDispose: () => ({ dispose() {} }),
    };
    f.events.webviewProvider.provider.resolveWebviewView(mockView);
    const postsBefore = f.events.postedMessages.length;
    const decsBefore = f.events.decorationFires;
    await f.api.refresh();
    assert.equal(f.events.postedMessages.length, postsBefore, 'Unchanged poll must not re-post webview state');
    assert.equal(f.events.decorationFires, decsBefore, 'Unchanged poll must not re-invalidate decorations');

    // Create an outside secret file and a symlink inside the repo pointing to it.
    const outsideDir = fs.mkdtempSync(path.join(os.tmpdir(), 'kith-outside-'));
    const secretFile = path.join(outsideDir, 'secret.txt');
    fs.writeFileSync(secretFile, 'top-secret\n');
    const linkPath = path.join(f.root, 'escape-link.txt');
    fs.symlinkSync(secretFile, linkPath);
    try {
      // Symlink escape must be refused.
      await messageHandler({ type: 'openFile', repoRoot: f.root, pattern: 'escape-link.txt' });
      // Arbitrary root outside workspace must be refused.
      await messageHandler({ type: 'openFile', repoRoot: outsideDir, pattern: 'secret.txt' });
      assert.equal(f.events.executed.filter((e) => e.name === 'vscode.open').length, 0, 'Must block symlink and arbitrary-root opens');

      // Legitimate in-repo file opens normally.
      await messageHandler({ type: 'openFile', repoRoot: f.root, pattern: 'work.mjs' });
      assert.equal(f.events.executed.filter((e) => e.name === 'vscode.open').length, 1);
    } finally {
      fs.rmSync(outsideDir, { recursive: true, force: true });
    }
  } finally {
    await f.close();
  }
});

test('Sidebar buttons are named by what they show, and error text is readable in light and dark themes', () => {
  const view = fs.readFileSync(path.join(base, 'src/webview.ts'), 'utf8');
  for (const shown of ["esc(row.file) + ' ' + esc(row.count) + 'x ", "esc((c.dirPath || '') + c.fileName) + ' ' + esc(c.severity)"]) {
    assert.ok(view.includes(`aria-label="' + ${shown}`), `no button name starts with what it shows: ${shown}`);
  }

  const css = fs.readFileSync(path.join(base, 'src/webview-styles.ts'), 'utf8');
  assert.doesNotMatch(css, /[^-]color: var\(--k-error\)/, 'text uses --k-error-text');
  const share = Number(/--k-error-text: color-mix\(in srgb, var\(--k-error\) (\d+)%, var\(--k-fg\)\)/.exec(css)[1]) / 100;
  const rgb = (hex) => [1, 3, 5].map((i) => parseInt(hex.slice(i, i + 2), 16));
  const light = (c) => {
    const [r, g, b] = c.map((v) => (v / 255 <= 0.04045 ? v / 255 / 12.92 : ((v / 255 + 0.055) / 1.055) ** 2.4));
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  };
  const contrast = (a, b) => (Math.max(light(a), light(b)) + 0.05) / (Math.min(light(a), light(b)) + 0.05);
  // Error color, text color and sidebar background, including a pale red on a light sidebar.
  for (const [name, error, text, back] of [
    ['light', '#F85149', '#3B3B3B', '#F8F8F8'],
    ['older light', '#A1260D', '#616161', '#F3F3F3'],
    ['dark', '#F85149', '#CCCCCC', '#181818'],
    ['older dark', '#F48771', '#CCCCCC', '#252526'],
  ]) {
    const mixed = rgb(error).map((v, i) => v * share + rgb(text)[i] * (1 - share));
    assert.ok(contrast(mixed, rgb(back)) >= 4.5, `${name}: ${contrast(mixed, rgb(back)).toFixed(2)}`);
  }
});

test('README links work on the store pages, not only inside the repository', () => {
  // vsce resolves relative links from the repository root, which breaks them for this subfolder.
  const readme = fs.readFileSync(path.join(base, 'README.md'), 'utf8');
  const links = [...readme.matchAll(/\]\(([^)\s]+)/g)].map((match) => match[1]);
  assert.ok(links.length > 0);
  assert.deepEqual(links.filter((link) => !/^(https:\/\/|#)/.test(link)), []);
});
