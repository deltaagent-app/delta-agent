/**
 * Review comments on a task's Changes view. They live in this browser only
 * (localStorage, one key per task) until the human sends them to the agent as
 * one message; the server stores nothing until then.
 */

import { stripAnsi } from "./format";
import { t } from "../i18n";

export type ReviewSide = "new" | "old";

export interface ReviewComment {
  id: string;
  /** Path relative to the diff root, as in DiffFile.path. */
  file: string;
  /** Absent for a comment on the whole file. */
  line?: number;
  /** Which version the line number counts in: deletions count in the old one. */
  side?: ReviewSide;
  /** The line's text without its diff marker, to quote and to detect drift. */
  quote?: string;
  body: string;
  created_at: string;
}

export type ReviewLineKind = "add" | "del" | "context" | "hunk" | "meta";

export interface ReviewLine {
  kind: ReviewLineKind;
  /** Raw diff text, marker included. */
  text: string;
  oldLine?: number;
  newLine?: number;
}

export interface ReviewFilePatch {
  path: string;
  lines: ReviewLine[];
}

const STORAGE_PREFIX = "platform.review.v1.";

export function reviewStorageKey(taskId: string): string {
  return `${STORAGE_PREFIX}${taskId}`;
}

function isComment(value: unknown): value is ReviewComment {
  if (!value || typeof value !== "object") return false;
  const c = value as Record<string, unknown>;
  return (
    typeof c.id === "string" &&
    typeof c.file === "string" &&
    typeof c.body === "string" &&
    (c.line === undefined || typeof c.line === "number") &&
    (c.side === undefined || c.side === "new" || c.side === "old")
  );
}

/** Reads a task's saved comments; storage that is missing or broken reads as none. */
export function loadReviewComments(taskId: string): ReviewComment[] {
  try {
    const raw = window.localStorage.getItem(reviewStorageKey(taskId));
    if (!raw) return [];
    const parsed: unknown = JSON.parse(raw);
    return Array.isArray(parsed) ? parsed.filter(isComment) : [];
  } catch {
    return [];
  }
}

/** Saves a task's comments; an empty list removes the key. Never throws. */
export function saveReviewComments(taskId: string, comments: ReviewComment[]): boolean {
  try {
    const key = reviewStorageKey(taskId);
    if (comments.length) window.localStorage.setItem(key, JSON.stringify(comments));
    else window.localStorage.removeItem(key);
    return true;
  } catch {
    return false;
  }
}

export function clearReviewComments(taskId: string): void {
  saveReviewComments(taskId, []);
}

export function newCommentId(): string {
  return `rc_${Date.now().toString(36)}${Math.random().toString(36).slice(2, 8)}`;
}

/** The anchor that places a line comment on a rendered diff line. */
export function lineAnchor(file: string, side: ReviewSide, line: number): string {
  return `${side}:${line}:${file}`;
}

/** The side and number a comment on this diff line is anchored to. */
export function lineTarget(line: ReviewLine): { side: ReviewSide; line: number } | null {
  if (line.kind === "del" && line.oldLine !== undefined) return { side: "old", line: line.oldLine };
  if ((line.kind === "add" || line.kind === "context") && line.newLine !== undefined) {
    return { side: "new", line: line.newLine };
  }
  return null;
}

/** A diff line's content without its +, - or space marker. */
export function lineContent(line: ReviewLine): string {
  return line.kind === "add" || line.kind === "del" || line.kind === "context"
    ? line.text.slice(1)
    : line.text;
}

function unquotePath(raw: string): string {
  if (!raw.startsWith('"') || !raw.endsWith('"')) return raw;
  try {
    return JSON.parse(raw) as string;
  } catch {
    return raw.slice(1, -1);
  }
}

/** The path a `diff --git a/x b/y` header names, preferring the new side. */
function headerPath(header: string): string {
  const rest = header.slice("diff --git ".length);
  const split = rest.lastIndexOf(" b/");
  if (split >= 0) return unquotePath(rest.slice(split + 3));
  const quoted = rest.match(/"b\/((?:[^"\\]|\\.)*)"$/);
  return quoted ? unquotePath(`"${quoted[1]}"`) : rest;
}

const HUNK = /^@@ -(\d+)(?:,\d+)? \+(\d+)(?:,\d+)? @@/;
const HIDDEN_META = /^(index |--- |\+\+\+ )/;

/**
 * Splits a unified git patch into files with old and new line numbers, so a
 * comment can name the line it is about. `---`/`+++`/`index` headers are
 * dropped (the file header shows the path); other metadata stays as meta.
 */
export function parseReviewPatch(patch: string): ReviewFilePatch[] {
  const files: ReviewFilePatch[] = [];
  let current: ReviewFilePatch | null = null;
  let oldLine = 0;
  let newLine = 0;
  let inHunk = false;
  const text = stripAnsi(patch).replace(/\r\n/g, "\n");
  for (const raw of text.split("\n")) {
    if (raw.startsWith("diff --git ")) {
      current = { path: headerPath(raw), lines: [] };
      files.push(current);
      inHunk = false;
      continue;
    }
    if (!current) continue;
    const hunk = raw.match(HUNK);
    if (hunk) {
      oldLine = Number(hunk[1]);
      newLine = Number(hunk[2]);
      inHunk = true;
      current.lines.push({ kind: "hunk", text: raw });
      continue;
    }
    if (!inHunk) {
      if (raw.startsWith("+++ ")) {
        const path = raw.slice(4);
        if (path.startsWith("b/")) current.path = unquotePath(path.slice(2));
        continue;
      }
      if (HIDDEN_META.test(raw) || raw === "") continue;
      current.lines.push({ kind: "meta", text: raw });
      continue;
    }
    if (raw.startsWith("+")) {
      current.lines.push({ kind: "add", text: raw, newLine });
      newLine += 1;
    } else if (raw.startsWith("-")) {
      current.lines.push({ kind: "del", text: raw, oldLine });
      oldLine += 1;
    } else if (raw.startsWith(" ")) {
      current.lines.push({ kind: "context", text: raw, oldLine, newLine });
      oldLine += 1;
      newLine += 1;
    } else if (raw.startsWith("\\")) {
      current.lines.push({ kind: "meta", text: raw });
    } else if (raw !== "") {
      // Anything else ends the hunk (a malformed or truncated patch).
      inHunk = false;
      current.lines.push({ kind: "meta", text: raw });
    }
  }
  return files;
}

/**
 * Comments whose line is no longer in the diff with the text they quote. They
 * are still sent: the quote says what they were about.
 */
export function outdatedComments(
  comments: ReviewComment[],
  files: ReviewFilePatch[],
): Set<string> {
  const present = new Map<string, string>();
  const paths = new Set<string>();
  for (const file of files) {
    paths.add(file.path);
    for (const line of file.lines) {
      const target = lineTarget(line);
      if (target) present.set(lineAnchor(file.path, target.side, target.line), lineContent(line));
    }
  }
  const outdated = new Set<string>();
  for (const comment of comments) {
    if (comment.line === undefined || !comment.side) {
      if (!paths.has(comment.file)) outdated.add(comment.id);
      continue;
    }
    const text = present.get(lineAnchor(comment.file, comment.side, comment.line));
    if (text === undefined || (comment.quote !== undefined && text !== comment.quote)) {
      outdated.add(comment.id);
    }
  }
  return outdated;
}

/** Diff order: files as the patch lists them, file comments first, then by line. */
export function sortComments(
  comments: ReviewComment[],
  fileOrder: string[],
): ReviewComment[] {
  const rank = new Map(fileOrder.map((path, index) => [path, index]));
  return [...comments].sort((a, b) => {
    const fa = rank.get(a.file) ?? Number.MAX_SAFE_INTEGER;
    const fb = rank.get(b.file) ?? Number.MAX_SAFE_INTEGER;
    if (fa !== fb) return fa - fb;
    if (a.file !== b.file) return a.file.localeCompare(b.file);
    const la = a.line ?? -1;
    const lb = b.line ?? -1;
    if (la !== lb) return la - lb;
    return a.created_at.localeCompare(b.created_at);
  });
}

const MAX_QUOTE = 240;

function indent(text: string, prefix: string): string {
  return text
    .split("\n")
    .map((line) => (line ? `${prefix}${line}` : prefix.trimEnd()))
    .join("\n");
}

/** Where a comment points, as the agent should read it. */
export function commentLocation(comment: ReviewComment): string {
  if (comment.line === undefined) return `${comment.file} (whole file)`;
  if (comment.side === "old") return `${comment.file}:${comment.line} (removed line, old numbering)`;
  return `${comment.file}:${comment.line}`;
}

/**
 * Composes the one message a review sends: every comment with its file, line
 * and the quoted line, in diff order, numbered so the agent can answer each.
 */
export function composeReviewMessage(
  comments: ReviewComment[],
  options: { fileOrder?: string[]; outdated?: Set<string>; snapshot?: boolean } = {},
): string {
  const sorted = sortComments(comments, options.fileOrder ?? []);
  const count = sorted.length;
  const lines: string[] = [
    `Review of your changes: ${count} ${count === 1 ? "comment" : "comments"}.`,
    "Address each one, then reply with what you changed for each number, or why you did not.",
  ];
  if (options.snapshot) {
    lines.push(
      "Line numbers are from the shared checkout as it is now (it may include edits that are not yours).",
    );
  }
  sorted.forEach((comment, index) => {
    lines.push("");
    const outdated = !options.outdated?.has(comment.id)
      ? ""
      : comment.line === undefined
        ? " [this file is no longer in the diff]"
        : " [this line has changed since]";
    lines.push(`${index + 1}. ${commentLocation(comment)}${outdated}`);
    if (comment.quote !== undefined) {
      const quote =
        comment.quote.length > MAX_QUOTE ? `${comment.quote.slice(0, MAX_QUOTE)}…` : comment.quote;
      lines.push(`   > ${quote.trim() ? quote.trim().replace(/\t/g, "  ") : "(blank line)"}`);
    }
    lines.push(indent(comment.body.trim(), "   "));
  });
  return lines.join("\n");
}

/** A changed file's state, worded for the UI; an unknown state shows as the server sent it. */
export function fileStatusLabel(status: string): string {
  switch (status) {
    case "added":
      return t("review.status.added");
    case "modified":
      return t("review.status.modified");
    case "deleted":
      return t("review.status.deleted");
    case "renamed":
      return t("review.status.renamed");
    case "copied":
      return t("review.status.copied");
    case "typechange":
      return t("review.status.typechange");
    case "untracked":
      return t("review.status.untracked");
    case "conflicted":
      return t("review.status.conflicted");
    default:
      return status;
  }
}
