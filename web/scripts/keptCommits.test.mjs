import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { keptChoices, nextKept, shortCommit, waitingKept } = await import("../src/lib/keptCommits.ts");
const { createKeptCommitsMock } = await import("../src/lib/mockKeptCommits.ts");

test("a protected or taken branch can only drop, and nobody chooses during a turn", () => {
  assert.deepEqual(keptChoices({ commits: [] }, true), { use: true, drop: true });
  assert.deepEqual(keptChoices({ commits: [], refused: "protected" }, true), { use: false, drop: true });
  assert.deepEqual(keptChoices({ commits: [], busy: true }, true), { use: false, drop: false });
  assert.deepEqual(keptChoices({ commits: [] }, false), { use: false, drop: false });
});

test("the keyboard goes on to the next commit, else to the one before", () => {
  const commits = ["a", "b", "c"].map((commit) => ({ commit }));
  assert.equal(nextKept(commits, "a"), "b");
  assert.equal(nextKept(commits, "c"), "b");
  assert.equal(nextKept([{ commit: "a" }], "a"), undefined);
  assert.equal(shortCommit("a7e42f90c16d"), "a7e42f90");
  assert.equal(waitingKept({ commits: [{ waiting: true }, { waiting: false }] }), 1);
  assert.equal(waitingKept(null), 0);
});

test("the preview refuses a choice on a branch that moved, and ends with nothing kept", () => {
  const mock = createKeptCommitsMock({ taskId: "t", branch: "b", minutesAgo: () => "", busy: () => false, settled: (text) => text });
  const call = (method, path, body, query = "") => mock.route(method, `/api/tasks/t/kept-commits${path}`, body, new URLSearchParams(query));
  const list = call("GET", "").body;
  assert.equal(mock.taskFields("t").kept_commits, true);
  const [first, second] = list.commits;
  assert.equal(call("GET", `/${first.commit}/diff`, undefined, `tip=${list.tip}`).status, 200);
  const choice = { action: "use", branch: "b", tip: list.tip };
  assert.equal(call("POST", `/${first.commit}`, choice).status, 200);
  assert.equal(call("POST", `/${second.commit}`, choice).body.error.code, "kept_commit_changed");
  assert.equal(call("POST", `/${second.commit}`, { ...choice, action: "drop", tip: first.commit }).status, 200);
  assert.equal(mock.taskFields("t").kept_commits, undefined);
});
