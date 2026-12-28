import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { changesPlan, moveItem, newItemId, planCircle, planEdit, planIssues, planProgress, putItem, removeItem, waitingFor } = await import("../src/lib/agentPlans.ts");
const { cardActions } = await import("../src/lib/taskCards.ts");

const item = (id, ...blocked_by) => ({ id, blocked_by });
const links = (items) => items.map(({ id, blocked_by }) => `${id}<${blocked_by.join("+")}`);

test("without an item, the ones that waited for it wait for what it waited for", () => {
  const items = [item("a"), item("b"), item("c", "a", "b"), item("d", "c"), item("e", "a", "c"), item("f")];
  assert.deepEqual(links(removeItem(items, "c")), ["a<", "b<", "d<a+b", "e<a+b", "f<"]);
  assert.deepEqual(waitingFor(items, "c").map(({ id }) => id), ["d", "e"]);
  assert.deepEqual(links(items)[3], "d<c", "the items given stay as they are");
  assert.deepEqual(links(removeItem(items, "a")).slice(1, 2), ["c<b"]);
  assert.deepEqual(removeItem(items, "gone"), items);
});

test("a circle is found, and named in the order the items wait", () => {
  assert.equal(planCircle([item("a"), item("b", "a"), item("c", "a", "b")]), null);
  assert.equal(planCircle([item("b", "a"), item("a")]), null, "the outline may stand in another order");
  assert.deepEqual(planCircle([item("x"), item("a", "c"), item("b", "a"), item("c", "b")]), ["a", "c", "b"]);
  assert.deepEqual(planCircle([item("a", "a")]), ["a"]);
  assert.equal(planCircle([item("a", "gone")]), null, "what is not in the plan is refused as that");
});

test("items move, and a new one goes last under an id of its own", () => {
  const items = [item("a"), item("b"), item("item-3")];
  const ids = (list) => list.map(({ id }) => id).join();
  assert.equal(ids(moveItem(items, "b", -1)), "b,a,item-3");
  assert.equal(ids(moveItem(items, "b", 1)), "a,item-3,b");
  for (const [id, by] of [["a", -1], ["item-3", 1], ["gone", 1]]) assert.equal(ids(moveItem(items, id, by)), ids(items));
  assert.equal(newItemId(items), "item-4");
  assert.equal(newItemId([item("item-2"), item("a")].slice(0, 1)), "item-3");
  assert.equal(ids(putItem(items, item("new"))), "a,b,item-3,new");
  assert.deepEqual(links(putItem(items, item("b", "a"))), ["a<", "b<a", "item-3<"]);
});

test("an edit holds only what the server takes, from the revision it was made of", () => {
  const plan = {
    id: "plan_1", turn: 1, state: "draft", revision: 4, created_at: "", updated_at: "", tracker: "github",
    parent: { title: "P", priority: 2, issue_id: "x" },
    items: [{ id: "a", title: "A", priority: 0, difficulty: "small", wait: { why: "blocked" }, issue_id: "y" }],
  };
  assert.deepEqual(planEdit(plan), {
    revision: 4, parent: { title: "P", description: "", priority: 2, labels: [] },
    items: [{ id: "a", title: "A", description: "", priority: 0, labels: [], blocked_by: [], difficulty: "small", reason: "" }],
  });
  const project = { start: "new_folder", name: "N", folder: "/x/n" };
  assert.deepEqual(planEdit({ ...plan, new_project: { ...project, name: "Old" } }, { new_project: project }).new_project, project);
});

test("progress counts the issues as they are in Work, without cancelled and deleted ones", () => {
  const as = (status) => ({ issue_id: "i", ...(status ? { issue: { status } } : {}) });
  assert.deepEqual(planProgress({ items: [as("done"), as("in_review"), as("cancelled"), as()] }), { done: 1, count: 2 });
});

test("a chat follows the issues of its plans and what they wait for, and shows their tasks as cards", () => {
  const start = (id, task) => ({ id, name: "start_issue", state: "done", tasks: [{ id: task }] });
  const messages = [
    { plans: [{ parent: { issue_id: "p" }, items: [{ issue_id: "one", start: start("s1", "t1") }, { issue_id: "two", start: start("s2", "t2"), wait: { why: "blocked", issues: [{ id: "other" }] } }] }] },
    { plans: [{ parent: {}, items: [{}] }], actions: [{ ...start("a1", "t1"), name: "retry_task" }] },
  ];
  const issues = planIssues(messages);
  assert.deepEqual([...issues], ["p", "one", "two", "other"]);
  assert.equal(changesPlan({ type: "issue.updated", issue_id: "other" }, issues), true);
  assert.equal(changesPlan({ type: "issue.updated", issue_id: "else" }, issues), false);
  assert.equal(changesPlan({ type: "task.updated", issue_id: "one" }, issues), false);
  assert.deepEqual(cardActions(messages), { t1: "a1", t2: "s2" });
});
