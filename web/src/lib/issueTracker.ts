import type { IssueTrackerProvider } from "./api";
import { t } from "../i18n";

/** Display name of an external tracker. */
export function trackerName(provider: IssueTrackerProvider | string | undefined): string {
  switch (provider) {
    case "github":
      return "GitHub";
    case "gitlab":
      return "GitLab";
    case "linear":
      return "Linear";
    case "jira":
      return "Jira Cloud";
  }
  return t("issueTracker.name.fallback");
}

/** What the repository field names for each provider. */
export function trackerRepoHelp(provider: IssueTrackerProvider): {
  label: string;
  placeholder: string;
  hint: string;
} {
  switch (provider) {
    case "github":
      return {
        label: t("issueTracker.repo.github.label"),
        placeholder: "owner/name",
        hint: t("issueTracker.repo.github.hint"),
      };
    case "gitlab":
      return {
        label: t("issueTracker.repo.gitlab.label"),
        placeholder: "group/name",
        hint: t("issueTracker.repo.gitlab.hint"),
      };
    case "jira":
      return {
        label: t("issueTracker.repo.jira.label"),
        placeholder: "ENG",
        hint: t("issueTracker.repo.jira.hint"),
      };
    case "linear":
      return {
        label: t("issueTracker.repo.linear.label"),
        placeholder: "ENG",
        hint: t("issueTracker.repo.linear.hint"),
      };
  }
}
