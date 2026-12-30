// Unit tests for lib/modelMenu.ts: a model another plan pays for never mixes
// with the app's own (npm test).

import test from "node:test";
import assert from "node:assert/strict";
import { splitByPlan } from "../src/lib/modelMenu.ts";

const own = (id) => ({ id });
const go = (id) => ({ id, plan: "OpenCode Go" });

test("an app's own models form no extra group", () => {
  assert.deepEqual(splitByPlan([own("opus"), own("sonnet")]), { own: [own("opus"), own("sonnet")], plans: [] });
  assert.deepEqual(splitByPlan([]), { own: [], plans: [] });
});

test("the models of each other plan stand together, in the menu's order", () => {
  const other = { id: "x/one", plan: "Another plan" };
  assert.deepEqual(splitByPlan([go("glm"), own("opus"), other, go("kimi")]), {
    own: [own("opus")],
    plans: [
      { plan: "OpenCode Go", items: [go("glm"), go("kimi")] },
      { plan: "Another plan", items: [other] },
    ],
  });
});
