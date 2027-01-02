import type { AgentAction, SandboxState } from "./api";
import type { MockResponse } from "./mock";

/*
 * create_project in the demo, as internal/orchestrator/thread_project_actions.go
 * does it: a project at once from a folder, and a clone that goes on after
 * the reply with a job the card follows.
 */

/** What create_project takes, and what its card shows. */
export interface MockProjectInput {
  start: "new_folder" | "existing_folder" | "clone";
  name: string;
  description?: string;
  /** The full path. */
  folder: string;
  url?: string;
  branch?: string;
  /** The name of the connection that signs in; "" is git's own sign-in. */
  connection?: string;
  /** The agent is someone else's, so the project gets no link to it. */
  unlinked?: true;
}

/** One thing a demo reply does: create this project. */
export interface MockProjectAction {
  name: "create_project";
  input: MockProjectInput;
}

/** What creating projects needs from the rest of the mock. */
export interface ProjectActionDeps {
  nowIso(): string;
  /** Creates the project (201 with it), starts a clone (202 with its job; ended says how it went), or refuses. */
  create(input: MockProjectInput, runsIn: SandboxState, ended: (result: MockResponse) => void): MockResponse;
  /** Stops a running clone. */
  stop(job: string): void;
}

const message = (refused: MockResponse) => (refused.body as { error?: { message?: string } }).error?.message;

export function createProjectActionsMock(deps: ProjectActionDeps) {
  return {
    /** Why a new project waits for the person, at every level: they also choose sandbox or host. */
    approval(level: string): string {
      return level === "ask" ? "ask_first" : "new_project";
    },

    /**
     * Carries out a create_project action; the refusal when it cannot start.
     * made links the project to the agent and says how the action now shows
     * it; changed announces an action that ended later.
     */
    carryOut(
      action: AgentAction,
      made: (project: string) => AgentAction["project"],
      changed: () => void,
      runsIn?: SandboxState,
    ): MockResponse | null {
      if (!runsIn) {
        return { status: 400, body: { error: { code: "invalid_input", message: 'choose where the project\'s tasks run: runs_in must be "sandbox" or "host"' } } };
      }
      const settle = (result: MockResponse) => {
        delete action.clone_job;
        delete action.error;
        if (result.status < 300) {
          Object.assign(action, { state: "done", project: made((result.body as { id: string }).id) });
        } else {
          // An accepted card waits again with the reason; the agent's own change failed.
          Object.assign(action, { state: action.approval ? "waiting" : "failed", error: message(result) });
        }
        action.updated_at = deps.nowIso();
      };
      const answer = deps.create(action.input as unknown as MockProjectInput, runsIn, (result) => {
        if (action.state !== "running") return; // stopped meanwhile
        settle(result);
        changed();
      });
      if (answer.status >= 300) return answer;
      if (answer.status !== 202) {
        settle(answer);
        return null;
      }
      delete action.error;
      Object.assign(action, { state: "running", clone_job: (answer.body as { id: string }).id, updated_at: deps.nowIso() });
      return null;
    },

    /** Rejecting a running clone stops it. */
    stop(action: AgentAction) {
      if (action.clone_job) deps.stop(action.clone_job);
      delete action.clone_job;
      Object.assign(action, { state: "rejected", updated_at: deps.nowIso() });
    },
  };
}
