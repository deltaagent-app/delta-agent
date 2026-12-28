import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { Selector } from "@astryxdesign/core/Selector";
import type { ReactNode } from "react";
import type { ProjectGrant, UserRole } from "../lib/api";
import { formatList } from "../lib/format";
import { useProject } from "../lib/project";
import { grantRoles } from "../lib/projectAccess";
import { t } from "../i18n";

/**
 * The projects a user account reaches: every project, or a role
 * per project. Each project row is one Selector ("No access", "Viewer",
 * "Operator"), so the whole choice is keyboard-operable. A role above the
 * account's own is not offered; the server caps it anyway. An admin always
 * has every project, so the field is not shown for one.
 */
export function ProjectAccessField({
  role,
  allProjects,
  grants,
  onChange,
}: {
  role: Exclude<UserRole, "admin">;
  allProjects: boolean;
  grants: ProjectGrant[];
  onChange: (allProjects: boolean, grants: ProjectGrant[]) => void;
}): ReactNode {
  const { projects: known } = useProject();
  const choices = [...known.filter((p) => !p.archived), ...known.filter((p) => p.archived)];
  // A grant for a project the switcher does not list stays visible, so
  // saving does not drop it without the admin seeing.
  const missing = grants.filter((g) => !known.some((p) => p.id === g.project_id));
  const roles = grantRoles(role);
  const options = [
    { value: "", label: t("projectAccess.none") },
    ...roles.map((value) => ({
      value,
      label: value === "operator" ? t("users.role.operator") : t("users.role.viewer"),
    })),
  ];
  const setRole = (projectId: string, next: string) => {
    const others = grants.filter((g) => g.project_id !== projectId);
    onChange(false, next === "viewer" || next === "operator" ? [...others, { project_id: projectId, role: next }] : others);
  };
  const row = (id: string, name: ReactNode, label: string, archived: boolean) => (
    <li key={id} className="project-access__row">
      <span className="project-access__name">
        {name}
        {archived ? <span className="archived-badge">{t("shareField.archived")}</span> : null}
      </span>
      <Selector
        label={t("projectAccess.roleIn", { project: label })}
        isLabelHidden
        size="sm"
        value={grants.find((g) => g.project_id === id)?.role ?? ""}
        options={options}
        onChange={(value) => setRole(id, String(value ?? ""))}
      />
    </li>
  );
  return (
    <div className="form-field project-access">
      <RadioList
        label={t("projectAccess.label")}
        value={allProjects ? "all" : "some"}
        onChange={(next) => onChange(next === "all", grants)}
      >
        <RadioListItem
          value="all"
          align="first-line"
          label={t("projectAccess.all.label")}
          description={t("projectAccess.all.description")}
        />
        <RadioListItem
          value="some"
          align="first-line"
          label={t("projectAccess.some.label")}
          description={t("projectAccess.some.description")}
        />
      </RadioList>
      {allProjects ? null : choices.length || missing.length ? (
        <ul className="project-access__list">
          {choices.map((p) => row(p.id, p.name, p.name, Boolean(p.archived)))}
          {missing.map((g) => row(g.project_id, <span className="mono">{g.project_id}</span>, g.project_id, false))}
        </ul>
      ) : (
        <p className="library-row__muted">{t("shareField.noProjects")}</p>
      )}
    </div>
  );
}

/** How a user row names the projects an account reaches: "All projects", or each with its role. */
export function projectAccessSummary(
  allProjects: boolean | undefined,
  grants: ProjectGrant[] | undefined,
  names: ReadonlyMap<string, string>,
): string {
  if (allProjects !== false) return t("projectAccess.all.label");
  if (!grants?.length) return t("projectAccess.summary.none");
  return formatList(
    grants.map((g) =>
      t("projectAccess.summary.item", {
        project: names.get(g.project_id) ?? g.project_id,
        role: g.role === "operator" ? t("users.role.operator") : t("users.role.viewer"),
      }),
    ),
  );
}
