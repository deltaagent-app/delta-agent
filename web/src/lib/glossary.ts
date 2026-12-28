/**
 * The glossary behind Help: docs/glossary.md, read at build time, so the
 * repository's document and the panel's text are one source. A translation
 * lives in web/src/i18n/glossary/<locale>.md and is loaded with the
 * catalogue (i18n/index.tsx); it is laid over the English entry by entry,
 * so an entry it lacks stays English. lib/glossaryParse.ts has the format.
 *
 * Read the glossary while rendering, never at module load: the translation
 * arrives after this module is imported.
 */
import source from "../../../docs/glossary.md?raw";
import { translatedGlossary, uiLocale } from "../i18n";
import {
  mergeGlossary,
  parseGlossary,
  PAGES_GROUP,
  type GlossaryEntry,
  type GlossaryGroup,
} from "./glossaryParse";

export { glossaryAnchor, PAGES_GROUP, type GlossaryEntry, type GlossaryGroup } from "./glossaryParse";

/** Where the English glossary lives, for Help's footer. */
const ENGLISH_FILE = "docs/glossary.md";

interface Loaded {
  groups: GlossaryGroup[];
  byId: Map<string, GlossaryEntry>;
  file: string;
}

let loaded: Loaded | null = null;

function load(): Loaded {
  if (loaded) return loaded;
  const english = parseGlossary(source);
  const translation = translatedGlossary();
  const groups = translation ? mergeGlossary(english, parseGlossary(translation.text, true)) : english;
  const byId = new Map(groups.flatMap((group) => group.entries.map((entry) => [entry.id, entry] as const)));
  loaded = { groups, byId, file: translation?.file ?? ENGLISH_FILE };
  if (import.meta.env.DEV) warnBrokenLinks(byId);
  return loaded;
}

/** Every group, in the glossary's order. */
export function glossaryGroups(): GlossaryGroup[] {
  return load().groups;
}

/** The file the glossary on screen comes from: docs/glossary.md, or a translation's. */
export function glossaryFile(): string {
  return load().file;
}

export function glossaryEntry(id: string | null | undefined): GlossaryEntry | undefined {
  return id ? load().byId.get(id) : undefined;
}

/** The entries this one links to that exist. */
export function relatedEntries(entry: GlossaryEntry): GlossaryEntry[] {
  const { byId } = load();
  return entry.related.flatMap((id) => byId.get(id) ?? []);
}

/**
 * What an entry's help button calls it: for a page entry, the page's name
 * ("About the {page} page"); for a term, the term as "About {term}" reads.
 * A translation names either itself (name="…") or uses its term as it is;
 * the English glossary drops " page" and puts a term in the plural.
 */
export function helpName(entry: GlossaryEntry): { page: string } | { term: string } {
  const page = entry.groupId === PAGES_GROUP;
  if (entry.translated) {
    const name = entry.name ?? entry.term;
    return page ? { page: name } : { term: name };
  }
  return page ? { page: entry.term.replace(/ page$/i, "") } : { term: `${entry.term.toLowerCase()}s` };
}

/**
 * Entries matching a search: a term match first, then a definition match,
 * each in glossary order. Page entries come last: a person searching a word
 * wants its definition before the pages that use it.
 */
export function searchGlossary(query: string): GlossaryEntry[] {
  const locale = uiLocale();
  const needle = query.trim().toLocaleLowerCase(locale);
  if (!needle) return [];
  const all = load().groups.flatMap((group) => group.entries);
  const concept = (entry: GlossaryEntry) => entry.groupId !== PAGES_GROUP;
  const inTerm = all.filter((entry) => entry.term.toLocaleLowerCase(locale).includes(needle));
  const inBody = all.filter(
    (entry) => !inTerm.includes(entry) && entry.body.toLocaleLowerCase(locale).includes(needle),
  );
  const ranked = [...inTerm, ...inBody];
  return [...ranked.filter(concept), ...ranked.filter((entry) => !concept(entry))];
}

/**
 * The entry each route's help opens at: a page's own entry where it has one,
 * else the concept the page shows (an issue's page explains issues). Ids are
 * the English glossary's, which every translation keeps.
 */
export const ROUTE_HELP: Partial<Record<string, string>> = {
  conversation: "agent-mode",
  setup: "work-mode",
  dashboard: "dashboard",
  "waiting-on-me": "waiting-on-me",
  tasks: "tasks",
  task: "task-page",
  issues: "issues",
  issue: "issue",
  "archived-agents": "archived-agent",
  automations: "automations",
  insights: "insights",
  "projects-insights": "all-projects",
  library: "library",
  artifacts: "artifacts",
  artifact: "artifact",
  branches: "branches",
  "pull-requests": "pull-requests",
  connections: "connections",
  "bake-offs": "bake-offs",
  "bake-off": "bake-off",
  settings: "settings",
};

/**
 * A link to an entry that does not exist renders as plain text; say so
 * while developing, where the console is read.
 */
function warnBrokenLinks(byId: Map<string, GlossaryEntry>): void {
  for (const entry of byId.values()) {
    for (const id of entry.related) {
      if (!byId.has(id)) console.warn(`glossary: "${entry.term}" links to #${id}, which has no entry`);
    }
  }
  for (const [route, id] of Object.entries(ROUTE_HELP)) {
    if (id && !byId.has(id)) console.warn(`glossary: the ${route} page's help names #${id}, which has no entry`);
  }
}
