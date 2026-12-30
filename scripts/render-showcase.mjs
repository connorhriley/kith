#!/usr/bin/env node
/**
 * Renders crisp 2x product visuals for README.md using headless Chrome + Pillow:
 *   1. assets/brand/readme-preview.png  — Static overview: macOS menu bar + VS Code Explorer badges + blocked collision terminal
 *   2. assets/brand/kith-demo.gif       — Animated 6-step product walkthrough showing parallel agents, 3ms collision block,
 *                                         Explorer lock badges, scoped commit, and macOS menu bar live status.
 *
 * Uses authentic Kith 0.5.3 UI markup, real monochrome client icons (assets/brand/clients/),
 * and exact Kith 0.5.3 hook/CLI output formatting.
 *
 * Usage: node scripts/render-showcase.mjs
 */
import { execFileSync } from 'node:child_process';
import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const ROOT = path.resolve(path.dirname(fileURLToPath(import.meta.url)), '..');
const CHROME_CANDIDATES = [
  process.env.CHROME_PATH,
  '/Applications/Google Chrome.app/Contents/MacOS/Google Chrome',
  '/Applications/Brave Browser.app/Contents/MacOS/Brave Browser',
  '/usr/bin/google-chrome',
  '/usr/bin/chromium',
].filter(Boolean);

const CHROME = CHROME_CANDIDATES.find((p) => fs.existsSync(p));
if (!CHROME) {
  console.error('Could not find Chrome/Chromium. Set CHROME_PATH and re-run.');
  process.exit(1);
}

const KITH_MARK_LOWER = 'M25 57L49 33L89 73Q92 76 92 80V96Q92 100 88 100H69Q65 100 62 97Z';
const KITH_MARK_UPPER = 'M8 44L58 1Q59 0 63 0H81Q85 0 85 4V18Q85 21 82 24L8 87Q6 89 6 85V49Q6 46 8 44Z';

function kithMarkSvg(size, colorUpper = '#22C55E', colorLower = '#0B5D47') {
  return `<svg width="${size}" height="${size}" viewBox="0 0 100 100" fill="none" xmlns="http://www.w3.org/2000/svg" style="display:block;flex-shrink:0;">
    <path d="${KITH_MARK_LOWER}" fill="${colorLower}"/>
    <path d="${KITH_MARK_UPPER}" fill="${colorUpper}"/>
  </svg>`;
}

function loadClientUri(name, variant = 'light') {
  const p = path.join(ROOT, 'assets/brand/clients', `${name}-${variant}.png`);
  return `data:image/png;base64,${fs.readFileSync(p).toString('base64')}`;
}

const CLIENTS = {
  claude: loadClientUri('claude', 'light'),
  cursor: loadClientUri('cursor', 'light'),
  codex: loadClientUri('codex', 'light'),
  gemini: loadClientUri('gemini', 'light'),
};

const BASE_STYLES = `
  * { box-sizing: border-box; margin: 0; padding: 0; }
  html, body {
    width: 100vw;
    height: 100vh;
    overflow: hidden;
    font-family: -apple-system, BlinkMacSystemFont, "SF Pro Text", "Segoe UI", system-ui, sans-serif;
    -webkit-font-smoothing: antialiased;
    text-rendering: optimizeLegibility;
    color: #ECEFEF;
  }
  .mono {
    font-family: "SF Mono", ui-monospace, Menlo, Consolas, monospace;
  }
`;

/**
 * Animated / static showcase canvas (1160x620):
 * Left:   macOS menu bar dropdown (real Kith.app layout: header, Blocked banner, active sessions with client marks + task subtitles, Worktrees, Enforcement)
 * Center: VS Code / Cursor Explorer + Kith sidebar (C1, X1, ! badges + Conflicts + Agents)
 * Right:  Terminal showing exact Kith 0.5.3 pre-tool hook block (~3 ms) & scoped commit
 */
function buildShowcaseHtml(step) {
  // step 0: Claude starts editing src/auth/token.ts (claimed, calm)
  // step 1: Cursor edits src/billing/charge.ts in parallel (disjoint, both green)
  // step 2: Cursor attempts src/auth/token.ts -> BLOCKED in 3 ms + macOS alert + Explorer ! badge
  // step 3: Cursor pivots to src/billing/retry.ts -> allowed; Claude runs scoped `kith commit`
  // step 4: `kith commit` lands only src/auth/token.ts; Cursor's dirty billing files stay untouched
  const isBlocked = step === 2;
  const hasCursor = step >= 1;
  const isCommitted = step >= 4;
  const isPivoted = step >= 3;

  const statusPill = isBlocked
    ? { text: '1 blocked', color: '#F87171', dot: '#EF4444' }
    : isCommitted
      ? { text: '2 active · committed', color: '#34D399', dot: '#22C55E' }
      : hasCursor
        ? { text: '2 active', color: '#34D399', dot: '#22C55E' }
        : { text: '1 active', color: '#34D399', dot: '#22C55E' };

  const menuBarBadge = isBlocked ? ' !' : hasCursor ? ' 2' : ' 1';
  const menuBarBadgeColor = isBlocked ? '#F87171' : '#ECEFEF';

  const stepLabels = [
    '1 / 5 · Claude claims src/auth/token.ts silently on first edit',
    '2 / 5 · Cursor edits src/billing/charge.ts in parallel with zero friction',
    '3 / 5 · Cursor tries src/auth/token.ts: blocked in 2.8 ms before write',
    '4 / 5 · Cursor pivots cleanly; Claude runs scoped kith commit',
    '5 / 5 · Auth commit lands on main; Cursor’s uncommitted files stay intact',
  ];

  // Terminal lines per step
  const termLines = [];
  termLines.push(`<div class="tl"><span class="p-claude">claude</span> <span class="dim">Edit</span> <span class="fp">src/auth/token.ts</span> <span class="ok">✓ locked (2.4 ms)</span></div>`);
  if (step >= 1) {
    termLines.push(`<div class="tl"><span class="p-cursor">cursor</span> <span class="dim">Edit</span> <span class="fp">src/billing/charge.ts</span> <span class="ok">✓ locked (2.1 ms)</span></div>`);
  }
  if (step >= 2) {
    termLines.push(`<div class="tl"><span class="p-cursor">cursor</span> <span class="dim">Edit</span> <span class="fp">src/auth/token.ts</span> <span class="err">✕ exit 2 (2.8 ms)</span></div>`);
    termLines.push(`
      <div class="block-box">
        <div class="bb-head">KITH LOCK GUARD · BLOCKED</div>
        <div class="bb-row"><span class="bb-k">File:</span> src/auth/token.ts</div>
        <div class="bb-row"><span class="bb-k">Held by:</span> claude-9f2a <span class="dim">(main, active 4s ago)</span></div>
        <div class="bb-row"><span class="bb-k">Reason:</span> Token rotation middleware</div>
        <div class="bb-hint">Pivot to another file, or run <code>kith brief</code> to check open scopes.</div>
      </div>
    `);
  }
  if (step >= 3) {
    termLines.push(`<div class="tl"><span class="p-cursor">cursor</span> <span class="dim">Edit</span> <span class="fp">src/billing/retry.ts</span> <span class="ok">✓ locked (1.9 ms)</span></div>`);
    termLines.push(`<div class="tl"><span class="prompt">$</span> <span class="cmd">kith commit -m "Add token rotation"</span></div>`);
  }
  if (step >= 4) {
    termLines.push(`<div class="tl indent"><span class="ok">Committed 8c4e1a2</span> <span class="dim">(1 file: src/auth/token.ts)</span></div>`);
    termLines.push(`<div class="tl"><span class="prompt">$</span> <span class="cmd">git status --short</span></div>`);
    termLines.push(`<div class="tl indent"><span class="warn"> M</span> src/billing/charge.ts  <span class="dim"># Cursor's work untouched</span></div>`);
    termLines.push(`<div class="tl indent"><span class="warn"> M</span> src/billing/retry.ts</div>`);
  }

  // Explorer tree rows
  const tokenBadge = isBlocked
    ? `<span class="ex-badge ex-conflict">!</span>`
    : isCommitted
      ? `<span class="ex-badge ex-clean">✓</span>`
      : `<span class="ex-badge ex-c1">C1</span>`;

  const chargeBadge = hasCursor ? `<span class="ex-badge ex-x1">X1</span>` : '';
  const retryBadge = isPivoted ? `<span class="ex-badge ex-x1">X1</span>` : '';

  return `<!doctype html>
<html>
<head>
<meta charset="utf-8">
<style>
  ${BASE_STYLES}
  body {
    background:
      radial-gradient(900px 500px at 14% 8%, rgba(34, 197, 94, 0.13), transparent 62%),
      radial-gradient(700px 440px at 88% 92%, rgba(11, 93, 71, 0.16), transparent 60%),
      linear-gradient(180deg, #0D1110 0%, #090C0B 100%);
    padding: 20px 24px 18px;
    display: flex;
    flex-direction: column;
    gap: 14px;
  }

  /* macOS top strip */
  .topbar {
    height: 30px;
    background: rgba(24, 29, 27, 0.85);
    border: 1px solid rgba(255,255,255,0.09);
    border-radius: 9px;
    padding: 0 14px;
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 12px;
    color: #9CA6A1;
    flex-shrink: 0;
  }
  .topbar-left { display: flex; align-items: center; gap: 14px; }
  .topbar-right { display: flex; align-items: center; gap: 14px; }
  .mb-pill {
    display: inline-flex;
    align-items: center;
    gap: 5px;
    padding: 2px 8px;
    border-radius: 5px;
    background: rgba(255,255,255,0.10);
    color: ${menuBarBadgeColor};
    font-weight: 600;
    font-size: 12px;
  }

  /* Main 3-panel stage */
  .stage {
    flex: 1;
    min-height: 0;
    display: grid;
    grid-template-columns: 300px 292px 1fr;
    gap: 16px;
  }

  /* Panel 1: Native macOS Menu Bar Popover */
  .menubar-card {
    background: rgba(26, 30, 29, 0.94);
    border: 1px solid rgba(255,255,255,0.12);
    border-radius: 13px;
    box-shadow: 0 22px 48px rgba(0,0,0,0.48);
    padding: 12px;
    display: flex;
    flex-direction: column;
    gap: 8px;
  }
  .mb-head {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 2px 4px 6px;
    border-bottom: 1px solid rgba(255,255,255,0.08);
  }
  .mb-head-l { display: flex; align-items: center; gap: 9px; }
  .mb-ws { font-size: 13.5px; font-weight: 600; color: #F3F6F4; }
  .mb-status { font-size: 11.5px; font-weight: 500; color: ${statusPill.color}; display: flex; align-items: center; gap: 5px; }
  .dot { width: 6px; height: 6px; border-radius: 50%; background: ${statusPill.dot}; display: inline-block; }
  .mb-sec { font-size: 10.5px; font-weight: 600; letter-spacing: 0.04em; text-transform: uppercase; color: #7C8782; padding: 2px 6px 0; }
  .mb-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 7px 8px;
    border-radius: 7px;
    background: rgba(255,255,255,0.03);
    border: 1px solid rgba(255,255,255,0.04);
  }
  .mb-row.alert {
    background: rgba(239, 68, 68, 0.13);
    border-color: rgba(239, 68, 68, 0.35);
  }
  .mb-row-l { display: flex; align-items: center; gap: 9px; min-width: 0; }
  .mb-row-t { font-size: 12.5px; font-weight: 500; color: #EFF3F1; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .mb-row-s { font-size: 11px; color: #96A19C; margin-top: 1px; white-space: nowrap; overflow: hidden; text-overflow: ellipsis; }
  .mb-row.alert .mb-row-t { color: #FCA5A5; }
  .mb-row.alert .mb-row-s { color: #FECACA; }
  .chev { color: #67716D; font-size: 12px; flex-shrink: 0; }
  .mb-sep { height: 1px; background: rgba(255,255,255,0.08); margin: 2px 0; }
  .mb-foot {
    margin-top: auto;
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 6px 6px 2px;
    border-top: 1px solid rgba(255,255,255,0.08);
    font-size: 11px;
    color: #88938E;
  }
  .mb-mode { color: #34D399; font-weight: 600; }

  /* Panel 2: VS Code / Cursor Explorer + Kith Sidebar */
  .editor-card {
    background: #181B1A;
    border: 1px solid rgba(255,255,255,0.11);
    border-radius: 13px;
    box-shadow: 0 22px 48px rgba(0,0,0,0.44);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }
  .card-titlebar {
    height: 34px;
    padding: 0 12px;
    background: #1E2221;
    border-bottom: 1px solid rgba(255,255,255,0.07);
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 11.5px;
    color: #9CA6A1;
    flex-shrink: 0;
  }
  .dots { display: flex; gap: 6px; }
  .dots span { width: 9px; height: 9px; border-radius: 50%; background: rgba(255,255,255,0.16); }
  .ed-section { padding: 10px 12px; border-bottom: 1px solid rgba(255,255,255,0.07); }
  .ed-section:last-child { border-bottom: none; flex: 1; }
  .ed-head {
    font-size: 10.5px;
    font-weight: 600;
    letter-spacing: 0.05em;
    text-transform: uppercase;
    color: #85908B;
    margin-bottom: 7px;
    display: flex;
    align-items: center;
    justify-content: space-between;
  }
  .tree-row {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 4px 6px;
    border-radius: 5px;
    font-size: 12px;
    color: #D6DCD9;
  }
  .tree-row.hi { background: rgba(239, 68, 68, 0.14); color: #FECACA; }
  .tree-row.dir { color: #96A19C; font-weight: 500; }
  .tree-indent-1 { padding-left: 16px; }
  .tree-indent-2 { padding-left: 28px; }
  .ex-badge {
    font-size: 10.5px;
    font-weight: 700;
    padding: 1px 6px;
    border-radius: 4px;
    font-family: "SF Mono", ui-monospace, Menlo, monospace;
  }
  .ex-c1 { background: rgba(34, 197, 94, 0.18); color: #4ADE80; }
  .ex-x1 { background: rgba(96, 165, 250, 0.18); color: #93C5FD; }
  .ex-conflict { background: rgba(239, 68, 68, 0.25); color: #FCA5A5; }
  .ex-clean { background: rgba(34, 197, 94, 0.15); color: #34D399; }

  .agent-mini {
    padding: 7px 8px;
    border-radius: 7px;
    background: rgba(255,255,255,0.03);
    border: 1px solid rgba(255,255,255,0.06);
    margin-bottom: 6px;
  }
  .agent-mini-top { display: flex; align-items: center; justify-content: space-between; font-size: 12px; font-weight: 600; }
  .agent-mini-sub { font-size: 11px; color: #929D98; margin-top: 3px; }
  .st-tag { font-size: 10px; font-weight: 600; padding: 1px 6px; border-radius: 4px; }
  .st-work { background: rgba(34,197,94,0.16); color: #4ADE80; }
  .st-blk { background: rgba(239,68,68,0.22); color: #FCA5A5; }
  .st-rdy { background: rgba(96,165,250,0.18); color: #93C5FD; }

  /* Panel 3: Terminal */
  .term-card {
    background: #121615;
    border: 1px solid rgba(255,255,255,0.11);
    border-radius: 13px;
    box-shadow: 0 22px 48px rgba(0,0,0,0.48);
    display: flex;
    flex-direction: column;
    overflow: hidden;
  }
  .term-body {
    flex: 1;
    padding: 14px 16px;
    display: flex;
    flex-direction: column;
    gap: 8px;
    font-size: 12.2px;
    line-height: 1.48;
  }
  .tl { display: flex; align-items: baseline; gap: 8px; flex-wrap: wrap; }
  .tl.indent { padding-left: 16px; }
  .p-claude {
    font-size: 10.5px; font-weight: 600; padding: 1px 6px; border-radius: 4px;
    background: rgba(34,197,94,0.16); color: #4ADE80;
  }
  .p-cursor {
    font-size: 10.5px; font-weight: 600; padding: 1px 6px; border-radius: 4px;
    background: rgba(96,165,250,0.16); color: #93C5FD;
  }
  .fp { color: #EEF2F0; font-weight: 500; }
  .dim { color: #838E89; }
  .ok { color: #34D399; font-weight: 500; }
  .err { color: #F87171; font-weight: 600; }
  .warn { color: #FBBF24; font-weight: 600; }
  .prompt { color: #22C55E; font-weight: 700; }
  .cmd { color: #F3F6F4; font-weight: 500; }

  .block-box {
    margin: 2px 0;
    padding: 10px 12px;
    border-radius: 8px;
    background: rgba(239, 68, 68, 0.09);
    border: 1px solid rgba(239, 68, 68, 0.35);
    display: flex;
    flex-direction: column;
    gap: 3px;
    font-size: 11.5px;
  }
  .bb-head { color: #FCA5A5; font-weight: 700; letter-spacing: 0.03em; margin-bottom: 2px; }
  .bb-row { color: #E5EAE8; }
  .bb-k { color: #9CA6A1; display: inline-block; width: 66px; flex-shrink: 0; }
  .bb-hint { color: #CBD4D0; margin-top: 3px; font-size: 11px; }
  .bb-hint code { background: rgba(255,255,255,0.09); padding: 1px 5px; border-radius: 4px; color: #F3F6F4; }

  /* Bottom progress caption bar */
  .caption-bar {
    height: 36px;
    padding: 0 14px;
    border-radius: 9px;
    background: rgba(255,255,255,0.04);
    border: 1px solid rgba(255,255,255,0.08);
    display: flex;
    align-items: center;
    justify-content: space-between;
    font-size: 12px;
    flex-shrink: 0;
  }
  .cap-text { color: #E2E8E5; font-weight: 500; }
  .cap-steps { display: flex; gap: 6px; }
  .cap-dot { width: 22px; height: 4px; border-radius: 99px; background: rgba(255,255,255,0.14); }
  .cap-dot.on { background: #22C55E; }
  .cap-dot.blk { background: #EF4444; }
</style>
</head>
<body>
  <div class="topbar">
    <div class="topbar-left">
      <strong style="color:#EFF3F1;">Kith 0.5.3</strong>
      <span>Native macOS menu bar · VS Code / Cursor sidebar · ~3 ms local daemon</span>
    </div>
    <div class="topbar-right">
      <span class="mb-pill">${kithMarkSvg(13, '#22C55E', '#0B5D47')}<span>${menuBarBadge}</span></span>
      <span class="mono" style="font-size:11px;">kithd.sock · 4.2 MB RAM</span>
    </div>
  </div>

  <div class="stage">
    <!-- Panel 1: macOS Menu Bar Popover -->
    <div class="menubar-card">
      <div class="mb-head">
        <div class="mb-head-l">
          ${kithMarkSvg(18)}
          <div>
            <div class="mb-ws">acme-api</div>
            <div class="mb-status"><span class="dot"></span>${statusPill.text}</div>
          </div>
        </div>
        <span class="mono" style="font-size:10.5px;color:#7C8782;">main</span>
      </div>

      ${isBlocked ? `
      <div class="mb-sec">Blocked</div>
      <div class="mb-row alert">
        <div class="mb-row-l">
          <div style="width:16px;height:16px;border-radius:50%;background:#EF4444;color:#fff;font-size:11px;font-weight:700;display:flex;align-items:center;justify-content:center;flex-shrink:0;">!</div>
          <div style="min-width:0;">
            <div class="mb-row-t">src/auth/token.ts · Blocked</div>
            <div class="mb-row-s">Cursor blocked by Claude · 2.8 ms</div>
          </div>
        </div>
        <span class="chev">›</span>
      </div>
      ` : ''}

      <div class="mb-sec">Active Sessions</div>
      <div class="mb-row">
        <div class="mb-row-l">
          <img src="${CLIENTS.claude}" style="width:16px;height:16px;opacity:0.92;flex-shrink:0;" />
          <div style="min-width:0;">
            <div class="mb-row-t">Claude · acme-api ${isCommitted ? '' : '(1)'}</div>
            <div class="mb-row-s">${isCommitted ? 'Committed 8c4e1a2 · main' : 'Token rotation middleware'}</div>
          </div>
        </div>
        <span class="chev">›</span>
      </div>

      ${hasCursor ? `
      <div class="mb-row">
        <div class="mb-row-l">
          <img src="${CLIENTS.cursor}" style="width:16px;height:16px;opacity:0.92;flex-shrink:0;" />
          <div style="min-width:0;">
            <div class="mb-row-t">Cursor · acme-api (${isPivoted ? 2 : 1})</div>
            <div class="mb-row-s">${isBlocked ? 'Blocked · src/auth/token.ts' : 'Billing retry & charge flow'}</div>
          </div>
        </div>
        <span class="chev">›</span>
      </div>
      ` : ''}

      <div class="mb-row" style="opacity:0.86;">
        <div class="mb-row-l">
          <img src="${CLIENTS.codex}" style="width:16px;height:16px;opacity:0.82;flex-shrink:0;" />
          <div style="min-width:0;">
            <div class="mb-row-t">Codex · kith/export-csv</div>
            <div class="mb-row-s">Isolated worktree · tests passing</div>
          </div>
        </div>
        <span class="chev">›</span>
      </div>

      <div class="mb-sep"></div>
      <div class="mb-row" style="padding:5px 8px;">
        <span style="font-size:12px;color:#CFD6D3;">Repositories (3)</span>
        <span class="chev">›</span>
      </div>
      <div class="mb-row" style="padding:5px 8px;">
        <span style="font-size:12px;color:#CFD6D3;">Worktrees (1)</span>
        <span class="chev">›</span>
      </div>
      ${isBlocked ? '' : `
      <div class="mb-row" style="padding:5px 8px;">
        <span style="font-size:12px;color:#CFD6D3;">Handoffs (2)</span>
        <span class="chev">›</span>
      </div>`}

      <div class="mb-foot">
        <span>Enforcement</span>
        <span class="mb-mode">Block ✓</span>
      </div>
    </div>

    <!-- Panel 2: VS Code / Cursor Explorer + Sidebar -->
    <div class="editor-card">
      <div class="card-titlebar">
        <div class="dots"><span></span><span></span><span></span></div>
        <span style="font-weight:600;color:#DCE2DF;">Cursor · Explorer &amp; Kith</span>
        <span class="mono" style="font-size:10.5px;color:#34D399;">LIVE</span>
      </div>

      <div class="ed-section">
        <div class="ed-head"><span>Explorer · acme-api</span><span>Lock Badges</span></div>
        <div class="tree-row dir">▾ src</div>
        <div class="tree-row dir tree-indent-1">▾ auth</div>
        <div class="tree-row tree-indent-2 ${isBlocked ? 'hi' : ''}">
          <span class="mono" style="font-size:11.5px;">token.ts</span>
          ${tokenBadge}
        </div>
        <div class="tree-row dir tree-indent-1">▾ billing</div>
        <div class="tree-row tree-indent-2">
          <span class="mono" style="font-size:11.5px;">charge.ts</span>
          ${chargeBadge}
        </div>
        <div class="tree-row tree-indent-2">
          <span class="mono" style="font-size:11.5px;">retry.ts</span>
          ${retryBadge}
        </div>
      </div>

      <div class="ed-section">
        <div class="ed-head"><span>Kith Fleet Sidebar</span><span>${hasCursor ? 2 : 1} agents</span></div>
        <div class="agent-mini">
          <div class="agent-mini-top">
            <span>[C1] Claude</span>
            <span class="st-tag ${isCommitted ? 'st-rdy' : 'st-work'}">${isCommitted ? 'Committed' : 'Working'}</span>
          </div>
          <div class="agent-mini-sub mono">${isCommitted ? 'main @ 8c4e1a2' : 'src/auth/token.ts'}</div>
        </div>
        ${hasCursor ? `
        <div class="agent-mini">
          <div class="agent-mini-top">
            <span>[X1] Cursor</span>
            <span class="st-tag ${isBlocked ? 'st-blk' : 'st-work'}">${isBlocked ? 'Blocked' : 'Working'}</span>
          </div>
          <div class="agent-mini-sub mono">${isPivoted ? 'src/billing/{charge,retry}.ts' : 'src/billing/charge.ts'}</div>
        </div>
        ` : ''}
      </div>
    </div>

    <!-- Panel 3: Live Hook & Scoped Commit Terminal -->
    <div class="term-card">
      <div class="card-titlebar">
        <div class="dots"><span></span><span></span><span></span></div>
        <span class="mono" style="font-size:11.5px;color:#DCE2DF;">acme-api · kith hook + scoped commit</span>
        <span class="mono" style="font-size:10.5px;color:#838E89;">zsh</span>
      </div>
      <div class="term-body mono">
        ${termLines.join('\n')}
      </div>
    </div>
  </div>

  <div class="caption-bar">
    <span class="cap-text">${stepLabels[step]}</span>
    <div class="cap-steps">
      ${[0, 1, 2, 3, 4]
        .map((i) => `<span class="cap-dot ${i === step ? (i === 2 ? 'blk' : 'on') : i < step ? 'on' : ''}"></span>`)
        .join('')}
    </div>
  </div>
</body>
</html>`;
}

const tmpDir = fs.mkdtempSync('/tmp/kith-showcase-');
const chromeProfileDir = path.join(tmpDir, 'profile');
fs.mkdirSync(chromeProfileDir, { recursive: true });

try {
  const framePaths = [];
  for (let step = 0; step < 5; step++) {
    const htmlPath = path.join(tmpDir, `step-${step}.html`);
    const pngPath = path.join(tmpDir, `step-${step}.png`);
    fs.writeFileSync(htmlPath, buildShowcaseHtml(step), 'utf8');
    execFileSync(
      CHROME,
      [
        '--headless=new',
        '--disable-gpu',
        '--no-sandbox',
        `--user-data-dir=${chromeProfileDir}`,
        '--hide-scrollbars',
        '--default-background-color=090C0B',
        '--force-device-scale-factor=2',
        '--window-size=1160,620',
        `--screenshot=${pngPath}`,
        `file://${htmlPath}`,
      ],
      { stdio: 'pipe', timeout: 25000 }
    );
    framePaths.push(pngPath);
    console.log(`rendered frame ${step}: ${(fs.statSync(pngPath).size / 1024).toFixed(1)} KB`);
  }

  // Stitch all 5 steps into an optimized animated GIF (1100x588 for crisp, fast GitHub README loading).
  const gifOut = path.join(ROOT, 'assets/brand/kith-demo.gif');
  const pyScript = `
import sys
from PIL import Image

paths = sys.argv[1:-1]
out = sys.argv[-1]
frames = []
for p in paths:
    im = Image.open(p).convert("RGB").resize((1100, 588), Image.Resampling.LANCZOS)
    frames.append(im.quantize(colors=192, method=Image.Quantize.MEDIANCUT, dither=Image.Dither.FLOYDSTEINBERG))

durations = [1900, 1900, 3200, 2200, 3400]
frames[0].save(
    out,
    save_all=True,
    append_images=frames[1:],
    duration=durations,
    loop=0,
    optimize=True,
)
`;
  execFileSync('python3', ['-c', pyScript, ...framePaths, gifOut], { stdio: 'inherit' });
  console.log(`saved ${gifOut} (${(fs.statSync(gifOut).size / 1024).toFixed(1)} KB)`);
} finally {
  fs.rmSync(tmpDir, { recursive: true, force: true });
}
