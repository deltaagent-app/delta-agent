import assert from "node:assert/strict";
import { test } from "node:test";
import { createIssueActionsMock } from "../src/lib/mockIssueActions.ts";
import { createIssueMock } from "../src/lib/mockIssues.ts";

// The demo's agent changes issues the way the server does: what a card says
// before the answer, and what the timeline keeps after it.

const project = "prj_a";
const by = { agent: "Planner", actor: { id: "usr_1", name: "Ada" } };

function setup(tasks = [], unmerged = new Set()) {
  let next = 0;
  const issues = createIssueMock({
    hasProjectSecret: () => false, fixtureProjectId: project, taskIds: {}, profileIds: { mara: "prf_m", jules: "prf_j", kai: "prf_k" }, triggerId: "trg_1",
    minutesAgo: (minutes) => new Date(Date.now() - minutes * 60_000).toISOString(), nowIso: () => new Date().toISOString(),
    makeId: (prefix) => `${prefix}_new${++next}`, tasks: () => tasks, task: (id) => tasks.find((task) => task.id === id), taskView: () => undefined,
    profileSummary: () => undefined, profileActive: () => false, projectName: () => "Atlas", projectPath: () => "/srv/atlas",
    emit: () => {}, createTask: async () => ({ status: 500, body: {} }),
  });
  const issue = (ref) => issues.agent.detail(ref, project);
  const actions = createIssueActionsMock({ ...issues.agent, merged: (task) => !unmerged.has(task) }, (status, code, message) => ({ status, body: { error: { code, message } } }));
  return {
    issue,
    describe: (name, input) => actions.describe({ name, input }, project),
    run: (name, input) => actions.carryOut(by, { name, input }, project),
    undo: (action) => actions.undo(action, project),
    carryOut: (action) => actions.carryOut(by, action, project),
    delivered: (ref) => actions.delivered({ issue: ref }, project),
    close: (ref) => actions.closeStep(by, ref, project, "tsk_1"),
  };
}

test("an agent's edit names the agent, the person and what it replaced", () => {
  const { issue, describe, run } = setup();
  const input = { issue: "ATL-27", title: "Make the retry test pass", priority: "medium", parent: "ATL-14" };
  const before = issue("ATL-27");
  const card = describe("update_issue", input);
  assert.equal(card.title, "ATL-27");
  assert.deepEqual(card.now, { title: before.title, priority: before.priority, parent_id: "" });
  assert.deepEqual(card.refs.map((ref) => ref.identifier), ["ATL-14"]);
  assert.equal(card.tracker, undefined);

  assert.equal(run("update_issue", input).status, 200);
  const after = issue("ATL-27");
  assert.deepEqual([after.title, after.priority, after.parent.identifier], [input.title, 3, "ATL-14"]);
  const event = after.events.at(-1);
  assert.deepEqual([event.type, event.payload.agent, event.payload.by, event.actor_name], ["issue.updated", "Planner", "agent", "Ada"]);
  assert.deepEqual(event.payload.was, { title: before.title, priority: before.priority, parent_id: "" });
});

test("a step of a plan closes once, from review alone, and says which agent did it", () => {
  const { issue, close } = setup();
  const at = (status) => ["ATL-14", "ATL-16", "ATL-17", "ATL-18", "ATL-19", "ATL-20", "ATL-21", "ATL-22", "ATL-23", "ATL-24", "ATL-25", "ATL-26"].find((ref) => issue(ref)?.status === status);
  const [open, review] = [at("todo"), at("in_review")];
  close(open);
  assert.equal(issue(open).status, "todo");
  close(review);
  close(review);
  const { status, events, completed_at } = issue(review);
  assert.deepEqual([status, Boolean(completed_at)], ["done", true]);
  const said = events.filter(({ type, payload }) => type === "issue.status" && payload.to === "done");
  assert.deepEqual(said.map(({ payload, actor_name }) => [payload, actor_name]), [[{ from: "in_review", to: "done", task: "tsk_1", agent: "Planner", by: "agent" }, "Ada"]]);
});

test("an agent closes an issue on its judgement, and not while something is open", () => {
  const task = (id, status) => ({ id, title: `Task ${id}`, status, project_id: project, created_at: new Date().toISOString(), updated_at: new Date().toISOString() });
  const link = (tasks, unmerged) => {
    const world = setup(tasks, unmerged);
    const { id } = world.issue("ATL-19");
    for (const one of tasks) one.issue_id = id;
    return world;
  };
  const close = (approval) => ({ name: "close_issue", state: "done", input: { issue: "ATL-19", reason: "It is all there." }, ...(approval ? { approval } : {}) });
  const said = (answer) => [answer.status, answer.body.error?.message ?? ""];

  assert.equal(link([]).delivered("ATL-19"), false);
  for (const [tasks, unmerged, why] of [
    [[task("a", "review")], [], /in review and not marked done/],
    [[task("a", "running")], [], /not finished \(running\)/],
    [[task("a", "stopped")], [], /it is stopped, and no later task/],
    [[task("a", "done")], ["a"], /not merged/],
  ]) {
    const { carryOut, issue } = link(tasks, new Set(unmerged));
    const [status, message] = said(carryOut(close()));
    assert.equal(status, 409);
    assert.match(message, why);
    assert.equal(issue("ATL-19").status, "in_review");
  }

  const { carryOut, issue, undo, delivered } = link([task("a", "done")]);
  assert.equal(delivered("ATL-19"), true);
  const action = close();
  assert.equal(carryOut(action).body.status, "done");
  const { payload, actor_name } = issue("ATL-19").events.at(-1);
  assert.deepEqual([payload, actor_name], [{ from: "in_review", to: "done", reason: "It is all there.", agent: "Planner", by: "agent" }, "Ada"]);
  assert.equal(undo({ ...action, issue: issue("ATL-19") }).status, 409, "only the action that closed it");
  action.issue = issue("ATL-19");
  assert.equal(undo(action).status, 200);
  assert.equal(issue("ATL-19").status, "in_review");
  assert.match(said(carryOut(close("closing")))[1], /opened again/);
});

test("triage decisions: accept, dismiss, and a merge that loses no text", () => {
  const { issue, run } = setup();
  assert.equal(run("triage_issue", { issue: "ATL-27", decision: "accept", to: "todo" }).body.status, "todo");
  assert.equal(run("triage_issue", { issue: "ATL-27", decision: "dismiss" }).status, 409);
  assert.equal(run("triage_issue", { issue: "ATL-29", decision: "dismiss" }).body.status, "cancelled");

  const from = issue("ATL-28");
  assert.equal(run("triage_issue", { issue: "ATL-28", decision: "merge", into: "ATL-14" }).body.status, "cancelled");
  assert.ok(issue("ATL-14").comments.at(-1).body.includes(from.description));
  const merged = issue("ATL-28");
  assert.match(merged.comments.at(-1).body, /ATL-14/);
  assert.equal(merged.events.at(-1).payload.into, "ATL-14");
  assert.ok(!merged.events.some((event) => event.type === "issue.status" && event.payload.by === "agent"));
});

test("sub-issues come with their parent, in order", () => {
  const { issue, run } = setup();
  const made = run("create_issue", {
    title: "Export", status: "backlog", blocked_by: ["ATL-26"],
    sub_issues: [{ title: "Choose" }, { title: "Build", blocked_by: [1] }],
  });
  assert.equal(made.status, 201);
  const parent = issue(made.body.identifier);
  assert.deepEqual([parent.status, parent.source, parent.blocked_by_issues[0].identifier], ["backlog", "agent_thread", "ATL-26"]);
  const [choose, build] = ["Choose", "Build"].map((title) => issue(parent.children.find((child) => child.title === title).id));
  assert.deepEqual(build.blocked_by, [choose.id]);
});

test("only a change that reaches a tracker names it", () => {
  const { describe } = setup();
  assert.equal(describe("comment_issue", { issue: "ATL-17", comment: "Hi" }).tracker, "github");
  assert.equal(describe("update_issue", { issue: "ATL-17", priority: "low" }).tracker, "github");
  assert.equal(describe("update_issue", { issue: "ATL-17", after: "ATL-14" }).tracker, undefined);
  assert.equal(describe("triage_issue", { issue: "ATL-27", decision: "accept" }).tracker, undefined);
  assert.equal(describe("triage_issue", { issue: "ATL-28", decision: "merge", into: "ATL-17" }).tracker, "github");
});
