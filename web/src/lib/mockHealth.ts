/*
 * Mock of Settings › Health (GET /api/health/checks, POST /api/health/fix)
 * and of Report a problem (GET /api/support/report, /api/support/bundle)
 * and the dashboard's health summary. The fixture shows each kind of
 * finding but a failure (tasks run here, so nothing fails): warnings with a
 * command, a server fix or a link to another setting, notes, and the
 * container probes that run only when asked. A fix turns its check OK; "Check again" keeps what was fixed.
 * The diagnostics download is written by the page itself in mock mode.
 *
 * Each text carries the message the server words it by (`_msg`, a
 * `server.health.*` key of en.json), as a real server sends it.
 */
import type { HealthCheck, HealthReport, HealthStatus, HealthSummary, ServerMessage } from "./api";
import type { MockResponse } from "./mock";

const DATA = "/home/dev/.local/share/delta-agent";

/** A server message: its key without the `server.health.` prefix. */
function msg(key: string, params?: ServerMessage["params"]): ServerMessage {
  return params ? { code: `server.health.${key}`, params } : { code: `server.health.${key}` };
}

const STALE_RULES = { source: "/home/dev/.config/herdr/agent-detection/claude.toml", active: "2026.10.11.1", remote: "2026.10.12.1" };

function checks(): HealthCheck[] {
  return [
    {
      id: "runtime.ping",
      group: "runtime",
      status: "ok",
      title: "herdr",
      title_msg: msg("runtime.title", { backend: "herdr" }),
      summary: "herdr 0.9.0, protocol 22",
      summary_msg: msg("runtime.ping", { backend: "herdr", version: "0.9.0", protocol: "22" }),
    },
    {
      id: "runtime.session",
      group: "runtime",
      status: "ok",
      title: "Session",
      title_msg: msg("runtime.session.title"),
      summary: "session state: 3 workspaces, 4 panes, 1 agent",
      summary_msg: msg("runtime.session", { workspaces: 3, panes: 4, agents: 1 }),
    },
    {
      id: "runtime.claude_rules",
      group: "runtime",
      status: "warn",
      title: "herdr's Claude rules",
      title_msg: msg("runtime.claudeRules.title"),
      summary: `herdr claude rules: local override ${STALE_RULES.source} holds ${STALE_RULES.active} while herdr downloaded ${STALE_RULES.remote}; rebuild the override from the new rules (see docs/notes/herdr.md, "Questions herdr reports as idle")`,
      summary_msg: msg("runtime.claudeRules.behind", STALE_RULES),
      explain:
        "herdr recognises Claude's dialogs by these rules; while a stale local override shadows them, fixes for other dialogs stop arriving and those dialogs can go unnoticed.",
      explain_msg: msg("runtime.claudeRules.stale.explain"),
      fix: {
        text: "Update or delete the local override (docs/notes/herdr.md), then reload herdr's rules",
        text_msg: msg("runtime.claudeRules.stale.fix"),
        command: "herdr server reload-agent-manifests",
      },
    },
    {
      id: "agent.claude.installed",
      group: "agents",
      status: "ok",
      title: "Claude Code",
      summary: "agent claude    /usr/bin/claude (2.1.346)",
      summary_msg: msg("agent.atVersion", { kind: "claude", path: "/usr/bin/claude", version: "2.1.346" }),
    },
    {
      id: "agent.claude.signed_in",
      group: "agents",
      status: "ok",
      title: "Claude Code sign-in",
      title_msg: msg("agent.signIn.title", { agent: "Claude Code" }),
      summary: "Claude Code is signed in (Claude account (Max))",
      summary_msg: msg("agent.signedIn.method", { agent: "Claude Code", method: "Claude account (Max)" }),
    },
    {
      id: "agent.codex.installed",
      group: "agents",
      status: "warn",
      title: "Codex",
      summary: 'agent codex     not found in PATH (binary "codex")',
      summary_msg: msg("agent.missing", { kind: "codex", binary: '"codex"' }),
      explain:
        "Codex is enabled, so tasks may pick it, but they fail to start until it is installed where the server finds it.",
      explain_msg: msg("agent.missing.explain", { agent: "Codex" }),
      detail: 'exec: "codex": executable file not found in $PATH',
      fix: {
        text: "Install Codex (or remove it under Settings › Agent platforms)",
        text_msg: msg("agent.missing.fix.install", { agent: "Codex" }),
        command: "npm install -g @openai/codex",
        link: "/settings#agents",
        link_label: "Settings › Agent platforms",
        link_label_msg: msg("place.agents"),
      },
    },
    {
      id: "tools.git",
      group: "tools",
      status: "ok",
      title: "git",
      summary: "git 2.56.1 at /usr/bin/git",
      summary_msg: msg("git.ok", { version: "2.56.1", path: "/usr/bin/git" }),
    },
    {
      id: "tools.git_identity",
      group: "tools",
      status: "ok",
      title: "git identity",
      title_msg: msg("git.identity.title"),
      summary: "git has a name and email address for commits",
      summary_msg: msg("git.identity.ok"),
    },
    {
      id: "tools.git_sign_in",
      group: "tools",
      status: "ok",
      title: "Git sign-in",
      title_msg: msg("signIn.title"),
      summary: "Git sign-in answers for github.com",
      summary_msg: msg("signIn.ok", { hosts: "github.com" }),
    },
    {
      id: "tools.claude_shell",
      group: "tools",
      status: "ok",
      title: "claude in your shell",
      title_msg: msg("tools.claudeShell.title"),
      summary: "claude resolves to a file in your interactive zsh",
      summary_msg: msg("tools.claudeShell.resolves", { kind: "file", shell: "zsh" }),
    },
    {
      id: "tools.gh",
      group: "tools",
      status: "info",
      title: "gh (GitHub)",
      summary: "gh (optional) not found in PATH; opening GitHub pull requests from worktree tasks needs it",
      summary_msg: msg("forge.missing", { cli: "gh", forge: "GitHub", noun: "pullRequest" }),
      fix: {
        text: "Install gh if you open GitHub pull requests from Delta Agent",
        text_msg: msg("forge.missing.fix", { cli: "gh", forge: "GitHub", noun: "pullRequest" }),
      },
    },
    {
      id: "storage.data_dir",
      group: "storage",
      status: "ok",
      title: "Data directory",
      title_msg: msg("storage.dataDir.title"),
      summary: `data directory ${DATA} is writable`,
      summary_msg: msg("storage.dataDir.writable", { dir: DATA }),
    },
    {
      id: "storage.disk",
      group: "storage",
      status: "ok",
      title: "Disk space",
      title_msg: msg("storage.disk.title"),
      summary: "212 GiB free of 477 GiB on the data directory's disk",
      summary_msg: msg("storage.disk.free", { free: "212 GiB", total: "477 GiB" }),
    },
    {
      id: "storage.permissions",
      group: "storage",
      status: "warn",
      title: "State permissions",
      title_msg: msg("storage.permissions.title"),
      summary: `state readable by other users: ${DATA} (0755)`,
      summary_msg: msg("storage.permissions.loose", { paths: `${DATA} (0755)` }),
      explain:
        "Other accounts on this machine can read tasks, conversations or the secrets key. delta-agent serve restricts them when it starts.",
      explain_msg: msg("storage.permissions.loose.explain"),
      fix: {
        text: "Restrict them to the server's user (restarting the server does the same)",
        text_msg: msg("storage.permissions.fix"),
        action: "state.secure",
        action_label: "Restrict now",
        action_label_msg: msg("action.restrictNow"),
      },
    },
    {
      id: "security.auth",
      group: "security",
      status: "warn",
      title: "API sign-in",
      title_msg: msg("security.auth.title"),
      summary: "the API takes no token; it listens on this machine only (127.0.0.1:8789)",
      summary_msg: msg("security.auth.local", { addr: "127.0.0.1:8789" }),
      explain:
        "Any program on this machine, another user's or a task's agent included, can call it as you: start agents, answer their questions, mark work done and define checks, which run commands as you.",
      explain_msg: msg("security.auth.local.explain"),
      fix: {
        text: "Turn sign-in on under Settings › Access. Or run delta-agent token new, which prints a sign-in link, and restart the server",
        text_msg: msg("security.auth.local.fix"),
        link: "/settings#access",
        link_label: "Settings › Access",
        link_label_msg: msg("place.access"),
      },
    },
    {
      id: "security.remote",
      group: "security",
      status: "ok",
      title: "Remote access",
      title_msg: msg("security.remote.title"),
      summary: "this machine only (127.0.0.1:8789)",
      summary_msg: msg("security.remote.local", { addr: "127.0.0.1:8789" }),
    },
    {
      id: "security.secrets_key",
      group: "security",
      status: "ok",
      title: "Secrets key",
      title_msg: msg("security.secrets.title"),
      summary: "secrets: key locked with the operator's token; nothing on disk opens it",
      summary_msg: msg("security.secrets", { state: "sealed" }),
    },
    {
      id: "security.task_scope",
      group: "security",
      status: "ok",
      title: "Task memory limits",
      title_msg: msg("security.taskScope.title"),
      summary: "each task runs in its own systemd scope (memory high 4G, max 6G)",
      summary_msg: msg("security.taskScope.on", { high: "4G", max: "6G" }),
    },
    {
      id: "container.engine",
      group: "container",
      status: "ok",
      title: "Container engine",
      title_msg: msg("container.engine.title"),
      summary: "container runtime docker at /usr/bin/docker (rootless; agents run as its root, which is you on the host)",
      summary_msg: msg("container.engine.ok", { engine: "docker", binary: "/usr/bin/docker", mode: "rootless", uid: "1000" }),
    },
    {
      id: "container.network",
      group: "container",
      status: "info",
      title: "Container network",
      title_msg: msg("container.network.title"),
      summary:
        "container network full: agents reach the internet, not this machine's loopback services; Delta Agent's API through their run's gateway, with their run token",
      summary_msg: msg("container.network.full"),
    },
    {
      id: "container.probes",
      group: "container",
      status: "info",
      title: "Container probes",
      title_msg: msg("container.probes.title"),
      summary: "the probes that start containers did not run",
      summary_msg: msg("container.probes.notRun"),
      explain:
        "They check from inside a container like a task's that your home, the server's state and the engine are out of reach, that the agents' own sandbox runs, and that the run gateway works.",
      explain_msg: msg("container.probes.notRun.explain"),
      fix: {
        text: "Run them (they start a few short-lived containers)",
        text_msg: msg("container.probes.fix"),
        command: "delta-agent doctor",
        action: "deep",
        action_label: "Run container probes",
        action_label_msg: msg("container.probes.action"),
      },
    },
    {
      id: "outbound.webhook.ops",
      group: "outbound",
      status: "warn",
      title: "Webhook ops",
      title_msg: msg("outbound.webhook.title", { name: "ops" }),
      summary: "webhook ops (hooks.slack.com): the last delivery failed (HTTP 404)",
      summary_msg: msg("outbound.webhook.failed", { name: "ops", endpoint: "hooks.slack.com", answered: "yes", status: "404" }),
      explain: "Notifications to this destination are not arriving. Delta Agent tried once before it gave up on the failed message.",
      explain_msg: msg("outbound.webhook.failed.explain", { tries: 1, event: "failed" }),
      detail: "webhook returned 404 Not Found: no_service",
      fix: {
        text: "Check the destination's URL, send a test, then Redeliver from its delivery log",
        text_msg: msg("outbound.webhook.failed.fix"),
        link: "/settings#notifications",
        link_label: "Notifications",
        link_label_msg: msg("place.notifications"),
      },
    },
    {
      id: "outbound.tracker.prj_atlas",
      group: "outbound",
      status: "ok",
      title: "Issue tracker",
      title_msg: msg("outbound.tracker.title"),
      summary: "issue tracker github acme/atlas-api (atlas-api): synced 4 min ago",
      summary_msg: msg("outbound.tracker.synced", { name: "github acme/atlas-api (atlas-api)", ago: "min", n: 4 }),
    },
    {
      id: "server.port",
      group: "server",
      status: "ok",
      title: "Listen address",
      title_msg: msg("server.port.title"),
      summary: "Delta Agent's server listens on 127.0.0.1:8789",
      summary_msg: msg("server.port.ours", { addr: "127.0.0.1:8789" }),
    },
    {
      id: "server.ui",
      group: "server",
      status: "ok",
      title: "Web UI",
      title_msg: msg("server.ui.title"),
      summary: "the web UI is built into this binary",
      summary_msg: msg("server.ui.embedded"),
    },
  ];
}

/** The probes that start containers, worded like every other check. */
function deepChecks(): HealthCheck[] {
  return [
    {
      id: "container.isolation",
      group: "container",
      status: "ok",
      title: "Container isolation",
      title_msg: msg("container.isolation.title"),
      summary:
        "container isolation: an agent in the container cannot reach your home, the server's state or a container engine",
      summary_msg: msg("container.isolation.ok"),
    },
    {
      id: "container.sandbox.claude",
      group: "container",
      status: "ok",
      title: "Container sandbox",
      title_msg: msg("container.sandbox.title"),
      summary:
        "container sandbox: claude's own sandbox (bubblewrap) runs inside a container, so Sandboxed Claude tasks are confined as on the host",
      summary_msg: msg("container.sandbox.ok", { kind: "claude" }),
    },
    {
      id: "container.gateway",
      group: "container",
      status: "ok",
      title: "Container gateway",
      title_msg: msg("container.gateway.title"),
      summary:
        "container gateway: from inside a container an agent reaches Delta Agent's API at http://127.0.0.1:28789 with its run token (Authorization passes through the relay intact)",
      summary_msg: msg("container.gateway.ok", { url: "http://127.0.0.1:28789", via: "none" }),
    },
  ];
}

function summarize(list: HealthCheck[]): HealthReport["summary"] {
  const count = (status: HealthStatus) => list.filter((check) => check.status === status).length;
  const summary = {
    ok: count("ok"),
    info: count("info"),
    warn: count("warn"),
    fail: count("fail"),
    status: "ok" as HealthStatus,
    ready: list.length > 0 && count("fail") === 0,
  };
  summary.status = summary.fail ? "fail" : summary.warn ? "warn" : summary.info ? "info" : "ok";
  return summary;
}

export interface HealthMock {
  route(method: string, pathname: string, url: URL, body: unknown): MockResponse | null;
  summary(): HealthSummary;
}

export function createHealthMock(): HealthMock {
  const fixed = new Set<string>();
  let deep = false;
  let generatedAt = new Date(Date.now() - 12 * 60_000).toISOString();

  const current = (): HealthCheck[] => {
    let list = checks();
    if (deep) list = [...list.filter((check) => check.id !== "container.probes"), ...deepChecks()];
    return list.map((check) =>
      fixed.has(check.id) ? { ...check, status: "ok", explain: undefined, explain_msg: undefined, detail: undefined, fix: undefined } : check,
    );
  };

  const report = (): HealthReport => {
    const list = current();
    return {
      available: true,
      generated_at: generatedAt,
      duration_ms: deep ? 41_200 : 1_480,
      full: true,
      deep,
      summary: summarize(list),
      facts: [
        { label: "version", value: "0.1.0 (mock)" },
        { label: "config", value: "/home/dev/.config/delta-agent/config.toml", path: true },
        { label: "data", value: DATA, path: true },
        { label: "database", value: `${DATA}/delta-agent.db`, path: true },
        { label: "schema", value: "148 (current)", value_msg: msg("fact.schema.current", { db: "148" }) },
        { label: "backend", value: "herdr", value_msg: msg("fact.backend.herdr", { fromSettings: "no" }) },
        { label: "herdr session", value: "delta-agent" },
        { label: "remote", value: "disabled", value_msg: msg("fact.disabled") },
        { label: "auth", value: "disabled", value_msg: msg("fact.disabled") },
        {
          label: "secrets",
          value: "key locked with the operator's token; nothing on disk opens it",
          value_msg: msg("fact.secrets", { state: "sealed" }),
        },
        { label: "socket", value: "/run/user/1000/herdr/delta-agent.sock", path: true },
        { label: "socket state", value: "present", value_msg: msg("fact.socket.present") },
        { label: "uptime", value: "3h12m0s" },
        { label: "os", value: "linux/amd64, go1.27.4" },
      ],
      checks: list,
      logs: [
        {
          label: "Server log",
          label_msg: msg("log.server"),
          path: `${DATA}/server.log`,
          exists: true,
          size: 2_412_000,
        },
        {
          label: "herdr log",
          label_msg: msg("log.herdr"),
          path: "/home/dev/.config/herdr/sessions/delta-agent/herdr-server.log",
          exists: false,
          note: "written only when Delta Agent started herdr's server itself",
          note_msg: msg("log.herdr.note"),
        },
      ],
    };
  };

  return {
    route(method, pathname, url, body) {
      if (method === "GET" && pathname === "/api/health/checks") {
        if (url.searchParams.get("fresh") === "1" || url.searchParams.get("deep") === "1") {
          generatedAt = new Date().toISOString();
          if (url.searchParams.get("deep") === "1") deep = true;
        }
        return { status: 200, body: report() };
      }
      if (method === "GET" && pathname === "/api/support/report") {
        const summary = report().summary;
        const verdict = summary.fail
          ? `${summary.fail} failed, ${summary.warn} warned`
          : summary.warn
            ? `${summary.warn} warned, nothing failed`
            : "every check passed";
        return {
          status: 200,
          body: {
            issue_url: "https://github.com/deltaagent-app/delta-agent/issues",
            issue_public: true,
            version: "0.1.0 (mock)",
            summary: [
              "**Environment**",
              "",
              "- Delta Agent: 0.1.0 (mock) (build 3f9c2a7d10b4e6c8)",
              "- System: linux/amd64, Ubuntu 24.04.1 LTS, kernel 6.8.0-49-generic; go1.27.4",
              "- Runtime: herdr 0.9.1 (protocol 22)",
              "- Isolation: task scopes (memory_high 4G, memory_max 6G)",
              "- Agents: claude 2.1.3, codex 0.178.0 (newer than tested), opencode (not installed)",
              `- System checks: ${verdict}`,
              "",
            ].join("\n"),
          },
        };
      }
      if (method === "GET" && pathname === "/api/support/bundle") {
        // A browser without a server makes no zip: the bundle's README
        // stands in for it as a text file.
        const task = url.searchParams.get("task") ?? "";
        if (url.searchParams.get("messages") === "1" && !task) {
          return { status: 400, body: { error: { code: "invalid_input", message: "invalid: messages needs a task" } } };
        }
        const stamp = new Date().toISOString().replace(/[-:]/g, "").replace("T", "-").slice(0, 15);
        return {
          status: 200,
          body: {
            file_name: `delta-agent-bug-report-${stamp}-mock.txt`,
            text: [
              "Delta Agent bug report (in-browser mock)",
              "",
              "A server writes a zip here: versions, the system checks, the effective configuration,",
              "the end of the server's logs" + (task ? `, and task ${task}'s runs and timeline` : "") + ".",
              "",
            ].join("\n"),
          },
        };
      }
      if (method === "POST" && pathname === "/api/health/fix") {
        const action = (body as { action?: unknown } | null)?.action;
        const check = current().find((item) => item.fix?.action === action && action !== "deep");
        if (!check) {
          return {
            status: 400,
            body: { error: { code: "invalid", message: `invalid: no fix named ${String(action)}` } },
          };
        }
        fixed.add(check.id);
        return {
          status: 200,
          body: {
            ok: true,
            message: "The data directory and its files are now readable by the server's user only.",
            message_msg: msg("fixed.stateSecure"),
          },
        };
      }
      return null;
    },
    summary() {
      const summary = report().summary;
      return { status: summary.status, fail: summary.fail, warn: summary.warn, checked_at: generatedAt };
    },
  };
}
