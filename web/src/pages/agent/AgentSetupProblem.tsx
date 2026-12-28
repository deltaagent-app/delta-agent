import type { ReactNode } from "react";
import { t } from "../../i18n";
import { ApiError, errorMessage, type ThreadAgentSetup, type ThreadAgentSetupResult } from "../../lib/api";
import { choiceProblem } from "../../lib/chatChoice";
import { choiceProblemText } from "./ChatModel";
import { FailureText } from "./ChatTurn";

/* What went wrong on the way to a project's agents, in words that say what
   to do next. */

/** The error of one approved agent comes inside an answer: it reads as any other. */
function asApiError(problem: unknown): unknown {
  if (problem instanceof Error || !problem) return problem;
  const { code, message } = problem as NonNullable<ThreadAgentSetupResult["error"]>;
  return new ApiError(409, code, message);
}

/** A refused step, or why one approved agent was not created. */
export function setupProblemText(problem: unknown): string {
  const error = asApiError(problem);
  const code = error instanceof ApiError ? error.code : undefined;
  switch (code) {
    case "offline":
      return t("agentSetup.problem.offline");
    case "paused":
      return t("agentSetup.problem.paused");
    case "queue_full":
      return t("agentSetup.problem.queueFull");
    case "setup_busy":
      return t("agentSetup.problem.busy");
    case "setup_stale":
      return t("agentSetup.problem.stale");
    case "setup_agent_created":
      return t("agentSetup.problem.created");
    case "setup_agent_deleted":
      return t("agentSetup.problem.deleted");
    case "project_archived":
      return t("agentSetup.problem.archived");
    case "project_forbidden":
      return t("agentSetup.problem.forbidden");
  }
  const refused = choiceProblem(code);
  if (refused) return choiceProblemText(refused);
  return errorMessage(error);
}

/** Why a proposal ended without agents. */
export function SetupFailure({ job, admin, scanned }: { job: NonNullable<ThreadAgentSetup["job"]>; admin: boolean; scanned: boolean }): ReactNode {
  switch (job.failure) {
    case "unreadable":
      return t("agentSetup.failure.unreadable");
    case "too_long":
      return t("agentSetup.failure.tooLong");
    case "nothing_new":
      return t("agentSetup.failure.nothingNew");
    case "scan_failed":
      return t(scanned ? "agentSetup.failure.scan" : "agentSetup.failure.scanBefore");
    case "interrupted":
      return t("agentSetup.failure.interrupted");
    default:
      return <FailureText code={job.failure} admin={admin} run={job.run} />;
  }
}
