import { useViewer, isAdmin, canOperate } from "../lib/viewer";
import { Fragment, useEffect, useRef, useState, type ReactNode } from "react";
import {
  errorMessage,
  listWebhookDeliveries,
  redeliverWebhook,
  testWebhook,
  WEBHOOK_FORMATS,
  webhookSettingKey,
  type PushDevice,
  type Settings,
  type WebhookDelivery,
  type WebhookDeliveryState,
  type WebhookDestination,
  type WebhookFormat,
  type WebhookPatch,
  type WebhookSettingView,
  type WebhookTestResult,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { formatCountdown, formatDateTime, formatList, formatRelative } from "../lib/format";
import { t, tRich } from "../i18n";
import { Link } from "../lib/router";
import { ConfirmDialog } from "./ConfirmDialog";
import { Icon } from "./Icon";
import { SettingSourceTag, useSettingsWriter } from "./LiveSettings";
import { SkeletonRows } from "./Skeleton";
import {
  eventLabel,
  RoutingFields,
  RoutingSummary,
  routingDraft,
  routingErrors,
  routingPatch,
  type RoutingDraft,
} from "./NotificationRouting";
import { Button } from "@astryxdesign/core/Button";
import { Selector } from "@astryxdesign/core/Selector";
import { TextInput } from "../lib/astryx";
import {
  Table,
  TableBody,
  TableCell,
  TableHeader,
  TableHeaderCell,
  TableRow,
} from "@astryxdesign/core/Table";
import { ErrorText } from "./ErrorText";

const DESTINATION_NAME = /^[a-z0-9][a-z0-9_-]{0,39}$/;

/** How each payload format is named, what its URL looks like, and where to get one. */
function formatInfoOf(format: WebhookFormat): { label: string; placeholder: string; help: string } {
  switch (format) {
    case "slack":
      return {
        label: "Slack",
        placeholder: "https://hooks.slack.com/services/…",
        help: t("webhookDelivery.format.slack.help"),
      };
    case "generic":
      return {
        label: t("webhookDelivery.format.generic.label"),
        placeholder: "https://hooks.example.com/…",
        help: t("webhookDelivery.format.generic.help"),
      };
    case "discord":
      return {
        label: "Discord",
        placeholder: "https://discord.com/api/webhooks/…",
        help: t("webhookDelivery.format.discord.help"),
      };
    case "teams":
      return {
        label: "Microsoft Teams",
        placeholder: "https://…logic.azure.com/workflows/…",
        help: t("webhookDelivery.format.teams.help"),
      };
    case "ntfy":
      return {
        label: "ntfy",
        placeholder: "https://ntfy.sh/your-topic",
        help: t("webhookDelivery.format.ntfy.help"),
      };
    case "email":
      return {
        label: t("webhookDelivery.format.email.label"),
        placeholder: "smtp://user:pass@smtp.example.com:587?from=platform@example.com&to=me@example.com",
        help: t("webhookDelivery.format.email.help"),
      };
  }
}

function formatLabel(format: string): string {
  if (format === "webpush") return t("webhookDelivery.format.webpush");
  return (WEBHOOK_FORMATS as readonly string[]).includes(format)
    ? formatInfoOf(format as WebhookFormat).label
    : format;
}

function asFormat(value: string | undefined): WebhookFormat {
  return (WEBHOOK_FORMATS as readonly string[]).includes(value ?? "") ? (value as WebhookFormat) : "slack";
}

/** What is wrong with url for format, or null. */
function destinationUrlError(url: string, format: WebhookFormat): string | null {
  let parsed: URL;
  try {
    parsed = new URL(url);
  } catch {
    return t("webhookDelivery.error.url.invalid");
  }
  if (format === "email") {
    if (parsed.protocol !== "smtp:" && parsed.protocol !== "smtps:") {
      return t("webhookDelivery.error.url.smtpScheme");
    }
    if (!parsed.hostname) return t("webhookDelivery.error.url.mailHost");
    if (!parsed.searchParams.get("from")) return t("webhookDelivery.error.url.from");
    if (!parsed.searchParams.get("to")) return t("webhookDelivery.error.url.to");
    return null;
  }
  if (parsed.protocol !== "http:" && parsed.protocol !== "https:") return t("webhookDelivery.error.url.httpScheme");
  if (!parsed.host) return t("webhookDelivery.error.url.host");
  return null;
}

/** How often the log refreshes while a delivery is still pending. */
const PENDING_POLL_MS = 5_000;

function stateFilters(): { value: "" | WebhookDeliveryState; label: string }[] {
  return [
    { value: "", label: t("webhookDelivery.filter.allStates") },
    { value: "pending", label: t("webhookDelivery.state.pending") },
    { value: "delivered", label: t("webhookDelivery.state.delivered") },
    { value: "failed", label: t("webhookDelivery.state.failed") },
  ];
}

/**
 * The lamp for a delivery, in the task-state aspects the check results use:
 * pending hollow grey (queued, waiting to be sent), delivered hollow green
 * (finished and clear, like done), failed lit red.
 */
function DeliveryLamp({ state }: { state: WebhookDeliveryState }): ReactNode {
  const aspect =
    state === "pending"
      ? { status: "queued", hollow: true }
      : state === "delivered"
        ? { status: "done", hollow: true }
        : { status: "failed", lit: true };
  return (
    <span
      className="lamp webhook-lamp"
      data-status={aspect.status}
      data-lit={aspect.lit ? "true" : undefined}
      data-hollow={aspect.hollow ? "true" : undefined}
      aria-hidden="true"
    />
  );
}

function stateLabel(state: WebhookDeliveryState): string {
  switch (state) {
    case "pending":
      return t("webhookDelivery.state.pending");
    case "delivered":
      return t("webhookDelivery.state.delivered");
    default:
      return t("webhookDelivery.state.failed");
  }
}

/** "retry in 4m" while waiting, "retrying" once due or in flight. */
function retryLabel(next: string | undefined, now: number): string {
  // Due: no time, an unreadable one, or one that has passed (as formatCountdown reads it).
  const at = next ? Date.parse(next) : Number.NaN;
  if (Number.isNaN(at) || at <= now) return t("webhookDelivery.retry.due");
  return t("webhookDelivery.retry.in", { countdown: formatCountdown(next, now) });
}

/**
 * Configured destinations with a test button each. Endpoints arrive as scheme
 * and host only; the secret path never reaches the browser.
 */
export function WebhookDestinationList({
  destinations,
  views,
  onSettings,
}: {
  destinations: WebhookDestination[];
  /** GET /api/settings webhook_settings: with onSettings, rows become editable. */
  views?: WebhookSettingView[];
  onSettings?: (settings: Settings) => void;
}): ReactNode {
  const admin = isAdmin(useViewer().role);
  const [busy, setBusy] = useState<string | null>(null);
  const [results, setResults] = useState<Record<string, WebhookTestResult | string>>({});
  const [editing, setEditing] = useState<string | null>(null);
  const [adding, setAdding] = useState(false);
  const [removing, setRemoving] = useState<WebhookSettingView | null>(null);
  const [removeError, setRemoveError] = useState<string | null>(null);
  const [rowErrors, setRowErrors] = useState<Record<string, string>>({});
  const addButton = useRef<HTMLButtonElement | null>(null);
  const writer = useSettingsWriter(onSettings ?? (() => undefined));
  const editable = Boolean(views && onSettings);
  const rows: WebhookSettingView[] =
    views && onSettings
      ? views
      : destinations.map((dest) => ({ ...dest, source: "file", in_file: true, removed: false }));

  const sendTest = async (name: string) => {
    if (busy) return;
    setBusy(name);
    try {
      const result = await testWebhook({ destination: name });
      setResults((prev) => ({ ...prev, [name]: result }));
      if (result.ok) {
        toast.success(t("webhookDelivery.toast.testDelivered", { name, status: result.status }));
      } else {
        toast.error(result.error ?? t("webhookDelivery.toast.testFailed", { name, status: result.status }));
      }
    } catch (error) {
      const message = errorMessage(error);
      setResults((prev) => ({ ...prev, [name]: message }));
      toast.error(message);
    } finally {
      setBusy(null);
    }
  };

  const save = (patch: WebhookPatch, label: string) =>
    writer.apply(webhookSettingKey(patch.name), { "notifications.webhooks": [patch] }, label);

  const resetRow = async (row: WebhookSettingView, label: string) => {
    const error = await writer.reset(webhookSettingKey(row.name), [webhookSettingKey(row.name)], label);
    setRowErrors((prev) => {
      const next = { ...prev };
      if (error) next[row.name] = error;
      else delete next[row.name];
      return next;
    });
  };

  const confirmRemove = async () => {
    if (!removing) return;
    const error = await save(
      { name: removing.name, remove: true },
      removing.in_file
        ? t("webhookDelivery.toast.removedKept", { name: removing.name })
        : t("webhookDelivery.toast.deleted", { name: removing.name }),
    );
    if (error) {
      setRemoveError(error);
      return;
    }
    setRemoving(null);
    setRemoveError(null);
    if (editing === removing.name) setEditing(null);
  };

  const anyWriting = writer.busy !== null;

  return (
    <>
      {rows.length === 0 ? (
        <p className="settings-empty">
          {tRich(
            editable ? "webhookDelivery.empty.editable" : "webhookDelivery.empty.readonly",
            {
              single: (chunks) => <code>{chunks}</code>,
              entry: (chunks) => <code>{chunks}</code>,
            },
          )}
        </p>
      ) : (
        <ul className="webhook-dests" aria-label={t("webhookDelivery.list.label")}>
          {rows.map((dest) => {
            const result = results[dest.name];
            const rowError = rowErrors[dest.name];
            const overridden = dest.source === "override";
            return (
              <li className="webhook-dest" key={dest.name} data-removed={dest.removed || undefined}>
                <div className="webhook-dest__head">
                  <span className="webhook-dest__name mono">{dest.name}</span>
                  {dest.legacy ? (
                    <span className="webhook-dest__source mono">webhook_url</span>
                  ) : null}
                  <span className="tag-chip" title={t("webhookDelivery.format.title", { format: dest.format })}>
                    {formatLabel(dest.format)}
                  </span>
                  {editable ? (
                    dest.removed ? (
                      <span className="setting-source" data-source="override">
                        {t("webhookDelivery.removedHere")}
                      </span>
                    ) : (
                      <SettingSourceTag source={dest.source} updatedAt={dest.updated_at} />
                    )
                  ) : null}
                  <span className="webhook-dest__actions">
                    {!dest.removed && admin ? (
                      <Button
                        label={t("webhookDelivery.test.label", { name: dest.name })}
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="send" size={12} />}
                        isDisabled={busy !== null}
                        onClick={() => void sendTest(dest.name)}
                        aria-busy={busy === dest.name}
                      >
                        {busy === dest.name ? t("common.sending") : t("webhookDelivery.test.button")}
                      </Button>
                    ) : null}
                    {editable && !dest.removed ? (
                      <Button
                        label={t("webhookDelivery.edit.label", { name: dest.name })}
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="edit" size={12} />}
                        isDisabled={anyWriting}
                        onClick={() => {
                          setAdding(false);
                          setEditing(editing === dest.name ? null : dest.name);
                        }}
                        aria-expanded={editing === dest.name}
                      >
                        {t("common.edit")}
                      </Button>
                    ) : null}
                    {editable && overridden && dest.in_file ? (
                      <Button
                        label={
                          dest.removed
                            ? t("webhookDelivery.restore.label", { name: dest.name })
                            : t("webhookDelivery.reset.label", { name: dest.name })
                        }
                        variant="ghost"
                        size="sm"
                        icon={<Icon name="retry" size={12} />}
                        isDisabled={anyWriting}
                        onClick={() =>
                          void resetRow(
                            dest,
                            dest.removed
                              ? t("webhookDelivery.toast.restored", { name: dest.name })
                              : t("webhookDelivery.toast.reset", { name: dest.name }),
                          )
                        }
                        aria-busy={writer.busy === webhookSettingKey(dest.name)}
                      >
                        {dest.removed ? t("webhookDelivery.restore.button") : t("webhookDelivery.reset.button")}
                      </Button>
                    ) : null}
                    {editable && !dest.removed ? (
                      <Button
                        label={t("webhookDelivery.remove.label", { name: dest.name })}
                        variant="destructive"
                        size="sm"
                        icon={<Icon name="trash" size={12} />}
                        isDisabled={anyWriting}
                        onClick={() => {
                          setRemoveError(null);
                          setRemoving(dest);
                        }}
                      >
                        {t("common.remove")}
                      </Button>
                    ) : null}
                  </span>
                </div>
                <div className="webhook-dest__meta">
                  <span className="mono settings-truncate webhook-dest__endpoint" title={dest.endpoint}>
                    {dest.endpoint}
                  </span>
                  <RoutingSummary routing={dest} />
                </div>
                {dest.removed ? (
                  <p className="webhook-dest__note">
                    {t("webhookDelivery.note.removed")}
                  </p>
                ) : overridden && dest.file ? (
                  <p className="webhook-dest__note">
                    {t("webhookDelivery.note.file", {
                      format: dest.file.format,
                      events: formatList(dest.file.events, { type: "unit" }),
                      different: dest.file.endpoint !== dest.endpoint ? "yes" : "no",
                      endpoint: dest.file.endpoint,
                    })}
                  </p>
                ) : null}
                {rowError ? (
                  <p className="field-error" role="alert">
                    <ErrorText message={rowError} />
                  </p>
                ) : null}
                {editing === dest.name ? (
                  <DestinationForm
                    initial={dest}
                    takenNames={[]}
                    busy={writer.busy === webhookSettingKey(dest.name)}
                    disabled={anyWriting}
                    onSubmit={(patch) => save(patch, t("webhookDelivery.toast.saved", { name: dest.name }))}
                    onDone={() => setEditing(null)}
                  />
                ) : null}
                {typeof result === "string" ? (
                  <p className="webhook-result" data-ok="false" role="status">
                    <Icon name="warning" size={14} className="webhook-result__icon" />
                    <span className="webhook-result__error">{result}</span>
                  </p>
                ) : result ? (
                  <p className="webhook-result" data-ok={result.ok} role="status">
                    <Icon
                      name={result.ok ? "check" : "warning"}
                      size={14}
                      className="webhook-result__icon"
                    />
                    <span className="webhook-result__label">
                      {result.ok ? t("webhookDelivery.result.delivered") : t("webhookDelivery.result.failed")}
                    </span>
                    <span className="webhook-result__status mono">HTTP {result.status || "—"}</span>
                    {result.error ? (
                      <span className="webhook-result__error">{result.error}</span>
                    ) : null}
                  </p>
                ) : null}
              </li>
            );
          })}
        </ul>
      )}

      {editable ? (
        adding ? (
          <div className="webhook-dest-add">
            <DestinationForm
              takenNames={rows.map((row) => row.name)}
              busy={writer.busy !== null}
              disabled={anyWriting}
              onSubmit={(patch) => save(patch, t("webhookDelivery.toast.added", { name: patch.name }))}
              onDone={() => {
                setAdding(false);
                window.requestAnimationFrame(() => addButton.current?.focus());
              }}
            />
          </div>
        ) : (
          <Button
            label={t("webhookDelivery.add.button")}
            size="sm"
            icon={<Icon name="plus" size={12} />}
            isDisabled={anyWriting}
            className="webhook-dest-add__open"
            ref={addButton}
            onClick={() => {
              setEditing(null);
              setAdding(true);
            }}
          />
        )
      ) : null}

      <ConfirmDialog
        open={Boolean(removing)}
        title={
          removing?.in_file
            ? t("webhookDelivery.confirm.stopTitle", { name: removing.name })
            : t("webhookDelivery.confirm.deleteTitle", { name: removing?.name ?? "" })
        }
        description={
          removing?.in_file
            ? t("webhookDelivery.confirm.stopDescription")
            : t("webhookDelivery.confirm.deleteDescription")
        }
        confirmLabel={removing?.in_file ? t("common.remove") : t("common.delete")}
        busyLabel={t("common.removing")}
        tone="danger"
        busy={Boolean(removing) && writer.busy === webhookSettingKey(removing?.name ?? "")}
        error={removeError}
        onConfirm={() => void confirmRemove()}
        onClose={() => {
          if (writer.busy) return;
          setRemoving(null);
          setRemoveError(null);
        }}
      />
    </>
  );
}

/**
 * Add or edit one destination. The URL is write-only: editing leaves it blank
 * and keeps the stored one unless a new URL is typed.
 */
function DestinationForm({
  initial,
  takenNames,
  busy,
  disabled,
  onSubmit,
  onDone,
}: {
  initial?: WebhookSettingView;
  takenNames: string[];
  busy: boolean;
  disabled: boolean;
  onSubmit: (patch: WebhookPatch) => Promise<string | null>;
  onDone: () => void;
}): ReactNode {
  const adding = !initial;
  const [name, setName] = useState(initial?.name ?? "");
  const [url, setUrl] = useState("");
  const [format, setFormat] = useState<WebhookFormat>(asFormat(initial?.format));
  const [routing, setRouting] = useState<RoutingDraft>(() => routingDraft(initial));
  const [attempted, setAttempted] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);
  const first = useRef<HTMLInputElement | null>(null);

  useEffect(() => {
    first.current?.focus();
  }, []);

  const trimmedName = name.trim();
  const trimmedUrl = url.trim();
  const nameError = !adding
    ? null
    : !trimmedName
      ? t("webhookDelivery.error.name.empty")
      : !DESTINATION_NAME.test(trimmedName)
        ? t("webhookDelivery.error.name.pattern")
        : takenNames.includes(trimmedName)
          ? t("webhookDelivery.error.name.taken", { name: trimmedName })
          : null;
  // A new format needs a URL of its kind: the stored one may not fit.
  const formatChanged = !adding && asFormat(initial.format) !== format;
  const urlError = (() => {
    if (!trimmedUrl) {
      if (adding) {
        return format === "email"
          ? t("webhookDelivery.error.url.pasteSmtp")
          : t("webhookDelivery.error.url.paste");
      }
      return formatChanged
        ? t("webhookDelivery.error.url.pasteFormat", { format: formatInfoOf(format).label })
        : null;
    }
    return destinationUrlError(trimmedUrl, format);
  })();
  const routingProblems = routingErrors(routing);
  const invalid = Boolean(nameError || urlError || routingProblems.events || routingProblems.projects);
  const show = (error: string | null) => (attempted ? error : null);
  const formatInfo = formatInfoOf(format);

  const submit = async () => {
    setAttempted(true);
    if (invalid || disabled) return;
    const patch: WebhookPatch = {
      name: adding ? trimmedName : initial.name,
      format,
      ...routingPatch(routing),
    };
    if (trimmedUrl) patch.url = trimmedUrl;
    const error = await onSubmit(patch);
    setServerError(error);
    if (!error) onDone();
  };

  return (
    <form
      className="dest-form"
      aria-label={adding ? t("webhookDelivery.add.button") : t("webhookDelivery.edit.label", { name: initial.name })}
      noValidate
      onSubmit={(event) => {
        event.preventDefault();
        void submit();
      }}
      onKeyDown={(event) => {
        if (event.key === "Escape" && !busy) {
          event.preventDefault();
          event.stopPropagation();
          onDone();
        }
      }}
    >
      {adding ? (
        <TextInput
          ref={first}
          label={t("common.field.name")}
          controlClassName="input--mono"
          value={name}
          autoComplete="off"
          hasSpellCheck={false}
          placeholder="ops"
          status={show(nameError) ? { type: "error", message: nameError ?? undefined } : undefined}
          onChange={(value) => setName(value)}
        />
      ) : null}
      <Selector
        label={t("webhookDelivery.field.format")}
        containerClassName="dest-form__format"
        value={format}
        onChange={(value) => setFormat(asFormat(value ?? undefined))}
        options={WEBHOOK_FORMATS.map((value) => ({ value, label: formatInfoOf(value).label }))}
      />
      <TextInput
        ref={adding ? undefined : first}
        label={format === "email" ? t("webhookDelivery.field.smtpUrl") : t("webhookDelivery.field.url")}
        description={
          adding || formatChanged
            ? t("webhookDelivery.field.urlHintNew", { help: formatInfo.help })
            : t("webhookDelivery.field.urlHintKeep", { help: formatInfo.help, endpoint: initial.endpoint })
        }
        controlClassName="input--mono"
        type={format === "email" ? "text" : "url"}
        value={url}
        autoComplete="off"
        autoCapitalize="off"
        hasSpellCheck={false}
        placeholder={adding || formatChanged ? formatInfo.placeholder : t("webhookDelivery.field.urlReplace")}
        status={show(urlError) ? { type: "error", message: urlError ?? undefined } : undefined}
        onChange={(value) => setUrl(value)}
      />
      <RoutingFields value={routing} onChange={setRouting} showErrors={attempted} />
      {serverError ? (
        <p className="field-error" role="alert">
          <ErrorText message={serverError} />
        </p>
      ) : null}
      <div className="dest-form__actions">
        <Button
          label={busy ? t("common.saving") : adding ? t("webhookDelivery.add.button") : t("common.save")}
          variant="primary"
          size="sm"
          type="submit"
          isDisabled={disabled}
          aria-busy={busy}
        />
        <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={busy} onClick={onDone} />
      </div>
    </form>
  );
}

/**
 * The delivery log: newest first, filterable by destination and state, with
 * Redeliver on settled rows. It refreshes on its own while a row is pending.
 */
export function WebhookDeliveryLog({
  destinations,
  pushDevices = [],
}: {
  destinations: WebhookDestination[];
  /** Push devices: a delivery to "psh_…" shows the device's label. */
  pushDevices?: PushDevice[];
}): ReactNode {
  const operates = canOperate(useViewer().role);
  const [destination, setDestination] = useState("");
  const [state, setState] = useState<"" | WebhookDeliveryState>("");
  const [redelivering, setRedelivering] = useState<string | null>(null);
  const api = useApi(
    (signal) =>
      listWebhookDeliveries(
        { destination: destination || undefined, state: state || undefined, limit: 50 },
        signal,
      ),
    [destination, state],
  );
  const deliveries = api.data?.deliveries ?? [];
  const anyPending = deliveries.some((d) => d.state === "pending");
  const { refresh } = api;

  useEffect(() => {
    if (!anyPending) return;
    const timer = window.setInterval(() => {
      if (document.visibilityState !== "hidden") refresh();
    }, PENDING_POLL_MS);
    return () => window.clearInterval(timer);
  }, [anyPending, refresh]);

  // Names in the log that are no longer configured stay filterable.
  const names = Array.from(
    new Set([
      ...destinations.map((d) => d.name),
      ...pushDevices.map((d) => d.id),
      ...deliveries.map((d) => d.destination),
    ]),
  );
  const configured = new Set([...destinations.map((d) => d.name), ...pushDevices.map((d) => d.id)]);
  const deviceLabels = new Map(pushDevices.map((device) => [device.id, device.label || device.endpoint]));
  /** A destination's name, or a push device's label ("psh_…" when it is gone). */
  const destinationLabel = (name: string) => deviceLabels.get(name) ?? name;
  const now = Date.now();

  const redeliver = async (delivery: WebhookDelivery) => {
    if (redelivering) return;
    setRedelivering(delivery.id);
    try {
      const again = await redeliverWebhook(delivery.id);
      const to = destinationLabel(again.destination);
      if (again.state === "delivered") {
        toast.success(t("webhookDelivery.toast.redelivered", { to, status: again.last_status ?? "—" }));
      } else if (again.state === "pending") {
        toast.info(
          again.last_status
            ? t("webhookDelivery.toast.redeliveryRetryStatus", { to, status: again.last_status })
            : t("webhookDelivery.toast.redeliveryRetryNoResponse", { to }),
        );
      } else {
        toast.error(again.last_error ?? t("webhookDelivery.toast.redeliveryFailed", { to }));
      }
      refresh();
    } catch (error) {
      toast.error(errorMessage(error));
    } finally {
      setRedelivering(null);
    }
  };

  return (
    <div className="webhook-log">
      <div className="webhook-log__bar">
        <h3 className="webhook-log__title">{t("webhookDelivery.log.title")}</h3>
        <div className="webhook-log__filters">
          <Selector
            label={t("webhookDelivery.filter.destination")}
            isLabelHidden
            size="sm"
            containerClassName="webhook-log__select"
            value={destination}
            onChange={(value) => setDestination(value)}
            options={[
              { value: "", label: t("webhookDelivery.filter.allDestinations") },
              ...names.map((name) => ({
                value: name,
                label: deviceLabels.has(name)
                  ? t("webhookDelivery.filter.pushDevice", { name: deviceLabels.get(name) ?? name })
                  : name,
              })),
            ]}
          />
          <Selector
            label={t("webhookDelivery.filter.state")}
            isLabelHidden
            size="sm"
            containerClassName="webhook-log__select"
            value={state}
            onChange={(value) => setState(value as "" | WebhookDeliveryState)}
            options={stateFilters().map((item) => ({ value: item.value, label: item.label }))}
          />
          <Button
            label={t("webhookDelivery.refresh")}
            variant="ghost"
            size="sm"
            icon={<Icon name="retry" size={13} />}
            tooltip={t("webhookDelivery.refresh")}
            isIconOnly
            onClick={refresh}
            aria-busy={api.refreshing}
          />
        </div>
      </div>

      {api.error && !api.data ? (
        <div className="inline-banner inline-banner--error" role="status">
          <Icon name="warning" size={14} />
          <span className="error-sentence">
            {tRich("webhookDelivery.error.load", { error: <ErrorText error={api.error} /> })}
          </span>
        </div>
      ) : api.loading && !api.data ? (
        <SkeletonRows rows={3} height={30} />
      ) : deliveries.length === 0 ? (
        <p className="settings-empty">
          {destination || state
            ? t("webhookDelivery.empty.filtered")
            : t("webhookDelivery.empty.none")}
        </p>
      ) : (
        <div className="webhook-log__scroll">
          <Table className="webhook-log__table" density="compact" aria-label={t("webhookDelivery.table.label")}>
            <TableHeader>
              <TableRow isHeaderRow>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.state")}</TableHeaderCell>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.event")}</TableHeaderCell>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.task")}</TableHeaderCell>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.destination")}</TableHeaderCell>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.attempts")}</TableHeaderCell>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.code")}</TableHeaderCell>
                <TableHeaderCell scope="col">{t("webhookDelivery.column.when")}</TableHeaderCell>
                <TableHeaderCell scope="col">
                  <span className="sr-only">{t("webhookDelivery.column.actions")}</span>
                </TableHeaderCell>
              </TableRow>
            </TableHeader>
            <TableBody>
              {deliveries.map((d) => {
                const showError = d.state !== "delivered" && Boolean(d.last_error);
                return (
                  <Fragment key={d.id}>
                    <TableRow className="webhook-row" data-state={d.state} data-detail={showError}>
                      <TableCell data-label={t("webhookDelivery.column.state")}>
                        <span className="webhook-state" data-state={d.state}>
                          <DeliveryLamp state={d.state} />
                          {stateLabel(d.state)}
                        </span>
                      </TableCell>
                      <TableCell data-label={t("webhookDelivery.column.event")}>
                        <span className="tag-chip" title={eventLabel(d.event)}>
                          {d.event}
                        </span>
                      </TableCell>
                      <TableCell data-label={t("webhookDelivery.column.task")} className="webhook-row__task">
                        <span className="webhook-row__task-inner">
                          {d.task_id ? (
                            <Link
                              to={`/tasks/${encodeURIComponent(d.task_id)}`}
                              className="webhook-row__task-link"
                              title={d.task_title ? t("webhookDelivery.row.taskTitle", { title: d.task_title, id: d.task_id }) : d.task_id}
                            >
                              {d.task_title || d.task_id}
                            </Link>
                          ) : (
                            // A task-less event (pause, a budget's spend alert,
                            // a digest, a test): its headline, with nothing to open.
                            <span className="webhook-row__task-link" title={d.task_title || d.event}>
                              {d.task_title ||
                                (d.event === "digest"
                                  ? t("webhookDelivery.row.digestTitle")
                                  : d.event === "test"
                                    ? t("webhookDelivery.row.testTitle")
                                    : "—")}
                            </span>
                          )}
                          {d.redelivery_of ? (
                            <span className="webhook-row__note">{t("webhookDelivery.row.redelivery")}</span>
                          ) : null}
                        </span>
                      </TableCell>
                      <TableCell data-label={t("webhookDelivery.column.destination")}>
                        {deviceLabels.has(d.destination) ? (
                          <span className="webhook-row__device" title={t("webhookDelivery.row.pushDevice", { id: d.destination })}>
                            {destinationLabel(d.destination)}
                          </span>
                        ) : (
                          <span className="mono">{d.destination}</span>
                        )}
                        {d.format === "webpush" || d.destination.startsWith("psh_") ? (
                          <span className="webhook-row__note">{t("webhookDelivery.row.push")}</span>
                        ) : null}
                        {configured.has(d.destination) ? null : (
                          <span className="webhook-row__note">{t("webhookDelivery.row.removed")}</span>
                        )}
                      </TableCell>
                      <TableCell data-label={t("webhookDelivery.column.attempts")} className="mono">
                        {d.attempts}/{d.max_attempts}
                      </TableCell>
                      <TableCell data-label={t("webhookDelivery.column.code")} className="mono">
                        {d.last_status ? d.last_status : "—"}
                      </TableCell>
                      <TableCell data-label={t("webhookDelivery.column.when")}>
                        <time dateTime={d.created_at} title={formatDateTime(d.created_at)}>
                          {formatRelative(d.created_at, now)}
                        </time>
                      </TableCell>
                      <TableCell className="webhook-row__action">
                        {d.state === "pending" ? (
                          <span
                            className="webhook-row__next"
                            title={d.next_attempt_at ? formatDateTime(d.next_attempt_at) : undefined}
                          >
                            {retryLabel(d.next_attempt_at, now)}
                          </span>
                        ) : (
                          (operates ? (
                            <Button
                              label={
                                d.task_id
                                  ? t("webhookDelivery.redeliver.labelTask", {
                                      event: d.event,
                                      task: d.task_title || d.task_id,
                                      destination: destinationLabel(d.destination),
                                    })
                                  : t("webhookDelivery.redeliver.labelEvent", {
                                      event: d.event,
                                      title: d.task_title || t("webhookDelivery.redeliver.platformEvent"),
                                      destination: destinationLabel(d.destination),
                                    })
                              }
                              variant="ghost"
                              size="sm"
                              icon={<Icon name="retry" size={12} />}
                              tooltip={
                                configured.has(d.destination)
                                  ? t("webhookDelivery.redeliver.tooltip")
                                  : t("webhookDelivery.redeliver.unconfigured")
                              }
                              isDisabled={redelivering !== null || !configured.has(d.destination)}
                              onClick={() => void redeliver(d)}
                              aria-busy={redelivering === d.id}
                            >
                              {redelivering === d.id ? t("common.sending") : t("webhookDelivery.redeliver.button")}
                            </Button>
                          ) : null)
                        )}
                      </TableCell>
                    </TableRow>
                    {showError ? (
                      <TableRow className="webhook-row__detail" data-state={d.state}>
                        <TableCell colSpan={8}>
                          <span className="webhook-row__error">{d.last_error}</span>
                        </TableCell>
                      </TableRow>
                    ) : null}
                  </Fragment>
                );
              })}
            </TableBody>
          </Table>
        </div>
      )}
    </div>
  );
}
