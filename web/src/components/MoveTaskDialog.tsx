import { useEffect, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { ApiError, errorMessage, getTask, moveTask, type Runner, type Task } from "../lib/api";
import { TextInput } from "../lib/astryx";
import { isAdmin, useViewer } from "../lib/viewer";
import { t } from "../i18n";
import { toast } from "../hooks/useToasts";
import { Dialog } from "./Dialog";
import { FolderBrowser } from "./FolderBrowser";
import { Icon } from "./Icon";
import { runnerLabel, useRunners } from "./RunnerField";

/*
 * Move a stopped, failed or done task to another machine: a
 * runner, or this server. The branch and its checkout's uncommitted changes
 * are copied there and the agent starts a new session with the
 * conversation so far, because its session stays on the machine it ran on.
 *
 * The folder there is typed, or chosen from that machine's folders:
 * Browse… lists this server's or a connected runner's, in the same picker as
 * a project's folder. Listing folders is an admin's (GET /api/fs), so an
 * operator types the path.
 */

/** The selector's value for this server; runner ids start with rnr_. */
const SERVER = "server";

/** Whether a task can move at all: it has ended, and there is another machine. */
export function canMoveTask(task: Task, runners: Runner[] | null): boolean {
  if (!["failed", "stopped", "done"].includes(task.status)) return false;
  if (task.runner_id) return true;
  return (runners ?? []).length > 0;
}

/** The machines a task can move to: this server unless it is there, then every other runner. */
function targets(task: Task, runners: Runner[]): { value: string; label: string }[] {
  const out: { value: string; label: string }[] = [];
  if (task.runner_id) out.push({ value: SERVER, label: t("moveTaskDialog.thisServer") });
  for (const runner of runners) {
    if (runner.id === task.runner_id) continue;
    out.push({
      value: runner.id,
      label: runner.connected ? runner.name : t("runnerField.offline", { name: runner.name }),
    });
  }
  return out;
}

/** The first machine worth offering: a connected runner, else this server. */
function firstTarget(task: Task, runners: Runner[]): string {
  const connected = runners.find((runner) => runner.connected && runner.id !== task.runner_id);
  if (connected) return connected.id;
  if (task.runner_id) return SERVER;
  return runners.find((runner) => runner.id !== task.runner_id)?.id ?? SERVER;
}

export function MoveTaskDialog({
  open,
  task,
  onClose,
  onMoved,
}: {
  open: boolean;
  task: Task;
  onClose: () => void;
  /** The task after the move, started on its new machine or not. */
  onMoved: (task: Task) => void;
}): ReactNode {
  // Read only while the dialog is open: it is mounted on every task page.
  const runners = useRunners(open);
  const admin = isAdmin(useViewer().role);
  const [target, setTarget] = useState("");
  const [folder, setFolder] = useState("");
  const [browsing, setBrowsing] = useState(false);
  const [withoutBranch, setWithoutBranch] = useState(false);
  const [sourceAway, setSourceAway] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  // Each opening starts from the first machine worth offering.
  useEffect(() => {
    if (!open || !runners) return;
    setTarget(firstTarget(task, runners));
    setFolder("");
    setBrowsing(false);
    setWithoutBranch(false);
    setError(null);
    const source = runners.find((runner) => runner.id === task.runner_id);
    setSourceAway(Boolean(task.runner_id) && source?.connected !== true);
    // Only a new opening resets the form, not a runner (dis)connecting.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, task.id, runners === null]);

  const options = runners ? targets(task, runners) : [];
  const from = task.runner_id ? runnerLabel(runners, task.runner_id) : t("moveTaskDialog.thisServerInline");
  const toName = target === SERVER ? t("moveTaskDialog.thisServerInline") : runnerLabel(runners, target);

  // Browse… lists the folders of the machine picked: this server, or a
  // runner while it is connected. One that goes away while its folders are
  // open hands back to the form.
  const targetAway =
    target !== SERVER && runners?.find((runner) => runner.id === target)?.connected !== true;
  const canBrowse = admin && Boolean(target) && !targetAway;
  const showBrowser = open && browsing && canBrowse;
  useEffect(() => {
    if (!canBrowse) setBrowsing(false);
  }, [canBrowse]);

  const submit = async (event?: FormEvent) => {
    event?.preventDefault();
    if (!target || busy) return;
    setBusy(true);
    setError(null);
    const runnerId = target === SERVER ? "" : target;
    try {
      const moved = await moveTask(task.id, {
        runner_id: runnerId,
        repo_path: folder.trim() || undefined,
        without_branch: withoutBranch || undefined,
      });
      toast.success(t("moveTaskDialog.toast.moved", { name: toName }));
      onMoved(moved);
    } catch (moveError) {
      if (moveError instanceof ApiError && moveError.code === "move_source_away") {
        setSourceAway(true);
        setError(errorMessage(moveError));
        return;
      }
      // A move that happened but did not start answers with the start's
      // error: the task is on its new machine, so the dialog's work is done.
      const now = await getTask(task.id).catch(() => null);
      if (now && (now.runner_id ?? "") === runnerId && (now.runner_id ?? "") !== (task.runner_id ?? "")) {
        toast.error(t("moveTaskDialog.toast.notStarted", { name: toName, error: errorMessage(moveError) }));
        onMoved(now);
        return;
      }
      setError(errorMessage(moveError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <>
      <Dialog
        open={open && !showBrowser}
        onClose={() => {
          if (!busy) onClose();
        }}
        title={t("moveTaskDialog.title")}
        description={t("moveTaskDialog.description", { from })}
        width={520}
        footer={
          <>
            <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
            <Button
              label={busy ? t("moveTaskDialog.moving") : t("moveTaskDialog.confirm")}
              variant="primary"
              type="submit"
              form="move-task-form"
              isDisabled={busy || !target || options.length === 0}
            />
          </>
        }
      >
        <form id="move-task-form" onSubmit={(event) => void submit(event)} noValidate>
          <VStack gap={4}>
            {runners && options.length === 0 ? (
              <p className="confirm-note">{t("moveTaskDialog.noTarget")}</p>
            ) : (
              <Selector
                label={t("moveTaskDialog.machine.label")}
                value={target}
                onChange={(next) => {
                  if (next) setTarget(next);
                }}
                isDisabled={busy || !runners}
                options={options}
              />
            )}
            <div className="move-task__folder">
              <TextInput
                label={t("moveTaskDialog.folder.label")}
                description={t("moveTaskDialog.folder.description")}
                isOptional
                containerClassName="move-task__folder-field"
                controlClassName="input--mono"
                value={folder}
                onChange={setFolder}
                isDisabled={busy}
                maxLength={4096}
                autoComplete="off"
                hasSpellCheck={false}
              />
              {admin ? (
                <Button
                  label={t("moveTaskDialog.folder.browse")}
                  icon={<Icon name="folder" size={16} />}
                  tooltip={
                    targetAway && target
                      ? t("moveTaskDialog.folder.away", { name: toName })
                      : t("moveTaskDialog.folder.browseOn", { name: toName })
                  }
                  isDisabled={busy || !canBrowse}
                  onClick={() => setBrowsing(true)}
                />
              ) : null}
            </div>
            <p className="confirm-note">{t("moveTaskDialog.note")}</p>
            {sourceAway ? (
              <CheckboxInput
                size="sm"
                label={t("moveTaskDialog.withoutBranch.label")}
                description={t("moveTaskDialog.withoutBranch.description", { from })}
                value={withoutBranch}
                onChange={setWithoutBranch}
                isDisabled={busy}
                className="checkbox-row"
              />
            ) : null}
            {error ? (
              <div className="form-error-banner" role="alert">
                <Icon name="warning" size={14} />
                {error}
              </div>
            ) : null}
          </VStack>
        </form>
      </Dialog>

      {/* Mounted only while browsing: it reads the folders when it mounts,
          on this server or on the runner picked. */}
      {showBrowser ? (
        <FolderBrowser
          open
          title={t("moveTaskDialog.browser.title")}
          description={t("moveTaskDialog.browser.description", { name: toName })}
          initialPath={folder.trim() || undefined}
          runnerId={target === SERVER ? undefined : target}
          onCancel={() => setBrowsing(false)}
          onChoose={(chosen) => {
            setFolder(chosen);
            setBrowsing(false);
          }}
        />
      ) : null}
    </>
  );
}
