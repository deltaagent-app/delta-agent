import { PlainButton } from "../lib/astryx";
import {
  useEffect,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import type { DiffFile } from "../lib/api";
import { t } from "../i18n";
import {
  fileStatusLabel,
  lineAnchor,
  lineContent,
  lineTarget,
  type ReviewComment,
  type ReviewFilePatch,
  type ReviewLine,
  type ReviewSide,
} from "../lib/review";
import { Icon } from "./Icon";
import { Button } from "@astryxdesign/core/Button";
import { TextArea } from "@astryxdesign/core/TextArea";

/** Rows rendered across all files; a larger patch is cut off per file. */
const MAX_REVIEW_LINES = 4_000;

export interface CommentTarget {
  file: string;
  line?: number;
  side?: ReviewSide;
  quote?: string;
}

/** The single open editor: a new comment at a target, or an edit of one. */
type Draft =
  | { mode: "new"; key: string; target: CommentTarget }
  | { mode: "edit"; key: string; id: string };

export interface ReviewDiffProps {
  files: ReviewFilePatch[];
  diffFiles: DiffFile[];
  comments: ReviewComment[];
  outdated: Set<string>;
  onAdd: (target: CommentTarget, body: string) => void;
  onEdit: (id: string, body: string) => void;
  onDelete: (id: string) => void;
}

function fileDomId(index: number): string {
  return `review-file-${index}`;
}

function isMac(): boolean {
  return /Mac|iPhone|iPad/i.test(navigator.platform);
}

function ReviewComposer({
  initial,
  label,
  submitLabel,
  onSubmit,
  onCancel,
}: {
  initial: string;
  label: string;
  submitLabel: string;
  onSubmit: (body: string) => void;
  onCancel: () => void;
}): ReactNode {
  const [body, setBody] = useState(initial);
  const ref = useRef<HTMLTextAreaElement | null>(null);

  useEffect(() => {
    const el = ref.current;
    if (!el) return;
    el.focus();
    el.setSelectionRange(el.value.length, el.value.length);
  }, []);

  const submit = () => {
    if (body.trim()) onSubmit(body.trim());
  };

  const onKeyDown = (event: KeyboardEvent<HTMLTextAreaElement>) => {
    if (event.key === "Escape") {
      event.preventDefault();
      event.stopPropagation();
      onCancel();
    } else if (event.key === "Enter" && (event.metaKey || event.ctrlKey)) {
      event.preventDefault();
      event.stopPropagation();
      submit();
    }
  };

  return (
    <div className="review-composer">
      <TextArea
        ref={ref}
        label={label}
        isLabelHidden
        controlClassName="review-composer__input"
        value={body}
        rows={3}
        placeholder={t("reviewDiff.composer.placeholder")}
        onChange={(value) => setBody(value)}
        onKeyDown={onKeyDown}
      />
      <div className="review-composer__foot">
        <span className="review-composer__hint">
          {t("reviewDiff.composer.hint", { key: isMac() ? "⌘" : "Ctrl" })}
        </span>
        <Button label={t("common.cancel")} variant="ghost" size="sm" onClick={onCancel} />
        <Button label={submitLabel} size="sm" isDisabled={!body.trim()} onClick={submit} />
      </div>
    </div>
  );
}

/** A saved comment, with edit and delete. */
export function ReviewNote({
  comment,
  editing,
  onStartEdit,
  onSave,
  onCancel,
  onDelete,
  showLocation = false,
}: {
  comment: ReviewComment;
  editing: boolean;
  onStartEdit: () => void;
  onSave: (body: string) => void;
  onCancel: () => void;
  onDelete: () => void;
  showLocation?: boolean;
}): ReactNode {
  const kind = comment.line === undefined ? "file" : comment.side === "old" ? "old" : "line";
  const where =
    kind === "file"
      ? t("reviewDiff.note.whereFile")
      : kind === "old"
        ? t("reviewDiff.note.whereOld", { line: comment.line })
        : t("reviewDiff.note.whereLine", { line: comment.line });
  if (editing) {
    return (
      <div className="review-note review-note--editing">
        <ReviewComposer
          initial={comment.body}
          label={t("reviewDiff.note.editLabel", { kind, line: comment.line, file: comment.file })}
          submitLabel={t("common.save")}
          onSubmit={onSave}
          onCancel={onCancel}
        />
      </div>
    );
  }
  return (
    <div className="review-note">
      <div className="review-note__head">
        <Icon name="edit" size={12} />
        <span className="review-note__where">
          {showLocation ? <span className="mono">{comment.file}</span> : null}
          {showLocation ? " · " : null}
          {where}
        </span>
        <span className="review-note__spacer" />
        <Button
          label={t("reviewDiff.note.editAction", { kind, line: comment.line, file: comment.file })}
          variant="ghost"
          size="sm"
          className="review-note__action"
          onClick={onStartEdit}
        >
          {t("common.edit")}
        </Button>
        <Button
          label={t("reviewDiff.note.deleteAction", { kind, line: comment.line, file: comment.file })}
          variant="destructive"
          size="sm"
          className="review-note__action"
          onClick={onDelete}
        >
          {t("common.delete")}
        </Button>
      </div>
      {showLocation && comment.quote !== undefined ? (
        <p className="review-note__quote mono">{comment.quote || " "}</p>
      ) : null}
      <p className="review-note__body">{comment.body}</p>
    </div>
  );
}

function lineLabel(file: string, line: ReviewLine): string {
  const target = lineTarget(line);
  if (!target) return "";
  return target.side === "old"
    ? t("reviewDiff.line.commentOld", { line: target.line, file })
    : t("reviewDiff.line.comment", { line: target.line, file });
}

function FileSection({
  index,
  patch,
  meta,
  lines,
  hiddenLines,
  comments,
  outdated,
  draft,
  setDraft,
  onAdd,
  onEdit,
  onDelete,
}: {
  index: number;
  patch: ReviewFilePatch;
  meta?: DiffFile;
  lines: ReviewLine[];
  hiddenLines: number;
  comments: ReviewComment[];
  outdated: Set<string>;
  draft: Draft | null;
  setDraft: (draft: Draft | null) => void;
  onAdd: ReviewDiffProps["onAdd"];
  onEdit: ReviewDiffProps["onEdit"];
  onDelete: ReviewDiffProps["onDelete"];
}): ReactNode {
  const sectionRef = useRef<HTMLElement | null>(null);
  const returnFocus = useRef<HTMLElement | null>(null);
  const commentable = lines
    .map((line, position) => (lineTarget(line) ? position : -1))
    .filter((position) => position >= 0);
  const [active, setActive] = useState<number>(commentable[0] ?? -1);
  const activeRow = commentable.includes(active) ? active : (commentable[0] ?? -1);

  const byAnchor = new Map<string, ReviewComment[]>();
  const fileComments: ReviewComment[] = [];
  for (const comment of comments) {
    if (comment.file !== patch.path || outdated.has(comment.id)) continue;
    if (comment.line === undefined || !comment.side) {
      fileComments.push(comment);
      continue;
    }
    const key = lineAnchor(comment.file, comment.side, comment.line);
    byAnchor.set(key, [...(byAnchor.get(key) ?? []), comment]);
  }

  const focusGutter = (position: number) => {
    setActive(position);
    const button = sectionRef.current?.querySelector<HTMLButtonElement>(
      `[data-row="${position}"]`,
    );
    button?.focus();
  };

  const onGutterKey = (event: KeyboardEvent<HTMLButtonElement>, position: number) => {
    const at = commentable.indexOf(position);
    let next: number | undefined;
    if (event.key === "ArrowDown") next = commentable[Math.min(at + 1, commentable.length - 1)];
    else if (event.key === "ArrowUp") next = commentable[Math.max(at - 1, 0)];
    else if (event.key === "Home") next = commentable[0];
    else if (event.key === "End") next = commentable[commentable.length - 1];
    else if (event.key === "PageDown") next = commentable[Math.min(at + 20, commentable.length - 1)];
    else if (event.key === "PageUp") next = commentable[Math.max(at - 20, 0)];
    if (next === undefined) return;
    event.preventDefault();
    event.stopPropagation();
    focusGutter(next);
  };

  const openDraft = (next: Draft, from: HTMLElement | null) => {
    returnFocus.current = from;
    setDraft(next);
  };

  const closeDraft = () => {
    setDraft(null);
    const target = returnFocus.current;
    returnFocus.current = null;
    if (target) window.setTimeout(() => target.focus(), 0);
  };

  const fileKey = `file:${patch.path}`;
  const renderNotes = (list: ReviewComment[]) =>
    list.map((comment) => (
      <ReviewNote
        key={comment.id}
        comment={comment}
        editing={draft?.mode === "edit" && draft.id === comment.id}
        onStartEdit={() =>
          openDraft(
            { mode: "edit", key: `edit:${comment.id}`, id: comment.id },
            document.activeElement as HTMLElement | null,
          )
        }
        onSave={(body) => {
          onEdit(comment.id, body);
          closeDraft();
        }}
        onCancel={closeDraft}
        onDelete={() => {
          onDelete(comment.id);
          // The note and its buttons go away; keep keyboard focus in this file.
          window.setTimeout(
            () => sectionRef.current?.querySelector<HTMLButtonElement>("[data-file-comment]")?.focus(),
            0,
          );
        }}
      />
    ));

  const status = meta?.status;
  return (
    <section
      className="review-file"
      id={fileDomId(index)}
      ref={sectionRef}
      aria-label={patch.path}
    >
      <header className="review-file__head">
        <span className="review-file__path mono" title={patch.path}>
          {patch.path}
        </span>
        {status ? <span className="review-file__status">{fileStatusLabel(status)}</span> : null}
        {meta?.touched ? <span className="touched-tag">{t("reviewDiff.file.touched")}</span> : null}
        {meta && !meta.binary ? (
          <span className="review-file__stats tabular">
            {meta.additions > 0 ? <span className="change-file__add">+{meta.additions}</span> : null}
            {meta.deletions > 0 ? <span className="change-file__del">-{meta.deletions}</span> : null}
          </span>
        ) : null}
        <span className="review-file__spacer" />
        <Button
          label={t("reviewDiff.file.commentLabel", { file: patch.path })}
          variant="ghost"
          size="sm"
          icon={<Icon name="edit" size={12} />}
          className="review-file__comment"
          data-file-comment
          onClick={(event) =>
            openDraft({ mode: "new", key: fileKey, target: { file: patch.path } }, event.currentTarget)
          }
        >
          <span className="review-file__comment-label">{t("reviewDiff.file.comment")}</span>
        </Button>
      </header>

      {fileComments.length || draft?.key === fileKey ? (
        <div className="review-file__notes">
          {renderNotes(fileComments)}
          {draft?.mode === "new" && draft.key === fileKey ? (
            <div className="review-note review-note--editing">
              <ReviewComposer
                initial=""
                label={t("reviewDiff.file.commentLabel", { file: patch.path })}
                submitLabel={t("reviewDiff.addComment")}
                onSubmit={(body) => {
                  onAdd(draft.target, body);
                  closeDraft();
                }}
                onCancel={closeDraft}
              />
            </div>
          ) : null}
        </div>
      ) : null}

      {lines.length ? (
        <div className="review-file__code" role="group" aria-label={t("reviewDiff.file.diffLabel", { file: patch.path })}>
          {lines.map((line, position) => {
            const target = lineTarget(line);
            const anchor = target ? lineAnchor(patch.path, target.side, target.line) : "";
            const notes = anchor ? byAnchor.get(anchor) : undefined;
            const drafting = draft?.mode === "new" && draft.key === anchor && anchor !== "";
            return (
              <div key={position} className="review-row">
                <div className="review-line" data-kind={line.kind}>
                  {target ? (
                    <PlainButton
                      className="review-line__gutter tabular"
                      data-row={position}
                      data-has-notes={notes?.length ? "true" : undefined}
                      tabIndex={position === activeRow ? 0 : -1}
                      aria-label={lineLabel(patch.path, line)}
                      tooltip={lineLabel(patch.path, line)}
                      onFocus={() => setActive(position)}
                      onKeyDown={(event) => onGutterKey(event, position)}
                      onClick={(event) =>
                        openDraft(
                          {
                            mode: "new",
                            key: anchor,
                            target: {
                              file: patch.path,
                              line: target.line,
                              side: target.side,
                              quote: lineContent(line),
                            },
                          },
                          event.currentTarget,
                        )
                      }
                    >
                      <span className="review-line__num">{target.line}</span>
                      <span className="review-line__plus" aria-hidden="true">
                        +
                      </span>
                    </PlainButton>
                  ) : (
                    <span className="review-line__gutter review-line__gutter--blank" aria-hidden="true" />
                  )}
                  <span className="review-line__marker" aria-hidden="true">
                    {line.kind === "add" ? "+" : line.kind === "del" ? "-" : ""}
                  </span>
                  <span className="review-line__code">
                    {line.kind === "add" || line.kind === "del" || line.kind === "context"
                      ? lineContent(line) || " "
                      : line.text}
                  </span>
                </div>
                {notes?.length || drafting ? (
                  <div className="review-row__notes">
                    {notes ? renderNotes(notes) : null}
                    {drafting && draft?.mode === "new" ? (
                      <div className="review-note review-note--editing">
                        <ReviewComposer
                          initial=""
                          label={lineLabel(patch.path, line)}
                          submitLabel={t("reviewDiff.addComment")}
                          onSubmit={(body) => {
                            onAdd(draft.target, body);
                            closeDraft();
                          }}
                          onCancel={closeDraft}
                        />
                      </div>
                    ) : null}
                  </div>
                ) : null}
              </div>
            );
          })}
        </div>
      ) : (
        <p className="review-file__empty">
          {meta?.binary ? t("reviewDiff.file.binary") : t("reviewDiff.file.noLines")}
        </p>
      )}
      {hiddenLines > 0 ? (
        <p className="review-file__empty">
          {t("reviewDiff.hidden", { count: hiddenLines })}
        </p>
      ) : null}
    </section>
  );
}

/**
 * The Changes view's reviewable diff: one section per file with line numbers,
 * a comment button in each line's gutter and a file-level comment button.
 * Keyboard: Tab reaches each file's lines once; arrows, Home/End and
 * PageUp/PageDown move between lines; Enter opens a comment.
 */
export function ReviewDiff({
  files,
  diffFiles,
  comments,
  outdated,
  onAdd,
  onEdit,
  onDelete,
}: ReviewDiffProps): ReactNode {
  const [draft, setDraft] = useState<Draft | null>(null);
  const metaByPath = new Map(diffFiles.map((file) => [file.path, file]));

  let budget = MAX_REVIEW_LINES;
  const sections = files.map((patch) => {
    const shown = patch.lines.slice(0, Math.max(budget, 0));
    budget -= shown.length;
    return { patch, shown, hidden: patch.lines.length - shown.length };
  });

  return (
    <div className="review-diff">
      {sections.map(({ patch, shown, hidden }, index) => (
        <FileSection
          key={`${index}-${patch.path}`}
          index={index}
          patch={patch}
          meta={metaByPath.get(patch.path)}
          lines={shown}
          hiddenLines={hidden}
          comments={comments}
          outdated={outdated}
          draft={draft}
          setDraft={setDraft}
          onAdd={onAdd}
          onEdit={onEdit}
          onDelete={onDelete}
        />
      ))}
    </div>
  );
}

/** Scrolls a file's section into view and focuses its comment button. */
export function jumpToReviewFile(index: number): void {
  const section = document.getElementById(fileDomId(index));
  if (!section) return;
  section.scrollIntoView({ block: "start", behavior: "smooth" });
  section.querySelector<HTMLButtonElement>("[data-file-comment]")?.focus({ preventScroll: true });
}
