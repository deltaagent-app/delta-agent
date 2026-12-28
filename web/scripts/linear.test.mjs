import test from "node:test";
import assert from "node:assert/strict";
import { assertLinear } from "./linear.mjs";

const spaces = (n) => `${" ".repeat(n)}x`;

test("the linear check passes a linear parser and fails a quadratic one", () => {
  assertLinear((text) => text.split(" "), spaces);
  // Backtracks from every space: the regex mistake the check is there to catch.
  // A quarter of the length keeps the rounds short.
  assert.throws(() => assertLinear((text) => / +$/.test(text), (n) => spaces(n / 4)), /not linear/);
});
