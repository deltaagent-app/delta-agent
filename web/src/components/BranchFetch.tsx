import { IconButton } from "@astryxdesign/core/IconButton";
import { PlainButton } from "../lib/astryx";
import { useCallback, useEffect, useRef, useState, type ReactNode } from "react";
import {
  errorMessage,
  fetchProjectBranch,
  type Project,
  type ProjectGitStatus,
} from "../lib/api";
import { formatRelative } from "../lib/format";
import { t } from "../i18n";
import { Icon } from "./Icon";

/** How often auto-fetch refreshes the remote-tracking branch. */
export const AUTO_FETCH_INTERVAL_MS = 5 * 60 * 1000;
/** How often the pane checks whether an auto-fetch is due. */
const AUTO_FETCH_TICK_MS = 30 * 1000;

const storageKey = (projectId: string) => `platform.files.autoFetch.${projectId}`;

function readAutoFetch(projectId: string): boolean {
  try {
    return window.localStorage.getItem(storageKey(projectId)) === "1";
  } catch {
    return false;
  }
}

function writeAutoFetch(projectId: string, on: boolean): void {
  try {
    if (on) window.localStorage.setItem(storageKey(projectId), "1");
    else window.localStorage.removeItem(storageKey(projectId));
  } catch {
    // Storage can be unavailable; the toggle still works for this page load.
  }
}

/** "last fetched 12m ago", or that it never fetched. */
export function lastFetchedLabel(status: ProjectGitStatus, now = Date.now()): string {
  return status.fetched_at
    ? t("branchFetch.lastFetched", { when: formatRelative(status.fetched_at, now) })
    : t("branchFetch.neverFetched");
}

/**
 * The branch bar's fetch controls. Fetch updates the remote-tracking branch
 * without touching the work tree, so the pull button's behind count reflects
 * the remote; it is safe while agents work in the checkout. Auto-fetch is
 * opt-in per project and per browser: while the pane is open and the page
 * visible, it fetches whenever the last fetch is older than five minutes.
 * A failed auto-fetch stays quiet (it shows on the toggle) and waits a full
 * interval before trying again.
 */
export function BranchFetch({
  project,
  status,
  open,
  onFetched,
  onFailed,
}: {
  project: Project;
  status: ProjectGitStatus;
  /** Auto-fetch runs only while the pane is open. */
  open: boolean;
  /** A fresh status after a fetch; quiet is true for an auto-fetch. */
  onFetched: (status: ProjectGitStatus, quiet: boolean) => void;
  onFailed: (message: string) => void;
}): ReactNode {
  const [fetching, setFetching] = useState(false);
  const [auto, setAuto] = useState(() => readAutoFetch(project.id));
  const [autoError, setAutoError] = useState<string | null>(null);
  const [now, setNow] = useState(() => Date.now());
  const alive = useRef(true);
  const busy = useRef(false);
  const lastAttempt = useRef(0);

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  useEffect(() => {
    setAuto(readAutoFetch(project.id));
    setAutoError(null);
    lastAttempt.current = 0;
  }, [project.id]);

  const upstream = status.upstream;
  const remote = status.remote;
  const branch = status.branch;
  // A branch without an upstream can still fetch the remote it would come
  // from: that is how a newly added remote or a just-pushed branch shows up.
  const fetchable = Boolean(branch && (upstream || remote));
  const disabled = fetching || !fetchable;

  const run = useCallback(
    async (quiet: boolean) => {
      if (busy.current) return;
      busy.current = true;
      lastAttempt.current = Date.now();
      setFetching(true);
      try {
        const next = await fetchProjectBranch(project.id);
        if (!alive.current) return;
        setAutoError(null);
        onFetched(next, quiet);
      } catch (error) {
        if (!alive.current) return;
        const message = errorMessage(error);
        if (quiet) setAutoError(message);
        else onFailed(message);
      } finally {
        busy.current = false;
        if (alive.current) {
          setFetching(false);
          setNow(Date.now());
        }
      }
    },
    [project.id, onFetched, onFailed],
  );

  // Auto-fetch: check every tick whether the last fetch (or attempt) is older
  // than the interval; skip while the page is hidden.
  const fetchedAt = status.fetched_at ? Date.parse(status.fetched_at) : 0;
  useEffect(() => {
    if (!open) return;
    const check = () => {
      const at = Date.now();
      setNow(at);
      if (!auto || !fetchable || busy.current) return;
      if (typeof document !== "undefined" && document.visibilityState === "hidden") return;
      const since = Math.max(Number.isNaN(fetchedAt) ? 0 : fetchedAt, lastAttempt.current);
      if (at - since >= AUTO_FETCH_INTERVAL_MS) void run(true);
    };
    check();
    const timer = window.setInterval(check, AUTO_FETCH_TICK_MS);
    document.addEventListener("visibilitychange", check);
    return () => {
      window.clearInterval(timer);
      document.removeEventListener("visibilitychange", check);
    };
  }, [open, auto, fetchable, fetchedAt, run]);

  const fetchTitle = !branch
    ? t("branchFetch.title.detached")
    : upstream
      ? t("branchFetch.title.upstream", { upstream, fetched: lastFetchedLabel(status, now) })
      : remote
        ? t("branchFetch.title.remote", { remote, branch, fetched: lastFetchedLabel(status, now) })
        : t("branchFetch.title.noRemote", { branch });

  const autoTitle = autoError
    ? t("branchFetch.auto.failed", { error: autoError })
    : auto
      ? t("branchFetch.auto.on")
      : t("branchFetch.auto.off");

  return (
    <>
      <PlainButton
        className="files-fetch"
        onClick={() => void run(false)}
        isDisabled={disabled}
        aria-busy={fetching || undefined}
        aria-label={fetchTitle}
        tooltip={fetchTitle}
      >
        {fetching ? (
          <span className="files-branch__spinner" aria-hidden="true" />
        ) : (
          <Icon name="retry" size={14} />
        )}
        <span className="files-fetch__label">{t("branchFetch.label")}</span>
      </PlainButton>
      <IconButton
        label={autoTitle}
        icon={<Icon name="clock" size={14} />}
        variant="ghost"
        size="sm"
        className="plain-button files-autofetch"
        aria-pressed={auto}
        data-failed={auto && autoError ? "true" : undefined}
        isDisabled={!fetchable}
        onClick={() => {
          const next = !auto;
          writeAutoFetch(project.id, next);
          setAuto(next);
          setAutoError(null);
          // Turning it on fetches now when the last fetch is old.
          lastAttempt.current = 0;
        }}
        tooltip={autoTitle}
      />
    </>
  );
}
