import { memo, type ReactNode } from "react";
import {
  HOST_SESSION,
  type AgentCompat,
  type ArtifactRef,
  type ArtifactSummary,
  type ImageRef,
  type Learning,
  type QueueHold,
  type Task,
  type Usage,
} from "../../lib/api";
import { artifactTypeLabel } from "../../lib/artifacts";
import {
  agentLabel,
  elapsedForTask,
  formatCost,
  formatDateTime,
  formatDurationSeconds,
  formatNumber,
  formatRelative,
  formatResetTime,
  formatTokenCount,
  queueHoldPlace,
  taskRunDurationSeconds,
} from "../../lib/format";
import { Link } from "../../lib/router";
import { parseFamilyChoice } from "../../lib/modelChoice";
import { contextCompactions, contextRewrites, contextStart } from "../../lib/runContext";
import { t } from "../../i18n";
import { modelChoiceLabel } from "../../components/AgentModelFields";
import { Icon } from "../../components/Icon";
import { ImageThumbs } from "../../components/ImageAttachments";
import { LearningInbox } from "../../components/LearningInbox";
import { failureCode } from "../../components/MessageBlock";
import { PermissionModeName } from "../../components/PermissionModeField";
import { runnerLabel, useRunners } from "../../components/RunnerField";
import { ChoiceRow } from "./ChoiceRow";
import { ClockMetaRow, MetaRow } from "./parts";

/** Kinds whose CLI accepts a model and effort choice. */
const BUILTIN_AGENT_KINDS = new Set(["claude", "codex", "opencode", "agy"]);

/**
 * The run's agent CLI version, with a word when it was outside the range the
 * server was tested with at the run's start.
 */
function agentVersionValue(version: string, compat: AgentCompat | undefined): string {
  if (compat === "new") return t("taskDetail.run.agentVersionNewer", { version });
  if (compat === "old") return t("taskDetail.run.agentVersionOlder", { version });
  return version;
}

function usageInput(usage: Usage): number | undefined {
  return usage.input ?? usage.input_tokens;
}

function usageOutput(usage: Usage): number | undefined {
  return usage.output ?? usage.output_tokens;
}

export function ArtifactsPanel({ artifacts }: { artifacts: ArtifactSummary[] }): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">
        {t("taskDetail.artifacts.title")}
        <span className="rail-panel__count tabular">{formatNumber(artifacts.length)}</span>
      </h2>
      <ul className="rail-artifact-list">
        {artifacts.map((artifact) => (
          <li key={artifact.id}>
            <Link
              to={`/artifacts/${encodeURIComponent(artifact.id)}`}
              className="rail-artifact"
              title={artifact.description || artifact.title}
            >
              <span className="rail-artifact__type">
                {artifactTypeLabel(artifact.type)}
              </span>
              <span className="rail-artifact__title">{artifact.title}</span>
              <span className="rail-artifact__version mono">
                {t("taskDetail.artifacts.version", { version: artifact.version })}
              </span>
              <Icon name="chevron-right" size={12} />
            </Link>
          </li>
        ))}
      </ul>
      <p className="rail-panel__empty">{t("taskDetail.artifacts.note")}</p>
    </section>
  );
}

export function ImagesPanel({ images }: { images: ImageRef[] }): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">
        {t("taskDetail.images.title")}
        <span className="rail-panel__count tabular">{formatNumber(images.length)}</span>
      </h2>
      <ImageThumbs className="rail-images" images={images} label={t("taskDetail.images.label")} />
      <p className="rail-panel__empty">{t("taskDetail.images.note")}</p>
    </section>
  );
}

export function ReferencedPanel({ refs }: { refs: ArtifactRef[] }): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">
        {t("taskDetail.referenced.title")}
        <span className="rail-panel__count tabular">{formatNumber(refs.length)}</span>
      </h2>
      <ul className="rail-artifact-list">
        {refs.map((ref) => (
          <li key={ref.id}>
            <Link
              to={`/artifacts/${encodeURIComponent(ref.id)}`}
              className="rail-artifact rail-artifact--ref"
              title={ref.title}
            >
              <span className="rail-artifact__type">{artifactTypeLabel(ref.type)}</span>
              <span className="rail-artifact__title">{ref.title}</span>
              <Icon name="chevron-right" size={12} />
            </Link>
          </li>
        ))}
      </ul>
      <p className="rail-panel__empty">{t("taskDetail.referenced.note")}</p>
    </section>
  );
}

/**
 * The run: when, how long, what it cost, how it ended, and its identifiers.
 * Its relative times read the clock row by row; the panel renders only when
 * the task changes.
 */
export const RunPanel = memo(function RunPanel({ task }: { task: Task }): ReactNode {
  const runUsage = task.run?.usage;
  // What the agent reports, else the exact version the run was started with.
  const ranModel = runUsage?.model || task.run?.agent_model;
  const usage = task.usage;
  const cost = usage?.cost_usd ?? runUsage?.cost_usd;
  const usageIn = usage ? usage.input_tokens : runUsage ? usageInput(runUsage) : undefined;
  const usageOut = usage ? usage.output_tokens : runUsage ? usageOutput(runUsage) : undefined;
  const breakdown = usage?.breakdown ?? [];
  const context = task.run?.context;
  const failure =
    task.status === "failed" && task.error && task.error !== "stopped" ? task.error : "";
  const failedCode = failureCode(failure);
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">{t("taskDetail.run.title")}</h2>
      {task.run ? (
        <>
          <div className="meta-list">
            <MetaRow
              label={t("taskDetail.run.started")}
              value={formatDateTime(task.run.started_at)}
              mono={false}
            />
            {task.finished_at ? (
              <ClockMetaRow
                label={t("taskDetail.run.finished")}
                value={(now) =>
                  t("taskDetail.run.finishedValue", {
                    relative: formatRelative(task.finished_at, now),
                    date: formatDateTime(task.finished_at),
                  })
                }
                mono={false}
              />
            ) : null}
            <ClockMetaRow
              label={t("taskDetail.run.lastActivity")}
              value={(now) => formatRelative(task.run?.last_activity_at, now)}
              mono={false}
            />
            <ClockMetaRow
              label={t("taskDetail.run.duration")}
              value={(now) => formatDurationSeconds(taskRunDurationSeconds(task, now))}
              mono={false}
            />
            {cost !== undefined ? (
              <MetaRow label={t("taskDetail.run.cost")} value={formatCost(cost)} mono={false} />
            ) : null}
            {usageIn !== undefined || usageOut !== undefined ? (
              <MetaRow
                label={t("taskDetail.run.tokens")}
                value={t("taskDetail.run.tokensValue", {
                  input: formatTokenCount(usageIn),
                  output: formatTokenCount(usageOut),
                })}
                mono={false}
              />
            ) : null}
            {breakdown.length > 1 ? (
              <div className="usage-breakdown">
                <span className="usage-breakdown__title">{t("taskDetail.run.costBreakdown")}</span>
                <ul className="usage-breakdown__list">
                  {breakdown.map((part, index) => (
                    <li
                      key={`${part.agent_kind}:${part.agent_account ?? ""}:${part.model ?? ""}:${index}`}
                      className="usage-breakdown__row"
                    >
                      <span className="usage-breakdown__name" title={part.label}>
                        {part.label}
                      </span>
                      <span className="usage-breakdown__cost tabular">{formatCost(part.cost_usd)}</span>
                    </li>
                  ))}
                </ul>
              </div>
            ) : null}
            {context ? (
              <>
                <MetaRow label={t("taskDetail.run.contextStart")} value={contextStart(context)} mono={false} />
                <MetaRow
                  label={t("taskDetail.run.contextPeak")}
                  value={formatTokenCount(context.peak_tokens)}
                  mono={false}
                />
                <MetaRow
                  label={t("taskDetail.run.compactions")}
                  value={contextCompactions(context)}
                  mono={false}
                />
                <MetaRow
                  label={t("taskDetail.run.cacheRewrites")}
                  value={contextRewrites(context)}
                  mono={false}
                />
              </>
            ) : null}
            {ranModel ? <MetaRow label={t("taskDetail.field.model")} value={ranModel} /> : null}
            <MetaRow
              label={t("taskDetail.run.attempt")}
              value={t("taskDetail.run.attemptValue", {
                attempt: formatNumber(task.run.attempt),
                resumed: task.run.resumed ? "yes" : "no",
              })}
              mono={false}
            />
            {task.run.agent_version ? (
              <MetaRow
                label={t("taskDetail.run.agentVersion")}
                value={agentVersionValue(task.run.agent_version, task.run.agent_compat)}
              />
            ) : null}
            {task.run.permission_mode ? (
              <div className="meta-row">
                <span className="meta-row__label">{t("taskDetail.field.permissions")}</span>
                <span className="meta-row__value">
                  <PermissionModeName mode={task.run.permission_mode} className="meta-row__text" sandboxed={Boolean(task.run.sandbox)} />
                </span>
              </div>
            ) : null}
            {failure ? <MetaRow label={t("taskDetail.run.failure")} value={failure} copy /> : null}
            {task.run.exit_reason && task.run.exit_reason !== failedCode ? (
              <MetaRow label={t("taskDetail.run.exitReason")} value={task.run.exit_reason} />
            ) : null}
          </div>
          <details className="rail-ids">
            <summary className="rail-ids__summary">
              <Icon name="chevron-right" size={12} className="rail-ids__chevron" />
              {t("taskDetail.ids.title")}
              <span className="rail-ids__hint">{t("taskDetail.ids.hint")}</span>
            </summary>
            <div className="meta-list">
              <MetaRow label={t("taskDetail.ids.run")} value={task.run.id} copy />
              <MetaRow label={t("taskDetail.ids.workspace")} value={task.run.workspace_id} copy />
              <MetaRow label={t("taskDetail.ids.pane")} value={task.run.pane_id} copy />
              <MetaRow label={t("taskDetail.ids.agentSession")} value={task.run.agent_session_id} copy />
              <MetaRow label={t("taskDetail.ids.transcript")} value={task.run.transcript_path} copy />
              {task.run.herdr_session === HOST_SESSION ? (
                <MetaRow label={t("taskDetail.ids.runtime")} value={t("taskDetail.ids.builtInHost")} />
              ) : (
                <MetaRow label={t("taskDetail.ids.session")} value={task.run.herdr_session} copy />
              )}
              {task.parent_id ? (
                <MetaRow
                  label={
                    task.subtask_key ? t("taskDetail.relation.delegatedBy") : t("taskDetail.relation.parent")
                  }
                  value={task.parent_id}
                  copy
                />
              ) : null}
              {task.depends_on ? (
                <MetaRow label={t("taskDetail.relation.waitsFor")} value={task.depends_on} copy />
              ) : null}
            </div>
          </details>
        </>
      ) : (
        <>
          {task.status === "queued" ? (
            <div className="meta-list">
              <ClockMetaRow
                label={t("taskDetail.queue.queuedFor")}
                value={(now) => elapsedForTask(task, now)}
                mono={false}
              />
              {task.queue_position ? (
                <MetaRow
                  label={t("taskDetail.queue.positionLabel")}
                  value={t("taskDetail.queue.position", { position: formatNumber(task.queue_position) })}
                  mono={false}
                />
              ) : null}
              {task.queue_hold ? (
                <HeldUntilRow hold={task.queue_hold} />
              ) : null}
              {task.queue_hold?.window ? (
                <MetaRow
                  label={t("taskDetail.queue.heldLimit")}
                  value={task.queue_hold.window}
                  mono={false}
                />
              ) : null}
              {task.queue_hold && (task.queue_hold.runner || task.queue_hold.pool) ? (
                <HoldPlaceRow hold={task.queue_hold} />
              ) : null}
            </div>
          ) : null}
          <p className="rail-panel__empty">{t("taskDetail.run.none")}</p>
        </>
      )}
    </section>
  );
});

/** Until when the queue holds the task; a reset time reads as a day once it is not today. */
function HeldUntilRow({ hold }: { hold: QueueHold }): ReactNode {
  const label = t("taskDetail.queue.held");
  if (hold.reason === "memory_pressure") {
    return <MetaRow label={label} value={t("taskDetail.queue.heldUntilMemory")} mono={false} />;
  }
  const resetsAt = hold.resets_at;
  if (!resetsAt) {
    return <MetaRow label={label} value={t("taskDetail.queue.heldUntilUsage")} mono={false} />;
  }
  return (
    <ClockMetaRow
      label={label}
      value={(now) => t("taskDetail.queue.heldUntil", { time: formatResetTime(resetsAt, now) })}
      mono={false}
    />
  );
}

/** Where a hold applies: the runner held, or every runner of the pool. */
function HoldPlaceRow({ hold }: { hold: QueueHold }): ReactNode {
  const runners = useRunners();
  const place = queueHoldPlace(hold, hold.runner ? runnerLabel(runners, hold.runner) : undefined);
  return (
    <MetaRow
      label={t("taskDetail.queue.heldOn")}
      value={place ? t("taskDetail.queue.heldOnValue", place) : undefined}
      mono={false}
    />
  );
}

export function LearningsPanel({
  learnings,
  onChanged,
}: {
  learnings: Learning[];
  onChanged: () => void;
}): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">
        {t("taskDetail.learnings.title")}
        <span className="rail-panel__count tabular">{formatNumber(learnings.length)}</span>
      </h2>
      <p className="rail-panel__empty">{t("taskDetail.learnings.note")}</p>
      <LearningInbox
        learnings={learnings}
        onChanged={onChanged}
      />
    </section>
  );
}

/** The task itself: where it runs, with what, and where it came from. */
export const TaskInfoPanel = memo(function TaskInfoPanel({
  task,
  messageCount,
  runWorktree,
  rubricSigned,
  rubricTotal,
  schedule,
  trigger,
}: {
  task: Task;
  messageCount: number;
  runWorktree: string | undefined;
  rubricSigned: number;
  rubricTotal: number;
  schedule: { id: string; name: string } | undefined;
  trigger: { id: string; name: string } | undefined;
}): ReactNode {
  return (
    <section className="rail-panel">
      <h2 className="rail-panel__title">{t("taskDetail.info.title")}</h2>
      <div className="meta-list">
        <MetaRow label={t("taskDetail.info.repo")} value={task.repo_path} copy />
        <MetaRow label={t("taskDetail.info.agent")} value={agentLabel(task.agent_kind)} mono={false} />
        {task.agent_account ? (
          <MetaRow
            label={t("taskDetail.info.claudeAccount")}
            value={
              task.agent_config_dir ||
              t("taskDetail.info.claudeAccountConfigLess", { account: task.agent_account })
            }
            mono={Boolean(task.agent_config_dir)}
          />
        ) : null}
        {task.agent_model || task.agent_effort || BUILTIN_AGENT_KINDS.has(task.agent_kind) ? (
          <>
            <MetaRow
              label={t("taskDetail.field.model")}
              value={modelChoiceLabel(task.agent_model) || t("taskDetail.info.agentDefault")}
              mono={Boolean(task.agent_model) && !parseFamilyChoice(task.agent_model)}
            />
            <MetaRow
              label={t("taskDetail.info.effort")}
              value={task.agent_effort || t("taskDetail.info.agentDefault")}
              mono={false}
            />
            {task.choice ? <ChoiceRow choice={task.choice} /> : null}
          </>
        ) : null}
        {task.permission_mode ? (
          <div className="meta-row">
            <span className="meta-row__label">{t("taskDetail.field.permissions")}</span>
            <span className="meta-row__value">
              <PermissionModeName mode={task.permission_mode} className="meta-row__text" sandboxed={task.sandbox_state === "sandbox"} />
            </span>
          </div>
        ) : null}
        <MetaRow
          label={t("taskDetail.info.platformCore")}
          value={
            task.platform_core
              ? task.agent_kind === "claude"
                ? t("taskDetail.info.platformCoreSystem")
                : task.agent_kind === "codex"
                  ? t("taskDetail.info.platformCoreCodex")
                  : task.agent_kind === "opencode"
                    ? t("taskDetail.info.platformCoreOpenCode")
                    : t("taskDetail.info.platformCoreBrief")
              : t("taskDetail.info.platformCoreContext")
          }
          mono={false}
        />
        <MetaRow
          label={t("taskDetail.info.compactionWindow")}
          value={
            task.autocompact_tokens
              ? t("taskDetail.info.compactionWindowValue", {
                  tokens: formatTokenCount(task.autocompact_tokens),
                })
              : t("taskDetail.info.compactionWindowDefault")
          }
          mono={false}
        />
        <MetaRow
          label={t("taskDetail.field.checkout")}
          value={
            runWorktree
              ? t("taskDetail.info.checkoutWorktree")
              : task.worktree
                ? t("taskDetail.info.checkoutWorktreeOnStart")
                : task.run?.checkout_branch
                  ? t("taskDetail.info.checkoutRepoOn", { branch: task.run.checkout_branch })
                  : t("taskDetail.info.checkoutRepo")
          }
          mono={false}
        />
        <MetaRow
          label={t("taskDetail.info.messages")}
          value={formatNumber(task.stats?.messages ?? messageCount)}
          mono={false}
        />
        {rubricTotal ? (
          <MetaRow
            label={t("taskDetail.info.definitionOfDone")}
            value={t("taskDetail.info.definitionOfDoneValue", {
              signed: rubricSigned,
              total: rubricTotal,
            })}
            mono={false}
          />
        ) : null}
        {schedule ? (
          <div className="meta-row">
            <span className="meta-row__label">{t("taskDetail.info.schedule")}</span>
            <span className="meta-row__value">
              <Link
                className="meta-row__link"
                to={`/automations?schedule=${encodeURIComponent(schedule.id)}`}
                title={t("taskDetail.info.scheduleTitle", { name: schedule.name })}
              >
                <span className="meta-row__text">{schedule.name}</span>
              </Link>
            </span>
          </div>
        ) : null}
        {trigger ? (
          <div className="meta-row">
            <span className="meta-row__label">{t("taskDetail.info.trigger")}</span>
            <span className="meta-row__value">
              <Link
                className="meta-row__link"
                to={`/automations?trigger=${encodeURIComponent(trigger.id)}`}
                title={t("taskDetail.info.triggerTitle", { name: trigger.name })}
              >
                <span className="meta-row__text">{trigger.name}</span>
              </Link>
            </span>
          </div>
        ) : null}
        <MetaRow label={t("taskDetail.info.created")} value={formatDateTime(task.created_at)} mono={false} />
        <ClockMetaRow
          label={t("taskDetail.info.updated")}
          value={(now) => formatRelative(task.updated_at, now)}
          mono={false}
        />
        <MetaRow label={t("taskDetail.info.taskId")} value={task.id} copy />
      </div>
    </section>
  );
});
