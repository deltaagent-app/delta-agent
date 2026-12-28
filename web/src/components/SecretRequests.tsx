import { isAdmin, useViewer } from "../lib/viewer";
import { useState, type ReactNode } from "react";
import {
  approveSecretRequest,
  denySecretRequest,
  errorMessage,
  revokeSecretRequest,
  type SecretDecision,
  type SecretRequest,
} from "../lib/api";
import { formatDateTime, formatRelative } from "../lib/format";
import { t, tRich } from "../i18n";
import { toast } from "../hooks/useToasts";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";

type Decision = "approve" | "deny" | "revoke";

const DECIDE: Record<Decision, (id: string) => Promise<SecretDecision>> = {
  approve: approveSecretRequest,
  deny: denySecretRequest,
  revoke: revokeSecretRequest,
};

function decisionToast(decision: Decision, name: string, notified: boolean): string {
  if (decision === "revoke") return t("secretRequests.toast.revoked", { name });
  if (decision === "approve") {
    return notified
      ? t("secretRequests.toast.allowedNotified", { name })
      : t("secretRequests.toast.allowedLater", { name });
  }
  return notified
    ? t("secretRequests.toast.deniedNotified", { name })
    : t("secretRequests.toast.deniedLater", { name });
}

/** Sends one human decision on a consent request and reports the outcome. */
function useDecide(onChanged: () => void) {
  const [busy, setBusy] = useState<string | null>(null);
  const decide = async (request: SecretRequest, decision: Decision) => {
    if (busy) return;
    setBusy(request.id);
    try {
      const result = await DECIDE[decision](request.id);
      toast.success(decisionToast(decision, request.secret_name, result.notified));
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusy(null);
      onChanged();
    }
  };
  return { busy, decide };
}

/**
 * The agent's own words. They are untrusted, so they render as plain text and
 * never as markdown or a link.
 */
function Reason({ text }: { text: string }): ReactNode {
  return text.trim() ? (
    <p className="secret-request__reason" tabIndex={0} aria-label={t("secretRequests.reason.label")}>
      {text}
    </p>
  ) : (
    <p className="secret-request__reason secret-request__reason--empty">{t("secretRequests.reason.empty")}</p>
  );
}

/**
 * Pending consent requests, above the composer: the agent waits on the human
 * here exactly as it does on a dialog, so the card wears the waiting yellow.
 */
export function SecretConsent({
  requests,
  onChanged,
}: {
  requests: SecretRequest[] | undefined;
  onChanged: () => void;
}): ReactNode {
  const { busy, decide } = useDecide(onChanged);
  const pending = (requests ?? []).filter((request) => request.status === "pending");
  if (!pending.length) return null;
  return (
    <section className="secret-consent" aria-label={t("secretRequests.consent.label")}>
      {pending.map((request) => (
        <div className="secret-request" key={request.id} role="group" aria-labelledby={`${request.id}-title`}>
          <div className="secret-request__head">
            <Icon name="key" size={14} />
            <h2 className="secret-request__title" id={`${request.id}-title`}>
              {tRich("secretRequests.consent.title", {
                name: <code className="mono secret-request__name">{request.secret_name}</code>,
              })}
            </h2>
            <span className="secret-request__when" title={formatDateTime(request.created_at)}>
              {formatRelative(request.created_at)}
            </span>
          </div>
          <Reason text={request.reason} />
          <div className="secret-request__actions">
            <Button
              label={busy === request.id ? t("common.sending") : t("secretRequests.allow")}
              size="sm"
              icon={<Icon name="check" size={13} />}
              isDisabled={busy !== null}
              onClick={() => void decide(request, "approve")}
            />
            <Button
              label={t("secretRequests.deny")}
              size="sm"
              icon={<Icon name="close" size={13} />}
              isDisabled={busy !== null}
              onClick={() => void decide(request, "deny")}
            />
            <span className="secret-request__note">
              {t("secretRequests.consent.note")}
            </span>
          </div>
        </div>
      ))}
    </section>
  );
}

function statusText(status: SecretRequest["status"]): string {
  switch (status) {
    case "pending":
      return t("secretRequests.status.pending");
    case "approved":
      return t("secretRequests.status.approved");
    case "denied":
      return t("secretRequests.status.denied");
    case "revoked":
      return t("secretRequests.status.revoked");
  }
}

/**
 * Every consent request of the task, newest first: approved ones can be
 * revoked, the rest read as history. Pending ones are answered in the card
 * above the composer, and here too when the conversation is not on screen.
 */
export function SecretRequestsPanel({
  requests,
  onChanged,
}: {
  requests: SecretRequest[] | undefined;
  onChanged: () => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const { busy, decide } = useDecide(onChanged);
  if (!requests?.length) return null;
  return (
    <section className="rail-panel secret-requests" aria-labelledby="secret-requests-title">
      <h2 className="rail-panel__title" id="secret-requests-title">
        {t("secretRequests.panel.title")}
      </h2>
      <ul className="secret-requests__list">
        {requests.map((request) => (
          <li className="secret-requests__item" key={request.id} data-status={request.status}>
            <div className="secret-requests__line">
              <code className="mono secret-requests__name">{request.secret_name}</code>
              <span className="secret-requests__status">{statusText(request.status)}</span>
              <span
                className="secret-requests__when"
                title={formatDateTime(request.decided_at ?? request.created_at)}
              >
                {formatRelative(request.decided_at ?? request.created_at)}
              </span>
            </div>
            {request.status === "pending" || request.status === "approved" ? (
              <p className="secret-requests__reason">{request.reason || t("secretRequests.noReason")}</p>
            ) : null}
            {admin && request.status === "approved" ? (
              <Button
                label={busy === request.id ? t("secretRequests.revoking") : t("secretRequests.revoke")}
                variant="destructive"
                size="sm"
                isDisabled={busy !== null}
                onClick={() => void decide(request, "revoke")}
              />
            ) : null}
            {admin && request.status === "pending" ? (
              <div className="secret-requests__actions">
                <Button
                  label={t("secretRequests.allow")}
                  size="sm"
                  isDisabled={busy !== null}
                  onClick={() => void decide(request, "approve")}
                />
                <Button
                  label={t("secretRequests.deny")}
                  size="sm"
                  isDisabled={busy !== null}
                  onClick={() => void decide(request, "deny")}
                />
              </div>
            ) : null}
          </li>
        ))}
      </ul>
    </section>
  );
}
