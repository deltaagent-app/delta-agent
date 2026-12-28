import { t } from "../i18n";
import type { PullRequestTarget, RequestDestination, RequestProvider } from "./api";

/** Shown until GET /api/tasks/{id}/pr answers; installation is unknown. */
export const DEFAULT_REQUEST_PROVIDERS: PullRequestTarget["providers"] = [
  { provider: "github", label: "GitHub", noun: "pull request", cli: "gh", installed: true },
  { provider: "gitlab", label: "GitLab", noun: "merge request", cli: "glab", installed: true },
  { provider: "azure-devops", label: "Azure DevOps", noun: "pull request", cli: "az", installed: true },
  { provider: "gitea", label: "Gitea / Forgejo", noun: "pull request", cli: "", installed: false },
  { provider: "bitbucket", label: "Bitbucket Cloud", noun: "pull request", cli: "", installed: false },
];

export function usesForgeAPI(provider: RequestProvider | "" | undefined): boolean {
  return provider === "gitea" || provider === "bitbucket";
}

export function requestDestination(target: PullRequestTarget | null): RequestDestination | undefined {
  if (!target?.target_url || !target.push_url || !target.push_id || target.remote_error) return undefined;
  const { remote, remote_url, push_url, push_id, target_remote, target_url } = target;
  return { remote, remote_url, push_url, push_id, target_remote, target_url };
}

export function connectionHint(provider: RequestProvider): string {
  return provider === "gitea" ? t("requestProvider.setupGitea") : t("requestProvider.setupBitbucket");
}

const STORAGE_PREFIX = "platform.requestProvider.v1.";

export function isRequestProvider(value: unknown): value is RequestProvider {
  return DEFAULT_REQUEST_PROVIDERS.some((item) => item.provider === value);
}

/**
 * The provider a request URL belongs to, from its path: GitLab merge requests
 * live under /-/merge_requests/, Azure DevOps pull requests under
 * /_git/{repo}/pullrequest/, GitHub pull requests under /pull/.
 */
export function providerOfRequestURL(url: string | undefined): RequestProvider | undefined {
  if (!url) return undefined;
  if (url.includes("/merge_requests/")) return "gitlab";
  if (url.includes("/pullrequest/")) return "azure-devops";
  if (url.includes("/pulls/")) return "gitea";
  if (url.includes("/pull-requests/")) return "bitbucket";
  if (url.includes("/pull/")) return "github";
  return undefined;
}

/** The provider the human last opened a request on for this repository. */
export function loadRequestProvider(repoPath: string): RequestProvider | undefined {
  try {
    const value = window.localStorage.getItem(`${STORAGE_PREFIX}${repoPath}`);
    return isRequestProvider(value) ? value : undefined;
  } catch {
    return undefined;
  }
}

export function saveRequestProvider(repoPath: string, provider: RequestProvider): void {
  try {
    window.localStorage.setItem(`${STORAGE_PREFIX}${repoPath}`, provider);
  } catch {
    // Remembering the choice is a convenience; the next dialog asks again.
  }
}

/** "pull request" or "merge request". */
export function requestNoun(provider: RequestProvider): string {
  return provider === "gitlab" ? t("requestProvider.noun.mergeRequest") : t("requestProvider.noun.pullRequest");
}

/** "PR" or "MR", for buttons. */
export function requestShort(provider: RequestProvider): string {
  return provider === "gitlab" ? t("requestProvider.short.mergeRequest") : t("requestProvider.short.pullRequest");
}

/** The CLI the server runs for the provider. */
export function requestCLI(provider: RequestProvider): string {
  return DEFAULT_REQUEST_PROVIDERS.find((item) => item.provider === provider)?.cli ?? "";
}

/** The command that opens the request, for the dialog's description. */
export function requestCommand(provider: RequestProvider): string {
  if (usesForgeAPI(provider)) return "";
  if (provider === "gitlab") return "glab mr create";
  if (provider === "azure-devops") return "az repos pr create";
  return "gh pr create";
}
