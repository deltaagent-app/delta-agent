import { useState, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { t } from "../i18n";
import { errorMessage, listAgentNotices, setAgentNotice, type AgentNotice } from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { formatDateTime } from "../lib/format";
import { toast } from "../hooks/useToasts";
import { AgentBadge } from "./AgentBadge";
import { ConfirmDialog } from "./ConfirmDialog";

/** The one warning there is so far; a newer server's others are left out. */
const CLAUDE_SKIP_PERMISSIONS = "claude_skip_permissions";

/**
 * Claude Code's one-time warning about skipping permission checks, which an
 * admin accepts once for the server: a task with a home of its own would
 * otherwise stop at it on every start in Full auto.
 */
export function AgentNoticeSettings(): ReactNode {
  const notices = useApi((signal) => listAgentNotices(signal), []);
  const [changing, setChanging] = useState<AgentNotice | null>(null);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const notice = notices.data?.notices.find(({ id }) => id === CLAUDE_SKIP_PERMISSIONS);
  if (!notice) {
    return notices.error ? (
      <div className="field-inline-error" role="status">
        <span>{t("agentNotices.loadError")}</span>
        <PlainButton label={t("common.retry")} className="link-button" onClick={notices.refresh} />
      </div>
    ) : null;
  }
  const accepted = Boolean(changing?.accepted_at);

  const confirm = async () => {
    if (!changing || busy) return;
    setBusy(true);
    setError(null);
    try {
      await setAgentNotice(changing.id, !accepted);
      toast.success(accepted ? t("agentNotices.toast.withdrawn") : t("agentNotices.toast.accepted"));
      setChanging(null);
      notices.refresh();
    } catch (cause) {
      setError(errorMessage(cause));
    } finally {
      setBusy(false);
    }
  };

  return (
    <div id="agent-warnings" className="settings-anchor">
      <h3 className="settings-subhead">{t("agentNotices.title")}</h3>
      <p className="settings-note">{t("agentNotices.note")}</p>
      <dl className="settings-rows">
        <div className="settings-row">
          <dt>
            <AgentBadge kind={notice.agent} label={t("agentNotices.claude.label")} />
          </dt>
          <dd className="agent-login">
            <div className="settings-row__stack settings-row__stack--wrap">
              <span className={notice.accepted_at ? "tag-chip tag-chip--accent" : "tag-chip"}>
                {notice.accepted_at ? t("agentNotices.status.accepted") : t("agentNotices.status.open")}
              </span>
              <span className="agent-login__actions">
                <PlainButton
                  label={notice.accepted_at ? t("agentNotices.withdraw") : t("agentNotices.accept")}
                  className="link-button"
                  onClick={() => {
                    setError(null);
                    setChanging(notice);
                  }}
                />
              </span>
            </div>
            {notice.accepted_at ? (
              <p className="agent-login__muted">
                {t("agentNotices.accepted", { name: notice.accepted_by ?? "", date: formatDateTime(notice.accepted_at) })}
              </p>
            ) : null}
          </dd>
        </div>
      </dl>
      <ConfirmDialog
        open={changing !== null}
        title={accepted ? t("agentNotices.withdraw.title") : t("agentNotices.accept.title")}
        description={accepted ? t("agentNotices.withdraw.description") : t("agentNotices.accept.description")}
        confirmLabel={accepted ? t("agentNotices.withdraw") : t("agentNotices.accept.confirm")}
        tone={accepted ? "primary" : "danger"}
        busy={busy}
        error={error}
        onConfirm={() => void confirm()}
        onClose={() => {
          if (!busy) setChanging(null);
        }}
      />
    </div>
  );
}
