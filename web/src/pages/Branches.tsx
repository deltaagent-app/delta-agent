import { useViewer, canOperate } from "../lib/viewer";
import { useEffect, useMemo, useRef, useState, type FormEvent, type ReactNode } from "react";
import {
  cleanupBranch,
  cleanupMergedBranches,
  errorCode,
  errorMessage,
  getBranchPullRequestTarget,
  listBranches,
  mergeBranch,
  openBranchPullRequest,
  providerOfRequestURL,
  type BranchCleanupItem,
  type BranchCleanupMergedResult,
  type BranchReport,
  type GitBranch,
  type PullRequestTarget,
  type RepoBranches,
  type RequestProvider,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { useServerEvents } from "../lib/serverEvents";
import { Link, useLocation, useNavigate } from "../lib/router";
import { formatDateTime, formatRelative, segmentLabel, shortPath, statusLabel } from "../lib/format";
import { t, tRich } from "../i18n";
import {
  DEFAULT_REQUEST_PROVIDERS,
  connectionHint,
  requestDestination,
  usesForgeAPI,
  loadRequestProvider,
  requestCLI,
  requestCommand,
  requestShort,
  saveRequestProvider,
} from "../lib/requestProvider";
import {
  bulkCleanupBlock,
  checkoutKind,
  mergedByPatch,
  mergedDetail,
  mergedIntoBase,
  mergeSummary,
  nothingToMerge,
  nothingToPropose,
  shortSha,
  workingOwner,
} from "../lib/branches";
import { ConfirmDialog } from "../components/ConfirmDialog";
import type { NewTaskBranch } from "../components/NewTaskDialog";
import { CopyButton } from "../components/CopyButton";
import { Dialog } from "../components/Dialog";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { Skeleton } from "../components/Skeleton";
import { StatusPill } from "../components/StatusPill";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { TextArea } from "@astryxdesign/core/TextArea";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { Selector } from "@astryxdesign/core/Selector";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";

type Show = "open" | "merged";

/** A branch picked for an action, resolved against the latest listing. */
type Selection = { repo: string; key: string };

/**
 * A repository's identity in the listing: its path on its machine. A
 * runner's checkout may be spelled like one on this server.
 */
function repoKey(repo: { path: string; runner_id?: string }): string {
  return repo.runner_id ? `${repo.runner_id}\u0000${repo.path}` : repo.path;
}
type Target = { repo: RepoBranches; branch: GitBranch };

/** Task events arrive in bursts; the listing runs git per checkout. */
const REFRESH_DEBOUNCE_MS = 1500;

/** Still to deal with: commits the base lacks, or uncommitted work in its checkout. */
function needsAttention(branch: GitBranch): boolean {
  return !branch.merged || Boolean(branch.checkout?.dirty);
}

function branchKey(branch: GitBranch): string {
  return branch.name ? `b:${branch.name}` : `w:${branch.checkout?.path ?? branch.head}`;
}

/** A row's identity across repositories, for the bulk cleanup's choices. */
function targetKey(target: Target): string {
  return `${repoKey(target.repo)}\n${branchKey(target.branch)}`;
}

function rowName(branch: GitBranch): string {
  return branch.name || t("branches.row.detached", { sha: shortSha(branch.head) });
}

function findTarget(report: BranchReport | null, selection: Selection | null): Target | null {
  if (!report || !selection) return null;
  const repo = report.repos.find((item) => repoKey(item) === selection.repo);
  const branch = repo?.branches.find((item) => branchKey(item) === selection.key);
  return repo && branch ? { repo, branch } : null;
}

/**
 * Why a new task cannot continue the branch: only unmerged or uncommitted
 * work outside the main checkout that no task but a done one has.
 */
function newTaskLock(branch: GitBranch): string {
  if (!needsAttention(branch)) return t("branches.newTaskLock.nothing");
  const unfinished = branch.tasks.find((task) => task.status !== "done");
  if (unfinished) {
    return t("branches.newTaskLock.unfinished", {
      title: unfinished.title,
      status: unfinished.status,
      statusText: statusLabel(unfinished.status),
    });
  }
  const checkout = branch.checkout;
  if (checkout?.main) {
    return t("branches.newTaskLock.main");
  }
  if (checkout?.missing) return t("branches.newTaskLock.missing");
  if (!branch.name && !checkout) return t("branches.newTaskLock.detached");
  return "";
}

/** Why an action on the branch is locked while a task still works on it. */
function ownerLock(branch: GitBranch): string {
  const owner = workingOwner(branch.tasks);
  if (!owner) return "";
  return t("branches.ownerLock", { title: owner.title, status: owner.status, statusText: statusLabel(owner.status) });
}

export function Branches({
  onNewTask,
}: {
  /** Opens the new task dialog on an existing branch or worktree. */
  onNewTask?: (branch: NewTaskBranch) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const location = useLocation();
  const navigate = useNavigate();
  const params = useMemo(() => new URLSearchParams(location.search), [location.search]);
  const show: Show = params.get("show") === "merged" ? "merged" : "open";
  const base = (params.get("base") ?? "").trim();

  const api = useApi((signal) => listBranches(base || undefined, signal), [base]);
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

  const [mergeSel, setMergeSel] = useState<Selection | null>(null);
  const [mergeBusy, setMergeBusy] = useState(false);
  const [mergeError, setMergeError] = useState<string | null>(null);
  const [prSel, setPrSel] = useState<Selection | null>(null);
  const [cleanSel, setCleanSel] = useState<Selection | null>(null);
  const [bulkOpen, setBulkOpen] = useState(false);

  const report = api.data;
  const repos = report?.repos ?? [];
  const mergeTarget = findTarget(report, mergeSel);
  const prTarget = findTarget(report, prSel);
  const cleanTarget = findTarget(report, cleanSel);

  const navigateWith = (patch: Record<string, string | undefined>) => {
    const next = new URLSearchParams(location.search);
    for (const [key, value] of Object.entries(patch)) {
      if (value === undefined || value === "") next.delete(key);
      else next.set(key, value);
    }
    const search = next.toString();
    navigate(`/branches${search ? `?${search}` : ""}`, { replace: true });
  };

  const everyBranch = repos.flatMap((repo) => repo.branches);
  const openCount = everyBranch.filter(needsAttention).length;
  const mergedCount = everyBranch.length - openCount;
  const visible = (repo: RepoBranches) =>
    repo.branches.filter((branch) => needsAttention(branch) === (show === "open"));
  const nothingShown = repos.every((repo) => !repo.error && visible(repo).length === 0);
  const mergedTargets: Target[] = repos.flatMap((repo) =>
    repo.error
      ? []
      : repo.branches.filter((branch) => !needsAttention(branch)).map((branch) => ({ repo, branch })),
  );
  const bulkReady = mergedTargets.filter((target) => !bulkCleanupBlock(target.branch)).length;

  const defaults = Array.from(new Set(repos.map((repo) => repo.default_base).filter(Boolean)));
  const baseOptions = Array.from(
    new Set([...repos.flatMap((repo) => repo.local_branches), ...(base ? [base] : [])]),
  ).sort((a, b) => a.localeCompare(b));
  const baseName = base || (defaults.length === 1 ? defaults[0] : "");

  const select = (repo: RepoBranches, branch: GitBranch): Selection => ({
    repo: repoKey(repo),
    key: branchKey(branch),
  });

  const runMerge = async () => {
    if (!mergeTarget || mergeBusy) return;
    setMergeBusy(true);
    setMergeError(null);
    try {
      const result = await mergeBranch({
        runner_id: mergeTarget.repo.runner_id,
        repo: mergeTarget.repo.path,
        branch: mergeTarget.branch.name,
        base: mergeTarget.repo.base,
      });
      toast.success(mergeSummary(result));
      setMergeSel(null);
      api.refresh();
    } catch (failure) {
      setMergeError(errorMessage(failure));
    } finally {
      setMergeBusy(false);
    }
  };

  return (
    <section className="page page--branches">
      <header className="page__header">
        <div>
          <PageTitle topic="branches">{t("nav.branches")}</PageTitle>
          <p className="page__subtitle">{t("branches.subtitle")}</p>
        </div>
        <div className="page__actions">
          <Button
            label={api.refreshing ? t("branches.refreshing") : t("common.refresh")}
            size="sm"
            icon={<Icon name="retry" size={13} />}
            tooltip={t("branches.refresh.tooltip")}
            isDisabled={api.loading || api.refreshing}
            onClick={api.refresh}
          />
        </div>
      </header>

      <div className="filterbar filterbar--row branches-filterbar">
        <div className="seg-scroll">
          <SegmentedControl
            label={t("branches.filter.label")}
            value={show}
            onChange={(value) => navigateWith({ show: value === "merged" ? "merged" : undefined })}
          >
            <SegmentedControlItem
              value="open"
              label={segmentLabel(t("branches.filter.open"), openCount)}
              data-empty={openCount === 0 ? "true" : undefined}
            />
            <SegmentedControlItem
              value="merged"
              label={segmentLabel(t("branches.filter.merged"), mergedCount)}
              data-empty={mergedCount === 0 ? "true" : undefined}
            />
          </SegmentedControl>
        </div>

        <div className="branches-base">
          <span className="branches-base__label">{t("branches.base.label")}</span>
          <Selector
            label={t("branches.base.aria")}
            isLabelHidden
            containerClassName="branches-base__select"
            value={base}
            onChange={(value) => navigateWith({ base: value || undefined })}
            options={[
              { value: "", label: defaults.length === 1 ? t("branches.base.defaultNamed", { name: defaults[0] }) : t("branches.base.default") },
              ...baseOptions
                .filter((name) => !(defaults.length === 1 && name === defaults[0])).map((name) => ({ value: name, label: name })),
            ]}
          />
        </div>
      </div>

      {show === "merged" && mergedTargets.length ? (
        <div className="branches-bulk">
          <p className="branches-bulk__text">
            {bulkReady === mergedTargets.length
              ? t("branches.bulk.all")
              : bulkReady
                ? t("branches.bulk.some", { ready: bulkReady, total: mergedTargets.length })
                : t("branches.bulk.none")}
          </p>
          {operates ? (
            <Button
              label={t("branches.bulk.button")}
              variant="destructive"
              size="sm"
              icon={<Icon name="trash" size={13} />}
              tooltip={
                bulkReady
                  ? t("branches.bulk.tooltip.ready")
                  : t("branches.bulk.tooltip.none")
              }
              isDisabled={!bulkReady}
              onClick={() => setBulkOpen(true)}
            />
          ) : null}
        </div>
      ) : null}

      {api.error && api.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">{tRich("branches.error.refresh", { error: <ErrorText error={api.error} /> })}</span>
          <PlainButton label={t("common.retry")} className="link-button" onClick={api.refresh} />
        </div>
      ) : null}

      {api.loading && !api.data ? (
        <div className="branch-list branch-list--loading" aria-busy="true">
          {[0, 1, 2].map((item) => (
            <Skeleton key={item} width="100%" height={116} />
          ))}
        </div>
      ) : api.error && !api.data ? (
        <EmptyState
          title={t("branches.unavailable")}
          body={errorMessage(api.error)}
          action={
            <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
          }
        />
      ) : repos.length === 0 ? (
        <EmptyState
          title={t("branches.noRepo.title")}
          body={t("branches.noRepo.body")}
        />
      ) : nothingShown ? (
        <EmptyState
          title={show === "open" ? t("branches.empty.open.title") : t("branches.empty.merged.title")}
          body={
            show === "open"
              ? t("branches.empty.open.body", { named: baseName ? "yes" : "no", base: baseName })
              : t("branches.empty.merged.body", { named: baseName ? "yes" : "no", base: baseName })
          }
          action={
            show === "open" && mergedCount ? (
              <Button
                label={t("branches.empty.showMerged", { count: mergedCount })}
                size="sm"
                onClick={() => navigateWith({ show: "merged" })}
              />
            ) : undefined
          }
        />
      ) : (
        repos.map((repo) => {
          const rows = visible(repo);
          return (
            <section className="section branch-repo" data-tour="branches" key={repoKey(repo)}>
              <header className="section__head">
                <h2 className="section__title">
                  <Icon name="folder" size={13} />
                  <span className="branch-repo__path" title={repo.path}>
                    {shortPath(repo.path)}
                  </span>
                  {repo.runner_id ? (
                    <span className="branch-repo__runner" title={t("branches.repo.runnerTitle", { runner: repo.runner ?? "" })}>
                      {t("branches.repo.runner", { runner: repo.runner ?? "" })}
                    </span>
                  ) : null}
                  <span className="section__count">{rows.length}</span>
                </h2>
                <div className="section__meta branch-repo__meta">
                  <span>
                    {tRich("branches.repo.into", { base: <span className="mono">{repo.base}</span> })}
                    {repo.base_head ? (
                      <span className="mono branch-repo__sha"> {shortSha(repo.base_head)}</span>
                    ) : null}
                  </span>
                  <span>
                    {tRich("branches.repo.current", {
                      detached: repo.current ? "no" : "yes",
                      branch: <span className="mono">{repo.current}</span>,
                    })}
                  </span>
                </div>
              </header>

              {repo.error ? (
                <div className="inline-banner inline-banner--error" role="status">
                  <Icon name="warning" size={14} />
                  <span>{repo.error}</span>
                </div>
              ) : rows.length ? (
                <ul className="branch-list">
                  {rows.map((branch) => (
                    <BranchRow
                      key={branchKey(branch)}
                      repo={repo}
                      branch={branch}
                      onMerge={() => {
                        setMergeError(null);
                        setMergeSel(select(repo, branch));
                      }}
                      onRequest={() => setPrSel(select(repo, branch))}
                      onCleanup={() => setCleanSel(select(repo, branch))}
                      onNewTask={
                        // The task runs on the machine that has the branch:
                        // this server, or the row's runner.
                        onNewTask
                          ? () =>
                              onNewTask({
                                repo: repo.path,
                                branch: branch.name,
                                worktree: branch.checkout?.path,
                                runner_id: repo.runner_id ?? "",
                                runner: repo.runner,
                              })
                          : undefined
                      }
                    />
                  ))}
                </ul>
              ) : (
                <p className="section__empty">
                  {show === "open"
                    ? t("branches.repo.allMerged", { base: repo.base })
                    : t("branches.repo.noneMerged")}
                </p>
              )}
              {repo.truncated ? (
                <p className="branch-repo__note">{t("branches.repo.truncated")}</p>
              ) : null}
            </section>
          );
        })
      )}

      <div className="list-footnote">
        <span>
          {t("branches.footnote", { open: openCount, merged: mergedCount })}
        </span>
        {api.refreshing ? <span className="list-footnote__updating">{t("branches.updating")}</span> : null}
      </div>

      <ConfirmDialog
        open={Boolean(mergeTarget)}
        title={t("branches.merge.title")}
        description={
          mergeTarget
            ? t("branches.merge.description", {
                branch: mergeTarget.branch.name,
                base: mergeTarget.repo.base,
              })
            : undefined
        }
        confirmLabel={t("branches.merge.title")}
        busyLabel={t("branches.merge.busy")}
        busy={mergeBusy}
        error={mergeError}
        onConfirm={() => void runMerge()}
        onClose={() => {
          if (mergeBusy) return;
          setMergeSel(null);
          setMergeError(null);
        }}
      >
        {mergeTarget ? <MergeFacts target={mergeTarget} /> : null}
      </ConfirmDialog>

      {prTarget ? (
        <BranchRequestDialog
          key={`${repoKey(prTarget.repo)}:${branchKey(prTarget.branch)}`}
          target={prTarget}
          explicitBase={base ? prTarget.repo.base : undefined}
          onClose={() => setPrSel(null)}
          onDone={() => {
            setPrSel(null);
            api.refresh();
          }}
        />
      ) : null}

      {bulkOpen ? (
        <BulkCleanupDialog
          targets={mergedTargets}
          explicitBase={base || undefined}
          onClose={() => setBulkOpen(false)}
          onRefresh={api.refresh}
        />
      ) : null}

      {cleanTarget ? (
        <BranchCleanupDialog
          key={`${repoKey(cleanTarget.repo)}:${branchKey(cleanTarget.branch)}`}
          target={cleanTarget}
          onClose={() => setCleanSel(null)}
          onStale={api.refresh}
          onDone={() => {
            setCleanSel(null);
            api.refresh();
          }}
        />
      ) : null}
    </section>
  );
}

function BranchRow({
  repo,
  branch,
  onMerge,
  onRequest,
  onCleanup,
  onNewTask,
}: {
  repo: RepoBranches;
  branch: GitBranch;
  onMerge: () => void;
  onRequest: () => void;
  onCleanup: () => void;
  /** Absent where no dialog can open; shown only for work still to deal with. */
  onNewTask?: () => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const checkout = branch.checkout;
  const detached = !branch.name;
  const lock = ownerLock(branch);
  const provider: RequestProvider =
    providerOfRequestURL(branch.pr_url) ?? loadRequestProvider(repo.path) ?? "github";

  const mergeBlock = lock
    ? lock
    : detached
      ? t("branches.row.noMerge")
      : branch.merged
        ? nothingToMerge(branch, repo.base)
        : "";
  const requestBlock = lock
    ? lock
    : detached
      ? t("branches.row.noPush")
      : branch.merged
        ? nothingToPropose(branch, repo.base)
        : "";
  const cleanupBlock = lock
    ? lock
    : checkout?.main
      ? t("branches.row.noCleanup")
      : "";

  const newTaskBlock = newTaskLock(branch);

  return (
    <li className="branch-row" data-merged={branch.merged}>
      <div className="branch-row__main">
        <div className="branch-row__head">
          <span className="branch-row__title">
            <Icon name="branch" size={14} />
            {detached ? (
              <span className="branch-row__name">
                {tRich("branches.row.detached", { sha: <span className="mono">{shortSha(branch.head)}</span> })}
              </span>
            ) : (
              <>
                <span className="branch-row__name mono">{branch.name}</span>
                <CopyButton value={branch.name} label={t("branches.row.copyName")} />
              </>
            )}
          </span>
          <span className="branch-row__flags">
            {branch.merged ? (
              <span className="branch-flag" title={mergedDetail(branch, repo.base)}>
                <Icon name="check" size={12} />
                {mergedIntoBase(branch, repo.base)}
              </span>
            ) : (
              <span className="branch-flag branch-flag--counts tabular" title={t("branches.flag.comparedWith", { base: repo.base })}>
                <span>{t("branches.flag.ahead", { count: branch.ahead })}</span>
                <span aria-hidden="true">·</span>
                <span>{t("branches.flag.behind", { count: branch.behind })}</span>
              </span>
            )}
            {checkout?.dirty ? (
              <span className="branch-flag branch-flag--caution">
                <Icon name="warning" size={12} />
                {t("branches.flag.dirty")}
              </span>
            ) : null}
            {checkout?.missing ? (
              <span className="branch-flag branch-flag--caution">
                <Icon name="warning" size={12} />
                {t("branches.flag.missing")}
              </span>
            ) : null}
            {checkout?.locked ? <span className="branch-flag">{t("branches.flag.locked")}</span> : null}
          </span>
        </div>

        <p className="branch-row__commit">
          <span className="mono branch-row__sha">{shortSha(branch.head)}</span>
          <span className="branch-row__subject">{branch.subject || t("branches.row.noMessage")}</span>
          {branch.committed_at ? (
            <time
              className="branch-row__when"
              dateTime={branch.committed_at}
              title={formatDateTime(branch.committed_at)}
            >
              {formatRelative(branch.committed_at)}
            </time>
          ) : null}
        </p>

        <dl className="branch-row__facts">
          <div>
            <dt>{t("branches.fact.checkout")}</dt>
            <dd>
              <span className="branch-row__kind">{checkoutKind(checkout)}</span>
              {checkout ? (
                <span className="mono branch-row__path" title={checkout.path}>
                  {shortPath(checkout.path)}
                </span>
              ) : null}
            </dd>
          </div>
          {branch.upstream ? (
            <div>
              <dt>{t("branches.fact.upstream")}</dt>
              <dd className="mono">{branch.upstream}</dd>
            </div>
          ) : null}
          {branch.pr_url ? (
            <div>
              <dt>{requestShort(provider)}</dt>
              <dd>
                <a
                  className="branch-row__pr mono"
                  href={branch.pr_url}
                  target="_blank"
                  rel="noreferrer noopener"
                >
                  {branch.pr_url.replace(/^https?:\/\//, "")}
                  <Icon name="external" size={12} />
                </a>
              </dd>
            </div>
          ) : null}
        </dl>

        {branch.tasks.length ? (
          <ul className="branch-row__tasks" aria-label={t("branches.row.tasks")}>
            {branch.tasks.map((task) => (
              <li key={task.id}>
                <Link to={`/tasks/${encodeURIComponent(task.id)}`} className="branch-task">
                  <StatusPill status={task.status} />
                  <span className="branch-task__title">{task.title}</span>
                  <span className="branch-task__mode">
                    {task.isolated ? t("branches.task.worktree") : t("branches.task.shared")}
                  </span>
                </Link>
              </li>
            ))}
          </ul>
        ) : (
          <p className="branch-row__orphan">{t("branches.row.orphan")}</p>
        )}
      </div>

      {operates ? (
        <div className="branch-row__actions">
          {onNewTask && needsAttention(branch) ? (
            <Button
              label={t("branches.row.newTask")}
              size="sm"
              icon={<Icon name="plus" size={13} />}
              tooltip={
                newTaskBlock ||
                (checkout
                  ? t("branches.row.newTask.inCheckout", { path: shortPath(checkout.path) })
                  : t("branches.row.newTask.inWorktree", { branch: branch.name }))
              }
              isDisabled={Boolean(newTaskBlock)}
              onClick={onNewTask}
            />
          ) : null}
          <Button
            label={t("branches.row.merge")}
            size="sm"
            icon={<Icon name="merge" size={13} />}
            tooltip={mergeBlock || t("branches.row.merge.tooltip", { branch: branch.name, base: repo.base })}
            isDisabled={Boolean(mergeBlock)}
            onClick={onMerge}
          />
          <Button
            label={t(branch.pr_url ? "branches.row.request.update" : "branches.row.request.open", { provider })}
            size="sm"
            icon={<Icon name="external" size={13} />}
            tooltip={requestBlock || t("branches.row.request.tooltip", { branch: branch.name })}
            isDisabled={Boolean(requestBlock)}
            onClick={onRequest}
          />
          <Button
            label={t("branches.row.cleanup")}
            variant="destructive"
            size="sm"
            icon={<Icon name="trash" size={13} />}
            tooltip={cleanupBlock || t("branches.row.cleanup.tooltip")}
            isDisabled={Boolean(cleanupBlock)}
            onClick={onCleanup}
          />
        </div>
      ) : null}
    </li>
  );
}

function MergeFacts({ target }: { target: Target }): ReactNode {
  const { repo, branch } = target;
  // The checkout the merge runs in, as the server picks it; absent when the
  // base is checked out nowhere and only the ref moves.
  const where = repo.base_checkout;
  return (
    <>
      <dl className="confirm-facts">
        <div>
          <dt>{t("branches.fact.branch")}</dt>
          <dd className="mono">{branch.name}</dd>
        </div>
        <div>
          <dt>{t("branches.fact.into")}</dt>
          <dd className="mono">{repo.base}</dd>
        </div>
        <div>
          <dt>{t("branches.fact.commits")}</dt>
          <dd>{t("branches.merge.commits", { ahead: branch.ahead, behind: branch.behind, base: repo.base })}</dd>
        </div>
        <div>
          <dt>{t("branches.fact.where")}</dt>
          <dd className={where ? "mono" : undefined}>
            {where ? shortPath(where.path) : t("branches.merge.noTreeChanges")}
          </dd>
        </div>
      </dl>
      <p className="confirm-note">
        {where
          ? tRich("branches.merge.note.checkout", {
              main: where.main ? "yes" : "no",
              base: <span className="mono">{repo.base}</span>,
              path: <span className="mono">{shortPath(where.path)}</span>,
            })
          : tRich("branches.merge.note.nowhere", { base: <span className="mono">{repo.base}</span> })}
      </p>
      {where?.dirty ? (
        <div className="callout callout--warning" role="status">
          <Icon name="warning" size={15} />
          <div className="callout__body">
            <p className="callout__title">{t("branches.merge.dirty.title")}</p>
            <p className="callout__text">
              {tRich("branches.merge.dirty.text", { path: <span className="mono">{shortPath(where.path)}</span> })}
            </p>
          </div>
        </div>
      ) : null}
      {branch.checkout?.dirty ? (
        <p className="confirm-note">{t("branches.merge.branchDirty")}</p>
      ) : null}
    </>
  );
}

function BranchRequestDialog({
  target,
  explicitBase,
  onClose,
  onDone,
}: {
  target: Target;
  explicitBase?: string;
  onClose: () => void;
  onDone: () => void;
}): ReactNode {
  const { repo, branch } = target;
  const owner = branch.tasks.length === 1 ? branch.tasks[0] : undefined;
  const openProvider = providerOfRequestURL(branch.pr_url);
  const remembered = openProvider ?? loadRequestProvider(repo.path);
  const [provider, setProvider] = useState<RequestProvider>(remembered ?? "github");
  const chosenRef = useRef(Boolean(remembered));
  const [remote, setRemote] = useState<PullRequestTarget | null>(null);
  const [title, setTitle] = useState(owner?.title ?? branch.name);
  const [body, setBody] = useState("");
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const errorRef = useRef<HTMLDivElement | null>(null);

  // The body scrolls and the refusal sits below the description; bring it
  // into view or the click seems to do nothing.
  useEffect(() => {
    if (error) errorRef.current?.scrollIntoView({ block: "nearest" });
  }, [error]);

  useEffect(() => {
    const controller = new AbortController();
    setRemote(null);
    getBranchPullRequestTarget(
      { runner_id: repo.runner_id, repo: repo.path, branch: branch.name, base: explicitBase },
      controller.signal,
    )
      .then((next) => {
        setRemote(next);
        if (!chosenRef.current && next.detected) setProvider(next.detected);
      })
      .catch(() => {
        if (!controller.signal.aborted) setRemote(null);
      });
    return () => controller.abort();
  }, [repo.runner_id, repo.path, branch.name, explicitBase]);

  const updates = Boolean(branch.pr_url) && openProvider === provider;
  const info = remote?.providers.find((item) => item.provider === provider);
  const apiProvider = usesForgeAPI(provider);
  const expected = requestDestination(remote);
  const needsConnection = apiProvider && !info?.installed;

  const submit = async (event: FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    if (busy || needsConnection || !expected) return;
    setBusy(true);
    setError(null);
    try {
      const result = await openBranchPullRequest({
        runner_id: repo.runner_id,
        repo: repo.path,
        branch: branch.name,
        base: explicitBase,
        title: title.trim() || undefined,
        body: body.trim() ? body : undefined,
        provider,
        expected,
      });
      saveRequestProvider(repo.path, provider);
      const doneProvider = result.provider ?? provider;
      toast.success(
        result.existing
          ? t("branches.request.toast.existing", { provider: doneProvider, branch: result.branch })
          : t("branches.request.toast.opened", { provider: doneProvider, branch: result.branch }),
      );
      onDone();
    } catch (failure) {
      setError(errorMessage(failure));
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
      title={t(updates ? "branches.request.title.update" : "branches.request.title.open", { provider })}
      description={apiProvider ? t("requestProvider.apiDescription") : t("branches.request.description", {
        branch: branch.name,
        command: requestCommand(provider),
      })}
      width={560}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={
              busy
                ? t("branches.request.busy")
                : t(updates ? "branches.request.submit.update" : "branches.request.submit.open", { provider })
            }
            variant="primary"
            type="submit"
            form="branch-pr-form"
            isDisabled={busy || needsConnection || !expected}
          />
        </>
      }
    >
      <form id="branch-pr-form" onSubmit={submit}>
        <VStack gap={4}>
          <RadioList
            label={t("branches.request.openOn")}
            orientation="horizontal"
            size="sm"
            controlClassName="provider-options"
            value={provider}
            isDisabled={busy}
            onChange={(value) => {
              chosenRef.current = true;
              setProvider(value as RequestProvider);
              setError(null);
            }}
          >
            {(remote?.providers ?? DEFAULT_REQUEST_PROVIDERS).map((item) => {
              const hints: string[] = [];
              if (remote?.detected === item.provider) {
                hints.push(
                  t("branches.request.detected", { named: remote.remote ? "yes" : "no", remote: remote.remote }),
                );
              }
              if (usesForgeAPI(item.provider)) {
                hints.push(item.installed ? t("requestProvider.connected") : t("requestProvider.needsConnection"));
              } else if (remote && !item.installed) hints.push(t("branches.request.notInstalled", { cli: item.cli }));
              return (
                <RadioListItem
                  key={item.provider}
                  value={item.provider}
                  align="first-line"
                  label={
                    <>
                      {item.label} {item.cli ? <span className="provider-option__cli mono">{item.cli}</span> : null}
                    </>
                  }
                  aria-label={item.label}
                  description={hints.length ? hints.join(" · ") : t("requestProvider.noun", { provider: item.provider })}
                />
              );
            })}
          </RadioList>
          <dl className="confirm-facts">
            <div>
              <dt>{t("branches.fact.branch")}</dt>
              <dd className="mono">{branch.name}</dd>
            </div>
            <div>
              <dt>{t("branches.fact.into")}</dt>
              <dd className="mono">{explicitBase || t("branches.request.repoDefault")}</dd>
            </div>
            {remote?.remote ? (
              <div>
                <dt>{t("branches.fact.remote")}</dt>
                <dd className="mono">
                  {remote.remote}
                  {remote.remote_url ? ` · ${remote.remote_url}` : ""}
                </dd>
              </div>
            ) : null}
            {remote?.push_url && remote.push_url !== remote.remote_url ? (
              <div>
                <dt>{t("requestProvider.push")}</dt>
                <dd className="mono">{remote.push_url}</dd>
              </div>
            ) : null}
            {remote?.target_url && remote.target_url !== remote.remote_url ? (
              <div>
                <dt>{t("requestProvider.target")}</dt>
                <dd className="mono">{remote.target_remote} · {remote.target_url}</dd>
              </div>
            ) : null}
            {branch.pr_url ? (
              <div>
                <dt>{t("branches.fact.openRequest", { provider: openProvider })}</dt>
                <dd className="mono">{branch.pr_url}</dd>
              </div>
            ) : null}
          </dl>
          {!expected ? (
            <p className="confirm-note provider-warning">{remote?.remote_error || t("requestProvider.previewUnavailable")}</p>
          ) : null}
          {branch.checkout?.dirty ? (
            <p className="confirm-note provider-warning">{t("branches.request.dirty")}</p>
          ) : null}
          <TextInput
            label={t("common.field.title")}
            hasAutoFocus
            value={title}
            onChange={(value) => {
              setTitle(value);
              setError(null);
            }}
            placeholder={owner?.title ?? branch.name}
            maxLength={256}
          />
          <TextArea
            label={t("common.field.description")}
            description={t("branches.request.markdown")}
            controlClassName="prompt-input"
            value={body}
            onChange={(value) => setBody(value)}
            placeholder={owner ? t("branches.request.bodyPlaceholder") : undefined}
            rows={6}
          />
          <p className={needsConnection ? "confirm-note provider-warning" : "confirm-note"}>
            {apiProvider
              ? needsConnection ? connectionHint(provider) : t("requestProvider.apiNote")
              : t("branches.request.note", { provider: provider, cli: info?.cli ?? requestCLI(provider) })}
          </p>
          {error ? (
            <div ref={errorRef} className="form-error-banner" role="alert">
              <ErrorText message={error} />
            </div>
          ) : null}
        </VStack>
      </form>
    </Dialog>
  );
}

function BranchCleanupDialog({
  target,
  onClose,
  onStale,
  onDone,
}: {
  target: Target;
  onClose: () => void;
  onStale: () => void;
  onDone: () => void;
}): ReactNode {
  const { repo, branch } = target;
  const checkout = branch.checkout;
  const named = Boolean(branch.name);
  const canRemoveWorktree = Boolean(checkout && !checkout.main);
  const [removeWorktree, setRemoveWorktree] = useState(canRemoveWorktree);
  const [deleteBranch, setDeleteBranch] = useState(named && branch.merged);
  const [understood, setUnderstood] = useState(false);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);

  const discardsWork = removeWorktree && Boolean(checkout?.dirty);
  const discardsCommits = deleteBranch && !branch.merged;
  const force = discardsWork || discardsCommits;
  // git refuses to delete a branch some worktree still has checked out.
  const stillCheckedOut = deleteBranch && Boolean(checkout) && !removeWorktree;
  const reviewOwner = branch.tasks.find(
    (task) => task.status === "review" || task.status === "waiting",
  );
  const blocked =
    busy || (!removeWorktree && !deleteBranch) || stillCheckedOut || (force && !understood);

  const discarded = t("branches.cleanup.discarded", {
    work: discardsWork ? "yes" : "no",
    commits: discardsCommits ? "yes" : "no",
    count: branch.ahead,
    base: repo.base,
  });

  const toggle = (apply: () => void) => {
    apply();
    setUnderstood(false);
    setError(null);
  };

  const submit = async () => {
    if (blocked) return;
    setBusy(true);
    setError(null);
    try {
      const result = await cleanupBranch({
        runner_id: repo.runner_id,
        repo: repo.path,
        branch: named ? branch.name : undefined,
        worktree: named ? undefined : checkout?.path,
        base: repo.base,
        remove_worktree: removeWorktree,
        delete_branch: deleteBranch,
        force: force || undefined,
      });
      const parts: string[] = [];
      if (result.worktree_removed) {
        parts.push(
          t("branches.cleanup.toast.removed", { path: shortPath(result.worktree_path ?? checkout?.path ?? "") }),
        );
      } else if (removeWorktree) {
        parts.push(t("branches.cleanup.toast.gone"));
      }
      if (result.branch_deleted) {
        const name = result.branch || branch.name;
        parts.push(
          result.deleted_head
            ? t("branches.cleanup.toast.deletedWithHead", {
                name,
                sha: shortSha(result.deleted_head),
                head: result.deleted_head,
              })
            : t("branches.cleanup.toast.deleted", { name }),
        );
      }
      toast.success(parts.join(" ") || t("branches.cleanup.toast.nothing"));
      onDone();
    } catch (failure) {
      const code = errorCode(failure);
      setError(errorMessage(failure));
      // The listing was out of date: refresh it so the choices above match.
      if (code === "worktree_dirty" || code === "branch_unmerged" || code === "not_found") {
        setUnderstood(false);
        onStale();
      }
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
      title={named ? t("branches.cleanup.title") : t("branches.cleanup.titleDetached")}
      description={
        named ? t("branches.cleanup.description") : t("branches.cleanup.descriptionDetached")
      }
      width={540}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={onClose} />
          <Button
            label={busy ? t("branches.cleanup.busy") : force ? t("branches.cleanup.force") : t("branches.row.cleanup")}
            variant={force ? "destructive" : "primary"}
            isDisabled={blocked}
            onClick={() => void submit()}
          />
        </>
      }
    >
      <VStack gap={3}>
        <dl className="confirm-facts">
          {named ? (
            <div>
              <dt>{t("branches.fact.branch")}</dt>
              <dd className="mono">{branch.name}</dd>
            </div>
          ) : null}
          <div>
            <dt>{t("branches.fact.tip")}</dt>
            <dd className="mono">
              {branch.merged
                ? t(mergedByPatch(branch) ? "branches.cleanup.tip.patch" : "branches.cleanup.tip.merged", {
                    head: branch.head,
                    base: repo.base,
                  })
                : t("branches.cleanup.tip.ahead", { head: branch.head, count: branch.ahead, base: repo.base })}
            </dd>
          </div>
          <div>
            <dt>{t("branches.fact.checkout")}</dt>
            <dd>
              {checkoutKind(checkout)}
              {checkout ? <span className="mono"> · {shortPath(checkout.path)}</span> : null}
            </dd>
          </div>
        </dl>

        <div className="branch-cleanup__choices">
          {canRemoveWorktree && checkout ? (
            <CheckboxInput
              size="sm"
              label={t("branches.cleanup.removeWorktree")}
              description={checkout.missing
                    ? t("branches.cleanup.removeWorktree.missing")
                    : checkout.dirty
                      ? t("branches.cleanup.removeWorktree.dirty")
                      : t("branches.cleanup.removeWorktree.clean")}
              value={removeWorktree}
              onChange={(checked) => toggle(() => setRemoveWorktree(checked))}
              isDisabled={busy || !named}
              className="checkbox-row"
            />
          ) : null}
          {named ? (
            <CheckboxInput
              size="sm"
              label={t("branches.cleanup.deleteBranch")}
              description={mergedByPatch(branch)
                    ? t("branches.cleanup.deleteBranch.patch", { count: branch.ahead, base: repo.base })
                    : branch.merged
                      ? t("branches.cleanup.deleteBranch.merged", { base: repo.base })
                      : t("branches.cleanup.deleteBranch.unmerged", { count: branch.ahead, base: repo.base })}
              value={deleteBranch}
              onChange={(checked) => toggle(() => setDeleteBranch(checked))}
              isDisabled={busy}
              className="checkbox-row"
            />
          ) : null}
        </div>

        {stillCheckedOut ? (
          <p className="confirm-note">{t("branches.cleanup.stillCheckedOut")}</p>
        ) : null}

        {reviewOwner ? (
          <p className="confirm-note">
            {t("branches.cleanup.reviewOwner", {
              title: reviewOwner.title,
              status: reviewOwner.status,
              statusText: statusLabel(reviewOwner.status),
            })}
          </p>
        ) : null}

        {force ? (
          <div className="callout callout--warning" role="alert">
            <Icon name="warning" size={15} />
            <div className="callout__body">
              <p className="callout__title">{t("branches.cleanup.discards.title")}</p>
              <p className="callout__text">
                {tRich("branches.cleanup.discards.text", {
                  discarded,
                  work: discardsWork ? "yes" : "no",
                  commits: discardsCommits ? "yes" : "no",
                  command: <code className="mono">{`git branch ${branch.name} ${branch.head}`}</code>,
                })}
              </p>
            </div>
          </div>
        ) : null}

        {force ? (
          <CheckboxInput
            size="sm"
            label={t("branches.cleanup.understand", { discarded })}
            value={understood}
            onChange={(checked) => setUnderstood(checked)}
            isDisabled={busy}
            className="checkbox-row branch-cleanup__ack"
          />
        ) : null}

        {error ? (
          <div className="form-error-banner" role="alert">
            <Icon name="warning" size={14} />
            {error}
          </div>
        ) : null}
      </VStack>
    </Dialog>
  );
}

/** What "Clean up all" does to one row. */
function bulkAction(target: Target, inRepo: boolean): string {
  const { repo, branch } = target;
  const checkout = branch.checkout;
  let action = t("branches.bulk.action.deleteBranch");
  if (checkout?.missing) {
    action = branch.name
      ? t("branches.bulk.action.dropAndDelete")
      : t("branches.bulk.action.drop");
  } else if (checkout) {
    action = branch.name
      ? t("branches.bulk.action.removeAndDelete", { path: shortPath(checkout.path) })
      : t("branches.bulk.action.remove", { path: shortPath(checkout.path) });
  }
  const parts = [action];
  if (inRepo) {
    parts.push(
      repo.runner_id
        ? t("branches.bulk.inRunnerRepo", { repo: shortPath(repo.path), runner: repo.runner ?? "" })
        : t("branches.bulk.inRepo", { repo: shortPath(repo.path) }),
    );
  }
  if (branch.tasks.length === 1) parts.push(t("branches.bulk.task", { title: branch.tasks[0].title }));
  else if (branch.tasks.length > 1) parts.push(t("branches.bulk.tasks", { count: branch.tasks.length }));
  return parts.join(" · ");
}

/** The toast after a bulk cleanup. */
function bulkSummary(result: BranchCleanupMergedResult): string {
  const removed = result.items.filter((item) => item.worktree_removed).length;
  const deleted = result.items.filter((item) => item.branch_deleted).length;
  if (removed && deleted) return t("branches.bulk.summary.both", { removed, deleted });
  if (removed) return t("branches.bulk.summary.removed", { removed });
  if (deleted) return t("branches.bulk.summary.deleted", { deleted });
  return t("branches.bulk.summary.nothing");
}

function BulkCleanupDialog({
  targets,
  explicitBase,
  onClose,
  onRefresh,
}: {
  /** Every merged row on the page, across repositories. */
  targets: Target[];
  explicitBase?: string;
  onClose: () => void;
  onRefresh: () => void;
}): ReactNode {
  // Rows the human unticked; any other ready row is cleaned up, including one
  // a refresh adds while the dialog is open.
  const [unticked, setUnticked] = useState<ReadonlySet<string>>(() => new Set());
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<string | null>(null);
  const [result, setResult] = useState<BranchCleanupMergedResult | null>(null);

  const ready = targets.filter((target) => !bulkCleanupBlock(target.branch));
  const kept = targets.filter((target) => bulkCleanupBlock(target.branch));
  const chosen = ready.filter((target) => !unticked.has(targetKey(target)));
  const manyRepos = new Set(targets.map((target) => repoKey(target.repo))).size > 1;

  const close = () => {
    if (!busy) onClose();
  };

  const toggle = (key: string, ticked: boolean) => {
    setUnticked((current) => {
      const next = new Set(current);
      if (ticked) next.delete(key);
      else next.add(key);
      return next;
    });
    setError(null);
  };

  const toggleAll = () => {
    setUnticked(chosen.length ? new Set(ready.map(targetKey)) : new Set());
    setError(null);
  };

  const submit = async () => {
    if (busy || !chosen.length) return;
    setBusy(true);
    setError(null);
    try {
      const items: BranchCleanupItem[] = chosen.map(({ repo, branch }) =>
        branch.name
          ? { runner_id: repo.runner_id, repo: repo.path, branch: branch.name }
          : { runner_id: repo.runner_id, repo: repo.path, worktree: branch.checkout?.path },
      );
      const outcome = await cleanupMergedBranches({ base: explicitBase, items });
      onRefresh();
      if (outcome.cleaned) toast.success(bulkSummary(outcome));
      if (outcome.skipped) setResult(outcome);
      else onClose();
    } catch (failure) {
      setError(errorMessage(failure));
    } finally {
      setBusy(false);
    }
  };

  if (result) {
    const left = result.items.filter((item) => !item.cleaned);
    return (
      <Dialog
        open
        onClose={onClose}
        title={t("branches.bulk.title")}
        description={t("branches.bulk.left", {
          summary: result.cleaned ? bulkSummary(result) : t("branches.bulk.nothingCleaned"),
          count: left.length,
        })}
        width={560}
        footer={<Button label={t("common.close")} variant="primary" onClick={onClose} />}
      >
        <VStack gap={3}>
          <ul className="bulk-cleanup__kept">
            {left.map((item) => (
              <li key={`${item.runner_id ?? ""}\n${item.repo}\n${item.branch ?? ""}\n${item.worktree ?? ""}`}>
                <span className="mono bulk-cleanup__name">
                  {item.branch || t("branches.bulk.worktree", { path: shortPath(item.worktree ?? "") })}
                </span>
                <span className="bulk-cleanup__reason">
                  {item.worktree_removed
                    ? t("branches.bulk.removedBut", { reason: item.reason })
                    : item.reason}
                </span>
              </li>
            ))}
          </ul>
        </VStack>
      </Dialog>
    );
  }

  return (
    <Dialog
      open
      onClose={close}
      title={t("branches.bulk.title")}
      description={t("branches.bulk.description")}
      width={560}
      footer={
        <>
          <Button label={t("common.cancel")} variant="ghost" isDisabled={busy} onClick={close} />
          <Button
            label={busy ? t("branches.cleanup.busy") : t("branches.bulk.submit", { count: chosen.length })}
            variant="primary"
            isDisabled={busy || !chosen.length}
            onClick={() => void submit()}
          />
        </>
      }
    >
      <VStack gap={3}>
        {ready.length ? (
          <div className="bulk-cleanup__list">
            <div className="bulk-cleanup__head">
              <p className="form-label">
                {t("branches.bulk.toClean")} <span className="section__count">{chosen.length}</span>
              </p>
              <PlainButton className="link-button" onClick={toggleAll} isDisabled={busy}>
                {chosen.length ? t("branches.bulk.untickAll") : t("branches.bulk.tickAll")}
              </PlainButton>
            </div>
            <CheckboxList label={t("branches.bulk.toClean")} isLabelHidden density="compact" isDisabled={busy}>
              {ready.map((target) => {
                const key = targetKey(target);
                return (
                  <CheckboxListItem
                    key={key}
                    value={key}
                    align="first-line"
                    isChecked={!unticked.has(key)}
                    onCheck={(checked) => toggle(key, checked)}
                    label={<span className="mono bulk-cleanup__name">{rowName(target.branch)}</span>}
                    aria-label={rowName(target.branch)}
                    description={bulkAction(target, manyRepos)}
                  />
                );
              })}
            </CheckboxList>
          </div>
        ) : (
          <p className="confirm-note">{t("branches.bulk.nothingReady")}</p>
        )}

        {kept.length ? (
          <div className="bulk-cleanup__list">
            <p className="form-label">
              {t("branches.bulk.leftAsIs")} <span className="section__count">{kept.length}</span>
            </p>
            <ul className="bulk-cleanup__kept">
              {kept.map((target) => (
                <li key={targetKey(target)}>
                  <span className="mono bulk-cleanup__name">{rowName(target.branch)}</span>
                  <span className="bulk-cleanup__reason">{bulkCleanupBlock(target.branch)}</span>
                </li>
              ))}
            </ul>
          </div>
        ) : null}

        {error ? (
          <div className="form-error-banner" role="alert">
            <Icon name="warning" size={14} />
            {error}
          </div>
        ) : null}
      </VStack>
    </Dialog>
  );
}
