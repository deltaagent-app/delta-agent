import { useCallback, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { t } from "../i18n";
import { demoScopedKey } from "../lib/demo";
import { userKey } from "../lib/modes";
import { useViewer } from "../lib/viewer";
import { Icon } from "./Icon";

const DISMISSED_KEY = "platform.agentModeNotice";

function readDismissed(key: string): boolean {
  try {
    return window.localStorage.getItem(key) === "1";
  } catch {
    return false;
  }
}

/**
 * Says above Agent mode that it is not finished and can give problems, until
 * the person dismisses it in this browser.
 */
export function AgentModeNotice(): ReactNode {
  const viewer = useViewer();
  const key = userKey(demoScopedKey(DISMISSED_KEY), viewer.user?.id);
  const [dismissed, setDismissed] = useState<string | null>(null);
  const dismiss = useCallback(() => {
    try {
      window.localStorage.setItem(key, "1");
    } catch {
      // Dismissed until the page is loaded again.
    }
    setDismissed(key);
    // The button goes away with the notice, so the page takes the focus.
    document.getElementById("main")?.focus({ preventScroll: true });
  }, [key]);

  if (dismissed === key || readDismissed(key)) return null;
  return (
    <div className="agents-notice agents-notice--caution" role="note" aria-label={t("agentModeNotice.label")}>
      <Icon name="warning" size={15} />
      <p className="agents-notice__text">
        <strong>{t("agentModeNotice.title")}</strong> {t("agentModeNotice.body")}
      </p>
      <span className="agents-notice__actions">
        <Button label={t("agentModeNotice.dismiss")} size="sm" variant="ghost" onClick={dismiss} />
      </span>
    </div>
  );
}
