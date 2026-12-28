import type { ModuleKey, Project } from "./api";
import { t } from "../i18n";
import { useProject } from "./project";

/**
 * Feature modules. A module that is off in the selected project
 * disappears from the rail, the dialogs and the shortcuts; its page answers
 * with a note pointing at Settings › Modules. The server owns the rule: the
 * project carries its effective set as enabled_modules.
 */

/** Every module key, in the catalogue's display order. */
export const MODULE_KEYS: ModuleKey[] = [
  "issues",
  "fleet",
  "library",
  "artifacts",
  "bake_offs",
  "automations",
  "connections",
  "git_review",
  "insights",
];

/** The module's name for a sentence, when the catalogue is not at hand. */
export function moduleLabel(key: ModuleKey): string {
  switch (key) {
    case "issues":
      return t("modules.label.issues");
    case "fleet":
      return t("modules.label.fleet");
    case "library":
      return t("modules.label.library");
    case "artifacts":
      return t("modules.label.artifacts");
    case "bake_offs":
      return t("modules.label.bakeOffs");
    case "automations":
      return t("modules.label.automations");
    case "connections":
      return t("modules.label.connections");
    case "git_review":
      return t("modules.label.gitReview");
    case "insights":
      return t("modules.label.insights");
  }
}

/**
 * What a module shows, in a sentence, and what switching it off changes for
 * agents ("" when nothing). The server's catalogue (internal/modules) holds
 * the same English; the panel words them from its own messages so they
 * translate, and falls back to the server's text for a module it does not know.
 */
export function moduleDescription(module: { key: string; description: string }): string {
  switch (module.key as ModuleKey) {
    case "issues":
      return t("modules.description.issues");
    case "fleet":
      return t("modules.description.fleet");
    case "library":
      return t("modules.description.library");
    case "artifacts":
      return t("modules.description.artifacts");
    case "bake_offs":
      return t("modules.description.bakeOffs");
    case "automations":
      return t("modules.description.automations");
    case "connections":
      return t("modules.description.connections");
    case "git_review":
      return t("modules.description.gitReview");
    case "insights":
      return t("modules.description.insights");
    default:
      return module.description;
  }
}

/** What switching a module off changes for agents; "" when nothing does. See moduleDescription. */
export function moduleAgentsNote(module: { key: string; agents?: string }): string {
  switch (module.key as ModuleKey) {
    case "issues":
      return t("modules.agents.issues");
    case "fleet":
      return t("modules.agents.fleet");
    case "library":
      return t("modules.agents.library");
    case "artifacts":
      return t("modules.agents.artifacts");
    case "connections":
      return t("modules.agents.connections");
    case "bake_offs":
    case "automations":
    case "git_review":
    case "insights":
      return "";
    default:
      return module.agents ?? "";
  }
}

/**
 * Whether a module is on in a project. A project from a server that predates
 * modules (no enabled_modules), or no project at all, has every module on.
 */
export function moduleOn(project: Project | null | undefined, key: ModuleKey): boolean {
  const enabled = project?.enabled_modules;
  return enabled ? enabled.includes(key) : true;
}

/** The selected project's modules: `on(key)` answers for one. */
export function useModules(): { on: (key: ModuleKey) => boolean } {
  const { project } = useProject();
  return { on: (key) => moduleOn(project, key) };
}

/** Where a module is switched on. */
export const MODULES_SETTINGS_HREF = "/settings#modules";
