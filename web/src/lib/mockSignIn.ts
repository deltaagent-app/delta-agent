/*
 * Mock of passkeys and single sign-on: the sign-in policy and the
 * OpenID Connect provider an admin configures (/api/admin/sign-in*), each
 * person's passkeys and linked identities (/api/me/passkeys*,
 * /api/me/identities*), the sign-in routes (/api/auth/passkey*,
 * /api/auth/oidc/start), and the passkeys that open the secrets key
 * (/api/me/secrets-key/passkey*).
 *
 * There is no authenticator in the demo, so an options route answers with
 * plausible WebAuthn JSON and a finishing route takes any credential.
 * Single sign-on "goes to the provider" by reloading the page it came from:
 * a flag in sessionStorage says what to do when the mock starts again (sign
 * in as Ada, or link an identity to the person who asked), since everything
 * else the mock holds starts over with the page.
 *
 * In the accounts preview (?accounts=1) Ada holds two passkeys, Bob signs in
 * through the provider, and Cy has only a password an admin set this
 * morning, so the recovery window shows.
 */
import type {
  OIDCConfig,
  Passkey,
  SignInIdentity,
  SignInMethods,
  SignInRequire,
  SignInSettings,
  ServerEventType,
  SecretsKeyStatus,
  SettingSource,
  User,
} from "./api";
import type { MockResponse } from "./mock";

export interface SignInMockDeps {
  minutesAgo(minutes: number): string;
  nowIso(): string;
  makeId(prefix: string): string;
  emit(type: ServerEventType): void;
  /** The signed-in person in the accounts preview, if any. */
  current(): User | null;
  /** True while the accounts preview is on. */
  accounts(): boolean;
  /** Every account of the preview. */
  users(): User[];
  /** Opens a session for an account: the gate lets the person in. */
  signIn(userId: string): void;
  /** The previewed secrets key, when admins' key slots open it; else null. */
  slottedKey(): "locked" | "open" | null;
  /** Opens the previewed secrets key and gives its new state. */
  openKey(): SecretsKeyStatus;
}

export interface SignInMock {
  /** GET /api/auth/status's require. */
  require(): SignInRequire;
  /** GET /api/auth/status's methods. */
  methods(): SignInMethods;
  /** The passkeys and identities an account holds, for the User counts. */
  counts(userId: string): { passkeys: number; identities: number };
  /** The host of each passkey of the account that opens the secrets key. */
  keyPasskeyHosts(userId: string): string[];
  /**
   * After a right password: a passkey step, a refusal under strong
   * sign-in, or null to sign in at once.
   */
  afterPassword(user: User): MockResponse | null;
  /** POST /api/settings/reset for auth.require and auth.oidc. */
  reset(keys: string[]): void;
  route(method: string, pathname: string, body: unknown): MockResponse | null;
}

const RETURN_KEY = "platform.mock-oidc";
const FILE_REQUIRE: SignInRequire = "any";
const FILE_OIDC: OIDCConfig = {
  issuer: "",
  client_id: "",
  label: "",
  scopes: ["openid", "email", "profile"],
  allowed_domains: [],
  allowed_groups: [],
  groups_claim: "groups",
  accounts: "link",
  default_role: "viewer",
};

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function strings(value: unknown): string[] {
  return Array.isArray(value) ? value.map((item) => String(item).trim()).filter(Boolean) : [];
}

/** Random-looking base64url, as a challenge or an id. */
function randomId(bytes = 32): string {
  const alphabet = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789-_";
  let out = "";
  for (let index = 0; index < Math.ceil((bytes * 4) / 3); index += 1) {
    out += alphabet[Math.floor(Math.random() * alphabet.length)];
  }
  return out;
}

function hostOf(issuer: string): string {
  try {
    return new URL(issuer).host;
  } catch {
    return issuer;
  }
}

function hostname(): string {
  return typeof window === "undefined" ? "localhost" : window.location.hostname || "localhost";
}

function origin(): string {
  return typeof window === "undefined" ? "http://localhost:5173" : window.location.origin;
}

function inRecovery(user: User): boolean {
  return Boolean(user.recovery_until && Date.parse(user.recovery_until) > Date.now());
}

/** A path on this server with extra query parameters. */
function withQuery(path: string, params: Record<string, string>): string {
  const url = new URL(path || "/", origin());
  for (const [key, value] of Object.entries(params)) url.searchParams.set(key, value);
  return `${url.pathname}${url.search}`;
}

function takeReturn(): string | null {
  if (typeof window === "undefined") return null;
  try {
    const value = window.sessionStorage.getItem(RETURN_KEY);
    window.sessionStorage.removeItem(RETURN_KEY);
    return value;
  } catch {
    return null;
  }
}

function setReturn(value: string): void {
  try {
    window.sessionStorage.setItem(RETURN_KEY, value);
  } catch {
    // Storage unavailable: the reload lands without the outcome.
  }
}

export function createSignInMock(deps: SignInMockDeps): SignInMock {
  let requireOverride: SignInRequire | null = null;
  let requireUpdated: string | undefined;
  // The provider set up from the page three days ago, over a config.toml without one.
  let oidcOverride: OIDCConfig | null = {
    issuer: "https://id.example.com",
    client_id: "platform-panel",
    label: "Example ID",
    scopes: ["openid", "email", "profile"],
    allowed_domains: ["example.com"],
    allowed_groups: [],
    groups_claim: "groups",
    accounts: "link",
    default_role: "viewer",
  };
  let oidcUpdated: string | undefined = deps.minutesAgo(60 * 24 * 3);
  const secret: SignInSettings["client_secret"] = {
    set: true,
    locked: false,
    updated_at: deps.minutesAgo(60 * 24 * 3),
  };

  const passkeys: Record<string, Passkey[]> = {
    usr_ada: [
      {
        id: "pk_laptop",
        name: "Firefox on Linux",
        rp_id: hostname(),
        discoverable: true,
        backed_up: false,
        opens_key: true,
        created_at: deps.minutesAgo(60 * 24 * 12),
        last_used_at: deps.minutesAgo(60 * 3),
      },
      {
        id: "pk_phone",
        name: "iPhone",
        rp_id: hostname(),
        discoverable: true,
        backed_up: true,
        created_at: deps.minutesAgo(60 * 24 * 9),
        last_used_at: deps.minutesAgo(60 * 26),
      },
    ],
  };
  const identities: Record<string, SignInIdentity[]> = {
    usr_bob: [
      {
        id: "idn_bob",
        issuer: "https://id.example.com",
        email: "bob@example.com",
        created_at: deps.minutesAgo(60 * 24 * 3),
        last_used_at: deps.minutesAgo(42),
      },
    ],
  };
  // Open challenges: flow → the account a second step is for ("" = any passkey).
  const flows = new Map<string, string>();
  // Challenges for the secrets key: flow → the passkey that will answer.
  const keyFlows = new Map<string, string>();

  const oidc = (): OIDCConfig => oidcOverride ?? FILE_OIDC;
  const requireValue = (): SignInRequire => requireOverride ?? FILE_REQUIRE;
  const available = () => Boolean(oidc().issuer) && !secret.locked;

  const settings = (): SignInSettings => ({
    require: {
      value: requireValue(),
      file_value: FILE_REQUIRE,
      source: (requireOverride ? "override" : "file") as SettingSource,
      ...(requireOverride && requireUpdated ? { updated_at: requireUpdated } : {}),
    },
    oidc: {
      value: clone(oidc()),
      file_value: clone(FILE_OIDC),
      source: (oidcOverride ? "override" : "file") as SettingSource,
      ...(oidcOverride && oidcUpdated ? { updated_at: oidcUpdated } : {}),
    },
    client_secret: { ...secret },
    redirect_uri: `${origin()}/api/auth/oidc/callback`,
    passkeys: true,
    oidc_status: {
      enabled: Boolean(oidc().issuer),
      ...(oidc().issuer ? { label: oidc().label || hostOf(oidc().issuer) } : {}),
      available: available(),
      ...(oidc().issuer && secret.locked ? { reason: "secrets_locked" as const } : {}),
    },
  });

  const mine = (userId: string) => (passkeys[userId] ??= []);
  const linked = (userId: string) => (identities[userId] ??= []);
  /** A passkey as its owner sees it: it opens only a key that has slots. */
  const passkeyView = (passkey: Passkey): Passkey => {
    const { opens_key: opens, ...view } = clone(passkey);
    return opens && deps.slottedKey() ? { ...view, opens_key: true } : view;
  };
  const user = (userId: string) => deps.users().find((candidate) => candidate.id === userId);
  /** True when removing one more way in would leave the account none. */
  const lastWay = (userId: string) => {
    const account = user(userId);
    return !account?.has_password && mine(userId).length + linked(userId).length <= 1;
  };

  const challenge = (userId: string, request: Record<string, unknown>) => {
    const flow = `flw_${randomId(12)}`;
    flows.set(flow, userId);
    return { flow, options: { challenge: randomId(), rpId: hostname(), timeout: 300000, ...request } };
  };

  // What the page was reloaded for: a single sign-on that "came back".
  const returned = takeReturn();
  if (returned === "signin") {
    const target = deps.users().find((candidate) => linked(candidate.id).length && !candidate.disabled_at);
    if (target) deps.signIn(target.id);
  } else if (returned?.startsWith("link:")) {
    const userId = returned.slice("link:".length);
    const account = user(userId);
    if (account && !linked(userId).length) {
      linked(userId).push({
        id: deps.makeId("idn"),
        issuer: oidc().issuer || "https://id.example.com",
        email: account.email ?? `${account.username}@example.com`,
        created_at: deps.nowIso(),
      });
    }
  }

  const route = (method: string, pathname: string, body: unknown): MockResponse | null => {
    /* ── Sign-in ─────────────────────────────────────────────────────── */
    if (method === "POST" && pathname === "/api/auth/passkey/options") {
      if (!deps.accounts()) return fail(409, "no_accounts", "no user account exists yet");
      return { status: 200, body: challenge("", { userVerification: "required" }) };
    }
    if (method === "POST" && pathname === "/api/auth/passkey") {
      const input = bodyObject(body);
      const flow = String(input.flow ?? "");
      const target = flows.get(flow);
      flows.delete(flow);
      if (target === undefined || !input.credential) {
        return fail(401, "unauthorized", "the passkey sign-in ran out or was already used: start again");
      }
      // A passwordless sign-in is Ada with her passkey, as the demo has no other.
      const userId = target || deps.users().find((candidate) => mine(candidate.id).length)?.id;
      const account = userId ? user(userId) : undefined;
      if (!account || account.disabled_at) return fail(401, "unauthorized", "that passkey is not registered here");
      const passkey = mine(account.id)[0];
      if (passkey) passkey.last_used_at = deps.nowIso();
      deps.signIn(account.id);
      if (passkey?.opens_key && deps.slottedKey() === "locked") deps.openKey();
      return { status: 200, body: { user: clone(account) } };
    }
    if (method === "POST" && pathname === "/api/auth/oidc/start") {
      if (!deps.accounts()) return fail(409, "no_accounts", "no user account exists yet");
      if (!oidc().issuer) return fail(409, "oidc_off", "single sign-on is not configured");
      if (secret.locked) return fail(503, "secrets_locked", "the secrets key is locked");
      const next = String(bodyObject(body).next ?? "/") || "/";
      setReturn("signin");
      return { status: 200, body: { url: withQuery(next, {}) } };
    }

    /* ── Admin ───────────────────────────────────────────────────────── */
    if (pathname === "/api/admin/sign-in" || pathname.startsWith("/api/admin/sign-in/")) {
      const me = deps.current();
      if (deps.accounts() && me?.role !== "admin") {
        return fail(403, "role_forbidden", `only an admin can do this; your role is ${me?.role ?? "none"}`);
      }
      if (method === "GET" && pathname === "/api/admin/sign-in") return { status: 200, body: settings() };
      if (method === "PATCH" && pathname === "/api/admin/sign-in") {
        const input = bodyObject(body);
        let nextRequire = requireValue();
        let nextOidc = oidc();
        if (input.require !== undefined) {
          if (input.require !== "any" && input.require !== "strong") {
            return fail(400, "invalid_input", "invalid input: require must be any or strong");
          }
          nextRequire = input.require;
          if (nextRequire === "strong" && me && !mine(me.id).length && !linked(me.id).length) {
            return fail(
              400,
              "invalid_input",
              "invalid input: add a passkey or link single sign-on to your own account before requiring them, so you keep a way in",
            );
          }
        }
        if (input.oidc !== undefined) {
          const raw = bodyObject(input.oidc);
          const issuer = String(raw.issuer ?? "").trim().replace(/\/+$/, "");
          if (issuer && !/^https:\/\/[^/]+/.test(issuer) && !/^http:\/\/(localhost|127\.0\.0\.1|\[::1\])(:\d+)?(\/|$)/.test(issuer)) {
            return fail(400, "invalid_input", "invalid input: issuer must be an https URL (http only for this machine)");
          }
          const clientId = String(raw.client_id ?? "").trim();
          if (issuer && !clientId) return fail(400, "invalid_input", "invalid input: client_id is required with an issuer");
          const scopes = strings(raw.scopes);
          nextOidc = {
            issuer,
            client_id: clientId,
            label: String(raw.label ?? "").trim(),
            scopes: scopes.length ? scopes : [...FILE_OIDC.scopes],
            allowed_domains: strings(raw.allowed_domains).map((domain) => domain.toLowerCase()),
            allowed_groups: strings(raw.allowed_groups),
            groups_claim: String(raw.groups_claim ?? "").trim() || "groups",
            accounts: raw.accounts === "create" ? "create" : "link",
            default_role: raw.default_role === "operator" ? "operator" : "viewer",
          };
        }
        const now = deps.nowIso();
        if (input.require !== undefined) {
          requireOverride = nextRequire === FILE_REQUIRE ? null : nextRequire;
          requireUpdated = now;
        }
        if (input.oidc !== undefined) {
          oidcOverride = JSON.stringify(nextOidc) === JSON.stringify(FILE_OIDC) ? null : nextOidc;
          oidcUpdated = now;
        }
        deps.emit("settings.updated");
        return { status: 200, body: settings() };
      }
      if (pathname === "/api/admin/sign-in/oidc-secret") {
        if (method === "PUT") {
          const value = String(bodyObject(body).secret ?? "");
          if (!value.trim()) return fail(400, "invalid_input", "invalid input: secret is empty");
          if (value.length > 4096) return fail(400, "invalid_input", "invalid input: secret is longer than 4 KiB");
          if (secret.locked) return fail(503, "secrets_locked", "the secrets key is locked");
          secret.set = true;
          secret.updated_at = deps.nowIso();
          deps.emit("settings.updated");
          return { status: 200, body: settings() };
        }
        if (method === "DELETE") {
          secret.set = false;
          delete secret.updated_at;
          deps.emit("settings.updated");
          return { status: 200, body: settings() };
        }
      }
      if (method === "POST" && pathname === "/api/admin/sign-in/oidc-check") {
        const issuer = oidc().issuer;
        if (!issuer) return { status: 200, body: { ok: false, error: "single sign-on is off: no issuer is saved" } };
        return {
          status: 200,
          body: { ok: true, issuer, authorization_endpoint: `${issuer}/oauth2/authorize` },
        };
      }
      return null;
    }

    /* ── Your sign-in methods ────────────────────────────────────────── */
    const ownRoutes = ["/api/me/passkeys", "/api/me/identities", "/api/me/secrets-key/passkey"];
    if (!ownRoutes.some((prefix) => pathname.startsWith(prefix))) return null;
    const me = deps.current();
    if (!me) {
      return fail(400, "no_account", "this request is not signed in to a user account");
    }
    if (pathname === "/api/me/passkeys" && method === "GET") {
      return { status: 200, body: { passkeys: mine(me.id).map(passkeyView) } };
    }
    if (pathname === "/api/me/passkeys/options" && method === "POST") {
      if (mine(me.id).length >= 20) return fail(400, "invalid_input", "invalid input: an account holds at most 20 passkeys");
      return {
        status: 200,
        body: challenge(me.id, {
          rp: { id: hostname(), name: "Delta Agent" },
          user: { id: randomId(16), name: me.username, displayName: me.display_name || me.username },
          pubKeyCredParams: [
            { type: "public-key", alg: -7 },
            { type: "public-key", alg: -257 },
          ],
          excludeCredentials: mine(me.id).map((passkey) => ({ type: "public-key", id: randomId(16) + passkey.id.slice(-2) })),
          authenticatorSelection: { residentKey: "preferred", userVerification: "preferred" },
          attestation: "none",
        }),
      };
    }
    if (pathname === "/api/me/passkeys" && method === "POST") {
      const input = bodyObject(body);
      const flow = String(input.flow ?? "");
      if (flows.get(flow) !== me.id || !input.credential) {
        flows.delete(flow);
        return fail(400, "invalid_input", "invalid input: the passkey challenge ran out or was already used; try again");
      }
      flows.delete(flow);
      const name = String(input.name ?? "").trim();
      if (!name || name.length > 80) return fail(400, "invalid_input", "invalid input: name the passkey in 1 to 80 characters");
      const passkey: Passkey = {
        id: deps.makeId("pk"),
        name,
        rp_id: hostname(),
        discoverable: true,
        backed_up: /iphone|ipad|mac|android|chrome/i.test(name),
        created_at: deps.nowIso(),
      };
      mine(me.id).push(passkey);
      deps.emit("users.updated");
      const confirm = me.role === "admin" && deps.slottedKey() === "open";
      return { status: 201, body: { ...passkeyView(passkey), ...(confirm ? { confirm_key: true } : {}) } };
    }
    const passkeyMatch = pathname.match(/^\/api\/me\/passkeys\/([^/]+)$/);
    if (passkeyMatch) {
      const id = decodeURIComponent(passkeyMatch[1]!);
      const list = mine(me.id);
      const index = list.findIndex((passkey) => passkey.id === id);
      if (index < 0) return fail(404, "not_found", "not found");
      if (method === "PATCH") {
        const name = String(bodyObject(body).name ?? "").trim();
        if (!name || name.length > 80) return fail(400, "invalid_input", "invalid input: name the passkey in 1 to 80 characters");
        list[index] = { ...list[index]!, name };
        deps.emit("users.updated");
        return { status: 200, body: passkeyView(list[index]!) };
      }
      if (method === "DELETE") {
        if (lastWay(me.id)) {
          return fail(400, "invalid_input", "invalid input: this is the last way your account signs in: add another passkey or a password first");
        }
        list.splice(index, 1);
        deps.emit("users.updated");
        return { status: 200, body: { deleted: true, id } };
      }
      return null;
    }
    if (pathname === "/api/me/secrets-key/passkey/options" && method === "POST") {
      const key = deps.slottedKey();
      const id = String(bodyObject(body).passkey ?? "");
      const usable = mine(me.id).filter((passkey) => (!id || passkey.id === id) && (key === "open" || passkey.opens_key));
      if (me.role !== "admin" || !key || !usable.length) {
        return fail(409, "conflict", "none of your passkeys opens the secrets key: enter your password, or sign in with the operator token");
      }
      const started = challenge(me.id, { userVerification: "required" });
      keyFlows.set(started.flow, usable[0]!.id);
      return { status: 200, body: started };
    }
    if (pathname === "/api/me/secrets-key/passkey" && method === "POST") {
      const flow = String(bodyObject(body).flow ?? "");
      const passkey = mine(me.id).find((candidate) => candidate.id === keyFlows.get(flow));
      keyFlows.delete(flow);
      flows.delete(flow);
      if (!passkey) return fail(400, "invalid_input", "invalid input: the passkey took too long or was already used; start again");
      passkey.opens_key = true;
      passkey.last_used_at = deps.nowIso();
      deps.emit("users.updated");
      return { status: 200, body: deps.openKey() };
    }
    if (pathname === "/api/me/identities" && method === "GET") {
      return { status: 200, body: { identities: clone(linked(me.id)) } };
    }
    if (pathname === "/api/me/identities/oidc" && method === "POST") {
      if (!oidc().issuer) return fail(409, "oidc_off", "single sign-on is not configured");
      if (secret.locked) return fail(503, "secrets_locked", "the secrets key is locked");
      const next = String(bodyObject(body).next ?? "/") || "/";
      // Linking the provider account this one already holds changes nothing.
      if (!linked(me.id).length) setReturn(`link:${me.id}`);
      return { status: 200, body: { url: withQuery(next, { sso_linked: "1" }) } };
    }
    const identityMatch = pathname.match(/^\/api\/me\/identities\/([^/]+)$/);
    if (identityMatch && method === "DELETE") {
      const id = decodeURIComponent(identityMatch[1]!);
      const list = linked(me.id);
      const index = list.findIndex((identity) => identity.id === id);
      if (index < 0) return fail(404, "not_found", "not found");
      if (lastWay(me.id)) {
        return fail(400, "invalid_input", "invalid input: this is the last way your account signs in: add a passkey or ask an admin for a password first");
      }
      list.splice(index, 1);
      deps.emit("users.updated");
      return { status: 200, body: { deleted: true, id } };
    }
    return null;
  };

  return {
    require: requireValue,
    methods: () => ({
      passkey: true,
      oidc: oidc().issuer
        ? {
            label: oidc().label || hostOf(oidc().issuer),
            available: available(),
            ...(secret.locked ? { reason: "secrets_locked" as const } : {}),
          }
        : null,
    }),
    counts: (userId) => ({ passkeys: mine(userId).length, identities: linked(userId).length }),
    keyPasskeyHosts: (userId) =>
      mine(userId)
        .filter((passkey) => passkey.opens_key)
        .map((passkey) => passkey.rp_id),
    afterPassword(account) {
      if (inRecovery(account)) return null;
      const all = mine(account.id);
      const here = all.filter((passkey) => passkey.rp_id === hostname());
      if (here.length) {
        return {
          status: 200,
          body: {
            second_factor: challenge(account.id, {
              userVerification: "discouraged",
              allowCredentials: here.map((passkey) => ({ type: "public-key", id: randomId(16) + passkey.id.slice(-2) })),
            }),
          },
        };
      }
      if (all.length) {
        const hosts = [...new Set(all.map((passkey) => passkey.rp_id))].join(", ");
        return fail(
          403,
          "passkey_elsewhere",
          `this account confirms its password with a passkey, and its passkeys work at ${hosts} only: sign in there`,
        );
      }
      if (requireValue() === "strong") {
        return fail(403, "strong_sign_in_required", "a password alone does not sign in here: use a passkey or single sign-on");
      }
      return null;
    },
    reset(keys) {
      if (keys.includes("auth.require")) {
        requireOverride = null;
        requireUpdated = undefined;
      }
      if (keys.includes("auth.oidc")) {
        oidcOverride = null;
        oidcUpdated = undefined;
      }
      deps.emit("settings.updated");
    },
    route,
  };
}
