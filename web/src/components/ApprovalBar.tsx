import { PlainButton } from "../lib/astryx";
import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import type {
  AgentCompat,
  AgentDialog,
  AgentDialogOption,
  DialogAnswer,
  DialogRequest,
  DialogRule,
} from "../lib/api";
import { t, tRich, type MessageKey } from "../i18n";
import { AllowRuleDialog } from "./AllowRuleDialog";
import { Icon } from "./Icon";
import { formatList } from "../lib/format";
import { KeyHint } from "./KeyHint";
import { Button } from "@astryxdesign/core/Button";
import { TextInput } from "../lib/astryx";

/** What an answer carries besides the dialog id. */
export type DialogChoice =
  | { option: number; text?: string }
  | { selected: number[]; text?: string }
  | { cancel: true };

/** Builds the API body for a choice on dialog. */
export function dialogAnswer(dialog: AgentDialog, choice: DialogChoice): DialogAnswer {
  return { dialog_id: dialog.id, ...choice } as DialogAnswer;
}

/** A short description of a choice, for toasts. */
export function describeChoice(dialog: AgentDialog, choice: DialogChoice): string {
  if ("cancel" in choice) return t("approvalBar.describe.dismissed");
  if ("selected" in choice) {
    const labels = choice.selected.map((index) => {
      const option = dialog.options[index];
      return option?.input && choice.text ? `“${choice.text}”` : (option?.label ?? "");
    });
    return labels.length
      ? t("approvalBar.describe.submitted", { choices: formatList(labels) })
      : t("approvalBar.describe.submittedNone");
  }
  const option = dialog.options[choice.option];
  if (!option) return t("approvalBar.describe.answered");
  return (option.input || option.note) && choice.text
    ? t("approvalBar.describe.answeredText", { text: choice.text })
    : t("approvalBar.describe.chose", { option: option.label });
}

function isEditable(target: EventTarget | null): boolean {
  if (!(target instanceof HTMLElement)) return false;
  const tag = target.tagName;
  return (
    tag === "INPUT" ||
    tag === "TEXTAREA" ||
    tag === "SELECT" ||
    target.isContentEditable ||
    Boolean(target.closest('[contenteditable="true"]'))
  );
}

function initialSelection(dialog: AgentDialog): number[] {
  return dialog.options.filter((option) => option.checked).map((option) => option.index);
}

/**
 * The options an agent offered, as rows to click. A single-choice row answers
 * immediately; an input row opens a text field first, and so does a row that
 * takes a note, which can be sent empty. In a multi-select
 * dialog the checkbox rows toggle locally and Submit sends the selection.
 */
export function DialogChoices({
  dialog,
  busy,
  onAnswer,
  shortcuts = false,
  compact = false,
}: {
  dialog: AgentDialog;
  /** True while an answer is in flight. */
  busy: boolean;
  onAnswer: (choice: DialogChoice) => Promise<void> | void;
  /** Number keys pick options while focus is not in a field. */
  shortcuts?: boolean;
  compact?: boolean;
}): ReactNode {
  const [selected, setSelected] = useState<number[]>(() => initialSelection(dialog));
  const [inputOpen, setInputOpen] = useState<number | null>(null);
  const [text, setText] = useState("");
  const [sending, setSending] = useState<string | null>(null);
  const inputRef = useRef<HTMLInputElement | null>(null);

  // A new dialog (the next question) starts from what the agent shows.
  useEffect(() => {
    setSelected(initialSelection(dialog));
    setInputOpen(null);
    setText("");
  }, [dialog.id]); // eslint-disable-line react-hooks/exhaustive-deps

  useEffect(() => {
    if (inputOpen !== null) inputRef.current?.focus();
  }, [inputOpen]);

  const disabled = busy || sending !== null;
  const checkboxes = dialog.options.filter((option) => option.checked !== undefined);
  const others = dialog.options.filter(
    (option) => option.checked === undefined && !(dialog.multi && option.submit),
  );
  const selectedInput = dialog.options.find(
    (option) => option.input && selected.includes(option.index),
  );
  const openOtherInput = dialog.multi
    ? others.find((option) => option.input && option.index === inputOpen)
    : undefined;

  const send = async (key: string, choice: DialogChoice) => {
    if (disabled) return;
    setSending(key);
    try {
      await onAnswer(choice);
    } finally {
      setSending(null);
    }
  };

  const pick = (option: AgentDialogOption) => {
    if (disabled) return;
    if (dialog.multi && option.checked !== undefined) {
      setSelected((current) =>
        current.includes(option.index)
          ? current.filter((index) => index !== option.index)
          : [...current, option.index],
      );
      if (option.input) setInputOpen(option.index);
      return;
    }
    if (option.input || option.note) {
      setInputOpen((current) => (current === option.index ? null : option.index));
      return;
    }
    void send(`option:${option.index}`, { option: option.index });
  };

  const submitMulti = () => {
    if (selectedInput && !text.trim()) {
      setInputOpen(selectedInput.index);
      inputRef.current?.focus();
      return;
    }
    const value = text.trim();
    const otherWithText = openOtherInput && value ? openOtherInput : undefined;
    const nextSelected = otherWithText
      ? [...new Set([...selected, otherWithText.index])].sort((a, b) => a - b)
      : [...selected].sort((a, b) => a - b);
    void send("submit", {
      selected: nextSelected,
      ...(selectedInput || otherWithText ? { text: value } : {}),
    });
  };

  const submitInput = (option: AgentDialogOption) => {
    const value = text.trim();
    if (!value) {
      if (option.note) void send(`option:${option.index}`, { option: option.index });
      return;
    }
    if (dialog.multi && option.checked === undefined) {
      const nextSelected = [...new Set([...selected, option.index])].sort((a, b) => a - b);
      void send(`option:${option.index}`, { selected: nextSelected, text: value });
      return;
    }
    if (dialog.multi) {
      submitMulti();
      return;
    }
    void send(`option:${option.index}`, { option: option.index, text: value });
  };

  // Refs keep the document listener stable across renders.
  const pickRef = useRef(pick);
  pickRef.current = pick;
  const optionsRef = useRef(dialog.options);
  optionsRef.current = dialog.options;
  const blockedRef = useRef(disabled);
  blockedRef.current = disabled;

  useEffect(() => {
    if (!shortcuts) return;
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.defaultPrevented || event.metaKey || event.ctrlKey || event.altKey) return;
      if (!/^[1-9]$/.test(event.key)) return;
      if (isEditable(event.target)) return;
      if (document.querySelector('[role="dialog"][aria-modal="true"]')) return;
      if (blockedRef.current) return;
      const option = optionsRef.current.find((item) => item.number === Number(event.key));
      if (!option) return;
      event.preventDefault();
      pickRef.current(option);
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [shortcuts]);

  const renderRow = (option: AgentDialogOption) => {
    const isCheckbox = dialog.multi && option.checked !== undefined;
    const isChecked = isCheckbox && selected.includes(option.index);
    const isSending = sending === `option:${option.index}`;
    const takesText = Boolean(option.input || option.note);
    const sendLabel = option.note && !text.trim() ? t("approvalBar.note.sendWithout") : t("common.send");
    const open = inputOpen === option.index && (!isCheckbox || isChecked);
    return (
      <li key={option.index} className="dialog-option" data-open={open || undefined}>
        <PlainButton
          className="dialog-option__button"
          role={isCheckbox ? "checkbox" : undefined}
          aria-checked={isCheckbox ? isChecked : undefined}
          aria-expanded={takesText && !isCheckbox ? open : undefined}
          aria-busy={isSending || undefined}
          aria-keyshortcuts={shortcuts && option.number ? String(option.number) : undefined}
          data-cursor={dialog.cursor === option.index || undefined}
          isDisabled={disabled}
          onClick={() => pick(option)}
        >
          <span className="dialog-option__mark" aria-hidden="true">
            {isCheckbox ? (
              <span className="dialog-option__box" data-checked={isChecked || undefined}>
                {isChecked ? <Icon name="check" size={12} /> : null}
              </span>
            ) : option.number ? (
              option.number
            ) : (
              <Icon name="chevron-right" size={12} />
            )}
          </span>
          <span className="dialog-option__body">
            <span className="dialog-option__label">{option.label}</span>
            {option.detail && !compact ? (
              <span className="dialog-option__detail">{option.detail}</span>
            ) : null}
          </span>
          {isSending ? (
            <span className="dialog-option__status">{t("common.sending")}</span>
          ) : takesText && !isCheckbox ? (
            <Icon name="edit" size={13} />
          ) : null}
        </PlainButton>
        {open ? (
          <form
            className="dialog-option__input"
            onSubmit={(event) => {
              event.preventDefault();
              submitInput(option);
            }}
          >
            <TextInput
              ref={inputRef}
              id={`dialog-input-${dialog.id}-${option.index}`}
              label={option.label}
              isLabelHidden
              size="sm"
              containerClassName="dialog-option__field"
              value={text}
              onChange={(value) => setText(value)}
              placeholder={
                dialog.multi
                  ? t("approvalBar.input.placeholderMulti")
                  : option.note
                    ? t("approvalBar.note.placeholder")
                    : t("approvalBar.input.placeholder")
              }
              autoComplete="off"
              isDisabled={disabled}
              onKeyDown={(event) => {
                if (event.key === "Escape") {
                  event.stopPropagation();
                  setInputOpen(null);
                }
              }}
            />
            {dialog.multi && isCheckbox ? null : (
              <Button
                label={isSending ? t("common.sending") : sendLabel}
                variant="primary"
                size="sm"
                type="submit"
                icon={<Icon name="send" size={13} />}
                isDisabled={disabled || (!option.note && !text.trim())}
                aria-busy={isSending || undefined}
              />
            )}
          </form>
        ) : null}
      </li>
    );
  };

  return (
    <div className="dialog-choices" data-compact={compact || undefined}>
      {dialog.multi ? (
        <>
          <ul className="dialog-options" aria-label={t("approvalBar.options.multi")}>
            {checkboxes.map(renderRow)}
          </ul>
          <div className="dialog-choices__submit">
            <Button
              label={
                sending === "submit"
                  ? t("approvalBar.submit.sending")
                  : selected.length
                    ? t("approvalBar.submit.some", { count: selected.length })
                    : t("approvalBar.submit.none")
              }
              variant="primary"
              size="sm"
              icon={<Icon name="check" size={13} />}
              isDisabled={disabled}
              aria-busy={sending === "submit" || undefined}
              onClick={submitMulti}
            />
          </div>
          {others.length ? (
            <ul className="dialog-options dialog-options--secondary" aria-label={t("approvalBar.options.other")}>
              {others.map(renderRow)}
            </ul>
          ) : null}
        </>
      ) : (
        <ul className="dialog-options" aria-label={t("approvalBar.options")}>
          {dialog.options.map(renderRow)}
        </ul>
      )}
    </div>
  );
}

/** The raw keys offered; the labels are key names and stay as they are. */
function rawKeys(): { label: string; value: string; hint: string }[] {
  return [
    { label: "Esc", value: "esc", hint: t("approvalBar.key.esc") },
    { label: "Ctrl+C", value: "ctrl+c", hint: t("approvalBar.key.ctrlC") },
    { label: "Enter", value: "enter", hint: t("approvalBar.key.enter") },
    { label: "↑", value: "up", hint: t("approvalBar.key.up") },
    { label: "↓", value: "down", hint: t("approvalBar.key.down") },
    { label: "Tab", value: "tab", hint: t("approvalBar.key.tab") },
    { label: "←", value: "left", hint: t("approvalBar.key.left") },
    { label: "→", value: "right", hint: t("approvalBar.key.right") },
    { label: "Space", value: "space", hint: t("approvalBar.key.space") },
  ];
}

/** Raw keys, kept as a quiet fallback for a dialog the parser did not read. */
function RawKeys({
  disabled,
  onSendKeys,
}: {
  disabled: boolean;
  onSendKeys: (keys: string[]) => Promise<void>;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const popoverId = useId();
  const popoverRef = useRef<HTMLDivElement | null>(null);
  const buttonRef = useRef<HTMLButtonElement | null>(null);

  useEffect(() => {
    if (!open) return;
    popoverRef.current?.querySelector("button")?.focus();
    const onPointerDown = (event: PointerEvent) => {
      const target = event.target;
      if (!(target instanceof Node)) return;
      if (popoverRef.current?.contains(target)) return;
      if (buttonRef.current?.contains(target)) return;
      setOpen(false);
    };
    const onKeyDown = (event: KeyboardEvent) => {
      if (event.key === "Escape") {
        event.preventDefault();
        setOpen(false);
        buttonRef.current?.focus();
      }
    };
    document.addEventListener("pointerdown", onPointerDown);
    document.addEventListener("keydown", onKeyDown);
    return () => {
      document.removeEventListener("pointerdown", onPointerDown);
      document.removeEventListener("keydown", onKeyDown);
    };
  }, [open]);

  return (
    <div className="raw-keys">
      <Button
        label={t("approvalBar.rawKeys.button")}
        variant="ghost"
        size="sm"
        icon={<Icon name="terminal" size={13} />}
        endContent={<Icon name="chevron-down" size={12} />}
        ref={buttonRef}
        aria-expanded={open}
        aria-controls={popoverId}
        onClick={() => setOpen((current) => !current)}
      />
      {open ? (
        <div
          id={popoverId}
          className="raw-keys__popover"
          role="group"
          aria-label={t("approvalBar.rawKeys.label")}
          ref={popoverRef}
        >
          <RawKeysPanel disabled={disabled} onSendKeys={onSendKeys} />
        </div>
      ) : null}
    </div>
  );
}

/**
 * The keys to send straight to the pane: the common ones as buttons and a
 * field for any other. The Keys menu shows it; a dialog Platform could not
 * read shows it in the bar itself.
 */
function RawKeysPanel({
  disabled,
  onSendKeys,
}: {
  disabled: boolean;
  onSendKeys: (keys: string[]) => Promise<void>;
}): ReactNode {
  const id = useId();
  const [keyValue, setKeyValue] = useState("");
  const [sendingKey, setSendingKey] = useState(false);

  const busy = disabled || sendingKey;
  const sendFreeKey = async () => {
    const value = keyValue.trim();
    if (!value || busy) return;
    setSendingKey(true);
    try {
      await onSendKeys([value]);
      setKeyValue("");
    } finally {
      setSendingKey(false);
    }
  };

  return (
    <>
      <p className="raw-keys__title">{t("approvalBar.rawKeys.title")}</p>
      <div className="raw-keys__grid">
        {rawKeys().map((key) => (
          <PlainButton
            key={key.value}
            className="raw-key"
            onClick={() => void onSendKeys([key.value])}
            isDisabled={busy}
            tooltip={key.hint}
            aria-label={t("approvalBar.rawKeys.sendKey", { key: key.label, hint: key.hint })}
          >
            <span className="raw-key__label">{key.label}</span>
            <span className="raw-key__hint">{key.hint}</span>
          </PlainButton>
        ))}
      </div>
      <form
        className="raw-keys__free"
        onSubmit={(event) => {
          event.preventDefault();
          void sendFreeKey();
        }}
      >
        <TextInput
          id={`${id}-key`}
          label={t("approvalBar.rawKeys.input.label")}
          isLabelHidden
          size="sm"
          containerClassName="raw-keys__field"
          controlClassName="input--mono"
          value={keyValue}
          onChange={(value) => setKeyValue(value)}
          placeholder={t("approvalBar.rawKeys.input.placeholder")}
          aria-describedby={`${id}-hint`}
          hasSpellCheck={false}
          autoComplete="off"
          autoCapitalize="none"
          isDisabled={busy}
        />
        <Button
          label={sendingKey ? t("common.sending") : t("approvalBar.rawKeys.send")}
          size="sm"
          type="submit"
          isDisabled={busy || !keyValue.trim()}
        />
      </form>
      <p className="raw-keys__note" id={`${id}-hint`}>
        {t("approvalBar.rawKeys.note")}
      </p>
    </>
  );
}

/**
 * Why Platform may not read this dialog: the run's CLI is a version it was
 * not tested with. Nothing for a tested or unknown version.
 */
function unreadVersionNote(
  agent: string,
  version: string | undefined,
  compat: AgentCompat | undefined,
): ReactNode {
  if (!version || (compat !== "new" && compat !== "old")) return null;
  return (
    <>
      {" "}
      {compat === "new"
        ? t("approvalBar.unread.newer", { agent, version })
        : t("approvalBar.unread.older", { agent, version })}
    </>
  );
}

/** What a rule made from each kind of request allows, for its button's tooltip. */
function ruleTooltip(kind: string): string {
  const keys: Record<string, MessageKey> = {
    command: "approvalBar.rule.command",
    edit: "approvalBar.rule.edit",
    fetch: "approvalBar.rule.fetch",
    tool: "approvalBar.rule.tool",
  };
  return t(keys[kind] ?? "approvalBar.rule.other");
}

/** Where a rule made from the waiting dialog belongs and applies. */
export interface ApprovalRuleScope {
  projectId: string;
  /** The task's working folder, which an edit rule's glob is relative to. */
  workdir: string;
  taskTitle?: string;
  onSaved?: (rule: DialogRule) => void;
}

/**
 * The agent held at its dialog: what it asks, the options it offers as rows
 * to click, and a quiet raw-key fallback. Without a recognised dialog it shows
 * the captured screen text with the keys beside it, says when the agent's
 * version is one Platform was not tested with, and offers the screen as a
 * file for a bug report. A command or edit approval Platform read can become an
 * auto-answer rule of the task's project from here ("Always allow in this
 * project…").
 */
export function ApprovalBar({
  dialog,
  fallbackText,
  agentName = t("approvalBar.agentName"),
  busy,
  onAnswer,
  onSendKeys,
  onOpenTerminal,
  ruleScope,
  agentVersion,
  agentCompat,
  onCapture,
  shortcuts = true,
}: {
  dialog: AgentDialog | undefined;
  /** Plain dialog text, shown when no options were recognised. */
  fallbackText: string;
  agentName?: string;
  busy: boolean;
  onAnswer: (choice: DialogChoice) => Promise<void>;
  /** Sends raw keys. Without it none are offered: they name no dialog, so they can reach another one than the person saw. */
  onSendKeys?: (keys: string[]) => Promise<void>;
  onOpenTerminal?: () => void;
  /** Offers a rule made from the dialog's request; absent for an unfiled task. */
  ruleScope?: ApprovalRuleScope;
  /** The run's agent CLI version, which an unread dialog names when it is untested. */
  agentVersion?: string;
  agentCompat?: AgentCompat;
  /** Saves the screen for a bug report; offered while the dialog is unread. */
  onCapture?: () => Promise<void>;
  /** Number keys pick options; off where a page can hold more than one bar. */
  shortcuts?: boolean;
}): ReactNode {
  const titleId = useId();
  const [cancelling, setCancelling] = useState(false);
  const [capturing, setCapturing] = useState(false);
  const unread = !dialog;
  // The request as shown when the person asked, so a redraw behind the open
  // form does not rewrite what they are editing.
  const [ruleRequest, setRuleRequest] = useState<DialogRequest | null>(null);
  const canMakeRule = Boolean(ruleScope && dialog?.request);
  const heading = dialog?.question;
  // The state name leads; the CLI's own dialog title ("Bash command", "Allow
  // edit?") rides along in the hint.
  const kind = dialog?.title || (dialog?.multi ? t("approvalBar.chooseAny") : "");

  const capture = async () => {
    if (!onCapture || capturing) return;
    setCapturing(true);
    try {
      await onCapture();
    } finally {
      setCapturing(false);
    }
  };

  const cancel = async () => {
    if (busy || cancelling) return;
    setCancelling(true);
    try {
      await onAnswer({ cancel: true });
    } finally {
      setCancelling(false);
    }
  };

  return (
    <div className="composer-shell composer-shell--held">
      <div className="approval" role="group" aria-labelledby={titleId}>
        <div className="approval__head">
          <span
            className="lamp approval__lamp"
            data-status="needs_input"
            data-lit="true"
            data-flash="true"
            aria-hidden="true"
          />
          <h2 className="approval__title" id={titleId}>
            {t("approvalBar.title")}
          </h2>
          <span className="approval__hint">
            {unread ? (
              <span className="approval__kind" data-unread="true">
                {t("approvalBar.unread.kind")}
              </span>
            ) : null}
            {kind ? <span className="approval__kind">{kind}</span> : null}
            {t("approvalBar.waiting", { agent: agentName })}
          </span>
        </div>

        {/* Question, then the command well, then the options. The body
            scrolls on its own so the options stay reachable. */}
        <div className="approval__body">
          {dialog?.steps?.length ? (
            <ol className="approval__steps" aria-label={t("approvalBar.steps.label")}>
              {dialog.steps.map((step) => (
                <li key={step.label} data-done={step.done || undefined}>
                  {step.done ? <Icon name="check" size={12} /> : null}
                  {step.label}
                </li>
              ))}
            </ol>
          ) : null}

          {dialog ? (
            <>
              {heading ? <p className="approval__ask">{heading}</p> : null}
              {dialog.context ? (
                <pre
                  className="approval__question"
                  tabIndex={0}
                  aria-label={t("approvalBar.context.label")}
                >
                  {dialog.context}
                </pre>
              ) : null}
              <DialogChoices dialog={dialog} busy={busy || cancelling} onAnswer={onAnswer} shortcuts={shortcuts} />
            </>
          ) : (
            <>
              <pre className="approval__question" tabIndex={0} aria-label={t("approvalBar.pending.label")}>
                {fallbackText}
              </pre>
              <p className="approval__note">
                {t("approvalBar.unreadable")}
                {unreadVersionNote(agentName, agentVersion, agentCompat)}
              </p>
              {onSendKeys ? (
                <div
                  className="approval__keys"
                  role="group"
                  aria-label={t("approvalBar.rawKeys.label")}
                >
                  <RawKeysPanel disabled={busy || cancelling} onSendKeys={onSendKeys} />
                </div>
              ) : null}
            </>
          )}
        </div>

        <div className="approval__actions" data-rule={canMakeRule || undefined}>
          {dialog?.cancelable ? (
            <Button
              label={cancelling ? t("approvalBar.dismissing") : t("approvalBar.dismiss")}
              variant="ghost"
              size="sm"
              icon={<Icon name="close" size={13} />}
              tooltip={t("approvalBar.dismiss.tooltip")}
              isDisabled={busy || cancelling}
              onClick={() => void cancel()}
              aria-busy={cancelling || undefined}
            >
              {cancelling ? t("approvalBar.dismissing") : t("approvalBar.dismiss")}
              <KeyHint className="approval__key">Esc</KeyHint>
            </Button>
          ) : null}
          {canMakeRule && dialog?.request ? (
            <Button
              label={t("approvalBar.alwaysAllow")}
              variant="ghost"
              size="sm"
              icon={<Icon name="check" size={13} />}
              tooltip={ruleTooltip(dialog.request.kind)}
              aria-haspopup="dialog"
              isDisabled={busy || cancelling}
              onClick={() => {
                if (dialog.request) setRuleRequest(dialog.request);
              }}
            />
          ) : null}
          {shortcuts && dialog?.options.some((option) => option.number && option.number <= 9) ? (
            <span className="approval__keys-hint">
              {tRich("approvalBar.pressDigits", {
                first: <KeyHint>1</KeyHint>,
                last: <KeyHint>9</KeyHint>,
              })}
            </span>
          ) : null}
          <span className="approval__spacer" aria-hidden="true" />
          {unread && onCapture ? (
            <Button
              label={capturing ? t("approvalBar.capture.busy") : t("approvalBar.capture")}
              variant="ghost"
              size="sm"
              icon={<Icon name="arrow-down" size={13} />}
              tooltip={t("approvalBar.capture.tooltip")}
              isDisabled={capturing}
              aria-busy={capturing || undefined}
              onClick={() => void capture()}
            />
          ) : null}
          {onOpenTerminal ? (
            <Button
              label={t("approvalBar.terminal")}
              variant="ghost"
              size="sm"
              icon={<Icon name="terminal" size={13} />}
              onClick={onOpenTerminal}
            />
          ) : null}
          {unread || !onSendKeys ? null : <RawKeys disabled={busy || cancelling} onSendKeys={onSendKeys} />}
        </div>
      </div>
      {ruleRequest && ruleScope ? (
        <AllowRuleDialog
          request={ruleRequest}
          projectId={ruleScope.projectId}
          workdir={ruleScope.workdir}
          taskTitle={ruleScope.taskTitle}
          onSaved={ruleScope.onSaved}
          onClose={() => setRuleRequest(null)}
        />
      ) : null}
    </div>
  );
}
