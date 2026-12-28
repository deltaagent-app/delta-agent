import test from "node:test";
import assert from "node:assert/strict";
import { codeReference } from "../src/lib/codeReferences.ts";

test("a place in the code reads as path and line", () => {
  for (const [href, shown] of [
    ["internal/app/run.go", "internal/app/run.go"],
    ["internal/app/run.go:12", "internal/app/run.go:12"],
    ["internal/app/run.go#L12", "internal/app/run.go:12"],
    ["./run.go#L12-L20", "./run.go:12-20"],
    ["run.go#L12C3-L20C1", "run.go:12-20"],
    ["/home/me/app/run.go:12", "/home/me/app/run.go:12"],
    ["/home/me/app/run.go", "/home/me/app/run.go"],
    ["/home/me/app/Makefile#L3", "/home/me/app/Makefile:3"],
    ["docs/a%20b.md", "docs/a b.md"],
    ["docs/100%.md", "docs/100%.md"],
  ]) assert.equal(codeReference(href), shown, href);
});

test("a link that goes somewhere stays a link", () => {
  for (const href of [
    "https://example.test/run.go#L12", "mailto:a@example.test", "//example.test/run.go", "#notes", "?tab=2",
    "/tasks/tsk_1", "/issues/ABC-12", "/api/files/run.go", "/artifacts/report.html", "", undefined, 42,
  ]) assert.equal(codeReference(href), undefined, String(href));
});
