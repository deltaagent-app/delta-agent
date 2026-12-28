import { IconButton } from "@astryxdesign/core/IconButton";
import { useState, type FormEvent, type ReactNode } from "react";
import {
  createRubric,
  errorMessage,
  listChecks,
  updateRubric,
  type Rubric,
  type RubricInput,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast, type ToastAction } from "../hooks/useToasts";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { TextInput } from "../lib/astryx";
import { Selector } from "@astryxdesign/core/Selector";
import { t } from "../i18n";
import { ErrorText } from "./ErrorText";

export function RubricDialog({
  rubric,
  successAction,
  onClose,
  onSaved,
}: {
  rubric: Rubric | null;
  successAction?: ToastAction;
  onClose: () => void;
  onSaved: (rubric: Rubric) => void;
}): ReactNode {
  const [name, setName] = useState(rubric?.name ?? "");
  const [description, setDescription] = useState(rubric?.description ?? "");
  const [criteria, setCriteria] = useState<string[]>(
    rubric?.criteria.length ? [...rubric.criteria] : [""],
  );
  // The project check each criterion is bound to, aligned with criteria.
  const [bindings, setBindings] = useState<string[]>(() =>
    (rubric?.criteria.length ? rubric.criteria : [""]).map(
      (_criterion, index) => rubric?.check_ids?.[index] ?? "",
    ),
  );
  const checksApi = useApi((signal) => listChecks(signal), []);
  const checks = checksApi.data?.checks ?? [];
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const setCriterion = (index: number, value: string) => {
    setCriteria((current) =>
      current.map((criterion, position) => (position === index ? value : criterion)),
    );
    setError(null);
  };

  const addCriterion = () => {
    if (criteria.length >= 12) {
      setError(t("rubricDialog.error.max"));
      return;
    }
    setCriteria((current) => [...current, ""]);
    setBindings((current) => [...current, ""]);
  };

  const removeCriterion = (index: number) => {
    setCriteria((current) =>
      current.length === 1
        ? [""]
        : current.filter((_criterion, position) => position !== index),
    );
    setBindings((current) =>
      current.length === 1 ? [""] : current.filter((_id, position) => position !== index),
    );
    setError(null);
  };

  const moveCriterion = (index: number, delta: number) => {
    const target = index + delta;
    if (target < 0 || target >= criteria.length) return;
    setCriteria((current) => {
      const next = [...current];
      [next[index], next[target]] = [next[target], next[index]];
      return next;
    });
    setBindings((current) => {
      const next = [...current];
      [next[index], next[target]] = [next[target] ?? "", next[index] ?? ""];
      return next;
    });
  };

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const rows = criteria
      .map((criterion, index) => ({ text: criterion.trim(), check: bindings[index] ?? "" }))
      .filter((row) => row.text);
    const clean = rows.map((row) => row.text);
    if (!name.trim()) {
      setError(t("rubricDialog.error.name"));
      return;
    }
    if (!clean.length) {
      setError(t("rubricDialog.error.criteria"));
      return;
    }
    setBusy(true);
    setError(null);
    const input: RubricInput = {
      name: name.trim(),
      description: description.trim(),
      criteria: clean,
    };
    // Bindings are explicit whenever the picker was offered or the rubric had
    // some; [] (all unbound) clears them on the server.
    if (checks.length || rubric?.check_ids?.length) {
      input.check_ids = rows.some((row) => row.check) ? rows.map((row) => row.check) : [];
    }
    try {
      const saved = rubric
        ? await updateRubric(rubric.id, input)
        : await createRubric(input);
      toast.success(
        rubric
          ? t("rubricDialog.toast.updated", { name: saved.name })
          : t("rubricDialog.toast.created", { name: saved.name }),
        successAction,
      );
      onSaved(saved);
    } catch (saveError) {
      setError(errorMessage(saveError));
    } finally {
      setBusy(false);
    }
  };

  return (
    <Dialog
      open
      onClose={() => {
        if (!busy) onClose();
      }}
      title={rubric ? t("rubricDialog.title.edit", { name: rubric.name }) : t("rubricDialog.title.new")}
      description={t("rubricDialog.description")}
      width={660}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : rubric ? t("rubricDialog.save") : t("rubricDialog.create")}
            variant="primary"
            type="submit"
            form="rubric-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="rubric-form" onSubmit={submit} noValidate>
        <VStack gap={5}>
          <TextInput
            label={t("common.field.name")}
            isRequired
            hasAutoFocus
            value={name}
            onChange={(value) => {
              setName(value);
              setError(null);
            }}
            placeholder={t("rubricDialog.name.placeholder")}
            maxLength={120}
            autoComplete="off"
          />

          <TextInput
            label={t("common.field.description")}
            description={t("rubricDialog.description.hint")}
            value={description}
            onChange={(value) => setDescription(value)}
            placeholder={t("rubricDialog.description.placeholder")}
            maxLength={400}
          />

          <div className="form-field">
            <span className="form-label">
              {t("rubricDialog.criteria.label")}{" "}
              <span className="form-required">{t("rubricDialog.criteria.required")}</span>
            </span>
            <span className="form-hint">
              {checks.length ? t("rubricDialog.criteria.hintChecks") : t("rubricDialog.criteria.hint")}
            </span>
            <ol className="rubric-editor">
              {criteria.map((criterion, index) => (
                <li className="rubric-editor__row" key={index}>
                  <span className="rubric-editor__index mono">{index + 1}</span>
                  <div className="rubric-editor__fields" data-bound={checks.length ? "true" : undefined}>
                    <TextInput
                      label={t("rubricDialog.criterion.label", { number: index + 1 })}
                      isLabelHidden
                      value={criterion}
                      onChange={(value) => setCriterion(index, value)}
                      placeholder={t("rubricDialog.criterion.placeholder")}
                      maxLength={300}
                    />
                    {checks.length ? (
                      <Selector
                        label={t("rubricDialog.check.label", { number: index + 1 })}
                        isLabelHidden
                        value={bindings[index] ?? ""}
                        onChange={(value) => {
                          setBindings((current) => {
                            const next = criteria.map((_c, position) => current[position] ?? "");
                            next[index] = value;
                            return next;
                          });
                        }}
                        options={[
                          { value: "", label: t("rubricDialog.check.none") },
                          ...checks.map((check) => ({
                            value: check.id,
                            label: check.enabled ? check.name : t("rubricDialog.check.disabled", { name: check.name }),
                          })),
                          ...(bindings[index] && !checks.some((check) => check.id === bindings[index])
                            ? [{ value: bindings[index], label: t("rubricDialog.check.unknown") }]
                            : []),
                        ]}
                      />
                    ) : null}
                  </div>
                  <div className="rubric-editor__actions">
                    <IconButton
                      label={t("rubricDialog.moveUp.label", { number: index + 1 })}
                      icon={<Icon name="chevron-up" size={12} />}
                      variant="ghost"
                      size="sm"
                      className="plain-button task-row__action"
                      onClick={() => moveCriterion(index, -1)}
                      isDisabled={index === 0}
                      tooltip={t("rubricDialog.moveUp.tooltip")}
                    />
                    <IconButton
                      label={t("rubricDialog.moveDown.label", { number: index + 1 })}
                      icon={<Icon name="chevron-down" size={12} />}
                      variant="ghost"
                      size="sm"
                      className="plain-button task-row__action"
                      onClick={() => moveCriterion(index, 1)}
                      isDisabled={index === criteria.length - 1}
                      tooltip={t("rubricDialog.moveDown.tooltip")}
                    />
                    <IconButton
                      label={t("rubricDialog.remove.label", { number: index + 1 })}
                      icon={<Icon name="close" size={12} />}
                      variant="destructive"
                      size="sm"
                      className="plain-button task-row__action task-row__action--danger"
                      onClick={() => removeCriterion(index)}
                      tooltip={t("rubricDialog.remove.tooltip")}
                    />
                  </div>
                </li>
              ))}
            </ol>
            <Button
              label={t("rubricDialog.add")}
              variant="ghost"
              size="sm"
              icon={<Icon name="plus" size={12} />}
              isDisabled={criteria.length >= 12}
              className="rubric-editor__add"
              onClick={addCriterion}
            />
          </div>

          {error ? (
            <div className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}
