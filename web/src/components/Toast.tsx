import { useEffect, useRef, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { ToastViewport as AstryxToastViewport, useToast } from "@astryxdesign/core/Toast";
import { toast, useToasts, type ToastItem } from "../hooks/useToasts";
import { useNavigate } from "../lib/router";
import { Icon } from "./Icon";
import { t } from "../i18n";
import { errorDetailFor } from "../lib/api";
import { ErrorDetails } from "./ErrorText";

/**
 * Toasts draw in Astryx's toast viewport, which stacks them, announces them
 * and moves itself into an open modal dialog so a toast stays live above
 * it. The panel keeps its own store (hooks/useToasts: `toast.success`,
 * `toast.error`, `toast.info`) as the one source of truth: it owns the
 * timers and the list, and this bridge mirrors that list into Astryx.
 */
export function ToastViewport(): ReactNode {
  return (
    <AstryxToastViewport position="topEnd" inset={{ top: 74, end: 20 }}>
      <ToastBridge />
    </AstryxToastViewport>
  );
}

function ToastBridge(): null {
  const items = useToasts();
  const show = useToast();
  const shown = useRef(new Map<number, () => void>());

  useEffect(() => {
    const live = new Set(items.map((item) => item.id));
    for (const item of items) {
      if (shown.current.has(item.id)) continue;
      const dismiss = show({
        body: item.message,
        type: item.tone === "error" ? "error" : "info",
        // The store's timer removes the item; the bridge then dismisses it.
        isAutoHide: false,
        uniqueID: `platform-toast-${item.id}`,
        onHide: () => {
          shown.current.delete(item.id);
          toast.dismiss(item.id);
        },
        renderContent: ({ dismiss: close }) => <ToastCard item={item} onClose={close} />,
      });
      shown.current.set(item.id, dismiss);
    }
    for (const [id, dismiss] of shown.current) {
      if (live.has(id)) continue;
      shown.current.delete(id);
      dismiss();
    }
  }, [items, show]);

  return null;
}

function focusable(element: HTMLElement | null | undefined): element is HTMLElement {
  if (!element || !element.isConnected) return false;
  if ((element as HTMLButtonElement).disabled) return false;
  return element.getClientRects().length > 0;
}

/** A toast's face: the tone's lamp, the message, an action and a close. */
function ToastCard({ item, onClose }: { item: ToastItem; onClose: () => void }): ReactNode {
  const navigate = useNavigate();
  const rootRef = useRef<HTMLDivElement | null>(null);
  const focusAction = item.focusAction;
  const returnFocus = item.returnFocus;

  // An undo window is only useful if the keyboard can get there: move focus to
  // the action, and give it back when the toast goes away.
  useEffect(() => {
    if (!focusAction) return;
    const previous = document.activeElement instanceof HTMLElement ? document.activeElement : null;
    const root = rootRef.current;
    root?.querySelector<HTMLElement>("[data-toast-action]")?.focus();
    return () => {
      const active = document.activeElement;
      const lost = !active || active === document.body || Boolean(root?.contains(active));
      if (!lost) return;
      window.requestAnimationFrame(() => {
        const now = document.activeElement;
        if (now && now !== document.body && !root?.contains(now)) return;
        if (focusable(previous)) previous.focus();
        else {
          const fallback = returnFocus?.();
          if (focusable(fallback)) fallback.focus();
        }
      });
    };
  }, [focusAction, returnFocus]);

  const action = item.action;
  return (
    <div ref={rootRef} className="toast" data-tone={item.tone}>
      <span className="toast__mark" aria-hidden="true" />
      <span className="toast__message">
        {item.message}
        {item.tone === "error" ? <ErrorDetails detail={errorDetailFor(item.message)} /> : null}
      </span>
      {action ? (
        <span data-toast-action-slot="">
          <Button
            label={action.label}
            variant="ghost"
            size="sm"
            data-toast-action=""
            onClick={() => {
              onClose();
              if (action.to !== undefined) navigate(action.to);
              else action.onClick();
            }}
          />
        </span>
      ) : null}
      <IconButton
        label={t("toast.dismiss")}
        tooltip={t("common.dismiss")}
        variant="ghost"
        size="sm"
        icon={<Icon name="close" size={13} />}
        onClick={onClose}
      />
    </div>
  );
}
