/*
 * Mock of connections (instance-wide, GET/POST/PATCH/DELETE /api/connections,
 * PATCH /api/projects/{id}/connections/{connection_id}, its /tools and
 * /tools/refresh (mockConnectionTools.ts), and the catalogue at
 * GET /api/connections/catalog and POST /api/connections/catalog/{template}),
 * project and shared
 * secrets (/api/secrets, ?shared=true, the task-scoped /api/tasks/{id}/secrets
 * routes and the /api/secret-requests/{id}/approve|deny|revoke human gates),
 * plus the secrets key's state (GET /api/secrets-key), and registry logins
 * (GET/POST/PATCH/DELETE /api/registry-logins). Connections, shared secrets
 * and registry logins reach every project or only the ones they are shared
 * with.
 *
 * The signed-in person's personal secrets (GET/POST/PATCH/DELETE
 * /api/me/secrets) need the accounts preview (?accounts=1): Ada
 * keeps two and Bob one, and each sees only their own. Inside a task of its
 * owner (every fixture task is Ada's) a personal secret wins over a project
 * or shared one of the same name. `?secretsKey=locked` previews a key that
 * is locked after a restart: signed in as the admin, the notice offers the
 * password field (POST /api/me/secrets-key/unlock), and any password of ten
 * characters or more opens it; five wrong ones in a row answer 429.
 * `?secretsKey=passwords` previews accounts without token_sha256:
 * the key is still plain, the notice says what locking it with admins'
 * passwords risks, and the admin's password field locks it.
 * `?secretsKey=passwords-locked` is that key after a restart, locked until
 * an admin's password opens it. In each of them a passkey of Ada's that
 * holds a key slot opens the locked key too. `?secretsKey=0` ends the
 * preview.
 *
 * Like the server, credential values are write-only: connections keep only
 * their key names and secrets keep no value at all. Reading a secret value
 * returns a placeholder, never anything a fixture stored.
 */
import type {
  Connection,
  ConnectionKind,
  ConnectionTransport,
  RegistryLogin,
  Secret,
  SecretsKeyStatus,
  SecretAccess,
  SecretAccessState,
  SecretRequest,
  ServerEventType,
  ShareScope,
  TaskStatus,
  User,
} from "./api";
import type { MockResponse } from "./mock";
import { fieldProblem, previewMethod, renderValues } from "./connectors";
import { createConnectionToolsMock } from "./mockConnectionTools";
import { MOCK_CONNECTOR_CATALOG } from "./mockConnectorCatalog";

export interface ConnectionsMockDeps {
  /** The fixture project every seeded project secret belongs to. */
  projectId: string;
  /** A second fixture project, the only one some shared items reach. */
  otherProjectId: string;
  /** Every project id, to check a scope of projects. */
  projectIds(): string[];
  /** The review task that waits for consent to use an always-ask secret. */
  requestingTaskId: string;
  minutesAgo(minutes: number): string;
  nowIso(): string;
  makeId(prefix: string): string;
  emit(type: ServerEventType, taskId?: string): void;
  /**
   * The task's status, project and the account that briefed it, or
   * undefined when it does not exist.
   */
  task(taskId: string): { status: TaskStatus; project_id?: string; owner?: string } | undefined;
  /** The account signed in to the accounts preview; null without one. */
  currentUser(): User | null;
  /** The host of each passkey of the account that opens the secrets key. */
  keyPasskeyHosts(userId: string): string[];
}

export interface ConnectionsMock {
  hasProjectSecret(projectId: string, name: string): boolean;
  route(
    method: string,
    pathname: string,
    body: unknown,
    scope: string,
    query?: URLSearchParams,
  ): MockResponse | null;
  /** TaskView additions: the pending count, and on detail every request. */
  taskFields(
    taskId: string,
    detail: boolean,
  ): { pending_secret_requests?: number; secret_requests?: SecretRequest[] };
  /** The previewed secrets key, when admins' key slots open it; else null. */
  slottedKey(): "locked" | "open" | null;
  /** A person allowed a tool for the whole project, in answer to a task. */
  allowTool(projectId: string, connectionId: string, tool: string): void;
  /** A passkey opened the previewed key: its new state. */
  openKey(): SecretsKeyStatus;
}

const CONNECTION_NAME = /^[a-z][a-z0-9_-]{0,39}$/;
const SECRET_NAME = /^[A-Za-z_][A-Za-z0-9_]{0,63}$/;
const ENV_NAME = /^[A-Za-z_][A-Za-z0-9_]*$/;
const HEADER_NAME = /^[A-Za-z0-9-]+$/;
const RESERVED_ENV = new Set([
  "CLAUDE_CONFIG_DIR",
  "OPENCODE_CONFIG",
  "PATH",
  "HOME",
  "SHELL",
  "USER",
  "TERM",
]);
const LIVE: TaskStatus[] = ["starting", "running", "needs_input", "review", "waiting", "queued"];

const clone = <T>(value: T): T => JSON.parse(JSON.stringify(value)) as T;

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

const KEY_PREVIEW = "platform.mock-secrets-key";
const KEY_PREVIEWS = ["locked", "passwords", "passwords-locked"];

/** `?secretsKey=locked` (kept for the tab), `?secretsKey=0` to end it. */
function keyPreview(): string | null {
  if (typeof window === "undefined") return null;
  try {
    const runtime = new URLSearchParams(window.location.search).get("secretsKey");
    if (runtime === "0") window.sessionStorage.removeItem(KEY_PREVIEW);
    const preview = KEY_PREVIEWS.find((name) => name === runtime);
    if (preview) window.sessionStorage.setItem(KEY_PREVIEW, preview);
    return window.sessionStorage.getItem(KEY_PREVIEW);
  } catch {
    return null;
  }
}

const NO_ACCOUNT: MockResponse = {
  status: 400,
  body: {
    error: {
      code: "no_account",
      message:
        "this request is not signed in to a user account: the operator token and an instance without accounts have none",
    },
  },
};

/** Failed unlocks in a row before the mock answers 429. */
const UNLOCK_TRIES = 5;

function agentsFor(kind: ConnectionKind, transport?: ConnectionTransport): string[] {
  if (kind === "mcp" && transport === "sse") return ["claude", "opencode"];
  return ["claude", "codex", "opencode"];
}

/** True when a credential map patch sets at least one value. */
function setsAny(patch: unknown): boolean {
  return (
    Boolean(patch) &&
    typeof patch === "object" &&
    Object.values(patch as Record<string, unknown>).some((value) => typeof value === "string")
  );
}

/** Whether an item shared with scope and projects reaches a project ("" is unfiled). */
function reaches(scope: ShareScope | undefined, projects: string[] | undefined, project: string): boolean {
  if (scope !== "projects") return true;
  return Boolean(project) && (projects ?? []).includes(project);
}

/** Applies a credential map patch: a string sets the key, null removes it. */
function mergeKeys(
  keys: string[],
  patch: unknown,
  valid: RegExp,
  what: string,
): { keys: string[]; error?: string } {
  if (patch === undefined) return { keys };
  if (!patch || typeof patch !== "object" || Array.isArray(patch)) {
    return { keys, error: `${what} must be an object` };
  }
  const next = new Set(keys);
  for (const [key, value] of Object.entries(patch as Record<string, unknown>)) {
    if (!valid.test(key)) return { keys, error: `${what} name ${key} is not valid` };
    if (what === "env" && (RESERVED_ENV.has(key) || /^(DELTA_AGENT_|PLATFORM_|HERDR_)/.test(key))) {
      return { keys, error: `${key} is reserved` };
    }
    if (value === null) next.delete(key);
    else if (typeof value === "string") next.add(key);
    else return { keys, error: `${what} ${key} must be a string or null` };
  }
  return { keys: [...next].sort() };
}

export function createConnectionsMock(deps: ConnectionsMockDeps): ConnectionsMock {
  const { projectId, otherProjectId, minutesAgo, nowIso, makeId, emit } = deps;

  /**
   * Applies scope and projects like the server: a scope of projects needs at
   * least one known project when either field is sent, and all clears the list.
   */
  const applyShare = (
    target: { scope?: ShareScope; projects?: string[] },
    input: Record<string, unknown>,
  ): string | null => {
    let scope: ShareScope = target.scope === "projects" ? "projects" : "all";
    let projects = target.projects ?? [];
    if ("scope" in input) {
      if (input.scope !== "all" && input.scope !== "projects") return "scope must be all or projects";
      scope = input.scope;
    }
    if ("projects" in input) {
      if (!Array.isArray(input.projects)) return "projects must be a list of project ids";
      const ids = input.projects.filter((id): id is string => typeof id === "string" && id.trim() !== "");
      if (scope === "all" && ids.length) {
        return "projects apply to a scope of projects; set scope to projects, or leave projects out to share with every project";
      }
      projects = [...new Set(ids.map((id) => id.trim()))];
    }
    if (scope === "all") {
      target.scope = "all";
      target.projects = [];
      return null;
    }
    if ("scope" in input || "projects" in input) {
      if (!projects.length) return "choose at least one project, or share with every project";
      const known = new Set(deps.projectIds());
      const unknown = projects.find((id) => !known.has(id));
      if (unknown) return `unknown project ${unknown}`;
    }
    target.scope = "projects";
    target.projects = [...projects].sort();
    return null;
  };

  const connections: Connection[] = [
    {
      id: "con_mock_github",
      name: "github",
      description:
        "GitHub issues, pull requests and code search for the acme organisation. Use it to read or comment on issues the brief names.",
      kind: "mcp",
      transport: "stdio",
      command: "npx",
      args: ["-y", "@modelcontextprotocol/server-github"],
      env_keys: ["GITHUB_PERSONAL_ACCESS_TOKEN"],
      header_keys: [],
      enabled: true,
      auto_approve_tools: true,
      scope: "all",
      projects: [],
      disabled_projects: [],
      agents: agentsFor("mcp", "stdio"),
      created_at: minutesAgo(60 * 24 * 12),
      updated_at: minutesAgo(60 * 24 * 3),
    },
    {
      id: "con_mock_linear",
      name: "linear",
      description: "Linear issues of the acme workspace. Use it to read or update the issue the brief names.",
      kind: "mcp",
      transport: "http",
      url: "https://mcp.linear.app/mcp",
      template: "linear",
      env_keys: [],
      header_keys: [],
      enabled: true,
      auto_approve_tools: false,
      scope: "all",
      projects: [],
      disabled_projects: [],
      agents: agentsFor("mcp", "http"),
      created_at: minutesAgo(60 * 24 * 7),
      updated_at: minutesAgo(60 * 24 * 7),
    },
    {
      id: "con_mock_sentry",
      name: "sentry",
      description: "Sentry issues and stack traces for production. Read-only token.",
      kind: "mcp",
      transport: "http",
      url: "https://mcp.sentry.dev/mcp",
      env_keys: [],
      header_keys: ["Authorization"],
      enabled: true,
      auto_approve_tools: false,
      scope: "all",
      projects: [],
      disabled_projects: ["prj_mock_scratch"],
      agents: agentsFor("mcp", "http"),
      created_at: minutesAgo(60 * 24 * 8),
      updated_at: minutesAgo(60 * 24 * 8),
    },
    {
      id: "con_mock_stripe",
      name: "stripe",
      description:
        "Stripe test-mode account for the billing service. Never call it with a live key.",
      kind: "api",
      url: "https://api.stripe.com",
      env_keys: ["STRIPE_API_KEY"],
      header_keys: [],
      enabled: false,
      auto_approve_tools: false,
      scope: "all",
      projects: [],
      disabled_projects: [],
      agents: agentsFor("api"),
      created_at: minutesAgo(60 * 24 * 5),
      updated_at: minutesAgo(60 * 6),
    },
    {
      id: "con_mock_vercel",
      name: "vercel",
      description:
        "Vercel preview deployments of the web console. Use it to read build logs of a preview the brief names.",
      kind: "api",
      url: "https://api.vercel.com",
      env_keys: ["VERCEL_TOKEN"],
      header_keys: [],
      enabled: true,
      auto_approve_tools: false,
      scope: "projects",
      projects: [otherProjectId],
      disabled_projects: [],
      agents: agentsFor("api"),
      created_at: minutesAgo(60 * 24 * 2),
      updated_at: minutesAgo(60 * 24 * 2),
    },
  ];
  connections.sort((a, b) => a.name.localeCompare(b.name));
  const tools = createConnectionToolsMock({
    connection: (id) => connections.find((item) => item.id === id),
    nowIso,
    emit,
  });

  const secrets: Secret[] = [
    {
      id: "sec_mock_shared_registry",
      project_id: "",
      shared: true,
      scope: "all",
      projects: [],
      name: "REGISTRY_TOKEN",
      description: "Pull token for the private container registry. Use it to pull base images.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 30),
      updated_at: minutesAgo(60 * 24 * 30),
    },
    {
      id: "sec_mock_shared_npm",
      project_id: "",
      shared: true,
      scope: "all",
      projects: [],
      name: "NPM_TOKEN",
      description: "Read-only token for the public npm registry mirror.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 25),
      updated_at: minutesAgo(60 * 24 * 25),
    },
    {
      id: "sec_mock_shared_pagerduty",
      project_id: "",
      shared: true,
      scope: "projects",
      projects: [otherProjectId],
      name: "PAGERDUTY_TOKEN",
      description: "PagerDuty API token. Only to look up an incident the brief links to.",
      always_ask: true,
      created_at: minutesAgo(60 * 24 * 6),
      updated_at: minutesAgo(60 * 24 * 6),
    },
    {
      id: "sec_mock_jira",
      project_id: projectId,
      shared: false,
      name: "JIRA_SYNC",
      description: "Jira Cloud issue sync for this project.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 5),
      updated_at: minutesAgo(60 * 24 * 5),
    },
    {
      id: "sec_mock_npm",
      project_id: projectId,
      shared: false,
      name: "NPM_TOKEN",
      description: "Read-only token for the private @acme npm scope. Use it to install dependencies.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 20),
      updated_at: minutesAgo(60 * 24 * 20),
    },
    {
      id: "sec_mock_staging_db",
      project_id: projectId,
      shared: false,
      name: "STAGING_DATABASE_URL",
      description: "Postgres URL of the shared staging database, read-write. Use it for migration dry runs.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 9),
      updated_at: minutesAgo(60 * 24 * 2),
    },
    {
      id: "sec_mock_signing",
      project_id: projectId,
      shared: false,
      name: "RELEASE_SIGNING_KEY",
      description: "Key that signs release binaries. Only for building a signed release the human asked for.",
      always_ask: true,
      created_at: minutesAgo(60 * 24 * 4),
      updated_at: minutesAgo(60 * 24 * 4),
    },
  ];

  const requests: SecretRequest[] = [
    {
      id: "srq_mock_signing_2",
      project_id: projectId,
      task_id: deps.requestingTaskId,
      secret_id: "sec_mock_signing",
      secret_name: "RELEASE_SIGNING_KEY",
      reason:
        "To build a signed pre-release of orbit with the new flags and check that `orbit --help` still runs from the signed binary.",
      status: "pending",
      created_at: minutesAgo(6),
    },
    {
      id: "srq_mock_signing_1",
      project_id: projectId,
      task_id: deps.requestingTaskId,
      secret_id: "sec_mock_signing",
      secret_name: "RELEASE_SIGNING_KEY",
      reason: "To sign the build.",
      status: "denied",
      created_at: minutesAgo(19),
      decided_at: minutesAgo(17),
    },
  ];

  /*
   * Personal secrets, kept apart from `secrets` so the project and shared
   * routes never list or answer one. Each belongs to an account of the
   * accounts preview (mockUsers.ts).
   */
  const personalSecrets: Secret[] = [
    {
      id: "sec_mock_personal_forge",
      project_id: "",
      shared: false,
      personal: true,
      owner_user_id: "usr_ada",
      scope: "all",
      projects: [],
      name: "FORGE_TOKEN",
      description: "My own token for the code forge. Use it to open pull requests under my name.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 12),
      updated_at: minutesAgo(60 * 24 * 3),
    },
    {
      id: "sec_mock_personal_npm",
      project_id: "",
      shared: false,
      personal: true,
      owner_user_id: "usr_ada",
      scope: "projects",
      projects: [projectId],
      name: "NPM_TOKEN",
      description: "My npm token with publish rights to the @acme scope. Only to publish a release I asked for.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 5),
      updated_at: minutesAgo(60 * 24 * 5),
    },
    {
      id: "sec_mock_personal_tracing",
      project_id: "",
      shared: false,
      personal: true,
      owner_user_id: "usr_bob",
      scope: "all",
      projects: [],
      name: "TRACING_API_KEY",
      description: "My key for the tracing service. Use it to read traces of a request the brief names.",
      always_ask: false,
      created_at: minutesAgo(60 * 24 * 8),
      updated_at: minutesAgo(60 * 24 * 8),
    },
  ];

  /*
   * The `?secretsKey=locked` and `passwords-locked` previews: open once a
   * password unlocked it. `passwords`: locked with the admin's password
   * once it was given.
   */
  let keyOpened = false;
  let failedUnlocks = 0;
  const keyLocked = () => (keyPreview() === "locked" || keyPreview() === "passwords-locked") && !keyOpened;
  /** Items as a list answers them: locked while the preview's key is. */
  const keyView = <T extends { locked?: boolean }>(items: T[]): T[] =>
    clone(items).map((item) => (keyLocked() ? { ...item, locked: true } : item));

  const connectionInput = (
    target: Connection,
    input: Record<string, unknown>,
    creating: boolean,
  ): string | null => {
    if ("name" in input) {
      const name = typeof input.name === "string" ? input.name.trim() : "";
      if (!CONNECTION_NAME.test(name)) {
        return "name must start with a lowercase letter and use a-z, 0-9, - or _ (at most 40)";
      }
      if (connections.some((other) => other.id !== target.id && other.name === name)) {
        return `duplicate:a connection named ${name} already exists`;
      }
      target.name = name;
    } else if (creating) {
      return "name is required";
    }
    if (typeof input.description === "string") target.description = input.description.trim();
    if ("kind" in input) {
      if (input.kind !== "mcp" && input.kind !== "api") return "kind must be mcp or api";
      target.kind = input.kind;
    } else if (creating) {
      return "kind is required";
    }
    if ("transport" in input) {
      const transport = input.transport;
      if (transport !== "stdio" && transport !== "http" && transport !== "sse" && transport !== "") {
        return "transport must be stdio, http or sse";
      }
      target.transport = transport || undefined;
    }
    if (target.kind === "api") target.transport = undefined;
    else if (!target.transport) target.transport = target.command ? "stdio" : "http";
    if (typeof input.command === "string") target.command = input.command.trim() || undefined;
    if (Array.isArray(input.args)) {
      target.args = input.args.filter((arg): arg is string => typeof arg === "string");
    }
    if (typeof input.url === "string") target.url = input.url.trim() || undefined;
    if (typeof input.enabled === "boolean") target.enabled = input.enabled;
    if (typeof input.auto_approve_tools === "boolean") {
      if (input.auto_approve_tools && target.kind === "api") {
        return "auto_approve_tools applies to mcp connections; an api connection has no tools";
      }
      target.auto_approve_tools = input.auto_approve_tools;
    }
    if (target.kind === "api") target.auto_approve_tools = false;
    const share = applyShare(target, input);
    if (share) return share;

    const env = mergeKeys(target.env_keys, input.env, ENV_NAME, "env");
    if (env.error) return env.error;
    target.env_keys = env.keys;
    const headers = mergeKeys(target.header_keys, input.headers, HEADER_NAME, "header");
    if (headers.error) return headers.error;
    target.header_keys = headers.keys;

    // Like the server, the map the kind and transport do not use is dropped;
    // only setting a value in it is refused.
    if (target.kind === "mcp" && target.transport === "stdio") {
      if (!target.command) return "a stdio connection needs a command";
      if (setsAny(input.headers)) {
        return "headers apply to http and sse connections; a stdio server takes env";
      }
      target.header_keys = [];
      target.url = undefined;
    }
    if (target.kind === "mcp" && target.transport !== "stdio") {
      if (!target.url || !/^https?:\/\//.test(target.url)) {
        return "an http or sse connection needs an http(s) url";
      }
      if (setsAny(input.env)) {
        return `env applies to stdio and api connections; an ${target.transport} server takes headers`;
      }
      target.env_keys = [];
      target.command = undefined;
      target.args = undefined;
    }
    if (target.kind === "api") {
      if (target.url && !/^https?:\/\//.test(target.url)) return "url must be http(s)";
      if (setsAny(input.headers)) return "an api connection takes env, not headers";
      target.header_keys = [];
      target.command = undefined;
      target.args = undefined;
      for (const key of target.env_keys) {
        const clash = connections.find(
          (other) => other.id !== target.id && other.kind === "api" && other.env_keys.includes(key),
        );
        if (clash) return `${key} is already set by connection ${clash.name}`;
      }
    }
    target.agents = agentsFor(target.kind, target.transport);
    return null;
  };

  /* Registry logins keep no password, like the server's answers. */
  const registryLogins: RegistryLogin[] = [
    {
      id: "rgl_mock_ghcr",
      registry: "ghcr.io",
      username: "acme-features-bot",
      scope: "all",
      projects: [],
      created_at: minutesAgo(60 * 24 * 9),
      updated_at: minutesAgo(60 * 24 * 2),
    },
    {
      id: "rgl_mock_lab",
      registry: "registry.acme.example:5000",
      username: "ci",
      scope: "projects",
      projects: [projectId],
      created_at: minutesAgo(60 * 30),
      updated_at: minutesAgo(60 * 30),
    },
  ];
  const REGISTRY_HOST = /^[a-z0-9-]+(?:\.[a-z0-9-]+)*(?::[0-9]{1,5})?$/;

  /** Applies a registry login payload; a problem message, or null. */
  const registryLoginInput = (
    target: RegistryLogin,
    input: Record<string, unknown>,
    create: boolean,
  ): string | null => {
    if (create || "registry" in input) {
      const raw = typeof input.registry === "string" ? input.registry : "";
      const host = raw.trim().toLowerCase().replace(/^https:\/\//, "").replace(/\/$/, "");
      if (!REGISTRY_HOST.test(host) || !/[.:]/.test(host)) {
        return "registry must be a host name with a dot or a port, as a feature reference names it (ghcr.io, registry.example.com:5000), without a path; https only";
      }
      if (registryLogins.some((item) => item.registry === host && item.id !== target.id)) {
        return `duplicate:there is already a login for ${host}`;
      }
      target.registry = host;
    }
    if (create || "username" in input) {
      const username = typeof input.username === "string" ? input.username.trim() : "";
      if (!username) return "username is required";
      if (username.includes(":")) return "username cannot contain a colon";
      target.username = username;
    }
    if (create || "password" in input) {
      const password = typeof input.password === "string" ? input.password.trim() : "";
      if (!password) return "password is required";
    }
    return applyShare(target, input);
  };

  const invalid = (message: string): MockResponse =>
    message.startsWith("duplicate:")
      ? fail(409, "duplicate_name", message.slice("duplicate:".length))
      : fail(400, "invalid_input", message);

  const latestRequest = (taskId: string, secretId: string): SecretRequest | undefined =>
    requests
      .filter((request) => request.task_id === taskId && request.secret_id === secretId)
      .sort((a, b) => b.created_at.localeCompare(a.created_at))[0];

  const accessOf = (taskId: string, secret: Secret): SecretAccess => {
    const request = secret.always_ask ? latestRequest(taskId, secret.id) : undefined;
    let access: SecretAccessState = "available";
    if (secret.always_ask) {
      switch (request?.status) {
        case "pending":
          access = "pending";
          break;
        case "approved":
          access = "approved";
          break;
        case "denied":
          access = "denied";
          break;
        default:
          access = "ask";
      }
    }
    return {
      id: secret.id,
      name: secret.name,
      description: secret.description,
      always_ask: secret.always_ask,
      personal: secret.personal || undefined,
      access,
      request: request ? clone(request) : undefined,
    };
  };

  const projectOfTask = (taskId: string, scope: string): string =>
    deps.task(taskId)?.project_id || scope || projectId;

  const byName = (a: Secret, b: Secret) => a.name.toLowerCase().localeCompare(b.name.toLowerCase());

  /** The shared secrets that reach a project, overridden ones included. */
  const sharedFor = (project: string): Secret[] =>
    secrets.filter((secret) => secret.shared && reaches(secret.scope, secret.projects, project));

  /**
   * What a task of the project can ask for: its owner's personal secrets
   * that reach the project, then the project's own and the shared ones that
   * none of those override.
   */
  const effectiveSecrets = (project: string, owner?: string): Secret[] => {
    const personal = owner
      ? personalSecrets.filter(
          (secret) => secret.owner_user_id === owner && reaches(secret.scope, secret.projects, project),
        )
      : [];
    const taken = new Set(personal.map((secret) => secret.name.toLowerCase()));
    const own = secrets.filter(
      (secret) =>
        !secret.shared && secret.project_id === project && !taken.has(secret.name.toLowerCase()),
    );
    for (const secret of own) taken.add(secret.name.toLowerCase());
    return [
      ...personal,
      ...own,
      ...sharedFor(project).filter((secret) => !taken.has(secret.name.toLowerCase())),
    ].sort(byName);
  };

  /** The passkeys that open the previewed key, as the status counts them. */
  const passkeySlots = (): Partial<SecretsKeyStatus> => {
    const me = deps.currentUser();
    const hosts = me?.role === "admin" ? deps.keyPasskeyHosts(me.id) : [];
    return hosts.length ? { passkey_slots: hosts.length, own_passkey_hosts: [...new Set(hosts)] } : {};
  };

  /** The key's state as GET /api/secrets-key answers it. */
  const keyStatus = (): SecretsKeyStatus => {
    const ownSlot = deps.currentUser()?.role === "admin";
    const risk =
      "Only admins' passwords and passkeys open the key: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set [server] token_sha256 with `delta-agent token new`.";
    if (keyPreview() === "passwords" || keyPreview() === "passwords-locked") {
      if (keyOpened) {
        return {
          state: "open",
          protected: true,
          slots: 1,
          own_slot: ownSlot,
          ...passkeySlots(),
          passwords_only: true,
          note: risk,
          note_msg: { code: "server.secrets.key.passwordsOnly" },
        };
      }
      return keyPreview() === "passwords"
        ? {
            state: "plain",
            protected: false,
            passwords_only: true,
            lockable: ownSlot,
            note: "With user accounts and no [server] token_sha256, the next admin to sign in with their password locks the key with it. From then on only admins' passwords and passkeys open it: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set token_sha256 first with `delta-agent token new`.",
            note_msg: { code: "server.secrets.key.passwordsPending" },
          }
        : {
            state: "locked",
            protected: true,
            slots: 1,
            own_slot: ownSlot,
            ...passkeySlots(),
            passwords_only: true,
            note: "The key opens when an admin signs in with their password or a passkey that opens it. Nothing else does: if every admin loses theirs, the stored values are lost for good. To keep a way back in, set [server] token_sha256 with `delta-agent token new`.",
            note_msg: { code: "server.secrets.key.passwordsWaiting" },
          };
    }
    if (keyPreview() === "locked") {
      // An instance with token_sha256 and one admin password slot, read
      // after a restart: locked until the operator's token or that admin's
      // password opens it.
      return keyOpened
        ? { state: "open", protected: true, slots: 1, own_slot: ownSlot, ...passkeySlots() }
        : {
            state: "locked",
            protected: true,
            slots: 1,
            own_slot: ownSlot,
            ...passkeySlots(),
            note: "The key opens with the operator's token on the human's next request, or when an admin signs in with their password or a passkey that opens it.",
            note_msg: { code: "server.secrets.key.waitingSlots" },
          };
    }
    // The fixture runs with a plaintext token, the common unprotected case,
    // so the page shows what to change.
    return {
      state: "plain",
      protected: false,
      note: "config.toml holds the operator token in plaintext, and that token opens the key, so an agent can open every value. Replace [server] token with token_sha256.",
      note_msg: { code: "server.secrets.key.plainToken" },
    };
  };

  const openKey = (): SecretsKeyStatus => {
    keyOpened = true;
    emit("secret.updated");
    emit("connection.updated");
    return keyStatus();
  };
  const slottedKey = () => {
    if (keyLocked()) return "locked" as const;
    return keyPreview() && keyOpened ? ("open" as const) : null;
  };

  const route = (
    method: string,
    pathname: string,
    body: unknown,
    scope: string,
    query?: URLSearchParams,
  ): MockResponse | null => {
    /* ── Secrets key ──────────────────────────────────────────────────── */
    if (pathname === "/api/secrets-key" && method === "GET") {
      return { status: 200, body: keyStatus() };
    }
    if (pathname === "/api/me/secrets-key/unlock" && method === "POST") {
      const me = deps.currentUser();
      if (!me) return NO_ACCOUNT;
      const lockable = keyPreview() === "passwords" && !keyOpened;
      if (!keyLocked() && !lockable) return { status: 200, body: keyStatus() };
      if (me.role !== "admin") {
        return fail(409, "conflict", "your password does not open the secrets key: only an admin's password has a key slot");
      }
      if (failedUnlocks >= UNLOCK_TRIES) {
        return fail(429, "too_many_attempts", "too many wrong passwords; try again in a minute");
      }
      // Like the sign-in mock, any password of ten characters or more is right.
      if (String(bodyObject(body).password ?? "").length < 10) {
        failedUnlocks += 1;
        return fail(400, "invalid_input", "invalid input: the password is wrong");
      }
      failedUnlocks = 0;
      return { status: 200, body: openKey() };
    }

    /* ── Personal secrets (the signed-in person's own) ────────────────── */
    const personalMatch = pathname.match(/^\/api\/me\/secrets(?:\/([^/]+))?$/);
    if (personalMatch) {
      const me = deps.currentUser();
      if (!me) return NO_ACCOUNT;
      const id = personalMatch[1] ? decodeURIComponent(personalMatch[1]) : null;
      const mine = () => personalSecrets.filter((secret) => secret.owner_user_id === me.id);
      if (method === "GET" && !id) {
        return { status: 200, body: { secrets: keyView(mine().sort(byName)) } };
      }
      if (me.role === "viewer") {
        return fail(403, "role_forbidden", "only an operator or admin can do this; your role is viewer");
      }
      const apply = (target: Secret, input: Record<string, unknown>, creating: boolean) => {
        if (input.always_ask === true) {
          return "a personal secret cannot be ask first: only your own tasks read it";
        }
        const share = applyShare(target, input);
        if (share) return share;
        if ("name" in input || creating) {
          const name = typeof input.name === "string" ? input.name.trim() : "";
          if (!SECRET_NAME.test(name)) {
            return "name must start with a letter or _ and use letters, digits or _ (at most 64)";
          }
          const clash = mine().find(
            (other) => other.id !== target.id && other.name.toLowerCase() === name.toLowerCase(),
          );
          if (clash) return `duplicate:you already have a personal secret named ${clash.name}`;
          target.name = name;
        }
        if (typeof input.description === "string") target.description = input.description.trim();
        if ("value" in input) {
          if (typeof input.value !== "string" || (creating && input.value === "")) {
            return "value is required";
          }
        } else if (creating) {
          return "value is required";
        }
        return null;
      };
      if (method === "POST" && !id) {
        const at = nowIso();
        const draft: Secret = {
          id: makeId("sec"),
          project_id: "",
          shared: false,
          personal: true,
          owner_user_id: me.id,
          scope: "all",
          projects: [],
          name: "",
          description: "",
          always_ask: false,
          created_at: at,
          updated_at: at,
        };
        const problem = apply(draft, bodyObject(body), true);
        if (problem) return invalid(problem);
        personalSecrets.push(draft);
        return { status: 201, body: keyView([draft])[0] };
      }
      // Another person's secret answers as if it did not exist.
      const secret = id ? mine().find((item) => item.id === id) : undefined;
      if (!secret) return fail(404, "not_found", `secret ${id ?? ""} not found`);
      if (method === "PATCH") {
        const draft = clone(secret);
        const input = bodyObject(body);
        const problem = apply(draft, input, false);
        if (problem) return invalid(problem);
        if (typeof input.value === "string" && input.value !== "") draft.unreadable = undefined;
        Object.assign(secret, draft, { updated_at: nowIso() });
        return { status: 200, body: keyView([secret])[0] };
      }
      if (method === "DELETE") {
        personalSecrets.splice(personalSecrets.indexOf(secret), 1);
        return { status: 200, body: { deleted: true, id: secret.id } };
      }
    }

    /* ── Connection catalogue ─────────────────────────────────────────── */
    if (pathname === "/api/connections/catalog" && method === "GET") {
      return { status: 200, body: clone(MOCK_CONNECTOR_CATALOG) };
    }
    const catalogMatch = pathname.match(/^\/api\/connections\/catalog\/([^/]+)$/);
    if (catalogMatch && method === "POST") {
      const templateId = decodeURIComponent(catalogMatch[1]);
      const template = MOCK_CONNECTOR_CATALOG.templates.find((item) => item.id === templateId);
      if (!template) return fail(404, "not_found", `connection template ${templateId} not found`);
      const input = bodyObject(body);
      const methodId = typeof input.method === "string" ? input.method : "";
      const setupMethod = methodId
        ? template.methods.find((item) => item.id === methodId)
        : (template.methods.find((item) => item.recommended) ?? template.methods[0]);
      if (!setupMethod) return invalid(`${template.name} has no setup method "${methodId}"`);
      const values: Record<string, string> = {};
      for (const [key, value] of Object.entries(bodyObject(input.values))) {
        if (!setupMethod.fields.some((field) => field.key === key)) {
          return invalid(`this setup has no field "${key}"`);
        }
        values[key] = String(value ?? "");
      }
      for (const field of setupMethod.fields) {
        const problem = fieldProblem(field, values[field.key]);
        if (problem) return invalid(problem.replace(/\.$/, ""));
      }
      const preview = previewMethod(setupMethod, values);
      const rendered = renderValues(setupMethod, values);
      let name = typeof input.name === "string" ? input.name.trim() : "";
      if (name && connections.some((item) => item.name === name)) {
        return fail(409, "duplicate_name", `a connection named ${name} already exists`);
      }
      if (!name) {
        name = template.connection_name;
        for (let i = 2; connections.some((item) => item.name === name); i += 1) {
          name = `${template.connection_name}-${i}`;
        }
      }
      if (!CONNECTION_NAME.test(name)) return invalid("name must start with a lowercase letter");
      const at = nowIso();
      const draft: Connection = {
        id: makeId("con"),
        name,
        description:
          typeof input.description === "string" ? input.description.trim() : preview.description,
        kind: setupMethod.kind,
        transport: setupMethod.kind === "mcp" ? setupMethod.transport : undefined,
        command: preview.command,
        args: preview.command ? preview.args : undefined,
        url: preview.url,
        env_keys: Object.keys(rendered.env).sort(),
        header_keys: Object.keys(rendered.headers).sort(),
        enabled: input.enabled !== false,
        auto_approve_tools: setupMethod.kind === "mcp" && input.auto_approve_tools === true,
        scope: "all",
        projects: [],
        disabled_projects: [],
        agents: agentsFor(setupMethod.kind, setupMethod.transport),
        template: template.id,
        created_at: at,
        updated_at: at,
      };
      const shareProblem = applyShare(draft, input);
      if (shareProblem) return invalid(shareProblem);
      connections.push(draft);
      connections.sort((a, b) => a.name.localeCompare(b.name));
      emit("connection.updated");
      return { status: 201, body: clone(draft) };
    }

    /* ── Registry logins ──────────────────────────────────────────────── */
    const loginMatch = pathname.match(/^\/api\/registry-logins(?:\/([^/]+))?$/);
    if (loginMatch) {
      const id = loginMatch[1] ? decodeURIComponent(loginMatch[1]) : null;
      const sortLogins = () => registryLogins.sort((a, b) => a.registry.localeCompare(b.registry));
      if (method === "GET" && !id) {
        return { status: 200, body: { registry_logins: clone(registryLogins) } };
      }
      if (method === "POST" && !id) {
        const at = nowIso();
        const draft: RegistryLogin = {
          id: makeId("rgl"),
          registry: "",
          username: "",
          scope: "all",
          projects: [],
          created_at: at,
          updated_at: at,
        };
        const problem = registryLoginInput(draft, bodyObject(body), true);
        if (problem) return invalid(problem);
        registryLogins.push(draft);
        sortLogins();
        emit("registry_login.updated");
        return { status: 201, body: clone(draft) };
      }
      const login = id ? registryLogins.find((item) => item.id === id) : undefined;
      if (!login) return fail(404, "not_found", `registry login ${id ?? ""} not found`);
      if (method === "PATCH") {
        const draft = clone(login);
        const input = bodyObject(body);
        const problem = registryLoginInput(draft, input, false);
        if (problem) return invalid(problem);
        Object.assign(login, draft, {
          updated_at: nowIso(),
          unreadable: "password" in input ? undefined : login.unreadable,
        });
        sortLogins();
        emit("registry_login.updated");
        return { status: 200, body: clone(login) };
      }
      if (method === "DELETE") {
        registryLogins.splice(registryLogins.indexOf(login), 1);
        emit("registry_login.updated");
        return { status: 200, body: { deleted: true, id: login.id } };
      }
    }

    /* ── Connections ──────────────────────────────────────────────────── */
    const connectionMatch = pathname.match(/^\/api\/connections(?:\/([^/]+))?$/);
    if (connectionMatch) {
      const id = connectionMatch[1] ? decodeURIComponent(connectionMatch[1]) : null;
      if (method === "GET" && !id) {
        return { status: 200, body: { connections: keyView(connections) } };
      }
      if (method === "POST" && !id) {
        const at = nowIso();
        const draft: Connection = {
          id: makeId("con"),
          name: "",
          description: "",
          kind: "mcp",
          env_keys: [],
          header_keys: [],
          enabled: true,
          auto_approve_tools: false,
          scope: "all",
          projects: [],
          disabled_projects: [],
          agents: [],
          created_at: at,
          updated_at: at,
        };
        const problem = connectionInput(draft, bodyObject(body), true);
        if (problem) return invalid(problem);
        connections.push(draft);
        connections.sort((a, b) => a.name.localeCompare(b.name));
        emit("connection.updated");
        return { status: 201, body: clone(draft) };
      }
      const connection = id ? connections.find((item) => item.id === id) : undefined;
      if (!connection) return fail(404, "not_found", `connection ${id ?? ""} not found`);
      if (method === "GET") return { status: 200, body: clone(connection) };
      if (method === "PATCH") {
        const draft = clone(connection);
        const problem = connectionInput(draft, bodyObject(body), false);
        if (problem) return invalid(problem);
        Object.assign(connection, draft, { updated_at: nowIso(), unreadable: undefined });
        connections.sort((a, b) => a.name.localeCompare(b.name));
        emit("connection.updated");
        return { status: 200, body: clone(connection) };
      }
      if (method === "DELETE") {
        connections.splice(connections.indexOf(connection), 1);
        emit("connection.updated");
        return { status: 200, body: { deleted: true, id: connection.id } };
      }
    }

    const toolsResponse = tools.route(method, pathname, body);
    if (toolsResponse) return toolsResponse;

    const optOutMatch = pathname.match(/^\/api\/projects\/([^/]+)\/connections\/([^/]+)$/);
    if (optOutMatch && method === "PATCH") {
      const project = decodeURIComponent(optOutMatch[1]);
      const connection = connections.find(
        (item) => item.id === decodeURIComponent(optOutMatch[2]),
      );
      if (!connection) return fail(404, "not_found", "connection not found");
      const input = bodyObject(body);
      if (typeof input.enabled !== "boolean") {
        return fail(400, "invalid_input", "enabled must be true or false");
      }
      if (input.enabled && !reaches(connection.scope, connection.projects, project)) {
        return fail(
          409,
          "conflict",
          `connection ${connection.name} is not shared with this project; share it with the project in the global settings first`,
        );
      }
      const others = connection.disabled_projects.filter((item) => item !== project);
      connection.disabled_projects = input.enabled ? others : [...others, project].sort();
      emit("connection.updated");
      return { status: 200, body: clone(connection) };
    }

    /* ── Secrets ──────────────────────────────────────────────────────── */
    const secretMatch = pathname.match(/^\/api\/secrets(?:\/([^/]+))?$/);
    if (secretMatch) {
      const id = secretMatch[1] ? decodeURIComponent(secretMatch[1]) : null;
      const project = scope || projectId;
      if (method === "GET" && !id) {
        if (query?.get("shared") === "true") {
          const list = secrets.filter((secret) => secret.shared).sort(byName);
          return { status: 200, body: { secrets: keyView(list) } };
        }
        const list = secrets
          .filter((secret) => !secret.shared && secret.project_id === project)
          .sort(byName);
        return {
          status: 200,
          body: { secrets: keyView(list), shared: keyView(sharedFor(project).sort(byName)) },
        };
      }
      const apply = (target: Secret, input: Record<string, unknown>, creating: boolean) => {
        if ("shared" in input && input.shared !== target.shared) {
          return "a secret cannot move between a project and the shared secrets; create a new one instead";
        }
        if (target.shared) {
          const share = applyShare(target, input);
          if (share) return share;
        } else if ("scope" in input || "projects" in input) {
          return "scope and projects apply to a shared secret; a project secret belongs to its project";
        }
        if ("name" in input || creating) {
          const name = typeof input.name === "string" ? input.name.trim() : "";
          if (!SECRET_NAME.test(name)) {
            return "name must start with a letter or _ and use letters, digits or _ (at most 64)";
          }
          const clash = secrets.find(
            (other) =>
              other.id !== target.id &&
              other.shared === target.shared &&
              other.project_id === target.project_id &&
              other.name.toLowerCase() === name.toLowerCase(),
          );
          if (clash) {
            return target.shared
              ? `duplicate:a shared secret named ${clash.name} already exists`
              : `duplicate:this project already has a secret named ${clash.name}`;
          }
          target.name = name;
        }
        if (typeof input.description === "string") target.description = input.description.trim();
        if ("value" in input) {
          if (typeof input.value !== "string" || (creating && input.value === "")) {
            return "value is required";
          }
        } else if (creating) {
          return "value is required";
        }
        if (typeof input.always_ask === "boolean") target.always_ask = input.always_ask;
        return null;
      };
      if (method === "POST" && !id) {
        const shared = bodyObject(body).shared === true;
        if (!shared && !scope) {
          return fail(400, "invalid_input", "a secret belongs to a project; send X-Platform-Project");
        }
        const at = nowIso();
        const draft: Secret = {
          id: makeId("sec"),
          project_id: shared ? "" : scope,
          shared,
          scope: shared ? "all" : undefined,
          projects: shared ? [] : undefined,
          name: "",
          description: "",
          always_ask: false,
          created_at: at,
          updated_at: at,
        };
        const problem = apply(draft, bodyObject(body), true);
        if (problem) return invalid(problem);
        secrets.push(draft);
        emit("secret.updated");
        return { status: 201, body: clone(draft) };
      }
      const secret = id ? secrets.find((item) => item.id === id) : undefined;
      if (!secret) return fail(404, "not_found", `secret ${id ?? ""} not found`);
      if (method === "GET") return { status: 200, body: clone(secret) };
      if (method === "PATCH") {
        const draft = clone(secret);
        const input = bodyObject(body);
        const problem = apply(draft, input, false);
        if (problem) return invalid(problem);
        if (typeof input.value === "string" && input.value !== "") draft.unreadable = undefined;
        Object.assign(secret, draft, { updated_at: nowIso() });
        // Narrowing a shared secret closes the requests of projects it left.
        const at = nowIso();
        const touched = new Set<string>();
        for (const request of requests) {
          if (
            secret.shared &&
            request.secret_id === secret.id &&
            (request.status === "pending" || request.status === "approved") &&
            !reaches(secret.scope, secret.projects, request.project_id)
          ) {
            request.status = "revoked";
            request.decided_at = at;
            touched.add(request.task_id);
          }
        }
        emit("secret.updated");
        for (const taskId of touched) emit("task.updated", taskId);
        return { status: 200, body: clone(secret) };
      }
      if (method === "DELETE") {
        secrets.splice(secrets.indexOf(secret), 1);
        const at = nowIso();
        const touched = new Set<string>();
        for (const request of requests) {
          if (
            request.secret_id === secret.id &&
            (request.status === "pending" || request.status === "approved")
          ) {
            request.status = "revoked";
            request.decided_at = at;
            touched.add(request.task_id);
          }
        }
        emit("secret.updated");
        for (const taskId of touched) emit("task.updated", taskId);
        return { status: 200, body: { deleted: true, id: secret.id } };
      }
    }

    /* ── Task-scoped secret access (what the agent calls) ─────────────── */
    const taskSecretMatch = pathname.match(
      /^\/api\/tasks\/([^/]+)\/secrets(?:\/([^/]+)(?:\/(request))?)?$/,
    );
    if (taskSecretMatch) {
      const taskId = decodeURIComponent(taskSecretMatch[1]);
      const task = deps.task(taskId);
      if (!task) return fail(404, "not_found", `task ${taskId} not found`);
      const project = projectOfTask(taskId, scope);
      const name = taskSecretMatch[2] ? decodeURIComponent(taskSecretMatch[2]) : null;
      const action = taskSecretMatch[3];
      const reachable = effectiveSecrets(project, task.owner);
      if (method === "GET" && !name) {
        const list = reachable.map((secret) => accessOf(taskId, secret));
        return { status: 200, body: { secrets: list } };
      }
      const secret = name
        ? reachable.find((item) => item.name.toLowerCase() === name.toLowerCase())
        : undefined;
      if (!secret) return fail(404, "not_found", `secret ${name ?? ""} not found`);
      if (method === "GET" && !action) {
        if (!LIVE.includes(task.status)) {
          return fail(409, "task_not_live", `task ${taskId} is ${task.status}`);
        }
        const state = accessOf(taskId, secret).access;
        if (state === "ask") return fail(403, "consent_required", "ask the human first");
        if (state === "pending") return fail(403, "consent_pending", "the human has not answered yet");
        if (state === "denied") return fail(403, "consent_denied", "the human refused");
        if (keyLocked()) return fail(503, "secrets_locked", "the secrets key is locked; try again once it opens");
        // A placeholder, never a stored value.
        return { status: 200, body: "mock-secret-value" };
      }
      if (method === "POST" && action === "request") {
        const current = accessOf(taskId, secret);
        if (!secret.always_ask || current.access === "pending" || current.access === "approved") {
          return { status: 200, body: current };
        }
        const input = bodyObject(body);
        requests.push({
          id: makeId("srq"),
          project_id: project,
          task_id: taskId,
          secret_id: secret.id,
          secret_name: secret.name,
          reason: typeof input.reason === "string" ? input.reason.trim() : "",
          status: "pending",
          created_at: nowIso(),
        });
        emit("task.updated", taskId);
        return { status: 201, body: accessOf(taskId, secret) };
      }
    }

    /* ── Human gates ──────────────────────────────────────────────────── */
    const decisionMatch = pathname.match(
      /^\/api\/secret-requests\/([^/]+)\/(approve|deny|revoke)$/,
    );
    if (decisionMatch && method === "POST") {
      const request = requests.find((item) => item.id === decodeURIComponent(decisionMatch[1]));
      if (!request) return fail(404, "not_found", "secret request not found");
      const decision = decisionMatch[2];
      const from = decision === "revoke" ? "approved" : "pending";
      if (request.status !== from) {
        return fail(409, "illegal_transition", `the request is ${request.status}, not ${from}`);
      }
      request.status =
        decision === "approve" ? "approved" : decision === "deny" ? "denied" : "revoked";
      request.decided_at = nowIso();
      const status = deps.task(request.task_id)?.status;
      const notified =
        decision !== "revoke" && (status === "review" || status === "waiting");
      emit("task.updated", request.task_id);
      return { status: 200, body: { request: clone(request), notified } };
    }

    return null;
  };

  const taskFields = (taskId: string, detail: boolean) => {
    const own = requests
      .filter((request) => request.task_id === taskId)
      .sort((a, b) => b.created_at.localeCompare(a.created_at));
    const pending = own.filter((request) => request.status === "pending").length;
    return {
      pending_secret_requests: pending || undefined,
      secret_requests: detail && own.length ? clone(own) : undefined,
    };
  };

  const hasProjectSecret = (project: string, name: string) =>
    effectiveSecrets(project).some((secret) => secret.name.toLowerCase() === name.toLowerCase());

  return { route, taskFields, slottedKey, openKey, hasProjectSecret, allowTool: tools.allow };
}
