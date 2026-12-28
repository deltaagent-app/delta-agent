import type { AgentMessage, TurnResearch } from "./api";
import { CHOICE_PROBLEMS, choiceProblem } from "./chatChoice";

/* Pure helpers for the Agent chat: no React, no i18n, so node --test can
   import them (scripts/agentChat.test.mjs). */

/** The server's cap on one message (contracts/api.md, Private Agent threads). */
export const MAX_MESSAGE_BYTES = 32 * 1024;

export function byteLength(value: string): number {
  return new TextEncoder().encode(value).length;
}

/** A fresh idempotency key for one send. */
export function newClientId(): string {
  if (typeof crypto !== "undefined" && typeof crypto.randomUUID === "function") {
    return crypto.randomUUID();
  }
  return `c${Date.now().toString(36)}${Math.random().toString(36).slice(2, 10)}`;
}

/** Inline Markdown reduced to the words a reader sees. */
function plainInline(text: string): string {
  return text
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/<(https?:\/\/[^>\s]+)>/g, "$1")
    .replace(/(\*\*|__|~~)(.+?)\1/g, "$2")
    .replace(/(^|[^\w*])[*_]([^*_\n]+)[*_](?![\w*])/g, "$1$2")
    .replace(/`([^`]*)`/g, "$1")
    .replace(/\s+/g, " ")
    .trim();
}

/**
 * A thread's name from its first message: the first line in plain words,
 * cut at a word boundary near `max` characters. Empty when there are none.
 */
export function threadTitle(text: string, max = 72): string {
  const line = text.split("\n").map((part) => part.trim()).find(Boolean) ?? "";
  const plain = plainInline(line.replace(/^#{1,6}\s+/, "").replace(/^(?:[-*+>]|\d{1,3}[.)])\s+/, ""));
  const chars = Array.from(plain);
  if (chars.length <= max) return plain;
  // A long first line keeps its first sentence when that sentence fits.
  const sentence = /^(.{12,}?[.?!])\s/u.exec(plain)?.[1];
  if (sentence && Array.from(sentence).length <= max) return sentence;
  const cut = chars.slice(0, max - 1).join("");
  const space = cut.lastIndexOf(" ");
  return `${(space > max / 2 ? cut.slice(0, space) : cut).trimEnd()}…`;
}

/**
 * One question and what became of it. A failed or stopped attempt that was
 * sent again with the same words folds into the later attempt, so a retry
 * reads as one turn. A stopped attempt that kept its partial reply stays.
 */
export interface ChatTurn {
  opener: AgentMessage;
  reply?: AgentMessage;
  /** Earlier attempts at the same question that failed or were stopped. */
  earlier: AgentMessage[];
}

/** Whether nobody typed this opener: a schedule asked it, or news of the agent's tasks did. */
export function unasked({ schedule, follow_up }: Pick<AgentMessage, "schedule" | "follow_up">): boolean {
  return Boolean(schedule || follow_up);
}

export function chatTurns(messages: readonly AgentMessage[]): ChatTurn[] {
  const turns: ChatTurn[] = [];
  for (const message of messages) {
    if (message.role === "user") {
      const last = turns.at(-1);
      // A turn nobody typed is not a retry of the one before it: each stays,
      // with why it failed or was skipped.
      const settledWithout = last && !last.reply && !unasked(last.opener) && !unasked(message) &&
        (last.opener.state === "failed" || last.opener.state === "cancelled");
      if (settledWithout && last.opener.content === message.content) {
        turns[turns.length - 1] = { opener: message, earlier: [...last.earlier, last.opener] };
      } else {
        turns.push({ opener: message, earlier: [] });
      }
      continue;
    }
    for (let i = turns.length - 1; i >= 0; i--) {
      if (turns[i].opener.seq === message.turn) {
        turns[i].reply = message;
        break;
      }
    }
  }
  return turns;
}

/**
 * The messages the next turn sends as history, before the server's size cap:
 * answered pairs, and a stopped pair only once the person continued from it.
 */
export function sentHistory(messages: readonly AgentMessage[]): AgentMessage[] {
  return messages.flatMap((message, index) => {
    const opener = messages[index - 1];
    if (message.role !== "assistant" || !message.content.trim() || !opener) return [];
    return opener.state === "completed" || opener.continued ? [opener, message] : [];
  });
}

/** Lines outside fenced code, so a list or link inside code never counts. */
function proseLines(text: string): string[] {
  const lines: string[] = [];
  let fence: string | null = null;
  for (const line of text.split("\n")) {
    const open = /^\s{0,3}(`{3,}|~{3,})/.exec(line);
    if (open) {
      if (fence === null) fence = open[1][0];
      else if (open[1][0] === fence) fence = null;
      lines.push("");
      continue;
    }
    lines.push(fence === null ? line : "");
  }
  return fence === null ? lines : [];
}

const LIST_ITEM = /^(\s{0,3})(?:[-*+]|\d{1,2}[.)])\s+(.+)$/;
const MAX_OPTIONS = 6;
const MAX_OPTION_CHARS = 140;

/**
 * Answers a reply offers to pick from: when its last list (two to six short,
 * single-line items) is the reply's ending and a question sits right before
 * or after it. Anything else offers nothing; the person types an answer.
 * The Agent's instructions ask for that shape (chatInstructions in
 * internal/orchestrator/thread_claude.go). The server finds the same ones to
 * tell that a thread waits (replyOptions in thread_options.go): change both.
 */
export function suggestedReplies(reply: string): string[] {
  const lines = proseLines(reply.trimEnd());
  let end = lines.length - 1;
  // A short closing question or remark may follow the list.
  const after: string[] = [];
  while (end >= 0 && !LIST_ITEM.test(lines[end])) {
    if (lines[end].trim()) after.unshift(lines[end].trim());
    end--;
  }
  if (end < 0 || after.join(" ").length > 240) return [];
  const items: string[] = [];
  const indents = new Set<string>();
  let start = end;
  for (; start >= 0; start--) {
    const line = lines[start];
    const item = LIST_ITEM.exec(line);
    if (item) {
      indents.add(item[1]);
      items.unshift(item[2]);
      continue;
    }
    if (!line.trim()) continue;
    break;
  }
  // Nested lists and wrapped items are prose, not a menu.
  if (indents.size > 1 || lines.slice(start + 1, end + 1).some((line) => /^\s{4,}\S/.test(line) || (/^\s+\S/.test(line) && !LIST_ITEM.test(line)))) {
    return [];
  }
  const before = start >= 0 ? lines[start].trim() : "";
  const asks = /\?\s*(?:(?:\*\*|_)\s*)?:?$/.test(before) || /\?/.test(after.join(" "));
  if (!asks || items.length < 2 || items.length > MAX_OPTIONS) return [];
  const options = items.map(plainInline);
  if (options.some((option) => !option || option.length > MAX_OPTION_CHARS)) return [];
  return [...new Set(options)];
}

export interface ReplySource {
  url: string;
  title: string;
  host: string;
}

/**
 * The web pages a reply links to, in order of first mention, once each.
 * Only http(s) links count; code is skipped.
 */
export function replySources(reply: string): ReplySource[] {
  const prose = proseLines(reply).join("\n").replace(/`[^`\n]*`/g, "");
  const found = new Map<string, ReplySource>();
  const add = (raw: string, label: string) => {
    let url: URL;
    try {
      url = new URL(raw.replace(/[.,;:!?)]+$/, ""));
    } catch {
      return;
    }
    if (url.protocol !== "http:" && url.protocol !== "https:") return;
    const href = url.href;
    if (found.has(href)) return;
    const host = url.host.replace(/^www\./, "");
    const text = plainInline(label);
    const title = text && text !== raw && text !== href ? text : `${host}${url.pathname === "/" ? "" : url.pathname}`;
    found.set(href, { url: href, title, host });
  };
  const pattern = /\[([^\]]*)\]\((https?:\/\/[^)\s]+)(?:\s+"[^"]*")?\)|<(https?:\/\/[^>\s]+)>|(https?:\/\/[^\s<>()\]]+)/g;
  for (const match of prose.matchAll(pattern)) {
    if (match[2]) add(match[2], match[1]);
    else add(match[3] ?? match[4], "");
  }
  return [...found.values()];
}

/** A page's host as a reader names it; the address itself when it has none. */
export function pageHost(url: string): string {
  try {
    return new URL(url).host.replace(/^www\./, "") || url;
  } catch {
    return url;
  }
}

/** One page, however a link to it is written: no scheme, "www." or fragment. */
function pageKey(url: string): string {
  try {
    const { host, pathname, search } = new URL(url);
    return host.replace(/^www\./, "") + pathname.replace(/\/$/, "") + search;
  } catch {
    return url;
  }
}

/** Whether the turn's web research read the page a reply links to. */
export function wasRead(url: string, research: TurnResearch | undefined): boolean {
  const key = pageKey(url);
  return (research?.pages ?? []).some((page) => page.state === "read" && pageKey(page.url) === key);
}

/** What a failed send means for the person, from the error the API threw. */
export type SendProblem =
  | "offline"
  | "paused"
  | "busy"
  | "conflict"
  /** What the chat runs on is refused (chatChoice.ts): another choice is needed. */
  | "choice"
  | "invalid"
  | "missing"
  | "forbidden"
  | "other";

export function sendProblem(error: unknown): SendProblem {
  const status = (error as { status?: unknown } | null)?.status;
  const code = (error as { code?: unknown } | null)?.code;
  if (typeof status !== "number") return "offline";
  if (code === "paused") return "paused";
  if (code === "queue_full") return "busy";
  if (typeof code === "string" && choiceProblem(code)) return "choice";
  if (status === 409) return "conflict";
  if (status === 400 || status === 413) return "invalid";
  if (status === 404) return "missing";
  if (status === 401 || status === 403) return "forbidden";
  if (status === 0 || status === 502 || status === 503 || status === 504) return "offline";
  return "other";
}

/** The failure codes a turn can settle with (contracts/api.md). */
export const TURN_FAILURES = [
  "credentials_unavailable",
  "provider_disabled",
  "isolation_unavailable",
  "usage_exhausted",
  "platform_budget_reached",
  "provider_failed",
  "interrupted",
  // A scheduled run's own: skipped before it asked, or an answer that is no report.
  "paused",
  "agent_paused",
  "missed",
  "busy",
  "account_off",
  "reports_full",
  "agent_off",
  "automation_budget_reached",
  ...CHOICE_PROBLEMS,
  "unreadable",
  "too_long",
] as const;

export type TurnFailure = (typeof TURN_FAILURES)[number];

export function turnFailure(code: string | undefined): TurnFailure | "unknown" {
  return (TURN_FAILURES as readonly string[]).includes(code ?? "") ? (code as TurnFailure) : "unknown";
}

/** One piece of work a reply recommends: where an issue draft starts. */
export interface Recommendation {
  title: string;
  /** What the item says besides its title and acceptance line. */
  context: string;
  /** The item's "Done when:" text without the label; empty when it has none. */
  doneWhen: string;
}

/**
 * Where a reply's recommendations came from: numbered items with a "Done
 * when:" line (the shape chatInstructions asks for), any top-level list
 * item, or the whole reply when it has no list.
 */
export type RecommendationSource = "recommended" | "list" | "reply";

// No two whitespace quantifiers meet and the inline one has no leading \s*:
// on a long run of spaces each stays linear (a reply is untrusted text).
const TOP_ITEM = /^( {0,3})(\d{1,2}[.)]|[-*+])\s+(.*)$/;
const DONE_WHEN = /^(?:[-*+]\s+)?(?:(?:\*\*|__)\s*)?done when\s*(?::\s*(?:\*\*|__)?|(?:\*\*|__)\s*:?)\s*(.*)$/i;
const DONE_WHEN_INLINE = /(?:\*\*|__)?\bdone when\s*(?::\s*(?:\*\*|__)?|(?:\*\*|__)\s*:?)\s*/i;
const MAX_RECOMMENDATIONS = 20;
const MAX_TITLE_CHARS = 120;

interface ListItem {
  numbered: boolean;
  indent: number;
  head: string;
  body: string[];
}

/** Top-level list items, grouped into lists; a paragraph between ends a list. */
function topLevelLists(lines: string[]): ListItem[][] {
  const lists: ListItem[][] = [];
  let list: ListItem[] | null = null;
  let item: ListItem | null = null;
  let blank = false;
  for (const line of lines) {
    const match = TOP_ITEM.exec(line);
    if (match && (!item || match[1].length <= item.indent)) {
      item = { numbered: /\d/.test(match[2]), indent: match[1].length, head: match[3].trim(), body: [] };
      if (!list) lists.push((list = []));
      list.push(item);
      blank = false;
      continue;
    }
    if (!line.trim()) {
      blank = true;
      continue;
    }
    if (item && (/^\s{2,}\S/.test(line) || !blank)) {
      item.body.push(line.trim());
      blank = false;
      continue;
    }
    item = null;
    list = null;
    blank = false;
  }
  return lists;
}

function cleanTitle(text: string): string {
  return sentenceCase(threadTitle(trimTrailing(text).replace(/\.$/, ""), MAX_TITLE_CHARS));
}

/** Drops trailing spaces, colons and dashes; a loop, as a `[…]+$` regex is quadratic. */
function trimTrailing(text: string): string {
  let end = text.length;
  while (end > 0 && /[\s:–—-]/u.test(text[end - 1])) end--;
  return text.slice(0, end);
}

/** The first sentence of plain text when more follows; else all of it. */
function firstSentence(text: string): string {
  return /^(.{8,}?[.?!])\s+\S/u.exec(text)?.[1] ?? text;
}

/** Context reads as a sentence in Work: its first letter is a capital. */
function sentenceCase(text: string): string {
  return text.replace(/^[a-z]/, (c) => c.toUpperCase());
}

/** An item as a draft's parts: a bold lead or its first sentence is the title. */
function itemRecommendation(item: ListItem): Recommendation {
  let head = item.head;
  let doneWhen: string[] = [];
  const inline = DONE_WHEN_INLINE.exec(head);
  if (inline && inline.index > 0) {
    doneWhen.push(head.slice(inline.index + inline[0].length).trim());
    head = head.slice(0, inline.index).trim();
  }
  let title: string;
  let lead = "";
  const bold = /^(?:\*\*|__)(.+?)(?:\*\*|__)\s*[:.–—-]?\s*(.*)$/u.exec(head);
  if (bold) {
    title = cleanTitle(plainInline(bold[1]));
    lead = bold[2].trim();
  } else {
    const plain = plainInline(head);
    title = cleanTitle(firstSentence(plain));
    lead = cleanTitle(plain) === title ? "" : head;
  }
  const context: string[] = lead ? [lead] : [];
  for (const line of item.body) {
    const done = DONE_WHEN.exec(line);
    if (done) doneWhen.push(done[1].trim());
    else context.push(line.replace(/^[-*+]\s+/, "- "));
  }
  doneWhen = doneWhen.filter(Boolean);
  return { title, context: sentenceCase(context.join("\n").trim()), doneWhen: plainInline(doneWhen.join(" ")) };
}

/**
 * The work a reply recommends, to prefill issue drafts with no model call.
 * Forgiving: numbered items with a "Done when:" line when the reply has
 * them, else every top-level list item (the answer options of a clarifying
 * question excepted), else the whole reply as one.
 */
export function recommendations(reply: string): { source: RecommendationSource; items: Recommendation[] } {
  const text = reply.trim();
  if (!text) return { source: "reply", items: [] };
  const lines = proseLines(text);
  const lists = topLevelLists(lines);
  // A clarifying question's answer options are not work, in either path. An
  // item with its own "Done when:" is work even where it reads as an option.
  const options = new Set(suggestedReplies(text));
  const work = (item: ListItem) =>
    !options.size || item.body.length > 0 || DONE_WHEN_INLINE.test(item.head) || !options.has(plainInline(item.head));
  const recommended = lists
    .filter((list) => list.some((item) => item.numbered && item.body.concat(item.head).some((line) => DONE_WHEN.test(line) || DONE_WHEN_INLINE.test(line))))
    .flatMap((list) => list.filter((item) => item.numbered && work(item)));
  if (recommended.length) {
    return { source: "recommended", items: recommended.slice(0, MAX_RECOMMENDATIONS).map(itemRecommendation) };
  }
  const items = lists.flat().filter(work).map(itemRecommendation).filter((item) => item.title);
  if (items.length) return { source: "list", items: items.slice(0, MAX_RECOMMENDATIONS) };
  // The whole reply. Fenced code is shared as written but never read for the
  // title or the "Done when:" line; a line of its own becomes the acceptance
  // line, not context. proseLines keeps one entry per line (code blanked),
  // or none when a fence never closes.
  const rest = text.split("\n");
  const at = lines.findIndex((line) => DONE_WHEN.test(line.trim()));
  const done = at >= 0 ? DONE_WHEN.exec(lines[at].trim()) : null;
  if (at >= 0) rest.splice(at, 1);
  const prose = lines.join("\n").trim();
  return {
    source: "reply",
    items: [{
      title: cleanTitle(firstSentence(threadTitle(prose || text, MAX_TITLE_CHARS))),
      context: rest.join("\n").trim(),
      doneWhen: done ? plainInline(done[1]) : "",
    }],
  };
}
