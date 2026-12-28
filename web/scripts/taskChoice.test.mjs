// Unit tests for what a task says about the model Delta Agent chose
// (lib/taskChoice.ts and its message), and for the mock's own choice
// (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import { IntlMessageFormat } from "intl-messageformat";
import { choiceRoom, choiceWindow } from "../src/lib/taskChoice.ts";
import { planBlock, planKey } from "../src/lib/modelPreferences.ts";
import { mockTaskChoice } from "../src/lib/mockTaskChoice.ts";
import { mockWindowsForModel } from "../src/lib/mockUsage.ts";

const messages = JSON.parse(readFileSync(new URL("../src/i18n/messages/en.json", import.meta.url), "utf8"));
const say = (key, params) => new IntlMessageFormat(messages[key].defaultMessage, "en").format(params);

const weekly = { key: "weekly", label: "Weekly", percent_left: 62 };
const choice = (over) => ({ difficulty: "hard", headroom: "room", limit: weekly, open_tasks: 0, ...over });

// The sentence as ChoiceRow builds it.
const sentence = (c) =>
  say("taskDetail.choice.sentence", {
    chosen: say("taskDetail.choice.model", { model: "Opus 5.6", hasEffort: "yes", effort: "high" }),
    difficulty: c.difficulty,
    room: choiceRoom(c),
    percent: c.limit ? `${c.limit.percent_left}%` : "",
    limit: c.limit ? say("taskDetail.choice.limit", { window: choiceWindow(c.limit), label: c.limit.label }) : "",
    count: c.open_tasks,
  });

test("the sentence says what was chosen, for which work and on what", () => {
  const opus = { key: "weekly-opus", label: "Weekly · Opus", percent_left: 30 };
  for (const [over, want] of [
    [{}, "hard task, 62% of the weekly limit left"],
    [{ headroom: "tight", difficulty: "very_hard" }, "very hard task, 62% of the weekly limit left"],
    [{ limit: opus, difficulty: "small" }, "small task, 30% of the limit “Weekly · Opus” left"],
    [{ headroom: "crowded", open_tasks: 1 }, "hard task, 62% of the weekly limit left, with 1 open task on the subscription"],
    [{ headroom: "unknown", limit: undefined }, "hard task, plan usage was not known"],
    [{ headroom: "room", limit: undefined }, "hard task, plan usage was not known"],
    [{ headroom: "api_key", limit: undefined, difficulty: "normal" }, "normal task, billed by API key"],
    [{ headroom: "extra_usage" }, "hard task, plan used up, runs on extra usage"],
    [{ headroom: "full" }, "hard task, plan used up, waits for its reset"],
  ]) {
    assert.equal(sentence(choice(over)), `Opus 5.6, high: ${want}`);
  }
});

const plan = (kind, account, percent) => ({
  kind, account, label: kind, status: "ok", windows: [{ key: "weekly", label: "Weekly", percent, resets_at: `2026-03-0${account ? 2 : 3}T00:00:00Z` }],
});
const menus = {
  claude: { models: [{ id: "claude-opus-5-6", label: "Opus 5.6" }, { id: "claude-opus-5-5", label: "Opus 5.5" }, { id: "claude-haiku-5-5", label: "Haiku 5.5" }] },
  codex: { models: [{ id: "gpt-6-sol", label: "GPT-6-Sol" }] },
};
const mock = (providers, preferences = {}, input = {}) =>
  mockTaskChoice(
    {
      nowIso: () => "2026-03-01T00:00:00Z",
      fail: (status, code) => ({ status, body: { error: { code } } }),
      menu: (kind) => menus[kind],
      limits: () => ({ providers }),
      windows: mockWindowsForModel,
      planKey, planBlock,
      modelKey: (id) => id,
      preferences: () => ({ blocks: [], plans: [], families: [], ...preferences }),
    },
    { choose: { difficulty: "hard", reason: "locks" }, ...input },
    "prj_a",
  );

test("the mock chooses as the server does", () => {
  const both = [plan("claude", "default", 40), plan("codex", undefined, 10)];
  assert.equal(mock(both).choice.agent_model, "gpt-6-sol", "the most room");
  assert.equal(mock(both, { families: ["claude-opus"] }).choice.agent_model, "claude-opus-5-6", "the person's order");
  const nearly = [plan("claude", "default", 85), plan("codex", undefined, 10)];
  assert.equal(mock(nearly, { families: ["claude-opus"] }).choice.agent_model, "gpt-6-sol", "not close to its limit");
  const block = { kind: "model", scope: "everywhere", scope_id: "", model: "claude-opus-5-6" };
  assert.equal(mock([both[0]], { blocks: [block] }).choice.agent_model, "claude-opus-5-5");
  const { choice: named } = mock(both, {}, { choose: { difficulty: "small", reason: "x", named: { model: "claude-opus", effort: "low" } } });
  assert.deepEqual([named.agent_model, named.agent_effort, named.named], ["claude-opus-5-6", "low", ["model", "effort"]]);
});

test("the mock refuses with the first reset, a block or a bad request", () => {
  const { refused } = mock([plan("codex", undefined, 100), plan("claude", "default", 100)]);
  assert.equal(refused.body.error.code, "no_headroom");
  assert.equal(refused.body.error.details.resets_at, "2026-03-02T00:00:00Z");
  assert.deepEqual(refused.body.error.details.subscriptions.map((s) => s.subscription.kind), ["claude", "codex"]);
  const blocks = [{ kind: "family", scope: "everywhere", scope_id: "", family: "claude-opus" }];
  const code = (result) => result.refused.body.error.code;
  assert.equal(code(mock([plan("claude", "default", 1)], { blocks }, { choose: { difficulty: "hard", reason: "x", named: { model: "claude-opus" } } })), "blocked_by_preferences");
  assert.equal(code(mock([plan("claude", "default", 1)], { blocks })), "no_suitable_model");
  assert.equal(code(mock([], {}, { agent_kind: "claude" })), "invalid_input");
  assert.equal(code(mock([], {}, { choose: { difficulty: "epic", reason: "x" } })), "invalid_input");
});
