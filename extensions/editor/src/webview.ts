import crypto from 'node:crypto';
import * as vscode from 'vscode';
import {
  buildFleetViewModel,
  type FleetSnapshot,
  type FleetViewModelRepo,
  type SetupStatus,
} from './fleet';
import { WEBVIEW_STYLES } from './webview-styles';

export interface DiagnosticPanelState {
  kind: 'audit' | 'doctor';
  repoRoot: string;
  generatedAt: number;
  data: Record<string, any>;
}

export interface SidebarPayload {
  trusted: boolean;
  hasWorkspace: boolean;
  mcpStatus: string;
  setup: SetupStatus;
  repos: FleetViewModelRepo[];
  selectedRepo: string | null;
  diagnostic: DiagnosticPanelState | null;
  updatedAt: number;
  busyAction: string | null;
}

export type SidebarMessage =
  | { type: 'ready' }
  | { type: 'selectRepo'; repoRoot: string }
  | { type: 'openFile'; repoRoot: string; pattern: string }
  | { type: 'releaseAgent'; repoRoot: string; agentId: string; displayName: string }
  | { type: 'clearConflicts'; repoRoot: string }
  | { type: 'runRepair'; repoRoot?: string }
  | { type: 'runAudit'; repoRoot?: string }
  | { type: 'runDoctor'; repoRoot?: string }
  | { type: 'runGc'; repoRoot?: string }
  | { type: 'installGlobal' }
  | { type: 'refresh' }
  | { type: 'showDetails' }
  | { type: 'dismissPanel' };

export interface SidebarHandlers {
  onOpenFile(repoRoot: string, pattern: string): Promise<unknown> | unknown;
  onReleaseAgent(repoRoot: string, agentId: string, displayName: string): Promise<unknown> | unknown;
  onClearConflicts(repoRoot: string): Promise<unknown> | unknown;
  onRunRepair(repoRoot?: string): Promise<unknown> | unknown;
  onRunAudit(repoRoot?: string): Promise<unknown> | unknown;
  onRunDoctor(repoRoot?: string): Promise<unknown> | unknown;
  onRunGc(repoRoot?: string): Promise<unknown> | unknown;
  onInstallGlobal(): Promise<unknown> | unknown;
  onRefresh(): Promise<unknown> | unknown;
  onShowDetails(): Promise<unknown> | unknown;
}

export class FleetWebviewProvider implements vscode.WebviewViewProvider, vscode.Disposable {
  private view: vscode.WebviewView | undefined;
  private disposables: vscode.Disposable[] = [];
  private payload: SidebarPayload = {
    trusted: false,
    hasWorkspace: false,
    mcpStatus: 'Initializing...',
    setup: { claudeHooks: false, cursorHooks: false, autostart: false },
    repos: [],
    selectedRepo: null,
    diagnostic: null,
    updatedAt: Date.now(),
    busyAction: null,
  };

  constructor(private readonly handlers: SidebarHandlers) {}

  resolveWebviewView(webviewView: vscode.WebviewView): void {
    this.view = webviewView;
    webviewView.webview.options = { enableScripts: true };
    webviewView.webview.html = renderWebviewShell(this.payload);

    const msgSub = webviewView.webview.onDidReceiveMessage((msg: SidebarMessage) => this.handleMessage(msg));
    const visSub = webviewView.onDidChangeVisibility(() => {
      if (webviewView.visible) this.postState();
    });
    const dispSub = webviewView.onDidDispose(() => {
      if (this.view === webviewView) this.view = undefined;
    });
    this.disposables.push(msgSub, visSub, dispSub);
  }

  getPayload(): SidebarPayload {
    return this.payload;
  }

  update(params: {
    trusted: boolean;
    hasWorkspace: boolean;
    mcpStatus: string;
    setup: SetupStatus;
    snapshots: FleetSnapshot[];
  }): void {
    const repos = params.snapshots.map((snapshot) => buildFleetViewModel(snapshot));
    const selectedStillPresent =
      this.payload.selectedRepo && repos.some((repo) => repo.root === this.payload.selectedRepo);
    this.payload = {
      ...this.payload,
      trusted: params.trusted,
      hasWorkspace: params.hasWorkspace,
      mcpStatus: params.mcpStatus,
      setup: params.setup,
      repos,
      selectedRepo: selectedStillPresent ? this.payload.selectedRepo : (repos[0]?.root ?? null),
      updatedAt: Date.now(),
    };
    this.postState();
  }

  setDiagnostic(diagnostic: DiagnosticPanelState | null): void {
    this.payload = { ...this.payload, diagnostic, busyAction: null };
    this.postState();
  }

  setBusy(action: string | null): void {
    this.payload = { ...this.payload, busyAction: action };
    this.postState();
  }

  async handleMessage(msg: SidebarMessage): Promise<void> {
    if (!msg || typeof msg !== 'object') return;
    switch (msg.type) {
      case 'ready':
        this.postState();
        return;
      case 'selectRepo':
        if (typeof msg.repoRoot === 'string') {
          this.payload = { ...this.payload, selectedRepo: msg.repoRoot };
          this.postState();
        }
        return;
      case 'dismissPanel':
        this.setDiagnostic(null);
        return;
      case 'openFile':
        await this.handlers.onOpenFile(msg.repoRoot, msg.pattern);
        return;
      case 'releaseAgent':
        await this.handlers.onReleaseAgent(msg.repoRoot, msg.agentId, msg.displayName);
        return;
      case 'clearConflicts':
        await this.handlers.onClearConflicts(msg.repoRoot);
        return;
      case 'runRepair':
        await this.handlers.onRunRepair(msg.repoRoot ?? this.payload.selectedRepo ?? undefined);
        return;
      case 'runAudit':
        await this.handlers.onRunAudit(msg.repoRoot ?? this.payload.selectedRepo ?? undefined);
        return;
      case 'runDoctor':
        await this.handlers.onRunDoctor(msg.repoRoot ?? this.payload.selectedRepo ?? undefined);
        return;
      case 'runGc':
        await this.handlers.onRunGc(msg.repoRoot ?? this.payload.selectedRepo ?? undefined);
        return;
      case 'installGlobal':
        await this.handlers.onInstallGlobal();
        return;
      case 'refresh':
        await this.handlers.onRefresh();
        return;
      case 'showDetails':
        await this.handlers.onShowDetails();
        return;
    }
  }

  private postState(): void {
    if (!this.view) return;
    void this.view.webview.postMessage({ type: 'state', payload: this.payload });
  }

  dispose(): void {
    for (const disposable of this.disposables) disposable.dispose();
    this.disposables = [];
    this.view = undefined;
  }
}

export function renderWebviewShell(initialPayload: SidebarPayload): string {
  const nonce = crypto.randomBytes(16).toString('hex');
  const initialJson = JSON.stringify(initialPayload).replace(/</g, '\\u003c');

  return `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="UTF-8" />
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'nonce-${nonce}';" />
<meta name="viewport" content="width=device-width, initial-scale=1.0" />
<title>Kith</title>
<style>${WEBVIEW_STYLES}</style>
</head>
<body>
  <div id="root" class="app"></div>
  <script nonce="${nonce}">
    const vscode = acquireVsCodeApi();
    let state = ${initialJson};

    function esc(value) {
      return String(value ?? '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
    }

    function colorClass(colorId) {
      if (colorId === 'charts.purple') return 'c-purple';
      if (colorId === 'charts.orange') return 'c-orange';
      if (colorId === 'charts.green') return 'c-green';
      if (colorId === 'charts.yellow') return 'c-yellow';
      if (colorId === 'charts.red') return 'c-red';
      return 'c-blue';
    }

    function relTime(ts, now) {
      if (typeof ts !== 'number' || !Number.isFinite(ts) || ts <= 0) return '';
      const sec = Math.max(0, Math.floor((now - ts) / 1000));
      if (sec < 60) return 'now';
      const min = Math.floor(sec / 60);
      if (min < 60) return min + 'm';
      const hr = Math.floor(min / 60);
      if (hr < 24) return hr + 'h';
      return Math.floor(hr / 24) + 'd';
    }

    function fmtClock(ts) {
      try {
        return new Date(ts).toLocaleTimeString([], { hour: '2-digit', minute: '2-digit', second: '2-digit' });
      } catch {
        return '';
      }
    }

    const GLYPH = {
      ok: '<span class="glyph c-green"><svg width="11" height="11" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 8.5 6.5 11.5 12.5 4.5"/></svg></span>',
      fail: '<span class="glyph c-red"><svg width="11" height="11" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"><line x1="4" y1="4" x2="12" y2="12"/><line x1="12" y1="4" x2="4" y2="12"/></svg></span>',
      off: '<span class="glyph muted"><svg width="11" height="11" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><line x1="4" y1="8" x2="12" y2="8"/></svg></span>',
      file: '<span class="file-icon"><svg width="11" height="11" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M9.5 2H4a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1V5.5L9.5 2z"/><polyline points="9.5 2 9.5 5.5 13 5.5"/></svg></span>',
    };

    function fmtDoctorDetail(detail) {
      const text = String(detail || '');
      if (text.length <= 200) return text;
      const parts = text.split('; ').filter(Boolean);
      if (parts.length > 2) {
        const tail = parts[parts.length - 1];
        const first = parts[0].replace(/\\s*\\([^)]+\\)/g, '');
        const tailSentence = tail.includes('. ') ? tail.slice(tail.indexOf('. ') + 2) : '';
        return first + ' (+' + (parts.length - 1) + ' more).' + (tailSentence ? ' ' + tailSentence : ' Open Details log for full paths.');
      }
      return text.slice(0, 197) + '...';
    }

    function renderDiagnostic(diag) {
      if (!diag) return '';
      if (diag.kind === 'audit') {
        const d = diag.data || {};
        const c = d.coordination || {};
        const g = d.git || {};
        const hotConflicts = Array.isArray(c.topConflictFiles) ? c.topConflictFiles.slice(0, 5) : [];
        const crossBranch = Array.isArray(g.crossBranchFiles) ? g.crossBranchFiles.slice(0, 5) : [];
        const hotHtml = hotConflicts.length
          ? '<div class="subhead">Hottest conflict files</div><div class="row-list">' +
            hotConflicts.map(row =>
              '<button class="row-btn" data-action="openFile" data-repo="' + esc(diag.repoRoot) + '" data-pattern="' + esc(row.file) + '">' +
                '<span class="mono truncate">' + esc(row.file) + '</span>' +
                '<span class="num-col c-red">' + esc(row.count) + 'x</span>' +
              '</button>'
            ).join('') + '</div>'
          : '';
        const crossHtml = crossBranch.length
          ? '<div class="subhead">Cross-branch overlap</div><div class="row-list">' +
            crossBranch.map(row =>
              '<button class="row-stack-btn" data-action="openFile" data-repo="' + esc(diag.repoRoot) + '" data-pattern="' + esc(row.file) + '">' +
                '<span class="mono truncate">' + esc(row.file) + '</span>' +
                '<span class="muted truncate">' + esc((row.branches || []).slice(0, 3).join(', ')) + '</span>' +
              '</button>'
            ).join('') + '</div>'
          : '';
        return (
          '<div class="section">' +
            '<div class="section-head">' +
              '<span class="section-title">Audit <span class="num">' + esc(d.windowDays || 14) + 'd</span></span>' +
              '<button class="quiet-action" data-action="dismissPanel">Close</button>' +
            '</div>' +
            '<div class="stat-strip">' +
              '<div><div class="stat-val">' + esc(c.eventCount ?? 0) + '</div><div class="stat-lbl">Events</div></div>' +
              '<div><div class="stat-val">' + esc(c.deniedClaims ?? 0) + '</div><div class="stat-lbl">Blocked</div></div>' +
              '<div><div class="stat-val">' + esc(c.conflicts ?? 0) + '</div><div class="stat-lbl">Conflicts</div></div>' +
              '<div><div class="stat-val">' + esc(g.commits ?? 0) + '</div><div class="stat-lbl">Commits</div></div>' +
            '</div>' +
            hotHtml +
            crossHtml +
          '</div>'
        );
      }

      const d = diag.data || {};
      const checks = (Array.isArray(d.checks) ? [...d.checks] : []).sort((a, b) => Number(Boolean(a.ok)) - Number(Boolean(b.ok)));
      return (
        '<div class="section">' +
          '<div class="section-head">' +
            '<span class="section-title">Health Check <span class="num">' + (d.ok ? 'OK' : 'Issues') + '</span></span>' +
            '<button class="quiet-action" data-action="dismissPanel">Close</button>' +
          '</div>' +
          '<div class="row-list">' +
            checks.map(chk =>
              '<div class="doctor-row">' +
                '<div class="doctor-top">' +
                  (chk.ok ? GLYPH.ok : GLYPH.fail) +
                  '<span>' + esc(chk.name) + '</span>' +
                '</div>' +
                '<div class="doctor-desc" title="' + esc(chk.detail || '') + '">' + esc(fmtDoctorDetail(chk.detail || (chk.ok ? 'OK' : 'Failed'))) + '</div>' +
              '</div>'
            ).join('') +
          '</div>' +
        '</div>'
      );
    }

    function renderRepo(repo) {
      const setup = state.setup || {};
      const hooksActive = Boolean(setup.claudeHooks || setup.cursorHooks);
      const advisories = Array.isArray(repo.healthAdvisories) ? repo.healthAdvisories : [];
      const now = repo.observedAt || Date.now();
      const blockedCount = repo.agents.filter(a => a.sessionState === 'blocked').length;
      const workingCount = repo.agents.filter(a => a.sessionState === 'working').length;
      const readyCount = repo.agents.filter(a => a.sessionState === 'ready').length;
      let statusCls = 'st-muted';
      let statusLabel = 'Watching';
      if (repo.error || repo.state === 'unavailable') {
        statusCls = 'st-warn';
        statusLabel = 'Needs repair';
      } else if (repo.conflicts.length > 0) {
        statusCls = 'st-conflict';
        statusLabel = repo.conflicts.length + (repo.conflicts.length === 1 ? ' conflict' : ' conflicts');
      } else if (blockedCount > 0 || repo.failedMerges.length > 0) {
        statusCls = 'st-conflict';
        statusLabel = (blockedCount || repo.failedMerges.length) + ' blocked';
      } else if (workingCount > 0) {
        statusCls = 'st-active';
        statusLabel = workingCount + ' working';
      } else if (readyCount > 0) {
        statusCls = 'st-ok';
        statusLabel = readyCount + ' ready';
      } else if (repo.agents.length > 0) {
        statusCls = 'st-muted';
        statusLabel = repo.agents.length + ' idle';
      } else if (advisories.length > 0) {
        statusCls = 'st-warn';
        statusLabel = 'Warning';
      } else if (hooksActive) {
        statusCls = 'st-ok';
        statusLabel = 'Protected';
      } else {
        statusCls = 'st-warn';
        statusLabel = 'Setup needed';
      }

      const parts = [];

      parts.push(
        '<div class="repo-bar">' +
          '<div class="repo-left">' +
            '<span class="repo-name" title="' + esc(repo.root) + '">' + esc(repo.name) + '</span>' +
            '<span class="repo-mode">' + (repo.workflowMode === 'main' ? 'main' : 'worktrees') + '</span>' +
          '</div>' +
          '<span class="status-text ' + statusCls + '">' + esc(statusLabel) + '</span>' +
        '</div>'
      );

      if (repo.error || repo.state === 'unavailable') {
        parts.push(
          '<div class="section warn-section">' +
            '<div class="section-head">' +
              '<span class="section-title warn">State needs repair</span>' +
              '<button class="text-link" data-action="runRepair" data-repo="' + esc(repo.root) + '">Repair state</button>' +
            '</div>' +
            '<div class="idle-copy">' + esc(repo.error || 'Coordination database could not be opened safely.') + '</div>' +
          '</div>'
        );
      }

      if (advisories.length > 0) {
        const advHtml = advisories.map(adv => {
          const actionBtn = adv.action === 'repair'
            ? '<button class="text-link" data-action="runRepair" data-repo="' + esc(repo.root) + '">Repair now</button>'
            : adv.action === 'gc'
              ? '<button class="text-link" data-action="runGc" data-repo="' + esc(repo.root) + '">Compact now</button>'
              : '';
          return '<div class="doctor-row"><div class="idle-copy">' + esc(adv.message) + '</div>' + (actionBtn ? '<div class="inline-links">' + actionBtn + '</div>' : '') + '</div>';
        }).join('');
        parts.push(
          '<div class="section warn-section">' +
            '<div class="section-head"><span class="section-title warn">Storage health</span></div>' +
            '<div class="row-list">' + advHtml + '</div>' +
          '</div>'
        );
      }

      if (state.diagnostic && (!state.diagnostic.repoRoot || state.diagnostic.repoRoot === repo.root)) {
        parts.push(renderDiagnostic(state.diagnostic));
      }

      if (repo.conflicts.length > 0) {
        const rows = repo.conflicts.map(c =>
          '<div class="conflict-row">' +
            (c.clickable
              ? '<button class="conflict-file-btn" data-action="openFile" data-repo="' + esc(repo.root) + '" data-pattern="' + esc(c.filePath) + '" title="Open ' + esc(c.filePath) + '">' +
                  '<span class="file-path">' + (c.dirPath ? '<span class="file-dir">' + esc(c.dirPath) + '</span>' : '') + '<span class="file-name">' + esc(c.fileName) + '</span></span>' +
                  '<span class="sev">' + esc(c.severity) + '</span>' +
                '</button>'
              : '<div class="conflict-file-btn">' +
                  '<span class="file-path">' + (c.dirPath ? '<span class="file-dir">' + esc(c.dirPath) + '</span>' : '') + '<span class="file-name">' + esc(c.fileName) + '</span></span>' +
                  '<span class="sev">' + esc(c.severity) + '</span>' +
                '</div>') +
            '<div class="conflict-meta">' +
              '<span class="conflict-peer"><span class="code ' + colorClass(c.agentA.colorId) + '">' + esc(c.agentA.badge) + '</span>' + esc(c.agentA.name) + '</span>' +
              '<span>vs</span>' +
              '<span class="conflict-peer"><span class="code ' + colorClass(c.agentB.colorId) + '">' + esc(c.agentB.badge) + '</span>' + esc(c.agentB.name) + '</span>' +
            '</div>' +
          '</div>'
        ).join('');

        parts.push(
          '<div class="section conflict-section">' +
            '<div class="section-head">' +
              '<span class="section-title danger">Conflicts <span class="num">' + repo.conflicts.length + '</span></span>' +
              '<button class="quiet-action" data-action="clearConflicts" data-repo="' + esc(repo.root) + '">Clear stale</button>' +
            '</div>' +
            rows +
          '</div>'
        );
      }

      if (repo.failedMerges.length > 0) {
        parts.push(
          '<div class="section">' +
            '<div class="section-head"><span class="section-title danger">Failed Integrations <span class="num">' + repo.failedMerges.length + '</span></span></div>' +
            '<div class="row-list">' +
              repo.failedMerges.map(m =>
                '<div class="doctor-row">' +
                  '<div class="mono">' + esc(m.branch) + '</div>' +
                  (m.summary ? '<div class="muted">' + esc(m.summary) + '</div>' : '') +
                '</div>'
              ).join('') +
            '</div>' +
          '</div>'
        );
      }

      if (repo.agents.length > 0) {
        const agentRows = repo.agents.map(a => {
          const items = a.claims.length ? a.claims : a.recentFiles;
          const filesHtml = items.length
            ? '<div class="file-list">' + items.map(item => {
                const label = item.pattern.startsWith('symbol:')
                  ? item.pattern.slice(7)
                  : item.pattern.startsWith('file:')
                    ? item.pattern.slice(5)
                    : item.pattern;
                return item.clickable
                  ? '<button class="file-link" data-action="openFile" data-repo="' + esc(item.openRoot) + '" data-pattern="' + esc(item.pattern) + '" title="Open ' + esc(item.pattern) + '">' + GLYPH.file + '<span class="truncate">' + esc(label) + '</span></button>'
                  : '<span class="file-link static" title="' + esc(item.pattern) + '">' + GLYPH.file + '<span class="truncate">' + esc(label) + '</span></span>';
              }).join('') + '</div>'
            : '';

          const subtitle = a.solo
            ? 'solo'
            : a.subagent
              ? 'subagent'
              : (a.role || '');

          const ageText = relTime(a.lastSeenAt, now);
          const stateCls = a.sessionState === 'blocked'
            ? 'state-blocked'
            : a.sessionState === 'ready'
              ? 'state-ready'
              : a.sessionState === 'working'
                ? 'state-working'
                : 'state-idle';
          const stateLabel = a.stateLabel || 'Idle';
          const stateRow =
            '<div class="agent-state-row">' +
              '<span class="state-badge ' + stateCls + '">' + esc(stateLabel) + '</span>' +
              (a.stateReason ? '<span class="state-reason" title="' + esc(a.stateReason) + '">' + esc(a.stateReason) + '</span>' : '') +
            '</div>';

          return (
            '<div class="agent-item">' +
              '<div class="agent-head">' +
                '<div class="agent-left">' +
                  '<span class="code ' + colorClass(a.colorId) + '">' + esc(a.badge) + '</span>' +
                  '<span class="agent-client">' + esc(a.client) + '</span>' +
                  (subtitle ? '<span class="agent-sub">' + esc(subtitle) + '</span>' : '') +
                '</div>' +
                '<div class="agent-right">' +
                  (ageText ? '<span>' + esc(ageText) + '</span>' : '') +
                  (a.canRelease
                    ? '<button class="quiet-action" data-action="releaseAgent" data-repo="' + esc(repo.root) + '" data-agent="' + esc(a.id) + '" data-name="' + esc(a.displayName) + '" title="Release session and clear file claims">Release</button>'
                    : '') +
                '</div>' +
              '</div>' +
              stateRow +
              (a.taskTitle ? '<div class="agent-task">' + esc(a.taskTitle) + '</div>' : '') +
              (a.branch ? '<div class="agent-branch">' + esc(a.branch) + '</div>' : '') +
              filesHtml +
            '</div>'
          );
        }).join('');

        parts.push(
          '<div class="section">' +
            '<div class="section-head"><span class="section-title">Agents <span class="num">' + repo.agents.length + '</span></span></div>' +
            agentRows +
          '</div>'
        );
      }

      if (repo.agents.length === 0 && repo.conflicts.length === 0 && !repo.error && repo.state !== 'unavailable') {
        parts.push(
          '<div class="section">' +
            '<div class="section-head"><span class="section-title">' + (hooksActive ? 'Protection' : 'Setup') + '</span></div>' +
            '<p class="idle-copy">' + (hooksActive
              ? 'Silent during solo work. Locks overlapping files automatically when 2+ agents run in parallel.'
              : 'Install global hooks so Claude Code and Cursor sessions coordinate automatically.') + '</p>' +
            '<div class="row-list">' +
              '<div class="check-line"><span class="check-name">' + (setup.claudeHooks ? GLYPH.ok : GLYPH.off) + 'Claude Code hooks</span><span class="muted">' + (setup.claudeHooks ? 'Active' : 'Off') + '</span></div>' +
              '<div class="check-line"><span class="check-name">' + (setup.cursorHooks ? GLYPH.ok : GLYPH.off) + 'Cursor hooks</span><span class="muted">' + (setup.cursorHooks ? 'Active' : 'Off') + '</span></div>' +
              '<div class="check-line"><span class="check-name">' + GLYPH.ok + 'MCP server</span><span class="muted">Ready</span></div>' +
            '</div>' +
            (!hooksActive
              ? '<button class="btn-primary" data-action="installGlobal">Install Hooks &amp; Autostart</button>'
              : '<div class="inline-links"><button class="text-link" data-action="runAudit" data-repo="' + esc(repo.root) + '">Run audit</button><button class="text-link" data-action="runDoctor" data-repo="' + esc(repo.root) + '">Health check</button></div>') +
          '</div>'
        );
      }

      if (repo.activeMerges.length > 0) {
        parts.push(
          '<div class="section">' +
            '<div class="section-head"><span class="section-title">Merge Queue <span class="num">' + repo.activeMerges.length + '</span></span></div>' +
            '<div class="row-list">' +
              repo.activeMerges.map(m =>
                '<div class="list-row">' +
                  '<span class="mono truncate">' + esc(m.branch) + '</span>' +
                  '<span class="' + (m.status === 'testing' ? 'c-blue' : 'muted') + '" style="font-size:11px;text-transform:capitalize;flex-shrink:0">' + esc(m.status) + '</span>' +
                '</div>'
              ).join('') +
            '</div>' +
          '</div>'
        );
      }

      if (repo.openTasks.length > 0) {
        parts.push(
          '<div class="section">' +
            '<div class="section-head"><span class="section-title">Tasks <span class="num">' + repo.openTasks.length + '</span></span></div>' +
            '<div class="row-list">' +
              repo.openTasks.map(t =>
                '<div class="list-row">' +
                  '<span class="truncate" title="' + esc(t.title) + '">' + esc(t.title) + '</span>' +
                  (t.ownerBadge
                    ? '<span class="code ' + colorClass(t.ownerColor) + '" title="' + esc(t.ownerName || '') + '">' + esc(t.ownerBadge) + '</span>'
                    : '<span class="muted">' + esc(t.status) + '</span>') +
                '</div>'
              ).join('') +
            '</div>' +
          '</div>'
        );
      }

      if (repo.resources.length > 0) {
        parts.push(
          '<div class="section">' +
            '<div class="section-head"><span class="section-title">Resources <span class="num">' + repo.resources.length + '</span></span></div>' +
            '<div class="row-list">' +
              repo.resources.map(r =>
                '<div class="list-row">' +
                  '<span class="mono truncate">' + esc(r.type) + ':' + esc(r.name) + ' = ' + esc(r.value) + '</span>' +
                  (r.ownerBadge
                    ? '<span class="code ' + colorClass(r.ownerColor) + '">' + esc(r.ownerBadge) + '</span>'
                    : '<span class="muted">' + esc(r.ownerName) + '</span>') +
                '</div>'
              ).join('') +
            '</div>' +
          '</div>'
        );
      }

      return parts.join('');
    }

    function render() {
      const root = document.getElementById('root');
      if (!root) return;

      if (!state.trusted || !state.hasWorkspace) {
        root.innerHTML =
          '<div class="empty">' +
            '<strong>' + (state.hasWorkspace ? 'Trust this workspace' : 'Open a local repository') + '</strong>' +
            'Kith runs local coordination and Git inspection only inside trusted local folders.' +
          '</div>';
        return;
      }

      const repos = Array.isArray(state.repos) ? state.repos : [];
      if (!repos.length) {
        root.innerHTML = '<div class="empty"><strong>Scanning workspace</strong>Checking repository coordination status...</div>';
        return;
      }

      const selected = repos.find(r => r.root === state.selectedRepo) || repos[0];
      const tabsHtml = repos.length > 1
        ? '<div class="repo-tabs">' + repos.map(r =>
            '<button class="repo-tab' + (r.root === selected.root ? ' active' : '') + '" data-action="selectRepo" data-repo="' + esc(r.root) + '">' + esc(r.name) + '</button>'
          ).join('') + '</div>'
        : '';

      const footerHtml =
        '<div class="footer">' +
          '<span>' + (state.busyAction ? esc(state.busyAction) : ('Updated ' + esc(fmtClock(state.updatedAt)))) + '</span>' +
          '<button class="quiet-action" data-action="showDetails">Details log</button>' +
        '</div>';

      root.innerHTML = tabsHtml + renderRepo(selected) + footerHtml;
    }

    document.addEventListener('click', (event) => {
      const target = event.target instanceof Element ? event.target.closest('[data-action]') : null;
      if (!target) return;
      const action = target.getAttribute('data-action');
      const repoRoot = target.getAttribute('data-repo') || undefined;
      if (action === 'selectRepo' && repoRoot) {
        vscode.postMessage({ type: 'selectRepo', repoRoot });
      } else if (action === 'openFile' && repoRoot) {
        vscode.postMessage({ type: 'openFile', repoRoot, pattern: target.getAttribute('data-pattern') || '' });
      } else if (action === 'releaseAgent' && repoRoot) {
        vscode.postMessage({
          type: 'releaseAgent',
          repoRoot,
          agentId: target.getAttribute('data-agent') || '',
          displayName: target.getAttribute('data-name') || '',
        });
      } else if (action === 'clearConflicts' && repoRoot) {
        vscode.postMessage({ type: 'clearConflicts', repoRoot });
      } else if (action === 'runRepair') {
        vscode.postMessage({ type: 'runRepair', repoRoot });
      } else if (action === 'runGc') {
        vscode.postMessage({ type: 'runGc', repoRoot });
      } else if (action === 'runAudit') {
        vscode.postMessage({ type: 'runAudit', repoRoot });
      } else if (action === 'runDoctor') {
        vscode.postMessage({ type: 'runDoctor', repoRoot });
      } else if (action === 'installGlobal') {
        vscode.postMessage({ type: 'installGlobal' });
      } else if (action === 'showDetails') {
        vscode.postMessage({ type: 'showDetails' });
      } else if (action === 'dismissPanel') {
        vscode.postMessage({ type: 'dismissPanel' });
      }
    });

    window.addEventListener('message', (event) => {
      const msg = event.data;
      if (msg && msg.type === 'state' && msg.payload) {
        state = msg.payload;
        render();
      }
    });

    render();
    vscode.postMessage({ type: 'ready' });
  </script>
</body>
</html>`;
}
