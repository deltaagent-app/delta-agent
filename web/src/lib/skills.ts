import type { SlashSkill } from "./api";
import { t } from "../i18n";

/* ── The /name being typed ─────────────────────────────────────────────── */

const NAME_CHAR = /[A-Za-z0-9._:-]/;

/** A /query under the caret: the slash, the end of the name, what is typed. */
export interface SlashQuery {
  /** Offset of the slash. */
  start: number;
  /** Offset just past the name, which may run on after the caret. */
  end: number;
  /** The name typed so far, up to the caret. */
  query: string;
}

/**
 * The /name the caret is in, or null. Like the agent CLIs' menus, the slash
 * must start the message or follow whitespace, so paths and URLs never open
 * the menu.
 */
export function slashQueryAt(text: string, caret: number): SlashQuery | null {
  let i = caret;
  while (i > 0 && NAME_CHAR.test(text[i - 1])) i--;
  if (i === 0 || text[i - 1] !== "/") return null;
  const start = i - 1;
  if (start > 0 && !/\s/.test(text[start - 1])) return null;
  let end = caret;
  while (end < text.length && NAME_CHAR.test(text[end])) end++;
  // "/a/b" is a path, not a skill.
  if (text[end] === "/") return null;
  return { start, end, query: text.slice(start + 1, caret) };
}

/** Replaces the /query with /name and one space; returns the caret after it. */
export function insertSkill(
  text: string,
  slash: SlashQuery,
  name: string,
): { text: string; caret: number } {
  const after = text.slice(slash.end);
  // Step over an existing space, but not a newline: the caret must stay on
  // the line the name was picked on.
  const spacer = after.startsWith(" ") ? "" : " ";
  const head = `${text.slice(0, slash.start)}/${name}${spacer}`;
  return { text: head + after, caret: head.length + (spacer ? 0 : 1) };
}

/* ── Fuzzy ranking ─────────────────────────────────────────────────────── */

export interface SkillMatch {
  skill: SlashSkill;
  /** Indexes of the name's characters the query matched, for highlighting. */
  hits: number[];
  score: number;
}

const BOUNDARY = /[-_:.\s]/;

/**
 * Scores a query against a name as an in-order subsequence. Characters that
 * follow each other, start the name or start a word (after - _ : .) earn
 * more, so "fd" ranks frontend-design above fixed-width-ad. Returns null when
 * the query is not a subsequence.
 */
function subsequence(query: string, name: string): { score: number; hits: number[] } | null {
  return walk(query, name, true) ?? walk(query, name, false);
}

/**
 * One pass over the name. preferWords jumps ahead to a word start when the
 * next match is not adjacent; that can strand later characters, so the
 * caller retries without it.
 */
function walk(
  query: string,
  name: string,
  preferWords: boolean,
): { score: number; hits: number[] } | null {
  const hits: number[] = [];
  let score = 0;
  let from = 0;
  let previous = -2;
  for (const char of query) {
    let found = name.indexOf(char, from);
    if (found < 0) return null;
    if (preferWords && found !== previous + 1 && found > 0 && !BOUNDARY.test(name[found - 1])) {
      for (let i = found + 1; i < name.length; i++) {
        if (name[i] === char && BOUNDARY.test(name[i - 1])) {
          found = i;
          break;
        }
      }
    }
    if (found === previous + 1) score += 6;
    if (found === 0) score += 8;
    else if (BOUNDARY.test(name[found - 1])) score += 5;
    score -= Math.min(4, found - from);
    hits.push(found);
    previous = found;
    from = found + 1;
  }
  return { score, hits };
}

function range(start: number, length: number): number[] {
  return Array.from({ length }, (_, index) => start + index);
}

/** Scores one skill; null means it does not match. */
export function scoreSkill(skill: SlashSkill, rawQuery: string): SkillMatch | null {
  const query = rawQuery.toLowerCase();
  const name = skill.name.toLowerCase();
  if (!query) return { skill, hits: [], score: 0 };
  if (name === query) return { skill, hits: range(0, name.length), score: 1000 };
  if (name.startsWith(query)) {
    return { skill, hits: range(0, query.length), score: 800 - (name.length - query.length) };
  }
  // A plugin skill also matches by its own name: "front" finds design:frontend.
  const colon = name.lastIndexOf(":");
  if (colon >= 0 && name.slice(colon + 1).startsWith(query)) {
    return { skill, hits: range(colon + 1, query.length), score: 700 - (name.length - query.length) };
  }
  const at = name.indexOf(query);
  if (at >= 0) {
    const wordStart = BOUNDARY.test(name[at - 1] ?? "-");
    return { skill, hits: range(at, query.length), score: (wordStart ? 600 : 450) - at };
  }
  const fuzzy = subsequence(query, name);
  if (fuzzy) return { skill, hits: fuzzy.hits, score: 200 + fuzzy.score * 4 };
  if (query.length >= 3 && skill.description.toLowerCase().includes(query)) {
    return { skill, hits: [], score: 50 };
  }
  return null;
}

/**
 * The menu for a query: best matches first; on a tie the task's own agent's
 * skills come first, then the server's order (project before user, library,
 * then other CLIs').
 */
export function matchSkills(skills: SlashSkill[], query: string, limit = 60): SkillMatch[] {
  const matches: (SkillMatch & { index: number })[] = [];
  skills.forEach((skill, index) => {
    const match = scoreSkill(skill, query);
    if (match) matches.push({ ...match, index });
  });
  matches.sort(
    (a, b) =>
      b.score - a.score ||
      Number(b.skill.native) - Number(a.skill.native) ||
      a.index - b.index,
  );
  return matches.slice(0, limit);
}

/* ── Labels ────────────────────────────────────────────────────────────── */

/** The agent CLIs' names are product names and stay as they are. */
const SOURCE_NAMES: Record<string, string> = {
  claude: "Claude",
  codex: "Codex",
  opencode: "OpenCode",
  agy: "Antigravity",
};

export function skillSourceLabel(source: string): string {
  if (source === "library") return t("skills.source.library");
  return SOURCE_NAMES[source] ?? source;
}

/** "Claude · project skill", "Library skill", "OpenCode · user command". */
export function skillOriginLabel(skill: Pick<SlashSkill, "source" | "scope" | "kind">): string {
  if (skill.source === "library") return t("skills.origin.library");
  return t("skills.origin", {
    source: skillSourceLabel(skill.source),
    scope: skill.scope,
    kind: skill.kind,
  });
}

/* ── Requested skills in a sent message ────────────────────────────────── */

/**
 * The list the server appends to a message that names skills
 * (internal/orchestrator/slash_skills.go renderSkillRefs):
 *
 *   ## Requested skills
 *   The human named these skills …
 *   - /graphify (claude user skill) → /home/me/.claude/skills/graphify/SKILL.md
 *   - $notes (Delta Agent library skill) → .delta-agent-artifacts/library/notes.md
 */
const SKILLS_HEADING = "## Requested skills";
const SKILL_LINE = /^- ([/$])([A-Za-z0-9][A-Za-z0-9._:-]*) \(([^()]+)\) → (.+)$/;

export interface RequestedSkill {
  /** The name without its sigil. */
  name: string;
  /** How the message named it to the agent: /name or $name. */
  token: string;
  /** "claude user skill", "Delta Agent library skill". */
  label: string;
  file: string;
}

/**
 * Splits the requested-skills list off a user message. The heading must be
 * the last one and every bullet under it must parse, or the text is left as
 * it is.
 */
export function splitSkillRefs(content: string): { text: string; skills: RequestedSkill[] } {
  const at = content.lastIndexOf(SKILLS_HEADING);
  if (at < 0 || (at > 0 && content[at - 1] !== "\n")) return { text: content, skills: [] };
  const skills: RequestedSkill[] = [];
  for (const raw of content.slice(at + SKILLS_HEADING.length).split("\n")) {
    const line = raw.trimEnd();
    if (!line.startsWith("- ")) continue;
    const match = SKILL_LINE.exec(line);
    if (!match) return { text: content, skills: [] };
    skills.push({ token: match[1] + match[2], name: match[2], label: match[3], file: match[4] });
  }
  if (!skills.length) return { text: content, skills: [] };
  return { text: content.slice(0, at).trimEnd(), skills };
}

/** A piece of message text: plain, or a token naming a requested skill. */
export type SkillTextPart = { text: string; skill?: RequestedSkill };

/** Splits text so the requested skills' tokens can be drawn as marks. */
export function markSkillTokens(text: string, skills: RequestedSkill[]): SkillTextPart[] {
  if (!skills.length) return [{ text }];
  const byToken = new Map(skills.map((skill) => [skill.token, skill]));
  const parts: SkillTextPart[] = [];
  const pattern = /(^|\s)([/$][A-Za-z0-9][A-Za-z0-9._:-]*)/g;
  let last = 0;
  for (const match of text.matchAll(pattern)) {
    let token = match[2];
    // Trailing punctuation belongs to the sentence, as on the server.
    while (/[.:_-]$/.test(token)) token = token.slice(0, -1);
    const skill = byToken.get(token);
    if (!skill) continue;
    const start = (match.index ?? 0) + match[1].length;
    if (text[start + token.length] === "/") continue;
    if (start > last) parts.push({ text: text.slice(last, start) });
    parts.push({ text: token, skill });
    last = start + token.length;
  }
  if (last < text.length) parts.push({ text: text.slice(last) });
  return parts;
}
