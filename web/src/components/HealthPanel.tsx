import { useViewer, canOperate, isAdmin } from "../lib/viewer";
import { useReportProblem } from "../lib/reportProblem";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import {
  describeError,
  diagnosticsDownloadUrl,
  getHealthChecks,
  isMockMode,
  runHealthFix,
  type HealthCheck,
  type HealthFix,
  type HealthReport,
  type HealthStatus,
} from "../lib/api";
import { serverText, t, tRich, type MessageKey } from "../i18n";
import { formatDateTime, formatDurationSeconds, formatNumber, formatRelative } from "../lib/format";
import { Link } from "../lib/router";
import { useServerEvents } from "../lib/serverEvents";
import { toast } from "../hooks/useToasts";
import { CopyButton } from "./CopyButton";
import { ErrorDetails, ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";

/** The page's order of the checks' groups, by the catalogue key naming each. */
const GROUPS: readonly { id: string; label: MessageKey }[] = [
  { id: "runtime", label: "health.group.runtime" },
  { id: "agents", label: "health.group.agents" },
  { id: "tools", label: "health.group.tools" },
  { id: "storage", label: "health.group.storage" },
  { id: "security", label: "health.group.security" },
  { id: "container", label: "health.group.container" },
  { id: "outbound", label: "health.group.outbound" },
  { id: "server", label: "health.group.server" },
];

/** A check's lamp: colour means state (DESIGN.md). */
const LAMP: Record<HealthStatus, { status: string; lit: boolean; label: MessageKey }> = {
  ok: { status: "running", lit: true, label: "health.status.ok" },
  info: { status: "stopped", lit: false, label: "health.status.info" },
  warn: { status: "needs_input", lit: true, label: "health.status.warn" },
  fail: { status: "failed", lit: true, label: "health.status.fail" },
};

/** A report older than this is run again when the panel opens. */
const STALE_MS = 5 * 60_000;

/** The words for what the last run found. */
export function healthVerdict(fail: number, warn: number): string {
  if (fail && warn) return t("health.verdict.both", { fail, warn });
  if (fail) return t("health.verdict.fail", { count: fail });
  if (warn) return t("health.verdict.warn", { count: warn });
  return t("health.verdict.clear");
}

/**
 * Settings › Health: the checks `delta-agent doctor` prints, each problem with
 * what it means and its fix, the logs to read and a diagnostics file.
 */
export function HealthPanel({ heading }: { heading: (title: string, tag?: string) => ReactNode }): ReactNode {
  const operates = canOperate(useViewer().role);
  const reportProblem = useReportProblem();
  const [report, setReport] = useState<HealthReport | null>(null);
  const [error, setError] = useState<unknown>(null);
  const [running, setRunning] = useState<"" | "checks" | "deep">("");
  const [busyFix, setBusyFix] = useState("");
  const [showAll, setShowAll] = useState(false);
  const runningRef = useRef(running);
  runningRef.current = running;

  const load = useCallback(async (mode: "cached" | "fresh" | "deep") => {
    if (mode !== "cached") setRunning(mode === "deep" ? "deep" : "checks");
    try {
      const next = await getHealthChecks({ fresh: mode !== "cached", deep: mode === "deep" });
      setReport(next);
      setError(null);
      return next;
    } catch (failure) {
      setError(failure);
      return null;
    } finally {
      if (mode !== "cached") setRunning("");
    }
  }, []);

  // The server's last report shows at once; an old or partial one runs again.
  useEffect(() => {
    let cancelled = false;
    void (async () => {
      const cached = await load("cached");
      if (cancelled || !cached?.available) return;
      const age = Date.now() - Date.parse(cached.generated_at);
      if (!cached.full || !(age < STALE_MS)) void load("fresh");
    })();
    return () => {
      cancelled = true;
    };
  }, [load]);

  // The server's own runs (at start, then half-hourly) land here too.
  useServerEvents((event) => {
    if ((event.type === "health.updated" || event.type === "resync") && !runningRef.current) void load("cached");
  });

  const fix = async (check: HealthCheck, action: string) => {
    if (action === "deep") {
      void load("deep");
      return;
    }
    setBusyFix(check.id);
    try {
      const result = await runHealthFix(action);
      toast.success(result.message ? serverText(result.message_msg, result.message) : t("health.fix.done"));
      await load("fresh");
    } catch (failure) {
      toast.error(describeError(failure).message);
    } finally {
      setBusyFix("");
    }
  };

  // What keeps a task from running comes first.
  const problems = (["fail", "warn"] as const).flatMap(
    (status) => report?.checks.filter((check) => check.status === status) ?? [],
  );
  const summary = report?.summary;
  const tag = !report
    ? undefined
    : report.available
      ? t("health.tag.count", { count: report.checks.length })
      : t("health.tag.unavailable");

  return (
    <section className="settings-panel health" id="health" aria-labelledby="settings-health" aria-busy={Boolean(running)}>
      {heading(t("health.title"), tag)}

      <div className="health__bar">
        <span className="health__verdict" role="status">
          {report?.available && summary ? (
            <>
              <span
                className="lamp"
                data-status={LAMP[summary.status].status}
                data-lit={LAMP[summary.status].lit}
                aria-hidden="true"
              />
              <span>
                <strong>{t(summary.ready ? "health.ready.yes" : "health.ready.no")}</strong>
                <span className="health__when">
                  {" · "}
                  {healthVerdict(summary.fail, summary.warn)}
                  {" · "}
                  {running
                    ? running === "deep"
                      ? t("health.when.probes")
                      : t("health.when.checking")
                    : t("health.when.checked", { when: formatRelative(report.generated_at) })}
                </span>
              </span>
            </>
          ) : running ? (
            <span>{t("health.checking")}</span>
          ) : null}
        </span>
        <span className="health__actions">
          <Button
            label={running === "checks" ? t("health.checking") : t("health.action.check")}
            variant="ghost"
            size="sm"
            icon={<Icon name="retry" size={13} />}
            isDisabled={Boolean(running)}
            onClick={() => void load("fresh")}
          />
          {operates ? (
            <Button
              label={t("health.action.diagnostics")}
              variant="ghost"
              size="sm"
              icon={<Icon name="arrow-down" size={13} />}
              onClick={() => downloadDiagnostics(report)}
            />
          ) : null}
          {reportProblem ? (
            <Button
              label={t("reportProblem.open")}
              variant="ghost"
              size="sm"
              icon={<Icon name="warning" size={13} />}
              onClick={() => reportProblem()}
            />
          ) : null}
        </span>
      </div>

      {error ? (
        <div className="inline-banner inline-banner--error" role="alert">
          <Icon name="warning" size={14} />
          <span className="error-text">
            <strong>{t("health.error.title")}</strong> <ErrorText error={error} />
          </span>
        </div>
      ) : null}

      {!report && !error ? (
        <div className="health__skeleton" aria-hidden="true">
          <Skeleton width="55%" height={14} />
          <Skeleton width="80%" height={11} />
          <Skeleton width="70%" height={11} />
        </div>
      ) : null}

      {report && !report.available ? (
        <p className="settings-note">
          {tRich("health.unavailable", { code: (text) => <code className="code-inline">{text}</code> })}
        </p>
      ) : null}

      {report?.available ? (
        <>
          {summary?.ready ? null : <p className="health__clear">{t("health.ready.no.note")}</p>}
          {problems.length ? (
            <ul className="health__problems" aria-label={t("health.problems")}>
              {problems.map((check) => (
                <li key={check.id}>
                  <CheckCard check={check} busy={busyFix === check.id} running={Boolean(running)} onFix={fix} />
                </li>
              ))}
            </ul>
          ) : (
            <p className="health__clear">{t("health.clear")}</p>
          )}

          <div className="health__all">
            <Button
              label={showAll ? t("health.all.hide") : t("health.all.show", { count: report.checks.length })}
              variant="ghost"
              size="sm"
              icon={<Icon name={showAll ? "chevron-up" : "chevron-down"} size={13} />}
              aria-expanded={showAll}
              onClick={() => setShowAll((value) => !value)}
            />
          </div>
          {showAll ? <AllChecks report={report} busyFix={busyFix} running={Boolean(running)} onFix={fix} /> : null}

          <h3 className="settings-subhead" id="health-logs">
            {t("health.logs.title")}
          </h3>
          <dl className="settings-rows">
            {report.logs.map((log) => {
              const label = serverText(log.label_msg, log.label);
              const note = log.note ? serverText(log.note_msg, log.note) : "";
              return (
                <div className="settings-row" key={log.label}>
                  <dt>{label}</dt>
                  <dd className="settings-row__stack settings-row__stack--wrap">
                    {log.path ? (
                      <>
                        <span className="mono settings-truncate" title={log.path}>
                          {log.path}
                        </span>
                        <CopyButton value={log.path} label={t("health.logs.copy", { log: label })} />
                        <span className="health__meta">
                          {log.exists ? sizeText(log.size ?? 0) : t("health.logs.notWritten")}
                          {note ? ` · ${note}` : ""}
                        </span>
                      </>
                    ) : (
                      <span className="health__meta">{note}</span>
                    )}
                  </dd>
                </div>
              );
            })}
            {report.logs.some((log) => log.path && log.exists) ? (
              <div className="settings-row">
                <dt>{t("health.logs.follow")}</dt>
                <dd className="settings-row__stack">
                  <code className="code-inline">{tailCommand(report)}</code>
                  <CopyButton value={tailCommand(report)} label={t("health.logs.copyFollow")} />
                </dd>
              </div>
            ) : null}
          </dl>

          <h3 className="settings-subhead" id="health-facts">
            {t("health.facts.title")}
          </h3>
          <dl className="settings-rows">
            {report.facts.map((fact) => (
              <div className="settings-row" key={fact.label}>
                <dt>{factLabel(fact.label)}</dt>
                <dd className="settings-row__stack">
                  <span className={fact.path ? "mono settings-truncate" : undefined} title={fact.value}>
                    {serverText(fact.value_msg, fact.value)}
                  </span>
                  {fact.path ? (
                    <CopyButton value={fact.value} label={t("health.facts.copy", { fact: factLabel(fact.label) })} />
                  ) : null}
                </dd>
              </div>
            ))}
          </dl>
          <p className="settings-note">
            {tRich("health.footnote", {
              code: (text) => <code className="code-inline">{text}</code>,
              when: formatDateTime(report.generated_at),
              duration: formatDurationSeconds(Math.max(1, Math.round(report.duration_ms / 1000))),
              full: report.full ? "yes" : "no",
              deep: report.deep ? "yes" : "no",
            })}
          </p>
        </>
      ) : null}
    </section>
  );
}

/** Every check, grouped, problems marked. */
function AllChecks({
  report,
  busyFix,
  running,
  onFix,
}: {
  report: HealthReport;
  busyFix: string;
  running: boolean;
  onFix: (check: HealthCheck, action: string) => void;
}): ReactNode {
  const known = new Set(GROUPS.map((group) => group.id));
  const groups = [
    ...GROUPS.map((group) => ({ id: group.id, label: t(group.label) })),
    ...[...new Set(report.checks.map((check) => check.group))]
      .filter((id) => !known.has(id))
      .map((id) => ({ id, label: id })),
  ];
  return (
    <div className="health__groups">
      {groups.map((group) => {
        const checks = report.checks.filter((check) => check.group === group.id);
        if (!checks.length) return null;
        return (
          <section key={group.id} className="health__group" aria-labelledby={`health-group-${group.id}`}>
            <h3 className="health__group-title" id={`health-group-${group.id}`}>
              {group.label}
            </h3>
            <ul className="health__rows">
              {checks.map((check) =>
                // Problems already have their card above; notes with a fix get one here.
                check.status !== "info" || (!check.fix && !check.explain) ? (
                  <li key={check.id} className="health__row">
                    <StatusLamp status={check.status} />
                    <span className="health__row-text">{serverText(check.summary_msg, check.summary)}</span>
                  </li>
                ) : (
                  <li key={check.id}>
                    <CheckCard check={check} busy={busyFix === check.id} running={running} onFix={onFix} compact />
                  </li>
                ),
              )}
            </ul>
          </section>
        );
      })}
    </div>
  );
}

function StatusLamp({ status }: { status: HealthStatus }): ReactNode {
  const lamp = LAMP[status];
  return (
    <span
      className="lamp health__lamp"
      data-status={lamp.status}
      data-lit={lamp.lit}
      role="img"
      aria-label={t(lamp.label)}
      title={t(lamp.label)}
    />
  );
}

/** One finding: what was found, what it means, and how to fix it. */
export function CheckCard({
  check,
  busy,
  running,
  onFix,
  compact = false,
}: {
  check: HealthCheck;
  busy: boolean;
  running: boolean;
  onFix: (check: HealthCheck, action: string) => void;
  compact?: boolean;
}): ReactNode {
  return (
    <article className="health-check" data-status={check.status} data-compact={compact}>
      <StatusLamp status={check.status} />
      <div className="health-check__body">
        <p className="health-check__title">
          <span className="health-check__name">{serverText(check.title_msg, check.title)}</span>
          <span className="health-check__summary">{serverText(check.summary_msg, check.summary)}</span>
        </p>
        {check.explain ? (
          <p className="health-check__explain">{serverText(check.explain_msg, check.explain)}</p>
        ) : null}
        {check.detail ? <ErrorDetails detail={check.detail} /> : null}
        {check.fix ? <FixRow check={check} fix={check.fix} busy={busy} running={running} onFix={onFix} /> : null}
      </div>
    </article>
  );
}

function FixRow({
  check,
  fix,
  busy,
  running,
  onFix,
}: {
  check: HealthCheck;
  fix: HealthFix;
  busy: boolean;
  running: boolean;
  onFix: (check: HealthCheck, action: string) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  return (
    <div className="health-fix">
      <p className="health-fix__text">
        <span className="health-fix__label">{t("health.fix.label")}</span>
        {serverText(fix.text_msg, fix.text).replace(/\.$/, "")}.
      </p>
      <div className="health-fix__actions">
        {fix.action && (admin || fix.action === "deep") ? (
          <Button
            label={
              busy
                ? t("health.fix.working")
                : fix.action_label
                  ? serverText(fix.action_label_msg, fix.action_label)
                  : t("health.fix.default")
            }
            size="sm"
            variant="primary"
            isDisabled={busy || running}
            onClick={() => onFix(check, fix.action!)}
          />
        ) : null}
        {fix.link ? (
          <Link to={fix.link} className="health-fix__link">
            {fix.link_label
              ? t("health.fix.open", { place: serverText(fix.link_label_msg, fix.link_label) })
              : t("health.fix.openPlain")}
          </Link>
        ) : null}
        {fix.url ? (
          <a href={fix.url} target="_blank" rel="noreferrer noopener" className="health-fix__link">
            {fix.url_label ? serverText(fix.url_label_msg, fix.url_label) : fix.url}
          </a>
        ) : null}
        {fix.command ? (
          <span className="health-fix__command">
            <code className="code-inline">{fix.command}</code>
            <CopyButton value={fix.command} label={t("health.fix.copy")} />
          </span>
        ) : null}
      </div>
    </div>
  );
}

/**
 * The facts the server reports, by the label it sends (reportFacts in
 * cmd/delta-agent/doctor_checks.go, and the API's uptime). A label this build
 * does not know shows as the server sent it.
 */
const FACT_LABELS: Record<string, MessageKey> = {
  network: "health.fact.network",
  outbound: "health.fact.outbound",
  integrations: "health.fact.integrations",
  version: "health.fact.version",
  config: "health.fact.config",
  data: "health.fact.data",
  database: "health.fact.database",
  schema: "health.fact.schema",
  backend: "health.fact.backend",
  "herdr session": "health.fact.herdrSession",
  remote: "health.fact.remote",
  auth: "health.fact.auth",
  secrets: "health.fact.secrets",
  container: "health.fact.container",
  os: "health.fact.os",
  socket: "health.fact.socket",
  "host state": "health.fact.hostState",
  "socket state": "health.fact.socketState",
  uptime: "health.fact.uptime",
  ui: "health.fact.ui",
  pid: "health.fact.pid",
};

function factLabel(label: string): string {
  const key = Object.hasOwn(FACT_LABELS, label) ? FACT_LABELS[label] : undefined;
  return key ? t(key) : label.charAt(0).toUpperCase() + label.slice(1);
}

/** A file size in binary units; the number follows the format locale. */
function sizeText(bytes: number): string {
  const one = { maximumFractionDigits: 1 };
  if (bytes >= 1 << 30) return `${formatNumber(bytes / (1 << 30), one)} GiB`;
  if (bytes >= 1 << 20) return `${formatNumber(bytes / (1 << 20), one)} MiB`;
  if (bytes >= 1 << 10) return `${formatNumber(Math.round(bytes / (1 << 10)))} KiB`;
  return `${formatNumber(bytes)} B`;
}

/** A command that follows every log the server knows. */
function tailCommand(report: HealthReport): string {
  const paths = report.logs.filter((log) => log.path && log.exists).map((log) => shellQuote(log.path));
  return `tail -F ${paths.join(" ")}`;
}

function shellQuote(value: string): string {
  return /^[\w@%+=:,./-]+$/.test(value) ? value : `'${value.replace(/'/g, `'\\''`)}'`;
}

/**
 * Saves the diagnostics file. The server writes it; the in-browser mock has
 * none, so there the report on screen is written out instead.
 */
function downloadDiagnostics(report: HealthReport | null): void {
  const anchor = document.createElement("a");
  anchor.rel = "noopener";
  if (isMockMode()) {
    const text = report
      ? [
          "Platform diagnostics (in-browser mock)",
          ...report.facts.map((fact) => `  ${fact.label.padEnd(12)} ${fact.value}`),
          "",
          ...report.checks.map((check) => `${check.status.toUpperCase().padEnd(6)}${check.summary}`),
        ].join("\n")
      : "Platform diagnostics (in-browser mock): no report yet";
    const url = URL.createObjectURL(new Blob([text + "\n"], { type: "text/plain" }));
    anchor.href = url;
    anchor.download = "platform-diagnostics-mock.txt";
    anchor.click();
    window.setTimeout(() => URL.revokeObjectURL(url), 1000);
    return;
  }
  anchor.href = diagnosticsDownloadUrl();
  anchor.download = "";
  anchor.click();
}
