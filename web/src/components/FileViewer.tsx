import { lazy, useCallback, useMemo, useState, type MouseEvent, type ReactNode } from "react";
import type { ProjectFile } from "../lib/api";
import { formatDateTime } from "../lib/format";
import { fileSize, isMarkdownFile, lineNumbers, resolveProjectLink } from "../lib/files";
import { CopyButton } from "./CopyButton";
import { Dialog } from "./Dialog";
import { Icon } from "./Icon";
import { LazyContent } from "./LazyContent";
import { Button } from "@astryxdesign/core/Button";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";
import { t } from "../i18n";

const Markdown = lazy(() => import("./Markdown").then(({ Markdown }) => ({ default: Markdown })));

type MarkdownMode = "rendered" | "plain";

const MODE_KEY = "platform.files.markdown";
const WRAP_KEY = "platform.files.wrap";

/** The server returns at most this much text per file. */
const TEXT_LIMIT = 1 << 20;

/**
 * What the viewer shows: a project file, or a stored file (a skill's
 * supporting file) that has no modification time but may be executable.
 */
export type ViewerFile = Omit<ProjectFile, "modified_at"> & {
  modified_at?: string;
  executable?: boolean;
};

function readStored(key: string): string | null {
  try {
    return window.localStorage.getItem(key);
  } catch {
    return null;
  }
}

function store(key: string, value: string): void {
  try {
    window.localStorage.setItem(key, value);
  } catch {
    // A blocked storage API only costs the preference across reloads.
  }
}

/**
 * Read-only overlay for one file. Text files show as numbered plain text;
 * markdown files can switch between the rendered document and its source.
 * Relative links in rendered markdown open the linked file here (onNavigate)
 * instead of navigating the panel.
 */
export function FileViewer({
  file,
  notice,
  busy,
  rootLabel = t("fileViewer.projectRoot"),
  onClose,
  onNavigate,
}: {
  file: ViewerFile | null;
  /** A link the viewer could not follow (not text, missing, outside). */
  notice: string | null;
  busy: boolean;
  /** Shown instead of the path for a file at the top of its folder. */
  rootLabel?: string;
  onClose: () => void;
  onNavigate: (path: string) => void;
}): ReactNode {
  const [mode, setMode] = useState<MarkdownMode>(() =>
    readStored(MODE_KEY) === "plain" ? "plain" : "rendered",
  );
  const [wrap, setWrap] = useState(() => readStored(WRAP_KEY) === "1");

  const markdown = file ? isMarkdownFile(file) : false;
  const showRendered = markdown && mode === "rendered";

  const chooseMode = (next: MarkdownMode) => {
    setMode(next);
    store(MODE_KEY, next);
  };

  const toggleWrap = () => {
    setWrap((value) => {
      store(WRAP_KEY, value ? "0" : "1");
      return !value;
    });
  };

  // Rendered markdown keeps its own <a> elements; intercept relative ones so
  // "docs/x.md" opens that file rather than a panel route that does not exist.
  const onDocClick = useCallback(
    (event: MouseEvent<HTMLDivElement>) => {
      if (!file || event.defaultPrevented || event.button !== 0) return;
      if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
      const anchor = (event.target as Element).closest("a");
      if (!anchor) return;
      const href = anchor.getAttribute("href") ?? "";
      if (href.startsWith("#")) {
        event.preventDefault();
        return;
      }
      const target = resolveProjectLink(file.path, href);
      if (target === null) return;
      event.preventDefault();
      onNavigate(target);
    },
    [file, onNavigate],
  );

  const gutter = useMemo(
    () => (file && !showRendered && !wrap ? lineNumbers(file.content) : ""),
    [file, showRendered, wrap],
  );

  return (
    <Dialog
      open={file !== null}
      onClose={onClose}
      title={file?.name ?? t("fileViewer.file")}
      width={1120}
      className="file-viewer"
      bleed
    >
      {file ? (
        <>
          <div className="file-viewer__bar">
            <div className="file-viewer__meta">
              {file.path === file.name ? (
                <span className="file-viewer__path">{rootLabel}</span>
              ) : (
                <span className="file-viewer__path mono" title={file.path}>
                  {file.path}
                </span>
              )}
              <span className="file-viewer__facts">
                {[
                  fileSize(file.size),
                  file.media_type,
                  file.executable ? t("fileViewer.executable") : "",
                  file.modified_at ? t("fileViewer.modified", { time: formatDateTime(file.modified_at) }) : "",
                ]
                  .filter(Boolean)
                  .join(" · ")}
              </span>
            </div>
            <div className="file-viewer__tools">
              {markdown ? (
                <SegmentedControl
                  label={t("fileViewer.markdownView")}
                  size="sm"
                  value={mode}
                  onChange={(value) => chooseMode(value === "plain" ? "plain" : "rendered")}
                >
                  <SegmentedControlItem value="rendered" label={t("fileViewer.rendered")} />
                  <SegmentedControlItem value="plain" label={t("fileViewer.plain")} />
                </SegmentedControl>
              ) : null}
              {!showRendered ? (
                <Button
                  label={t("fileViewer.wrap")}
                  variant="ghost"
                  size="sm"
                  tooltip={t("fileViewer.wrapTooltip")}
                  className="file-viewer__wrap"
                  aria-pressed={wrap}
                  onClick={toggleWrap}
                />
              ) : null}
              <CopyButton value={file.content} label={t("fileViewer.copy")} />
            </div>
          </div>

          {notice ? (
            <p className="file-viewer__notice" role="status">
              <Icon name="info" size={15} />
              <span>{notice}</span>
            </p>
          ) : null}
          {file.truncated ? (
            <p className="file-viewer__notice">
              <Icon name="info" size={15} />
              <span>
                {t("fileViewer.truncated", { shown: fileSize(TEXT_LIMIT), size: fileSize(file.size) })}
              </span>
            </p>
          ) : null}

          <div className="file-viewer__body" aria-busy={busy}>
            {file.content === "" ? (
              <p className="file-viewer__empty">{t("fileViewer.empty")}</p>
            ) : showRendered ? (
              <div className="file-viewer__doc" onClick={onDocClick}>
                <LazyContent pending={<p role="status">{t("fileViewer.loadingPreview")}</p>}>
                  <Markdown content={file.content} />
                </LazyContent>
              </div>
            ) : (
              <div
                className="file-viewer__code"
                data-wrap={wrap}
                tabIndex={0}
                role="region"
                aria-label={t("fileViewer.contents", { name: file.name })}
              >
                {!wrap ? (
                  <pre className="file-viewer__gutter" aria-hidden="true">
                    {gutter}
                  </pre>
                ) : null}
                <pre className="file-viewer__text">
                  <code>{file.content}</code>
                </pre>
              </div>
            )}
          </div>
        </>
      ) : null}
    </Dialog>
  );
}
