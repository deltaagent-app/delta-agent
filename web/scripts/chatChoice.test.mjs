// Unit tests for lib/chatChoice.ts, what an Agent chat runs on, and for the
// demo's version of the server's rules (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { chatModelName, choiceModelName, choicePatch, choiceProblem, effortsOf, onAccount, otherAccounts, roomOn, sameChoice } = await import("../src/lib/chatChoice.ts");
const { runSkipped } = await import("../src/lib/agentSchedules.ts");
const { createChatChoiceMock } = await import("../src/lib/mockChatChoice.ts");
const { createReportsMock } = await import("../src/lib/mockReports.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");

const OPUS = "claude-opus,newest";
const families = [{ choice: OPUS, label: "Opus", version: "5.6" }];
const EFFORTS = ["low", "medium", "high", "xhigh", "max"];
const codex = (more = {}) => ({
  kind: "codex", account: "", label: "ChatGPT", signed_in: true, per_turn: false, full: false, efforts: ["low", "high"],
  families: [{ choice: "gpt-sol,newest", label: "Sol", version: "6.2", efforts: ["low", "high", "max"] }],
  models: [{ id: "gpt-6.2-sol", label: "GPT-6.2 Sol", efforts: ["low", "high", "max"] }, { id: "gpt-6-luna", label: "GPT-6 Luna", efforts: [] }], ...more,
});
const on = (id) => ({ kind: "claude", account: id });
const account = (id, more = {}) => ({ kind: "claude", efforts: EFFORTS, account: id, label: id, signed_in: true, per_turn: false, full: false, families, models: [{ id: "claude-opus-5-6", label: "Opus 5.6" }], ...more });

test("a model id reads as its name", () => {
  assert.equal(chatModelName("claude-opus-5-6"), "Opus 5.6");
  assert.equal(chatModelName("claude-sonnet-5-20260101"), "Sonnet 5");
  assert.equal(chatModelName("claude-haiku-5-5-20260101"), "Haiku 5.5");
  assert.equal(chatModelName("claude-opus-5-6[1m]"), "Opus 5.6");
  assert.equal(chatModelName("something-else"), "something-else");
  assert.equal(chatModelName("gpt-6.2-sol"), "GPT-6.2 Sol");
  assert.equal(chatModelName("gpt-7"), "GPT-7");
  assert.equal(choiceModelName({ kind: "codex", account: "", model: "gpt-sol,newest" }, [account("a"), codex()]), "Sol 6.2");
  assert.equal(choiceModelName({ kind: "claude", account: "a", model: OPUS }, [account("a")]), "Opus 5.6");
  assert.equal(choiceModelName({ kind: "claude", account: "gone", model: OPUS }, [account("a")]), "Opus");
  assert.equal(choiceModelName({ kind: "claude", account: "a" }, [account("a")]), "");
});

test("another account keeps the model it offers and the effort", () => {
  const choice = { kind: "claude", account: "a", model: OPUS, effort: "high" };
  assert.deepEqual(onAccount(account("b"), choice), { kind: "claude", account: "b", model: OPUS, effort: "high" });
  assert.deepEqual(onAccount(account("b", { families: [] }), choice), { kind: "claude", account: "b", effort: "high" });
  assert.deepEqual(onAccount(account("b"), undefined), { kind: "claude", account: "b" });
  const accounts = [account("a"), account("key", { per_turn: true }), account("full", { full: true }), account("out", { signed_in: false }), account("b")];
  assert.deepEqual(otherAccounts({ accounts }, on("a")).map((entry) => entry.account), ["b", "key"]);
  const spent = [account("a"), account("unset", { budget_reached: true }), account("plan")];
  assert.deepEqual(otherAccounts({ accounts: spent }, on("a")).map((entry) => entry.account), ["plan"]);
  assert.deepEqual(otherAccounts(null, on("a")), []);
});

test("Codex is one more choice, with levels of its own", () => {
  const opus = { kind: "claude", account: "a", model: OPUS, effort: "xhigh" };
  assert.deepEqual(onAccount(codex(), opus), { kind: "codex", account: "" }, "neither the model nor the level goes along");
  assert.deepEqual(onAccount(codex(), { ...opus, effort: "high" }), { kind: "codex", account: "", effort: "high" });
  assert.deepEqual(onAccount(account("a"), { kind: "codex", account: "", model: "gpt-6.2-sol", effort: "max" }), { kind: "claude", account: "a", effort: "max" });
  assert.deepEqual(effortsOf(codex(), "gpt-6.2-sol"), ["low", "high", "max"]);
  assert.deepEqual(effortsOf(codex(), "gpt-6-luna"), [], "a model without levels is not given the account's");
  assert.deepEqual(effortsOf(codex(), undefined), ["low", "high"]);
  assert.deepEqual(effortsOf(account("a"), OPUS), EFFORTS);
  const kinds = (accounts, not) => otherAccounts({ accounts }, not).map((entry) => entry.kind);
  assert.deepEqual(kinds([account("a"), codex()], on("a")), ["codex"]);
  assert.deepEqual(kinds([account("a"), codex()], { kind: "codex", account: "" }), ["claude"]);
  assert.deepEqual(kinds([account("a"), codex({ unavailable: "platform" })], on("a")), []);
  assert.equal(sameChoice(undefined, { kind: "codex", account: "" }), false);
  assert.equal(sameChoice({ kind: "codex", account: "" }, { kind: "codex", account: "" }), true);
});

test("an account is full only for the models whose limit is", () => {
  const SONNET = "claude-sonnet,newest";
  const opusFull = account("b", {
    full: true, resets_at: "2026-01-01T14:00:00Z",
    families: [{ ...families[0], full: true, resets_at: "2026-01-01T14:00:00Z" }, { choice: SONNET, label: "Sonnet", version: "5.6", full: false }],
    models: [{ id: "claude-opus-5-6", label: "Opus 5.6", full: true }, { id: "claude-sonnet-5-6", label: "Sonnet 5.6", full: false }],
  });
  const chose = (model) => ({ ...on("a"), ...(model ? { model } : {}) });
  for (const [model, full] of [[undefined, true], [OPUS, true], ["claude-opus-5-6", true], [SONNET, false], ["claude-sonnet-5-6", false], ["claude-gone-1", true]]) {
    assert.equal(roomOn(opusFull, chose(model)).full, full, model);
    assert.equal(otherAccounts({ accounts: [account("a"), opusFull] }, on("a"), chose(model)).length, full ? 0 : 1, model);
  }
  assert.equal(roomOn(opusFull, chose(OPUS)).resets_at, "2026-01-01T14:00:00Z");
});

test("a cleared choice is an empty object, and refusals are told apart", () => {
  assert.deepEqual(choicePatch(undefined), {});
  assert.equal(sameChoice(undefined, { kind: "claude", account: "" }), true);
  assert.equal(sameChoice({ kind: "claude", account: "a" }, { kind: "claude", account: "a", effort: "low" }), false);
  assert.equal(choiceProblem("model_blocked"), "model_blocked");
  assert.equal(choiceProblem("blocked_by_preferences"), "blocked_by_preferences");
  assert.equal(choiceProblem("codex_unavailable"), "codex_unavailable");
  assert.equal(choiceProblem("usage_exhausted"), null);
  assert.equal(choiceProblem(undefined), null);
  assert.equal(runSkipped("claude_account_removed"), true);
});

/** Two people: "one" owns the agents, "two" is only offered the shared one. */
function chat(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  const state = {
    accounts: [
      { id: "default", label: "Default", signed_in: true, per_turn: false, full: false },
      { id: "work", label: "Work", signed_in: true, per_turn: false, full: false },
      { id: "key", label: "Key", signed_in: true, per_turn: true, full: false },
    ],
    models: ["claude-opus-5-6", "claude-opus-5-5", "claude-sonnet-5-6"],
    blocks: [],
  };
  let next = 0;
  const fail = (status, code) => ({ status, body: { code } });
  const base = { nowIso: () => new Date().toISOString(), emit: () => {}, fail };
  const mock = createThreadsMock({
    ...base,
    makeId: (prefix) => `${prefix}_${++next}`,
    compose: () => ({ text: "Fine.", delayMs: 1, chunkMs: 1 }),
    people: () => [{ id: "one", name: "One" }, { id: "two", name: "Two" }],
    models: createChatChoiceMock({
      // full: true, or the one line of models whose limit is.
      accounts: () => state.accounts.map(({ full, ...rest }) => ({ kind: "claude", ...rest, room: (model) => ({ full: full === true || Boolean(full && (!model || model.includes(full))) }) })),
      models: (kind) => kind === "codex" ? {
        kind, efforts: [], families: [{ choice: "gpt-sol,newest", label: "Sol", model: "gpt-6.2-sol", version: "6.2" }],
        models: [{ id: "gpt-6.2-sol", label: "GPT-6.2 Sol", family: "gpt-sol", version: "6.2", efforts: ["low", "high", "ultra"] }],
      } : ({
        kind: "claude", efforts: [],
        models: state.models.map((id) => ({ id, label: id, family: id.replace(/-\d.*/, ""), version: id.match(/\d.*/)[0].replace("-", ".") })),
        families: [{ choice: OPUS, label: "Opus", model: state.models[0], version: "5.6" }],
      }),
      blocks: () => state.blocks,
    }),
    reports: createReportsMock({
      ...base,
      write: () => ({ title: "Report", sections: [{ key: "summary", body: "Short." }], basis: { through: 2, questions: 1, answers: 1 } }), refine: () => "Shorter.", recheck: (record) => record, seed: () => [],
    }),
    proposals: { access: () => null, target: () => null, readable: () => true, dismissed: () => false, project: (id) => ({ id, name: id, archived: false }) },
  });
  const call = (method, path, body = {}, owner = "one") => mock.route(owner, method, new URL("/api/" + path, "http://mock.invalid"), body);
  const settle = () => { for (let i = 0; i < 30; i++) t.mock.timers.tick(1000); };
  const ask = (thread, owner) => {
    const sent = call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Hello" }, owner);
    settle();
    if (sent.status !== 200) return sent.body.code;
    const { failure, run } = call("GET", `threads/${thread}`, {}, owner).body.messages[sent.body.seq - 1];
    return failure ? [failure, run.account_label] : [run.model, run.effort ?? "", run.account_label];
  };
  return { state, call, settle, ask };
}

test("a chat changes account and model between turns, over its agent's default", (t) => {
  const { state, call, ask } = chat(t);
  const { id: agent } = call("POST", "thread-agents", { name: "Editor", choice: { kind: "claude", account: "work", model: OPUS } }).body;
  const { id } = call("POST", "threads", { title: "Plan", agent_id: agent }).body;
  assert.deepEqual(ask(id), ["claude-opus-5-6", "", "Work"]);
  assert.equal(call("PATCH", `threads/${id}`, { choice: { kind: "claude", account: "default", model: "claude-sonnet-5-6", effort: "high" } }).status, 200);
  assert.deepEqual(ask(id), ["claude-sonnet-5-6", "high", "Default"]);
  assert.equal(call("GET", `threads/${id}`).body.messages.length, 4);
  assert.deepEqual(call("GET", `threads/${id}`).body.messages[0].run.account_label, "Work");
  assert.equal(call("PATCH", `threads/${id}`, { choice: {} }).body.choice, undefined);
  state.models.unshift("claude-opus-5-7");
  assert.deepEqual(ask(id), ["claude-opus-5-7", "", "Work"], "a family follows its newest version");
  assert.equal(call("PATCH", `threads/${id}`, { choice: { kind: "codex", account: "x" } }).status, 400);
  assert.equal(call("PATCH", `threads/${id}`, { choice: { kind: "codex", account: "" } }).body.code, "codex_unavailable");
  assert.equal(call("PATCH", `threads/${id}`, { choice: { kind: "claude", account: "gone" } }).body.code, "claude_account_removed");
});

test("a choice that no longer works refuses the turn, and says which account is full or signed out", (t) => {
  const { state, call, ask } = chat(t);
  const { id } = call("POST", "threads", { title: "Plan" }).body;
  const choose = (choice) => assert.equal(call("PATCH", `threads/${id}`, { choice: { kind: "claude", ...choice } }).status, 200);
  choose({ account: "work", model: "claude-opus-5-5" });
  state.accounts[1].full = true;
  assert.deepEqual(ask(id), ["usage_exhausted", "Work"]);
  state.accounts[1].full = "opus";
  assert.deepEqual(ask(id), ["usage_exhausted", "Work"]);
  const listed = call("GET", `thread-agents/builtin/choices?thread=${id}`).body.accounts[1];
  assert.deepEqual([listed.full, ...listed.models.map((entry) => entry.full)], [true, true, true, false]);
  choose({ account: "work", model: "claude-sonnet-5-6" });
  assert.deepEqual(ask(id), ["claude-sonnet-5-6", "", "Work"], "Sonnet runs beside a full Opus limit");
  choose({ account: "work", model: "claude-opus-5-5" });
  state.accounts[1].signed_in = false;
  assert.deepEqual(ask(id), ["credentials_unavailable", "Work"]);
  Object.assign(state.accounts[1], { full: false, signed_in: true });
  state.models = state.models.filter((model) => model !== "claude-opus-5-5");
  assert.equal(ask(id), "model_unavailable");
  state.blocks = [{ kind: "subscription", subscription: { kind: "claude", account: "work" } }];
  assert.equal(ask(id), "blocked_by_preferences");
  const { accounts, thread } = call("GET", `thread-agents/builtin/choices?thread=${id}`).body;
  assert.deepEqual(accounts.map((entry) => entry.account), ["default", "key"]);
  assert.equal(thread.problem.code, "subscription_blocked");
  assert.equal(call("POST", `threads/${id}/reports`, { client_id: "r1" }).body.code, "blocked_by_preferences");
  state.accounts.splice(1, 1);
  assert.equal(ask(id), "claude_account_removed");
});

test("without a choice a block moves chats to another plan, never to one that costs money", (t) => {
  const { state, call, ask } = chat(t);
  const { id } = call("POST", "threads", { title: "Plan" }).body;
  state.blocks = [{ kind: "subscription", subscription: { kind: "claude", account: "default" } }];
  assert.deepEqual(ask(id), ["claude-sonnet-5-6", "", "Work"]);
  state.blocks.push({ kind: "subscription", subscription: { kind: "claude", account: "work" } });
  assert.equal(ask(id), "blocked_by_preferences");
  call("PATCH", "thread-agents/builtin", { choice: { kind: "claude", account: "key" } });
  assert.deepEqual(ask(id).at(-1), "Key");
});

test("somebody else's agent offers its default, and each person can choose", (t) => {
  const { call, ask } = chat(t);
  const choice = { kind: "claude", account: "key" };
  const { id: agent } = call("POST", "thread-agents", { name: "Editor", project_ids: ["prj_a"], shared: true, choice }).body;
  const { id } = call("POST", "threads", { title: "Plan", agent_id: agent }, "two").body;
  assert.equal(ask(id, "two"), "claude_account_per_turn");
  assert.equal(call("PATCH", `threads/${id}`, { choice }, "two").status, 200);
  assert.deepEqual(ask(id, "two").at(-1), "Key");
  assert.deepEqual(call("GET", "thread-agents").body.agents[0].choice, choice, "the owner's default stays");
});

test("a chat runs on Codex once the person chooses it, and never through somebody else's agent", (t) => {
  const { state, call, ask } = chat(t);
  state.accounts.push({ kind: "codex", id: "", label: "ChatGPT", signed_in: true, per_turn: false, full: false });
  const { id } = call("POST", "threads", { title: "Plan" }).body;
  assert.equal(ask(id).at(-1), "Default");
  const choice = { kind: "codex", account: "", model: "gpt-sol,newest", effort: "high" };
  assert.equal(call("PATCH", `threads/${id}`, { choice: { ...choice, effort: "xhigh" } }).body.code, "model_unavailable");
  assert.equal(call("PATCH", `threads/${id}`, { choice }).status, 200);
  assert.deepEqual(ask(id), ["gpt-6.2-sol", "high", "ChatGPT"]);
  const listed = call("GET", `thread-agents/builtin/choices?thread=${id}`).body.accounts.at(-1);
  assert.deepEqual([listed.kind, listed.efforts, listed.models[0].efforts], ["codex", ["low", "high"], ["low", "high"]]);
  state.blocks = [{ kind: "subscription", subscription: { kind: "claude", account: "default" } }, { kind: "subscription", subscription: { kind: "claude", account: "work" } }];
  call("PATCH", `threads/${id}`, { choice: {} });
  assert.equal(ask(id), "blocked_by_preferences", "nothing falls back to Codex");
  state.blocks = [];
  const { id: agent } = call("POST", "thread-agents", { name: "Editor", project_ids: ["prj_a"], shared: true, choice }).body;
  const { id: theirs } = call("POST", "threads", { title: "Plan", agent_id: agent }, "two").body;
  assert.equal(ask(theirs, "two"), "codex_not_chosen");
  assert.equal(call("PATCH", `threads/${theirs}`, { choice }, "two").status, 200);
  assert.equal(ask(theirs, "two").at(-1), "ChatGPT");
});

test("a report names what wrote it", (t) => {
  const { call, settle, ask } = chat(t);
  const { id } = call("POST", "threads", { title: "Plan" }).body;
  ask(id);
  call("PATCH", `threads/${id}`, { choice: { kind: "claude", account: "work", model: OPUS, effort: "low" } });
  const { id: report, job } = call("POST", `threads/${id}/reports`, { client_id: "r1" }).body;
  assert.equal(job.run.account_label, "Work");
  settle();
  const { history } = call("GET", `threads/${id}/reports/${report}`).body;
  assert.deepEqual([history[0].run.model, history[0].run.effort], ["claude-opus-5-6", "low"]);
});
