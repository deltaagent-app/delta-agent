import { useViewer, canOperate } from "../lib/viewer";
import { useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import {
  artifactRawUrl,
  artifactRevisionRawUrl,
  errorMessage,
  getArtifactDiff,
  getArtifactRevision,
  listArtifactRevisions,
  restoreArtifact,
  type Artifact,
  type ArtifactDiff,
  type ArtifactDiffMode,
  type ArtifactVersion,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useTaskTitles } from "../hooks/useTaskTitles";
import { toast } from "../hooks/useToasts";
import { t, tRich } from "../i18n";
import { formatDateTime, formatRelative } from "../lib/format";
import { formatBytes } from "../lib/artifacts";
import { Link } from "../lib/router";
import { ConfirmDialog } from "./ConfirmDialog";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";

type HistoryView = "view" | "diff";
type Compare = "current" | "previous";

/**
 * An artifact's kept versions: who made each one, in which task and when.
 * A version opens in the same sandboxed viewer as the artifact, compares with
 * the current or the previous version as an escaped line diff, and restores
 * as a new version. History is never rewritten.
 */
export function ArtifactHistory({
  artifact,
  sandbox,
  onRestored,
}: {
  artifact: Artifact;
  /** The iframe sandbox of the artifact viewer, so old versions run under the same rules. */
  sandbox: string;
  onRestored: (updated: Artifact) => void;
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const history = useApi(
    (signal) => listArtifactRevisions(artifact.id, signal),
    [artifact.id, artifact.version, artifact.updated_at],
  );
  const versions = history.data?.revisions ?? [];
  const [selected, setSelected] = useState<number | null>(null);
  const [view, setView] = useState<HistoryView>("view");
  const [compare, setCompare] = useState<Compare>("previous");
  const [mode, setMode] = useState<ArtifactDiffMode>("source");
  const [restoreOpen, setRestoreOpen] = useState(false);
  const [restoreBusy, setRestoreBusy] = useState(false);
  const [restoreError, setRestoreError] = useState<string | null>(null);
  const optionRefs = useRef(new Map<number, HTMLLIElement>());
  const taskTitles = useTaskTitles(versions.map((entry) => entry.task_id));

  // A pruned or unknown selection falls back to the current version.
  const entry = versions.find((item) => item.version === selected) ?? versions[0];
  const index = entry ? versions.indexOf(entry) : -1;
  const previous = index >= 0 ? versions[index + 1] : undefined;
  const isCurrent = Boolean(entry?.current);
  const effectiveCompare: Compare = isCurrent ? "previous" : compare;
  const pair =
    entry && effectiveCompare === "current"
      ? { from: entry.version, to: undefined }
      : entry && previous
        ? { from: previous.version, to: entry.version }
        : null;
  // Source and Text apply when both sides of the comparison are documents.
  const otherSide = effectiveCompare === "current" ? versions[0] : previous;
  const textual = entry?.type !== "image" && otherSide?.type !== "image";

  const revision = useApi(
    (signal) => getArtifactRevision(artifact.id, entry?.version ?? 0, signal),
    [artifact.id, entry?.version, artifact.updated_at],
    { enabled: view === "view" && Boolean(entry) && !isCurrent && entry?.type !== "image" },
  );
  const diff = useApi(
    (signal) =>
      getArtifactDiff(artifact.id, { from: pair?.from ?? 0, to: pair?.to, mode }, signal),
    [artifact.id, pair?.from, pair?.to, mode, artifact.updated_at],
    { enabled: view === "diff" && pair !== null },
  );

  const select = (version: number, focus = false) => {
    const next = versions.find((item) => item.version === version);
    if (!next) return;
    setSelected(next.current ? null : version);
    setCompare(next.current ? "previous" : "current");
    if (focus) optionRefs.current.get(version)?.focus();
  };

  // A listbox: arrows move and select, Home/End jump.
  const onListKeyDown = (event: KeyboardEvent<HTMLUListElement>) => {
    if (!entry) return;
    const keys = ["ArrowUp", "ArrowDown", "Home", "End"];
    if (!keys.includes(event.key)) return;
    event.preventDefault();
    const next =
      event.key === "Home"
        ? 0
        : event.key === "End"
          ? versions.length - 1
          : event.key === "ArrowDown"
            ? Math.min(versions.length - 1, index + 1)
            : Math.max(0, index - 1);
    select(versions[next].version, true);
  };

  const confirmRestore = async () => {
    if (!entry || restoreBusy) return;
    setRestoreBusy(true);
    setRestoreError(null);
    try {
      const updated = await restoreArtifact(artifact.id, entry.version);
      toast.success(
        t("artifactHistory.toast.restored", { from: entry.version, to: updated.version }),
      );
      setRestoreOpen(false);
      setSelected(null);
      setView("view");
      onRestored(updated);
    } catch (error) {
      setRestoreError(errorMessage(error));
    } finally {
      setRestoreBusy(false);
    }
  };

  if (history.loading && !history.data) {
    return (
      <div className="artifact-history">
        <Skeleton width="100%" height={320} />
        <Skeleton width="100%" height={320} />
      </div>
    );
  }

  if (!history.data || !entry) {
    return (
      <div className="artifact-history artifact-history--empty">
        <EmptyState
          title={t("artifactHistory.unavailable.title")}
          body={history.error ? errorMessage(history.error) : t("artifactHistory.unavailable.empty")}
          action={
            <Button label={t("common.tryAgain")} size="sm" onClick={history.refresh} />
          }
        />
      </div>
    );
  }

  const taskTitle = entry.task_id ? taskTitles.get(entry.task_id) : undefined;
  const image = entry.type === "image";

  return (
    <div className="artifact-history">
      <div className="artifact-history__versions">
        <h2 className="artifact-history__label engraved" id="artifact-history-label">
          {t("artifactHistory.versions")}
          <span className="artifact-history__count tabular">{versions.length}</span>
        </h2>
        <ul
          className="artifact-history__list"
          role="listbox"
          aria-labelledby="artifact-history-label"
          onKeyDown={onListKeyDown}
        >
          {versions.map((item) => {
            const active = item.version === entry.version;
            const title = item.task_id ? taskTitles.get(item.task_id) : undefined;
            return (
              <li
                key={item.version}
                ref={(element) => {
                  if (element) optionRefs.current.set(item.version, element);
                  else optionRefs.current.delete(item.version);
                }}
                role="option"
                aria-selected={active}
                tabIndex={active ? 0 : -1}
                className="artifact-history__item"
                onClick={() => select(item.version)}
              >
                <span className="artifact-history__line">
                  <span className="artifact-history__version mono">v{item.version}</span>
                  <span className="artifact-history__who">{authorLabel(item.created_by)}</span>
                  {item.current ? <span className="artifact-history__tag">{t("artifactHistory.current")}</span> : null}
                  <span className="artifact-history__when" title={formatDateTime(item.created_at)}>
                    {formatRelative(item.created_at)}
                  </span>
                </span>
                {item.task_id || item.restored_from ? (
                  <span className="artifact-history__sub">
                    {item.restored_from && item.task_id
                      ? t("artifactHistory.item.restoredInTask", {
                          version: item.restored_from,
                          task: title ?? t("artifactHistory.item.inATask"),
                        })
                      : item.restored_from
                        ? t("artifactHistory.item.restored", { version: item.restored_from })
                        : (title ?? t("artifactHistory.item.inATask"))}
                  </span>
                ) : null}
              </li>
            );
          })}
        </ul>
        <p className="artifact-history__cap">
          {t("artifactHistory.cap", {
            count: history.data.max_revisions,
            size: formatBytes(history.data.max_revision_bytes),
          })}
        </p>
      </div>

      <div className="artifact-history__detail">
        <header className="artifact-history__head">
          <div className="artifact-history__title">
            <h3>
              {t("artifactHistory.version.title", { version: entry.version })}
              {isCurrent ? <span className="artifact-history__tag">{t("artifactHistory.current")}</span> : null}
            </h3>
            <p className="artifact-history__meta">
              <span>{authorSentence(entry.created_by)}</span>
              {entry.task_id ? (
                <span className="artifact-history__task">
                  {tRich("artifactHistory.meta.inTask", {
                    task: (
                      <Link
                        to={`/tasks/${encodeURIComponent(entry.task_id)}`}
                        className="artifact-history__task-link"
                        title={entry.task_id}
                      >
                        {taskTitle ?? t("artifactHistory.meta.aTask")}
                      </Link>
                    ),
                  })}
                </span>
              ) : null}
              <span title={formatDateTime(entry.created_at)}>{formatRelative(entry.created_at)}</span>
              {entry.replaced_at ? (
                <span title={formatDateTime(entry.replaced_at)}>
                  {t("artifactHistory.meta.replaced", { when: formatRelative(entry.replaced_at) })}
                </span>
              ) : null}
              {entry.restored_from ? <span>{t("artifactHistory.meta.restoredFrom", { version: entry.restored_from })}</span> : null}
              <span className="mono">{formatBytes(entry.size_bytes)}</span>
            </p>
            {entry.title !== artifact.title ? (
              <p className="artifact-history__then">{t("artifactHistory.then", { title: entry.title })}</p>
            ) : null}
          </div>
          {!isCurrent && operates ? (
            <Button
              label={t("artifactHistory.restore.label", { version: entry.version })}
              size="sm"
              icon={<Icon name="retry" size={13} />}
              tooltip={t("artifactHistory.restore.tooltip", { version: entry.version })}
              onClick={() => {
                setRestoreError(null);
                setRestoreOpen(true);
              }}
            />
          ) : null}
        </header>

        <div className="artifact-history__controls">
          <SegmentedControl
            label={t("artifactHistory.show.label")}
            size="sm"
            value={view}
            onChange={(value) => setView(value === "diff" ? "diff" : "view")}
          >
            <SegmentedControlItem value="view" label={t("artifactHistory.show.view")} />
            <SegmentedControlItem value="diff" label={t("artifactHistory.show.diff")} isDisabled={!pair} />
          </SegmentedControl>
          {view === "diff" && pair ? (
            <>
              <SegmentedControl
                label={t("artifactHistory.compare.label")}
                size="sm"
                value={effectiveCompare}
                onChange={(value) => setCompare(value === "current" ? "current" : "previous")}
              >
                <SegmentedControlItem value="current" label={t("artifactHistory.compare.current")} isDisabled={isCurrent} />
                <SegmentedControlItem value="previous" label={t("artifactHistory.compare.previous")} isDisabled={!previous} />
              </SegmentedControl>
              {textual ? (
                <SegmentedControl
                  label={t("artifactHistory.mode.label")}
                  size="sm"
                  value={mode}
                  onChange={(value) => setMode(value === "text" ? "text" : "source")}
                >
                  <SegmentedControlItem value="source" label={t("artifactHistory.mode.source")} />
                  <SegmentedControlItem value="text" label={t("artifactHistory.mode.text")} />
                </SegmentedControl>
              ) : null}
            </>
          ) : null}
          {!pair ? (
            <span className="artifact-history__hint">
              {t("artifactHistory.oldest")}
            </span>
          ) : null}
        </div>

        {view === "view" ? (
          image ? (
            <div className="artifact-viewer">
              <div className="artifact-image artifact-history__image">
                <img
                  src={
                    isCurrent
                      ? artifactRawUrl(artifact.id, { version: entry.version })
                      : artifactRevisionRawUrl(artifact.id, entry.version)
                  }
                  alt={t("artifactHistory.versionAlt", { title: entry.title, version: entry.version })}
                  decoding="async"
                />
              </div>
            </div>
          ) : (
            <VersionFrame
              title={t("artifactHistory.versionAlt", { title: entry.title, version: entry.version })}
              current={isCurrent}
              html={isCurrent ? artifact.html : (revision.data?.html ?? null)}
              loading={!isCurrent && revision.loading}
              error={!isCurrent && revision.error ? errorMessage(revision.error) : null}
              sandbox={sandbox}
            />
          )
        ) : diff.loading && !diff.data ? (
          <Skeleton width="100%" height={280} />
        ) : diff.error ? (
          <p className="artifact-history__error" role="alert">
            {errorMessage(diff.error)}
          </p>
        ) : diff.data ? (
          <DiffView diff={diff.data} artifactId={artifact.id} currentVersion={artifact.version} />
        ) : null}
      </div>

      <ConfirmDialog
        open={restoreOpen}
        title={t("artifactHistory.restore.title", { version: entry.version })}
        description={t("artifactHistory.restore.description", {
          next: artifact.version + 1,
          version: entry.version,
          current: artifact.version,
          kind: image ? "image" : "html",
        })}
        confirmLabel={t("artifactHistory.restore.label", { version: entry.version })}
        busyLabel={t("artifactHistory.restore.busy")}
        busy={restoreBusy}
        error={restoreError}
        onConfirm={() => void confirmRestore()}
        onClose={() => {
          if (!restoreBusy) setRestoreOpen(false);
        }}
      />
    </div>
  );
}

function VersionFrame({
  title,
  current,
  html,
  loading,
  error,
  sandbox,
}: {
  title: string;
  current: boolean;
  html: string | null;
  loading: boolean;
  error: string | null;
  sandbox: string;
}): ReactNode {
  if (error) {
    return (
      <p className="artifact-history__error" role="alert">
        {error}
      </p>
    );
  }
  if (loading || html === null) return <Skeleton width="100%" height={420} />;
  return (
    <div className="artifact-viewer">
      <iframe
        className="artifact-frame artifact-history__frame"
        title={title}
        srcDoc={html}
        sandbox={sandbox}
        referrerPolicy="no-referrer"
      />
      <p className="artifact-viewer__note">
        <Icon name="warning" size={12} />
        {current ? t("artifactHistory.frame.current") : t("artifactHistory.frame.earlier")}
      </p>
    </div>
  );
}

/**
 * The diff as escaped text: every line is a React text node, so artifact HTML
 * never reaches the DOM as markup here.
 */
function DiffView({
  diff,
  artifactId,
  currentVersion,
}: {
  diff: ArtifactDiff;
  artifactId: string;
  currentVersion: number;
}): ReactNode {
  const from = t("artifactHistory.diff.version", { version: diff.from.version });
  const to =
    diff.to.version === currentVersion
      ? t("artifactHistory.diff.versionCurrent", { version: diff.to.version })
      : t("artifactHistory.diff.version", { version: diff.to.version });
  const subject = diff.mode === "text" ? "text" : "source";

  return (
    <div className="artifact-diff">
      <p className="artifact-diff__summary">
        <span>
          {from} → {to}
        </span>
        {!diff.binary && !diff.identical && !diff.too_large ? (
          <>
            <span className="diff-block__stat diff-block__stat--add" aria-label={t("artifactHistory.diff.added", { count: diff.added })}>
              +{diff.added}
            </span>
            <span className="diff-block__stat diff-block__stat--del" aria-label={t("artifactHistory.diff.removed", { count: diff.removed })}>
              −{diff.removed}
            </span>
          </>
        ) : null}
      </p>

      {diff.changes.length > 0 ? (
        <dl className="artifact-diff__changes">
          {diff.changes.map((change) => (
            <div key={change.field} className="artifact-diff__change">
              <dt>{fieldLabel(change.field)}</dt>
              <dd>
                <span className="artifact-diff__old">{change.from || t("artifactHistory.diff.empty")}</span>
                <Icon name="arrow-right" size={12} />
                <span className="artifact-diff__new">{change.to || t("artifactHistory.diff.empty")}</span>
              </dd>
            </div>
          ))}
        </dl>
      ) : null}

      {diff.binary ? (
        <BinaryDiff diff={diff} artifactId={artifactId} currentVersion={currentVersion} />
      ) : diff.identical ? (
        <p className="artifact-diff__note">
          {t("artifactHistory.diff.identical", {
            subject,
            details: diff.changes.length > 0 ? "yes" : "no",
          })}
        </p>
      ) : diff.too_large ? (
        <p className="artifact-diff__note">
          <Icon name="warning" size={13} />
          {t("artifactHistory.diff.tooLarge", {
            reason: diff.reason ?? t("artifactHistory.diff.pastLimits"),
          })}
        </p>
      ) : (
        <>
          <pre
            className="diff-block__code artifact-diff__code"
            tabIndex={0}
            aria-label={t("artifactHistory.diff.lineDiff", { subject, from, to })}
          >
            {diff.hunks.map((hunk, hunkIndex) => (
              <span key={hunkIndex}>
                <span className="diff-line diff-line--hunk">
                  @@ -{hunk.from_start},{hunk.from_lines} +{hunk.to_start},{hunk.to_lines} @@
                  {"\n"}
                </span>
                {hunk.lines.map((line, lineIndex) => (
                  <span key={lineIndex} className={`diff-line diff-line--${line.kind}`}>
                    {line.kind === "add" ? "+" : line.kind === "del" ? "-" : " "}
                    {line.text}
                    {line.cut ? " …" : null}
                    {"\n"}
                  </span>
                ))}
              </span>
            ))}
          </pre>
          {diff.truncated ? (
            <p className="artifact-diff__note">
              {t("artifactHistory.diff.truncated")}
            </p>
          ) : null}
        </>
      )}
    </div>
  );
}

function BinaryDiff({
  diff,
  artifactId,
  currentVersion,
}: {
  diff: ArtifactDiff;
  artifactId: string;
  currentVersion: number;
}): ReactNode {
  const src = (side: ArtifactVersion) =>
    side.version === currentVersion
      ? artifactRawUrl(artifactId, { version: side.version })
      : artifactRevisionRawUrl(artifactId, side.version);
  return (
    <>
      <p className="artifact-diff__note">
        {diff.identical
          ? t("artifactHistory.binary.identical")
          : diff.from.type === "image" && diff.to.type === "image"
            ? t("artifactHistory.binary.changed")
            : t("artifactHistory.binary.mixed")}
      </p>
      <div className="artifact-diff__images">
        {[diff.from, diff.to].map((side) => (
          <figure key={side.version} className="artifact-diff__figure">
            {side.type === "image" ? (
              <div className="artifact-image artifact-diff__image">
                <img src={src(side)} alt={t("artifactHistory.versionAlt", { title: side.title, version: side.version })} decoding="async" />
              </div>
            ) : (
              <div className="artifact-diff__doc">{t("artifactHistory.binary.document")}</div>
            )}
            <figcaption className="mono">v{side.version}</figcaption>
          </figure>
        ))}
      </div>
    </>
  );
}

function authorLabel(by: string | undefined): string {
  if (by === "agent") return t("artifactHistory.author.agent");
  if (by === "user") return t("artifactHistory.author.user");
  return t("artifactHistory.author.unknown");
}

function authorSentence(by: string | undefined): string {
  if (by === "agent") return t("artifactHistory.sentence.agent");
  if (by === "user") return t("artifactHistory.sentence.user");
  return t("artifactHistory.sentence.unknown");
}

function fieldLabel(field: string): string {
  if (field === "type") return t("artifactHistory.field.type");
  if (field === "title") return t("common.field.title");
  if (field === "description") return t("common.field.description");
  return field;
}
