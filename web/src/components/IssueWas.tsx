import type { ReactNode } from "react";
import { t } from "../i18n";
import type { IssueSource } from "../lib/api";
import { formatList } from "../lib/format";
import { issueFieldLabel, priorityLabel } from "../lib/issues";
import { IssueDescription } from "./IssueDescription";

/**
 * What an issue's fields held before an agent changed them, from the
 * timeline's `was`: enough to put a change back by hand. Other issues are
 * named by identifier; a rank is the issue it stood after.
 */
export function IssueWas({ was, source }: { was: unknown; source: IssueSource }): ReactNode {
  if (!was || typeof was !== "object") return null;
  const values = was as Record<string, unknown>;
  const list = (value: unknown) => formatList(Array.isArray(value) ? value.map(String) : []);
  const show = (field: string, value: unknown): ReactNode => {
    switch (field) {
      case "description":
        return value ? <IssueDescription source={source} description={String(value)} /> : t("issueDetail.was.empty");
      case "priority":
        return priorityLabel(Number(value));
      case "labels":
      case "blocked_by":
        return list(value) || t("issueDetail.was.empty");
      case "rank":
        return value ? t("issueDetail.was.after", { issue: String(value) }) : t("issueDetail.was.first");
    }
    return String(value ?? "") || t("issueDetail.was.empty");
  };
  return (
    <details className="issue-was">
      <summary>{t("issueDetail.was.title")}</summary>
      <dl className="issue-was__fields">
        {Object.keys(values).map((field) => (
          <div key={field}>
            <dt>{issueFieldLabel(field)}</dt>
            <dd>{show(field, values[field])}</dd>
          </div>
        ))}
      </dl>
    </details>
  );
}
