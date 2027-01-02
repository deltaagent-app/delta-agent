import { createContext, useContext, useEffect, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { DropdownMenu, type DropdownMenuOption } from "@astryxdesign/core/DropdownMenu";
import { IconButton } from "@astryxdesign/core/IconButton";
import {
  hostBuildNote,
  runtimeName,
  type Dashboard,
  type HealthSummary,
  type ModuleKey,
  type OpenBakeOff,
  type RuntimeHealth,
} from "../lib/api";
import { BAKE_OFFS_HREF, bakeOffHref, bakeOffProgressLine } from "../lib/bakeOffs";
import { useModules } from "../lib/modules";
import { canOperate, useViewer } from "../lib/viewer";
import { formatNumber } from "../lib/format";
import { demoScopedKey } from "../lib/demo";
import type { StreamStatus } from "../hooks/useEventStream";
import { Link } from "../lib/router";
import { ModeSwitch, useMode, WaitingCount } from "./ModeSwitch";
import { useTheme } from "../lib/theme";
import { heldTasks } from "../lib/sandboxAsk";
import { t, type MessageKey } from "../i18n";
import { ContenderLamps } from "./BakeOffRow";
import { Icon, type IconName } from "./Icon";
import { ProjectSwitcher } from "./ProjectSwitcher";
import { connectionLamp, connectionText, connectionTitle, themeSwitchLabel } from "./TopBar";
import { UsageLimits } from "./UsageLimits";

type NavItem = {
  to: string;
  /** The section's name, read with t() when the item renders. */
  label: MessageKey;
  icon: IconName;
  match: string;
  /** The module that owns the section; it is hidden while that is off. */
  module?: ModuleKey;
  /** Shown only while user accounts are on: a section about one person. */
  personal?: boolean;
  /** Secondary sections folded under this one, shown while it is expanded. */
  children?: NavItem[];
};

const NAV: NavItem[] = [
  { to: "/work", label: "nav.dashboard", icon: "dashboard", match: "dashboard" },
  { to: "/waiting-on-me", label: "nav.waitingOnMe", icon: "inbox", match: "waiting-on-me", personal: true },
  {
    to: "/tasks",
    label: "nav.tasks",
    icon: "tasks",
    match: "tasks",
    children: [
      { to: BAKE_OFFS_HREF, label: "nav.bakeOffs", icon: "board", match: "bake-offs", module: "bake_offs" },
    ],
  },
  { to: "/issues", label: "nav.issues", icon: "issues", match: "issues", module: "issues" },
  { to: "/automations", label: "nav.automations", icon: "clock", match: "automations", module: "automations" },
  { to: "/insights", label: "nav.insights", icon: "insights", match: "insights", module: "insights" },
  {
    to: "/library",
    label: "nav.library",
    icon: "library",
    match: "library",
    module: "library",
    children: [
      { to: "/artifacts", label: "nav.artifacts", icon: "artifacts", match: "artifacts", module: "artifacts" },
      { to: "/connections", label: "nav.connections", icon: "plug", match: "connections", module: "connections" },
    ],
  },
  {
    to: "/branches",
    label: "nav.branches",
    icon: "branch",
    match: "branches",
    module: "git_review",
    children: [
      {
        to: "/pull-requests",
        label: "nav.pullRequests",
        icon: "pull-request",
        match: "pull-requests",
        module: "git_review",
      },
    ],
  },
];

const SETTINGS: NavItem = { to: "/settings", label: "nav.settings", icon: "settings", match: "settings" };

/** Where a section's open groups are remembered between reloads. */
const RAIL_GROUPS_KEY = "platform.rail.groups";

function readExpandedGroups(): Set<string> {
  try {
    const raw = window.localStorage.getItem(demoScopedKey(RAIL_GROUPS_KEY));
    const parsed: unknown = raw ? JSON.parse(raw) : [];
    return new Set(Array.isArray(parsed) ? parsed.filter((value) => typeof value === "string") : []);
  } catch {
    return new Set();
  }
}

function writeExpandedGroups(expanded: ReadonlySet<string>): void {
  try {
    const key = demoScopedKey(RAIL_GROUPS_KEY);
    if (expanded.size) window.localStorage.setItem(key, JSON.stringify([...expanded]));
    else window.localStorage.removeItem(key);
  } catch {
    // A per-browser convenience; losing it is harmless.
  }
}

/** The phone tab bar's preference: the first four sections that are on get
 *  a tab, the rest live behind More. */
const TAB_ORDER = [
  "dashboard",
  "tasks",
  "waiting-on-me",
  "library",
  "issues",
  "bake-offs",
  "artifacts",
  "automations",
  "branches",
  "insights",
  "pull-requests",
  "connections",
];

/** The sections whose module is on, in rail order. Waiting on me needs
 *  accounts: without them the dashboard already lists what waits. A hidden
 *  parent gives way to any visible child, so a page is never lost because
 *  the section it folds under is off. */
function useVisibleNav(): NavItem[] {
  const modules = useModules();
  const { accounts } = useViewer();
  const filter = (items: NavItem[]): NavItem[] => {
    const visible: NavItem[] = [];
    for (const item of items) {
      const children = item.children ? filter(item.children) : undefined;
      const shown =
        (!item.module || modules.on(item.module)) && (!item.personal || accounts);
      if (shown) {
        visible.push({ ...item, children: children?.length ? children : undefined });
      } else if (children?.length) {
        visible.push(...children);
      }
    }
    return visible;
  };
  return filter(NAV);
}

/** Every visible section, parents and folded children alike, in rail order. */
function flattenNav(items: NavItem[]): NavItem[] {
  return items.flatMap((item) => [item, ...(item.children ? flattenNav(item.children) : [])]);
}

/** The group whose folded child is the current section. */
function activeGroup(items: NavItem[], active: string): string | null {
  for (const item of items) {
    if (item.children?.some((child) => child.match === active)) return item.match;
    if (item.children) {
      const nested = activeGroup(item.children, active);
      if (nested) return nested;
    }
  }
  return null;
}

function activeSection(pathname: string): string {
  if (pathname === "/work") return "dashboard";
  if (pathname.startsWith("/waiting-on-me")) return "waiting-on-me";
  if (pathname.startsWith("/tasks")) return "tasks";
  if (pathname.startsWith("/bake-offs")) return "bake-offs";
  if (pathname.startsWith("/issues")) return "issues";
  if (pathname.startsWith("/automations")) return "automations";
  if (pathname.startsWith("/insights")) return "insights";
  if (pathname.startsWith("/library")) return "library";
  if (pathname.startsWith("/artifacts")) return "artifacts";
  if (pathname.startsWith("/branches")) return "branches";
  if (pathname.startsWith("/pull-requests")) return "pull-requests";
  if (pathname.startsWith("/connections")) return "connections";
  if (pathname.startsWith("/settings")) return "settings";
  return "";
}

/** The section to light. A comparison stays reachable while the bake-offs
 *  module is off; its contenders are tasks, so it lights Tasks then. */
function activeItem(pathname: string, visible: NavItem[]): string {
  const section = activeSection(pathname);
  return section === "bake-offs" && !visible.some((item) => item.match === section) ? "tasks" : section;
}

/** The rail lists this many undecided bake-offs; the page has them all. */
const RAIL_BAKE_OFFS = 3;

type Badge = { count: number; label: string };

/**
 * Only counts that wait on the human are shown: turns that need input or
 * review on the dashboard, bake-offs that can be compared, proposed learnings
 * in the library, and issue proposals waiting in triage.
 */
function attentionBadge(
  match: string,
  dashboard: Dashboard | null,
  triage = 0,
  waitingOnMe = 0,
): Badge | null {
  const counts = dashboard?.counts;
  if (match === "waiting-on-me") {
    return waitingOnMe > 0
      ? { count: waitingOnMe, label: t("rail.badge.waitingOnMe", { count: waitingOnMe }) }
      : null;
  }
  if (match === "dashboard") {
    const waiting = heldTasks(dashboard) + (counts?.review ?? 0);
    return waiting > 0 ? { count: waiting, label: t("rail.badge.waiting", { count: waiting }) } : null;
  }
  if (match === "bake-offs") {
    const ready = (dashboard?.bake_offs ?? []).filter((bakeOff) => bakeOff.state === "ready").length;
    return ready > 0 ? { count: ready, label: t("rail.badge.bakeOffs", { count: ready }) } : null;
  }
  if (match === "issues") {
    return triage > 0 ? { count: triage, label: t("rail.badge.triage", { count: triage }) } : null;
  }
  if (match === "library") {
    const learnings = dashboard?.proposed_learnings ?? 0;
    return learnings > 0
      ? { count: learnings, label: t("rail.badge.learnings", { count: learnings }) }
      : null;
  }
  return null;
}

const badgeText = (count: number) =>
  count > 99 ? t("rail.badge.overflow", { max: 99 }) : formatNumber(count);

/** One badge for several that wait under a folded group. */
function combineBadges(badges: Badge[]): Badge | null {
  if (!badges.length) return null;
  if (badges.length === 1) return badges[0];
  return {
    count: badges.reduce((total, badge) => total + badge.count, 0),
    label: badges.map((badge) => badge.label).join(" · "),
  };
}

/** A section's accessible name, with what waits there. */
function linkLabel(section: string, badge: Badge | null): string {
  return badge ? t("rail.link.label", { section, badge: badge.label }) : section;
}

/** A section's tooltip, with what waits there. */
function linkTitle(section: string, badge: Badge | null): string {
  return badge ? t("rail.link.title", { section, badge: badge.label }) : section;
}

export function Rail({
  pathname,
  dashboard,
  triage = 0,
  waitingOnMe = 0,
}: {
  pathname: string;
  dashboard: Dashboard | null;
  /** Issue proposals waiting in triage. */
  triage?: number;
  /** What waits on the signed-in person. */
  waitingOnMe?: number;
}): ReactNode {
  const tree = useVisibleNav();
  const visible = flattenNav(tree);
  const active = activeItem(pathname, visible);
  const openGroup = activeGroup(tree, active);
  const [expandedGroups, setExpandedGroups] = useState<ReadonlySet<string>>(() => {
    const stored = readExpandedGroups();
    if (openGroup) stored.add(openGroup);
    return stored;
  });

  // A page opened from elsewhere (a link, the palette, a notification) opens
  // the group that holds it. After that the toggle is the human's.
  useEffect(() => {
    if (!openGroup) return;
    setExpandedGroups((current) => {
      if (current.has(openGroup)) return current;
      return new Set(current).add(openGroup);
    });
  }, [openGroup]);

  useEffect(() => {
    writeExpandedGroups(expandedGroups);
  }, [expandedGroups]);

  const toggleGroup = (match: string) => {
    setExpandedGroups((current) => {
      const next = new Set(current);
      if (next.has(match)) next.delete(match);
      else next.add(match);
      return next;
    });
  };

  const ownBadge = (item: NavItem) => attentionBadge(item.match, dashboard, triage, waitingOnMe);
  const groupBadge = (
    item: NavItem,
    expanded: boolean,
  ): { badge: Badge | null; aggregated: boolean } => {
    const own = ownBadge(item);
    if (expanded || !item.children?.length) return { badge: own, aggregated: false };
    const childBadges = item.children
      .map(ownBadge)
      .filter((badge): badge is Badge => badge !== null);
    const badges = [...(own ? [own] : []), ...childBadges];
    if (!badges.length) return { badge: null, aggregated: false };
    if (badges.length === 1) return { badge: badges[0], aggregated: badges[0] !== own };
    return { badge: combineBadges(badges), aggregated: true };
  };

  const counts = dashboard?.counts;
  const held = heldTasks(dashboard);
  const review = counts?.review ?? 0;
  const herdr = dashboard?.herdr;
  const runtime = runtimeName(herdr?.backend);
  const runtimeWhere =
    herdr?.backend === "direct"
      ? t("rail.runtime.builtIn")
      : t("rail.runtime.session", { session: herdr?.session ?? "" });
  const hostNote = hostBuildNote(herdr);
  const health = dashboard?.health;
  const updates = dashboard?.updates;
  const { limited } = useViewer();

  const renderLink = (item: NavItem, badge: Badge | null, aggregated = false) => {
    const isActive = active === item.match;
    const label = t(item.label);
    return (
      <Link
        key={item.to}
        to={item.to}
        className="rail__link"
        data-active={isActive}
        aria-current={isActive ? "page" : undefined}
        aria-label={linkLabel(label, badge)}
        title={linkTitle(label, badge)}
      >
        <Icon name={item.icon} size={17} />
        <span className="rail__label">{label}</span>
        {badge ? (
          <span
            className="rail__badge"
            data-aggregated={aggregated ? "true" : undefined}
            aria-hidden="true"
          >
            {badgeText(badge.count)}
          </span>
        ) : null}
      </Link>
    );
  };

  const renderGroup = (item: NavItem) => {
    const children = item.children ?? [];
    const expanded = expandedGroups.has(item.match);
    const { badge, aggregated } = groupBadge(item, expanded);
    const label = t(item.label);
    const listId = `rail-group-${item.match}`;
    const toggleLabel = expanded
      ? t("rail.group.collapse", { section: label })
      : t("rail.group.expand", { section: label });
    return (
      <div key={item.to} className="rail__group" data-expanded={expanded}>
        <div className="rail__group-row">
          {renderLink(item, badge, aggregated)}
          <IconButton
            label={toggleLabel}
            tooltip={toggleLabel}
            icon={<Icon name={expanded ? "chevron-down" : "chevron-right"} size={13} />}
            variant="ghost"
            size="sm"
            className="plain-button rail__group-toggle"
            aria-expanded={expanded}
            aria-controls={listId}
            onClick={() => toggleGroup(item.match)}
          />
        </div>
        <ul
          className="rail__children"
          id={listId}
          aria-label={t("rail.group.list", { section: label })}
        >
          {children.map((child) => (
            <li key={child.to}>
              {renderLink(child, ownBadge(child))}
              {child.match === "bake-offs" ? (
                <RailBakeOffs bakeOffs={dashboard?.bake_offs ?? []} pathname={pathname} />
              ) : null}
            </li>
          ))}
        </ul>
      </div>
    );
  };

  return (
    <aside className="rail" aria-label={t("rail.label")}>
      <Link
        to={limited ? "/work" : "/platform"}
        className="rail__brand"
        aria-label={t("nav.platformDashboard")}
        title={t("nav.platformDashboard")}
      >
        <span className="rail__mark" aria-hidden="true" data-held={held + review > 0}>
          <img src="/mark-dark.svg" width="36" height="36" alt="" />
        </span>
        <span className="rail__name">{t("app.productName")}</span>
      </Link>

      <ModeSwitch />
      <ProjectSwitcher pathname={pathname} />

      <nav className="rail__nav" aria-label={t("rail.sections")}>
        {tree.map((item) =>
          item.children?.length
            ? renderGroup(item)
            : renderLink(item, ownBadge(item)),
        )}
      </nav>

      <div className="rail__spacer" />

      <nav className="rail__nav rail__nav--foot" aria-label={t("rail.system")}>
        {renderLink(SETTINGS, null)}
      </nav>

      {updates?.available && updates.latest_version ? (
        <Link
          to="/settings#updates"
          className="rail__update"
          aria-label={t("rail.update.title", { version: updates.latest_version })}
          title={t("rail.update.title", { version: updates.latest_version })}
        >
          <Icon name="arrow-down" size={12} />
          <span>{t("rail.update.available", { version: updates.latest_version })}</span>
        </Link>
      ) : null}

      <Link
        to="/settings#health"
        className="rail__footer"
        aria-label={footerLabel(herdr, runtime, runtimeWhere, health)}
        title={
          herdr
            ? herdr.ok
              ? hostNote
                ? hostBuildTitle(herdr)
                : `${t("rail.runtime.connected", {
                    runtime,
                    version: herdr.version ?? "",
                    where: runtimeWhere,
                  })}${healthTitle(health)}`
              : `${herdr.error ?? t("rail.runtime.unavailableTitle", { runtime })}${healthTitle(health)}`
            : t("rail.runtime.waiting")
        }
      >
        <span
          className="lamp"
          data-status={footerLamp(herdr, health)}
          data-lit={Boolean(herdr)}
          aria-hidden="true"
        />
        <span className="rail__footer-text">
          <span>
            {runtime} {herdr?.version ? <span className="mono">{herdr.version}</span> : null}
          </span>
          {hostNote ? (
            <span className="rail__footer-sub rail__footer-sub--caution">
              <Icon name="warning" size={11} />
              {hostNote}
            </span>
          ) : herdr && herdr.ok && health && (health.fail || health.warn) ? (
            <span className={`rail__footer-sub rail__footer-sub--health`} data-status={health.fail ? "fail" : "warn"}>
              <Icon name="warning" size={11} />
              {healthNote(health)}
            </span>
          ) : (
            <span className="rail__footer-sub">
              {herdr
                ? herdr.ok
                  ? runtimeWhere
                  : t("rail.runtime.unavailable")
                : t("rail.runtime.connecting")}
            </span>
          )}
        </span>
      </Link>
    </aside>
  );
}

/**
 * The undecided bake-offs under their section, each a link to its comparison
 * with a lamp per contender and how many settled: on every page, live.
 */
function RailBakeOffs({ bakeOffs, pathname }: { bakeOffs: OpenBakeOff[]; pathname: string }): ReactNode {
  if (!bakeOffs.length) return null;
  return (
    <ul className="rail__bake-offs" aria-label={t("rail.bakeOffs.label")}>
      {bakeOffs.slice(0, RAIL_BAKE_OFFS).map((bakeOff) => {
        const isActive = pathname === bakeOffHref(bakeOff.id);
        const label = t("rail.bakeOffs.item", { title: bakeOff.title, progress: bakeOffProgressLine(bakeOff) });
        return (
          <li key={bakeOff.id}>
            <Link
              to={bakeOffHref(bakeOff.id)}
              className="rail__bake-off"
              data-active={isActive}
              aria-current={isActive ? "page" : undefined}
              aria-label={label}
              title={label}
            >
              <ContenderLamps contenders={bakeOff.contenders} />
              <span className="rail__bake-off-title">{bakeOff.title}</span>
              <span className="rail__bake-off-count tabular" aria-hidden="true">
                {t("rail.bakeOffs.count", { settled: bakeOff.settled, total: bakeOff.contenders.length })}
              </span>
            </Link>
          </li>
        );
      })}
    </ul>
  );
}

/** The footer lamp: the runtime first, then a failing system check. */
function footerLamp(runtime: RuntimeHealth | undefined, health: HealthSummary | undefined): string {
  if (!runtime) return "stopped";
  if (!runtime.ok || (health?.fail ?? 0) > 0) return "failed";
  return "running";
}

/** The footer's short count of what Settings › Health found: the worst. */
function healthNote(health: HealthSummary): string {
  if (health.fail) return t("health.verdict.fail", { count: health.fail });
  return t("health.verdict.warn", { count: health.warn });
}

/** Every finding the last run counted. */
function healthCount(health: HealthSummary): string {
  if (health.fail && health.warn) return t("health.verdict.both", { fail: health.fail, warn: health.warn });
  return healthNote(health);
}

function healthTitle(health: HealthSummary | undefined): string {
  if (!health || (!health.fail && !health.warn)) return "";
  return ` · ${t("rail.health.title", { note: healthCount(health) })}`;
}

function footerLabel(
  runtime: RuntimeHealth | undefined,
  name: string,
  where: string,
  health: HealthSummary | undefined,
): string {
  const state = runtime
    ? runtime.ok
      ? t("rail.footer.connected", { runtime: name, where })
      : t("rail.footer.unavailable", { runtime: name })
    : t("rail.footer.loading");
  return health && (health.fail || health.warn)
    ? t("rail.health.ariaFindings", { state, findings: healthCount(health) })
    : t("rail.health.aria", { state });
}

/** The rail footer's explanation for a terminal host that does not run the
 *  server's build. */
function hostBuildTitle(runtime: RuntimeHealth): string {
  const host = runtime.host;
  return t("rail.runtime.hostBuild", {
    status: host?.status === "older" ? "older" : "other",
    version: runtime.version ?? "",
    server: host?.server_version ?? "?",
  });
}

/** What the phone's bars know of the app around the page. */
export interface PhoneShell {
  pathname: string;
  dashboard: Dashboard | null;
  /** Issue proposals waiting in triage. */
  triage: number;
  /** What waits on the signed-in person. */
  waitingOnMe: number;
  streamStatus: StreamStatus;
  isMock: boolean;
  filesOpen: boolean;
  onToggleFiles: () => void;
  /** Opens Help at the page on screen. */
  onShowHelp: () => void;
  onOpenSearch: () => void;
  onNewTask: () => void;
}

/** For an open task's own bar, which takes the tab bar's place on a phone. */
export const PhoneShellContext = createContext<PhoneShell | null>(null);

/** The rows of the app's menu: Agent, the given sections, and the app's controls. */
function appMenuItems(
  shell: PhoneShell,
  sections: NavItem[],
  {
    active,
    agent,
    waits,
    limited,
    theme,
  }: {
    active: string;
    agent: string;
    waits: Badge | null;
    limited: boolean;
    theme: ReturnType<typeof useTheme>;
  },
): DropdownMenuOption[] {
  const { dashboard, triage, waitingOnMe, filesOpen, onToggleFiles, onShowHelp } = shell;
  const sheetHealth = dashboard?.health;
  const updates = dashboard?.updates;
  const nextTheme = theme.resolved === "dark" ? "light" : "dark";
  const runningBakeOffs = (dashboard?.bake_offs ?? []).filter((bakeOff) => bakeOff.state === "running").length;
  return [
    {
      id: "agent-mode", href: agent, label: t("mode.switchAgent"), icon: <Icon name="comment" size={18} />,
      endContent: waits ? <WaitingCount {...waits} /> : undefined,
    },
    ...sections.map((item) => {
      const isActive = active === item.match;
      const badge = attentionBadge(item.match, dashboard, triage, waitingOnMe);
      return {
        id: item.match,
        href: item.to,
        icon: <Icon name={item.icon} size={18} />,
        label: <span aria-current={isActive ? "page" : undefined}>{t(item.label)}</span>,
        endContent: badge ? (
          <span className="tabbar__sheet-badge" aria-label={badge.label}>{badgeText(badge.count)}</span>
        ) : item.match === "bake-offs" && runningBakeOffs ? (
          <span className="tabbar__sheet-note">{t("rail.more.bakeOffsRunning", { count: runningBakeOffs })}</span>
        ) : undefined,
      };
    }),
    // A person limited to some projects is refused the page across every
    // project.
    ...(limited
      ? []
      : [
          {
            id: "platform",
            href: "/platform",
            label: t("nav.platformDashboard"),
            icon: <Icon name="dashboard" size={18} />,
          },
        ]),
    {
      id: "health",
      href: "/settings#health",
      label: t("rail.health.menu"),
      icon: <Icon name="checklist" size={18} />,
      endContent:
        sheetHealth && (sheetHealth.fail || sheetHealth.warn) ? (
          <span className="tabbar__sheet-badge" aria-label={healthCount(sheetHealth)}>
            {badgeText(sheetHealth.fail + sheetHealth.warn)}
          </span>
        ) : undefined,
    },
    ...(updates?.available && updates.latest_version
      ? [
          {
            id: "updates",
            href: "/settings#updates",
            icon: <Icon name="arrow-down" size={18} />,
            label: t("rail.update.available", { version: updates.latest_version }),
          },
        ]
      : []),
    { type: "divider" },
    {
      label: themeSwitchLabel(nextTheme),
      icon: <Icon name={theme.resolved === "dark" ? "sun" : "moon"} size={18} />,
      onClick: theme.toggle,
      hasCloseOnSelect: false,
    },
    {
      label: t("rail.more.help"),
      icon: <Icon name="help" size={18} />,
      onClick: onShowHelp,
    },
    {
      label: filesOpen ? t("rail.more.hideFiles") : t("rail.more.files"),
      icon: <Icon name="folder" size={18} />,
      onClick: onToggleFiles,
    },
  ];
}

/**
 * The app's menu for an open task, whose own bar takes the tab bar's place on
 * a phone: every section, search and New task, which the other pages have in
 * their bars. Empty outside the shell.
 */
export function useTaskAppMenu(): DropdownMenuOption[] {
  const shell = useContext(PhoneShellContext);
  const visible = flattenNav(useVisibleNav());
  const theme = useTheme();
  const { limited, role } = useViewer();
  const { agent, waiting } = useMode();
  if (!shell) return [];
  const waits = waiting.size ? { count: waiting.size, label: t("agentInbox.waiting", { count: waiting.size }) } : null;
  return [
    { id: "search", label: t("globalSearch.title"), icon: <Icon name="search" size={18} />, onClick: shell.onOpenSearch },
    ...(canOperate(role)
      ? [{ id: "new-task", label: t("topBar.newTask.label"), icon: <Icon name="plus" size={18} />, onClick: shell.onNewTask }]
      : []),
    { type: "divider" },
    ...appMenuItems(shell, [...visible, SETTINGS], { active: activeItem(shell.pathname, visible), agent, waits, limited, theme }),
  ];
}

/**
 * Phone navigation (720px and narrower): a fixed bottom tab bar with four
 * sections and More. More opens a sheet with the remaining sections, the
 * theme toggle, shortcuts, project files, usage limits and the connection.
 * The bar's height is published as --bottom-nav-height (shell.css). An open
 * task has its own bar in this place (taskDetail/PhoneBar.tsx).
 */
export function TabBar({ shell }: { shell: PhoneShell }): ReactNode {
  const { pathname, dashboard, triage, waitingOnMe, streamStatus, isMock } = shell;
  const visible = flattenNav(useVisibleNav());
  const active = activeItem(pathname, visible);
  const theme = useTheme();
  const [open, setOpen] = useState(false);
  const { limited } = useViewer();
  const tabs = TAB_ORDER.map((match) => visible.find((item) => item.match === match))
    .filter((item): item is NavItem => Boolean(item))
    .slice(0, 4);
  const more = [...visible.filter((item) => !tabs.includes(item)), SETTINGS];
  const moreActive = more.some((item) => item.match === active);
  const moreBadge = more.map((item) => attentionBadge(item.match, dashboard, triage, waitingOnMe)).find(Boolean) ?? null;
  const connection = connectionText(streamStatus);
  const herdr = dashboard?.herdr;
  const runtimeState = herdr
    ? herdr.ok
      ? (hostBuildNote(herdr) ??
        (herdr.backend === "direct"
          ? t("rail.runtime.builtIn")
          : t("rail.runtime.session", { session: herdr.session })))
      : t("rail.runtime.unavailable")
    : "";
  const status = [
    connection.label,
    herdr ? t("rail.sheet.runtime", { runtime: runtimeName(herdr.backend), state: runtimeState }) : "",
    isMock ? t("topBar.connection.mock") : "",
  ].filter(Boolean);

  useEffect(() => {
    setOpen(false);
  }, [pathname]);

  const { agent, waiting } = useMode();
  const waits = waiting.size ? { count: waiting.size, label: t("agentInbox.waiting", { count: waiting.size }) } : null;
  // Threads that wait come before the other pages' counts.
  const shownBadge = waits ?? moreBadge;
  const items = appMenuItems(shell, more, { active, agent, waits, limited, theme });

  return (
    <nav className="tabbar theme-dark" aria-label={t("rail.sections")}>
      <ul className="tabbar__list">
        {tabs.map((item) => {
          const badge = attentionBadge(item.match, dashboard, triage, waitingOnMe);
          const isActive = active === item.match;
          const label = t(item.label);
          return (
            <li key={item.to}>
              <Link
                to={item.to}
                className="tabbar__item"
                data-active={isActive}
                aria-current={isActive ? "page" : undefined}
                aria-label={linkLabel(label, badge)}
              >
                <span className="tabbar__icon">
                  <Icon name={item.icon} size={20} />
                  {badge ? (
                    <span className="tabbar__badge" aria-hidden="true">
                      {badgeText(badge.count)}
                    </span>
                  ) : null}
                </span>
                <span className="tabbar__label">{label}</span>
              </Link>
            </li>
          );
        })}
        <li>
          <DropdownMenu
            aria-label={t("common.more")}
            isMenuOpen={open}
            onOpenChange={setOpen}
            presentation="bottom-sheet"
            renderTrigger={(props) => (
              <Button
                {...props}
                label={linkLabel(t("common.more"), shownBadge)}
                variant="ghost"
                className="plain-button tabbar__item"
                data-active={String(moreActive || open)}
              >
                <span className="tabbar__icon">
                  <Icon name="kebab" size={20} />
                  {shownBadge ? (
                    <span className="tabbar__badge" aria-hidden="true">
                      {badgeText(shownBadge.count)}
                    </span>
                  ) : null}
                </span>
                <span className="tabbar__label">{t("common.more")}</span>
              </Button>
            )}
            items={items}
            footer={
              <div className="tabbar__sheet-foot">
                <UsageLimits placement="above" />
                <span
                  className="tabbar__status"
                  title={connectionTitle(streamStatus, isMock)}
                >
                  <span
                    className="lamp connection__dot"
                    data-status={connectionLamp(streamStatus)}
                    data-lit="true"
                    aria-hidden="true"
                  />
                  {status.join(" · ")}
                </span>
              </div>
            }
          />
        </li>
      </ul>
    </nav>
  );
}
