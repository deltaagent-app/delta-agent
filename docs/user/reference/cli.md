# Command-line reference

The `delta-agent` binary is the server, the built-in terminal host, the
service manager, the container helper and a client for the running server.
`delta-agent help` prints the full current list, and `delta-agent <command>
help` prints flags for commands that have subcommands. See
[Configuration reference](/docs/configuration.md) for every config key,
[Settings and overrides](/docs/user/reference/settings.md) for live settings
and [HTTP API](/docs/contracts/api.md) for the endpoints the CLI
uses.

## Server and runtime

```bash
delta-agent                      # start the server (same as `delta-agent serve`)
delta-agent serve [flags]        # start the server
delta-agent doctor [flags]       # check config, runtime, CLIs and isolation
delta-agent doctor --e2e         # create a workspace and run an agent end to end
delta-agent doctor --fix-usage   # recount ended Claude runs' token usage (--dry-run previews)
delta-agent paths                # print config file, data dir and listen address
delta-agent version              # print the version
```

Global flags for the server: `--config PATH`, `--addr ADDR`,
`--log-level debug|info|warn|error`, `--log-format text|json`, `--no-open` (the
first start, from a terminal on your own desktop, otherwise opens its sign-in
link in your browser). `doctor` also
accepts `--config`, and `doctor --fix-usage` takes `--dry-run`.

```bash
delta-agent host status          # built-in terminal host: running, pid, agents
delta-agent host stop            # stop it (ends every agent in it)
delta-agent attach [TASK]        # attach to a task's terminal (Ctrl-] detaches)
delta-agent attach --resize TASK # also resize the pane to your terminal
```

`attach` lists workspaces when no task is given. Under herdr, attach with
`herdr session attach delta-agent`.

## Login service and uninstall

```bash
delta-agent service install [--no-start] [--boot] [--replace] [--keep-env] [--name NAME] [--config PATH]
delta-agent service status|start|stop|restart|uninstall
delta-agent service logs [-f]
delta-agent uninstall [--keep-data] [--yes] [--config PATH]
```

`service install` writes a systemd user unit on Linux or a launchd agent on
macOS and starts the server at login. Stopping or restarting the service
stops only the server; agents keep running in the built-in terminal host or
herdr. `--boot` enables linger on Linux so it starts at boot. `--keep-env` updates an installed service without
taking this shell's `PATH`, locale and XDG folders. See
[Start at login](/docs/user/getting-started/install.md#start-at-login) and
[Uninstall](/docs/user/guides/operations.md#uninstall).

```bash
delta-agent update [--check] [--version X.Y.Z] [--from SOURCE] [--manifest URL|PATH] [--dir PATH]
```

`update` upgrades an install-script install in one step: it reads the public
release manifest, runs the release's installer for the newest stable version
and prints the restart reminder. `--check` only reports whether a newer release
exists; `--version X.Y.Z` pins a newer version; `--from` uses a local release folder
or mirror; `--manifest` overrides the release manifest URL or reads a local
file; `--dir` picks another install folder. It recognises an install-script
install by the `.delta-agent.sha256` stamp `install.sh` writes beside the
binary; a Homebrew or `go install` binary prints the command to run instead.
Offline mode refuses every network request. See
[Upgrades and downgrades](/docs/user/guides/operations.md#upgrades-and-downgrades).

## Configuration, data and secrets

```bash
delta-agent config check [--config PATH] [--json]
delta-agent config show [--config PATH] [--effective] [--json]
delta-agent config set [--config PATH] TABLE.KEY=VALUE…
delta-agent config unset [--config PATH] TABLE.KEY…
delta-agent backup [--out PATH] [--config PATH]
delta-agent restore [FILE] [--check] [--user NAME] [--config PATH]
delta-agent restore --force FILE
delta-agent db compact [--config PATH]
delta-agent export [--out PATH] [--config PATH]
delta-agent import SRC
delta-agent pack export|preview|import|starters
delta-agent secrets status
delta-agent secrets relock [--user NAME]
delta-agent secrets scrub [--dry-run]
```

- `config check` validates `config.toml` and reports unknown, deprecated and
  invalid keys with line numbers and accepted values; `config show` prints the
  file with defaults and each value's source (`--effective` adds Settings
  overrides, and both accept `--json`). `config set`/`unset` edits `config.toml`
  while keeping comments and prints each change. Restart the server for
  settings read at startup. See [Configuration reference](/docs/configuration.md)
  and [Settings and overrides](/docs/user/reference/settings.md).
- `backup` writes a compressed database backup without the search index;
  `export` writes a JSON export without connections or secrets; `restore`
  lists backups or replaces the database with one while the server is
  stopped; `db compact` reclaims free pages while the server is stopped.
  Full procedures are in [Operations](/docs/user/guides/operations.md).
- `import` accepts a pack file, directory, starter id or git URL; `pack`
  shares or imports agents, skills, memories, rubrics and templates.
- `secrets status` reports whether the secrets key is locked;
  `secrets relock` locks it under a new token or an admin's password;
  `secrets scrub` masks stored text written before masking existed. See
  [Secrets key](/docs/user/guides/secrets-key.md).

## Authentication and users

```bash
delta-agent token url            # one-time sign-in link (15 minutes)
delta-agent token new            # new operator token: writes SHA-256, prints token + link once
delta-agent token rotate         # alias of token new
delta-agent user list
delta-agent user add NAME --role admin|operator|viewer [--name TEXT]
delta-agent user add NAME --role viewer --projects "Atlas:viewer,Pulse:operator"
delta-agent user passwd NAME
delta-agent user role NAME ROLE [--projects ... | --all-projects]
delta-agent user disable|enable|remove NAME
```

`token new` is also `--if-missing` (create only when none is set) and
`--current-token-stdin` (relock a locked secrets key). `user add` and
`user passwd` read the password from stdin; they work with the server
running or stopped. See
[Accounts and roles](/docs/user/concepts/accounts.md) and
[Troubleshooting](/docs/user/troubleshooting.md#you-cannot-sign-in).

## Pause and queue controls

```bash
delta-agent pause [--project ID|NAME|PATH] [--reason TEXT]
delta-agent pause status
delta-agent resume [--project ID|NAME|PATH]
delta-agent stop-all [--project ID|NAME|PATH] [--reason TEXT] [--yes]
```

These talk to the running server (`DELTA_AGENT_URL`, else `[server] addr`)
with `DELTA_AGENT_TOKEN` or `[server] token`. With neither, they sign
themselves in for a few minutes through the data directory. A run token
cannot pause, resume or stop everything. See
[Pause and stop everything](/docs/user/concepts/tasks.md#pause-and-stop-everything).

## Remote runners and containers

```bash
delta-agent runner --server http://server:8789 --name gpu-box
delta-agent runner --server http://server:8789 --token-file ~/runner-token --data-dir ~/runner
DELTA_AGENT_RUNNER_TOKEN=plr_… delta-agent runner --server http://server:8789
delta-agent container build [--pull]
delta-agent container login [claude|codex|opencode|agy]
delta-agent container login AGENT --sandbox [--data-dir DIR]
delta-agent container shell
delta-agent agent-user setup [--agent NAME] [--view DIR] [--disable-interop] [--dry-run]
delta-agent agent-user remove [--agent NAME] [--view DIR] [--dry-run]
```

The runner token comes from `DELTA_AGENT_RUNNER_TOKEN` or `--token-file`,
never an argument. `--backend herdr` drives herdr on that machine instead of
the built-in host. See [Remote runners](/docs/user/guides/remote-runners.md)
and [Container isolation](/docs/user/guides/container-isolation.md).
`agent-user` sets up or removes the separate account agents can run as on
Linux; run it without `sudo`, it asks for that itself. See
[Agent user](/docs/user/guides/agent-user.md).

## Daily client commands

The `task`, `issue` and `project` commands use the same authentication, role
and project scope as the HTTP API. Every command accepts `--json`, and the
common flags are `--config PATH`, `--url URL`, `--project ID|NAME|PATH`.
Project scope resolves in order: `--project`, `DELTA_AGENT_PROJECT_ID`, then
the project saved by `delta-agent project use`.

```bash
delta-agent project list [--archived]
delta-agent project use <ID|NAME|PATH>       # save default per server (--clear unsets)

delta-agent task new "Add tests" --prompt "…"   # --prompt - or --prompt-file PATH; --agent, --issue, --no-autostart, …
delta-agent task list [--status needs_input,review] [--all] [-q TEXT] [--limit N] [--offset N]
delta-agent task show <TASK_ID> [--messages]    # prints dialog_id and options when needs_input
delta-agent task reply <TASK_ID> "Please rebase" # or --text / "-" / --artifact ID
delta-agent task approve <TASK_ID> --dialog <ID> (--option N | --selected 0,2 | --cancel) [--text TEXT]
delta-agent task stop <TASK_ID>
delta-agent task done <TASK_ID> [--force]       # --force overrides an incomplete rubric (recorded)

delta-agent issue new "Fix parser" [--description TEXT|-] [--priority high] [--label bug]
delta-agent issue list [--status backlog,todo] [-q TEXT]
```

`task approve` requires `--dialog` (shown by `task show`), so a stale answer
cannot approve a dialog that has since changed (`409 dialog_changed`).
Inline text inputs accept `-` to read up to 1 MiB from stdin.

### Sandbox of a new task

In a project that runs its tasks in the
[sandbox](/docs/user/concepts/permissions.md#the-sandbox-of-a-project),
`task new` takes hosts and limits for that task:

| Flag | Meaning |
| --- | --- |
| `--hosts LIST` | Hosts on top of the project's |
| `--only-hosts LIST` | No more than these of all the hosts; `--only-hosts ""` is none |
| `--cpus N` | Processors, such as `2` or `1.5` |
| `--memory SIZE` | Memory, such as `4G` or `512M` |

A list is separated by commas, or the flag is repeated. The MCP tool `task_new`
takes the same as `sandbox: {hosts, only_hosts, cpus, memory}`. An agent can only
ask for what its own task has: a host it does not reach or a higher limit is
refused with `human_gate`.

## MCP server

```bash
delta-agent mcp [--project ID|NAME|PATH] [--url URL] [--config PATH]
```

`mcp` runs a newline-delimited stdio Model Context Protocol server over the
HTTP API. Every call goes through the server's authentication, roles, project
scope and human gates exactly as the API does (an explicit `DELTA_AGENT_TOKEN`
never falls back to a local operator session). Local sessions refresh before
expiry so long-lived MCP clients stay connected.

Tools: `task_new`, `task_list`, `task_show`, `task_reply`, `task_approve`,
`task_stop`, `task_done`, `issue_new`, `issue_list`, `project_list`,
`artifact_list`, `artifact_get`. Resources:
`platform://artifacts/{id}` with `resources/list`,
`resources/templates/list` and `resources/read`.

## Environment variables

| Variable | Used for |
| --- | --- |
| `DELTA_AGENT_CONFIG` | Configuration file when `--config` is unset |
| `DELTA_AGENT_URL` | Server base URL for client commands and the MCP server |
| `DELTA_AGENT_TOKEN` | Operator or user token for API calls |
| `DELTA_AGENT_PROJECT_ID` | Default project when `--project` is unset |
| `DELTA_AGENT_RUNNER_TOKEN` | Runner registration token (or `--token-file`) |
| `DELTA_AGENT_IMAGE` | Container image used by remote-access compose files |
| `DELTA_AGENT_PUBLIC_URL` | Public URL used by remote-access compose files |

Agent runs receive `DELTA_AGENT_URL`, `DELTA_AGENT_PROJECT_ID`,
`DELTA_AGENT_TASK_ID` and their own task-scoped `DELTA_AGENT_TOKEN`. See
[Agent output protocols](/docs/user/reference/agent-protocols.md).
