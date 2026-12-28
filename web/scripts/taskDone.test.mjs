import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { issueToClose, nextDoneStep, taskMerge } = await import("../src/lib/taskDone.ts");

const none = { background: 0, subtasks: 0, rubric: 0, checks: 0 };

test("Mark done asks about each open thing once, in order", () => {
  assert.equal(nextDoneStep(none), null);
  const all = { background: 1, subtasks: 2, rubric: 1, checks: 1 };
  assert.equal(nextDoneStep(all), "background");
  assert.equal(nextDoneStep(all, "background"), "subtasks");
  assert.equal(nextDoneStep(all, "subtasks"), "rubric");
  // The question about criteria names the checks, so it is the last one.
  assert.equal(nextDoneStep(all, "rubric"), null);
  assert.equal(nextDoneStep({ ...all, rubric: 0 }, "subtasks"), "checks");
  assert.equal(nextDoneStep({ ...all, rubric: 0 }, "checks"), null);
  assert.equal(nextDoneStep({ ...none, checks: 1 }), "checks");
  assert.equal(nextDoneStep({ ...none, rubric: 1 }, "background"), "rubric");
});

const branch = (fields = {}) => ({ name: "task-one", merged: false, ahead: 0, ...fields });

test("a merge needs a settled task and a branch of its own", () => {
  const run = { worktree_path: "/w", branch: "task-one", base_branch: "main" };
  const open = { isolated: true, base: "main", branch: branch(), base_checkout: "/repo" };
  const ready = taskMerge({ status: "review", run }, open);
  assert.deepEqual([ready.canMerge, ready.runBranch, ready.mergeBase, ready.mergeCheckout, ready.commitsOnBase], [true, "task-one", "main", "/repo", false]);
  for (const status of ["queued", "starting", "running", "needs_input", "waiting"]) {
    assert.equal(taskMerge({ status, run }, open).canMerge, false, status);
  }
  assert.equal(taskMerge({ status: "done", run }, open).canMerge, true);
  // Nowhere has the base checked out: only the ref moves.
  assert.equal(taskMerge({ status: "review", run }, { ...open, base_checkout: undefined }).mergeCheckout, null);

  const onBase = taskMerge({ status: "review", run }, { ...open, branch: branch({ merged: true }) });
  assert.deepEqual([onBase.commitsOnBase, onBase.mergeCheckout], [true, undefined]);

  // In the shared checkout only a branch other than the base can merge.
  const shared = { status: "review", run: { base_branch: "main" } };
  assert.equal(taskMerge(shared, null).canMerge, false);
  const other = taskMerge(shared, { ...open, isolated: false });
  assert.deepEqual([other.canMerge, other.sharedBranch?.name, other.runWorktree], [true, "task-one", undefined]);
});

test("changes that no commit holds are named once the task rests", () => {
  const run = { worktree_path: "/w", branch: "task-one", base_branch: "main" };
  const dirty = (isolated) => ({ isolated, base: "main", branch: branch({ checkout: { path: "/w", dirty: true } }) });
  assert.equal(taskMerge({ status: "review", run }, dirty(true)).uncommitted, true);
  assert.equal(taskMerge({ status: "done", run }, dirty(true)).uncommitted, true);
  // It is still at work, or the changes in a shared checkout can be anyone's.
  assert.equal(taskMerge({ status: "running", run }, dirty(true)).uncommitted, false);
  assert.equal(taskMerge({ status: "review", run: { base_branch: "main" } }, dirty(false)).uncommitted, false);
  assert.equal(taskMerge({ status: "review", run }, { isolated: true, base: "main", branch: branch() }).uncommitted, false);
  assert.equal(taskMerge({ status: "review", run }, null).uncommitted, false);
});

test("a done task leaves its issue to close only while that is in review", () => {
  const issue = { id: "i", identifier: "ABC-1", status: "in_review" };
  assert.equal(issueToClose({ status: "done", issue }), issue);
  for (const status of ["in_progress", "done", "cancelled", "todo", "triage"]) {
    assert.equal(issueToClose({ status: "done", issue: { ...issue, status } }), null, status);
  }
  assert.equal(issueToClose({ status: "review", issue }), null);
  assert.equal(issueToClose({ status: "done", issue, question: {} }), null);
  assert.equal(issueToClose({ status: "done" }), null);
});
