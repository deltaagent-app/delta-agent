import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { adviceFor, advisedTasks, settlesAdvice } = await import("../src/lib/requestAdvice.ts");
const { describeAdvice } = await import("../src/lib/mockTaskDecisions.ts");

const advice = (id, request_id, state = "open", task_id = "tsk_a") => ({ id, task_id, request_id, option: 0, label: "Yes", reason: "Safe.", state, created_at: "" });
const thread = (...list) => [{ seq: 1, advice: list }, { seq: 2 }];

test("a recommendation stands beside the request it was made for and no other", () => {
  const messages = thread(advice("adv_1", "req_1"));
  assert.equal(adviceFor(messages, "tsk_a", { request_id: "req_1" })?.id, "adv_1");
  // The same command asked again, a server that cannot tell, no request, another task.
  assert.equal(adviceFor(messages, "tsk_a", { request_id: "req_2" }), undefined);
  assert.equal(adviceFor(messages, "tsk_a", {}), undefined);
  assert.equal(adviceFor(messages, "tsk_a", undefined), undefined);
  assert.equal(adviceFor(messages, "tsk_b", { request_id: "req_1" }), undefined);
  assert.equal(adviceFor(thread(advice("adv_1", "req_1", "answered")), "tsk_a", { request_id: "req_1" }), undefined);
});

test("only a change of a request with an open recommendation reads the thread again", () => {
  const tasks = advisedTasks(thread(advice("adv_1", "req_1"), advice("adv_2", "req_2", "closed", "tsk_b")));
  assert.deepEqual([...tasks], ["tsk_a"]);
  assert.equal(settlesAdvice({ type: "task.updated", task_id: "tsk_a" }, tasks), true);
  assert.equal(settlesAdvice({ type: "message.created", task_id: "tsk_a" }, tasks), false);
  assert.equal(settlesAdvice({ type: "task.updated", task_id: "tsk_b" }, tasks), false);
  assert.equal(settlesAdvice({ type: "queue.updated" }, tasks), false);
});

test("the demo closes a recommendation once another request is open", () => {
  const [message] = describeAdvice(thread(advice("adv_1", "req_1"), advice("adv_2", "req_0", "answered")), () => "req_2");
  assert.deepEqual(message.advice.map(({ state }) => state), ["closed", "answered"]);
  assert.equal(describeAdvice(thread(advice("adv_1", "req_1")), () => "req_1")[0].advice[0].state, "open");
});
