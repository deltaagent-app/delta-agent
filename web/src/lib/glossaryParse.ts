/**
 * The glossary's format: parsing a glossary document and laying a
 * translation over the English. No local imports, so
 * `scripts/i18n-check.mjs` and `scripts/i18n.test.mjs` load this file in
 * Node as it is; lib/glossary.ts holds the panel's copy.
 *
 * A glossary is a run of `## Group` sections holding `### Term` entries.
 * In the English document (docs/glossary.md) an id is the heading's anchor
 * as GitLab and GitHub derive it, so `[review](#review)` works in the
 * repository too. A translation (web/src/i18n/glossary/<locale>.md) gives
 * every heading the English id it translates, `### Taak {#task}`, and links
 * by those ids; an entry may also name itself for its help button,
 * `### Taakpagina {#task-page name="taak"}`.
 */

export type GlossaryEntry = {
  id: string;
  term: string;
  /** The group's title, as shown. */
  group: string;
  /** The group's id: its English title's anchor ("pages"). */
  groupId: string;
  /** The definition, Markdown. */
  body: string;
  /** The entries this one links to, in order, without itself. */
  related: string[];
  /**
   * What the entry's help button calls it, when the glossary says: a page's
   * name ("About the {page} page") or a term as the button reads it ("About
   * {term}"). Only a translation sets it; English derives both.
   */
  name?: string;
  /** True when a translation worded the entry; false for English. */
  translated: boolean;
};

export type GlossaryGroup = {
  id: string;
  title: string;
  entries: GlossaryEntry[];
};

/** The group that describes pages rather than concepts, by its id. */
export const PAGES_GROUP = "pages";

/** A heading's anchor, the way GitLab and GitHub derive it. */
export function glossaryAnchor(heading: string): string {
  return heading
    .toLowerCase()
    .replace(/[^\p{L}\p{N}\s_-]/gu, "")
    .trim()
    .replace(/\s+/g, "-")
    .replace(/-{2,}/g, "-");
}

const LINK = /\]\(#([a-z0-9_-]+)\)/g;
const HEADING = /^(#{2,3}) (.+?)\s*$/;
const ATTRIBUTES = /\s*\{#([a-z0-9_-]+)((?:\s+[a-z]+="[^"]*")*)\s*\}$/;
const ATTRIBUTE = /([a-z]+)="([^"]*)"/g;

/** A heading's text and its {#id name="…"} attributes, when it has them. */
export function parseHeading(text: string): { title: string; id?: string; name?: string } {
  const match = ATTRIBUTES.exec(text);
  if (!match) return { title: text.trim() };
  const title = text.slice(0, match.index).trim();
  let name: string | undefined;
  for (const [, key, value] of match[2].matchAll(ATTRIBUTE)) {
    if (key === "name" && value.trim()) name = value.trim();
  }
  return { title, id: match[1], name };
}

/** The entries a definition links to, in order, without itself. */
function linksOf(body: string, self: string): string[] {
  const related: string[] = [];
  for (const match of body.matchAll(LINK)) {
    const target = match[1];
    if (target !== self && !related.includes(target)) related.push(target);
  }
  return related;
}

/**
 * Parses a glossary. A heading's id is its {#id} when it has one, else its
 * anchor. `translated` marks every entry of a translation.
 */
export function parseGlossary(text: string, translated = false): GlossaryGroup[] {
  const groups: GlossaryGroup[] = [];
  let group: GlossaryGroup | null = null;
  let entry: { term: string; id: string; name?: string; lines: string[] } | null = null;

  const close = () => {
    if (!entry || !group) return;
    const body = entry.lines.join("\n").trim();
    group.entries.push({
      id: entry.id,
      term: entry.term,
      group: group.title,
      groupId: group.id,
      body,
      related: linksOf(body, entry.id),
      name: entry.name,
      translated,
    });
    entry = null;
  };

  for (const line of text.split(/\r?\n/)) {
    const head = HEADING.exec(line);
    if (head?.[1] === "##") {
      close();
      const { title, id } = parseHeading(head[2]);
      group = { id: id ?? glossaryAnchor(title), title, entries: [] };
      groups.push(group);
      continue;
    }
    if (head?.[1] === "###" && group) {
      close();
      const { title, id, name } = parseHeading(head[2]);
      entry = { term: title, id: id ?? glossaryAnchor(title), name, lines: [] };
      continue;
    }
    entry?.lines.push(line);
  }
  close();
  return groups.filter((item) => item.entries.length > 0);
}

/**
 * The English glossary with a translation laid over it: the English order
 * and ids, each group's title and each entry's term, body and name from the
 * translation where it has them. An entry the translation lacks stays
 * English, so a partial translation ships safely; one only the translation
 * has is dropped, as it has no place in the English.
 */
export function mergeGlossary(english: GlossaryGroup[], translation: GlossaryGroup[]): GlossaryGroup[] {
  const titles = new Map(translation.map((group) => [group.id, group.title]));
  const entries = new Map(
    translation.flatMap((group) => group.entries.map((entry) => [entry.id, entry] as const)),
  );
  return english.map((group) => {
    const title = titles.get(group.id) ?? group.title;
    return {
      id: group.id,
      title,
      entries: group.entries.map((entry) => {
        const own = entries.get(entry.id);
        return own
          ? { ...own, group: title, groupId: group.id }
          : { ...entry, group: title };
      }),
    };
  });
}

/** What a translation gets wrong against the English glossary, one line each. */
export function glossaryProblems(english: GlossaryGroup[], text: string): string[] {
  const problems: string[] = [];
  const groupIds = new Set(english.map((group) => group.id));
  const entryIds = new Set(english.flatMap((group) => group.entries.map((entry) => entry.id)));
  const seen = new Set<string>();
  let inGroup = false;
  text.split(/\r?\n/).forEach((line, index) => {
    const head = HEADING.exec(line);
    const at = `line ${index + 1}`;
    if (head) {
      const { id } = parseHeading(head[2]);
      const isGroup = head[1] === "##";
      if (isGroup) inGroup = true;
      if (!id) {
        problems.push(`${at}: "${line}" needs the English id it translates, as {#id}`);
        return;
      }
      if (!(isGroup ? groupIds : entryIds).has(id)) {
        problems.push(`${at}: #${id} is not a ${isGroup ? "group" : "term"} of docs/glossary.md`);
      }
      const key = `${head[1]}${id}`;
      if (seen.has(key)) problems.push(`${at}: #${id} appears twice`);
      seen.add(key);
      if (!isGroup && !inGroup) problems.push(`${at}: a term before the first ## group is ignored`);
      return;
    }
    for (const match of line.matchAll(LINK)) {
      if (!entryIds.has(match[1])) problems.push(`${at}: the link to #${match[1]} names no term of docs/glossary.md`);
    }
  });
  return problems;
}
