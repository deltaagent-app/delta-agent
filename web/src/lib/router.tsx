import {
  createContext,
  forwardRef,
  useCallback,
  useContext,
  useEffect,
  useMemo,
  useState,
  type AnchorHTMLAttributes,
  type MouseEvent,
  type ReactNode,
} from "react";
import { ARCHIVED_AGENTS_HREF, movedPath } from "./namedAgents";

export interface LocationState {
  pathname: string;
  search: string;
  hash: string;
}

type PopListener = (event: PopStateEvent) => void;

interface RouterContextValue extends LocationState {
  popListeners: Set<PopListener>;
  navigate: (to: string, options?: { replace?: boolean }) => void;
}

const RouterContext = createContext<RouterContextValue | null>(null);

function readLocation(): LocationState {
  if (typeof window === "undefined") {
    return { pathname: "/", search: "", hash: "" };
  }
  return {
    pathname: window.location.pathname || "/",
    search: window.location.search,
    hash: window.location.hash,
  };
}

export function RouterProvider({ children }: { children: ReactNode }): ReactNode {
  const [location, setLocation] = useState<LocationState>(readLocation);
  const [popListeners] = useState(() => new Set<PopListener>());

  useEffect(() => {
    // Batch the destination and its project in the same event. Separate
    // window listeners can render the new page through the old project.
    const onPopState = (event: PopStateEvent) => {
      for (const listener of popListeners) listener(event);
      setLocation(readLocation());
    };
    window.addEventListener("popstate", onPopState);
    return () => window.removeEventListener("popstate", onPopState);
  }, [popListeners]);

  const navigate = useCallback((to: string, options?: { replace?: boolean }) => {
    const url = new URL(to, window.location.origin);
    const nextPath = `${url.pathname}${url.search}${url.hash}`;
    const currentPath = `${window.location.pathname}${window.location.search}${window.location.hash}`;
    if (nextPath === currentPath) return;

    const previousPath = window.location.pathname;

    if (options?.replace) {
      window.history.replaceState(null, "", nextPath);
    } else {
      window.history.pushState(null, "", nextPath);
    }

    setLocation({ pathname: url.pathname, search: url.search, hash: url.hash });

    if (previousPath !== url.pathname) {
      window.scrollTo({ top: 0, behavior: "auto" });
    }
  }, []);

  const value = useMemo<RouterContextValue>(
    () => ({ ...location, navigate, popListeners }),
    [location, navigate, popListeners],
  );

  return <RouterContext.Provider value={value}>{children}</RouterContext.Provider>;
}

function useRouter(): RouterContextValue {
  const context = useContext(RouterContext);
  if (!context) throw new Error("RouterProvider is missing");
  return context;
}

export function usePopState(listener: PopListener): void {
  const { popListeners } = useRouter();
  useEffect(() => {
    popListeners.add(listener);
    return () => { popListeners.delete(listener); };
  }, [listener, popListeners]);
}

export function useLocation(): LocationState {
  const { pathname, search, hash } = useRouter();
  return { pathname, search, hash };
}

export function useNavigate(): (to: string, options?: { replace?: boolean }) => void {
  return useRouter().navigate;
}

type LinkProps = AnchorHTMLAttributes<HTMLAnchorElement> & { to: string };

export const Link = forwardRef<HTMLAnchorElement, LinkProps>(function Link(
  { to, onClick, target, ...rest },
  ref,
) {
  const navigate = useNavigate();

  const handleClick = (event: MouseEvent<HTMLAnchorElement>) => {
    onClick?.(event);
    if (event.defaultPrevented) return;
    if (event.button !== 0) return;
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    if (target && target !== "_self") return;
    event.preventDefault();
    navigate(to);
  };

  return <a ref={ref} href={to} target={target} onClick={handleClick} {...rest} />;
});

export type Route =
  | { name: "launch" }
  | { name: "conversation"; id?: string; report?: string }
  | { name: "setup" }
  | { name: "dashboard" }
  | { name: "waiting-on-me" }
  | { name: "archived-agents" }
  | { name: "moved"; to: string }
  | { name: "tasks" }
  | { name: "task"; id: string }
  | { name: "issues" }
  | { name: "issue"; id: string }
  | { name: "automations" }
  | { name: "insights" }
  | { name: "projects-insights" }
  | { name: "library" }
  | { name: "artifacts" }
  | { name: "branches" }
  | { name: "pull-requests" }
  | { name: "connections" }
  | { name: "artifact"; id: string }
  | { name: "bake-offs" }
  | { name: "bake-off"; id: string }
  | { name: "settings" }
  | { name: "notfound" };

/** The fragment only matters to an address whose section is gone. */
export function matchRoute(pathname: string, hash = ""): Route {
  const normalized = pathname.replace(/\/+$/, "") || "/";
  if (normalized === "/") return { name: "launch" };
  if (normalized === "/agent") return { name: "conversation" };
  const thread = normalized.match(/^\/agent\/([^/]+)$/);
  if (thread) {
    try {
      return { name: "conversation", id: decodeURIComponent(thread[1]) };
    } catch {
      return { name: "notfound" };
    }
  }
  // A thread's private report: an address inside the thread, never a project's.
  const report = normalized.match(/^\/agent\/([^/]+)\/reports\/([^/]+)$/);
  if (report) {
    try {
      return { name: "conversation", id: decodeURIComponent(report[1]), report: decodeURIComponent(report[2]) };
    } catch {
      return { name: "notfound" };
    }
  }
  if (normalized === "/work/setup") return { name: "setup" };
  if (normalized === "/work") return { name: "dashboard" };
  if (normalized === "/waiting-on-me") return { name: "waiting-on-me" };
  const moved = movedPath(normalized, hash);
  if (moved) return { name: "moved", to: moved };
  if (normalized === ARCHIVED_AGENTS_HREF) return { name: "archived-agents" };
  if (normalized === "/tasks") return { name: "tasks" };
  if (normalized === "/issues") return { name: "issues" };
  if (normalized === "/automations") return { name: "automations" };
  if (normalized === "/insights") return { name: "insights" };
  if (normalized === "/platform" || normalized === "/insights/projects") return { name: "projects-insights" };
  if (normalized === "/library") return { name: "library" };
  if (normalized === "/artifacts") return { name: "artifacts" };
  if (normalized === "/branches") return { name: "branches" };
  if (normalized === "/pull-requests") return { name: "pull-requests" };
  if (normalized === "/connections") return { name: "connections" };
  if (normalized === "/bake-offs") return { name: "bake-offs" };
  if (normalized === "/settings") return { name: "settings" };

  const taskMatch = normalized.match(/^\/tasks\/([^/]+)$/);
  if (taskMatch) {
    let id = taskMatch[1];
    try {
      id = decodeURIComponent(id);
    } catch {
      // Keep the raw segment if it is not valid percent-encoding.
    }
    return { name: "task", id };
  }

  const issueMatch = normalized.match(/^\/issues\/([^/]+)$/);
  if (issueMatch) {
    let id = issueMatch[1];
    try {
      id = decodeURIComponent(id);
    } catch {
      // Keep the raw segment if it is not valid percent-encoding.
    }
    return { name: "issue", id };
  }

  const artifactMatch = normalized.match(/^\/artifacts\/([^/]+)$/);
  if (artifactMatch) {
    let id = artifactMatch[1];
    try {
      id = decodeURIComponent(id);
    } catch {
      // Keep the raw segment if it is not valid percent-encoding.
    }
    return { name: "artifact", id };
  }

  const bakeOffMatch = normalized.match(/^\/bake-offs\/([^/]+)$/);
  if (bakeOffMatch) {
    let id = bakeOffMatch[1];
    try {
      id = decodeURIComponent(id);
    } catch {
      // Keep the raw segment if it is not valid percent-encoding.
    }
    return { name: "bake-off", id };
  }

  return { name: "notfound" };
}
