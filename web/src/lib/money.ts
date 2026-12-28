import type { NumberMarks } from "../i18n/locale";

/*
 * USD limit fields. They read and write the decimal mark of the format
 * locale's plain numbers, the marks costs are shown in (withNumberMarks), and
 * take a decimal point in every locale. Callers pass `localNumberMarks()` from
 * lib/format.ts; the marks are a parameter so `scripts/money.test.mjs` can
 * load this file in Node as it is.
 */

/** "18.25" or "18,25" for 1825 cents, without group marks; "" for no limit. */
export function centsText(cents: number | null, marks: NumberMarks): string {
  if (cents === null) return "";
  const remainder = cents % 100;
  return `${(cents - remainder) / 100}${marks.decimal}${String(remainder).padStart(2, "0")}`;
}

function escapeRegExp(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
}

/** What a person may type for the locale's group mark: any space for a space, ' or ’ for either. */
function groupMarkInputs(group: string): string[] {
  if (/^\s$/.test(group)) return [" ", " ", " ", " "];
  if (group === "'" || group === "’") return ["'", "’"];
  return [group];
}

/**
 * An amount: whole dollars, plain (1234) or grouped (1.234, 1,234 or
 * 12,34,567), then optionally a decimal mark and one or two digits. A grouped
 * number starts with a non-zero digit and ends in a group of three, so a
 * group mark is never taken where a decimal mark could be meant: en-US
 * refuses "18,25" rather than read it as 1825 dollars. Where the group mark
 * is a point (nl), a grouped amount takes only the locale's decimal mark:
 * "1.234,5", never "1.234.5" (parseCents).
 */
function amountPattern(marks: NumberMarks): RegExp {
  const group = `(?:${groupMarkInputs(marks.group).map(escapeRegExp).join("|")})`;
  const decimal = [...new Set([marks.decimal, "."])].map(escapeRegExp).join("|");
  return new RegExp(`^([1-9]\\d{0,2}(?:${group}\\d{2,3})*${group}\\d{3}|\\d+)(?:(${decimal})(\\d{1,2}))?$`);
}

/**
 * Parses a USD amount typed into a limit field: null for a blank field (no
 * limit), undefined for text that is not a non-negative amount with up to two
 * decimals. Takes the locale's decimal mark or a point, and the locale's
 * group marks between whole dollars: "1.234,50" and "1234.50" in nl-NL.
 */
export function parseCents(text: string, marks: NumberMarks): number | null | undefined {
  const trimmed = text.trim();
  if (trimmed === "") return null;
  const match = amountPattern(marks).exec(trimmed);
  if (!match) return undefined;
  const [, whole, decimal, fraction = ""] = match;
  if (decimal === "." && whole.includes(".")) return undefined;
  const cents = Number(whole.replace(/\D/g, "")) * 100 + Number(fraction.padEnd(2, "0"));
  return Number.isSafeInteger(cents) ? cents : undefined;
}

/** Share of a limit spent, rounded down: 82 for $41.20 of $50.00. */
export function spentPercent(spentUsd: number, limitCents: number): number {
  if (limitCents <= 0) return 100;
  // The epsilon keeps float noise from rounding an exact share down.
  return Math.floor((spentUsd * 100 * 100) / limitCents + 1e-9);
}
