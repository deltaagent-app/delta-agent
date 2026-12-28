// Unit tests for the i18n modules that run outside Vite (npm test). Node's
// own runner and its type stripping: no test framework to install.

import test from "node:test";
import assert from "node:assert/strict";
import { IntlMessageFormat } from "intl-messageformat";
import { formatLocaleFor, negotiateLocale, PSEUDO_LOCALE, SOURCE_LOCALE, withNumberMarks } from "../src/i18n/locale.ts";
import { messageOf, messageSignature, pseudoMessage } from "../src/i18n/catalogue.ts";
import { readFileSync } from "node:fs";
import { glossaryProblems, mergeGlossary, parseGlossary, parseHeading } from "../src/lib/glossaryParse.ts";

test("negotiateLocale prefers the exact tag, then a shorter one, then another region", () => {
  const available = ["en", "nl", "pt-PT", "zh-Hant"];
  assert.equal(negotiateLocale(["nl-BE", "en"], available), "nl");
  assert.equal(negotiateLocale(["pt-BR"], available), "pt-PT");
  assert.equal(negotiateLocale(["zh-Hant-TW"], available), "zh-Hant");
  assert.equal(negotiateLocale(["fr-FR", "nl"], available), "nl");
  assert.equal(negotiateLocale(["NL_nl"], available), "nl");
});

test("negotiateLocale falls back to English", () => {
  assert.equal(negotiateLocale([], ["en", "nl"]), SOURCE_LOCALE);
  assert.equal(negotiateLocale(["fr", "not a tag"], ["en", "nl"]), SOURCE_LOCALE);
  assert.equal(negotiateLocale(["en-US"], ["en"]), "en");
});

test("formatLocaleFor keeps the browser's own tag when it speaks the UI's language", () => {
  assert.equal(formatLocaleFor("en", "en-GB"), "en-GB");
  assert.equal(formatLocaleFor("en", "en-US-u-hc-h23"), "en-US-u-hc-h23");
  assert.equal(formatLocaleFor("nl", "nl-BE"), "nl-BE");
});

test("formatLocaleFor puts the UI's language in the browser's region", () => {
  assert.equal(formatLocaleFor("en", "nl-NL"), "en-NL");
  assert.equal(formatLocaleFor("en", "de"), "en-DE"); // de maximizes to de-Latn-DE
  assert.equal(formatLocaleFor(PSEUDO_LOCALE, "nl-NL"), "en-NL");
});

test("formatLocaleFor falls back to the UI language where Intl lacks the pair", () => {
  assert.equal(formatLocaleFor("en", "pt-BR"), "en"); // CLDR has no en-BR
  assert.equal(formatLocaleFor("en", undefined), "en");
  assert.equal(formatLocaleFor("en", "not a tag"), "en");
});

test("the format locale changes separators and order, not words", () => {
  const date = new Date(Date.UTC(2026, 11, 12, 14, 5));
  const format = (locale) =>
    new Intl.DateTimeFormat(locale, { month: "short", day: "numeric", hour: "2-digit", minute: "2-digit", timeZone: "UTC" }).format(date);
  assert.equal(format(formatLocaleFor("en", "nl-NL")), "12 Dec, 14:05");
  assert.equal(new Intl.NumberFormat(formatLocaleFor("en", "nl-NL")).format(1234.5), "1.234,5");
});

test("withNumberMarks writes money in the marks of plain numbers", () => {
  const money = (locale, digits = 2) =>
    new Intl.NumberFormat(locale, {
      style: "currency",
      currency: "USD",
      currencyDisplay: "narrowSymbol",
      minimumFractionDigits: digits,
      maximumFractionDigits: digits,
    });
  const check = (locale, value, digits) => withNumberMarks(money(locale, digits), new Intl.NumberFormat(locale), value);
  assert.equal(money("en-NL").format(1234.5), "$1,234.50"); // CLDR's own mix, the reason for the helper
  assert.equal(check("en-NL", 1234.5), "$1.234,50");
  assert.equal(check("en-US", 1234.5), "$1,234.50");
  assert.equal(check("es", 12345.5), "12.345,50\u00a0$"); // es groups only from five digits
  assert.equal(check("es", 1234.5), "1234,50\u00a0$");
  assert.equal(check("de", 0.0042, 4), "0,0042\u00a0$");
});

test("messageOf reads both catalogue shapes", () => {
  assert.equal(messageOf({ defaultMessage: "Retry", description: "A button." }), "Retry");
  assert.equal(messageOf("Opnieuw"), "Opnieuw");
  assert.equal(messageOf(undefined), undefined);
  assert.equal(messageOf({ description: "no message" }), undefined);
});

test("messageSignature lists arguments and tags, nested ones included", () => {
  assert.deepEqual(
    messageSignature("{count, plural, one {# run by {name}} other {# runs}} <b>{cost}</b> on {when, date, short}"),
    ["<b>", "cost", "count", "name", "when"],
  );
  assert.deepEqual(messageSignature("Plain text, it's fine"), []);
  assert.throws(() => messageSignature("Broken {name"));
});

test("pseudoMessage accents text and keeps arguments, plurals and tags working", () => {
  const ast = pseudoMessage("{count, plural, one {# project} other {# projects}} for <link>billing</link> {name}");
  const out = new IntlMessageFormat(ast, "en").format({
    count: 2,
    name: "Platform",
    link: (chunks) => `[${chunks.join("")}]`,
  });
  assert.equal(out, "⟦2 þřóĵéçţš ƒóř [ƀíłłíñĝ] Platform⟧");
});

// ── Glossary ─────────────────────────────────────────────────────────────


const ENGLISH_GLOSSARY = `# Glossary

Intro text.

## Pages

### Task page

One [task](#task), with its [review](#review).

## Work

### Task

A unit of work. See [review](#review).

### Review

A settled turn.
`;

test("parseGlossary takes ids from GitLab anchors, groups included", () => {
  const groups = parseGlossary(ENGLISH_GLOSSARY);
  assert.deepEqual(
    groups.map((group) => [group.id, group.title, group.entries.map((entry) => entry.id)]),
    [
      ["pages", "Pages", ["task-page"]],
      ["work", "Work", ["task", "review"]],
    ],
  );
  const page = groups[0].entries[0];
  assert.deepEqual(page.related, ["task", "review"]);
  assert.equal(page.groupId, "pages");
  assert.equal(page.translated, false);
});

test("parseHeading reads {#id} and name", () => {
  assert.deepEqual(parseHeading("Taakpagina {#task-page name=\"taak\"}"), {
    title: "Taakpagina",
    id: "task-page",
    name: "taak",
  });
  assert.deepEqual(parseHeading("Taak {#task}"), { title: "Taak", id: "task", name: undefined });
  assert.deepEqual(parseHeading("Plain heading"), { title: "Plain heading" });
});

test("mergeGlossary keeps the English order and fills what a translation lacks", () => {
  const translation = `## Werk {#work}

### Taak {#task name="taken"}

Een eenheid werk. Zie [beoordeling](#review).

### Extra {#not-in-english}

Dropped.
`;
  const merged = mergeGlossary(parseGlossary(ENGLISH_GLOSSARY), parseGlossary(translation, true));
  assert.deepEqual(
    merged.map((group) => [group.title, group.entries.map((entry) => [entry.id, entry.term, entry.translated])]),
    [
      ["Pages", [["task-page", "Task page", false]]],
      [
        "Werk",
        [
          ["task", "Taak", true],
          ["review", "Review", false],
        ],
      ],
    ],
  );
  const task = merged[1].entries[0];
  assert.equal(task.name, "taken");
  assert.equal(task.group, "Werk");
  assert.deepEqual(task.related, ["review"]);
  assert.equal(merged[1].entries[1].group, "Werk");
});

test("glossaryProblems names headings without an English id and broken links", () => {
  const english = parseGlossary(ENGLISH_GLOSSARY);
  const problems = glossaryProblems(
    english,
    `## Werk {#work}

### Taak

### Beoordeling {#reviews}

Zie [taak](#task) en [iets](#nothing).

### Taak {#task}

## Pagina’s {#paginas}
`,
  );
  assert.deepEqual(problems, [
    'line 3: "### Taak" needs the English id it translates, as {#id}',
    "line 5: #reviews is not a term of docs/glossary.md",
    "line 7: the link to #nothing names no term of docs/glossary.md",
    "line 11: #paginas is not a group of docs/glossary.md",
  ]);
  assert.deepEqual(glossaryProblems(english, "## Werk {#work}\n\n### Taak {#task}\n\n### Taak {#task}\n"), [
    "line 5: #task appears twice",
  ]);
});

test("docs/glossary.md parses with unique ids and no broken links", () => {
  const groups = parseGlossary(readFileSync(new URL("../../docs/glossary.md", import.meta.url), "utf8"));
  const ids = groups.flatMap((group) => group.entries.map((entry) => entry.id));
  assert.equal(new Set(ids).size, ids.length, "two terms share an anchor");
  assert.ok(groups.some((group) => group.id === "pages"), "the Pages group is missing");
  const known = new Set(ids);
  for (const entry of groups.flatMap((group) => group.entries)) {
    for (const id of entry.related) assert.ok(known.has(id), `${entry.term} links to #${id}, which has no entry`);
  }
});

test("UI text names the product Delta Agent, never its old name", () => {
  const messages = JSON.parse(readFileSync(new URL("../src/i18n/messages/en.json", import.meta.url), "utf8"));
  // X-Platform-Trigger-Secret is a header name clients already send.
  const old = Object.entries(messages)
    .filter(([, value]) => /\bPlatform\b/.test((messageOf(value) ?? "").replaceAll("X-Platform-Trigger-Secret", "")))
    .map(([key]) => key);
  assert.deepEqual(old, []);
});
