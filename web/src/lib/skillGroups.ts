import { formatLocale, t } from "../i18n";

/* ── Skill groups ──────────────────────────────────────────────────────────
 *
 * A skill names at most one group (Skill.group, "" for none). The library and
 * the skill pickers list skills under one collapsible heading per group.
 */

/** Key of the ungrouped bucket. A named group's key is never empty. */
export const UNGROUPED_KEY = "";

export interface SkillGroup<T> {
  /** Case-insensitive identity: "Code review" and "code review" share one. */
  key: string;
  /** The spelling shown, taken from the first skill in the group. */
  label: string;
  items: T[];
}

/** Trims and collapses inner whitespace, as the server stores it. */
export function normalizeSkillGroup(group: string | undefined): string {
  return (group ?? "").trim().split(/\s+/).filter(Boolean).join(" ");
}

export function skillGroupKey(group: string | undefined): string {
  return normalizeSkillGroup(group).toLocaleLowerCase();
}

/**
 * Buckets skills by group. Groups sort by name with "Ungrouped" last; skills
 * keep the order they were given in.
 */
export function groupSkills<T extends { group?: string }>(skills: readonly T[]): SkillGroup<T>[] {
  const byKey = new Map<string, SkillGroup<T>>();
  for (const skill of skills) {
    const label = normalizeSkillGroup(skill.group);
    const key = label.toLocaleLowerCase();
    let bucket = byKey.get(key);
    if (!bucket) {
      bucket = { key, label: label || t("skillGroups.ungrouped"), items: [] };
      byKey.set(key, bucket);
    }
    bucket.items.push(skill);
  }
  return [...byKey.values()].sort((a, b) => {
    if (a.key === UNGROUPED_KEY) return 1;
    if (b.key === UNGROUPED_KEY) return -1;
    return a.label.localeCompare(b.label, formatLocale(), { sensitivity: "base" });
  });
}

/**
 * True when headings add nothing: every skill is ungrouped. One named group
 * still gets its heading, so the name is visible.
 */
export function isFlat<T>(groups: readonly SkillGroup<T>[]): boolean {
  return groups.length === 0 || (groups.length === 1 && groups[0].key === UNGROUPED_KEY);
}

/** The distinct group names in use, sorted, for the group field's suggestions. */
export function skillGroupNames(skills: readonly { group?: string }[]): string[] {
  return groupSkills(skills)
    .filter((group) => group.key !== UNGROUPED_KEY)
    .map((group) => group.label);
}

/**
 * localStorage keys for the collapsed groups, one set per project: the
 * library page has its own, and the skill pickers in the agent and task
 * dialogs share one. Without a project the state is not stored.
 */
export function skillGroupsStorageKey(
  where: "library" | "picker",
  projectId: string | undefined,
): string | undefined {
  return projectId ? `platform.skillGroups.${where}.${projectId}` : undefined;
}
