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
  initialized: boolean;
  error: string | null;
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
  onRunAudit(repoRoot?: string): Promise<unknown> | unknown;
  onRunDoctor(repoRoot?: string): Promise<unknown> | unknown;
  onRunGc(repoRoot?: string): Promise<unknown> | unknown;
  onInstallGlobal(): Promise<unknown> | unknown;
  onRefresh(): Promise<unknown> | unknown;
  onShowDetails(): Promise<unknown> | unknown;
}

function payloadFingerprint(p: SidebarPayload): string {
  // Exclude volatile timestamps so unchanged 15s ticks do not trigger webview rebuilds or focus loss.
  return JSON.stringify({
    trusted: p.trusted,
    hasWorkspace: p.hasWorkspace,
    initialized: p.initialized,
    error: p.error,
    mcpStatus: p.mcpStatus,
    setup: p.setup,
    selectedRepo: p.selectedRepo,
    busyAction: p.busyAction,
    diagnostic: p.diagnostic
      ? { kind: p.diagnostic.kind, repoRoot: p.diagnostic.repoRoot, data: p.diagnostic.data }
      : null,
    repos: p.repos.map((r) => ({ ...r, observedAt: 0 })),
  });
}

export class FleetWebviewProvider implements vscode.WebviewViewProvider, vscode.Disposable {
  private view: vscode.WebviewView | undefined;
  private disposables: vscode.Disposable[] = [];
  private lastPostedFingerprint = '';
  private payload: SidebarPayload = {
    trusted: false,
    hasWorkspace: false,
    initialized: false,
    error: null,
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
    this.lastPostedFingerprint = payloadFingerprint(this.payload);
    webviewView.webview.options = { enableScripts: true };
    webviewView.webview.html = renderWebviewShell(this.payload);

    const msgSub = webviewView.webview.onDidReceiveMessage((msg: SidebarMessage) => this.handleMessage(msg));
    const visSub = webviewView.onDidChangeVisibility(() => {
      if (webviewView.visible) this.postState(true);
    });
    const dispSub = webviewView.onDidDispose(() => {
      if (this.view === webviewView) this.view = undefined;
    });
    this.disposables.push(msgSub, visSub, dispSub);
  }

  getPayload(): SidebarPayload {
    return this.payload;
  }

  getSelectedRepo(): string | undefined {
    return this.payload.selectedRepo ?? this.payload.repos[0]?.root ?? undefined;
  }

  update(params: {
    trusted: boolean;
    hasWorkspace: boolean;
    mcpStatus: string;
    setup: SetupStatus;
    snapshots: FleetSnapshot[];
    viewModels?: FleetViewModelRepo[];
    error?: string | null;
  }): void {
    const repos = params.viewModels ?? params.snapshots.map((snapshot) => buildFleetViewModel(snapshot));
    const selectedStillPresent =
      this.payload.selectedRepo && repos.some((repo) => repo.root === this.payload.selectedRepo);
    const next: SidebarPayload = {
      ...this.payload,
      trusted: params.trusted,
      hasWorkspace: params.hasWorkspace,
      initialized: true,
      error: params.error ?? null,
      mcpStatus: params.mcpStatus,
      setup: params.setup,
      repos,
      selectedRepo: selectedStillPresent ? this.payload.selectedRepo : (repos[0]?.root ?? null),
      updatedAt: Date.now(),
    };
    const nextFp = payloadFingerprint(next);
    const changed = nextFp !== payloadFingerprint(this.payload);
    this.payload = next;
    if (changed) {
      this.postState(false);
    }
  }

  setDiagnostic(diagnostic: DiagnosticPanelState | null): void {
    this.payload = { ...this.payload, diagnostic, busyAction: null };
    this.postState(true);
  }

  setBusy(action: string | null): void {
    if (this.payload.busyAction === action) return;
    this.payload = { ...this.payload, busyAction: action };
    this.postState(true);
  }

  async handleMessage(msg: SidebarMessage): Promise<void> {
    if (!msg || typeof msg !== 'object') return;
    try {
      switch (msg.type) {
        case 'ready':
          this.postState(true);
          return;
        case 'selectRepo':
          if (typeof msg.repoRoot === 'string') {
            this.payload = { ...this.payload, selectedRepo: msg.repoRoot };
            this.postState(true);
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
        case 'runAudit':
          await this.handlers.onRunAudit(msg.repoRoot ?? this.getSelectedRepo());
          return;
        case 'runDoctor':
          await this.handlers.onRunDoctor(msg.repoRoot ?? this.getSelectedRepo());
          return;
        case 'runGc':
          await this.handlers.onRunGc(msg.repoRoot ?? this.getSelectedRepo());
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
    } catch (error) {
      this.setBusy(null);
      const message = error instanceof Error ? error.message : String(error);
      void vscode.window.showErrorMessage?.(`Kith action failed: ${message}`);
    }
  }

  private postState(force: boolean): void {
    if (!this.view || !this.view.visible) return;
    const fp = payloadFingerprint(this.payload);
    if (!force && fp === this.lastPostedFingerprint) return;
    this.lastPostedFingerprint = fp;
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
  <div id="live-status" class="sr-only" role="status" aria-live="polite" aria-atomic="true"></div>
  <div id="live-alert" class="sr-only" role="alert" aria-live="assertive" aria-atomic="true"></div>
  <main id="root" class="app" aria-label="Kith Coordination"></main>
  <script nonce="${nonce}">
    const vscode = acquireVsCodeApi();
    let state = ${initialJson};
    let lastAnnouncement = '';
    let lastAlert = '';

    function esc(value) {
      return String(value ?? '')
        .replace(/&/g, '&amp;')
        .replace(/</g, '&lt;')
        .replace(/>/g, '&gt;')
        .replace(/"/g, '&quot;')
        .replace(/'/g, '&#39;');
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
      ok: '<span class="glyph" aria-hidden="true"><svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round" stroke-linejoin="round"><polyline points="3.5 8.5 6.5 11.5 12.5 4.5"/></svg></span><span class="sr-only">Passed: </span>',
      fail: '<span class="glyph glyph-fail" aria-hidden="true"><svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.9" stroke-linecap="round"><line x1="4" y1="4" x2="12" y2="12"/><line x1="12" y1="4" x2="4" y2="12"/></svg></span><span class="sr-only">Failed: </span>',
      off: '<span class="glyph" aria-hidden="true"><svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.8" stroke-linecap="round"><line x1="4" y1="8" x2="12" y2="8"/></svg></span><span class="sr-only">Inactive: </span>',
      file: '<span class="file-icon" aria-hidden="true"><svg width="12" height="12" viewBox="0 0 16 16" fill="none" stroke="currentColor" stroke-width="1.4" stroke-linecap="round" stroke-linejoin="round"><path d="M9.5 2H4a1 1 0 0 0-1 1v10a1 1 0 0 0 1 1h8a1 1 0 0 0 1-1V5.5L9.5 2z"/><polyline points="9.5 2 9.5 5.5 13 5.5"/></svg></span>',
    };

    function renderDiagnostic(diag) {
      if (!diag) return '';
      if (diag.kind === 'audit') {
        const d = diag.data || {};
        const days = d.days || d.windowDays || 14;
        const conflictEvents = d.conflictEvents ?? d.coordination?.conflicts ?? 0;
        const hotConflicts = Array.isArray(d.topConflictFiles)
          ? d.topConflictFiles.slice(0, 5)
          : (Array.isArray(d.coordination?.topConflictFiles) ? d.coordination.topConflictFiles.slice(0, 5) : []);
        const crossBranch = Array.isArray(d.crossBranchFiles)
          ? d.crossBranchFiles.slice(0, 5)
          : (Array.isArray(d.git?.crossBranchFiles) ? d.git.crossBranchFiles.slice(0, 5) : []);
        const hotspots = Array.isArray(d.hotspotFiles) ? d.hotspotFiles.slice(0, 5) : [];

        const hotHtml = hotConflicts.length
          ? '<h3 class="subhead">Hottest conflict files</h3><div class="row-list">' +
            hotConflicts.map((row, idx) =>
              '<button class="row-btn" data-focus-id="audit-hot-' + idx + '" data-action="openFile" data-repo="' + esc(diag.repoRoot) + '" data-pattern="' + esc(row.file) + '" aria-label="' + esc(row.file) + ' ' + esc(row.count) + 'x conflicts, open file">' +
                '<span class="mono">' + esc(row.file) + '</span>' +
                '<span class="num-col err-text">' + esc(row.count) + 'x</span>' +
              '</button>'
            ).join('') + '</div>'
          : '';
        const crossHtml = crossBranch.length
          ? '<h3 class="subhead">Cross-branch overlap</h3><div class="row-list">' +
            crossBranch.map((row, idx) =>
              '<button class="row-stack-btn" data-focus-id="audit-cross-' + idx + '" data-action="openFile" data-repo="' + esc(diag.repoRoot) + '" data-pattern="' + esc(row.file) + '" aria-label="' + esc(row.file) + ' ' + esc((row.branches || []).slice(0, 3).join(', ')) + ', open overlapping file">' +
                '<span class="mono">' + esc(row.file) + '</span>' +
                '<span class="muted">' + esc((row.branches || []).slice(0, 3).join(', ')) + '</span>' +
              '</button>'
            ).join('') + '</div>'
          : '';
        const churnHtml = hotspots.length
          ? '<h3 class="subhead">Top churn hotspots</h3><div class="row-list">' +
            hotspots.map((row, idx) =>
              '<button class="row-btn" data-focus-id="audit-churn-' + idx + '" data-action="openFile" data-repo="' + esc(diag.repoRoot) + '" data-pattern="' + esc(row.file) + '" aria-label="' + esc(row.file) + ' ' + esc(row.count) + 'x touches, open file">' +
                '<span class="mono">' + esc(row.file) + '</span>' +
                '<span class="num-col">' + esc(row.count) + 'x</span>' +
              '</button>'
            ).join('') + '</div>'
          : '';
        return (
          '<section class="section" aria-labelledby="diag-audit-heading">' +
            '<div class="section-head">' +
              '<h2 id="diag-audit-heading" class="section-title">Audit <span class="num">' + esc(days) + 'd</span></h2>' +
              '<button class="quiet-action" data-focus-id="close-audit" data-action="dismissPanel" aria-label="Close Audit panel">Close</button>' +
            '</div>' +
            '<div class="stat-strip">' +
              '<div><div class="stat-val">' + esc(conflictEvents) + '</div><div class="stat-lbl">Conflicts</div></div>' +
              '<div><div class="stat-val">' + esc(crossBranch.length) + '</div><div class="stat-lbl">Overlaps</div></div>' +
              '<div><div class="stat-val">' + esc(hotspots.length) + '</div><div class="stat-lbl">Hotspots</div></div>' +
            '</div>' +
            hotHtml +
            crossHtml +
            churnHtml +
          '</section>'
        );
      }

      const d = diag.data || {};
      const checks = (Array.isArray(d.checks) ? [...d.checks] : []).sort((a, b) => Number(Boolean(a.ok)) - Number(Boolean(b.ok)));
      return (
        '<section class="section" aria-labelledby="diag-doctor-heading">' +
          '<div class="section-head">' +
            '<h2 id="diag-doctor-heading" class="section-title">Health Check <span class="num">' + (d.ok ? 'OK' : 'Issues') + '</span></h2>' +
            '<button class="quiet-action" data-focus-id="close-doctor" data-action="dismissPanel" aria-label="Close Health Check panel">Close</button>' +
          '</div>' +
          '<div class="row-list">' +
            checks.map(chk =>
              '<div class="doctor-row">' +
                '<div class="doctor-top">' +
                  (chk.ok ? GLYPH.ok : GLYPH.fail) +
                  '<span>' + esc(chk.name) + '</span>' +
                '</div>' +
                '<div class="doctor-desc">' + esc(chk.detail || (chk.ok ? 'OK' : 'Failed')) + '</div>' +
              '</div>'
            ).join('') +
          '</div>' +
        '</section>'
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
        statusLabel = 'Unavailable';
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
        '<header class="repo-bar">' +
          '<div class="repo-left">' +
            '<h2 class="repo-name">' + esc(repo.name) + '</h2>' +
            '<span class="repo-mode">' + (repo.workflowMode === 'main' ? 'main mode' : 'worktrees mode') + '</span>' +
          '</div>' +
          '<span class="status-text ' + statusCls + '">' + esc(statusLabel) + '</span>' +
        '</header>'
      );

      if (repo.error || repo.state === 'unavailable') {
        parts.push(
          '<section class="section warn-section" aria-labelledby="repo-error-heading">' +
            '<div class="section-head">' +
              '<h3 id="repo-error-heading" class="section-title warn">Status unavailable</h3>' +
              '<button class="text-link" data-focus-id="run-doctor-err" data-action="runDoctor" data-repo="' + esc(repo.root) + '">Run health check</button>' +
            '</div>' +
            '<p class="idle-copy">' + esc(repo.error || 'Could not reach the Kith daemon for this repository.') + '</p>' +
            '<div class="inline-links"><button class="btn-primary" data-focus-id="retry-refresh" data-action="refresh">Retry</button></div>' +
          '</section>'
        );
      }

      if (advisories.length > 0) {
        const advHtml = advisories.map((adv, idx) => {
          const actionBtn = adv.action === 'gc'
            ? '<button class="text-link" data-focus-id="adv-gc-' + idx + '" data-action="runGc" data-repo="' + esc(repo.root) + '">Compact now</button>'
            : '<button class="text-link" data-focus-id="adv-doc-' + idx + '" data-action="runDoctor" data-repo="' + esc(repo.root) + '">Run health check</button>';
          return '<div class="doctor-row"><p class="idle-copy">' + esc(adv.message) + '</p><div class="inline-links">' + actionBtn + '</div></div>';
        }).join('');
        parts.push(
          '<section class="section warn-section" aria-labelledby="advisories-heading">' +
            '<div class="section-head"><h3 id="advisories-heading" class="section-title warn">Storage health</h3></div>' +
            '<div class="row-list">' + advHtml + '</div>' +
          '</section>'
        );
      }

      if (state.diagnostic && (!state.diagnostic.repoRoot || state.diagnostic.repoRoot === repo.root)) {
        parts.push(renderDiagnostic(state.diagnostic));
      }

      if (repo.conflicts.length > 0) {
        const rows = repo.conflicts.map((c, idx) =>
          '<div class="conflict-row">' +
            (c.clickable
              ? '<button class="conflict-file-btn" data-focus-id="conflict-' + idx + '" data-action="openFile" data-repo="' + esc(repo.root) + '" data-pattern="' + esc(c.filePath) + '" aria-label="' + esc((c.dirPath || '') + c.fileName) + ' ' + esc(c.severity) + ', open conflicted file">' +
                  '<span class="file-path">' + (c.dirPath ? '<span class="file-dir">' + esc(c.dirPath) + '</span>' : '') + '<span class="file-name">' + esc(c.fileName) + '</span></span>' +
                  '<span class="sev">' + esc(c.severity) + '</span>' +
                '</button>'
              : '<div class="conflict-file-btn">' +
                  '<span class="file-path">' + (c.dirPath ? '<span class="file-dir">' + esc(c.dirPath) + '</span>' : '') + '<span class="file-name">' + esc(c.fileName) + '</span></span>' +
                  '<span class="sev">' + esc(c.severity) + '</span>' +
                '</div>') +
            '<div class="conflict-meta">' +
              '<span class="conflict-peer"><span class="code">' + esc(c.agentA.badge) + '</span>' + esc(c.agentA.name) + '</span>' +
              '<span>vs</span>' +
              '<span class="conflict-peer"><span class="code">' + esc(c.agentB.badge) + '</span>' + esc(c.agentB.name) + '</span>' +
            '</div>' +
          '</div>'
        ).join('');

        parts.push(
          '<section class="section conflict-section" aria-labelledby="conflicts-heading">' +
            '<div class="section-head">' +
              '<h3 id="conflicts-heading" class="section-title danger">Conflicts <span class="num">' + repo.conflicts.length + '</span></h3>' +
              '<button class="quiet-action" data-focus-id="clear-conflicts" data-action="clearConflicts" data-repo="' + esc(repo.root) + '" aria-label="Clear stale conflicts in ' + esc(repo.name) + '">Clear stale</button>' +
            '</div>' +
            rows +
          '</section>'
        );
      }

      if (repo.failedMerges.length > 0) {
        parts.push(
          '<section class="section" aria-labelledby="failed-merges-heading">' +
            '<div class="section-head"><h3 id="failed-merges-heading" class="section-title danger">Failed Integrations <span class="num">' + repo.failedMerges.length + '</span></h3></div>' +
            '<div class="row-list">' +
              repo.failedMerges.map(m =>
                '<div class="doctor-row">' +
                  '<div class="mono">' + esc(m.branch) + '</div>' +
                  (m.summary ? '<div class="muted">' + esc(m.summary) + '</div>' : '') +
                '</div>'
              ).join('') +
            '</div>' +
          '</section>'
        );
      }

      if (repo.agents.length > 0) {
        const agentRows = repo.agents.map(a => {
          const items = a.claims.length ? a.claims : a.recentFiles;
          const filesHtml = items.length
            ? '<div class="file-list">' + items.map((item, idx) => {
                const label = item.pattern.startsWith('symbol:')
                  ? item.pattern.slice(7)
                  : item.pattern.startsWith('file:')
                    ? item.pattern.slice(5)
                    : item.pattern;
                return item.clickable
                  ? '<button class="file-link" data-focus-id="file-' + esc(a.id) + '-' + idx + '" data-action="openFile" data-repo="' + esc(item.openRoot) + '" data-pattern="' + esc(item.pattern) + '" aria-label="Open file ' + esc(label) + ' claimed by ' + esc(a.displayName) + '">' + GLYPH.file + '<span>' + esc(label) + '</span></button>'
                  : '<span class="file-link static">' + GLYPH.file + '<span>' + esc(label) + '</span></span>';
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
              (a.stateReason ? '<span class="state-reason">' + esc(a.stateReason) + '</span>' : '') +
            '</div>';

          return (
            '<div class="agent-item">' +
              '<div class="agent-head">' +
                '<div class="agent-left">' +
                  '<span class="code">' + esc(a.badge) + '</span>' +
                  '<span class="agent-client">' + esc(a.client) + '</span>' +
                  (subtitle ? '<span class="agent-sub">' + esc(subtitle) + '</span>' : '') +
                '</div>' +
                '<div class="agent-right">' +
                  (ageText ? '<span>' + esc(ageText) + '</span>' : '') +
                  (a.canRelease
                    ? '<button class="quiet-action" data-focus-id="release-' + esc(a.id) + '" data-action="releaseAgent" data-repo="' + esc(repo.root) + '" data-agent="' + esc(a.id) + '" data-name="' + esc(a.displayName) + '" aria-label="Release session ' + esc(a.displayName) + ' and clear its file claims">Release</button>'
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
          '<section class="section" aria-labelledby="agents-heading">' +
            '<div class="section-head"><h3 id="agents-heading" class="section-title">Agents <span class="num">' + repo.agents.length + '</span></h3></div>' +
            agentRows +
          '</section>'
        );
      }

      if (repo.agents.length === 0 && repo.conflicts.length === 0 && !repo.error && repo.state !== 'unavailable') {
        parts.push(
          '<section class="section" aria-labelledby="setup-heading">' +
            '<div class="section-head"><h3 id="setup-heading" class="section-title">' + (hooksActive ? 'Protection' : 'Setup') + '</h3></div>' +
            '<p class="idle-copy">' + (hooksActive
              ? 'Silent during solo work. Locks overlapping files automatically when 2+ agents run in parallel.'
              : 'Install global hooks so Claude Code and Cursor sessions coordinate automatically.') + '</p>' +
            '<div class="row-list">' +
              '<div class="check-line"><span class="check-name">' + (setup.claudeHooks ? GLYPH.ok : GLYPH.off) + 'Claude Code hooks</span><span class="muted">' + (setup.claudeHooks ? 'Active' : 'Off') + '</span></div>' +
              '<div class="check-line"><span class="check-name">' + (setup.cursorHooks ? GLYPH.ok : GLYPH.off) + 'Cursor hooks</span><span class="muted">' + (setup.cursorHooks ? 'Active' : 'Off') + '</span></div>' +
              '<div class="check-line"><span class="check-name">' + GLYPH.ok + 'MCP server</span><span class="muted">Ready</span></div>' +
            '</div>' +
            (!hooksActive
              ? '<button class="btn-primary" data-focus-id="install-global" data-action="installGlobal">Install Hooks &amp; Autostart</button>'
              : '<div class="inline-links"><button class="text-link" data-focus-id="inline-audit" data-action="runAudit" data-repo="' + esc(repo.root) + '">Run audit</button><button class="text-link" data-focus-id="inline-doctor" data-action="runDoctor" data-repo="' + esc(repo.root) + '">Health check</button></div>') +
          '</section>'
        );
      }

      if (repo.activeMerges.length > 0) {
        parts.push(
          '<section class="section" aria-labelledby="merges-heading">' +
            '<div class="section-head"><h3 id="merges-heading" class="section-title">Merge Queue <span class="num">' + repo.activeMerges.length + '</span></h3></div>' +
            '<div class="row-list">' +
              repo.activeMerges.map(m =>
                '<div class="list-row">' +
                  '<span class="mono">' + esc(m.branch) + '</span>' +
                  '<span class="muted" style="text-transform:capitalize;flex-shrink:0">' + esc(m.status) + '</span>' +
                '</div>'
              ).join('') +
            '</div>' +
          '</section>'
        );
      }

      if (repo.openTasks.length > 0) {
        parts.push(
          '<section class="section" aria-labelledby="tasks-heading">' +
            '<div class="section-head"><h3 id="tasks-heading" class="section-title">Tasks <span class="num">' + repo.openTasks.length + '</span></h3></div>' +
            '<div class="row-list">' +
              repo.openTasks.map(t =>
                '<div class="list-row">' +
                  '<span>' + esc(t.title) + '</span>' +
                  (t.ownerBadge
                    ? '<span class="code">' + esc(t.ownerBadge) + '</span>'
                    : '<span class="muted">' + esc(t.status) + '</span>') +
                '</div>'
              ).join('') +
            '</div>' +
          '</section>'
        );
      }

      if (repo.resources.length > 0) {
        parts.push(
          '<section class="section" aria-labelledby="resources-heading">' +
            '<div class="section-head"><h3 id="resources-heading" class="section-title">Resources <span class="num">' + repo.resources.length + '</span></h3></div>' +
            '<div class="row-list">' +
              repo.resources.map(r =>
                '<div class="list-row">' +
                  '<span class="mono">' + esc(r.type) + ':' + esc(r.name) + ' = ' + esc(r.value) + '</span>' +
                  (r.ownerBadge
                    ? '<span class="code">' + esc(r.ownerBadge) + '</span>'
                    : '<span class="muted">' + esc(r.ownerName) + '</span>') +
                '</div>'
              ).join('') +
            '</div>' +
          '</section>'
        );
      }

      return parts.join('');
    }

    function announceStatus(selected) {
      const liveStatus = document.getElementById('live-status');
      const liveAlert = document.getElementById('live-alert');
      if (liveStatus) {
        let msg = '';
        if (state.busyAction) {
          msg = state.busyAction;
        } else if (state.diagnostic) {
          msg = state.diagnostic.kind === 'audit' ? 'Audit results ready.' : 'Health check results ready.';
        }
        if (msg && msg !== lastAnnouncement) {
          lastAnnouncement = msg;
          liveStatus.textContent = msg;
        }
      }
      if (liveAlert) {
        let alertMsg = '';
        if (state.error) {
          alertMsg = 'Kith error: ' + state.error;
        } else if (selected && selected.conflicts && selected.conflicts.length > 0) {
          alertMsg = selected.conflicts.length + ' active coordination conflict' + (selected.conflicts.length === 1 ? '' : 's') + ' in ' + selected.name;
        }
        if (alertMsg && alertMsg !== lastAlert) {
          lastAlert = alertMsg;
          liveAlert.textContent = alertMsg;
        }
      }
    }

    function captureFocusId() {
      const el = document.activeElement;
      if (el instanceof HTMLElement && el !== document.body && el.hasAttribute('data-focus-id')) {
        return el.getAttribute('data-focus-id');
      }
      return null;
    }

    function restoreFocusId(focusId) {
      if (!focusId) return;
      const target = document.querySelector('[data-focus-id="' + CSS.escape(focusId) + '"]');
      if (target instanceof HTMLElement) {
        target.focus({ preventScroll: true });
      }
    }

    function render() {
      const root = document.getElementById('root');
      if (!root) return;
      const prevFocusId = captureFocusId();

      if (!state.trusted || !state.hasWorkspace) {
        root.innerHTML =
          '<section class="empty" aria-labelledby="empty-heading">' +
            '<h2 id="empty-heading">' + (state.hasWorkspace ? 'Trust this workspace' : 'Open a local repository') + '</h2>' +
            '<p>Kith runs local coordination and Git inspection only inside trusted local folders.</p>' +
          '</section>';
        announceStatus(null);
        restoreFocusId(prevFocusId);
        return;
      }

      if (state.error) {
        root.innerHTML =
          '<section class="empty warn-section" aria-labelledby="error-heading">' +
            '<h2 id="error-heading">Kith unavailable</h2>' +
            '<p>' + esc(state.error) + '</p>' +
            '<div class="inline-links">' +
              '<button class="btn-primary" data-focus-id="err-retry" data-action="refresh">Retry</button>' +
              '<button class="text-link" data-focus-id="err-details" data-action="showDetails">Open details log</button>' +
            '</div>' +
          '</section>';
        announceStatus(null);
        restoreFocusId(prevFocusId);
        return;
      }

      const repos = Array.isArray(state.repos) ? state.repos : [];
      if (!repos.length) {
        root.innerHTML =
          '<section class="empty" aria-labelledby="scan-heading">' +
            '<h2 id="scan-heading">' + (state.initialized ? 'No Git repositories found' : 'Scanning workspace') + '</h2>' +
            '<p>' + (state.initialized
              ? 'Open a local Git repository folder to view Kith coordination state.'
              : 'Checking repository coordination status...') + '</p>' +
            (state.initialized ? '<div class="inline-links"><button class="btn-primary" data-focus-id="empty-refresh" data-action="refresh">Refresh</button></div>' : '') +
          '</section>';
        announceStatus(null);
        restoreFocusId(prevFocusId);
        return;
      }

      const selected = repos.find(r => r.root === state.selectedRepo) || repos[0];
      const tabsHtml = repos.length > 1
        ? '<div class="repo-tabs" role="tablist" aria-label="Repositories">' + repos.map((r, idx) => {
            const isSel = r.root === selected.root;
            return '<button class="repo-tab' + (isSel ? ' active' : '') + '" role="tab" id="tab-' + idx + '" aria-selected="' + (isSel ? 'true' : 'false') + '" aria-controls="repo-panel" tabindex="' + (isSel ? '0' : '-1') + '" data-focus-id="tab-' + esc(r.root) + '" data-action="selectRepo" data-repo="' + esc(r.root) + '">' + esc(r.name) + '</button>';
          }).join('') + '</div>'
        : '';

      const panelHtml = repos.length > 1
        ? '<div id="repo-panel" role="tabpanel">' + renderRepo(selected) + '</div>'
        : renderRepo(selected);

      const footerHtml =
        '<footer class="footer">' +
          '<span>' + (state.busyAction ? esc(state.busyAction) : ('Updated ' + esc(fmtClock(state.updatedAt)))) + '</span>' +
          '<button class="quiet-action" data-focus-id="show-details" data-action="showDetails">Details log</button>' +
        '</footer>';

      root.innerHTML = tabsHtml + panelHtml + footerHtml;
      announceStatus(selected);
      restoreFocusId(prevFocusId);
    }

    document.addEventListener('keydown', (event) => {
      const target = event.target instanceof HTMLElement ? event.target.closest('[role="tab"]') : null;
      if (!target) return;
      const tabs = Array.from(document.querySelectorAll('[role="tab"]'));
      const idx = tabs.indexOf(target);
      if (idx < 0) return;
      let nextIdx = -1;
      if (event.key === 'ArrowRight') nextIdx = (idx + 1) % tabs.length;
      else if (event.key === 'ArrowLeft') nextIdx = (idx - 1 + tabs.length) % tabs.length;
      else if (event.key === 'Home') nextIdx = 0;
      else if (event.key === 'End') nextIdx = tabs.length - 1;
      if (nextIdx >= 0) {
        event.preventDefault();
        const nextTab = tabs[nextIdx];
        if (nextTab instanceof HTMLElement) {
          nextTab.focus();
          const repoRoot = nextTab.getAttribute('data-repo');
          if (repoRoot) vscode.postMessage({ type: 'selectRepo', repoRoot });
        }
      }
    });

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
      } else if (action === 'runGc') {
        vscode.postMessage({ type: 'runGc', repoRoot });
      } else if (action === 'runAudit') {
        vscode.postMessage({ type: 'runAudit', repoRoot });
      } else if (action === 'runDoctor') {
        vscode.postMessage({ type: 'runDoctor', repoRoot });
      } else if (action === 'installGlobal') {
        vscode.postMessage({ type: 'installGlobal' });
      } else if (action === 'refresh') {
        vscode.postMessage({ type: 'refresh' });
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
