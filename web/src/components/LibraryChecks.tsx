import { useViewer, isAdmin } from "../lib/viewer";
import { IconButton } from "@astryxdesign/core/IconButton";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import {
  createCheck,
  deleteCheck,
  errorMessage,
  listChecks,
  updateCheck,
  type Check,
  type CheckInput,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { ConfirmDialog } from "./ConfirmDialog";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { NumberInput } from "@astryxdesign/core/NumberInput";
import { TextArea } from "@astryxdesign/core/TextArea";
import { VStack } from "@astryxdesign/core/VStack";
import { t, tRich } from "../i18n";
import { formatDurationSeconds } from "../lib/format";
import { ErrorText } from "./ErrorText";

const DEFAULT_TIMEOUT = 600;

/**
 * Create or edit a project check. Defining one makes the server run its
 * command, as the operator, in a task's working directory.
 */
export function CheckDialog({
  check,
  onClose,
  onSaved,
}: {
  check: Check | null;
  onClose: () => void;
  onSaved: (check: Check) => void;
}): ReactNode {
  const [name, setName] = useState(check?.name ?? "");
  const [command, setCommand] = useState(check?.command ?? "");
  const [timeout, setTimeoutValue] = useState<number>(check?.timeout_seconds ?? DEFAULT_TIMEOUT);
  const [enabled, setEnabled] = useState(check?.enabled ?? true);
  const [onReview, setOnReview] = useState(check?.run_on_review ?? true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const seconds = timeout;
    if (!name.trim()) return setError(t("libraryChecks.error.name"));
    if (!command.trim()) return setError(t("libraryChecks.error.command"));
    if (!Number.isInteger(seconds) || seconds < 1 || seconds > 21_600) {
      return setError(t("libraryChecks.error.timeout"));
    }
    const input: CheckInput = {
      name: name.trim(),
      command: command.trim(),
      timeout_seconds: seconds,
      enabled,
      run_on_review: onReview,
    };
    setBusy(true);
    setError(null);
    try {
      const saved = check ? await updateCheck(check.id, input) : await createCheck(input);
      toast.success(
        check
          ? t("libraryChecks.toast.updated", { name: saved.name })
          : t("libraryChecks.toast.created", { name: saved.name }),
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
      title={check ? t("libraryChecks.title.edit", { name: check.name }) : t("libraryChecks.title.new")}
      description={t("libraryChecks.dialog.description")}
      width={620}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : check ? t("libraryChecks.save") : t("libraryChecks.create")}
            variant="primary"
            type="submit"
            form="check-form"
            isDisabled={busy}
          />
        </>
      }
    >
      <form id="check-form" onSubmit={submit} noValidate>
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
            placeholder={t("libraryChecks.name.placeholder")}
            maxLength={80}
            autoComplete="off"
          />

          <TextArea
            label={t("libraryChecks.command.label")}
            isRequired
            description={t("libraryChecks.command.hint")}
            controlClassName="input--mono"
            rows={3}
            value={command}
            onChange={(value) => {
              setCommand(value);
              setError(null);
            }}
            placeholder="make verify"
            htmlMaxLength={4000}
            hasSpellCheck={false}
          />

          <NumberInput
            label={t("libraryChecks.timeout.label")}
            description={t("libraryChecks.timeout.hint")}
            isIntegerOnly
            min={1}
            max={21600}
            value={timeout}
            onChange={(value) => {
              setTimeoutValue(value);
              setError(null);
            }}
          />

          <CheckboxInput
            size="sm"
            label={t("libraryChecks.enabled.label")}
            description={t("libraryChecks.enabled.hint")}
            value={enabled}
            onChange={(checked) => setEnabled(checked)}
            className="checkbox-row"
          />
          <CheckboxInput
            size="sm"
            label={t("libraryChecks.onReview.label")}
            description={t("libraryChecks.onReview.hint")}
            value={onReview}
            isDisabled={!enabled}
            onChange={(checked) => setOnReview(checked)}
            className="checkbox-row"
          />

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

/** The project's checks, managed beside its rubrics in the Library. */
export function LibraryChecks({ onChanged }: { onChanged?: () => void }): ReactNode {
  const admin = isAdmin(useViewer().role);
  const checksApi = useApi((signal) => listChecks(signal), []);
  const [editing, setEditing] = useState<Check | null | undefined>(undefined);
  const [deleting, setDeleting] = useState<Check | null>(null);
  const [deleteBusy, setDeleteBusy] = useState(false);
  const [deleteError, setDeleteError] = useState<string | null>(null);
  const [busyId, setBusyId] = useState<string | null>(null);
  const titleId = useId();
  const checks = checksApi.data?.checks ?? [];

  const toggleEnabled = async (check: Check) => {
    if (busyId) return;
    setBusyId(check.id);
    try {
      const saved = await updateCheck(check.id, { enabled: !check.enabled });
      toast.success(
        saved.enabled
          ? t("libraryChecks.toast.enabled", { name: saved.name })
          : t("libraryChecks.toast.disabled", { name: saved.name }),
      );
      checksApi.refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setBusyId(null);
    }
  };

  const confirmDelete = async () => {
    if (!deleting || deleteBusy) return;
    setDeleteBusy(true);
    setDeleteError(null);
    try {
      await deleteCheck(deleting.id);
      toast.success(t("libraryChecks.toast.deleted", { name: deleting.name }));
      setDeleting(null);
      checksApi.refresh();
      onChanged?.();
    } catch (error) {
      setDeleteError(errorMessage(error));
    } finally {
      setDeleteBusy(false);
    }
  };

  return (
    <section className="library-checks" aria-labelledby={titleId}>
      <div className="library-checks__head">
        <div>
          <h2 className="library-checks__title" id={titleId}>
            {t("libraryChecks.title")}
          </h2>
          <p className="library-head__line">
            {tRich("libraryChecks.intro", { code: (chunks) => <code>{chunks}</code> })}
          </p>
        </div>
        {admin ? (
          <Button
            label={t("libraryChecks.new")}
            size="sm"
            icon={<Icon name="plus" size={13} />}
            onClick={() => setEditing(null)}
          />
        ) : null}
      </div>

      {checksApi.error && !checksApi.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">
            {tRich("libraryChecks.unavailable", { error: <ErrorText error={checksApi.error} /> })}
          </span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={checksApi.refresh} />
        </div>
      ) : checks.length ? (
        <ul className="library-list">
          {checks.map((check) => (
            <li className="library-row" key={check.id} data-archived={!check.enabled}>
              <div className="library-row__main">
                <div className="library-row__head">
                  <h3 className="library-row__title">{check.name}</h3>
                  {!check.enabled ? <span className="archived-badge">{t("libraryChecks.disabledBadge")}</span> : null}
                  <span className="rubric-row__meta tabular">
                    {check.enabled
                      ? check.run_on_review
                        ? t("libraryChecks.meta.onReview", { limit: formatDurationSeconds(check.timeout_seconds) })
                        : t("libraryChecks.meta.byHand", { limit: formatDurationSeconds(check.timeout_seconds) })
                      : t("libraryChecks.meta.off", { limit: formatDurationSeconds(check.timeout_seconds) })}
                  </span>
                </div>
                <code className="check-def__command" title={check.command}>
                  {check.command}
                </code>
              </div>
              <div className="library-row__actions">
                {admin ? (
                  <IconButton
                    label={t("libraryChecks.edit.label", { name: check.name })}
                    icon={<Icon name="edit" size={13} />}
                    variant="ghost"
                    size="sm"
                    className="plain-button task-row__action"
                    onClick={() => setEditing(check)}
                    tooltip={t("libraryChecks.edit.tooltip")}
                  />
                ) : null}
                {admin ? (
                  <IconButton
                    label={
                      check.enabled
                        ? t("libraryChecks.disable.label", { name: check.name })
                        : t("libraryChecks.enable.label", { name: check.name })
                    }
                    icon={<Icon name={check.enabled ? "pause" : "play"} size={13} />}
                    variant="ghost"
                    size="sm"
                    className="plain-button task-row__action"
                    onClick={() => void toggleEnabled(check)}
                    isDisabled={busyId === check.id}
                    tooltip={check.enabled ? t("libraryChecks.disable.tooltip") : t("libraryChecks.enable.tooltip")}
                  />
                ) : null}
                {admin ? (
                  <IconButton
                    label={t("libraryChecks.delete.label", { name: check.name })}
                    icon={<Icon name="trash" size={13} />}
                    variant="destructive"
                    size="sm"
                    className="plain-button task-row__action task-row__action--danger"
                    onClick={() => {
                      setDeleteError(null);
                      setDeleting(check);
                    }}
                    tooltip={t("libraryChecks.delete.tooltip")}
                  />
                ) : null}
              </div>
            </li>
          ))}
        </ul>
      ) : checksApi.loading ? null : (
        <p className="library-checks__empty">
          {tRich("libraryChecks.empty", { code: (chunks) => <code>{chunks}</code> })}
        </p>
      )}

      {editing !== undefined ? (
        <CheckDialog
          check={editing}
          onClose={() => setEditing(undefined)}
          onSaved={() => {
            setEditing(undefined);
            checksApi.refresh();
            onChanged?.();
          }}
        />
      ) : null}

      <ConfirmDialog
        open={deleting !== null}
        title={deleting ? t("libraryChecks.confirm.title", { name: deleting.name }) : t("libraryChecks.confirm.titleFallback")}
        description={t("libraryChecks.confirm.description")}
        confirmLabel={t("libraryChecks.confirm.confirm")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={deleteBusy}
        error={deleteError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!deleteBusy) setDeleting(null);
        }}
      />
    </section>
  );
}
