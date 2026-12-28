import { useEffect, useState, type ReactNode } from "react";
import {
  errorMessage,
  importIntoProject,
  listImportable,
  type ImportableProject,
} from "../lib/api";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { useProject } from "../lib/project";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { VStack } from "@astryxdesign/core/VStack";
import { ErrorText } from "./ErrorText";

/** Copies skills from another project into the selected one. */
export function ImportDialog({
  open,
  onClose,
  onImported,
}: {
  open: boolean;
  onClose: () => void;
  onImported: () => void;
}): ReactNode {
  const { project } = useProject();
  const [groups, setGroups] = useState<ImportableProject[]>([]);
  const [loading, setLoading] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  const [skills, setSkills] = useState<Set<string>>(new Set());

  useEffect(() => {
    if (!open || !project) return;
    let cancelled = false;
    setLoading(true);
    setError(null);
    setSkills(new Set());
    listImportable(project.id)
      .then((result) => {
        if (!cancelled) setGroups(result.projects);
      })
      .catch((err) => {
        if (!cancelled) setError(errorMessage(err));
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
    };
  }, [open, project]);

  const toggle = (id: string) => {
    const next = new Set(skills);
    if (next.has(id)) next.delete(id);
    else next.add(id);
    setSkills(next);
  };

  const runImport = async () => {
    if (!project || busy) return;
    if (skills.size === 0) return;
    setBusy(true);
    setError(null);
    try {
      const result = await importIntoProject(project.id, {
        skill_ids: [...skills],
      });
      const skillCount = result.skills.length;
      toast.success(
        skillCount
          ? t("importDialog.toast.skills", { count: skillCount, project: project.name })
          : t("importDialog.toast.nothing"),
      );
      onImported();
      onClose();
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("importDialog.title")}
      description={
        project
          ? t("importDialog.description", { project: project.name })
          : undefined
      }
      width={680}
      footerNote={
        skills.size === 0
          ? t("importDialog.note.choose")
          : t("importDialog.note.selected", { count: skills.size })
      }
      footer={
        <>
          <Button label={t("common.cancel")} isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("importDialog.importing") : t("importDialog.import")}
            variant="primary"
            isDisabled={busy || skills.size === 0}
            onClick={() => void runImport()}
          />
        </>
      }
    >
      <VStack gap={4}>
        {loading ? <p className="import-dialog__note">{t("importDialog.reading")}</p> : null}
        {error ? <p className="form-error-banner"><ErrorText message={error} /></p> : null}

        {!loading && !error && !groups.some((group) => group.skills.length) ? (
          <p className="import-dialog__note">
            {t("importDialog.empty")}
          </p>
        ) : null}

        {!loading && !error
          ? groups.filter((group) => group.skills.length).map((group) => (
              <section key={group.project.id} className="import-group">
                <header className="import-group__head">
                  <span className="import-group__project">{group.project.name}</span>
                  <span className="import-group__path mono">{group.project.path}</span>
                </header>
                <CheckboxList
                  label={t("importDialog.list.skills", { project: group.project.name })}
                  isLabelHidden
                  hasDividers
                  containerClassName="import-group__list"
                >
                  {group.skills.map((skill) => (
                    <CheckboxListItem
                      key={skill.id}
                      aria-label={skill.name}
                      isChecked={skills.has(skill.id)}
                      onCheck={() => toggle(skill.id)}
                      label={
                        <span className="import-row">
                          <span className="import-row__icon" aria-hidden="true">
                            <Icon name="library" size={16} />
                          </span>
                          <span className="import-row__text">
                            <span className="import-row__name">{skill.name}</span>
                            <span className="import-row__meta">
                              {skill.tags.join(" · ") || t("importDialog.meta.skill")}
                            </span>
                          </span>
                        </span>
                      }
                    />
                  ))}
                </CheckboxList>
              </section>
            ))
          : null}
      </VStack>
    </Dialog>
  );
}
