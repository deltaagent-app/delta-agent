import { useEffect, useId, useMemo, useState, type ReactNode } from "react";
import { Button } from "@astryxdesign/core/Button";
import { CheckboxList, CheckboxListItem } from "@astryxdesign/core/CheckboxList";
import { RadioList, RadioListItem } from "@astryxdesign/core/RadioList";
import { Switch } from "@astryxdesign/core/Switch";
import { TimeInput, type ISOTimeString } from "@astryxdesign/core/TimeInput";
import {
  errorMessage,
  getMyNotifications,
  QUIET_DAYS,
  updateMyNotifications,
  type NotificationEvent,
  type NotifyPrefs,
  type NotifyPrefsPatch,
  type NotifyTasks,
  type QuietDay,
  type QuietHours,
} from "../lib/api";
import { useApi } from "../hooks/useApi";
import { toast } from "../hooks/useToasts";
import { t } from "../i18n";
import { formatResetTime } from "../lib/format";
import {
  dayName,
  knownTimeZones,
  quietDraft,
  quietDraftError,
  quietSummary,
  sameQuietDraft,
  TIME_PATTERN,
  type QuietDraft,
} from "../lib/quietHours";
import { useServerEvents } from "../lib/serverEvents";
import { TextInput } from "../lib/astryx";
import { useViewer } from "../lib/viewer";
import { ErrorText } from "./ErrorText";
import { SkeletonRows } from "./Skeleton";

/*
 * Settings › Notifications › Your notifications: what reaches the
 * signed-in person, in every browser they sign in to. Which tasks concern
 * them, whether their push devices get anything, what their open tabs alert
 * about, and quiet hours of their own or the server's. Hidden without an
 * account: then the server-wide settings below are everyone's.
 */

/** The events an open tab can alert about, in the order they are offered. */
const TAB_EVENTS: NotificationEvent[] = ["needs_input", "review", "failed", "bake_off_ready", "agent_schedule", "agent_waiting"];

function eventLabel(event: NotificationEvent): string {
  switch (event) {
    case "needs_input":
      return t("myNotifications.events.needsInput");
    case "review":
      return t("myNotifications.events.review");
    case "bake_off_ready":
      return t("myNotifications.events.bakeOffReady");
    case "agent_schedule":
      return t("myNotifications.events.agentSchedule");
    case "agent_waiting":
      return t("myNotifications.events.agentWaiting");
    default:
      return t("myNotifications.events.failed");
  }
}

const DEFAULT_OWN_QUIET: QuietHours = {
  enabled: true,
  start: "22:00",
  end: "07:00",
  all_day: [],
  timezone: "",
};

export function MyNotifications(): ReactNode {
  const { user } = useViewer();
  const api = useApi((signal) => getMyNotifications(signal), [user?.id], { enabled: Boolean(user) });
  const { refresh } = api;
  // The server's quiet hours, or this person's settings in another tab.
  useServerEvents((event) => {
    if (event.type === "settings.updated" || event.type === "resync") refresh();
  });
  const [busy, setBusy] = useState<string | null>(null);

  if (!user) return null;
  const prefs = api.data;

  const save = async (key: string, patch: NotifyPrefsPatch, success: string): Promise<string | null> => {
    setBusy(key);
    try {
      api.setData(await updateMyNotifications(patch));
      toast.success(success);
      return null;
    } catch (error) {
      const message = errorMessage(error);
      toast.error(message);
      return message;
    } finally {
      setBusy(null);
    }
  };

  return (
    <>
      <h3 className="settings-subhead" id="notify-mine">
        {t("myNotifications.heading")}
      </h3>
      <p className="settings-note">{t("myNotifications.intro")}</p>
      {!prefs ? (
        api.error ? (
          <p className="settings-empty">
            <ErrorText error={api.error} />
          </p>
        ) : (
          <SkeletonRows />
        )
      ) : (
        <dl className="settings-rows">
          <TasksRow prefs={prefs} busy={busy} onSave={save} />
          <PushRow prefs={prefs} busy={busy} onSave={save} />
          <TabRow prefs={prefs} busy={busy} onSave={save} />
          <MyQuietRow prefs={prefs} busy={busy} onSave={save} />
        </dl>
      )}
    </>
  );
}

type Save = (key: string, patch: NotifyPrefsPatch, success: string) => Promise<string | null>;

interface RowProps {
  prefs: NotifyPrefs;
  busy: string | null;
  onSave: Save;
}

function TasksRow({ prefs, busy, onSave }: RowProps): ReactNode {
  const id = useId();
  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("myNotifications.tasks.label")}</dt>
      <dd>
        <RadioList
          label={t("myNotifications.tasks.label")}
          isLabelHidden
          size="sm"
          value={prefs.tasks}
          isDisabled={busy !== null}
          onChange={(value) =>
            void onSave("tasks", { tasks: value as NotifyTasks }, t("myNotifications.tasks.saved"))
          }
        >
          <RadioListItem
            value="mine"
            label={t("myNotifications.tasks.mine")}
            description={t("myNotifications.tasks.mineHint")}
          />
          <RadioListItem
            value="unowned"
            label={t("myNotifications.tasks.unowned")}
            description={t("myNotifications.tasks.unownedHint")}
          />
          <RadioListItem
            value="all"
            label={t("myNotifications.tasks.all")}
            description={t("myNotifications.tasks.allHint")}
          />
        </RadioList>
        <p className="live-field__hint">{t("myNotifications.tasks.hint")}</p>
      </dd>
    </div>
  );
}

function PushRow({ prefs, busy, onSave }: RowProps): ReactNode {
  const id = useId();
  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("myNotifications.push.label")}</dt>
      <dd>
        <div className="live-field">
          <Switch
            label={t("myNotifications.push.label")}
            isLabelHidden
            size="sm"
            value={prefs.push}
            aria-labelledby={`${id}-label`}
            aria-describedby={`${id}-hint`}
            isLoading={busy === "push"}
            isDisabled={busy !== null}
            onChange={(next) =>
              void onSave(
                "push",
                { push: next },
                next ? t("myNotifications.push.toastOn") : t("myNotifications.push.toastOff"),
              )
            }
          />
          <span className="live-field__state">
            {prefs.push ? t("myNotifications.on") : t("myNotifications.off")}
          </span>
        </div>
        <p className="live-field__hint" id={`${id}-hint`}>
          {t("myNotifications.push.hint")}
        </p>
      </dd>
    </div>
  );
}

function TabRow({ prefs, busy, onSave }: RowProps): ReactNode {
  const id = useId();
  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("myNotifications.tab.label")}</dt>
      <dd>
        <div className="live-field">
          <Switch
            label={t("myNotifications.tab.label")}
            isLabelHidden
            size="sm"
            value={prefs.desktop}
            aria-labelledby={`${id}-label`}
            aria-describedby={`${id}-hint`}
            isLoading={busy === "desktop"}
            isDisabled={busy !== null}
            onChange={(next) =>
              void onSave(
                "desktop",
                { desktop: next },
                next ? t("myNotifications.tab.toastOn") : t("myNotifications.tab.toastOff"),
              )
            }
          />
          <span className="live-field__state">
            {prefs.desktop ? t("myNotifications.on") : t("myNotifications.off")}
          </span>
        </div>
        <p className="live-field__hint" id={`${id}-hint`}>
          {t("myNotifications.tab.hint")}
        </p>
        <CheckboxList
          label={t("myNotifications.events.label")}
          density="compact"
          value={prefs.events}
          isDisabled={busy !== null || !prefs.desktop}
          onChange={(events) =>
            void onSave(
              "events",
              { events: TAB_EVENTS.filter((event) => events.includes(event)) },
              t("myNotifications.events.saved"),
            )
          }
        >
          {TAB_EVENTS.map((event) => (
            <CheckboxListItem key={event} value={event} label={eventLabel(event)} />
          ))}
        </CheckboxList>
      </dd>
    </div>
  );
}

function MyQuietRow({ prefs, busy, onSave }: RowProps): ReactNode {
  const id = useId();
  const own = prefs.quiet_hours;
  const choose = (value: string) => {
    if (value === "server") {
      void onSave("quiet", { use_server_quiet_hours: true }, t("myNotifications.quiet.toastServer"));
      return;
    }
    // Their own starts from the server's when that has hours, else 22–07.
    const server = prefs.server_quiet_hours;
    const start = server.enabled ? { ...server, all_day: [...server.all_day] } : DEFAULT_OWN_QUIET;
    void onSave("quiet", { quiet_hours: start }, t("myNotifications.quiet.toastOwn"));
  };
  return (
    <div className="settings-row settings-row--live">
      <dt id={`${id}-label`}>{t("myNotifications.quiet.label")}</dt>
      <dd>
        <RadioList
          label={t("myNotifications.quiet.label")}
          isLabelHidden
          size="sm"
          value={own ? "own" : "server"}
          isDisabled={busy !== null}
          onChange={choose}
        >
          <RadioListItem
            value="server"
            label={t("myNotifications.quiet.server")}
            description={quietSummary(prefs.server_quiet_hours)}
          />
          <RadioListItem
            value="own"
            label={t("myNotifications.quiet.own")}
            description={t("myNotifications.quiet.ownHint")}
          />
        </RadioList>
        {own ? <OwnQuietForm value={own} busy={busy} onSave={onSave} /> : null}
        <p className="live-field__hint">
          {prefs.quiet.active
            ? prefs.quiet.until
              ? t("myNotifications.quiet.activeUntil", { until: formatResetTime(prefs.quiet.until) })
              : t("myNotifications.quiet.active")
            : t("myNotifications.quiet.hint")}
        </p>
      </dd>
    </div>
  );
}

function OwnQuietForm({
  value,
  busy,
  onSave,
}: {
  value: QuietHours;
  busy: string | null;
  onSave: Save;
}): ReactNode {
  const id = useId();
  const zones = useMemo(knownTimeZones, []);
  const [draft, setDraft] = useState<QuietDraft>(() => quietDraft(value));
  const [touched, setTouched] = useState(false);
  const [serverError, setServerError] = useState<string | null>(null);
  const storedKey = JSON.stringify(value);
  useEffect(() => {
    if (!touched) setDraft(quietDraft(value));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [storedKey, touched]);

  const saving = busy === "quiet";
  const dirty = !sameQuietDraft(draft, quietDraft(value));
  const localError = dirty ? quietDraftError(draft, value.enabled) : null;
  const edit = (patch: Partial<QuietDraft>) => {
    setDraft((current) => ({ ...current, ...patch }));
    setTouched(true);
    setServerError(null);
  };
  const revert = () => {
    setDraft(quietDraft(value));
    setTouched(false);
    setServerError(null);
  };
  const toQuiet = (enabled: boolean, from: QuietDraft): QuietHours => ({
    enabled,
    start: from.start,
    end: from.end,
    all_day: QUIET_DAYS.filter((day) => from.allDay.includes(day)),
    timezone: from.timezone.trim(),
  });
  const store = async (enabled: boolean, from: QuietDraft, success: string) => {
    const problem = quietDraftError(from, enabled);
    if (problem) {
      setServerError(problem);
      return;
    }
    const error = await onSave("quiet", { quiet_hours: toQuiet(enabled, from) }, success);
    setServerError(error);
    if (!error) setTouched(false);
  };
  const error = localError ?? serverError;

  return (
    <div className="my-quiet">
      <div className="live-field">
        <Switch
          label={t("myNotifications.quiet.enabled")}
          isLabelHidden
          size="sm"
          value={value.enabled}
          aria-describedby={`${id}-summary`}
          isLoading={saving}
          isDisabled={busy !== null}
          onChange={(next) =>
            void store(
              next,
              dirty ? draft : quietDraft(value),
              next ? t("notificationSettings.quiet.toast.on") : t("notificationSettings.quiet.toast.off"),
            )
          }
        />
        <span className="live-field__state">
          {value.enabled ? t("notificationSettings.quiet.on") : t("notificationSettings.quiet.off")}
        </span>
      </div>
      <p className="live-field__hint" id={`${id}-summary`}>
        {quietSummary(value)}
      </p>
      <form
        className="quiet-form"
        aria-label={t("myNotifications.quiet.own")}
        noValidate
        onSubmit={(event) => {
          event.preventDefault();
          if (!dirty || localError || busy) return;
          void store(value.enabled, draft, t("notificationSettings.quiet.toast.saved"));
        }}
        onKeyDown={(event) => {
          if (event.key === "Escape" && dirty && !saving) {
            event.preventDefault();
            event.stopPropagation();
            revert();
          }
        }}
      >
        <div className="quiet-form__times">
          <TimeInput
            label={t("notificationSettings.quiet.from")}
            hourFormat="24h"
            width={132}
            hasClear
            isDisabled={saving}
            value={TIME_PATTERN.test(draft.start) ? (draft.start as ISOTimeString) : undefined}
            onChange={(next) => edit({ start: next ? next.slice(0, 5) : "" })}
          />
          <TimeInput
            label={t("notificationSettings.quiet.until")}
            hourFormat="24h"
            width={132}
            hasClear
            isDisabled={saving}
            value={TIME_PATTERN.test(draft.end) ? (draft.end as ISOTimeString) : undefined}
            onChange={(next) => edit({ end: next ? next.slice(0, 5) : "" })}
          />
          <TextInput
            label={t("notificationSettings.quiet.zone")}
            isOptional
            list={`${id}-zones`}
            containerClassName="quiet-form__zone"
            controlClassName="input--mono"
            value={draft.timezone}
            isDisabled={saving}
            placeholder={t("notificationSettings.quiet.zonePlaceholder")}
            autoComplete="off"
            hasSpellCheck={false}
            onChange={(next) => edit({ timezone: next })}
          />
          <datalist id={`${id}-zones`}>
            {zones.map((zone) => (
              <option key={zone} value={zone} />
            ))}
          </datalist>
        </div>
        <CheckboxList
          label={t("notificationSettings.quiet.allDay.label")}
          description={t("notificationSettings.quiet.allDay.description")}
          density="compact"
          controlClassName="quiet-form__days"
          value={draft.allDay}
          isDisabled={saving}
          onChange={(days) => edit({ allDay: days as QuietDay[] })}
        >
          {QUIET_DAYS.map((day) => (
            <CheckboxListItem key={day} value={day} label={dayName(day, "short")} aria-label={dayName(day)} />
          ))}
        </CheckboxList>
        {dirty ? (
          <div className="live-field__actions">
            <Button
              label={saving ? t("common.saving") : t("notificationSettings.apply")}
              variant="primary"
              size="sm"
              type="submit"
              isDisabled={Boolean(localError) || busy !== null}
              aria-busy={saving}
            />
            <Button label={t("common.cancel")} variant="ghost" size="sm" isDisabled={saving} onClick={revert} />
          </div>
        ) : null}
      </form>
      {error ? (
        <p className="field-error live-field__error" role="alert">
          {error}
        </p>
      ) : null}
    </div>
  );
}
