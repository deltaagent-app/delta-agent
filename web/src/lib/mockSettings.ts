/*
 * Mock of the live settings layer (PATCH /api/settings, POST
 * /api/settings/reset). It mirrors the server: config.toml is a fixed "file"
 * layer, overrides sit on top per key, a value equal to the file drops its
 * override, and destination URLs are write-only. The effective values are
 * written into the shared Settings fixture and destination list in place, so
 * the rest of the mock (queue admission, worktrees, webhook test, delivery
 * log) sees a change at once.
 */
import type {
  DesktopRouting,
  EditableSettingKey,
  EditableSettings,
  ModuleInfo,
  ModuleKey,
  QuietDay,
  QuietHours,
  RuntimeBackend,
  ServerEventType,
  Settings,
  SettingSource,
  TimelineEvent,
  WebhookDestination,
  WebhookFormat,
  WebhookSettingView,
} from "./api";
import type { MockResponse } from "./mock";

// Types only from ./api: api.ts imports the mock, so its values do not exist
// yet while this module's fixtures are built.
const WEBHOOK_FORMATS: readonly WebhookFormat[] = ["slack", "generic", "discord", "teams", "ntfy", "email"];
const QUIET_DAYS: readonly QuietDay[] = ["mon", "tue", "wed", "thu", "fri", "sat", "sun"];

export interface SettingsMockDeps {
  /** Mutated in place with the effective values. */
  settings: Settings;
  /** Mutated in place with the effective destinations. */
  destinations: WebhookDestination[];
  nowIso(): string;
  minutesAgo(minutes: number): string;
  emit(type: ServerEventType): void;
  /** The queue limits changed: re-evaluate queued tasks. */
  queueLimitsChanged(): void;
}

/** config.toml's [notifications.quiet_hours] in the mock. */
const FILE_QUIET_HOURS: QuietHours = {
  enabled: false,
  start: "22:00",
  end: "07:00",
  all_day: [],
  timezone: "",
};

/** config.toml's [notifications.desktop] in the mock. */
const FILE_DESKTOP: DesktopRouting = { projects: [], ignore_quiet_hours: false };

function copyDesktop(d: DesktopRouting): DesktopRouting {
  return { projects: [...d.projects], ignore_quiet_hours: d.ignore_quiet_hours };
}

export interface SettingsMock {
  /** Applies the seeded overrides to the fixture; call once. */
  init(): void;
  /** The effective quiet hours, for the held-notifications mock. */
  quietHours(): QuietHours;
  /** The effective desktop routing, for the desktop-alert mock. */
  desktop(): DesktopRouting;
  /** Extra fields GET /api/settings carries. */
  view(): Pick<Settings, "editable" | "webhook_settings" | "restart_required" | "history" | "modules">;
  /** Whether kind runs and its menu also offers another subscription's models. */
  offersOtherModels(kind: string): boolean;
  /** The modules on globally, in catalogue order. */
  modules(): ModuleKey[];
  /**
   * Makes config.toml a new install's: [modules] lists the starter set, as the
   * server writes it on first start. For the mock's first run (?first-run=1).
   */
  newInstall(): void;
  route(method: string, pathname: string, body: unknown): MockResponse | null;
  /** Records a task-less platform event (platform.paused, …) in the history. */
  log(type: string, payload: Record<string, unknown>): void;
}

type ScalarKey = Exclude<EditableSettingKey, "runtime.backend">;
const BACKEND = "runtime.backend" as const;
const INT_KEYS: ScalarKey[] = [
  "queue.max_concurrent",
  "queue.max_per_repo",
  "storage.retention_days",
  "storage.trim_tool_output_days",
];
/** Whole numbers for which 0 is a value (off); the others start at 1. */
const ZERO_KEYS: ScalarKey[] = ["storage.retention_days", "storage.trim_tool_output_days"];
const SCALAR_KEYS: ScalarKey[] = [
  "queue.max_concurrent",
  "queue.max_per_repo",
  "git.worktrees",
  "network.offline",
  "pricing.refresh",
  "updates.check",
  "ui.notifications",
  "storage.retention_days",
  "storage.trim_tool_output_days",
];
const WEBHOOKS = "notifications.webhooks";
const QUIET = "notifications.quiet_hours";
const PUBLIC_URL = "notifications.public_url";
const DESKTOP = "notifications.desktop";
const AGENTS = "agents.allowed";
const OTHER_MODELS = "agents.other_models";
const OTHER_MODEL_AGENTS = ["claude", "codex"];
const MODULES = "modules.enabled";
const BUILTIN_AGENTS = ["claude", "codex", "opencode", "agy"];

/** The server's module catalogue (internal/modules), in display order. */
export const MOCK_MODULES: ModuleInfo[] = [
  {
    key: "issues",
    label: "Issues",
    description: "A backlog of work items that outlive their tasks: triage, the board, and sync with GitHub, GitLab, Linear or Jira Cloud.",
    agents: "Agents are told the issue a task works on and how to file follow-up work as a delta-agent:issue block.",
  },
  {
    key: "fleet",
    label: "Subtasks",
    description: "Parts of a task that its agent hands to runs of their own, followed under Subtasks on the task page.",
    agents: "Agents are told how to hand work to a subtask; subtask blocks start work.",
  },
  {
    key: "library",
    label: "Library",
    description: "Skills, memories, rubrics, checks and learnings that shape what agents know before they start.",
    agents: "Pinned memories, the skills and memories a brief picks and the settings a schedule or trigger keeps are composed into the context.",
  },
  {
    key: "artifacts",
    label: "Artifacts",
    description: "Deliverables agents publish as pages, documents, slide decks, boards or images, and briefs that reference them.",
    agents: "Every task is taught how to publish an artifact, and the type guides are written to its folder.",
  },
  {
    key: "bake_offs",
    label: "Bake-offs",
    description: "Send one brief to two or three agent configurations and keep the best result.",
  },
  {
    key: "automations",
    label: "Automations",
    description: "Schedules and inbound triggers that start tasks without you. While off, they do not fire.",
  },
  {
    key: "connections",
    label: "Connections & secrets",
    description: "MCP servers and APIs connected to agents, and the project's shared secrets.",
    agents: "Connections are loaded into each run and listed in its context, with the names of the project's secrets.",
  },
  {
    key: "git_review",
    label: "Git review",
    description: "The Branches and Pull requests pages, and opening a pull or merge request from a task.",
    starter: true,
  },
  {
    key: "insights",
    label: "Insights",
    description: "Cost, throughput and agent comparisons over time.",
  },
];
const MODULE_KEYS = MOCK_MODULES.map((module) => module.key);

/** A project's effective modules: the global set with its own switches. */
export function mockEnabledModules(
  global: ModuleKey[],
  switches: Partial<Record<ModuleKey, boolean>> | undefined,
): ModuleKey[] {
  return MODULE_KEYS.filter((key) => {
    const own = switches?.[key];
    return own === undefined ? global.includes(key) : own;
  });
}
const RESTART_REQUIRED = [
  "server.addr",
  "server.token",
  "server.allowed_hosts",
  "server.allowed_origins",
  "herdr.session",
  "runtime.host_socket",
  "storage.data_dir",
];
const EVENTS = ["needs_input", "review", "done", "failed", "schedule_blocked", "pause", "spend_alert", "bake_off_ready", "agent_schedule", "agent_waiting"];
const NAME_RE = /^[a-z0-9][a-z0-9_-]{0,39}$/;
const EDITABLE_LIST = [BACKEND, ...SCALAR_KEYS, AGENTS, OTHER_MODELS, MODULES, WEBHOOKS, QUIET, DESKTOP, PUBLIC_URL].join(", ");
const TIME_RE = /^([01]\d|2[0-3]):[0-5]\d$/;

interface FileDestination {
  name: string;
  url: string;
  format: WebhookFormat;
  events: string[];
  projects: string[];
  digest: string;
  ignore_quiet_hours: boolean;
  legacy: boolean;
}

interface DestinationOverride {
  removed?: boolean;
  url?: string;
  format?: WebhookFormat;
  events?: string[];
  projects?: string[];
  digest?: string;
  ignore_quiet_hours?: boolean;
}

/** The secret URL behind a fixture's redacted endpoint, per format. */
function fixtureUrl(d: WebhookDestination): string {
  const base = d.endpoint.replace(/\/…$/, "");
  if (d.format === "email") return `${base}?from=platform@example.com&to=me@example.com`;
  return `${base}/hooks/${d.name}-secret`;
}

function asFormat(value: string | undefined): WebhookFormat {
  return (WEBHOOK_FORMATS as readonly string[]).includes(value ?? "") ? (value as WebhookFormat) : "slack";
}

type Scalars = Record<ScalarKey, number | boolean>;

class Invalid extends Error {
  constructor(
    message: string,
    readonly status = 400,
    readonly code = "invalid_input",
  ) {
    super(message);
  }
}

export function createSettingsMock(deps: SettingsMockDeps): SettingsMock {
  const fileScalars: Scalars = {
    "queue.max_concurrent": deps.settings.max_concurrent ?? 4,
    "queue.max_per_repo": deps.settings.max_per_repo ?? 2,
    "git.worktrees": deps.settings.worktrees_enabled ?? false,
    "network.offline": false,
    "pricing.refresh": true,
    "updates.check": false,
    "ui.notifications": deps.settings.notifications ?? true,
    "storage.retention_days": 0,
    "storage.trim_tool_output_days": 0,
  };
  const fileBackend: RuntimeBackend = deps.settings.runtime_backend ?? "herdr";
  let backendOverride: RuntimeBackend | null = null;
  // config.toml's destinations; the URLs never leave this module.
  const fileDestinations: FileDestination[] = deps.destinations.map((d) => ({
    name: d.name,
    url: fixtureUrl(d),
    format: asFormat(d.format),
    events: [...d.events],
    projects: [...(d.projects ?? [])],
    digest: d.digest ?? "",
    ignore_quiet_hours: d.ignore_quiet_hours ?? false,
    legacy: d.legacy,
  }));

  let quietOverride: QuietHours | null = null;
  let desktopOverride: DesktopRouting | null = null;
  const filePublicUrl = "";
  let publicUrlOverride: string | null = null;

  // config.toml's [agents] allowed and default.
  const fileAgents = [...deps.settings.allowed_agents];
  const fileDefaultAgent = deps.settings.default_agent;
  let agentsOverride: string[] | null = null;
  // config.toml lists no [agents] other_models: each app offers its own only.
  let otherModelsOverride: string[] | null = null;

  // config.toml without [modules]: an upgraded install with every module on.
  // newInstall() swaps in the starter set a new install's file lists.
  const fileModules: ModuleKey[] = [...MODULE_KEYS];
  let modulesOverride: ModuleKey[] | null = null;

  let scalarOverrides = new Map<ScalarKey, number | boolean>();
  let destinationOverrides = new Map<string, DestinationOverride>();
  const updated = new Map<string, string>();
  const history: TimelineEvent[] = [];
  let eventId = 900;

  function effectiveScalars(overrides = scalarOverrides): Scalars {
    const out = { ...fileScalars };
    for (const [key, value] of overrides) out[key] = value;
    return out;
  }

  function effectiveDestinations(overrides = destinationOverrides): FileDestination[] {
    const out: FileDestination[] = [];
    for (const file of fileDestinations) {
      const ov = overrides.get(file.name);
      if (ov?.removed) continue;
      out.push(ov ? { ...file, ...withoutRemoved(ov) } : file);
    }
    const added = [...overrides.keys()]
      .filter((name) => !fileDestinations.some((f) => f.name === name))
      .sort();
    for (const name of added) {
      const ov = overrides.get(name)!;
      if (ov.removed || !ov.url) continue;
      out.push({
        name,
        url: ov.url,
        format: ov.format ?? "slack",
        events: ov.events ?? [...EVENTS],
        projects: ov.projects ?? [],
        digest: ov.digest ?? "",
        ignore_quiet_hours: ov.ignore_quiet_hours ?? false,
        legacy: false,
      });
    }
    return out;
  }

  function effectiveAgents(override = agentsOverride): string[] {
    return [...(override ?? fileAgents)];
  }

  function effectiveModules(override = modulesOverride): ModuleKey[] {
    return [...(override ?? fileModules)];
  }

  function effectiveBackend(): RuntimeBackend {
    return backendOverride ?? fileBackend;
  }

  function publish(): void {
    const agents = effectiveAgents();
    deps.settings.allowed_agents = agents;
    deps.settings.default_agent = agents.includes(fileDefaultAgent)
      ? fileDefaultAgent
      : agents[0] ?? fileDefaultAgent;
    deps.settings.runtime_backend = effectiveBackend();
    if (effectiveBackend() === "direct") {
      deps.settings.host_socket = `${deps.settings.data_dir}/host.sock`;
    } else {
      delete deps.settings.host_socket;
    }
    const s = effectiveScalars();
    deps.settings.max_concurrent = s["queue.max_concurrent"] as number;
    deps.settings.max_per_repo = s["queue.max_per_repo"] as number;
    deps.settings.worktrees_enabled = s["git.worktrees"] as boolean;
    deps.settings.notifications = s["ui.notifications"] as boolean;
    deps.destinations.splice(0, deps.destinations.length, ...effectiveDestinations().map(view));
    deps.settings.webhook_destinations = deps.destinations;
  }

  function editable(): EditableSettings {
    const s = effectiveScalars();
    const entry = <T extends number | boolean>(key: ScalarKey) => ({
      value: s[key] as T,
      file_value: fileScalars[key] as T,
      source: (scalarOverrides.has(key) ? "override" : "file") as SettingSource,
      updated_at: scalarOverrides.has(key) ? updated.get(key) : undefined,
    });
    return {
      "queue.max_concurrent": entry<number>("queue.max_concurrent"),
      "queue.max_per_repo": entry<number>("queue.max_per_repo"),
      "git.worktrees": entry<boolean>("git.worktrees"),
      "network.offline": entry<boolean>("network.offline"),
      "pricing.refresh": entry<boolean>("pricing.refresh"),
      "updates.check": entry<boolean>("updates.check"),
      "ui.notifications": entry<boolean>("ui.notifications"),
      "storage.retention_days": entry<number>("storage.retention_days"),
      "storage.trim_tool_output_days": entry<number>("storage.trim_tool_output_days"),
      [AGENTS]: {
        value: effectiveAgents(),
        file_value: [...fileAgents],
        source: agentsOverride ? "override" : "file",
        updated_at: agentsOverride ? updated.get(AGENTS) : undefined,
      },
      [OTHER_MODELS]: {
        value: [...(otherModelsOverride ?? [])],
        file_value: [],
        source: otherModelsOverride ? "override" : "file",
        updated_at: otherModelsOverride ? updated.get(OTHER_MODELS) : undefined,
      },
      [MODULES]: {
        value: effectiveModules(),
        file_value: [...fileModules],
        source: modulesOverride ? "override" : "file",
        updated_at: modulesOverride ? updated.get(MODULES) : undefined,
      },
      [BACKEND]: {
        value: effectiveBackend(),
        file_value: fileBackend,
        source: backendOverride ? "override" : "file",
        updated_at: backendOverride ? updated.get(BACKEND) : undefined,
      },
      [QUIET]: {
        value: { ...(quietOverride ?? FILE_QUIET_HOURS), all_day: [...(quietOverride ?? FILE_QUIET_HOURS).all_day] },
        file_value: { ...FILE_QUIET_HOURS, all_day: [...FILE_QUIET_HOURS.all_day] },
        source: quietOverride ? "override" : "file",
        updated_at: quietOverride ? updated.get(QUIET) : undefined,
      },
      [DESKTOP]: {
        value: copyDesktop(desktopOverride ?? FILE_DESKTOP),
        file_value: copyDesktop(FILE_DESKTOP),
        source: desktopOverride ? "override" : "file",
        updated_at: desktopOverride ? updated.get(DESKTOP) : undefined,
      },
      [PUBLIC_URL]: {
        value: publicUrlOverride ?? filePublicUrl,
        file_value: filePublicUrl,
        source: publicUrlOverride !== null ? "override" : "file",
        updated_at: publicUrlOverride !== null ? updated.get(PUBLIC_URL) : undefined,
      },
    };
  }

  /** Validates notifications.quiet_hours; null when it equals config.toml's. */
  function parseQuietHours(raw: unknown): QuietHours | null {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      throw new Invalid(`${QUIET} must be an object {enabled, start, end, all_day, timezone}`);
    }
    const q = raw as Record<string, unknown>;
    const enabled = q.enabled === true;
    const start = typeof q.start === "string" ? q.start.trim() : "";
    const end = typeof q.end === "string" ? q.end.trim() : "";
    if ((start === "") !== (end === "")) throw new Invalid(`${QUIET}: give both start and end, or neither`);
    if (start && !TIME_RE.test(start)) throw new Invalid(`${QUIET}: start "${start}" must be HH:MM`);
    if (end && !TIME_RE.test(end)) throw new Invalid(`${QUIET}: end "${end}" must be HH:MM`);
    if (start && start === end) throw new Invalid(`${QUIET}: start and end are the same time`);
    const days = Array.isArray(q.all_day) ? q.all_day.map((d) => String(d).trim().toLowerCase()) : [];
    const unknown = days.find((d) => !(QUIET_DAYS as readonly string[]).includes(d));
    if (unknown) throw new Invalid(`${QUIET}: all_day: unknown day "${unknown}" (use ${QUIET_DAYS.join(", ")})`);
    const allDay = QUIET_DAYS.filter((d) => days.includes(d));
    if (allDay.length === QUIET_DAYS.length) {
      throw new Invalid(`${QUIET}: all_day cannot be every day; turn quiet hours off instead`);
    }
    if (enabled && !start && allDay.length === 0) {
      throw new Invalid(`${QUIET}: give a start and end time or at least one quiet day`);
    }
    const timezone = typeof q.timezone === "string" ? q.timezone.trim() : "";
    if (timezone) {
      try {
        new Intl.DateTimeFormat("en", { timeZone: timezone });
      } catch {
        throw new Invalid(`${QUIET}: unknown time zone "${timezone}"`);
      }
    }
    const value: QuietHours = { enabled, start, end, all_day: allDay, timezone };
    return JSON.stringify(value) === JSON.stringify(FILE_QUIET_HOURS) ? null : value;
  }

  /** Validates notifications.desktop; null when it equals config.toml's. */
  function parseDesktop(raw: unknown): DesktopRouting | null {
    if (!raw || typeof raw !== "object" || Array.isArray(raw)) {
      throw new Invalid(`${DESKTOP} must be {projects, ignore_quiet_hours}`);
    }
    const d = raw as Record<string, unknown>;
    if (d.projects !== undefined && !Array.isArray(d.projects)) throw new Invalid(`${DESKTOP}: projects must be a list`);
    const projects = [...new Set(((d.projects as unknown[]) ?? []).map((id) => String(id).trim()).filter(Boolean))];
    const value: DesktopRouting = { projects, ignore_quiet_hours: d.ignore_quiet_hours === true };
    return JSON.stringify(value) === JSON.stringify(FILE_DESKTOP) ? null : value;
  }

  /** Validates notifications.public_url; null when it equals config.toml's. */
  function parsePublicUrl(raw: unknown): string | null {
    if (typeof raw !== "string") throw new Invalid(`${PUBLIC_URL} must be a string`);
    let value = raw.trim().replace(/\/+$/, "");
    if (value) {
      let parsed: URL;
      try {
        parsed = new URL(value);
      } catch {
        throw new Invalid(`${PUBLIC_URL}: not a valid URL`);
      }
      if (parsed.protocol !== "http:" && parsed.protocol !== "https:") {
        throw new Invalid(`${PUBLIC_URL}: must use http or https`);
      }
      if ((parsed.pathname && parsed.pathname !== "/") || parsed.search || parsed.hash) {
        throw new Invalid(`${PUBLIC_URL}: give an origin only (scheme, host and port), no path`);
      }
      value = parsed.origin;
    }
    return value === filePublicUrl ? null : value;
  }

  function webhookSettings(): WebhookSettingView[] {
    const out: WebhookSettingView[] = [];
    for (const dest of effectiveDestinations()) {
      const file = fileDestinations.find((f) => f.name === dest.name);
      const overridden = destinationOverrides.has(dest.name);
      out.push({
        ...view(dest),
        source: overridden ? "override" : "file",
        in_file: Boolean(file),
        removed: false,
        file: overridden && file ? view(file) : undefined,
        updated_at: overridden ? updated.get(`${WEBHOOKS}.${dest.name}`) : undefined,
      });
    }
    for (const file of fileDestinations) {
      if (!destinationOverrides.get(file.name)?.removed) continue;
      out.push({
        ...view(file),
        source: "override",
        in_file: true,
        removed: true,
        file: view(file),
        updated_at: updated.get(`${WEBHOOKS}.${file.name}`),
      });
    }
    return out;
  }

  function record(key: string, action: string, payload: Record<string, unknown>): void {
    eventId += 1;
    history.unshift({
      id: eventId,
      type: "settings.changed",
      payload: { key, action, ...payload },
      created_at: deps.nowIso(),
    });
    history.splice(20);
  }

  function parseScalar(key: ScalarKey, raw: unknown): number | boolean {
    if (raw === null) {
      throw new Invalid(`${key}: null is not a value; POST /api/settings/reset returns a setting to config.toml`);
    }
    if (INT_KEYS.includes(key)) {
      if (typeof raw !== "number" || !Number.isInteger(raw)) throw new Invalid(`${key} must be a whole number`);
      if (ZERO_KEYS.includes(key) && raw < 0) throw new Invalid(`${key} must be >= 0`);
      if (!ZERO_KEYS.includes(key) && raw < 1) throw new Invalid(`${key} must be >= 1`);
      return raw;
    }
    if (typeof raw !== "boolean") throw new Invalid(`${key} must be true or false`);
    return raw;
  }

  /** Validates an agents.allowed list; null when it names the file's kinds. */
  function parseAgents(raw: unknown): string[] | null {
    if (raw === null) {
      throw new Invalid(`${AGENTS}: null is not a value; POST /api/settings/reset returns a setting to config.toml`);
    }
    if (!Array.isArray(raw) || raw.some((kind) => typeof kind !== "string")) {
      throw new Invalid(`${AGENTS} must be a list of agent kinds`);
    }
    const kinds = (raw as string[]).map((kind) => kind.trim());
    kinds.forEach((kind, index) => {
      if (!kind) throw new Invalid(`${AGENTS}: an agent kind cannot be empty`);
      if (kinds.indexOf(kind) !== index) throw new Invalid(`${AGENTS}: "${kind}" is listed twice`);
      if (!BUILTIN_AGENTS.includes(kind) && !fileAgents.includes(kind)) {
        throw new Invalid(`${AGENTS}: unknown agent platform "${kind}" (choose from ${BUILTIN_AGENTS.join(", ")})`);
      }
    });
    const same = kinds.length === fileAgents.length && kinds.every((kind) => fileAgents.includes(kind));
    return same ? null : kinds;
  }

  /** Validates an agents.other_models list; null when every switch is off, as in the file. */
  function parseOtherModels(raw: unknown): string[] | null {
    if (!Array.isArray(raw)) throw new Invalid(`${OTHER_MODELS} must be a list of agent kinds`);
    const unknown = raw.find((kind) => !OTHER_MODEL_AGENTS.includes(kind));
    if (unknown !== undefined) {
      throw new Invalid(`${OTHER_MODELS}: "${unknown}" cannot run another subscription's models (choose from ${OTHER_MODEL_AGENTS.join(", ")})`);
    }
    const kinds = OTHER_MODEL_AGENTS.filter((kind) => raw.includes(kind));
    return kinds.length ? kinds : null;
  }

  /** Validates a modules.enabled list; null when it names the file's set. */
  function parseModules(raw: unknown): ModuleKey[] | null {
    if (raw === null) {
      throw new Invalid(`${MODULES}: null is not a value; POST /api/settings/reset returns a setting to config.toml`);
    }
    if (!Array.isArray(raw) || raw.some((key) => typeof key !== "string")) {
      throw new Invalid(`${MODULES} must be a list of module keys`);
    }
    const keys = (raw as string[]).map((key) => key.trim()).filter(Boolean);
    const unknown = keys.find((key) => !MODULE_KEYS.includes(key as ModuleKey));
    if (unknown) {
      throw new Invalid(`${MODULES}: unknown module "${unknown}" (choose from ${MODULE_KEYS.join(", ")})`);
    }
    const ordered = MODULE_KEYS.filter((key) => keys.includes(key));
    const same = ordered.length === fileModules.length && ordered.every((key) => fileModules.includes(key));
    return same ? null : ordered;
  }

  function refuseKey(key: string): never {
    if (RESTART_REQUIRED.includes(key)) {
      throw new Invalid(`${key} is read at start-up and cannot change live; edit config.toml and restart the server`);
    }
    throw new Invalid(`"${key}" is not a live setting (editable: ${EDITABLE_LIST})`);
  }

  function applyWebhookPatches(raw: unknown, next: Map<string, DestinationOverride>): void {
    if (!Array.isArray(raw)) {
      throw new Invalid(`${WEBHOOKS} must be a list of {name, url?, format?, events?, remove?}`);
    }
    if (raw.length === 0) throw new Invalid(`${WEBHOOKS}: no destinations given`);
    const seen = new Set<string>();
    for (const item of raw) {
      const p = (item && typeof item === "object" ? item : {}) as Record<string, unknown>;
      const name = typeof p.name === "string" ? p.name.trim() : "";
      if (!name) throw new Invalid(`${WEBHOOKS}: name is required`);
      if (seen.has(name)) throw new Invalid(`${WEBHOOKS}: "${name}" is listed twice`);
      seen.add(name);
      const file = fileDestinations.find((f) => f.name === name);
      const current = effectiveDestinations(next).find((d) => d.name === name);
      if (p.remove === true) {
        if (!current) throw new Invalid(`webhook destination "${name}"`, 404, "not_found");
        if (file) next.set(name, { removed: true });
        else next.delete(name);
        continue;
      }
      if (!NAME_RE.test(name)) {
        throw new Invalid(
          `notifications.webhooks: name "${name}" must be a lower-case slug (a-z, 0-9, - and _, at most 40)`,
        );
      }
      const base = current ?? file;
      let url = base?.url;
      if (p.url !== undefined) {
        url = typeof p.url === "string" ? p.url.trim() : "";
        if (!url) throw new Invalid(`${WEBHOOKS} (${name}): url cannot be empty; remove the destination instead`);
        let parsed: URL;
        try {
          parsed = new URL(url);
        } catch {
          throw new Invalid(`${WEBHOOKS} (${name}): url: not a valid URL`);
        }
        if (!parsed.host) throw new Invalid(`${WEBHOOKS} (${name}): url: has no host`);
      }
      if (!url) throw new Invalid(`${WEBHOOKS} (${name}): url is required for a new destination`);
      let format: WebhookFormat = base?.format ?? "slack";
      if (p.format !== undefined) {
        const f = typeof p.format === "string" ? p.format.trim().toLowerCase() : "";
        if (f !== "" && !(WEBHOOK_FORMATS as readonly string[]).includes(f)) {
          throw new Invalid(
            `${WEBHOOKS} (${name}): format: "${String(p.format)}" must be one of ${WEBHOOK_FORMATS.join(", ")}`,
          );
        }
        format = f ? (f as WebhookFormat) : "slack";
      }
      checkUrlForFormat(name, url, format);
      let projects = base?.projects ?? [];
      if (p.projects !== undefined) {
        if (!Array.isArray(p.projects)) throw new Invalid(`${WEBHOOKS} (${name}): projects must be a list`);
        projects = [...new Set(p.projects.map((id) => String(id).trim()).filter(Boolean))];
      }
      let digest = base?.digest ?? "";
      if (p.digest !== undefined) digest = parseDigest(`${WEBHOOKS} (${name})`, p.digest);
      let ignoreQuiet = base?.ignore_quiet_hours ?? false;
      if (p.ignore_quiet_hours !== undefined) ignoreQuiet = p.ignore_quiet_hours === true;
      let events = base?.events ?? [...EVENTS];
      if (p.events !== undefined) {
        if (!Array.isArray(p.events)) throw new Invalid(`${WEBHOOKS} (${name}): events must be a list`);
        const list = p.events.map((e) => String(e).trim().toLowerCase()).filter(Boolean);
        const unknown = list.find((e) => !EVENTS.includes(e));
        if (unknown) {
          throw new Invalid(`${WEBHOOKS} (${name}): events: unknown event "${unknown}" (allowed: ${EVENTS.join(", ")})`);
        }
        events = list.length ? EVENTS.filter((e) => list.includes(e)) : [...EVENTS];
      }
      const same =
        file &&
        file.url === url &&
        file.format === format &&
        file.events.join() === events.join() &&
        file.projects.join() === projects.join() &&
        file.digest === digest &&
        file.ignore_quiet_hours === ignoreQuiet;
      if (same) next.delete(name);
      else next.set(name, { url, format, events, projects, digest, ignore_quiet_hours: ignoreQuiet });
    }
  }

  function change(
    action: "set" | "reset",
    edit: (
      scalars: Map<ScalarKey, number | boolean>,
      dests: Map<string, DestinationOverride>,
      agents: { override: string[] | null; otherModels: string[] | null },
      backend: { override: RuntimeBackend | null },
      notify: { quiet: QuietHours | null; publicUrl: string | null; desktop: DesktopRouting | null },
      modules: { override: ModuleKey[] | null },
    ) => void,
  ): MockResponse {
    const nextScalars = new Map(scalarOverrides);
    const nextDests = new Map([...destinationOverrides].map(([k, v]) => [k, { ...v }]));
    const nextAgents = { override: agentsOverride ? [...agentsOverride] : null, otherModels: otherModelsOverride };
    const nextBackend = { override: backendOverride };
    const nextNotify = { quiet: quietOverride, publicUrl: publicUrlOverride, desktop: desktopOverride };
    const nextModules = { override: modulesOverride ? [...modulesOverride] : null };
    const beforeBackend = effectiveBackend();
    try {
      edit(nextScalars, nextDests, nextAgents, nextBackend, nextNotify, nextModules);
    } catch (err) {
      if (err instanceof Invalid) return fail(err.status, err.code, err.message);
      throw err;
    }
    const before = effectiveScalars();
    const beforeDests = effectiveDestinations();
    const after = effectiveScalars(nextScalars);
    const afterDests = effectiveDestinations(nextDests);
    const stamp = deps.nowIso();

    for (const key of SCALAR_KEYS) {
      const had = scalarOverrides.has(key);
      const has = nextScalars.has(key);
      if (had === has && scalarOverrides.get(key) === nextScalars.get(key)) continue;
      record(key, action, { source: has ? "override" : "file", from: before[key], to: after[key] });
      if (has) updated.set(key, stamp);
      else updated.delete(key);
    }
    if (JSON.stringify(agentsOverride) !== JSON.stringify(nextAgents.override)) {
      record(AGENTS, action, {
        source: nextAgents.override ? "override" : "file",
        from: effectiveAgents(),
        to: effectiveAgents(nextAgents.override),
      });
      if (nextAgents.override) updated.set(AGENTS, stamp);
      else updated.delete(AGENTS);
    }
    if (JSON.stringify(otherModelsOverride) !== JSON.stringify(nextAgents.otherModels)) {
      record(OTHER_MODELS, action, {
        source: nextAgents.otherModels ? "override" : "file",
        from: otherModelsOverride ?? [],
        to: nextAgents.otherModels ?? [],
      });
      if (nextAgents.otherModels) updated.set(OTHER_MODELS, stamp);
      else updated.delete(OTHER_MODELS);
    }
    if (JSON.stringify(modulesOverride) !== JSON.stringify(nextModules.override)) {
      record(MODULES, action, {
        source: nextModules.override ? "override" : "file",
        from: effectiveModules(),
        to: effectiveModules(nextModules.override),
      });
      if (nextModules.override) updated.set(MODULES, stamp);
      else updated.delete(MODULES);
    }
    const afterBackend = nextBackend.override ?? fileBackend;
    if (afterBackend !== beforeBackend) {
      record(BACKEND, action, {
        source: nextBackend.override ? "override" : "file",
        from: beforeBackend,
        to: afterBackend,
      });
      if (nextBackend.override) updated.set(BACKEND, stamp);
      else updated.delete(BACKEND);
    }
    if (JSON.stringify(quietOverride) !== JSON.stringify(nextNotify.quiet)) {
      record(QUIET, action, {
        source: nextNotify.quiet ? "override" : "file",
        from: quietOverride ?? FILE_QUIET_HOURS,
        to: nextNotify.quiet ?? FILE_QUIET_HOURS,
      });
      if (nextNotify.quiet) updated.set(QUIET, stamp);
      else updated.delete(QUIET);
    }
    if (JSON.stringify(desktopOverride) !== JSON.stringify(nextNotify.desktop)) {
      record(DESKTOP, action, {
        source: nextNotify.desktop ? "override" : "file",
        from: desktopOverride ?? FILE_DESKTOP,
        to: nextNotify.desktop ?? FILE_DESKTOP,
      });
      if (nextNotify.desktop) updated.set(DESKTOP, stamp);
      else updated.delete(DESKTOP);
    }
    if (publicUrlOverride !== nextNotify.publicUrl) {
      record(PUBLIC_URL, action, {
        source: nextNotify.publicUrl !== null ? "override" : "file",
        from: publicUrlOverride ?? filePublicUrl,
        to: nextNotify.publicUrl ?? filePublicUrl,
      });
      if (nextNotify.publicUrl !== null) updated.set(PUBLIC_URL, stamp);
      else updated.delete(PUBLIC_URL);
    }
    const names = new Set([...destinationOverrides.keys(), ...nextDests.keys()]);
    for (const name of [...names].sort()) {
      const a = JSON.stringify(destinationOverrides.get(name) ?? null);
      const b = JSON.stringify(nextDests.get(name) ?? null);
      if (a === b) continue;
      const key = `${WEBHOOKS}.${name}`;
      const from = beforeDests.find((d) => d.name === name);
      const to = afterDests.find((d) => d.name === name);
      const inFile = fileDestinations.some((f) => f.name === name);
      let kind: string = action;
      if (from && !to && action !== "reset") kind = "remove";
      if (!inFile && !from) kind = "add";
      record(key, kind, {
        source: nextDests.has(name) ? "override" : "file",
        from: from ? view(from) : null,
        to: to ? view(to) : null,
        ...(from && to && from.url !== to.url ? { url_changed: true } : {}),
      });
      if (nextDests.has(name)) updated.set(key, stamp);
      else updated.delete(key);
    }

    const limitsChanged =
      before["queue.max_concurrent"] !== after["queue.max_concurrent"] ||
      before["queue.max_per_repo"] !== after["queue.max_per_repo"];
    scalarOverrides = nextScalars;
    destinationOverrides = nextDests;
    agentsOverride = nextAgents.override;
    otherModelsOverride = nextAgents.otherModels;
    backendOverride = nextBackend.override;
    quietOverride = nextNotify.quiet;
    publicUrlOverride = nextNotify.publicUrl;
    desktopOverride = nextNotify.desktop;
    modulesOverride = nextModules.override;
    publish();
    if (limitsChanged) deps.queueLimitsChanged();
    deps.emit("settings.updated");
    return { status: 200, body: null };
  }

  function patch(body: unknown): MockResponse {
    if (!body || typeof body !== "object" || Array.isArray(body)) {
      return fail(400, "invalid_json", "request body must be a JSON object");
    }
    const entries = Object.entries(body as Record<string, unknown>);
    if (entries.length === 0) return fail(400, "invalid_input", `no settings given (editable: ${EDITABLE_LIST})`);
    return change("set", (scalars, dests, agents, backend, notify, modules) => {
      for (const [key, raw] of entries) {
        if (key === MODULES) {
          modules.override = parseModules(raw);
          continue;
        }
        if (key === QUIET) {
          notify.quiet = parseQuietHours(raw);
          continue;
        }
        if (key === PUBLIC_URL) {
          notify.publicUrl = parsePublicUrl(raw);
          continue;
        }
        if (key === DESKTOP) {
          notify.desktop = parseDesktop(raw);
          continue;
        }
        if (key === BACKEND) {
          if (raw !== "herdr" && raw !== "direct") {
            throw new Invalid(`${BACKEND} must be "herdr" or "direct"`);
          }
          backend.override = raw === fileBackend ? null : raw;
          continue;
        }
        if (key === AGENTS) {
          agents.override = parseAgents(raw);
          continue;
        }
        if (key === OTHER_MODELS) {
          agents.otherModels = parseOtherModels(raw);
          continue;
        }
        if (key === WEBHOOKS) {
          if (raw === null) {
            throw new Invalid(`${key}: null is not a value; POST /api/settings/reset returns a setting to config.toml`);
          }
          applyWebhookPatches(raw, dests);
          continue;
        }
        if (!SCALAR_KEYS.includes(key as ScalarKey)) refuseKey(key);
        const value = parseScalar(key as ScalarKey, raw);
        if (value === fileScalars[key as ScalarKey]) scalars.delete(key as ScalarKey);
        else scalars.set(key as ScalarKey, value);
      }
    });
  }

  function reset(body: unknown): MockResponse {
    const keys = (body as { keys?: unknown } | null)?.keys;
    if (!Array.isArray(keys) || keys.length === 0) {
      return fail(400, "invalid_input", `keys: list the settings to reset (editable: ${EDITABLE_LIST})`);
    }
    return change("reset", (scalars, dests, agents, backend, notify, modules) => {
      for (const raw of keys) {
        const key = String(raw);
        if (key === BACKEND) backend.override = null;
        else if (key === MODULES) modules.override = null;
        else if (key === QUIET) notify.quiet = null;
        else if (key === PUBLIC_URL) notify.publicUrl = null;
        else if (key === DESKTOP) notify.desktop = null;
        else if (SCALAR_KEYS.includes(key as ScalarKey)) scalars.delete(key as ScalarKey);
        else if (key === AGENTS) agents.override = null;
        else if (key === OTHER_MODELS) agents.otherModels = null;
        else if (key === WEBHOOKS) dests.clear();
        else if (key.startsWith(`${WEBHOOKS}.`)) dests.delete(key.slice(WEBHOOKS.length + 1));
        else refuseKey(key);
      }
    });
  }

  return {
    init() {
      // Seed what an operator might have changed: a raised global limit, a
      // tighter "ops" filter and a destination added from the page. The
      // release check stays off unless turned on, as on a real install.
      scalarOverrides.set("queue.max_concurrent", 6);
      updated.set("queue.max_concurrent", deps.minutesAgo(60 * 26));
      destinationOverrides.set("ops", { events: ["needs_input", "review", "failed"] });
      updated.set(`${WEBHOOKS}.ops`, deps.minutesAgo(60 * 5));
      destinationOverrides.set("audit", {
        url: "https://audit.example.net/in/platform-secret",
        format: "generic",
        events: ["done", "failed"],
      });
      updated.set(`${WEBHOOKS}.audit`, deps.minutesAgo(45));
      // An email digest of what finished, sent once a day.
      destinationOverrides.set("nightly", {
        url: "smtps://platform%40example.com:app-password@smtp.example.com:465?from=platform@example.com&to=me@example.com",
        format: "email",
        events: ["done", "failed"],
        projects: [],
        digest: "24h",
        ignore_quiet_hours: false,
      });
      updated.set(`${WEBHOOKS}.nightly`, deps.minutesAgo(60 * 3));
      // Quiet hours on at night and all of Sunday.
      quietOverride = {
        enabled: true,
        start: "22:00",
        end: "07:00",
        all_day: ["sun"],
        timezone: "Europe/Amsterdam",
      };
      updated.set(QUIET, deps.minutesAgo(60 * 50));
      // OpenCode was removed from the page, so it can be added again.
      agentsOverride = fileAgents.filter((kind) => kind !== "opencode");
      updated.set(AGENTS, deps.minutesAgo(30));
      history.push(
        {
          id: 804,
          type: "settings.changed",
          payload: {
            key: AGENTS,
            action: "set",
            source: "override",
            from: [...fileAgents],
            to: [...agentsOverride],
          },
          created_at: deps.minutesAgo(30),
        },
        {
          id: 803,
          type: "settings.changed",
          payload: {
            key: `${WEBHOOKS}.audit`,
            action: "add",
            source: "override",
            from: null,
            to: { name: "audit", endpoint: "https://audit.example.net/…", format: "generic", events: ["done", "failed"], legacy: false },
          },
          created_at: deps.minutesAgo(45),
        },
        {
          id: 802,
          type: "settings.changed",
          payload: { key: `${WEBHOOKS}.ops`, action: "set", source: "override", from: null, to: null },
          created_at: deps.minutesAgo(60 * 5),
        },
        {
          id: 801,
          type: "settings.changed",
          payload: { key: "queue.max_concurrent", action: "set", source: "override", from: 4, to: 6 },
          created_at: deps.minutesAgo(60 * 26),
        },
      );
      const ops = history[2].payload as Record<string, unknown>;
      const opsFile = fileDestinations.find((f) => f.name === "ops");
      if (opsFile) {
        ops.from = view(opsFile);
        ops.to = { ...view(opsFile), events: ["needs_input", "review", "failed"] };
      }
      publish();
    },
    quietHours() {
      return { ...(quietOverride ?? FILE_QUIET_HOURS) };
    },
    desktop() {
      return copyDesktop(desktopOverride ?? FILE_DESKTOP);
    },
    view() {
      return {
        editable: editable(),
        webhook_settings: webhookSettings(),
        restart_required: [...RESTART_REQUIRED],
        history: history.map((e) => ({ ...e })),
        modules: MOCK_MODULES.map((module) => ({ ...module })),
      };
    },
    /** Whether kind runs and its menu also offers another subscription's models. */
    offersOtherModels(kind) {
      return effectiveAgents().includes(kind) && (otherModelsOverride ?? []).includes(kind);
    },
    modules() {
      return effectiveModules();
    },
    newInstall() {
      const starter = MOCK_MODULES.filter((module) => module.starter).map((module) => module.key);
      fileModules.splice(0, fileModules.length, ...starter);
      // A new install enables no agent platform until one is added.
      fileAgents.splice(0);
      agentsOverride = null;
      updated.delete(AGENTS);
      publish();
    },
    route(method, pathname, body) {
      if (method === "PATCH" && pathname === "/api/settings") return patch(body);
      if (method === "POST" && pathname === "/api/settings/reset") return reset(body);
      return null;
    },
    log(type, payload) {
      eventId += 1;
      history.unshift({ id: eventId, type, payload: { ...payload }, created_at: deps.nowIso() });
      history.splice(20);
    },
  };
}

function withoutRemoved(ov: DestinationOverride): Omit<DestinationOverride, "removed"> {
  const { removed: _removed, ...rest } = ov;
  return Object.fromEntries(Object.entries(rest).filter(([, v]) => v !== undefined));
}

/** The redacted destination view: scheme and host, "/…" for a path. */
function view(d: FileDestination): WebhookDestination {
  let endpoint = d.url;
  try {
    const u = new URL(d.url);
    endpoint = `${u.protocol}//${u.host}${u.pathname !== "/" || u.search ? "/…" : ""}`;
  } catch {
    endpoint = "(invalid URL)";
  }
  return {
    name: d.name,
    endpoint,
    format: d.format,
    events: [...d.events],
    projects: [...d.projects],
    digest: d.digest,
    ignore_quiet_hours: d.ignore_quiet_hours,
    legacy: d.legacy,
  };
}

/** The URL rules of each format, as the server checks them. */
function checkUrlForFormat(name: string, url: string, format: WebhookFormat): void {
  const where = `${WEBHOOKS} (${name}): url`;
  const parsed = new URL(url);
  const scheme = parsed.protocol.replace(/:$/, "");
  if (format === "email") {
    if (scheme !== "smtp" && scheme !== "smtps") {
      throw new Invalid(`${where}: an email destination takes smtp:// or smtps:// (got "${scheme}")`);
    }
    if (!parsed.searchParams.get("from") || !parsed.searchParams.get("to")) {
      throw new Invalid(`${where}: give ?from=…&to=… (several recipients comma-separated)`);
    }
    return;
  }
  if (scheme !== "http" && scheme !== "https") {
    throw new Invalid(`${where}: must use http or https (got scheme "${scheme}")`);
  }
}

/** "" or a duration from 5m to 24h, as Go's time.ParseDuration reads it. */
function parseDigest(where: string, raw: unknown): string {
  const value = typeof raw === "string" ? raw.trim() : "";
  if (!value) return "";
  const match = /^(?:(\d+)h)?(?:(\d+)m)?(?:(\d+)s)?$/.exec(value);
  if (!match || !(match[1] || match[2] || match[3])) {
    throw new Invalid(`${where}: digest "${value}" is not a duration such as 15m or 1h`);
  }
  const seconds = Number(match[1] ?? 0) * 3600 + Number(match[2] ?? 0) * 60 + Number(match[3] ?? 0);
  if (seconds < 300 || seconds > 86_400) throw new Invalid(`${where}: digest must be between 5m and 24h`);
  return value;
}

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}
