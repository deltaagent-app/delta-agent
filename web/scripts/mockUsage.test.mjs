// Unit tests for lib/mockUsage.ts: the mock judges a plan by the windows the
// server would for a model (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import { mockWindowsForModel } from "../src/lib/mockUsage.ts";

const windows = (...keys) => keys.map((key) => ({ key, label: key, percent: 0 }));
const keys = (provider, model) => mockWindowsForModel(provider, model).map((window) => window.key).join(" ");

test("a Claude line's weekly limit counts for that line, and in doubt", () => {
  const claude = { kind: "claude", windows: windows("session", "weekly", "weekly-opus", "weekly-nova") };
  const all = "session weekly weekly-opus weekly-nova";
  for (const model of ["claude-opus-5-6", "opus", "claude-opus,newest", "opusplan", "", undefined, "claude-nova-6", "my-model"]) {
    assert.equal(keys(claude, model), all, model);
  }
  for (const model of ["claude-sonnet-5-6", "sonnet", "claude-haiku-5-5", "claude-agent/claude-sonnet-5-6"]) {
    assert.equal(keys(claude, model), "session weekly weekly-nova", model);
  }
});

test("Antigravity's models draw on their own group", () => {
  const agy = { kind: "agy", default_model: "gemini-helium", windows: windows("gemini-weekly", "3p-weekly") };
  assert.equal(keys(agy, "gemini-helium"), "gemini-weekly");
  assert.equal(keys(agy, ""), "gemini-weekly");
  assert.equal(keys(agy, "claude-opus-5-6"), "3p-weekly");
  assert.equal(keys(agy, "my-model"), "gemini-weekly 3p-weekly");
});

test("the other plans share one allowance", () => {
  assert.equal(keys({ kind: "codex", windows: windows("session", "weekly") }, "gpt-6-sol"), "session weekly");
});
