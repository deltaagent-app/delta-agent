import { useId, useMemo, useState, type FormEvent, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { VStack } from "@astryxdesign/core/VStack";
import { createDialogRule, errorMessage, type DialogRequest, type DialogRule } from "../lib/api";
import { TextInput } from "../lib/astryx";
import {
  FIELD_LABELS,
  MISSING_PATTERN,
  fetchHost,
  ruleOneLine,
  ruleCoverage,
  ruleShape,
  shapeParts,
  spansLines,
  suggestGlob,
  suggestPrefix,
  suggestToolRule,
  unconfirmedCommand,
  unconfirmedTool,
  untitledTool,
  type RuleShape,
} from "../lib/dialogRules";
import { t } from "../i18n";
import { toast } from "../hooks/useToasts";
import { Dialog } from "./Dialog";

/** The longest note the server keeps. */
const MAX_NOTE = 300;

function initialShape(request: DialogRequest): RuleShape {
  if (request.kind === "edit") return "edit:path";
  if (request.kind === "fetch") return "fetch:domain";
  if (request.kind === "tool") return "tool:server";
  // A masked secret leaves the exact text unusable; a prefix before it is
  // not. A command drawn on several lines has no exact text to offer until
  // the agent's log names it, but its first line starts it.
  return request.masked || unconfirmedCommand(request) ? "command:prefix" : "command:exact";
}

function initialDrafts(request: DialogRequest, workdir: string): Record<RuleShape, string> {
  const command = request.command?.trim() ?? "";
  return {
    "command:exact": command,
    "command:prefix": suggestPrefix(command || (request.lines?.[0] ?? "")),
    "edit:path": suggestGlob(request.paths ?? [], workdir),
    "fetch:domain": fetchHost(request.url),
    "tool:server": suggestToolRule(request),
  };
}

function initialNote(taskTitle: string | undefined): string {
  if (!taskTitle) return "";
  const note = t("allowRuleDialog.note", { title: taskTitle.trim() });
  return note.length > MAX_NOTE ? `${note.slice(0, MAX_NOTE - 2)}…”` : note;
}

/**
 * "Always allow in this project": an auto-answer rule made from the request
 * a task waits on, prefilled from it and editable before it is
 * saved. Mount it to open it; it saves through POST /api/dialog-rules, which
 * only a person may call, and the server then offers the waiting dialog to
 * the new rule at once.
 */
export function AllowRuleDialog({
  request,
  projectId,
  workdir,
  taskTitle,
  onClose,
  onSaved,
}: {
  /** The request as the dialog showed it when the person asked. */
  request: DialogRequest;
  projectId: string;
  /** The task's working folder, which an edit rule's glob is relative to. */
  workdir: string;
  taskTitle?: string;
  onClose: () => void;
  onSaved?: (rule: DialogRule) => void;
}): ReactNode {
  const formId = useId();
  const [shape, setShape] = useState<RuleShape>(() => initialShape(request));
  const [drafts, setDrafts] = useState(() => initialDrafts(request, workdir));
  const [note, setNote] = useState(() => initialNote(taskTitle));
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const isCommand = request.kind === "command";
  const pattern = drafts[shape];
  const current = ruleShape(shape);
  const coverage = useMemo(
    () => ruleCoverage(shape, pattern, request, workdir),
    [shape, pattern, request, workdir],
  );
  // The preview compares with the masked text; the server never sees it.
  const maskedExact = Boolean(request.masked) && shape === "command:exact";
  // A wrapped command, OpenCode's "<server>_<tool>", or the tool of Claude's
  // approval for a rule naming some tools, is named by the agent's log,
  // which only the server reads.
  const unconfirmed =
    unconfirmedCommand(request) ||
    unconfirmedTool(request) ||
    (untitledTool(request) && shape === "tool:server" && pattern.includes("/"));

  const save = async (event?: FormEvent<HTMLFormElement>) => {
    event?.preventDefault();
    if (busy) return;
    const value = pattern.trim();
    if (!value) {
      setError(MISSING_PATTERN[shape]);
      return;
    }
    setBusy(true);
    setError(null);
    try {
      const rule = await createDialogRule(projectId, {
        ...shapeParts(shape),
        pattern: value,
        note: note.trim() || undefined,
      });
      toast.success(
        unconfirmed
          ? t("allowRuleDialog.toast.unconfirmed", { kind: isCommand ? "command" : "tool" })
          : coverage?.covers && !maskedExact
            ? t("allowRuleDialog.toast.covers")
            : t("allowRuleDialog.toast.notCovered"),
      );
      onSaved?.(rule);
      onClose();
    } catch (saveError) {
      setError(errorMessage(saveError));
      setBusy(false);
    }
  };

  const status = maskedExact
    ? { type: "warning" as const, message: t("allowRuleDialog.maskedExact") }
    : coverage
      ? coverage.covers
        ? { type: "success" as const, message: t("allowRuleDialog.covers") }
        : { type: "warning" as const, message: coverage.reason }
      : undefined;

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={t("allowRuleDialog.title")}
      description={t("allowRuleDialog.description")}
      width={560}
      footerNote={t("allowRuleDialog.footerNote")}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : t("allowRuleDialog.save")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy}
            aria-busy={busy || undefined}
          />
        </>
      }
    >
      <form id={formId} className="allow-rule" onSubmit={(event) => void save(event)} noValidate>
        <VStack gap={4}>
          {request.masked ? (
            <Banner
              status="warning"
              title={t("allowRuleDialog.masked.title")}
              description={t("allowRuleDialog.masked.description")}
            />
          ) : null}
          {isCommand ? (
            <SegmentedControl
              label={t("allowRuleDialog.allow")}
              size="sm"
              value={shape}
              onChange={(next) => {
                setShape(next as RuleShape);
                setError(null);
              }}
              isDisabled={busy}
            >
              <SegmentedControlItem value="command:exact" label={t("allowRuleDialog.thisCommand")} />
              <SegmentedControlItem value="command:prefix" label={t("allowRuleDialog.commandsStartingWith")} />
            </SegmentedControl>
          ) : null}
          <TextInput
            label={FIELD_LABELS[shape]}
            description={current.description}
            value={pattern}
            onChange={(value) => {
              setDrafts((all) => ({ ...all, [shape]: value }));
              setError(null);
            }}
            onPaste={(event) => {
              // The browser would join the lines into a command nobody runs.
              if (isCommand && spansLines(event.clipboardData.getData("text"))) {
                event.preventDefault();
                setError(ruleOneLine());
              }
            }}
            placeholder={current.placeholder}
            controlClassName="input--mono"
            autoComplete="off"
            autoCapitalize="none"
            hasSpellCheck={false}
            hasAutoFocus
            maxLength={500}
            isDisabled={busy}
            status={status}
            statusVariant="detached"
          />
          {request.kind === "edit" && (request.paths?.length ?? 0) > 1 ? (
            <div className="allow-rule__files">
              <span className="allow-rule__files-label">{t("allowRuleDialog.files")}</span>
              <ul>
                {request.paths?.map((path) => (
                  <li key={path}>
                    <code>{path}</code>
                  </li>
                ))}
              </ul>
            </div>
          ) : null}
          <TextInput
            label={t("allowRuleDialog.note.label")}
            isOptional
            value={note}
            onChange={(value) => setNote(value)}
            placeholder={t("allowRuleDialog.note.placeholder")}
            maxLength={MAX_NOTE}
            autoComplete="off"
            isDisabled={busy}
          />
          {error ? <Banner status="error" title={error} /> : null}
        </VStack>
      </form>
    </Dialog>
  );
}
