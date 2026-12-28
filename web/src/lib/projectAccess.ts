import type { ProjectGrant, User, UserRole } from "./api";

/*
 * Project membership: an admin can limit an operator or viewer to
 * some projects, each with its own role, never above the account's. The
 * server enforces it on every route; the panel only hides what a person
 * cannot do where they are. This file is plain functions so the mock and
 * the viewer share them.
 */

const RANK: Record<UserRole, number> = { viewer: 1, operator: 2, admin: 3 };

/** True for an account an admin limited to some projects. Older servers omit the flag: every project. */
export function isLimited(user: User | null | undefined): boolean {
  return Boolean(user) && user!.role !== "admin" && user!.all_projects === false;
}

/**
 * The role `user` holds in `projectId`, or null when they do not reach it.
 * `fallback` is the role without an account (the operator token, sign-in off).
 */
export function roleInProject(user: User | null | undefined, fallback: UserRole, projectId: string): UserRole | null {
  if (!user) return fallback;
  if (!isLimited(user)) return user.role;
  const grant = user.projects?.find((g) => g.project_id === projectId);
  if (!grant) return null;
  return RANK[grant.role] > RANK[user.role] ? user.role : grant.role;
}

/** The roles a project grant may hold for an account of `role`. */
export function grantRoles(role: UserRole): ProjectGrant["role"][] {
  return role === "viewer" ? ["viewer"] : ["viewer", "operator"];
}

/** `grants` with every role capped at `role`, for an account whose role was just lowered. */
export function capGrants(grants: ProjectGrant[], role: UserRole): ProjectGrant[] {
  return grants.map((g) => (RANK[g.role] > RANK[role] ? { ...g, role: "viewer" } : g));
}
