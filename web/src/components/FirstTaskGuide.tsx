import type { ReactNode } from "react";
import { PlainButton } from "../lib/astryx";
import type { TaskStatus } from "../lib/api";
import { t } from "../i18n";
import { statusLabel } from "../lib/format";
import { useSetup } from "../lib/setup";
import { StatusPill } from "./StatusPill";

/** The stages the guide walks through, in order. */
const STAGES: { key: "running" | "needs_input" | "review" | "done" }[] = [
  { key: "running" },
  { key: "needs_input" },
  { key: "review" },
  { key: "done" },
];

function stageOf(status: TaskStatus): (typeof STAGES)[number]["key"] | null {
  switch (status) {
    case "queued":
    case "starting":
    case "running":
    case "waiting":
      return "running";
    case "needs_input":
      return "needs_input";
    case "review":
      return "review";
    case "done":
      return "done";
    default:
      return null;
  }
}

/** What to do now, for each status. */
function explain(status: TaskStatus, agent: string, worktree: boolean): string {
  switch (status) {
    case "queued":
      return t("firstTaskGuide.explain.queued");
    case "starting":
      return t("firstTaskGuide.explain.starting", { agent });
    case "running":
      return t("firstTaskGuide.explain.running", { agent });
    case "waiting":
      return t("firstTaskGuide.explain.waiting");
    case "needs_input":
      return t("firstTaskGuide.explain.needsInput", { agent });
    case "review":
      // A worktree's work reaches the base branch only once it is merged.
      return worktree ? t("firstTaskGuide.explain.reviewWorktree") : t("firstTaskGuide.explain.review");
    case "done":
      return t("firstTaskGuide.explain.done");
    case "failed":
      return t("firstTaskGuide.explain.failed");
    case "stopped":
      return t("firstTaskGuide.explain.stopped");
  }
}

/**
 * The guide on the first task setup started: where the task is in
 * its lifecycle and what to do there, in one strip above the reply box. It
 * follows the task as it moves and goes away when put away or when the task
 * is done and acknowledged.
 */
export function FirstTaskGuide({
  taskId,
  status,
  agent,
  worktree = false,
}: {
  taskId: string;
  status: TaskStatus;
  agent: string;
  /** The task runs in a worktree of its own, so review includes a merge. */
  worktree?: boolean;
}): ReactNode {
  const setup = useSetup();
  if (setup.guideTaskId !== taskId || setup.guideHidden) return null;
  const current = stageOf(status);
  const currentIndex = STAGES.findIndex((stage) => stage.key === current);
  const hide = () => setup.updateSetup({ guideHidden: true });

  return (
    <section className="first-guide" aria-label={t("firstTaskGuide.label")} aria-live="polite">
      <ol className="first-guide__stages">
        {STAGES.map((stage, index) => (
          <li
            key={stage.key}
            data-state={index < currentIndex ? "past" : index === currentIndex ? "current" : "next"}
            aria-current={index === currentIndex ? "step" : undefined}
          >
            {index === currentIndex ? <StatusPill status={status} /> : statusLabel(stage.key)}
          </li>
        ))}
      </ol>
      {currentIndex < 0 ? <StatusPill status={status} /> : null}
      <p className="first-guide__text">{explain(status, agent, worktree)}</p>
      <PlainButton
        className="link-button first-guide__hide"
        label={status === "done" ? t("firstTaskGuide.finish") : t("firstTaskGuide.hide")}
        onClick={hide}
      />
    </section>
  );
}
