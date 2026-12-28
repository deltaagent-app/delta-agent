import { createElement, Fragment, type ReactNode } from "react";
import { IntlMessageFormat } from "intl-messageformat";
import { getLocaleDirection, type ProviderMessagesByLocale } from "@astryxdesign/core/i18n";
import en from "./messages/en.json";
import { messageOf, pseudoMessage, type Catalogue, type CatalogueEntry } from "./catalogue";
import { formatLocaleFor, negotiateLocale, PSEUDO_LOCALE, SOURCE_LOCALE } from "./locale";

/**
 * The panel's messages. English (messages/en.json) is the source and is
 * bundled; every other catalogue in messages/ is its own chunk, loaded before
 * the first render when the browser asks for its language. The locale is
 * fixed for the page's lifetime: changing it reloads the page.
 *
 * Call t() and tRich() while rendering or handling an event, never at module
 * load: a module-level constant would keep the English it read before the
 * catalogue arrived. See docs/guides/translations.md.
 */

/** A key of the source catalogue. tsc rejects a key en.json lacks. */
export type MessageKey = keyof typeof en;

export type MessageValues = Record<string, string | number | Date | null | undefined>;

/**
 * A value tRich can place in a message: text, a number or date the message
 * formats, a React node placed as it is, or a function a tag calls with its
 * content (`<link>billing</link>` → `link: (text) => <Link …>{text}</Link>`).
 */
export type RichValue =
  | string
  | number
  | Date
  | null
  | undefined
  | ReactNode
  | ((chunks: ReactNode) => ReactNode);

/** A person's own choice of language, over the browser's: "nl", or en-XA for the pseudo-locale. */
export const LOCALE_STORAGE_KEY = "platform.locale";

const TRANSLATIONS = new Map(
  Object.entries(
    import.meta.glob<Catalogue>(["./messages/*.json", "!./messages/en.json"], { import: "default" }),
  ).map(([path, load]) => [path.replace(/^.*\/([^/]+)\.json$/, "$1"), load]),
);

/**
 * The glossary Help shows, per language: glossary/<locale>.md translates
 * docs/glossary.md (lib/glossaryParse.ts has the format). Each is its own
 * chunk, loaded with the catalogue.
 */
const GLOSSARIES = new Map(
  Object.entries(import.meta.glob<string>("./glossary/*.md", { query: "?raw", import: "default" })).map(
    ([path, load]) => [path.replace(/^.*\/([^/]+)\.md$/, "$1"), load],
  ),
);

/**
 * Astryx's own catalogue for each locale Platform has one for, so the labels
 * Astryx components write themselves (pagination, a dialog's close button)
 * speak the same language. Add a line beside each new messages/<locale>.json;
 * `npm run i18n:check` names a missing one.
 */
const ASTRYX_CATALOGUES: Record<string, () => Promise<{ default: Readonly<Record<string, string>> }>> = {
  [PSEUDO_LOCALE]: () => import("@astryxdesign/core/locales/pseudo.generated.js"),
};

function storedLocale(): string {
  try {
    return window.localStorage.getItem(LOCALE_STORAGE_KEY)?.trim() ?? "";
  } catch {
    return "";
  }
}

function browserLocales(): string[] {
  if (typeof navigator === "undefined") return [];
  if (navigator.languages?.length) return [...navigator.languages];
  return navigator.language ? [navigator.language] : [];
}

const browser = browserLocales();
const stored = storedLocale();
const UI_LOCALE =
  stored === PSEUDO_LOCALE
    ? PSEUDO_LOCALE
    : negotiateLocale(stored ? [stored, ...browser] : browser, [SOURCE_LOCALE, ...TRANSLATIONS.keys()]);
const FORMAT_LOCALE = formatLocaleFor(UI_LOCALE, browser[0]);

/** The catalogue's locale: "en" unless a translation matched (or en-XA, the pseudo-locale). */
export function uiLocale(): string {
  return UI_LOCALE;
}

/** The locale every Intl formatter takes: the UI's language in the browser's region. */
export function formatLocale(): string {
  return FORMAT_LOCALE;
}

let translation: Catalogue = {};
let astryxMessages: ProviderMessagesByLocale = {};
let glossary: { text: string; file: string } | null = null;

/**
 * The glossary translation for the UI locale, and its path in the
 * repository; null when Help shows the English (docs/glossary.md).
 */
export function translatedGlossary(): { text: string; file: string } | null {
  return glossary;
}

/** Astryx's provider props: its locale formats Astryx dates too, so it is the format locale. */
export function astryxI18n(): { locale: string; messages: ProviderMessagesByLocale } {
  return { locale: FORMAT_LOCALE, messages: astryxMessages };
}

/**
 * Loads the chosen catalogue and Astryx's, and marks the document's language
 * and direction. Resolves at once for English; a catalogue that fails to load
 * leaves the panel in English rather than blank.
 */
export async function initI18n(): Promise<void> {
  const root = document.documentElement;
  root.lang = UI_LOCALE === PSEUDO_LOCALE ? SOURCE_LOCALE : UI_LOCALE;
  root.dir = getLocaleDirection(UI_LOCALE);
  const loadTranslation = TRANSLATIONS.get(UI_LOCALE);
  const loadAstryx = ASTRYX_CATALOGUES[UI_LOCALE];
  const loadGlossary = GLOSSARIES.get(UI_LOCALE);
  await Promise.all([
    loadGlossary?.().then(
      (text) => {
        glossary = { text, file: `web/src/i18n/glossary/${UI_LOCALE}.md` };
      },
      (error: unknown) => console.error(`i18n: the ${UI_LOCALE} glossary did not load`, error),
    ),
    loadTranslation?.().then(
      (catalogue) => {
        translation = catalogue;
      },
      (error: unknown) => console.error(`i18n: the ${UI_LOCALE} catalogue did not load`, error),
    ),
    loadAstryx?.().then(
      (module) => {
        astryxMessages = { [FORMAT_LOCALE]: module.default };
      },
      (error: unknown) => console.error(`i18n: Astryx's ${UI_LOCALE} catalogue did not load`, error),
    ),
  ]);
}

const warned = new Set<string>();

function warnOnce(id: string, message: string, error?: unknown): void {
  if (warned.has(id)) return;
  warned.add(id);
  console.warn(`i18n: ${message}`, error ?? "");
}

const SOURCE = en as Record<MessageKey, CatalogueEntry>;

interface Compiled {
  /** The message in the UI locale; the English one when there is no usable translation. */
  primary: IntlMessageFormat;
  english: IntlMessageFormat;
}

const compiled = new Map<MessageKey, Compiled>();

function compile(key: MessageKey): Compiled {
  const cached = compiled.get(key);
  if (cached) return cached;
  // en.json is checked by `npm run i18n:check`; a syntax error there throws here.
  const source = messageOf(SOURCE[key]) ?? key;
  const english = new IntlMessageFormat(source, FORMAT_LOCALE);
  let primary = english;
  try {
    if (UI_LOCALE === PSEUDO_LOCALE) {
      primary = new IntlMessageFormat(pseudoMessage(source), FORMAT_LOCALE);
    } else {
      const translated = messageOf(translation[key]);
      if (translated !== undefined) primary = new IntlMessageFormat(translated, FORMAT_LOCALE);
    }
  } catch (error) {
    warnOnce(`parse:${key}`, `the ${UI_LOCALE} message for ${key} does not parse; showing English`, error);
  }
  const entry = { primary, english };
  compiled.set(key, entry);
  return entry;
}

type Formatted = ReturnType<IntlMessageFormat["format"]>;

function run(key: MessageKey, values: Record<string, unknown> | undefined): Formatted {
  const { primary, english } = compile(key);
  const args = values as Parameters<IntlMessageFormat["format"]>[0];
  try {
    return primary.format(args);
  } catch (error) {
    warnOnce(`format:${key}`, `${key} could not be formatted`, error);
  }
  if (primary !== english) {
    try {
      return english.format(args);
    } catch {
      // Fall through to the raw source text.
    }
  }
  return messageOf(SOURCE[key]) ?? key;
}

/** Whether the source catalogue has a key: for a key the server names (serverText). */
export function hasMessage(key: string): key is MessageKey {
  return Object.prototype.hasOwnProperty.call(SOURCE, key);
}

/**
 * A text the server wrote, as the catalogue words it: the server sends its
 * English beside a `{code, params}` (a field named like the text's, with a
 * `_msg` suffix), where code is a `server.*` key of en.json. Codes are
 * defined in Go (internal/i18n) and en.json holds a copy of each.
 */
export interface ServerMessage {
  code: string;
  /** A value is text, a number (for a plural), or a part worded by a message of its own. */
  params?: Record<string, string | number | ServerMessage>;
}

/** A nested message's values worded in turn; null when one cannot be. */
function wordedParams(params: ServerMessage["params"]): Record<string, string | number> | null {
  const out: Record<string, string | number> = {};
  for (const [name, value] of Object.entries(params ?? {})) {
    if (typeof value === "object" && value !== null) {
      const text = serverText(value, "");
      if (!text) return null;
      out[name] = text;
    } else {
      out[name] = value;
    }
  }
  return out;
}

/**
 * The server's text in the panel's language: the catalogue's wording of msg,
 * or the server's own English when there is no msg (an older server), the
 * catalogue lacks its code (a newer server), or its values do not fit.
 */
export function serverText(msg: ServerMessage | null | undefined, english: string): string {
  if (!msg || !hasMessage(msg.code)) return english;
  const worded = wordedParams(msg.params);
  if (!worded) return english;
  const { primary, english: source } = compile(msg.code);
  const values = worded as Parameters<IntlMessageFormat["format"]>[0];
  for (const format of primary === source ? [primary] : [primary, source]) {
    try {
      const out = format.format(values);
      return Array.isArray(out) ? out.join("") : String(out);
    } catch (error) {
      warnOnce(`server:${msg.code}`, `${msg.code} could not be formatted with the server's values`, error);
    }
  }
  return english;
}

/** The message for a key as text: for labels, titles, aria-labels and anything else that takes a string. */
export function t(key: MessageKey, values?: MessageValues): string {
  const out = run(key, values);
  return Array.isArray(out) ? out.join("") : String(out);
}

function fragment(parts: readonly unknown[]): ReactNode {
  return createElement(Fragment, null, ...(parts as ReactNode[]));
}

/**
 * The message for a key with React content in it: a value that is an element
 * (a mono span, a link), or a tag the message wraps around its own text.
 * Keep markup out of the catalogue: the message names the tag, the caller
 * says what it renders.
 */
export function tRich(key: MessageKey, values: Record<string, RichValue>): ReactNode {
  const args: Record<string, unknown> = {};
  for (const [name, value] of Object.entries(values)) {
    args[name] =
      typeof value === "function"
        ? (chunks: unknown[]) => (value as (chunks: ReactNode) => ReactNode)(fragment(chunks))
        : value;
  }
  const out = run(key, args);
  return Array.isArray(out) ? fragment(out) : (out as ReactNode);
}
