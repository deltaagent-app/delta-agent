import { PlainButton } from "../lib/astryx";
import { useCallback, useEffect, useMemo, useRef, useState, type ReactNode } from "react";
import {
  errorMessage,
  getPullRequestStatuses,
  listPullRequests,
  type PullRequestEntry,
  type PullRequestStatus,
  type RequestProvider,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useServerEvents } from "../lib/serverEvents";
import { Link, useLocation, useNavigate } from "../lib/router";
import { formatDateTime, formatRelative, segmentLabel, shortPath } from "../lib/format";
import { providerOfRequestURL, requestCLI, usesForgeAPI } from "../lib/requestProvider";
import { t, tRich } from "../i18n";
import { EmptyState } from "../components/EmptyState";
import { errorFix, Signals, StateFlag } from "../components/RequestSignals";
import { Icon } from "../components/Icon";
import { Skeleton } from "../components/Skeleton";
import { StatusPill } from "../components/StatusPill";
import { Button } from "@astryxdesign/core/Button";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";

type Show = "open" | "done";

/** Status calls running at once. */
const STATUS_PARALLEL = 3;
/**
 * Requests per call. The server reads a GitHub host's or GitLab project's
 * together; az reads one at a time, in seconds, so its rows fill in sooner in
 * small batches.
 */
const STATUS_BATCH = 25;
const STATUS_BATCH_AZURE = 3;
/** Task events arrive in bursts; a request opened from Platform is one. */
const REFRESH_DEBOUNCE_MS = 1500;
/** The server reuses an open request's status this long; re-list after it. */
const LIST_POLL_MS = 2 * 60_000;

type Live = { status?: PullRequestStatus; loading?: boolean; failed?: string };

const PROVIDER_LABEL: Record<RequestProvider, string> = {
  github: "GitHub",
  gitea: "Gitea / Forgejo",
  bitbucket: "Bitbucket Cloud",
  gitlab: "GitLab",
  "azure-devops": "Azure DevOps",
};

/** The newer of two statuses of one request. */
function newer(a: PullRequestStatus | undefined, b: PullRequestStatus | undefined): PullRequestStatus | undefined {
  if (!a) return b;
  if (!b) return a;
  return Date.parse(b.checked_at) > Date.parse(a.checked_at) ? b : a;
}

/** Merged and closed requests are done; anything else, unknown included, is open. */
function isDone(status: PullRequestStatus | undefined): boolean {
  return status?.state === "merged" || status?.state === "closed";
}

/** "#318", or "!214" for a GitLab merge request. */
function requestRef(provider: RequestProvider | "" | undefined, number: number | undefined): string {
  if (!number) return "";
  return provider === "gitlab" ? `!${number}` : `#${number}`;
}

/**
 * Reads statuses in batches of one provider host, so a slow provider never
 * holds up another; joins a URL already being read, and keeps the newest
 * answer per URL for the page's lifetime.
 */
function useRequestStatuses(): {
  live: Record<string, Live>;
  read: (urls: string[], refresh: boolean) => void;
} {
  const [live, setLive] = useState<Record<string, Live>>({});
  const queue = useRef(new Map<string, boolean>());
  const inflight = useRef(new Set<string>());
  const calls = useRef(0);
  const controller = useRef<AbortController | null>(null);
  const pumpRef = useRef<() => void>(() => undefined);

  useEffect(() => {
    const current = new AbortController();
    controller.current = current;
    return () => current.abort();
  }, []);

  pumpRef.current = () => {
    const signal = controller.current?.signal;
    if (!signal || signal.aborted) return;
    while (calls.current < STATUS_PARALLEL) {
      const batch: string[] = [];
      let group = "";
      let size = STATUS_BATCH;
      let refresh = false;
      for (const [url, again] of queue.current) {
        // A read of this URL is under way; the queued one runs after it.
        if (inflight.current.has(url)) continue;
        const key = `${again} ${new URL(url).host}`;
        if (!batch.length) {
          group = key;
          refresh = again;
          if (providerOfRequestURL(url) === "azure-devops") size = STATUS_BATCH_AZURE;
        }
        if (key === group) batch.push(url);
        if (batch.length >= size) break;
      }
      if (!batch.length) return;
      for (const url of batch) {
        queue.current.delete(url);
        inflight.current.add(url);
      }
      calls.current += 1;
      const settle = (statuses: PullRequestStatus[], failed?: string) => {
        if (signal.aborted) return;
        const byURL = new Map(statuses.map((status) => [status.url, status]));
        setLive((prev) => {
          const next = { ...prev };
          for (const url of batch) {
            next[url] = { status: newer(prev[url]?.status, byURL.get(url)), failed, loading: queue.current.has(url) };
          }
          return next;
        });
      };
      getPullRequestStatuses(batch, refresh, signal)
        .then((report) => settle(report.statuses))
        .catch((failure) => settle([], errorMessage(failure)))
        .finally(() => {
          calls.current -= 1;
          for (const url of batch) inflight.current.delete(url);
          pumpRef.current();
        });
    }
  };

  const read = useCallback((urls: string[], refresh: boolean) => {
    if (!urls.length) return;
    for (const url of urls) {
      queue.current.set(url, (queue.current.get(url) ?? false) || refresh);
    }
    setLive((prev) => {
      const next = { ...prev };
      for (const url of urls) next[url] = { ...next[url], loading: true, failed: undefined };
      return next;
    });
    pumpRef.current();
  }, []);

  return { live, read };
}

export function PullRequests(): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const show: Show = new URLSearchParams(location.search).get("show") === "done" ? "done" : "open";

  const api = useApi((signal) => listPullRequests(signal), []);
  const { live, read } = useRequestStatuses();

  const refreshRef = useRef(api.refresh);
  refreshRef.current = api.refresh;
  const timer = useRef(0);
  useEffect(() => () => window.clearTimeout(timer.current), []);
  useServerEvents((event) => {
    if (
      event.type !== "task.updated" &&
      event.type !== "task.created" &&
      event.type !== "task.deleted" &&
      event.type !== "resync"
    ) {
      return;
    }
    window.clearTimeout(timer.current);
    timer.current = window.setTimeout(() => refreshRef.current(), REFRESH_DEBOUNCE_MS);
  });
  useEffect(() => {
    const id = window.setInterval(() => {
      if (document.visibilityState === "visible") refreshRef.current();
    }, LIST_POLL_MS);
    return () => window.clearInterval(id);
  }, []);

  const entries = useMemo(() => api.data?.pull_requests ?? [], [api.data]);

  // Read what the server has no recent status for. The list itself never
  // waits on gh, glab or az.
  useEffect(() => {
    read(
      entries.filter((entry) => entry.provider && !usesForgeAPI(entry.provider) && (!entry.status || entry.status_stale)).map((entry) => entry.url),
      false,
    );
  }, [entries, read]);

  const statusOf = (entry: PullRequestEntry) => newer(entry.status, live[entry.url]?.status);

  const open = entries.filter((entry) => !isDone(statusOf(entry)));
  const done = entries.filter((entry) => isDone(statusOf(entry)));
  const shown = show === "done" ? done : open;

  const openStatuses = open.map(statusOf).filter((status): status is PullRequestStatus => Boolean(status && !status.error));
  const waiting = openStatuses.filter((status) => status.review === "review_required").length;
  const changes = openStatuses.filter((status) => status.review === "changes_requested").length;
  const failing = openStatuses.filter((status) => status.ci === "failure").length;
  const unresolved = openStatuses.reduce((sum, status) => sum + (status.unresolved ?? 0), 0);
  const summary = [
    waiting ? t("pullRequests.summary.waiting", { count: waiting }) : "",
    changes ? t("pullRequests.summary.changes", { count: changes }) : "",
    failing ? t("pullRequests.summary.failing", { count: failing }) : "",
    unresolved ? t("pullRequests.summary.unresolved", { count: unresolved }) : "",
  ].filter(Boolean);

  const anyLoading = entries.some((entry) => live[entry.url]?.loading);
  const refreshAll = () => {
    api.refresh();
    // Only the tab on screen: merged and closed requests rarely change.
    read(
      shown.filter((entry) => entry.provider && !usesForgeAPI(entry.provider)).map((entry) => entry.url),
      true,
    );
  };

  const setShow = (next: Show) =>
    navigate(`/pull-requests${next === "done" ? "?show=done" : ""}`, { replace: true });

  return (
    <section className="page page--pull-requests">
      <header className="page__header">
        <div>
          <PageTitle topic="pull-requests">{t("nav.pullRequests")}</PageTitle>
          <p className="page__subtitle">{t("pullRequests.subtitle")}</p>
        </div>
        <div className="page__actions">
          <Button
            label={anyLoading || api.refreshing ? t("pullRequests.reading") : t("common.refresh")}
            size="sm"
            icon={<Icon name="retry" size={13} />}
            tooltip={t("pullRequests.refresh.tooltip")}
            isDisabled={api.loading || !entries.length}
            onClick={refreshAll}
          />
        </div>
      </header>

      <div className="filterbar filterbar--row pr-filterbar">
        <div className="seg-scroll">
          <SegmentedControl
            label={t("pullRequests.filter.label")}
            value={show}
            onChange={(value) => setShow(value === "done" ? "done" : "open")}
          >
            <SegmentedControlItem
              value="open"
              label={segmentLabel(t("pullRequests.filter.open"), open.length)}
              data-empty={open.length === 0 ? "true" : undefined}
            />
            <SegmentedControlItem
              value="done"
              label={segmentLabel(t("pullRequests.filter.done"), done.length)}
              data-empty={done.length === 0 ? "true" : undefined}
            />
          </SegmentedControl>
        </div>
        {show === "open" && summary.length ? (
          <p className="pr-summary" aria-live="polite">
            {summary.join(" · ")}
          </p>
        ) : null}
      </div>

      {api.error && api.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("pullRequests.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {api.loading && !api.data ? (
        <div className="pr-list pr-list--loading" aria-busy="true">
          {[0, 1, 2].map((item) => (
            <Skeleton key={item} width="100%" height={128} />
          ))}
        </div>
      ) : api.error && !api.data ? (
        <EmptyState
          title={t("pullRequests.unavailable")}
          body={errorMessage(api.error)}
          action={
            <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
          }
        />
      ) : entries.length === 0 ? (
        <EmptyState
          title={t("pullRequests.empty.title")}
          body={t("pullRequests.empty.body")}
          action={
            <Button href="/branches" label={t("pullRequests.empty.action")} size="sm" />
          }
        />
      ) : shown.length === 0 ? (
        <EmptyState
          title={show === "open" ? t("pullRequests.emptyOpen.title") : t("pullRequests.emptyDone.title")}
          body={
            show === "open" ? t("pullRequests.emptyOpen.body") : t("pullRequests.emptyDone.body")
          }
        />
      ) : (
        <ul className="pr-list" data-tour="pull-requests">
          {shown.map((entry) => (
            <RequestRow
              key={entry.url}
              entry={entry}
              status={statusOf(entry)}
              live={live[entry.url]}
              onRefresh={() => read([entry.url], true)}
            />
          ))}
        </ul>
      )}
    </section>
  );
}

function RequestRow({
  entry,
  status,
  live,
  onRefresh,
}: {
  entry: PullRequestEntry;
  status: PullRequestStatus | undefined;
  live: Live | undefined;
  onRefresh: () => void;
}): ReactNode {
  const provider = entry.provider;
  const ref = requestRef(provider, entry.number);
  const loading = Boolean(live?.loading);
  const read = status && !status.error ? status : undefined;
  const title = read?.title || t("pullRequests.row.fallbackTitle", { kind: provider ?? "none", ref }).trim();
  const source = read?.source_branch || entry.branch;
  const target = read?.target_branch || entry.base_branch;
  const done = isDone(read);

  return (
    <li className="pr-row" data-done={done} aria-busy={loading}>
      <div className="pr-row__main">
        <div className="pr-row__head">
          <Icon name="pull-request" size={14} />
          <a className="pr-row__title" href={entry.url} target="_blank" rel="noreferrer noopener">
            {title}
          </a>
          {ref && read?.title ? <span className="pr-row__ref mono">{ref}</span> : null}
          {read ? <StateFlag status={read} /> : null}
        </div>

        <p className="pr-row__meta">
          {provider ? <span>{PROVIDER_LABEL[provider]}</span> : null}
          <span className="mono pr-row__repo" title={entry.repo}>
            {shortPath(entry.repo)}
          </span>
          {source ? (
            <span className="mono pr-row__branches">
              {source}
              {target ? (
                <>
                  <Icon name="arrow-right" size={11} />
                  {target}
                </>
              ) : null}
            </span>
          ) : null}
          {read?.author ? <span>{t("pullRequests.row.by", { author: read.author })}</span> : null}
          {read?.updated_at ? (
            <time dateTime={read.updated_at} title={formatDateTime(read.updated_at)}>
              {t("pullRequests.row.updated", { when: formatRelative(read.updated_at) })}
            </time>
          ) : null}
        </p>

        {usesForgeAPI(provider) ? (
          <p className="pr-row__note">{t("requestProvider.checkStatus")}</p>
        ) : read ? (
          <Signals status={read} />
        ) : status?.error ? (
          <div className="pr-row__error" role="status">
            <Icon name="warning" size={13} />
            <span>
              {errorFix(status) ? <strong>{errorFix(status)} </strong> : null}
              <span className="pr-row__error-detail">{status.error}</span>
            </span>
          </div>
        ) : !provider ? (
          <p className="pr-row__note">{t("pullRequests.row.noProvider")}</p>
        ) : loading ? (
          <div className="pr-signals pr-signals--loading" aria-label={t("pullRequests.row.reading")}>
            <Skeleton width={150} height={14} />
            <Skeleton width={110} height={14} />
            <Skeleton width={90} height={14} />
          </div>
        ) : (
          <p className="pr-row__note">{t("pullRequests.row.notRead")}</p>
        )}
        {live?.failed ? (
          <p className="pr-row__note pr-row__note--failed" role="status">
            {t("pullRequests.row.failed", { error: live.failed })}
          </p>
        ) : null}

        {entry.tasks.length ? (
          <ul className="branch-row__tasks" aria-label={t("pullRequests.row.tasks")}>
            {entry.tasks.map((task) => (
              <li key={task.id}>
                <Link to={`/tasks/${encodeURIComponent(task.id)}`} className="branch-task">
                  <StatusPill status={task.status} />
                  <span className="branch-task__title">{task.title}</span>
                </Link>
              </li>
            ))}
          </ul>
        ) : null}
      </div>

      <div className="pr-row__actions">
        <Button
          href={entry.url}
          target="_blank"
          rel="noreferrer noopener"
          label={provider ? t("pullRequests.row.openIn", { provider: PROVIDER_LABEL[provider] }) : t("common.open")}
          size="sm"
          icon={<Icon name="external" size={13} />}
        />
        <Button
          label={loading ? t("pullRequests.reading") : t("common.refresh")}
          size="sm"
          icon={<Icon name="retry" size={13} />}
          tooltip={provider && !usesForgeAPI(provider) ? t("pullRequests.row.askAgain", { cli: requestCLI(provider) }) : undefined}
          isDisabled={loading || !provider || usesForgeAPI(provider)}
          onClick={onRefresh}
        />
        {status?.checked_at ? (
          <time
            className="pr-row__checked"
            dateTime={status.checked_at}
            title={
              provider
                ? t("pullRequests.row.readFrom", { provider: PROVIDER_LABEL[provider], when: formatDateTime(status.checked_at) })
                : t("pullRequests.row.readFromUnknown", { when: formatDateTime(status.checked_at) })
            }
          >
            {t("pullRequests.row.checked", { when: formatRelative(status.checked_at) })}
          </time>
        ) : null}
      </div>
    </li>
  );
}
