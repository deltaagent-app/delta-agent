import { useViewer, canOperate, isAdmin, usePeople } from "../lib/viewer";
import {
  Fragment,
  useCallback,
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type DragEvent,
  type ReactNode,
} from "react";
import {
  createIssueView,
  deleteIssueView,
  errorMessage,
  listIssueLabels,
  listIssues,
  listIssueViews,
  moveIssue,
  updateIssueView,
  type Issue,
  type IssueGroupBy,
  type IssueLayout,
  type IssuePriority,
  type IssueStatus,
  type IssueView,
  type IssueViewFilters,
  type MoveIssueInput,
  getIssueTracker,
  userName,
} from "../lib/api";
import { t, tRich } from "../i18n";
import { ErrorText } from "../components/ErrorText";
import { PageTitle } from "../components/PageHelp";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { formatList, formatNumber, formatRelative } from "../lib/format";
import {
  BOARD_STATUSES,
  isParkedStatus,
  byRank,
  filtersToParams,
  groupIssues,
  hasFilters,
  issueHref,
  issueStatusLabel,
  isUserAssignee,
  PRIORITY_CHOICES,
  priorityLabel,
  provideNewIssueDefaults,
  sameFilters,
  type IssueGroup,
  type NewIssueDefaults,
} from "../lib/issues";
import { trackerName } from "../lib/issueTracker";
import { useProject } from "../lib/project";
import { Link, useLocation, useNavigate } from "../lib/router";
import { useSettingLink } from "../lib/settingLinks";
import { useServerEvents } from "../lib/serverEvents";
import { useKeyboard } from "../lib/shortcuts";
import { ConfirmDialog } from "../components/ConfirmDialog";
import { Dialog } from "../components/Dialog";
import { EmptyState } from "../components/EmptyState";
import { Icon } from "../components/Icon";
import { IssuePickers, type PickerKind } from "../components/IssuePickers";
import { IssueTrackerDialog } from "../components/IssueTrackerDialog";
import {
  AssigneeMark,
  BlockedMarker,
  IssueLabels,
  IssueLamp,
  IssueOrigin,
  PriorityMark,
  SubIssueProgress,
} from "../components/IssueMarks";
import { KeyHint } from "../components/KeyHint";
import { MoreMenu } from "../components/SaveAsMenu";
import { PanelTabs, Tab } from "../components/PanelTabs";
import { SkeletonRows } from "../components/Skeleton";
import { StatusPill } from "../components/StatusPill";
import { TriageInbox } from "../components/TriageInbox";
import { VStack } from "@astryxdesign/core/VStack";
import { Button } from "@astryxdesign/core/Button";
import { PlainButton, TextInput } from "../lib/astryx";
import { CheckboxInput } from "@astryxdesign/core/CheckboxInput";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { Selector } from "@astryxdesign/core/Selector";
import { IconButton } from "@astryxdesign/core/IconButton";
import { SegmentedControl, SegmentedControlItem } from "@astryxdesign/core/SegmentedControl";

interface WorkingView {
  layout: IssueLayout;
  group_by: IssueGroupBy;
  filters: IssueViewFilters;
}

const DEFAULT_VIEW: WorkingView = { layout: "list", group_by: "status", filters: {} };
const STORAGE_KEY = "platform.issues.view";
const OPEN_STATUSES: IssueStatus[] = ["backlog", "todo", "in_progress", "in_review"];
const FILTER_STATUSES: IssueStatus[] = [
  "backlog",
  "todo",
  "in_progress",
  "in_review",
  "done",
  "cancelled",
];

const GROUP_BYS: IssueGroupBy[] = ["status", "priority", "assignee", "label", "none"];

function groupByLabel(groupBy: IssueGroupBy): string {
  switch (groupBy) {
    case "status":
      return t("issues.groupBy.status");
    case "priority":
      return t("issues.groupBy.priority");
    case "assignee":
      return t("issues.groupBy.assignee");
    case "label":
      return t("issues.groupBy.label");
    case "none":
      return t("issues.groupBy.none");
  }
}

function readStoredView(): WorkingView {
  try {
    const raw = window.localStorage.getItem(STORAGE_KEY);
    if (!raw) return DEFAULT_VIEW;
    const parsed = JSON.parse(raw) as Partial<WorkingView>;
    return {
      layout: parsed.layout === "board" ? "board" : "list",
      group_by: parsed.group_by && GROUP_BYS.includes(parsed.group_by) ? parsed.group_by : "status",
      filters: parsed.filters && typeof parsed.filters === "object" ? parsed.filters : {},
    };
  } catch {
    return DEFAULT_VIEW;
  }
}

function writeStoredView(view: WorkingView): void {
  try {
    window.localStorage.setItem(STORAGE_KEY, JSON.stringify(view));
  } catch {
    // A per-viewer convenience; losing it is harmless.
  }
}

function viewOf(view: IssueView): WorkingView {
  return { layout: view.layout, group_by: view.group_by, filters: view.filters ?? {} };
}

/** The statuses a view lists. Triage and deferred have their own tabs; closed work is opt-in. */
function listedStatuses(view: WorkingView): IssueStatus[] {
  if (view.filters.status?.length) {
    return FILTER_STATUSES.filter((status) => view.filters.status?.includes(status)).concat(
      view.filters.status.filter(isParkedStatus),
    );
  }
  if (view.layout === "board") {
    return view.filters.show_closed
      ? BOARD_STATUSES
      : BOARD_STATUSES.filter((status) => status !== "cancelled");
  }
  return view.filters.show_closed ? FILTER_STATUSES : OPEN_STATUSES;
}

/** Local re-rank, mirroring the server, so a move shows before the refetch. */
function applyMove(list: Issue[], id: string, input: MoveIssueInput): Issue[] {
  const issue = list.find((item) => item.id === id);
  if (!issue) return list;
  const status = input.status ?? issue.status;
  const peers = list
    .filter((item) => item.id !== id && item.status === status)
    .sort(byRank);
  let order: number;
  const before = input.before_id ? peers.findIndex((item) => item.id === input.before_id) : -1;
  const after = input.after_id ? peers.findIndex((item) => item.id === input.after_id) : -1;
  if (before >= 0) {
    order =
      before > 0
        ? (peers[before - 1].sort_order + peers[before].sort_order) / 2
        : peers[before].sort_order - 1024;
  } else if (after >= 0) {
    order =
      after < peers.length - 1
        ? (peers[after].sort_order + peers[after + 1].sort_order) / 2
        : peers[after].sort_order + 1024;
  } else {
    order = peers.length ? peers[0].sort_order - 1024 : 0;
  }
  return list.map((item) => (item.id === id ? { ...item, status, sort_order: order } : item));
}

type Cursor = { group: string; id: string };

export function Issues({
  onNewIssue,
}: {
  onNewIssue: (defaults?: NewIssueDefaults) => void;
}): ReactNode {
  const { role, user } = useViewer();
  const viewerId = user?.id;
  const operates = canOperate(role);
  const admin = isAdmin(role);
  const people = usePeople();
  const location = useLocation();
  const navigate = useNavigate();
  const { project, activeProjects, ready, select } = useProject();
  const tab = new URLSearchParams(location.search).get("view") || "all";
  /** The tab of issues kept outside the workflow, when one is open. */
  const parkedTab = tab === "triage" || tab === "deferred" ? tab : null;

  /* ── Data ──────────────────────────────────────────────────────────────── */

  const [refreshKey, setRefreshKey] = useState(0);
  const refreshTimer = useRef(0);
  const scheduleRefresh = useCallback((delay: number) => {
    window.clearTimeout(refreshTimer.current);
    refreshTimer.current = window.setTimeout(() => setRefreshKey((value) => value + 1), delay);
  }, []);
  useEffect(() => () => window.clearTimeout(refreshTimer.current), []);

  useServerEvents((event) => {
    if (event.type.startsWith("issue.") || event.type === "resync") scheduleRefresh(60);
    else if (event.type === "task.updated" || event.type === "task.created") scheduleRefresh(400);
  });

  const viewsApi = useApi((signal) => listIssueViews(signal), [project?.id, refreshKey]);
  const [trackerOpen, setTrackerOpen] = useState(false);
  // A link to the tracker (lib/settingLinks.ts) opens it for the project it names.
  const { link, done } = useSettingLink();
  useEffect(() => {
    if (link?.setting !== "issue_tracker" || !ready) return;
    if (activeProjects.some((item) => item.id === link.project)) {
      select(link.project);
      if (operates) setTrackerOpen(true);
    }
    done();
  }, [link, ready, activeProjects, operates, select, done]);
  const trackerApi = useApi((signal) => getIssueTracker(signal), [project?.id, refreshKey]);
  const tracker = trackerApi.data?.tracker ?? null;
  const views = viewsApi.data?.views ?? [];
  const savedView = views.find((view) => view.id === tab);

  const [working, setWorking] = useState<WorkingView>(readStoredView);
  useEffect(() => {
    if (tab === "all") setWorking(readStoredView());
    else if (savedView) setWorking(viewOf(savedView));
  }, [tab, savedView?.id, savedView?.updated_at]); // eslint-disable-line react-hooks/exhaustive-deps

  const updateWorking = (patch: Partial<WorkingView>) => {
    setWorking((current) => {
      const next = { ...current, ...patch };
      if (tab === "all") writeStoredView(next);
      return next;
    });
  };
  const setFilters = (patch: Partial<IssueViewFilters>) =>
    updateWorking({ filters: { ...working.filters, ...patch } });

  const statuses = useMemo(() => listedStatuses(working), [working]);
  const listParams = useMemo(
    () => ({ ...filtersToParams(working.filters), status: statuses }),
    [working.filters, statuses],
  );

  const issuesApi = useApi(
    (signal) => listIssues(listParams, signal),
    [refreshKey, project?.id, listParams],
    { enabled: !parkedTab },
  );
  // Triage and deferred together: each has a tab with its count.
  const parkedApi = useApi(
    (signal) => listIssues({ status: ["triage", "deferred"] }, signal),
    [refreshKey, project?.id],
  );
  const labelsApi = useApi((signal) => listIssueLabels(signal), [project?.id, refreshKey]);

  const counts =
    (parkedTab ? parkedApi.data?.counts : undefined) ?? issuesApi.data?.counts ?? parkedApi.data?.counts ?? {};
  const openCount = OPEN_STATUSES.reduce((sum, status) => sum + (counts[status] ?? 0), 0);
  const triageCount = counts.triage ?? 0;
  const deferredCount = counts.deferred ?? 0;
  const projectTotal = Object.values(counts).reduce((sum, value) => sum + (value ?? 0), 0);
  const issues = issuesApi.data?.issues ?? [];
  const parked = useMemo(
    () => (parkedApi.data?.issues ?? []).filter((issue) => issue.status === parkedTab),
    [parkedApi.data, parkedTab],
  );

  const board = !parkedTab && working.layout === "board";
  const groups: IssueGroup[] = useMemo(() => {
    if (parkedTab) {
      return [{ key: parkedTab, title: issueStatusLabel(parkedTab), status: parkedTab, issues: parked }];
    }
    if (board) {
      return statuses.map((status) => ({
        key: status,
        title: issueStatusLabel(status),
        status,
        issues: issues.filter((issue) => issue.status === status).sort(byRank),
      }));
    }
    return groupIssues(issues, working.group_by, statuses, viewerId).filter(
      (group) => group.issues.length > 0,
    );
  }, [parkedTab, board, issues, parked, statuses, working.group_by, viewerId]);

  /* ── Selection and keyboard ────────────────────────────────────────────── */

  const [cursor, setCursor] = useState<Cursor | null>(null);
  const focusCursor = useRef(false);
  const cursorKey = cursor ? `${cursor.group}:${cursor.id}` : "";

  useEffect(() => {
    if (!cursor) return;
    const group = groups.find((item) => item.key === cursor.group);
    const stillThere =
      group && (cursor.id === "" ? board : group.issues.some((issue) => issue.id === cursor.id));
    if (!stillThere) {
      // The row moved (another group) or left the view: follow it, else drop.
      const moved = groups.find((item) => item.issues.some((issue) => issue.id === cursor.id));
      setCursor(moved ? { group: moved.key, id: cursor.id } : null);
    }
  }, [groups, cursor, board]);

  useEffect(() => {
    if (!focusCursor.current || !cursorKey) return;
    focusCursor.current = false;
    const element = document.querySelector<HTMLElement>(
      `[data-cursor="${CSS.escape(cursorKey)}"]`,
    );
    element?.focus({ preventScroll: false });
    element?.scrollIntoView({ block: "nearest", inline: "nearest" });
  }, [cursorKey]);

  const moveCursor = (next: Cursor | null) => {
    if (!next) return;
    focusCursor.current = true;
    setCursor(next);
  };

  const flat = useMemo(
    () => groups.flatMap((group) => group.issues.map((issue) => ({ group: group.key, id: issue.id }))),
    [groups],
  );

  const step = (delta: number) => {
    if (board) {
      const column = groups.find((group) => group.key === cursor?.group) ?? groups.find((g) => g.issues.length) ?? groups[0];
      if (!column) return;
      const index = column.issues.findIndex((issue) => issue.id === cursor?.id);
      const nextIndex = Math.max(0, Math.min(column.issues.length - 1, index + delta));
      const target = column.issues[index < 0 ? 0 : nextIndex];
      moveCursor({ group: column.key, id: target?.id ?? "" });
      return;
    }
    if (!flat.length) return;
    const index = flat.findIndex((item) => item.group === cursor?.group && item.id === cursor?.id);
    const next = index < 0 ? (delta > 0 ? 0 : flat.length - 1) : Math.max(0, Math.min(flat.length - 1, index + delta));
    moveCursor(flat[next]);
  };

  const stepColumn = (delta: number) => {
    if (!board || !groups.length) return;
    const current = Math.max(0, groups.findIndex((group) => group.key === cursor?.group));
    const nextIndex = Math.max(0, Math.min(groups.length - 1, current + delta));
    const column = groups[nextIndex];
    const position = cursor
      ? Math.max(0, groups[current].issues.findIndex((issue) => issue.id === cursor.id))
      : 0;
    const target = column.issues[Math.min(position, column.issues.length - 1)];
    moveCursor({ group: column.key, id: target?.id ?? "" });
  };

  const selectedIssue = useMemo(() => {
    if (!cursor?.id) return null;
    const group = groups.find((item) => item.key === cursor.group);
    return group?.issues.find((issue) => issue.id === cursor.id) ?? null;
  }, [groups, cursor]);

  const [picker, setPicker] = useState<{ kind: PickerKind; issue: Issue } | null>(null);
  const openPicker = (kind: PickerKind) => {
    if (operates && selectedIssue) setPicker({ kind, issue: selectedIssue });
  };

  const runMove = async (issue: Issue, input: MoveIssueInput, success?: string) => {
    if (!operates) return;
    issuesApi.setData((current) =>
      current ? { ...current, issues: applyMove(current.issues, issue.id, input) } : current,
    );
    if (input.status) {
      const nextGroup = board ? input.status : working.group_by === "status" ? input.status : null;
      if (nextGroup && cursor?.id === issue.id) setCursor({ group: nextGroup, id: issue.id });
    }
    try {
      await moveIssue(issue.id, input);
      if (success) toast.success(success);
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      scheduleRefresh(0);
    }
  };

  /** Shift+J/K: re-rank the selected issue among its neighbours. */
  const shiftWithinGroup = (delta: number) => {
    if (!operates || !selectedIssue || !cursor || parkedTab) return;
    const group = groups.find((item) => item.key === cursor.group);
    if (!group) return;
    const index = group.issues.findIndex((issue) => issue.id === selectedIssue.id);
    const neighbour = group.issues[index + delta];
    if (!neighbour) return;
    focusCursor.current = true;
    void runMove(
      selectedIssue,
      delta > 0 ? { after_id: neighbour.id } : { before_id: neighbour.id },
    );
  };

  /** Shift+H/L on the board: carry the selected issue to the next column. */
  const shiftColumn = (delta: number) => {
    if (!operates || !board || !selectedIssue || !cursor) return;
    const current = groups.findIndex((group) => group.key === cursor.group);
    const target = groups[current + delta];
    if (!target?.status) return;
    const position = groups[current].issues.findIndex((issue) => issue.id === selectedIssue.id);
    const others = target.issues.filter((issue) => issue.id !== selectedIssue.id);
    const input: MoveIssueInput = { status: target.status };
    if (others[position]) input.before_id = others[position].id;
    else if (others.length) input.after_id = others[others.length - 1].id;
    focusCursor.current = true;
    void runMove(
      selectedIssue,
      input,
      t("issues.toast.moved", { identifier: selectedIssue.identifier, status: issueStatusLabel(target.status) }),
    );
  };

  useKeyboard([
    { keys: "j", handler: (event) => (event.shiftKey ? shiftWithinGroup(1) : step(1)) },
    { keys: "k", handler: (event) => (event.shiftKey ? shiftWithinGroup(-1) : step(-1)) },
    { keys: "down", handler: () => step(1) },
    { keys: "up", handler: () => step(-1) },
    {
      keys: "h",
      handler: (event) => (event.shiftKey ? shiftColumn(-1) : stepColumn(-1)),
    },
    {
      keys: "l",
      handler: (event) => {
        if (board) {
          if (event.shiftKey) shiftColumn(1);
          else stepColumn(1);
        } else openPicker("labels");
      },
    },
    ...(board
      ? [
          { keys: "left", handler: () => stepColumn(-1) },
          { keys: "right", handler: () => stepColumn(1) },
        ]
      : []),
    { keys: "#", handler: () => openPicker("labels") },
    { keys: "s", handler: () => openPicker("status") },
    { keys: "p", handler: () => openPicker("priority") },
    { keys: "a", handler: () => openPicker("assignee") },
    {
      keys: "enter",
      preventDefault: false,
      handler: (event) => {
        // Enter on a focused button or field keeps its own meaning; it opens
        // the selected issue only from a row or from the page itself.
        const target = event.target instanceof HTMLElement ? event.target : null;
        const onRow = Boolean(target?.closest("[data-cursor]"));
        if (target && target !== document.body && !onRow) return;
        if (!selectedIssue) return;
        event.preventDefault();
        navigate(issueHref(selectedIssue));
      },
    },
  ]);

  /* ── New issue defaults: `c` creates in the focused group ──────────────── */

  const defaultsRef = useRef<() => NewIssueDefaults | undefined>(() => undefined);
  defaultsRef.current = () => {
    if (tab === "triage") return undefined;
    if (tab === "deferred") return { status: "deferred" };
    const group = groups.find((item) => item.key === cursor?.group);
    return group ? groupDefaults(group, board ? "status" : working.group_by) : undefined;
  };
  useEffect(() => provideNewIssueDefaults(() => defaultsRef.current()), []);

  /* ── Drag and drop on the board ────────────────────────────────────────── */

  const [dragId, setDragId] = useState<string | null>(null);
  const [dropAt, setDropAt] = useState<{ status: IssueStatus; index: number } | null>(null);

  const onColumnDragOver = (event: DragEvent<HTMLElement>, status: IssueStatus) => {
    if (!dragId) return;
    event.preventDefault();
    event.dataTransfer.dropEffect = "move";
    const cards = Array.from(
      event.currentTarget.querySelectorAll<HTMLElement>("[data-card-id]"),
    ).filter((card) => card.dataset.cardId !== dragId);
    let index = cards.length;
    for (let position = 0; position < cards.length; position += 1) {
      const rect = cards[position].getBoundingClientRect();
      if (event.clientY < rect.top + rect.height / 2) {
        index = position;
        break;
      }
    }
    if (dropAt?.status !== status || dropAt.index !== index) setDropAt({ status, index });
  };

  const onColumnDrop = (event: DragEvent<HTMLElement>, column: IssueGroup) => {
    if (!operates) return;
    event.preventDefault();
    const id = dragId ?? event.dataTransfer.getData("text/x-issue-id");
    const issue = issues.find((item) => item.id === id);
    const index = dropAt && dropAt.status === column.status ? dropAt.index : column.issues.length;
    setDragId(null);
    setDropAt(null);
    if (!issue || !column.status) return;
    const others = column.issues.filter((item) => item.id !== issue.id);
    const input: MoveIssueInput = {};
    if (column.status !== issue.status) input.status = column.status;
    if (others[index]) input.before_id = others[index].id;
    else if (others.length) input.after_id = others[others.length - 1].id;
    const unchanged =
      !input.status &&
      column.issues.findIndex((item) => item.id === issue.id) === index;
    if (unchanged) return;
    setCursor({ group: column.key, id: issue.id });
    void runMove(
      issue,
      input,
      input.status
        ? t("issues.toast.moved", { identifier: issue.identifier, status: issueStatusLabel(column.status) })
        : undefined,
    );
  };

  /* ── Saved views ───────────────────────────────────────────────────────── */

  const [viewDialog, setViewDialog] = useState<"save" | "rename" | null>(null);
  const [viewName, setViewName] = useState("");
  const [viewBusy, setViewBusy] = useState(false);
  const [viewError, setViewError] = useState<string | null>(null);
  const [deleteOpen, setDeleteOpen] = useState(false);
  const dirty = Boolean(
    savedView &&
      (savedView.layout !== working.layout ||
        savedView.group_by !== working.group_by ||
        !sameFilters(savedView.filters ?? {}, working.filters)),
  );

  const switchTab = (next: string) => {
    setCursor(null);
    navigate(next === "all" ? "/issues" : `/issues?view=${encodeURIComponent(next)}`, {
      replace: false,
    });
  };

  const submitView = async () => {
    const name = viewName.trim();
    if (!name) {
      setViewError(t("issues.views.error.name"));
      return;
    }
    setViewBusy(true);
    setViewError(null);
    try {
      if (viewDialog === "rename" && savedView) {
        await updateIssueView(savedView.id, { name });
        viewsApi.refresh();
      } else {
        const created = await createIssueView({ name, ...working });
        viewsApi.refresh();
        switchTab(created.id);
      }
      setViewDialog(null);
    } catch (error) {
      setViewError(errorMessage(error));
    } finally {
      setViewBusy(false);
    }
  };

  const saveChanges = async () => {
    if (!savedView) return;
    try {
      await updateIssueView(savedView.id, working);
      viewsApi.refresh();
      toast.success(t("issues.toast.viewSaved", { name: savedView.name }));
    } catch (error) {
      toast.error(errorMessage(error));
    }
  };

  const confirmDelete = async () => {
    if (!savedView) return;
    setViewBusy(true);
    try {
      await deleteIssueView(savedView.id);
      setDeleteOpen(false);
      viewsApi.refresh();
      switchTab("all");
      toast.success(t("issues.toast.viewDeleted", { name: savedView.name }));
    } catch (error) {
      setViewError(errorMessage(error));
    } finally {
      setViewBusy(false);
    }
  };

  /* ── Search (debounced into the filters) ───────────────────────────────── */

  const [query, setQuery] = useState(working.filters.q ?? "");
  useEffect(() => setQuery(working.filters.q ?? ""), [tab, savedView?.id]); // eslint-disable-line react-hooks/exhaustive-deps
  useEffect(() => {
    if ((working.filters.q ?? "") === query) return;
    const timer = window.setTimeout(() => setFilters({ q: query || undefined }), 220);
    return () => window.clearTimeout(timer);
  }, [query]); // eslint-disable-line react-hooks/exhaustive-deps

  /* ── Render ────────────────────────────────────────────────────────────── */

  // Who the filters offer besides "You" and nobody. "me" is the reader,
  // which the server resolves.
  const others = people
    .filter((person) => person.id !== viewerId)
    .map((person) => ({ id: person.id, name: userName(person) }));
  const labels = labelsApi.data?.labels ?? [];
  const filtered = hasFilters(working.filters);
  const loading = parkedTab ? parkedApi.loading && !parkedApi.data : issuesApi.loading && !issuesApi.data;
  const error = parkedTab ? parkedApi.error : issuesApi.error;

  const newInGroup = (group: IssueGroup) =>
    onNewIssue(groupDefaults(group, board ? "status" : working.group_by));

  const renderRow = (group: IssueGroup, issue: Issue) => {
    const key = `${group.key}:${issue.id}`;
    const active = cursorKey === key;
    return (
      <li className="issue-row-item" key={key}>
        <Link
          to={issueHref(issue)}
          className="issue-row"
          data-active={active}
          data-cursor={key}
          data-status={issue.status}
          onFocus={() => setCursor({ group: group.key, id: issue.id })}
        >
          <PriorityMark priority={issue.priority} className="issue-row__priority" />
          <span className="issue-row__id mono">{issue.identifier}</span>
          {working.group_by !== "status" ? (
            <span className="issue-row__lamp" title={issueStatusLabel(issue.status)}>
              <IssueLamp status={issue.status} />
              <span className="sr-only">{issueStatusLabel(issue.status)}</span>
            </span>
          ) : null}
          <span className="issue-row__main">
            <span className="issue-row__title">{issue.title}</span>
            {issue.labels.length || issue.sub_issues.total || issue.blocked_open || issue.external || issue.source === "agent_thread" ? (
              <span className="issue-row__meta">
                <IssueOrigin source={issue.source} />
                {issue.external ? (
                  <span
                    className="issue-external-key mono"
                    title={t("issues.row.externalTitle", { tracker: trackerName(issue.external.provider), key: issue.external.key })}
                  >
                    {issue.external.key}
                  </span>
                ) : null}
                <BlockedMarker count={issue.blocked_open} />
                <SubIssueProgress total={issue.sub_issues.total} closed={issue.sub_issues.closed} />
                <IssueLabels labels={issue.labels} max={4} />
              </span>
            ) : null}
          </span>
          <span
            className="issue-row__task"
            title={issue.latest_task ? t("issues.row.latestTask", { title: issue.latest_task.title }) : undefined}
          >
            {issue.latest_task ? <StatusPill status={issue.latest_task.status} /> : null}
          </span>
          <AssigneeMark
            assignee={issue.assignee}
            person={issue.assignee_user}
            className="issue-row__assignee"
          />
          <time className="issue-row__time tabular" dateTime={issue.updated_at} title={issue.updated_at}>
            {formatRelative(issue.updated_at, Date.now())}
          </time>
        </Link>
      </li>
    );
  };

  const renderCard = (column: IssueGroup, issue: Issue) => {
    const key = `${column.key}:${issue.id}`;
    return (
      <li
        key={issue.id}
        className="issue-board__card"
        data-card-id={issue.id}
        data-dragging={dragId === issue.id}
        data-status={issue.status}
      >
        <Link
          to={issueHref(issue)}
          className="issue-board__card-link"
          data-active={cursorKey === key}
          data-cursor={key}
          draggable={operates}
          onFocus={() => setCursor({ group: column.key, id: issue.id })}
          onDragStart={(event) => {
            if (!operates) return;
            event.dataTransfer.effectAllowed = "move";
            event.dataTransfer.setData("text/x-issue-id", issue.id);
            event.dataTransfer.setData("text/plain", issue.identifier);
            setDragId(issue.id);
          }}
          onDragEnd={() => {
            setDragId(null);
            setDropAt(null);
          }}
        >
          <span className="issue-board__card-top">
            <PriorityMark priority={issue.priority} />
            <span className="issue-id mono">{issue.identifier}</span>
            <AssigneeMark
              assignee={issue.assignee}
              person={issue.assignee_user}
              className="issue-board__card-assignee"
            />
          </span>
          <span className="issue-board__card-title">{issue.title}</span>
          {issue.labels.length || issue.sub_issues.total || issue.blocked_open || issue.latest_task || issue.source === "agent_thread" ? (
            <span className="issue-board__card-meta">
              <IssueOrigin source={issue.source} />
              {issue.latest_task ? (
                <span title={t("issues.row.latestTask", { title: issue.latest_task.title })}>
                  <StatusPill status={issue.latest_task.status} />
                </span>
              ) : null}
              <BlockedMarker count={issue.blocked_open} />
              <SubIssueProgress total={issue.sub_issues.total} closed={issue.sub_issues.closed} />
              <IssueLabels labels={issue.labels} max={3} />
            </span>
          ) : null}
        </Link>
      </li>
    );
  };

  const footnoteItems: { key: string; node: ReactNode }[] = [
    {
      key: "select",
      node: tRich("issues.footnote.select", {
        keys: (
          <>
            <KeyHint>j</KeyHint>
            <KeyHint>k</KeyHint>
          </>
        ),
      }),
    },
    ...(board
      ? [
          {
            key: "column",
            node: tRich("issues.footnote.column", {
              keys: (
                <>
                  <KeyHint>h</KeyHint>
                  <KeyHint>l</KeyHint>
                </>
              ),
            }),
          },
        ]
      : []),
    { key: "open", node: tRich("issues.footnote.open", { key: <KeyHint>↵</KeyHint> }) },
    ...(operates ? [
      { key: "status", node: tRich("issues.footnote.status", { key: <KeyHint>s</KeyHint> }) },
      { key: "priority", node: tRich("issues.footnote.priority", { key: <KeyHint>p</KeyHint> }) },
      { key: "assignee", node: tRich("issues.footnote.assignee", { key: <KeyHint>a</KeyHint> }) },
      { key: "labels", node: tRich("issues.footnote.labels", { key: <KeyHint>{board ? "#" : "l"}</KeyHint> }) },
      ...(!parkedTab
        ? [
            {
              key: "move",
              node: tRich("issues.footnote.move", {
                keys: (
                  <>
                    <KeyHint>⇧</KeyHint>
                    <KeyHint>{board ? "J K H L" : "J K"}</KeyHint>
                  </>
                ),
              }),
            },
          ]
        : []),
      { key: "new", node: tRich("issues.footnote.new", { key: <KeyHint>c</KeyHint> }) },
    ] : []),
  ];

  return (
    <section className="page page--issues">
      <header className="page__header">
        <div>
          <PageTitle topic="issues">{t("nav.issues")}</PageTitle>
          <p className="page__subtitle">
            {t("issues.subtitle")}
          </p>
        </div>
        <div className="page__actions">
          {operates && (tracker || admin) ? (
            <Button
              label={
                tracker
                  ? t("issues.tracker.button", { tracker: trackerName(tracker.provider), repo: tracker.repo })
                  : t("issues.tracker.link")
              }
              size="sm"
              tooltip={
                tracker
                  ? tracker.last_error
                    ? t("issues.tracker.syncFailed", { error: tracker.last_error })
                    : tracker.enabled
                      ? t("issues.tracker.syncing")
                      : t("issues.tracker.paused")
                  : t("issues.tracker.mirror")
              }
              onClick={() => setTrackerOpen(true)}
            />
          ) : null}
          {operates ? (
            <Button
              label={t("issues.new")}
              variant="primary"
              size="sm"
              icon={<Icon name="plus" size={13} />}
              onClick={() => onNewIssue(defaultsRef.current())}
            >
              {t("issues.new")}
              <KeyHint>c</KeyHint>
            </Button>
          ) : null}
        </div>
      </header>

      <PanelTabs
        label={t("issues.tabs.label")}
        className="library-tabs issue-tabs"
        data-tour="issues"
        size="lg"
        hasDivider
        value={tab}
        onChange={switchTab}
      >
        <Tab
          value="all"
          id="issue-tab-all"
          panelId="issues-panel"
          label={t("issues.tabs.all")}
          icon={<Icon name="issues" size={13} />}
          endContent={<span className="library-tab__count tabular">{formatNumber(openCount)}</span>}
        />
        <Tab
          value="triage"
          id="issue-tab-triage"
          panelId="issues-panel"
          label={issueStatusLabel("triage")}
          aria-label={t("issues.tabs.triageAria", { count: triageCount })}
          icon={<Icon name="inbox" size={13} />}
          endContent={
            <span
              className="library-tab__count tabular"
              data-tone={triageCount > 0 ? "attention" : undefined}
            >
              {formatNumber(triageCount)}
            </span>
          }
        />
        <Tab
          value="deferred"
          id="issue-tab-deferred"
          panelId="issues-panel"
          label={issueStatusLabel("deferred")}
          aria-label={t("issues.tabs.deferredAria", { count: deferredCount })}
          icon={<Icon name="archive" size={13} />}
          endContent={<span className="library-tab__count tabular">{formatNumber(deferredCount)}</span>}
        />
        {views.map((view) => (
          <Tab
            key={view.id}
            value={view.id}
            id={`issue-tab-${view.id}`}
            panelId="issues-panel"
            label={view.name}
            icon={<Icon name={view.layout === "board" ? "board" : "list"} size={13} />}
          />
        ))}
      </PanelTabs>

      {/* One panel for every tab: the view's filters, list or board. */}
      <div id="issues-panel" role="tabpanel" aria-labelledby={`issue-tab-${tab}`}>
        {parkedTab ? (
          <div className="library-head">
            <p className="library-head__line">
              {parkedTab === "deferred" ? t("issues.deferred.line") : t("issues.triage.line")}
            </p>
          </div>
        ) : (
          <>
            <div className="filterbar filterbar--row issues-filterbar">
              <div className="filterbar__controls">
                <SegmentedControl
                  label={t("issues.layout.label")}
                  value={working.layout}
                  onChange={(value) => {
                    setCursor(null);
                    updateWorking({ layout: value === "board" ? "board" : "list" });
                  }}
                >
                  <SegmentedControlItem value="list" label={t("issues.layout.list")} icon={<Icon name="list" size={13} />} />
                  <SegmentedControlItem value="board" label={t("issues.layout.board")} icon={<Icon name="board" size={13} />} />
                </SegmentedControl>
                {working.layout === "list" ? (
                  <Selector
                    label={t("issues.groupBy.label")}
                    isLabelHidden
                    containerClassName="filter-select"
                    value={working.group_by}
                    onChange={(value) => {
                      setCursor(null);
                      updateWorking({ group_by: value as IssueGroupBy });
                    }}
                    options={GROUP_BYS.map((key) => ({
                      value: key,
                      label:
                        key === "none"
                          ? t("issues.groupBy.none")
                          : t("issues.groupBy.option", { name: groupByLabel(key) }),
                    }))}
                  />
                ) : null}
                <FilterMenu
                  filters={working.filters}
                  onChange={setFilters}
                  labels={labels.map((label) => label.name)}
                  people={others}
                />
                <CheckboxInput
                  size="sm"
                  label={t("issues.showClosed")}
                  value={Boolean(working.filters.show_closed)}
                  onChange={(checked) => setFilters({ show_closed: checked || undefined })}
                  className="checkbox-row issues-closed-toggle"
                />
              </div>
              <div className="filterbar__controls issues-filterbar__right">
                <TextInput
                  label={t("issues.search.label")}
                  isLabelHidden
                  containerClassName="filter-search"
                  startIcon={<Icon name="search" size={14} />}
                  hasClear
                  value={query}
                  placeholder={t("issues.search.placeholder")}
                  onChange={(value) => setQuery(value)}
                  onKeyDown={(event) => {
                    if (event.key === "Escape" && query) {
                      event.preventDefault();
                      setQuery("");
                    }
                  }}
                />
                {operates && savedView ? (
                  <>
                    {dirty ? <Button label={t("issues.views.saveChanges")} size="sm" onClick={() => void saveChanges()} /> : null}
                    <MoreMenu
                      label={t("issues.views.actions")}
                      actions={[
                        {
                          key: "rename",
                          label: t("issues.views.rename"),
                          icon: "edit",
                          onSelect: () => {
                            setViewName(savedView.name);
                            setViewError(null);
                            setViewDialog("rename");
                          },
                        },
                        {
                          key: "copy",
                          label: t("issues.views.saveAsNew"),
                          icon: "plus",
                          onSelect: () => {
                            setViewName(t("issues.views.copyName", { name: savedView.name }));
                            setViewError(null);
                            setViewDialog("save");
                          },
                        },
                        {
                          key: "delete",
                          label: t("issues.views.delete"),
                          icon: "trash",
                          tone: "danger",
                          onSelect: () => {
                            setViewError(null);
                            setDeleteOpen(true);
                          },
                        },
                      ]}
                    />
                  </>
                ) : operates ? (
                  <Button
                    label={t("issues.views.save")}
                    variant="ghost"
                    size="sm"
                    icon={<Icon name="plus" size={13} />}
                    tooltip={t("issues.views.save.tooltip")}
                    onClick={() => {
                      setViewName("");
                      setViewError(null);
                      setViewDialog("save");
                    }}
                  />
                ) : null}
              </div>
            </div>
            <ActiveFilters
              filters={working.filters}
              people={others}
              onChange={setFilters}
              onClear={() => {
                setQuery("");
                updateWorking({ filters: { show_closed: working.filters.show_closed } });
              }}
            />
          </>
        )}

        {error && !loading ? (
          <div className="inline-banner inline-banner--error" role="status">
            <Icon name="warning" size={14} />
            <span className="error-sentence">{tRich("issues.error.load", { error: <ErrorText error={error} /> })}</span>
            <PlainButton label={t("common.retry")} className="link-button" onClick={() => scheduleRefresh(0)} />
          </div>
        ) : null}

        {loading ? (
          <div className="task-table">
            <SkeletonRows rows={6} height={52} />
          </div>
        ) : parkedTab ? (
          <TriageInbox
            kind={parkedTab}
            issues={parked}
            selectedId={cursor?.id ?? null}
            onSelect={(id) => setCursor({ group: parkedTab, id })}
            onChanged={() => scheduleRefresh(0)}
            empty={
              <EmptyState
                title={parkedTab === "deferred" ? t("issues.deferred.empty.title") : t("issues.triage.empty.title")}
                body={parkedTab === "deferred" ? t("issues.deferred.empty.body") : t("issues.triage.empty.body")}
              />
            }
          />
        ) : projectTotal === 0 ? (
          <EmptyState
            title={t("issues.empty.title")}
            body={t("issues.empty.body")}
            action={
              (operates ? <Button label={t("issues.new")} size="sm" onClick={() => onNewIssue(defaultsRef.current())} /> : null)
            }
          />
        ) : board ? (
          <div className="issue-board" role="list" aria-label={t("issues.board.label")}>
            {groups.map((column) => (
              <section
                key={column.key}
                className="issue-board__column"
                role="listitem"
                aria-label={t("issues.group.aria", { title: column.title, count: column.issues.length })}
                data-status={column.status}
                data-drop={dropAt?.status === column.status ? "true" : undefined}
                onDragOver={operates ? (event) => column.status && onColumnDragOver(event, column.status) : undefined}
                onDragLeave={(event) => {
                  if (!event.currentTarget.contains(event.relatedTarget as Node | null)) {
                    setDropAt((current) => (current?.status === column.status ? null : current));
                  }
                }}
                onDrop={operates ? (event) => onColumnDrop(event, column) : undefined}
              >
                <header
                  className="issue-board__column-head"
                  tabIndex={-1}
                  data-cursor={`${column.key}:`}
                  data-active={cursorKey === `${column.key}:`}
                >
                  {column.status ? <IssueLamp status={column.status} /> : null}
                  <h2 className="issue-board__column-title">{column.title}</h2>
                  <span className="issue-board__column-count tabular">{formatNumber(column.issues.length)}</span>
                  {operates ? (
                    <IconButton
                      label={t("issues.group.new", { title: column.title })}
                      icon={<Icon name="plus" size={14} />}
                      variant="ghost"
                      size="sm"
                      tooltip={t("issues.group.new", { title: column.title })}
                      onClick={() => newInGroup(column)}
                      className="issue-board__column-add"
                    />
                  ) : null}
                </header>
                <ul className="issue-board__column-cards">
                  {column.issues.map((issue, index) => (
                    <BoardSlot
                      key={issue.id}
                      showDrop={
                        dropAt !== null &&
                        dropAt.status === column.status &&
                        dropAt.index === index - (column.issues.slice(0, index).some((item) => item.id === dragId) ? 1 : 0) &&
                        issue.id !== dragId
                      }
                    >
                      {renderCard(column, issue)}
                    </BoardSlot>
                  ))}
                  {dropAt !== null &&
                  dropAt.status === column.status &&
                  dropAt.index >= column.issues.filter((item) => item.id !== dragId).length ? (
                    <li className="issue-board__drop" aria-hidden="true" />
                  ) : null}
                  {!column.issues.length ? (
                    <li className="issue-board__column-empty">
                      {dragId ? t("issues.board.dropHere") : t("issues.board.empty")}
                    </li>
                  ) : null}
                </ul>
              </section>
            ))}
          </div>
        ) : groups.length ? (
          <div className="task-table issue-table">
            {groups.map((group) => (
              <section
                key={group.key}
                className="task-group issue-group"
                aria-label={t("issues.group.aria", { title: group.title, count: group.issues.length })}
                data-status={group.status}
              >
                <div className="task-group__head issue-group__head">
                  {group.status ? <IssueLamp status={group.status} className="task-group__lamp" /> : null}
                  {group.priority !== undefined ? <PriorityMark priority={group.priority} /> : null}
                  <h2 className="task-group__title">{group.title}</h2>
                  <span className="task-group__count tabular">{formatNumber(group.issues.length)}</span>
                  {working.group_by !== "label" && working.group_by !== "none" && operates ? (
                    <IconButton
                      label={t("issues.group.new", { title: group.title })}
                      icon={<Icon name="plus" size={14} />}
                      variant="ghost"
                      size="sm"
                      tooltip={t("issues.group.new", { title: group.title })}
                      onClick={() => newInGroup(group)}
                      className="issue-group__add"
                    />
                  ) : null}
                </div>
                <ul className="task-rows issue-rows">
                  {group.issues.map((issue) => renderRow(group, issue))}
                </ul>
              </section>
            ))}
          </div>
        ) : (
          <EmptyState
            title={t("issues.noMatch.title")}
            body={
              filtered
                ? t("issues.noMatch.filtered")
                : triageCount > 0 && openCount === 0
                  ? t("issues.noMatch.triage", { count: triageCount })
                  : deferredCount > 0 && openCount === 0
                    ? t("issues.noMatch.deferred", { count: deferredCount })
                    : t("issues.noMatch.closedHidden")
            }
          />
        )}

        {!loading && (parkedTab ? parked.length : issues.length) ? (
          <p className="list-footnote issues-footnote">
            <span className="list-footnote__keys">
              {footnoteItems.map((item, index) => (
                <Fragment key={item.key}>
                  {index > 0 ? " · " : null}
                  {item.node}
                </Fragment>
              ))}
            </span>
          </p>
        ) : null}
      </div>

      <IssuePickers
        picker={operates ? picker : null}
        onClose={() => setPicker(null)}
        onUpdated={() => scheduleRefresh(0)}
      />

      {operates && viewDialog !== null ? (
        <Dialog
          open
          onClose={() => {
            if (!viewBusy) setViewDialog(null);
          }}
          title={viewDialog === "rename" ? t("issues.views.rename") : t("issues.views.save")}
          description={viewDialog === "rename" ? undefined : t("issues.views.dialog.description")}
          width={420}
          footer={
            <>
              <Button
                label={t("common.cancel")}
                variant="ghost"
                isDisabled={viewBusy}
                onClick={() => setViewDialog(null)}
              />
              <Button
                label={viewBusy ? t("common.saving") : viewDialog === "rename" ? t("issues.views.rename.confirm") : t("issues.views.save")}
                variant="primary"
                type="submit"
                form="issue-view-form"
                isDisabled={viewBusy}
              />
            </>
          }
        >
          <form
            id="issue-view-form"
            onSubmit={(event) => {
              event.preventDefault();
              void submitView();
            }}
          >
            <VStack gap={3}>
              <TextInput
                label={t("common.field.name")}
                hasAutoFocus
                value={viewName}
                maxLength={80}
                placeholder={t("issues.views.name.placeholder")}
                onChange={(value) => setViewName(value)}
              />
              {viewError ? (
                <div className="form-error-banner" role="alert">
                  <Icon name="warning" size={14} />
                  {viewError}
                </div>
              ) : null}
            </VStack>
          </form>
        </Dialog>
      ) : null}

      <ConfirmDialog
        open={operates && deleteOpen}
        title={t("issues.views.delete.title", { name: savedView?.name ?? "" })}
        description={t("issues.views.delete.description")}
        confirmLabel={t("issues.views.delete")}
        tone="danger"
        busy={viewBusy}
        error={viewError}
        onConfirm={() => void confirmDelete()}
        onClose={() => {
          if (!viewBusy) setDeleteOpen(false);
        }}
      />
      {operates && trackerOpen ? (
        <IssueTrackerDialog
          open
          onClose={() => setTrackerOpen(false)}
          onChanged={(view) => {
            trackerApi.setData(view);
            scheduleRefresh(0);
          }}
        />
      ) : null}
    </section>
  );
}

function BoardSlot({ showDrop, children }: { showDrop: boolean; children: ReactNode }): ReactNode {
  return (
    <>
      {showDrop ? <li className="issue-board__drop" aria-hidden="true" /> : null}
      {children}
    </>
  );
}

/** What `c` (or a group's +) prefills: the group's own value. */
function groupDefaults(group: IssueGroup, groupBy: IssueGroupBy): NewIssueDefaults | undefined {
  if (groupBy === "status" && group.status) {
    return { status: group.status === "triage" ? "backlog" : group.status };
  }
  if (groupBy === "priority" && group.priority !== undefined) return { priority: group.priority };
  if (groupBy === "assignee" && group.key.startsWith("a:")) {
    return { assignee: group.key.slice(2) };
  }
  if (groupBy === "label" && group.key.startsWith("l:") && group.key.length > 2) {
    return { labels: [group.title] };
  }
  return undefined;
}

/* ── Filters ────────────────────────────────────────────────────────────── */

function toggle<T>(list: T[] | undefined, value: T): T[] | undefined {
  const current = list ?? [];
  const next = current.includes(value)
    ? current.filter((item) => item !== value)
    : [...current, value];
  return next.length ? next : undefined;
}

function FilterMenu({
  filters,
  onChange,
  labels,
  people,
}: {
  filters: IssueViewFilters;
  onChange: (patch: Partial<IssueViewFilters>) => void;
  labels: string[];
  people: { id: string; name: string }[];
}): ReactNode {
  const [open, setOpen] = useState(false);
  const rootRef = useRef<HTMLDivElement | null>(null);
  const triggerRef = useRef<HTMLButtonElement | null>(null);
  const panelId = useId();
  const count =
    (filters.status?.length ?? 0) +
    (filters.priority?.length ?? 0) +
    (filters.labels?.length ?? 0) +
    (filters.assignee?.length ?? 0);

  useEffect(() => {
    if (!open) return;
    const onPointer = (event: MouseEvent) => {
      if (!rootRef.current?.contains(event.target as Node)) setOpen(false);
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      event.preventDefault();
      setOpen(false);
      triggerRef.current?.focus();
    };
    document.addEventListener("mousedown", onPointer);
    document.addEventListener("keydown", onKey);
    const frame = window.requestAnimationFrame(() =>
      rootRef.current?.querySelector<HTMLInputElement>(".issue-filter__pop input")?.focus(),
    );
    return () => {
      document.removeEventListener("mousedown", onPointer);
      document.removeEventListener("keydown", onKey);
      window.cancelAnimationFrame(frame);
    };
  }, [open]);

  const assignees = [
    { value: "none", label: t("issues.assignee.unassigned") },
    { value: "me", label: t("issues.assignee.you") },
    ...people.map((person) => ({ value: person.id, label: person.name })),
  ];

  return (
    <div className="issue-filter" ref={rootRef}>
      <Button
        label={t("issues.filter.label")}
        size="sm"
        icon={<Icon name="queue" size={13} />}
        className="issue-filter__trigger"
        ref={triggerRef}
        aria-expanded={open}
        aria-controls={open ? panelId : undefined}
        onClick={() => setOpen((value) => !value)}
      >
        {t("issues.filter.label")}
        {count ? <span className="issue-filter__count tabular">{formatNumber(count)}</span> : null}
      </Button>
      {open ? (
        <div className="issue-filter__pop" id={panelId} role="group" aria-label={t("issues.filter.group")} data-own-escape>
          <CheckboxList label={t("issues.filter.status")} density="compact" containerClassName="issue-filter__set">
            {FILTER_STATUSES.map((status) => (
              <CheckboxListItem
                key={status}
                value={status}
                label={
                  <span className="issue-filter__option">
                    <IssueLamp status={status} />
                    {issueStatusLabel(status)}
                  </span>
                }
                isChecked={Boolean(filters.status?.includes(status))}
                onCheck={() => onChange({ status: toggle(filters.status, status) })}
              />
            ))}
          </CheckboxList>
          <CheckboxList label={t("issues.filter.priority")} density="compact" containerClassName="issue-filter__set">
            {PRIORITY_CHOICES.map((priority) => (
              <CheckboxListItem
                key={priority}
                value={String(priority)}
                label={
                  <span className="issue-filter__option">
                    <PriorityMark priority={priority} />
                    {priorityLabel(priority)}
                  </span>
                }
                isChecked={Boolean(filters.priority?.includes(priority))}
                onCheck={() =>
                  onChange({ priority: toggle<IssuePriority>(filters.priority, priority) })
                }
              />
            ))}
          </CheckboxList>
          <CheckboxList label={t("issues.filter.assignee")} density="compact" containerClassName="issue-filter__set">
            {assignees.map((item) => (
              <CheckboxListItem
                key={item.value}
                value={item.value}
                label={item.label}
                isChecked={Boolean(filters.assignee?.includes(item.value))}
                onCheck={() => onChange({ assignee: toggle(filters.assignee, item.value) })}
              />
            ))}
          </CheckboxList>
          {labels.length ? (
            <CheckboxList label={t("issues.filter.labels")} density="compact" containerClassName="issue-filter__set">
              {labels.map((label) => (
                <CheckboxListItem
                  key={label}
                  value={label}
                  label={<span className="issue-label">{label}</span>}
                  isChecked={Boolean(
                    filters.labels?.some((item) => item.toLowerCase() === label.toLowerCase()),
                  )}
                  onCheck={() => onChange({ labels: toggle(filters.labels, label) })}
                />
              ))}
            </CheckboxList>
          ) : (
            <div className="issue-filter__set">
              <p className="issue-filter__legend">{t("issues.filter.labels")}</p>
              <p className="form-hint">{t("issues.filter.noLabels")}</p>
            </div>
          )}
        </div>
      ) : null}
    </div>
  );
}

function ActiveFilters({
  filters,
  people,
  onChange,
  onClear,
}: {
  filters: IssueViewFilters;
  people: { id: string; name: string }[];
  onChange: (patch: Partial<IssueViewFilters>) => void;
  onClear: () => void;
}): ReactNode {
  const viewerId = useViewer().user?.id;
  const chips: { key: string; text: string; clear: () => void }[] = [];
  if (filters.status?.length) {
    chips.push({
      key: "status",
      text: t("issues.chip.status", { list: formatList(filters.status.map(issueStatusLabel)) }),
      clear: () => onChange({ status: undefined }),
    });
  }
  if (filters.priority?.length) {
    chips.push({
      key: "priority",
      text: t("issues.chip.priority", { list: formatList(filters.priority.map(priorityLabel)) }),
      clear: () => onChange({ priority: undefined }),
    });
  }
  if (filters.assignee?.length) {
    const name = (value: string) =>
      value === "none"
        ? t("issues.assignee.unassigned")
        : value === "me" || value === viewerId
          ? t("issues.assignee.you")
          : (people.find((person) => person.id === value)?.name ??
            // A view saved before the named agents were archived may hold one.
            t(isUserAssignee(value) ? "issues.assignee.person" : "issues.chip.anAgent"));
    chips.push({
      key: "assignee",
      text: t("issues.chip.assignee", { list: formatList(filters.assignee.map(name)) }),
      clear: () => onChange({ assignee: undefined }),
    });
  }
  if (filters.labels?.length) {
    chips.push({
      key: "labels",
      text: t("issues.chip.labels", { list: formatList(filters.labels) }),
      clear: () => onChange({ labels: undefined }),
    });
  }
  if (filters.q?.trim()) {
    chips.push({ key: "q", text: t("issues.chip.query", { query: filters.q.trim() }), clear: () => onChange({ q: undefined }) });
  }
  if (!chips.length) return null;
  return (
    <div className="issue-chips" aria-label={t("issues.chip.group")}>
      {chips.map((chip) => (
        <PlainButton
          key={chip.key}
          className="tag-chip tag-chip--button issue-filter-chip"
          onClick={chip.clear}
          aria-label={t("issues.chip.remove", { filter: chip.text })}
          tooltip={t("issues.chip.remove.tooltip")}
        >
          {chip.text}
          <Icon name="close" size={10} />
        </PlainButton>
      ))}
      <PlainButton label={t("common.clearFilters")} className="link-button filterbar__clear" onClick={onClear} />
    </div>
  );
}

