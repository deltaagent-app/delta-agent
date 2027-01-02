import { Button } from "@astryxdesign/core/Button";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { IconButton } from "@astryxdesign/core/IconButton";
import { NumberInput } from "@astryxdesign/core/NumberInput";
import { VStack } from "@astryxdesign/core/VStack";
import { useId, useState, type FormEvent, type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { useNow } from "../hooks/useNow";
import { toast } from "../hooks/useToasts";
import {
  createRunner,
  deleteRunner,
  errorCode,
  errorMessage,
  getRunnerAgentVersions,
  getRunnerLimits,
  listRunners,
  rotateRunnerToken,
  updateRunner,
  type Runner,
  type RunnerSandbox,
  type RunnerToken,
} from "../lib/api";
import { PlainButton, TextInput } from "../lib/astryx";
import { formatDateTime, formatList, formatRelative } from "../lib/format";
import { t, tRich } from "../i18n";
import { useServerEvents } from "../lib/serverEvents";
import { isAdmin, useViewer } from "../lib/viewer";
import { ConfirmDialog } from "./ConfirmDialog";
import { CopyButton } from "./CopyButton";
import { Dialog } from "./Dialog";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { parseRunnerLabels, runnerLabelProblem } from "./RunnerField";
import { Skeleton } from "./Skeleton";
import { UsageChip, usageChip } from "./UsageLimits";

/*
 * Remote runners of the global settings: other machines that run
 * agents for this server. A runner connects out to the server with its own
 * token, shown once when the runner is added or its token replaced; the
 * list shows which runners are connected and what they run, the labels a
 * runner pool picks them by, and the plan usage of the agents signed in on
 * each connected one, which the queue holds their tasks by.
 */

export function RunnerSettings({ sectionId }: { sectionId?: string }): ReactNode {
  const titleId = useId();
  // Anyone may see the machines tasks can run on; only an admin adds,
  // changes or removes one, or replaces its token.
  const admin = isAdmin(useViewer().role);
  const runners = useApi((signal) => listRunners(signal), []);
  const [editing, setEditing] = useState<Runner | null | undefined>(undefined);
  const [deleting, setDeleting] = useState<Runner | null>(null);
  const [rotating, setRotating] = useState<Runner | null>(null);
  const [shown, setShown] = useState<RunnerToken | null>(null);
  const [busy, setBusy] = useState(false);
  const [confirmError, setConfirmError] = useState<string | null>(null);

  useServerEvents((event) => {
    if (event.type === "runner.updated" || event.type === "resync") runners.refresh();
  });

  const list = runners.data?.runners ?? null;

  const confirmDelete = async () => {
    if (!deleting || busy) return;
    setBusy(true);
    setConfirmError(null);
    try {
      await deleteRunner(deleting.id);
      toast.success(t("runners.toast.deleted", { name: deleting.name }));
      setDeleting(null);
      runners.refresh();
    } catch (error) {
      setConfirmError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const confirmRotate = async () => {
    if (!rotating || busy) return;
    setBusy(true);
    setConfirmError(null);
    try {
      const next = await rotateRunnerToken(rotating.id);
      setRotating(null);
      setShown(next);
      runners.refresh();
    } catch (error) {
      setConfirmError(errorMessage(error));
    } finally {
      setBusy(false);
    }
  };

  const addButton = !admin ? null : (
    <Button
      label={t("runners.new")}
      size="sm"
      icon={<Icon name="plus" size={13} />}
      onClick={() => setEditing(null)}
    />
  );

  return (
    <section className="settings-panel connections-panel" id={sectionId} aria-labelledby={titleId}>
      <div className="settings-panel__head connections-panel__head">
        <h2 className="settings-panel__title" id={titleId} tabIndex={-1}>
          {t("runners.title")}
        </h2>
        <span className="settings-panel__tag">{t("runners.tag")}</span>
        {addButton ? <span className="connections-panel__action">{addButton}</span> : null}
      </div>
      <p className="connections-panel__line">
        {tRich("runners.intro", { code: (chunks) => <code>{chunks}</code> })}
      </p>

      {runners.error && !list ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span>{t("runners.error.load", { error: errorMessage(runners.error) })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={runners.refresh} />
        </div>
      ) : null}
      {!list && runners.loading ? (
        <div className="connections-skeleton" aria-hidden="true">
          <Skeleton width="100%" height={56} />
        </div>
      ) : null}

      {list?.length ? (
        <ul className="library-list connections-list">
          {list.map((runner) => (
            <RunnerRow
              key={runner.id}
              runner={runner}
              canManage={admin}
              onEdit={() => setEditing(runner)}
              onRotate={() => {
                setConfirmError(null);
                setRotating(runner);
              }}
              onDelete={() => {
                setConfirmError(null);
                setDeleting(runner);
              }}
            />
          ))}
        </ul>
      ) : list ? (
        <EmptyState
          className="connections-empty"
          title={t("runners.empty.title")}
          body={admin ? t("runners.empty.body") : t("runners.empty.bodyViewer")}
          action={addButton ?? undefined}
        />
      ) : null}

      {editing !== undefined ? (
        <RunnerDialog
          runner={editing}
          onClose={() => setEditing(undefined)}
          onCreated={(created) => {
            setEditing(undefined);
            setShown(created);
            runners.refresh();
          }}
          onSaved={() => {
            setEditing(undefined);
            runners.refresh();
          }}
        />
      ) : null}

      {shown ? <RunnerTokenDialog shown={shown} onClose={() => setShown(null)} /> : null}

      <ConfirmDialog
        open={rotating !== null}
        title={t("runners.rotate.title", { name: rotating?.name ?? "" })}
        description={t("runners.rotate.description")}
        confirmLabel={t("runners.rotate.confirm")}
        busyLabel={t("confirmDialog.working")}
        busy={busy}
        error={confirmError}
        onConfirm={() => void confirmRotate()}
        onClose={() => {
          if (!busy) setRotating(null);
        }}
      />

      <ConfirmDialog
        open={deleting !== null}
        title={t("runners.confirm.title", { name: deleting?.name ?? "" })}
        description={t("runners.confirm.description")}
        confirmLabel={t("runners.confirm.confirm")}
        busyLabel={t("common.deleting")}
        tone="danger"
        busy={busy}
        error={confirmError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!busy) setDeleting(null);
        }}
      />
    </section>
  );
}

/** Why a runner cannot start the sandbox of a project, in one line. */
function sandboxProblem(sandbox: RunnerSandbox): string {
  switch (sandbox.problem) {
    case "containers_off":
      return t("runners.row.sandbox.containersOff");
    case "old_runner":
      return t("runners.row.sandbox.oldRunner");
    default:
      return t(sandbox.bubblewrap ? "runners.row.sandbox.bubblewrap" : "runners.row.sandbox.noEngine", {
        detail: sandbox.detail ?? "",
      });
  }
}

function RunnerRow({
  runner,
  canManage,
  onEdit,
  onRotate,
  onDelete,
}: {
  runner: Runner;
  canManage: boolean;
  onEdit: () => void;
  onRotate: () => void;
  onDelete: () => void;
}): ReactNode {
  const machine = [runner.hostname, runner.os, runner.backend].filter(Boolean).join(" · ");
  // Recheck while Settings is visible so an upgrade or a transient error
  // doesn't leave the row stale until the next connection.
  const versions = useApi(
    (signal) => getRunnerAgentVersions(runner.id, signal),
    [runner.id, runner.connected_at],
    { enabled: runner.connected, scope: runner.connected_at, pollMs: 60_000 },
  );
  const current = runner.connected && !versions.error ? versions.data?.versions : undefined;
  const agents = [...new Set([...runner.agents, ...Object.keys(current ?? {})])].map((kind) =>
    current?.[kind] ? `${kind} ${current[kind]}` : kind,
  );
  return (
    <li className="library-row secret-row runner-row">
      <div className="library-row__main">
        <div className="library-row__head">
          <h3 className="library-row__title">{runner.name}</h3>
          <span
            className="tag-chip runner-state"
            title={
              runner.connected && runner.connected_at
                ? t("runners.row.connectedSince", { when: formatDateTime(runner.connected_at) })
                : undefined
            }
          >
            {/* Lit like a running task while connected; an unlit lamp while away. */}
            <span
              className="lamp"
              data-status={runner.connected ? "running" : undefined}
              data-lit={runner.connected ? "true" : undefined}
              aria-hidden="true"
            />
            {runner.connected ? t("runners.row.connected") : t("runners.row.offline")}
          </span>
          {!runner.connected && runner.last_seen_at ? (
            <span className="library-row__muted" title={formatDateTime(runner.last_seen_at)}>
              {t("runners.row.lastSeen", { when: formatRelative(runner.last_seen_at) })}
            </span>
          ) : null}
          {!runner.last_seen_at && !runner.connected ? (
            <span className="library-row__muted">{t("runners.row.neverConnected")}</span>
          ) : null}
        </div>
        <p className="library-row__muted runner-row__facts">
          {machine ? <span className="mono">{machine}</span> : null}
          {agents.length ? (
            <span>{t("runners.row.agents", { agents: formatList(agents, { type: "unit" }) })}</span>
          ) : null}
          <span>
            {t("runners.row.slots", {
              active: runner.active,
              limit: runner.max_concurrent > 0 ? String(runner.max_concurrent) : t("runners.row.queueLimit"),
            })}
          </span>
          <span>{t("runners.row.tasks", { count: runner.tasks })}</span>
          {runner.version ? <span className="mono">{runner.version}</span> : null}
          {runner.sandbox?.engine ? <span>{t("runners.row.sandbox", { engine: runner.sandbox.engine })}</span> : null}
        </p>
        {runner.sandbox?.problem ? (
          <p className="library-row__muted">{sandboxProblem(runner.sandbox)}</p>
        ) : null}
        {runner.labels?.length ? (
          <ul className="runner-row__labels" aria-label={t("runners.row.labels")}>
            {runner.labels.map((label) => (
              <li key={label} className="tag-chip mono">
                {label}
              </li>
            ))}
          </ul>
        ) : null}
        {runner.connected ? <RunnerUsage runner={runner} /> : null}
        {runner.version_mismatch ? (
          <div className="callout callout--warning connections-unreadable" role="note">
            <Icon name="warning" size={14} />
            <div className="callout__body">
              <p className="callout__title">{t("runners.row.mismatch.title")}</p>
              <p className="callout__text">{t("runners.row.mismatch.body", { version: runner.version ?? "" })}</p>
            </div>
          </div>
        ) : null}
      </div>
      {canManage ? (
        <div className="library-row__actions">
          <IconButton
            label={t("runners.row.editLabel", { name: runner.name })}
            icon={<Icon name="edit" size={13} />}
            variant="ghost"
            size="sm"
            className="plain-button task-row__action"
            onClick={onEdit}
            tooltip={t("runners.row.editTooltip")}
          />
          <IconButton
            label={t("runners.row.rotateLabel", { name: runner.name })}
            icon={<Icon name="key" size={13} />}
            variant="ghost"
            size="sm"
            className="plain-button task-row__action"
            onClick={onRotate}
            tooltip={t("runners.row.rotateTooltip")}
          />
          <IconButton
            label={t("runners.row.deleteLabel", { name: runner.name })}
            icon={<Icon name="trash" size={13} />}
            variant="destructive"
            size="sm"
            className="plain-button task-row__action task-row__action--danger"
            onClick={onDelete}
            tooltip={t("runners.row.deleteTooltip")}
          />
        </div>
      ) : null}
    </li>
  );
}

/**
 * The plan usage of the agents signed in on a connected runner: per
 * provider its tightest window and when that resets. Read every minute and
 * whenever a runner changes, from the server's cache.
 */
function RunnerUsage({ runner }: { runner: Runner }): ReactNode {
  const now = useNow(30_000);
  const usage = useApi(
    (signal) => getRunnerLimits(runner.id, false, signal),
    [runner.id, runner.connected_at],
    { pollMs: 60_000 },
  );
  const { refresh } = usage;
  useServerEvents((event) => {
    if (event.type === "runner.updated") refresh();
  });

  const providers = usage.data?.providers ?? [];
  let content: ReactNode;
  if (usage.data) {
    content = providers.length ? (
      providers.map((provider) => {
        const chip = usageChip(provider);
        return <UsageChip key={chip.key} chip={chip} now={now} withReset />;
      })
    ) : (
      <span className="library-row__muted">{t("runners.usage.none")}</span>
    );
  } else if (usage.error) {
    // A runner that just went away says so in its lamp already.
    if (errorCode(usage.error) === "runner_offline") return null;
    content = (
      <span className="library-row__muted">
        {errorCode(usage.error) === "unavailable"
          ? t("runners.usage.unsupported")
          : t("runners.usage.error", { error: errorMessage(usage.error) })}
      </span>
    );
  } else {
    content = <span className="library-row__muted">{t("runners.usage.reading")}</span>;
  }

  return (
    <div className="runner-usage">
      <span className="runner-usage__label">{t("runners.usage.label")}</span>
      <span className="runner-usage__chips">{content}</span>
    </div>
  );
}

function RunnerDialog({
  runner,
  onClose,
  onCreated,
  onSaved,
}: {
  runner: Runner | null;
  onClose: () => void;
  onCreated: (created: RunnerToken) => void;
  onSaved: (runner: Runner) => void;
}): ReactNode {
  const formId = useId();
  const [name, setName] = useState(runner?.name ?? "");
  const [limit, setLimit] = useState(runner?.max_concurrent ?? 0);
  const [labels, setLabels] = useState((runner?.labels ?? []).join(", "));
  const [ownMachine, setOwnMachine] = useState(runner?.own_machine ?? false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy) return;
    const trimmed = name.trim();
    if (!trimmed) return setError(t("runners.error.name"));
    const words = parseRunnerLabels(labels);
    const labelProblem = runnerLabelProblem(words);
    if (labelProblem) return setError(labelProblem);
    setBusy(true);
    setError(null);
    const input = { name: trimmed, max_concurrent: limit, labels: words, own_machine: ownMachine };
    try {
      if (runner) {
        const saved = await updateRunner(runner.id, input);
        toast.success(t("runners.toast.updated", { name: saved.name }));
        onSaved(saved);
      } else {
        const created = await createRunner(input);
        toast.success(t("runners.toast.added", { name: created.runner.name }));
        onCreated(created);
      }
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
      title={runner ? t("runners.dialog.titleEdit", { name: runner.name }) : t("runners.dialog.titleNew")}
      description={runner ? undefined : t("runners.dialog.description")}
      width={560}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("common.saving") : runner ? t("runners.dialog.save") : t("runners.dialog.add")}
            variant="primary"
            type="submit"
            form={formId}
            isDisabled={busy}
          />
        </>
      }
    >
      <form id={formId} onSubmit={submit} noValidate>
        <VStack gap={5}>
          <TextInput
            label={t("runners.field.name.label")}
            description={t("runners.field.name.description")}
            isRequired
            hasAutoFocus
            value={name}
            onChange={(value) => {
              setName(value);
              setError(null);
            }}
            placeholder="gpu-box"
            maxLength={64}
            autoComplete="off"
            hasSpellCheck={false}
          />
          <NumberInput
            label={t("runners.field.limit.label")}
            description={
              limit > 0 ? t("runners.field.limit.some", { limit }) : t("runners.field.limit.queue")
            }
            value={limit}
            onChange={(value) => {
              setLimit(value);
              setError(null);
            }}
            min={0}
            max={1000}
            isIntegerOnly
            placeholder="0"
          />
          <TextInput
            label={t("runners.field.labels.label")}
            description={t("runners.field.labels.description")}
            isOptional
            controlClassName="input--mono"
            value={labels}
            onChange={(value) => {
              setLabels(value);
              setError(null);
            }}
            placeholder="gpu, linux"
            maxLength={600}
            autoComplete="off"
            hasSpellCheck={false}
          />
          <CheckboxInput
            size="sm"
            label={t("runners.field.ownMachine.label")}
            description={t("runners.field.ownMachine.description")}
            value={ownMachine}
            onChange={(checked) => setOwnMachine(checked)}
            className="checkbox-row"
          />
          {error ? (
            <div className="form-error-banner" role="alert">
              {error}
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}

/** The token and start command, shown once after adding a runner or replacing its token. */
function RunnerTokenDialog({ shown, onClose }: { shown: RunnerToken; onClose: () => void }): ReactNode {
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("runners.token.title", { name: shown.runner.name })}
      description={t("runners.token.description")}
      width={680}
      footer={<Button label={t("runners.token.done")} variant="primary" onClick={onClose} />}
    >
      <VStack gap={4}>
        <div className="runner-token">
          <p className="runner-token__label">{t("runners.token.tokenLabel")}</p>
          <div className="runner-token__value">
            <code className="mono">{shown.token}</code>
            <CopyButton value={shown.token} label={t("runners.token.copyToken")} />
          </div>
        </div>
        <div className="runner-token">
          <p className="runner-token__label">{t("runners.token.commandLabel")}</p>
          <div className="runner-token__value">
            <code className="mono">{shown.command}</code>
            <CopyButton value={shown.command} label={t("runners.token.copyCommand")} />
          </div>
          <p className="runner-token__note">
            {tRich("runners.token.commandNote", {
              code: (chunks) => <code>{chunks}</code>,
              placeholder: "<token>",
            })}
          </p>
        </div>
      </VStack>
    </Dialog>
  );
}
