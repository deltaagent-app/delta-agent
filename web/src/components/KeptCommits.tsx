import { useEffect, useId, useRef, useState, type ReactNode } from "react";
import { Banner } from "@astryxdesign/core/Banner";
import { Button } from "@astryxdesign/core/Button";
import { VStack } from "@astryxdesign/core/VStack";
import { toast } from "../hooks/useToasts";
import { useApi } from "../hooks/useApi";
import { t, tRich } from "../i18n";
import {
  ApiError,
  errorMessage,
  getKeptCommitDiff,
  getKeptCommits,
  settleKeptCommit,
  type CommitLine,
  type KeptCommit,
  type KeptCommits,
  type Task,
} from "../lib/api";
import { PlainButton } from "../lib/astryx";
import { formatDateTime, formatRelative } from "../lib/format";
import { keptChoices, nextKept, shortCommit, waitingKept } from "../lib/keptCommits";
import { Dialog } from "./Dialog";
import { DiffBlock } from "./DiffBlock";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";

/*
 * Commits of a sandboxed agent that do not follow on the task's branch. They
 * are kept apart, and nothing merges or publishes the task until a person used
 * or dropped them. The server decides what is possible
 * (internal/orchestrator/kept_commits.go); commit texts are the agent's, so
 * they show as plain text.
 */

const branchName = (branch?: string): string => branch || "HEAD";

function reasonText(commit: KeptCommit): string {
  switch (commit.reason) {
    case "rewritten":
      return t("keptCommits.reason.rewritten");
    case "diverged":
      return t("keptCommits.reason.diverged");
    case "in_use":
      return t("keptCommits.reason.inUse");
    case "elsewhere":
      return commit.branch
        ? t("keptCommits.reason.elsewhere", { other: commit.branch })
        : t("keptCommits.reason.detached");
    default:
      return t("keptCommits.reason.earlier");
  }
}

function refusedText(kept: KeptCommits, branch: string): string {
  switch (kept.refused) {
    case "in_use":
      return t("keptCommits.refused.inUse", { branch, folder: kept.refused_by ?? "" });
    case "switched":
      return t("keptCommits.refused.switched");
    case "protected":
      return t("keptCommits.refused.protected", { branch });
    default:
      return t("keptCommits.refused.noBranch");
  }
}

/** The commits on one side of the comparison, newest first. */
function Side({ title, none, lines, count, leaves = false }: {
  title: string;
  none: string;
  lines: CommitLine[];
  count: number;
  /** These disappear from the branch. */
  leaves?: boolean;
}): ReactNode {
  const id = useId();
  return (
    <section className="kept-side" data-leaves={leaves && count > 0 ? "true" : undefined} aria-labelledby={id}>
      <h3 className="kept-side__title" id={id}>
        {leaves && count > 0 ? <Icon name="warning" size={13} /> : null}
        {title}
      </h3>
      {count === 0 ? <p className="kept-side__none">{none}</p> : (
        <ul className="kept-side__list">
          {lines.map((line) => (
            <li key={line.id}>
              <code className="mono">{shortCommit(line.id)}</code>
              <span className="kept-side__subject">{line.subject}</span>
              <span className="kept-side__when" title={formatDateTime(line.at)}>{formatRelative(line.at)}</span>
            </li>
          ))}
          {count > lines.length ? <li className="kept-side__none">{t("keptCommits.more", { count: count - lines.length })}</li> : null}
        </ul>
      )}
    </section>
  );
}

function KeptCommitDialog({ task, kept, commit, operates, onReload, onSettled, onClose }: {
  task: Task;
  kept: KeptCommits;
  commit: string;
  operates: boolean;
  onReload: () => void;
  onSettled: (task: Task) => void;
  onClose: () => void;
}): ReactNode {
  const item = kept.commits.find((other) => other.commit === commit);
  const tip = kept.tip ?? "";
  const branch = branchName(kept.branch);
  const [openedAt] = useState(tip);
  const [busy, setBusy] = useState<"use" | "drop" | null>(null);
  const [error, setError] = useState<string | null>(null);
  const [refusedOnce, setRefusedOnce] = useState(false);
  const diff = useApi((signal) => getKeptCommitDiff(task.id, commit, tip, signal), [commit, tip], {
    enabled: Boolean(item),
    scope: `${commit}:${tip}`,
  });
  const choices = keptChoices(kept, operates);

  const settle = async (action: "use" | "drop") => {
    if (busy) return;
    setBusy(action);
    setError(null);
    try {
      const updated = await settleKeptCommit(task.id, commit, { action, branch: kept.branch ?? "", tip });
      toast.success(
        action === "use"
          ? t("keptCommits.toast.used", { branch, commit: shortCommit(commit) })
          : t("keptCommits.toast.dropped", { commit: shortCommit(commit) }),
      );
      onSettled(updated);
    } catch (err) {
      if (err instanceof ApiError && err.code === "kept_commit_changed") setRefusedOnce(true);
      else setError(errorMessage(err));
      onReload();
    } finally {
      setBusy(null);
    }
  };

  if (!item) {
    return (
      <Dialog open onClose={onClose} title={t("keptCommits.dialog.title", { commit: shortCommit(commit) })} purpose="info" width={560}
        footer={<Button label={t("common.close")} onClick={onClose} />}>
        <Banner status="info" title={t("keptCommits.gone", { branch, tip: shortCommit(tip) })} />
      </Dialog>
    );
  }
  const files = diff.data?.files.length ?? 0;
  return (
    <Dialog
      open
      onClose={onClose}
      title={t("keptCommits.dialog.title", { commit: shortCommit(commit) })}
      description={item.subject}
      width={820}
      purpose="info"
      footer={
        <>
          <Button label={operates ? t("common.cancel") : t("common.close")} variant="ghost" onClick={onClose} isDisabled={busy !== null} />
          {operates ? (
            <>
              <Button
                label={busy === "drop" ? t("confirmDialog.working") : t("keptCommits.drop")}
                variant="destructive"
                isDisabled={!choices.drop || busy !== null || (!diff.data && !diff.error)}
                onClick={() => void settle("drop")}
              />
              <Button
                label={busy === "use" ? t("confirmDialog.working") : t("keptCommits.use")}
                variant="primary"
                isDisabled={!choices.use || busy !== null || !diff.data}
                onClick={() => void settle("use")}
              />
            </>
          ) : null}
        </>
      }
    >
      <VStack gap={4}>
        <div role="status" className="kept-notices">
          {refusedOnce || tip !== openedAt ? (
            <Banner status="warning" title={t("keptCommits.changed", { branch, tip: shortCommit(tip) })} />
          ) : null}
          {error ? <Banner status="error" title={error} /> : null}
          {operates && kept.busy ? <Banner status="info" title={t("keptCommits.busy")} /> : null}
          {kept.refused ? <Banner status="info" title={refusedText(kept, branch)} /> : null}
        </div>
        <p className="kept-text">{reasonText(item)}</p>
        <div className="kept-sides">
          <Side leaves title={t("keptCommits.loses.title", { count: item.lose_count })} none={t("keptCommits.loses.none")} lines={item.loses} count={item.lose_count} />
          <Side title={t("keptCommits.gains.title", { count: item.gain_count })} none={t("keptCommits.gains.none")} lines={item.gains} count={item.gain_count} />
        </div>
        {item.push_refused ? <Banner status="warning" title={t("keptCommits.pushRefused", { branch })} /> : null}
        <ul className="kept-effects">
          <li>{tRich("keptCommits.effect.use", { b: (text) => <b>{text}</b>, branch, commit: shortCommit(commit), tip: shortCommit(tip) })}</li>
          <li>{tRich("keptCommits.effect.drop", { b: (text) => <b>{text}</b>, branch, tip: shortCommit(tip) })}</li>
          <li>{t("keptCommits.effect.files")}</li>
          {item.lose_count > 0 ? <li>{t("keptCommits.effect.both", { tip: shortCommit(tip) })}</li> : null}
        </ul>
        <section className="kept-diff" aria-label={t("keptCommits.diff.label")}>
          <h3 className="kept-side__title">{diff.data ? t("keptCommits.diff.title", { count: files }) : t("keptCommits.diff.label")}</h3>
          {diff.error ? (
            <div className="inline-banner inline-banner--error" role="status">
              <Icon name="warning" size={14} />
              <span className="error-sentence"><ErrorText error={diff.error} /></span>
              <PlainButton label={t("common.retry")} className="link-button" onClick={() => { onReload(); diff.refresh(); }} />
            </div>
          ) : !diff.data ? (
            <Skeleton width="100%" height={90} />
          ) : files === 0 ? (
            <p className="kept-side__none">{t("keptCommits.diff.same")}</p>
          ) : (
            <>
              <DiffBlock content={diff.data.patch} />
              {diff.data.truncated ? <p className="kept-side__none">{t("keptCommits.diff.truncated")}</p> : null}
            </>
          )}
        </section>
      </VStack>
    </Dialog>
  );
}

/** Above the message box: the commits that wait for a person, each with its choice. */
export function KeptCommitsNote({ task, operates, onChanged }: {
  task: Task;
  operates: boolean;
  onChanged: (task: Task) => void;
}): ReactNode {
  const root = useRef<HTMLElement>(null);
  const titleId = useId();
  const [open, setOpen] = useState<string | null>(null);
  const enabled = Boolean(task.kept_commits);
  const list = useApi((signal) => getKeptCommits(task.id, signal), [task.status, task.updated_at, enabled], { enabled, scope: task.id });
  const kept = enabled ? list.data : null;
  const waiting = waitingKept(kept);
  const { refresh } = list;

  // What a person decides on is read when they look, not when the page loaded.
  useEffect(() => {
    if (open) refresh();
  }, [open, refresh]);

  const settled = (updated: Task) => {
    const next = nextKept(kept?.commits ?? [], open ?? "");
    const dock = root.current?.closest(".task-dock");
    setOpen(null);
    onChanged(updated);
    refresh();
    // The button that opened the dialog goes with its commit.
    window.setTimeout(() => {
      const target = (next ? dock?.querySelector<HTMLElement>(`[data-kept="${next}"] button`) : null)
        ?? dock?.querySelector<HTMLElement>("textarea:not(:disabled)")
        ?? document.querySelector<HTMLElement>(".task-header__title");
      target?.focus();
    }, 50);
  };

  const branch = branchName(kept?.branch);
  const shown = kept?.commits.length ? kept : null;
  return (
    <>
      <p className="sr-only" role="status">{waiting ? t("keptCommits.announce", { count: waiting }) : ""}</p>
      {enabled && !kept && list.error ? (
        <div className="agent-finish kept-error" role="note">
          <p>
            {tRich("keptCommits.unreadable", { error: <ErrorText error={list.error} /> })}{" "}
            <PlainButton label={t("common.retry")} className="link-button" onClick={refresh} />
          </p>
        </div>
      ) : null}
      {shown ? (
        <section className="secret-consent kept-commits" data-waiting={waiting ? "true" : undefined} aria-labelledby={titleId} ref={root}>
          <div className="secret-request">
            <div className="secret-request__head">
              <Icon name="branch" size={14} />
              <h2 className="secret-request__title" id={titleId}>
                {waiting
                  ? t("keptCommits.title.waiting", { count: waiting, branch })
                  : t("keptCommits.title.earlier", { count: shown.commits.length, branch })}
              </h2>
            </div>
            {waiting ? <p className="sandbox-ask__line">{shown.busy ? t("keptCommits.held.busy") : t("keptCommits.held")}</p> : null}
            <ul className="kept-commits__list">
              {shown.commits.map((commit) => (
                <li key={commit.commit} data-kept={commit.commit}>
                  <div className="kept-commits__what">
                    <p className="kept-commits__subject">
                      <code className="mono">{shortCommit(commit.commit)}</code> {commit.subject}
                    </p>
                    <p className="kept-commits__why">{reasonText(commit)}</p>
                  </div>
                  <Button
                    size="sm"
                    label={operates ? t("keptCommits.choose") : t("keptCommits.look")}
                    aria-label={operates
                      ? t("keptCommits.choose.aria", { commit: shortCommit(commit.commit) })
                      : t("keptCommits.look.aria", { commit: shortCommit(commit.commit) })}
                    onClick={() => setOpen(commit.commit)}
                  />
                </li>
              ))}
            </ul>
          </div>
        </section>
      ) : null}
      {open && kept ? (
        <KeptCommitDialog
          key={open}
          task={task}
          kept={kept}
          commit={open}
          operates={operates}
          onReload={refresh}
          onSettled={settled}
          onClose={() => setOpen(null)}
        />
      ) : null}
    </>
  );
}
