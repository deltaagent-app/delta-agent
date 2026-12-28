import type { ReactNode } from "react";
import { t } from "../../i18n";

/** Why the agent judges a task or an issue to be done, in its own words. */
export function Judgement({ input }: { input: Record<string, unknown> }): ReactNode {
  return (
    <dl className="agent-action__input agent-change__fields">
      <div>
        <dt>{t("agentAction.closeTask.reason")}</dt>
        <dd>{typeof input.reason === "string" ? input.reason : ""}</dd>
      </div>
    </dl>
  );
}
