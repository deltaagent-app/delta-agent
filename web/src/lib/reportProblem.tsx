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

/**
 * The tracker's new-issue form with the title and body filled in: GitLab's
 * issue[title] and issue[description], or the title and body GitHub, Gitea
 * and Forgejo read. issueUrl may name the tracker (…/issues) or its form
 * (…/issues/new). "" for an empty or invalid address. Keep in step with
 * bugreport.IssueFormURL.
 */
export function issueFormUrl(issueUrl: string, title: string, body: string): string {
  let url: URL;
  try {
    url = new URL(issueUrl.trim());
  } catch {
    return "";
  }
  if ((url.protocol !== "https:" && url.protocol !== "http:") || !url.host) return "";
  let path = url.pathname.replace(/\/+$/, "");
  if (path.endsWith("/issues")) path += "/new";
  url.pathname = path;
  const gitlab = path.includes("/-/issues");
  url.searchParams.set(gitlab ? "issue[title]" : "title", title);
  url.searchParams.set(gitlab ? "issue[description]" : "body", body);
  return url.toString();
}
