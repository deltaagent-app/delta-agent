import type { ThreadAgentSetup, ThreadAgentSetupAnswers, ThreadAgentSetupResult, ProposedAgent } from "./api";

/* From a project without agents to agents the person approved: no React, no
   i18n, so node --test can import it (scripts/agentSetup.test.mjs). The
   server keeps the answers and the proposal and decides what an agent may be
   (internal/orchestrator/thread_agent_setup.go). */

export const SETUP_WORK = ["software", "research", "content", "operations", "mixed"] as const;
export const SETUP_STAGES = ["idea", "building", "live"] as const;
export const SETUP_STYLES = ["options", "steps", "thorough"] as const;
export const SETUP_LEVELS = ["ask", "manage"] as const;

/** Of the goal and of a requested change. */
export const MAX_SETUP_TEXT_BYTES = 4 << 10;
export const MAX_AGENT_PURPOSE = 500;

/** What the person fills in before a proposal. */
export interface SetupDraft {
  answers: ThreadAgentSetupAnswers;
  scan: boolean;
}

export function sameDraft(a: SetupDraft, b: SetupDraft): boolean {
  const text = ({ answers, scan }: SetupDraft) =>
    JSON.stringify([answers.goal?.trim() ?? "", answers.work ?? "", answers.stage ?? "", answers.style ?? "", answers.autonomy ?? "", scan]);
  return text(a) === text(b);
}

/** What the dialog shows. A failure with proposals still open stands above
 * them; once every agent is created, there are questions for more. */
export type SetupScreen = "questions" | "writing" | "failed" | "review";

export function setupScreen(setup: ThreadAgentSetup, asking: boolean): SetupScreen {
  if (setup.job?.state === "pending") return "writing";
  if (asking) return "questions";
  if (openProposals(setup).length) return "review";
  return setup.job?.state === "failed" ? "failed" : "questions";
}

export function openProposals(setup: ThreadAgentSetup): ProposedAgent[] {
  return setup.agents.filter((agent) => agent.state === "proposed");
}

/** The agents to approve: all that are open, but those the person left out. */
export function chosenProposals(setup: ThreadAgentSetup, left: ReadonlySet<string>): string[] {
  return openProposals(setup).map((agent) => agent.id).filter((id) => !left.has(id));
}

/** The agents created so far that the screen does not list itself: the review
 * shows the ones of its own proposal. */
export function madeBefore(setup: ThreadAgentSetup, screen: SetupScreen): ThreadAgentSetup["made"] {
  return setup.made.filter((made) => !made.deleted && (screen !== "review" || !setup.agents.some((agent) => agent.id === made.id)));
}

/** The approved agents that exist now, and the ones that do not. */
export function splitResults(results: readonly ThreadAgentSetupResult[]): {
  made: NonNullable<ThreadAgentSetupResult["agent"]>[];
  failed: ThreadAgentSetupResult[];
} {
  return {
    made: results.flatMap((result) => (result.outcome !== "failed" && result.agent ? [result.agent] : [])),
    failed: results.filter((result) => result.outcome === "failed"),
  };
}
