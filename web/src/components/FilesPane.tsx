import { canOperate, useViewer } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import {
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useState,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import {
  errorMessage,
  getProjectFile,
  getProjectGitStatus,
  getProjectTree,
  type GitFileStatus,
  type Project,
  type ProjectFile,
  type ProjectGitStatus,
  type ProjectTreeEntry,
} from "../lib/api";
import {
  fileSize,
  gitBadge,
  gitDecorations,
  gitLabel,
  gitStatusFor,
  unsupportedFileMessage,
} from "../lib/files";
import { shortPath } from "../lib/format";
import { t } from "../i18n";
import { BranchFetch } from "./BranchFetch";
import { BranchPull } from "./BranchPull";
import { BranchSwitcher } from "./BranchSwitcher";
import { FileViewer } from "./FileViewer";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";

type DirState =
  | { status: "loading" }
  | { status: "ready"; entries: ProjectTreeEntry[]; truncated: boolean; hiddenSecrets: number }
  | { status: "error"; message: string };

type Row =
  | { kind: "entry"; entry: ProjectTreeEntry; depth: number; parent: string; posinset: number; setsize: number }
  | { kind: "note"; key: string; depth: number; tone: "loading" | "empty" | "error" | "truncated"; text: string; dir: string };

type Notice = { path: string; text: string; tone: "info" | "error" };

/**
 * The project's working directory as a collapsible tree. Folders load one
 * level at a time when expanded; clicking a text file opens it in the viewer
 * overlay, and anything else gets a one-line explanation instead. The server
 * confines every read to the project root.
 *
 * In a git checkout, names take VS Code's git colours with a status letter
 * (a dot on folders holding changes); ignored paths are dimmed. The status is
 * read alongside the tree, so it refreshes whenever the tree does. A bar under
 * the header shows the checked-out branch and switches it (BranchSwitcher).
 */
export function FilesPane({
  project,
  open,
  onClose,
}: {
  project: Project;
  open: boolean;
  onClose: () => void;
}): ReactNode {
  // Switching, fetching and pulling change the checkout the pane reads: for
  // a project on a remote runner (or a pool of them) the one on that runner,
  // where they run too.
  const operates = canOperate(useViewer().role);
  const [dirs, setDirs] = useState<Record<string, DirState>>({});
  const [expanded, setExpanded] = useState<Set<string>>(() => new Set());
  const [focused, setFocused] = useState<string | null>(null);
  const [opening, setOpening] = useState<string | null>(null);
  const [notice, setNotice] = useState<Notice | null>(null);
  const [viewer, setViewer] = useState<ProjectFile | null>(null);
  // The file last opened in the viewer stays marked after it closes.
  const [selected, setSelected] = useState<string | null>(null);
  const [viewerNotice, setViewerNotice] = useState<string | null>(null);
  const [refreshing, setRefreshing] = useState(false);
  const [gitStatus, setGitStatus] = useState<ProjectGitStatus | null>(null);

  const alive = useRef(true);
  const treeRef = useRef<HTMLDivElement | null>(null);
  const rowRefs = useRef(new Map<string, HTMLDivElement>());
  const focusPending = useRef(false);
  const dirsRef = useRef(dirs);
  dirsRef.current = dirs;
  const expandedRef = useRef(expanded);
  expandedRef.current = expanded;

  useEffect(() => {
    alive.current = true;
    return () => {
      alive.current = false;
    };
  }, []);

  /** Loads one folder. A quiet reload keeps the old rows until it lands. */
  const loadDir = useCallback(
    async (dir: string, quiet = false): Promise<void> => {
      if (!quiet || dirsRef.current[dir]?.status !== "ready") {
        setDirs((current) => ({ ...current, [dir]: { status: "loading" } }));
      }
      try {
        const tree = await getProjectTree(project.id, dir);
        if (!alive.current) return;
        setDirs((current) => ({
          ...current,
          [dir]: {
            status: "ready",
            entries: tree.entries,
            truncated: Boolean(tree.truncated),
            hiddenSecrets: tree.hidden_secrets ?? 0,
          },
        }));
      } catch (error) {
        if (!alive.current) return;
        setDirs((current) => ({ ...current, [dir]: { status: "error", message: errorMessage(error) } }));
      }
    },
    [project.id],
  );

  /**
   * Reads the project's git status. Colours are a hint, so a failed read
   * leaves the tree plain rather than showing an error; only the latest
   * request may land.
   */
  const gitRequest = useRef(0);
  const loadGitStatus = useCallback(async (): Promise<void> => {
    const ticket = ++gitRequest.current;
    const next = await getProjectGitStatus(project.id).catch(() => null);
    if (alive.current && ticket === gitRequest.current) setGitStatus(next);
  }, [project.id]);

  /** Shows a status a fetch answered with; it outranks any read in flight. */
  const applyGitStatus = useCallback((next: ProjectGitStatus) => {
    gitRequest.current++;
    if (alive.current) setGitStatus(next);
  }, []);

  const onFetched = useCallback(
    (next: ProjectGitStatus, quiet: boolean) => {
      applyGitStatus(next);
      if (quiet) return;
      const behind = next.behind ?? 0;
      setNotice({
        path: "",
        text: !next.upstream
          ? next.remote
            ? t("filesPane.fetched.noBranch", { remote: next.remote, branch: next.branch ?? "" })
            : t("filesPane.fetched.noBranchNoRemote", { branch: next.branch ?? "" })
          : behind > 0
            ? t("filesPane.fetched.behind", {
                upstream: next.upstream,
                branch: next.branch ?? "",
                count: behind,
              })
            : t("filesPane.fetched.upToDate", {
                upstream: next.upstream,
                branch: next.branch ?? "",
              }),
        tone: "info",
      });
    },
    [applyGitStatus],
  );

  const onFetchFailed = useCallback((message: string) => {
    setNotice({ path: "", text: message, tone: "error" });
  }, []);

  /** Reloads the root, every expanded folder and the git status in place. */
  const refreshAll = useCallback(async () => {
    setRefreshing(true);
    const targets = ["", ...Array.from(expandedRef.current)];
    await Promise.all([...targets.map((dir) => loadDir(dir, true)), loadGitStatus()]);
    if (alive.current) setRefreshing(false);
  }, [loadDir, loadGitStatus]);

  // Load the root the first time the pane opens; reopening refreshes what is
  // already loaded, because agents change files while the pane is closed.
  const openedOnce = useRef(false);
  useEffect(() => {
    if (!open) return;
    if (!openedOnce.current) {
      openedOnce.current = true;
      void loadDir("");
      void loadGitStatus();
      return;
    }
    void refreshAll();
  }, [open, loadDir, loadGitStatus, refreshAll]);

  const decorations = useMemo(() => gitDecorations(gitStatus), [gitStatus]);

  const rows = useMemo(() => {
    const out: Row[] = [];
    const walk = (dir: string, depth: number) => {
      const state = dirs[dir];
      if (!state || state.status !== "ready") return;
      const setsize = state.entries.length;
      state.entries.forEach((entry, index) => {
        out.push({ kind: "entry", entry, depth, parent: dir, posinset: index + 1, setsize });
        if (entry.kind !== "dir" || !expanded.has(entry.path)) return;
        const child = dirs[entry.path];
        const noteDepth = depth + 1;
        if (!child || child.status === "loading") {
          out.push({ kind: "note", key: `${entry.path}\u0000loading`, depth: noteDepth, tone: "loading", text: t("common.loading"), dir: entry.path });
        } else if (child.status === "error") {
          out.push({ kind: "note", key: `${entry.path}\u0000error`, depth: noteDepth, tone: "error", text: child.message, dir: entry.path });
        } else if (child.entries.length === 0) {
          out.push({ kind: "note", key: `${entry.path}\u0000empty`, depth: noteDepth, tone: "empty", text: child.hiddenSecrets ? t("filesPane.secretsHidden", { count: child.hiddenSecrets }) : t("filesPane.emptyFolder"), dir: entry.path });
        } else {
          walk(entry.path, noteDepth);
          if (child.truncated) {
            out.push({ kind: "note", key: `${entry.path}\u0000more`, depth: noteDepth, tone: "truncated", text: t("filesPane.firstItems", { count: child.entries.length }), dir: entry.path });
          }
          if (child.hiddenSecrets) {
            out.push({ kind: "note", key: `${entry.path}\u0000secrets`, depth: noteDepth, tone: "truncated", text: t("filesPane.secretsHidden", { count: child.hiddenSecrets }), dir: entry.path });
          }
        }
      });
    };
    walk("", 1);
    return out;
  }, [dirs, expanded]);

  const items = useMemo(
    () => rows.filter((row): row is Extract<Row, { kind: "entry" }> => row.kind === "entry"),
    [rows],
  );

  // Keep exactly one row in the tab order: the focused one, else the first.
  const tabStop = focused && items.some((row) => row.entry.path === focused)
    ? focused
    : items[0]?.entry.path ?? null;

  useEffect(() => {
    if (!focusPending.current || !tabStop) return;
    focusPending.current = false;
    rowRefs.current.get(tabStop)?.focus();
  }, [tabStop, rows]);

  const moveFocus = (path: string) => {
    focusPending.current = true;
    setFocused(path);
    rowRefs.current.get(path)?.focus();
  };

  const toggleDir = useCallback(
    (path: string, force?: boolean) => {
      const isOpen = expandedRef.current.has(path);
      const next = force ?? !isOpen;
      if (next === isOpen) return;
      setExpanded((current) => {
        const copy = new Set(current);
        if (next) copy.add(path);
        else copy.delete(path);
        return copy;
      });
      const state = dirsRef.current[path];
      if (next && (!state || state.status === "error")) void loadDir(path);
    },
    [loadDir],
  );

  const openFile = useCallback(
    async (path: string, from: "tree" | "viewer") => {
      setOpening(path);
      if (from === "tree") setNotice(null);
      try {
        const file = await getProjectFile(project.id, path);
        if (!alive.current) return;
        if (file.text) {
          setViewer(file);
          setViewerNotice(null);
          setSelected(file.path);
        } else if (from === "tree") {
          setNotice({ path, text: unsupportedFileMessage(file), tone: "info" });
        } else {
          setViewerNotice(unsupportedFileMessage(file));
        }
      } catch (error) {
        if (!alive.current) return;
        const text = errorMessage(error);
        if (from === "tree") setNotice({ path, text, tone: "error" });
        else setViewerNotice(t("filesPane.viewerError", { path, error: text }));
      } finally {
        if (alive.current) setOpening(null);
      }
    },
    [project.id],
  );

  const activate = (entry: ProjectTreeEntry) => {
    setFocused(entry.path);
    if (entry.kind === "dir") toggleDir(entry.path);
    else void openFile(entry.path, "tree");
  };

  const onTreeKeyDown = (event: KeyboardEvent<HTMLDivElement>) => {
    if (event.altKey || event.ctrlKey || event.metaKey) return;
    const index = items.findIndex((row) => row.entry.path === tabStop);
    const current = index >= 0 ? items[index] : undefined;
    let handled = true;
    switch (event.key) {
      case "ArrowDown":
        if (index < items.length - 1) moveFocus(items[index + 1].entry.path);
        break;
      case "ArrowUp":
        if (index > 0) moveFocus(items[index - 1].entry.path);
        break;
      case "Home":
        if (items.length) moveFocus(items[0].entry.path);
        break;
      case "End":
        if (items.length) moveFocus(items[items.length - 1].entry.path);
        break;
      case "ArrowRight":
        if (current?.entry.kind === "dir") {
          if (!expanded.has(current.entry.path)) {
            toggleDir(current.entry.path, true);
          } else {
            const next = items[index + 1];
            if (next && next.parent === current.entry.path) moveFocus(next.entry.path);
          }
        }
        break;
      case "ArrowLeft":
        if (current?.entry.kind === "dir" && expanded.has(current.entry.path)) {
          toggleDir(current.entry.path, false);
        } else if (current && current.parent) {
          moveFocus(current.parent);
        }
        break;
      case "Enter":
      case " ":
        if (current) activate(current.entry);
        break;
      case "Escape":
        onClose();
        break;
      default:
        handled = false;
    }
    if (handled) {
      event.preventDefault();
      event.stopPropagation();
    }
  };

  // Opening the pane lands focus in the tree. The root may still be loading,
  // so the pane holds focus until the first row exists, then hands it on —
  // unless the human has moved focus elsewhere in the meantime.
  const paneRef = useRef<HTMLElement | null>(null);
  const focusOnLoad = useRef(false);
  useEffect(() => {
    if (!open) {
      focusOnLoad.current = false;
      return;
    }
    focusOnLoad.current = true;
    const timer = window.setTimeout(() => {
      if (paneRef.current?.contains(document.activeElement)) return;
      paneRef.current?.focus();
    }, 0);
    return () => window.clearTimeout(timer);
  }, [open]);

  useEffect(() => {
    if (!open || !focusOnLoad.current || !tabStop) return;
    const active = document.activeElement;
    const idle =
      !active ||
      active === document.body ||
      active === paneRef.current ||
      active.id === "files-toggle";
    if (!idle) {
      focusOnLoad.current = false;
      return;
    }
    const row = rowRefs.current.get(tabStop);
    if (!row) return;
    focusOnLoad.current = false;
    row.focus();
  }, [open, tabStop, rows]);

  const root = dirs[""];

  return (
    <>
    <aside
      ref={paneRef}
      id="files-pane"
      className="files-pane"
      aria-label={t("filesPane.aria")}
      hidden={!open}
      tabIndex={-1}
      onKeyDown={(event) => {
        if (event.key === "Escape" && !event.defaultPrevented) {
          event.preventDefault();
          onClose();
        }
      }}
    >
      <header className="files-pane__head">
        <div className="files-pane__heading">
          <h2 className="files-pane__title engraved">{t("filesPane.title")}</h2>
          <span className="files-pane__root mono" title={project.path}>
            {shortPath(project.path)}
          </span>
        </div>
        <IconButton
          label={t("filesPane.reload")}
          icon={<Icon name="retry" size={15} />}
          variant="ghost"
          size="sm"
          tooltip={t("filesPane.reload")}
          onClick={() => void refreshAll()}
          isDisabled={refreshing}
        />
        <IconButton
          label={t("filesPane.close")}
          icon={<Icon name="close" size={15} />}
          variant="ghost"
          size="sm"
          tooltip={t("filesPane.closeTooltip")}
          onClick={onClose}
        />
      </header>

      {gitStatus?.git ? (
        <div className="files-pane__bar">
          {operates ? (
            <>
              <BranchSwitcher
                project={project}
                status={gitStatus}
                onSwitched={(checkout) => {
                  setNotice({
                    path: "",
                    text: checkout.branch
                      ? t("filesPane.switched", { branch: checkout.branch })
                      : t("filesPane.switchedBranch"),
                    tone: "info",
                  });
                  void refreshAll();
                }}
                onOutdated={() => void refreshAll()}
              />
              <BranchFetch
                project={project}
                status={gitStatus}
                open={open}
                onFetched={onFetched}
                onFailed={onFetchFailed}
              />
              <BranchPull
                project={project}
                status={gitStatus}
                onPulled={(pull) => {
                  setNotice({
                    path: "",
                    text:
                      pull.commits > 0
                        ? t("filesPane.pulled", {
                            count: pull.commits,
                            upstream: pull.upstream,
                            branch: pull.branch,
                          })
                        : t("filesPane.pullUpToDate", { branch: pull.branch, upstream: pull.upstream }),
                    tone: "info",
                  });
                  void refreshAll();
                }}
                onFailed={(message) => {
                  setNotice({ path: "", text: message, tone: "error" });
                  void refreshAll();
                }}
              />
            </>
          ) : (
            <span className="mono">{gitStatus.branch ?? t("branchSwitcher.detachedAt", { sha: gitStatus.head?.slice(0, 7) ?? "" })}</span>
          )}
        </div>
      ) : null}

      <div className="files-pane__scroll">
        {!root || root.status === "loading" ? (
          <div className="files-pane__loading" aria-label={t("filesPane.loading")}>
            <Skeleton width="62%" height={14} />
            <Skeleton width="48%" height={14} />
            <Skeleton width="70%" height={14} />
            <Skeleton width="40%" height={14} />
          </div>
        ) : null}

        {root?.status === "error" ? (
          <div className="files-pane__state">
            <p>{root.message}</p>
            <Button label={t("common.tryAgain")} size="sm" onClick={() => void loadDir("")} />
          </div>
        ) : null}

        {root?.status === "ready" && root.entries.length === 0 ? (
          <p className="files-pane__state">
            {root.hiddenSecrets ? t("filesPane.secretsHidden", { count: root.hiddenSecrets }) : t("filesPane.empty")}
          </p>
        ) : null}

        {root?.status === "ready" && root.entries.length > 0 ? (
          <div
            ref={treeRef}
            className="file-tree"
            role="tree"
            aria-label={t("filesPane.tree.aria", { name: project.name })}
            onKeyDown={onTreeKeyDown}
          >
            {rows.map((row) => {
              if (row.kind === "note") {
                return (
                  <div
                    key={row.key}
                    className="file-tree__note"
                    data-tone={row.tone}
                    role="none"
                    style={{ paddingLeft: indent(row.depth) + 22 }}
                  >
                    <span>{row.text}</span>
                    {row.tone === "error" ? (
                      <PlainButton
                        label={t("common.retry")}
                        className="link-button"
                        onClick={() => void loadDir(row.dir)}
                      />
                    ) : null}
                  </div>
                );
              }
              const { entry } = row;
              const isDir = entry.kind === "dir";
              const isOpen = isDir && expanded.has(entry.path);
              const isSelected = selected === entry.path;
              const git: GitFileStatus | null = decorations
                ? gitStatusFor(decorations, entry.path, isDir)
                : null;
              const badge = git ? gitBadge(git, isDir) : "";
              const gitText = git ? gitLabel(git, isDir) : "";
              return (
                <div
                  key={entry.path}
                  ref={(node) => {
                    if (node) rowRefs.current.set(entry.path, node);
                    else rowRefs.current.delete(entry.path);
                  }}
                  className="file-tree__row"
                  role="treeitem"
                  aria-level={row.depth}
                  aria-posinset={row.posinset}
                  aria-setsize={row.setsize}
                  aria-expanded={isDir ? isOpen : undefined}
                  aria-selected={isSelected}
                  aria-busy={opening === entry.path || undefined}
                  data-kind={entry.kind}
                  data-hidden={entry.hidden || undefined}
                  data-git={git ?? undefined}
                  tabIndex={entry.path === tabStop ? 0 : -1}
                  title={[entry.path, isDir ? "" : fileSize(entry.size), gitText]
                    .filter(Boolean)
                    .join(" · ")}
                  style={{ paddingLeft: indent(row.depth) }}
                  onClick={() => activate(entry)}
                  onFocus={() => setFocused(entry.path)}
                >
                  <span className="file-tree__twisty" aria-hidden="true">
                    {isDir ? (
                      <Icon name={isOpen ? "chevron-down" : "chevron-right"} size={14} />
                    ) : null}
                  </span>
                  <Icon name={isDir ? "folder" : "file"} size={15} className="file-tree__icon" />
                  <span className="file-tree__name">{entry.name}</span>
                  {gitText ? <span className="sr-only">{t("filesPane.gitSr", { label: gitText })}</span> : null}
                  {opening === entry.path ? (
                    <span className="file-tree__busy" aria-hidden="true" />
                  ) : null}
                  {badge ? (
                    <span className="file-tree__git" aria-hidden="true">
                      {badge}
                    </span>
                  ) : null}
                </div>
              );
            })}
            {root.truncated ? (
              <div className="file-tree__note" data-tone="truncated" role="none">
                {t("filesPane.firstItems", { count: root.entries.length })}
              </div>
            ) : null}
            {root.hiddenSecrets ? (
              <div className="file-tree__note" data-tone="truncated" role="none">
                {t("filesPane.secretsHidden", { count: root.hiddenSecrets })}
              </div>
            ) : null}
          </div>
        ) : null}
      </div>

      <div className="files-pane__status" role="status" aria-live="polite">
        {notice ? (
          <div className="files-pane__notice" data-tone={notice.tone}>
            <Icon name={notice.tone === "error" ? "warning" : "info"} size={15} />
            <span>{notice.text}</span>
            <IconButton
              label={t("common.dismiss")}
              icon={<Icon name="close" size={13} />}
              variant="ghost"
              size="sm"
              tooltip={t("common.dismiss")}
              onClick={() => setNotice(null)}
              className="files-pane__notice-close"
            />
          </div>
        ) : null}
      </div>
    </aside>

    {/* A sibling, not a child: the viewer is a modal portal, and React would
        otherwise bubble its key events through the pane's handlers. */}
    {viewer ? (
      <FileViewer
        file={viewer}
        notice={viewerNotice}
        busy={opening !== null}
        onClose={() => {
          setViewer(null);
          setViewerNotice(null);
        }}
        onNavigate={(path) => void openFile(path, "viewer")}
      />
    ) : null}
    </>
  );
}

/** Left padding for a row at an ARIA level (1 is the project root). */
function indent(depth: number): number {
  return 8 + (depth - 1) * 16;
}
