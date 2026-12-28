import { useViewer, canOperate } from "../lib/viewer";
import { useState, type ReactNode } from "react";
import {
  errorMessage,
  getIssueTracker,
  issueExternalAction,
  type IssueDetail,
} from "../lib/api";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { formatDateTime, formatList, formatRelative } from "../lib/format";
import { isParkedStatus } from "../lib/issues";
import { trackerName } from "../lib/issueTracker";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";
import { ErrorText } from "./ErrorText";

/**
 * The issue's copy in the project's external tracker: its key and link, or
 * the actions that send it there or attach it to an existing one. Hidden in a
 * project without a tracker.
 */
export function IssueTrackerPanel({
  issue,
  onUpdated,
}: {
  issue: IssueDetail;
  onUpdated: (issue: IssueDetail) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const trackerApi = useApi((signal) => getIssueTracker(signal), [issue.project_id]);
  const tracker = trackerApi.data?.tracker ?? null;
  const [busy, setBusy] = useState<null | "push" | "link" | "unlink">(null);
  const [linking, setLinking] = useState(false);
  const [ref, setRef] = useState("");
  const [error, setError] = useState<string | null>(null);
  const external = issue.external;

  if (!external && !tracker) return null;
  const name = trackerName(external?.provider ?? tracker?.provider);
  const paused = tracker !== null && !tracker.enabled;

  const syncedText = (at: string | undefined) =>
    at ? formatRelative(at, Date.now()) : t("issueTrackerPanel.syncedNever");

  const run = async (action: "push" | "link" | "unlink") => {
    setBusy(action);
    setError(null);
    try {
      const updated = await issueExternalAction(issue.id, action, action === "link" ? ref.trim() : undefined);
      onUpdated(updated);
      setLinking(false);
      setRef("");
      toast.success(
        action === "unlink"
          ? t("issueTrackerPanel.toast.unlinked", { identifier: issue.identifier, tracker: name })
          : t("issueTrackerPanel.toast.linked", {
              identifier: issue.identifier,
              key: updated.external?.key ?? t("issueTrackerPanel.toast.linkedFallback"),
              tracker: name,
            }),
      );
    } catch (err) {
      setError(errorMessage(err));
    } finally {
      setBusy(null);
    }
  };

  return (
    <section className="panel issue-panel" aria-labelledby="issue-tracker">
      <div className="section__head issue-panel__head">
        <h2 className="section__title" id="issue-tracker">
          {name}
        </h2>
      </div>
      {external ? (
        <dl className="issue-props">
          <div className="issue-props__row">
            <dt>{t("issueTrackerPanel.issue")}</dt>
            <dd>
              {external.url ? (
                <a href={external.url} target="_blank" rel="noreferrer" className="agent-facts__link mono">
                  {external.key}
                </a>
              ) : (
                <span className="mono">{external.key}</span>
              )}
            </dd>
          </div>
          <div className="issue-props__row">
            <dt>{t("issueTrackerPanel.synced")}</dt>
            <dd title={external.synced_at ? formatDateTime(external.synced_at) : undefined}>
              {paused
                ? t("issueTrackerPanel.syncedPaused", { synced: syncedText(external.synced_at) })
                : syncedText(external.synced_at)}
            </dd>
          </div>
          {issue.held_fields?.length ? (
            <div className="issue-props__row">
              <dt>{t("issueTrackerPanel.held")}</dt>
              <dd title={t("issueTrackerPanel.held.title")}>
                {t("issueTrackerPanel.held.value", { fields: formatList(issue.held_fields) })}
              </dd>
            </div>
          ) : null}
          <div className="issue-tracker-actions">
            {tracker && !paused && operates ? (
              <Button
                size="sm"
                label={busy === "push" ? t("issueTrackerPanel.sending") : t("issueTrackerPanel.sendChanges")}
                isDisabled={busy !== null}
                onClick={() => void run("push")}
              />
            ) : null}
            {operates ? (
              <Button
                size="sm"
                label={busy === "unlink" ? t("issueTrackerPanel.unlinking") : t("issueTrackerPanel.unlink")}
                isDisabled={busy !== null}
                onClick={() => void run("unlink")}
              />
            ) : null}
          </div>
        </dl>
      ) : linking ? (
        <form
          className="issue-tracker-actions"
          onSubmit={(event) => {
            event.preventDefault();
            if (ref.trim()) void run("link");
          }}
        >
          <TextInput
            label={t("issueTrackerPanel.ref.label", { tracker: name })}
            isLabelHidden
            size="sm"
            value={ref}
            onChange={(value) => setRef(value)}
            placeholder={tracker?.provider === "linear" || tracker?.provider === "jira" ? `${tracker.repo}-42` : "#12"}
            hasAutoFocus
          />
          <Button size="sm" type="submit" variant="primary" label={busy === "link" ? t("issueTrackerPanel.linking") : t("issueTrackerPanel.link")} isDisabled={busy !== null || !ref.trim()} />
          <Button size="sm" label={t("common.cancel")} isDisabled={busy !== null} onClick={() => setLinking(false)} />
        </form>
      ) : (
        <>
          <p className="issue-panel__empty">
            {paused
              ? t("issueTrackerPanel.paused")
              : isParkedStatus(issue.status)
                ? t("issueTrackerPanel.acceptFirst", { tracker: name })
                : t("issueTrackerPanel.notThere", { tracker: name })}
          </p>
          {!paused ? (
            <div className="issue-tracker-actions">
              {operates ? (
                <Button
                  size="sm"
                  label={busy === "push" ? t("issueTrackerPanel.sending") : t("issueTrackerPanel.sendTo", { tracker: name })}
                  isDisabled={busy !== null || isParkedStatus(issue.status)}
                  onClick={() => void run("push")}
                />
              ) : null}
              {operates ? <Button size="sm" label={t("issueTrackerPanel.linkExisting")} isDisabled={busy !== null} onClick={() => setLinking(true)} /> : null}
            </div>
          ) : null}
        </>
      )}
      {error ? <p className="form-error-banner"><ErrorText message={error} /></p> : null}
    </section>
  );
}
