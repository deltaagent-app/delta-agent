import test from "node:test";
import assert from "node:assert/strict";
import "./resolve-ts.mjs";

const { shown, standing, suggested, toolCounts, toolInputs, withEdit } = await import("../src/lib/connectionTools.ts");

const tool = (name, rest = {}) => ({ tool: name, setting: "", reads: false, says_reads: false, fingerprint: `f-${name}`, ...rest });

test("a yes ends with the form it was given to, a no does not", () => {
  const changed = { changed: true, reads: true };
  assert.deepEqual(standing(tool("a", { ...changed, setting: "allow" })), { setting: "", reads: false });
  assert.deepEqual(standing(tool("a", { ...changed, setting: "refuse" })), { setting: "refuse", reads: false });
  assert.deepEqual(standing(tool("a", { setting: "allow", reads: true })), { setting: "allow", reads: true });
});

test("only what differs from what stands is sent", () => {
  const a = tool("a", { setting: "allow" });
  const list = { tools: [a, tool("b")] };
  let edits = withEdit({}, a, { setting: "ask", reads: true });
  // A tool that asks is not one that Read only gets.
  assert.deepEqual(toolInputs(list, edits), [{ tool: "a", setting: "ask", reads: false, fingerprint: "f-a" }]);
  edits = withEdit(edits, a, { setting: "allow", reads: false });
  assert.deepEqual(toolInputs(list, edits), []);
});

test("a changed tool can be allowed again", () => {
  const a = tool("a", { setting: "allow", changed: true });
  assert.equal(toolInputs({ tools: [a] }, withEdit({}, a, { setting: "allow", reads: false })).length, 1);
});

test("a pick about another form of the tool is neither shown nor sent", () => {
  const a = tool("a");
  const edits = withEdit({}, a, { setting: "allow", reads: true });
  const later = tool("a", { fingerprint: "other" });
  assert.deepEqual(shown(later, edits), { setting: "", reads: false });
  assert.deepEqual(toolInputs({ tools: [later] }, edits), []);
});

test("a tool that is gone cannot be marked as reading", () => {
  const gone = tool("a", { setting: "allow", reads: true, gone: true, fingerprint: undefined });
  assert.deepEqual(toolInputs({ tools: [gone] }, withEdit({}, gone, { setting: "", reads: true })), [
    { tool: "a", setting: "", reads: false, fingerprint: "" },
  ]);
});

test("the server's word is offered for undecided tools only", () => {
  const list = { tools: [tool("a", { says_reads: true }), tool("b", { says_reads: true, setting: "refuse" }), tool("c"), tool("d", { says_reads: true, gone: true }), tool("e", { says_reads: true, changed: true, setting: "allow" })] };
  assert.deepEqual(suggested(list, {}).map((item) => item.tool), ["a"]);
  assert.deepEqual(suggested(list, withEdit({}, list.tools[0], { setting: "allow", reads: true })), []);
});

test("the counts leave out tools that are gone", () => {
  const tools = [tool("a", { setting: "allow" }), tool("b", { setting: "allow", changed: true }), tool("c", { setting: "ask" }), tool("d", { setting: "allow", gone: true })];
  assert.deepEqual(toolCounts({ tools }), { allow: 1, ask: 1, refuse: 0, open: 1 });
});

test("an API connection has one setting, without a tool", () => {
  const connection = { tool: "", setting: "", reads: false, says_reads: false };
  const edits = withEdit({}, connection, { setting: "allow", reads: false });
  assert.deepEqual(toolInputs({ tools: [], connection }, edits), [{ tool: "", setting: "allow", reads: false, fingerprint: "" }]);
});
