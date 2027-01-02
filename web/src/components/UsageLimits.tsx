import { useViewer, canOperate } from "../lib/viewer";
import { PlainButton } from "../lib/astryx";
import {
  useEffect,
  useRef,
  useState,
  type ReactNode,
} from "react";
import { createPortal } from "react-dom";
import {
  errorMessage,
  getLimits,
  redeemUsageReset,
  type LimitWindow,
  type ProviderLimits,
  type UsageReset,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { useNow } from "../hooks/useNow";
import { toast } from "../hooks/useToasts";
import {
  formatCountdown,
  formatDateTime,
  formatList,
  formatPercent,
  formatRelative,
} from "../lib/format";
import { t } from "../i18n";
import { STALE_READING_MS } from "../lib/modelPreferences";
import { useServerEvents } from "../lib/serverEvents";
import { Icon } from "../components/Icon";
import { SkeletonRows } from "../components/Skeleton";
import { ConfirmDialog } from "./ConfirmDialog";
import { Button } from "@astryxdesign/core/Button";
import { IconButton } from "@astryxdesign/core/IconButton";
import { ErrorText } from "./ErrorText";

type Severity = "normal" | "warning" | "critical";

/** One provider's reading, reduced to its tightest window. */
export interface Chip {
  /** Unique across Claude accounts: "<kind>:<account or default>". */
  key: string;
  kind: string;
  name: string;
  provider?: ProviderLimits;
  window: LimitWindow | null;
  severity: Severity;
}

interface ResetSelection {
  provider: ProviderLimits;
  credit: UsageReset;
  requestId: string;
}

function resetRequestId(): string {
  // The overview also works over HTTP on a trusted LAN, where randomUUID
  // requires a secure context but getRandomValues remains available.
  if (typeof crypto.randomUUID === "function") return crypto.randomUUID();
  const bytes = crypto.getRandomValues(new Uint8Array(16));
  bytes[6] = (bytes[6] & 0x0f) | 0x40;
  bytes[8] = (bytes[8] & 0x3f) | 0x80;
  const hex = Array.from(bytes, (byte) => byte.toString(16).padStart(2, "0")).join("");
  return [hex.slice(0, 8), hex.slice(8, 12), hex.slice(12, 16), hex.slice(16, 20), hex.slice(20)].join("-");
}

/** A provider row's stable key; Claude accounts share the claude kind. */
function providerKey(provider: ProviderLimits): string {
  return `${provider.kind}:${provider.account ?? "default"}`;
}

/** The lamp aspects only have three levels of urgency here. */
function lampStatus(severity: Severity): string {
  if (severity === "critical") return "failed";
  if (severity === "warning") return "needs_input";
  return "stopped";
}

/**
 * A window is critical only when it is actually exhausted. The providers
 * disagree about "critical" labels near the cap, so percent and the explicit
 * limited flag are the stable signal.
 */
function windowSeverity(window: LimitWindow): Severity {
  if (window.limited || window.percent >= 100) return "critical";
  if (window.percent >= 80) return "warning";
  return "normal";
}

/** The tightest window is the one worth putting in the header. */
export function tightestWindow(provider?: ProviderLimits): LimitWindow | null {
  if (!provider || provider.status !== "ok") return null;
  let tightest: LimitWindow | null = null;
  for (const window of provider.windows ?? []) {
    if (!tightest) {
      tightest = window;
      continue;
    }
    if (window.limited && !tightest.limited) {
      tightest = window;
      continue;
    }
    if (tightest.limited && !window.limited) continue;
    if (window.percent > tightest.percent) tightest = window;
  }
  return tightest;
}

/** Compact window name: 5h, 7d, 30d, or the provider's own label. */
function shortWindow(window: LimitWindow): string {
  if (window.key === "session" || window.key === "5h" || window.key.endsWith("-5h")) {
    return t("usageLimits.window.session");
  }
  if (
    window.key === "weekly" ||
    window.key.startsWith("weekly-") ||
    window.key.endsWith("-weekly")
  ) {
    return t("usageLimits.window.weekly");
  }
  if (window.key === "monthly" || window.key.endsWith("-monthly")) {
    return t("usageLimits.window.monthly");
  }
  return window.label.toLowerCase();
}

function resetText(window: LimitWindow, now: number): string {
  if (!window.resets_at) return "";
  const at = Date.parse(window.resets_at);
  if (Number.isNaN(at) || at <= now) return t("usageLimits.resetting");
  return t("usageLimits.resets", { countdown: formatCountdown(window.resets_at, now) });
}

/** A provider's chip: its tightest window and how urgent that is. */
export function usageChip(provider: ProviderLimits): Chip {
  const window = tightestWindow(provider);
  return {
    key: providerKey(provider),
    kind: provider.kind,
    name: provider.label,
    provider,
    window,
    severity: window ? windowSeverity(window) : "normal",
  };
}

/** Native tooltip content: every window, not just the header's tightest. */
function providerTitle(chip: Chip, now: number): string {
  const provider = chip.provider;
  if (!provider) return t("usageLimits.title.notLoaded", { name: chip.name });
  if (provider.status !== "ok") {
    return t("usageLimits.title.unavailable", {
      name: chip.name,
      reason: provider.reason || t("usageLimits.title.unavailableFallback"),
    });
  }
  const heading = provider.plan
    ? t("usageLimits.nameWithPlan", { name: chip.name, plan: provider.plan })
    : chip.name;
  if (!provider.windows.length) return t("usageLimits.title.noLimits", { heading });
  const rows = provider.windows.map((window) => {
    const reset = resetText(window, now);
    return reset
      ? t("usageLimits.title.rowReset", {
          label: window.label,
          percent: formatPercent(Math.round(window.percent)),
          reset,
        })
      : t("usageLimits.title.row", {
          label: window.label,
          percent: formatPercent(Math.round(window.percent)),
        });
  });
  return `${heading}\n${rows.join("\n")}`;
}

/** The provider with the most urgent reading, for the narrow header. */
function worstChip(chips: Chip[]): Chip | null {
  const available = chips.filter((chip) => chip.window !== null);
  if (!available.length) return null;
  return available.reduce((best, chip) => {
    if (chip.severity === "critical" && best.severity !== "critical") return chip;
    if (best.severity === "critical" && chip.severity !== "critical") return best;
    return (chip.window?.percent ?? 0) > (best.window?.percent ?? 0) ? chip : best;
  });
}

function ProviderRow({
  provider,
  now,
  onReset,
}: {
  provider: ProviderLimits;
  now: number;
  onReset: (provider: ProviderLimits, credit: UsageReset) => void;
}): ReactNode {
  const viewer = useViewer();
  // A usage reset applies to every project; the server refuses it to a
  // person limited to some.
  const operates = canOperate(viewer.role) && !viewer.limited;
  let severity: Severity = "normal";
  for (const window of provider.windows ?? []) {
    const next = windowSeverity(window);
    if (next === "critical") {
      severity = "critical";
      break;
    }
    if (next === "warning") severity = "warning";
  }
  const windows = provider.windows ?? [];
  const updatedAge = provider.updated_at
    ? now - Date.parse(provider.updated_at)
    : 0;
  // A Claude reading is as old as the account's last run, so an older one
  // says when it was made.
  const freshness =
    provider.updated_at && updatedAge >= STALE_READING_MS
      ? formatRelative(provider.updated_at, now)
      : "";

  return (
    <div className="limit" data-severity={severity}>
      <div className="limit__head">
        <span
          className="lamp limit__lamp"
          data-status={lampStatus(severity)}
          data-lit={severity !== "normal"}
          data-hollow={severity === "normal"}
          aria-hidden="true"
        />
        <span className="limit__name">{provider.label}</span>
        {provider.plan ? <span className="limit__plan">{provider.plan}</span> : null}
        {freshness ? (
          <span
            className="limit__when"
            title={t("usageLimits.row.readAt", {
              provider: provider.label,
              time: formatDateTime(provider.updated_at),
            })}
          >
            {freshness}
          </span>
        ) : null}
      </div>

      {provider.status === "unavailable" ? (
        <p className="limit__reason">
          {provider.reason || t("usageLimits.row.unavailable")}
        </p>
      ) : windows.length ? (
        <div className="limit__windows">
          {windows.map((window) => {
            const used = Math.max(0, Math.min(100, window.percent));
            const windowTone = windowSeverity(window);
            const reset = resetText(window, now);
            return (
              <div className="limit-window" key={window.key}>
                <div className="limit-window__top">
                  <span className="limit-window__label">{window.label}</span>
                  <span className="limit-window__value tabular">
                    {formatPercent(Math.round(window.percent))}
                  </span>
                  {reset ? (
                    <span
                      className="limit-window__reset"
                      title={formatDateTime(window.resets_at)}
                    >
                      {reset}
                    </span>
                  ) : null}
                </div>
                <div
                  className="limit-window__track"
                  data-severity={windowTone}
                  role="progressbar"
                  aria-label={t("usageLimits.row.usageAria", { provider: provider.label, window: window.label })}
                  aria-valuemin={0}
                  aria-valuemax={100}
                  aria-valuenow={Math.round(used)}
                >
                  <span
                    className="limit-window__fill"
                    style={{ width: `${used}%` }}
                  />
                </div>
              </div>
            );
          })}
        </div>
      ) : (
        <p className="limit__reason">{t("usageLimits.row.noLimits")}</p>
      )}
      {provider.status !== "unavailable" && provider.reason ? (
        <p className="limit__reason">{provider.reason}</p>
      ) : null}
      {provider.kind === "claude" && severity === "critical" ? (
        <p className="limit__reason">{t("usageLimits.claudeResets")}</p>
      ) : null}
      {provider.resets ? (
        <div className="limit-resets">
          <p className="limit-resets__summary">
            {t("usageLimits.resets.available", { count: provider.resets.available })}
          </p>
          {provider.resets.credits.map((credit) => {
            const expired = Boolean(credit.expires_at && Date.parse(credit.expires_at) <= now);
            return (
              <div className="limit-resets__row" key={credit.id}>
                <div className="limit-resets__details">
                  <span>{credit.label}</span>
                  <span className="limit-resets__meta">
                    {[
                      credit.remaining > 1
                        ? t("usageLimits.credit.left", { count: credit.remaining })
                        : "",
                      credit.expires_at
                        ? t("usageLimits.credit.expires", { time: formatDateTime(credit.expires_at) })
                        : "",
                      expired
                        ? t("usageLimits.credit.expired")
                        : credit.redeemable
                          ? ""
                          : t("usageLimits.credit.unavailable"),
                    ].filter(Boolean).join(" · ")}
                  </span>
                </div>
                {credit.redeemable && !expired && operates ? (
                  <Button
                    label={t("usageLimits.credit.useFor", {
                      credit: credit.label,
                      provider: provider.label,
                    })}
                    size="sm"
                    onClick={() => onReset(provider, credit)}
                  >
                    {t("usageLimits.credit.use")}
                  </Button>
                ) : null}
              </div>
            );
          })}
          {provider.kind === "codex" &&
          provider.resets.available > 0 &&
          provider.resets.credits.length === 0 ? (
            <a href="https://chatgpt.com/codex/settings/usage" target="_blank" rel="noreferrer">
              {t("usageLimits.codexSettings")}
            </a>
          ) : null}
        </div>
      ) : null}
    </div>
  );
}

/**
 * One provider's tightest window: a lamp for how close it is, the name, the
 * window and its percent, and with `withReset` when it resets. The tooltip
 * lists every window. The top bar, each runner's row (Settings › Remote
 * runners) and the order of subscriptions show these.
 */
export function UsageChip({
  chip,
  now,
  withReset = false,
  withName = true,
}: {
  chip: Chip;
  now: number;
  withReset?: boolean;
  /** False where the row beside it names the account. */
  withName?: boolean;
}): ReactNode {
  const reset = withReset && chip.window ? resetText(chip.window, now) : "";
  return (
    <span className="usage-chip" data-severity={chip.severity} title={providerTitle(chip, now)}>
      <span
        className="lamp usage-chip__lamp"
        data-status={lampStatus(chip.severity)}
        data-lit={chip.severity !== "normal"}
        data-hollow={chip.severity === "normal"}
        aria-hidden="true"
      />
      {withName ? <span className="usage-chip__name">{chip.name}</span> : null}
      {chip.window ? (
        <>
          <span className="usage-chip__window">{shortWindow(chip.window)}</span>
          <span className="usage-chip__percent tabular">
            {formatPercent(Math.round(chip.window.percent))}
          </span>
          {reset ? <span className="usage-chip__window">{reset}</span> : null}
        </>
      ) : (
        <span className="usage-chip__percent usage-chip__percent--empty">—</span>
      )}
    </span>
  );
}

/**
 * The agent usage limits bar. It lists the agent platforms configured in
 * Settings, nothing else, and disappears when none of them reports limits.
 * In the floating bar below the top bar every account shows its tightest
 * window; inside the phone More sheet only the account closest to its limit
 * shows, with a "+N" for the rest. Clicking opens the full per-provider
 * windows and reset times.
 */
export function UsageLimits({
  placement = "below",
}: {
  /** "above" opens the popover upwards, for a trigger near the bottom edge. */
  placement?: "below" | "above";
} = {}): ReactNode {
  const now = useNow(30_000);
  const api = useApi((signal) => getLimits(signal), [], { pollMs: 60_000 });
  // Adding or removing an agent platform changes which rows exist.
  const { refresh: refreshLimits } = api;
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "agent_login.updated") refreshLimits();
  });
  const [open, setOpen] = useState(false);
  const [anchor, setAnchor] = useState<
    { top?: number; bottom?: number; right: number } | null
  >(null);
  const [manualBusy, setManualBusy] = useState(false);
  const [reset, setReset] = useState<ResetSelection | null>(null);
  const [resetBusy, setResetBusy] = useState(false);
  const [resetError, setResetError] = useState<string | null>(null);

  const rootRef = useRef<HTMLDivElement | null>(null);
  const buttonRef = useRef<HTMLButtonElement | null>(null);
  const popRef = useRef<HTMLDivElement | null>(null);

  // The rows are the server's: only configured platforms, every Claude
  // account among them. Before the first snapshot there are none, and the
  // trigger reads "Limits" until it arrives.
  const providers = api.data?.providers ?? [];
  const chips: Chip[] = providers.map(usageChip);
  const compact = worstChip(chips);
  const others = compact ? chips.length - 1 : chips.length;

  const place = () => {
    const rect = buttonRef.current?.getBoundingClientRect();
    if (!rect) return;
    const width = Math.min(380, window.innerWidth - 24);
    const right = Math.max(
      12,
      Math.min(window.innerWidth - rect.right, window.innerWidth - width - 12),
    );
    if (placement === "above") {
      setAnchor({ bottom: window.innerHeight - rect.top + 9, right });
      return;
    }
    setAnchor({ top: Math.max(rect.bottom + 9, 68), right });
  };

  useEffect(() => {
    if (!open || reset) return;
    const onPointer = (event: MouseEvent) => {
      const target = event.target as Node;
      if (rootRef.current?.contains(target)) return;
      if (popRef.current?.contains(target)) return;
      setOpen(false);
    };
    const onKey = (event: KeyboardEvent) => {
      if (event.key !== "Escape") return;
      setOpen(false);
      buttonRef.current?.focus();
    };
    const onViewport = () => setOpen(false);
    document.addEventListener("mousedown", onPointer);
    document.addEventListener("keydown", onKey);
    window.addEventListener("resize", onViewport);
    window.addEventListener("scroll", onViewport);
    return () => {
      document.removeEventListener("mousedown", onPointer);
      document.removeEventListener("keydown", onKey);
      window.removeEventListener("resize", onViewport);
      window.removeEventListener("scroll", onViewport);
    };
  }, [open, reset]);

  useEffect(() => {
    if (!open) return;
    const frame = window.requestAnimationFrame(() => popRef.current?.focus());
    return () => window.cancelAnimationFrame(frame);
  }, [open]);

  const close = () => {
    setOpen(false);
    buttonRef.current?.focus();
  };

  const refreshNow = () => {
    if (manualBusy) return;
    setManualBusy(true);
    void getLimits(undefined, true)
      .then((next) => api.setData(next))
      .catch((error) => toast.error(errorMessage(error)))
      .finally(() => setManualBusy(false));
  };

  const selectReset = (provider: ProviderLimits, credit: UsageReset) => {
    setResetError(null);
    setReset({ provider, credit, requestId: resetRequestId() });
  };

  const confirmReset = async () => {
    if (!reset || resetBusy) return;
    const { provider, credit, requestId } = reset;
    setResetBusy(true);
    setResetError(null);
    try {
      const updated = await redeemUsageReset({
        kind: provider.kind,
        account: provider.account,
        reset_id: credit.id,
        remaining: credit.remaining,
        request_id: requestId,
      });
      api.setData((current) => current && {
        ...current,
        providers: current.providers.map((row) =>
          providerKey(row) === providerKey(updated) ? updated : row,
        ),
      });
      setReset(null);
      toast.success(t("usageLimits.toast.resetUsed", { provider: provider.label }));
      window.requestAnimationFrame(() => popRef.current?.focus());
    } catch (error) {
      setResetError(errorMessage(error));
    } finally {
      api.refresh();
      setResetBusy(false);
    }
  };

  if (api.data?.offline) {
    return (
      <span className="usage-chip" data-severity="normal" title={t("usageLimits.offlineHint")}>
        <span className="lamp usage-chip__lamp" data-hollow />
        {t("liveSettings.network.offline")}
      </span>
    );
  }
  // No configured platform reports limits: there is nothing to show.
  if (api.data && providers.length === 0) return null;

  const summary = chips.length
    ? formatList(
        chips.map((chip) => {
          if (!chip.provider) return t("usageLimits.summary.notLoaded", { name: chip.name });
          if (chip.provider.status !== "ok") return t("usageLimits.summary.unavailable", { name: chip.name });
          if (!chip.window) return t("usageLimits.summary.noLimits", { name: chip.name });
          return t("usageLimits.summary.window", {
            name: chip.name,
            window: chip.window.label,
            percent: formatPercent(Math.round(chip.window.percent)),
          });
        }),
        { type: "unit" },
      )
    : t("usageLimits.summary.none");

  return (
    <div className="usage-bar" data-placement={placement} ref={rootRef}>
      <PlainButton
        ref={buttonRef}
        className="usage-bar__trigger"
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-label={t("usageLimits.trigger.aria", { summary })}
        tooltip={t("usageLimits.trigger.tooltip")}
        onClick={() => {
          if (open) {
            setOpen(false);
            return;
          }
          place();
          setOpen(true);
        }}
      >
        <span className="usage-bar__full" aria-hidden="true">
          {chips.length ? null : (
            <span className="usage-chip" data-severity="normal">
              <span className="lamp usage-chip__lamp" data-hollow />
              <span className="usage-chip__name">{t("usageLimits.chip.limits")}</span>
              <span className="usage-chip__percent usage-chip__percent--empty">—</span>
            </span>
          )}
          {chips.map((chip) => (
            <UsageChip key={chip.key} chip={chip} now={now} />
          ))}
        </span>

        <span
          className="usage-bar__compact"
          aria-hidden="true"
          title={compact ? providerTitle(compact, now) : t("usageLimits.compact.unavailable")}
        >
          <span
            className="lamp usage-chip__lamp"
            data-status={lampStatus(compact?.severity ?? "normal")}
            data-lit={Boolean(compact && compact.severity !== "normal")}
            data-hollow={!compact || compact.severity === "normal"}
          />
          {compact && compact.window ? (
            <>
              <span className="usage-chip__name">{compact.name}</span>
              <span className="usage-chip__window">
                {shortWindow(compact.window)}
              </span>
              <span className="usage-chip__percent tabular">
                {formatPercent(Math.round(compact.window.percent))}
              </span>
            </>
          ) : (
            <>
              <span className="usage-chip__name">{t("usageLimits.chip.limits")}</span>
              <span className="usage-chip__percent usage-chip__percent--empty">
                —
              </span>
            </>
          )}
          {compact && others > 0 ? (
            <span className="usage-chip__more tabular">{t("usageLimits.chip.more", { count: others })}</span>
          ) : null}
        </span>
      </PlainButton>

      {open && anchor
        ? createPortal(
            <div
              ref={popRef}
              className="usage-pop"
              role="dialog"
              aria-label={t("usageLimits.pop.title")}
              tabIndex={-1}
              onKeyDown={(event) => {
                if (event.key !== "Escape") return;
                event.preventDefault();
                event.stopPropagation();
                close();
              }}
              style={{
                top: anchor.top,
                bottom: anchor.bottom,
                right: anchor.right,
                maxHeight: `calc(100dvh - ${(anchor.top ?? anchor.bottom ?? 0) + 12}px)`,
              }}
            >
              <header className="usage-pop__head">
                <div className="usage-pop__heading">
                  <p className="usage-pop__title">{t("usageLimits.pop.title")}</p>
                  <p className="usage-pop__meta">
                    {api.data
                      ? t("usageLimits.pop.updated", { when: formatRelative(api.data.generated_at, now) })
                      : api.loading
                        ? t("usageLimits.pop.reading")
                        : t("usageLimits.pop.unavailable")}
                  </p>
                </div>
                <div className="usage-pop__actions">
                  <PlainButton
                    className="link-button"
                    onClick={refreshNow}
                    isDisabled={manualBusy}
                  >
                    {manualBusy ? t("usageLimits.pop.refreshing") : t("common.refresh")}
                  </PlainButton>
                  <IconButton
                    label={t("usageLimits.pop.close")}
                    icon={<Icon name="close" size={14} />}
                    variant="ghost"
                    size="sm"
                    tooltip={t("usageLimits.pop.closeTooltip")}
                    onClick={close}
                  />
                </div>
              </header>

              <div className="usage-pop__body">
                {!api.data && api.loading ? (
                  <SkeletonRows rows={3} height={46} />
                ) : null}

                {!api.data && !api.loading && api.error ? (
                  <p className="usage-pop__error">
                    <Icon name="warning" size={13} />
                    <ErrorText error={api.error} />
                  </p>
                ) : null}

                {api.data
                  ? providers.map((provider) => (
                      <ProviderRow
                        key={providerKey(provider)}
                        provider={provider}
                        now={now}
                        onReset={selectReset}
                      />
                    ))
                  : null}

                {api.data && !providers.length ? (
                  <p className="limit__reason">{t("usageLimits.pop.none")}</p>
                ) : null}
              </div>

              <footer className="usage-pop__foot">
                {t("usageLimits.pop.sources")}
              </footer>
            </div>,
            rootRef.current?.closest("dialog") ?? document.body,
          )
        : null}
      <ConfirmDialog
        open={reset !== null}
        title={
          reset
            ? t("usageLimits.confirm.titleFor", { provider: reset.provider.label })
            : t("usageLimits.confirm.title")
        }
        description={t("usageLimits.confirm.description")}
        confirmLabel={t("usageLimits.credit.use")}
        busyLabel={t("usageLimits.confirm.busy")}
        busy={resetBusy}
        error={resetError}
        onConfirm={() => void confirmReset()}
        onClose={() => { if (!resetBusy) setReset(null); }}
      >
        {reset ? (
          <div className="limit-resets__details">
            <strong>{reset.credit.label}</strong>
            {reset.credit.description ? <span>{reset.credit.description}</span> : null}
            {reset.credit.expires_at ? (
              <span>{t("usageLimits.credit.expires", { time: formatDateTime(reset.credit.expires_at) })}</span>
            ) : null}
          </div>
        ) : null}
      </ConfirmDialog>
    </div>
  );
}
