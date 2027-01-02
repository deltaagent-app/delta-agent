import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";
const { askedHost, heldTasks, pendingQuestions, waitingQuestions } = await import("../src/lib/sandboxAsk.ts");

const sandbox_questions = [
  { id: "late", status: "pending", created_at: "2027-01-01T12:00:09Z" },
  { id: "yes", status: "allowed", created_at: "2027-01-01T12:00:05Z" },
  { id: "first", status: "pending", created_at: "2027-01-01T12:00:01Z" },
];

test("the question that holds its command the longest comes first", () => {
  assert.deepEqual(waitingQuestions(sandbox_questions).map(({ id }) => id), ["first", "late"]);
  assert.deepEqual(waitingQuestions(undefined), []);
});

test("only who operates the project answers, and only while the run waits", () => {
  assert.equal(pendingQuestions({ sandbox_questions, pending_sandbox_questions: 2 }, true).length, 2);
  assert.deepEqual(pendingQuestions({ sandbox_questions, pending_sandbox_questions: 2 }, false), []);
  // The run ended: its rows still say pending.
  assert.deepEqual(pendingQuestions({ sandbox_questions }, true), []);
});

test("a host shows with its port, an IPv6 address in brackets", () => {
  assert.equal(askedHost({ host: "a.test", port: 443 }), "a.test:443");
  assert.equal(askedHost({ host: "::1", port: 80 }), "[::1]:80");
});

test("a working task whose sandbox asks something counts as held up", () => {
  assert.equal(heldTasks({ counts: { needs_input: 2 }, sandbox_questions: 1 }), 3);
  assert.equal(heldTasks({ counts: { needs_input: 2 } }), 2);
  assert.equal(heldTasks(null), 0);
});
