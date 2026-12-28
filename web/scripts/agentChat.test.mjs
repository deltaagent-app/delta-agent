import test from "node:test";
import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import "./resolve-ts.mjs";
const {
  chatTurns,
  pageHost,
  replySources,
  sendProblem,
  sentHistory,
  suggestedReplies,
  threadTitle,
  turnFailure,
  wasRead,
} = await import("../src/lib/agentChat.ts");

test("a thread is named after the first line of its first message", () => {
  assert.equal(threadTitle("\n  ## Plan the **spring** launch\nmore"), "Plan the spring launch");
  assert.equal(threadTitle("- [Compare](https://example.test) `two` options"), "Compare two options");
  const long = threadTitle("word ".repeat(40), 30);
  assert.ok(long.endsWith("…") && Array.from(long).length <= 30, long);
  assert.equal(threadTitle("   \n "), "");
  // A long line keeps its first sentence; a short one stays whole.
  assert.equal(
    threadTitle("Help me name a small neighbourhood book club. Ask me one clarifying question first, please."),
    "Help me name a small neighbourhood book club.",
  );
  assert.equal(threadTitle("Why? Because."), "Why? Because.");
  // Never splits a character outside the Basic Multilingual Plane.
  assert.equal(threadTitle("😀".repeat(10), 5), "😀😀😀😀…");
});

const msg = (seq, role, extra = {}) => ({
  seq, turn: role === "user" ? seq : seq - 1, role, content: `m${seq}`, created_at: "", ...extra,
});

test("turns pair replies and fold a retried question into its last attempt", () => {
  const turns = chatTurns([
    msg(1, "user", { state: "completed" }),
    msg(2, "assistant"),
    msg(3, "user", { state: "failed", failure: "interrupted", content: "again" }),
    msg(4, "user", { state: "cancelled", content: "again" }),
    msg(5, "user", { state: "pending", content: "again" }),
  ]);
  assert.equal(turns.length, 2);
  assert.equal(turns[0].reply?.seq, 2);
  assert.equal(turns[1].opener.seq, 5);
  assert.deepEqual(turns[1].earlier.map((m) => m.seq), [3, 4]);
  // A different question after a failure stays its own turn.
  assert.equal(chatTurns([msg(1, "user", { state: "failed" }), msg(2, "user", { state: "pending" })]).length, 2);
});

test("a stopped reply stays on screen and is sent on only once continued", () => {
  const messages = [
    msg(1, "user", { state: "completed" }),
    msg(2, "assistant"),
    msg(3, "user", { state: "cancelled", content: "again" }),
    msg(4, "assistant", { stopped: true, content: "Half an" }),
    msg(5, "user", { state: "pending", content: "again" }),
  ];
  const turns = chatTurns(messages);
  assert.deepEqual(turns.map((turn) => [turn.opener.seq, turn.reply?.seq, turn.earlier.length]), [[1, 2, 0], [3, 4, 0], [5, undefined, 0]]);
  assert.deepEqual(sentHistory(messages).map((m) => m.seq), [1, 2]);
  messages[2].continued = true;
  assert.deepEqual(sentHistory(messages).map((m) => m.seq), [1, 2, 3, 4]);
});

test("suggested replies come only from a closing question with a short list", () => {
  const ask = "Happy to help.\n\nWho is the page **for**?\n\n- Small teams\n- **Enterprise** buyers\n1. [Agencies](https://x.test)\n";
  assert.deepEqual(suggestedReplies(ask), ["Small teams", "Enterprise buyers", "Agencies"]);
  assert.deepEqual(suggestedReplies("Pick one:\n- A\n- B\n\nWhich fits best?"), ["A", "B"]);
  // A list that is the body of an answer, not a menu.
  assert.deepEqual(suggestedReplies("Ideas?\n\n- A\n- B\n\nThose are my picks. ".repeat(1) + "x".repeat(300)), []);
  assert.deepEqual(suggestedReplies("Here are the steps.\n- A\n- B"), []);
  assert.deepEqual(suggestedReplies("Which?\n- only one"), []);
  assert.deepEqual(suggestedReplies("Which?\n- A\n  - nested\n- B"), []);
  assert.deepEqual(suggestedReplies("Which?\n```\n- A\n- B\n```"), []);
  assert.deepEqual(suggestedReplies(`Which?\n- ${"long ".repeat(40)}\n- B`), []);
});

test("the server finds the same replies to choose from", () => {
  const cases = JSON.parse(readFileSync(new URL("../../internal/orchestrator/testdata/reply_options.json", import.meta.url), "utf8"));
  assert.ok(cases.length >= 20);
  for (const { name, reply, options } of cases) assert.deepEqual(suggestedReplies(reply), options, name);
});

test("sources list each linked page once, outside code", () => {
  const sources = replySources(
    "See [the guide](https://www.example.test/guide) and <https://docs.example.test/a>.\n" +
    "Also https://example.test/guide, again [Guide](https://www.example.test/guide).\n" +
    "`https://code.example.test` and [mail](mailto:a@b.test)\n```\nhttps://fenced.example.test\n```",
  );
  assert.deepEqual(sources.map((s) => [s.title, s.host]), [
    ["the guide", "example.test"],
    ["docs.example.test/a", "docs.example.test"],
    ["example.test/guide", "example.test"],
  ]);
});

test("send failures and turn failures map to what the person can do", () => {
  assert.equal(sendProblem(new TypeError("Failed to fetch")), "offline");
  assert.equal(sendProblem({ status: 409, code: "paused" }), "paused");
  assert.equal(sendProblem({ status: 409, code: "queue_full" }), "busy");
  assert.equal(sendProblem({ status: 409, code: "illegal_transition" }), "conflict");
  for (const code of ["blocked_by_preferences", "claude_account_removed", "claude_account_not_allowed", "claude_account_per_turn", "model_unavailable"]) {
    assert.equal(sendProblem({ status: 409, code }), "choice", code);
  }
  assert.equal(sendProblem({ status: 404, code: "not_found" }), "missing");
  assert.equal(sendProblem({ status: 503, code: "unavailable" }), "offline");
  assert.equal(turnFailure("usage_exhausted"), "usage_exhausted");
  assert.equal(turnFailure("provider_disabled"), "provider_disabled");
  assert.equal(turnFailure("isolation_unavailable"), "isolation_unavailable");
  assert.equal(turnFailure("model_blocked"), "model_blocked");
  assert.equal(turnFailure("something_new"), "unknown");
  assert.equal(turnFailure(undefined), "unknown");
});

test("a link counts as read only when web research opened that page", () => {
  const research = { pages: [
    { url: "https://www.example.test/guide/", state: "read" },
    { url: "https://down.example.test/a", state: "failed", reason: "timeout" },
  ] };
  assert.equal(wasRead("http://example.test/guide#part", research), true);
  assert.equal(wasRead("https://example.test/guide?page=2", research), false);
  assert.equal(wasRead("https://down.example.test/a", research), false);
  assert.equal(wasRead("https://example.test/guide", undefined), false);
  assert.equal(pageHost("https://www.example.test:8443/x"), "example.test:8443");
  assert.equal(pageHost("not an address"), "not an address");
});
