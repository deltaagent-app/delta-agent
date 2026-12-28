import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { branchProtected, createAgentFinishMock, judgeClose, judgeFinish } = await import("../src/lib/mockAgentFinish.ts");
const { parseBranches, protectedBranches } = await import("../src/lib/protectedBranches.ts");
const { composeMockNews } = await import("../src/lib/mockFollowUps.ts");

const COMMIT = "7c41e09ab35d28f6";
const CHECK = { id: "chk_1", name: "verify", command: "make verify" };
const result = (fields = {}) => ({ check_id: "chk_1", command: "make verify", status: "passed", commit: COMMIT, tree: "clean", ...fields });
const facts = ({ task = {}, ...more } = {}) => ({
  task: { id: "tsk_1", status: "review", ...task }, branch: "work", base: "main", protectedBranches: [], busy: false, openSubtasks: false,
  checks: [CHECK], results: [result()], confirmed: 0, uncommitted: false, baseMoved: false, ...more,
});

test("the demo's agent finishes a task only when every condition of the server holds", () => {
  assert.deepEqual(judgeFinish(facts()), { commit: COMMIT });
  assert.deepEqual(judgeFinish(facts({ task: { rubric: ["a", "b"] }, confirmed: 2 })), { commit: COMMIT });
  for (const [reason, change] of [
    ["working", { task: { status: "running" } }],
    ["working", { busy: true }],
    ["compared", { task: { bake_off_id: "bke_1" } }],
    ["subtasks", { openSubtasks: true }],
    ["no_worktree", { branch: undefined }],
    ["no_worktree", { base: undefined }],
    ["protected", { protectedBranches: ["MAIN"] }],
    ["no_checks", { checks: [] }],
    ["check_failed", { results: [result({ status: "failed" })] }],
    ["check_missing", { results: [] }],
    ["check_missing", { results: [result({ status: "running" })] }],
    ["check_missing", { results: [result({ command: "make old" })] }],
    ["check_unproven", { results: [result({ commit: undefined })] }],
    ["check_unproven", { results: [result({ tree: "dirty" })] }],
    ["check_unproven", { checks: [CHECK, { ...CHECK, id: "chk_2" }], results: [result(), result({ check_id: "chk_2", commit: "0000" })] }],
    ["rubric", { task: { rubric: ["a", "b"] }, confirmed: 1 }],
    ["uncommitted", { uncommitted: true }],
    ["base_moved", { baseMoved: true }],
  ]) assert.equal(judgeFinish(facts(change)).reason, reason, reason);
});

test("a protected branch is a name, or a pattern in which * is any text", () => {
  for (const [names, branch, want] of [
    [["main"], "main", true], [["main"], "Main", true], [["main"], "maintenance", false], [["release/*"], "release/1/2", true],
    [["release/*"], "release", false], [["*"], "x", true], [["v1.0"], "v1x0", false], [["*-stable"], "2-stable", true], [[], "main", false],
  ]) assert.equal(branchProtected(names, branch), want, `${names} ${branch}`);
});

test("a refusal stays on the task while it is in review, and a finish once it is done", () => {
  let current = facts({ results: [result({ status: "failed" })] });
  const done = [];
  const mock = createAgentFinishMock({
    nowIso: () => "2026-01-02T03:04:05Z", facts: (id) => (id === "tsk_1" ? current : undefined), changed: () => {},
    fail: (status, code, message) => ({ status, body: { error: { code, message } } }),
    done: (id, finish) => { done.push([id, finish.commit]); return { status: 200, body: {} }; },
  });
  const by = { agent: "Release lead", actor: { id: "usr_1", name: "Ada" } };
  assert.equal(mock.finish(by, "tsk_2").status, 404);
  const refused = mock.finish(by, "tsk_1");
  assert.equal(refused.status, 409);
  assert.match(refused.body.error.message, /nothing was merged now .*verify/);
  assert.deepEqual([mock.of("tsk_1", "review").reason, mock.of("tsk_1", "review").what, mock.of("tsk_1", "running")], ["check_failed", "verify", undefined]);
  assert.deepEqual(done, []);
  mock.worked("tsk_1");
  assert.equal(mock.of("tsk_1", "review"), undefined);
  current = facts();
  assert.equal(mock.finish(by, "tsk_1").status, 200);
  assert.deepEqual(done, [["tsk_1", COMMIT]]);
  assert.deepEqual(mock.of("tsk_1", "done"), {
    state: "finished", agent: "Release lead", person: "Ada", at: "2026-01-02T03:04:05Z", merged: true, commit: COMMIT, base: "main", checks: ["verify"],
  });
});

test("only news of a review on Autopilot makes the demo's agent try", () => {
  const news = [{ id: "tsk_1", title: "One", status: "review", event: "review" }, { id: "tsk_2", title: "Two", status: "failed", event: "failed" }];
  assert.equal(composeMockNews(news).actions, undefined);
  assert.deepEqual(composeMockNews(news, true).actions, [{ name: "finish_task", input: { task_id: "tsk_1" } }]);
  assert.equal(composeMockNews(news.slice(1), true).actions, undefined);
  assert.equal(composeMockNews(news, true, () => true).actions, undefined, "a question is no work to merge");
});

test("the branches of a project are typed with commas, and shown for the projects an agent reaches", () => {
  assert.deepEqual(parseBranches(" main, release/* ,, main"), ["main", "release/*"]);
  assert.deepEqual(parseBranches(" "), []);
  const projects = [{ id: "a", name: "Atlas", protected_branches: ["main"] }, { id: "b", name: "Pulse", protected_branches: [] }, { id: "c", name: "Old server" }];
  assert.deepEqual(protectedBranches(projects), { guarded: [{ id: "a", name: "Atlas", branches: ["main"] }], open: ["Pulse", "Old server"] });
  assert.deepEqual(protectedBranches(projects, ["b"]), { guarded: [], open: ["Pulse"] });
  assert.deepEqual(protectedBranches(projects, []), { guarded: [], open: [] });
});

test("the demo's agent closes a task only when every fact of the server allows it", () => {
  const closable = (change = {}) => facts({ results: [result({ status: "failed" })], merged: true, changed: true, ...change });
  assert.deepEqual(judgeClose(closable()), [], "a failed check does not hold merged work");
  assert.deepEqual(judgeClose(closable({ merged: false, changed: false, branch: undefined })), [], "it changed no code");
  for (const [words, change, reopened] of [
    [/not finished/, { task: { status: "running" } }],
    [/an answer or a permission/, { task: { status: "needs_input" } }],
    [/did not end by itself/, { task: { status: "failed" } }],
    [/still open/, { busy: true }],
    [/subtasks/, { openSubtasks: true }],
    [/1\/2 confirmed/, { task: { rubric: ["a", "b"] }, confirmed: 1 }],
    [/keep it open/, { keptOpen: true }],
    [/several attempts/, { task: { bake_off_id: "bke_1" } }],
    [/opened again/, {}, true],
    [/not committed/, { uncommitted: true }],
    [/not merged/, { merged: false }],
  ]) {
    const holds = judgeClose(closable(change), reopened);
    assert.equal(holds.length, 1, String(words));
    assert.match(holds[0], words);
  }
});

test("a closed task keeps the agent's reason, and is never closed twice", () => {
  const mock = createAgentFinishMock({
    nowIso: () => "2026-01-02T03:04:05Z", changed: () => {}, fail: (status, code, message) => ({ status, body: { error: { code, message } } }),
    facts: () => facts({ results: [result({ status: "failed" })], merged: true, changed: true }), done: () => ({ status: 200, body: {} }),
  });
  assert.equal(mock.closeRefusal("tsk_1"), undefined);
  mock.close({ agent: "Release lead", actor: { id: "usr_1", name: "Ada" } }, "tsk_1", "It is all there.", false);
  assert.deepEqual(mock.of("tsk_1", "done"), {
    state: "closed", agent: "Release lead", person: "Ada", at: "2026-01-02T03:04:05Z", judgement: "It is all there.",
    evidence: "merged", base: "main", commit: COMMIT, not_passed: ["verify"],
  });
  mock.worked("tsk_1");
  assert.equal(mock.of("tsk_1", "done"), undefined);
  assert.match(mock.closeRefusal("tsk_1"), /opened again/);
});

test("where the person lets it, the news of a review makes the demo's agent close it", () => {
  const news = [{ id: "tsk_1", title: "One", status: "review", event: "review" }];
  assert.deepEqual(composeMockNews(news, false, () => false, true).actions.map(({ name }) => name), ["close_task"]);
  assert.deepEqual(composeMockNews(news, true, () => false, true).actions.map(({ name }) => name), ["finish_task"]);
  // After a merge it judges the task at every level; without the permission that is a card.
  const merged = [{ id: "tsk_1", title: "One", status: "review", event: "merged" }];
  assert.deepEqual(composeMockNews(merged).actions.map(({ name }) => name), ["close_task"]);
  assert.equal(composeMockNews([{ ...merged[0], status: "done" }]).actions, undefined);
});
