import { useCallback, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { getArchivedAgents } from "../lib/api";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { usePhone } from "../hooks/usePhone";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { demoScopedKey } from "../lib/demo";
import { isAutomationEvent } from "../lib/eventRouting";
import { userKey } from "../lib/modes";
import { agentSetupHref, archivedAgentHref, ARCHIVED_AGENTS_HREF } from "../lib/namedAgents";
import { useProject } from "../lib/project";
import { useNavigate } from "../lib/router";
import { canOperate, useViewer } from "../lib/viewer";
import { Icon } from "./Icon";

const DISMISSED_KEY = "platform.namedAgentsNotice";

function readDismissed(key: string): boolean {
  try {
    return window.localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

/**
 * Says once per person and project that the named agents are archived, that
 * what used them keeps its settings, and where agents are made now. An old
 * link to a named agent shows it again, in Agent mode, whatever was dismissed.
 */
export function NamedAgentsNotice({
  from = null,
}: {
  /** The agent an old link named, "" for the list, null when none led here. */
  from?: string | null;
}): ReactNode {
  const { project } = useProject();
  const viewer = useViewer();
  const operates = canOperate(viewer.role);
  const navigate = useNavigate();
  const phone = usePhone();
  const key = userKey(`${demoScopedKey(DISMISSED_KEY)}.${project?.id ?? "none"}`, viewer.user?.id);
  const [dismissed, setDismissed] = useState<string | null>(null);
  const linked = from !== null;
  const hidden = !linked && (dismissed === key || readDismissed(key));
  const refresh = useEventRefresh(isAutomationEvent);
  const api = useApi((signal) => getArchivedAgents(signal), [project?.id, refresh], {
    enabled: Boolean(project?.id) && !hidden,
    scope: project?.id ?? "",
  });
  const dismiss = useCallback(() => {
    try {
      window.localStorage.setItem(key, "1");
    } catch {
      // Dismissed until the page is loaded again.
    }
    setDismissed(key);
    // The button goes away with the notice, so the page takes the focus.
    document.getElementById("main")?.focus({ preventScroll: true });
    if (linked) navigate("/agent", { replace: true });
  }, [key, linked, navigate]);

  if (hidden || !project) return null;
  if (!api.data && !api.error) return null;
  const { count = 0, kept = 0, paused = 0 } = api.data ?? {};
  // Without any here there is nothing to tell, but an old link needs an answer.
  if (!count && !linked) return null;
  const readable = count > 0 || !api.data;
  return (
    <div className="agents-notice" role="note" aria-label={t("namedAgentsNotice.label")}>
      <Icon name="info" size={15} />
      <p className="agents-notice__text">
        <strong>{t("namedAgentsNotice.title")}</strong>{" "}
        {count
          ? t("namedAgentsNotice.body", { count, kept, project: project.name })
          : readable
            ? t("settings.archivedAgents.note")
            : t("namedAgentsNotice.none", { project: project.name })}
        {paused ? ` ${t("namedAgentsNotice.paused", { count: paused })}` : null}
      </p>
      {phone ? (
        <IconButton
          label={t("namedAgentsNotice.dismiss")}
          icon={<Icon name="close" size={16} />}
          size="sm"
          variant="ghost"
          onClick={dismiss}
          className="agents-notice__close"
        />
      ) : null}
      <span className="agents-notice__actions">
        {paused ? (
          <Button label={t("namedAgentsNotice.review")} size="sm" variant="ghost" href="/automations" />
        ) : null}
        {readable ? (
          <Button
            label={from ? t("namedAgentsNotice.readOne") : t("namedAgentsNotice.read")}
            size="sm"
            variant="ghost"
            href={from ? archivedAgentHref(from) : ARCHIVED_AGENTS_HREF}
          />
        ) : null}
        {operates ? (
          <Button label={t("namedAgentsNotice.setUp")} size="sm" href={agentSetupHref(project.id)} />
        ) : null}
        {phone ? null : (
          <Button label={t("namedAgentsNotice.dismiss")} size="sm" variant="ghost" onClick={dismiss} />
        )}
      </span>
    </div>
  );
}
