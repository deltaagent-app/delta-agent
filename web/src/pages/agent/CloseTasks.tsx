import { useId, type ReactNode } from "react";
import { Switch } from "@astryxdesign/core/Switch";
import { t } from "../../i18n";

/** What an agent may close, push and pull by itself. Each is a permission of its own. */
export interface Closing {
  close_tasks: boolean;
  close_issues: boolean;
  push_branches: boolean;
  pull_branches: boolean;
}

export const closingOf = (agent?: Partial<Closing>): Closing => ({
  close_tasks: Boolean(agent?.close_tasks), close_issues: Boolean(agent?.close_issues),
  push_branches: Boolean(agent?.push_branches), pull_branches: Boolean(agent?.pull_branches),
});

/**
 * Whether an agent may mark the tasks it started done, close issues, when it
 * judges that they are, push the branches of its tasks, and pull the main
 * checkout, and what that allows: the conditions of the server
 * (internal/orchestrator/thread_close_action.go, thread_close_issue.go,
 * thread_push_action.go and checkout_update.go).
 * Each is apart from the level and from the others, and only on the person's
 * own agents: a shared one never has them for others.
 */
export function ClosingFields({ value, onChange, shared = false, isDisabled }: {
  value: Closing;
  onChange: (closing: Closing) => void;
  /** Others use the agent too. */
  shared?: boolean;
  isDisabled?: boolean;
}): ReactNode {
  return (
    <>
      <ClosingField
        label={t("closeTasks.label")}
        hint={t("closeTasks.hint")}
        title={t("closeTasks.rules.title")}
        rules={[t("closeTasks.rules.settled"), t("closeTasks.rules.merged"), t("closeTasks.rules.rubric"), t("closeTasks.rules.person")]}
        otherwise={t("closeTasks.rules.else")}
        limits={t("closeTasks.rules.limits")}
        value={value.close_tasks}
        onChange={(on) => onChange({ ...value, close_tasks: on })}
        shared={shared}
        isDisabled={isDisabled}
      />
      <ClosingField
        label={t("closeIssues.label")}
        hint={t("closeIssues.hint")}
        title={t("closeIssues.rules.title")}
        rules={[t("closeIssues.rules.tasks"), t("closeIssues.rules.merged"), t("closeIssues.rules.subs"), t("closeIssues.rules.person")]}
        otherwise={t("closeIssues.rules.else")}
        limits={t("closeIssues.rules.limits")}
        value={value.close_issues}
        onChange={(on) => onChange({ ...value, close_issues: on })}
        shared={shared}
        isDisabled={isDisabled}
      />
      <ClosingField
        label={t("pushBranches.label")}
        hint={t("pushBranches.hint")}
        title={t("closeTasks.rules.title")}
        rules={[t("pushBranches.rules.settled"), t("pushBranches.rules.committed"), t("pushBranches.rules.branch"), t("pushBranches.rules.conflict")]}
        otherwise={t("pushBranches.rules.else")}
        limits={t("pushBranches.rules.limits")}
        value={value.push_branches}
        onChange={(on) => onChange({ ...value, push_branches: on })}
        shared={shared}
        isDisabled={isDisabled}
      />
      <ClosingField
        label={t("pullBranches.label")}
        hint={t("pullBranches.hint")}
        title={t("closeTasks.rules.title")}
        rules={[t("pullBranches.rules.clean"), t("pullBranches.rules.forward"), t("pullBranches.rules.upstream"), t("pullBranches.rules.busy")]}
        otherwise={t("pullBranches.rules.else")}
        limits={t("pullBranches.rules.limits")}
        value={value.pull_branches}
        onChange={(on) => onChange({ ...value, pull_branches: on })}
        shared={shared}
        isDisabled={isDisabled}
      />
    </>
  );
}

function ClosingField({ label, hint, title, rules, otherwise, limits, value, onChange, shared, isDisabled }: {
  label: string;
  hint: string;
  title: string;
  rules: string[];
  otherwise: string;
  limits: string;
  value: boolean;
  onChange: (on: boolean) => void;
  shared: boolean;
  isDisabled?: boolean;
}): ReactNode {
  const titleId = useId();
  return (
    <>
      <Switch label={label} description={hint} value={value} onChange={onChange} isDisabled={isDisabled} width="100%" />
      {value ? (
        <section className="agent-agents__links autopilot-rules" aria-labelledby={titleId}>
          <h3 className="agent-agents__label" id={titleId}>{title}</h3>
          <ul className="autopilot-rules__list">
            {rules.map((rule) => <li key={rule}>{rule}</li>)}
          </ul>
          <p className="agent-agents__hint">{otherwise}</p>
          <p className="agent-agents__hint"><strong>{t("autopilotRules.limits.label")}</strong> {limits}</p>
          {shared ? <p className="agent-agents__hint">{t("closeTasks.rules.shared")}</p> : null}
        </section>
      ) : null}
    </>
  );
}
