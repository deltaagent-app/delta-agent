import { t } from "../i18n";
import type { ArtifactType } from "./api";
import { formatNumber } from "./format";

export interface ArtifactTypeInfo {
  value: ArtifactType;
  label: string;
  description: string;
}

/** The artifact types with their names; a function so the text follows the locale. */
export function artifactTypes(): ArtifactTypeInfo[] {
  return [
    {
      value: "html",
      label: t("artifacts.type.html.label"),
      description: t("artifacts.type.html.description"),
    },
    {
      value: "doc",
      label: t("artifacts.type.doc.label"),
      description: t("artifacts.type.doc.description"),
    },
    {
      value: "slides",
      label: t("artifacts.type.slides.label"),
      description: t("artifacts.type.slides.description"),
    },
    {
      value: "design",
      label: t("artifacts.type.design.label"),
      description: t("artifacts.type.design.description"),
    },
    {
      value: "whiteboard",
      label: t("artifacts.type.whiteboard.label"),
      description: t("artifacts.type.whiteboard.description"),
    },
    {
      value: "image",
      label: t("artifacts.type.image.label"),
      description: t("artifacts.type.image.description"),
    },
  ];
}

export function artifactTypeLabel(type: string): string {
  return artifactTypes().find((item) => item.value === type)?.label ?? type;
}

/** An image artifact carries picture bytes instead of an HTML document. */
export function isImageArtifact(artifact: { type: string }): boolean {
  return artifact.type === "image";
}


export function formatBytes(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes <= 0) return t("artifacts.size.bytes", { value: formatNumber(0) });
  if (bytes < 1024) return t("artifacts.size.bytes", { value: formatNumber(bytes) });
  if (bytes < 1024 * 1024) {
    return t("artifacts.size.kib", { value: formatNumber(Math.round(bytes / 1024)) });
  }
  const one = { minimumFractionDigits: 1, maximumFractionDigits: 1 };
  if (bytes < 1024 * 1024 * 1024) {
    return t("artifacts.size.mib", { value: formatNumber(bytes / (1024 * 1024), one) });
  }
  return t("artifacts.size.gib", { value: formatNumber(bytes / (1024 * 1024 * 1024), one) });
}

function escapeHTML(value: string): string {
  return value
    .replace(/&/g, "&amp;")
    .replace(/</g, "&lt;")
    .replace(/>/g, "&gt;")
    .replace(/"/g, "&quot;")
    .replace(/'/g, "&#39;");
}

/**
 * A starter document for human-created artifacts. Agents write their own HTML;
 * this gives the New artifact dialog something real to open. An image has no
 * template: the dialog uploads a picture instead.
 */
export function artifactTemplate(type: ArtifactType, title: string): string {
  const safe = escapeHTML(title.trim() || "Untitled artifact");
  switch (type) {
    case "doc":
      return docTemplate(safe);
    case "slides":
      return slidesTemplate(safe);
    case "design":
      return designTemplate(safe);
    case "whiteboard":
      return whiteboardTemplate(safe);
    default:
      return htmlTemplate(safe);
  }
}

function htmlTemplate(title: string): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title>
<style>
  :root { color-scheme: light; --ink: #17201c; --muted: #5b665f; --paper: #f8f3e7; --line: #d8d2c2; --accent: #22302a; }
  * { box-sizing: border-box; }
  body { margin: 0; background: var(--paper); color: var(--ink); font: 16px/1.6 ui-sans-serif, system-ui, -apple-system, Segoe UI, sans-serif; }
  main { max-width: 880px; margin: 0 auto; padding: 72px 24px 96px; }
  .eyebrow { color: var(--muted); font-size: 12px; font-weight: 700; letter-spacing: .12em; text-transform: uppercase; }
  h1 { margin: 12px 0 10px; font-size: clamp(36px, 6vw, 64px); line-height: 1.05; letter-spacing: -.03em; }
  .lead { max-width: 62ch; color: var(--muted); font-size: 19px; }
  .card { margin-top: 48px; padding: 24px; border: 1px solid var(--line); border-radius: 10px; background: #fffdf7; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: .9em; }
  footer { margin-top: 64px; padding-top: 20px; border-top: 1px solid var(--line); color: var(--muted); font-size: 13px; }
</style>
</head>
<body>
<main>
  <p class="eyebrow">Artifact</p>
  <h1>${title}</h1>
  <p class="lead">Replace this starter with the page the task needs. Keep the document self-contained and readable on its own.</p>
  <section class="card">
    <h2>Start here</h2>
    <p>Inline the CSS and JavaScript, include a viewport meta tag, and avoid external dependencies so the page works offline.</p>
  </section>
  <footer>Created in Delta Agent</footer>
</main>
</body>
</html>`;
}

function docTemplate(title: string): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title>
<style>
  :root { color-scheme: light; --ink: #1d2420; --muted: #63706a; --paper: #fffdf7; --line: #ddd7c8; }
  * { box-sizing: border-box; }
  body { margin: 0; background: #f1ece0; color: var(--ink); font: 17px/1.7 Georgia, 'Times New Roman', serif; }
  main { max-width: 760px; margin: 0 auto; padding: 72px 28px 96px; background: var(--paper); }
  header { padding-bottom: 24px; border-bottom: 1px solid var(--line); }
  .meta { color: var(--muted); font: 12px/1.4 ui-sans-serif, system-ui, sans-serif; letter-spacing: .1em; text-transform: uppercase; }
  h1 { margin: 14px 0 8px; font-size: clamp(34px, 5vw, 52px); line-height: 1.1; letter-spacing: -.02em; }
  .standfirst { color: var(--muted); font-size: 20px; }
  h2 { margin: 40px 0 10px; font: 700 22px/1.3 ui-sans-serif, system-ui, sans-serif; }
  p { margin: 0 0 16px; }
  ul { padding-left: 22px; }
  @media print { body { background: #fff; } main { padding: 0; max-width: none; } }
</style>
</head>
<body>
<main>
  <header>
    <p class="meta">Document · Delta Agent</p>
    <h1>${title}</h1>
    <p class="standfirst">A short standfirst that states the point of this document.</p>
  </header>
  <section>
    <h2>Summary</h2>
    <p>Replace this starter with the real document. Lead with the decision or outcome, then support it.</p>
    <ul>
      <li>One claim per paragraph.</li>
      <li>Use tables and headings to make scanning easy.</li>
      <li>Close with risks, open questions or the next action.</li>
    </ul>
  </section>
  <section>
    <h2>Details</h2>
    <p>Add the evidence, links and verification this document depends on.</p>
  </section>
</main>
</body>
</html>`;
}

function slidesTemplate(title: string): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title>
<style>
  :root { color-scheme: dark; --ink: #f6f1e5; --muted: #aab5ac; --ground: #1a2520; --plate: #22302a; --line: #43564d; --lamp: #ffc84d; }
  * { box-sizing: border-box; }
  html, body { margin: 0; height: 100%; background: var(--ground); color: var(--ink); font: 16px/1.5 ui-sans-serif, system-ui, sans-serif; }
  .deck { position: relative; height: 100%; overflow: hidden; }
  .slide { position: absolute; inset: 0; display: none; flex-direction: column; justify-content: center; padding: 7vh 8vw; }
  .slide[data-active="true"] { display: flex; }
  .kicker { color: var(--lamp); font-size: 13px; font-weight: 700; letter-spacing: .12em; text-transform: uppercase; }
  h1 { max-width: 18ch; margin: 18px 0; font-size: clamp(36px, 7vw, 82px); line-height: 1.02; letter-spacing: -.035em; }
  h2 { margin: 0 0 18px; font-size: clamp(30px, 5vw, 56px); line-height: 1.08; letter-spacing: -.025em; }
  p { max-width: 62ch; color: var(--muted); font-size: clamp(16px, 2vw, 22px); }
  .footer { position: absolute; left: 8vw; right: 8vw; bottom: 4vh; display: flex; justify-content: space-between; color: var(--muted); font: 12px/1.4 ui-monospace, Menlo, monospace; }
  @media (max-width: 640px) { .slide { padding: 8vh 7vw; } .footer { display: none; } }
</style>
</head>
<body>
<div class="deck">
  <section class="slide" data-active="true">
    <p class="kicker">Delta Agent · Artifact</p>
    <h1>${title}</h1>
    <p>One idea per slide. Use the arrow keys, Page Up/Down or Space.</p>
  </section>
  <section class="slide">
    <h2>A second slide</h2>
    <p>Replace this with the argument, evidence or plan.</p>
  </section>
  <div class="footer"><span>${title}</span><span id="counter">1 / 2</span></div>
</div>
<script>
  (function () {
    var slides = Array.prototype.slice.call(document.querySelectorAll('.slide'));
    var counter = document.getElementById('counter');
    var index = 0;
    function show(next) {
      index = (next + slides.length) % slides.length;
      slides.forEach(function (slide, i) { slide.setAttribute('data-active', i === index ? 'true' : 'false'); });
      if (counter) counter.textContent = (index + 1) + ' / ' + slides.length;
    }
    document.addEventListener('keydown', function (event) {
      if (['ArrowRight', 'ArrowDown', 'PageDown', ' '].indexOf(event.key) >= 0) { event.preventDefault(); show(index + 1); }
      if (['ArrowLeft', 'ArrowUp', 'PageUp'].indexOf(event.key) >= 0) { event.preventDefault(); show(index - 1); }
    });
  })();
</script>
</body>
</html>`;
}

function designTemplate(title: string): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title>
<style>
  :root { color-scheme: light; --ink: #17201c; --muted: #647068; --paper: #f6f1e6; --card: #fffdf7; --line: #d8d2c2; --swatch: #22302a; }
  * { box-sizing: border-box; }
  body { margin: 0; background: var(--paper); color: var(--ink); font: 15px/1.5 ui-sans-serif, system-ui, sans-serif; }
  main { max-width: 1080px; margin: 0 auto; padding: 56px 28px 88px; }
  .meta { color: var(--muted); font: 12px/1.4 ui-monospace, Menlo, monospace; letter-spacing: .1em; text-transform: uppercase; }
  h1 { margin: 12px 0 8px; font-size: clamp(34px, 5vw, 56px); line-height: 1.05; letter-spacing: -.03em; }
  .lead { max-width: 60ch; color: var(--muted); font-size: 18px; }
  h2 { margin: 44px 0 14px; font: 700 18px/1.2 ui-sans-serif, system-ui, sans-serif; }
  .grid { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 12px; }
  .swatch { padding: 16px; border: 1px solid var(--line); border-radius: 10px; background: var(--card); }
  .chip { height: 52px; margin-bottom: 10px; border-radius: 6px; background: var(--swatch); }
  .row { display: flex; flex-wrap: wrap; align-items: baseline; gap: 18px; padding: 18px; border: 1px solid var(--line); border-radius: 10px; background: var(--card); }
  .type-1 { font-size: 32px; font-weight: 700; letter-spacing: -.03em; }
  .type-2 { font-size: 22px; font-weight: 600; }
  .type-3 { font-size: 15px; }
  .button { padding: 10px 16px; border: 1px solid var(--swatch); border-radius: 6px; background: var(--swatch); color: #f6f1e6; font-weight: 600; }
  .screen { margin-top: 16px; padding: 24px; border: 1px solid var(--line); border-radius: 14px; background: var(--card); }
  .screen__bar { display: flex; gap: 6px; margin-bottom: 18px; }
  .dot { width: 9px; height: 9px; border-radius: 50%; background: var(--line); }
</style>
</head>
<body>
<main>
  <p class="meta">Design board · Delta Agent</p>
  <h1>${title}</h1>
  <p class="lead">Foundations, components and a realistic screen. Replace the starter tokens with the real direction.</p>

  <h2>Color</h2>
  <div class="grid">
    <div class="swatch"><div class="chip" style="background:#22302a"></div><strong>Ink</strong><br><span>#22302a</span></div>
    <div class="swatch"><div class="chip" style="background:#f8f3e7"></div><strong>Paper</strong><br><span>#f8f3e7</span></div>
    <div class="swatch"><div class="chip" style="background:#ffc84d"></div><strong>Signal</strong><br><span>#ffc84d</span></div>
    <div class="swatch"><div class="chip" style="background:#5d7268"></div><strong>Muted</strong><br><span>#5d7268</span></div>
  </div>

  <h2>Type</h2>
  <div class="row">
    <span class="type-1">Display</span>
    <span class="type-2">Headline</span>
    <span class="type-3">Body copy stays readable at 15–17px.</span>
  </div>

  <h2>Component</h2>
  <div class="row">
    <button class="button" type="button">Primary action</button>
    <button class="button" type="button" style="background:transparent;color:#22302a">Secondary</button>
  </div>

  <h2>Screen</h2>
  <div class="screen">
    <div class="screen__bar"><span class="dot"></span><span class="dot"></span><span class="dot"></span></div>
    <div class="type-2">A realistic screen</div>
    <p class="lead">Replace this with the actual layout, states and copy the task needs.</p>
  </div>
</main>
</body>
</html>`;
}

function whiteboardTemplate(title: string): string {
  return `<!doctype html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>${title}</title>
<style>
  :root { color-scheme: light; --ink: #17201c; --muted: #647068; --paper: #f7f3e8; --note: #fffdf7; --line: #c9c2b0; --accent: #22302a; }
  * { box-sizing: border-box; }
  body { margin: 0; background: var(--paper); color: var(--ink); font: 14px/1.4 ui-sans-serif, system-ui, sans-serif; }
  main { padding: 28px; }
  h1 { margin: 0 0 6px; font-size: 28px; letter-spacing: -.02em; }
  p { margin: 0 0 18px; color: var(--muted); }
  .board { overflow: auto; border: 1px solid var(--line); border-radius: 12px; background: var(--note); }
  svg { display: block; min-width: 900px; width: 100%; height: auto; }
  .note { fill: #fff8dc; stroke: var(--line); }
  .label { fill: var(--ink); font: 600 15px ui-sans-serif, system-ui, sans-serif; }
  .small { fill: var(--muted); font: 12px ui-sans-serif, system-ui, sans-serif; }
  .wire { stroke: var(--accent); stroke-width: 2; fill: none; marker-end: url(#arrow); }
  .grid { stroke: #e6dfcf; stroke-width: 1; }
</style>
</head>
<body>
<main>
  <h1>${title}</h1>
  <p>Replace the starter notes and connectors. Keep node labels short and reading order obvious.</p>
  <div class="board">
    <svg viewBox="0 0 960 520" role="img" aria-label="${title}">
      <defs>
        <pattern id="grid" width="24" height="24" patternUnits="userSpaceOnUse">
          <path class="grid" d="M 24 0 L 0 0 0 24" fill="none"/>
        </pattern>
        <marker id="arrow" viewBox="0 0 10 10" refX="9" refY="5" markerWidth="7" markerHeight="7" orient="auto-start-reverse">
          <path d="M 0 0 L 10 5 L 0 10 z" fill="#22302a"/>
        </marker>
      </defs>
      <rect width="960" height="520" fill="url(#grid)"/>
      <rect class="note" x="60" y="80" width="220" height="120" rx="8"/>
      <text class="label" x="82" y="116">Start</text>
      <text class="small" x="82" y="140">Describe the trigger.</text>
      <rect class="note" x="370" y="180" width="220" height="120" rx="8"/>
      <text class="label" x="392" y="216">Decision</text>
      <text class="small" x="392" y="240">What changes the path?</text>
      <rect class="note" x="680" y="80" width="220" height="120" rx="8"/>
      <text class="label" x="702" y="116">Outcome</text>
      <text class="small" x="702" y="140">What the human gets.</text>
      <path class="wire" d="M 280 140 C 320 140 330 240 370 240"/>
      <path class="wire" d="M 590 240 C 630 240 640 140 680 140"/>
    </svg>
  </div>
</main>
</body>
</html>`;
}

/* ── References in a brief or message ─────────────────────────────────── */

/**
 * The list the server appends to a brief or message that references
 * artifacts (internal/orchestrator/artifact_refs.go renderArtifactRefs):
 *
 *   ## Referenced artifacts
 *   Delta Agent wrote the current version of each artifact …
 *   - <title> (<type>, id <id>) → <file>
 */
const REFS_HEADING = "## Referenced artifacts";
const REF_LINE = /^- (.+) \(([^,()]+), id ([A-Za-z0-9_-]+)\) → (\S+)$/;

export interface ParsedArtifactRef {
  id: string;
  title: string;
  type: string;
  file: string;
}

/**
 * Splits the reference list off a user message. The list is the last
 * "Referenced artifacts" heading and every bullet under it must parse; the
 * always-loaded skill uses the same heading in the task context, so a looser
 * match would split the skill's own text.
 */
export function splitArtifactRefs(content: string): {
  text: string;
  refs: ParsedArtifactRef[];
} {
  const at = content.lastIndexOf(REFS_HEADING);
  if (at < 0 || (at > 0 && content[at - 1] !== "\n")) return { text: content, refs: [] };
  const lines = content.slice(at + REFS_HEADING.length).split("\n");
  const refs: ParsedArtifactRef[] = [];
  for (const raw of lines) {
    const line = raw.trimEnd();
    if (!line.startsWith("- ")) continue;
    const match = REF_LINE.exec(line);
    if (!match) return { text: content, refs: [] };
    refs.push({ title: match[1], type: match[2], id: match[3], file: match[4] });
  }
  if (!refs.length) return { text: content, refs: [] };
  return { text: content.slice(0, at).trimEnd(), refs };
}
