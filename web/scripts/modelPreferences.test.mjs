// Unit tests for lib/modelPreferences.ts, what Settings › Subscriptions and
// models shows and saves (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const {
  blockState, EVERYWHERE, freshReading, modelBlock, modelsOf, moved, orderIn, parseScopeKey, planBlock, planKey, scopeKey, settingsIn, toggled,
} = await import("../src/lib/modelPreferences.ts");

const claude = { kind: "claude", account: "default" };
const chatgpt = { kind: "codex", account: "" };
const atlas = { scope: "project", scope_id: "prj_a" };
const helper = { scope: "agent", scope_id: "tag_a" };
const settings = (scope, more) => ({
  ...scope, plans: null, families: null, blocked_plans: [], blocked_families: [], blocked_models: [], revision: 1, ...more,
});
const view = {
  subscriptions: [],
  settings: [
    settings(EVERYWHERE, { plans: [chatgpt, claude], blocked_families: ["claude-haiku"], blocked_plans: [chatgpt] }),
    settings(atlas, { plans: [], families: ["gpt-sol"], blocked_families: ["claude-opus"] }),
  ],
};

test("a scope keeps its name", () => {
  for (const scope of [EVERYWHERE, atlas, helper]) assert.deepEqual(parseScopeKey(scopeKey(scope)), scope);
  assert.deepEqual(parseScopeKey("nonsense"), EVERYWHERE);
});

test("Claude's own account is one subscription, with an id or without", () => {
  assert.equal(planKey({ kind: "claude" }), planKey(claude));
  assert.notEqual(planKey({ kind: "opencode", account: "" }), planKey({ kind: "opencode", account: "mistral" }));
});

test("an order is a scope's own or the wider one", () => {
  assert.deepEqual(orderIn(view, EVERYWHERE, "plans"), { own: true, order: [chatgpt, claude] });
  assert.deepEqual(orderIn(view, EVERYWHERE, "families"), { own: true, order: [] });
  assert.deepEqual(orderIn(view, atlas, "plans"), { own: true, order: [] }, "an empty order is one");
  assert.deepEqual(orderIn(view, helper, "plans"), { own: false, order: [chatgpt, claude] });
  assert.equal(settingsIn(view, helper).revision, 0);
});

test("a block for all work shows in every scope", () => {
  assert.deepEqual(blockState(view, atlas, "blocked_families", "claude-haiku"), { here: false, wider: true });
  assert.deepEqual(blockState(view, atlas, "blocked_families", "claude-opus"), { here: true, wider: false });
  assert.deepEqual(blockState(view, EVERYWHERE, "blocked_families", "claude-opus"), { here: false, wider: false });
  assert.deepEqual(blockState(view, helper, "blocked_plans", planKey(chatgpt)), { here: false, wider: true });
  const blocks = [{ ...EVERYWHERE, kind: "family", family: "claude-haiku" }, { ...atlas, kind: "subscription", subscription: claude }];
  assert.equal(planBlock(blocks, { kind: "claude" })?.scope, "project");
  assert.equal(planBlock(blocks, chatgpt), undefined);
});

test("moving and switching keep the rest", () => {
  assert.deepEqual(moved(["a", "b", "c"], 2, -1), ["a", "c", "b"]);
  assert.deepEqual(moved(["a", "b"], 0, -1), ["a", "b"]);
  assert.deepEqual(moved(["a", "b"], 1, 1), ["a", "b"]);
  assert.deepEqual(toggled([claude], chatgpt, true, planKey), [claude, chatgpt]);
  assert.deepEqual(toggled([claude, chatgpt], { kind: "claude", account: "" }, false, planKey), [chatgpt]);
});

test("one family over every platform, its newest version first", () => {
  const { families, others } = modelsOf([
    {
      kind: "claude", efforts: [],
      models: [
        { id: "claude-opus-5-9", label: "Opus 5.9", family: "claude-opus", version: "5.9", key: "claude-opus-5-9" },
        { id: "claude-opus-5-10", label: "Opus 5.10", family: "claude-opus", version: "5.10", key: "claude-opus-5-10" },
      ],
      families: [{ choice: "claude-opus,newest", label: "Opus", model: "claude-opus-5-10", version: "5.10" }],
    },
    {
      kind: "opencode", efforts: [],
      models: [
        { id: "claude-agent/opus", label: "Opus", family: "claude-opus", version: "5.10", key: "" },
        { id: "zen/claude-opus-5-9", family: "claude-opus", version: "5.9", key: "claude-opus-5-9" },
        { id: "opencode/big-pickle", key: "big-pickle" },
      ],
      families: [],
    },
  ]);
  assert.equal(families.length, 1);
  assert.equal(families[0].label, "Opus");
  assert.deepEqual(families[0].platforms, ["claude", "opencode"]);
  assert.deepEqual(families[0].versions.map((version) => version.version), ["5.10", "5.9"]);
  assert.deepEqual(others.map((model) => model.key), ["big-pickle"]);
});

test("a stored model that no list marks is matched with the blocks by its name", () => {
  const family = { ...EVERYWHERE, kind: "family", family: "claude-opus" };
  const model = { ...atlas, kind: "model", model: "gpt-6-sol" };
  const plan = { ...EVERYWHERE, kind: "subscription", subscription: claude };
  const blocks = [plan, family, model];
  for (const choice of ["claude-opus,newest", "claude-opus-5-1", "claude-opus-5-1-20260101", "claude-opus-5-1[1m]", "zen/claude-opus-5-1"]) {
    assert.equal(modelBlock(blocks, choice), family, choice);
  }
  assert.equal(modelBlock(blocks, "openai/gpt-6-sol"), model);
  assert.equal(modelBlock([{ ...family, family: "gpt-sol" }], "gpt-6.1-sol")?.family, "gpt-sol");
  for (const choice of ["claude-sonnet-5-6", "claude-sonnet,newest", "gpt-6.1-sol", ""]) assert.equal(modelBlock(blocks, choice), undefined, choice);
  assert.equal(modelBlock(undefined, "claude-opus-5-1"), undefined);
});

test("an old or unread figure is not fresh", () => {
  const now = Date.parse("2026-01-01T12:00:00Z");
  assert.equal(freshReading("2026-01-01T11:55:00Z", "2026-01-01T13:00:00Z", now), true);
  assert.equal(freshReading("2026-01-01T11:55:00Z", undefined, now), true);
  assert.equal(freshReading("2026-01-01T11:50:00Z", undefined, now), false);
  assert.equal(freshReading("2026-01-01T11:59:00Z", "2026-01-01T11:59:30Z", now), false);
  assert.equal(freshReading(undefined, undefined, now), false);
  // A used-up window stays used up until it resets.
  assert.equal(freshReading("2026-01-01T09:00:00Z", "2026-01-01T13:00:00Z", now), false);
  assert.equal(freshReading("2026-01-01T09:00:00Z", "2026-01-01T13:00:00Z", now, true), true);
  assert.equal(freshReading("2026-01-01T09:00:00Z", "2026-01-01T11:00:00Z", now, true), false);
  assert.equal(freshReading("2026-01-01T09:00:00Z", undefined, now, true), false);
});
