import { useState, type ReactNode } from "react";
import { t } from "../i18n";
import { errorMessage, keepTaskOpen, type MergeFollow, type Task } from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { toast } from "../hooks/useToasts";

/*
 * What follows from the merge of a task's request on the Git host, on the
 * task's page: why Delta Agent did not mark the task done, or that a person
 * keeps it open. The server decides (internal/orchestrator/merged_done.go) and
 * names the reason; this words it.
 */

/** Why a merged task stays in review, in words; also on its card in an Agent chat. */
export function heldReason({ held, what = "" }: MergeFollow): string {
  switch (held) {
    case "host_unreadable":
      return t("mergeNote.reason.hostUnreadable");
    case "unsupported":
      return t("mergeNote.reason.unsupported");
    case "other_request":
      return t("mergeNote.reason.otherRequest");
    case "later_commit":
      return t("mergeNote.reason.laterCommit");
    case "uncommitted":
      return t("mergeNote.reason.uncommitted");
    case "no_worktree":
      return t("mergeNote.reason.noWorktree");
    case "working":
      return t("mergeNote.reason.working");
    case "secret_request":
      return t("mergeNote.reason.secretRequest");
    case "subtasks":
      return t("mergeNote.reason.subtasks");
    case "rubric":
      return t("mergeNote.reason.rubric", { confirmed: what });
    default:
      return t("mergeNote.reason.unreadable");
  }
}

/** Keeps a task open after its merge or not, and says so. */
export async function changeKeepOpen(task: Task, keep: boolean, onChanged: (task: Task) => void): Promise<void> {
  try {
    onChanged(await keepTaskOpen(task.id, keep));
    toast.success(keep ? t("mergeNote.toast.kept") : t("mergeNote.toast.released"));
  } catch (err) {
    toast.error(errorMessage(err));
  }
}

export function MergeNote({ task, follows, onChanged }: {
  task: Task;
  /** The project marks tasks done after their merge. */
  follows: boolean;
  /** Absent for a person who may only look. */
  onChanged?: (task: Task) => void;
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const follow = task.merge_follow;
  if (!follows || !follow || task.status === "done") return null;
  if (!follow.keep_open && !follow.held) return null;
  const release = () => {
    if (!onChanged) return;
    setBusy(true);
    void changeKeepOpen(task, false, onChanged).finally(() => setBusy(false));
  };
  if (follow.keep_open) {
    return (
      <div className="agent-finish" role="note">
        <p>
          {follow.merge ? t("mergeNote.kept.merged", { branch: follow.merge.target ?? "" }) : t("mergeNote.kept")}{" "}
          {onChanged ? (
            <PlainButton label={t("mergeNote.release")} className="link-button" isDisabled={busy} onClick={release} />
          ) : null}
        </p>
      </div>
    );
  }
  const unread = follow.held === "host_unreadable";
  return (
    <div className="agent-finish" data-tone="waits" role="note">
      <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
      <div>
        <p>{unread ? t("mergeNote.unread") : t("mergeNote.held", { branch: follow.merge?.target ?? "" })}</p>
        <p className="agent-finish__more">{heldReason(follow)}</p>
      </div>
    </div>
  );
}
