/*
 * Mock of Web Push devices and held notifications: GET /api/push, the
 * /api/push/devices routes, /api/notifications/held and the desktop alert
 * check (GET /api/notifications/desktop). Like the server it
 * never returns a subscription's keys or full endpoint, and a subscription
 * with an endpoint it knows updates that device (200) instead of adding one.
 *
 * In the accounts preview (?accounts=1) a device belongs to the person who
 * registered it: the iPhone is Ada's, the laptop is shared, and a
 * person manages only their own unless they are an admin. A signed-in tab's
 * desktop check follows that person's own preferences (mockNotifyPeople).
 */
import type {
  DesktopAlert,
  DesktopRouting,
  HeldChannel,
  HeldNotifications,
  NotificationEvent,
  PersonRef,
  PushDevice,
  QuietHours,
  ServerEventType,
} from "./api";
import type { MockResponse } from "./mock";

// Types only from ./api: api.ts imports the mock, so its values do not exist
// yet while this module's fixtures are built.
const NOTIFICATION_EVENTS: readonly NotificationEvent[] = [
  "needs_input",
  "review",
  "done",
  "failed",
  "schedule_blocked",
  "pause",
  "spend_alert",
  "bake_off_ready",
  "agent_schedule",
  "agent_waiting",
];
const WEEK_DAYS = 7;

/** A real P-256 point, so a browser in mock mode can subscribe with it. */
const MOCK_VAPID_PUBLIC_KEY =
  "BAMjPcn__WnXSaeSgMktHi-_hQ3RT0sE1LPz74FIYRzHzJdOw918g_sle95_nv5Q7D8PGEh8hixER8eA-BYEwUk";
const DEFAULT_EVENTS: NotificationEvent[] = ["needs_input", "review", "failed", "bake_off_ready", "agent_schedule", "agent_waiting"];

export interface PushMockDeps {
  nowIso(): string;
  minutesAgo(minutes: number): string;
  minutesFromNow(minutes: number): string;
  emit(type: ServerEventType): void;
  makeId(prefix: string): string;
  /** The effective quiet hours (mockSettings). */
  offline(): boolean;
  quietHours(): QuietHours;
  /** The effective desktop routing (mockSettings). */
  desktop(): DesktopRouting;
  /** [ui] notifications: server alerts on. */
  serverAlerts(): boolean;
  /** Names of the configured webhook destinations, for held channels. */
  destinationNames(): string[];
  /** A digest went out for one channel: log it. */
  released(channel: HeldChannel): void;
  /** The signed-in person in the accounts preview, if any. */
  currentUser?(): { id: string; role: string } | null;
  /** An account by id. */
  person?(id: string): PersonRef | undefined;
  /**
   * A signed-in person's desktop answer for a task's event, or null to use
   * the server-wide rule (no account, or no task named).
   */
  personalDesktop?(projectId: string, taskId: string, event: string): DesktopAlert | null;
}

export interface PushMock {
  route(method: string, pathname: string, body: unknown, query?: URLSearchParams): MockResponse | null;
  /** A device's label, for the delivery log fixtures. */
  devices(): PushDevice[];
}

interface StoredDevice extends PushDevice {
  /** The full endpoint; never returned. */
  fullEndpoint: string;
  /** The account that registered it; "" is shared. */
  userId: string;
}

export function createPushMock(deps: PushMockDeps): PushMock {
  const devices: StoredDevice[] = [
    {
      id: "psh_mock_iphone",
      label: "iPhone · Safari",
      endpoint: "https://web.push.apple.com",
      fullEndpoint: "https://web.push.apple.com/QGvq-mock-iphone",
      userId: "usr_ada",
      origin: "https://platform.tail1234.ts.net",
      events: ["needs_input", "review", "failed", "bake_off_ready"],
      projects: [],
      digest: "",
      ignore_quiet_hours: false,
      created_at: deps.minutesAgo(60 * 24 * 12),
      updated_at: deps.minutesAgo(60 * 24 * 2),
      last_success_at: deps.minutesAgo(8),
    },
    {
      id: "psh_mock_laptop",
      label: "Work laptop · Firefox",
      endpoint: "https://updates.push.services.mozilla.com",
      fullEndpoint: "https://updates.push.services.mozilla.com/wpush/v2/mock-laptop",
      userId: "",
      origin: "https://platform.tail1234.ts.net",
      events: ["needs_input", "failed"],
      projects: ["prj_mock_atlas"],
      digest: "1h",
      ignore_quiet_hours: true,
      created_at: deps.minutesAgo(60 * 24 * 30),
      updated_at: deps.minutesAgo(60 * 24 * 6),
      last_success_at: deps.minutesAgo(60 * 50),
      last_error:
        "push service returned 410 Gone: the subscription expired or was removed; it is retried once more, then dropped",
      last_error_at: deps.minutesAgo(60 * 3),
    },
  ];

  // Digests that are building up now; quiet-hours holds are added while it
  // is quiet (see held()).
  let digestHeld: HeldChannel[] = [
    {
      channel: "nightly",
      kind: "webhook",
      label: "nightly",
      count: 5,
      since: deps.minutesAgo(60 * 9),
      release_at: deps.minutesFromNow(60 * 15),
      reason: "digest",
    },
    {
      channel: "psh_mock_laptop",
      kind: "push",
      label: "Work laptop · Firefox",
      count: 2,
      since: deps.minutesAgo(25),
      release_at: deps.minutesFromNow(35),
      reason: "digest",
    },
  ];
  // Released by hand during this quiet spell; cleared when it ends.
  const releasedQuiet = new Set<string>();

  const me = () => deps.currentUser?.() ?? null;
  const ownerOf = (userId: string): PersonRef | null =>
    userId ? (deps.person?.(userId) ?? { id: userId, name: userId }) : null;
  /** Like the server: a person manages their own devices, an admin all. */
  const manages = (device: StoredDevice) => {
    const user = me();
    return !user || user.role === "admin" || device.userId === user.id;
  };
  const publicView = (device: StoredDevice): PushDevice => {
    const { fullEndpoint: _hidden, userId, ...rest } = device;
    const user = me();
    return JSON.parse(
      JSON.stringify({
        ...rest,
        owner: ownerOf(userId),
        ...(user && userId === user.id ? { mine: true } : {}),
      }),
    ) as PushDevice;
  };

  function quietNow(): { active: boolean; until?: string } {
    const quiet = deps.quietHours();
    if (!quiet.enabled) return { active: false };
    return quietState(quiet, new Date());
  }

  /** The server's desktop rule: server alerts, project filter, quiet hours. */
  function desktopAlert(projectId: string): DesktopAlert {
    if (!deps.serverAlerts()) return { alert: false, reason: "off" };
    const desktop = deps.desktop();
    if (desktop.projects.length > 0 && !(projectId && desktop.projects.includes(projectId))) {
      return { alert: false, reason: "project" };
    }
    const quiet = quietNow();
    if (quiet.active && !desktop.ignore_quiet_hours) {
      return { alert: false, reason: "quiet_hours", ...(quiet.until ? { quiet_until: quiet.until } : {}) };
    }
    return { alert: true };
  }

  function held(): HeldNotifications {
    const quiet = quietNow();
    if (!quiet.active) releasedQuiet.clear();
    const list = [...digestHeld];
    if (quiet.active) {
      const names = deps.destinationNames();
      // Like the server: quiet-hours holds go out when quiet time ends.
      const releaseAt = quiet.until ?? deps.minutesFromNow(60);
      const quietHeld: HeldChannel[] = [
        {
          channel: "psh_mock_iphone",
          kind: "push",
          label: devices.find((d) => d.id === "psh_mock_iphone")?.label ?? "iPhone",
          count: 1,
          since: deps.minutesAgo(18),
          release_at: releaseAt,
          reason: "quiet_hours",
        },
        ...(names.includes("default")
          ? [
              {
                channel: "default",
                kind: "webhook" as const,
                label: "default",
                count: 4,
                since: deps.minutesAgo(52),
                release_at: releaseAt,
                reason: "quiet_hours" as const,
              },
            ]
          : []),
      ];
      list.push(...quietHeld.filter((item) => !releasedQuiet.has(item.channel)));
    }
    // A removed device or destination holds nothing; a push channel names
    // its owner.
    const names = deps.destinationNames();
    return {
      quiet,
      held: list
        .filter((item) =>
          item.kind === "webhook" ? names.includes(item.channel) : devices.some((d) => d.id === item.channel),
        )
        .map((item) => {
          const owner = item.kind === "push" ? ownerOf(devices.find((d) => d.id === item.channel)?.userId ?? "") : null;
          return owner ? { ...item, owner } : item;
        }),
    };
  }

  function parseEvents(raw: unknown): NotificationEvent[] {
    if (!Array.isArray(raw)) throw new Invalid("events must be a list");
    const list = raw.map((event) => String(event).trim().toLowerCase()).filter(Boolean);
    const unknown = list.find((event) => !(NOTIFICATION_EVENTS as readonly string[]).includes(event));
    if (unknown) {
      throw new Invalid(`events: unknown event "${unknown}" (allowed: ${NOTIFICATION_EVENTS.join(", ")})`);
    }
    return list.length
      ? NOTIFICATION_EVENTS.filter((event) => list.includes(event))
      : [...NOTIFICATION_EVENTS];
  }

  function applyRouting(device: StoredDevice, input: Record<string, unknown>): void {
    if (input.label !== undefined) {
      const label = typeof input.label === "string" ? input.label.trim() : "";
      if (label.length > 80) throw new Invalid("label: at most 80 characters");
      device.label = label || device.label;
    }
    if (input.events !== undefined) device.events = parseEvents(input.events);
    if (input.projects !== undefined) {
      if (!Array.isArray(input.projects)) throw new Invalid("projects must be a list");
      device.projects = [...new Set(input.projects.map((id) => String(id).trim()).filter(Boolean))];
    }
    if (input.digest !== undefined) device.digest = parseDigest(input.digest);
    if (input.ignore_quiet_hours !== undefined) device.ignore_quiet_hours = input.ignore_quiet_hours === true;
  }

  function subscribe(body: unknown): MockResponse {
    const input = object(body);
    const endpoint = typeof input.endpoint === "string" ? input.endpoint.trim() : "";
    const keys = object(input.keys);
    if (!endpoint) return fail(400, "invalid_input", "endpoint is required");
    let host: string;
    try {
      const url = new URL(endpoint);
      if (url.protocol !== "https:") return fail(400, "invalid_input", "endpoint must be an https URL");
      host = `${url.protocol}//${url.host}`;
    } catch {
      return fail(400, "invalid_input", "endpoint: not a valid URL");
    }
    if (typeof keys.p256dh !== "string" || typeof keys.auth !== "string" || !keys.p256dh || !keys.auth) {
      return fail(400, "invalid_input", "keys.p256dh and keys.auth are required");
    }
    const now = deps.nowIso();
    const userId = me()?.id ?? "";
    let existing = devices.find((d) => d.fullEndpoint === endpoint);
    if (existing && existing.userId !== userId && !manages(existing)) {
      // Another person signed in on this browser: their device starts fresh.
      devices.splice(devices.indexOf(existing), 1);
      existing = undefined;
    }
    try {
      if (existing) {
        applyRouting(existing, input);
        existing.updated_at = now;
        deps.emit("settings.updated");
        return { status: 200, body: publicView(existing) };
      }
      // A renewal names the device it replaces: its name and routing carry
      // over and it is removed, as the server does.
      const replaces = typeof input.replaces === "string" ? input.replaces.trim() : "";
      const found = replaces
        ? devices.find((d) => d.id === replaces || d.fullEndpoint === replaces)
        : undefined;
      const replaced = found && manages(found) ? found : undefined;
      const device: StoredDevice = {
        id: deps.makeId("psh"),
        label: replaced?.label ?? "Browser",
        endpoint: host,
        fullEndpoint: endpoint,
        userId,
        origin: typeof window === "undefined" ? undefined : window.location.origin,
        events: replaced ? [...replaced.events] : [...DEFAULT_EVENTS],
        projects: replaced ? [...replaced.projects] : [],
        digest: replaced?.digest ?? "",
        ignore_quiet_hours: replaced?.ignore_quiet_hours ?? false,
        created_at: now,
        updated_at: now,
      };
      applyRouting(device, input);
      if (replaced) devices.splice(devices.indexOf(replaced), 1);
      devices.push(device);
      deps.emit("settings.updated");
      return { status: 201, body: publicView(device) };
    } catch (error) {
      if (error instanceof Invalid) return fail(400, "invalid_input", error.message);
      throw error;
    }
  }

  return {
    devices: () => devices.map(publicView),
    route(method, pathname, body, query) {
      if (method === "GET" && pathname === "/api/push") {
        return {
          status: 200,
          body: { offline: deps.offline(), public_key: MOCK_VAPID_PUBLIC_KEY, devices: devices.map(publicView) },
        };
      }
      if (method === "POST" && pathname === "/api/push/devices") return subscribe(body);

      const match = pathname.match(/^\/api\/push\/devices\/([^/]+)(\/test)?$/);
      if (match) {
        const id = decodeURIComponent(match[1]);
        const device = devices.find((d) => d.id === id);
        if (!device || !manages(device)) return fail(404, "not_found", `not found: push device ${id}`);
        if (match[2]) {
          if (method !== "POST") return null;
          if (device.last_error) {
            return {
              status: 200,
              body: {
                ok: false,
                status: 410,
                error: "push service returned 410 Gone: the subscription expired or was removed",
                destination: device.id,
              },
            };
          }
          device.last_success_at = deps.nowIso();
          return { status: 200, body: { ok: true, status: 201, destination: device.id } };
        }
        if (method === "PATCH") {
          try {
            applyRouting(device, object(body));
          } catch (error) {
            if (error instanceof Invalid) return fail(400, "invalid_input", error.message);
            throw error;
          }
          device.updated_at = deps.nowIso();
          deps.emit("settings.updated");
          return { status: 200, body: publicView(device) };
        }
        if (method === "DELETE") {
          devices.splice(devices.indexOf(device), 1);
          digestHeld = digestHeld.filter((item) => item.channel !== id);
          deps.emit("settings.updated");
          return { status: 204, body: null };
        }
        return null;
      }

      if (method === "GET" && pathname === "/api/notifications/held") {
        return { status: 200, body: held() };
      }
      if (method === "GET" && pathname === "/api/notifications/desktop") {
        const projectId = (query?.get("project_id") ?? "").trim();
        const taskId = (query?.get("task_id") ?? "").trim();
        const event = (query?.get("event") ?? "").trim();
        const personal = deps.personalDesktop?.(projectId, taskId, event) ?? null;
        return { status: 200, body: personal ?? desktopAlert(projectId) };
      }
      if (method === "POST" && pathname === "/api/notifications/held/release") {
        const channel = typeof object(body).channel === "string" ? String(object(body).channel) : "";
        const current = held().held.filter((item) => !channel || item.channel === channel);
        if (channel && current.length === 0) {
          return fail(404, "not_found", `nothing is held for "${channel}"`);
        }
        for (const item of current) {
          if (item.reason === "quiet_hours") releasedQuiet.add(item.channel);
          deps.released(item);
        }
        const releasedChannels = new Set(current.map((item) => item.channel));
        digestHeld = digestHeld.filter((item) => !releasedChannels.has(item.channel));
        deps.emit("settings.updated");
        return {
          status: 200,
          body: { released: current.reduce((sum, item) => sum + item.count, 0) },
        };
      }
      return null;
    },
  };
}

/**
 * Whether quiet hours hold notifications at `now`, read on the configured
 * zone's clock, and when that ends.
 */
export function quietState(quiet: QuietHours, now: Date): { active: boolean; until?: string } {
  const minuteOf = (hhmm: string) => Number(hhmm.slice(0, 2)) * 60 + Number(hhmm.slice(3, 5));
  const zoned = (at: Date) => {
    const parts = new Intl.DateTimeFormat("en-GB", {
      timeZone: quiet.timezone || undefined,
      weekday: "short",
      hour: "2-digit",
      minute: "2-digit",
      hourCycle: "h23",
    }).formatToParts(at);
    const get = (type: string) => parts.find((part) => part.type === type)?.value ?? "";
    return {
      day: get("weekday").toLowerCase().slice(0, 3),
      minute: Number(get("hour")) * 60 + Number(get("minute")),
    };
  };
  const quietAt = (at: Date) => {
    const { day, minute } = zoned(at);
    if ((quiet.all_day as string[]).includes(day)) return true;
    if (!quiet.start || !quiet.end) return false;
    const start = minuteOf(quiet.start);
    const end = minuteOf(quiet.end);
    return start < end ? minute >= start && minute < end : minute >= start || minute < end;
  };
  if (!quietAt(now)) return { active: false };
  // Walk forward a minute at a time (at most a week) to the first loud minute.
  const step = 60_000;
  let at = new Date(Math.floor(now.getTime() / step) * step + step);
  for (let index = 0; index < WEEK_DAYS * 24 * 60; index += 1) {
    if (!quietAt(at)) return { active: true, until: at.toISOString() };
    at = new Date(at.getTime() + step);
  }
  return { active: true };
}

class Invalid extends Error {}

function parseDigest(raw: unknown): string {
  const value = typeof raw === "string" ? raw.trim() : "";
  if (!value) return "";
  const match = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(value);
  if (!match || !(match[1] || match[2] || match[3])) {
    throw new Invalid(`digest "${value}" is not a duration such as 15m or 1h`);
  }
  const seconds = Number(match[1] ?? 0) * 3600 + Number(match[2] ?? 0) * 60 + Number(match[3] ?? 0);
  if (seconds < 300 || seconds > 86_400) throw new Invalid("digest must be between 5m and 24h");
  return value;
}

function object(value: unknown): Record<string, unknown> {
  return value && typeof value === "object" && !Array.isArray(value)
    ? (value as Record<string, unknown>)
    : {};
}

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}
