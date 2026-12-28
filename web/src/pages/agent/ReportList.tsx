import { useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { t } from "../../i18n";
import { newClientId } from "../../lib/agentChat";
import { reportHref } from "../../lib/agentReports";
import { createThreadReport, errorCode, errorMessage, listThreadReports, type AgentReport } from "../../lib/api";
import { formatDateTime } from "../../lib/format";
import { Link, useNavigate } from "../../lib/router";

/*
 * A thread's reports, from the conversation's header: open one, or create
 * one from the conversation so far. Creating starts one isolated turn that
 * writes it; the report opens at once and shows that turn's progress.
 */

function createError(error: unknown): string {
  switch (errorCode(error)) {
    case "reports_full":
      return t("agentReport.error.reportsFull");
    case "illegal_transition":
      return t("agentReport.error.nothingYet");
    default:
      return errorMessage(error);
  }
}

function reportState(report: AgentReport): { status: string; text: string } | null {
  if (report.job?.state === "pending") return { status: "running", text: t("agentReport.list.writing") };
  if (report.job?.state === "failed") return { status: "failed", text: t("agentReport.list.failed") };
  return null;
}

export function ReportsDialog({
  threadId,
  open,
  onClose,
  canCreate,
  answered,
}: {
  threadId: string;
  open: boolean;
  onClose: () => void;
  /** The person may write and the thread is not archived. */
  canCreate: boolean;
  /** The thread has an answered question to report on. */
  answered: boolean;
}): ReactNode {
  const navigate = useNavigate();
  const refresh = useEventRefresh((event) => event.type === "thread.updated" && event.thread_id === threadId, 120, 500);
  const list = useApi((signal) => listThreadReports(threadId, signal), [threadId, refresh, open], { enabled: open });
  const [creating, setCreating] = useState(false);
  const [problem, setProblem] = useState<string | null>(null);
  // One client id per attempt: a retry after a lost answer opens the same report.
  const clientId = useRef<string | null>(null);

  const create = async () => {
    if (creating) return;
    setCreating(true);
    setProblem(null);
    clientId.current ??= newClientId();
    try {
      const report = await createThreadReport(threadId, clientId.current);
      clientId.current = null;
      onClose();
      navigate(reportHref(threadId, report.id));
    } catch (error) {
      const code = errorCode(error);
      if (code && code !== "offline") clientId.current = null;
      setProblem(createError(error));
    } finally {
      setCreating(false);
    }
  };

  const reports = list.data?.reports ?? [];
  return (
    <Dialog
      open={open}
      onClose={onClose}
      title={t("agentReport.list.title")}
      description={t("agentReport.list.lede")}
      purpose="info"
      width={560}
      footerNote={canCreate && !answered ? t("agentReport.list.needsAnswer") : undefined}
      footer={
        canCreate ? (
          <Button
            label={creating ? t("agentReport.list.creating") : t("agentReport.list.create")}
            variant="primary"
            isDisabled={creating || !answered}
            onClick={() => void create()}
          />
        ) : undefined
      }
    >
      {problem ? (
        <p className="agent-notice" data-tone="failed" role="alert">{problem}</p>
      ) : null}
      {list.error ? (
        <p className="agent-notice" data-tone="failed" role="alert"><ErrorText error={list.error} /></p>
      ) : null}
      {list.loading && !list.data ? <p className="agent-pane__loading" role="status">{t("common.loading")}</p> : null}
      {list.data && !reports.length ? <p className="agent-report__none">{t("agentReport.list.empty")}</p> : null}
      {reports.length ? (
        <ul className="agent-report-list">
          {reports.map((report) => {
            const state = reportState(report);
            return (
              <li key={report.id}>
                <Link to={reportHref(threadId, report.id)} className="agent-report-list__link" onClick={onClose}>
                  <span className="agent-report-list__title">{report.title || t("agentReport.untitled")}</span>
                  <span className="agent-report-list__meta">
                    {state ? (
                      <span className="agent-report-list__state">
                        <span className="lamp" data-status={state.status} data-lit="true" aria-hidden="true" />
                        {state.text}
                      </span>
                    ) : null}
                    <span>{t("agentReport.list.revisions", { count: report.revisions })}</span>
                    <time dateTime={report.updated_at}>{formatDateTime(report.updated_at)}</time>
                  </span>
                </Link>
              </li>
            );
          })}
        </ul>
      ) : null}
    </Dialog>
  );
}
