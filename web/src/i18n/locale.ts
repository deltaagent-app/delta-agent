/**
 * Which language the panel speaks and which locale it formats in.
 *
 * Pure functions with no imports, so `scripts/i18n.test.mjs` can load this
 * file in Node as it is.
 *
 * Two locales come out of the browser's list:
 *
 * - The UI locale picks the message catalogue: the first browser language a
 *   catalogue exists for, else English (the source locale).
 * - The format locale drives every `Intl` formatter (dates, relative times,
 *   numbers, currency, durations). It speaks the UI's language, so a word in
 *   a date or a relative time never comes out in another language than the
 *   text around it, and takes the browser's region, so separators, the order
 *   of day and month and the 12- or 24-hour clock follow where the person is.
 *   A Dutch browser on the English catalogue formats as en-NL: "12 Dec,
 *   14:05", "1.234,50". When the browser's language is the UI's, the format
 *   locale is the browser's own tag, extensions included.
 */

/** The language the messages are written in, and the fallback for every key. */
export const SOURCE_LOCALE = "en";

/**
 * The pseudo-locale: English with every extracted string accented and
 * bracketed, so text that was never extracted stands out. A tag private to
 * this purpose, which Intl formats as English.
 */
export const PSEUDO_LOCALE = "en-XA";

function canonical(tag: string): Intl.Locale | null {
  try {
    return new Intl.Locale(tag.trim().replace(/_/g, "-"));
  } catch {
    return null;
  }
}

/**
 * The best catalogue for a list of requested tags, most wanted first. For
 * each request in turn: the same tag, then a shorter form of it (pt-BR asks
 * for pt), then another region of its language (pt-BR takes pt-PT before
 * falling through to the next request). English when nothing matches.
 */
export function negotiateLocale(
  requested: readonly string[],
  available: readonly string[],
): string {
  const offered = available
    .map((tag) => ({ tag, locale: canonical(tag) }))
    .filter((entry): entry is { tag: string; locale: Intl.Locale } => entry.locale !== null);
  const byName = new Map(offered.map((entry) => [entry.locale.baseName.toLowerCase(), entry.tag]));
  for (const raw of requested) {
    const wanted = canonical(raw);
    if (!wanted) continue;
    const parts = wanted.baseName.split("-");
    for (let length = parts.length; length > 0; length--) {
      const match = byName.get(parts.slice(0, length).join("-").toLowerCase());
      if (match) return match;
    }
    const sibling = offered.find((entry) => entry.locale.language === wanted.language);
    if (sibling) return sibling.tag;
  }
  return SOURCE_LOCALE;
}

/** The region a tag names, or the one its language most likely means. */
function regionOf(locale: Intl.Locale): string | undefined {
  if (locale.region) return locale.region;
  try {
    return locale.maximize().region;
  } catch {
    return undefined;
  }
}

/** Whether Intl has data for this language in this region, not only the language. */
function knowsRegion(tag: string, region: string): boolean {
  try {
    const resolved = new Intl.DateTimeFormat(tag).resolvedOptions().locale;
    return new Intl.Locale(resolved).region === region;
  } catch {
    return false;
  }
}

/**
 * The locale to format in: the UI's language in the browser's region (see the
 * file comment). Falls back to the UI language alone when Intl has no data
 * for that pair (en-BR), which formats as the language's default region.
 */
export function formatLocaleFor(uiLocale: string, browserLocale: string | undefined): string {
  const ui = canonical(uiLocale === PSEUDO_LOCALE ? SOURCE_LOCALE : uiLocale);
  if (!ui) return SOURCE_LOCALE;
  const browser = browserLocale ? canonical(browserLocale) : null;
  if (!browser) return ui.baseName;
  if (browser.language === ui.language && (!ui.script || ui.script === browser.script)) {
    return browser.toString();
  }
  const region = regionOf(browser);
  if (!region) return ui.baseName;
  const candidate = `${ui.language}${ui.script ? `-${ui.script}` : ""}-${region}`;
  return knowsRegion(candidate, region) ? candidate : ui.baseName;
}

/** The marks a number is written with: "." and "," in en-US, "," and "." in nl-NL. */
export interface NumberMarks {
  decimal: string;
  group: string;
}

/** The decimal and group marks `plain` writes; a point and a comma where it writes none. */
export function numberMarks(plain: Intl.NumberFormat): NumberMarks {
  // Seven digits: some locales (es, pl) group only from five.
  const parts = plain.formatToParts(1_234_567.5);
  return {
    decimal: parts.find((part) => part.type === "decimal")?.value ?? ".",
    group: parts.find((part) => part.type === "group")?.value ?? ",",
  };
}

/**
 * A number formatted by `format` (money, in practice) but written with the
 * decimal and group marks `plain` writes. CLDR gives English in some regions
 * (en-NL, en-DE, en-BE) a decimal comma for numbers but a point for money,
 * which would set "$1,234.50" beside "2,9M" tokens on one page. Where the two
 * agree, as almost everywhere, nothing changes.
 */
export function withNumberMarks(format: Intl.NumberFormat, plain: Intl.NumberFormat, value: number): string {
  const { decimal, group } = numberMarks(plain);
  return format
    .formatToParts(value)
    .map((part) => (part.type === "decimal" ? decimal : part.type === "group" ? group : part.value))
    .join("");
}
