import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { readSession, resolveEntry, threadHref, userKey } = await import("../src/lib/modes.ts");
const { agentSetupHref, agentSetupProject, archivedAgentHref, fromNamedAgents, keptFromAgent, movedPath } = await import(
  "../src/lib/namedAgents.ts"
);

const session = {
  work: "/tasks/tsk_example?seq=2#msg-example",
  agent: threadHref("thr_example"),
  agentId: "tag_example",
  title: "Next discussion",
  drafts: { thr_example: "Keep this thought", "": "New draft" },
  outbox: { thr_example: { client_id: "c1", content: "Sent before the switch", continue_turn: 3 } },
};
const entry = (name, projects, preference = null, admin = true) =>
  resolveEntry({ name }, session, preference, projects, admin, false);

test("only launch opens setup, the last mode or a default", () => {
  assert.equal(entry("launch", "loading").replace, undefined);
  assert.equal(entry("launch", "empty").replace, "/work/setup");
  assert.equal(entry("launch", "empty", null, false).replace, "/agent");
  // A browser may remember a mode from an earlier installation.
  for (const mode of ["agent", "work"]) assert.equal(entry("launch", "empty", mode).replace, "/work/setup");
  assert.equal(entry("launch", "empty", "agent", false).replace, session.agent);
  assert.equal(entry("launch", "error", "agent").replace, session.agent);
  assert.equal(entry("launch", "error").replace, "/agent");
  assert.equal(entry("launch", "available").replace, "/work");
  assert.equal(entry("launch", "loading", "agent").replace, undefined);
  assert.equal(entry("launch", "loading", "agent", false).replace, session.agent);
  assert.equal(entry("launch", "available", "agent").replace, session.agent);
  assert.equal(entry("launch", "available", "work").replace, session.work);
  assert.deepEqual(entry("conversation", "loading", "work"), { scope: "agent" });
  assert.deepEqual(entry("conversation", "empty", "work"), { scope: "agent" });
});

test("Work setup is admin-only and never takes a task or issue link", () => {
  assert.equal(entry("dashboard", "empty", "agent").replace, "/work/setup");
  assert.equal(entry("dashboard", "empty", "agent", false).scope, "work");
  assert.equal(entry("dashboard", "error").replace, undefined);
  assert.equal(entry("setup", "available").scope, "setup");
  assert.equal(entry("setup", "available", null, false).replace, "/work");
  for (const name of ["task", "issue", "archived-agents", "settings"]) {
    assert.deepEqual(entry(name, "available", "agent"), { scope: "work" });
  }
  for (const name of ["task", "issue", "projects-insights"]) {
    assert.deepEqual(entry(name, "empty", "agent"), { scope: "work" });
  }
});

test("reload keeps both locations and per-thread drafts only for their owner", () => {
  const key = (user) => userKey("platform.session", user);
  const values = new Map([[key("one"), JSON.stringify(session)]]);
  globalThis.window = { sessionStorage: { getItem: (id) => values.get(id) } };
  try {
    assert.deepEqual(JSON.parse(JSON.stringify(readSession(key("one")))), session);
    for (const other of ["two", undefined]) {
      assert.equal(readSession(key(other)).agent, "/agent");
      assert.deepEqual(Object.keys(readSession(key(other)).drafts), []);
    }
    values.set(key("one"), '{"outbox":{"a":{"client_id":"","content":"x"},"b":{"client_id":"c","content":7},"c":null}}');
    assert.deepEqual(Object.keys(readSession(key("one")).outbox), []);
    values.set(key("one"), '{"agent":"/tasks","work":"//example.invalid"}');
    assert.equal(readSession(key("one")).work, "/work");
    assert.equal(readSession(key("one")).agent, "/agent");
    // A report is part of Agent mode: switching back reopens it.
    values.set(key("one"), '{"agent":"/agent/thr_example/reports/rpt_example"}');
    assert.equal(readSession(key("one")).agent, "/agent/thr_example/reports/rpt_example");
    values.set(key("one"), '{"agent":"/agent/thr_example/files/x"}');
    assert.equal(readSession(key("one")).agent, "/agent");
    values.set(key("one"), "{");
    assert.equal(readSession(key("one")).work, "/work");
  } finally {
    delete globalThis.window;
  }
});

test("every address the named agents had leads to Agent mode, with the agent it named", () => {
  const of = (address) => {
    const url = new URL(address, "http://localhost");
    const to = movedPath(url.pathname, url.hash);
    if (to === null) return null;
    const moved = new URL(to, "http://localhost");
    assert.equal(moved.pathname, "/agent");
    return fromNamedAgents(moved.search);
  };
  for (const list of ["/agents", "/agents/", "/settings/named-agents", "/settings/named-agents/", "/settings#named-agents"]) {
    assert.equal(of(list), "", list);
  }
  for (const one of ["/agents/prf_example", "/settings/named-agents/prf_example"]) {
    assert.equal(of(one), "prf_example", one);
  }
  // An id survives its encoding, a broken one included.
  assert.equal(of("/agents/a%20b"), "a b");
  assert.equal(of("/agents/a&b"), "a&b");
  assert.equal(fromNamedAgents(new URL(movedPath("/agents/%zz"), "http://localhost").search), "%zz");
  for (const path of ["/agent", "/agent/thr_example", "/agents/x/y", "/settings", "/settings#modules", "/settings/archived-agents", "/tasks"]) {
    assert.equal(of(path), null, path);
  }
  assert.equal(fromNamedAgents("?setup=prj_example"), null);
  // A moved route forwards before projects load, whatever the remembered mode and whoever asks.
  const to = movedPath("/agents");
  for (const projects of ["loading", "empty", "available", "error"]) {
    for (const [mode, admin] of [["work", true], ["agent", false]]) {
      assert.deepEqual(resolveEntry({ name: "moved", to }, session, mode, projects, admin, false), { scope: "agent", replace: to });
    }
  }
});

test("switching back to Work never lands on an address that forwards to Agent mode", () => {
  const values = new Map();
  globalThis.window = { sessionStorage: { getItem: (id) => values.get(id) } };
  try {
    for (const work of ["/agents", "/agents/prf_example?tab=work", "/settings/named-agents", "/settings#named-agents"]) {
      values.set("s", JSON.stringify({ work }));
      assert.equal(readSession("s").work, "/work", work);
    }
    for (const work of ["/settings#modules", "/settings/archived-agents#prf_example"]) {
      values.set("s", JSON.stringify({ work }));
      assert.equal(readSession("s").work, work);
    }
  } finally {
    delete globalThis.window;
  }
});

test("links to the guided setup and to an archived agent carry their ids", () => {
  assert.equal(agentSetupProject(new URL(agentSetupHref("prj a"), "http://localhost").search), "prj a");
  assert.equal(agentSetupProject("?named-agents="), null);
  assert.equal(archivedAgentHref("prf a"), "/settings/archived-agents#prf%20a");
});

test("what a queued task keeps of its archived agent is a copy of that agent's own settings", () => {
  const kept = keptFromAgent({
    id: "prf_example", project_id: "prj_example", name: "Reviewer", role: "Reviews", instructions: "Read it twice.",
    emoji: "", accent: "blue", agent_kind: "claude", agent_model: "claude-opus", agent_account: "default",
    repo_path: "/srv/example", worktree: false, permission_mode: "", archived: true, created_at: "", updated_at: "",
    skill_ids: ["skl_1"], memory_ids: ["mem_1"],
  });
  assert.deepEqual(JSON.parse(JSON.stringify(kept)), {
    agent_id: "prf_example", name: "Reviewer", role: "Reviews", instructions: "Read it twice.", agent_kind: "claude",
    agent_model: "claude-opus", agent_account: "default", repo_path: "/srv/example", worktree: false,
    platform_core: false, skill_ids: ["skl_1"], memory_ids: ["mem_1"],
  });
});
