import { createContext, useContext, useMemo, type ReactNode } from "react";
import { t } from "../i18n";
import { useApi } from "../hooks/useApi";
import { isLimited, roleInProject } from "./projectAccess";
import { useProject } from "./project";
import {
  listUserDirectory,
  userName,
  type AuthStatus,
  type SignInMethods,
  type SignInRequire,
  type User,
  type UserDirectoryEntry,
  type UserRole,
} from "./api";

/**
 * Who this browser is signed in as, from GET /api/auth/status.
 * Without user accounts everyone is the operator and holds every role, so
 * the default lets everything through; the server enforces roles either way,
 * and the UI only hides what a role cannot do.
 */
export interface Viewer {
  /** The signed-in person; null for the operator token or with sign-in off. */
  user: User | null;
  /**
   * What this browser may do in the open project: the account's role, or
   * for a person limited to some projects the role granted in this one.
   * Outside ProjectViewerProvider it is the account's role.
   */
  role: UserRole;
  /** The account's own role, whichever project is open. */
  accountRole: UserRole;
  /** True for a person an admin limited to some projects. */
  limited: boolean;
  /** True once user accounts exist. */
  accounts: boolean;
  /** True when the operator token is configured. */
  tokenSignIn: boolean;
  /** [auth] require: strong refuses a password alone. */
  signInRequire: SignInRequire;
  /** The sign-in methods besides a password; null without accounts. */
  signInMethods: SignInMethods | null;
  /** Signs this browser out (accounts or token); undefined when sign-in is off. */
  signOut?: () => void;
  /** Re-reads the auth status, after a change to the signed-in account. */
  refresh: () => void;
}

const DEFAULT_VIEWER: Viewer = {
  user: null,
  role: "admin",
  accountRole: "admin",
  limited: false,
  accounts: false,
  tokenSignIn: false,
  signInRequire: "any",
  signInMethods: null,
  refresh: () => {},
};

const ViewerContext = createContext<Viewer>(DEFAULT_VIEWER);

export function ViewerProvider({ value, children }: { value: Viewer; children: ReactNode }): ReactNode {
  return <ViewerContext.Provider value={value}>{children}</ViewerContext.Provider>;
}

export function useViewer(): Viewer {
  return useContext(ViewerContext);
}

/**
 * Narrows the viewer to one project, the open one unless named: a person
 * limited to some projects holds the role granted there. Everyone else keeps
 * their role.
 */
export function ProjectViewerProvider({ projectId: named, children }: { projectId?: string; children: ReactNode }): ReactNode {
  const viewer = useViewer();
  const { project } = useProject();
  const projectId = named ?? project?.id ?? "";
  const value = useMemo(() => {
    if (!viewer.limited) return viewer;
    // A project the person does not reach is never listed, so it cannot be
    // open; until one is, they may only look.
    const role = (projectId && roleInProject(viewer.user, viewer.accountRole, projectId)) || "viewer";
    return role === viewer.role ? viewer : { ...viewer, role };
  }, [viewer, projectId]);
  return <ViewerContext.Provider value={value}>{children}</ViewerContext.Provider>;
}

/** The viewer an auth status describes. */
export function viewerFromStatus(
  status: AuthStatus | null,
  actions: Pick<Viewer, "signOut" | "refresh">,
): Viewer {
  const role = status?.role ?? "admin";
  return {
    user: status?.user ?? null,
    role,
    accountRole: role,
    limited: isLimited(status?.user),
    accounts: Boolean(status?.accounts),
    tokenSignIn: Boolean(status?.token_sign_in),
    signInRequire: status?.require ?? "any",
    signInMethods: status?.methods ?? null,
    ...actions,
  };
}

/** True for a role that may start and steer agents (operator or admin). */
export function canOperate(role: UserRole): boolean {
  return role === "admin" || role === "operator";
}

/** True for a role that may change what holds for everyone. */
export function isAdmin(role: UserRole): boolean {
  return role === "admin";
}

/** The reason a visible action is disabled for this account. */
export function useRoleRestriction(required: "operator" | "admin"): string | undefined {
  const { role } = useViewer();
  if (required === "admin") return isAdmin(role) ? undefined : t("roles.adminRequired");
  return canOperate(role) ? undefined : t("roles.operatorRequired");
}

/**
 * Every account's name by id, for naming who briefed a task; empty without
 * accounts. Fetched once per mount: names change rarely, and a stale one
 * only shows an old display name.
 */
export function useUserNames(): Map<string, string> {
  const { accounts } = useViewer();
  const directory = useApi((signal) => listUserDirectory(signal), [accounts], { enabled: accounts });
  return useMemo(
    () => new Map((directory.data?.users ?? []).map((u) => [u.id, userName(u)] as const)),
    [directory.data],
  );
}

/**
 * Every account an issue can be assigned to: the enabled people of
 * the directory, by name. Empty without accounts, where the one human is
 * "me".
 */
export function usePeople(): UserDirectoryEntry[] {
  const { accounts } = useViewer();
  const directory = useApi((signal) => listUserDirectory(signal), [accounts], { enabled: accounts });
  return useMemo(
    () =>
      (directory.data?.users ?? [])
        .filter((u) => !u.disabled)
        .sort((a, b) => userName(a).localeCompare(userName(b))),
    [directory.data],
  );
}
