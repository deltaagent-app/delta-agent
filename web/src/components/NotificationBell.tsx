import { useEffect, useMemo, useState, type MouseEvent, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { Popover } from "@astryxdesign/core/Popover";
import {
  getNotifications,
  markNotificationsRead,
  type Notification,
  type NotificationKind,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { t, type MessageKey } from "../i18n";
import { bakeOffHref } from "../lib/bakeOffs";
import { isNotificationEvent } from "../lib/eventRouting";
import { formatDateTime, formatNumber, truncate } from "../lib/format";
import { useProject } from "../lib/project";
import { Link, useLocation } from "../lib/router";
import { Ago } from "./Ago";
import { ErrorText } from "./ErrorText";
import { Icon } from "./Icon";
import { WaitingCount } from "./ModeSwitch";
import { SkeletonRows } from "./Skeleton";

/*
 * The bell of the top bar and its notification tray: what waits for the
 * person now, in every project. The server decides what is in it and what was
 * read (GET /api/notifications), so the tray only draws it. An entry leaves
 * the tray by itself once its task no longer waits.
 */

/** The tray is on every page, so a busy run may refresh it only this often. */
const REFRESH_WAIT_MS = 1_000;
const REFRESH_MAX_WAIT_MS = 4_000;

const GROUPS: { kind: NotificationKind; title: MessageKey; lamp: string }[] = [
  { kind: "needs_input", title: "notificationBell.group.needsInput", lamp: "needs_input" },
  { kind: "failed", title: "notificationBell.group.failed", lamp: "failed" },
  { kind: "bake_off_ready", title: "notificationBell.group.bakeOffs", lamp: "review" },
  { kind: "review", title: "notificationBell.group.review", lamp: "review" },
];

/** The page of an entry, without the part of it the entry points at. */
function notificationPath(item: Notification): string {
  return item.bake_off_id ? bakeOffHref(item.bake_off_id) : `/tasks/${encodeURIComponent(item.task_id ?? "")}`;
}

function notificationHref(item: Notification): string {
  return item.kind === "needs_input" ? `${notificationPath(item)}#approval` : notificationPath(item);
}

/** Whether someone can see this page now: a tab in the background is not read. */
function usePageVisible(): boolean {
  const [visible, setVisible] = useState(() => document.visibilityState === "visible");
  useEffect(() => {
    const update = () => setVisible(document.visibilityState === "visible");
    document.addEventListener("visibilitychange", update);
    return () => document.removeEventListener("visibilitychange", update);
  }, []);
  return visible;
}

function Row({ item, onOpen }: {
  item: Notification;
  onOpen: (item: Notification, event: MouseEvent) => void;
}): ReactNode {
  const text = truncate((item.text ?? "").replace(/\s+/g, " ").trim(), 160);
  return (
    <li>
      <Link
        to={notificationHref(item)}
        className="notification"
        data-unread={item.read ? undefined : "true"}
        onClick={(event) => onOpen(item, event)}
      >
        <span className="notification__title">
          {item.read ? null : <span className="sr-only">{t("notificationBell.unread")} </span>}
          {item.title}
        </span>
        {text ? <span className="notification__text">{text}</span> : null}
        <span className="notification__meta">
          <span className="notification__project">{item.project_name ?? t("notificationBell.noProject")}</span>
          <span title={formatDateTime(item.at)}><Ago iso={item.at} /></span>
        </span>
      </Link>
    </li>
  );
}

export function NotificationBell({ pollMs }: { pollMs: number }): ReactNode {
  const { activeProjects, select } = useProject();
  const { pathname } = useLocation();
  const visible = usePageVisible();
  const [open, setOpen] = useState(false);
  const [failed, setFailed] = useState<unknown>(null);
  const refresh = useEventRefresh(isNotificationEvent, REFRESH_WAIT_MS, REFRESH_MAX_WAIT_MS);
  const { data, error, loading, setData } = useApi((signal) => getNotifications(signal), [refresh], { pollMs });
  const items = useMemo(() => data?.items ?? [], [data]);
  const unread = data?.unread ?? 0;

  const markRead = async (entries: Notification[]) => {
    const news = entries.filter((item) => !item.read);
    if (!news.length) return;
    try {
      setData(await markNotificationsRead(news.map(({ id, at }) => ({ id, at }))));
      setFailed(null);
    } catch (markError) {
      setFailed(markError);
    }
  };

  // Whoever has the page of an entry on screen has read it, however they got there.
  const shown = visible ? items.find((item) => !item.read && notificationPath(item) === pathname) : undefined;
  const shownKey = shown ? `${shown.id} ${shown.at}` : "";
  useEffect(() => {
    if (shown) void markRead([shown]);
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per news of the entry, not per read of the list
  }, [shownKey]);

  const openItem = (item: Notification, event: MouseEvent) => {
    void markRead([item]);
    // A new tab opens beside this page, which stays as it is.
    if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
    if (item.project_id && activeProjects.some(({ id }) => id === item.project_id)) select(item.project_id);
    setOpen(false);
  };

  const label = unread ? t("notificationBell.label.unread", { count: unread }) : t("notificationBell.label");

  return (
    <div className="topbar__bell">
      <Popover
        isOpen={open}
        onOpenChange={setOpen}
        label={t("notificationBell.label")}
        placement="below"
        alignment="end"
        width={400}
        padding={0}
        content={
          <div className="notification-tray">
            <div className="notification-tray__head">
              <h2 className="notification-tray__title">{t("notificationBell.label")}</h2>
              {/* It stays once all is read: a button that goes takes the keyboard's place with it. */}
              {items.length ? (
                <Button
                  size="sm"
                  variant="ghost"
                  label={t("notificationBell.markAll")}
                  isDisabled={!unread}
                  onClick={() => void markRead(items)}
                />
              ) : null}
            </div>
            {failed ? <ErrorText error={failed} /> : null}
            {error && !data ? <ErrorText error={error} /> : null}
            {!data && loading ? <SkeletonRows /> : null}
            {data && !items.length ? (
              <p className="notification-tray__empty">{t("notificationBell.empty")}</p>
            ) : null}
            {GROUPS.map(({ kind, title, lamp }) => {
              const group = items.filter((item) => item.kind === kind);
              if (!group.length) return null;
              return (
                <section key={kind} aria-labelledby={`notifications-${kind}`}>
                  <h3 className="notification-tray__group" id={`notifications-${kind}`}>
                    <span className="lamp" data-status={lamp} data-lit="true" aria-hidden="true" />
                    {t(title)}
                    <span className="notification-tray__count">{formatNumber(group.length)}</span>
                  </h3>
                  <ul className="notification-tray__list">
                    {group.map((item) => <Row key={item.id} item={item} onOpen={openItem} />)}
                  </ul>
                </section>
              );
            })}
          </div>
        }
      >
        <IconButton
          label={label}
          icon={<Icon name="bell" size={17} />}
          variant="ghost"
          size="md"
          tooltip={label}
          className="topbar__icon"
        />
      </Popover>
      {unread ? <WaitingCount count={unread} label="" /> : null}
    </div>
  );
}
