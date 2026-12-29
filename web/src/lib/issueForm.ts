/**
 * The longest a form's link may be once it is encoded again, as GitHub does
 * for someone who is signed out: it sends them to /login?return_to=<link>.
 * Measured on github.com in December 2026: that address works up to about
 * 7,000 characters and answers 500 above it. Longer links lose the form
 * (a bare /login) or are refused (500, 502, 414). The rest is margin. Keep in
 * step with maxIssueFormLink in internal/bugreport.
 */
export const MAX_ISSUE_FORM_LINK = 6500;

/** GitHub refuses an issue whose text is longer than this. */
export const MAX_ISSUE_TEXT = 65536;

/**
 * The tracker's new-issue form with the title and body filled in: GitLab's
 * issue[title] and issue[description], or the title and body GitHub, Gitea
 * and Forgejo read. issueUrl may name the tracker (…/issues) or its form
 * (…/issues/new). "" for an empty or invalid address. The link may be too
 * long to open: see issueFormFits. Keep in step with bugreport.IssueFormURL.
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

/**
 * Whether the tracker takes a form link of this length. Keep in step with
 * bugreport.IssueFormFits.
 */
export function issueFormFits(form: string): boolean {
  return encodeURIComponent(form).length <= MAX_ISSUE_FORM_LINK;
}

export interface IssueForm {
  /** The form's link; "" without a tracker. */
  url: string;
  /** What the link leaves out, for the person to paste into the form. */
  missing: "none" | "description" | "all";
}

/**
 * The form with as much filled in as its link can carry: the whole body, else
 * shortBody (the body without the person's description), else nothing.
 */
export function issueForm(issueUrl: string, title: string, body: string, shortBody: string): IssueForm {
  const full = issueFormUrl(issueUrl, title, body);
  if (!full || issueFormFits(full)) return { url: full, missing: "none" };
  const short = issueFormUrl(issueUrl, title, shortBody);
  if (issueFormFits(short)) return { url: short, missing: "description" };
  return { url: issueFormUrl(issueUrl, "", ""), missing: "all" };
}
