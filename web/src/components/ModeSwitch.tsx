import { createContext, useContext, type ReactNode } from "react";
import { t } from "../i18n";
import type { NavigationScope } from "../lib/modes";
import { Link } from "../lib/router";

export const ModeContext = createContext<{
  scope: NavigationScope;
  agent: string;
  work: string;
  /** The threads that need the person, by ID: the one count of them outside the inbox. */
  waiting: ReadonlySet<string>;
}>({ scope: "work", agent: "/agent", work: "/work", waiting: new Set() });

export function useMode() {
  return useContext(ModeContext);
}

/** Real links keep open-in-new-tab, history and keyboard activation native. */
export function ModeSwitch(): ReactNode {
  const { scope, agent, work, waiting } = useMode();
  // In Agent mode the inbox says it.
  const count = scope === "agent" ? 0 : waiting.size;
  return (
    <nav className="mode-switch" aria-label={t("mode.label")}>
      <Link className="mode-switch__link" to={agent} aria-current={scope === "agent" ? "page" : undefined}>{t("mode.agent")}
        {count ? <WaitingCount count={count} label={t("agentInbox.waiting", { count })} /> : null}
      </Link>
      <Link className="mode-switch__link" to={work} aria-current={scope !== "agent" ? "page" : undefined}>{t("mode.work")}</Link>
    </nav>
  );
}

export function WaitingCount({ count, label }: { count: number; label: string }): ReactNode {
  return (
    <span className="waiting-count">
      <span aria-hidden="true">{count > 99 ? "99+" : count}</span>
      <span className="sr-only"> {label}</span>
    </span>
  );
}
