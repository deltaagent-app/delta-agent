// The panel's reading of project membership must match the
// server's AccountProjectRole: an admin and an account with every project
// keep their role everywhere; a limited account holds its grant, capped by
// its own role, and reaches nothing else.

import test from "node:test";
import assert from "node:assert/strict";
import { capGrants, grantRoles, isLimited, roleInProject } from "../src/lib/projectAccess.ts";

const grants = [
  { project_id: "prj_a", role: "operator" },
  { project_id: "prj_b", role: "viewer" },
];

test("an account's role in a project", () => {
  const cases = [
    ["no account: the fallback", null, "prj_z", "admin"],
    ["every project", { role: "operator", all_projects: true }, "prj_z", "operator"],
    ["an older server sends no flag", { role: "viewer" }, "prj_z", "viewer"],
    ["an admin, whatever the flag", { role: "admin", all_projects: false }, "prj_z", "admin"],
    ["granted", { role: "operator", all_projects: false, projects: grants }, "prj_a", "operator"],
    ["granted less", { role: "operator", all_projects: false, projects: grants }, "prj_b", "viewer"],
    ["capped by the account", { role: "viewer", all_projects: false, projects: grants }, "prj_a", "viewer"],
    ["not granted", { role: "operator", all_projects: false, projects: grants }, "prj_z", null],
  ];
  for (const [name, user, project, want] of cases) {
    assert.equal(roleInProject(user, "admin", project), want, name);
  }
});

test("who is limited", () => {
  assert.equal(isLimited(null), false);
  assert.equal(isLimited({ role: "operator" }), false);
  assert.equal(isLimited({ role: "operator", all_projects: true }), false);
  assert.equal(isLimited({ role: "admin", all_projects: false }), false);
  assert.equal(isLimited({ role: "viewer", all_projects: false }), true);
});

test("grants follow the account's role", () => {
  assert.deepEqual(grantRoles("viewer"), ["viewer"]);
  assert.deepEqual(grantRoles("operator"), ["viewer", "operator"]);
  assert.deepEqual(capGrants(grants, "viewer"), [
    { project_id: "prj_a", role: "viewer" },
    { project_id: "prj_b", role: "viewer" },
  ]);
  assert.deepEqual(capGrants(grants, "operator"), grants);
});
