#!/usr/bin/env node
// Checks the message catalogues in src/i18n/messages (npm run i18n:check).
//
// en.json, the source: every entry has a message that parses, keys are
// sorted, no message starts or ends with whitespace or opens an ICU quote by
// accident ('{ ), and every key is used in src. A server.* key is the
// server's: Go defines it (internal/i18n), `make messages` copies it here and
// TestServerMessages in cmd/delta-agent checks the copy, so it is not looked
// for in src.
//
// Every translation: no key English lacks, every message parses and asks for
// the same arguments and tags as its English, and src/i18n/index.tsx loads
// Astryx's catalogue for the language when Astryx ships one. Missing keys are
// reported as coverage, not errors: English fills them in.
//
// Every glossary translation (src/i18n/glossary/<locale>.md): a catalogue for
// its locale exists (the glossary loads with it), every heading names the
// docs/glossary.md id it translates, and every link names a term there.
// Missing terms are coverage: English fills them in.
//
// Node strips the types from the .ts module it imports (Node 22.18+).

import { readdirSync, readFileSync } from "node:fs";
import { join, relative } from "node:path";
import { fileURLToPath } from "node:url";
import { IntlMessageFormat } from "intl-messageformat";
import { messageOf, messageSignature, pseudoMessage } from "../src/i18n/catalogue.ts";
import { glossaryProblems, parseGlossary } from "../src/lib/glossaryParse.ts";

const root = fileURLToPath(new URL("..", import.meta.url));
const messagesDir = join(root, "src/i18n/messages");
const glossaryDir = join(root, "src/i18n/glossary");
const englishGlossary = join(root, "../docs/glossary.md");
const srcDir = join(root, "src");
const astryxLocalesDir = join(root, "node_modules/@astryxdesign/core/locales");

const errors = [];
const fail = (file, message) => errors.push(`${file}: ${message}`);

function readCatalogue(file) {
  const path = join(messagesDir, file);
  let data;
  try {
    data = JSON.parse(readFileSync(path, "utf8"));
  } catch (error) {
    fail(file, `not valid JSON: ${error.message}`);
    return null;
  }
  if (!data || typeof data !== "object" || Array.isArray(data)) {
    fail(file, "must hold one object of key → entry");
    return null;
  }
  return data;
}

function parses(file, key, message) {
  try {
    messageSignature(message);
    return true;
  } catch (error) {
    fail(file, `${key} does not parse: ${error.message}`);
    return false;
  }
}

function sourceFiles(dir) {
  const files = [];
  for (const entry of readdirSync(dir, { withFileTypes: true })) {
    const path = join(dir, entry.name);
    if (entry.isDirectory()) files.push(...sourceFiles(path));
    else if (/\.(ts|tsx)$/.test(entry.name)) files.push(path);
  }
  return files;
}

// ── The source catalogue ─────────────────────────────────────────────────

const en = readCatalogue("en.json");
if (!en) {
  console.error(errors.join("\n"));
  process.exit(1);
}
const keys = Object.keys(en);
const english = new Map();

const sorted = [...keys].sort();
const firstUnsorted = keys.findIndex((key, index) => key !== sorted[index]);
if (firstUnsorted >= 0) fail("en.json", `keys must be sorted; ${keys[firstUnsorted]} is out of place`);

for (const key of keys) {
  const entry = en[key];
  const message = messageOf(entry);
  if (typeof entry !== "object" || message === undefined) {
    fail("en.json", `${key} needs { "defaultMessage": "…" } (and a "description" where a translator needs context)`);
    continue;
  }
  if (message !== message.trim()) fail("en.json", `${key} starts or ends with whitespace`);
  if (/'[{}<#|]/.test(message)) {
    fail("en.json", `${key} has an apostrophe before { } < # or |, which ICU reads as the start of quoted text; write ’ or ''`);
  }
  if (!parses("en.json", key, message)) continue;
  try {
    new IntlMessageFormat(pseudoMessage(message), "en");
  } catch (error) {
    fail("en.json", `${key} breaks in the pseudo-locale: ${error.message}`);
  }
  english.set(key, message);
}

const code = sourceFiles(srcDir)
  .filter((path) => !path.startsWith(messagesDir))
  .map((path) => readFileSync(path, "utf8"))
  .join("\n");
for (const key of keys) {
  if (key.startsWith("server.")) continue;
  if (!code.includes(`"${key}"`)) {
    fail("en.json", `${key} is not used in src (a key is written out whole, never built from parts)`);
  }
}

// ── Translations ─────────────────────────────────────────────────────────

const runtime = readFileSync(join(srcDir, "i18n/index.tsx"), "utf8");
let astryxLocales = [];
try {
  // English is bundled with Astryx; pseudo is the pseudo-locale's.
  astryxLocales = readdirSync(astryxLocalesDir)
    .filter((file) => file.endsWith(".json"))
    .map((file) => file.replace(/\.json$/, ""))
    .filter((tag) => tag !== "en" && tag !== "pseudo");
} catch {
  // node_modules missing: the Astryx check is skipped.
}

const coverage = [];
for (const file of readdirSync(messagesDir).filter((name) => name.endsWith(".json") && name !== "en.json")) {
  const locale = file.replace(/\.json$/, "");
  try {
    new Intl.Locale(locale);
  } catch {
    fail(file, `${locale} is not a BCP 47 language tag (nl, pt-BR, zh-Hant)`);
    continue;
  }
  const catalogue = readCatalogue(file);
  if (!catalogue) continue;
  let translated = 0;
  for (const [key, entry] of Object.entries(catalogue)) {
    const source = english.get(key);
    if (source === undefined) {
      fail(file, `${key} is not in en.json; remove it`);
      continue;
    }
    const message = messageOf(entry);
    if (message === undefined) {
      fail(file, `${key} has no message`);
      continue;
    }
    if (!parses(file, key, message)) continue;
    const want = messageSignature(source).join(", ");
    const got = messageSignature(message).join(", ");
    if (want !== got) fail(file, `${key} asks for [${got}], English for [${want}]`);
    else translated++;
  }
  coverage.push(`${locale}: ${translated} of ${english.size} messages`);

  const language = new Intl.Locale(locale).language;
  const astryx =
    astryxLocales.find((tag) => tag.toLowerCase() === locale.toLowerCase()) ??
    astryxLocales.find((tag) => new Intl.Locale(tag).language === language);
  if (astryx && !runtime.includes(`locales/${astryx}.generated.js`)) {
    fail(
      file,
      `Astryx ships ${astryx}; add  ${JSON.stringify(locale)}: () => import("@astryxdesign/core/locales/${astryx}.generated.js"),  to ASTRYX_CATALOGUES in ${relative(root, join(srcDir, "i18n/index.tsx"))}`,
    );
  }
}

// ── Glossary translations ────────────────────────────────────────────────

let glossaryFiles = [];
try {
  glossaryFiles = readdirSync(glossaryDir).filter((name) => name.endsWith(".md"));
} catch {
  // No translated glossary yet.
}
if (glossaryFiles.length) {
  const english = parseGlossary(readFileSync(englishGlossary, "utf8"));
  const terms = english.reduce((sum, group) => sum + group.entries.length, 0);
  const catalogues = new Set(readdirSync(messagesDir).map((name) => name.replace(/\.json$/, "")));
  for (const file of glossaryFiles) {
    const locale = file.replace(/\.md$/, "");
    const label = `glossary/${file}`;
    if (!catalogues.has(locale)) {
      fail(label, `there is no messages/${locale}.json; the glossary loads with the catalogue, so add one (it may hold only {})`);
    }
    const text = readFileSync(join(glossaryDir, file), "utf8");
    for (const problem of glossaryProblems(english, text)) fail(label, problem);
    const translated = parseGlossary(text, true).reduce((sum, group) => sum + group.entries.length, 0);
    coverage.push(`${locale} glossary: ${translated} of ${terms} terms`);
  }
}

if (errors.length) {
  console.error(errors.join("\n"));
  console.error(`i18n:check: ${errors.length} problem${errors.length === 1 ? "" : "s"}`);
  process.exit(1);
}
for (const line of coverage) console.log(line);
console.log(`i18n:check: ok (${english.size} messages)`);
