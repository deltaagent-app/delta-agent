import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { t } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { formatList } from "../../lib/format";
import { Link } from "../../lib/router";
import type { ActionWords } from "./IssueChange";

/*
 * The card of change_protected_branches: the list as it is and as it will be,
 * what follows from it, and the agent's reason, marked as its own words
 * (internal/orchestrator/thread_protected_branches_action.go). All but the
 * reason is what the server found.
 */

export const isProtectedAction = ({ name }: AgentAction) => name === "change_protected_branches";

const names = (value: unknown): string[] => (Array.isArray(value) ? value.filter((name): name is string => typeof name === "string") : []);

/** The words of the action; undefined for any other. */
export function protectedActionWords(action: AgentAction): ActionWords | undefined {
  if (!isProtectedAction(action)) return undefined;
  const { title } = action;
  return {
    ask: t("agentAction.protected.ask", { title }),
    accept: t("agentAction.protected.accept"),
    running: t("agentAction.protected.running", { title }),
    failed: t("agentAction.protected.failed", { title }),
    rejected: t("agentAction.protected.rejected", { title }),
  };
}

function Branches({ list }: { list: string[] }): ReactNode {
  if (!list.length) return t("agentAction.protected.none");
  return list.map((name, i) => <span key={name}>{i ? ", " : null}<code>{name}</code></span>);
}

/** What the change is and what follows from it; `effects` false once it is over. */
export function AskedProtected({ input, effects = true }: { input: Record<string, unknown>; effects?: boolean }): ReactNode {
  const to = names(input.to);
  const added = names(input.added);
  const covered = names(input.covered);
  const freed = names(input.removed).filter((name) => !covered.includes(name));
  const reason = typeof input.reason === "string" ? input.reason : "";
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input agent-change__fields">
        <div>
          <dt>{effects ? t("agentAction.protected.now") : t("agentAction.protected.before")}</dt>
          <dd><Branches list={names(input.from)} /></dd>
        </div>
        <div>
          <dt>{t("agentAction.protected.after")}</dt>
          <dd><Branches list={to} /></dd>
        </div>
        {effects ? (
          <div>
            <dt>{t("agentAction.protected.effects")}</dt>
            <dd>
              <ul className="agent-action__effects">
                {freed.length ? <li>{t("agentAction.protected.effect.freed", { branches: formatList(freed), count: freed.length })}</li> : null}
                {covered.length ? <li>{t("agentAction.protected.effect.covered", { branches: formatList(covered), count: covered.length })}</li> : null}
                {added.length ? <li>{t("agentAction.protected.effect.guarded", { branches: formatList(added), count: added.length })}</li> : null}
                {to.length ? null : <li>{t("agentAction.protected.effect.open")}</li>}
              </ul>
            </dd>
          </div>
        ) : null}
        {reason ? (
          <div>
            <dt>{t("agentAction.ownWords")}</dt>
            <dd><q>{reason}</q></dd>
          </div>
        ) : null}
      </dl>
    </div>
  );
}

/** A change that was made: where to see it, and what it was. */
export function MadeProtected({ action }: { action: AgentAction }): ReactNode {
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="check" size={12} />
        <span className="agent-filed__main">
          <Link to="/work" className="agent-filed__link">
            <span className="agent-filed__name">{t("agentAction.protected.done", { title: action.title })}</span>
          </Link>
        </span>
      </p>
      <AskedProtected input={action.input} effects={false} />
    </>
  );
}
