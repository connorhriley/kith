export const WEBVIEW_STYLES = `
  :root {
    --k-bg: var(--vscode-sideBar-background, #141414);
    --k-hover: color-mix(in srgb, var(--vscode-foreground, #ccc) 5%, transparent);
    --k-subtle: color-mix(in srgb, var(--vscode-foreground, #ccc) 3%, transparent);
    --k-rule: color-mix(in srgb, var(--vscode-foreground, #ccc) 9%, transparent);
    --k-fg: var(--vscode-foreground, #d4d4d4);
    --k-muted: var(--vscode-descriptionForeground, #8a8a8e);
    --k-blue: var(--vscode-charts-blue, #58a6ff);
    --k-purple: var(--vscode-charts-purple, #bc8cff);
    --k-orange: var(--vscode-charts-orange, #e29b4d);
    --k-green: var(--vscode-charts-green, #4ec994);
    --k-yellow: var(--vscode-charts-yellow, #d9c05b);
    --k-red: var(--vscode-charts-red, #f14c4c);
    --k-mono: var(--vscode-editor-font-family, ui-monospace, SFMono-Regular, Menlo, monospace);
    --k-sans: var(--vscode-font-family, -apple-system, BlinkMacSystemFont, sans-serif);
  }

  * { box-sizing: border-box; }

  html, body {
    margin: 0;
    padding: 0;
    background: var(--k-bg);
    color: var(--k-fg);
    font-family: var(--k-sans);
    font-size: 12px;
    line-height: 1.45;
    overflow-x: hidden;
    -webkit-font-smoothing: antialiased;
  }

  button {
    font-family: inherit;
    font-size: inherit;
    color: inherit;
    background: none;
    border: none;
    padding: 0;
    cursor: pointer;
  }

  button:focus-visible {
    outline: 1px solid var(--vscode-focusBorder, var(--k-blue));
    outline-offset: 1px;
  }

  .app { display: flex; flex-direction: column; }

  .repo-tabs {
    display: flex;
    gap: 12px;
    padding: 6px 14px 0;
    border-bottom: 1px solid var(--k-rule);
    overflow-x: auto;
  }

  .repo-tab {
    padding: 5px 0 7px;
    font-size: 11.5px;
    color: var(--k-muted);
    border-bottom: 1.5px solid transparent;
    white-space: nowrap;
  }

  .repo-tab:hover { color: var(--k-fg); }

  .repo-tab.active {
    color: var(--k-fg);
    font-weight: 500;
    border-bottom-color: var(--k-fg);
  }

  .repo-bar {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 10px;
    padding: 11px 14px 10px;
    border-bottom: 1px solid var(--k-rule);
  }

  .repo-left {
    display: flex;
    align-items: baseline;
    gap: 7px;
    min-width: 0;
  }

  .repo-name {
    font-size: 13px;
    font-weight: 600;
    letter-spacing: -0.01em;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .repo-mode {
    font-size: 11px;
    color: var(--k-muted);
    white-space: nowrap;
  }

  .status-text {
    font-size: 11px;
    font-weight: 500;
    white-space: nowrap;
    flex-shrink: 0;
  }

  .st-ok { color: var(--k-green); }
  .st-active { color: var(--k-blue); }
  .st-conflict { color: var(--k-red); }
  .st-warn { color: var(--k-orange); }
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
    font-size: 10.5px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
    color: var(--k-muted);
  }

  .section-title .num {
    font-weight: 500;
    margin-left: 4px;
    font-variant-numeric: tabular-nums;
  }

  .section-title.danger { color: var(--k-red); }
  .section-title.warn { color: var(--k-orange); }

  .quiet-action {
    font-size: 11px;
    color: var(--k-muted);
    transition: color 100ms ease;
  }

  .quiet-action:hover { color: var(--k-fg); }

  .code {
    font-family: var(--k-mono);
    font-size: 10.5px;
    font-weight: 600;
    letter-spacing: 0.01em;
    flex-shrink: 0;
  }

  .c-blue { color: var(--k-blue); }
  .c-purple { color: var(--k-purple); }
  .c-orange { color: var(--k-orange); }
  .c-green { color: var(--k-green); }
  .c-yellow { color: var(--k-yellow); }
  .c-red { color: var(--k-red); }

  .conflict-section { background: color-mix(in srgb, var(--k-red) 6%, transparent); }
  .warn-section { background: color-mix(in srgb, var(--k-orange) 6%, transparent); }

  .conflict-row {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 4px 0;
  }

  .conflict-row + .conflict-row {
    border-top: 1px solid color-mix(in srgb, var(--k-red) 14%, transparent);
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
  }

  .conflict-file-btn:hover .file-name { text-decoration: underline; }

  .file-path {
    font-family: var(--k-mono);
    font-size: 11.5px;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .file-dir { color: var(--k-muted); }
  .file-name { color: var(--k-fg); font-weight: 600; }

  .sev {
    font-size: 10px;
    font-weight: 600;
    text-transform: uppercase;
    letter-spacing: 0.04em;
    color: var(--k-red);
    flex-shrink: 0;
  }

  .conflict-meta {
    font-size: 11px;
    color: var(--k-muted);
    display: flex;
    align-items: baseline;
    flex-wrap: wrap;
    gap: 5px;
  }

  .conflict-peer {
    color: var(--k-fg);
    display: inline-flex;
    align-items: baseline;
    gap: 4px;
  }

  .agent-item {
    display: flex;
    flex-direction: column;
    gap: 4px;
    padding: 2px 0 8px;
    border-bottom: 1px solid var(--k-rule);
    min-width: 0;
  }

  .agent-item:last-child {
    padding-bottom: 0;
    border-bottom: none;
  }

  .agent-head {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 8px;
    min-width: 0;
  }

  .agent-left {
    display: flex;
    align-items: baseline;
    gap: 6px;
    min-width: 0;
  }

  .agent-client {
    font-size: 12px;
    font-weight: 600;
    color: var(--k-fg);
    white-space: nowrap;
  }

  .agent-sub {
    font-size: 11px;
    color: var(--k-muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .agent-right {
    display: flex;
    align-items: baseline;
    gap: 8px;
    flex-shrink: 0;
    font-size: 11px;
    color: var(--k-muted);
    font-variant-numeric: tabular-nums;
  }

  .agent-state-row {
    display: flex;
    align-items: baseline;
    gap: 6px;
    min-width: 0;
  }

  .state-badge {
    display: inline-block;
    font-size: 10.5px;
    font-weight: 500;
    line-height: 1.3;
    padding: 1px 5px;
    border-radius: 3px;
    background: var(--k-subtle);
    border: 1px solid var(--k-rule);
    color: var(--k-muted);
    white-space: nowrap;
    flex-shrink: 0;
  }

  .state-badge.state-blocked {
    color: var(--k-red);
    background: color-mix(in srgb, var(--k-red) 10%, transparent);
    border-color: color-mix(in srgb, var(--k-red) 28%, transparent);
  }

  .state-badge.state-working {
    color: var(--k-fg);
  }

  .state-badge.state-ready {
    color: var(--k-green);
    background: color-mix(in srgb, var(--k-green) 8%, transparent);
    border-color: color-mix(in srgb, var(--k-green) 22%, transparent);
  }

  .state-badge.state-idle {
    color: var(--k-muted);
  }

  .state-reason {
    font-size: 11px;
    color: var(--k-muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
    min-width: 0;
  }

  .agent-task {
    font-size: 11.5px;
    color: var(--k-fg);
    opacity: 0.9;
  }

  .agent-branch {
    font-family: var(--k-mono);
    font-size: 10.5px;
    color: var(--k-muted);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .file-list {
    display: flex;
    flex-direction: column;
    gap: 1px;
    margin-top: 2px;
  }

  .file-link {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 3px 6px;
    margin: 0 -6px;
    border-radius: 4px;
    font-family: var(--k-mono);
    font-size: 11px;
    color: var(--k-fg);
    text-align: left;
    min-width: 0;
  }

  .file-link:hover { background: var(--k-hover); }
  .file-link.static { cursor: default; color: var(--k-muted); }
  .file-link.static:hover { background: none; }

  .file-icon {
    color: var(--k-muted);
    flex-shrink: 0;
    display: inline-flex;
  }

  .row-list { display: flex; flex-direction: column; }

  .list-row {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 10px;
    padding: 4px 0;
    font-size: 11.5px;
    min-width: 0;
  }

  .list-row + .list-row {
    border-top: 1px solid color-mix(in srgb, var(--k-rule) 65%, transparent);
  }

  .row-btn {
    display: flex;
    align-items: baseline;
    justify-content: space-between;
    gap: 10px;
    padding: 4px 6px;
    margin: 0 -6px;
    border-radius: 4px;
    width: calc(100% + 12px);
    text-align: left;
    font-size: 11.5px;
    min-width: 0;
  }

  .row-btn:hover { background: var(--k-hover); }

  .row-stack-btn {
    display: flex;
    flex-direction: column;
    gap: 1px;
    padding: 4px 6px;
    margin: 0 -6px;
    border-radius: 4px;
    width: calc(100% + 12px);
    text-align: left;
    min-width: 0;
  }

  .row-stack-btn:hover { background: var(--k-hover); }

  .mono { font-family: var(--k-mono); font-size: 11px; }
  .muted { color: var(--k-muted); font-size: 11px; }
  .num-col { font-family: var(--k-mono); font-size: 11px; font-variant-numeric: tabular-nums; flex-shrink: 0; }
  .truncate { white-space: nowrap; overflow: hidden; text-overflow: ellipsis; min-width: 0; }

  .stat-strip {
    display: grid;
    grid-template-columns: repeat(4, minmax(0, 1fr));
    gap: 6px;
    padding: 4px 0 6px;
    border-bottom: 1px solid var(--k-rule);
  }

  .stat-val {
    font-size: 15px;
    font-weight: 600;
    font-variant-numeric: tabular-nums;
    line-height: 1.2;
  }

  .stat-lbl {
    font-size: 10px;
    color: var(--k-muted);
    margin-top: 2px;
  }

  .subhead {
    font-size: 10px;
    font-weight: 600;
    letter-spacing: 0.04em;
    text-transform: uppercase;
    color: var(--k-muted);
    margin-top: 4px;
  }

  .idle-copy {
    margin: 0;
    font-size: 11.5px;
    color: var(--k-muted);
  }

  .check-line {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 3px 0;
    font-size: 11.5px;
  }

  .check-name {
    display: inline-flex;
    align-items: center;
    gap: 7px;
    min-width: 0;
  }

  .glyph {
    width: 12px;
    display: inline-flex;
    align-items: center;
    justify-content: center;
    flex-shrink: 0;
  }

  .doctor-row {
    padding: 5px 0;
    border-bottom: 1px solid color-mix(in srgb, var(--k-rule) 65%, transparent);
    display: flex;
    flex-direction: column;
    gap: 2px;
  }

  .doctor-row:last-child {
    border-bottom: none;
    padding-bottom: 0;
  }

  .doctor-top {
    display: flex;
    align-items: center;
    gap: 7px;
    font-size: 11.5px;
    font-weight: 500;
  }

  .doctor-desc {
    padding-left: 19px;
    font-size: 11px;
    color: var(--k-muted);
    word-break: break-word;
  }

  .btn-primary {
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 5px 11px;
    border-radius: 3px;
    font-size: 11.5px;
    font-weight: 500;
    background: var(--vscode-button-background, #0e639c);
    color: var(--vscode-button-foreground, #ffffff);
    align-self: flex-start;
    margin-top: 4px;
  }

  .btn-primary:hover { background: var(--vscode-button-hoverBackground, #1177bb); }

  .inline-links {
    display: flex;
    align-items: center;
    gap: 12px;
    margin-top: 2px;
  }

  .text-link {
    font-size: 11.5px;
    color: var(--k-blue);
  }

  .text-link:hover { text-decoration: underline; }

  .footer {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 8px;
    padding: 9px 14px 14px;
    font-size: 10.5px;
    color: var(--k-muted);
  }

  .empty {
    padding: 14px;
    color: var(--k-muted);
    font-size: 11.5px;
  }

  .empty strong {
    display: block;
    color: var(--k-fg);
    font-size: 12px;
    margin-bottom: 4px;
  }
`;
