import { PlainButton } from "../lib/astryx";
import { useEffect, useRef, useState, type ReactNode } from "react";
import {
  errorMessage,
  pullProjectBranch,
  type Project,
  type ProjectGitStatus,
  type ProjectPull,
} from "../lib/api";
import { t } from "../i18n";
import { lastFetchedLabel } from "./BranchFetch";
import { Icon } from "./Icon";

/**
 * The branch bar's pull button: fetches the checked-out branch's upstream and
 * fast-forwards to it. The server never merges or rebases, and refuses while
 * an active task works in the checkout; the pane reports either outcome. It
 * shows how far behind the branch was at the last fetch, when it knows.
 */
export function BranchPull({
  project,
  status,
  onPulled,
  onFailed,
}: {
  project: Project;
  /** The pane's git status: branch, upstream and behind count. */
  status: ProjectGitStatus;
  onPulled: (pull: ProjectPull) => void;
  onFailed: (message: string) => void;
}): ReactNode {
  const [pulling, setPulling] = useState(false);
  const alive = useRef(true);
  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  const branch = status.branch;
  const upstream = status.upstream;
  const remote = status.remote;
  const behind = status.behind ?? 0;
  const disabled = pulling || !branch || !upstream;

  const fetched = lastFetchedLabel(status);
  const position =
    behind > 0 ? t("branchPull.position.behind", { count: behind }) : t("branchPull.position.upToDate");
  const inferred = status.upstream_inferred ? t("branchPull.inferred", { branch: branch ?? "" }) : "";
  // Without an upstream, say whether the remote is missing or just lacks the
  // branch: "tracks nothing" alone reads as "there is no remote".
  const title = !branch
    ? t("branchPull.title.detached")
    : upstream
      ? t("branchPull.title.upstream", { upstream, branch, position, fetched, inferred })
      : remote
        ? t("branchPull.title.noBranch", { remote, branch, fetched })
        : t("branchPull.title.noRemote", { branch });

  const pull = async () => {
    if (disabled) return;
    setPulling(true);
    try {
      const result = await pullProjectBranch(project.id);
      if (alive.current) onPulled(result);
    } catch (error) {
      if (alive.current) onFailed(errorMessage(error));
    } finally {
      if (alive.current) setPulling(false);
    }
  };

  return (
    <PlainButton
      className="files-pull"
      onClick={() => void pull()}
      isDisabled={disabled}
      aria-busy={pulling || undefined}
      aria-label={title}
      tooltip={title}
    >
      {pulling ? (
        <span className="files-branch__spinner" aria-hidden="true" />
      ) : (
        <Icon name="arrow-down" size={14} />
      )}
      <span className="files-pull__label">{t("branchPull.label")}</span>
      {behind > 0 && !pulling ? (
        <span className="files-pull__count mono" aria-hidden="true">
          {behind}
        </span>
      ) : null}
    </PlainButton>
  );
}
