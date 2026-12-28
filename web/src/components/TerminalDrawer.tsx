import { PlainButton } from "../lib/astryx";
import { useEffect, useRef, useState, type ReactNode } from "react";
import { getTerminal, errorMessage } from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useEventRefresh } from "../hooks/useEventRefresh";
import { useNow } from "../hooks/useNow";
import { canOperate, useViewer } from "../lib/viewer";
import { usePaneFit } from "../hooks/usePaneFit";
import { isTerminalEvent } from "../lib/eventRouting";
import { t } from "../i18n";
import { formatRelative, stripAnsi } from "../lib/format";
import { CopyButton } from "./CopyButton";
import { EmptyState } from "./EmptyState";
import { Icon } from "./Icon";
import { Skeleton } from "./Skeleton";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";

export function TerminalDrawer({
  taskId,
  open,
  onClose,
  pollMs,
}: {
  taskId: string;
  open: boolean;
  onClose: () => void;
  pollMs: number;
}): ReactNode {
  const now = useNow(15_000);
  const refresh = useEventRefresh((event) => isTerminalEvent(event, taskId));
  const api = useApi(
    (signal) => getTerminal(taskId, 200, signal),
    [taskId, open, refresh],
    {
      enabled: open,
      // The drawer is only open while someone watches the pane; keep it live
      // while the stream is up too, rather than tying it to every message.
      pollMs: open ? (pollMs > 0 ? pollMs : 2_000) : 0,
    },
  );
  const scrollRef = useRef<HTMLDivElement | null>(null);
  const probeRef = useRef<HTMLSpanElement | null>(null);
  // The pane follows the drawer's size once it has shown the pane exists.
  const operates = canOperate(useViewer().role);
  const paneSize = usePaneFit(taskId, operates && open && Boolean(api.data), scrollRef, probeRef);
  const closeRef = useRef<HTMLButtonElement | null>(null);
  const pinnedRef = useRef(true);
  const [pinned, setPinned] = useState(true);
  const [fetchedAt, setFetchedAt] = useState<string | null>(null);

  useEffect(() => {
    if (api.data) setFetchedAt(new Date().toISOString());
  }, [api.data]);

  useEffect(() => {
    if (!open) return;
    pinnedRef.current = true;
    setPinned(true);
    const timer = window.setTimeout(() => closeRef.current?.focus(), 0);
    return () => window.clearTimeout(timer);
  }, [open]);

  useEffect(() => {
    const element = scrollRef.current;
    if (!element || !open) return;
    if (!pinnedRef.current) return;
    element.scrollTop = element.scrollHeight;
  }, [open, api.data?.text]);

  const handleScroll = () => {
    const element = scrollRef.current;
    if (!element) return;
    const atBottom = element.scrollHeight - element.scrollTop - element.clientHeight < 48;
    pinnedRef.current = atBottom;
    setPinned(atBottom);
  };

  if (!open) return null;

  const text = stripAnsi(api.data?.text ?? "");
  const lines = text ? text.split("\n").length : 0;

  return (
    <section
      id="terminal-drawer"
      className="terminal-drawer"
      aria-label={t("terminalDrawer.label")}
      onKeyDown={(event) => {
        if (event.key === "Escape") {
          event.stopPropagation();
          onClose();
        }
      }}
    >
      <header className="terminal-drawer__head">
        <div className="terminal-drawer__title">
          <Icon name="terminal" size={14} />
          <h2 className="terminal-drawer__label">{t("terminalDrawer.title")}</h2>
          <span className="terminal-drawer__meta">{t("terminalDrawer.meta")}</span>
        </div>
        <div className="terminal-drawer__tools">
          {api.data?.source ? (
            <span className="terminal-drawer__source">{api.data.source}</span>
          ) : null}
          <IconButton
            label={t("terminalDrawer.refresh.label")}
            icon={<Icon name="retry" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("terminalDrawer.refresh.tooltip")}
            onClick={api.refresh}
          />
          <CopyButton value={text} label={t("terminalDrawer.copy.label")} />
          <IconButton
            label={t("terminalDrawer.close.label")}
            icon={<Icon name="close" size={14} />}
            variant="ghost"
            size="sm"
            tooltip={t("terminalDrawer.close.tooltip")}
            ref={closeRef}
            onClick={onClose}
          />
        </div>
      </header>

      <div
        className="terminal-drawer__body"
        ref={scrollRef}
        onScroll={handleScroll}
        tabIndex={0}
        aria-label={t("terminalDrawer.body.label")}
      >
        <span ref={probeRef} className="terminal-drawer__probe" aria-hidden="true">
          M
        </span>
        {api.loading && !api.data ? (
          <div className="terminal-drawer__loading" aria-hidden="true">
            {Array.from({ length: 10 }, (_, index) => (
              <Skeleton key={index} width={`${40 + ((index * 17) % 48)}%`} height={9} />
            ))}
          </div>
        ) : api.error && !api.data ? (
          <EmptyState
            title={t("terminalDrawer.error.title")}
            body={errorMessage(api.error)}
            action={
              <Button label={t("common.tryAgain")} size="sm" onClick={api.refresh} />
            }
          />
        ) : text ? (
          <pre className="terminal-drawer__pre">{text}</pre>
        ) : (
          <p className="terminal-drawer__empty">{t("terminalDrawer.empty")}</p>
        )}
      </div>

      <footer className="terminal-drawer__foot">
        <span>
          {lines ? t("terminalDrawer.lines", { count: lines }) : t("terminalDrawer.noOutput")}
          {fetchedAt ? ` · ${t("terminalDrawer.fetched", { when: formatRelative(fetchedAt, now) })}` : ""}
          {paneSize ? (
            <span title={t("terminalDrawer.pane.title")}>
              {` · ${t("terminalDrawer.pane", { cols: paneSize.cols, rows: paneSize.rows })}`}
            </span>
          ) : null}
          <span className="terminal-drawer__esc"> · {t("terminalDrawer.escCloses")}</span>
        </span>
        <span className="terminal-drawer__foot-right">
          {api.refreshing ? <span className="terminal-drawer__refreshing">{t("terminalDrawer.refreshing")}</span> : null}
          {!pinned ? (
            <PlainButton
              label={t("terminalDrawer.jump")}
              className="link-button"
              onClick={() => {
                const element = scrollRef.current;
                if (!element) return;
                element.scrollTop = element.scrollHeight;
                pinnedRef.current = true;
                setPinned(true);
              }}
            />
          ) : null}
        </span>
      </footer>
    </section>
  );
}
