import { useCallback, useEffect, useId, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { ErrorText } from "../../components/ErrorText";
import { Icon } from "../../components/Icon";
import { SwitchTaskDialog } from "../../components/SwitchTaskDialog";
import { useApi } from "../../hooks/useApi";
import { toast } from "../../hooks/useToasts";
import { t } from "../../i18n";
import {
  errorMessage, getTask, getTaskSwitchOptions, getThread, handleThread, retryTask, sendTaskMessage, switchTask,
  type LimitStop, type SwitchRecommendation, type Task, type TaskSwitchOptions,
} from "../../lib/api";
import { PlainButton } from "../../lib/astryx";
import { formatPercent, formatResetTime } from "../../lib/format";
import { goOnBy, keepsSession, limitWait, switchInput, type CardedTask, type LimitGroup } from "../../lib/taskCards";
import { ProjectViewerProvider } from "../../lib/viewer";
import { TaskLink } from "./TaskLink";
import { useSettled } from "./useSettled";

/*
 * What to go on with when a usage limit stopped tasks of a thread, above its
 * message box: one suggestion for every task that the same limit stopped.
 *
 * The server says that a limit is the reason (Task.limit_stop) and what it
 * recommends (switch-options). Nothing switches until the person presses a
 * button, and the switch is the one of the task's page: the same endpoint,
 * role and dialog.
 */

/** A task that a limit stopped, as WaitingRequests.tsx follows it. */
export interface Limited extends Pick<Task, "id" | "limit_stop"> {
  task: Task;
  carded: CardedTask;
  setTask: (task: Task) => void;
  refresh: () => void;
}

const WAITS_KEY = "platform.limitWaits";
/** Stops that a person set aside; older ones are long over. */
const MAX_WAITS = 200;

/** The stops this person waits out, kept in this browser. */
export function useLimitWaits(): [waits: readonly string[], set: (stops: readonly string[], wait: boolean) => void] {
  const [waits, setWaits] = useState<readonly string[]>(() => {
    try {
      const saved: unknown = JSON.parse(window.localStorage.getItem(WAITS_KEY) ?? "[]");
      return Array.isArray(saved) ? saved.filter((stop) => typeof stop === "string") : [];
    } catch {
      return [];
    }
  });
  const set = useCallback((stops: readonly string[], wait: boolean) => {
    setWaits((before) => {
      const others = before.filter((stop) => !stops.includes(stop));
      const next = (wait ? [...others, ...stops] : others).slice(-MAX_WAITS);
      try {
        window.localStorage.setItem(WAITS_KEY, JSON.stringify(next));
      } catch {
        // Without storage it holds until the page is closed.
      }
      return next;
    });
  }, []);
  return [waits, set];
}

/** Tells the server that these tasks wait for their reset, so the thread needs the person for them no longer. */
export async function waitInThread(thread: string, tasks: readonly string[]): Promise<void> {
  try {
    const { needs_you: needs } = await getThread(thread);
    for (const { reason, task, handle } of needs ? [needs, ...(needs.others ?? [])] : []) {
      if (reason === "usage_limit" && handle && task && tasks.includes(task.id)) await handleThread(thread, handle);
    }
  } catch {
    // The suggestion is folded all the same; the thread keeps its place in the list.
  }
}

/** "Claude Code (Work) reached its 5-hour limit" */
export const limitTitle = (stop: LimitStop): string =>
  stop.reset
    ? t("agentLimit.title.reset", { account: stop.label })
    : t("agentLimit.title", { account: stop.label, limit: stop.window ? "named" : "none", window: stop.window ?? "" });

function limitMeta({ stop, tasks }: LimitGroup<Limited>, waits: boolean): string {
  const time = stop.resets_at ? formatResetTime(stop.resets_at) : "";
  if (waits) return time ? t("agentLimit.meta.waits", { time }) : t("agentLimit.meta.waitsUnknown");
  const about = tasks.length > 1 ? t("agentLimit.meta.tasks", { count: tasks.length }) : tasks[0].task.title;
  const reset = stop.reset ? "" : time ? t("agentLimit.meta.resets", { time }) : t("agentLimit.meta.resetUnknown");
  return [about, reset].filter(Boolean).join(" · ");
}

/** What is known of the room there, and what it costs. */
function roomNote({ headroom, limit }: SwitchRecommendation): string {
  switch (headroom) {
    case "api_key":
      return t("agentLimit.room.apiKey");
    case "extra_usage":
      return t("agentLimit.room.extraUsage");
    case "crowded":
      return t("agentLimit.room.crowded");
    case "room":
    case "tight":
      return limit ? t("agentLimit.room.left", { percent: formatPercent(limit.percent_left), window: limit.label }) : "";
    default:
      return t("agentLimit.room.unknown");
  }
}

const costsMoney = ({ headroom }: SwitchRecommendation) => headroom === "api_key" || headroom === "extra_usage";

/** What the server recommends. */
function Best({ best }: { best: SwitchRecommendation }): ReactNode {
  return (
    <p className="agent-limit__best">
      <span>{t("agentLimit.best", { account: best.label })}</span>
      <span className="agent-limit__facts" data-costs={costsMoney(best) || undefined}>
        {[best.model_label, best.effort, best.same_agent ? t("agentLimit.sameAgent") : t("agentLimit.otherAgent", { agent: best.kind_label }), roomNote(best)]
          .filter(Boolean).join(" · ")}
      </span>
    </p>
  );
}

/** Why there is no recommendation, and when that changes. */
function NoneNote({ options }: { options: TaskSwitchOptions }): ReactNode {
  const first = options.first_reset;
  return (
    <p className="agent-limit__note">
      {options.none_reason === "none_allowed" ? t("agentLimit.none.allowed") : t("agentLimit.none.room")}
      {first ? ` ${t("agentLimit.none.first", { account: first.label, time: formatResetTime(first.resets_at) })}` : null}
    </p>
  );
}

/** What stays and what does not, before the person decides. */
function keptNote(tasks: readonly Limited[], optionsOf: (id: string) => TaskSwitchOptions | null): string {
  const ran = tasks.filter(({ task }) => task.run).map(({ id }) => optionsOf(id));
  if (!ran.length) return t("agentLimit.kept.queued", { count: tasks.length });
  if (ran.every((options) => options && keepsSession(options))) return t("agentLimit.kept.session");
  return ran.some((options) => options?.subscriptions.some((sub) => sub.keeps_session))
    ? t("agentLimit.kept.mixed")
    : t("agentLimit.kept");
}

type Options = Record<string, TaskSwitchOptions | { error: unknown }>;

/** One limit, the tasks it stopped, and how each can go on. */
export function LimitSuggestion({ group, waits, open, pollMs, onToggle, onWait }: {
  group: LimitGroup<Limited>;
  /** The person chose to wait for the reset. */
  waits: boolean;
  open: boolean;
  pollMs: number;
  onToggle: (key: string) => void;
  onWait: (stops: readonly string[], wait: boolean) => void;
}): ReactNode {
  const { key, stop, tasks } = group;
  const bodyId = useId();
  const titleId = useId();
  const [busy, setBusy] = useState("");
  const [choosing, setChoosing] = useState<Limited | null>(null);
  const [looks, setLooks] = useState(0);

  const { data, loading, refresh } = useApi<Options>(
    async (signal) => Object.fromEntries(await Promise.all(tasks.map(async ({ id }) => {
      try {
        return [id, await getTaskSwitchOptions(id, signal)] as const;
      } catch (error) {
        if (signal.aborted) throw error;
        return [id, { error }] as const;
      }
    }))),
    [open, looks, stop.resets_at, ...tasks.map(({ id, task }) => `${id} ${task.updated_at}`)],
    { enabled: open && !stop.reset, pollMs },
  );

  // The server says when a limit has reset; nothing is sent at that moment.
  useEffect(() => {
    if (stop.reset) return;
    const until = stop.resets_at ? Date.parse(stop.resets_at) - Date.now() + 3_000 : 300_000;
    const timer = window.setTimeout(() => {
      for (const limited of tasks) limited.refresh();
      setLooks((n) => n + 1);
    }, Math.min(Math.max(until, looks ? 60_000 : 1_000), 2 ** 31 - 1));
    return () => window.clearTimeout(timer);
    // The tasks as they are when it fires are not needed: each refresh reads afresh.
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [key, stop.reset, stop.resets_at, looks]);

  const optionsOf = (id: string): TaskSwitchOptions | null => {
    const found = data?.[id];
    return found && !("error" in found) ? found : null;
  };
  const bestOf = (id: string) => optionsOf(id)?.recommended;
  const ready = tasks.filter(({ id }) => bestOf(id));
  const goes = tasks.filter(({ task }) => goOnBy(task));
  // A button that takes another's place cannot be pressed for a moment.
  const settled = useSettled(JSON.stringify([key, tasks.map(({ id }) => [id, bestOf(id)?.label, bestOf(id)?.model])]));
  const off = Boolean(busy) || !settled;

  /** Does one thing to each task that the limit still stops, as it is now. */
  const each = async (name: string, on: readonly Limited[], act: (limited: Limited, now: Task) => Promise<Task>, done: (count: number) => string) => {
    if (busy) return;
    setBusy(name);
    let count = 0;
    for (const limited of on) {
      try {
        // It may work again, or run elsewhere, since this was drawn.
        const now = await getTask(limited.id);
        if (now.limit_stop?.since !== limited.limit_stop?.since) {
          limited.setTask(now);
          toast.info(t("agentLimit.toast.changed", { task: limited.task.title }));
          continue;
        }
        limited.setTask(await act(limited, now));
        count += 1;
      } catch (error) {
        toast.error(t("agentLimit.toast.failed", { task: limited.task.title, error: errorMessage(error) }));
        limited.refresh();
      }
    }
    if (count) toast.success(done(count));
    setBusy("");
  };
  const switchThem = (name: string, on: readonly Limited[]) => {
    const to = new Map(on.map(({ id }) => [id, bestOf(id)]));
    // As the note under the buttons said when one was pressed.
    const keep = new Set(on.map(({ id }) => id).filter((id) => {
      const options = optionsOf(id);
      return options && keepsSession(options);
    }));
    const labels = new Set([...to.values()].map((best) => best?.label));
    void each(name, on, (limited) => switchTask(limited.id, switchInput(to.get(limited.id) as SwitchRecommendation, keep.has(limited.id))), (count) =>
      labels.size === 1
        ? t("agentLimit.toast.switched", { count, account: [...labels][0] ?? "" })
        : t("agentLimit.toast.switchedEach", { count }));
  };
  const goOn = (name: string, on: readonly Limited[]) => void each(name, on, ({ id }, now) =>
    goOnBy(now) === "message" ? sendTaskMessage(id, t("agentLimit.goOn.message"), [], []) : retryTask(id),
  (count) => t("agentLimit.toast.goesOn", { count }));

  const several = tasks.length > 1;
  const queued = tasks.filter(({ limit_stop: at }) => at?.queued).length;

  // Said once when it is the same for every task.
  const first = ready[0] && bestOf(ready[0].id);
  const shared = several && first && ready.length === tasks.length &&
    ready.every(({ id }) => JSON.stringify(bestOf(id)) === JSON.stringify(first)) ? first : null;

  const waitButton = stop.reset || waits ? null : (
    <Button label={t("agentLimit.wait")} size="sm" variant="ghost" isDisabled={Boolean(busy)} onClick={() => onWait(tasks.map(limitWait), true)} />
  );
  const notes = (
    <p className="agent-limit__note">
      {stop.reset ? t("agentLimit.kept.reset") : `${keptNote(tasks, optionsOf)} ${
        queued === tasks.length ? t("agentLimit.wait.queued", { count: queued }) : queued ? t("agentLimit.wait.mixed") : t("agentLimit.wait.stopped")}`}
    </p>
  );

  const row = (limited: Limited): ReactNode => {
    const { id, task, carded } = limited;
    const options = optionsOf(id);
    const best = options?.recommended;
    const failed = data?.[id] && "error" in data[id] ? data[id].error : null;
    const nameId = `${titleId}-${id}`;
    return (
      <li key={id} className="agent-limit__task">
        <p className="agent-limit__name" id={nameId}>
          <TaskLink {...carded} toRequest={task.status === "needs_input"}>
            {task.issue ? <span className="agent-filed__id">{task.issue.identifier}</span> : null}
            <span>{task.title}</span>
          </TaskLink>
          <span className="agent-limit__state">{task.limit_stop?.queued ? t("agentLimit.state.queued") : t("agentLimit.state.stopped")}</span>
        </p>
        {stop.reset || shared ? null : best ? <Best best={best} /> : options ? <NoneNote options={options} /> : failed ? (
          <p className="agent-limit__note" role="alert">
            <ErrorText error={failed} /> <Button label={t("common.retry")} size="sm" variant="ghost" onClick={refresh} />
          </p>
        ) : loading ? <p className="agent-limit__note">{t("agentLimit.loading")}</p> : null}
        <div className="agent-file__buttons" role="group" aria-labelledby={nameId}>
          {stop.reset ? (
            goOnBy(task) ? (
              <Button label={t("agentLimit.goOn")} size="sm" variant={several ? "secondary" : "primary"} isDisabled={off} isLoading={busy === id} onClick={() => goOn(id, [limited])} />
            ) : <TaskLink {...carded} toRequest>{t("agentLimit.goOn.open")}</TaskLink>
          ) : best ? (
            <Button
              label={several ? t("agentLimit.switchThis") : t("agentLimit.switch", { account: best.label })}
              size="sm"
              variant={several ? "secondary" : "primary"}
              isDisabled={off}
              isLoading={busy === id}
              onClick={() => switchThem(id, [limited])}
            />
          ) : null}
          <Button label={t("agentLimit.choose")} size="sm" variant="secondary" isDisabled={off} aria-haspopup="dialog" onClick={() => setChoosing(limited)} />
          {several ? null : waitButton}
        </div>
      </li>
    );
  };

  return (
    <li className="agent-waiting__item" data-open={open || undefined} data-waits={waits || undefined}>
      <div className="agent-waiting__row">
        <PlainButton
          className="agent-waiting__toggle"
          data-request={key}
          aria-expanded={open}
          aria-controls={open ? bodyId : undefined}
          onClick={() => onToggle(key)}
        >
          <span className="lamp" data-status={waits ? "queued" : "needs_input"} data-lit={waits ? undefined : "true"} aria-hidden="true" />
          <span className="agent-waiting__about">
            <span className="agent-waiting__title"><span>{limitTitle(stop)}</span></span>
            <span className="agent-waiting__meta">{limitMeta(group, waits)}</span>
          </span>
          <Icon name={open ? "chevron-down" : "chevron-right"} size={14} />
        </PlainButton>
      </div>
      {open ? (
        <div className="agent-waiting__body agent-limit" id={bodyId}>
          {stop.runner ? <p className="agent-limit__note">{t("agentLimit.remote")}</p> : null}
          {several ? (
            <>
              {shared ? <Best best={shared} /> : null}
              <div className="agent-file__buttons">
                {!stop.reset && ready.length > 1 ? (
                  <Button label={t("agentLimit.switchAll", { count: ready.length })} size="sm" variant="primary" isDisabled={off} isLoading={busy === "all"} onClick={() => switchThem("all", ready)} />
                ) : null}
                {stop.reset && goes.length > 1 ? (
                  <Button label={t("agentLimit.goOnAll", { count: goes.length })} size="sm" variant="primary" isDisabled={off} isLoading={busy === "all"} onClick={() => goOn("all", goes)} />
                ) : null}
                {waitButton}
              </div>
              {notes}
            </>
          ) : null}
          <ul className="agent-limit__tasks" data-several={several || undefined}>{tasks.map(row)}</ul>
          {several ? null : notes}
        </div>
      ) : null}
      {choosing ? (
        <ProjectViewerProvider projectId={choosing.task.project_id}>
          <SwitchTaskDialog
            open
            allowedOnly
            task={choosing.task}
            onClose={() => setChoosing(null)}
            onSwitched={(task) => {
              setChoosing(null);
              choosing.setTask(task);
            }}
          />
        </ProjectViewerProvider>
      ) : null}
    </li>
  );
}
