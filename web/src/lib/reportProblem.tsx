import { createContext, useContext } from "react";

/**
 * Opens Report a problem; with a task id, that task's runs and timeline can go
 * in the bundle.
 */
export type ReportProblem = (taskId?: string) => void;

const ReportProblemContext = createContext<ReportProblem | null>(null);

export const ReportProblemProvider = ReportProblemContext.Provider;

/**
 * The shell's Report a problem opener, which Help, Settings › Health and a
 * task's menu use; null where the dialog is not offered (outside the project
 * shell, or for a viewer), so the entry is left out.
 */
export function useReportProblem(): ReportProblem | null {
  return useContext(ReportProblemContext);
}
