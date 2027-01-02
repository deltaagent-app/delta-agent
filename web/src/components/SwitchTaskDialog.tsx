import { useEffect, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import {
  errorMessage,
  getAgents,
  getTask,
  getTaskSwitchOptions,
  listAgentAccounts,
  switchTask,
  type PreferenceBlock,
  type SwitchRecommendation,
  type SwitchSubscription,
  type Task,
} from "../lib/api";
import { agentAccountRef, findAgentAccount, switchStartingModel } from "../lib/agentAccounts";
import { planBlock } from "../lib/modelPreferences";
import { blockedNotice, markedLabel } from "../lib/preferenceBlocks";
import { useApi } from "../hooks/useApi";
import { usePreferenceBlocks } from "../hooks/usePreferenceBlocks";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { formatResetTime } from "../lib/format";
import { AgentModelFields } from "./AgentModelFields";
import { claudeAccountId } from "./ClaudeAccountField";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";

/*
 * Switch a task that hit a usage limit to another subscription, model and
 * effort. Every subscription the server offers may be picked, and its own
 * model menu follows it. Between accounts of Claude Code the person chooses
 * whether the agent keeps its session; any other switch starts a new one with
 * the conversation so far as its brief.
 */

function subscriptionKey(sub: SwitchSubscription): string {
  return `${sub.kind}:${sub.account || "-"}`;
}

function subscriptionName(sub: SwitchSubscription): string {
  if (!sub.label || sub.label === sub.kind_label) return sub.kind_label;
  return `${sub.kind_label} · ${sub.label}`;
}

function usageText(sub: SwitchSubscription): string {
  if (sub.usage === "ok") return t("switchTaskDialog.usage.ok");
  if (sub.usage === "limited") {
    return sub.resets_at
      ? t("switchTaskDialog.usage.limitedReset", { time: formatResetTime(sub.resets_at) })
      : t("switchTaskDialog.usage.limited");
  }
  return t("switchTaskDialog.usage.unknown");
}

function optionLabel(sub: SwitchSubscription): string {
  const parts = [subscriptionName(sub)];
  if (sub.plan) parts.push(sub.plan);
  if (sub.current) parts.push(t("switchTaskDialog.current"));
  parts.push(usageText(sub));
  if (sub.billing) parts.push(sub.billing === "api_key" ? t("switchTaskDialog.billing.apiKey") : t("switchTaskDialog.billing.extraUsage"));
  return parts.join(" · ");
}

const isFor = (recommended: SwitchRecommendation | undefined, sub: SwitchSubscription): boolean =>
  recommended?.kind === sub.kind && recommended.account === sub.account;

/**
 * What the server recommends, else the first subscription worth switching to:
 * another with headroom, else another, else the first. One the person blocked is offered to pick by hand
 * and starts chosen only when there is nothing else.
 */
function defaultSubscription(
  subscriptions: SwitchSubscription[],
  blocks: PreferenceBlock[],
  recommended: SwitchRecommendation | undefined,
): SwitchSubscription | undefined {
  const best = subscriptions.find((sub) => isFor(recommended, sub));
  if (best) return best;
  const wanted = subscriptions.filter((sub) => !planBlock(blocks, sub));
  return (
    wanted.find((sub) => !sub.current && sub.usage === "ok") ??
    wanted.find((sub) => !sub.current) ??
    subscriptions.find((sub) => !sub.current) ??
    subscriptions[0]
  );
}

export function SwitchTaskDialog({
  open,
  task,
  allowedOnly = false,
  onClose,
  onSwitched,
}: {
  open: boolean;
  task: Task;
  /** Leaves out what would be billed to an API key where the project does not allow that. */
  allowedOnly?: boolean;
  onClose: () => void;
  /** The task after the switch, started on its new subscription or not. */
  onSwitched: (task: Task) => void;
}): ReactNode {
  const optionsApi = useApi((signal) => getTaskSwitchOptions(task.id, signal), [open, task.id], {
    enabled: open,
    scope: task.id,
  });
  const agentsApi = useApi((signal) => getAgents(signal), [open], { enabled: open });
  const accountsApi = useApi((signal) => listAgentAccounts(signal), [open], { enabled: open });
  const blocks = usePreferenceBlocks(task.project_id, open);
  const [selectedKey, setSelectedKey] = useState("");
  const [model, setModel] = useState("");
  const [effort, setEffort] = useState("");
  const [keep, setKeep] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const modelTouchedRef = useRef(false);

  const recommended = optionsApi.data?.recommended;
  const subscriptions = (optionsApi.data?.subscriptions ?? []).filter((sub) => !allowedOnly || !sub.not_allowed);
  const selected =
    subscriptions.find((sub) => subscriptionKey(sub) === selectedKey) ?? undefined;
  const agents = agentsApi.data?.agents ?? [];
  const selectedAgent = selected ? agents.find((agent) => agent.kind === selected.kind) : undefined;

  // Each opening starts clean and picks the best subscription once the list arrives.
  useEffect(() => {
    if (!open) return;
    setSelectedKey("");
    setModel("");
    setEffort("");
    setKeep(true);
    modelTouchedRef.current = false;
    setError(null);
    // Only a new opening resets the form, not a refresh of the task.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, task.id]);

  useEffect(() => {
    if (!open || !subscriptions.length || !blocks) return;
    if (selected) return;
    const pick = defaultSubscription(subscriptions, blocks, recommended);
    if (pick) setSelectedKey(subscriptionKey(pick));
  }, [open, subscriptions, selected, blocks]);

  // Until picked by hand, the model and effort are the recommended ones on
  // that subscription, elsewhere the account's default, else the task's own.
  const accounts = accountsApi.data?.accounts;
  useEffect(() => {
    if (!open || !selected || modelTouchedRef.current) return;
    if (recommended && isFor(recommended, selected)) {
      setModel(recommended.model);
      setEffort(recommended.effort ?? "");
      return;
    }
    const ref = agentAccountRef(selected.kind, selected.account);
    const start = switchStartingModel(selected.kind, ref, findAgentAccount(accounts, ref), {
      agent_kind: task.agent_kind,
      agent_model: task.agent_model,
      agent_effort: task.agent_effort,
    });
    setModel(start.model);
    setEffort(start.effort);
  }, [open, selected, recommended, accounts, task.agent_kind, task.agent_model, task.agent_effort]);

  const chooseSubscription = (key: string) => {
    if (key === selectedKey) return;
    modelTouchedRef.current = false;
    setSelectedKey(key);
    setModel("");
    setEffort("");
    setError(null);
  };

  const submit = async (event?: FormEvent) => {
    event?.preventDefault();
    if (!selected || busy) return;
    setBusy(true);
    setError(null);
    const name = subscriptionName(selected);
    const targetModel = model.trim();
    try {
      const updated = await switchTask(task.id, {
        agent_kind: selected.kind,
        ...(selected.kind === "claude" ? { agent_account: selected.account } : {}),
        agent_model: targetModel,
        agent_effort: effort,
        ...(selected.keeps_session && keep ? { keep_session: true } : {}),
      });
      toast.success(t("switchTaskDialog.toast.switched", { name }));
      onSwitched(updated);
    } catch (switchError) {
      // A switch that changed the task but did not start answers with the
      // start's error: the task is on its new subscription, so the dialog's
      // work is done.
      const now = await getTask(task.id).catch(() => null);
      const targetAccount = selected.kind === "claude" ? claudeAccountId(selected.account) : "";
      const matchesTarget = Boolean(
        now &&
          now.agent_kind === selected.kind &&
          (selected.kind !== "claude" || claudeAccountId(now.agent_account) === targetAccount) &&
          (now.agent_model ?? "") === targetModel &&
          (now.agent_effort ?? "") === effort,
      );
      const changed = Boolean(
        now &&
          (now.updated_at !== task.updated_at ||
            now.status !== task.status ||
            now.run?.id !== task.run?.id ||
            Boolean(now.queue_hold) !== Boolean(task.queue_hold) ||
            Boolean(now.usage_limited) !== Boolean(task.usage_limited)),
      );
      if (now && matchesTarget && changed) {
        toast.error(
          t("switchTaskDialog.toast.notStarted", { name, error: errorMessage(switchError) }),
        );
        onSwitched(now);
        return;
      }
      setError(errorMessage(switchError));
    } finally {
      setBusy(false);
    }
  };

  const notice = selected && blockedNotice(subscriptionName(selected), planBlock(blocks, selected));
  const options = subscriptions.map((sub) => ({
    value: subscriptionKey(sub),
    label: markedLabel(optionLabel(sub), planBlock(blocks, sub)),
  }));

  return (
    <Dialog
      open={open}
      onClose={() => {
        if (!busy) onClose();
      }}
      title={t("switchTaskDialog.title")}
      description={t("switchTaskDialog.description")}
      width={560}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("switchTaskDialog.switching") : t("switchTaskDialog.confirm")}
            variant="primary"
            type="submit"
            form="switch-task-form"
            isDisabled={busy || !selected}
          />
        </>
      }
    >
      <form id="switch-task-form" onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={4}>
          {optionsApi.loading && !optionsApi.data ? (
            <p className="form-hint">{t("common.loading")}</p>
          ) : optionsApi.error && !optionsApi.data ? (
            <div className="form-error-banner" role="alert">
              <Icon name="warning" size={14} />
              <span className="error-sentence">{errorMessage(optionsApi.error)}</span>
              <Button
                label={t("common.tryAgain")}
                variant="ghost"
                size="sm"
                onClick={optionsApi.refresh}
              />
            </div>
          ) : subscriptions.length === 0 ? (
            <p className="confirm-note">{t("switchTaskDialog.empty")}</p>
          ) : (
            <>
              <Selector
                label={t("switchTaskDialog.subscription.label")}
                description={t("switchTaskDialog.subscription.description")}
                value={selected ? selectedKey : ""}
                onChange={chooseSubscription}
                isDisabled={busy}
                options={options}
                status={notice ? { type: "warning", message: notice } : undefined}
              />
              {selected ? (
                <div className="switch-task__usage" data-usage={selected.usage}>
                  <p className="form-hint">
                    {selected.current
                      ? t("switchTaskDialog.usage.current")
                      : usageText(selected)}
                  </p>
                </div>
              ) : null}
              <AgentModelFields
                paidBy={selected}
                agent={selectedAgent}
                account={
                  selected?.kind === "claude" ? claudeAccountId(selected.account) : undefined
                }
                projectId={task.project_id}
                runnerId={task.runner_id}
                value={{ model, effort }}
                onChange={(next) => {
                  modelTouchedRef.current = true;
                  setModel(next.model);
                  setEffort(next.effort);
                }}
                disabled={busy}
              />
              {selected?.keeps_session ? (
                <RadioList
                  label={t("switchTaskDialog.session.label")}
                  value={keep ? "keep" : "new"}
                  onChange={(next) => setKeep(next === "keep")}
                  isDisabled={busy}
                >
                  <RadioListItem
                    value="keep"
                    align="first-line"
                    label={t("switchTaskDialog.session.keep")}
                    description={
                      selected.current
                        ? t("switchTaskDialog.session.keep.current")
                        : t("switchTaskDialog.session.keep.shared", { account: selected.label })
                    }
                  />
                  <RadioListItem
                    value="new"
                    align="first-line"
                    label={t("switchTaskDialog.session.new")}
                    description={t("switchTaskDialog.session.new.description")}
                  />
                </RadioList>
              ) : null}
              <p className="confirm-note">
                {selected && !selected.keeps_session ? `${t("switchTaskDialog.note.newSession")} ` : ""}
                {t("switchTaskDialog.note")}
              </p>
            </>
          )}
          {error ? (
            <div className="form-error-banner" role="alert">
              <Icon name="warning" size={14} />
              {error}
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
