export const WEBVIEW_STYLES = `
  :root {
    --k-bg: var(--vscode-sideBar-background, #1e1e1e);
    --k-hover: var(--vscode-list-hoverBackground, rgba(128, 128, 128, 0.14));
    --k-subtle: var(--vscode-editorWidget-background, rgba(128, 128, 128, 0.08));
    --k-rule: var(--vscode-panel-border, var(--vscode-widget-border, rgba(128, 128, 128, 0.35)));
    --k-fg: var(--vscode-foreground, #cccccc);
    --k-muted: var(--vscode-descriptionForeground, var(--vscode-foreground, #cccccc));
    --k-link: var(--vscode-textLink-foreground, var(--vscode-foreground, #3794ff));
    --k-link-active: var(--vscode-textLink-activeForeground, var(--k-link));
    --k-error: var(--vscode-errorForeground, #f48771);
    /* Some light themes' error color is too pale for text, so text leans toward the foreground. Borders keep it. */
    --k-error-text: color-mix(in srgb, var(--k-error) 55%, var(--k-fg));
    --k-warn: var(--vscode-editorWarning-foreground, var(--vscode-foreground, #cca700));
    --k-badge-bg: var(--vscode-badge-background, #4d4d4d);
    --k-badge-fg: var(--vscode-badge-foreground, #ffffff);
    --k-border: var(--vscode-contrastBorder, var(--k-rule));
    --k-mono: var(--vscode-editor-font-family, ui-monospace, SFMono-Regular, Menlo, monospace);
    --k-sans: var(--vscode-font-family, -apple-system, BlinkMacSystemFont, sans-serif);
    --k-font-size: var(--vscode-font-size, 13px);
  }

  * { box-sizing: border-box; }

  html, body {
    margin: 0;
    padding: 0;
    background: var(--k-bg);
    color: var(--k-fg);
    font-family: var(--k-sans);
    font-size: var(--k-font-size);
    line-height: 1.45;
    overflow-x: hidden;
    -webkit-font-smoothing: antialiased;
  }

  h2, h3, p { margin: 0; }

  .sr-only {
    position: absolute;
    width: 1px;
    height: 1px;
    padding: 0;
    margin: -1px;
    overflow: hidden;
    clip: rect(0, 0, 0, 0);
    white-space: nowrap;
    border: 0;
  }

  button {
    font-family: inherit;
    font-size: inherit;
    color: inherit;
    background: none;
    border: 1px solid transparent;
    padding: 4px 6px;
    min-height: 24px;
    min-width: 24px;
    cursor: pointer;
    border-radius: 3px;
  }

  button:focus-visible {
    outline: 2px solid var(--vscode-focusBorder, var(--k-link));
    outline-offset: 1px;
  }

  .app { display: flex; flex-direction: column; }

  .repo-tabs {
    display: flex;
    gap: 6px;
    padding: 6px 12px 0;
    border-bottom: 1px solid var(--k-rule);
    overflow-x: auto;
  }

  .repo-tab {
    padding: 4px 8px 6px;
    min-height: 28px;
    font-size: 0.92rem;
    color: var(--k-muted);
    border: none;
    border-bottom: 2px solid transparent;
    border-radius: 0;
    white-space: nowrap;
  }

  .repo-tab:hover { color: var(--k-fg); }

  .repo-tab.active {
    color: var(--k-fg);
    font-weight: 600;
    border-bottom-color: var(--vscode-focusBorder, var(--k-fg));
  }

  .repo-bar {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 8px;
    padding: 10px 14px;
    border-bottom: 1px solid var(--k-rule);
  }

  .repo-left {
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: 7px;
    min-width: 0;
  }

  .repo-name {
    font-size: 1.04rem;
    font-weight: 600;
    letter-spacing: -0.01em;
    overflow-wrap: anywhere;
  }

  .repo-mode {
    font-size: 0.88rem;
    color: var(--k-muted);
  }

  .status-text {
    font-size: 0.88rem;
    font-weight: 600;
    padding: 2px 7px;
    border-radius: 3px;
    border: 1px solid var(--k-border);
    color: var(--k-fg);
    flex-shrink: 0;
  }

  .st-conflict { color: var(--k-error-text); border-color: var(--k-error); }
  .st-warn { color: var(--k-fg); border-color: var(--k-warn); }
  .st-ok { color: var(--k-fg); }
  .st-active { background: var(--k-badge-bg); color: var(--k-badge-fg); border-color: var(--k-border); }
  .st-muted { color: var(--k-muted); }

  .section {
    padding: 10px 14px 12px;
    border-bottom: 1px solid var(--k-rule);
    display: flex;
    flex-direction: column;
    gap: 8px;
  }

  .section:last-of-type { border-bottom: none; }

  .section-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
  }

  .section-title {
    font-size: 0.85rem;
    font-weight: 700;
    letter-spacing: 0.04em;
    text-transform: uppercase;
    color: var(--k-fg);
  }

  .section-title .num {
    font-weight: 600;
    margin-left: 4px;
    font-variant-numeric: tabular-nums;
  }

  .section-title.danger { color: var(--k-error-text); }
  .section-title.warn { color: var(--k-fg); }

  .quiet-action {
    font-size: 0.88rem;
    color: var(--k-link);
    padding: 3px 8px;
    min-height: 24px;
  }

  .quiet-action:hover {
    color: var(--k-link-active);
    background: var(--k-hover);
    text-decoration: underline;
  }

  .code {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    font-family: var(--k-mono);
    font-size: 0.85rem;
    font-weight: 700;
    padding: 1px 5px;
    border-radius: 3px;
    background: var(--k-badge-bg);
    color: var(--k-badge-fg);
    border: 1px solid var(--k-border);
    flex-shrink: 0;
  }

  .conflict-section {
    border-left: 3px solid var(--k-error);
  }

  .warn-section {
    border-left: 3px solid var(--k-warn);
  }

  .conflict-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 4px 0;
  }

  .conflict-row + .conflict-row {
    border-top: 1px solid var(--k-rule);
    padding-top: 8px;
  }

  .conflict-file-btn {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 8px;
    width: 100%;
    text-align: left;
    min-width: 0;
    padding: 4px 6px;
    margin: 0 -6px;
  }

  .conflict-file-btn:hover { background: var(--k-hover); }
  .conflict-file-btn:hover .file-name { text-decoration: underline; }

  .file-path {
    font-family: var(--k-mono);
    font-size: 0.92rem;
    overflow-wrap: anywhere;
  }

  .file-dir { color: var(--k-muted); }
  .file-name { color: var(--k-fg); font-weight: 600; }

  .sev {
    font-size: 0.82rem;
    font-weight: 700;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--k-error-text);
    flex-shrink: 0;
  }

  .conflict-meta {
    font-size: 0.88rem;
    color: var(--k-muted);
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 5px;
  }

  .conflict-peer {
    color: var(--k-fg);
    display: inline-flex;
    align-items: center;
    gap: 4px;
  }

  .agent-item {
    display: flex;
    flex-direction: column;
    gap: 5px;
    padding: 4px 0 10px;
    border-bottom: 1px solid var(--k-rule);
    min-width: 0;
  }

  .agent-item:last-child {
    padding-bottom: 0;
    border-bottom: none;
  }

  .agent-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    min-width: 0;
  }

  .agent-left {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 6px;
    min-width: 0;
  }

  .agent-client {
    font-size: 0.96rem;
    font-weight: 600;
    color: var(--k-fg);
  }

  .agent-sub {
    font-size: 0.88rem;
    color: var(--k-muted);
    overflow-wrap: anywhere;
  }

  .agent-right {
    display: flex;
    align-items: center;
    gap: 6px;
    flex-shrink: 0;
    font-size: 0.88rem;
    color: var(--k-muted);
    font-variant-numeric: tabular-nums;
  }

  .agent-state-row {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 6px;
    min-width: 0;
  }

  .state-badge {
    display: inline-block;
    font-size: 0.85rem;
    font-weight: 600;
    line-height: 1.3;
    padding: 2px 6px;
    border-radius: 3px;
    background: var(--k-subtle);
    border: 1px solid var(--k-border);
    color: var(--k-fg);
    white-space: nowrap;
    flex-shrink: 0;
  }

  .state-badge.state-blocked {
    color: var(--k-error-text);
    border-color: var(--k-error);
  }

  .state-badge.state-working {
    background: var(--k-badge-bg);
    color: var(--k-badge-fg);
  }

  .state-badge.state-ready {
    color: var(--k-fg);
  }

  .state-badge.state-idle {
    color: var(--k-muted);
  }

  .state-reason {
    font-size: 0.88rem;
    color: var(--k-muted);
    overflow-wrap: anywhere;
  }

  .agent-task {
    font-size: 0.92rem;
    color: var(--k-fg);
    overflow-wrap: anywhere;
  }

  .agent-branch {
    font-family: var(--k-mono);
    font-size: 0.85rem;
    color: var(--k-muted);
    overflow-wrap: anywhere;
  }

  .file-list {
    display: flex;
    flex-direction: column;
    gap: 4px;
    margin-top: 2px;
  }

  .file-link {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 4px 6px;
    margin: 0 -6px;
    min-height: 24px;
    border-radius: 4px;
    font-family: var(--k-mono);
    font-size: 0.88rem;
    color: var(--k-link);
    text-align: left;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  .file-link:hover {
    background: var(--k-hover);
    color: var(--k-link-active);
    text-decoration: underline;
  }

  .file-link.static {
    cursor: default;
    color: var(--k-muted);
  }

  .file-link.static:hover {
    background: none;
    text-decoration: none;
  }

  .file-icon {
    color: var(--k-muted);
    flex-shrink: 0;
    display: inline-flex;
  }

  .row-list { display: flex; flex-direction: column; gap: 4px; }

  .list-row {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 10px;
    padding: 4px 0;
    font-size: 0.92rem;
    min-width: 0;
  }

  .list-row + .list-row {
    border-top: 1px solid var(--k-rule);
  }

  .row-btn {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 10px;
    padding: 4px 6px;
    margin: 0 -6px;
    min-height: 26px;
    border-radius: 4px;
    width: calc(100% + 12px);
    text-align: left;
    font-size: 0.92rem;
    color: var(--k-link);
    min-width: 0;
  }

  .row-btn:hover { background: var(--k-hover); text-decoration: underline; }

  .row-stack-btn {
    display: flex;
    flex-direction: column;
    gap: 2px;
    padding: 5px 6px;
    margin: 0 -6px;
    min-height: 30px;
    border-radius: 4px;
    width: calc(100% + 12px);
    text-align: left;
    min-width: 0;
  }

  .row-stack-btn:hover { background: var(--k-hover); }

  .mono { font-family: var(--k-mono); font-size: 0.88rem; overflow-wrap: anywhere; }
  .muted { color: var(--k-muted); font-size: 0.88rem; overflow-wrap: anywhere; }
  .err-text { color: var(--k-error-text); font-weight: 600; }
  .num-col { font-family: var(--k-mono); font-size: 0.88rem; font-variant-numeric: tabular-nums; flex-shrink: 0; }

  .stat-strip {
    display: grid;
    grid-template-columns: repeat(3, minmax(0, 1fr));
    gap: 6px;
    padding: 4px 0 8px;
    border-bottom: 1px solid var(--k-rule);
  }

  .stat-val {
    font-size: 1.15rem;
    font-weight: 700;
    font-variant-numeric: tabular-nums;
    line-height: 1.2;
  }

  .stat-lbl {
    font-size: 0.82rem;
    color: var(--k-muted);
    margin-top: 2px;
  }

  .subhead {
    font-size: 0.82rem;
    font-weight: 700;
    letter-spacing: 0.04em;
    text-transform: uppercase;
    color: var(--k-fg);
    margin-top: 4px;
  }

  .idle-copy {
    font-size: 0.92rem;
    color: var(--k-fg);
    overflow-wrap: anywhere;
  }

  .check-line {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 3px 0;
    font-size: 0.92rem;
  }

  .check-name {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    min-width: 0;
  }

  .glyph {
    width: 14px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
    color: var(--k-fg);
  }

  .glyph-fail { color: var(--k-error-text); }

  .doctor-row {
    padding: 5px 0;
    border-bottom: 1px solid var(--k-rule);
    display: flex;
    flex-direction: column;
    gap: 3px;
  }

  .doctor-row:last-child {
    border-bottom: none;
    padding-bottom: 0;
  }

  .doctor-top {
    display: flex;
    align-items: center;
    gap: 7px;
    font-size: 0.92rem;
    font-weight: 600;
  }

  .doctor-desc {
    padding-left: 21px;
    font-size: 0.88rem;
    color: var(--k-muted);
    overflow-wrap: anywhere;
  }

  .btn-primary {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 6px 12px;
    min-height: 28px;
    border-radius: 3px;
    font-size: 0.92rem;
    font-weight: 600;
    background: var(--vscode-button-background, #0e639c);
    color: var(--vscode-button-foreground, #ffffff);
    align-self: flex-start;
    margin-top: 4px;
  }

  .btn-primary:hover { background: var(--vscode-button-hoverBackground, #1177bb); }

  .inline-links {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 8px;
    margin-top: 4px;
  }

  .text-link {
    font-size: 0.92rem;
    color: var(--k-link);
    padding: 4px 6px;
    min-height: 24px;
  }

  .text-link:hover {
    color: var(--k-link-active);
    background: var(--k-hover);
    text-decoration: underline;
  }

  .footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 9px 14px 14px;
    font-size: 0.85rem;
    color: var(--k-muted);
  }

  .empty {
    padding: 14px;
    color: var(--k-fg);
    font-size: 0.92rem;
    display: flex;
    flex-direction: column;
    gap: 6px;
  }

  .empty h2 {
    font-size: 1rem;
    font-weight: 600;
  }

  @media (forced-colors: active) {
    :root {
      --k-bg: Canvas;
      --k-fg: CanvasText;
      --k-muted: CanvasText;
      --k-link: LinkText;
      --k-error: CanvasText;
      --k-warn: CanvasText;
      --k-rule: ButtonBorder;
      --k-border: ButtonBorder;
    }

    button, .state-badge, .status-text, .code {
      border: 1px solid ButtonBorder;
      forced-color-adjust: auto;
    }

    .repo-tab.active {
      border-bottom: 2px solid Highlight;
    }

    button:focus-visible {
      outline: 2px solid Highlight;
    }
  }
`;
