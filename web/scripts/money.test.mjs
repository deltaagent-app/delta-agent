// Unit tests for the USD limit fields (lib/money.ts), in the marks each
// format locale writes plain numbers with (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import { centsText, parseCents } from "../src/lib/money.ts";
import { formatLocaleFor, numberMarks } from "../src/i18n/locale.ts";

const marksOf = (locale) => numberMarks(new Intl.NumberFormat(locale));
const nl = marksOf("nl-NL");
const enNL = marksOf(formatLocaleFor("en", "nl-NL")); // a Dutch browser on the English catalogue
const us = marksOf("en-US");

test("numberMarks reads the marks of plain numbers", () => {
  assert.deepEqual(nl, { decimal: ",", group: "." });
  assert.deepEqual(enNL, { decimal: ",", group: "." });
  assert.deepEqual(us, { decimal: ".", group: "," });
});

test("parseCents takes the locale's decimal comma and a point", () => {
  for (const marks of [nl, enNL]) {
    assert.equal(parseCents("18,25", marks), 1825);
    assert.equal(parseCents("18.25", marks), 1825);
    assert.equal(parseCents("18,5", marks), 1850);
    assert.equal(parseCents(" 18 ", marks), 1800);
    assert.equal(parseCents("0,05", marks), 5);
    assert.equal(parseCents("1.234,50", marks), 123450);
    assert.equal(parseCents("1.234", marks), 123400); // a group mark: three decimals are never valid
    assert.equal(parseCents("12.345.678", marks), 1234567800);
    assert.equal(parseCents("", marks), null);
    assert.equal(parseCents("   ", marks), null);
  }
});

test("parseCents in en-US behaves as before, and reads its group mark", () => {
  assert.equal(parseCents("18.25", us), 1825);
  assert.equal(parseCents("18.5", us), 1850);
  assert.equal(parseCents("18", us), 1800);
  assert.equal(parseCents("0", us), 0);
  assert.equal(parseCents("", us), null);
  assert.equal(parseCents("18,25", us), undefined); // never 1825 dollars
  assert.equal(parseCents("1,234.50", us), 123450);
  assert.equal(parseCents("1,234", us), 123400);
});

test("parseCents refuses what is not an amount", () => {
  for (const marks of [nl, us]) {
    for (const text of ["-1", "1.234.5", "18,255,", ".5", "5.", "1e3", "$5", "abc", "0.125", "1,2,3", "1.23.45"]) {
      assert.equal(parseCents(text, marks), undefined, `${text} in ${marks.decimal}`);
    }
  }
  assert.equal(parseCents("1,234", nl), undefined); // en's grouping is not nl's
  assert.equal(parseCents("18.255", us), undefined); // three decimals
  assert.equal(parseCents("18.255", nl), 1825500); // a group mark in nl, like "1.234"
  assert.equal(parseCents("1.234.50", nl), undefined); // a point as group and decimal mark at once
  assert.equal(parseCents("99999999999999999999", us), undefined); // past a safe integer
});

test("parseCents takes a typed space or apostrophe for a typographic group mark", () => {
  const fr = marksOf("fr-FR"); // U+202F narrow no-break space
  assert.equal(parseCents("1 234,50", fr), 123450);
  assert.equal(parseCents("1 234,50", fr), 123450);
  assert.equal(parseCents("1234.50", fr), 123450);
  const ch = marksOf("de-CH"); // ' or U+2019, by ICU version
  assert.equal(parseCents("1'234.50", ch), 123450);
  assert.equal(parseCents("1’234.50", ch), 123450);
  const india = marksOf("en-IN");
  assert.equal(parseCents("1,23,456.50", india), 12345650);
});

test("centsText writes the locale's decimal mark and round-trips", () => {
  assert.equal(centsText(1825, nl), "18,25");
  assert.equal(centsText(1825, us), "18.25");
  assert.equal(centsText(5, nl), "0,05");
  assert.equal(centsText(123450, nl), "1234,50");
  assert.equal(centsText(null, nl), "");
  for (const marks of [nl, enNL, us, marksOf("fr-FR"), marksOf("de-CH")]) {
    for (const cents of [0, 5, 1825, 123450, 1234567800]) {
      assert.equal(parseCents(centsText(cents, marks), marks), cents);
    }
  }
});
