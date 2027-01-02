import { PlainButton } from "../lib/astryx";
import { useId, useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { createTask, errorMessage, getSettings } from "../lib/api";
import { toast } from "../hooks/useToasts";
import { useApi } from "../hooks/useApi";
import { t, tRich } from "../i18n";
import { useNavigate } from "../lib/router";
import { shortPath } from "../lib/format";
import { useProject } from "../lib/project";
import { Icon } from "./Icon";
import { KeyHint } from "./KeyHint";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";

/**
 * Brief once: the quickest path from intent to a running agent. The selected
 * project supplies the working directory, so a brief starts immediately; a
 * project without a folder opens the full form, which explains the problem.
 */
export function BriefBox({
  onOpenForm,
}: {
  onOpenForm: (prompt?: string) => void;
}): ReactNode {
  const navigate = useNavigate();
  const { project } = useProject();
  const inputId = useId();
  const textareaRef = useRef<HTMLTextAreaElement>(null);
  const [prompt, setPrompt] = useState("");
  const [busy, setBusy] = useState(false);

  const settingsApi = useApi((signal) => getSettings(signal), []);

  const canStartDirectly = Boolean(project?.path);
  // What the server will do with no worktree field: a git checkout gets one.
  const ownWorktree =
    settingsApi.data?.worktrees_enabled === true && project?.git === true;
  const trimmed = prompt.trim();
  const isMac = typeof navigator !== "undefined" && /Mac|iPhone|iPad/i.test(navigator.platform);

  const submit = async () => {
    if (!trimmed || busy) return;
    if (!canStartDirectly) {
      onOpenForm(trimmed);
      return;
    }
    setBusy(true);
    try {
      const task = await createTask({
        prompt: trimmed,
        project_id: project?.id,
        autostart: true,
      });
      setPrompt("");
      toast.success(t("briefBox.toast.pickedUpAnonymous", { title: task.title }));
      navigate(`/tasks/${encodeURIComponent(task.id)}`);
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      void submit();
    }
  };

  return (
    <form
      className="brief"
      data-tour="brief"
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
      aria-labelledby={`${inputId}-title`}
    >
      <div className="brief__head">
        <h2 className="brief__title" id={`${inputId}-title`}>
          {t("briefBox.title")}
        </h2>
        <PlainButton
          label={t("briefBox.allOptions")}
          className="brief__more"
          onClick={() => onOpenForm(trimmed || undefined)}
        />
      </div>

      <TextArea
        ref={textareaRef}
        label={t("briefBox.input.label")}
        isLabelHidden
        controlClassName="brief__input"
        rows={4}
        value={prompt}
        placeholder={t("briefBox.input.placeholder")}
        onChange={(value) => setPrompt(value)}
        onKeyDown={onKeyDown}
        isDisabled={busy}
      />

      <div className="brief__foot">
        <p className="brief__where">
          {project?.path ? (
            <>
              {tRich(
                ownWorktree ? "briefBox.where.worktree" : "briefBox.where.plain",
                { path: <span className="mono">{shortPath(project.path)}</span> },
              )}
            </>
          ) : (
            t("briefBox.where.none")
          )}
        </p>
        <Button
          label={busy ? t("common.starting") : canStartDirectly ? t("briefBox.start") : t("common.continue")}
          variant="primary"
          type="submit"
          tooltip={
            canStartDirectly
              ? t("briefBox.start.tooltip", { key: isMac ? "⌘" : "Ctrl" })
              : t("briefBox.continue.tooltip", { key: isMac ? "⌘" : "Ctrl" })
          }
          isDisabled={!trimmed || busy}
          aria-busy={busy}
        >
          {busy ? t("common.starting") : canStartDirectly ? t("briefBox.start") : t("common.continue")}
          {canStartDirectly ? (
            <KeyHint>{isMac ? "⌘↵" : "Ctrl ↵"}</KeyHint>
          ) : (
            <Icon name="chevron-right" size={14} />
          )}
        </Button>
      </div>
    </form>
  );
}
