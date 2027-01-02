import { PersonAvatar } from "./PersonAvatar";
import { PlainButton } from "../lib/astryx";
import { lazy, useState, type ReactNode } from "react";
import { ModeSwitch } from "./ModeSwitch";
import { Dialog } from "./Dialog";
import { LazyContent } from "./LazyContent";
import type { StreamStatus } from "../hooks/useEventStream";
import { useTheme } from "../lib/theme";
import { t } from "../i18n";
import { Icon } from "./Icon";
import { KeyHint } from "./KeyHint";
import { NotificationBell } from "./NotificationBell";
import { PauseControl } from "./PauseControl";
import { ProjectSwitcher } from "./ProjectSwitcher";
import { Link } from "../lib/router";
import { canOperate, useViewer } from "../lib/viewer";
import { userName } from "../lib/api";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";

/** The event stream's state: a word for the bar and a sentence for its tooltip. */
export function connectionText(status: StreamStatus): { label: string; detail: string } {
  switch (status) {
    case "open":
      return { label: t("topBar.connection.open"), detail: t("topBar.connection.openDetail") };
    case "connecting":
      return { label: t("topBar.connection.connecting"), detail: t("topBar.connection.connectingDetail") };
    case "reconnecting":
      return { label: t("topBar.connection.reconnecting"), detail: t("topBar.connection.reconnectingDetail") };
    case "offline":
      return { label: t("topBar.connection.offline"), detail: t("topBar.connection.offlineDetail") };
  }
}

/** The connection's tooltip: its state, and that the data is the mock's when it is. */
export function connectionTitle(status: StreamStatus, isMock: boolean): string {
  const { detail } = connectionText(status);
  return isMock ? t("topBar.connection.mockDetail", { detail }) : detail;
}

/** The theme toggle's name, after the theme it switches to. */
export function themeSwitchLabel(next: "light" | "dark"): string {
  return t("topBar.theme.switch", { theme: next });
}

/** The connection lamp's aspect: green when live, red when down, yellow while retrying. */
export function connectionLamp(status: StreamStatus): string {
  if (status === "open") return "running";
  if (status === "offline") return "failed";
  return "needs_input";
}

export function searchShortcut(): string {
  return typeof navigator !== "undefined" && /Mac|iPhone|iPad/i.test(navigator.platform)
    ? "⌘K"
    : "Ctrl K";
}

/**
 * The top bar. Search and "New task" never shrink or clip: as the bar
 * narrows, the mock-data pill goes first, then the connection label and the
 * Pause label. At 720px and narrower the bar holds only the project, search,
 * the bell, the Pause control and "New task"; the rest moves to the bottom tab bar's
 * More sheet.
 */
export function TopBar({
  section,
  pathname,
  streamStatus,
  isMock,
  onNewTask,
  onOpenSearch,
  filesOpen,
  onToggleFiles,
  onShowHelp,
  pollMs,
}: {
  section: string;
  pathname: string;
  streamStatus: StreamStatus;
  isMock: boolean;
  onNewTask: () => void;
  onOpenSearch: () => void;
  filesOpen: boolean;
  onToggleFiles: () => void;
  /** Opens Help at the page on screen. */
  onShowHelp: () => void;
  pollMs: number;
}): ReactNode {
  const connection = connectionText(streamStatus);
  const theme = useTheme();
  const operates = canOperate(useViewer().role);
  const nextTheme = theme.resolved === "dark" ? "light" : "dark";
  const shortcut = searchShortcut();

  return (
    <header className="topbar">
      <span className="sr-only">{section}</span>

      <div className="topbar__project">
        <ProjectSwitcher pathname={pathname} variant="bar" />
      </div>

      <PlainButton
        className="topbar__search"
        data-tour="search"
        onClick={onOpenSearch}
        aria-label={t("topBar.search.label")}
        tooltip={t("topBar.search.tooltip", { shortcut })}
      >
        <Icon name="search" size={15} />
        <span className="topbar__search-label" aria-hidden="true">
          <span className="topbar__search-long">{t("topBar.search.placeholder")}</span>
          <span className="topbar__search-short">{t("topBar.search.short")}</span>
        </span>
        <KeyHint className="topbar__search-key">{shortcut}</KeyHint>
      </PlainButton>

      <div className="topbar__right">
        <span
          className="connection"
          data-status={streamStatus}
          role="status"
          title={connectionTitle(streamStatus, isMock)}
        >
          <span
            className="lamp connection__dot"
            data-status={connectionLamp(streamStatus)}
            data-lit="true"
            aria-hidden="true"
          />
          <span className="connection__label">{connection.label}</span>
          {isMock ? <span className="connection__mock">{t("topBar.connection.mock")}</span> : null}
        </span>

        <IconButton
          label={t("topBar.files.label")}
          icon={<Icon name="folder" size={17} />}
          variant="ghost"
          size="md"
          tooltip={filesOpen ? t("topBar.files.hide") : t("topBar.files.show")}
          id="files-toggle"
          onClick={onToggleFiles}
          aria-expanded={filesOpen}
          aria-controls="files-pane"
          className="topbar__icon topbar__files"
        />

        <IconButton
          label={themeSwitchLabel(nextTheme)}
          icon={<Icon name={theme.resolved === "dark" ? "sun" : "moon"} size={17} />}
          variant="ghost"
          size="md"
          tooltip={themeSwitchLabel(nextTheme)}
          onClick={theme.toggle}
          className="topbar__icon"
        />

        <IconButton
          label={t("topBar.help.label")}
          icon={<Icon name="help" size={17} />}
          variant="ghost"
          size="md"
          tooltip={t("topBar.help.tooltip")}
          onClick={onShowHelp}
          className="topbar__icon"
          data-tour="help"
        />

        <NotificationBell pollMs={pollMs} />

        <ViewerBadge />

        {operates ? <PauseControl pathname={pathname} /> : null}

        {operates ? (
          <Button
            label={t("topBar.newTask.label")}
            icon={<Icon name="plus" size={15} />}
            tooltip={t("topBar.newTask.tooltip")}
            className="topbar__new"
            data-tour="new-task"
            onClick={onNewTask}
          >
            <span className="topbar__new-label">{t("topBar.newTask.label")}</span>
            <KeyHint>N</KeyHint>
          </Button>
        ) : null}
      </div>
    </header>
  );
}

/** The current account, with a shortcut to its personal settings. */
export function ViewerBadge(): ReactNode {
  const { user, role } = useViewer();
  if (!user) return null;
  const name = userName(user);
  return (
    <Link
      to="/settings#account"
      className="viewer-badge"
      title={t("topBar.account.tooltip", { name, username: user.username })}
    >
      <PersonAvatar name={name} />
      <span className="viewer-badge__label">
        {name}
        {canOperate(role) ? null : ` · ${t("topBar.account.readOnly")}`}
      </span>
    </Link>
  );
}

const Account = lazy(() => import("./AccountSettings").then(({ YourAccountPanel }) => ({ default: YourAccountPanel })));

/**
 * The rail of a page outside the project sections. It is the project rail's
 * column, so the mode switch keeps one position across Agent and Work.
 */
export function EntryRail(): ReactNode {
  return (
    <aside className="rail" aria-label={t("app.productName")}>
      <span className="rail__brand">
        <span className="rail__mark" aria-hidden="true"><img src="/mark-dark.svg" width="36" height="36" alt="" /></span>
        <span className="rail__name">{t("app.productName")}</span>
      </span>
      <ModeSwitch />
    </aside>
  );
}

/** Shared controls that can be used without opening any project. The rail
 *  holds the mode switch; on a phone, which has no rail, this bar does. */
export function EntryBar({ onShowHelp, onOpenSearch, streamStatus, isMock, pollMs }: {
  onShowHelp: () => void;
  onOpenSearch: () => void;
  streamStatus: StreamStatus;
  isMock: boolean;
  pollMs: number;
}): ReactNode {
  const theme = useTheme();
  const next = theme.resolved === "dark" ? "light" : "dark";
  const { user, signOut } = useViewer();
  const [account, setAccount] = useState(false);
  return (
    <header className="entry-bar theme-dark">
      <ModeSwitch />
      <span className="entry-bar__status" title={connectionTitle(streamStatus, isMock)}>
        <span className="lamp" data-lit="true" data-status={connectionLamp(streamStatus)} />
        {isMock ? t("topBar.connection.mock") : connectionText(streamStatus).label}
      </span>
      <IconButton variant="ghost" label={t("globalSearch.title")} icon={<Icon name="search" />} onClick={onOpenSearch} />
      <IconButton variant="ghost" label={themeSwitchLabel(next)} icon={<Icon name={next === "light" ? "sun" : "moon"} />} onClick={theme.toggle} />
      <IconButton variant="ghost" label={t("topBar.help.label")} icon={<Icon name="help" />} onClick={onShowHelp} />
      <NotificationBell pollMs={pollMs} />
      {user || signOut ? (
        <IconButton variant="ghost" label={user ? t("account.title") : t("account.signOut")}
          icon={<Icon name="user" />} onClick={() => setAccount(true)} />
      ) : null}
      {account ? (
        <Dialog open title={t("account.title")} onClose={() => setAccount(false)}>
          {user ? (
            <LazyContent pending={t("common.loading")}><Account sectionId="account" /></LazyContent>
          ) : <Button label={t("account.signOut")} onClick={signOut} />}
        </Dialog>
      ) : null}
    </header>
  );
}
