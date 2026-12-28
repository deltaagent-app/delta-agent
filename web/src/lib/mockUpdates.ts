/*
 * Mock of the release check and What's new (GET /api/updates, POST
 * /api/updates/check, GET /api/updates/whats-new, POST
 * /api/updates/whats-new/seen). The fixture build is one release behind the
 * manifest, so the rail badge and Settings › Updates show an upgrade without
 * any network. `?whats-new=1` starts with the running version's notes unseen
 * so the dialog opens as after an upgrade.
 */
import type { ServerEventType, UpdateStatus, UserRole, WhatsNew } from "./api";
import type { MockResponse } from "./mock";

const CURRENT = "1.4.2";
const LATEST = "1.5.0";

const NOTES = [
  "### Added",
  "",
  "- **A quiet update check.** Settings › Updates can check the public release manifest once a day, and the rail footer shows when a newer release exists. It is off by default and sends no identifier.",
  "- **What's new.** After an upgrade, the release notes open once; Settings › Updates keeps them at hand.",
  "- **One-step upgrades.** `delta-agent update` upgrades an install-script install and prints the command to run for Homebrew and `go install`.",
  "",
  "### Fixed",
  "",
  "- A running terminal host reports when it still runs older code and says when it is safe to restart.",
  "- Long task titles wrap in the dashboard's waiting list instead of clipping.",
].join("\n");

function fail(status: number, code: string, message: string): MockResponse {
  return { status, body: { error: { code, message } } };
}

function readUnseen(): boolean {
  if (typeof window === "undefined") return false;
  try {
    return new URLSearchParams(window.location.search).get("whats-new") === "1";
  } catch {
    return false;
  }
}

export interface UpdatesMockDeps {
  nowIso(): string;
  minutesAgo(minutes: number): string;
  emit(type: ServerEventType): void;
  /** [updates] check from the live settings fixture. */
  checkEnabled(): boolean;
  /** [network] offline from the live settings fixture. */
  offline(): boolean;
  /** The signed-in person's role in the accounts preview, or null without accounts. */
  role(): UserRole | null;
}

export interface UpdatesMock {
  status(): UpdateStatus;
  route(method: string, pathname: string): MockResponse | null;
}

export function createUpdatesMock(deps: UpdatesMockDeps): UpdatesMock {
  const releasedAt = deps.minutesAgo(60 * 24 * 6);
  let checkedAt = deps.minutesAgo(60 * 2);
  let lastError = "";
  let unseen = readUnseen();

  const status = (): UpdateStatus => ({
    current_version: CURRENT,
    check_enabled: deps.checkEnabled(),
    offline: deps.offline(),
    manifest_configured: true,
    available: true,
    latest_version: LATEST,
    released_at: releasedAt,
    release_url: "https://github.com/deltaagent-app/delta-agent/releases/tag/v1.5.0",
    install_url:
      "https://gitlab.example.com/platform/platform/-/packages/generic/delta-agent/1.5.0/install.sh",
    checked_at: checkedAt,
    ...(lastError ? { last_error: lastError } : {}),
  });

  const notes = (): WhatsNew => ({
    version: CURRENT,
    notes: NOTES,
    unseen,
  });

  return {
    status,
    route(method, pathname) {
      if (method === "GET" && pathname === "/api/updates") {
        return { status: 200, body: status() };
      }
      if (method === "POST" && pathname === "/api/updates/check") {
        const role = deps.role();
        if (role && role !== "admin") {
          return fail(403, "role_forbidden", `only an admin can do this; your role is ${role}`);
        }
        if (deps.offline()) {
          return fail(409, "network_offline", "Offline mode blocks this request.");
        }
        checkedAt = deps.nowIso();
        lastError = "";
        deps.emit("updates.updated");
        return { status: 200, body: status() };
      }
      if (method === "GET" && pathname === "/api/updates/whats-new") {
        return { status: 200, body: notes() };
      }
      if (method === "POST" && pathname === "/api/updates/whats-new/seen") {
        const role = deps.role();
        if (role === "viewer") {
          return fail(403, "role_forbidden", `a viewer cannot change this; your role is ${role}`);
        }
        unseen = false;
        deps.emit("updates.updated");
        return { status: 200, body: notes() };
      }
      return null;
    },
  };
}
