import type { Blockquote, Nodes, Paragraph, PhrasingContent, Root } from "mdast";
import { t } from "../i18n";

/**
 * Alert blockquotes ("admonitions") in agent replies.
 *
 * Recognises three spellings, all inside a blockquote:
 *
 *   > [!WARNING]                 GitHub alerts (NOTE, TIP, IMPORTANT,
 *   > Text                        WARNING, CAUTION)
 *
 *   > [!info]- Custom title      Obsidian callouts: more types, an optional
 *   > Text                        title on the marker line, and an optional
 *                                 fold marker (+ open, - closed)
 *
 *   > **Note:** Text             the older bold-label convention
 *
 * The marker is stripped and the blockquote is tagged with data-alert,
 * data-alert-title and data-alert-fold for the Markdown component to render.
 * Anything that does not match stays a plain blockquote, so the parser never
 * loses text.
 */

export type AlertKind =
  | "note"
  | "tip"
  | "important"
  | "success"
  | "question"
  | "warning"
  | "caution"
  | "example"
  | "quote";

const KIND_OF: Record<string, AlertKind> = {
  note: "note",
  info: "note",
  todo: "note",
  abstract: "note",
  summary: "note",
  tldr: "note",
  tip: "tip",
  hint: "tip",
  important: "important",
  success: "success",
  check: "success",
  done: "success",
  question: "question",
  help: "question",
  faq: "question",
  warning: "warning",
  warn: "warning",
  attention: "warning",
  caution: "caution",
  danger: "caution",
  error: "caution",
  failure: "caution",
  fail: "caution",
  missing: "caution",
  bug: "caution",
  example: "example",
  quote: "quote",
  cite: "quote",
};

/* The bold-label form is common prose ("**Note:** …"), so only the plain
   admonition words count, never the Obsidian-only types. */
const BOLD_LABELS = new Set([
  "note",
  "info",
  "tip",
  "hint",
  "important",
  "warning",
  "caution",
  "danger",
  "error",
]);

const MARKER = /^\[!([A-Za-z]+)\]([+-]?)[ \t]*/;

export function remarkAlerts() {
  return (tree: Root) => {
    walk(tree);
  };
}

function walk(node: Nodes): void {
  if (node.type === "blockquote") tagAlert(node);
  if ("children" in node) {
    for (const child of node.children) walk(child);
  }
}

function tagAlert(quote: Blockquote): void {
  const first = quote.children[0];
  if (!first || first.type !== "paragraph") return;
  const alert = takeMarker(first) ?? takeBoldLabel(first);
  if (!alert) return;
  if (isBlank(first)) quote.children.shift();
  quote.data = {
    ...quote.data,
    hProperties: {
      ...quote.data?.hProperties,
      dataAlert: alert.kind,
      dataAlertTitle: alert.title,
      dataAlertFold: alert.fold,
    },
  };
}

interface Alert {
  kind: AlertKind;
  title: string;
  fold: "" | "open" | "closed";
}

function takeMarker(paragraph: Paragraph): Alert | null {
  const head = paragraph.children[0];
  if (head?.type !== "text") return null;
  const match = MARKER.exec(head.value);
  if (!match) return null;
  const type = match[1].toLowerCase();
  const kind = KIND_OF[type];
  if (!kind) return null;

  // The title runs to the end of the marker line, which can span inline
  // nodes ("[!tip] Use **this**"). Body text starts on the next line.
  head.value = head.value.slice(match[0].length);
  let title = "";
  while (paragraph.children.length > 0) {
    const node = paragraph.children[0];
    if (node.type === "break") {
      paragraph.children.shift();
      break;
    }
    if (node.type === "text") {
      const newline = node.value.indexOf("\n");
      if (newline >= 0) {
        title += node.value.slice(0, newline);
        node.value = node.value.slice(newline + 1);
        if (node.value === "") paragraph.children.shift();
        break;
      }
    }
    title += plainText(node);
    paragraph.children.shift();
  }

  return {
    kind,
    title: title.trim() || markerTitle(type),
    fold: match[2] === "+" ? "open" : match[2] === "-" ? "closed" : "",
  };
}

function takeBoldLabel(paragraph: Paragraph): Alert | null {
  const head = paragraph.children[0];
  if (head?.type !== "strong") return null;
  const label = plainText(head).trim().replace(/:$/, "").trim();
  const kind = KIND_OF[label.toLowerCase()];
  if (!kind || !BOLD_LABELS.has(label.toLowerCase())) return null;

  paragraph.children.shift();
  const next = paragraph.children[0];
  if (next?.type === "text") {
    // "**Note**: text" keeps its colon outside the strong.
    next.value = next.value.replace(/^[ \t]*:?[ \t]*\n?/, "");
    if (next.value === "") paragraph.children.shift();
  }
  if (paragraph.children[0]?.type === "break") paragraph.children.shift();
  return { kind, title: capitalise(label), fold: "" };
}

function isBlank(paragraph: Paragraph): boolean {
  return paragraph.children.every(
    (node) => node.type === "text" && node.value.trim() === "",
  );
}

function plainText(node: PhrasingContent): string {
  if ("value" in node && typeof node.value === "string") return node.value;
  if ("children" in node) return node.children.map(plainText).join("");
  return "";
}

/** The title a "[!NOTE]" marker shows when it names none: GitHub's five in the UI language, others as typed. */
function markerTitle(type: string): string {
  switch (type.toLowerCase()) {
    case "note":
      return t("remarkAlerts.note");
    case "tip":
      return t("remarkAlerts.tip");
    case "important":
      return t("remarkAlerts.important");
    case "warning":
      return t("remarkAlerts.warning");
    case "caution":
      return t("remarkAlerts.caution");
    default:
      return capitalise(type);
  }
}

function capitalise(word: string): string {
  return word.charAt(0).toUpperCase() + word.slice(1).toLowerCase();
}
