import { createContext, createElement, useContext, useEffect, useRef, useState, type ReactNode } from "react";
import { useNavigate } from "./router";
import { userKey } from "./modes";
import type { PermissionMode } from "./api";
import type { MessageKey } from "../i18n";
import { demoScopedKey } from "./demo";
import { WORK_TOUR_START } from "./workTour";

/**
 * First-run setup: the wizard's place, kept in this browser.
 *
 * The wizard opens in Work while there is no project, and stays open until
 * it is finished or closed, even after it created the project. Settings and
 * the dashboard's notices open it again at a step. The guide on the first
 * task follows the task the wizard started, and the first setup of an
 * installation ends in a tour of Work.
 */

export type SetupStep = "agents" | "runtime" | "security" | "modules" | "project" | "task";

/** The wizard's steps, in order. Label and title are message keys, read with t() at render. */
export const SETUP_STEPS: { key: SetupStep; label: MessageKey; title: MessageKey }[] = [
  { key: "agents", label: "setup.step.agents.label", title: "setup.step.agents.title" },
  { key: "runtime", label: "setup.step.runtime.label", title: "setup.step.runtime.title" },
  { key: "security", label: "setup.step.security.label", title: "setup.step.security.title" },
  { key: "modules", label: "setup.step.modules.label", title: "setup.step.modules.title" },
  { key: "project", label: "setup.step.project.label", title: "setup.step.project.title" },
  { key: "task", label: "setup.step.task.label", title: "setup.step.task.title" },
];

export interface SetupState {
  step: SetupStep;
  /** The permission mode the security step chose for the project it creates. */
  permissionMode?: PermissionMode;
  /** The project this run of the wizard created or chose. */
  projectId?: string;
  /** The task the first-task guide follows. */
  guideTaskId?: string;
  /** The guide was put away. */
  guideHidden?: boolean;
  /** This setup began on an installation without any project. */
  initial?: boolean;
  /** The stop the tour of Work is at (lib/workTour.ts); unset is no tour. */
  tour?: string;
}

// The demo keeps a wizard state of its own (lib/demo.ts).
const STORAGE_KEY = demoScopedKey("platform.setup");
const STEP_KEYS = new Set<string>(SETUP_STEPS.map((step) => step.key));
const INITIAL: SetupState = { step: "agents" };

function read(key: string): SetupState {
  try {
    const raw = window.localStorage.getItem(key);
    if (!raw) return INITIAL;
    const parsed = JSON.parse(raw) as Partial<SetupState>;
    return {
      step: parsed.step && STEP_KEYS.has(parsed.step) ? parsed.step : "agents",
      permissionMode: typeof parsed.permissionMode === "string" ? parsed.permissionMode : undefined,
      projectId: typeof parsed.projectId === "string" ? parsed.projectId : undefined,
      guideTaskId: typeof parsed.guideTaskId === "string" ? parsed.guideTaskId : undefined,
      guideHidden: parsed.guideHidden === true,
      initial: parsed.initial === true,
      tour: typeof parsed.tour === "string" ? parsed.tour : undefined,
    };
  } catch {
    return INITIAL;
  }
}

interface SetupActions {
  updateSetup: (patch: Partial<SetupState>) => void;
  openSetup: (step: SetupStep) => void;
  closeSetup: () => void;
}

const SetupContext = createContext<(SetupState & SetupActions) | null>(null);

/** The URL owns visibility. Only the step and first-task guide belong to
 * the account, so an unfinished wizard cannot intercept another link. */
export function SetupProvider({ userId, children }: { userId?: string; children: ReactNode }) {
  const key = userKey(STORAGE_KEY, userId);
  const navigate = useNavigate();
  const [state, setState] = useState(() => read(key));
  const current = useRef(state);
  useEffect(() => {
    const onStorage = (event: StorageEvent) => {
      if (event.key !== key) return;
      current.current = read(key);
      setState(current.current);
    };
    window.addEventListener("storage", onStorage);
    return () => window.removeEventListener("storage", onStorage);
  }, [key]);

  const updateSetup = (patch: Partial<SetupState>) => {
    const next = { ...current.current, ...patch };
    current.current = next;
    setState(next);
    try {
      window.localStorage.setItem(key, JSON.stringify(next));
    } catch {
      // The step still holds for this visit.
    }
  };
  const openSetup = (step: SetupStep) => {
    updateSetup({ step, projectId: undefined, initial: false });
    navigate("/work/setup");
  };
  // Only the first setup leads on to the tour; one run again from Settings
  // leaves the tour as it is.
  const closeSetup = () =>
    updateSetup({
      step: "agents",
      projectId: undefined,
      initial: false,
      ...(current.current.initial ? { tour: WORK_TOUR_START } : {}),
    });
  return createElement(SetupContext.Provider, { value: { ...state, updateSetup, openSetup, closeSetup } }, children);
}

export function useSetup() {
  const value = useContext(SetupContext);
  if (!value) throw new Error("Missing SetupProvider");
  return value;
}
