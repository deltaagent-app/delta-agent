import { t } from "../i18n";
import type { MemoryScope } from "./api";

/** The eight memory categories, with readable labels. Label and hint are read when used, so they follow the UI language. */
export const MEMORY_CATEGORIES: { value: string; readonly label: string; readonly hint: string }[] = [
  {
    value: "user_fact",
    get label() {
      return t("knowledge.category.userFact.label");
    },
    get hint() {
      return t("knowledge.category.userFact.hint");
    },
  },
  {
    value: "preference",
    get label() {
      return t("knowledge.category.preference.label");
    },
    get hint() {
      return t("knowledge.category.preference.hint");
    },
  },
  {
    value: "project",
    get label() {
      return t("knowledge.category.project.label");
    },
    get hint() {
      return t("knowledge.category.project.hint");
    },
  },
  {
    value: "domain",
    get label() {
      return t("knowledge.category.domain.label");
    },
    get hint() {
      return t("knowledge.category.domain.hint");
    },
  },
  {
    value: "people",
    get label() {
      return t("knowledge.category.people.label");
    },
    get hint() {
      return t("knowledge.category.people.hint");
    },
  },
  {
    value: "active_work",
    get label() {
      return t("knowledge.category.activeWork.label");
    },
    get hint() {
      return t("knowledge.category.activeWork.hint");
    },
  },
  {
    value: "tools",
    get label() {
      return t("knowledge.category.tools.label");
    },
    get hint() {
      return t("knowledge.category.tools.hint");
    },
  },
  {
    value: "organization",
    get label() {
      return t("knowledge.category.organization.label");
    },
    get hint() {
      return t("knowledge.category.organization.hint");
    },
  },
]

export function memoryCategoryLabel(category: string): string {
  return MEMORY_CATEGORIES.find((item) => item.value === category)?.label ?? category.replace(/_/g, " ");
}

export const MEMORY_SCOPES: { value: MemoryScope; readonly label: string; readonly hint: string }[] = [
  {
    value: "global",
    get label() {
      return t("knowledge.scope.global.label");
    },
    get hint() {
      return t("knowledge.scope.global.hint");
    },
  },
  {
    value: "profile",
    get label() {
      return t("knowledge.scope.profile.label");
    },
    get hint() {
      return t("knowledge.scope.profile.hint");
    },
  },
  {
    value: "repo",
    get label() {
      return t("knowledge.scope.repo.label");
    },
    get hint() {
      return t("knowledge.scope.repo.hint");
    },
  },
];

export function memoryScopeLabel(scope: string): string {
  return MEMORY_SCOPES.find((item) => item.value === scope)?.label ?? scope;
}

/** Accent names are CSS data attributes, not free-form colours. */
const PROFILE_ACCENTS = ["amber", "blue", "green", "violet", "red", "slate"];

export function profileAccent(accent: string | undefined): string {
  return accent && PROFILE_ACCENTS.includes(accent) ? accent : "slate";
}

export function profileInitials(name: string): string {
  const parts = name
    .trim()
    .split(/\s+/)
    .filter(Boolean)
    .slice(0, 2);
  if (!parts.length) return "?";
  return parts.map((part) => part.charAt(0).toUpperCase()).join("");
}

/** Parse a comma or newline separated tag string into a normalized array. */
export function parseTags(value: string): string[] {
  const seen = new Set<string>();
  const out: string[] = [];
  for (const raw of value.split(/[,\n]/)) {
    const tag = raw.trim();
    if (!tag || seen.has(tag)) continue;
    seen.add(tag);
    out.push(tag);
  }
  return out;
}

export function tagsToInput(tags: string[] | undefined): string {
  return (tags ?? []).join(", ");
}
