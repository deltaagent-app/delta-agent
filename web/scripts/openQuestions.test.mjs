// Unit tests for lib/openQuestions.ts, the questions Codex asks without
// waiting for the answer (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { answerMessage, openQuestions, questionsIn } = await import("../src/lib/openQuestions.ts");

let seq = 0;
const message = (role, kind, content, more = {}) => ({
  id: `m${++seq}`, run_id: "run_1", seq, role, kind, content, partial: false, created_at: "", ...more,
});
const ask = (questions, more = {}) =>
  message("tool", "tool_use", JSON.stringify({ name: "request_user_input_async", call_id: "c", arguments: { questions } }), {
    tool_name: "request_user_input_async", ...more,
  });
const titles = (messages, run = "run_1") => openQuestions(messages, run).map((question) => question.title);

test("a call names its questions and their options", () => {
  const [colour, size] = questionsIn(ask([{ title: " Which colour? ", options: ["Red", "", 3, "Blue"] }, { title: "Which size?" }]));
  assert.deepEqual([colour.title, colour.options], ["Which colour?", ["Red", "Blue"]]);
  assert.deepEqual([size.title, size.options], ["Which size?", []]);
  assert.notEqual(colour.key, size.key);
});

test("anything else asks nothing", () => {
  assert.deepEqual(questionsIn(message("tool", "tool_use", "{}", { tool_name: "exec_command" })), []);
  assert.deepEqual(questionsIn(message("assistant", "text", "Which colour?")), []);
  for (const content of ["", "not json", "null", "[]", "{}", '{"arguments":"x"}', '{"arguments":{"questions":{}}}']) {
    assert.deepEqual(questionsIn(message("tool", "tool_use", content, { tool_name: "request_user_input_async" })), [], content);
  }
  assert.deepEqual(questionsIn(ask([null, "x", { title: 4 }, { title: "  " }])), []);
});

test("a question is open until the person's next message", () => {
  const first = ask([{ title: "First?" }]);
  const reply = message("assistant", "text", "Going on.");
  const second = ask([{ title: "Second?" }, { title: "Third?" }]);
  assert.deepEqual(titles([message("user", "text", "Go"), first, reply, second]), ["First?", "Second?", "Third?"]);
  assert.deepEqual(titles([first, message("user", "text", "Yes"), reply]), []);
  assert.deepEqual(titles([first, message("user", "text", "Yes"), second]), ["Second?", "Third?"]);
  // A subtask's outcome answers nothing.
  assert.deepEqual(titles([first, message("user", "text", "## Subtask outcome: Docs\n\nDone.")]), ["First?"]);
});

test("an earlier attempt's question is not open", () => {
  const old = ask([{ title: "Old?" }], { run_id: "run_0" });
  assert.deepEqual(titles([old, message("assistant", "text", "Hi")]), []);
  assert.equal(openQuestions([old], undefined).length, 1);
});

test("the answers are one message, each under its question", () => {
  const questions = questionsIn(ask([{ title: "Which colour?\n\nFor the header.", options: ["Red"] }, { title: "Which size?" }, { title: "When?" }]));
  const [colour, size, when] = questions.map((question) => question.key);
  assert.equal(
    answerMessage(questions, { [colour]: "Red", [size]: "  ", [when]: " Friday " }),
    "> Which colour?\n>\n> For the header.\n\nRed\n\n> When?\n\nFriday",
  );
  assert.equal(answerMessage(questions, {}), "");
});
