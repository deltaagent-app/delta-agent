import test from "node:test";
import assert from "node:assert/strict";
import { assertLinear } from "./linear.mjs";

const spaces = (n) => `${" ".repeat(n)}x`;

test("the linear check passes a linear parser", () => {
  assertLinear((text) => text.split(" "), spaces);
});

// The costs are worked out, not measured: how clearly a real quadratic parse
// shows depends on what else the machine does, and this test must not.
test("the linear check fails a quadratic parser and passes a linear one by their cost", () => {
  const perChar = 1 / 5_000; // 1 ms for the short input
  let ms = 0;
  const cost = (run) => {
    run();
    return ms;
  };
  const linear = (text) => { ms = text.length * perChar; };
  const quadratic = (text) => { ms = (text.length * perChar) ** 2; };
  assertLinear(linear, spaces, cost);
  assert.throws(() => assertLinear(quadratic, spaces, cost), /not linear: 4 times the input took 16\.\d\d ms/);
});
