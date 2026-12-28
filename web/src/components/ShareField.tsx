import type { ReactNode } from "react";
import type { ShareScope } from "../lib/api";
import { t } from "../i18n";
import { useProject } from "../lib/project";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";

/**
 * The "Shared with" choice of a connection, shared secret or registry login:
 * every project, or a checklist of them. Archived projects are listed after
 * the others. A personal secret makes the same choice for its owner's own
 * tasks, so it is worded "Your tasks in".
 */
export function ShareField({
  what,
  scope,
  projects,
  onChange,
}: {
  what: "connection" | "secret" | "personal secret" | "registry login";
  scope: ShareScope;
  projects: string[];
  onChange: (scope: ShareScope, projects: string[]) => void;
}): ReactNode {
  const { projects: known } = useProject();
  const choices = [
    ...known.filter((project) => !project.archived),
    ...known.filter((project) => project.archived),
  ];
  // A listed id the switcher no longer knows stays visible, so saving does
  // not drop it without the human seeing.
  const missing = projects.filter((id) => !known.some((project) => project.id === id));
  return (
    <div className="form-field share-field">
      <RadioList
        label={what === "personal secret" ? t("shareField.personal.label") : t("shareField.label")}
        value={scope}
        onChange={(next) => onChange(next === "projects" ? "projects" : "all", projects)}
      >
        <RadioListItem
          value="all"
          align="first-line"
          label={t("shareField.all.label")}
          description={
            what === "connection"
              ? t("shareField.all.connection")
              : what === "registry login"
                ? t("shareField.all.registryLogin")
                : what === "personal secret"
                  ? t("shareField.all.personalSecret")
                  : t("shareField.all.secret")
          }
        />
        <RadioListItem
          value="projects"
          align="first-line"
          label={t("shareField.some.label")}
          description={t("shareField.some.description")}
        />
      </RadioList>
      {scope === "projects" ? (
        choices.length || missing.length ? (
          <CheckboxList
            label={t("shareField.projects")}
            isLabelHidden
            density="compact"
            value={projects}
            onChange={(next) => onChange("projects", next)}
            controlClassName="share-field__projects"
          >
            {choices.map((project) => (
              <CheckboxListItem
                key={project.id}
                value={project.id}
                label={<span className="share-field__name">{project.name}</span>}
                aria-label={project.name}
                endContent={
                  project.archived ? <span className="archived-badge">{t("shareField.archived")}</span> : undefined
                }
              />
            ))}
            {missing.map((id) => (
              <CheckboxListItem
                key={id}
                value={id}
                label={<span className="share-field__name mono">{id}</span>}
                aria-label={id}
              />
            ))}
          </CheckboxList>
        ) : (
          <p className="library-row__muted">
            {t("shareField.noProjects")}
          </p>
        )
      ) : null}
    </div>
  );
}

/** The share fields of a payload, and the problem to show instead when there is one. */
export function shareInput(
  scope: ShareScope,
  projects: string[],
): { input?: { scope: ShareScope; projects?: string[] }; error?: string } {
  if (scope === "all") return { input: { scope: "all" } };
  if (!projects.length) {
    return { error: t("shareField.pickOne") };
  }
  return { input: { scope: "projects", projects } };
}
