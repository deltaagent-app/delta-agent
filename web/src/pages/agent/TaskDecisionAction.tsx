import type { ReactNode } from "react";
import { Icon } from "../../components/Icon";
import { permissionModeLabel, usePermissionModes, useProjectSandboxed } from "../../components/PermissionModeField";
import { t, type MessageKey } from "../../i18n";
import type { AgentAction } from "../../lib/api";
import { formatCost } from "../../lib/format";
import type { ActionWords } from "./IssueChange";
import { TaskLink } from "./TaskLink";

/*
 * The cards of a decision about a task that only the person makes: its
 * permission mode, another subscription, lifting its spend pause, and
 * confirming a criterion (internal/orchestrator/thread_task_decision_actions.go).
 * All but the reason or evidence is what the server found.
 */

const WORDS = {
  change_task_permission: "permission",
  switch_subscription: "subscription",
  lift_spend_pause: "spend",
  confirm_criterion: "criterion",
} as const;
type Kind = (typeof WORDS)[keyof typeof WORDS];

const kindOf = ({ name }: Pick<AgentAction, "name">): Kind | undefined => (Object.hasOwn(WORDS, name) ? WORDS[name as keyof typeof WORDS] : undefined);

export const isTaskDecision = (action: AgentAction): boolean => kindOf(action) !== undefined;

const ASK: Record<Kind, MessageKey> = {
  permission: "agentAction.decision.permission.ask",
  subscription: "agentAction.decision.subscription.ask",
  spend: "agentAction.decision.spend.ask",
  criterion: "agentAction.decision.criterion.ask",
};
const ACCEPT: Record<Kind, MessageKey> = {
  permission: "agentAction.decision.permission.accept",
  subscription: "agentAction.decision.subscription.accept",
  spend: "agentAction.decision.spend.accept",
  criterion: "agentAction.decision.criterion.accept",
};

/** The words of the action; undefined for any other. */
export function taskDecisionWords(action: AgentAction): ActionWords | undefined {
  const kind = kindOf(action);
  if (!kind) return undefined;
  const { title } = action;
  return {
    ask: t(ASK[kind], { title }),
    accept: t(ACCEPT[kind]),
    running: t("agentAction.decision.running", { kind, title }),
    failed: t("agentAction.decision.failed", { kind, title }),
    rejected: t("agentAction.decision.rejected", { kind, title }),
  };
}

const text = (value: unknown): string => (typeof value === "string" ? value : "");
const amount = (value: unknown): number => (typeof value === "number" ? value : 0);
const label = (place: unknown): string => text((place as { label?: unknown } | undefined)?.label);

function Field({ name, children }: { name: string; children: ReactNode }): ReactNode {
  return (
    <div>
      <dt>{name}</dt>
      <dd>{children}</dd>
    </div>
  );
}

function Effects({ children }: { children: ReactNode }): ReactNode {
  return <Field name={t("agentAction.protected.effects")}><ul className="agent-action__effects">{children}</ul></Field>;
}

function PermissionFields({ input, waits, project }: { input: Record<string, unknown>; waits: boolean; project?: string }): ReactNode {
  const { data } = usePermissionModes();
  const sandboxed = useProjectSandboxed(project);
  const mode = (value: unknown) => permissionModeLabel(data, text(value), sandboxed);
  return (
    <>
      <Field name={waits ? t("agentAction.protected.now") : t("agentAction.protected.before")}>{mode(input.from)}</Field>
      <Field name={t("agentAction.protected.after")}><strong>{mode(input.to)}</strong></Field>
      {waits ? <Field name={t("agentAction.decision.permission.limit")}>{mode(input.limit)}</Field> : null}
      {waits ? <Effects><li>{t("agentAction.decision.permission.effect")}</li></Effects> : null}
    </>
  );
}

function SubscriptionFields({ input, waits }: { input: Record<string, unknown>; waits: boolean }): ReactNode {
  const limit = amount(input.limit_usd);
  const billing = text(input.billing);
  return (
    <>
      <Field name={waits ? t("agentAction.protected.now") : t("agentAction.protected.before")}>{label(input.from)}</Field>
      <Field name={t("agentAction.protected.after")}><strong>{label(input.to)}</strong></Field>
      {waits ? (
        <Effects>
          <li>{t("agentAction.decision.subscription.effect")}</li>
          {billing ? <li>{t("agentAction.decision.subscription.billing", { billing })}</li> : null}
          {input.usage === "unknown" ? <li>{t("agentAction.decision.subscription.unknown")}</li> : null}
          {limit ? <li>{t("agentAction.decision.subscription.limit", { limit: formatCost(limit) })}</li> : null}
        </Effects>
      ) : null}
    </>
  );
}

function SpendFields({ input, waits }: { input: Record<string, unknown>; waits: boolean }): ReactNode {
  return (
    <>
      <Field name={t("agentAction.decision.spend.spent")}>
        {t("agentAction.decision.spend.of", { spent: formatCost(amount(input.spent_usd)), limit: formatCost(amount(input.limit_usd)) })}
      </Field>
      {waits ? (
        <Effects>
          <li>{t("agentAction.decision.spend.effect", { limit: formatCost(amount(input.limit_usd)) })}</li>
          <li>{t("agentAction.decision.spend.once")}</li>
        </Effects>
      ) : null}
      <Field name={t("agentAction.decision.spend.message")}>{text(input.message)}</Field>
    </>
  );
}

function CriterionFields({ input, waits }: { input: Record<string, unknown>; waits: boolean }): ReactNode {
  return (
    <>
      <Field name={t("agentAction.decision.criterion.text")}><strong>{text(input.text)}</strong></Field>
      {waits ? <Effects><li>{t("agentAction.decision.criterion.effect")}</li></Effects> : null}
    </>
  );
}

/** What the change is and what follows from it; `waits` false once it is over. */
export function AskedTaskDecision({ action, waits = true }: { action: AgentAction; waits?: boolean }): ReactNode {
  const { input } = action;
  const kind = kindOf(action);
  const words = text(kind === "criterion" ? input.evidence : input.reason);
  return (
    <div className="agent-file__shared-body">
      <dl className="agent-action__input agent-change__fields">
        {kind === "permission" ? <PermissionFields input={input} waits={waits} project={action.project?.id} /> : null}
        {kind === "subscription" ? <SubscriptionFields input={input} waits={waits} /> : null}
        {kind === "spend" ? <SpendFields input={input} waits={waits} /> : null}
        {kind === "criterion" ? <CriterionFields input={input} waits={waits} /> : null}
        {words ? (
          <Field name={kind === "criterion" ? t("agentAction.decision.criterion.evidence") : t("agentAction.ownWords")}><q>{words}</q></Field>
        ) : null}
      </dl>
    </div>
  );
}

/** A decision that was carried out: the task, and what it was. */
export function MadeTaskDecision({ action }: { action: AgentAction }): ReactNode {
  const task = action.tasks?.[0];
  const kind = kindOf(action) ?? "permission";
  const notStarted = text(action.input.not_started);
  const done = <span className="agent-filed__name">{t("agentAction.decision.done", { kind, title: action.title })}</span>;
  return (
    <>
      <p className="agent-filed__item">
        <Icon name="check" size={12} />
        <span className="agent-filed__main">{task ? <TaskLink action={action} task={task}>{done}</TaskLink> : done}</span>
      </p>
      {notStarted ? <p className="agent-action__error" role="note">{t("agentAction.decision.subscription.notStarted", { reason: notStarted })}</p> : null}
      <AskedTaskDecision action={action} waits={false} />
    </>
  );
}
