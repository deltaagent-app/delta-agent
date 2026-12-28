import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { listProjects, setApiProject, type Project } from "./api";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { isProjectListEvent } from "./eventRouting";
import { sameResponse } from "./sameResponse";
import { demoScopedKey } from "./demo";
import { userKey } from "./modes";
import { useLocation, usePopState } from "./router";

/**
 * Event-driven refreshes of the project list run at most this often: a busy
 * run emits a lot and the switcher only needs a rough count.
 */
const PROJECT_REFRESH_MS = 4_000;

/**
 * Project scope.
 *
 * A project is a named working directory, and it is the tenant for everything
 * on the panel: the dashboard, tasks, agents, automations and the library all
 * read through the selected project. The selection lives here so the transport
 * layer can stamp it on every request before any page fetches.
 */

// The demo keeps a selection of its own (lib/demo.ts).
const STORAGE_KEY = demoScopedKey("platform.project");

/** Where a new project's folder comes from: one on this machine, a new one with a repository, or a clone. */
export type ProjectSource = "folder" | "new" | "clone";

export type ProjectDialogState =
  | { mode: "create"; source?: ProjectSource }
  | { mode: "edit"; project: Project; focus?: string }
  | { mode: "manage" }
  | null;

interface ProjectContextValue {
  /** Every project, including archived ones. */
  projects: Project[];
  /** Non-archived projects, in switcher order. */
  activeProjects: Project[];
  project: Project | null;
  loading: boolean;
  error: unknown;
  /** True once a selection is known (or there is nothing to select). */
  ready: boolean;
  select: (id: string) => void;
  reload: () => Promise<Project[]>;
  dialog: ProjectDialogState;
  /** New project; source "clone" opens on Clone a repository. */
  openCreate: (source?: ProjectSource) => void;
  /** focus names the setting to show, as a link to it does. */
  openEdit: (project: Project, focus?: string) => void;
  openManage: () => void;
  closeDialog: () => void;
}

const ProjectContext = createContext<ProjectContextValue | null>(null);

function historyProject(key: string, state = window.history.state): string {
  return state?.scope === key && typeof state.project === "string" ? state.project : "";
}

function readStored(key: string): string {
  try {
    return window.localStorage.getItem(key) ?? "";
  } catch {
    return "";
  }
}

function storeSelection(key: string, id: string): void {
  try {
    window.localStorage.setItem(key, id);
  } catch {
    // A blocked storage API only costs the selection across reloads.
  }
}

export function ProjectProvider({ children, userId }: { children: ReactNode; userId?: string }): ReactNode {
  const key = userKey(STORAGE_KEY, userId);
  const { pathname, search, hash } = useLocation();
  const mounted = useRef(true);
  const [projects, setProjects] = useState<Project[]>([]);
  const [selectedId, setSelectedId] = useState<string>("");
  const [loading, setLoading] = useState(true);
  const [error, setError] = useState<unknown>(null);
  const [dialog, setDialog] = useState<ProjectDialogState>(null);
  const loadedOnce = useRef(false);
  const refreshing = useRef(false);
  const selectedRef = useRef("");

  const load = useCallback(async (): Promise<Project[]> => {
    const { projects: fetched } = await listProjects(true);
    if (!mounted.current) return fetched;
    const usable = fetched.filter((project) => !project.archived);
    setProjects((current) => (sameResponse(current, fetched) ? current : fetched));

    const stored = selectedRef.current || historyProject(key) || readStored(key);
    const next = usable.some((project) => project.id === stored)
      ? stored
      : (usable[0]?.id ?? "");
    selectedRef.current = next;
    setSelectedId((current) => (current === next ? current : next));
    // The transport layer must know the scope before the next fetch, and the
    // state update above has not rendered yet.
    setApiProject(next);
    loadedOnce.current = true;
    return fetched;
  }, [key]);

  useEffect(() => {
    mounted.current = true;
    let cancelled = false;
    setLoading(true);
    load()
      .catch((err) => {
        if (!cancelled) setError(err);
      })
      .finally(() => {
        if (!cancelled) setLoading(false);
      });
    return () => {
      cancelled = true;
      mounted.current = false;
      setApiProject(null);
    };
  }, [load]);

  // Refresh counts from the event stream, at most once per interval and never
  // while a read is still running. The old guard counted from when a read
  // finished, so every event that arrived during a slow read (a burst after a
  // restart) started another one. Message frames do not change project counts,
  // so they do not schedule a read at all.
  const refreshKey = useEventRefresh(isProjectListEvent, PROJECT_REFRESH_MS, PROJECT_REFRESH_MS);
  useEffect(() => {
    if (!refreshKey || !loadedOnce.current || refreshing.current) return;
    refreshing.current = true;
    load()
      .catch(() => {
        // Stats are advisory; a failed refresh leaves the last numbers in place.
      })
      .finally(() => {
        refreshing.current = false;
      });
  }, [refreshKey, load]);

  const select = useCallback((id: string) => {
    if (!mounted.current) return;
    selectedRef.current = id;
    setSelectedId(id);
    storeSelection(key, id);
    setApiProject(id);
  }, [key]);

  const activeProjects = useMemo(
    () => projects.filter((project) => !project.archived),
    [projects],
  );

  // Back and Forward restore the project that owned a Work page before
  // its children read through the transport. Agent entries carry no scope.
  usePopState((event) => {
    const id = historyProject(key, event.state);
    if (id && activeProjects.some((item) => item.id === id)) select(id);
  });

  useLayoutEffect(() => {
    if (!selectedId || pathname === "/" || /^\/agent(\/|$)/.test(pathname)) return;
    if (pathname !== window.location.pathname) return;
    window.history.replaceState({ ...window.history.state, scope: key, project: selectedId }, "");
  }, [key, pathname, search, hash, selectedId]);

  const project = useMemo(
    () => projects.find((item) => item.id === selectedId) ?? null,
    [projects, selectedId],
  );

  const openEdit = useCallback((target: Project, focus?: string) => setDialog({ mode: "edit", project: target, focus }), []);
  const openManage = useCallback(() => setDialog({ mode: "manage" }), []);

  const value: ProjectContextValue = useMemo(
    () => ({
      projects,
      activeProjects,
      project,
      loading,
      error,
      // Only archived projects is no project to open: the admin gets the
      // setup wizard, as on a first run, not a panel stuck loading.
      ready: !loading && (activeProjects.length === 0 || Boolean(project)),
      select,
      reload: load,
      dialog,
      openCreate: (source?: ProjectSource) => setDialog({ mode: "create", source }),
      openEdit,
      openManage,
      closeDialog: () => setDialog(null),
    }),
    [projects, activeProjects, project, loading, error, select, load, dialog, openEdit, openManage],
  );

  return <ProjectContext.Provider value={value}>{children}</ProjectContext.Provider>;
}

export function useProject(): ProjectContextValue {
  const value = useContext(ProjectContext);
  if (!value) throw new Error("useProject must be used inside ProjectProvider");
  return value;
}

/** Shortens /home/you/dev/repo to ~/dev/repo for dense labels. */
export function shortProjectPath(path: string, home?: string): string {
  if (!path) return "";
  if (home && path.startsWith(home)) return `~${path.slice(home.length)}`;
  return path.replace(/^\/home\/[^/]+/, "~");
}