import { useId, useState, type FormEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Selector } from "@astryxdesign/core/Selector";
import {
  createDialogRule,
  deleteDialogRule,
  errorMessage,
  listDialogRules,
  updateDialogRule,
  type DialogRule,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import {
  FIELD_LABELS,
  MISSING_PATTERN,
  RULE_SHAPES,
  ruleOneLine,
  ruleShape,
  shapeOfRule,
  shapeParts,
  spansLines,
  type RuleShape,
} from "../lib/dialogRules";
import { formatRelative } from "../lib/format";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { Icon } from "./Icon";
import { t, tRich } from "../i18n";
import { ErrorText } from "./ErrorText";

/** What a rule allows, as the keyword its messages select on. */
function ruleKind(rule: DialogRule): "prefix" | "edit" | "fetch" | "tools" | "server" | "exact" {
  switch (shapeOfRule(rule)) {
    case "command:prefix":
      return "prefix";
    case "edit:path":
      return "edit";
    case "fetch:domain":
      return "fetch";
    case "tool:server":
      return rule.pattern.includes("/") ? "tools" : "server";
    default:
      return "exact";
  }
}

function ruleVerb(rule: DialogRule): string {
  return t("dialogRulesField.rule.verb", { kind: ruleKind(rule) });
}

function ruleUse(rule: DialogRule): string {
  if (!rule.uses) return t("dialogRulesField.rule.unused");
  return rule.last_used_at
    ? t("dialogRulesField.rule.usedLast", { count: rule.uses, last: formatRelative(rule.last_used_at) })
    : t("dialogRulesField.rule.used", { count: rule.uses });
}

/**
 * A project's auto-answer rules: approvals Platform answers with
 * "allow once" for tasks nobody is watching. Each change saves at once; the
 * project form around it is not involved.
 */
export function DialogRulesField({
  projectId,
  sandboxed = false,
  disabled,
}: {
  projectId: string;
  /** The project runs in the sandbox, which asks nothing a rule could answer. */
  sandboxed?: boolean;
  disabled?: boolean;
}): ReactNode {
  const rulesApi = useApi((signal) => listDialogRules(projectId, signal), [projectId]);
  const [shape, setShape] = useState<RuleShape>("command:exact");
  const [pattern, setPattern] = useState("");
  const [note, setNote] = useState("");
  const [busy, setBusy] = useState(false);
  const [busyId, setBusyId] = useState<string | null>(null);
  const [error, setError] = useState<string | null>(null);
  const titleId = useId();
  const formId = useId();
  const rules = rulesApi.data?.rules ?? [];
  const current = ruleShape(shape);

  const add = async (event?: FormEvent<HTMLFormElement>) => {
    event?.preventDefault();
    if (busy || disabled) return;
    if (!pattern.trim()) {
      setError(MISSING_PATTERN[shape]);
      return;
    }
    const { kind, match } = shapeParts(shape);
    setBusy(true);
    setError(null);
    try {
      const saved = await createDialogRule(projectId, {
        kind,
        match,
        pattern: pattern.trim(),
        note: note.trim() || undefined,
      });
      toast.success(t("dialogRulesField.toast.added", { kind: ruleKind(saved), pattern: saved.pattern }));
      setPattern("");
      setNote("");
      rulesApi.refresh();
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  const toggle = async (rule: DialogRule) => {
    if (busyId) return;
    setBusyId(rule.id);
    try {
      const saved = await updateDialogRule(projectId, rule.id, { enabled: !rule.enabled });
      toast.success(
        saved.enabled
          ? t("dialogRulesField.toast.on", { pattern: saved.pattern })
          : t("dialogRulesField.toast.off", { pattern: saved.pattern }),
      );
      rulesApi.refresh();
    } catch (toggleError) {
      toast.error(errorMessage(toggleError));
    } finally {
      setBusyId(null);
    }
  };

  const remove = async (rule: DialogRule) => {
    if (busyId) return;
    setBusyId(rule.id);
    try {
      await deleteDialogRule(projectId, rule.id);
      toast.success(t("dialogRulesField.toast.deleted", { pattern: rule.pattern }));
      rulesApi.refresh();
    } catch (deleteError) {
      toast.error(errorMessage(deleteError));
    } finally {
      setBusyId(null);
    }
  };

  return (
    <section className="dialog-rules" aria-labelledby={titleId}>
      <div className="dialog-rules__head">
        <h3 className="dialog-rules__title" id={titleId}>
          {t("dialogRulesField.title")}
        </h3>
        <p className="form-hint">{sandboxed ? t("dialogRulesField.sandboxed") : t("dialogRulesField.intro")}</p>
      </div>

      {rulesApi.error && !rulesApi.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span>{tRich("dialogRulesField.error.load", { error: <ErrorText error={rulesApi.error} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={rulesApi.refresh} />
        </div>
      ) : rules.length ? (
        <ul className="dialog-rules__list">
          {rules.map((rule) => (
            <li className="dialog-rules__row" key={rule.id} data-disabled={!rule.enabled}>
              <div className="dialog-rules__main">
                <div className="dialog-rules__line">
                  <span className="dialog-rules__verb">{ruleVerb(rule)}</span>
                  <code className="dialog-rules__pattern" title={rule.pattern}>
                    {rule.pattern}
                  </code>
                  {!rule.enabled ? <span className="archived-badge">{t("dialogRulesField.rule.off")}</span> : null}
                </div>
                <p className="dialog-rules__meta tabular">
                  {rule.note ? `${rule.note} · ` : ""}
                  {ruleUse(rule)}
                </p>
              </div>
              <div className="dialog-rules__actions">
                <IconButton
                  label={
                    rule.enabled
                      ? t("dialogRulesField.action.turnOffLabel", { pattern: rule.pattern })
                      : t("dialogRulesField.action.turnOnLabel", { pattern: rule.pattern })
                  }
                  icon={<Icon name={rule.enabled ? "pause" : "play"} size={13} />}
                  variant="ghost"
                  size="sm"
                  className="plain-button task-row__action"
                  onClick={() => void toggle(rule)}
                  isDisabled={disabled || busyId === rule.id}
                  tooltip={rule.enabled ? t("dialogRulesField.action.turnOff") : t("dialogRulesField.action.turnOn")}
                />
                <IconButton
                  label={t("dialogRulesField.action.deleteLabel", { pattern: rule.pattern })}
                  icon={<Icon name="trash" size={13} />}
                  variant="destructive"
                  size="sm"
                  className="plain-button task-row__action task-row__action--danger"
                  onClick={() => void remove(rule)}
                  isDisabled={disabled || busyId === rule.id}
                  tooltip={t("dialogRulesField.action.delete")}
                />
              </div>
            </li>
          ))}
        </ul>
      ) : rulesApi.loading ? null : (
        <p className="form-hint">{t("dialogRulesField.empty")}</p>
      )}

      <form id={formId} className="dialog-rules__add" onSubmit={(event) => void add(event)} noValidate>
        <Selector
          label={t("dialogRulesField.form.allow")}
          description={current.description}
          value={shape}
          onChange={(next) => {
            if (next) {
              setShape(next as RuleShape);
              setError(null);
            }
          }}
          isDisabled={disabled || busy}
          options={RULE_SHAPES.map(({ value, label }) => ({ value, label }))}
        />
        <TextInput
          label={FIELD_LABELS[shape]}
          value={pattern}
          onChange={(value) => {
            setPattern(value);
            setError(null);
          }}
          onPaste={(event) => {
            // The browser would join the lines into a command nobody runs.
            if (shape.startsWith("command:") && spansLines(event.clipboardData.getData("text"))) {
              event.preventDefault();
              setError(ruleOneLine());
            }
          }}
          placeholder={current.placeholder}
          controlClassName="input--mono"
          autoComplete="off"
          hasSpellCheck={false}
          maxLength={500}
          isDisabled={disabled || busy}
        />
        <TextInput
          label={t("dialogRulesField.form.note")}
          isOptional
          value={note}
          onChange={(value) => setNote(value)}
          placeholder={t("dialogRulesField.form.notePlaceholder")}
          maxLength={300}
          autoComplete="off"
          isDisabled={disabled || busy}
        />
        {error ? (
          <div className="form-error-banner" role="alert">
            <ErrorText message={error} />
          </div>
        ) : null}
        <div className="dialog-rules__submit">
          <Button
            label={busy ? t("dialogRulesField.form.adding") : t("dialogRulesField.form.add")}
            size="sm"
            type="submit"
            icon={<Icon name="plus" size={13} />}
            isDisabled={disabled || busy}
          />
        </div>
      </form>
    </section>
  );
}
