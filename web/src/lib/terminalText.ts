import { stripAnsi } from "./format";
import { t } from "../i18n";

/**
 * Turning terminal output into a conversation message.
 *
 * A terminal-sourced agent writes into a TUI, so the pane is mostly chrome:
 * borders, an input box, a spinner, and a footer of status readouts. What the
 * operator wants is the agent's reply; the rest is metadata about the capture.
 *
 * `readTerminal` returns two things: the body (reply text only) and the
 * metadata (model, elapsed time, checkout, context usage) that the message
 * header shows separately, so the reply never reads like a terminal dump.
 */

export type TerminalSegment = { kind: "paragraph" | "line"; text: string };
export type TerminalMetaKind = "thought" | "speed" | "elapsed" | "model" | "checkout" | "context";
/** A status readout: what it is (kind), its label for the header, and its value. */
export type TerminalMeta = { kind: TerminalMetaKind; label: string; text: string };

/** The label the message header shows for a readout. */
function metaLabel(kind: TerminalMetaKind): string {
  switch (kind) {
    case "thought":
      return t("terminalText.meta.thought");
    case "speed":
      return t("terminalText.meta.speed");
    case "elapsed":
      return t("terminalText.meta.elapsed");
    case "model":
      return t("terminalText.meta.model");
    case "checkout":
      return t("terminalText.meta.checkout");
    case "context":
      return t("terminalText.meta.context");
  }
}

function meta(kind: TerminalMetaKind, text: string): TerminalMeta {
  return { kind, label: metaLabel(kind), text };
}

export interface TerminalReading {
  body: TerminalSegment[];
  meta: TerminalMeta[];
}

// Box-drawing runs are the TUI frame, never content.
const BOX_ONLY = /^[\s\u2500-\u257f|]+$/;
// A rule: three or more of the same separator character.
const RULE = /^[\s\u2500-\u257f=_*~-]{3,}$/;
// A prompt with nothing typed into it.
const EMPTY_PROMPT = /^\s*(?:>|❯|›|\$|│\s*>)\s*$/;
// What a bar is drawn with: block elements (U+2580–U+259F), horizontal rules
// (─ ━ ═) and ASCII fill. Vertical box characters (│ ┃ ║) are deliberately not
// counted: they belong to table rows, which are content.
const BAR_CHAR = /[\u2580-\u259f\u2500\u2501\u2550=#_]/;

/**
 * A bar is a line dominated by drawing glyphs. A threshold rather than an
 * all-of test, because bars often carry a leading tick or a trailing value.
 */
function isBarLine(line: string): boolean {
  const dense = line.replace(/\s/g, "");
  if (dense.length < 8) return false;
  let drawn = 0;
  for (const char of dense) if (BAR_CHAR.test(char)) drawn += 1;
  return drawn / dense.length >= 0.6;
}

const CHROME = [
  /esc to interrupt/i,
  /\baccept edits on\b/i,
  /\bfor shortcuts\b/i,
  /\bshift\s*\+\s*tab\b/i,
  /\bto cycle\b/i,
  /^\s*[✻✳✶✷⏺●·]\s+(thinking|working|running|searching|reading|writing|waiting)\b.*(…|\.\.\.)/i,
  /^\s*(context|usage)\b.*\b(left|remaining)\b/i,
  /^\s*(ctrl|⌘|cmd)\s*\+\s*\w+\s+to\b/i,
  // Banners and slash-command hints are chrome, not agent output.
  /^\s*[✻✳]\s+welcome\b/i,
  /^\s*\/\w+\s+for\b/i,
];

// Markers that prefix assistant text or tool output inside a pane.
const MARKER = /^\s*(?:⏺|⎿|·|•|▌|›)\s+/;
const PROMPT = /^\s*(?:\$|>|❯|›)\s+/;

// Openers for output that must stay verbatim: diffs, JSON bodies, stack traces,
// fenced code. Inside one of these, every line is evidence and none is reflowed.
const BLOCK_START = /^(?:diff --git |@@ |\+\+\+ |--- |index [0-9a-f]{6,}|[{[]\s*$|```|Traceback\b)/;
const BLOCK_BODY = /^\s*"?(?:[\w-]+)"?\s*:/;

const TOOL_CALL =
  /^(?:Read|Write|Edit|MultiEdit|Update|Bash|Grep|Glob|Task|WebFetch|WebSearch|TodoWrite|NotebookEdit|LS)\(/;

// The ⎿ marker introduces the result of the tool call above it.
const RESULT_MARKER = /^\s*⎿\s*/;

const STRUCTURED = new RegExp(
  "^(?:" +
    [
      "\\$\\s",
      "===+\\s",
      "---+\\s",
      "\\+\\+\\+\\s",
      "@@\\s",
      "diff --git",
      "index [0-9a-f]{6,}",
      "ok\\s{1,}\\S",
      "PASS\\b",
      "FAIL\\b",
      "panic:",
      "Traceback",
      "go: ",
      "#{1,3}\\s",
      "\\|",
      "\\d+[.)]\\s",
      "[-*•]\\s",
      "\\[\\w+\\]\\s",
      "[\\w./-]+\\.(?:go|ts|tsx|js|jsx|py|rs|md|json|toml|yaml|yml|css):\\d+",
      "npm\\s|pnpm\\s|yarn\\s|cargo\\s|make\\s|docker\\s|kubectl\\s|git\\s|curl\\s",
      "go\\s(?:test|run|build|vet|mod)\\b",
      "[{]\\s*\"",
      "[{]\\s*$",
      "\\[\\s*$",
    ].join("|") +
    ")",
);

const THOUGHT = /^\s*[+✻✳⏺·]?\s*thought\b(.*)$/i;
const BUILD = /^\s*build\s*[·•-]\s*(.+)$/i;
const WORKING = /^\s*working\b(?:\s*[—·-]\s*.*)?$/i;
const CHECKOUT = /^\s*(~?\/[^\s:]+):([\w.\-/]+)\b\s*(.*)$/;
const CONTEXT = /([\d.]+[KM])\s*\((\d+)%\)/;
const SPEED = /^[\d.]+\s*tok\/s$/i;
const DURATION = /^[\d.]+\s*(?:ms|s)$/i;

/** Normalised text used for echo and dedupe comparisons. */
function normalize(text: string): string {
  return text.replace(/\s+/g, " ").trim().toLowerCase();
}

/**
 * Reads a status line into metadata. Returns null when the line is content.
 */
function readMeta(line: string): TerminalMeta[] | null {
  const thought = line.match(THOUGHT);
  if (thought) {
    // "Thought the parser was fine." is prose. A status line either carries a
    // leading marker or reports a duration.
    const marker = /^\s*[+✻✳⏺·]/.test(line);
    const value = thought[1].match(/[\d.]+\s*(?:ms|s)/i);
    if (marker || value) {
      return [meta("thought", value ? value[0] : t("terminalText.meta.thinking"))];
    }
  }

  const build = line.match(BUILD);
  if (build) {
    const parts = build[1]
      .split("·")
      .map((part) => part.trim())
      .filter(Boolean);
    const metas: TerminalMeta[] = [];
    let model = "";
    for (const part of parts) {
      if (SPEED.test(part)) metas.push(meta("speed", part));
      else if (DURATION.test(part)) metas.push(meta("elapsed", part));
      else if (!model) model = part;
      // Anything else on a build line is a mode marker ("max", "fast"): noise.
    }
    if (model) metas.unshift(meta("model", model));
    return metas;
  }

  const checkout = line.match(CHECKOUT);
  if (checkout) {
    const name = checkout[1].split("/").filter(Boolean).pop() ?? checkout[1];
    const metas: TerminalMeta[] = [meta("checkout", `${name}:${checkout[2]}`)];
    const context = checkout[3].match(CONTEXT);
    if (context) metas.push(meta("context", `${context[1]} (${context[2]}%)`));
    return metas;
  }

  const contextOnly = line.match(CONTEXT);
  if (contextOnly && line.trim().length <= 24) {
    return [meta("context", `${contextOnly[1]} (${contextOnly[2]}%)`)];
  }

  return null;
}

/** Keeps metadata stable when a redrawing TUI repeats its status area. */
function addMeta(into: TerminalMeta[], item: TerminalMeta): void {
  const duplicate = into.some(
    (existing) =>
      existing.kind === item.kind &&
      (existing.text === item.text || item.text.startsWith(existing.text)),
  );
  if (!duplicate) into.push(item);
}

/** Join wrapped terminal lines into one sentence, keeping hyphenated words. */
function joinParagraph(lines: string[]): string {
  let out = "";
  for (const line of lines) {
    if (!out) {
      out = line;
      continue;
    }
    if (out.endsWith("-")) out += line;
    else out += " " + line;
  }
  return out.replace(/\s+/g, " ").trim();
}

/** Remove the pane frame from one line, keeping any inner content intact. */
function unframe(line: string): string {
  // Only Unicode box verticals are frame. An ASCII pipe is a markdown table
  // cell boundary, which must survive.
  return line
    .replace(/^\s*[│┃║]\s?/, "")
    .replace(/\s?[│┃║]\s*$/, "");
}

/**
 * Extracts the reply and the capture metadata from a terminal snapshot.
 *
 * `echo` is the text the operator already sees as their own message. A TUI
 * repeats the submitted prompt in its scrollback, so an exact (normalised)
 * match is dropped rather than shown twice.
 */
export function readTerminal(
  raw: string,
  options: { echo?: string[] } = {},
): TerminalReading {
  const echoes = new Set(
    (options.echo ?? [])
      .flatMap((text) => [text, text.split("\n")[0]])
      .map(normalize)
      .filter((text) => text.length > 0),
  );

  const reading: TerminalReading = { body: [], meta: [] };
  if (!raw.trim()) return reading;

  const lines = stripAnsi(raw)
    .replace(/\r\n?/g, "\n")
    .split("\n");

  let paragraph: string[] = [];
  let block = false;
  let boxJustOpened = false;

  const flush = () => {
    if (!paragraph.length) return;
    const text = joinParagraph(paragraph);
    paragraph = [];
    if (!text || echoes.has(normalize(text))) return;
    reading.body.push({ kind: "paragraph", text });
  };

  for (const original of lines) {
    const line = unframe(original).replace(/\s+$/, "");

    // The first short line inside a freshly opened box is its title
    // ("OpenCode", "✻ Welcome to Claude Code!"): a banner, not a message.
    if (/^\s*[╭┌╔]/.test(original)) {
      flush();
      block = false;
      boxJustOpened = true;
      continue;
    }
    if (boxJustOpened && line.trim()) {
      boxJustOpened = false;
      // A single-cell box holding a short label is a title. A cell that still
      // contains a box character is a table row and stays.
      const singleCell = !/[\u2500-\u257f]/.test(line.trim());
      if (/^\s*[│┃║]/.test(original) && singleCell && line.trim().length <= 40) {
        flush();
        continue;
      }
    }

    if (!line.trim()) {
      flush();
      block = false;
      continue;
    }
    if (BOX_ONLY.test(line) || RULE.test(line) || EMPTY_PROMPT.test(line) || isBarLine(line)) {
      flush();
      block = false;
      continue;
    }
    if (CHROME.some((pattern) => pattern.test(line)) || WORKING.test(line)) {
      flush();
      continue;
    }

    // Status readouts become metadata, not message text.
    const meta = readMeta(line);
    if (meta) {
      flush();
      for (const item of meta) addMeta(reading.meta, item);
      continue;
    }

    // A verbatim run keeps every line exactly as the pane rendered it.
    if (block) {
      flush();
      reading.body.push({ kind: "line", text: line.trimEnd() });
      continue;
    }

    // A tool result belongs to the call above it: "Read(...) — 84 lines".
    if (RESULT_MARKER.test(line)) {
      const result = line.replace(RESULT_MARKER, "").trim();
      const previous = reading.body[reading.body.length - 1];
      if (result && previous && !paragraph.length) {
        previous.text = `${previous.text} — ${result}`;
        continue;
      }
    }

    const text = line.replace(MARKER, "").replace(PROMPT, "").trimEnd();
    if (!text.trim()) {
      flush();
      continue;
    }

    if (BLOCK_START.test(text) || BLOCK_BODY.test(text)) {
      flush();
      block = true;
      reading.body.push({ kind: "line", text: text.trimEnd() });
      continue;
    }

    if (STRUCTURED.test(text) || TOOL_CALL.test(text)) {
      flush();
      reading.body.push({ kind: "line", text: text.trim() });
      continue;
    }

    paragraph.push(text.trim());
  }
  flush();

  // A redrawing TUI repeats itself; collapse repeated prose in a short window.
  // Structured lines are evidence and are never dropped.
  const seen: string[] = [];
  reading.body = reading.body.filter((segment) => {
    if (segment.kind === "line") return true;
    if (seen.includes(segment.text)) return false;
    seen.push(segment.text);
    if (seen.length > 4) seen.shift();
    return true;
  });

  return reading;
}

/** Number of terminal lines in a snapshot, for the expander's label. */
export function terminalLineCount(raw: string): number {
  if (!raw.trim()) return 0;
  return stripAnsi(raw).replace(/\r\n?/g, "\n").split("\n").length;
}

/** True when a snapshot produced no reply text at all. */
export function isChromeOnly(segments: TerminalSegment[]): boolean {
  return !segments.some((segment) => segment.text.trim().length > 0);
}

/**
 * A one-paragraph excerpt of a terminal capture, for card-sized surfaces where
 * the full block would not fit. Returns "" when the capture is chrome only.
 */
export function terminalExcerpt(
  raw: string,
  echo: string[] = [],
  max = 240,
): string {
  const { body } = readTerminal(raw, { echo });
  const text = body
    .map((segment) => segment.text)
    .join(" ")
    .replace(/\s+/g, " ")
    .trim();
  if (text.length <= max) return text;
  const cut = text.slice(0, max);
  const lastSpace = cut.lastIndexOf(" ");
  return `${(lastSpace > max * 0.6 ? cut.slice(0, lastSpace) : cut).trimEnd()}…`;
}
