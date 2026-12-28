import { useState, type ReactNode } from "react";
import {
  deleteProject,
  deleteSampleProject,
  errorMessage,
  updateProject,
  type Project,
} from "../lib/api";
import { toast } from "../hooks/useToasts";
import { shortProjectPath, useProject } from "../lib/project";
import { ConfirmDialog } from "./ConfirmDialog";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { t } from "../i18n";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { VStack } from "@astryxdesign/core/VStack";

/** Every project, with the counts that tell you which one wants attention. */
export function ProjectsDialog(): ReactNode {
  const { dialog, closeDialog, projects, openCreate, openEdit, reload, select, project } =
    useProject();
  const open = dialog?.mode === "manage";
  const [pendingDelete, setPendingDelete] = useState<Project | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  // The project whose archive or restore is on its way.
  const [archiving, setArchiving] = useState<string | null>(null);
  // An archived sample is deleted with its tasks, their worktrees and its
  // folder (DELETE /api/projects/{id}/sample); any other project on its own.
  const deletesSample = Boolean(pendingDelete?.sample && pendingDelete.archived);

  const remove = async () => {
    if (!pendingDelete) return;
    setBusy(true);
    setError(null);
    try {
      if (deletesSample) {
        await deleteSampleProject(pendingDelete.id);
        toast.success(t("projectsDialog.toast.sampleDeleted", { name: pendingDelete.name }));
      } else {
        await deleteProject(pendingDelete.id);
        toast.success(t("projectsDialog.toast.deleted", { name: pendingDelete.name }));
      }
      setPendingDelete(null);
      await reload();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  const toggleArchived = async (item: Project) => {
    if (archiving) return;
    setArchiving(item.id);
    try {
      await updateProject(item.id, { archived: !item.archived });
      toast.success(
        item.archived
          ? t("projectsDialog.toast.restored", { name: item.name })
          : t("projectsDialog.toast.archived", { name: item.name }),
      );
      await reload();
    } catch (err) {
      toast.error(errorMessage(err));
    } finally {
      setArchiving(null);
    }
  };

  return (
    <>
      <Dialog
        open={open}
        onClose={closeDialog}
        title={t("projectsDialog.title")}
        description={t("projectsDialog.description")}
        width={640}
        footerNote={t("projectsDialog.footerNote")}
        footer={
          <>
            <Button label={t("projectsDialog.done")} onClick={closeDialog} />
            <Button label={t("projectsDialog.cloneRepository")} onClick={() => openCreate("clone")} />
            <Button
              label={t("projectsDialog.newProject")}
              variant="primary"
              icon={<Icon name="plus" size={14} />}
              onClick={() => openCreate()}
            />
          </>
        }
      >
        <VStack gap={2}>
          {projects.length === 0 ? (
            <p className="project-list__empty">{t("projectsDialog.empty")}</p>
          ) : null}
          {projects.map((item) => (
            <div key={item.id} className="project-row" data-current={item.id === project?.id}>
              <div className="project-row__main">
                <p className="project-row__name">
                  {item.name}
                  {item.sample ? (
                    <span className="project-row__sample">{t("projectsDialog.sample")}</span>
                  ) : null}
                  {item.archived ? (
                    <span className="project-row__archived">{t("projectsDialog.archived")}</span>
                  ) : null}
                </p>
                <p className="project-row__path mono">{shortProjectPath(item.path)}</p>
                <p className="project-row__stats">
                  <span>{t("projectsDialog.stats.tasks", { count: item.stats?.tasks ?? 0 })}</span>
                  {(item.stats?.needs_input ?? 0) > 0 ? (
                    <span className="project-row__attention">
                      {t("projectsDialog.stats.waiting", { count: item.stats?.needs_input ?? 0 })}
                    </span>
                  ) : null}
                  <span>{t("projectsDialog.stats.skills", { count: item.stats?.skills ?? 0 })}</span>
                </p>
              </div>
              <div className="project-row__actions">
                {item.id === project?.id ? (
                  <span className="project-row__current">{t("projectsDialog.selected")}</span>
                ) : (
                  <Button
                    label={t("projectsDialog.switch")}
                    variant="ghost"
                    size="sm"
                    onClick={() => {
                      select(item.id);
                      closeDialog();
                    }}
                  />
                )}
                <IconButton
                  label={t("projectsDialog.editLabel", { name: item.name })}
                  icon={<Icon name="edit" size={15} />}
                  variant="ghost"
                  size="sm"
                  tooltip={t("projectsDialog.edit")}
                  onClick={() => openEdit(item)}
                />
                <IconButton
                  label={
                    item.archived
                      ? t("projectsDialog.restoreLabel", { name: item.name })
                      : t("projectsDialog.archiveLabel", { name: item.name })
                  }
                  icon={<Icon name={item.archived ? "retry" : "archive"} size={15} />}
                  variant="ghost"
                  size="sm"
                  tooltip={item.archived ? t("projectsDialog.restore") : t("projectsDialog.archive")}
                  isDisabled={archiving !== null}
                  onClick={() => void toggleArchived(item)}
                />
                <IconButton
                  label={
                    item.sample && item.archived
                      ? t("projectsDialog.deleteSampleLabel", { name: item.name })
                      : t("projectsDialog.deleteLabel", { name: item.name })
                  }
                  icon={<Icon name="trash" size={15} />}
                  variant="ghost"
                  size="sm"
                  tooltip={
                    item.sample && item.archived
                      ? t("projectsDialog.deleteSample")
                      : t("projectsDialog.delete")
                  }
                  onClick={() => {
                    setError(null);
                    setPendingDelete(item);
                  }}
                  className="icon-button--danger"
                />
              </div>
            </div>
          ))}
        </VStack>
      </Dialog>

      <ConfirmDialog
        open={Boolean(pendingDelete)}
        title={
          pendingDelete
            ? deletesSample
              ? t("projectsDialog.confirmSample.title", { name: pendingDelete.name })
              : t("projectsDialog.confirm.title", { name: pendingDelete.name })
            : t("projectsDialog.confirm.titleNoName")
        }
        description={t("projectsDialog.confirm.description")}
        confirmLabel={deletesSample ? t("projectsDialog.deleteSample") : t("projectsDialog.delete")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={busy}
        error={error}
        onConfirm={() => void remove()}
        onClose={() => {
          setPendingDelete(null);
          setError(null);
        }}
      >
        {deletesSample ? (
          <p className="confirm-text">
            {t("projectsDialog.confirmSample.body", { count: pendingDelete?.stats?.tasks ?? 0 })}
          </p>
        ) : (
          <>
            <p className="confirm-text">{t("projectsDialog.confirm.body")}</p>
            {pendingDelete?.sample ? (
              <p className="confirm-text">{t("projectsDialog.confirm.sampleHint")}</p>
            ) : null}
          </>
        )}
      </ConfirmDialog>
    </>
  );
}
