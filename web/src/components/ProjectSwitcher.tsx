import { useViewer, isAdmin } from "../lib/viewer";
import { useEffect, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  DropdownMenu,
  DropdownMenuDivider,
  DropdownMenuItem,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
} from "@astryxdesign/core/DropdownMenu";
import { useNavigate } from "../lib/router";
import { shortProjectPath, useProject } from "../lib/project";
import { Icon } from "./Icon";
import { t } from "../i18n";
import { formatNumber } from "../lib/format";

/**
 * The project switcher. The selected project is the working directory for
 * everything on the panel, so it sits directly under the brand and always shows
 * both the name and the path.
 */
export function ProjectSwitcher({
  pathname,
  variant = "rail",
}: {
  pathname: string;
  /** "bar" is the compact phone form in the top bar: icon and name only. */
  variant?: "rail" | "bar";
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const { project, activeProjects, select, openCreate, openManage } = useProject();
  const navigate = useNavigate();
  const [open, setOpen] = useState(false);

  useEffect(() => {
    setOpen(false);
  }, [pathname]);

  const waiting = project?.stats?.needs_input ?? 0;
  // The text is hidden in the collapsed rail, so the button needs a name.
  const label = project
    ? t("projectSwitcher.label", { name: project.name, count: waiting })
    : t("projectSwitcher.choose");

  return (
    <div className="rail__project" data-variant={variant} data-tour="project">
      <DropdownMenu
        isMenuOpen={open}
        onOpenChange={setOpen}
        menuWidth={320}
        menuMaxHeight={420}
        className="project-menu"
        renderTrigger={(props) => (
          <Button
            {...props}
            className="plain-button rail__project-button"
            label={label}
            variant="ghost"
            tooltip={project ? `${project.name} · ${project.path}` : undefined}
          >
            <span className="rail__project-icon" aria-hidden="true">
              <Icon name="folder" size={16} />
            </span>
            <span className="rail__project-text">
              <span className="rail__project-name">{project?.name ?? t("projectSwitcher.none")}</span>
              <span className="rail__project-path mono">
                {project ? shortProjectPath(project.path) : t("projectSwitcher.chooseFolder")}
              </span>
            </span>
            {waiting > 0 && variant === "rail" ? (
              <span className="rail__project-count" aria-hidden="true">
                {waiting > 99 ? t("projectSwitcher.overflow", { max: 99 }) : formatNumber(waiting)}
              </span>
            ) : null}
            <Icon name="chevron-down" size={14} className="rail__project-chevron" />
          </Button>
        )}
      >
        <DropdownMenuRadioGroup
          label={t("projectSwitcher.workingDirectory")}
          value={project?.id ?? ""}
          hasCloseOnSelect
          onChange={(id) => {
            if (id === project?.id) return;
            select(id);
            navigate("/work");
          }}
        >
          <p aria-hidden="true" className="project-menu__label engraved">
            {t("projectSwitcher.workingDirectory")}
          </p>
          {activeProjects.map((item) => {
            const count = item.stats?.needs_input ?? 0;
            return (
              <DropdownMenuRadioItem
                key={item.id}
                value={item.id}
                label={item.name}
                description={<span className="mono">{shortProjectPath(item.path)}</span>}
                endContent={count > 0 ? (
                  <span className="rail__project-count" aria-label={t("projectSwitcher.waiting", { count })}>
                    {formatNumber(count)}
                  </span>
                ) : null}
              />
            );
          })}
        </DropdownMenuRadioGroup>
        <DropdownMenuDivider />
        {admin ? (
          <DropdownMenuItem
            label={t("projectSwitcher.newProject")}
            icon={<Icon name="plus" size={14} />}
            onClick={() => openCreate()}
          />
        ) : null}
        {admin ? (
          <DropdownMenuItem label={t("projectSwitcher.cloneRepository")} onClick={() => openCreate("clone")} />
        ) : null}
        {admin ? <DropdownMenuItem label={t("projectSwitcher.manage")} onClick={openManage} /> : null}
        <DropdownMenuItem label={t("nav.settings")} href="/settings" />
      </DropdownMenu>
    </div>
  );
}
