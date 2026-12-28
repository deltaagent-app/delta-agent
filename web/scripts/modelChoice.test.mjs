// Unit tests for lib/modelChoice.ts: it names a stored model choice as the
// server does (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { parseFamilyChoice } from "../src/lib/modelChoice.ts";

const read = (path) => JSON.parse(readFileSync(new URL(path, import.meta.url), "utf8"));

test("a stored choice has the server's name", () => {
  const chosen = read("../src/i18n/messages/en.json")["agentModelFields.family.chosen"].defaultMessage;
  const labels = Object.entries(read("../../internal/modelcatalog/testdata/labels.json"));
  assert.ok(labels.length > 10);
  for (const [value, label] of labels) {
    const family = parseFamilyChoice(value);
    assert.equal(family ? chosen.replace("{family}", family.label) : value, label, value);
  }
});

test("a family keeps its provider apart", () => {
  assert.deepEqual(parseFamilyChoice("opencode-go/glm-flash,newest"), {
    provider: "opencode-go",
    family: "glm-flash",
    label: "GLM Flash",
  });
  assert.equal(parseFamilyChoice("claude-opus,newest")?.provider, "");
});

test("ids, aliases and broken choices are no family", () => {
  for (const value of [undefined, "", "opus", "claude-opus-5-6[1m]", "claude-opus,latest", ",newest", "/glm,newest", "Opus,newest"]) {
    assert.equal(parseFamilyChoice(value), null, String(value));
  }
});
