#!/usr/bin/env node
/**
 * Renders Kith's vector/typographic brand assets at 2x Retina:
 * - Transparent adaptive README headers (dark & light)
 * - Flat folded-K avatars (Ink & Paper), lockups, and wordmarks
 *
 * Uses authentic monochrome B/W client PNGs in assets/brand/clients/ and Space Grotesk + IBM Plex.
 * Studio photography banners (social-preview.png, fleet-header.png, extensions/editor/banner.png)
 * are art-directed assets and are not overwritten by this script.
 *
 * Usage: node scripts/render-brand.mjs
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

const FONT_CSS_PATH = '/tmp/kith-brand-fonts/fonts.css';
const FONT_CSS = fs.existsSync(FONT_CSS_PATH)
  ? fs.readFileSync(FONT_CSS_PATH, 'utf8')
  : `@import url('https://fonts.googleapis.com/css2?family=Space+Grotesk:wght@500;600;700&family=IBM+Plex+Sans:wght@400;500;600&family=IBM+Plex+Mono:wght@400;500&display=swap');`;

// Canonical flat folded-K mark geometry.
const KITH_MARK_LOWER = 'M25 57L49 33L89 73Q92 76 92 80V96Q92 100 88 100H69Q65 100 62 97Z';
const KITH_MARK_UPPER = 'M8 44L58 1Q59 0 63 0H81Q85 0 85 4V18Q85 21 82 24L8 87Q6 89 6 85V49Q6 46 8 44Z';

const P = {
  paper: '#F4F1EA',
  paperPlate: '#ECE8DF',
  paperLine: '#DDD7CB',
  paperBorder: '#D4CEC1',
  ink: '#131615',
  inkMuted: '#4F534E',
  inkDim: '#787A73',

  darkBg: '#101312',
  darkPlate: '#151918',
  darkLine: '#232926',
  darkBorder: '#2A312E',
  darkText: '#F2F4F3',
  darkMuted: '#9BA49F',
  darkDim: '#727C77',

  forest: '#0B5D47',
  signal: '#179B52',
  signalBright: '#22C55E',
  amber: '#C87F24',
  amberBright: '#E3A140',
};

function kithMarkSvg(size, { dark = false } = {}) {
  return `<svg width="${size}" height="${size}" viewBox="0 0 100 100" fill="none" xmlns="http://www.w3.org/2000/svg" style="display:block;flex-shrink:0;">
    <path d="${KITH_MARK_LOWER}" fill="${P.forest}"/>
    <path d="${KITH_MARK_UPPER}" fill="${dark ? P.signalBright : P.signal}"/>
  </svg>`;
}

function loadClientDataUri(name, variant) {
  const p = path.join(ROOT, 'assets/brand/clients', `${name}-${variant}.png`);
  return `data:image/png;base64,${fs.readFileSync(p).toString('base64')}`;
}

const CLIENTS = ['claude', 'cursor', 'codex', 'antigravity', 'gemini'];
const CLIENT_URIS = {
  light: Object.fromEntries(CLIENTS.map((c) => [c, loadClientDataUri(c, 'light')])),
  dark: Object.fromEntries(CLIENTS.map((c) => [c, loadClientDataUri(c, 'dark')])),
};

function clientRow({ variant, size = 20, gap = 20, opacity = 0.9 } = {}) {
  const imgs = CLIENTS.map(
    (c) => `<img src="${CLIENT_URIS[variant][c]}" alt="${c}" style="width:${size}px;height:${size}px;display:block;opacity:${opacity};" />`
  ).join('');
  return `<div style="display:inline-flex;align-items:center;gap:${gap}px;">${imgs}</div>`;
}

function lockup({ size = 34, color = P.ink, dark = false, suffix = '' } = {}) {
  const markSize = Math.round(size * 0.92);
  const gap = Math.round(size * 0.27);
  return `<div style="display:inline-flex;align-items:center;gap:${gap}px;">
    ${kithMarkSvg(markSize, { dark })}
    <span class="display" style="font-size:${size}px;font-weight:600;letter-spacing:-0.04em;line-height:1;color:${color};">Kith</span>
    ${
      suffix
        ? `<span class="display" style="font-size:${Math.round(size * 0.84)}px;font-weight:500;letter-spacing:-0.025em;line-height:1;color:${
            dark ? P.darkMuted : P.inkMuted
          };margin-left:-${Math.round(size * 0.06)}px;">${suffix}</span>`
        : ''
    }
  </div>`;
}

const BASE_CSS = `
  ${FONT_CSS}
  * { box-sizing: border-box; margin: 0; padding: 0; }
  html, body {
    font-family: 'IBM Plex Sans', -apple-system, BlinkMacSystemFont, sans-serif;
    -webkit-font-smoothing: antialiased;
    text-rendering: optimizeLegibility;
    background: transparent;
    overflow: hidden;
  }
  .display { font-family: 'Space Grotesk', -apple-system, BlinkMacSystemFont, sans-serif; }
  .mono { font-family: 'IBM Plex Mono', ui-monospace, Menlo, monospace; }
`;

function wrapHtml(body) {
  return `<!doctype html><html><head><meta charset="utf-8"><style>${BASE_CSS}</style></head><body>${body}</body></html>`;
}

// ---------------------------------------------------------------------------
// 1. Transparent README Header (System C, Light + Dark for <picture>)
//    Tight, balanced vertical rhythm with zero box clutter.
//    960 x 216 @ 2x -> 1920 x 432
// ---------------------------------------------------------------------------
function buildReadmeHero({ dark }) {
  const text = dark ? '#F2F5F3' : '#131615';
  const sub = dark ? '#99A39E' : '#50544F';
  const rule = dark ? 'rgba(255,255,255,0.12)' : 'rgba(19,22,21,0.12)';
  const dim = dark ? '#7D8883' : '#73766F';
  const clientVariant = dark ? 'light' : 'dark';

  return wrapHtml(
    `<div style="width:100vw;height:100vh;display:flex;flex-direction:column;align-items:center;justify-content:center;text-align:center;">
      <div style="margin-bottom:14px;">
        ${lockup({ size: 52, color: text, dark })}
      </div>
      <p style="font-size:19px;font-weight:400;letter-spacing:-0.015em;color:${sub};margin-bottom:22px;">
        Stop parallel coding agents from overwriting each other's work
      </p>
      <div style="display:inline-flex;align-items:center;gap:18px;padding:10px 22px;border-top:1px solid ${rule};border-bottom:1px solid ${rule};">
        ${clientRow({ variant: clientVariant, size: 20, gap: 22, opacity: 0.92 })}
        <span style="width:1px;height:14px;background:${rule};"></span>
        <span class="mono" style="font-size:12px;font-weight:500;color:${dim};letter-spacing:0.03em;">+ MCP</span>
      </div>
    </div>`
  );
}

// ---------------------------------------------------------------------------
// 2. Social Preview / OG Card (1280 x 640 @ 2x -> 2560 x 1280)
//    Two-column Swiss composition: left typography & real specs, right clean
//    45-degree interlocking switchboard plate built around real B/W client marks.
// ---------------------------------------------------------------------------
function buildSocialPreview() {
  const plateAgents = [
    { key: 'claude', y: 92, color: P.ink, file: 'auth.ts' },
    { key: 'cursor', y: 176, color: P.signal, file: 'api.ts' },
    { key: 'codex', y: 260, color: P.forest, file: 'billing.ts' },
    { key: 'antigravity', y: 344, color: P.amber, file: 'auth.ts' },
  ];

  const agentBadges = plateAgents
    .map(
      (a) => `
      <div style="position:absolute;left:34px;top:${a.y - 20}px;width:40px;height:40px;border-radius:10px;background:${P.paper};border:1px solid ${P.paperBorder};display:flex;align-items:center;justify-content:center;">
        <img src="${CLIENT_URIS.dark[a.key]}" style="width:21px;height:21px;display:block;" />
      </div>`
    )
    .join('');

  return wrapHtml(
    `<div style="width:100vw;height:100vh;background:${P.paper};color:${P.ink};display:flex;flex-direction:column;border:1px solid ${P.paperBorder};">
      <!-- Top Rail -->
      <div style="height:82px;padding:0 60px;border-bottom:1px solid ${P.paperLine};display:flex;align-items:center;justify-content:space-between;flex-shrink:0;">
        ${lockup({ size: 32, color: P.ink, dark: false })}
        <div class="mono" style="font-size:12.5px;font-weight:500;letter-spacing:0.08em;color:${P.inkMuted};">GO · LOCAL DAEMON · MIT</div>
      </div>

      <!-- Main Split Body -->
      <div style="flex:1;display:flex;min-height:0;">
        <!-- Left 60%: Problem-first headline & plain copy -->
        <div style="width:60%;padding:0 54px 0 60px;display:flex;flex-direction:column;justify-content:center;border-right:1px solid ${P.paperLine};">
          <h1 class="display" style="font-size:62px;font-weight:600;letter-spacing:-0.044em;line-height:1.04;color:${P.ink};margin-bottom:20px;">
            Run agents in parallel.<br>Never overwrite a file.
          </h1>
          <p style="font-size:21px;font-weight:400;line-height:1.45;color:${P.inkMuted};max-width:560px;">
            Stops overlapping edits, tangled commits, port clashes, and broken merges before they hit your repo.
          </p>
        </div>

        <!-- Right 40%: Crisp 45-degree Swiss switchboard plate -->
        <div style="width:40%;background:${P.paperPlate};position:relative;overflow:hidden;">
          <svg width="512" height="466" viewBox="0 0 512 466" fill="none" style="position:absolute;inset:0;">
            <!-- Subtle horizontal construction hairlines -->
            <line x1="0" y1="92" x2="512" y2="92" stroke="#E1DBD0" stroke-width="1"/>
            <line x1="0" y1="176" x2="512" y2="176" stroke="#E1DBD0" stroke-width="1"/>
            <line x1="0" y1="260" x2="512" y2="260" stroke="#E1DBD0" stroke-width="1"/>
            <line x1="0" y1="344" x2="512" y2="344" stroke="#E1DBD0" stroke-width="1"/>

            <!-- Three clean converging 45-degree tracks into main -->
            <path d="M74 92 H194 L278 176 H444" stroke="${P.ink}" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"/>
            <path d="M74 176 H444" stroke="${P.signal}" stroke-width="5.5" stroke-linecap="round"/>
            <path d="M74 260 H194 L278 176" stroke="${P.forest}" stroke-width="5" stroke-linecap="round" stroke-linejoin="round"/>

            <!-- Overlapping 4th agent held on amber siding (aligned bend at x=194) -->
            <path d="M74 344 H194 L230 380 H322" stroke="${P.amber}" stroke-width="4" stroke-linecap="round" stroke-linejoin="round"/>

            <!-- Junction ring & main terminal -->
            <circle cx="278" cy="176" r="10" fill="${P.paperPlate}" stroke="${P.ink}" stroke-width="4"/>
            <circle cx="444" cy="176" r="7" fill="${P.signal}"/>
            <circle cx="322" cy="380" r="5" fill="${P.amber}"/>

            <!-- Precision monospace callouts -->
            <text x="92" y="79" fill="${P.inkDim}" font-family="IBM Plex Mono, monospace" font-size="11.5">src/auth.ts</text>
            <text x="92" y="163" fill="${P.inkDim}" font-family="IBM Plex Mono, monospace" font-size="11.5">src/api.ts</text>
            <text x="92" y="247" fill="${P.inkDim}" font-family="IBM Plex Mono, monospace" font-size="11.5">src/billing.ts</text>
            <text x="92" y="331" fill="#A06214" font-family="IBM Plex Mono, monospace" font-size="11.5">src/auth.ts</text>

            <text x="364" y="156" text-anchor="middle" fill="${P.forest}" font-family="IBM Plex Mono, monospace" font-size="12" font-weight="500">MAIN</text>
            <text x="338" y="384" fill="#A06214" font-family="IBM Plex Mono, monospace" font-size="11.5" font-weight="500">HELD · 3ms</text>
          </svg>
          ${agentBadges}
        </div>
      </div>

      <!-- Bottom Spec Rail -->
      <div style="height:90px;padding:0 60px;border-top:1px solid ${P.paperLine};display:flex;align-items:center;justify-content:space-between;flex-shrink:0;">
        <div style="display:flex;align-items:center;gap:18px;">
          ${clientRow({ variant: 'dark', size: 23, gap: 22, opacity: 0.9 })}
          <span class="mono" style="font-size:12.5px;color:${P.inkDim};">+ MCP</span>
        </div>
        <div class="mono" style="display:flex;align-items:center;gap:16px;font-size:13px;color:${P.inkMuted};">
          <span style="color:${P.ink};font-weight:500;">Single Go binary</span>
          <span style="color:#C2BBB0;">/</span>
          <span style="color:${P.forest};font-weight:500;">~3 ms hooks</span>
          <span style="color:#C2BBB0;">/</span>
          <span>macOS · Linux · CLI</span>
        </div>
      </div>
    </div>`
  );
}

// ---------------------------------------------------------------------------
// 3. Kith Fleet Module Banner (1280 x 360 @ 2x -> 2560 x 720, Dark & Light)
//    Two-column balanced layout: left positioning, right minimal queue status plate.
// ---------------------------------------------------------------------------
function buildFleetBanner({ dark }) {
  const bg = dark ? P.darkBg : P.paper;
  const plate = dark ? P.darkPlate : P.paperPlate;
  const border = dark ? P.darkBorder : P.paperBorder;
  const line = dark ? P.darkLine : P.paperLine;
  const text = dark ? P.darkText : P.ink;
  const muted = dark ? P.darkMuted : P.inkMuted;
  const dim = dark ? P.darkDim : P.inkDim;
  const green = dark ? P.signalBright : P.forest;
  const amber = dark ? P.amberBright : '#A86614';
  const clientVariant = dark ? 'light' : 'dark';

  const runs = [
    { key: 'claude', branch: 'kith/auth-lock', state: 'needs input', color: amber },
    { key: 'codex', branch: 'kith/retry-queue', state: 'running tests', color: muted },
    { key: 'gemini', branch: 'kith/export-csv', state: 'ready to merge', color: green },
  ];

  const rowsHtml = runs
    .map(
      (r, idx) => `
      <div style="flex:1;padding:0 26px;display:flex;align-items:center;justify-content:space-between;${
        idx < runs.length - 1 ? `border-bottom:1px solid ${line};` : ''
      }">
        <div style="display:flex;align-items:center;gap:12px;">
          <img src="${CLIENT_URIS[clientVariant][r.key]}" style="width:18px;height:18px;display:block;opacity:0.92;" />
          <span class="mono" style="font-size:13px;color:${text};">${r.branch}</span>
        </div>
        <span class="mono" style="font-size:12px;font-weight:500;color:${r.color};">${r.state}</span>
      </div>`
    )
    .join('');

  return wrapHtml(
    `<div style="width:100vw;height:100vh;background:${bg};color:${text};border:1px solid ${border};display:flex;flex-direction:column;">
      <!-- Top Bar -->
      <div style="height:60px;padding:0 48px;border-bottom:1px solid ${line};display:flex;align-items:center;justify-content:space-between;flex-shrink:0;">
        ${lockup({ size: 25, color: text, dark, suffix: 'Fleet' })}
        <span class="mono" style="font-size:11.5px;font-weight:500;letter-spacing:0.08em;color:${dim};">OPT-IN MODULE · 0.6.0</span>
      </div>

      <!-- Two-Column Body -->
      <div style="flex:1;display:flex;min-height:0;">
        <div style="width:58%;padding:0 44px 0 48px;display:flex;flex-direction:column;justify-content:center;border-right:1px solid ${line};">
          <h1 class="display" style="font-size:40px;font-weight:600;letter-spacing:-0.04em;line-height:1.06;color:${text};margin-bottom:12px;">
            Stop tab-hunting to see<br>which agent is stuck.
          </h1>
          <p style="font-size:16.5px;line-height:1.45;color:${muted};max-width:540px;">
            Spot agents waiting on input, queue non-overlapping runs, and land verified branches from one menu bar.
          </p>
        </div>

        <div style="width:42%;background:${plate};display:flex;flex-direction:column;">
          <div style="flex:1;display:flex;flex-direction:column;">
            ${rowsHtml}
          </div>
          <div style="height:54px;padding:0 26px;border-top:1px solid ${line};display:flex;align-items:center;gap:8px;background:${bg};flex-shrink:0;">
            <span class="mono" style="font-size:12px;color:${green};">$</span>
            <span class="mono" style="font-size:12px;color:${muted};">kith dispatch "Fix retry backoff" --worktree</span>
          </div>
        </div>
      </div>
    </div>`
  );
}

// ---------------------------------------------------------------------------
// 4. VS Code & Cursor Extension Banner (1280 x 360 @ 2x -> 2560 x 720, Swiss Paper)
//    Two-column layout: left copy, right clean Explorer badge specimen.
// ---------------------------------------------------------------------------
function buildEditorBanner() {
  const files = [
    { path: 'src/auth.ts', key: 'claude', badge: 'C1', color: P.forest },
    { path: 'src/billing.ts', key: 'codex', badge: 'X1', color: '#2563EB' },
    { path: 'src/schema.ts', key: 'cursor', badge: '!', color: '#A86614', warn: true },
    { path: 'src/index.ts', key: null, badge: '', color: P.inkDim },
  ];

  const rowsHtml = files
    .map(
      (f, i) => `
      <div style="flex:1;padding:0 26px;display:flex;align-items:center;justify-content:space-between;${
        f.warn ? 'background:rgba(200,127,36,0.09);' : ''
      }${i < files.length - 1 ? `border-bottom:1px solid ${P.paperLine};` : ''}">
        <span class="mono" style="font-size:13.5px;color:${f.warn ? '#874F0C' : P.ink};">${f.path}</span>
        ${
          f.key
            ? `<div style="display:flex;align-items:center;gap:12px;">
                <img src="${CLIENT_URIS.dark[f.key]}" style="width:16px;height:16px;display:block;opacity:0.84;" />
                <span class="mono" style="font-size:12.5px;font-weight:600;color:${f.color};min-width:20px;text-align:right;">${f.badge}</span>
              </div>`
            : `<span class="mono" style="font-size:11.5px;color:${P.inkDim};">unlocked</span>`
        }
      </div>`
    )
    .join('');

  return wrapHtml(
    `<div style="width:100vw;height:100vh;background:${P.paper};color:${P.ink};border:1px solid ${P.paperBorder};display:flex;flex-direction:column;">
      <div style="height:60px;padding:0 48px;border-bottom:1px solid ${P.paperLine};display:flex;align-items:center;justify-content:space-between;flex-shrink:0;">
        ${lockup({ size: 25, color: P.ink, dark: false })}
        <span class="mono" style="font-size:11.5px;font-weight:500;letter-spacing:0.08em;color:${P.inkMuted};">VS CODE &amp; CURSOR EXTENSION</span>
      </div>

      <div style="flex:1;display:flex;min-height:0;">
        <div style="width:58%;padding:0 44px 0 48px;display:flex;flex-direction:column;justify-content:center;border-right:1px solid ${P.paperLine};">
          <h1 class="display" style="font-size:40px;font-weight:600;letter-spacing:-0.04em;line-height:1.06;color:${P.ink};margin-bottom:12px;">
            Know which agent owns a file<br>before you edit it.
          </h1>
          <p style="font-size:16.5px;line-height:1.45;color:${P.inkMuted};max-width:520px;margin-bottom:20px;">
            Flags active file locks and conflicts right in Explorer, with a live session sidebar backed by kithd.
          </p>
          <div class="mono" style="display:flex;align-items:center;gap:14px;font-size:12px;color:${P.inkMuted};">
            <span style="color:${P.forest};font-weight:500;">114 KB VSIX</span>
            <span style="color:#C2BBB0;">/</span>
            <span style="color:${P.ink};">Native Go binary</span>
            <span style="color:#C2BBB0;">/</span>
            <span>No bundled Node</span>
          </div>
        </div>

        <div style="width:42%;background:${P.paperPlate};display:flex;flex-direction:column;">
          ${rowsHtml}
        </div>
      </div>
    </div>`
  );
}

// ---------------------------------------------------------------------------
// 5. Flat Direction 01 Avatars & Lockups
// ---------------------------------------------------------------------------
function buildFlatAvatar({ bg, border, dark }) {
  return wrapHtml(
    `<div style="width:256px;height:256px;border-radius:56px;background:${bg};border:2px solid ${border};display:flex;align-items:center;justify-content:center;">
      <div style="transform:translateX(2px);">${kithMarkSvg(156, { dark })}</div>
    </div>`
  );
}

function buildLockup({ dark }) {
  return wrapHtml(
    `<div style="width:360px;height:120px;display:flex;align-items:center;justify-content:center;">
      ${lockup({ size: 78, color: dark ? P.darkText : P.ink, dark })}
    </div>`
  );
}

function buildWordmark({ dark }) {
  return wrapHtml(
    `<div style="width:240px;height:110px;display:flex;align-items:center;justify-content:center;">
      <span class="display" style="font-size:86px;font-weight:600;letter-spacing:-0.042em;line-height:1;color:${dark ? P.darkText : P.ink};">Kith</span>
    </div>`
  );
}

const TARGETS = [
  { out: 'assets/brand/readme-header-dark.png', w: 960, h: 216, html: buildReadmeHero({ dark: true }), bg: '00000000' },
  { out: 'assets/brand/readme-header-light.png', w: 960, h: 216, html: buildReadmeHero({ dark: false }), bg: '00000000' },
  { out: 'assets/brand/readme-header.png', w: 960, h: 216, html: buildReadmeHero({ dark: true }), bg: '00000000' },
  { out: 'assets/brand/avatar.png', w: 256, h: 256, html: buildFlatAvatar({ bg: P.ink, border: '#2A312E', dark: false }), bg: '00000000' },
  { out: 'assets/brand/avatar-light.png', w: 256, h: 256, html: buildFlatAvatar({ bg: P.paper, border: P.paperBorder, dark: false }), bg: '00000000' },
  { out: 'extensions/editor/icon.png', w: 256, h: 256, html: buildFlatAvatar({ bg: P.ink, border: '#2A312E', dark: false }), bg: '00000000' },
  { out: 'assets/brand/lockup.png', w: 360, h: 120, html: buildLockup({ dark: false }), bg: '00000000' },
  { out: 'assets/brand/lockup-dark.png', w: 360, h: 120, html: buildLockup({ dark: true }), bg: '00000000' },
  { out: 'assets/brand/wordmark.png', w: 240, h: 110, html: buildWordmark({ dark: false }), bg: '00000000' },
];

const tmpDir = fs.mkdtempSync(path.join('/tmp', 'kith-brand-'));
const chromeProfileDir = path.join(tmpDir, 'chrome-profile');
fs.mkdirSync(chromeProfileDir, { recursive: true });
try {
  for (const t of TARGETS) {
    const outPath = path.join(ROOT, t.out);
    fs.mkdirSync(path.dirname(outPath), { recursive: true });
    const htmlPath = path.join(tmpDir, path.basename(t.out).replace(/\.png$/, '.html'));
    fs.writeFileSync(htmlPath, t.html, 'utf8');
    execFileSync(
      CHROME,
      [
        '--headless=new',
        `--user-data-dir=${chromeProfileDir}`,
        '--hide-scrollbars',
        `--default-background-color=${t.bg}`,
        '--force-device-scale-factor=2',
        `--window-size=${t.w},${t.h}`,
        `--screenshot=${outPath}`,
        `file://${htmlPath}`,
      ],
      { stdio: 'pipe' }
    );
    const stat = fs.statSync(outPath);
    console.log(`rendered ${t.out} (${t.w * 2}x${t.h * 2}, ${(stat.size / 1024).toFixed(1)} KB)`);
  }
} finally {
  fs.rmSync(tmpDir, { recursive: true, force: true });
}
