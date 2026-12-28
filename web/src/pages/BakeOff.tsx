import { useViewer, canOperate } from "../lib/viewer";
import { useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  closeBakeOff,
  errorMessage,
  getBakeOff,
  getTaskDiff,
  keepBakeOff,
  type BakeOffContender,
  type BakeOffView,
  type CheckRun,
  type DiffResult,
  type ServerEvent,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useServerEvents } from "../lib/serverEvents";
import { serverText, t, tRich } from "../i18n";
import { BAKE_OFFS_HREF } from "../lib/bakeOffs";
import { useModules } from "../lib/modules";
import { Link } from "../lib/router";
import { contextRewrites, contextStart } from "../lib/runContext";
import {
  formatCost,
  formatDateTime,
  formatDurationSeconds,
  formatNumber,
  formatTokenCount,
  shortPath,
  statusLabel,
} from "../lib/format";
import { AgentBadge } from "../components/AgentBadge";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { DiffBlock } from "../components/DiffBlock";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { Markdown } from "../components/Markdown";
import { PanelTabs, Tab } from "../components/PanelTabs";
import { QueueHoldChip } from "../components/QueueHoldChip";
import { SkeletonRows } from "../components/Skeleton";
import { StatusPill } from "../components/StatusPill";
import { Button } from "@astryxdesign/core/Button";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { PageTitle } from "../components/PageHelp";

/** A contender's name in the panel's language: kind, model, effort and account. */
function contenderName(contender: BakeOffContender): string {
  return serverText(contender.label_msg, contender.label);
}

/** Contender events refresh the comparison at most this often. */
const REFRESH_THROTTLE_MS = 1_500;

const TERMINAL = new Set(["done", "failed", "stopped"]);
const LIVE = new Set(["starting", "running", "needs_input"]);

/**
 * The comparison of one bake-off: one brief, two or three contenders side by
 * side (stacked behind tabs on a phone). Keeping one or closing without a
 * winner is the human's call.
 */
export function BakeOff({ id, pollMs }: { id: string; pollMs: number }): ReactNode {
  const operates = canOperate(useViewer().role);
  // The list is a section of the module; without it the contenders' tasks are.
  const listed = useModules().on("bake_offs");
  const back = listed ? BAKE_OFFS_HREF : "/tasks";
  const [refreshKey, setRefreshKey] = useState(0);
  const api = useApi((signal) => getBakeOff(id, signal), [id, refreshKey], { pollMs });
  const view = api.data;

  // Refetch on state events about a contender, throttled: a running agent
  // emits a frame per message (the conversation's business, not this page's),
  // and each refetch reads every contender's diff.
  const timer = useRef<number | undefined>(undefined);
  const contenderIds = useMemo(() => new Set(view?.task_ids ?? []), [view?.task_ids]);
  useServerEvents((event: ServerEvent) => {
    const stateEvent =
      event.type.startsWith("task.") ||
      event.type.startsWith("run.") ||
      event.type === "check.updated" ||
      event.type === "bake_off.ready";
    const relevant =
      event.type === "resync" ||
      (stateEvent && event.task_id !== undefined && contenderIds.has(event.task_id));
    if (!relevant || timer.current !== undefined) return;
    timer.current = window.setTimeout(() => {
      timer.current = undefined;
      setRefreshKey((value) => value + 1);
    }, REFRESH_THROTTLE_MS);
  });
  useEffect(() => () => window.clearTimeout(timer.current), []);

  const [active, setActive] = useState(0);
  const [keeping, setKeeping] = useState<BakeOffContender | null>(null);
  const [closing, setClosing] = useState(false);

  if (!view) {
    if (api.error) {
      return (
        <section className="page page--bake-off">
          <EmptyState
            title={t("bakeOff.error.title")}
            body={errorMessage(api.error)}
            action={
              <Button href={back} label={listed ? t("bakeOff.back") : t("bakeOff.error.goToTasks")} size="sm" />
            }
          />
        </section>
      );
    }
    return (
      <section className="page page--bake-off" aria-busy="true">
        <SkeletonRows rows={6} />
      </section>
    );
  }

  const kept = view.contenders.find((c) => c.task_id === view.kept_task_id);
  const closed = Boolean(view.decision?.closed || (view.decision && !view.kept_task_id));
  const columns = view.contenders.length;
  const current = Math.min(active, columns - 1);

  return (
    <section className="page page--bake-off">
      <header className="page__header bake-off__header">
        <Link
          to={back}
          className="detail-back"
          aria-label={listed ? t("bakeOff.back") : t("bakeOff.error.goToTasks")}
          title={listed ? t("bakeOff.back") : t("bakeOff.error.goToTasks")}
        >
          <Icon name="arrow-left" size={15} />
        </Link>
        <div className="bake-off__heading">
          <PageTitle topic="bake-off">{view.title}</PageTitle>
          <p className="page__subtitle">
            {tRich("bakeOff.subtitle", {
              count: columns,
              path: <span title={view.repo_path}>{shortPath(view.repo_path)}</span>,
              started: formatDateTime(view.created_at),
            })}
          </p>
        </div>
      </header>

      <div className="bake-off__decision" data-kept={Boolean(kept)} data-closed={closed}>
        {closed ? (
          <>
            <Icon name="close" size={14} />
            <span className="bake-off__decision-copy" role="status">
              {tRich("bakeOff.decision.closed", {
                strong: (chunks) => <strong>{chunks}</strong>,
                hasDate: view.decision?.decided_at ? "yes" : "no",
                date: view.decision?.decided_at ? formatDateTime(view.decision.decided_at) : "",
              })}
            </span>
          </>
        ) : kept ? (
          <>
            <Icon name="check" size={14} />
            <span className="bake-off__decision-copy" role="status">
              {tRich("bakeOff.decision.kept", {
                strong: (chunks) => <strong>{chunks}</strong>,
                label: contenderName(kept),
                merged: view.decision?.merged ? "yes" : "no",
                branch: view.decision?.branch ?? t("bakeOff.decision.itsBranch"),
                keptBranch: view.decision?.branch ?? "",
                base: view.decision?.base_branch ?? t("bakeOff.decision.baseBranch"),
                hasDate: view.kept_at ? "yes" : "no",
                date: view.kept_at ? formatDateTime(view.kept_at) : "",
              })}
            </span>
          </>
        ) : (
          <>
            <Icon name="info" size={14} />
            <span className="bake-off__decision-copy" role="status">
              {t("bakeOff.decision.pending")}
            </span>
            {operates ? (
              <Button
                label={t("bakeOff.close.action")}
                variant="destructive"
                size="sm"
                icon={<Icon name="close" size={13} />}
                className="bake-off__close"
                onClick={() => setClosing(true)}
              />
            ) : null}
          </>
        )}
      </div>

      <details className="bake-off__brief">
        <summary>
          <Icon name="chevron-right" size={12} className="bake-off__brief-chevron" />
          {t("bakeOff.brief")}
        </summary>
        <pre className="bake-off__prompt">{view.prompt}</pre>
      </details>

      <PanelTabs
        label={t("bakeOff.tabs.label")}
        className="bake-off__tabs"
        value={String(current)}
        onChange={(value) => setActive(Number(value))}
      >
        {view.contenders.map((c, index) => (
          <Tab
            key={c.task_id}
            value={String(index)}
            id={`bake-off-tab-${index}`}
            panelId={`bake-off-col-${index}`}
            label={t("bakeOff.tab.label", {
              agent: c.task?.agent_kind ?? t("bakeOff.tab.deleted"),
              kept: c.task_id === view.kept_task_id ? "yes" : "no",
            })}
            icon={
              c.task ? (
                <span className="lamp segment-lamp" data-status={c.task.status} aria-hidden="true" />
              ) : undefined
            }
          />
        ))}
      </PanelTabs>

      <div className="bake-off__grid" style={{ ["--bake-off-cols" as string]: String(columns) }}>
        {view.contenders.map((c, index) => (
          <ContenderColumn
            key={c.task_id}
            index={index}
            contender={c}
            view={view}
            active={index === current}
            onKeep={() => setKeeping(c)}
          />
        ))}
      </div>

      {keeping ? (
        <KeepDialog
          view={view}
          contender={keeping}
          onClose={() => setKeeping(null)}
          onKept={(next) => {
            api.setData(next);
            setKeeping(null);
          }}
        />
      ) : null}
      {closing ? (
        <CloseDialog
          view={view}
          open
          onClose={() => setClosing(false)}
          onClosed={(next) => {
            api.setData(next);
            setClosing(false);
          }}
        />
      ) : null}
    </section>
  );
}

function ContenderColumn({
  index,
  contender: c,
  view,
  active,
  onKeep,
}: {
  index: number;
  contender: BakeOffContender;
  view: BakeOffView;
  active: boolean;
  onKeep: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const task = c.task;
  const keptHere = view.kept_task_id === c.task_id;
  const discard = view.decision?.discarded.find((d) => d.task_id === c.task_id);
  const canKeep = !view.decision && !view.kept_task_id && task && task.status !== "queued";

  return (
    <article
      id={`bake-off-col-${index}`}
      className="bake-off__col panel"
      role="tabpanel"
      aria-labelledby={`bake-off-tab-${index}`}
      data-active={active}
      data-kept={keptHere}
      data-discarded={Boolean(discard)}
    >
      <header className="bake-off__col-head">
        {task ? <AgentBadge kind={task.agent_kind} label={contenderName(c)} /> : <span className="bake-off__deleted">{t("bakeOff.column.deleted")}</span>}
        <div className="bake-off__col-state">
          {task ? <StatusPill status={task.status} /> : null}
          {task?.status === "queued" && task.queue_hold ? <QueueHoldChip hold={task.queue_hold} /> : null}
          {task?.status === "queued" && !task.queue_hold && task.queue_position ? (
            <span className="bake-off__note">{t("bakeOff.column.queued", { position: task.queue_position })}</span>
          ) : null}
          {keptHere ? <span className="bake-off__tag">{t("bakeOff.column.kept")}</span> : null}
          {discard ? <span className="bake-off__tag bake-off__tag--muted">{t("bakeOff.column.discarded")}</span> : null}
        </div>
        {task ? (
          <Link to={`/tasks/${encodeURIComponent(task.id)}`} className="bake-off__open">
            {t("bakeOff.column.openTask")}
            <Icon name="arrow-right" size={13} />
          </Link>
        ) : null}
      </header>

      {c.deleted ? (
        <p className="bake-off__empty">{t("bakeOff.column.deletedNote")}</p>
      ) : (
        <>
          <Metrics contender={c} />
          <Changes contender={c} />
          <Checks contender={c} />
          <section className="bake-off__block" aria-label={t("bakeOff.reply.title")}>
            <h3 className="bake-off__block-title">{t("bakeOff.reply.title")}</h3>
            {c.final_reply ? (
              <div className="bake-off__reply" tabIndex={0} aria-label={t("bakeOff.reply.of", { label: contenderName(c) })}>
                <Markdown content={c.final_reply} />
              </div>
            ) : (
              <p className="bake-off__empty">{t("bakeOff.reply.none")}</p>
            )}
          </section>
          {discard?.error ? (
            <p className="bake-off__error" role="alert">
              <Icon name="warning" size={13} />
              {t("bakeOff.column.cleanupFailed", { error: discard.error })}
            </p>
          ) : null}
          {canKeep ? (
            <footer className="bake-off__col-foot">
              {operates ? (
                <Button
                  label={t("bakeOff.column.keep")}
                  variant="primary"
                  icon={<Icon name="check" size={14} />}
                  onClick={onKeep}
                />
              ) : null}
            </footer>
          ) : null}
        </>
      )}
    </article>
  );
}

function Metrics({ contender: c }: { contender: BakeOffContender }): ReactNode {
  const u = c.usage;
  const d = c.durations;
  const started = u.runs > 0;
  return (
    <dl className="bake-off__metrics">
      <div>
        <dt>{t("bakeOff.metrics.cost")}</dt>
        <dd className="tabular">{u.reported ? formatCost(u.cost_usd) : "—"}</dd>
      </div>
      <div>
        <dt>{t("bakeOff.metrics.tokens")}</dt>
        <dd className="tabular">
          {u.reported
            ? t("bakeOff.metrics.tokensValue", {
                input: formatTokenCount(u.input_tokens),
                output: formatTokenCount(u.output_tokens),
              })
            : "—"}
        </dd>
      </div>
      {u.context ? (
        <>
          <div>
            <dt title={t("bakeOff.metrics.contextStartTitle")}>{t("bakeOff.metrics.contextStart")}</dt>
            <dd className="tabular">{contextStart(u.context)}</dd>
          </div>
          <div>
            <dt title={t("bakeOff.metrics.contextPeakTitle")}>{t("bakeOff.metrics.contextPeak")}</dt>
            <dd className="tabular">{formatTokenCount(u.context.peak_tokens)}</dd>
          </div>
          <div>
            <dt>{t("bakeOff.metrics.compactions")}</dt>
            <dd className="tabular">{formatNumber(u.context.compactions)}</dd>
          </div>
          <div>
            <dt title={t("bakeOff.metrics.cacheRewritesTitle")}>{t("bakeOff.metrics.cacheRewrites")}</dt>
            <dd className="tabular">{contextRewrites(u.context)}</dd>
          </div>
        </>
      ) : null}
      <div>
        <dt>{t("bakeOff.metrics.wall")}</dt>
        <dd className="tabular">{started ? formatDurationSeconds(d.wall_seconds) : "—"}</dd>
      </div>
      <div>
        <dt title={t("bakeOff.metrics.activeTitle")}>{t("bakeOff.metrics.active")}</dt>
        <dd className="tabular">{started ? formatDurationSeconds(d.active_seconds) : "—"}</dd>
      </div>
      <div>
        <dt>{t("bakeOff.metrics.waited")}</dt>
        <dd className="tabular">{started ? formatDurationSeconds(d.waiting_seconds) : "—"}</dd>
      </div>
      <div>
        <dt>{t("bakeOff.metrics.queued")}</dt>
        <dd className="tabular">{formatDurationSeconds(d.queued_seconds)}</dd>
      </div>
      {u.runs > 1 ? (
        <div>
          <dt>{t("bakeOff.metrics.runs")}</dt>
          <dd className="tabular">{u.runs}</dd>
        </div>
      ) : null}
    </dl>
  );
}

function Changes({ contender: c }: { contender: BakeOffContender }): ReactNode {
  const [open, setOpen] = useState(false);
  const [diff, setDiff] = useState<DiffResult | null>(null);
  const [error, setError] = useState<string | null>(null);
  const stamp = c.task?.updated_at;

  useEffect(() => {
    if (!open) return;
    const controller = new AbortController();
    setError(null);
    getTaskDiff(c.task_id, controller.signal)
      .then(setDiff)
      .catch((err: unknown) => {
        if (!controller.signal.aborted) setError(errorMessage(err));
      });
    return () => controller.abort();
  }, [open, c.task_id, stamp]);

  const stats = c.diff;
  return (
    <section className="bake-off__block" aria-label={t("bakeOff.changes.title")}>
      <h3 className="bake-off__block-title">
        {t("bakeOff.changes.title")}
        {stats ? (
          <span className="bake-off__diffstat tabular">
            {tRich("bakeOff.changes.stat", {
              additions: <span className="change-file__add">+{stats.additions}</span>,
              deletions: <span className="change-file__del">−{stats.deletions}</span>,
              count: stats.files.length,
            })}
          </span>
        ) : null}
      </h3>
      {stats ? (
        stats.files.length ? (
          <>
            <ul className="change-list bake-off__files">
              {stats.files.map((file) => (
                <li key={file.path} className="change-file" data-status={file.status}>
                  <span className="change-file__status">{file.status}</span>
                  <span className="change-file__path mono" title={file.path}>
                    {file.path}
                  </span>
                  <span className="change-file__stats tabular">
                    {file.binary ? (
                      <span className="change-file__binary">{t("bakeOff.changes.binary")}</span>
                    ) : (
                      <>
                        <span className="change-file__add">+{file.additions}</span>
                        <span className="change-file__del">−{file.deletions}</span>
                      </>
                    )}
                  </span>
                </li>
              ))}
            </ul>
            <Button
              label={open ? t("bakeOff.changes.hideDiff") : t("bakeOff.changes.showDiff")}
              variant="ghost"
              size="sm"
              icon={<Icon name={open ? "chevron-up" : "chevron-down"} size={13} />}
              className="bake-off__diff-toggle"
              aria-expanded={open}
              onClick={() => setOpen((value) => !value)}
            />
            {open ? (
              error ? (
                <p className="bake-off__error" role="alert">
                  <Icon name="warning" size={13} />
                  {error}
                </p>
              ) : diff ? (
                diff.patch ? (
                  <DiffBlock content={diff.patch} />
                ) : (
                  <p className="bake-off__empty">{t("bakeOff.changes.emptyPatch")}</p>
                )
              ) : (
                <SkeletonRows rows={3} height={22} />
              )
            ) : null}
          </>
        ) : (
          <p className="bake-off__empty">{t("bakeOff.changes.none")}</p>
        )
      ) : (
        <p className="bake-off__empty">{c.diff_error ? serverText(c.diff_error_msg, c.diff_error) : t("bakeOff.changes.noDiff")}</p>
      )}
    </section>
  );
}

const CHECK_TONE: Record<string, string> = {
  passed: "done",
  failed: "failed",
  timeout: "failed",
  error: "failed",
  running: "running",
  queued: "queued",
  cancelled: "stopped",
};

function checkStatusLabel(status: string): string {
  switch (status) {
    case "passed":
      return t("bakeOff.checkStatus.passed");
    case "failed":
      return t("bakeOff.checkStatus.failed");
    case "timeout":
      return t("bakeOff.checkStatus.timeout");
    case "error":
      return t("bakeOff.checkStatus.error");
    case "running":
      return t("bakeOff.checkStatus.running");
    case "queued":
      return t("bakeOff.checkStatus.queued");
    case "cancelled":
      return t("bakeOff.checkStatus.cancelled");
    default:
      return status;
  }
}

function Checks({ contender: c }: { contender: BakeOffContender }): ReactNode {
  const task = c.task;
  const checks: CheckRun[] = task?.checks ?? [];
  const rubric = task?.rubric ?? [];
  const rubricChecks = task?.rubric_checks ?? [];
  if (!checks.length && !rubric.length) return null;
  const confirmed = rubricChecks.filter((check) => check.state === "pass").length;
  return (
    <section className="bake-off__block" aria-label={t("bakeOff.checks.label")}>
      <h3 className="bake-off__block-title">{t("bakeOff.checks.title")}</h3>
      {checks.length ? (
        <ul className="bake-off__checks">
          {checks.map((check) => (
            <li key={check.id}>
              <span className="lamp" data-status={CHECK_TONE[check.status] ?? "queued"} aria-hidden="true" />
              <span className="bake-off__check-name">{check.name}</span>
              <span className="bake-off__note">{checkStatusLabel(check.status)}</span>
            </li>
          ))}
        </ul>
      ) : null}
      {rubric.length ? (
        <p className="bake-off__note">
          {t("bakeOff.checks.rubric", { confirmed, total: rubric.length })}
        </p>
      ) : null}
    </section>
  );
}

function KeepDialog({
  view,
  contender,
  onClose,
  onKept,
}: {
  view: BakeOffView;
  contender: BakeOffContender | null;
  onClose: () => void;
  onKept: (view: BakeOffView) => void;
}): ReactNode {
  const hasWorktree = Boolean(contender?.task?.run?.worktree_path);
  const [merge, setMerge] = useState(true);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!contender) return;
    setMerge(hasWorktree);
    setError(null);
    setBusy(false);
  }, [contender, hasWorktree]);

  if (!contender) {
    return <ConfirmDialog open={false} title="" confirmLabel="" onConfirm={() => undefined} onClose={onClose} />;
  }
  const task = contender.task;
  const live = task ? LIVE.has(task.status) : false;
  const rivals = view.contenders.filter((c) => c.task_id !== contender.task_id && !c.deleted);
  const base = task?.run?.base_branch ?? t("bakeOff.decision.baseBranch");

  const submit = async () => {
    setBusy(true);
    setError(null);
    try {
      onKept(await keepBakeOff(view.id, { task_id: contender.task_id, merge }));
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };

  return (
    <ConfirmDialog
      open
      title={t("bakeOff.keep.title", { label: contenderName(contender) })}
      description={t("bakeOff.decideNote")}
      confirmLabel={merge ? t("bakeOff.keep.confirmMerge") : t("bakeOff.keep.confirm")}
      busyLabel={merge ? t("bakeOff.keep.busyMerge") : t("bakeOff.keep.busy")}
      busy={busy}
      error={error}
      onConfirm={() => void submit()}
      onClose={onClose}
    >
      <RadioList
        label={t("bakeOff.keep.choice")}
        isLabelHidden
        size="sm"
        containerClassName="bake-off__keep-choice"
        value={merge ? "merge" : "keep"}
        onChange={(value) => setMerge(value === "merge")}
      >
        <RadioListItem
          value="merge"
          align="first-line"
          isDisabled={!hasWorktree || live}
          label={tRich("bakeOff.keep.merge", {
            branch: task?.run?.branch ? (
              <code>{task.run.branch}</code>
            ) : (
              t("bakeOff.decision.itsBranch")
            ),
            base: <code>{base}</code>,
            live: live ? "yes" : "no",
          })}
        />
        <RadioListItem
          value="keep"
          align="first-line"
          label={t("bakeOff.keep.keepOnly")}
        />
      </RadioList>
      <DiscardEffects contenders={rivals} />
      <p className="bake-off__note">
        {t("bakeOff.keep.note", {
          label: contenderName(contender),
          status: task?.status ?? "",
          statusText: task ? statusLabel(task.status) : t("bakeOff.keep.itsState"),
        })}
      </p>
    </ConfirmDialog>
  );
}

function DiscardEffects({
  contenders,
  all = false,
}: {
  contenders: BakeOffContender[];
  all?: boolean;
}): ReactNode {
  if (!contenders.length) return null;
  return (
    <div className="bake-off__discard-effects">
      <p>{all ? t("bakeOff.discard.all") : t("bakeOff.discard.others")}</p>
      <ul>
        {contenders.map((contender) => {
          const task = contender.task;
          const path = task?.run?.worktree_path;
          const finished = task ? TERMINAL.has(task.status) : true;
          return (
            <li key={contender.task_id}>
              {tRich("bakeOff.discard.item", {
                strong: (chunks) => <strong>{chunks}</strong>,
                code: (chunks) => <code>{chunks}</code>,
                label: contenderName(contender),
                stopped: task && !finished ? "yes" : "no",
                status: task?.status ?? "",
                statusText: task ? statusLabel(task.status) : "",
                hasPath: path ? "yes" : "no",
                path: path ?? "",
                finished: finished ? "yes" : "no",
                hasBranch: task?.run?.branch ? "yes" : "no",
                branch: task?.run?.branch ?? "",
              })}
            </li>
          );
        })}
      </ul>
    </div>
  );
}

function CloseDialog({
  view,
  open,
  onClose,
  onClosed,
}: {
  view: BakeOffView;
  open: boolean;
  onClose: () => void;
  onClosed: (view: BakeOffView) => void;
}): ReactNode {
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  useEffect(() => {
    if (!open) return;
    setError(null);
    setBusy(false);
  }, [open]);

  const submit = async () => {
    setBusy(true);
    setError(null);
    try {
      onClosed(await closeBakeOff(view.id));
    } catch (err) {
      setError(errorMessage(err));
      setBusy(false);
    }
  };

  return (
    <ConfirmDialog
      open={open}
      title={t("bakeOff.close.title")}
      description={t("bakeOff.decideNote")}
      confirmLabel={t("bakeOff.close.action")}
      busyLabel={t("bakeOff.close.busy")}
      tone="danger"
      busy={busy}
      error={error}
      onConfirm={() => void submit()}
      onClose={onClose}
    >
      <DiscardEffects contenders={view.contenders.filter((contender) => !contender.deleted)} all />
      <p className="bake-off__note">
        {t("bakeOff.close.note")}
      </p>
    </ConfirmDialog>
  );
}
