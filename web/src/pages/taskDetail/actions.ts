import { createElement } from "react";
import type { Task } from "../../lib/api";
import { formatRelative } from "../../lib/format";
import { t } from "../../i18n";
import { ClockText } from "../../components/Ago";
import type { IconName } from "../../components/Icon";
import type { MenuAction } from "../../components/SaveAsMenu";
import type { ReviewRoute } from "../../components/TaskChanges";

export type TaskAction = "start" | "stop" | "retry" | "done";
export type DetailTab = "conversation" | "changes" | "details";
export type HeaderActionKey = TaskAction | "followup";

export type ConfirmState =
  | { kind: "merge" }
  | { kind: "cleanup"; force: boolean };

export interface ActionCopy {
  label: string;
  busy: string;
  icon: IconName;
  hint: string;
}

/** A header action's label, its label while it runs, its icon and its tooltip. */
export function actionCopy(key: HeaderActionKey): ActionCopy {
  switch (key) {
    case "start":
      return {
        label: t("taskDetail.action.start.label"),
        busy: t("common.starting"),
        icon: "send",
        hint: t("taskDetail.action.start.hint"),
      };
    case "stop":
      return {
        label: t("taskDetail.action.stop.label"),
        busy: t("taskDetail.action.stop.busy"),
        icon: "stop",
        hint: t("taskDetail.action.stop.hint"),
      };
    case "retry":
      return {
        label: t("taskDetail.action.retry.label"),
        busy: t("taskDetail.action.retry.busy"),
        icon: "retry",
        hint: t("taskDetail.action.retry.hint"),
      };
    case "done":
      return {
        label: t("taskDetail.action.done.label"),
        busy: t("taskDetail.action.done.busy"),
        icon: "check",
        hint: t("taskDetail.action.done.hint"),
      };
    case "followup":
      return {
        label: t("taskDetail.action.followup.label"),
        busy: t("taskDetail.action.followup.label"),
        icon: "plus",
        hint: t("taskDetail.action.followup.hint"),
      };
  }
}

/**
 * Send review: a live agent whose turn has settled gets the review as one
 * message; without a live agent it becomes a follow-up's brief.
 */
export function reviewRouteFor(
  task: Task,
  send: ReviewRoute["send"],
  followup: ReviewRoute["followup"],
): ReviewRoute {
  const reviewRoute: ReviewRoute = { mode: "followup", send, followup };
  if (
    (task.status === "review" || task.status === "waiting") &&
    task.run &&
    task.run.status !== "ended"
  ) {
    reviewRoute.mode = "message";
  } else if (task.status === "needs_input") {
    reviewRoute.mode = "blocked";
    reviewRoute.reason = t("taskDetail.review.blocked.dialog");
  } else if (task.status === "running") {
    reviewRoute.mode = "blocked";
    reviewRoute.reason = t("taskDetail.review.blocked.running");
  } else if (task.status === "queued" || task.status === "starting") {
    reviewRoute.mode = "blocked";
    reviewRoute.reason = t("taskDetail.review.blocked.notStarted");
  }
  return reviewRoute;
}

/**
 * The "More" menu: every allowed action that is not the lit primary (and not
 * Stop while it has its own button), then handback, herdr, edit and delete.
 */
export function taskMenuActions({
  task,
  allowed,
  primaryKey,
  stopVisible,
  rubricOpen,
  actionsDisabled,
  onAction,
  canHandBack,
  onHandback,
  keepsOpen,
  onKeepOpen,
  canSwitch,
  onSwitch,
  canMove,
  onMove,
  inHost,
  herdrSession,
  onCopyHerdr,
  onEdit,
  onReport,
  canDelete,
  onDelete,
}: {
  task: Task;
  allowed: Record<HeaderActionKey, boolean>;
  primaryKey: HeaderActionKey | null;
  stopVisible: boolean;
  rubricOpen: number;
  actionsDisabled: boolean;
  onAction: (key: HeaderActionKey) => void;
  canHandBack: boolean;
  onHandback: () => void;
  /** The task stays open after its merge; onKeepOpen is there when the project closes tasks then. */
  keepsOpen?: boolean;
  onKeepOpen?: () => void;
  /** Offer "Switch subscription…" after the task hit a usage limit. */
  canSwitch?: boolean;
  onSwitch?: () => void;
  /** Offer "Move to…" (another runner, or this server). */
  canMove?: boolean;
  onMove?: () => void;
  inHost: boolean;
  herdrSession: string;
  onCopyHerdr: () => void;
  onEdit?: () => void;
  /** Report a problem with this task's runs and timeline in the bundle. */
  onReport?: () => void;
  canDelete: boolean;
  onDelete: () => void;
}): MenuAction[] {
  const menuOrder: HeaderActionKey[] = ["done", "retry", "followup", "stop"];
  const handedBackAt = task.handed_back_at;
  return [
    ...menuOrder
      .filter((key) => allowed[key] && key !== primaryKey && !(key === "stop" && stopVisible))
      .map<MenuAction>((key) => {
        const copy = actionCopy(key);
        return {
          key,
          label:
            key === "done" && rubricOpen > 0
              ? t("taskDetail.action.done.withOpen", { count: rubricOpen })
              : copy.label,
          hint: copy.hint,
          icon: copy.icon,
          tone: key === "stop" ? "danger" : undefined,
          disabled: actionsDisabled,
          onSelect: () => onAction(key),
        };
      }),
    ...(canHandBack && task.parent_id
      ? [
          {
            key: "handback",
            label: handedBackAt
              ? t("taskDetail.menu.handbackAgain")
              : t("taskDetail.menu.handback"),
            // Read when the menu shows, not when the page last rendered.
            hint: handedBackAt
              ? createElement(ClockText, {
                  text: (now: number) =>
                    t("taskDetail.menu.handbackAgainHint", { when: formatRelative(handedBackAt, now) }),
                })
              : t("taskDetail.menu.handbackHint"),
            icon: "send" as const,
            onSelect: onHandback,
          },
        ]
      : []),
    ...(onKeepOpen
      ? [
          {
            key: "keep-open",
            label: keepsOpen ? t("taskDetail.menu.release") : t("taskDetail.menu.keepOpen"),
            hint: keepsOpen ? t("taskDetail.menu.releaseHint") : t("taskDetail.menu.keepOpenHint"),
            icon: "pin" as const,
            onSelect: onKeepOpen,
          },
        ]
      : []),
    ...(canSwitch && onSwitch
      ? [
          {
            key: "switch",
            label: t("taskDetail.menu.switch"),
            hint: t("taskDetail.menu.switchHint"),
            icon: "retry" as const,
            disabled: actionsDisabled,
            onSelect: onSwitch,
          },
        ]
      : []),
    ...(canMove && onMove
      ? [
          {
            key: "move",
            label: t("taskDetail.menu.move"),
            hint: t("taskDetail.menu.moveHint"),
            icon: "arrow-right" as const,
            disabled: actionsDisabled,
            onSelect: onMove,
          },
        ]
      : []),
    ...(inHost
      ? []
      : [
          {
            key: "herdr",
            label: t("taskDetail.menu.herdr"),
            hint: `herdr session attach ${herdrSession}`,
            icon: "copy" as const,
            onSelect: onCopyHerdr,
          },
        ]),
    ...(onEdit ? [{
      key: "edit",
      label: task.status === "queued" ? t("taskDetail.menu.edit") : t("taskDetail.menu.rename"),
      hint:
        task.status === "queued" ? t("taskDetail.menu.editHint") : t("taskDetail.menu.renameHint"),
      icon: "edit",
      onSelect: onEdit,
    } satisfies MenuAction] : []),
    ...(onReport
      ? [
          {
            key: "report",
            label: t("taskDetail.menu.report"),
            hint: t("taskDetail.menu.reportHint"),
            icon: "warning" as const,
            onSelect: onReport,
          },
        ]
      : []),
    ...(canDelete
      ? [
          {
            key: "delete",
            label: t("taskDetail.menu.delete"),
            hint: t("taskDetail.menu.deleteHint"),
            icon: "trash" as const,
            tone: "danger" as const,
            onSelect: onDelete,
          },
        ]
      : []),
  ];
}
