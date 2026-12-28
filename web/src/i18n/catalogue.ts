import { IntlMessageFormat } from "intl-messageformat";

/**
 * Message catalogues: their shape, what a message asks for, and the
 * pseudo-locale. No local imports, so `scripts/i18n-check.mjs` and
 * `scripts/i18n.test.mjs` load this file in Node as it is.
 */

/**
 * One entry of a catalogue in `messages/`. The source catalogue (en.json)
 * uses the FormatJS shape that Astryx's own catalogues use and Crowdin and
 * Weblate read: an ICU MessageFormat string in `defaultMessage` and, where a
 * translator needs context, a `description`. A translation may also hold the
 * bare string, as some tools export it.
 */
export type CatalogueEntry = string | { defaultMessage: string; description?: string };

export type Catalogue = Readonly<Record<string, CatalogueEntry>>;

/** The ICU message of an entry, whichever shape it has. */
export function messageOf(entry: CatalogueEntry | undefined): string | undefined {
  if (typeof entry === "string") return entry;
  if (entry && typeof entry === "object" && typeof entry.defaultMessage === "string") {
    return entry.defaultMessage;
  }
  return undefined;
}

/** A parsed message, as IntlMessageFormat takes it back. */
export type MessageAst = ReturnType<IntlMessageFormat["getAst"]>;

/** The fields of a parsed element this file reads (see TYPE in @formatjs/icu-messageformat-parser). */
interface Element {
  type: number;
  value?: unknown;
  options?: Record<string, { value: Element[] }>;
  children?: Element[];
}

const LITERAL = 0;
const SELECT = 5;
const PLURAL = 6;
const POUND = 7;
const TAG = 8;

/** Parses a message; throws on a syntax error, as the runtime would. */
export function parseMessage(message: string): MessageAst {
  return new IntlMessageFormat(message, "en").getAst();
}

function walk(elements: Element[], visit: (element: Element) => void): void {
  for (const element of elements) {
    visit(element);
    if (element.options) {
      for (const option of Object.values(element.options)) walk(option.value, visit);
    }
    if (element.children) walk(element.children, visit);
  }
}

/**
 * What a message asks its caller for: each argument by name and each tag as
 * `<name>`, sorted. A translation must ask for the same set as its English:
 * it may reword, reorder, or turn a plain `{count}` into a plural, but a
 * missing or extra name would throw or show a placeholder at runtime.
 */
export function messageSignature(message: string): string[] {
  const names = new Set<string>();
  walk(parseMessage(message) as unknown as Element[], (element) => {
    if (element.type === LITERAL || element.type === POUND) return;
    if (typeof element.value !== "string") return;
    names.add(element.type === TAG ? `<${element.value}>` : element.value);
  });
  return [...names].sort();
}

const PSEUDO_LETTERS: Record<string, string> = {
  a: "à", b: "ƀ", c: "ç", d: "ð", e: "é", f: "ƒ", g: "ĝ", h: "ĥ", i: "í", j: "ĵ", k: "ķ", l: "ł", m: "ɱ",
  n: "ñ", o: "ó", p: "þ", q: "ǫ", r: "ř", s: "š", t: "ţ", u: "ú", v: "ṽ", w: "ŵ", x: "ẋ", y: "ý", z: "ž",
  A: "À", B: "Ɓ", C: "Ç", D: "Ð", E: "É", F: "Ƒ", G: "Ĝ", H: "Ĥ", I: "Í", J: "Ĵ", K: "Ķ", L: "Ł", M: "Ṁ",
  N: "Ñ", O: "Ó", P: "Þ", Q: "Ǫ", R: "Ř", S: "Š", T: "Ţ", U: "Ú", V: "Ṽ", W: "Ŵ", X: "Ẋ", Y: "Ý", Z: "Ž",
};

function accent(text: string): string {
  return text.replace(/[a-zA-Z]/g, (letter) => PSEUDO_LETTERS[letter] ?? letter);
}

function pseudoElements(elements: Element[]): Element[] {
  return elements.map((element) => {
    if (element.type === LITERAL && typeof element.value === "string") {
      return { ...element, value: accent(element.value) };
    }
    if ((element.type === SELECT || element.type === PLURAL) && element.options) {
      const options = Object.fromEntries(
        Object.entries(element.options).map(([key, option]) => [
          key,
          { ...option, value: pseudoElements(option.value) },
        ]),
      );
      return { ...element, options };
    }
    if (element.type === TAG && element.children) {
      return { ...element, children: pseudoElements(element.children) };
    }
    return element;
  });
}

/**
 * The pseudo-locale form of a message: its text accented and the whole
 * bracketed (⟦Ƥłàţƒóřɱ ðàšĥƀóàřð⟧), the same marks as Astryx's own pseudo
 * catalogue. Arguments, plurals and tags keep working, so a page shows which
 * text was extracted and where a message is cut short.
 */
export function pseudoMessage(message: string): MessageAst {
  const elements = pseudoElements(parseMessage(message) as unknown as Element[]);
  const open: Element = { type: LITERAL, value: "⟦" };
  const close: Element = { type: LITERAL, value: "⟧" };
  return [open, ...elements, close] as unknown as MessageAst;
}
