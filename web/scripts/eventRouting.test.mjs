// Event routing keeps each SSE frame on the reads it can change. A message of
// one task belongs to that task's conversation alone; task/run events belong
// to the task, dashboard and lists; issue events belong to the issue lists.

import test from "node:test";
import assert from "node:assert/strict";
import {
  isArtifactEvent,
  isArtifactFor,
  isAutomationEvent,
  isDashboardEvent,
  isIssueEvent,
  isLearningEvent,
  isProjectListEvent,
  isTaskDetailEvent,
  isTaskLifecycleEvent,
  isTaskListEvent,
  isTerminalEvent,
  isNotificationEvent,
  isWaitingEvent,
} from "../src/lib/eventRouting.ts";
import { sameMessage, sameResponse } from "../src/lib/sameResponse.ts";

const event = (type, extra = {}) => ({ type, ...extra });

test("message.appended only belongs to the conversation", () => {
  const msg = event("message.appended", { task_id: "tsk_a", seq: 4 });
  assert.equal(isTaskLifecycleEvent(msg), false);
  assert.equal(isTaskListEvent(msg), false);
  assert.equal(isDashboardEvent(msg), false);
  assert.equal(isWaitingEvent(msg), false);
  assert.equal(isNotificationEvent(msg), false);
  assert.equal(isProjectListEvent(msg), false);
  assert.equal(isIssueEvent(msg), false);
  assert.equal(isArtifactEvent(msg), false);
  assert.equal(isLearningEvent(msg), false);
  assert.equal(isAutomationEvent(msg), false);
  assert.equal(isTaskDetailEvent(msg, "tsk_a"), false);
  assert.equal(isTerminalEvent(msg, "tsk_a"), false);
});

test("run and task events reach the task, dashboard counts and lists", () => {
  for (const type of ["task.created", "task.updated", "task.deleted", "run.updated"]) {
    const ev = event(type, { task_id: "tsk_a" });
    assert.equal(isTaskLifecycleEvent(ev), true, type);
    assert.equal(isTaskListEvent(ev), true, type);
    assert.equal(isDashboardEvent(ev), true, type);
    assert.equal(isWaitingEvent(ev), true, type);
    assert.equal(isNotificationEvent(ev), true, type);
    assert.equal(isProjectListEvent(ev), true, type);
    assert.equal(isTaskDetailEvent(ev, "tsk_a"), true, type);
    if (type !== "task.created") {
      assert.equal(isTaskDetailEvent(ev, "tsk_b"), false, type);
    }
    assert.equal(isTerminalEvent(ev, "tsk_a"), true, type);
    assert.equal(isTerminalEvent(ev, "tsk_b"), false, type);
  }
  // A new task may be a subtask or follow-up the parent's detail view lists.
  assert.equal(isTaskDetailEvent(event("task.created", { task_id: "tsk_child" }), "tsk_parent"), true);
  assert.equal(
    isTaskDetailEvent(event("task.updated", { task_id: "tsk_child" }), "tsk_parent", new Set(["tsk_child"])),
    true,
  );
  assert.equal(isTaskDetailEvent(event("run.updated", { task_id: "tsk_other" }), "tsk_a"), false);
});

test("queue changes reach the lists and the task detail", () => {
  const queue = event("queue.updated");
  assert.equal(isTaskListEvent(queue), true);
  assert.equal(isDashboardEvent(queue), true);
  assert.equal(isTaskDetailEvent(queue, "tsk_any"), true);
});

test("issue events belong to the issue lists and waiting, not the task lists", () => {
  for (const type of ["issue.created", "issue.updated", "issue.deleted"]) {
    const ev = event(type, { issue_id: "iss_1" });
    assert.equal(isIssueEvent(ev), true, type);
    assert.equal(isWaitingEvent(ev), true, type);
    assert.equal(isNotificationEvent(ev), false, type);
    assert.equal(isAutomationEvent(ev), true, type);
    assert.equal(isDashboardEvent(ev), false, type);
    assert.equal(isTaskListEvent(ev), false, type);
    assert.equal(isProjectListEvent(ev), false, type);
  }
});

test("updates.updated refreshes the dashboard and not task views", () => {
  const update = event("updates.updated");
  assert.equal(isDashboardEvent(update), true);
  assert.equal(isTaskListEvent(update), false);
  assert.equal(isTaskLifecycleEvent(update), false);
  assert.equal(isWaitingEvent(update), false);
  assert.equal(isProjectListEvent(update), false);
  assert.equal(isTaskDetailEvent(update, "tsk_a"), false);
  assert.equal(isTerminalEvent(update, "tsk_a"), false);
});

test("artifact and learning events stay with their readers", () => {
  const artifact = event("artifact.updated", { artifact_id: "art_1", task_id: "tsk_a" });
  assert.equal(isArtifactEvent(artifact), true);
  assert.equal(isArtifactFor(artifact, "art_1"), true);
  assert.equal(isArtifactFor(artifact, "art_2"), false);
  assert.equal(isDashboardEvent(artifact), false);
  assert.equal(isTaskListEvent(artifact), false);

  const learning = event("learning.proposed", { task_id: "tsk_a" });
  assert.equal(isLearningEvent(learning), true);
  assert.equal(isDashboardEvent(learning), true);
  assert.equal(isProjectListEvent(learning), true);
  assert.equal(isTaskListEvent(learning), false);
});

test("sameResponse ignores only the top-level generated_at stamp", () => {
  assert.equal(
    sameResponse(
      { counts: { running: 1 }, generated_at: "2026-12-17T10:00:00Z" },
      { counts: { running: 1 }, generated_at: "2026-12-17T10:00:01Z" },
    ),
    true,
  );
  assert.equal(
    sameResponse(
      { counts: { running: 1 }, generated_at: "2026-12-17T10:00:00Z" },
      { counts: { running: 2 }, generated_at: "2026-12-17T10:00:01Z" },
    ),
    false,
  );
  assert.equal(
    sameResponse(
      { nested: { generated_at: "a" } },
      { nested: { generated_at: "b" } },
    ),
    false,
  );
  assert.equal(sameResponse([1, { a: "x" }], [1, { a: "x" }]), true);
  assert.equal(sameResponse([1, { a: "x" }], [1, { a: "y" }]), false);
  assert.equal(sameResponse(new Map([["a", 1]]), new Map([["a", 1]])), true);
  assert.equal(sameResponse(new Map([["a", 1]]), new Map([["a", 2]])), false);
  assert.equal(sameResponse(null, { a: 1 }), false);
  assert.equal(sameResponse({ a: 1 }, { a: 1, b: undefined }), false);
});

test("sameMessage redraws a message only when what its block shows changed", () => {
  const message = {
    id: "msg_1",
    run_id: "run_1",
    seq: 7,
    role: "assistant",
    kind: "text",
    content: "Done.",
    partial: false,
    created_at: "2026-12-17T10:00:00Z",
  };
  // A refetch or resync hands back a new object for the same message.
  assert.equal(sameMessage(message, { ...message }), true);
  // Fields outside the block do not redraw it.
  assert.equal(sameMessage(message, { ...message, seq: 9, run_id: "run_2" }), true);
  // A streaming message that grew, or settled, does.
  assert.equal(sameMessage(message, { ...message, content: "Done. More." }), false);
  assert.equal(sameMessage({ ...message, partial: true }, message), false);
  assert.equal(sameMessage(message, { ...message, id: "msg_2" }), false);
  // A status line's wording is compared by value.
  const status = {
    ...message,
    role: "system",
    kind: "status",
    content_msg: { code: "server.status.answeredByRule", params: { rule: "a" } },
  };
  assert.equal(
    sameMessage(status, { ...status, content_msg: { code: "server.status.answeredByRule", params: { rule: "a" } } }),
    true,
  );
  assert.equal(
    sameMessage(status, { ...status, content_msg: { code: "server.status.answeredByRule", params: { rule: "b" } } }),
    false,
  );
});
