import type { Project } from "./api";

/* The branches no agent merges into by itself, per project
   (Project.protected_branches). No React, so node --test can import it. */

/** The names in a comma-separated field, each once. */
export function parseBranches(text: string): string[] {
  return [...new Set(text.split(",").map((name) => name.trim()).filter(Boolean))];
}

type Guarded = Pick<Project, "id" | "name" | "protected_branches">;

/** The projects an agent works in: those with protected branches, and the names of those without. */
export function protectedBranches(projects: readonly Guarded[], linked?: readonly string[]) {
  const mine = projects.filter(({ id }) => !linked || linked.includes(id));
  return {
    guarded: mine.filter((project) => project.protected_branches?.length)
      .map(({ id, name, protected_branches: branches = [] }) => ({ id, name, branches })),
    open: mine.filter((project) => !project.protected_branches?.length).map(({ name }) => name),
  };
}
