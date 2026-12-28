import test from "node:test";
import assert from "node:assert/strict";
import { personZone } from "../src/lib/timeZone.ts";

test("the account's zone wins over the browser's", () => {
  assert.deepEqual(personZone({ timezone: "Pacific/Auckland" }, "Europe/Amsterdam"), { zone: "Pacific/Auckland", own: true });
});

test("without one the browser's zone decides, else UTC", () => {
  assert.deepEqual(personZone({ timezone: "" }, "Europe/Amsterdam"), { zone: "Europe/Amsterdam", own: false });
  assert.deepEqual(personZone({}, "Asia/Tokyo"), { zone: "Asia/Tokyo", own: false });
  assert.deepEqual(personZone(null, "Asia/Tokyo"), { zone: "Asia/Tokyo", own: false });
  assert.deepEqual(personZone(undefined, ""), { zone: "UTC", own: false });
});
