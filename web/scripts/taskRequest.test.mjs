import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { afterMerge, mergeChecks, openableOn, requestStep, requestURL } = await import("../src/lib/taskRequest.ts");

const URL = "https://git.example/acme/app/-/merge_requests/7";
const MERGED_AT = "2026-03-02T10:00:00Z";
const branch = { head: "abc", merged: false, ahead: 2, committed_at: "2026-03-02T09:00:00Z" };

/** The step of a finished task with commits of its own, on a machine that can open requests. */
const step = ({ task = {}, url, status, merge, ...rest } = {}) => requestStep({
  task: { status: "review", run: { pr_url: url }, ...(merge ? { merge_follow: { merge } } : {}), ...task },
  merge: { uncommitted: false },
  branch, branchKnown: true, targetKnown: true, provider: "gitlab",
  status: status && { url, state: "open", review: "none", head_commit: "abc", ...status },
  ...rest,
});

test("without a request the card leads with opening one", () => {
  assert.deepEqual(step(), { kind: "open", earlier: null });
  assert.deepEqual(step({ task: { status: "done" } }), { kind: "open", earlier: null });
});

test("without a usable Git connection the card stays as it was", () => {
  assert.deepEqual(step({ provider: undefined }), { kind: "plain" });
  assert.deepEqual(step({ provider: undefined, url: URL, status: { state: "closed" } }), { kind: "plain" });
});

test("a question, a task that still works and a branch with nothing to bring go by no request", () => {
  assert.deepEqual(step({ task: { question: true } }), { kind: "plain" });
  for (const status of ["running", "needs_input", "failed", "stopped"]) assert.deepEqual(step({ task: { status } }), { kind: "plain" });
  assert.deepEqual(step({ branch: undefined }), { kind: "plain" });
  assert.deepEqual(step({ branch: { ...branch, merged: true, ahead: 0 } }), { kind: "plain" });
});

test("what is not known yet offers nothing", () => {
  assert.deepEqual(step({ branchKnown: false, branch: undefined }), { kind: "loading" });
  assert.deepEqual(step({ targetKnown: false, provider: undefined }), { kind: "loading" });
});

test("changes that are not committed come first", () => {
  const dirty = (more) => requestStep({
    task: { status: "review", run: {} }, merge: { uncommitted: true }, branch, branchKnown: true, targetKnown: true, provider: "gitlab", ...more,
  });
  assert.deepEqual(dirty({}), { kind: "commit" });
  assert.deepEqual(dirty({ branch: { ...branch, merged: true, ahead: 0 } }), { kind: "commit" });
  assert.deepEqual(dirty({ provider: undefined }), { kind: "plain" });
});

test("an open request is what the person reviews: also a draft, with a failed pipeline, or unread", () => {
  const review = { kind: "review", approved: false, update: null };
  assert.deepEqual(step({ url: URL, status: {} }), review);
  assert.deepEqual(step({ url: URL, status: { draft: true } }), review);
  assert.deepEqual(step({ url: URL, status: { ci: "failure" } }), review);
  assert.deepEqual(step({ url: URL }), { ...review, update: "maybe" });
  assert.deepEqual(step({ url: URL, status: { error: "unreachable", state: "unknown" } }), { ...review, update: "maybe" });
  // Its link needs no connection.
  assert.deepEqual(step({ url: URL, status: {}, provider: undefined }), review);
});

test("approved is not merged, and a draft is not approved", () => {
  assert.deepEqual(step({ url: URL, status: { review: "approved" } }), { kind: "review", approved: true, update: null });
  assert.equal(step({ url: URL, status: { review: "approved", draft: true } }).approved, false);
});

test("commits the open request does not have can be pushed", () => {
  assert.equal(step({ url: URL, status: { head_commit: "older" } }).update, "now");
  assert.equal(step({ url: URL, status: { head_commit: undefined } }).update, "maybe");
});

test("a request beside work that was merged here keeps its link while it is open", () => {
  const onBase = { ...branch, merged: true };
  assert.deepEqual(step({ url: URL, branch: onBase, status: {} }), { kind: "review", approved: false, update: null });
  assert.deepEqual(step({ url: URL, branch: onBase }), { kind: "plain" });
});

test("a request that was closed without a merge gives way to a new one", () => {
  assert.deepEqual(step({ url: URL, status: { state: "closed" } }), { kind: "open", earlier: "closed" });
});

test("a merged request leads with nothing, noticed or read, also without a connection", () => {
  const merged = { kind: "merged", differs: false };
  assert.deepEqual(step({ url: URL, status: { state: "merged" } }), merged);
  assert.deepEqual(step({ url: URL, merge: { url: URL, commit: "abc", merged_at: MERGED_AT }, provider: undefined }), merged);
  // Opened on the host, and found by its branch.
  assert.deepEqual(step({ merge: { url: URL, commit: "abc", merged_at: MERGED_AT } }), merged);
  // An older request was merged; the recorded one is still open.
  assert.equal(step({ url: `${URL}1`, status: {}, merge: { url: URL, commit: "abc", merged_at: MERGED_AT } }).kind, "review");
});

test("work after the merge wants a request of its own", () => {
  const merge = { url: URL, commit: "first", merged_at: MERGED_AT };
  assert.deepEqual(step({ url: URL, merge }), { kind: "merged", differs: true });
  const later = { ...branch, committed_at: "2026-03-02T11:00:00Z" };
  assert.deepEqual(step({ url: URL, merge, branch: later }), { kind: "open", earlier: "merged" });
  assert.deepEqual(step({ url: URL, merge, branch: later, provider: undefined }), { kind: "plain" });
  assert.deepEqual(step({ url: URL, merge, branch: { ...later, merged: true } }), { kind: "merged", differs: false });
});

test("the address is the recorded one, else that of the merge that was noticed", () => {
  assert.equal(requestURL({ run: { pr_url: URL }, merge_follow: { merge: { url: "other" } } }), URL);
  assert.equal(requestURL({ run: {}, merge_follow: { merge: { url: URL } } }), URL);
  assert.equal(requestURL({}), undefined);
});

test("a request opens on the first wanted provider that is set up", () => {
  const target = { providers: [{ provider: "github", installed: false }, { provider: "gitlab", installed: true }] };
  assert.equal(openableOn(target, true, [undefined, "github", "gitlab"]), "gitlab");
  assert.equal(openableOn(target, true, ["github"]), undefined);
  assert.equal(openableOn(target, true, [undefined]), undefined);
  assert.equal(openableOn(target, false, ["gitlab"]), undefined);
  assert.equal(openableOn(null, true, ["gitlab"]), undefined);
});

test("the last word of the agent on a merged task", () => {
  const news = (seq, state, actions, event = "merged") => ({ seq, role: "user", state, follow_up: { tasks: [{ id: "one", event }] }, actions });
  const close = (state) => [{ name: "close_task", state, tasks: [{ id: "one" }] }];
  assert.deepEqual(mergeChecks([]), {});
  assert.deepEqual(mergeChecks([news(3, "completed", [], "review")]), {});
  assert.deepEqual(mergeChecks([news(3, "pending")]), { one: { state: "checking", turn: 3 } });
  assert.deepEqual(mergeChecks([news(3, "completed")]), { one: { state: "left", turn: 3 } });
  assert.deepEqual(mergeChecks([news(3, "failed")]), { one: { state: "failed", turn: 3 } });
  assert.deepEqual(mergeChecks([news(3, "completed", close("waiting"))]), { one: { state: "proposed", turn: 3 } });
  assert.deepEqual(mergeChecks([news(3, "completed", close("rejected"))]), { one: { state: "left", turn: 3 } });
  // A later turn, which the person started, has the last word.
  assert.deepEqual(mergeChecks([news(3, "completed"), { seq: 5, role: "user", state: "completed", actions: close("waiting") }]), { one: { state: "proposed", turn: 5 } });
  // Closing a task nothing was merged for says nothing about a merge.
  assert.deepEqual(mergeChecks([{ seq: 5, role: "user", state: "completed", actions: close("waiting") }]), {});
});

test("what the card says after the merge", () => {
  const now = Date.parse(MERGED_AT) + 60_000;
  const ask = (more) => afterMerge({ follow: undefined, mergedAt: MERGED_AT, check: undefined, held: false, now, ...more });
  assert.equal(ask(), "checking");
  assert.equal(ask({ now: now + 3_600_000 }), "unasked");
  assert.equal(ask({ mergedAt: undefined }), "unasked");
  assert.equal(ask({ held: true }), "held");
  assert.equal(ask({ held: true, check: { state: "left", turn: 1 } }), "left");
  assert.equal(ask({ follow: { keep_open: true }, check: { state: "proposed", turn: 1 } }), "kept");
});
