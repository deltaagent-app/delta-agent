import { useCallback, useId, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { VStack } from "@astryxdesign/core/VStack";
import { modelChoiceLabel } from "../../components/AgentModelFields";
import { claudeAccountName } from "../../components/ClaudeAccountField";
import { Dialog } from "../../components/Dialog";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { useApi } from "../../hooks/useApi";
import { useEventRefresh } from "../../hooks/useEventRefresh";
import { t } from "../../i18n";
import {
  errorCode, errorMessage, getChatChoices, updateThread,
  type AgentThread, type ChatAccount, type ChatChoice, type ChatChoices, type ChatOutcome, type ChatRoom,
  type ChatRun, type ThreadAgent,
} from "../../lib/api";
import {
  chatModelName, choiceModelName, choicePatch, choiceProblem, effortsOf, onAccount, otherAccounts, payerKey, payerOf, roomOn, sameChoice,
  type ChatPayer, type ChoiceProblem,
} from "../../lib/chatChoice";
import { formatResetTime } from "../../lib/format";

/* The agent CLI, account, model and effort a chat runs on: the picker by the
   composer, the default in an agent's dialog, and what a reply says it ran
   on. The server decides what a person may use and checks it again on every
   turn (internal/orchestrator/thread_choice.go). */

/** Accounts a notice offers before it leaves the rest to the picker. */
const OFFERED = 2;

export function choiceProblemText(problem: ChoiceProblem): string {
  switch (problem) {
    case "blocked_by_preferences":
      return t("chatModel.problem.blocked");
    case "subscription_blocked":
      return t("chatModel.problem.accountBlocked");
    case "model_blocked":
      return t("chatModel.problem.modelBlocked");
    case "claude_account_removed":
      return t("chatModel.problem.accountRemoved");
    case "claude_account_not_allowed":
      return t("chatModel.problem.accountNotAllowed");
    case "claude_account_per_turn":
      return t("chatModel.problem.accountPerTurn");
    case "codex_not_chosen":
      return t("chatModel.problem.codexNotChosen");
    case "codex_not_allowed":
      return t("chatModel.problem.codexNotAllowed");
    case "codex_unavailable":
      return t("chatModel.problem.codexUnavailable");
    case "model_unpriced":
      return t("chatModel.problem.modelUnpriced");
    default:
      return t("chatModel.problem.modelGone");
  }
}

/** What an error says: a refused choice in the panel's words, else the server's. */
export function choiceErrorText(error: unknown): string {
  const problem = choiceProblem(errorCode(error));
  return problem ? choiceProblemText(problem) : errorMessage(error);
}

/** Codex by its plan and its name: the plan alone does not say what answers. */
function payerName(payer: ChatPayer, label: string): string {
  return payer.kind === "codex" ? t("chatModel.account.codex", { plan: label }) : claudeAccountName({ id: payer.account, label });
}

function accountName(run: Pick<ChatRun, "kind" | "account" | "account_label">): string {
  return payerName(run, run.account_label);
}

/** For a sentence that says "the Claude account" of one and only the name of the other. */
function cliOf(payer: Pick<ChatPayer, "kind">): "codex" | "claude" {
  return payer.kind === "codex" ? "codex" : "claude";
}

/** The model when none is chosen: the CLI picks it. */
function defaultModelName(payer: Pick<ChatPayer, "kind">): string {
  return t("chatModel.model.default", { cli: cliOf(payer) });
}

/** "Opus 5.6 · high on the Claude account Work". */
function runText(run: ChatRun): string {
  const model = [run.model ? chatModelName(run.model) : defaultModelName(run), run.effort].filter(Boolean).join(" · ");
  return t("chatModel.run", { model, account: accountName(run), cli: cliOf(run) });
}

function outcomeText(outcome: ChatOutcome | undefined): string {
  if (outcome?.run) return t("chatModel.now", { run: runText(outcome.run) });
  const problem = choiceProblem(outcome?.problem?.code);
  return problem ? choiceProblemText(problem) : outcome?.problem?.message ?? "";
}

/** What wrote a reply. The account is named only when it is not the default one. */
export function RunNote({ run }: { run?: ChatRun }): ReactNode {
  if (!run?.model) return null;
  const parts = [chatModelName(run.model), run.effort, run.account === "default" ? "" : accountName(run)];
  return (
    <span className="agent-msg__run" title={t("chatModel.run", { model: run.model, account: accountName(run), cli: cliOf(run) })}>
      {parts.filter(Boolean).join(" · ")}
    </span>
  );
}

/** A full plan or a missing sign-in, naming the account it is about. */
export function accountFailureText(code: "usage_exhausted" | "credentials_unavailable", run: ChatRun): string {
  const [account, cli] = [accountName(run), cliOf(run)];
  if (code === "credentials_unavailable") return cli === "codex" ? t("chatModel.failure.codexSignedOut") : t("chatModel.failure.signedOut", { account });
  return run.resets_at
    ? t("chatModel.failure.full", { account, cli, time: formatResetTime(run.resets_at) })
    : t("chatModel.failure.fullUnknown", { account, cli });
}

/** "full until 14:00", or "" with room. */
function roomText({ full, resets_at }: ChatRoom): string {
  if (!full) return "";
  return resets_at ? t("chatModel.account.full", { time: formatResetTime(resets_at) }) : t("chatModel.account.fullUnknown");
}

/** An account, with what is wrong with it for the choice. */
function accountOption(account: ChatAccount, choice: ChatChoice | undefined): string {
  const name = payerName(account, account.label);
  if (account.unavailable) return [name, t("chatModel.account.unavailable")].join(" · ");
  return [
    name,
    account.per_turn ? t("chatModel.account.perTurn") : "",
    account.budget_reached ? t("chatModel.account.budget") : "",
    account.signed_in ? "" : t("chatModel.account.signedOut"),
    roomText(roomOn(account, choice)),
  ].filter(Boolean).join(" · ");
}

/** What to know before a chat runs the choice on the account. */
function accountWarning(account: ChatAccount, choice: ChatChoice | undefined): string | undefined {
  if (account.unavailable) return t("chatModel.warning.unavailable");
  if (!account.signed_in) return account.kind === "codex" ? t("chatModel.warning.codexSignedOut") : t("chatModel.warning.signedOut");
  if (account.budget_reached) return t("chatModel.warning.budget");
  if (account.per_turn) return t("chatModel.warning.perTurn");
  const { full, resets_at } = roomOn(account, choice);
  if (!full) return undefined;
  return resets_at ? t("chatModel.warning.full", { time: formatResetTime(resets_at) }) : t("chatModel.warning.fullUnknown");
}

/** Account, model and effort. An empty value follows `inherit`; picking a model or effort then settles the account too. */
function ChatModelFields({ choices, value, inherit, onChange, disabled }: {
  choices: ChatChoices;
  value: ChatChoice | undefined;
  /** What an empty value means, by name, and what that comes to now. */
  inherit: { label: string; outcome?: ChatOutcome };
  onChange: (next: ChatChoice | undefined) => void;
  disabled?: boolean;
}): ReactNode {
  const { accounts } = choices;
  const chosen = payerOf(accounts, value);
  const account = value ? chosen : payerOf(accounts, inherit.outcome?.run) ?? accounts[0];
  const model = value?.model ?? "";
  const families = account?.families ?? [];
  const versions = account?.models ?? [];
  const efforts = account ? effortsOf(account, value ? model : undefined) : choices.efforts;
  const unlisted = model && ![...families.map((family) => family.choice), ...versions.map((version) => version.id)].includes(model);
  const warning = chosen && accountWarning(chosen, value);
  // With every model full the account already says so.
  const someRoom = versions.some((version) => !version.full);
  const withRoom = (label: string, room: ChatRoom) => [label, someRoom ? roomText(room) : ""].filter(Boolean).join(" · ");
  const set = (next: { model?: string; effort?: string }) => {
    const base: ChatChoice | undefined = value ?? (account && { kind: account.kind, account: account.account });
    if (!base) return;
    const { model: nextModel, effort: level } = { model: base.model, effort: base.effort, ...next };
    // Another model can lack the level.
    const effort = level && account && !effortsOf(account, nextModel).includes(level) ? "" : level;
    onChange({ kind: base.kind, account: base.account, ...(nextModel ? { model: nextModel } : {}), ...(effort ? { effort } : {}) });
  };
  const inheritLost = !value && inherit.outcome?.problem;
  return (
    <VStack gap={5}>
      <Selector
        label={t("chatModel.account.label")}
        description={value?.kind === "codex" ? t("chatModel.account.codexHint") : value || inheritLost ? undefined : outcomeText(inherit.outcome)}
        value={value ? payerKey(value) : ""}
        onChange={(next) => {
          const picked = accounts.find((entry) => payerKey(entry) === next);
          if (picked) onChange(onAccount(picked, value));
          else if (!next) onChange(undefined);
        }}
        isDisabled={disabled}
        status={
          value && !chosen
            ? { type: "error", message: t("chatModel.account.goneHint") }
            : inheritLost
              ? { type: "error", message: outcomeText(inherit.outcome) }
              : warning
                ? { type: "warning", message: warning }
                : !value && inherit.outcome?.per_turn
                  ? { type: "warning", message: t("chatModel.warning.perTurn") }
                  : undefined
        }
        options={[
          { value: "", label: inherit.label },
          ...(value && !chosen ? [{ value: payerKey(value), label: value.kind === "codex" ? "Codex" : t("chatModel.account.gone") }] : []),
          ...accounts.map((entry) => ({ value: payerKey(entry), label: accountOption(entry, value), disabled: Boolean(entry.unavailable) })),
        ]}
      />
      <Selector
        label={t("agentModelFields.model.label")}
        description={t("chatModel.model.hint")}
        value={model}
        onChange={(next) => set({ model: next })}
        isDisabled={disabled || !account}
        status={unlisted ? { type: "error", message: t("chatModel.model.goneHint") } : undefined}
        options={[
          { value: "", label: value ? defaultModelName(value) : inherit.label },
          ...(unlisted ? [{ value: model, label: modelChoiceLabel(model) }] : []),
          ...(families.length ? [{
            type: "section" as const,
            title: t("agentModelFields.section.newest"),
            options: families.map((family) => ({
              value: family.choice,
              label: withRoom(t("agentModelFields.family.option", { family: family.label, version: family.version, provider: "none" }), family),
            })),
          }] : []),
          ...(versions.length ? [{
            type: "section" as const,
            title: t("agentModelFields.section.pinned"),
            options: versions.map((version) => ({ value: version.id, label: withRoom(version.label || chatModelName(version.id), version) })),
          }] : []),
        ]}
      />
      <Selector
        label={t("agentModelFields.effort.label")}
        description={t("chatModel.effort.hint")}
        value={value?.effort ?? ""}
        onChange={(next) => set({ effort: next })}
        isDisabled={disabled || !account}
        options={[
          { value: "", label: value ? t("chatModel.effort.default") : inherit.label },
          ...efforts.map((level) => ({ value: level, label: level })),
        ]}
      />
    </VStack>
  );
}

/** What a notice about the chat's account or model lets the person do. */
export interface ChatModelControl {
  /** The accounts a turn could run on instead of this one, the first few. */
  others: (not: ChatPayer | undefined) => ChatAccount[];
  /** Moves the chat to the account, the model along where it offers it; false when that was refused. */
  use: (account: ChatAccount) => Promise<boolean>;
  /** Opens the picker. */
  open: () => void;
}

/** Buttons for other accounts to pick, and the picker for the rest. */
export function OtherAccounts({ control, not, again, onUsed }: {
  control: ChatModelControl;
  /** The one that cannot run now. */
  not?: ChatPayer;
  /** The buttons also send the message again. */
  again?: boolean;
  onUsed?: () => void;
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const pick = async (entry: ChatAccount) => {
    setBusy(true);
    const used = await control.use(entry);
    setBusy(false);
    if (used) onUsed?.();
  };
  return (
    <>
      {control.others(not).map((entry) => {
        const account = payerName(entry, entry.label);
        const cost = entry.per_turn ? "per_turn" : "plan";
        return (
          <Button
            key={payerKey(entry)}
            label={again ? t("chatModel.offer.again", { account, cost }) : t("chatModel.offer.use", { account, cost })}
            size="sm"
            variant="secondary"
            isDisabled={busy}
            onClick={() => void pick(entry)}
          />
        );
      })}
      <Button label={t("chatModel.offer.choose")} size="sm" variant="ghost" aria-haspopup="dialog" isDisabled={busy} onClick={control.open} />
    </>
  );
}

/** What the composer shows for the chat's model, and how a send waits for it. */
export interface ChatModelSlots {
  button: ReactNode;
  dialog: ReactNode;
  /** Why the next message would be refused, for above the composer. */
  notice?: ReactNode;
  /** Resolves once a choice still on the wire is saved, false when it was not. */
  settled: () => Promise<boolean>;
  control: ChatModelControl;
}

/** The picker by the composer. A new chat keeps the choice until its thread exists. */
export function useChatModel({
  threadId, agentId, agentName, fallback, choice: current, onPending, onSaved, settledTurns, enabled, disabled,
}: {
  threadId?: string;
  /** The agent it is with, "" for the built-in one; undefined until known. */
  agentId: string | undefined;
  agentName: string;
  /** The agent's own default. */
  fallback?: ChatChoice;
  /** The chat's own choice. */
  choice?: ChatChoice;
  onPending: (next: ChatChoice | undefined) => void;
  onSaved: (thread: AgentThread) => void;
  /** Goes up as turns end: a turn can fill the plan. */
  settledTurns: number;
  enabled: boolean;
  disabled?: boolean;
}): ChatModelSlots {
  const [open, setOpen] = useState(false);
  const [busy, setBusy] = useState(false);
  // The same object while a reply streams, so the turns above do not render again.
  const held = useRef(current);
  if (!sameChoice(held.current, current)) held.current = current;
  const choice = held.current;
  // What is offered follows the person's blocks and the agent's default.
  const changed = useEventRefresh((event) => event.type === "settings.updated" || (event.type === "thread.updated" && !event.thread_id));
  const read = useApi(
    (signal) => getChatChoices(agentId ?? "", threadId, signal),
    [agentId, threadId, changed, settledTurns, choice?.kind, choice?.account, choice?.model, choice?.effort],
    { enabled: enabled && agentId !== undefined, scope: `${agentId ?? ""}:${threadId ?? ""}` },
  );
  const choices = read.data;
  const { refresh } = read;
  const saving = useRef<Promise<boolean>>(Promise.resolve(true));
  const settled = useCallback(() => saving.current, []);

  /** Saves a choice; the words of the refusal when it cannot be used. */
  const save = useCallback(async (next: ChatChoice | undefined): Promise<string> => {
    if (sameChoice(next, choice)) return "";
    if (!threadId) {
      onPending(next);
      return "";
    }
    setBusy(true);
    let refused = "";
    saving.current = updateThread(threadId, { choice: choicePatch(next) }).then(
      (thread) => {
        // Absent when it was cleared: a merge must not keep the old one.
        onSaved({ ...thread, choice: thread.choice });
        return true;
      },
      (error) => {
        refused = choiceErrorText(error);
        return false;
      },
    );
    await saving.current;
    saving.current = Promise.resolve(true);
    setBusy(false);
    return refused;
  }, [threadId, choice, onPending, onSaved]);

  const [refusal, setRefusal] = useState("");
  const control = useMemo<ChatModelControl>(() => ({
    others: (not) => otherAccounts(choices, not, choice ?? fallback).slice(0, OFFERED),
    use: async (account) => {
      const refused = await save(onAccount(account, choice ?? fallback));
      setRefusal(refused);
      return !refused;
    },
    open: () => {
      setRefusal("");
      refresh();
      setOpen(true);
    },
  }), [choices, save, choice, fallback, refresh]);

  const outcome = threadId ? choices?.thread : choice ? undefined : choices?.default;
  const run = outcome?.run;
  const model = choice ? choiceModelName(choice, choices?.accounts ?? []) : run?.model ? chatModelName(run.model) : "";
  const problem = outcome?.problem;
  const account = payerOf(choices?.accounts ?? [], choice);
  const on = account ? payerName(account, account.label) : run ? accountName(run) : "";
  const cli = cliOf(choice ?? run ?? { kind: "claude" });
  // The account pays, so one that is not the default shows beside the model.
  const named = (choice?.account ?? run?.account ?? "default") !== "default" ? on : "";
  const what = [model || t("chatModel.button.default"), choice ? choice.effort : run?.effort].filter(Boolean).join(" · ");
  const label = problem ? t("chatModel.offer.choose") : [what, named].filter(Boolean).join(" · ");

  const button = choices ? (
    <Button
      className="agent-model__button"
      label={label}
      aria-label={problem || !on ? t("chatModel.change", { run: label }) : t("chatModel.changeOn", { run: what, account: on, cli })}
      tooltip={problem || !on ? t("chatModel.title") : t("chatModel.on", { account: on, cli })}
      aria-haspopup="dialog"
      size="sm"
      variant="ghost"
      icon={<Icon name="sparkles" size={13} />}
      isDisabled={disabled || busy}
      onClick={control.open}
    />
  ) : null;

  const dialog = open && choices ? (
    <ChatModelDialog
      choices={choices}
      choice={choice}
      agentName={agentName}
      onSave={save}
      onClose={() => setOpen(false)}
    />
  ) : null;

  const known = choiceProblem(problem?.code);
  const notice = problem || refusal ? (
    <div key="model" className="agent-notice" data-tone="paused" role="status">
      <span className="lamp" data-status="needs_input" data-lit="true" aria-hidden="true" />
      <p className="agent-notice__text">{refusal || (known ? choiceProblemText(known) : problem?.message)}</p>
      <span className="agent-notice__actions">
        <OtherAccounts control={control} not={choice} />
      </span>
    </div>
  ) : undefined;
  return { button, dialog, notice, settled, control };
}

function ChatModelDialog({ choices, choice, agentName, onSave, onClose }: {
  choices: ChatChoices;
  choice?: ChatChoice;
  agentName: string;
  /** Answers with the words of a refusal, "" once it is saved. */
  onSave: (next: ChatChoice | undefined) => Promise<string>;
  onClose: () => void;
}): ReactNode {
  const formId = useId();
  const [value, setValue] = useState(choice);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState("");
  const submit = async (event: FormEvent) => {
    event.preventDefault();
    if (busy) return;
    setBusy(true);
    const refused = await onSave(value);
    setBusy(false);
    if (refused) setError(refused);
    else onClose();
  };
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("chatModel.title")}
      description={t("chatModel.description")}
      width={480}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button label={busy ? t("common.saving") : t("common.save")} variant="primary" type="submit" form={formId} isDisabled={busy} />
        </>
      }
    >
      <form id={formId} onSubmit={(event) => void submit(event)} noValidate>
        <VStack gap={5}>
          {choices.accounts.length ? null : <Banner status="warning" title={t("chatModel.none")} />}
          <ChatModelFields
            choices={choices}
            value={value}
            inherit={{ label: t("chatModel.inherit", { agent: agentName }), outcome: choices.default }}
            onChange={(next) => {
              setValue(next);
              setError("");
            }}
            disabled={busy}
          />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/** In an agent's dialog: what its chats start on. */
export function AgentModelDefault({ agentId, shared, value, onChange, disabled }: {
  /** "" for the built-in Agent, and for one that does not exist yet. */
  agentId: string;
  /** Others use it too, each within what they may use. */
  shared?: boolean;
  value: ChatChoice | undefined;
  onChange: (next: ChatChoice | undefined) => void;
  disabled?: boolean;
}): ReactNode {
  const titleId = useId();
  const read = useApi((signal) => getChatChoices(agentId, undefined, signal), [agentId], { scope: agentId });
  return (
    <section className="agent-agents__links" aria-labelledby={titleId}>
      <h3 className="agent-agents__label" id={titleId}>{t("chatModel.default.title")}</h3>
      <p className="agent-agents__hint">
        {t("chatModel.default.hint")}
        {shared ? ` ${t("chatModel.default.shared")}` : ""}
      </p>
      {read.data ? (
        <ChatModelFields
          choices={read.data}
          value={value}
          inherit={{ label: t("chatModel.automatic"), outcome: read.data.automatic }}
          onChange={onChange}
          disabled={disabled}
        />
      ) : read.error ? <p role="alert"><ErrorText error={read.error} /></p> : <p role="status">{t("common.loading")}</p>}
    </section>
  );
}

/** Someone else's agent: what its chats start on for this person, who can pick another in each chat. */
export function SharedModelDefault({ agent }: { agent: ThreadAgent }): ReactNode {
  const read = useApi((signal) => getChatChoices(agent.id, undefined, signal), [agent.id, agent.updated_at], { scope: agent.id });
  if (!read.data) return null;
  const { run } = read.data.default;
  return (
    <div className="agent-agents__links">
      <h3 className="agent-agents__label">{t("chatModel.default.title")}</h3>
      <p>{run ? runText(run) : outcomeText(read.data.default)}</p>
      <p className="agent-agents__hint">{t("chatModel.default.yours")}</p>
    </div>
  );
}
