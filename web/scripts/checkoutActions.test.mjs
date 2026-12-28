import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { createCheckoutActionsMock } = await import("../src/lib/mockCheckoutActions.ts");
const { createThreadsMock } = await import("../src/lib/mockThreads.ts");
const { composeMockReply } = await import("../src/lib/mockAgentReplies.ts");

// The demo's agent pulls, switches and cleans up the way the server does: a
// pull needs a card unless the person allows it, the others always do.

function world(t) {
  t.mock.timers.enable({ apis: ["setTimeout"] });
  let next = 0;
  let plan = [];
  const at = {
    repo: "/srv/atlas", branch: "main", commit: "aaaa", base: "main",
    branches: [{ name: "release", commit: "cccc" }, { name: "busy", commit: "dddd", checkedOutAt: "/srv/wt" }],
    upstream: { name: "origin/main", to: "bbbb", count: 1, commits: [{ commit: "bbbb", subject: "One" }] },
  };
  const others = [
    { branch: "done", commit: "1111", worktree: "/wt/done", tasks: ["Done"], block: "" },
    { branch: "also", commit: "2222", tasks: ["Also"], block: "" },
    { branch: "open", commit: "3333", tasks: ["Open"], block: "1 commit(s) on it are not on main" },
    { branch: "mine", commit: "4444", tasks: [], block: "" },
  ];
  const fail = (status, code, message) => ({ status, body: { error: { code, message } } });
  const mock = createThreadsMock({
    makeId: (prefix) => `${prefix}_${++next}`,
    nowIso: () => new Date().toISOString(),
    emit: () => {},
    fail,
    compose: (_content, _earlier, _thread, research) => ({
      text: "ok", delayMs: 1, chunkMs: 1, actions: plan, ...(research ? { research: { pages: [] } } : {}),
    }),
    actsIn: () => "prj_a",
    proposals: {
      access: () => null, target: () => null, readable: () => true, dismissed: () => false, file: () => null, ref: () => undefined,
      project: (id) => (id === "prj_a" ? { id, name: "Atlas", archived: false } : undefined),
    },
    checkoutActions: createCheckoutActionsMock({
      nowIso: () => new Date().toISOString(), fail,
      checkout: () => at, others: () => others,
      pull() { at.commit = at.upstream.to; at.upstream = { ...at.upstream, count: 0, commits: [] }; return null; },
      switchTo(_project, branch) { at.branch = branch; return null; },
      remove(_project, { branch }) { others.splice(others.findIndex((item) => item.branch === branch), 1); return ""; },
    }),
  });
  const call = (method, path, body = {}) => mock.route("one", method, new URL("/api/" + path, "http://mock.invalid"), body);
  const messages = (thread) => call("GET", `threads/${thread}`).body.messages;
  return {
    at, others, call, messages,
    thread(more = {}) {
      const agent = call("POST", "thread-agents", { name: "Scout", project_ids: ["prj_a"], autonomy: "autopilot", ...more }).body;
      return call("POST", "threads", { title: "T", agent_id: agent.id }).body.id;
    },
    ask(thread, name, input = {}) {
      plan = [{ name, input }];
      call("POST", `threads/${thread}/messages`, { client_id: `c${++next}`, content: "Go" });
      for (let i = 0; i < 20; i++) t.mock.timers.tick(200);
      return messages(thread).filter(({ role }) => role === "user").at(-1).actions?.[0];
    },
    decide: (thread, action, decision) => call("POST", `threads/${thread}/actions/${action.id}`, { decision }),
  };
}

test("a pull is a card on every level, and happens once it is accepted", (t) => {
  const w = world(t);
  const thread = w.thread();
  const turned = w.ask(thread, "pull_branch");
  assert.deepEqual([turned.state, turned.approval, turned.input.shown.from, turned.input.shown.to], ["waiting", "pulling", "aaaa", "bbbb"]);
  assert.equal(w.decide(thread, turned, "reject").body.state, "rejected");
  assert.equal(w.at.commit, "aaaa");
  const card = w.ask(thread, "pull_branch");
  assert.equal(w.decide(thread, card, "accept").body.state, "done");
  assert.equal(w.at.commit, "bbbb");
  assert.equal(w.ask(thread, "pull_branch"), undefined, "nothing left to pull");
  assert.match(w.messages(thread).at(-1).content, /up to date with origin\/main/);
});

test("a pull that has other commits by now is shown again", (t) => {
  const w = world(t);
  const thread = w.thread();
  const card = w.ask(thread, "pull_branch");
  w.at.upstream = { ...w.at.upstream, to: "eeee", count: 2 };
  const again = w.decide(thread, card, "accept").body;
  assert.deepEqual([again.state, again.input.shown.to, w.at.commit], ["waiting", "eeee", "aaaa"]);
  assert.match(again.error, /changed since/);
  w.at.held = "the checkout has uncommitted changes";
  assert.equal(w.decide(thread, card, "accept").status, 409);
  assert.equal(w.at.commit, "aaaa");
});

test("the owner lets an agent pull, and nothing else", (t) => {
  const w = world(t);
  const thread = w.thread({ autonomy: "ask", pull_branches: true });
  assert.deepEqual([w.ask(thread, "pull_branch").state, w.at.commit], ["done", "bbbb"]);
  assert.equal(w.ask(thread, "switch_branch", { branch: "release" }).approval, "switching");
  assert.equal(w.ask(thread, "clean_up_branches").approval, "cleaning");
  w.at.upstream = { ...w.at.upstream, to: "ffff", count: 1 };
  w.at.held = "the checkout has uncommitted changes";
  const refused = w.ask(thread, "pull_branch");
  assert.deepEqual([refused.state, refused.approval, refused.error], ["failed", undefined, w.at.held]);
  delete w.at.held;
  w.call("PATCH", `threads/${thread}`, { research: true });
  assert.equal(w.ask(thread, "pull_branch").approval, "untrusted");

  const own = w.call("POST", "thread-agents", { name: "Lead", project_ids: ["prj_a"] }).body;
  assert.equal(own.pull_branches, undefined, "off by default");
  assert.equal(w.call("PATCH", `thread-agents/${own.id}`, { pull_branches: true }).body.pull_branches, true);
  assert.equal(w.call("PATCH", `thread-agents/${own.id}`, { pull_branches: "yes" }).status, 400);
  assert.equal(w.call("PATCH", `thread-agents/${own.id}`, { pull_branches: false }).body.pull_branches, undefined);
  assert.deepEqual(w.call("PATCH", "thread-agents/builtin", { pull_branches: true }).body, { autonomy: "manage", limits: {}, pull_branches: true });
});

test("a switch says why it cannot be done", (t) => {
  const w = world(t);
  const thread = w.thread();
  assert.match(w.ask(thread, "switch_branch", { branch: "nope" }).error, /no local branch/);
  assert.match(w.ask(thread, "switch_branch", { branch: "busy" }).error, /checked out at/);
  const card = w.ask(thread, "switch_branch", { branch: "release" });
  assert.equal(w.decide(thread, card, "accept").body.state, "done");
  assert.equal(w.at.branch, "release");
});

test("a clean-up takes what tasks left behind, and keeps what changed since", (t) => {
  const w = world(t);
  const thread = w.thread();
  assert.match(w.ask(thread, "clean_up_branches", { branches: ["open"] }).error, /open: 1 commit/);
  const card = w.ask(thread, "clean_up_branches");
  assert.deepEqual(card.input.shown.items.map(({ branch }) => branch), ["done", "also"], "mine is nobody's task");
  w.others[1].block = "it has uncommitted changes";
  const again = w.decide(thread, card, "accept").body;
  assert.equal(again.state, "waiting");
  assert.deepEqual([again.input.shown.removed.map(({ branch }) => branch), again.input.shown.items[0].left], [["done"], "it has uncommitted changes"]);
  assert.equal(w.decide(thread, card, "accept").status, 409);
  w.others[0].block = "";
  assert.equal(w.decide(thread, card, "accept").body.state, "done");
  assert.deepEqual(w.others.map(({ branch }) => branch), ["open", "mine"]);
});

test("the demo knows what is asked of the checkout", () => {
  const asks = (content) => composeMockReply(content, [], { steer: [], refused: () => undefined }).actions?.[0];
  assert.deepEqual(asks("Pull main after the merge"), { name: "pull_branch", input: {} });
  assert.deepEqual(asks("Switch to release/2026.11."), { name: "switch_branch", input: { branch: "release/2026.11" } });
  assert.deepEqual(asks("Clean up the merged branches"), { name: "clean_up_branches", input: {} });
  assert.notEqual(asks("Which pull requests are open?")?.name, "pull_branch");
});
