import { Selector } from "@astryxdesign/core/Selector";
import { type ReactNode } from "react";
import { useApi } from "../hooks/useApi";
import { listRunners, type Runner } from "../lib/api";
import { formatList } from "../lib/format";
import { t } from "../i18n";
import { useServerEvents } from "../lib/serverEvents";
import { Icon } from "./Icon";

/*
 * Where tasks run: this server's machine, one remote
 * runner, or a pool of runners (any connected runner carrying the pool's
 * labels, placed by the queue on the one with the most free slots). The field
 * shows only once a runner exists, or when the value already names a
 * runner or a pool, so a single-machine setup never sees it.
 */

/** Where tasks run: this machine, one runner, or a pool of runners. */
export interface RunnerPlacement {
  /** A runner id; "" without runner_pool is this server's machine. */
  runner_id: string;
  /** Any connected runner carrying every label in runner_labels. */
  runner_pool: boolean;
  /** The pool's labels, sorted; [] is any runner. */
  runner_labels: string[];
}

/** This server's machine. */
export const LOCAL_PLACEMENT: RunnerPlacement = { runner_id: "", runner_pool: false, runner_labels: [] };

/** The placement a project or task carries. */
export function placementOf(item: {
  runner_id?: string;
  runner_pool?: boolean;
  runner_labels?: string[];
}): RunnerPlacement {
  if (item.runner_pool && !item.runner_id) {
    return { runner_id: "", runner_pool: true, runner_labels: [...(item.runner_labels ?? [])].sort() };
  }
  return { runner_id: item.runner_id ?? "", runner_pool: false, runner_labels: [] };
}

/** Two placements name the same machine or pool. */
export function samePlacement(a: RunnerPlacement, b: RunnerPlacement): boolean {
  return (
    a.runner_id === b.runner_id &&
    a.runner_pool === b.runner_pool &&
    a.runner_labels.join(",") === b.runner_labels.join(",")
  );
}

/** Whether a placement runs anywhere but this server's machine. */
export function onRunners(placement: RunnerPlacement | undefined): boolean {
  return Boolean(placement && (placement.runner_id || placement.runner_pool));
}

/** A runner carries every label a pool asks for. */
export function carriesLabels(runner: Runner, labels: readonly string[]): boolean {
  const own = runner.labels ?? [];
  return labels.every((label) => own.includes(label));
}

/** The runners a placement may run on: its runner, or every member of its pool. */
export function placementRunners(runners: readonly Runner[], placement: RunnerPlacement): Runner[] {
  if (placement.runner_pool) return runners.filter((runner) => carriesLabels(runner, placement.runner_labels));
  if (placement.runner_id) return runners.filter((runner) => runner.id === placement.runner_id);
  return [];
}

/** A pool in words: "any runner" or its labels, "gpu, macos". */
export function poolName(labels: readonly string[]): string {
  return labels.length ? labels.join(", ") : t("runnerField.anyRunner");
}

/**
 * Runner labels typed as words separated by commas or spaces, lowercased,
 * without repeats, sorted, as the server stores them.
 */
export function parseRunnerLabels(text: string): string[] {
  const out: string[] = [];
  for (const word of text.split(/[\s,]+/)) {
    const label = word.trim().toLowerCase();
    if (label && !out.includes(label)) out.push(label);
  }
  return out.sort();
}

/** The server's label rule: letters, digits, '.', '_' or '-', from a letter or digit, ≤32. */
const LABEL_RULE = /^[a-z0-9][a-z0-9._-]{0,31}$/;

/** The first label that breaks the rule, or the problem with the set; null when fine. */
export function runnerLabelProblem(labels: readonly string[]): string | null {
  const bad = labels.find((label) => !LABEL_RULE.test(label));
  if (bad) return t("runnerField.labels.invalid", { label: bad });
  if (labels.length > 16) return t("runnerField.labels.tooMany", { max: 16 });
  return null;
}

/** The selector's values for this server's machine and for inheriting; runner ids start with rnr_. */
const LOCAL = "local";
const INHERIT = "inherit";
/** A pool's value: this prefix and its labels joined by commas ("pool:" is any runner). */
const POOL = "pool:";

function poolValue(labels: readonly string[]): string {
  return POOL + labels.join(",");
}

const NO_RUNNERS: Runner[] = [];

/**
 * The runners, refreshed when one is added, changes or (dis)connects; null
 * while the first read runs (or while not enabled), and none when it failed.
 */
export function useRunners(enabled = true): Runner[] | null {
  const runners = useApi((signal) => listRunners(signal), [], { enabled });
  useServerEvents((event) => {
    if (event.type === "runner.updated" || event.type === "resync") runners.refresh();
  });
  return runners.data?.runners ?? (runners.error ? NO_RUNNERS : null);
}

/** A runner's name for a badge or a line; the id when the runner is gone. */
export function runnerLabel(runners: Runner[] | null, id: string): string {
  return runners?.find((runner) => runner.id === id)?.name ?? id;
}

/** How many of a pool's runners are connected, for its choice. */
function poolDescription(runners: readonly Runner[], labels: readonly string[]): string {
  const members = runners.filter((runner) => carriesLabels(runner, labels));
  if (!members.length) return t("runnerField.pool.none");
  return t("runnerField.pool.members", {
    connected: members.filter((runner) => runner.connected).length,
    total: members.length,
    names: formatList(members.map((runner) => runner.name), { type: "unit" }),
  });
}

export function RunnerField({
  value,
  onChange,
  label,
  description,
  inheritLabel,
  disabled,
}: {
  /** Where tasks run, or undefined to inherit (inheritLabel). */
  value: RunnerPlacement | undefined;
  onChange: (next: RunnerPlacement | undefined) => void;
  label: string;
  description?: string;
  /** When set, the field offers "inherit" as its first choice under this label. */
  inheritLabel?: string;
  disabled?: boolean;
}): ReactNode {
  const runners = useRunners();
  if (!runners) return null;
  if (runners.length === 0 && !onRunners(value)) return null;

  const labels = [...new Set(runners.flatMap((runner) => runner.labels ?? []))].sort();
  const pools = [
    {
      value: poolValue([]),
      label: t("runnerField.anyFree"),
      description: poolDescription(runners, []),
    },
    ...labels.map((name) => ({
      value: poolValue([name]),
      label: t("runnerField.anyLabelled", { labels: name }),
      description: poolDescription(runners, [name]),
    })),
  ];
  // A pool asking for labels no single choice covers still shows, so saving
  // does not drop it silently.
  if (value?.runner_pool && !pools.some((pool) => pool.value === poolValue(value.runner_labels))) {
    pools.push({
      value: poolValue(value.runner_labels),
      label: t("runnerField.anyLabelled", { labels: value.runner_labels.join(", ") }),
      description: poolDescription(runners, value.runner_labels),
    });
  }
  const machines = runners.map((runner) => ({
    value: runner.id,
    label: runner.connected ? runner.name : t("runnerField.offline", { name: runner.name }),
    description: runner.labels?.length ? runner.labels.join(", ") : undefined,
  }));
  // A value naming a removed runner still shows, so saving does not move it silently.
  if (value?.runner_id && !value.runner_pool && !runners.some((runner) => runner.id === value.runner_id)) {
    machines.push({
      value: value.runner_id,
      label: t("runnerField.missing", { id: value.runner_id }),
      description: undefined,
    });
  }

  const options = [
    ...(inheritLabel ? [{ value: INHERIT, label: inheritLabel }] : []),
    { value: LOCAL, label: t("runnerField.thisMachine") },
    { type: "section" as const, title: t("runnerField.section.pools"), options: pools },
    ...(machines.length
      ? [{ type: "section" as const, title: t("runnerField.section.runners"), options: machines }]
      : []),
  ];

  const selected =
    value === undefined
      ? inheritLabel
        ? INHERIT
        : LOCAL
      : value.runner_pool
        ? poolValue(value.runner_labels)
        : value.runner_id || LOCAL;

  return (
    <Selector
      label={label}
      description={description}
      value={selected}
      onChange={(next) => {
        if (!next) return;
        if (next === INHERIT) onChange(undefined);
        else if (next === LOCAL) onChange(LOCAL_PLACEMENT);
        else if (next.startsWith(POOL)) {
          const pool = next.slice(POOL.length);
          onChange({ runner_id: "", runner_pool: true, runner_labels: pool ? pool.split(",") : [] });
        } else onChange({ runner_id: next, runner_pool: false, runner_labels: [] });
      }}
      isDisabled={disabled}
      options={options}
    />
  );
}

/** The machine a task runs on, beside its folder: the runner's name with its connection lamp. */
export function RunnerChip({ runnerId }: { runnerId: string }): ReactNode {
  const runners = useRunners();
  const runner = runners?.find((item) => item.id === runnerId);
  const name = runnerLabel(runners, runnerId);
  const connected = runner?.connected === true;
  return (
    <span
      className="tag-chip runner-state"
      title={
        connected
          ? t("runnerChip.connected", { name })
          : t("runnerChip.offline", { name })
      }
    >
      <span
        className="lamp"
        data-status={connected ? "running" : undefined}
        data-lit={connected ? "true" : undefined}
        aria-hidden="true"
      />
      {name}
    </span>
  );
}

/**
 * A pooled task the queue has not placed yet: the pool it waits for. No
 * lamp, because no machine is chosen yet; RunnerChip takes over once the
 * queue places it.
 */
export function PoolChip({ labels }: { labels: readonly string[] }): ReactNode {
  const name = poolName(labels);
  return (
    <span
      className="tag-chip runner-state"
      title={t("poolChip.title", { pool: name, labelled: labels.length ? "yes" : "no" })}
    >
      <Icon name="queue" size={12} />
      {labels.length ? name : t("poolChip.any")}
    </span>
  );
}
