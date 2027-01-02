/*
 * Mock of user accounts and roles: sign-in with a username and
 * password, GET/POST/PATCH/DELETE /api/users, GET /api/users/directory and
 * the signed-in person's own account under /api/me.
 *
 * Accounts are off by default, so the mock behaves like an instance without
 * them. `?accounts=1` previews a team (Ada the admin, Bob an operator, Cy a
 * viewer) signed in as Ada; `?role=operator` or `?role=viewer` signs in as
 * Bob or Cy instead, to review what each role sees. `?accounts=0` turns the
 * preview off. With `?auth=1` as well, the sign-in gate shows first: any of
 * the three usernames with a password of ten characters or more signs in
 * (Ada then confirms with a passkey, mockSignIn.ts). Bob signs in through
 * single sign-on; Cy's password was set by an admin this morning, so it
 * still signs in alone where strong sign-in is required.
 *
 * Cy is limited to Atlas as a viewer (project membership), so
 * `?role=viewer` also shows what a person limited to one project sees.
 * `?role=member` signs in as Dee, an operator in Atlas and only a viewer in
 * Pulse: Agent chat then offers Atlas, never Pulse, to file into.
 */
import type {
  CreatedUserToken,
  PersonRef,
  ProjectGrant,
  User,
  UserDirectoryEntry,
  UserRole,
  UserSession,
  UserToken,
} from "./api";
import type { MockResponse } from "./mock";
import { BASE64URL, randomText } from "./mockRandom";
import { validTimeZone as knownZone } from "./quietHours";

export interface UsersMockDeps {
  minutesAgo(minutes: number): string;
  nowIso(): string;
  makeId(prefix: string): string;
  /** True for a project the mock knows, so a grant can name it. */
  projectExists(id: string): boolean;
}

export interface UsersMock {
  /** True when the accounts preview is on (?accounts=1). */
  enabled(): boolean;
  /** The signed-in person in the preview, if any. */
  current(): User | null;
  /** Marks the preview signed in or out. */
  setSignedIn(on: boolean): void;
  /** Signs the preview in as an account (a passkey or single sign-on). */
  signInAs(id: string): void;
  /** Every account of the preview. */
  all(): User[];
  /** An account by id, as rows that point at one name it. */
  person(id: string): PersonRef | undefined;
  route(method: string, pathname: string, body: unknown): MockResponse | null;
}

const ACCOUNTS_KEY = "platform.mock-accounts";
const ROLE_KEY = "platform.mock-role";

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function bodyObject(body: unknown): Record<string, unknown> {
  return body && typeof body === "object" ? (body as Record<string, unknown>) : {};
}

function clone<T>(value: T): T {
  return JSON.parse(JSON.stringify(value)) as T;
}

function isRole(value: unknown): value is UserRole {
  return value === "admin" || value === "operator" || value === "viewer";
}

/** An email as the server stores it, or an error for one it refuses. */
function readEmail(value: unknown): { email: string } | { error: string } {
  const email = String(value ?? "").trim().toLowerCase();
  if (email && !/^[^\s@]+@[^\s@]+\.[^\s@]+$/.test(email)) return { error: "invalid input: that is not an email address" };
  return { email };
}

/** A password an admin set signs in alone for 24 hours. */
const RECOVERY_MINUTES = 24 * 60;

const RANK: Record<UserRole, number> = { viewer: 1, operator: 2, admin: 3 };

/**
 * The project fields of a create or update, checked as the server
 * checks them: an admin has every project, grants need a limited account,
 * and each grant names a known project once with a role no higher than the
 * account's. Returns the problem, or the fields to store.
 */
function projectAccess(
  input: Record<string, unknown>,
  role: UserRole,
  before: Pick<User, "all_projects" | "projects"> | null,
  projectExists: (id: string) => boolean,
): { error: string } | { all_projects: boolean; projects?: ProjectGrant[] } {
  const all = typeof input.all_projects === "boolean" ? input.all_projects : (before?.all_projects ?? true);
  if (role === "admin") {
    if (input.all_projects === false) return { error: "invalid input: an admin always has every project" };
    return { all_projects: true };
  }
  const given = Array.isArray(input.projects) ? (input.projects as Record<string, unknown>[]) : null;
  if (all) {
    if (given?.length) return { error: "invalid input: projects need all_projects false" };
    return { all_projects: true };
  }
  let grants: ProjectGrant[] = given
    ? given.map((g) => ({ project_id: String(g.project_id ?? ""), role: g.role as ProjectGrant["role"] }))
    : (before?.projects ?? []).map((g) => ({ ...g }));
  const seen = new Set<string>();
  for (const g of grants) {
    if (!g.project_id) return { error: "invalid input: each project needs a project_id" };
    if (seen.has(g.project_id)) return { error: `invalid input: project ${g.project_id} is listed twice` };
    seen.add(g.project_id);
    if (g.role !== "viewer" && g.role !== "operator") {
      return { error: "invalid input: a project role must be viewer or operator" };
    }
    if (given && RANK[g.role] > RANK[role]) {
      return { error: `invalid input: a ${role} cannot be an ${g.role} in a project` };
    }
    if (!projectExists(g.project_id)) return { error: `invalid input: project ${g.project_id} not found` };
  }
  // Lowering the account's role lowers its grants with it.
  grants = grants.map((g) => (RANK[g.role] > RANK[role] ? { ...g, role: "viewer" } : g));
  return { all_projects: false, projects: grants };
}

function readFlag(key: string, param: string): string | null {
  if (typeof window === "undefined") return null;
  try {
    const runtime = new URLSearchParams(window.location.search).get(param);
    if (runtime === "0") window.sessionStorage.removeItem(key);
    else if (runtime) window.sessionStorage.setItem(key, runtime);
    return window.sessionStorage.getItem(key);
  } catch {
    return null;
  }
}

export const MOCK_ADA = { id: "usr_ada", name: "Ada Lovelace" };

export function createUsersMock(deps: UsersMockDeps): UsersMock {
  const users: User[] = [
    {
      id: MOCK_ADA.id,
      username: "ada",
      display_name: MOCK_ADA.name,
      email: "ada@example.com",
      role: "admin",
      has_password: true,
      all_projects: true,
      last_seen_at: deps.minutesAgo(1),
      created_at: deps.minutesAgo(60 * 24 * 30),
      updated_at: deps.minutesAgo(60 * 24 * 30),
    },
    {
      id: "usr_bob",
      username: "bob",
      display_name: "Bob Okafor",
      email: "bob@example.com",
      role: "operator",
      has_password: true,
      all_projects: true,
      last_seen_at: deps.minutesAgo(42),
      created_at: deps.minutesAgo(60 * 24 * 20),
      updated_at: deps.minutesAgo(60 * 24 * 2),
    },
    {
      id: "usr_cy",
      username: "cy",
      display_name: "",
      role: "viewer",
      has_password: true,
      recovery_until: deps.minutesAgo(-(RECOVERY_MINUTES - 4 * 60)),
      all_projects: false,
      projects: [{ project_id: "prj_mock_atlas", role: "viewer" }],
      created_at: deps.minutesAgo(60 * 24 * 3),
      updated_at: deps.minutesAgo(4 * 60),
    },
    {
      id: "usr_dee",
      username: "dee",
      display_name: "Dee Marsh",
      email: "dee@example.com",
      role: "operator",
      has_password: true,
      all_projects: false,
      projects: [
        { project_id: "prj_mock_atlas", role: "operator" },
        { project_id: "prj_mock_pulse", role: "viewer" },
      ],
      last_seen_at: deps.minutesAgo(15),
      created_at: deps.minutesAgo(60 * 24 * 6),
      updated_at: deps.minutesAgo(60 * 24 * 6),
    },
  ];
  const tokens: Record<string, UserToken[]> = {
    usr_ada: [
      {
        id: "utk_ci",
        user_id: "usr_ada",
        name: "CI release job",
        prefix: "plu_x7Kq2m",
        created_at: deps.minutesAgo(60 * 24 * 9),
        last_used_at: deps.minutesAgo(180),
      },
    ],
  };
  const sessions: UserSession[] = [
    {
      id: "a1b2c3d4e5f6",
      user_agent: "Firefox on Linux",
      method: "password+passkey",
      created_at: deps.minutesAgo(60 * 24 * 2),
      last_seen_at: deps.minutesAgo(1),
      expires_at: deps.minutesAgo(-60 * 24 * 28),
      current: true,
    },
    {
      id: "0f9e8d7c6b5a",
      user_agent: "Safari on iPhone",
      method: "passkey",
      created_at: deps.minutesAgo(60 * 24 * 6),
      last_seen_at: deps.minutesAgo(60 * 5),
      expires_at: deps.minutesAgo(-60 * 24 * 24),
    },
  ];
  let signedIn = true;
  let chosen: string | null = null;

  const enabled = () => readFlag(ACCOUNTS_KEY, "accounts") === "1";
  const current = (): User | null => {
    if (!enabled() || !signedIn) return null;
    if (chosen) return users.find((u) => u.id === chosen) ?? null;
    const role = readFlag(ROLE_KEY, "role");
    if (role === "member") return users.find((u) => u.username === "dee") ?? null;
    const byRole = isRole(role) ? users.find((u) => u.role === role) : undefined;
    return byRole ?? users[0] ?? null;
  };
  const directory = (): UserDirectoryEntry[] =>
    users.map((u) => ({
      id: u.id,
      username: u.username,
      display_name: u.display_name,
      role: u.role,
      ...(u.disabled_at ? { disabled: true } : {}),
    }));
  const enabledAdmins = (except?: string) =>
    users.filter((u) => u.role === "admin" && !u.disabled_at && u.id !== except).length;
  const deleted = (id: string): MockResponse => ({ status: 200, body: { deleted: true, id } });

  return {
    enabled,
    current,
    setSignedIn(on) {
      signedIn = on;
      if (!on) chosen = null;
    },
    signInAs(id) {
      signedIn = true;
      chosen = id;
    },
    all: () => users,
    person(id) {
      const u = users.find((candidate) => candidate.id === id);
      if (!u) return undefined;
      return { id: u.id, name: u.display_name || u.username, ...(u.disabled_at ? { disabled: true } : {}) };
    },
    route(method, pathname, body) {
      if (method === "POST" && pathname === "/api/auth/login") {
        if (!enabled()) return fail(409, "no_accounts", "no user account exists yet; sign in with the operator token");
        const input = bodyObject(body);
        const name = String(input.username ?? "").trim().toLowerCase();
        const user = users.find((u) => u.username === name && !u.disabled_at);
        if (!user || !user.has_password || String(input.password ?? "").length < 10) {
          return fail(401, "unauthorized", "the username or password is wrong");
        }
        signedIn = true;
        chosen = user.id;
        return { status: 200, body: { user: clone(user) } };
      }
      if (method === "POST" && pathname === "/api/auth/logout") {
        signedIn = false;
        chosen = null;
        return { status: 200, body: { ok: true } };
      }
      if (!pathname.startsWith("/api/users") && pathname !== "/api/me" && !pathname.startsWith("/api/me/")) return null;

      const me = current();
      if (pathname === "/api/users/directory" && method === "GET") {
        return { status: 200, body: { users: directory() } };
      }
      if (pathname === "/api/users" || pathname.startsWith("/api/users/")) {
        if (enabled() && me?.role !== "admin") {
          return fail(403, "role_forbidden", `only an admin can do this; your role is ${me?.role ?? "none"}`);
        }
        if (pathname === "/api/users" && method === "GET") {
          return { status: 200, body: { users: enabled() ? clone(users) : [] } };
        }
        if (pathname === "/api/users" && method === "POST") {
          const input = bodyObject(body);
          const username = String(input.username ?? "").trim().toLowerCase();
          const role = input.role;
          if (!/^[a-z0-9][a-z0-9._-]{0,39}$/.test(username)) {
            return fail(400, "invalid_input", "invalid input: use letters, digits, '.', '_' and '-'");
          }
          if (!isRole(role)) return fail(400, "invalid_input", "invalid input: role must be admin, operator or viewer");
          const password = String(input.password ?? "");
          // Only the first account needs a password; a later one may sign in through single sign-on.
          if ((password || !enabled()) && password.length < 10) {
            return fail(400, "invalid_input", "invalid input: password does not meet the rules: at least 10 characters");
          }
          if (!enabled() && role !== "admin") {
            return fail(400, "invalid_input", "invalid input: the first account must be an admin: it switches sign-in on for everyone");
          }
          if (enabled() && users.some((u) => u.username === username)) {
            return fail(409, "duplicate_name", `the username "${username}" is taken`);
          }
          const email = readEmail(input.email);
          if ("error" in email) return fail(400, "invalid_input", email.error);
          if (email.email && enabled() && users.some((u) => u.email === email.email)) {
            return fail(409, "duplicate_name", `another account has the email ${email.email}`);
          }
          const access = projectAccess(input, role, null, deps.projectExists);
          if ("error" in access) return fail(400, "invalid_input", access.error);
          const now = deps.nowIso();
          const user: User = {
            id: deps.makeId("usr"),
            username,
            display_name: String(input.display_name ?? "").trim(),
            ...(email.email ? { email: email.email } : {}),
            role,
            has_password: Boolean(password),
            ...access,
            ...(password && enabled() ? { recovery_until: deps.minutesAgo(-RECOVERY_MINUTES) } : {}),
            created_at: now,
            updated_at: now,
          };
          if (!enabled()) {
            // The first account switches the preview on, signed in as it.
            users.splice(0, users.length, user);
            try {
              window.sessionStorage.setItem(ACCOUNTS_KEY, "1");
            } catch {
              /* storage unavailable */
            }
            chosen = user.id;
            signedIn = true;
          } else {
            users.push(user);
          }
          return { status: 201, body: clone(user) };
        }
        const id = decodeURIComponent(pathname.slice("/api/users/".length));
        const index = users.findIndex((u) => u.id === id);
        if (index < 0) return fail(404, "not_found", "not found");
        const user = users[index]!;
        if (method === "PATCH") {
          const input = bodyObject(body);
          const next = { ...user };
          if (typeof input.display_name === "string") next.display_name = input.display_name.trim();
          if (input.role !== undefined) {
            if (!isRole(input.role)) return fail(400, "invalid_input", "invalid input: role must be admin, operator or viewer");
            next.role = input.role;
          }
          if (typeof input.disabled === "boolean") {
            next.disabled_at = input.disabled ? (user.disabled_at ?? deps.nowIso()) : undefined;
          }
          if (typeof input.password === "string" && input.password.length < 10) {
            return fail(400, "invalid_input", "invalid input: password does not meet the rules: at least 10 characters");
          }
          if (typeof input.password === "string") {
            next.has_password = true;
            next.recovery_until = deps.minutesAgo(-RECOVERY_MINUTES);
          }
          if (input.email !== undefined) {
            const email = readEmail(input.email);
            if ("error" in email) return fail(400, "invalid_input", email.error);
            if (email.email && users.some((u) => u.id !== user.id && u.email === email.email)) {
              return fail(409, "duplicate_name", `another account has the email ${email.email}`);
            }
            if (email.email) next.email = email.email;
            else delete next.email;
          }
          const access = projectAccess(input, next.role, user, deps.projectExists);
          if ("error" in access) return fail(400, "invalid_input", access.error);
          next.all_projects = access.all_projects;
          if (access.projects) next.projects = access.projects;
          else delete next.projects;
          const wasAdmin = user.role === "admin" && !user.disabled_at;
          const isAdmin = next.role === "admin" && !next.disabled_at;
          if (wasAdmin && !isAdmin && enabledAdmins(user.id) === 0) {
            return fail(400, "invalid_input", "invalid input: keep at least one enabled admin: make another account an admin first");
          }
          next.updated_at = deps.nowIso();
          users[index] = next;
          return { status: 200, body: clone(next) };
        }
        if (method === "DELETE") {
          if (user.role === "admin" && !user.disabled_at && enabledAdmins(user.id) === 0) {
            return fail(400, "invalid_input", "invalid input: keep at least one enabled admin: make another account an admin first");
          }
          users.splice(index, 1);
          return deleted(id);
        }
        return null;
      }

      // /api/me…
      if (!me) {
        return fail(
          400,
          "no_account",
          "this request is not signed in to a user account: the operator token and an instance without accounts have none",
        );
      }
      if (pathname === "/api/me" && method === "GET") return { status: 200, body: clone(me) };
      if (pathname === "/api/me" && method === "PATCH") {
        const input = bodyObject(body);
        if (typeof input.timezone === "string") {
          const zone = input.timezone.trim();
          if (zone && (zone.toLowerCase() === "local" || !knownZone(zone))) {
            return fail(400, "invalid_input", `timezone "${zone}" is not a known IANA zone`);
          }
          if (zone) me.timezone = zone;
          else delete me.timezone;
        }
        if (typeof input.display_name === "string") me.display_name = input.display_name.trim();
        me.updated_at = deps.nowIso();
        return { status: 200, body: clone(me) };
      }
      if (pathname === "/api/me/password" && method === "POST") {
        const input = bodyObject(body);
        if (!me.has_password) {
          return fail(400, "invalid_input", "invalid input: your account has no password; an admin can set one");
        }
        if (String(input.current_password ?? "").length < 10) {
          return fail(400, "invalid_input", "invalid input: the current password is wrong");
        }
        if (String(input.new_password ?? "").length < 10) {
          return fail(400, "invalid_input", "invalid input: password does not meet the rules: at least 10 characters");
        }
        sessions.splice(0, sessions.length, ...sessions.filter((s) => s.current));
        return { status: 200, body: { ok: true } };
      }
      if (pathname === "/api/me/sessions" && method === "GET") {
        return { status: 200, body: { sessions: clone(sessions) } };
      }
      if (pathname === "/api/me/sessions/sign-out-others" && method === "POST") {
        const before = sessions.length;
        sessions.splice(0, sessions.length, ...sessions.filter((s) => s.current));
        return { status: 200, body: { ended: before - sessions.length } };
      }
      if (pathname.startsWith("/api/me/sessions/") && method === "DELETE") {
        const id = decodeURIComponent(pathname.slice("/api/me/sessions/".length));
        const index = sessions.findIndex((s) => s.id === id);
        if (index < 0) return fail(404, "not_found", "not found");
        sessions.splice(index, 1);
        return deleted(id);
      }
      const mine = (tokens[me.id] ??= []);
      if (pathname === "/api/me/tokens" && method === "GET") {
        return { status: 200, body: { tokens: clone(mine) } };
      }
      if (pathname === "/api/me/tokens" && method === "POST") {
        const input = bodyObject(body);
        const name = String(input.name ?? "").trim();
        if (!name) return fail(400, "invalid_input", "invalid input: name the token in 1 to 80 characters");
        const days = Number(input.expires_in_days ?? 0);
        const secret = `plu_${randomText(BASE64URL, 43)}`;
        const created: CreatedUserToken = {
          id: deps.makeId("utk"),
          user_id: me.id,
          name,
          prefix: secret.slice(0, 10),
          created_at: deps.nowIso(),
          ...(days > 0 ? { expires_at: deps.minutesAgo(-days * 24 * 60) } : {}),
          token: secret,
        };
        const { token: _token, ...stored } = created;
        void _token;
        mine.unshift(stored);
        return { status: 201, body: created };
      }
      if (pathname.startsWith("/api/me/tokens/") && method === "DELETE") {
        const id = decodeURIComponent(pathname.slice("/api/me/tokens/".length));
        const index = mine.findIndex((t) => t.id === id);
        if (index < 0) return fail(404, "not_found", "not found");
        mine.splice(index, 1);
        return deleted(id);
      }
      return null;
    },
  };
}
