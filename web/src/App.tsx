import brandIcon from "/icon.svg?raw";
import {
  lazy,
  memo,
  useCallback,
  useEffect,
  useMemo,
  useRef,
  useLayoutEffect,
  useState,
  type ComponentType,
  type ReactNode,
} from "react";
import type { ArtifactRef, AuthStatus, ModuleKey, PasskeyChallenge, ServerEvent } from "./lib/api";
import {
  forgetAgentModels,
  getAuthStatus,
  getDashboard,
  getWaiting,
  getWhatsNew,
  isMockMode,
 
  listIssues,
  login,
  markWhatsNewSeen,
  signInWithPassword,
  signOut,
  UNAUTHORIZED_EVENT,
} from "./lib/api";
import { ProjectViewerProvider, ViewerProvider, canOperate, isAdmin, useViewer, viewerFromStatus } from "./lib/viewer";
import { toast } from "./hooks/useToasts";
import { useApi } from "./hooks/useApi";
import { useWaitingThreads } from "./hooks/useWaitingThreads";
import { useEventRefresh } from "./hooks/useEventRefresh";
import { useEventStream } from "./hooks/useEventStream";
import {
  isDashboardEvent,
  isIssueEvent,
  isWaitingEvent,
} from "./lib/eventRouting";
import { useTaskNotifications } from "./hooks/useTaskNotifications";
import { listenForNotificationClicks } from "./lib/push";
import {
  focusTaskSearch,
  hasOpenModal,
  requestTaskSearchFocus,
  useKeyboard,
} from "./lib/shortcuts";
import { useSettingLink } from "./lib/settingLinks";
import { Link, matchRoute, useLocation, useNavigate, type Route } from "./lib/router";
import { AuthGate, AuthSplash, OperatorTokenKeep, type SignInCredential } from "./components/AuthGate";
import { takeSignInToken } from "./lib/signInLink";
import { confirmWithPasskey, signInWithPasskey } from "./lib/passkeys";
import { clearSignInResult, pendingSignInResult, signInErrorText } from "./lib/signInResult";
import { PhoneShellContext, Rail, TabBar, type PhoneShell } from "./components/Rail";
import { NotificationBell } from "./components/NotificationBell";
import { EntryBar, EntryRail, TopBar, ViewerBadge } from "./components/TopBar";
import { UsageLimits } from "./components/UsageLimits";
import { NewTaskDialog, type NewTaskBranch } from "./components/NewTaskDialog";
import { NewIssueDialog } from "./components/NewIssueDialog";
import { GlobalSearch } from "./components/GlobalSearch";
import { HelpPanel } from "./components/HelpPanel";
import { HelpProvider, type HelpTab } from "./lib/help";
import { ReportProblemProvider } from "./lib/reportProblem";
import { ReportProblemDialog } from "./components/ReportProblemDialog";
import { ROUTE_HELP } from "./lib/glossary";
import { ToastViewport } from "./components/Toast";
import { EmptyState } from "./components/EmptyState";
import { LazyContent } from "./components/LazyContent";
import { SkeletonRows } from "./components/Skeleton";
import { ProjectProvider, useProject } from "./lib/project";
import {
  createServerEventHub,
  ServerEventsProvider,
  useServerEvents,
} from "./lib/serverEvents";
import { currentNewIssueDefaults, type NewIssueDefaults } from "./lib/issues";
import { ProjectDialog } from "./components/ProjectDialog";
import { ProjectsDialog } from "./components/ProjectsDialog";
import { SetupWizard } from "./components/SetupWizard";
import { WorkTour } from "./components/WorkTour";
import { SetupProvider } from "./lib/setup";
import { demoScopedKey } from "./lib/demo";
import { resolveEntry, readSession, userKey, type ModeSession, type NavigationScope } from "./lib/modes";
import { ModeContext, ModeSwitch } from "./components/ModeSwitch";
import { useNarrowAgent } from "./lib/narrow";
import { AgentHome } from "./pages/AgentHome";
import { destinationStorageKey, filingStorageKey, resetFilings } from "./pages/agent/proposalStore";
import { FilesPane } from "./components/FilesPane";
import { PauseBar } from "./components/PauseControl";
import { AgentModeNotice } from "./components/AgentModeNotice";
import { NamedAgentsNotice } from "./components/NamedAgentsNotice";
import { DemoBar } from "./components/DemoBar";
import { PauseProvider } from "./lib/pause";
import { moduleOn } from "./lib/modules";
import { fromNamedAgents } from "./lib/namedAgents";
import { ModuleOff } from "./components/ModuleOff";
import { t } from "./i18n";
import { Dashboard as DashboardPage } from "./pages/Dashboard";
import { WhatsNewDialog } from "./components/UpdateSettings";
import { BAKE_OFFS_HREF, bakeOffHref } from "./lib/bakeOffs";
import { heldTasks } from "./lib/sandboxAsk";

/*
 * Pages render again only when their own props change. The shell renders on
 * every dashboard, issue and waiting read; a page reads what it shows itself,
 * so those renders must not reach it. Pass pages stable callbacks.
 */
// eslint-disable-next-line @typescript-eslint/no-explicit-any
function lazyPage<T extends ComponentType<any>>(load: () => Promise<T>) {
  return memo(lazy(() => load().then((page) => ({ default: page }))));
}

const Dashboard = memo(DashboardPage);
const ArchivedAgents = lazyPage(() => import("./pages/ArchivedAgents").then((page) => page.ArchivedAgents));
const Tasks = lazyPage(() => import("./pages/Tasks").then((page) => page.Tasks));
const WaitingOnMe = lazyPage(() => import("./pages/WaitingOnMe").then((page) => page.WaitingOnMe));
const TaskDetail = lazyPage(() => import("./pages/TaskDetail").then((page) => page.TaskDetail));
const Issues = lazyPage(() => import("./pages/Issues").then((page) => page.Issues));
const IssueDetail = lazyPage(() => import("./pages/IssueDetail").then((page) => page.IssueDetail));
const Automations = lazyPage(() => import("./pages/Automations").then((page) => page.Automations));
const Insights = lazyPage(() => import("./pages/Insights").then((page) => page.Insights));
const AcrossProjects = lazyPage(() => import("./pages/AcrossProjects").then((page) => page.AcrossProjects));
const Library = lazyPage(() => import("./pages/Library").then((page) => page.Library));
const Artifacts = lazyPage(() => import("./pages/Artifacts").then((page) => page.Artifacts));
const ArtifactDetail = lazyPage(() => import("./pages/ArtifactDetail").then((page) => page.ArtifactDetail));
const Branches = lazyPage(() => import("./pages/Branches").then((page) => page.Branches));
const PullRequests = lazyPage(() => import("./pages/PullRequests").then((page) => page.PullRequests));
const Connections = lazyPage(() => import("./pages/Connections").then((page) => page.Connections));
const BakeOffs = lazyPage(() => import("./pages/BakeOffs").then((page) => page.BakeOffs));
const BakeOff = lazyPage(() => import("./pages/BakeOff").then((page) => page.BakeOff));
const Settings = lazyPage(() => import("./pages/Settings").then((page) => page.Settings));

/** The module that owns a section page; the page is replaced by a note
 *  while that module is off. Detail pages stay reachable: a task may link
 *  to its issue or artifact whatever the switches say. */
const ROUTE_MODULE: Partial<Record<string, ModuleKey>> = {
  issues: "issues",
  automations: "automations",
  insights: "insights",
  library: "library",
  artifacts: "artifacts",
  branches: "git_review",
  "pull-requests": "git_review",
  connections: "connections",
  "bake-offs": "bake_offs",
};

/** The section a route belongs to, by name: the top bar and the document title. */
function sectionTitle(name: Route["name"]): string {
  switch (name) {
    case "conversation":
      return t("mode.agent");
    case "setup":
      return t("setupWizard.label");
    case "launch":
    case "dashboard":
      return t("nav.dashboard");
    case "waiting-on-me":
      return t("nav.waitingOnMe");
    case "archived-agents":
      return t("nav.archivedAgents");
    case "moved":
      return t("mode.agent");
    case "tasks":
      return t("nav.tasks");
    case "task":
      return t("nav.task");
    case "issues":
      return t("nav.issues");
    case "issue":
      return t("nav.issue");
    case "automations":
      return t("nav.automations");
    case "insights":
      return t("nav.insights");
    case "projects-insights":
      return t("nav.platformDashboard");
    case "library":
      return t("nav.library");
    case "artifacts":
      return t("nav.artifacts");
    case "artifact":
      return t("nav.artifact");
    case "branches":
      return t("nav.branches");
    case "pull-requests":
      return t("nav.pullRequests");
    case "connections":
      return t("nav.connections");
    case "bake-offs":
      return t("nav.bakeOffs");
    case "bake-off":
      return t("nav.bakeOff");
    case "settings":
      return t("nav.settings");
    case "notfound":
      return t("nav.notFound");
  }
}

/**
 * Exchanges the address bar's sign-in link for the cookie, once per page: its
 * code works once, and React's strict mode runs the effect that asks twice.
 */
let linkSignIn: Promise<{ accepted: boolean; operatorToken?: string }> | undefined;

function signInFromLink(): Promise<{ accepted: boolean; operatorToken?: string }> {
  linkSignIn ??= (async () => {
    const token = takeSignInToken();
    if (!token) return { accepted: true };
    try {
      return { accepted: true, operatorToken: (await login(token)).operator_token };
    } catch {
      return { accepted: false };
    }
  })();
  return linkSignIn;
}

export default function App(): ReactNode {
  const isMock = useMemo(() => isMockMode(), []);
  const [auth, setAuth] = useState<AuthStatus | null>(null);
  const [authBusy, setAuthBusy] = useState(false);
  const [authReason, setAuthReason] = useState<"startup" | "expired" | "link">("startup");
  const [gateRequested, setGateRequested] = useState(false);
  // The operator token of a first sign-in, shown once before the panel.
  const [tokenToKeep, setTokenToKeep] = useState<string | null>(null);

  useEffect(() => {
    let cancelled = false;
    const controller = new AbortController();

    // A sign-in link carries its code in the fragment: exchange it for the
    // cookie before asking for the status.
    signInFromLink()
      .then(async ({ accepted, operatorToken }) => {
        if (!cancelled && operatorToken) setTokenToKeep(operatorToken);
        const status = await getAuthStatus(controller.signal);
        if (cancelled) return;
        if (!accepted && status.required && !status.authenticated) setAuthReason("link");
        setAuth(status);
      })
      .catch(() => {
        if (cancelled || controller.signal.aborted) return;
        // The status probe is public, so a failure here means the server is
        // unreachable. Keep the old shell behaviour and let the pages show
        // their connection errors instead of trapping the user behind a gate.
        setAuth({ required: false, authenticated: true });
      });

    return () => {
      cancelled = true;
      controller.abort();
    };
  }, []);

  useEffect(() => {
    if (isMock) return;
    const onUnauthorized = () => {
      setAuthReason("expired");
      setAuth((current) =>
        current ? { ...current, required: true, authenticated: false } : current,
      );
    };
    window.addEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
    return () => window.removeEventListener(UNAUTHORIZED_EVENT, onUnauthorized);
  }, [isMock]);

  // A password for an account with a passkey answers with a second step:
  // the gate asks for the passkey and calls back with it.
  const signIn = useCallback(async (credential: SignInCredential): Promise<PasskeyChallenge | void> => {
    setAuthBusy(true);
    try {
      if (credential.kind === "password") {
        const result = await signInWithPassword(credential.username, credential.password);
        if ("second_factor" in result) return result.second_factor;
      } else if (credential.kind === "passkey") {
        await signInWithPasskey();
      } else if (credential.kind === "second_factor") {
        await confirmWithPasskey(credential.challenge);
      } else {
        const result = await login(credential.token);
        if (result.operator_token) setTokenToKeep(result.operator_token);
      }
      // Re-check before mounting the shell: this proves the cookie landed and
      // avoids opening EventSource and page hooks into another 401.
      const status = await getAuthStatus();
      if (status.required && !status.authenticated) {
        throw new Error(credential.kind === "token" ? t("app.auth.tokenRejected") : t("app.auth.passwordRejected"));
      }
      // A refused single sign-on the gate showed is behind us now.
      clearSignInResult();
      setAuth(status);
      setAuthReason("startup");
      setGateRequested(false);
    } finally {
      setAuthBusy(false);
    }
  }, []);

  const requestSignIn = useCallback(() => {
    setAuthReason("startup");
    setGateRequested(true);
  }, []);

  // A change to the signed-in account (a new role, a new name) or to the
  // accounts themselves (the first admin) reads the status again.
  const refreshAuth = useCallback(() => {
    getAuthStatus()
      .then(setAuth)
      .catch(() => {});
  }, []);

  const signOutNow = useCallback(() => {
    signOut()
      .catch(() => {})
      .finally(() => {
        setAuthReason("startup");
        refreshAuth();
      });
  }, [refreshAuth]);

  const viewer = useMemo(
    () => viewerFromStatus(auth, { signOut: auth?.required ? signOutNow : undefined, refresh: refreshAuth }),
    [auth, signOutNow, refreshAuth],
  );

  const navigate = useNavigate();
  const identity = auth && (!auth.required || auth.authenticated) ? viewer.user?.id ?? "" : null;
  const [previous, setPrevious] = useState<string | null>(null);
  useLayoutEffect(() => {
    if (previous === identity) return;
    setPrevious(identity);
    if (previous === null) return;
    toast.clear();
    resetFilings();
    try {
      window.sessionStorage.removeItem(userKey(demoScopedKey("platform.session"), previous));
      window.localStorage.removeItem(userKey(demoScopedKey("platform.project"), previous));
      window.localStorage.removeItem(userKey(demoScopedKey("platform.setup"), previous));
      window.sessionStorage.removeItem(filingStorageKey(previous));
      window.localStorage.removeItem(destinationStorageKey(previous));
    } catch {
      // The keyed shell still drops its in-memory state.
    }
    navigate("/", { replace: true });
  }, [identity, previous, navigate]);

  const showGate = auth !== null && auth.required && (!auth.authenticated || gateRequested);

  // A single sign-on outcome (?sign_in_error=, ?sso_linked=1) lands on the
  // page it started from. The gate and Settings › Your account say it where
  // it happened; anywhere else it is a toast.
  useEffect(() => {
    if (auth === null || showGate) return;
    const result = pendingSignInResult();
    if (!result.error && !result.linked) return;
    if (auth.user && window.location.pathname === "/settings") return;
    clearSignInResult();
    if (result.error) toast.error(signInErrorText(result.error));
    else toast.success(t("signIn.linked"));
  }, [auth, showGate]);

  // On an account change, clear the outgoing location before the new
  // account can record it as its own return address.
  if (auth === null || (previous !== null && previous !== identity)) return <AuthSplash />;

  if (showGate) {
    return (
      <AuthGate
        onSubmit={signIn}
        busy={authBusy}
        reason={authReason}
        accounts={Boolean(auth.accounts)}
        tokenSignIn={auth.accounts ? Boolean(auth.token_sign_in) : true}
        methods={auth.methods}
        require={auth.require}
        signInError={pendingSignInResult().error}
      />
    );
  }

  if (tokenToKeep) {
    return <OperatorTokenKeep token={tokenToKeep} onDone={() => setTokenToKeep(null)} />;
  }

  return (
    <ViewerProvider key={JSON.stringify([identity, viewer.role])} value={viewer}>
      <Shell
        isMock={isMock}
        authRequired={auth.required && !isMock}
        onRequestSignIn={requestSignIn}
      />
    </ViewerProvider>
  );
}

/** Reads the auth status again when the accounts change on the server. */
function ViewerRefresher(): null {
  const viewer = useViewer();
  useServerEvents((event) => {
    if (event.type === "users.updated") viewer.refresh();
  });
  return null;
}

function Shell({
  isMock,
  authRequired,
  onRequestSignIn,
}: {
  isMock: boolean;
  authRequired: boolean;
  onRequestSignIn: () => void;
}): ReactNode {
  const { user } = useViewer();
  const [eventHub] = useState(createServerEventHub);

  const onEvent = useCallback(
    (event: ServerEvent) => {
      // Before the listeners refetch: another person or tab may have changed the menus.
      if (event.type === "settings.updated" || event.type === "agent_login.updated" || event.type === "resync") {
        forgetAgentModels();
      }
      eventHub.emit(event);
    },
    [eventHub],
  );

  const stream = useEventStream(onEvent);
  const navigate = useNavigate();
  // Notifications look at every event, so they read the hub.
  useTaskNotifications(eventHub, navigate);
  // A click on a push or in-tab notification routes this tab (public/sw.js).
  useEffect(() => listenForNotificationClicks((path) => navigate(path)), [navigate]);

  return (
    <ServerEventsProvider value={eventHub}>
      <ViewerRefresher />
      <ProjectProvider userId={user?.id}>
        <SetupProvider userId={user?.id}>
          <ProjectViewerProvider>
            <PauseProvider pollMs={stream.status === "open" ? 0 : 10_000}>
              <ModeRoot
                isMock={isMock}
                authRequired={authRequired}
                onRequestSignIn={onRequestSignIn}
                streamStatus={stream.status}
              />
            </PauseProvider>
          </ProjectViewerProvider>
        </SetupProvider>
      </ProjectProvider>
    </ServerEventsProvider>
  );
}

interface ShellProps {
  isMock: boolean;
  authRequired: boolean;
  onRequestSignIn: () => void;
  streamStatus: ReturnType<typeof useEventStream>["status"];
}

function ModeRoot(props: ShellProps): ReactNode {
  const { user, role } = useViewer();
  const { activeProjects, ready, error } = useProject();
  const { pathname, search, hash } = useLocation();
  const navigate = useNavigate();
  const route = useMemo(() => matchRoute(pathname, hash), [pathname, hash]);
  const modeKey = userKey(demoScopedKey("platform.mode"), user?.id);
  const sessionKey = userKey(demoScopedKey("platform.session"), user?.id);
  const [session] = useState(() => readSession(sessionKey));
  const [preferred] = useState(() => {
    try {
      return window.localStorage.getItem(modeKey);
    } catch {
      return null;
    }
  });
  const save = useCallback(() => {
    try {
      window.sessionStorage.setItem(sessionKey, JSON.stringify(session));
    } catch {
      // Switching still works from the in-memory session.
    }
  }, [sessionKey, session]);

  const narrow = useNarrowAgent();
  const launch = route.name === "launch";
  const agent = route.name === "conversation";
  const { scope, replace } = resolveEntry(
    route, session, preferred,
    !ready ? "loading" : error ? "error" : activeProjects.length ? "available" : "empty",
    isAdmin(role),
    new URLSearchParams(search).get("demo") === "1",
  );
  useLayoutEffect(() => {
    if (replace) {
      // A launch that goes back to Agent mode opens a phone on the inbox.
      navigate(launch && narrow && replace === session.agent ? "/agent" : replace, { replace: true });
      return;
    }
    if (launch || route.name === "notfound") return;
    const mode = agent ? "agent" : "work";
    session[mode] = agent ? pathname : pathname + search + hash;
    save();
    try {
      window.localStorage.setItem(modeKey, mode);
    } catch {
      // No persistent preference.
    }
  }, [launch, replace, narrow, agent, pathname, search, hash, route.name, session, modeKey, navigate, save]);

  const priorScope = useRef(launch ? "launch" : scope);
  useEffect(() => {
    if (launch || replace || (!agent && !ready) || priorScope.current === scope) return;
    priorScope.current = scope;
    document.getElementById("main")?.focus({ preventScroll: true });
  }, [launch, replace, agent, ready, scope]);

  const waiting = useWaitingThreads(user?.id, props.streamStatus);
  const current = pathname + search + hash;
  return (
    <ModeContext.Provider value={{
      scope,
      waiting,
      // On a phone Agent mode opens on the inbox, not on the last thread.
      agent: agent ? pathname : narrow ? "/agent" : session.agent,
      work: agent || launch ? session.work : current,
    }}>
      <ShellBody key={scope} {...props} scope={scope} route={route} session={session} save={save} />
    </ModeContext.Provider>
  );
}

/* The project pages and their keyboard handlers only mount in Work. */
const ShellBody = memo(function ShellBody({
  isMock,
  authRequired,
  onRequestSignIn,
  streamStatus,
  scope,
  route,
  session,
  save,
}: ShellProps & {
  scope: NavigationScope;
  route: Route;
  session: ModeSession;
  save: () => void;
}): ReactNode {
  const location = useLocation();
  const navigate = useNavigate();
  const { project, ready, loading, activeProjects, dialog: projectDialog, select: selectProject, openEdit: editProject, openManage: manageProjects } = useProject();
  const work = scope === "work";
  // An old link to a named agent ends in Agent mode, which says where it went.
  const fromAgents = fromNamedAgents(location.search);
  const on = (key: ModuleKey) => moduleOn(project, key);
  const routeModule = ROUTE_MODULE[route.name];
  const routeOff = routeModule && !on(routeModule) ? routeModule : null;
  const [newTaskOpen, setNewTaskOpen] = useState(false);
  const [newTaskPrompt, setNewTaskPrompt] = useState<string | undefined>(undefined);
  const [newTaskArtifacts, setNewTaskArtifacts] = useState<ArtifactRef[] | undefined>(undefined);
  const [newTaskBranch, setNewTaskBranch] = useState<NewTaskBranch | undefined>(undefined);
  const [newIssueOpen, setNewIssueOpen] = useState(false);
  const [newIssueDefaults, setNewIssueDefaults] = useState<NewIssueDefaults | undefined>(undefined);
  const [help, setHelp] = useState<{
    open: boolean;
    tab: HelpTab;
    topic: string | null;
    request: number;
  }>({ open: false, tab: "glossary", topic: null, request: 0 });
  const closeHelp = useCallback(() => setHelp((current) => ({ ...current, open: false })), []);
  const [searchOpen, setSearchOpen] = useState(false);
  // Report a problem, opened from Help, Settings › Health or a task's menu.
  const [report, setReport] = useState<{ open: boolean; taskId?: string }>({ open: false });
  // The file pane is closed until asked for; it stays open across routes.
  const [filesOpen, setFilesOpen] = useState(false);

  const pollMs = streamStatus === "open" ? 0 : 10_000;
  const section = sectionTitle(route.name);
  const platformDashboard = route.name === "projects-insights";
  // One dashboard read serves the rail's badges, the Dashboard page and a
  // task's plain-text prompt, which used to read their own on every event.
  const dashboardRefresh = useEventRefresh(isDashboardEvent);
  const dashboardApi = useApi((signal) => getDashboard(signal), [dashboardRefresh, project?.id], {
    enabled: work && !platformDashboard,
    pollMs,
    scope: project?.id ?? "",
  });
  const dashboard = dashboardApi.data ?? null;

  // Release notes for the running version: fetched once per shell and after
  // an updates.updated notification, then shown once when they are unseen.
  const whatsNewRefresh = useEventRefresh((event) => event.type === "updates.updated");
  const whatsNewApi = useApi((signal) => getWhatsNew(signal), [whatsNewRefresh], { enabled: work, pollMs });
  const whatsNew = whatsNewApi.data;
  const whatsNewNotes = whatsNew?.notes ?? "";
  const hasWhatsNew = Boolean(whatsNewNotes);
  const whatsNewUnseen = Boolean(whatsNew?.unseen && hasWhatsNew);
  const [whatsNewOpen, setWhatsNewOpen] = useState(false);
  const [whatsNewAutoShown, setWhatsNewAutoShown] = useState(false);
  useEffect(() => {
    if (whatsNewAutoShown || !whatsNewUnseen) return;
    setWhatsNewAutoShown(true);
    setWhatsNewOpen(true);
  }, [whatsNewAutoShown, whatsNewUnseen]);
  const showWhatsNew = useCallback(() => {
    setWhatsNewAutoShown(true);
    setWhatsNewOpen(true);
  }, []);
  const closeWhatsNew = useCallback(() => {
    setWhatsNewOpen(false);
    if (!whatsNewApi.data?.unseen) return;
    // Clear the badge at once; a viewer's 403 is harmless and stays closed
    // for this session rather than reopening the dialog on the next refresh.
    whatsNewApi.setData((current) => (current ? { ...current, unseen: false } : current));
    void markWhatsNewSeen()
      .then((next) => whatsNewApi.setData(next))
      .catch(() => {});
  }, [whatsNewApi]);

  const waiting = dashboard
    ? heldTasks(dashboard) + (dashboard.counts.review ?? 0)
    : 0;
  const held = heldTasks(dashboard) > 0;

  // Proposals waiting in issue triage badge the rail's Issues item. The
  // dashboard does not carry this count, so it is read on its own and
  // refetched whenever an issue changes.
  const issueRefresh = useEventRefresh(isIssueEvent);
  // Issues always belong to a project, so the count waits for one: without it
  // the request has no X-Platform-Project and the server answers 400.
  const issuesOn = on("issues");
  const triageApi = useApi(
    (signal) => listIssues({ status: ["triage"] }, signal),
    [issueRefresh, project?.id],
    {
      enabled: work && !platformDashboard && Boolean(project?.id) && issuesOn,
      pollMs: pollMs ? pollMs * 3 : 0,
    },
  );
  const triage = issuesOn ? (triageApi.data?.counts.triage ?? triageApi.data?.issues.length ?? 0) : 0;

  const viewer = useViewer();
  // What waits on the signed-in person badges the rail's Waiting on me item.
  // Without an account the dashboard's count already says it.
  const signedIn = Boolean(viewer.user);
  const waitingRefresh = useEventRefresh(isWaitingEvent);
  const waitingOnMeApi = useApi((signal) => getWaiting(project?.id, signal), [waitingRefresh, project?.id, signedIn], {
    enabled: work && !platformDashboard && signedIn && Boolean(project?.id),
    pollMs,
    scope: project?.id ?? "",
  });
  const waitingOnMe = signedIn ? (waitingOnMeApi.data?.counts.total ?? 0) : 0;
  const operates = canOperate(viewer.role);
  const admin = isAdmin(viewer.role);
  // A link to one project setting opens the dialog that holds it. Those of the
  // spend page and the library are theirs to open (lib/settingLinks.ts).
  const { link: settingLink, done: settingShown } = useSettingLink();
  useEffect(() => {
    if (route.name !== "dashboard" || !settingLink || !ready) return;
    const target = activeProjects.find((item) => item.id === settingLink.project);
    if (admin && settingLink.setting === "delete_project") manageProjects();
    else if (target) {
      selectProject(target.id);
      if (admin) editProject(target, settingLink.setting);
    }
    settingShown();
  }, [route.name, settingLink, ready, admin, activeProjects, manageProjects, selectProject, editProject, settingShown]);
  // A viewer may not read the server's logs and configuration; the server
  // refuses it too.
  const openReport = useCallback(
    (taskId?: string) => {
      closeHelp();
      setReport({ open: true, taskId });
    },
    [closeHelp],
  );
  const reportProblem = operates ? openReport : null;
  const openNewTask = useCallback(
    (prompt?: string, artifacts?: ArtifactRef[], branch?: NewTaskBranch) => {
      // A viewer's role cannot start agents; the server refuses it too.
      if (!operates) {
        toast.info(t("app.readOnly.newTask"));
        return;
      }
      closeHelp();
      setSearchOpen(false);
      setNewTaskPrompt(prompt);
      setNewTaskArtifacts(artifacts);
      setNewTaskBranch(branch);
      setNewTaskOpen(true);
    },
    [closeHelp, operates],
  );

  // The pages' ways in to New task, stable so a memoised page does not
  // render again with the shell.
  const openBlankTask = useCallback(() => openNewTask(), [openNewTask]);
  const openBranchTask = useCallback(
    (branch: NewTaskBranch) => openNewTask(undefined, undefined, branch),
    [openNewTask],
  );
  const openArtifactTask = useCallback(
    (artifacts: ArtifactRef[]) => openNewTask(undefined, artifacts),
    [openNewTask],
  );

  const openNewIssue = useCallback((defaults?: NewIssueDefaults) => {
    if (!operates) return;
    closeHelp();
    setSearchOpen(false);
    setNewTaskOpen(false);
    setNewIssueDefaults(defaults);
    setNewIssueOpen(true);
  }, [closeHelp, operates]);

  const closeNewTask = useCallback(() => {
    setNewTaskOpen(false);
    setNewTaskPrompt(undefined);
    setNewTaskArtifacts(undefined);
    setNewTaskBranch(undefined);
  }, []);

  const toggleFiles = useCallback(() => setFilesOpen((value) => !value), []);

  const closeFiles = useCallback(() => {
    setFilesOpen(false);
    // Closing from inside the pane would drop focus on <body>; hand it back
    // to the toggle that opened it.
    const pane = document.getElementById("files-pane");
    if (pane && pane.contains(document.activeElement)) {
      document.getElementById("files-toggle")?.focus();
    }
  }, []);

  // Help opens at a glossary entry (a page's, by default the one on screen)
  // or on the keyboard shortcuts.
  const routeHelp = ROUTE_HELP[route.name] ?? null;
  const showHelp = useCallback((topic?: string | null, tab: HelpTab = "glossary") => {
    setNewTaskOpen(false);
    setSearchOpen(false);
    setHelp((current) => ({
      open: true,
      tab,
      topic: topic ?? null,
      request: current.request + 1,
    }));
  }, []);
  const showPageHelp = useCallback(() => showHelp(routeHelp, "glossary"), [showHelp, routeHelp]);
  const showShortcuts = useCallback(() => showHelp(null, "shortcuts"), [showHelp]);

  const openSearch = useCallback(() => {
    setNewTaskOpen(false);
    closeHelp();
    setSearchOpen(true);
  }, [closeHelp]);

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (!(event.metaKey || event.ctrlKey) || event.altKey) return;
      if (event.key.toLowerCase() !== "k") return;
      if (hasOpenModal()) return;
      event.preventDefault();
      openSearch();
    };
    document.addEventListener("keydown", onKeyDown);
    return () => document.removeEventListener("keydown", onKeyDown);
  }, [openSearch]);

  // A shortcut to a module that is off does nothing.
  const goTo = (key: ModuleKey, path: string) => () => {
    if (on(key)) navigate(path);
  };
  useKeyboard([
    { keys: "n", handler: () => openNewTask() },
    {
      keys: "c",
      handler: () => {
        if (issuesOn) openNewIssue(currentNewIssueDefaults());
      },
    },
    { keys: "f", handler: toggleFiles },
    { keys: "g d", handler: () => navigate("/work") },
    { keys: "g t", handler: () => navigate("/tasks") },
    { keys: "g i", handler: goTo("issues", "/issues") },
    { keys: "g m", handler: goTo("automations", "/automations") },
    { keys: "g n", handler: goTo("insights", "/insights") },
    { keys: "g l", handler: goTo("library", "/library") },
    { keys: "g f", handler: goTo("artifacts", "/artifacts") },
    { keys: "g b", handler: goTo("git_review", "/branches") },
    { keys: "g p", handler: goTo("git_review", "/pull-requests") },
    { keys: "g c", handler: goTo("bake_offs", BAKE_OFFS_HREF) },
    {
      keys: "/",
      handler: () => {
        if (focusTaskSearch()) return;
        requestTaskSearchFocus();
        navigate("/tasks");
      },
    },
  ], work);
  useKeyboard([{ keys: "?", handler: showShortcuts }]);

  useEffect(() => {
    const base =
      route.name === "issue"
        ? t("app.documentTitle.issue", { id: route.id.toUpperCase() })
        : t("app.documentTitle.section", { section });
    document.title = waiting > 0 ? t("app.documentTitle.waiting", { count: waiting, title: base }) : base;
  }, [route, section, waiting]);

  // Keep the tab status visible on top of the installed app mark.
  useEffect(() => {
    const link = document.querySelector<HTMLLinkElement>('link[rel="icon"]');
    if (!link) return;
    const lamp = held ? "#ffc845" : waiting > 0 ? "#9fcdff" : "#5be09a";
    link.href = signalFavicon(lamp);
  }, [held, waiting]);

  const handleCreated = (taskId: string, autostart: boolean) => {
    closeNewTask();
    if (autostart) {
      navigate(`/tasks/${encodeURIComponent(taskId)}`);
    } else {
      navigate("/tasks");
    }
  };

  const helpPanel = help.open ? (
    <HelpPanel
      open
      request={help.request}
      tab={help.tab}
      topic={help.topic}
      onClose={closeHelp}
    />
  ) : null;
  const projectDialogOpen = projectDialog?.mode === "create" || projectDialog?.mode === "edit";

  const searchPanel = searchOpen ? <GlobalSearch open onClose={() => setSearchOpen(false)} /> : null;
  if (!work) {
    return (
      <HelpProvider value={showHelp}>
        <a href="#main" className="skip-link">{t("shell.skipToContent")}</a>
        <div className="entry-shell">
          <EntryRail />
          <div className="main">
            <EntryBar onShowHelp={showPageHelp} onOpenSearch={openSearch} streamStatus={streamStatus} isMock={isMock} pollMs={pollMs} />
            {route.name === "conversation" ? <AgentModeNotice /> : null}
            {fromAgents !== null ? <NamedAgentsNotice from={fromAgents} /> : null}
            {route.name === "conversation" ? (
              <AgentHome id={route.id} report={route.report} session={session} save={save} pollMs={pollMs} streamStatus={streamStatus} />
            ) : ready && admin && route.name === "setup" ? (
              <SetupWizard />
            ) : (
              <main className="onboarding" id="main" tabIndex={-1}>
                <div className="onboarding__panel">
                  <h1 className="onboarding__title">
                    {loading ? t("app.onboarding.reading") : t("app.onboarding.opening")}
                  </h1>
                  <p className="onboarding__body">
                    {activeProjects.length === 0 ? t("app.onboarding.noProject") : t("app.onboarding.loadingProject")}
                  </p>
                </div>
              </main>
            )}
          </div>
        </div>
        {searchPanel}
        {helpPanel}
        <ToastViewport />
      </HelpProvider>
    );
  }

  if (platformDashboard) {
    return (
      <HelpProvider value={showHelp}>
        <a href="#main" className="skip-link">{t("shell.skipToContent")}</a>
        <div className="entry-shell">
          <EntryRail />
          <div className="main">
            <nav className="platform-shell__nav" aria-label={t("app.productName")}>
              <ModeSwitch />
              <Link to="/work" className="section__link">{t("acrossProjects.nav.projectDashboard")}</Link>
              <NotificationBell pollMs={pollMs} />
              <ViewerBadge />
            </nav>
            <main id="main" className="main-content" tabIndex={-1}>
              <LazyContent pending={<SkeletonRows />}>
                <AcrossProjects pollMs={pollMs} />
              </LazyContent>
            </main>
          </div>
        </div>
        {searchPanel}
        {helpPanel}
      </HelpProvider>
    );
  }

  const phoneShell: PhoneShell = {
    pathname: location.pathname,
    dashboard,
    triage,
    waitingOnMe,
    streamStatus,
    isMock,
    filesOpen,
    onToggleFiles: toggleFiles,
    onShowHelp: showPageHelp,
    onOpenSearch: openSearch,
    onNewTask: openBlankTask,
  };

  return (
    <HelpProvider value={showHelp}>
      <PhoneShellContext.Provider value={phoneShell}>
      <ReportProblemProvider value={reportProblem}>
      <div className="app-shell" data-files={filesOpen ? "open" : "closed"}>
        <a href="#main" className="skip-link">
          {t("shell.skipToContent")}
        </a>
        <Rail
          pathname={location.pathname}
          dashboard={dashboard}
          triage={triage}
          waitingOnMe={waitingOnMe}
        />

        <div className="main">
          <TopBar
            section={section}
            pathname={location.pathname}
            streamStatus={streamStatus}
            isMock={isMock}
            onNewTask={openBlankTask}
            onOpenSearch={openSearch}
            filesOpen={filesOpen}
            onToggleFiles={toggleFiles}
            onShowHelp={showPageHelp}
            pollMs={pollMs}
          />

          {/* Shell notices under the top bar. The task page measures its top
              from here, so this wrapper is always rendered. */}
          <div id="shell-notices" className="shell-notices">
            {isMock ? <DemoBar /> : null}
            <WorkTour />
            <PauseBar />
            <NamedAgentsNotice />
          </div>

          <div id="usage-float" className="usage-float">
            <UsageLimits />
          </div>

          <main id="main" className="main-content" tabIndex={-1} key={project?.id}>
            <LazyContent
              key={"id" in route ? `${route.name}:${route.id}` : route.name}
              pending={
                <section className="page" role="status">
                  <span className="sr-only">{t("app.loadingSection", { section })}</span>
                  <SkeletonRows />
                </section>
              }
            >
              {routeOff ? <ModuleOff module={routeOff} /> : null}
              {route.name === "dashboard" ? (
                <Dashboard dashboard={dashboardApi} onNewTask={openNewTask} />
              ) : null}
              {route.name === "archived-agents" ? <ArchivedAgents /> : null}
              {route.name === "tasks" ? (
                <Tasks pollMs={pollMs} onNewTask={openBlankTask} />
              ) : null}
              {route.name === "waiting-on-me" ? (
                <WaitingOnMe pollMs={pollMs} />
              ) : null}
              {route.name === "task" ? (
                <TaskDetail
                  key={route.id}
                  id={route.id}
                  pollMs={pollMs}
                  pendingPrompt={
                    dashboard?.needs_input.find((run) => run.task_id === route.id)?.pending_prompt
                  }
                />
              ) : null}
              {route.name === "issues" && !routeOff ? <Issues onNewIssue={openNewIssue} /> : null}
              {route.name === "issue" ? <IssueDetail key={route.id} id={route.id} /> : null}
              {route.name === "automations" && !routeOff ? (
                <Automations pollMs={pollMs} />
              ) : null}
              {route.name === "insights" && !routeOff ? (
                <Insights pollMs={pollMs} onNewTask={openBlankTask} />
              ) : null}
              {route.name === "library" && !routeOff ? <Library /> : null}
              {route.name === "artifacts" && !routeOff ? (
                <Artifacts />
              ) : null}
              {route.name === "branches" && !routeOff ? (
                <Branches onNewTask={openBranchTask} />
              ) : null}
              {route.name === "pull-requests" && !routeOff ? <PullRequests /> : null}
              {route.name === "connections" && !routeOff ? <Connections /> : null}
              {route.name === "artifact" ? (
                <ArtifactDetail key={route.id} id={route.id} onNewTask={openArtifactTask} />
              ) : null}
              {route.name === "bake-offs" && !routeOff ? (
                <BakeOffs pollMs={pollMs} onNewTask={openBlankTask} />
              ) : null}
              {route.name === "bake-off" ? (
                <BakeOff key={route.id} id={route.id} pollMs={pollMs} />
              ) : null}
              {route.name === "settings" ? (
                <Settings
                  onNewTask={openBlankTask}
                  authRequired={authRequired}
                  onRequestSignIn={onRequestSignIn}
                  runtime={dashboard?.herdr}
                  onShowWhatsNew={showWhatsNew}
                  whatsNewUnseen={whatsNewUnseen}
                  hasWhatsNew={hasWhatsNew}
                />
              ) : null}
              {route.name === "notfound" ? (
                <section className="page">
                  <EmptyState
                    title={t("app.notFound.title")}
                    body={t("app.notFound.body")}
                    action={
                      <Link to="/work" className="btn btn--sm">
                        {t("app.notFound.action")}
                      </Link>
                    }
                  />
                </section>
              ) : null}
            </LazyContent>
          </main>
        </div>

        <TabBar shell={phoneShell} />

        {project ? (
          <FilesPane
            key={project.id}
            project={project}
            open={filesOpen}
            onClose={closeFiles}
          />
        ) : null}

        {operates && newTaskOpen ? (
          <NewTaskDialog
            open
            initialPrompt={newTaskPrompt}
            initialArtifacts={newTaskArtifacts}
            branch={newTaskBranch}
            onClose={closeNewTask}
            onCreated={handleCreated}
            onBakeOffCreated={(id) => {
              closeNewTask();
              navigate(bakeOffHref(id));
            }}
          />
        ) : null}
        {operates && newIssueOpen ? (
          <NewIssueDialog
            open
            defaults={newIssueDefaults}
            onClose={() => setNewIssueOpen(false)}
          />
        ) : null}
        {searchPanel}
        {helpPanel}
        <WhatsNewDialog
          open={whatsNewOpen}
          version={whatsNew?.version ?? ""}
          notes={whatsNewNotes}
          onClose={closeWhatsNew}
        />
        {operates && report.open ? (
          <ReportProblemDialog
            open
            taskId={report.taskId}
            onClose={() => setReport({ open: false })}
          />
        ) : null}
        {admin && projectDialogOpen ? <ProjectDialog /> : null}
        {admin && projectDialog?.mode === "manage" ? <ProjectsDialog /> : null}
        <ToastViewport />
      </div>
      </ReportProblemProvider>
      </PhoneShellContext.Provider>
    </HelpProvider>
  );
});

function signalFavicon(lamp: string): string {
  const svg = brandIcon.replace(
    "</svg>",
    `<circle cx="105" cy="23" r="20" fill="${lamp}" stroke="#0b1d3a" stroke-width="6"/></svg>`,
  );
  return `data:image/svg+xml,${encodeURIComponent(svg)}`;
}
